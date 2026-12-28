// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSettleWorkingFixTaskGone(t *testing.T) {
	f := newAgentsFixture(t)
	t.Cleanup(test.MockVariableValue(&setting.AnorakAgents.PullReviews, true))
	s := &anorak_model.PullSuggestion{CommentID: 9001, RepoID: f.repo.ID, PullID: 2, Path: "README.md", Line: 1, EndLine: 1, FixTaskIndex: 7, FixState: anorak_model.FixWorking}
	require.NoError(t, db.Insert(f.ctx, s))
	assert.Equal(t, 1, settleWorkingFixes(f.ctx, 20))
	assert.Equal(t, anorak_model.FixStopped, unittest.AssertExistsAndLoadBean(t, &anorak_model.PullSuggestion{ID: s.ID}).FixState, "a delete that stopped before its write")

	head, err := revParseCommit(f.ctx, f.repo, "refs/heads/branch2")
	require.NoError(t, err)
	pushed := &anorak_model.PullSuggestion{CommentID: 9002, RepoID: f.repo.ID, PullID: 2, Path: "README.md", Line: 1, EndLine: 1, FixTaskIndex: 8, FixState: anorak_model.FixWorking, LandingSHA: head}
	require.NoError(t, db.Insert(f.ctx, pushed))
	settleWorkingFixes(f.ctx, 20)
	got := unittest.AssertExistsAndLoadBean(t, &anorak_model.PullSuggestion{ID: pushed.ID})
	assert.Equal(t, anorak_model.FixFixed, got.FixState, "deleted between its landing's record and its push, which went through")
	assert.Equal(t, head, got.FixedSHA)
}
