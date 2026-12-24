// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package driveplace

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"gitea.dev/modules/egress/policy"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/cloudsoda/go-smb2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSMBErrors(t *testing.T) {
	for _, c := range []struct {
		err  error
		op   string
		want error
	}{
		{&smb2.ResponseError{Code: statusLogonFailure}, "log in", ErrLoginRefused},
		{&smb2.ResponseError{Code: statusAccountDisabled}, "log in", ErrLoginRefused},
		{&os.PathError{Op: "open", Path: "x", Err: os.ErrPermission}, "open the share", ErrLoginRefused},
		{&os.PathError{Op: "open", Path: "x", Err: os.ErrPermission}, "write", ErrNotWritable},
		{&os.PathError{Op: "open", Path: "x", Err: os.ErrPermission}, "read", ErrOther},
		{&os.PathError{Op: "open", Path: "x", Err: os.ErrNotExist}, "read", ErrNotFound},
		{&os.PathError{Op: "open", Path: "x", Err: os.ErrExist}, "write", ErrExists},
		{&os.LinkError{Op: "rename", Old: "x", New: "x", Err: os.ErrExist}, "write", ErrExists}, // RenameNoReplace onto a taken name
		{&smb2.ResponseError{Code: statusBadNetworkName}, "open the share", ErrNotFound},
		{&smb2.ResponseError{Code: statusDiskFull}, "write", ErrNoSpace},
		{&smb2.ResponseError{Code: statusMediaWriteProtected}, "write", ErrNotWritable},
		{&smb2.ResponseError{Code: statusPathNotCovered}, "list", ErrOther},
		{&smb2.TransportError{Err: io.EOF}, "list", ErrUnreachable},
		{context.DeadlineExceeded, "list", ErrUnreachable},
		{newError(ErrChanged, "x"), "write", ErrChanged},
	} {
		got := smbError(c.err, c.op)
		assert.ErrorIs(t, got, c.want, "%v while %s", c.err, c.op)
		assert.NotContains(t, Message(got), "x", "the reader's message has no server text")
	}
	assert.True(t, isBroken(&smb2.TransportError{Err: io.EOF}))
	assert.False(t, isBroken(&smb2.ResponseError{Code: statusLogonFailure}))
	assert.True(t, canRetry(&net.OpError{Op: "read", Err: syscall.ECONNRESET}))
	assert.True(t, isBroken(context.DeadlineExceeded), "an abandoned request drops the session")
	assert.False(t, canRetry(context.DeadlineExceeded), "but isn't retried")
	assert.False(t, canRetry(&net.OpError{Op: "dial", Err: policy.ErrDenied}))
	assert.Equal(t, "login_refused", KindName(smbError(&smb2.ResponseError{Code: statusLogonFailure}, "log in")))
}

// TestSMBDial: every connection goes through the outbound policy, which refuses a lab address ALLOWED_HOST_LIST
// doesn't name before a packet leaves; a server that hangs up is unreachable, and no error carries the password.
func TestSMBDial(t *testing.T) {
	defer test.MockVariableValue(&setting.Security.AllowedHostList, "")()
	defer test.MockVariableValue(&setting.Security.EgressMode, "")()
	const password = "pa55-word-never-shown"
	cfg := SMBConfig{Address: SMBAddress{Host: "192.168.77.7", Port: smbPort, Share: "team"}, User: `LAB\anorak`, Password: password}
	_, err := OpenSMB(t.Context(), cfg)
	require.ErrorIs(t, err, ErrUnreachable)
	assert.Contains(t, err.Error(), "ALLOWED_HOST_LIST")

	dialed := 0
	cfg.Dial = func(_ context.Context, _, addr string) (net.Conn, error) {
		dialed++
		assert.Equal(t, "192.168.77.7:445", addr)
		client, server := net.Pipe()
		go func() {
			_, _ = server.Read(make([]byte, 64))
			_ = server.Close()
		}()
		return client, nil
	}
	_, err = OpenSMB(t.Context(), cfg)
	require.ErrorIs(t, err, ErrUnreachable)
	assert.Equal(t, 1, dialed)
	assert.NotContains(t, err.Error(), password)
	assert.NotContains(t, Message(err), "192.168")
}

// TestSMBSessionCap: logins under way count against the four a Drive may hold, also when callers arrive together.
func TestSMBSessionCap(t *testing.T) {
	var logins atomic.Int32
	started, gate := make(chan struct{}, 10), make(chan struct{})
	p := &smbPlace{}
	p.login = func(context.Context) (*smbSession, error) {
		logins.Add(1)
		started <- struct{}{}
		<-gate
		return &smbSession{}, nil
	}
	var wg sync.WaitGroup
	got := make(chan *smbSession, 10)
	for range 10 {
		wg.Go(func() {
			s, err := p.acquire(t.Context())
			assert.NoError(t, err)
			got <- s
		})
	}
	for range maxSessions {
		select {
		case <-started:
		case <-time.After(10 * time.Second):
			t.Fatal("the logins didn't start")
		}
	}
	close(gate)
	wg.Wait()
	close(got)
	assert.EqualValues(t, maxSessions, logins.Load())
	assert.Len(t, p.sessions, maxSessions)
	for s := range got {
		p.release(s, nil)
	}
	p.reaper.Stop()
}

// TestSMBCloseWakes: closing a place lets callers waiting for a login slot go at once.
func TestSMBCloseWakes(t *testing.T) {
	started, gate := make(chan struct{}, maxSessions), make(chan struct{})
	p := &smbPlace{}
	p.login = func(context.Context) (*smbSession, error) {
		started <- struct{}{}
		<-gate
		return nil, errors.New("no share here")
	}
	var logins sync.WaitGroup
	defer logins.Wait()
	defer close(gate)
	for range maxSessions {
		logins.Go(func() { _, _ = p.acquire(t.Context()) })
		<-started
	}
	waited := make(chan error)
	go func() {
		_, err := p.acquire(t.Context())
		waited <- err
	}()
	require.Eventually(t, func() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.dialDone != nil }, 10*time.Second, time.Millisecond)
	require.NoError(t, p.Close())
	select {
	case err := <-waited:
		assert.ErrorIs(t, err, ErrUnreachable)
	case <-time.After(10 * time.Second):
		t.Fatal("a waiting caller stayed blocked after Close")
	}
}
