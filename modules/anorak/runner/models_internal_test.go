// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
)

type modelsSandbox struct{ Sandbox }

func (modelsSandbox) StartReview(context.Context, int64, io.Writer, string, ...string) (*Process, error) {
	return nil, errors.New("not started")
}

type fakeLister struct {
	Engine
	asks int
	list []agent.ModelInfo
	err  error
}

func (l *fakeLister) Info() agent.EngineInfo { return agent.EngineInfo{Name: "fake", Version: "1"} }

func (l *fakeLister) ListModels(context.Context, ProbeStart) ([]agent.ModelInfo, error) {
	l.asks++
	return l.list, l.err
}

// TestListModels: a failed ask keeps the last list, asked again after modelsEvery; the list goes once nobody was
// signed in for modelsIdleRounds rounds in a row, or at once when it is older than modelsEvery.
func TestListModels(t *testing.T) {
	lister := &fakeLister{}
	r := New(&Config{URL: "http://127.0.0.1:1", SpoolDir: t.TempDir(), MaxParallel: 1}, []Engine{lister}, io.Discard)
	r.sandbox = modelsSandbox{}
	signedIn := func(ok bool) {
		r.connections[connKey{person: 2, engine: "fake"}] = agent.ConnectionReport{Person: 2, Engine: "fake", Connected: ok}
	}
	models := func() []agent.ModelInfo {
		e := []agent.EngineInfo{{Name: "fake"}}
		r.withModels(e)
		return e[0].Models
	}
	ctx := t.Context()
	opus := []agent.ModelInfo{{ID: "opus", Efforts: []string{"high"}}}
	sonnet := []agent.ModelInfo{{ID: "sonnet"}}

	signedIn(true)
	lister.list = opus
	assert.True(t, r.listModels(ctx, true))
	assert.Equal(t, opus, models())
	assert.False(t, r.listModels(ctx, true))
	assert.Equal(t, 1, lister.asks, "not again before modelsEvery")

	r.models["fake"].at = time.Now().Add(-modelsEvery)
	lister.err = errors.New("down")
	assert.False(t, r.listModels(ctx, true))
	assert.Equal(t, 2, lister.asks, "again after modelsEvery")
	assert.Equal(t, opus, models(), "a failed ask keeps the last list")
	r.listModels(ctx, true)
	assert.Equal(t, 2, lister.asks, "not again before modelsRetry")

	r.models["fake"].failed = time.Now().Add(-modelsRetry)
	lister.list, lister.err = sonnet, nil
	assert.True(t, r.listModels(ctx, true))
	assert.Equal(t, sonnet, models())

	signedIn(false)
	for range modelsIdleRounds - 1 {
		assert.False(t, r.listModels(ctx, true))
	}
	signedIn(true)
	r.listModels(ctx, true)
	signedIn(false)
	for range modelsIdleRounds - 1 {
		assert.False(t, r.listModels(ctx, true))
	}
	assert.Equal(t, sonnet, models(), "kept while checks fail now and then")
	assert.True(t, r.listModels(ctx, true))
	assert.Empty(t, models(), "gone once nobody was signed in for long enough")

	signedIn(true)
	r.listModels(ctx, true)
	r.models["fake"].at = time.Now().Add(-modelsEvery - time.Minute)
	r.models["fake"].failed = time.Now() // so the old list isn't asked again first
	signedIn(false)
	for range modelsIdleRounds + 2 {
		assert.False(t, r.listModels(ctx, false))
	}
	assert.False(t, r.listModels(ctx, true))
	assert.Equal(t, sonnet, models(), "an old list isn't dropped by one failed check, and rechecks don't count")
}
