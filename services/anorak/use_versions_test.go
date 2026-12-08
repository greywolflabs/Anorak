// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestVersionAffects(t *testing.T) {
	reach := map[string]bool{"build.yaml": true, "lib/test.yaml": true}
	assert.True(t, versionAffects([]string{"build.yaml"}, reach))
	assert.True(t, versionAffects([]string{"README.md", "lib/test.yaml"}, reach), "a file it calls")
	assert.True(t, versionAffects([]string{"nodes/review.yaml"}, reach), "a node file, which its nodes may use")
	assert.False(t, versionAffects([]string{"deploy.yaml", "README.md"}, reach), "another pipeline and the rest of the repo")
}

// TestFollowProductionForNamedBranches: a trigger on a named branch follows production once, recorded as the Actions
// user's change; production, tags and later saves are left alone.
func TestFollowProductionForNamedBranches(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	insert := func(name string, refType anorak_model.CIRefType, ref string) *anorak_model.Trigger {
		tr := &anorak_model.Trigger{
			OwnerID: 2, RepoID: 2, Name: name, CIRepoID: 1, CIRefType: refType, CIRef: ref, Stages: [][]string{{"build.yaml"}},
			Events: []*anorak_model.EventConfig{{Type: "push"}}, Enabled: true, CreatedBy: 2,
		}
		require.NoError(t, anorak_model.InsertTrigger(t.Context(), tr))
		return tr
	}
	named, tag := insert("named", anorak_model.CIRefBranch, "develop"), insert("tag", anorak_model.CIRefTag, "v1.1")
	require.NoError(t, FollowProductionForNamedBranches(t.Context()))

	got := unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: named.ID})
	assert.Equal(t, []any{"", named.Version + 1}, []any{got.CIRef, got.Version})
	history := unittest.AssertExistsAndLoadBean(t, &anorak_model.TriggerHistory{TriggerID: named.ID})
	assert.Equal(t, []anorak_model.TriggerFieldChange{{Field: "ci_ref", Before: "develop", After: ""}}, history.Changes)
	assert.Equal(t, user_model.ActionsUserID, history.DoerID)
	assert.Equal(t, "v1.1", unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: tag.ID}).CIRef)
	unittest.AssertNotExistsBean(t, &anorak_model.TriggerHistory{TriggerID: tag.ID})

	again := insert("again", anorak_model.CIRefBranch, "develop")
	require.NoError(t, FollowProductionForNamedBranches(t.Context()))
	assert.Equal(t, "develop", unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: again.ID}).CIRef, "it runs once")
}

// TestUseVersions: a run by hand lists the trigger's own first, then production; a version past the list runs, a
// branch doesn't.
func TestUseVersions(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ciRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2}) // user2/repo2: three commits on master, tag v1.1
	require.NoError(t, anorak_model.MarkPipelineRepo(t.Context(), ciRepo))
	gitRepo, err := git.OpenRepository(t.Context(), ciRepo)
	require.NoError(t, err)
	defer gitRepo.Close()
	head, err := gitRepo.GetBranchCommitID(t.Context(), "master")
	require.NoError(t, err)
	commits, err := readVersions(t.Context(), ciRepo)
	require.NoError(t, err)
	require.Greater(t, len(commits), 1)
	older := commits[1].sha

	tr := &anorak_model.Trigger{RepoID: 1, CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefVersion, CIRef: older, Stages: [][]string{{"build.yaml"}}}
	versions, err := ListUseVersions(t.Context(), ciRepo, tr)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(versions), 2)
	assert.Equal(t, UseVersion{Ref: older, Type: anorak_model.CIRefVersion, Number: len(commits) - 1, Note: commits[1].subject, Own: true}, versions[0])
	assert.Equal(t, []any{head, true, false}, []any{versions[1].Ref, versions[1].Head, versions[1].Own})

	for ref, want := range map[string][2]string{
		"":     {string(anorak_model.CIRefVersion), older},
		head:   {string(anorak_model.CIRefVersion), head},
		"v1.1": {"", ""}, // a tag only for a trigger on tags
	} {
		refType, got, refErr, err := manualCIRef(t.Context(), ciRepo, tr, ref)
		require.NoError(t, err)
		if want[1] == "" {
			require.NotNil(t, refErr, ref)
			assert.Equal(t, "pick a version or tag of this pipeline", refErr.Message)
			continue
		}
		require.Nil(t, refErr, ref)
		assert.Equal(t, want, [2]string{string(refType), got}, ref)
	}
	_, _, refErr, err := manualCIRef(t.Context(), ciRepo, tr, "master")
	require.NoError(t, err)
	assert.NotNil(t, refErr, "a branch isn't a version")

	tr.CIRefType, tr.CIRef = anorak_model.CIRefTag, "v1.1"
	refType, got, refErr, err := manualCIRef(t.Context(), ciRepo, tr, "")
	require.NoError(t, err)
	require.Nil(t, refErr)
	assert.Equal(t, [2]string{string(anorak_model.CIRefTag), "v1.1"}, [2]string{string(refType), got})
}
