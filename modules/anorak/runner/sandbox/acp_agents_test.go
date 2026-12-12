// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build unix

package sandbox

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner/acpinstall"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUseACPAgent(t *testing.T) {
	t.Cleanup(func() { agent.SetACPAgents(nil, "") })
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := []byte("#!/bin/sh\n")
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "goose", Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}))
	_, _ = tw.Write(body)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	archive := buf.Bytes()
	sum := sha256.Sum256(archive)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive) }))
	defer srv.Close()
	platform := acpinstall.Platform()
	if platform == "" {
		t.Skip("no ACP list name for this machine")
	}
	pin := agent.ACPAgent{
		ID: "goose", Name: "goose", Version: "1.62.0", Revision: 1, Kind: agent.ACPBinary, SignIn: []string{"configure"},
		Downloads: map[string]agent.ACPDownload{platform: {URL: srv.URL + "/g.tar.gz", SHA256: hex.EncodeToString(sum[:]), Source: agent.SourceList, Cmd: "./goose"}},
	}
	root := t.TempDir()
	digest, err := acpinstall.Install(t.Context(), srv.Client(), root, pin, platform, acpinstall.DefaultLimits)
	require.NoError(t, err)

	off := &AdminConfig{Mode: ModeAccount, Engines: map[string]string{"claude": "/bin/true"}}
	_, err = off.useACPAgent("goose", root, digest)
	require.ErrorContains(t, err, "hasn't let it")

	c := &AdminConfig{Mode: ModeAccount, ACPAgents: true, Engines: map[string]string{"claude": "/bin/true"}}
	_, err = c.useACPAgent("claude", root, digest)
	require.Error(t, err, "a configured engine stays the admin's program")
	release, err := c.useACPAgent("goose", root, digest)
	require.NoError(t, err)
	defer release()
	assert.Contains(t, c.Engines["goose"], "/goose/1.62.0-r1/files/goose")
	e, ok := agent.EngineByName("goose")
	require.True(t, ok)
	assert.Equal(t, []string{"configure"}, e.SignArgs(agent.EngineLogin), "the launcher signs in with the pin's command")

	shared := &AdminConfig{ACPAgents: true}
	_, err = shared.useACPAgent("goose", root, digest)
	require.ErrorIs(t, err, acpinstall.ErrChanged, "outside the account's own host, the person's own files are refused")
	assert.ErrorContains(t, err, "the person can change")
}
