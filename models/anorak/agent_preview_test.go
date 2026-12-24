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
	require.NoError(t, EnsurePortAddresses(ctx, 100, 102))
	require.NoError(t, EnsurePortAddresses(ctx, 100, 102))
	ports := func(user int64, at timeutil.TimeStamp) (ps []int) {
		rows, err := PortAddressCandidates(ctx, user, at)
		require.NoError(t, err)
		for _, r := range rows {
			ps = append(ps, r.Port)
		}
		return ps
	}
	assert.Equal(t, []int{100, 101, 102}, ports(5, now))
	byPort := func(p int) *AgentPreviewAddress {
		return unittest.AssertExistsAndLoadBean(t, &AgentPreviewAddress{Port: p, Label: ""})
	}

	won, err := ClaimAgentPreviewAddress(ctx, byPort(102).ID, "run-a", 3000, 5, "p1", now, now+30)
	require.NoError(t, err)
	require.True(t, won)
	won, err = ClaimAgentPreviewAddress(ctx, byPort(102).ID, "run-b", 3000, 6, "p2", now+1, now+31)
	require.NoError(t, err)
	assert.False(t, won, "a live claim holds")
	a, err := AgentPreviewAddressOf(ctx, "run-a", 3000, now+1)
	require.NoError(t, err)
	require.NotNil(t, a)
	assert.Equal(t, 102, a.Port)
	assert.Equal(t, []int{100, 101}, ports(5, now+1))

	ok, err := RenewAgentPreviewAddress(ctx, a.ID, "run-a", 3000, "p2", now+10, now+40)
	require.NoError(t, err)
	assert.False(t, ok, "only the holder renews")
	ok, err = RenewAgentPreviewAddress(ctx, a.ID, "run-a", 3000, "p1", now+10, now+40)
	require.NoError(t, err)
	assert.True(t, ok)

	// p1 stops renewing: once expired, another process may claim, and p1's late renewal fails
	assert.Equal(t, []int{102, 100, 101}, ports(5, now+40), "the person's last port first")
	won, err = ClaimAgentPreviewAddress(ctx, a.ID, "run-b", 4000, 6, "p2", now+40, now+70)
	require.NoError(t, err)
	require.True(t, won)
	ok, err = RenewAgentPreviewAddress(ctx, a.ID, "run-a", 3000, "p1", now+41, now+71)
	require.NoError(t, err)
	assert.False(t, ok)
	a, err = AgentPreviewAddressOf(ctx, "run-a", 3000, now+41)
	require.NoError(t, err)
	assert.Nil(t, a)

	label, err := InsertLabelAddress(ctx, "abc", "run-b", 4001, 6, "p2", now+70)
	require.NoError(t, err)
	got, err := GetAgentPreviewAddressByLabel(ctx, "abc")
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
	won, err = RedeemAgentPreviewPass(ctx, late, PreviewSecretHash("c"), now+61)
	require.NoError(t, err)
	assert.False(t, won, "a pass lasts a minute")
	won, err = RedeemAgentPreviewPass(ctx, &AgentPreviewPass{ID: "pass3", SessionID: "sess", AppID: "run-b", AppPort: 4000}, "", now)
	require.NoError(t, err)
	assert.False(t, won)

	// the run ends: its passes go, its port is freed for the person who used it, its label goes
	require.NoError(t, DeleteAgentAppPreviews(ctx, "run-b"))
	freed := byPort(102)
	assert.Empty(t, freed.AppID)
	assert.EqualValues(t, 6, freed.UserID)
	got, err = GetAgentPreviewAddressByLabel(ctx, "abc")
	require.NoError(t, err)
	assert.Nil(t, got)
	n, err := db.GetEngine(ctx).Count(new(AgentPreviewPass))
	require.NoError(t, err)
	assert.Zero(t, n)
}
