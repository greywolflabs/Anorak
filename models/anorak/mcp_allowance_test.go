// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"gitea.dev/models/unittest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMCPAllowance(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	ok, err := MCPProgramAllowed(ctx, 2, 1, "github", "d1")
	require.NoError(t, err)
	assert.False(t, ok)

	require.NoError(t, AllowMCPProgram(ctx, 2, 1, "github", "d1", "{}"))
	require.NoError(t, AllowMCPProgram(ctx, 2, 1, "github", "d2", "{}"))
	ok, _ = MCPProgramAllowed(ctx, 2, 1, "github", "d1")
	assert.False(t, ok, "a new yes replaces the old one")
	ok, _ = MCPProgramAllowed(ctx, 2, 1, "github", "d2")
	assert.True(t, ok)
	ok, _ = MCPProgramAllowed(ctx, 4, 1, "github", "d2")
	assert.False(t, ok, "only the person who gave it")

	require.NoError(t, RemoveMCPAllowance(ctx, 2, 1, "github"))
	a, err := GetMCPAllowance(ctx, 2, 1, "github")
	require.NoError(t, err)
	assert.Nil(t, a)
}
