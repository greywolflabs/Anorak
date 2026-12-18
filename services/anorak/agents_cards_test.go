// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// pinnedCall is ctx as the lease routes' middleware leaves it for a call naming the card id: its request pinned.
func pinnedCall(ctx context.Context, t *testing.T, id, method, path string, body json.Value) context.Context {
	t.Helper()
	pinned, _, _ := strings.Cut(path, "?")
	req, err := WithLeaseRequest(httptest.NewRequestWithContext(ctx, method, "/leases/a"+path, strings.NewReader(string(body))), pinned)
	require.NoError(t, err)
	return WithLeaseApproval(req.Context(), id)
}

// TestLeaseRequestPin: a card's pin is the request as the router reads it, whatever the host's spacing, key order,
// query order, gen or idempotency key, and changes with anything the route acts on.
func TestLeaseRequestPin(t *testing.T) {
	pin := func(method, path, query, body string) string {
		t.Helper()
		q, err := url.ParseQuery(query)
		require.NoError(t, err)
		c, err := canonicalLeaseRequest(method, path, q, json.Value(body))
		require.NoError(t, err)
		return c.pin("docs_delete")
	}
	want := pin("POST", "/docs/change", "", `{"op":"delete","path":"a.md","expect_revision":4}`)
	assert.Equal(t, want, pin("post", "/docs/change", "gen=3", `{ "expect_revision": 4, "path": "a.md", "op": "delete", "key": "k1" }`))
	for _, other := range []string{
		pin("POST", "/docs/change", "", `{"op":"delete","path":"b.md","expect_revision":4}`),
		pin("POST", "/docs/change", "", `{"op":"delete","path":"a.md","expect_revision":5}`),
		pin("POST", "/docs/change", "scope=mine", `{"op":"delete","path":"a.md","expect_revision":4}`),
		pin("POST", "/docs/change/", "", `{"op":"delete","path":"a.md","expect_revision":4}`),
		pin("POST", "/docs/a%2Fb", "", `{"op":"delete","path":"a.md","expect_revision":4}`),
		pin("POST", "/docs/a/b", "", `{"op":"delete","path":"a.md","expect_revision":4}`),
	} {
		assert.NotEqual(t, want, other)
	}
	assert.Equal(t, pin("PUT", "/docs/file", "path=a.md&sha256=ab&new=1", ""), pin("PUT", "/docs/file", "new=1&scope=&gen=9&sha256=ab&path=a.md", ""))
	assert.NotEqual(t, pin("PUT", "/docs/file", "path=a.md", ""), pin("PUT", "/docs/file", "path=a.md&path=b.md", ""))
}

// TestCardSeal: only the server's seal of a card's exact words and pin verifies, also for an ask_permission card that
// went through the host's JSON.
func TestCardSeal(t *testing.T) {
	pin := strings.Repeat("a", 64)
	r := agent.ApprovalRequested{Tool: "mcp__anorak__docs_delete", Summary: "Delete a.md", Pin: pin, Seal: cardSeal("att", "docs_delete", "Delete a.md", pin, nil, "")}
	assert.True(t, checkCardSeal("att", &r))
	for _, edit := range []func(*agent.ApprovalRequested){
		func(r *agent.ApprovalRequested) { r.Summary = "Delete b.md" },
		func(r *agent.ApprovalRequested) { r.Pin = strings.Repeat("b", 64) },
		func(r *agent.ApprovalRequested) { r.Tool = "docs_write" },
		func(r *agent.ApprovalRequested) { r.Summary, r.Pin = "Delete a.md\x00"+pin, "" },
	} {
		edited := r
		edit(&edited)
		assert.False(t, checkCardSeal("att", &edited))
	}
	assert.False(t, checkCardSeal("other", &r))

	card := agent.PermissionCard{Group: agent.GroupDelete, Sentence: "Delete repository tj/old", Undo: agent.UndoNo, Request: agent.PermissionRequest{Method: "DELETE", Path: "/api/v1/repos/tj/old", Body: json.Value(`{"b": 1, "a": [1, 2]}`)}}
	sealed := agent.ApprovalRequested{Tool: agent.ToolAskPermission, Summary: card.Sentence, Permission: &card, PermissionPin: pin, Seal: cardSeal("att", agent.ToolAskPermission, card.Sentence, pin, &card, "")}
	b, err := json.Marshal(sealed)
	require.NoError(t, err)
	var back agent.ApprovalRequested
	require.NoError(t, json.Unmarshal(b, &back))
	assert.True(t, checkCardSeal("att", &back))
	back.Permission.Touches = []string{"tj/new"}
	assert.False(t, checkCardSeal("att", &back))
}

// TestToolCardMakers: every runner tool that asks has a card the server makes, but those not built yet.
func TestToolCardMakers(t *testing.T) {
	for tool := range agent.ToolGroups {
		if tool != "create_issue" && tool != "set_steps" {
			assert.NotNil(t, cardMakers[tool], tool)
		}
	}
}

// TestPipelineCardPin: an allowed card of update_pipeline changes the pipeline it showed and no other, and stays unused
// when a call names another.
func TestPipelineCardPin(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.PipelineRepo), new(anorak_model.Trigger)))
	ciRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
	require.NoError(t, anorak_model.MarkPipelineRepo(f.ctx, ciRepo))
	var pipes []*anorak_model.Trigger
	for _, name := range []string{"build", "deploy"} {
		p := &anorak_model.Trigger{OwnerID: 2, RepoID: f.repo.ID, Name: name, CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefBranch, Stages: [][]string{{name + ".yaml"}}, Events: []*anorak_model.EventConfig{{Type: "push"}}, Enabled: true, CreatedBy: 2}
		require.NoError(t, anorak_model.InsertTrigger(f.ctx, p))
		pipes = append(pipes, p)
	}
	runner := fixtureRunner(t, f)
	index := f.create()
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentTurn)).Where(builder.Eq{"turn_id": lease.Turn}).Update(map[string]any{"mode": agent.PhaseBuild})
	require.NoError(t, err)
	card := func(id int64) *agent.ToolCard {
		t.Helper()
		c, err := AgentLeaseToolCard(f.ctx, runner, lease.Attempt, lease.Gen, agent.ToolCardAsk{Tool: "update_pipeline", Input: json.Value(fmt.Sprintf(`{"id":%d,"fields":{"enabled":false}}`, id))})
		require.NoError(t, err)
		return c
	}
	build, deploy := card(pipes[0].ID), card(pipes[1].ID)
	assert.Equal(t, fmt.Sprintf("Change pipeline #%d build: enabled true → false", pipes[0].ID), build.Summary)
	id := newAgentID()
	_, err = IngestAgentLease(f.ctx, runner, lease.Attempt, &agent.EventBatch{Gen: lease.Gen, Events: []agent.RunnerEvent{
		runnerEvent(agent.KindApprovalRequested, lease.Turn, agent.ApprovalRequested{RequestID: id, CallID: "c1", Tool: "update_pipeline", Summary: build.Summary, Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}, Pin: build.Pin, Seal: build.Seal}),
	}})
	require.NoError(t, err)
	f.must(index, AgentCommand{Op: OpAnswer, RequestID: id, Decision: agent.AllowOnce})
	update := func(c *agent.ToolCard, pipe int64) error {
		ctx := pinnedCall(f.ctx, t, id, c.Request.Method, c.Request.Path+"?expect="+c.Request.Query["expect"], c.Request.Body)
		version, err := strconv.ParseInt(c.Request.Query["expect"], 10, 64)
		require.NoError(t, err)
		_, err = AgentLeaseUpdatePipeline(ctx, runner, lease.Attempt, lease.Gen, pipe, map[string]json.Value{"enabled": json.Value("false")}, version)
		return err
	}
	assertAgentErr(t, update(deploy, pipes[1].ID), "refused")
	p, err := anorak_model.GetTrigger(f.ctx, f.repo.ID, pipes[1].ID)
	require.NoError(t, err)
	assert.True(t, p.Enabled, "the other pipeline is untouched")
	require.NoError(t, update(build, pipes[0].ID))
	p, err = anorak_model.GetTrigger(f.ctx, f.repo.ID, pipes[0].ID)
	require.NoError(t, err)
	assert.False(t, p.Enabled)
}

// TestRedactCard: a card's words are redacted before they're sealed, so the host's redaction, which has the same rules,
// leaves the sealed words as they are and the seal still verifies.
func TestRedactCard(t *testing.T) {
	token := "ghp_" + strings.Repeat("a1", 18)
	summary, _, err := redactCard(t.Context(), nil, "Run pipeline #1 build; params {\"token\":\""+token+"\"}", nil)
	require.NoError(t, err)
	assert.NotContains(t, summary, token)
	pin := strings.Repeat("a", 64)
	r := agent.ApprovalRequested{RequestID: "r", CallID: "c", Tool: "run_pipeline", Summary: summary, Options: []agent.ApprovalDecision{agent.AllowOnce}, Pin: pin, Seal: cardSeal("att", "run_pipeline", summary, pin, nil, "")}
	san, err := NewAgentSanitizer()
	require.NoError(t, err)
	b, err := json.Marshal(r)
	require.NoError(t, err)
	b, _, err = san.SanitizeData(b, true)
	require.NoError(t, err)
	var back agent.ApprovalRequested
	require.NoError(t, json.Unmarshal(b, &back))
	assert.Equal(t, r, back, "pin and seal are structural, and the words already redacted")
	assert.True(t, checkCardSeal("att", &back))
}
