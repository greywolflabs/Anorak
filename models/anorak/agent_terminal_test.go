// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strings"
	"sync/atomic"
	"testing"

	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
)

func TestAgentTerminalControl(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	const host = 901
	now := timeutil.TimeStamp(1_000_000)

	gen, ok, err := ClaimAgentTerminalControl(ctx, host, "a", "http://a/", now, now+30)
	require.NoError(t, err)
	require.True(t, ok)
	assert.EqualValues(t, 1, gen)
	_, ok, err = ClaimAgentTerminalControl(ctx, host, "b", "http://b/", now+10, now+40)
	require.NoError(t, err)
	assert.False(t, ok, "a live claim isn't fenced")

	ok, err = RenewAgentTerminalControl(ctx, host, "a", 1, now+10, now+40)
	require.NoError(t, err)
	assert.True(t, ok)
	for _, other := range []struct {
		process string
		gen     int64
	}{{"b", 1}, {"a", 2}} {
		ok, err = RenewAgentTerminalControl(ctx, host, other.process, other.gen, now+10, now+40)
		require.NoError(t, err)
		assert.False(t, ok, "only the claim's own process and generation renew it")
	}

	// once expired, another process takes it with the next generation, and the old one can neither renew nor release it
	gen, ok, err = ClaimAgentTerminalControl(ctx, host, "b", "http://b/", now+40, now+70)
	require.NoError(t, err)
	require.True(t, ok)
	assert.EqualValues(t, 2, gen)
	ok, err = RenewAgentTerminalControl(ctx, host, "a", 1, now+41, now+71)
	require.NoError(t, err)
	assert.False(t, ok)
	require.NoError(t, ReleaseAgentTerminalControl(ctx, host, "a", 1))
	c, has, err := GetAgentTerminalControl(ctx, host)
	require.NoError(t, err)
	require.True(t, has)
	assert.True(t, c.Live(now+41))
	assert.Equal(t, "http://b/", c.Endpoint)

	// released, the row keeps its generation, so the next claim's is new, at once
	require.NoError(t, ReleaseAgentTerminalControl(ctx, host, "b", 2))
	c, has, err = GetAgentTerminalControl(ctx, host)
	require.NoError(t, err)
	require.True(t, has, "a released claim keeps its row")
	assert.False(t, c.Live(now+41))
	gen, ok, err = ClaimAgentTerminalControl(ctx, host, "a", "http://a/", now+42, now+72)
	require.NoError(t, err)
	require.True(t, ok)
	assert.EqualValues(t, 3, gen)

	// of concurrent first claims, one wins
	var won atomic.Int32
	var g errgroup.Group
	for range 8 {
		g.Go(func() error {
			_, ok, err := ClaimAgentTerminalControl(ctx, 902, "p", "http://p/", now, now+30)
			if ok {
				won.Add(1)
			}
			return err
		})
	}
	require.NoError(t, g.Wait())
	assert.EqualValues(t, 1, won.Load())
}

func TestAgentTerminalToken(t *testing.T) {
	g := AgentTerminalGrant{Host: 3, Person: 2, Repo: 7, Generation: 9, Expires: 1_000_300}
	token := AgentTerminalToken(g)
	for _, rule := range agent.BuiltinRules {
		if rule.Name == "anorak_terminal_token" {
			assert.Regexp(t, "^"+rule.Pattern+"$", token, "the redaction rule matches it")
		}
	}
	got, ok := AgentTerminalTokenGrant(token)
	require.True(t, ok)
	assert.Equal(t, g, got)
	for _, bad := range []string{token[:len(token)-1] + "0", strings.ToUpper(token), "anorak-push-" + token[len(agent.TerminalTokenPrefix):], token + "0"} {
		if bad == token {
			continue
		}
		_, ok := AgentTerminalTokenGrant(bad)
		assert.False(t, ok, bad)
	}
}
