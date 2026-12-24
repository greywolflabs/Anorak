// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package session_test

import (
	"testing"

	"gitea.dev/models/auth"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/json"
	"gitea.dev/modules/session"

	_ "gitea.dev/models"

	chi_session "gitea.com/go-chi/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	unittest.MainTest(m)
}

// TestVirtualStoreOverlappingRequests has two requests of one session overlap: the slower one saves only what it changed.
func TestVirtualStoreOverlappingRequests(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	const sid, newSID = "0123456789abcdef", "fedcba9876543210"
	for _, kind := range []string{"memory", "file", "db"} {
		t.Run(kind, func(t *testing.T) {
			config, err := json.Marshal(chi_session.Options{Provider: kind, ProviderConfig: t.TempDir()})
			require.NoError(t, err)
			p := &session.VirtualSessionProvider{}
			require.NoError(t, p.Init(3600, string(config)))
			start := func(sid string) session.RawStore {
				s, err := p.Read(sid)
				require.NoError(t, err)
				return s
			}

			first := start(sid)
			require.NoError(t, first.Set("uid", int64(2)))
			require.NoError(t, first.Set("open", "1:0"))
			require.NoError(t, first.Set("once", "code"))
			require.NoError(t, first.Release())

			reads, writes, click := start(sid), start(sid), start(sid)
			assert.Equal(t, "1:0", reads.Get("open"))
			require.NoError(t, click.Set("open", "1:1"))
			require.NoError(t, click.Delete("once"))
			assert.Nil(t, click.Get("once"))
			require.NoError(t, click.Release())
			require.NoError(t, writes.Set("other", "kept"))
			require.NoError(t, writes.Release())
			require.NoError(t, reads.Release())
			require.NoError(t, first.Release(), "a second release saves nothing again")

			now := start(sid)
			assert.Equal(t, []any{int64(2), "1:1", nil, "kept"}, []any{now.Get("uid"), now.Get("open"), now.Get("once"), now.Get("other")})

			slow := start(sid)
			moved, err := p.Regenerate(sid, newSID)
			require.NoError(t, err)
			require.NoError(t, moved.Set("open", "1:0"))
			require.NoError(t, moved.Release())
			if kind != "memory" { // there every request holds the one session
				require.NoError(t, slow.Set("open", "1:1"))
			}
			require.NoError(t, slow.Release())
			assert.Nil(t, start(sid).Get("uid"), "a session moved to a new ID stays gone")
			assert.Equal(t, "1:0", start(newSID).Get("open"))

			slow, out := start(newSID), start(newSID)
			require.NoError(t, out.Flush())
			require.NoError(t, p.Destroy(newSID))
			require.NoError(t, out.Release())
			require.NoError(t, slow.Set("open", "1:1"))
			require.NoError(t, slow.Release())
			assert.Nil(t, start(newSID).Get("uid"), "a session signed out of stays gone")
		})
	}
}

func TestDBSessionExpiry(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	const sid = "00112233445566aa"
	p := &session.VirtualSessionProvider{}
	require.NoError(t, p.Init(3600, `{"Provider":"db"}`))
	s, err := p.Read(sid)
	require.NoError(t, err)
	require.NoError(t, s.Set("uid", int64(2)))
	require.NoError(t, s.Release())

	read := func() *auth.Session {
		row, err := auth.ReadSession(t.Context(), sid)
		require.NoError(t, err)
		return row
	}
	use := func(age int64) (uid any, renewed bool) {
		row := read()
		old := row.Expiry.Add(-age)
		_, err := db.GetEngine(t.Context()).ID(sid).Cols("expiry").Update(&auth.Session{Expiry: old})
		require.NoError(t, err)
		s, err := p.Read(sid)
		require.NoError(t, err)
		uid = s.Get("uid")
		require.NoError(t, s.Release())
		after := read()
		assert.Equal(t, row.Data, after.Data)
		return uid, after.Expiry > old
	}
	uid, renewed := use(1800)
	assert.Equal(t, []any{int64(2), true}, []any{uid, renewed}, "a request that changes nothing still counts as a use")
	uid, renewed = use(7200)
	assert.Equal(t, []any{nil, false}, []any{uid, renewed}, "an expired session stays expired")
}
