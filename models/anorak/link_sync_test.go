// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"gitea.dev/models/unittest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLinkSyncForgetWins(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	state, err := GetLinkSync(ctx, 2, 1)
	require.NoError(t, err)
	require.NoError(t, SetLinkSync(ctx, state)) // made before the sync writes

	state, err = GetLinkSync(ctx, 2, 1)
	require.NoError(t, err)
	require.NoError(t, ForgetLinkSync(ctx, 1, 2)) // a trigger change while the sync plans
	state.Commit, state.Version = "abc", 2
	require.NoError(t, SetLinkSync(ctx, state))
	got, err := GetLinkSync(ctx, 2, 1)
	require.NoError(t, err)
	assert.Zero(t, got.Version, "the forget made meanwhile stays")

	got.Commit, got.Version = "abc", 2
	require.NoError(t, SetLinkSync(ctx, got))
	got, err = GetLinkSync(ctx, 2, 1)
	require.NoError(t, err)
	assert.Equal(t, 2, got.Version, "a sync that began after it records")
	assert.Equal(t, "abc", got.Commit)
}
