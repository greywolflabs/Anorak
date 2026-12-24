// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/services/pubsub"
)

// AgentTaskTopic is the pubsub topic of a task's live updates.
func AgentTaskTopic(repoID, index int64) string {
	return fmt.Sprintf("anorak-task-%d-%d", repoID, index)
}

// gitHint is the live message that tells a task page its branch moved, so it reads the task's git again.
var gitHint = []byte(`{"type":"git"}`)

// publishGitHint sends gitHint to the pages of the repo's tasks working on branch, and of a project's open ones when its
// main branch moved.
func publishGitHint(ctx context.Context, repo *repo_model.Repository, branch string) error {
	tasks := make([]*anorak_model.AgentTask, 0, 1)
	sess := db.GetEngine(ctx).Where("repo_id = ? AND branch = ?", repo.ID, branch)
	if branch == repo.DefaultBranch {
		if project, err := anorak_model.IsProject(ctx, repo.ID); err != nil {
			return err
		} else if project { // every chat's card says whether its work is in the project, and a same-files chat works on main
			sess = db.GetEngine(ctx).Where("repo_id = ? AND (branch <> '' OR workspace_mode = ?) AND status <> ?", repo.ID, agent.WorkspaceSameFiles, agent.StatusDone)
		}
	}
	if err := sess.Cols("`index`").Find(&tasks); err != nil {
		return err
	}
	for _, t := range tasks {
		publishGitHints(repo.ID, t.Index)
	}
	return nil
}

func publishGitHints(repoID int64, indexes ...int64) {
	for _, index := range indexes {
		pubsub.DefaultBroker.Publish(AgentTaskTopic(repoID, index), gitHint)
	}
}

// stateHint tells a task page to read the task's state again, for a change that writes no event: a command's receipt
// finishing, or a save of its work starting or ending without an upload.
var stateHint = []byte(`{"type":"state"}`)

func publishStateHint(repoID int64, indexes ...int64) {
	for _, index := range indexes {
		pubsub.DefaultBroker.Publish(AgentTaskTopic(repoID, index), stateHint)
	}
}

// publishSaveHints sends stateHint to the pages of the tasks each save names, after the write that changed them.
func publishSaveHints(saves ...*anorak_model.AgentSave) {
	for _, s := range saves {
		publishStateHint(s.RepoID, s.Tasks...)
	}
}

// publishAgentContext sends the context window a live attempt reports to its task's page, live only: the turn's last
// one goes into its turn.completed or turn.failed.
func publishAgentContext(ctx context.Context, repo *repo_model.Repository, index, runnerID int64, attemptID string, gen int64, c *agent.ContextWindow) error {
	if !c.Valid() {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "a context window is out of range")
	}
	task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
	if err != nil {
		return err
	} else if !has {
		return errAgentsNotFound
	}
	if err := checkLease(ctx, task, runnerID, attemptID, gen); err != nil {
		return err
	}
	b, err := json.Marshal(map[string]any{"type": "context", "turn": task.TurnID, "used_tokens": c.UsedTokens, "window_tokens": c.WindowTokens})
	if err != nil {
		return err
	}
	pubsub.DefaultBroker.Publish(AgentTaskTopic(repo.ID, index), b)
	return nil
}

// pubsubPublisher publishes each durable envelope as JSON on the task's topic, after discarding the delta text that
// the events replace.
type pubsubPublisher struct{}

func (pubsubPublisher) PublishAgentEvents(_ context.Context, repoID, index int64, events []agent.Envelope) error {
	for i := range events {
		trigger, changes, _ := agent.TriggerOf(&events[i])
		switch {
		case changes && trigger.EndsLease():
			endAgentDeltas(repoID, index) // stop and close carry no attempt
		case events[i].Attempt != "":
			discardAgentDeltas(events[i].Attempt)
		}
	}
	topic := AgentTaskTopic(repoID, index)
	for _, e := range events {
		b, err := json.Marshal(e)
		if err != nil {
			return err
		}
		pubsub.DefaultBroker.Publish(topic, b)
	}
	return nil
}

type RunnerDelta = agent.RunnerDelta

type deltaKey struct {
	kind   agent.Kind
	callID string
}

// deltaAttempt is this process's view of an attempt's delta stream. A text is published only when this process saw
// it from its start, and only what its sanitizer released: held-back text is discarded, never flushed, so a secret
// split across a missed chunk or a process switch cannot show its tail.
type deltaAttempt struct {
	repoID, index int64
	used          time.Time // guarded by agentDeltas

	mu      sync.Mutex
	next    int64
	streams map[deltaKey]*agent.Stream
}

var agentDeltas = struct {
	sync.Mutex
	attempts map[string]*deltaAttempt
}{attempts: map[string]*deltaAttempt{}}

func deltaAttemptOf(repoID, index int64, attemptID string) *deltaAttempt {
	agentDeltas.Lock()
	defer agentDeltas.Unlock()
	st := agentDeltas.attempts[attemptID]
	if st == nil {
		st = &deltaAttempt{repoID: repoID, index: index, streams: map[deltaKey]*agent.Stream{}}
		agentDeltas.attempts[attemptID] = st
	}
	st.used = time.Now()
	return st
}

// discardAgentDeltas drops the attempt's held-back text.
func discardAgentDeltas(attemptID string) {
	agentDeltas.Lock()
	st := agentDeltas.attempts[attemptID]
	agentDeltas.Unlock()
	if st != nil {
		st.mu.Lock()
		clear(st.streams)
		st.mu.Unlock()
	}
}

// endAgentDeltas forgets every attempt of a task whose lease ended, with its held-back text.
func endAgentDeltas(repoID, index int64) {
	var ended []*deltaAttempt
	agentDeltas.Lock()
	for id, st := range agentDeltas.attempts {
		if st.repoID == repoID && st.index == index {
			ended = append(ended, st)
			delete(agentDeltas.attempts, id)
		}
	}
	agentDeltas.Unlock()
	for _, st := range ended {
		st.mu.Lock()
		clear(st.streams)
		st.mu.Unlock()
	}
}

// sweepAgentDeltas forgets attempts that sent nothing for idle, such as one whose lease ended on another process.
func sweepAgentDeltas(idle time.Duration) {
	agentDeltas.Lock()
	defer agentDeltas.Unlock()
	for id, st := range agentDeltas.attempts {
		if time.Since(st.used) > idle {
			delete(agentDeltas.attempts, id)
		}
	}
}

// deltaChunk is how many deltas are published under one lease check.
const deltaChunk = 32

// afterDeltaChunk lets a test write between two chunks of a batch.
var afterDeltaChunk func()

// PublishAgentDeltas sanitizes a runner's live-only events and publishes them on the task's topic. Each chunk of a
// batch holds the repo's agent lock and checks the lease, so no delta is published after the write that fences its
// attempt. A delta whose offset does not follow the last one this process saw ends every text in progress, and a
// text continues only from a chunk that starts it. A retried delta this process already saw is skipped.
func PublishAgentDeltas(ctx context.Context, repo *repo_model.Repository, index, runnerID int64, attemptID string, gen int64, deltas []RunnerDelta) error {
	if len(deltas) == 0 || len(deltas) > 256 {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "a batch holds 1 to 256 deltas")
	}
	task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
	if err != nil {
		return err
	}
	if !has {
		return errAgentsNotFound
	}
	for _, d := range deltas {
		if d.Kind != agent.KindDeltaMessage && d.Kind != agent.KindDeltaThinking && d.Kind != agent.KindDeltaToolOutput ||
			d.Turn != task.TurnID || d.Offset < 0 || len(d.Text) > agent.MaxFieldBytes ||
			(d.Kind == agent.KindDeltaToolOutput) != (d.CallID != "") || d.CallID != "" && !callIDRe.MatchString(d.CallID) {
			return agentErr(http.StatusUnprocessableEntity, "invalid", "a delta needs a live-only kind, the current turn, an offset, a call_id exactly for tool output, and a text within its limit")
		}
	}
	for chunk := range slices.Chunk(deltas, deltaChunk) {
		if err := globallock.LockAndDo(ctx, anorak_model.AgentRepoLockKey(repo.ID), func(ctx context.Context) error {
			return publishDeltaChunk(ctx, repo, index, runnerID, attemptID, gen, chunk)
		}); err != nil {
			return err
		}
		if afterDeltaChunk != nil {
			afterDeltaChunk()
		}
	}
	return nil
}

func publishDeltaChunk(ctx context.Context, repo *repo_model.Repository, index, runnerID int64, attemptID string, gen int64, deltas []RunnerDelta) error {
	task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
	if err != nil {
		return err
	}
	if !has {
		return errAgentsNotFound
	}
	st := deltaAttemptOf(repo.ID, index, attemptID)
	st.mu.Lock()
	defer st.mu.Unlock()
	if err := checkLease(ctx, task, runnerID, attemptID, gen); err != nil {
		clear(st.streams)
		return err
	}
	var sanitizer *agent.Sanitizer
	topic := AgentTaskTopic(repo.ID, index)
	for _, d := range deltas {
		if d.Offset < st.next {
			continue
		}
		if d.Offset > st.next {
			clear(st.streams)
		}
		st.next = d.Offset + 1
		key := deltaKey{d.Kind, d.CallID}
		if d.Start {
			if sanitizer == nil {
				if sanitizer, err = newTaskSanitizer(ctx, task); err != nil {
					return err
				}
			}
			st.streams[key] = sanitizer.Stream()
		}
		stream := st.streams[key]
		if stream == nil {
			continue
		}
		text := stream.Write([]byte(d.Text))
		if len(text) == 0 {
			continue
		}
		data, err := json.Marshal(agent.Delta{CallID: d.CallID, Text: string(text)})
		if err != nil {
			return err
		}
		b, err := json.Marshal(agent.Envelope{
			V: agent.EnvelopeVersion, Task: index, Time: agentNow(), Kind: d.Kind, Turn: d.Turn, Attempt: attemptID, Gen: gen,
			Actor: agent.Actor{Type: agent.ActorAgent}, Stream: attemptID, Offset: d.Offset, After: task.HeadSeq, Data: data,
		})
		if err != nil {
			return err
		}
		pubsub.DefaultBroker.Publish(topic, b)
	}
	return nil
}
