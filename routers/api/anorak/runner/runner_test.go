// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	runner_client "gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestServeSavedWork answers a fetched save whole only when the check after its bundle passes; otherwise the host's
// client gets an answer cut before its closing boundary, and keeps nothing.
func TestServeSavedWork(t *testing.T) {
	bundle := []byte("a saved bundle")
	sum := sha256.Sum256(bundle)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, revoked := int64(1), strings.HasSuffix(r.URL.Path, "/2")
		if revoked {
			id = 2
		}
		meta := &agent.SavedWorkMetadata{
			SavedWork: agent.SavedWork{ID: id, Tasks: []int64{}, Size: int64(len(bundle)), Checksum: hex.EncodeToString(sum[:])},
			Manifest:  &agent.SaveManifest{Version: agent.SaveManifestVersion, Kind: agent.WorkspaceMirror},
		}
		serveSavedWork(w, r, meta, bytes.NewReader(bundle), func(context.Context) error {
			if revoked {
				return errors.New("the lease ended")
			}
			return nil
		})
	}))
	defer srv.Close()
	c := runner_client.NewClient(srv.URL, "uuid", "token")

	var got bytes.Buffer
	meta, err := c.FetchSavedWork(t.Context(), "att", 1, 1, &got)
	require.NoError(t, err)
	assert.Equal(t, bundle, got.Bytes())
	assert.Equal(t, agent.WorkspaceMirror, meta.Manifest.Kind)
	_, err = c.FetchSavedWork(t.Context(), "att", 1, 2, io.Discard)
	assert.ErrorIs(t, err, runner_client.ErrUnexpectedAnswer)
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// TestServeSavedWorkDeadline cuts a fetch at its deadline when the host stopped reading and the server's write is
// blocked on it: the connection's deadline is the only way out.
func TestServeSavedWorkDeadline(t *testing.T) {
	defer test.MockVariableValue(&anorak_service.AgentSaveFetchDeadline, 100*time.Millisecond)()
	const size = 256 * 1024 * 1024 // far more than the connection buffers
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		meta := &agent.SavedWorkMetadata{SavedWork: agent.SavedWork{ID: 1, Tasks: []int64{}, Size: size, Checksum: strings.Repeat("0", 64)}, Manifest: &agent.SaveManifest{Version: agent.SaveManifestVersion}}
		serveSavedWork(w, r, meta, io.LimitReader(zeros{}, size), func(context.Context) error { return nil })
	}))
	defer srv.Close()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	require.NoError(t, err)
	defer conn.Close()
	_, err = io.WriteString(conn, "GET /saved/1 HTTP/1.1\r\nHost: anorak\r\n\r\n") // and never read the answer
	require.NoError(t, err)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the fetch outlived its deadline")
	}
}
