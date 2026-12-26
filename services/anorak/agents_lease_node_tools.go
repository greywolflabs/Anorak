// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
)

// An agent node's tools of the Anorak tool set: its host sends
// each call here, which runs the tool nodes' implementation as the node's person on the run's code repo.

var (
	errNodeStarting      = agentErr(http.StatusServiceUnavailable, "busy", "the node is still starting: try again")
	errNodeEnded         = agentErr(http.StatusConflict, "ended", "the node has ended")
	errNodeToolKeyReused = agentErr(http.StatusUnprocessableEntity, "invalid", "this call's key was given for another call")
)

// nodeToolSpecs describe the tool set's and MCP tools a node lists, for its host to offer the engine; the pipeline reads
// come from the host's pipeline tools.
func nodeToolSpecs(node *agent.NodeTurn) []agent.NodeToolSpec {
	if node == nil {
		return nil
	}
	var specs []agent.NodeToolSpec
	for _, name := range node.Tools {
		spec, ok := pipeline.LookupTool(name)
		if !ok || !spec.Implemented || slices.Contains(agent.PipelineNodeTools, name) {
			continue
		}
		desc := spec.Description + " in this repository, as the person the node runs as and with their permissions; what they may not do comes back as this tool's error."
		if spec.Write {
			desc += " Each call writes once: call it again only to write again."
		}
		specs = append(specs, agent.NodeToolSpec{Name: spec.Name, Description: desc, InputSchema: toolInputSchema(spec), Write: spec.Write})
	}
	for _, t := range node.MCPTools {
		if slices.Contains(node.Tools, t.Name) {
			specs = append(specs, nodeMCPToolSpec(t))
		}
	}
	return specs
}

// toolInputSchema is the JSON Schema of a tool's fields: an agent gives numbers, booleans and lists as JSON.
func toolInputSchema(spec pipeline.ToolSpec) json.Value {
	props := make(map[string]any, len(spec.Fields))
	required := []string{}
	for _, f := range spec.Fields {
		p := map[string]any{"type": "string"}
		switch f.Type {
		case pipeline.InputNumber:
			p = map[string]any{"type": "integer", "minimum": 1}
		case pipeline.InputBoolean:
			p = map[string]any{"type": "boolean"}
		case pipeline.InputList:
			p = map[string]any{"type": "array", "items": map[string]any{"type": "string", "pattern": "^[^,]+$"}}
		case pipeline.InputChoice:
			p["enum"] = f.Choices
		}
		if f.Description != "" {
			p["description"] = f.Description
		}
		props[f.Name] = p
		if f.Required {
			required = append(required, f.Name)
		}
	}
	b, _ := json.Marshal(map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false})
	return b
}

// nodeToolFields reads an agent's input as a tool node's with: would give it, then checks it as for a tool node.
func nodeToolFields(spec pipeline.ToolSpec, input json.Value) (map[string]string, error) {
	var in map[string]any
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, errors.New("give the fields as a JSON object")
	}
	with := make(map[string]string, len(in))
	for k, v := range in {
		f, ok := spec.Field(k)
		if !ok {
			return nil, fmt.Errorf("%s isn't a field of %s", k, spec.Name)
		}
		if v == nil {
			continue
		}
		s, err := fieldText(f, v)
		if err != nil {
			return nil, fmt.Errorf("%s %w", k, err)
		}
		with[k] = s
	}
	return readToolFields(spec, with)
}

func fieldText(f pipeline.ToolField, v any) (string, error) {
	switch f.Type {
	case pipeline.InputNumber:
		if n, ok := v.(float64); ok && n == math.Trunc(n) && n >= 1 && n <= math.MaxInt32 {
			return strconv.FormatInt(int64(n), 10), nil
		}
		return "", errors.New("must be a whole number from 1")
	case pipeline.InputBoolean:
		if b, ok := v.(bool); ok {
			return strconv.FormatBool(b), nil
		}
		return "", errors.New("must be true or false")
	case pipeline.InputList:
		items, ok := v.([]any)
		names := make([]string, 0, len(items))
		for _, item := range items {
			s, isText := item.(string)
			if !isText || strings.TrimSpace(s) == "" || strings.Contains(s, ",") {
				ok = false
				break
			}
			names = append(names, strings.TrimSpace(s))
		}
		if !ok {
			return "", errors.New("must be a list of names, none with a comma")
		}
		return strings.Join(names, ", "), nil
	}
	if s, ok := v.(string); ok {
		return s, nil
	}
	return "", errors.New("must be a string")
}

// fieldsHash binds a call's key to its fields, and finds the call an earlier attempt made with the same.
func fieldsHash(fields map[string]string) string {
	b, _ := json.MarshalDeterministic(fields) // sorted by name
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// leaseNodeTool is the call of tool name by the attempt's node turn, checked: the attempt holds the lease, its node
// lists the tool, the node still runs, and its person may still sign in. What the tool needs, it checks itself.
func leaseNodeTool(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, name string) (*toolCall, *anorak_model.NodeTask, error) {
	repo, task, turn, err := leaseCurrentTurn(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, nil, err
	}
	if turn.Mode != agent.PhaseNode || turn.Node == nil || task.NodeRunID == 0 {
		return nil, nil, agentErr(http.StatusForbidden, "refused", "only a pipeline's agent node calls these tools")
	}
	mcpTool := nodeMCPTool(turn.Node, name)
	spec, ok := pipeline.LookupTool(name)
	_, built := sharedTools[name]
	switch {
	case mcpTool != nil:
		spec = pipeline.ToolSpec{Name: mcpTool.Name, Write: mcpTool.Write}
	case !ok || !built || !spec.Implemented || slices.Contains(agent.PipelineNodeTools, name) || !slices.Contains(turn.Node.Tools, name):
		return nil, nil, agentErr(http.StatusForbidden, "refused", "the node doesn't list the tool %s", name)
	}
	node, err := anorak_model.GetNodeTaskByAgentTask(ctx, repo.ID, task.Index)
	switch {
	case err != nil:
		return nil, nil, err
	case node == nil:
		return nil, nil, errNodeStarting // its executor stores the task right after creating it
	case node.Done || node.ActorID != task.DriverID:
		return nil, nil, errNodeEnded
	}
	actionsTask, err := actions_model.GetTaskByID(ctx, node.ActionsTaskID)
	if err != nil {
		return nil, nil, err
	}
	if actionsTask.Status.IsDone() {
		return nil, nil, errNodeEnded
	}
	actor, err := user_model.GetUserByID(ctx, node.ActorID)
	if user_model.IsErrUserNotExist(err) {
		return nil, nil, errNodeEnded
	} else if err != nil {
		return nil, nil, err
	}
	if err := CheckToolActor(actor); err != nil {
		return nil, nil, agentErr(http.StatusForbidden, "refused", "%s", err.Error())
	}
	run, err := actions_model.GetRunByRepoAndID(ctx, repo.ID, task.NodeRunID)
	if err != nil {
		return nil, nil, err
	}
	runID, err := anorakRunOf(ctx, run.ID)
	if err != nil {
		return nil, nil, err
	}
	c := &toolCall{spec: spec, actor: actor, repo: repo, runPR: runPullRequest(run), runID: runID, run: run}
	if mcpTool != nil {
		if err := actionsTask.LoadAttributes(ctx); err != nil {
			return nil, nil, err
		}
		c.mcp = &mcpCall{tool: mcpTool, run: run, task: actionsTask, actor: actor}
	}
	return c, node, nil
}

// AgentLeaseNodeTool answers one call of a node turn's Anorak tool, as the node's person on the run's code repo. A
// write is reserved under the call's key first, one call of the node at a time: a retry of the key, or the same call
// again after its host restarted, answers what was written instead of writing twice.
func AgentLeaseNodeTool(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, name string, call *agent.NodeToolCall) (*agent.NodeToolAnswer, error) {
	c, node, err := leaseNodeTool(ctx, runner, attemptID, gen, name)
	if err != nil {
		return nil, err
	}
	switch {
	case c.mcp != nil && c.mcp.tool.Program != nil:
		return leaseProgramTool(ctx, runner, attemptID, gen, name, c, node, call)
	case call.Step != "":
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "only a program server's tool is called in steps")
	case c.mcp != nil:
		return leaseNodeMCPTool(ctx, runner, attemptID, gen, name, c, node, call)
	}
	fields, err := nodeToolFields(c.spec, call.Input)
	if err != nil {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%v", err)
	}
	impl := sharedTools[name]
	if !c.spec.Write {
		c.fields = fields
		return nodeToolAnswer(answerRead(ctx, c, impl))
	}
	if call.Key == "" || len(call.Key) > agent.MaxNodeToolKey {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "a write needs a key of 1 to %d characters", agent.MaxNodeToolKey)
	}
	release, err := globallock.Lock(ctx, fmt.Sprintf("anorak_node_tool_%d", node.ActionsTaskID))
	if err != nil {
		return nil, err
	}
	defer release()
	if c, node, err = leaseNodeTool(ctx, runner, attemptID, gen, name); err != nil { // its lease may have moved while it waited
		return nil, err
	}
	c.fields = fields
	hash := fieldsHash(fields)
	res, fresh, err := nodeToolReservation(ctx, c, node, call.Key, attemptID, hash)
	if err != nil {
		return nil, err
	}
	if res.Done {
		return nodeToolAnswer(storedResult(res), nil)
	}
	c.res = res
	return nodeToolAnswer(writeOnce(ctx, c, impl, fresh))
}

// nodeToolReservation is the call's reservation: the key's, else the same call an earlier attempt of the turn made,
// adopted, else a new one; fresh when new.
func nodeToolReservation(ctx context.Context, c *toolCall, node *anorak_model.NodeTask, key, attemptID, hash string) (*anorak_model.NodeToolCall, bool, error) {
	res, err := anorak_model.GetNodeToolCallByKey(ctx, node.ActionsTaskID, key)
	if err != nil {
		return nil, false, err
	}
	if res != nil {
		if res.Tool != c.spec.Name || res.InputHash != hash || res.ActorID != c.actor.ID {
			return nil, false, errNodeToolKeyReused
		}
		return res, false, nil
	}
	if res, err = anorak_model.FindNodeToolCallOfEarlierAttempt(ctx, node.ActionsTaskID, c.actor.ID, c.spec.Name, hash, attemptID); err != nil {
		return nil, false, err
	}
	if res != nil {
		return res, false, anorak_model.AdoptNodeToolCall(ctx, res, key, attemptID)
	}
	res, err = anorak_model.ReserveNodeToolCall(ctx, &anorak_model.NodeToolCall{
		ActionsTaskID: node.ActionsTaskID, CallKey: key, Attempt: attemptID, InputHash: hash,
		RepoID: c.repo.ID, ActorID: c.actor.ID, Tool: c.spec.Name, RunID: c.runID,
	})
	return res, true, err
}

func nodeToolAnswer(r toolCallResult, err error) (*agent.NodeToolAnswer, error) {
	if err != nil {
		return nil, err
	}
	return &agent.NodeToolAnswer{Outputs: r.Outputs, Refused: r.Refused}, nil
}
