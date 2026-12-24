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
	"slices"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner/acpinstall"
	"gitea.dev/modules/test"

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

func TestUsePinnedEngine(t *testing.T) {
	t.Cleanup(func() { agent.SetACPAgents(nil, "") })
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := []byte("#!/bin/sh\n")
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "antigravity", Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}))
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
	download := agent.ACPDownload{URL: srv.URL + "/a.tar.gz", SHA256: hex.EncodeToString(sum[:]), Source: agent.SourceAdmin, Cmd: "antigravity"}
	pin := agent.ACPAgent{ID: agent.EngineAntigravity, Name: "Antigravity", Version: "1.0.0", Revision: 1, Kind: agent.ACPBinary, Downloads: map[string]agent.ACPDownload{platform: download}}
	defer test.MockVariableValue(&agent.EnginePin, func(name string) (agent.ACPAgent, bool) { return pin, name == agent.EngineAntigravity })()
	root := t.TempDir()
	digest, err := acpinstall.InstallEngine(t.Context(), srv.Client(), root, agent.EngineAntigravity, platform, acpinstall.DefaultLimits)
	require.NoError(t, err)

	c := &AdminConfig{Mode: ModeAccount, ACPAgents: true}
	assert.Equal(t, []string{agent.EngineAntigravity}, (&UnixUser{cfg: c}).PinnedEngines())
	release, err := c.useACPAgent(agent.EngineAntigravity, root, digest)
	require.NoError(t, err)
	release()
	assert.Contains(t, c.Engines[agent.EngineAntigravity], "/antigravity/1.0.0-r1/files/antigravity")
	assert.False(t, slices.ContainsFunc(agent.Engines(), func(e agent.Engine) bool { return e.FromList }), "keeps the engine's own settings, not a list agent's")

	configured := &AdminConfig{Mode: ModeAccount, ACPAgents: true, Engines: map[string]string{agent.EngineAntigravity: "/usr/bin/agy"}}
	assert.Empty(t, (&UnixUser{cfg: configured}).PinnedEngines(), "an agy the admin's config names wins")
	_, err = configured.useACPAgent(agent.EngineAntigravity, root, digest)
	require.Error(t, err)
	assert.Empty(t, (&UnixUser{cfg: &AdminConfig{Mode: ModeAccount}}).PinnedEngines(), "only on a host that runs agents from the ACP list")

	pin.Version = "2.0.0" // Anorak moved on: the install isn't its engine's pin any more
	_, err = (&AdminConfig{Mode: ModeAccount, ACPAgents: true}).useACPAgent(agent.EngineAntigravity, root, digest)
	require.ErrorContains(t, err, "from another pin")
	_, err = (&AdminConfig{ACPAgents: true}).useACPAgent(agent.EngineAntigravity, root, digest)
	require.ErrorIs(t, err, acpinstall.ErrChanged, "outside the account's own host, the person's own files are refused")
}
