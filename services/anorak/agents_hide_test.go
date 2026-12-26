// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git/gitcmd"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestUploadPackHideConfig: a fetch hides each journal from whom TaskHidden hides its task.
func TestUploadPackHideConfig(t *testing.T) {
	f := newAgentsFixture(t)
	node := &anorak_model.AgentTask{OwnerID: f.repo.OwnerID, RepoID: f.repo.ID, Index: 91, Title: "node", Status: agent.StatusDone, CreatorID: 2, DriverID: 2, NodeRunID: 5, Unlisted: true}
	pull := &anorak_model.AgentTask{OwnerID: f.repo.OwnerID, RepoID: f.repo.ID, Index: 92, Title: "reviews", Status: agent.StatusIdle, CreatorID: 2, DriverID: 2, PullID: 2, Unlisted: true}
	require.NoError(t, db.Insert(f.ctx, node, pull))
	reads := func(units ...unit_model.Type) access_model.Permission {
		p := access_model.Permission{AccessMode: perm.AccessModeRead}
		list := []*repo_model.RepoUnit{{Type: unit_model.TypeCode}}
		for _, u := range units {
			list = append(list, &repo_model.RepoUnit{Type: u})
		}
		p.SetUnitsWithDefaultAccessMode(list, perm.AccessModeRead)
		return p
	}
	for name, c := range map[string]struct {
		perm   access_model.Permission
		hidden []*anorak_model.AgentTask
	}{
		"code only":     {reads(), []*anorak_model.AgentTask{node, pull}},
		"pull requests": {reads(unit_model.TypePullRequests), []*anorak_model.AgentTask{node}},
		"Actions":       {reads(unit_model.TypeActions), []*anorak_model.AgentTask{pull}},
		"both":          {reads(unit_model.TypeActions, unit_model.TypePullRequests), nil},
	} {
		hide, err := UploadPackHideConfig(f.ctx, f.repo, c.perm)
		require.NoError(t, err)
		for _, task := range []*anorak_model.AgentTask{node, pull} {
			hidden := slices.Contains(c.hidden, task)
			assert.Equal(t, hidden, TaskHidden(c.perm, task), "%s: task %d", name, task.Index)
			assert.Equal(t, hidden, slices.Contains(hide, "transfer.hideRefs="+agent.TaskRef(task.Index)), "%s: task %d's journal", name, task.Index)
		}
		if c.hidden == nil {
			assert.Empty(t, hide, name)
		} else {
			assert.Contains(t, hide, "uploadpack.allowAnySHA1InWant=false", name)
		}
	}
}

// TestHideRefsConfig: upload-pack with the config, run without GIT_PROTOCOL as its transports run it, hides a journal's ref
// and refuses its commit by ID, while the visible refs are still fetched, whatever protocol the client asks for.
func TestHideRefsConfig(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	src := filepath.Join(dir, "src")
	git := func(in string, cmd *gitcmd.Command) (string, error) {
		out, stderr, err := cmd.AddConfig("user.name", "t").AddConfig("user.email", "t@t").WithDir(in).RunStdString(ctx)
		return strings.TrimSpace(out + stderr), err
	}
	must := func(in string, cmd *gitcmd.Command) string {
		t.Helper()
		out, err := git(in, cmd)
		require.NoError(t, err, out)
		return out
	}
	must(dir, gitcmd.NewCommand("init", "-q", "-b", "main").AddDynamicArguments(src))
	must(src, gitcmd.NewCommand("commit", "-q", "--allow-empty", "-m", "one"))
	tree := must(src, gitcmd.NewCommand("rev-parse", "HEAD^{tree}"))
	journal := must(src, gitcmd.NewCommand("commit-tree", "-m", "journal").AddDynamicArguments(tree))
	must(src, gitcmd.NewCommand("update-ref").AddDynamicArguments(agent.TaskRef(7), journal))

	assert.Empty(t, hideRefsConfig(nil))
	uploadPack := "env -u GIT_PROTOCOL git"
	for _, kv := range hideRefsConfig([]int64{7}) {
		uploadPack += " -c " + kv
	}
	uploadPack += " upload-pack"
	for _, version := range []string{"0", "2"} {
		dst := filepath.Join(dir, "v"+version)
		must(dir, gitcmd.NewCommand("init", "-q").AddDynamicArguments(dst))
		refs := must(dst, gitcmd.NewCommand("ls-remote").AddConfig("protocol.version", version).AddOptionValues("--upload-pack", uploadPack).AddDynamicArguments(src))
		assert.Contains(t, refs, "refs/heads/main")
		assert.NotContains(t, refs, "refs/anorak/", "protocol v%s", version)
		out, err := git(dst, gitcmd.NewCommand("fetch", "-q").AddConfig("protocol.version", version).AddOptionValues("--upload-pack", uploadPack).AddDynamicArguments(src, journal))
		assert.Error(t, err, "protocol v%s fetches the journal by ID: %s", version, out)
		must(dst, gitcmd.NewCommand("fetch", "-q").AddConfig("protocol.version", version).AddOptionValues("--upload-pack", uploadPack).AddDynamicArguments(src, "main"))
		assert.Equal(t, must(src, gitcmd.NewCommand("rev-parse", "main")), must(dst, gitcmd.NewCommand("rev-parse", "FETCH_HEAD")))
	}
}
