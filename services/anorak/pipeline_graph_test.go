// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"gitea.dev/models/unittest"
	"gitea.dev/modules/git"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPipelineFileReader(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
	run("init", "-q")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "pipelines"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".gitea", "workflows"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pipelines", "plain.yaml"), []byte("jobs: {}\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pipelines", "exec.yaml"), []byte("jobs: {}\n"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitea", "workflows", "ci.yml"), []byte("on: push\n"), 0o644))
	require.NoError(t, os.Symlink("../.gitea/workflows/ci.yml", filepath.Join(dir, "pipelines", "link.yaml")))
	run("add", "-A")
	run("commit", "-q", "-m", "files")

	gitRepo, err := git.OpenRepositoryLocal(t.Context(), dir)
	require.NoError(t, err)
	defer gitRepo.Close()
	commit, err := gitRepo.GetCommit(t.Context(), "HEAD")
	require.NoError(t, err)
	read := pipelineFileReader(t.Context(), gitRepo, commit)

	for _, p := range []string{"pipelines/plain.yaml", "pipelines/exec.yaml"} {
		content, err := read(p)
		require.NoError(t, err, p)
		assert.Equal(t, "jobs: {}\n", string(content), p)
	}
	_, err = read("pipelines/link.yaml")
	assert.ErrorContains(t, err, "isn't a regular file")
	content, err := read(".gitea/workflows/ci.yml")
	require.NoError(t, err, "any YAML file of the pipeline repo, which a pipeline file may call")
	assert.Equal(t, "on: push\n", string(content))
	for _, p := range []string{"pipelines/../.gitea/workflows/ci.yml", "./pipelines/plain.yaml", "/pipelines/plain.yaml", "pipelines/notes.txt"} {
		_, err := read(p)
		assert.ErrorContains(t, err, "isn't a YAML or node file", p)
	}
}

func TestRunnerLabels(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	labels, err := runnerLabels(t.Context(), 1)
	require.NoError(t, err)
	assert.True(t, labels.Known)
	assert.Contains(t, labels.Names, "runner_to_be_deleted", "user 1's own runner")
	assert.True(t, slices.ContainsFunc(labels.Runners, func(r []string) bool { return slices.Contains(r, "runner_to_be_deleted") }), "its own label set")
}
