// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"
	"os"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/memory"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentMemoryReview: a turn that did real work and saved nothing gets a review with its turn.completed ack, once,
// whose calls change its person's memory and note it in the chat until the host ends it; other turns get none.
func TestAgentMemoryReview(t *testing.T) {
	f := newAgentsFixture(t)
	ctx := f.ctx
	require.NoError(t, os.RemoveAll(gitrepo.RepoLocalPath(memory.StoreOf(f.user.ID))))
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.MemoryOp), new(anorak_model.MemoryReview), new(anorak_model.AgentInstance)))
	defer func() { require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentInstance))) }() // before t.Context ends
	require.NoError(t, anorak_model.SetAgentInstance(ctx, 0, f.user.ID, anorak_model.AgentPolicyWriters))
	runner := fixtureRunner(t, f)
	runner.Capabilities.Extensions = []string{agent.ExtensionMemoryReview}

	// turn runs a turn with tools Bash calls and the given memory call, and returns its task, attempt and review
	turn := func(tools int, memoryTool, memoryAction string) (int64, string, *agent.MemoryReview) {
		t.Helper()
		index := f.create()
		lease, err := DispatchAgentTurn(ctx, runner)
		require.NoError(t, err)
		require.NotNil(t, lease)
		require.Equal(t, index, lease.Task)
		var events []agent.RunnerEvent
		for i := range tools {
			events = append(events, runnerEvent(agent.KindToolCall, lease.Turn, agent.ToolCall{CallID: fmt.Sprint("c", i), Tool: "Bash", Title: "ls"}))
		}
		if memoryAction != "" {
			events = append(events, runnerEvent(agent.KindToolCall, lease.Turn, agent.ToolCall{CallID: "m", Tool: memoryTool, Title: "memory", Input: []byte(`{"action":"` + memoryAction + `","note":"user"}`)}))
		}
		batch := &agent.EventBatch{Gen: lease.Gen, Events: append(events, runnerEvent(agent.KindTurnCompleted, lease.Turn, agent.TurnCompleted{}))}
		_, err = IngestAgentLease(ctx, runner, lease.Attempt, batch)
		require.NoError(t, err)
		review := AgentMemoryReview(ctx, runner, lease.Attempt, batch)
		if review != nil {
			assert.Equal(t, review, AgentMemoryReview(ctx, runner, lease.Attempt, batch), "a retried ack gets the same grant")
		}
		return index, lease.Attempt, review
	}

	index, attempt, review := turn(5, agent.MCPMemoryTool, "read")
	require.NotNil(t, review)
	assert.Equal(t, "claude-sonnet-5-5", review.Model)
	assert.Equal(t, "medium", review.Effort)
	assert.Greater(t, review.ExpiresAt, time.Now().UnixMilli())

	snapshot, err := AgentReviewMemory(ctx, runner, attempt)
	require.NoError(t, err)
	assert.Len(t, snapshot.Notes, 3)
	page, err := AgentReviewConversation(ctx, runner, attempt, 0, 0)
	require.NoError(t, err)
	var kinds []agent.Kind
	for _, e := range page.Events {
		kinds = append(kinds, e.Kind)
	}
	assert.Contains(t, kinds, agent.KindToolCall)
	assert.Contains(t, kinds, agent.KindTurnCompleted)
	assert.Equal(t, agent.KindTaskCreated, kinds[0], "what started the turn")
	assert.NotContains(t, kinds, agent.KindComment)

	_, err = AgentReviewMemoryCall(ctx, runner, attempt, &agent.MemoryRequest{Action: "add", Note: "user", Content: "x"})
	assertAgentErr(t, err, "invalid") // a change needs a key
	add := &agent.MemoryRequest{Key: "r1", Action: "add", Note: "user", Content: "Prefers small PRs."}
	answer, err := AgentReviewMemoryCall(ctx, runner, attempt, add)
	require.NoError(t, err)
	assert.True(t, answer.Changed)
	store := memory.StoreOf(f.user.ID)
	added, err := memory.Head(ctx, store)
	require.NoError(t, err)
	_, err = AgentReviewMemoryCall(ctx, runner, attempt, &agent.MemoryRequest{Key: "r2", Action: "replace", Note: "user", Content: "Prefers small, focused PRs.", OldText: "small PRs"})
	require.NoError(t, err)
	replaced, err := memory.Head(ctx, store)
	require.NoError(t, err)
	_, err = AgentReviewMemoryCall(ctx, runner, attempt, add)
	require.NoError(t, err, "a retry after a later save")
	task := f.task(index)
	reviewed := func(events []agent.Envelope) (out []agent.MemoryReviewed) {
		for _, e := range events {
			if e.Kind == agent.KindMemoryReviewed {
				var d agent.MemoryReviewed
				require.NoError(t, json.Unmarshal(e.Data, &d))
				out = append(out, d)
			}
		}
		return out
	}
	events, _, err := listAgentEventsUntil(ctx, f.resolved(), task, 0, task.HeadSeq, 0)
	require.NoError(t, err)
	assert.Equal(t, []agent.MemoryReviewed{{Note: "user", Action: "add"}, {Note: "user", Action: "replace"}}, reviewed(events), "the journal keeps the changes without the entries")
	require.NoError(t, MemoryHider{repoID: f.repo.ID, userID: f.user.ID}.Events(ctx, events))
	assert.Equal(t, []agent.MemoryReviewed{
		{Note: "user", Action: "add", Entry: "Prefers small PRs.", Commit: added},
		{Note: "user", Action: "replace", Entry: "Prefers small, focused PRs.", Match: "small PRs", Commit: replaced},
	}, reviewed(events), "once each, whatever the retries, and whole for the owner, with the change's commit")
	assert.Equal(t, agent.StatusIdle, task.Status, "it changes no status")

	other := *runner
	other.ID = 99
	_, err = AgentReviewMemory(ctx, &other, attempt)
	assertAgentErr(t, err, "fenced")
	_, err = AgentReviewConversation(ctx, &other, attempt, 0, 0)
	assertAgentErr(t, err, "fenced")
	assertAgentErr(t, EndAgentReview(ctx, &other, attempt), "fenced")
	require.NoError(t, EndAgentReview(ctx, runner, attempt))
	_, err = AgentReviewMemoryCall(ctx, runner, attempt, &agent.MemoryRequest{Action: "read", Note: "user"})
	assertAgentErr(t, err, "fenced")
	assert.Nil(t, AgentMemoryReview(ctx, runner, attempt, &agent.EventBatch{Events: []agent.RunnerEvent{{Kind: agent.KindTurnCompleted}}}), "an ended review isn't granted again")

	_, _, review = turn(4, "", "")
	assert.Nil(t, review, "too few tools")
	_, _, review = turn(6, agent.MemoryTool, "add")
	assert.Nil(t, review, "it saved")
	require.NoError(t, SetMemoryReviewSettings(ctx, f.user.ID, &MemoryReviewSettings{On: true, Models: map[string]MemoryReviewModel{"claude": {Model: "claude-haiku-5-5"}}}))
	_, _, review = turn(5, "", "")
	require.NotNil(t, review)
	assert.Equal(t, &agent.MemoryReview{Model: "claude-haiku-5-5", ExpiresAt: review.ExpiresAt}, review, "the owner's model")
	require.NoError(t, SetMemoryReviewSettings(ctx, f.user.ID, &MemoryReviewSettings{On: false}))
	_, _, review = turn(5, "", "")
	assert.Nil(t, review, "reviews off")
	require.NoError(t, SetMemoryReviewSettings(ctx, f.user.ID, &MemoryReviewSettings{On: true}))
	_, attempt, review = turn(5, "", "")
	require.NotNil(t, review)
	_, err = db.GetEngine(ctx).Where("attempt_id = ?", attempt).Cols("expires_at").Update(&anorak_model.MemoryReview{ExpiresAt: 1})
	require.NoError(t, err)
	_, err = AgentReviewMemory(ctx, runner, attempt)
	assertAgentErr(t, err, "fenced") // expired
	assert.Nil(t, AgentMemoryReview(ctx, runner, attempt, &agent.EventBatch{Events: []agent.RunnerEvent{{Kind: agent.KindTurnCompleted}}}))
	require.NoError(t, anorak_model.SetAgentInstance(ctx, f.user.ID, 4, anorak_model.AgentPolicyWriters))
	_, attempt, review = turn(5, "", "")
	require.NotNil(t, review, "a turn of someone other than the instance owner, on their own settings")
	grant, has, err := anorak_model.GetMemoryReview(ctx, attempt)
	require.NoError(t, err)
	require.True(t, has)
	assert.Equal(t, f.user.ID, grant.UserID)
	require.NoError(t, anorak_model.SetAgentInstance(ctx, 4, f.user.ID, anorak_model.AgentPolicyWriters))
	runner.Capabilities.Extensions = nil
	_, _, review = turn(5, "", "")
	assert.Nil(t, review, "a host that doesn't review")

	assertAgentErr(t, SetMemoryReviewSettings(ctx, f.user.ID, &MemoryReviewSettings{Models: map[string]MemoryReviewModel{"gemini": {Model: "x"}}}), "invalid")
	assertAgentErr(t, SetMemoryReviewSettings(ctx, f.user.ID, &MemoryReviewSettings{Models: map[string]MemoryReviewModel{"codex": {Model: "a b"}}}), "invalid")
}
