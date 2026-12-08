// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"os"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/git/gitcmd"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestUseUpdates: a pinned use is offered production while newer versions change its pipeline or a file it calls, not
// for another pipeline's change; Ask me keeps one offer, which moves with production and goes once nothing is pending.
func TestUseUpdates(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ciRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
	require.NoError(t, anorak_model.MarkPipelineRepo(t.Context(), ciRepo))
	git := func(stdin string, args ...string) string {
		cmd := gitcmd.NewCommand(gitcmd.ToTrustedCmdArgs(args)...).WithRepo(ciRepo).WithStdinBytes([]byte(stdin))
		out, _, err := cmd.WithEnv(append(os.Environ(), "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")).RunStdString(t.Context())
		require.NoError(t, err)
		return strings.TrimSpace(out)
	}
	blob := func(s string) string { return git(s, "hash-object", "-w", "--stdin") }
	commit := func(parent, msg string, files map[string]string) string {
		var tree strings.Builder
		for name, content := range files {
			tree.WriteString("100644 blob " + blob(content) + "\t" + name + "\n")
		}
		args := []string{"commit-tree", "-m", msg}
		if parent != "" {
			args = append(args, "-p", parent)
		}
		return git("", append(args, git(tree.String(), "mktree"))...)
	}
	const build = "on: workflow_dispatch\njobs:\n  test:\n    uses: ./test.yaml\n"
	v1 := commit("", "first", map[string]string{"build.yaml": build, "test.yaml": "on: workflow_call\njobs:\n  t:\n    runs-on: x\n    steps: [{run: a}]\n", "deploy.yaml": "on: push\njobs: {}\n"})
	v2 := commit(v1, "test b", map[string]string{"build.yaml": build, "test.yaml": "on: workflow_call\njobs:\n  t:\n    runs-on: x\n    steps: [{run: b}]\n", "deploy.yaml": "on: push\njobs: {}\n"})
	v3 := commit(v2, "deploy", map[string]string{"build.yaml": build, "test.yaml": "on: workflow_call\njobs:\n  t:\n    runs-on: x\n    steps: [{run: b}]\n", "deploy.yaml": "on: push\njobs: {d: {}}\n"})
	master := git("", "rev-parse", "refs/heads/master")
	git("", "update-ref", "refs/heads/master", v3)
	defer git("", "update-ref", "refs/heads/master", master)

	use := &anorak_model.Trigger{
		OwnerID: 2, RepoID: 1, Name: "build", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefVersion, CIRef: v1, AskUpdates: true,
		Stages: [][]string{{"build.yaml"}}, Events: []*anorak_model.EventConfig{{Type: "push"}}, Enabled: true, CreatedBy: 2,
	}
	require.NoError(t, anorak_model.InsertTrigger(t.Context(), use))

	u, err := PendingUseUpdate(t.Context(), ciRepo, use)
	require.NoError(t, err)
	require.True(t, u.Pending())
	assert.Equal(t, []any{v1, v3, 1}, []any{u.From.Commit, u.To.Commit, len(u.Newer)})
	assert.Equal(t, v2, u.Newer[0].Commit, "the called file's change, not the other pipeline's")

	offerUseUpdates(t.Context(), ciRepo)
	offer := unittest.AssertExistsAndLoadBean(t, &anorak_model.PipelineUpdate{TriggerID: use.ID})
	assert.Equal(t, v3, offer.ToCommit, "production's newest")

	files, more, err := UseUpdateFiles(t.Context(), ciRepo, use, v1, v3)
	require.NoError(t, err)
	assert.False(t, more)
	require.Len(t, files, 1)
	assert.Equal(t, []any{"test.yaml", "update"}, []any{files[0].Path, files[0].Op})
	assert.Contains(t, files[0].After, "run: b")

	use.CIRef = v2 // what's newer only changes another pipeline
	u, err = PendingUseUpdate(t.Context(), ciRepo, use)
	require.NoError(t, err)
	assert.False(t, u.Pending())
	refreshUseOffer(t.Context(), use)
	unittest.AssertNotExistsBean(t, &anorak_model.PipelineUpdate{TriggerID: use.ID})

	use.CIRef, use.AskUpdates = v1, false // Stay on this version asks nothing
	refreshUseOffer(t.Context(), use)
	unittest.AssertNotExistsBean(t, &anorak_model.PipelineUpdate{TriggerID: use.ID})
}
