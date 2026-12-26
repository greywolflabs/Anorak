// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"sync/atomic"
	"testing"

	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
)

func TestAgentPreviewAddresses(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	now := timeutil.TimeStamp(1_000_000)
	a, err := InsertLabelAddress(ctx, "abc", "run-a", 3000, 5, "p1", now+30)
	require.NoError(t, err)
	_, err = InsertLabelAddress(ctx, "abc", "run-b", 3000, 6, "p2", now+31)
	assert.Error(t, err, "a label is one address")
	got, err := AgentPreviewAddressOf(ctx, "run-a", 3000, now+1)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, a.ID, got.ID)

	ok, err := RenewAgentPreviewAddress(ctx, a.ID, "run-a", 3000, "p2", now+10, now+40)
	require.NoError(t, err)
	assert.False(t, ok, "only the holder renews")
	ok, err = RenewAgentPreviewAddress(ctx, a.ID, "run-a", 3000, "p1", now+10, now+40)
	require.NoError(t, err)
	assert.True(t, ok)

	// p1 stops renewing: once expired the run's port has no address, and p1's late renewal fails
	got, err = AgentPreviewAddressOf(ctx, "run-a", 3000, now+41)
	require.NoError(t, err)
	assert.Nil(t, got)
	ok, err = RenewAgentPreviewAddress(ctx, a.ID, "run-a", 3000, "p1", now+41, now+71)
	require.NoError(t, err)
	assert.False(t, ok)
	require.NoError(t, ReleaseAgentPreviewAddress(ctx, a.ID, "run-a", 3000, "p2"))
	unittest.AssertExistsAndLoadBean(t, &AgentPreviewAddress{ID: a.ID}) // only its holder removes it
	require.NoError(t, ReleaseAgentPreviewAddress(ctx, a.ID, "run-a", 3000, "p1"))
	unittest.AssertNotExistsBean(t, &AgentPreviewAddress{ID: a.ID})

	label, err := InsertLabelAddress(ctx, "def", "run-b", 4001, 6, "p2", now+70)
	require.NoError(t, err)
	got, err = GetAgentPreviewAddressByLabel(ctx, "def")
	require.NoError(t, err)
	assert.Equal(t, label.ID, got.ID)

	p := &AgentPreviewPass{ID: "pass1", SecretHash: PreviewSecretHash("s"), AppID: "run-b", AppPort: 4000, UserID: 6, SessionID: "sess", CreatedUnix: now, ExpiresUnix: now + 60}
	require.NoError(t, InsertAgentPreviewPass(ctx, p, now))
	assert.True(t, PreviewSecretMatches("s", p.SecretHash))
	assert.False(t, PreviewSecretMatches("t", p.SecretHash))
	var wins atomic.Int32
	var g errgroup.Group
	for range 4 {
		g.Go(func() error {
			won, err := RedeemAgentPreviewPass(ctx, p, PreviewSecretHash("c"), now+1)
			if won {
				wins.Add(1)
			}
			return err
		})
	}
	require.NoError(t, g.Wait())
	assert.EqualValues(t, 1, wins.Load(), "a pass is redeemed once")
	late := &AgentPreviewPass{ID: "pass2", SecretHash: PreviewSecretHash("s"), AppID: "run-b", AppPort: 4000, UserID: 6, SessionID: "sess", CreatedUnix: now, ExpiresUnix: now + 60}
	require.NoError(t, InsertAgentPreviewPass(ctx, late, now))
	won, err := RedeemAgentPreviewPass(ctx, late, PreviewSecretHash("c"), now+61)
	require.NoError(t, err)
	assert.False(t, won, "a pass lasts a minute")
	won, err = RedeemAgentPreviewPass(ctx, &AgentPreviewPass{ID: "pass3", SessionID: "sess", AppID: "run-b", AppPort: 4000}, "", now)
	require.NoError(t, err)
	assert.False(t, won)

	// the run ends: its passes and its label go
	require.NoError(t, DeleteAgentAppPreviews(ctx, "run-b"))
	got, err = GetAgentPreviewAddressByLabel(ctx, "def")
	require.NoError(t, err)
	assert.Nil(t, got)
	n, err := db.GetEngine(ctx).Count(new(AgentPreviewPass))
	require.NoError(t, err)
	assert.Zero(t, n)
}
