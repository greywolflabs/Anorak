// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	"gitea.dev/models/unittest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRenameRequiredStatuses(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	contexts := map[string][]string{
		"exact": {"branci/build"},
		"glob":  {"branci/*"},
		"mixed": {"ci/lint", "branci/deploy (debug)", "other/branci/x"},
		"none":  {"ci/lint"},
	}
	ids := map[string]int64{}
	for name, cs := range contexts {
		rule := &git_model.ProtectedBranch{RepoID: 1, RuleName: name, EnableStatusCheck: true, StatusCheckContexts: cs}
		require.NoError(t, db.Insert(t.Context(), rule))
		ids[name] = rule.ID
	}
	want := map[string][]string{
		"exact": {"anorak/build"},
		"glob":  {"anorak/*"},
		"mixed": {"ci/lint", "anorak/deploy (debug)", "other/branci/x"},
		"none":  {"ci/lint"},
	}
	for range 2 { // a second run changes nothing
		require.NoError(t, renameRequiredStatuses(t.Context()))
		for name, cs := range want {
			assert.Equal(t, cs, unittest.AssertExistsAndLoadBean(t, &git_model.ProtectedBranch{ID: ids[name]}).StatusCheckContexts, name)
		}
	}
}
