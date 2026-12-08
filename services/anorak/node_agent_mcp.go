// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/services/anorak/builtin"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// An agent node's MCP tools: described once when the node
// starts, offered to its engine as server__tool, and called from here through the lease; a program server's are listed
// and called by the agent host, which starts the program.

// mcpLeaseTimeout bounds a lease call's session and call together, inside the host's 30 s request timeout.
const mcpLeaseTimeout = 25 * time.Second

// mcpCall is an agent's call of its node's MCP tool: the tool as the node's snapshot describes it, and the run and
// Actions task whose CI commit and secrets reach the server.
type mcpCall struct {
	tool  *agent.NodeMCPTool
	run   *actions_model.ActionRun
	task  *actions_model.ActionTask
	actor *user_model.User // the node task's person, as its snapshot took them
	read  ciFileReader     // the run's CI files, readRunCIFile when nil
}

// mcpPrograms is what starts a node's program servers to list their tools: the node's job, waited on until stop, and
// the person they start as.
type mcpPrograms struct {
	stop  context.Context
	job   *builtin.Job
	actor *user_model.User
}

// snapshotMCPTools describes the MCP tools a node lists as their servers do now, masked: its turn offers and calls
// them as this, so a server that changes meanwhile changes nothing for it. failure is the node's: a server it can't
// reach, or a tool the server doesn't have. errMCPWaitCancelled is a node cancelled while a program listed its tools.
func snapshotMCPTools(ctx context.Context, read ciFileReader, run *actions_model.ActionRun, task *actions_model.ActionTask, turn agent.NodeTurn, actor *user_model.User, programs *mcpPrograms) ([]agent.NodeMCPTool, string, error) {
	var servers []string
	wanted := map[string][]string{}
	for _, name := range turn.Tools {
		if !pipeline.IsMCPToolName(name) {
			continue
		}
		if msg := pipeline.CheckMCPToolName(name); msg != "" {
			return nil, "tools: " + msg, nil
		}
		server, tool, _ := pipeline.SplitMCPToolName(name)
		if _, ok := wanted[server]; !ok {
			servers = append(servers, server)
		}
		if !slices.Contains(wanted[server], tool) {
			wanted[server] = append(wanted[server], tool)
		}
	}
	var snapshot []agent.NodeMCPTool
	for _, server := range servers {
		tools, failure, err := snapshotMCPServer(ctx, read, run, task, server, wanted[server], actor, programs)
		if err != nil || failure != "" {
			return nil, failure, err
		}
		snapshot = append(snapshot, tools...)
	}
	turn.MCPTools = snapshot
	if err := turn.Check(); err != nil {
		return nil, err.Error(), nil
	}
	return snapshot, "", nil
}

func snapshotMCPServer(ctx context.Context, read ciFileReader, run *actions_model.ActionRun, task *actions_model.ActionTask, server string, names []string, actor *user_model.User, programs *mcpPrograms) ([]agent.NodeMCPTool, string, error) {
	file, failure := readMCPServer(ctx, read, run, server)
	if failure != "" {
		return nil, failure, nil
	}
	if file.IsProgram() {
		return snapshotMCPProgram(ctx, programs, file, names)
	}
	ctx, cancel := context.WithTimeout(ctx, mcpListTimeout)
	defer cancel()
	conn, dialed, err := dialServer(ctx, run, task, file, actor)
	if err != nil || dialed.failed() {
		return nil, dialed.Text, err
	}
	defer conn.cs.Close()
	if file.SignIn == pipeline.SignInPerson && programs != nil {
		programs.job.Log("%s", mcpUsesLine(actor, file))
	}
	found := map[string]*mcp.Tool{}
	seen := 0
	for t, err := range conn.cs.Tools(ctx, nil) {
		if err != nil {
			return nil, conn.mask(fmt.Sprintf("%s: Anorak couldn't list the server's tools: %s", server, mcpErrorText(err))), nil
		}
		if slices.Contains(names, t.Name) {
			found[t.Name] = t
		}
		if len(found) == len(names) {
			break
		}
		if seen++; seen == mcpMaxTools {
			return nil, fmt.Sprintf("%s lists over %d tools", server, mcpMaxTools), nil
		}
	}
	return snapshotEntries(server, names, found, conn.mask)
}

// snapshotMCPProgram has the code repo's agent host start the program server as the node's person and list the named
// tools, which the node's turn then has the host start it again to call.
func snapshotMCPProgram(ctx context.Context, programs *mcpPrograms, server *pipeline.MCPServer, names []string) ([]agent.NodeMCPTool, string, error) {
	file := pipeline.MCPServerPath(server.Name)
	if programs == nil {
		return nil, file + " starts a program on the agent host, which this node can't", nil
	}
	job := programs.job
	repo := job.Run.Repo
	host, failure, err := nodeMCPProgramHost(ctx, job, repo, programs.actor, server, true)
	if err != nil || failure != "" {
		return nil, failure, err
	}
	row, err := newMCPListJob(host, repo, programs.actor, job.Run.WorkflowRepoID, server, names, mcpPickupTimeout)
	if err != nil {
		return nil, "", err
	}
	row.ActionsTaskID = job.Task.ID
	if err := db.Insert(ctx, row); err != nil {
		return nil, "", err
	}
	job.Log("Starts %s on agent host %s to list its tools", file, builtin.Plain(host.Name))
	out, err := awaitMCPJob(programs.stop, row, host, mcpWait{log: job.Log, cancels: builtin.Cancelled})
	if err != nil {
		return nil, "", err
	}
	if out.Refused != "" {
		if out.Stderr != "" {
			job.Log("The program's error output ended with:\n%s", out.Stderr)
		}
		return nil, out.Refused, nil
	}
	var listed []*mcp.Tool
	if err := json.Unmarshal(out.Tools, &listed); err != nil {
		return nil, fmt.Sprintf("%s: the tools agent host %s listed can't be read: %v", file, host.Name, err), nil
	}
	found := map[string]*mcp.Tool{}
	for _, t := range listed {
		if slices.Contains(names, t.Name) {
			found[t.Name] = t
		}
	}
	tools, failure, err := snapshotEntries(server.Name, names, found, func(s string) string { return s }) // masked by the host and the job
	if err != nil || failure != "" {
		return nil, failure, err
	}
	program := &agent.NodeMCPProgram{Command: server.Command, Args: server.Args, Digest: server.ProgramDigest()}
	for _, v := range server.Env {
		program.EnvNames = append(program.EnvNames, v.Name)
	}
	slices.Sort(program.EnvNames)
	for i := range tools {
		tools[i].Program = program
	}
	return tools, "", nil
}

// snapshotEntries are the named tools of the server as found, masked, or why the node can't use them.
func snapshotEntries(server string, names []string, found map[string]*mcp.Tool, mask func(string) string) ([]agent.NodeMCPTool, string, error) {
	tools := make([]agent.NodeMCPTool, 0, len(names))
	for _, name := range names {
		t, ok := found[name]
		if !ok {
			return nil, fmt.Sprintf("%s has no tool %s", server, name), nil
		}
		if _, isObject := t.InputSchema.(map[string]any); !isObject {
			return nil, fmt.Sprintf("%s.%s has no input schema", server, name), nil
		}
		schema, err := maskedJSON(t.InputSchema, mask)
		if err != nil {
			return nil, fmt.Sprintf("%s.%s: its input schema can't be read: %v", server, name, err), nil
		}
		tools = append(tools, agent.NodeMCPTool{Name: server + "." + name, Description: mask(t.Description), InputSchema: schema, Write: isMCPWrite(t)})
	}
	return tools, "", nil
}

// maskedJSON is v as JSON with mask applied to every text in it, keys too.
func maskedJSON(v any, mask func(string) string) (json.Value, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var decoded any
	if err := json.Unmarshal(b, &decoded); err != nil {
		return nil, err
	}
	return json.MarshalDeterministic(maskValue(decoded, mask))
}

func maskValue(v any, mask func(string) string) any {
	switch t := v.(type) {
	case string:
		return mask(t)
	case []any:
		for i, e := range t {
			t[i] = maskValue(e, mask)
		}
	case map[string]any:
		out := make(map[string]any, len(t))
		for _, k := range slices.Sorted(maps.Keys(t)) {
			out[mask(k)] = maskValue(t[k], mask)
		}
		return out
	}
	return v
}

// nodeMCPTool is the node's MCP tool the engine calls name, server__tool, as the node's snapshot describes it; nil
// when the node lists none of that name.
func nodeMCPTool(node *agent.NodeTurn, name string) *agent.NodeMCPTool {
	for i, t := range node.MCPTools {
		if agent.NodeMCPEngineName(t.Name) == name && slices.Contains(node.Tools, t.Name) {
			return &node.MCPTools[i]
		}
	}
	return nil
}

// nodeMCPToolSpec offers a node's MCP tool to its engine as its server described it when the node started.
func nodeMCPToolSpec(t agent.NodeMCPTool) agent.NodeToolSpec {
	server, _, _ := pipeline.SplitMCPToolName(t.Name)
	desc := strings.TrimSpace(cmp.Or(t.Description, "The tool "+t.Name+".")) + "\n\nA tool of the MCP server " + server +
		", which Anorak calls for the node, as the person the node runs as; what the server refuses comes back as this tool's error."
	if t.Program != nil {
		desc = strings.TrimSpace(cmp.Or(t.Description, "The tool "+t.Name+".")) + "\n\nA tool of the MCP server " + server +
			", a program the agent host starts for the node, as the person the node runs as, and keeps for the turn; what it refuses comes back as this tool's error."
	}
	if t.Write {
		desc += " Each call writes once: call it again only to write again."
	}
	return agent.NodeToolSpec{Name: agent.NodeMCPEngineName(t.Name), Description: desc, InputSchema: t.InputSchema, Write: t.Write}
}

// leaseNodeMCPTool answers an agent's call of its node's MCP tool, with the agent's arguments as given once they fit
// the snapshot's schema. A write is reserved under the call's key first and runs once at most: the server can't say
// what an earlier attempt did, so one left open is never called again.
func leaseNodeMCPTool(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, name string, c *toolCall, node *anorak_model.NodeTask, call *agent.NodeToolCall) (*agent.NodeToolAnswer, error) {
	if err := checkMCPSchema(c.mcp.tool.InputSchema, call.Input); err != nil {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s: %v", c.mcp.tool.Name, err)
	}
	// the person's connection is checked before any write is reserved: one that can't serve the node fails it
	if refused, err := checkLeaseMCPConnection(ctx, c.mcp); err != nil {
		return nil, err
	} else if refused.failed() {
		return connectionFailedAnswer(ctx, c.repo, node, attemptID, gen, refused)
	}
	if !c.mcp.tool.Write {
		r, err := callNodeMCPTool(ctx, c.mcp.read, c.mcp, call.Input)
		if err == nil && r.connection {
			return connectionFailedAnswer(ctx, c.repo, node, attemptID, gen, failureOf(r.Refused))
		}
		return nodeToolAnswer(r, err)
	}
	if call.Key == "" || len(call.Key) > agent.MaxNodeToolKey {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "a write needs a key of 1 to %d characters", agent.MaxNodeToolKey)
	}
	hash, err := mcpArgumentsHash(call.Input)
	if err != nil {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "give the fields as a JSON object")
	}
	release, err := globallock.Lock(ctx, fmt.Sprintf("anorak_node_tool_%d", node.ActionsTaskID))
	if err != nil {
		return nil, err
	}
	defer release()
	read := c.mcp.read
	if c, node, err = leaseNodeTool(ctx, runner, attemptID, gen, name); err != nil { // its lease may have moved while it waited
		return nil, err
	}
	c.mcp.read = read
	// again under the lock: a disconnect while the call waited reserves no write
	if refused, err := checkLeaseMCPConnection(ctx, c.mcp); err != nil {
		return nil, err
	} else if refused.failed() {
		return connectionFailedAnswer(ctx, c.repo, node, attemptID, gen, refused)
	}
	res, fresh, err := nodeToolReservation(ctx, c, node, call.Key, attemptID, hash)
	if err != nil {
		return nil, err
	}
	if res.Done {
		return nodeToolAnswer(storedResult(res), nil)
	}
	ctx = context.WithoutCancel(ctx) // a host that gives up mid-call gets the stored answer when it asks again
	stored := toolCallResult{Refused: c.mcp.tool.Name + " may already have run before Anorak stopped, so it isn't repeated"}
	if fresh {
		if stored, err = callNodeMCPTool(ctx, c.mcp.read, c.mcp, call.Input); err != nil { // the reservation stays open: never called again
			return nil, err
		}
	}
	b, err := json.Marshal(stored)
	if err != nil {
		return nil, err
	}
	if err := anorak_model.FinishNodeToolCall(ctx, res.ID, string(b), stored.Refused != ""); err != nil {
		return nil, err
	}
	if stored.connection {
		return connectionFailedAnswer(ctx, c.repo, node, attemptID, gen, failureOf(stored.Refused))
	}
	return nodeToolAnswer(stored, nil)
}

// checkLeaseMCPConnection checks, for a sign-in: person server, that the node's person's connection can serve the
// call, recording the need when it can't.
func checkLeaseMCPConnection(ctx context.Context, c *mcpCall) (mcpFailure, error) {
	serverName, _, _ := pipeline.SplitMCPToolName(c.tool.Name)
	server, failure := readMCPServer(ctx, c.read, c.run, serverName)
	if failure != "" || server.SignIn != pipeline.SignInPerson {
		return mcpFailure{}, nil // the call itself says what's wrong
	}
	if c.run.Repo == nil {
		if err := c.run.LoadRepo(ctx); err != nil {
			return mcpFailure{}, err
		}
	}
	_, refused, err := personalMCPCred(ctx, c.actor, server, c.run.Repo, personalFailure)
	if err != nil || !refused.failed() {
		return mcpFailure{}, err
	}
	addMCPConnectNeed(ctx, c.actor, server, c.task, refused.Text)
	return refused, nil
}

// connectionFailedAnswer records, for the lease attempt, that the node fails with the connection's failure once its turn
// ends, whatever the agent answers, and tells the agent so.
func connectionFailedAnswer(ctx context.Context, repo *repo_model.Repository, node *anorak_model.NodeTask, attemptID string, gen int64, f mcpFailure) (*agent.NodeToolAnswer, error) {
	task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, node.AgentTaskIndex)
	if err != nil {
		return nil, err
	}
	if has {
		if _, err := anorak_model.SetNodeTaskConnFailed(ctx, node.ID, task.ID, attemptID, gen, f.Text); err != nil {
			return nil, err
		}
	}
	return &agent.NodeToolAnswer{Refused: f.Text + "\nThe node fails whatever you answer now: stop, and end your turn without calling more tools."}, nil
}

// mcpArgumentsHash binds a write's key to its arguments, whatever their order or spacing.
func mcpArgumentsHash(args json.Value) (string, error) {
	canonical := slices.Clone(args)
	if err := canonical.Canonicalize(); err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

// callNodeMCPTool calls the tool once in a session of its own. Its answer, or why it failed, comes back masked.
func callNodeMCPTool(ctx context.Context, read ciFileReader, c *mcpCall, args json.Value) (toolCallResult, error) {
	ctx, cancel := context.WithTimeout(ctx, mcpLeaseTimeout)
	defer cancel()
	server, tool, _ := pipeline.SplitMCPToolName(c.tool.Name)
	conn, failure, err := dialMCP(ctx, read, c.run, c.task, server, c.actor)
	if err != nil {
		return toolCallResult{}, err
	}
	if failure.failed() {
		return toolCallResult{Refused: failure.Text, connection: failure.Connection}, nil
	}
	defer conn.cs.Close()
	result, err := conn.cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: rawJSON(args)})
	if err != nil {
		return toolCallResult{Refused: conn.mask(fmt.Sprintf("%s: the call failed: %s", c.tool.Name, mcpErrorText(err)))}, nil
	}
	return mcpAnswer(c.tool.Name, result, conn.mask), nil
}

// mcpAnswer is what the agent reads of a call's result: its text, and its structured content as JSON. The server's
// own error is the tool's error.
func mcpAnswer(name string, result *mcp.CallToolResult, mask func(string) string) toolCallResult {
	var texts []string
	for _, c := range result.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			texts = append(texts, t.Text)
		}
	}
	text := mask(strings.Join(texts, "\n\n"))
	if result.IsError {
		return toolCallResult{Refused: name + " failed: " + cmp.Or(text, "it gave no reason")}
	}
	out := map[string]string{"text": text}
	if result.StructuredContent != nil {
		if b, err := maskedJSON(result.StructuredContent, mask); err == nil {
			out["structured_content"] = string(b)
		}
	}
	return toolCallResult{Outputs: out}
}
