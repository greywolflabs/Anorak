// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveNodeDefinition(t *testing.T) {
	const file = "jobs:\n  review:\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n        with: {engine: claude, prompt: check it, when-no-starter: alice}\n  lint: {runs-on: anorak}\n"
	hash := func(path, node, commit string) string {
		def, err := ResolveNodeDefinition(path, []byte(file), node, commit)
		require.NoError(t, err)
		return def.Hash
	}
	def, err := ResolveNodeDefinition("pipelines/ci.yaml", []byte(file), "review", "commit-1")
	require.NoError(t, err)
	assert.Equal(t, "alice", def.WhenNoStarter)
	assert.Equal(t, def.Hash, hash("pipelines/ci.yaml", "review", "commit-1"))
	assert.NotEqual(t, def.Hash, hash("pipelines/ci.yaml", "review", "commit-2"), "another commit of the pipeline repo, even one with the same tree")
	assert.NotEqual(t, def.Hash, hash("pipelines/ci.yaml", "lint", "commit-1"), "another node")
	assert.NotEqual(t, def.Hash, hash("pipelines/cd.yaml", "review", "commit-1"), "another file")

	_, err = ResolveNodeDefinition("pipelines/ci.yaml", []byte(file), "deploy", "commit-1")
	require.ErrorIs(t, err, ErrNoSuchNode)
	_, err = ResolveNodeDefinition("pipelines/ci.yaml", []byte("jobs: ["), "review", "commit-1")
	require.ErrorIs(t, err, ErrBadDefinition)
}
