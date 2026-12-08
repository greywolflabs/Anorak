// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"errors"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoopChainRefusal(t *testing.T) {
	chain := &loopChain{cause: &anorak_model.Run{ID: 12, Depth: 1}, files: []loopFile{{7, "pipelines/ship.yaml"}, {7, "pipelines/review.yaml"}}}
	assert.Empty(t, chain.refusal(7, "pipelines/deploy.yaml"), "a file not in the chain starts")
	assert.Empty(t, chain.refusal(8, "pipelines/ship.yaml"), "the same path in another pipeline repo is another file")
	assert.Equal(t, "Not started: run #12 caused this event, and pipelines/review.yaml already ran in that chain (loop guard)", chain.refusal(7, "pipelines/review.yaml"))

	chain.cause.Depth = maxLoopDepth
	assert.Equal(t, "Not started: this event is 4 runs from one a person caused (loop guard: at most 3)", chain.refusal(7, "pipelines/deploy.yaml"))
}

func TestGuardLoopsFailsClosed(t *testing.T) {
	repo := &repo_model.Repository{OwnerName: "acme", Name: "app"}
	reqs := []*RunRequest{{TriggerID: 1}, {TriggerID: 2}}
	guardLoops(t.Context(), repo, &matchEvent{typ: "push", cause: func() (int64, error) { return 0, errors.New("database is gone") }}, reqs)
	for _, r := range reqs {
		assert.Equal(t, "Not started: the loop guard couldn't check what caused this event; push again or re-run it", r.LoopGuard)
	}
}

// TestRunningCallCause: a label or merge event belongs to the run whose node's call made it while that call still runs.
func TestRunningCallCause(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	other := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	reserve := func(task int64, tool string, written int64, done bool) {
		require.NoError(t, db.Insert(t.Context(), &anorak_model.NodeToolCall{
			ActionsTaskID: task, RepoID: repo.ID, ActorID: doer.ID, Tool: tool, WrittenID: written, RunID: task * 10, Done: done,
		}))
	}
	reserve(1, "add_label", 2, true)
	reserve(2, "add_label", 2, false)
	reserve(3, "merge_pull_request", 2, false)
	cause := func(doer *user_model.User, tool string, written int64) func() (int64, error) {
		return runningCallCause(t.Context(), repo, doer, tool, written)
	}
	found := func(c func() (int64, error)) int64 {
		id, err := c()
		require.NoError(t, err)
		return id
	}

	assert.EqualValues(t, 20, found(cause(doer, "add_label", 2)), "the running call, not the finished one")
	assert.Zero(t, found(cause(doer, "add_label", 3)), "another pull request")
	assert.Zero(t, found(cause(other, "add_label", 2)), "someone else's label")
	assert.EqualValues(t, 30, found(cause(doer, "merge_pull_request", 2)))
	assert.Zero(t, found(cause(doer, "merge_pull_request", 3)), "a merge into the same branch of another pull request")
	assert.EqualValues(t, 20, found(firstCause(cause(doer, "open_pull_request", 2), cause(doer, "add_label", 2))))
}
