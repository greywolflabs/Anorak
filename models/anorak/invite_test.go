// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"gitea.dev/models/unittest"
	"gitea.dev/modules/util"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInvites(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()

	i, token, err := CreateInvite(ctx, 1, " friend@example.com ", 7)
	require.NoError(t, err)
	assert.Equal(t, "friend@example.com", i.Email)
	assert.NotContains(t, i.TokenHash, token, "only the hash is kept")
	got, err := GetInviteByToken(ctx, token)
	require.NoError(t, err)
	assert.Equal(t, i.ID, got.ID)
	assert.Equal(t, InviteOpen, got.State())
	_, err = GetInviteByToken(ctx, token+"x")
	require.ErrorIs(t, err, util.ErrNotExist)

	ok, err := ClaimInvite(ctx, i.ID)
	require.NoError(t, err)
	assert.True(t, ok)
	require.NoError(t, SetInviteUsedBy(ctx, i.ID, 2))
	ok, err = ClaimInvite(ctx, i.ID)
	require.NoError(t, err)
	assert.False(t, ok, "a link makes one account")
	got, _ = GetInviteByToken(ctx, token)
	assert.Equal(t, InviteUsed, got.State())
	assert.EqualValues(t, 2, got.UsedByID)
	ok, err = RevokeInvite(ctx, i.ID)
	require.NoError(t, err)
	assert.False(t, ok, "a used invite stays used")

	revoked, _, err := CreateInvite(ctx, 1, "", 7)
	require.NoError(t, err)
	ok, err = RevokeInvite(ctx, revoked.ID)
	require.NoError(t, err)
	assert.True(t, ok)
	ok, err = ClaimInvite(ctx, revoked.ID)
	require.NoError(t, err)
	assert.False(t, ok)

	expired, _, err := CreateInvite(ctx, 1, "", 0)
	require.NoError(t, err)
	assert.Equal(t, InviteExpired, expired.State())
	ok, err = ClaimInvite(ctx, expired.ID)
	require.NoError(t, err)
	assert.False(t, ok)

	all, err := ListInvites(ctx)
	require.NoError(t, err)
	require.Len(t, all, 3)
	assert.Equal(t, expired.ID, all[0].ID, "newest first")
}
