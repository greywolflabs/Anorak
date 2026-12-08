// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	secret_model "gitea.dev/models/secret"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/services/anorak/builtin"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"xorm.io/builder"
)

// A node turn's program server tools (docs/anorak/agents.md "Program tools in node turns"): the agent host starts the
// program as the node's person and calls it, asking here for its environment when it starts it and before and after
// each call, so the node's person's allowance holds and a write runs once at most
//.

// AgentLeaseNodeMCPEnv answers a host about to start one of its node turn's program servers with the program's
// environment, the node job's secrets filled in, while the node's person may still act, still allows the program as
// the run's CI commit has it, and the host still runs the repo's agents for them.
func AgentLeaseNodeMCPEnv(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, server string) (*agent.MCPEnvResponse, error) {
	_, _, turn, err := leaseCurrentTurn(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	var tool *agent.NodeMCPTool
	if turn.Mode == agent.PhaseNode && turn.Node != nil {
		for i, t := range turn.Node.MCPTools {
			if s, _, _ := pipeline.SplitMCPToolName(t.Name); s == server && t.Program != nil && slices.Contains(turn.Node.Tools, t.Name) {
				tool = &turn.Node.MCPTools[i]
				break
			}
		}
	}
	if tool == nil {
		return nil, agentErr(http.StatusForbidden, "refused", "the node lists no tool of a program server %s", server)
	}
	c, _, err := leaseNodeTool(ctx, runner, attemptID, gen, agent.NodeMCPEngineName(tool.Name))
	if err != nil {
		return nil, err
	}
	refused := func(format string, args ...any) (*agent.MCPEnvResponse, error) {
		return nil, agentErr(http.StatusForbidden, "refused", format, args...)
	}
	if failure, err := programToolAllowed(ctx, c); err != nil {
		return nil, err
	} else if failure != "" {
		return refused("%s", failure)
	}
	if ok, err := hostServes(ctx, runner, c.repo, c.actor.ID, c.actor.ID); err != nil {
		return nil, err
	} else if !ok {
		return refused("Agent host %s no longer runs %s's agents for %s", runner.Name, c.repo.FullName(), c.actor.Name)
	}
	file, failure := readMCPServer(ctx, nil, c.mcp.run, server)
	switch {
	case failure != "":
		return refused("%s", failure)
	case !file.IsProgram() || file.ProgramDigest() != tool.Program.Digest:
		return refused("%s at the run's commit isn't the program the node listed", pipeline.MCPServerPath(server))
	}
	env, used, missing, err := fillMCPValues(file.Env, func() (map[string]string, error) { return secret_model.GetSecretsOfTask(ctx, c.mcp.task, nil) })
	if err != nil {
		return nil, err
	}
	if missing != "" {
		return refused("%s uses secrets.%s, which this run doesn't have: add it to the code repo's or org's Actions secrets", pipeline.MCPServerPath(server), missing)
	}
	resp := &agent.MCPEnvResponse{Env: map[string]string{}, Secrets: used}
	for _, v := range env {
		resp.Env[v.Name] = v.Value
	}
	return resp, nil
}

// programToolAllowed is why the node's person may not start or call the call's program server now: they don't allow it
// as the run's CI commit has it, as the node's snapshot recorded it.
func programToolAllowed(ctx context.Context, c *toolCall) (string, error) {
	server, _, _ := pipeline.SplitMCPToolName(c.mcp.tool.Name)
	return checkMCPAllowance(ctx, c.mcp.run.WorkflowRepoID, c.mcp.run.WorkflowCommitSHA, c.actor, server, c.mcp.tool.Program.Digest)
}

// leaseProgramTool answers a host's step of a call of a program server's tool, which the host runs itself.
func leaseProgramTool(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, name string, c *toolCall, node *anorak_model.NodeTask, call *agent.NodeToolCall) (*agent.NodeToolAnswer, error) {
	switch call.Step {
	case agent.NodeToolStart:
		return startProgramTool(ctx, runner, attemptID, gen, name, c, node, call)
	case agent.NodeToolFinish:
		return finishProgramTool(ctx, runner, attemptID, gen, name, c, call)
	}
	return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s is a program server's tool, which the agent host calls itself: start the call, then finish it", c.mcp.tool.Name)
}

// startProgramTool says whether the host may call the tool now: the node's person still allows the program, the
// arguments fit the snapshot's schema, and a write (as the snapshot or the running program calls it) is reserved under
// the call's key first, by the rules of any node tool's write: one done answers what it stored, one left open may
// already have run and isn't called again.
func startProgramTool(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, name string, c *toolCall, node *anorak_model.NodeTask, call *agent.NodeToolCall) (*agent.NodeToolAnswer, error) {
	if failure, err := programToolAllowed(ctx, c); err != nil || failure != "" {
		return &agent.NodeToolAnswer{Refused: failure}, err
	}
	if err := checkMCPSchema(c.mcp.tool.InputSchema, call.Input); err != nil {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s: %v", c.mcp.tool.Name, err)
	}
	if !c.mcp.tool.Write && !call.LiveWrite {
		return &agent.NodeToolAnswer{Go: true}, nil
	}
	res, fresh, release, err := programToolReservation(ctx, runner, attemptID, gen, name, node, call)
	if err != nil {
		return nil, err
	}
	defer release()
	switch {
	case res.Done:
		return nodeToolAnswer(storedResult(res), nil)
	case fresh:
		return &agent.NodeToolAnswer{Go: true, Write: true}, nil
	}
	stored := toolCallResult{Refused: c.mcp.tool.Name + " may already have run before Anorak stopped, so it isn't repeated"}
	b, err := json.Marshal(stored)
	if err != nil {
		return nil, err
	}
	if err := anorak_model.FinishNodeToolCall(context.WithoutCancel(ctx), res.ID, string(b), true); err != nil {
		return nil, err
	}
	return nodeToolAnswer(stored, nil)
}

// programToolReservation is a write's reservation under the call's key, the node's lock held until release.
func programToolReservation(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, name string, node *anorak_model.NodeTask, call *agent.NodeToolCall) (*anorak_model.NodeToolCall, bool, func(), error) {
	if call.Key == "" || len(call.Key) > agent.MaxNodeToolKey {
		return nil, false, nil, agentErr(http.StatusUnprocessableEntity, "invalid", "a write needs a key of 1 to %d characters", agent.MaxNodeToolKey)
	}
	hash, err := mcpArgumentsHash(call.Input)
	if err != nil {
		return nil, false, nil, agentErr(http.StatusUnprocessableEntity, "invalid", "give the fields as a JSON object")
	}
	release, err := globallock.Lock(ctx, fmt.Sprintf("anorak_node_tool_%d", node.ActionsTaskID))
	if err != nil {
		return nil, false, nil, err
	}
	c, node, err := leaseNodeTool(ctx, runner, attemptID, gen, name) // its lease may have moved while it waited
	if err != nil {
		release()
		return nil, false, nil, err
	}
	res, fresh, err := nodeToolReservation(ctx, c, node, call.Key, attemptID, hash)
	if err != nil {
		release()
		return nil, false, nil, err
	}
	return res, fresh, release, nil
}

// finishProgramTool takes what the program answered: the answer the agent reads, masked again with the node job's
// secrets, which a write stores on its key's reservation, so a retry answers it. Only a read finishes without a key: a
// call the snapshot or the program calls a write, or one whose start left a reservation open, is refused without
// one, as is a key no start reserved.
func finishProgramTool(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, name string, c *toolCall, call *agent.NodeToolCall) (*agent.NodeToolAnswer, error) {
	hash, err := mcpArgumentsHash(call.Input)
	if err != nil {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "give the fields as a JSON object")
	}
	if call.Key == "" {
		open, err := db.Exist[anorak_model.NodeToolCall](ctx, builder.Eq{"actions_task_id": c.mcp.task.ID, "tool": c.mcp.tool.Name, "input_hash": hash, "done": false})
		if err != nil {
			return nil, err
		}
		if c.mcp.tool.Write || call.LiveWrite || open {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s is a write: finish it with the key its start reserved", c.mcp.tool.Name)
		}
	}
	secrets, err := secret_model.GetSecretsOfTask(ctx, c.mcp.task, nil)
	if err != nil {
		return nil, err
	}
	values := make([]string, 0, len(secrets))
	for _, v := range secrets {
		values = append(values, v)
	}
	mask := builtin.Mask(values...)
	var stored toolCallResult
	switch {
	case (len(call.Result) > 0) == (call.Error != ""):
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "a finish has the program's answer, or an error")
	case call.Error != "":
		stored.Refused = mask(fmt.Sprintf("%s: the program on agent host %s failed: %s", c.mcp.tool.Name, runner.Name, call.Error))
		if tail := strings.TrimSpace(cutUTF8(call.Stderr, agent.MCPStderrTail)); tail != "" {
			stored.Refused += "\n" + mask(tail)
		}
	default:
		var result mcp.CallToolResult
		if err := json.Unmarshal(call.Result, &result); err != nil {
			stored.Refused = fmt.Sprintf("%s: the program's answer can't be read: %v", c.mcp.tool.Name, err)
			break
		}
		stored = mcpAnswer(c.mcp.tool.Name, &result, mask)
	}
	if call.Key == "" {
		return nodeToolAnswer(stored, nil)
	}
	release, err := globallock.Lock(ctx, fmt.Sprintf("anorak_node_tool_%d", c.mcp.task.ID))
	if err != nil {
		return nil, err
	}
	defer release()
	if c, _, err = leaseNodeTool(ctx, runner, attemptID, gen, name); err != nil {
		return nil, err
	}
	res, err := anorak_model.GetNodeToolCallByKey(ctx, c.mcp.task.ID, call.Key)
	switch {
	case err != nil:
		return nil, err
	case res == nil:
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "no write was started under this key")
	case res.Tool != c.mcp.tool.Name || res.InputHash != hash || res.ActorID != c.actor.ID:
		return nil, errNodeToolKeyReused
	case res.Done:
		return nodeToolAnswer(storedResult(res), nil)
	}
	b, err := json.Marshal(stored)
	if err != nil {
		return nil, err
	}
	if err := anorak_model.FinishNodeToolCall(context.WithoutCancel(ctx), res.ID, string(b), stored.Refused != ""); err != nil {
		return nil, err
	}
	return nodeToolAnswer(stored, nil)
}
