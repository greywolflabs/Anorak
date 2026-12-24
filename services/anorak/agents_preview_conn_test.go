// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPreviewConnCloseWrite finishes sending only after a write still waiting for the other side, and keeps reading.
func TestPreviewConnCloseWrite(t *testing.T) {
	mine, theirs := newPreviewPipe()
	c := newPreviewConn(mine)
	wrote, finished := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := c.Write([]byte("abc"))
		wrote <- err
	}()
	require.Eventually(t, func() bool { // the write holds the lock, waiting: nobody reads yet
		if c.wmu.TryLock() {
			c.wmu.Unlock()
			return false
		}
		return true
	}, 5*time.Second, time.Millisecond)
	go func() { finished <- c.CloseWrite() }()
	f, err := theirs.ReadFrame(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "abc", string(f))
	require.NoError(t, <-wrote)
	require.NoError(t, <-finished)
	_, err = theirs.ReadFrame(t.Context())
	require.ErrorIs(t, err, io.EOF)

	go func() { _ = theirs.WriteFrame(t.Context(), []byte("still")) }()
	got := make([]byte, 5)
	_, err = io.ReadFull(c, got)
	require.NoError(t, err)
	assert.Equal(t, "still", string(got))
	_, err = c.Write([]byte("more"))
	require.ErrorIs(t, err, errPipeFinished)
}
