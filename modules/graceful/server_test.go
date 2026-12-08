// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package graceful

import (
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestWrappedConnWriteDeadline holds the per-write deadlines to a write deadline set on the connection, before a write
// or while it is blocked, until it is cleared, so a write blocked on a peer that stopped reading ends at it.
func TestWrappedConnWriteDeadline(t *testing.T) {
	client, peer := net.Pipe()
	defer client.Close()
	defer peer.Close()
	conn := &wrappedConn{Conn: client, server: &Server{PerWriteTimeout: time.Hour, PerWritePerKbTimeout: time.Hour}}
	blockedWrite := func(set func()) error {
		done := make(chan error, 1)
		go func() {
			_, err := conn.Write(make([]byte, 64*1024)) // nobody reads it
			done <- err
		}()
		set()
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			require.FailNow(t, "the per-write deadline passed the connection's")
			return nil
		}
	}

	require.NoError(t, conn.SetWriteDeadline(time.Now().Add(50*time.Millisecond)))
	require.ErrorIs(t, blockedWrite(func() {}), os.ErrDeadlineExceeded)
	require.NoError(t, conn.SetWriteDeadline(time.Time{}))
	assert.True(t, conn.limit.IsZero(), "cleared, the per-write deadlines apply again")
	err := blockedWrite(func() {
		_, err := io.ReadFull(peer, make([]byte, 1)) // the write has applied its own deadline and started
		assert.NoError(t, err)
		assert.NoError(t, conn.SetWriteDeadline(time.Now().Add(50*time.Millisecond)))
	})
	require.ErrorIs(t, err, os.ErrDeadlineExceeded, "one set during the write ends it too")
}
