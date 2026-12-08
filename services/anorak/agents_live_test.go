// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/agent/agenttest"
	"gitea.dev/modules/json"
	"gitea.dev/modules/test"
	"gitea.dev/services/pubsub"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingBroker keeps every message published, which is everything live updates send anywhere.
type recordingBroker struct {
	pubsub.Broker
	mu   sync.Mutex
	msgs []agent.Envelope
}

func (b *recordingBroker) Publish(topic string, msg []byte) {
	if strings.HasPrefix(topic, "anorak-task-") && string(msg) != string(stateHint) { // events and deltas, not the users' topics or hints
		var e agent.Envelope
		_ = json.Unmarshal(msg, &e)
		b.mu.Lock()
		b.msgs = append(b.msgs, e)
		b.mu.Unlock()
	}
	b.Broker.Publish(topic, msg)
}

// since returns the messages after the first n, and the delta text among them.
func (b *recordingBroker) since(n int) ([]agent.Envelope, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	msgs := append([]agent.Envelope(nil), b.msgs[n:]...)
	var text strings.Builder
	for _, e := range msgs {
		var d agent.Delta
		if e.Seq == 0 && json.Unmarshal(e.Data, &d) == nil {
			text.WriteString(d.Text)
		}
	}
	return msgs, text.String()
}

func (b *recordingBroker) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.msgs)
}

// newDeltaFixture is a task with a leased plan turn, the registered secret mocked in and every publish recorded.
func newDeltaFixture(t *testing.T) (*agentsFixture, *recordingBroker, int64) {
	f := newAgentsFixture(t)
	t.Cleanup(test.MockVariableValue(&agentTaskSecrets, func(context.Context, *anorak_model.AgentTask) ([]string, error) {
		return []string{agenttest.RegisteredSecret}, nil
	}))
	t.Cleanup(test.MockVariableValue(&agentDeltas.attempts, map[string]*deltaAttempt{}))
	broker := &recordingBroker{Broker: pubsub.NewMemoryBroker()}
	t.Cleanup(test.MockVariableValue[pubsub.Broker](&pubsub.DefaultBroker, broker))
	return f, broker, f.create()
}

func messageDelta(turn string, offset int64, start bool, text string) RunnerDelta {
	return RunnerDelta{Kind: agent.KindDeltaMessage, Turn: turn, Offset: offset, Start: start, Text: text}
}

var plainDeltaText = strings.Repeat("plain words ", 1000) // longer than any sanitizer holds back

func TestAgentDeltas(t *testing.T) {
	f, broker, index := newDeltaFixture(t)
	attempt, gen := f.lease(index)
	task := f.task(index)
	send := func(deltas ...RunnerDelta) error {
		return PublishAgentDeltas(f.ctx, f.repo, index, 1, attempt, gen, deltas)
	}
	delta := func(offset int64, start bool, text string) RunnerDelta {
		return messageDelta(task.TurnID, offset, start, text)
	}
	plain := plainDeltaText

	// every fixture, cut inside its secret, streams redacted
	var offset int64
	n := broker.count()
	for _, fx := range agenttest.SecretFixtures {
		cut := strings.Index(fx.Text, fx.Secret) + len(fx.Secret)/2
		require.NoError(t, send(delta(offset, true, fx.Text[:cut]), delta(offset+1, false, fx.Text[cut:]+plain)))
		offset += 2
	}
	msgs, text := broker.since(n)
	agenttest.AssertNoSecrets(t, text)
	assert.Contains(t, text, "[REDACTED:")
	require.NotEmpty(t, msgs)
	assert.Equal(t, task.HeadSeq, msgs[0].After)
	assert.Equal(t, attempt, msgs[0].Stream)

	// another process joins in the middle of a text: none of it shows until a text starts
	agentDeltas.attempts = map[string]*deltaAttempt{}
	secret := agenttest.SecretFixtures[0].Secret
	n = broker.count()
	require.NoError(t, send(delta(offset, false, secret[len(secret)/2:]+plain)))
	_, text = broker.since(n)
	assert.Empty(t, text, "a split secret's tail never shows")
	require.NoError(t, send(delta(offset+1, true, plain)))
	_, text = broker.since(n)
	assert.NotEmpty(t, text)

	// a missed chunk ends the text in progress, and a retried chunk is skipped
	n = broker.count()
	require.NoError(t, send(delta(offset+3, false, plain), delta(offset+1, true, plain)))
	_, text = broker.since(n)
	assert.Empty(t, text)
	offset += 4

	// a new text replaces one in progress, and a swept attempt continues nothing
	n = broker.count()
	require.NoError(t, send(delta(offset, true, plain+secret[:20]), delta(offset+1, true, plain)))
	sweepAgentDeltas(0)
	require.NoError(t, send(delta(offset+2, false, secret[20:]+plain)))
	_, text = broker.since(n)
	assert.NotContains(t, text, secret[:20], "held-back text is discarded, never flushed")
	assert.NotContains(t, text, secret[20:])
	offset += 3

	// the durable message replaces the text: what the sanitizer held back is discarded
	n = broker.count()
	require.NoError(t, send(delta(offset, true, plain+secret[:20])))
	_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{
		runnerEvent(agent.KindMessageAgent, task.TurnID, agent.MessageAgent{Text: plain + secret}),
	})
	require.NoError(t, err)
	require.NoError(t, send(delta(offset+1, false, secret[20:]+plain)))
	msgs, text = broker.since(n)
	assert.NotContains(t, text, secret[:20])
	agenttest.AssertNoSecrets(t, text)
	var kinds []agent.Kind
	for _, e := range msgs {
		kinds = append(kinds, e.Kind)
	}
	assert.Contains(t, kinds, agent.KindMessageAgent, "the durable event is published on the same topic")

	// stopping and closing forget the attempt at once
	require.NoError(t, send(delta(offset+2, true, plain+secret[:20])))
	require.Contains(t, agentDeltas.attempts, attempt)
	f.must(index, AgentCommand{Op: OpStop})
	assert.NotContains(t, agentDeltas.attempts, attempt, "stop carries no attempt, yet ends its deltas")
	assertAgentErr(t, send(delta(offset+3, false, secret[20:])), "fenced")
	f.must(index, AgentCommand{Op: OpResume, AfterSeq: f.task(index).HeadSeq})
	attempt, gen = f.lease(index)
	task = f.task(index)
	require.NoError(t, send(delta(0, true, plain+secret[:20])))
	f.must(index, AgentCommand{Op: OpClose})
	assert.NotContains(t, agentDeltas.attempts, attempt, "nor does close")

	for _, bad := range []RunnerDelta{
		{Kind: agent.KindMessageAgent, Turn: task.TurnID, Text: "x"},
		{Kind: agent.KindDeltaMessage, Turn: "other", Text: "x"},
		{Kind: agent.KindDeltaToolOutput, Turn: task.TurnID, Text: "x"},
		{Kind: agent.KindDeltaMessage, Turn: task.TurnID, CallID: "c1", Text: "x"},
	} {
		assertAgentErr(t, send(bad), "invalid")
	}
	_, text = broker.since(0)
	agenttest.AssertNoSecrets(t, text)
	assert.NotContains(t, text, secret[:20])
}

// TestAgentDeltasFinishAndCancel holds back the start of each fixture's secret, then ends the turn by finishing it or
// stopping it. Neither releases what was held back.
func TestAgentDeltasFinishAndCancel(t *testing.T) {
	f, broker, index := newDeltaFixture(t)
	for i, fx := range agenttest.SecretFixtures {
		switch {
		case i == 0:
		case i%2 == 0:
			f.must(index, AgentCommand{Op: OpResume, AfterSeq: f.task(index).HeadSeq})
		default:
			f.must(index, AgentCommand{Op: OpMessage, AfterSeq: f.task(index).HeadSeq, Text: "again", Mode: agent.PhasePlan})
		}
		attempt, gen := f.lease(index)
		task := f.task(index)
		cut := strings.Index(fx.Text, fx.Secret) + len(fx.Secret)/2
		require.NoError(t, PublishAgentDeltas(f.ctx, f.repo, index, 1, attempt, gen, []RunnerDelta{messageDelta(task.TurnID, 0, true, plainDeltaText+fx.Text[:cut])}))
		if i%2 == 0 {
			_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{runnerEvent(agent.KindTurnCompleted, task.TurnID, agent.TurnCompleted{})})
			require.NoError(t, err)
		} else {
			f.must(index, AgentCommand{Op: OpStop})
		}
		assertAgentErr(t, PublishAgentDeltas(f.ctx, f.repo, index, 1, attempt, gen, []RunnerDelta{messageDelta(task.TurnID, 1, false, fx.Text[cut:])}), "fenced")
		_, text := broker.since(0)
		assert.NotContains(t, text, fx.Text[:cut][len(fx.Text[:cut])-8:], "%s: the held-back head of the secret", fx.Name)
		agenttest.AssertNoSecrets(t, text)
	}
}

// TestAgentDeltasFencedMidBatch stops the task between two chunks of one batch: nothing after the stop is published.
func TestAgentDeltasFencedMidBatch(t *testing.T) {
	f, broker, index := newDeltaFixture(t)
	attempt, gen := f.lease(index)
	task := f.task(index)
	deltas := []RunnerDelta{messageDelta(task.TurnID, 0, true, plainDeltaText)}
	for i := int64(1); i < 3*deltaChunk; i++ {
		deltas = append(deltas, messageDelta(task.TurnID, i, false, plainDeltaText))
	}
	stopped := false
	t.Cleanup(test.MockVariableValue(&afterDeltaChunk, func() {
		if !stopped {
			stopped = true
			f.must(index, AgentCommand{Op: OpStop})
		}
	}))
	n := broker.count()
	assertAgentErr(t, PublishAgentDeltas(f.ctx, f.repo, index, 1, attempt, gen, deltas), "fenced")
	msgs, _ := broker.since(n)
	var stopSeq int64
	for _, e := range msgs {
		if e.Kind == agent.KindTaskStopped {
			stopSeq = e.Seq
		} else if e.Seq == 0 {
			assert.Less(t, e.Offset, int64(deltaChunk), "only the first chunk was published")
			assert.Zero(t, stopSeq, "and all of it before the stop")
		}
	}
	assert.NotZero(t, stopSeq)
}

// hintBroker records the tasks each stateHint went to.
type hintBroker struct {
	pubsub.Broker
	mu    sync.Mutex
	hints []string
}

func (b *hintBroker) Publish(topic string, msg []byte) {
	if string(msg) == string(stateHint) {
		b.mu.Lock()
		b.hints = append(b.hints, topic)
		b.mu.Unlock()
	}
	b.Broker.Publish(topic, msg)
}

func (b *hintBroker) take() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	hints := b.hints
	b.hints = nil
	return hints
}

// TestAgentStateHints: what changes a task's state without an event tells its page: a command's receipt finishing,
// and a save of its work getting its tasks or ending empty.
func TestAgentStateHints(t *testing.T) {
	f := newAgentsFixture(t)
	broker := &hintBroker{Broker: pubsub.NewMemoryBroker()}
	defer test.MockVariableValue[pubsub.Broker](&pubsub.DefaultBroker, broker)()
	index := f.create()
	topic := func(index int64) string { return AgentTaskTopic(f.repo.ID, index) }
	assert.Equal(t, []string{topic(index)}, broker.take(), "after the create's receipt is done")
	f.lease(index)
	f.must(index, AgentCommand{Op: OpStop})
	assert.Equal(t, []string{topic(index)}, broker.take())

	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentSave), new(anorak_model.AgentSaveUpload)))
	require.NoError(t, anorak_model.RecordAgentHostWorkspace(f.ctx, 1, 1, 2))
	save, err := EnsureAgentSave(f.ctx, f.host(), savedReport, agent.SaveRemoved, []int64{9})
	require.NoError(t, err)
	assert.Equal(t, []string{topic(9)}, broker.take())
	token := AgentSaveToken(f.host(), save.Operation, time.Now())
	require.NoError(t, FreezeAgentSaveTasks(f.ctx, f.host(), save.Operation, token, []int64{3, 1}))
	assert.Equal(t, []string{topic(1), topic(3), topic(9)}, broker.take(), "9 no longer has it")
	_, err = EmptyAgentSave(f.ctx, f.host(), save.Operation, token)
	require.NoError(t, err)
	assert.Equal(t, []string{topic(1), topic(3)}, broker.take(), "the banner goes")
	_, err = EmptyAgentSave(f.ctx, f.host(), save.Operation, token)
	require.NoError(t, err)
	assert.Empty(t, broker.take(), "asking again changes nothing")
}
