// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package driveplace

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRegistryForget: a login that was under way when the Drive switched back is closed, not kept, and the
// forgotten row never opens again.
func TestRegistryForget(t *testing.T) {
	dialing, finish := make(chan struct{}), make(chan struct{})
	defer test.MockVariableValue(&openSMB, func(context.Context, SMBConfig) (Place, error) {
		close(dialing)
		<-finish
		return OpenFolder(t.TempDir(), []string{"/etc"})
	})()
	key := Key{ID: 987654, Version: 1}
	done := make(chan error)
	go func() {
		_, err := Open(t.Context(), key, Config{Kind: "smb"})
		done <- err
	}()
	<-dialing
	Forget(key.ID)
	close(finish)
	require.ErrorIs(t, <-done, ErrNotFound)
	shared.Lock()
	assert.Nil(t, shared.places[key.ID])
	shared.Unlock()
	_, err := Open(t.Context(), key, Config{Kind: "smb"})
	assert.ErrorIs(t, err, ErrNotFound)
}

// TestRegistryOneLogin: callers opening the same Drive together share one login attempt.
func TestRegistryOneLogin(t *testing.T) {
	var opened atomic.Int32
	gate := make(chan struct{})
	defer test.MockVariableValue(&openSMB, func(context.Context, SMBConfig) (Place, error) {
		opened.Add(1)
		<-gate
		return OpenFolder(t.TempDir(), []string{"/etc"})
	})()
	key := Key{ID: 987655, Version: 1}
	defer Forget(key.ID)
	var wg sync.WaitGroup
	got := make(chan Place, 8)
	for range 8 {
		wg.Go(func() {
			p, err := Open(t.Context(), key, Config{Kind: "smb"})
			assert.NoError(t, err)
			got <- p
		})
	}
	require.Eventually(t, func() bool { shared.Lock(); defer shared.Unlock(); return shared.opening[key.ID] != nil }, 10*time.Second, time.Millisecond)
	close(gate)
	wg.Wait()
	close(got)
	assert.EqualValues(t, 1, opened.Load())
	first := <-got
	for p := range got {
		assert.Same(t, first, p)
	}
}

// TestRegistryCancelledOpener: a login cut short by its own caller's request ending doesn't fail the callers waiting
// for it; they log in themselves.
func TestRegistryCancelledOpener(t *testing.T) {
	var opened atomic.Int32
	dialing, release := make(chan struct{}), make(chan struct{})
	defer test.MockVariableValue(&openSMB, func(ctx context.Context, _ SMBConfig) (Place, error) {
		if opened.Add(1) == 1 {
			close(dialing)
			<-release
			<-ctx.Done()
			return nil, smbError(ctx.Err(), "log in")
		}
		return OpenFolder(t.TempDir(), []string{"/etc"})
	})()
	waiting := make(chan struct{}, 1)
	defer test.MockVariableValue(&openWaiting, func() { waiting <- struct{}{} })()
	key := Key{ID: 987656, Version: 1}
	defer Forget(key.ID)
	short, cancel := context.WithCancel(t.Context())
	first := make(chan error)
	go func() {
		_, err := Open(short, key, Config{Kind: "smb"})
		first <- err
	}()
	<-dialing
	second := make(chan error)
	go func() {
		_, err := Open(t.Context(), key, Config{Kind: "smb"})
		second <- err
	}()
	<-waiting
	cancel()
	close(release)
	require.ErrorIs(t, <-first, ErrUnreachable)
	require.NoError(t, <-second)
	assert.EqualValues(t, 2, opened.Load())
}
