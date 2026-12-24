// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The task page's suggestedReplies (web_src/js/features/agents/chat-model.test.ts) runs the same vectors.
func TestInboxFoldMatchesTaskPage(t *testing.T) {
	b, err := os.ReadFile("../../web_src/js/features/agents/suggested-replies.vectors.json")
	require.NoError(t, err)
	var vectors []struct {
		Name   string `json:"name"`
		Events []struct {
			Kind agent.Kind `json:"kind"`
			Seq  int64      `json:"seq"`
			Data json.Value `json:"data"`
		} `json:"events"`
		Want struct {
			Seq     int64    `json:"seq"`
			Replies []string `json:"replies"`
		} `json:"want"`
	}
	require.NoError(t, json.Unmarshal(b, &vectors))
	for _, v := range vectors {
		t.Run(v.Name, func(t *testing.T) {
			task := &anorak_model.AgentTask{}
			for _, e := range v.Events {
				applyInboxEvent(task, &agent.Envelope{Kind: e.Kind, Seq: e.Seq, Data: e.Data})
			}
			seq, replies := int64(0), []string{}
			if task.RepliesLive {
				seq, replies = task.RepliesSeq, task.Replies
			}
			assert.Equal(t, v.Want.Seq, seq)
			assert.Equal(t, append([]string{}, v.Want.Replies...), append([]string{}, replies...))
		})
	}
}

func TestInboxFoldTexts(t *testing.T) {
	task := &anorak_model.AgentTask{}
	apply := func(kind agent.Kind, data any) {
		b, _ := json.Marshal(data)
		applyInboxEvent(task, &agent.Envelope{Kind: kind, Data: b})
	}
	apply(agent.KindTaskCreated, map[string]any{"text": "go", "mode": "build"})
	assert.Equal(t, agent.PhaseBuild, task.AskedMode)
	apply(agent.KindMessageUser, map[string]any{"text": "?"})
	assert.Equal(t, agent.PhasePlan, task.AskedMode, "a message naming no mode plans")
	apply(agent.KindPlanApproved, map[string]any{"number": 1})
	assert.Equal(t, agent.PhaseBuild, task.AskedMode)

	apply(agent.KindMessageAgent, agent.MessageAgent{Text: "## Done\n\n  All   tests pass."})
	assert.Equal(t, "Done", task.LastAgentText, "its first line, markdown dropped")
	apply(agent.KindMessageAgent, agent.MessageAgent{Text: "[anorak: omitted 9000 bytes]"})
	assert.Equal(t, "Done", task.LastAgentText, "an omitted text keeps the last one")
	apply(agent.KindMessageAgent, agent.MessageAgent{Text: strings.Repeat("é ", 100)})
	assert.LessOrEqual(t, utf8.RuneCountInString(task.LastAgentText), 81)
	apply(agent.KindTurnStarted, agent.TurnStarted{Mode: agent.PhaseReview})
	apply(agent.KindMessageAgent, agent.MessageAgent{Text: "LGTM"})
	assert.NotEqual(t, "LGTM", task.LastAgentText, "a reviewer's message isn't the task's")
	apply(agent.KindTurnStarted, agent.TurnStarted{Mode: agent.PhaseBuild, Fix: &agent.ReviewFix{Round: 1}})
	apply(agent.KindMessageAgent, agent.MessageAgent{Text: "Fixed the findings"})
	assert.Equal(t, "Fixed the findings", task.LastAgentText, "a fix turn's is")

	apply(agent.KindTurnStarted, agent.TurnStarted{Mode: agent.PhaseBuild})
	apply(agent.KindToolCall, agent.ToolCall{CallID: "1", Tool: "Bash", Title: "make test"})
	assert.Equal(t, "make test", task.Activity)
	apply(agent.KindToolCall, agent.ToolCall{CallID: "2", Tool: "mcp__anorak__close_task"})
	apply(agent.KindToolCall, agent.ToolCall{CallID: "3", Tool: "set_headline"})
	apply(agent.KindToolCall, agent.ToolCall{CallID: "4", Tool: "mcp__anorak__set_headline"})
	assert.Equal(t, "make test", task.Activity, "Anorak's own tools aren't activity")
	apply(agent.KindToolCall, map[string]any{"tool": 7})
	assert.Equal(t, "make test", task.Activity, "an unreadable call is skipped")
	apply(agent.KindTurnCompleted, agent.TurnCompleted{})
	assert.Empty(t, task.Activity)
}

// TestInboxHeadline: the row's line belongs to the latest main or fix turn, outlives the review after it, and goes with
// anything that makes it stale.
func TestInboxHeadline(t *testing.T) {
	task := &anorak_model.AgentTask{}
	apply := func(kind agent.Kind, data any) {
		b, _ := json.Marshal(data)
		applyInboxEvent(task, &agent.Envelope{Kind: kind, Data: b})
	}
	line := func() string { return task.Headline + "|" + task.LastAgentText }
	turn := func(mode agent.Phase, fix bool, said, headline string) {
		start := agent.TurnStarted{Mode: mode}
		if fix {
			start.Fix = &agent.ReviewFix{Round: 1}
		}
		apply(agent.KindTurnStarted, start)
		if said != "" {
			apply(agent.KindMessageAgent, agent.MessageAgent{Text: said})
		}
		apply(agent.KindTurnCompleted, agent.TurnCompleted{Headline: headline})
	}
	turn(agent.PhaseBuild, false, "Added the triggers.", "Asks: run the nightly build on tags too?")
	assert.Equal(t, "Asks: run the nightly build on tags too?|Added the triggers.", line())
	apply(agent.KindTurnStarted, agent.TurnStarted{Mode: agent.PhaseReview})
	apply(agent.KindAttemptStarted, agent.AttemptStarted{Gen: 2})
	apply(agent.KindMessageAgent, agent.MessageAgent{Text: "Two findings."})
	apply(agent.KindTurnCompleted, agent.TurnCompleted{Headline: "ignored"})
	assert.Equal(t, "Asks: run the nightly build on tags too?|Added the triggers.", line(), "a review keeps it, its own lease included")
	apply(agent.KindTurnStarted, agent.TurnStarted{Mode: agent.PhaseReview})
	apply(agent.KindTurnFailed, agent.TurnFailed{Reason: "engine_failed"})
	assert.Equal(t, "Asks: run the nightly build on tags too?|Added the triggers.", line(), "and its failure")
	turn(agent.PhaseBuild, true, "", "")
	assert.Equal(t, "|", line(), "a fix turn that sends none clears it")
	turn(agent.PhaseBuild, true, "Fixed both.", "Fixed both findings; waiting for your review")
	assert.Equal(t, "Fixed both findings; waiting for your review|Fixed both.", line())
	apply(agent.KindTurnStarted, agent.TurnStarted{Mode: agent.PhaseBuild})
	assert.Equal(t, "|", line(), "a running turn has none yet")

	for _, kind := range []agent.Kind{agent.KindMessageUser, agent.KindPlanApproved, agent.KindTaskTakeover, agent.KindTaskStopped, agent.KindTaskClosed, agent.KindAttemptStarted, agent.KindTurnFailed} {
		task.Headline, task.LastAgentText = "x", "y"
		apply(kind, map[string]any{})
		assert.Equal(t, "|", line(), "%s clears it", kind)
	}
	turn(agent.PhaseBuild, false, "Done\u202e here.", "  Asks:\u202e tags \n too? ")
	assert.Equal(t, "Asks: tags too?|Done here.", line(), "both cleaned")
}

func TestInboxFoldSeqStaysBehind(t *testing.T) {
	task := &anorak_model.AgentTask{FoldSeq: 3, HeadSeq: 7} // an older process projected 4-7
	applyInboxEvent(task, &agent.Envelope{Kind: agent.KindComment, Seq: 8})
	assert.EqualValues(t, 3, task.FoldSeq, "behind until the backfill replays it")
	caught := &anorak_model.AgentTask{FoldSeq: 7, HeadSeq: 7}
	applyInboxEvent(caught, &agent.Envelope{Kind: agent.KindComment, Seq: 8})
	assert.EqualValues(t, 8, caught.FoldSeq)
}

func TestInboxFoldNotice(t *testing.T) {
	task := &anorak_model.AgentTask{DriverID: 2}
	seq := int64(0)
	apply := func(kind agent.Kind, actor agent.Actor) int64 {
		seq++
		applyInboxEvent(task, &agent.Envelope{Kind: kind, Seq: seq, Actor: actor})
		return task.NoticeSeq
	}
	driver, other, runner := agent.Actor{Type: agent.ActorUser, UserID: 2}, agent.Actor{Type: agent.ActorUser, UserID: 3}, agent.Actor{Type: agent.ActorRunner, RunnerID: 1}
	assert.Zero(t, apply(agent.KindTaskCreated, driver))
	assert.Zero(t, apply(agent.KindMessageAgent, runner), "what streams during a turn waits for its end")
	assert.EqualValues(t, 3, apply(agent.KindTurnCompleted, runner))
	assert.EqualValues(t, 3, apply(agent.KindMessageUser, driver), "the driver's own message")
	assert.EqualValues(t, 3, apply(agent.KindPlanRevised, driver), "and their own plan edit")
	assert.EqualValues(t, 6, apply(agent.KindComment, other), "someone else's comment")
	assert.EqualValues(t, 7, apply(agent.KindTurnFailed, runner))
	assert.EqualValues(t, 7, apply(agent.KindToolCall, runner))
	assert.EqualValues(t, 7, apply(agent.KindPROpened, driver))
	assert.EqualValues(t, 10, apply(agent.KindPROpened, other))

	stop := func(actor agent.Actor, reason string) int64 {
		seq++
		data, _ := json.Marshal(agent.TaskStopped{Reason: reason})
		applyInboxEvent(task, &agent.Envelope{Kind: agent.KindTaskStopped, Seq: seq, Actor: actor, Data: data})
		return task.NoticeSeq
	}
	system := agent.Actor{Type: agent.ActorSystem}
	assert.EqualValues(t, 10, stop(system, "archived"), "an archive's stop follows the person's action")
	assert.EqualValues(t, 10, stop(driver, "driver"))
	assert.EqualValues(t, 13, stop(system, anorak_model.StopAccessRevoked), "the server tells the driver something")
	assert.EqualValues(t, 14, stop(other, "admin"))
	assert.EqualValues(t, 14, apply(agent.KindTaskClosed, system), "the server's close follows a merge or a counted turn")
	assert.Zero(t, apply(agent.KindTaskTakeover, other), "the new driver starts from what they saw")

	unreadSince = time.Now()
	t.Cleanup(func() { unreadSince = time.Time{} })
	assert.Zero(t, apply(agent.KindTurnCompleted, runner), "from before unread marks began: a rebuild or the backfill never brings it back")
}

func TestInboxFoldFailReason(t *testing.T) {
	task := &anorak_model.AgentTask{Status: agent.StatusRunning}
	apply := func(kind agent.Kind, data any) {
		t.Helper()
		b, _ := json.Marshal(data)
		require.NoError(t, applyEventState(task, &agent.Envelope{Kind: kind, Data: b}))
	}
	apply(agent.KindTurnFailed, agent.TurnFailed{Reason: "login_required"})
	assert.Equal(t, agent.StatusFailed, task.Status)
	assert.Equal(t, "login_required", task.FailReason)
	apply(agent.KindMessageUser, agent.MessageUser{Text: "again", Mode: agent.PhaseBuild})
	assert.Empty(t, task.FailReason, "leaving failed clears it")

	task.Status = agent.StatusRunning
	apply(agent.KindLeaseLost, agent.LeaseLost{Losses: agent.MaxLeaseLosses})
	assert.Equal(t, agent.StatusFailed, task.Status)
	assert.Equal(t, "lease_lost", task.FailReason)
}

func TestInboxFoldProjectsAndBackfills(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	turn := f.task(index).TurnID
	attempt, gen := f.lease(index)
	_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{
		runnerEvent(agent.KindToolCall, turn, agent.ToolCall{CallID: "c1", Tool: "Read", Title: "Read go.mod"}),
		runnerEvent(agent.KindMessageAgent, turn, agent.MessageAgent{Text: "Should the nightly one also run on tags?"}),
		runnerEvent(agent.KindToolCall, turn, agent.ToolCall{CallID: "c2", Tool: "mcp__anorak__suggest_replies", Input: json.Value(`{"replies":["Yes, tags too","No"]}`)}),
		runnerEvent(agent.KindTurnCompleted, turn, agent.TurnCompleted{Headline: "Asks: run the nightly one on tags too?"}),
	})
	require.NoError(t, err)

	check := func(task *anorak_model.AgentTask) {
		t.Helper()
		assert.Equal(t, inboxFoldVersion, task.FoldVersion)
		assert.Equal(t, agent.StatusIdle, task.Status)
		assert.True(t, task.RepliesLive)
		assert.Equal(t, []string{"Yes, tags too", "No"}, task.Replies)
		assert.Equal(t, task.HeadSeq-1, task.RepliesSeq, "the call just before turn.completed")
		assert.Equal(t, "Asks: run the nightly one on tags too?", task.Headline)
		assert.Equal(t, "Should the nightly one also run on tags?", task.LastAgentText)
		assert.Equal(t, agent.PhasePlan, task.AskedMode)
		assert.Empty(t, task.Activity)
		assert.NotZero(t, task.StatusSince)
		assert.NotZero(t, task.TurnStartedUnix)
	}
	projected := f.task(index)
	check(projected)
	assert.Equal(t, projected.HeadSeq, projected.NoticeSeq, "the turn's end marks it unread for its driver")

	done := f.create()
	f.must(done, AgentCommand{Op: OpStop})
	f.must(done, AgentCommand{Op: OpClose})
	for _, id := range []int64{projected.ID, f.task(done).ID} {
		_, err = db.GetEngine(f.ctx).ID(id).Cols(inboxCols...).Update(&anorak_model.AgentTask{})
		require.NoError(t, err, "rows from before the inbox fold")
	}
	unreadSince = time.Now().Add(time.Hour) // the tasks changed before unread marks began
	t.Cleanup(func() { unreadSince = time.Time{} })
	inboxBackfillCursor.Store(0)
	require.NoError(t, BackfillAgentInbox(f.ctx))
	backfilled := f.task(index)
	check(backfilled)
	assert.Equal(t, projected.StatusSince, backfilled.StatusSince)
	assert.Zero(t, backfilled.NoticeSeq, "its turn came before unread marks began")
	assert.Zero(t, f.task(done).FoldVersion, "a completed task waits until it is reopened")

	unreadSince = time.Time{} // an older process completed it after they began
	inboxBackfillCursor.Store(0)
	require.NoError(t, BackfillAgentInbox(f.ctx))
	assert.Equal(t, inboxFoldVersion, f.task(done).FoldVersion, "so it may hold a mark the older process missed")
}
