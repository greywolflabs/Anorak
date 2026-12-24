// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/json"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type queueFixture struct {
	*agentsFixture
	index int64
}

// queue saves text as the page would while it shows the task's current turn.
func (f *queueFixture) queue(text string, mode agent.Phase) {
	f.t.Helper()
	task := f.task(f.index)
	f.must(f.index, AgentCommand{Op: OpQueue, Text: text, Mode: mode, Turn: task.TurnID, AfterSeq: task.HeadSeq})
}

func (f *queueFixture) now(text string) (*AgentCommandResult, error) {
	task := f.task(f.index)
	return f.run(f.index, AgentCommand{Op: OpMessage, Now: true, Text: text, Mode: agent.PhasePlan, Turn: task.TurnID, Queued: task.QueuedID})
}

// end runs the current turn to its end with the events, then turn.completed as done says.
func (f *queueFixture) end(done agent.TurnCompleted, events ...RunnerEvent) {
	f.t.Helper()
	if f.task(f.index).Status == agent.StatusQueued {
		f.lease(f.index)
	}
	f.ingest(append(events, runnerEvent(agent.KindTurnCompleted, "", done))...)
}

func (f *queueFixture) ingest(events ...RunnerEvent) {
	f.t.Helper()
	task := f.task(f.index)
	lease, has, err := anorak_model.GetAgentLease(f.ctx, task.ID)
	require.NoError(f.t, err)
	require.True(f.t, has)
	for i := range events {
		events[i].Turn = task.TurnID
	}
	for range 2 { // a runner may send a batch again
		_, err = IngestRunnerBatch(f.ctx, f.repo, f.index, 1, lease.AttemptID, lease.Gen, events)
		require.NoError(f.t, err)
	}
}

// messages are the texts people sent, by the user each came from.
func (f *queueFixture) messages() (texts []string) {
	f.t.Helper()
	task := f.task(f.index)
	events, _, err := listAgentEventsUntil(f.ctx, f.resolved(), task, 0, task.HeadSeq, 0)
	require.NoError(f.t, err)
	for _, e := range events {
		if e.Kind == agent.KindMessageUser {
			var d agent.MessageUser
			require.NoError(f.t, json.Unmarshal(e.Data, &d))
			assert.Equal(f.t, agent.Actor{Type: agent.ActorUser, UserID: f.user.ID}, e.Actor, "sent as its driver")
			texts = append(texts, d.Text)
		}
	}
	return texts
}

func newQueueFixture(t *testing.T) *queueFixture {
	f := newAgentsFixture(t)
	return &queueFixture{f, f.create()}
}

// TestQueuedMessageSent: a message sent while a turn is active waits, later ones are added to it, and the turn's end
// sends it once in the same write, as its driver.
func TestQueuedMessageSent(t *testing.T) {
	f := newQueueFixture(t)
	head := f.task(f.index).HeadSeq
	save := AgentCommand{Op: OpQueue, Text: "also the README", Mode: agent.PhasePlan, Turn: f.task(f.index).TurnID, IdempotencyKey: "same"}
	f.must(f.index, save)
	assert.True(t, f.must(f.index, save).Replayed, "a retry adds nothing")
	f.lease(f.index)
	f.queue("and the docs", agent.PhasePlan)
	task := f.task(f.index)
	assert.Equal(t, &agent.QueuedMessage{Text: "also the README\n\nand the docs", Mode: agent.PhasePlan}, task.Queued)
	assert.Equal(t, head+1, task.HeadSeq, "it writes no event")
	assert.Empty(t, QueuedHeld(task))

	turn := task.TurnID
	f.end(agent.TurnCompleted{})
	task = f.task(f.index)
	assert.Equal(t, agent.StatusQueued, task.Status)
	assert.NotEqual(t, turn, task.TurnID)
	assert.Empty(t, task.QueuedID)
	assert.Nil(t, task.Queued)
	assert.Equal(t, []string{"also the README\n\nand the docs"}, f.messages())
	assert.Equal(t, head+4, task.HeadSeq, "the attempt, the end, the message and its turn")

	f.queue("close", agent.PhasePlan)
	f.end(agent.TurnCompleted{Close: true})
	assert.Equal(t, agent.StatusQueued, f.task(f.index).Status, "it keeps a task open its agent would close")
	f.end(agent.TurnCompleted{Close: true})
	assert.Equal(t, agent.StatusDone, f.task(f.index).Status)
}

// TestQueuedMessageHeld: a turn that ends with something its driver decides holds the message, which goes after the
// next turn that ends well.
func TestQueuedMessageHeld(t *testing.T) {
	question := func() RunnerEvent {
		return runnerEvent(agent.KindToolCall, "", agent.ToolCall{CallID: "c1", Tool: "suggest_replies", Input: json.Value(`{"replies":["Yes"]}`)})
	}
	held := func(f *queueFixture, why string) {
		t.Helper()
		task := f.task(f.index)
		assert.Equal(t, why, QueuedHeld(task))
		assert.Equal(t, InboxNeedsYou, inboxGroup(task, f.user.ID, false, time.Now()))
		n, err := anorak_model.CountAgentTasksNeedingDriver(f.ctx, f.repo.ID, f.user.ID)
		require.NoError(t, err)
		assert.EqualValues(t, 1, n)
		assert.Empty(t, f.messages())
	}
	t.Run("a question", func(t *testing.T) {
		f := newQueueFixture(t)
		f.queue("next", agent.PhasePlan)
		f.end(agent.TurnCompleted{}, question()) // in the completing batch
		held(f, HeldQuestion)
		_, err := f.now("yes")
		require.NoError(t, err)
		assert.Equal(t, []string{"next\n\nyes"}, f.messages(), "it goes with what is typed")
	})
	t.Run("a plan", func(t *testing.T) {
		f := newQueueFixture(t)
		f.queue("next", agent.PhaseBuild)
		revision := newAgentID()
		f.end(agent.TurnCompleted{PlanRevision: revision}, runnerEvent(agent.KindPlanRevised, "", agent.PlanRevised{RevisionID: revision, Number: 1, Text: "plan"}))
		held(f, HeldPlan)
		f.must(f.index, AgentCommand{Op: OpApprovePlan, RevisionID: revision})
		task := f.task(f.index)
		assert.Empty(t, QueuedHeld(task), "back in line")
		setBranch(t, f.agentsFixture, task.Branch, task.BranchSHA)
		defer setBranch(t, f.agentsFixture, task.Branch, "")
		f.end(agent.TurnCompleted{})
		assert.Equal(t, []string{"next"}, f.messages())
	})
	t.Run("a failure", func(t *testing.T) {
		f := newQueueFixture(t)
		f.queue("next", agent.PhasePlan)
		f.lease(f.index)
		f.ingest(runnerEvent(agent.KindTurnFailed, "", agent.TurnFailed{Reason: "engine_failed"}))
		held(f, HeldFailed)
	})
	t.Run("a stop", func(t *testing.T) {
		f := newQueueFixture(t)
		f.queue("next", agent.PhasePlan)
		f.must(f.index, AgentCommand{Op: OpStop})
		held(f, HeldStopped)
		f.queue("later", agent.PhasePlan) // the page saw the stop: a message of its own
		assert.Equal(t, []string{"later"}, f.messages())
		f.end(agent.TurnCompleted{})
		assert.Equal(t, []string{"later", "next"}, f.messages())
	})
	t.Run("a stalled review loop", func(t *testing.T) {
		task := &anorak_model.AgentTask{QueuedID: "q", Queued: &agent.QueuedMessage{}, Status: agent.StatusIdle, ReviewStalled: agent.StalledRounds}
		assert.Equal(t, HeldReview, QueuedHeld(task))
		assert.False(t, endedWell(task))
	})
}

// TestQueuedFirstWork: a waiting Work message that starts the task's branch is sent too, in a write of its own.
func TestQueuedFirstWork(t *testing.T) {
	f := newQueueFixture(t)
	f.queue("do it", agent.PhaseBuild)
	f.end(agent.TurnCompleted{})
	task := f.task(f.index)
	defer setBranch(t, f.agentsFixture, task.Branch, "")
	assert.Equal(t, agent.StatusQueued, task.Status)
	assert.NotEmpty(t, task.Branch)
	assert.Empty(t, task.QueuedID)
	assert.Equal(t, []string{"do it"}, f.messages())
}

// TestQueuedFullWrite: a turn's end that fills a journal write is kept, and the message goes in the next one.
func TestQueuedFullWrite(t *testing.T) {
	f := newQueueFixture(t)
	f.queue(strings.Repeat("abc ", agent.MaxFieldBytes/4), agent.PhasePlan)
	var full []RunnerEvent
	for range journal.MaxBatchBytes/agent.MaxFieldBytes - 1 {
		full = append(full, runnerEvent(agent.KindMessageAgent, "", agent.MessageAgent{Text: strings.Repeat("abc ", agent.MaxFieldBytes/4)}))
	}
	f.end(agent.TurnCompleted{}, full...)
	assert.Equal(t, agent.StatusQueued, f.task(f.index).Status)
	assert.Len(t, f.messages(), 1)
}

// TestQueuedLate: one that reaches the server after the turn it was typed in ended is sent when that turn ended well,
// and never into another turn the page didn't show.
func TestQueuedLate(t *testing.T) {
	f := newQueueFixture(t)
	turn, seq := f.task(f.index).TurnID, f.task(f.index).HeadSeq
	f.end(agent.TurnCompleted{})
	f.must(f.index, AgentCommand{Op: OpQueue, Text: "in time", Mode: agent.PhasePlan, Turn: turn, AfterSeq: seq})
	assert.Equal(t, []string{"in time"}, f.messages())
	_, err := f.run(f.index, AgentCommand{Op: OpMessage, Now: true, Text: "stop that", Mode: agent.PhasePlan, Turn: turn})
	assertAgentErr(t, err, "stale")
	f.end(agent.TurnCompleted{})
	f.must(f.index, AgentCommand{Op: OpQueue, Text: "too late", Mode: agent.PhasePlan, Turn: turn, AfterSeq: seq})
	assert.Equal(t, HeldUnsent, QueuedHeld(f.task(f.index)))
	assert.Equal(t, []string{"in time"}, f.messages())
}

// TestQueuedStopAndSend: stopping for a message is one write, and takes the waiting message the page shows along.
func TestQueuedStopAndSend(t *testing.T) {
	f := newQueueFixture(t)
	f.lease(f.index)
	f.queue("first", agent.PhasePlan)
	old := f.task(f.index).QueuedID
	f.queue("second", agent.PhasePlan)
	_, err := f.run(f.index, AgentCommand{Op: OpMessage, Now: true, Mode: agent.PhasePlan, Turn: f.task(f.index).TurnID, Queued: old})
	assertAgentErr(t, err, "queue_moved")
	head := f.task(f.index).HeadSeq
	_, err = f.now("third")
	require.NoError(t, err)
	task := f.task(f.index)
	assert.Equal(t, agent.StatusQueued, task.Status)
	assert.Equal(t, head+3, task.HeadSeq, "task.stopped, the message and its turn")
	assert.Empty(t, task.QueuedID)
	assert.Equal(t, []string{"first\n\nsecond\n\nthird"}, f.messages())
	lease, _, err := anorak_model.GetAgentLease(f.ctx, task.ID)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.LeaseEnded, lease.State, "the stopped turn's")
}

// TestQueuedTakenBack: Edit and Remove take back only the message the page shows, and a takeover or its driver's
// account going forgets it.
func TestQueuedTakenBack(t *testing.T) {
	f := newQueueFixture(t)
	token := "ghp_" + strings.Repeat("a1", 18)
	f.queue("a token "+token, agent.PhasePlan)
	id := f.task(f.index).QueuedID
	assert.NotContains(t, f.task(f.index).Queued.Text, token, "kept as the journal would")
	_, err := f.run(f.index, AgentCommand{Op: OpUnqueue, Queued: "other"})
	assertAgentErr(t, err, "queue_moved")
	other := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	_, err = RunAgentCommand(f.ctx, other, f.perm, f.repo, f.index, AgentCommand{Op: OpUnqueue, Queued: id, IdempotencyKey: "x"})
	assertAgentErr(t, err, "forbidden")
	f.must(f.index, AgentCommand{Op: OpUnqueue, Queued: id})
	assert.Empty(t, f.task(f.index).QueuedID)

	f.queue("mine", agent.PhasePlan)
	require.NoError(t, anorak_model.ClearQueuedMessagesOf(f.ctx, other.ID))
	assert.NotNil(t, f.task(f.index).Queued)
	require.NoError(t, anorak_model.ClearQueuedMessagesOf(f.ctx, f.user.ID))
	assert.Nil(t, f.task(f.index).Queued)

	file := &repo_model.Attachment{UUID: uuid.NewString(), RepoID: f.repo.ID, UploaderID: f.user.ID, Name: "mockup.png", Size: 3}
	require.NoError(t, db.Insert(f.ctx, file))
	f.must(f.index, AgentCommand{Op: OpQueue, Text: "still mine", Mode: agent.PhasePlan, Turn: f.task(f.index).TurnID, Attachments: []string{file.UUID}})
	f.must(f.index, AgentCommand{Op: OpStop})
	assert.Equal(t, file.UUID, f.task(f.index).Queued.Attachments[0].ID)
	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	connectUser(t, f.agentsFixture, 4)
	require.NoError(t, db.Insert(f.ctx, &repo_model.Collaboration{RepoID: 1, UserID: 4, Mode: 2}))
	require.NoError(t, access_model.RecalculateUserAccess(f.ctx, f.repo, 4))
	perm4, err := access_model.GetDoerRepoPermission(f.ctx, f.repo, user4)
	require.NoError(t, err)
	_, err = RunAgentCommand(f.ctx, user4, perm4, f.repo, f.index, AgentCommand{Op: OpTakeover, IdempotencyKey: newAgentID(), DriverID: f.user.ID})
	require.NoError(t, err)
	assert.Empty(t, f.task(f.index).QueuedID, "the new driver never gets it")
	unittest.AssertNotExistsBean(t, &repo_model.Attachment{ID: file.ID})
}

// TestQueuedCrash: a message whose write was not projected before the server went is not sent again.
func TestQueuedCrash(t *testing.T) {
	f := newQueueFixture(t)
	f.queue("once", agent.PhasePlan)
	before := *f.task(f.index)
	f.end(agent.TurnCompleted{})
	sent := f.task(f.index)
	commits, err := journal.Read(f.ctx, f.journal(), f.index, "", 0)
	require.NoError(t, err)
	last := commits[len(commits)-1]
	parent := commits[len(commits)-2]
	require.Equal(t, sent.HeadCommit, last.ID)

	// the row as the crash left it: behind the journal, its message still waiting
	for _, table := range []any{new(anorak_model.AgentEvent), new(anorak_model.AgentTurn)} {
		_, err = db.GetEngine(f.ctx).Where("task_id = ? AND seq > ?", sent.ID, parent.Meta.HeadSeq).Delete(table)
		require.NoError(t, err)
	}
	row := *sent
	row.HeadCommit, row.HeadSeq, row.Status, row.TurnID, row.QueuedID, row.Queued = parent.ID, parent.Meta.HeadSeq, agent.StatusRunning, before.TurnID, before.QueuedID, before.Queued
	require.NoError(t, anorak_model.UpdateAgentTaskCols(f.ctx, &row, "head_commit", "head_seq", "status", "turn_id", "queued_id", "queued"))

	f.queue("more", agent.PhasePlan)
	assert.Equal(t, "more", f.task(f.index).Queued.Text, "caught up before it is added to")
	assert.Equal(t, []string{"once"}, f.messages())
}
