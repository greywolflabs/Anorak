// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestCheckLeaseTool: a runner tool's lease route follows the task's answer for the tool's group: Do it passes, Never
// refuses with the API's words, and Ask me passes once per card of that tool the driver allowed, the server-made card the
// call names and only for the request it pins; an older host's card without a seal passes nothing.
func TestCheckLeaseTool(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	index := f.create()
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentTurn)).Where(builder.Eq{"turn_id": lease.Turn}).Update(map[string]any{"mode": agent.PhaseBuild})
	require.NoError(t, err)
	check := func(ctx context.Context, tool string) error {
		t.Helper()
		d, err := leaseTurnDriver(f.ctx, runner, lease.Attempt, lease.Gen)
		require.NoError(t, err)
		return checkLeaseTool(ctx, d, lease.Attempt, tool)
	}
	run := json.Value(`{"ref":"refs/heads/main","ci_ref":"","expected_sha":"a","expected_ci_sha":"b","expected_version":1}`)
	card := func(tool string, decision agent.ApprovalDecision, sealed bool) string {
		t.Helper()
		id := newAgentID()
		r := agent.ApprovalRequested{RequestID: id, CallID: "c-" + id, Tool: tool, Summary: "Run pipeline #1 build", Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}}
		if sealed {
			c, err := canonicalLeaseRequest("POST", "/pipelines/1/runs", nil, run)
			require.NoError(t, err)
			r.Pin = c.pin(tool)
			r.Seal = cardSeal(lease.Attempt, tool, r.Summary, r.Pin, nil)
		}
		_, err := IngestAgentLease(f.ctx, runner, lease.Attempt, &agent.EventBatch{Gen: lease.Gen, Events: []agent.RunnerEvent{runnerEvent(agent.KindApprovalRequested, lease.Turn, r)}})
		require.NoError(t, err)
		f.must(index, AgentCommand{Op: OpAnswer, RequestID: id, Decision: decision})
		return id
	}
	named := func(id string, body json.Value) context.Context {
		return pinnedCall(f.ctx, t, id, "POST", "/pipelines/1/runs", body)
	}
	other := json.Value(`{"ref":"refs/heads/other","ci_ref":"","expected_sha":"a","expected_ci_sha":"b","expected_version":1}`)

	assertAgentErr(t, check(f.ctx, "run_pipeline"), "refused") // pipelines starts at Ask me, and no card was allowed
	legacy := card("run_pipeline", agent.AllowOnce, false)
	assert.ErrorIs(t, check(named(legacy, run), "run_pipeline"), errOlderHost, "an older host's card, which the server didn't make")
	assert.ErrorIs(t, check(f.ctx, "run_pipeline"), errOlderHost, "nor naming none")

	first := card("mcp__anorak__run_pipeline", agent.AllowOnce, true) // as Claude Code names it
	assertAgentErr(t, check(named(first, run), "update_pipeline"), "refused")
	assertAgentErr(t, check(named(newAgentID(), run), "run_pipeline"), "refused")
	assert.ErrorIs(t, check(named(first, other), "run_pipeline"), errCardMismatch)
	require.NoError(t, check(named(first, run), "run_pipeline"), "still unused for its own request")
	assertAgentErr(t, check(named(first, run), "run_pipeline"), "refused") // used up

	second := card("run_pipeline", agent.AllowOnce, true) // as Codex names it
	require.NoError(t, check(named(second, run), "run_pipeline"))
	denied := card("run_pipeline", agent.Deny, true)
	assertAgentErr(t, check(named(denied, run), "run_pipeline"), "refused")

	set := func(p agent.Permissions) {
		task := f.task(index)
		task.Permissions = p
		_, err := db.GetEngine(f.ctx).ID(task.ID).Cols("permissions").Update(task)
		require.NoError(t, err)
	}
	set(agent.Permissions{agent.GroupPipelines: agent.PermissionDo, agent.GroupDrive: agent.PermissionNever})
	require.NoError(t, check(f.ctx, "run_pipeline"), "Do it needs no card")
	require.NoError(t, check(f.ctx, "start_pipeline_change"), "everyday starts at Do it")
	err = check(f.ctx, "publish_artifact")
	var ae *AgentError
	require.ErrorAs(t, err, &ae)
	assert.Equal(t, []string{"refused", agent.GroupDrive, `"Drive and artifacts" is set to Never: agents don't do this for you.`}, []string{ae.Code, ae.Group, ae.Msg})
	_, err = AgentLeasePublishArtifact(f.ctx, runner, lease.Attempt, lease.Gen, AgentArtifactPublish{Name: "a.md"})
	assertAgentErr(t, err, "refused") // the route checks it
}
