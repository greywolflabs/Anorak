// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/util"
	actions_service "gitea.dev/services/actions"
)

// NodeRunJob is one job of a node in a run: one, or one per matrix combination.
type NodeRunJob struct {
	Name     string
	Status   string // as RunNodeStatuses: ok, fail, run, wait, skip or pend
	Duration time.Duration
}

// NodeRun is what a node page's Last run panel shows. Input, Output and Log are only filled with Actions read.
type NodeRun struct {
	Jobs    []NodeRunJob
	Input   string // JSON: github.sha and the needs' results and outputs, as Actions resolved them for the node
	Output  string // JSON: what the node passes on, a matrix merged and a workflow node's from its file's jobs, as Actions computes it
	Log     string // the last lines of its first job's log
	LogNote string // why there is no log

	Transcript []TranscriptRow // an agent node's task: its tool calls, its agent's messages and what it returned
	TaskLink   string          // that task's page
}

// TranscriptRow is one step of an agent node's task, as the node panel lists it.
type TranscriptRow struct {
	Kind string // tool, agent or returned
	Name string
	Text string
}

// maxTranscriptRows and maxTranscriptText keep the panel short; the task page has the rest.
const (
	maxTranscriptRows = 200
	maxTranscriptText = 400
)

// GetNodeRun reads one node of a pipeline file's Actions run. It returns nil when the node has no job in the run, as
// before Actions expands the caller. Job details are read only when readActions is set.
func GetNodeRun(ctx context.Context, actionRun *actions_model.ActionRun, nodeID string, readActions bool) (*NodeRun, error) {
	mine, err := nodeJobs(ctx, actionRun, nodeID)
	if err != nil {
		return nil, err
	}
	if len(mine) == 0 {
		return nil, nil //nolint:nilnil // no job for the node in this run
	}
	waiting := actionRun.IsAwaitingApproval()
	approvals, err := anorak_model.WaitingApprovalJobs(ctx, actionRun.ID)
	if err != nil {
		return nil, err
	}
	out := &NodeRun{}
	for _, j := range mine {
		s := jobNodeStatus(j, approvals)
		if s == "pend" && waiting {
			s = "wait"
		}
		out.Jobs = append(out.Jobs, NodeRunJob{Name: j.Name, Status: s, Duration: j.Duration()})
	}
	if !readActions {
		return out, nil
	}

	input := map[string]any{"github.sha": actionRun.CommitSHA}
	needs, err := actions_service.NeedsOfJob(ctx, mine[0])
	if err != nil {
		return nil, err
	}
	for id, need := range needs {
		input["needs."+id+".result"] = need.Result.String()
		for k, v := range need.Outputs {
			input["needs."+id+".outputs."+k] = v
		}
	}
	if out.Input, err = indentJSON(input); err != nil {
		return nil, err
	}
	outputs, err := actions_service.JobOutputs(ctx, mine)
	if err != nil {
		return nil, err
	}
	if out.Output, err = indentJSON(outputs); err != nil {
		return nil, err
	}
	if out.Log, out.LogNote, err = jobLogExcerpt(ctx, mine[0].TaskID); err != nil {
		return nil, err
	}
	return out, nodeTranscript(ctx, actionRun, mine[0].TaskID, out)
}

// nodeJobs are a node's jobs in the latest attempt of a pipeline file's Actions run: under the caller job that runs a
// called file, else top-level.
func nodeJobs(ctx context.Context, actionRun *actions_model.ActionRun, nodeID string) ([]*actions_model.ActionRunJob, error) {
	jobs, err := actions_model.GetLatestAttemptJobsByRun(ctx, actionRun)
	if err != nil {
		return nil, err
	}
	parent := int64(0)
	for _, j := range jobs {
		if j.ParentJobID == 0 && j.IsReusableCaller && j.JobID == pipelineCallerJob {
			parent = j.ID
		}
	}
	var mine []*actions_model.ActionRunJob
	for _, j := range jobs {
		if j.ParentJobID == parent && j.JobID == nodeID {
			mine = append(mine, j)
		}
	}
	return mine, nil
}

// nodeTranscript fills in the transcript of the agent node task the Actions task ran, if it ran one.
func nodeTranscript(ctx context.Context, actionRun *actions_model.ActionRun, taskID int64, out *NodeRun) error {
	if taskID == 0 {
		return nil
	}
	res, err := anorak_model.GetNodeTask(ctx, taskID)
	if err != nil || res == nil || res.AgentTaskIndex == 0 {
		return err
	}
	repo, err := repo_model.GetRepositoryByID(ctx, actionRun.RepoID)
	if err != nil {
		return err
	}
	task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, res.AgentTaskIndex)
	if err != nil || !has {
		return err
	}
	out.TaskLink = fmt.Sprintf("%s/agents/%d", repo.Link(), task.Index)
	engine := task.Engine
	if engine != "" {
		engine = strings.ToUpper(engine[:1]) + engine[1:]
	}
	for after := int64(0); ; {
		events, next, err := ListAgentEvents(ctx, repo, task.Index, after, 0)
		if err != nil {
			return err
		}
		for _, e := range events {
			if row, ok := transcriptRow(e, engine); ok {
				out.Transcript = append(out.Transcript, row)
			}
		}
		if len(out.Transcript) > maxTranscriptRows {
			out.Transcript = slices.Clone(out.Transcript[len(out.Transcript)-maxTranscriptRows:])
		}
		if next == 0 {
			return nil
		}
		after = next
	}
}

func transcriptRow(e agent.Envelope, engine string) (TranscriptRow, bool) {
	var row TranscriptRow
	switch e.Kind {
	case agent.KindToolCall:
		var d agent.ToolCall
		if json.Unmarshal(e.Data, &d) != nil {
			return row, false
		}
		row = TranscriptRow{Kind: "tool", Name: d.Tool, Text: d.Title}
	case agent.KindMessageAgent:
		var d agent.MessageAgent
		if json.Unmarshal(e.Data, &d) != nil {
			return row, false
		}
		row = TranscriptRow{Kind: "agent", Name: engine, Text: d.Text}
	case agent.KindNodeCompleted:
		var d agent.NodeCompleted
		if json.Unmarshal(e.Data, &d) != nil {
			return row, false
		}
		parts := make([]string, 0, len(d.Outputs))
		for _, k := range slices.Sorted(maps.Keys(d.Outputs)) {
			parts = append(parts, k+" = "+string(d.Outputs[k]))
		}
		row = TranscriptRow{Kind: "returned", Text: strings.Join(parts, ", ")}
	default:
		return row, false
	}
	row.Text = util.EllipsisDisplayString(row.Text, maxTranscriptText)
	return row, true
}

// indentJSON writes a node's values one per line, github.sha first and the rest sorted, so the panel reads the same every time.
func indentJSON[V any](m map[string]V) (string, error) {
	keys := slices.SortedFunc(maps.Keys(m), func(a, b string) int {
		return cmp.Or(-cmp.Compare(boolInt(a == "github.sha"), boolInt(b == "github.sha")), strings.Compare(a, b))
	})
	if len(keys) == 0 {
		return "{}", nil
	}
	var sb strings.Builder
	sb.WriteString("{\n")
	for i, k := range keys {
		kb, err := json.Marshal(k)
		if err != nil {
			return "", err
		}
		vb, err := json.Marshal(m[k])
		if err != nil {
			return "", err
		}
		sb.WriteString("  " + string(kb) + ": " + string(vb))
		if i < len(keys)-1 {
			sb.WriteString(",")
		}
		sb.WriteString("\n")
	}
	sb.WriteString("}")
	return sb.String(), nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
