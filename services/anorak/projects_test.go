// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/organization"
	"gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/test"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func agentErrCode(err error) string {
	if ae, ok := errors.AsType[*AgentError](err); ok {
		return ae.Code
	}
	return ""
}

// projectsOn switches agents and the making of projects on, and answers user2, who may do both.
func projectsOn(t *testing.T) *user_model.User {
	require.NoError(t, unittest.PrepareTestDatabase())
	t.Cleanup(test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(true)))
	require.NoError(t, db.TruncateBeans(t.Context(), new(anorak_model.AgentInstance)))
	require.NoError(t, anorak_model.SetAgentInstance(t.Context(), 0, 2, anorak_model.AgentPolicyWriters))
	return unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
}

func TestProjectName(t *testing.T) {
	rtl, ls := string(rune(0x202E)), string(rune(0x2028)) // kept out of the source, where they mislead
	for in, want := range map[string]string{
		"  Home lab plans ":            "Home lab plans",
		"計画":                           "計画",
		"<b>R&D</b>":                   "<b>R&D</b>",
		strings.Repeat("é", 100):       strings.Repeat("é", 100),
		strings.Repeat("é", 101):       "",
		" \t ":                         "",
		"two\nlines":                   "",
		"two" + ls + "lines":           "",
		"turned" + rtl:                 "",
		string([]byte{'a', 0xff, 'b'}): "",
	} {
		got, err := projectName(in)
		assert.Equal(t, want, got, in)
		assert.Equal(t, want == "", agentErrCode(err) == "invalid", in)
	}
}

func TestMakeProjectRefused(t *testing.T) {
	doer := projectsOn(t)
	code := func(who *user_model.User) string {
		_, err := MakeProject(t.Context(), who, NewProject{Name: "Refused"})
		require.Error(t, err)
		return agentErrCode(err)
	}
	limited := *doer
	limited.MaxRepoCreation = 0
	assert.Equal(t, "repo_limit", code(&limited))
	require.NoError(t, anorak_model.SetAgentInstance(t.Context(), 2, 2, anorak_model.AgentPolicyOwner))
	assert.Equal(t, "agents_not_allowed", code(unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})))
	defer unit_model.DisabledRepoUnitsSet(unit_model.DisabledRepoUnitsGet())
	unit_model.DisabledRepoUnitsSet([]unit_model.Type{unit_model.TypeAgents})
	assert.Equal(t, "projects_off", code(doer))
}

func TestProjectAddress(t *testing.T) {
	doer := projectsOn(t)
	ctx := t.Context()
	address := func(name string) string {
		t.Helper()
		a, err := freeProjectAddress(ctx, doer, name)
		require.NoError(t, err)
		return a
	}
	assert.Equal(t, "project", address("計画"))
	assert.Equal(t, strings.Repeat("a", 40), address(strings.Repeat("a", 60)))
	assert.Equal(t, "repo1-2", address("Repo1"), "user2/repo1 exists")

	path := gitrepo.RepoLocalPath(gitrepo.CodeRepoByName(doer.Name, "left-behind"))
	require.NoError(t, os.MkdirAll(path, os.ModePerm))
	defer os.RemoveAll(path)
	assert.Equal(t, "left-behind-2", address("Left behind"), "files nobody adopted keep their address")

	rows := []*repo_model.Repository{{OwnerID: doer.ID, OwnerName: doer.Name, Name: "full", LowerName: "full"}}
	for n := 2; n <= maxProjectAddresses; n++ {
		name := fmt.Sprintf("full-%d", n)
		rows = append(rows, &repo_model.Repository{OwnerID: doer.ID, OwnerName: doer.Name, Name: name, LowerName: name})
	}
	require.NoError(t, db.Insert(ctx, rows))
	_, err := freeProjectAddress(ctx, doer, "Full")
	assert.Equal(t, "address_taken", agentErrCode(err))
}

// TestProjectNamed: only a project that was made to its end holds its name.
func TestProjectNamed(t *testing.T) {
	doer := projectsOn(t)
	ctx := t.Context()
	repo := &repo_model.Repository{OwnerID: doer.ID, OwnerName: doer.Name, Name: "cut-short", LowerName: "cut-short", Status: repo_model.RepositoryBeingMigrated}
	require.NoError(t, db.Insert(ctx, repo))
	require.NoError(t, anorak_model.MarkProject(ctx, repo, "Cut short"))
	named := func(ownerID, except int64) bool {
		t.Helper()
		has, err := anorak_model.HasProjectNamed(ctx, ownerID, "CUT short", except)
		require.NoError(t, err)
		return has
	}
	assert.False(t, named(doer.ID, 0))
	repo.Status = repo_model.RepositoryReady
	require.NoError(t, repo_model.UpdateRepositoryColsNoAutoTime(ctx, repo, "status"))
	assert.True(t, named(doer.ID, 0))
	assert.False(t, named(doer.ID, repo.ID), "renaming it to its own name")
	assert.False(t, named(4, 0))
	assert.ErrorIs(t, anorak_model.MarkPipelineRepo(ctx, repo), anorak_model.ErrIsProject)
}

func TestReposSeenBy(t *testing.T) {
	doer := projectsOn(t)
	ctx := t.Context()
	repo := &repo_model.Repository{OwnerID: doer.ID, Owner: doer, OwnerName: doer.Name, Name: "seen", LowerName: "seen", IsPrivate: true}
	require.NoError(t, db.Insert(ctx, repo))
	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	other := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	seen := func(viewer *user_model.User) string {
		t.Helper()
		by, err := anorak_model.ReposSeenBy(ctx, viewer, repo)
		require.NoError(t, err)
		return by[repo.ID]
	}
	assert.Equal(t, anorak_model.SeenByOnlyYou, seen(doer))
	assert.Equal(t, anorak_model.SeenByOthers, seen(admin))
	assert.Equal(t, anorak_model.SeenByOthers, seen(nil))
	require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, repo, other, perm.AccessModeRead))
	assert.Equal(t, anorak_model.SeenByOthers, seen(doer))
	require.NoError(t, repo_service.DeleteCollaboration(ctx, repo, other))
	assert.Equal(t, anorak_model.SeenByOnlyYou, seen(doer))
	team := &organization.TeamRepo{OrgID: 3, TeamID: 1, RepoID: repo.ID}
	require.NoError(t, db.Insert(ctx, team))
	assert.Equal(t, anorak_model.SeenByOthers, seen(doer))
	require.NoError(t, db.DeleteBeans(ctx, team))
	public := *repo
	public.IsPrivate = false
	by, err := anorak_model.ReposSeenBy(ctx, doer, &public)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.SeenByOthers, by[repo.ID])
}
