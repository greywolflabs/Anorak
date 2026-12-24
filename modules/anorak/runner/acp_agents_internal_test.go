// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build unix

package runner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner/acpinstall"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type acpTestSandbox struct {
	Sandbox
	installed func(string) (ACPInstall, bool)
	changed   func(string)
	checked   ACPInstall
	pinned    []string
	cpu       error
}

func (s *acpTestSandbox) ACPAgents() (bool, bool) { return true, false }

func (s *acpTestSandbox) PinnedEngines() []string { return s.pinned }

func (s *acpTestSandbox) CPUReady(string) error { return s.cpu }

func (s *acpTestSandbox) People() ([]agent.HostUser, error) {
	return []agent.HostUser{{ID: 1, OSUser: "ada"}}, nil
}

func (s *acpTestSandbox) StartACPCheck(_ context.Context, person int64, _ io.Writer, _ string, in ACPInstall, _ ...string) (*Process, error) {
	if person == 9 {
		return nil, ErrCheckUnmapped
	}
	s.checked = in
	return &Process{}, nil
}

type helloEngine struct{ listEngine }

func (helloEngine) Hello(ctx context.Context, start ProbeStart) (ACPHello, error) {
	if _, err := start(ctx, "acp"); err != nil {
		return ACPHello{}, err
	}
	return ACPHello{Version: "1.62.0", SignIn: []string{"configure"}, Modes: []string{"approve"}}, nil
}

func (s *acpTestSandbox) UseACPAgents(installed func(string) (ACPInstall, bool), changed func(string)) {
	s.installed, s.changed = installed, changed
}

type listEngine struct{ spec agent.Engine }

func (e listEngine) Info() agent.EngineInfo {
	return agent.EngineInfo{Name: e.spec.Name, Version: e.spec.ACP.Pinned, Logins: []agent.Login{agent.LoginSubscription}}
}

func (listEngine) Start(context.Context, *Turn) (Session, error) { return nil, errors.New("no turns") }

func (listEngine) Resume(context.Context, *Turn) (Session, error) { return nil, ErrResumeUnsupported }

func agentArchive(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := []byte("#!/bin/sh\necho goose\n")
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "goose", Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}))
	_, err := tw.Write(body)
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

func engineProblem(c agent.Capabilities, engine string) (string, bool) {
	i := slices.IndexFunc(c.Engines, func(e agent.EngineInfo) bool { return e.Name == engine })
	if i < 0 {
		return "", false
	}
	return c.Engines[i].Problem, true
}

func TestACPAgentsInstall(t *testing.T) {
	t.Cleanup(func() { agent.SetACPAgents(nil, "") })
	archive := agentArchive(t)
	sum := sha256.Sum256(archive)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive) }))
	defer srv.Close()
	download := func(sha string) map[string]agent.ACPDownload {
		return map[string]agent.ACPDownload{"linux-x86_64": {URL: srv.URL + "/a.tar.gz", SHA256: sha, Source: agent.SourceList, Cmd: "./goose", Args: []string{"acp"}}}
	}
	goose := agent.ACPAgent{ID: "goose", Name: "goose", Version: "1.62.0", Revision: 1, Kind: agent.ACPBinary, Downloads: download(hex.EncodeToString(sum[:]))}
	vibe := agent.ACPAgent{
		ID: "mistral-vibe", Name: "Mistral Vibe", Version: "3.2.1", Revision: 1, Kind: agent.ACPBinary,
		Downloads: map[string]agent.ACPDownload{"darwin-aarch64": goose.Downloads["linux-x86_64"]},
	}
	other := sha256.Sum256([]byte("other"))
	bad := agent.ACPAgent{ID: "bad", Name: "Bad", Version: "1.0.0", Revision: 1, Kind: agent.ACPBinary, Downloads: download(hex.EncodeToString(other[:]))}

	r := New(&Config{SpoolDir: t.TempDir(), ACPAgentsDir: t.TempDir(), MaxParallel: 1}, nil, io.Discard)
	sb := &acpTestSandbox{}
	r.sandbox = sb
	r.WithACPAgents(func(e agent.Engine) Engine { return listEngine{e} })
	require.NotNil(t, r.acp)
	r.acp.client, r.acp.platform = srv.Client(), "linux-x86_64"
	assert.Empty(t, r.acpDigest(), "none before the server sends them")
	assert.Contains(t, r.capabilities().Extensions, agent.ExtensionACPAgents)

	pins := []agent.ACPAgent{goose, vibe, bad}
	r.setACPAgents(pins)
	assert.Equal(t, agent.ACPAgentsDigest(pins), r.acpDigest())
	c := r.capabilities()
	require.NoError(t, c.Validate())
	p, ok := engineProblem(c, "goose")
	require.True(t, ok)
	assert.Equal(t, agent.EngineInstalling, p)
	_, ok = sb.installed("goose")
	assert.False(t, ok)
	e, ok := agent.EngineByName("mistral-vibe")
	require.True(t, ok, "the runner's own engine list knows them, for sign-ins")
	assert.Equal(t, "Mistral Vibe", e.Display)

	r.acpRound(t.Context())
	c = r.capabilities()
	require.NoError(t, c.Validate())
	for engine, want := range map[string]string{"goose": "", "mistral-vibe": agent.EngineNoDownload, "bad": agent.EngineBlocked} {
		p, _ := engineProblem(c, engine)
		assert.Equal(t, want, p, engine)
	}
	in, ok := sb.installed("goose")
	require.True(t, ok)
	assert.Equal(t, r.cfg.ACPAgentsDir, in.Root)
	assert.Len(t, in.Digest, 64)
	assert.True(t, r.acpPending("bad"))
	assert.False(t, r.acpPending("claude"), "not one from the list")

	r.acpStarted("goose")
	c = r.capabilities()
	i := slices.IndexFunc(c.Engines, func(e agent.EngineInfo) bool { return e.Name == "goose" })
	assert.Positive(t, c.Engines[i].Checked)

	sb.changed("goose")
	p, _ = engineProblem(r.capabilities(), "goose")
	assert.Equal(t, agent.EngineBlocked, p, "files changed: blocked until an admin tries again")
	_, ok = sb.installed("goose")
	assert.False(t, ok)
	r.acpRound(t.Context())
	p, _ = engineProblem(r.capabilities(), "goose")
	assert.Equal(t, agent.EngineBlocked, p, "not installed again by itself")

	pins[0].Revision = 2 // Try again
	r.setACPAgents(pins)
	r.acpRound(t.Context())
	p, _ = engineProblem(r.capabilities(), "goose")
	assert.Empty(t, p)
	_, err := os.Stat(filepath.Join(r.cfg.ACPAgentsDir, "goose", "1.62.0-r2", "files", "goose"))
	require.NoError(t, err)

	r.setACPAgents(pins[1:])
	_, ok = engineProblem(r.capabilities(), "goose")
	assert.False(t, ok, "removed")
	assert.Nil(t, r.engineMap()["goose"])
	r.acpRound(t.Context())
	_, err = os.Stat(filepath.Join(r.cfg.ACPAgentsDir, "goose"))
	assert.ErrorIs(t, err, fs.ErrNotExist)

	r.setACPAgents([]agent.ACPAgent{})
	assert.Empty(t, r.acpDigest())
	_, ok = agent.EngineByName("mistral-vibe")
	assert.False(t, ok)
}

func TestACPSessionDue(t *testing.T) {
	r := New(&Config{SpoolDir: t.TempDir(), ACPAgentsDir: t.TempDir(), MaxParallel: 1}, nil, io.Discard)
	r.sandbox = &acpTestSandbox{}
	r.WithACPAgents(func(e agent.Engine) Engine { return listEngine{e} })
	r.acp.states["goose"] = &acpState{sessionAt: map[int64]time.Time{}}
	k := connKey{person: 1, engine: "goose"}
	assert.True(t, r.acpSessionDue(k, false))
	assert.False(t, r.acpSessionDue(k, false), "not again within acpSessionEvery")
	assert.True(t, r.acpSessionDue(k, true), "a sign-in terminal ended")
	assert.True(t, r.acpSessionDue(connKey{person: 1, engine: "claude"}, false), "Anorak's own engines check as before")
}

func TestACPCheck(t *testing.T) {
	archive := agentArchive(t)
	sum := sha256.Sum256(archive)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive) }))
	defer srv.Close()
	r := New(&Config{SpoolDir: t.TempDir(), ACPAgentsDir: t.TempDir(), MaxParallel: 1}, nil, io.Discard)
	sb := &acpTestSandbox{}
	r.sandbox = sb
	r.WithACPAgents(func(e agent.Engine) Engine { return helloEngine{listEngine{e}} })
	r.acp.client, r.acp.platform, r.acp.root = srv.Client(), "linux-x86_64", t.TempDir()
	pin := agent.ACPAgent{ID: "goose", Name: "goose", Version: "1.62.0", Revision: 1, Kind: agent.ACPBinary, Downloads: map[string]agent.ACPDownload{
		"linux-x86_64": {URL: srv.URL + "/a.tar.gz", SHA256: hex.EncodeToString(sum[:]), Source: agent.SourceList, Cmd: "./goose"},
	}}
	check := func(person int64, pin agent.ACPAgent) agent.ACPCheckResult {
		return r.runACPCheck(t.Context(), agent.ACPCheck{ID: 7, Person: person, Pin: pin, ExpiresAt: time.Now().Add(time.Minute)})
	}
	assert.Equal(t, 1, r.acpCheckRoom())

	res := check(1, pin)
	assert.Equal(t, agent.ACPCheckResult{Platform: "linux-x86_64", Version: "1.62.0", SignIn: []string{"configure"}, Modes: []string{"approve"}}, res)
	assert.Equal(t, filepath.Join(r.acp.root, ".checks", "7"), sb.checked.Root, "apart from the pinned installs")
	_, err := os.Stat(sb.checked.Root)
	assert.ErrorIs(t, err, fs.ErrNotExist, "removed after")
	_, ok := sb.installed("goose")
	assert.False(t, ok, "a check installs nothing hosts run")

	assert.Equal(t, agent.ACPCheckUnmapped, check(9, pin).Problem)
	bad := pin
	other := sha256.Sum256([]byte("x"))
	bad.Downloads = map[string]agent.ACPDownload{"linux-x86_64": {URL: srv.URL + "/a.tar.gz", SHA256: hex.EncodeToString(other[:]), Source: agent.SourceList, Cmd: "./goose"}}
	assert.Equal(t, agent.ACPCheckMismatch, check(1, bad).Problem)
	bad.Downloads = map[string]agent.ACPDownload{"darwin-aarch64": pin.Downloads["linux-x86_64"]}
	assert.Equal(t, agent.ACPCheckNoDownload, check(1, bad).Problem)
	bad.Downloads = map[string]agent.ACPDownload{"linux-x86_64": {URL: srv.URL + "/a.tar.gz", SHA256: hex.EncodeToString(sum[:]), Source: agent.SourceList, Cmd: "./bin/goose"}}
	assert.Equal(t, agent.ACPCheckNoProgram, check(1, bad).Problem)
}

func TestPinnedEngine(t *testing.T) {
	archive := agentArchive(t)
	sum := sha256.Sum256(archive)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive) }))
	defer srv.Close()
	platform := acpinstall.Platform()
	downloads := map[string]agent.ACPDownload{platform: {URL: srv.URL + "/a.tar.gz", SHA256: hex.EncodeToString(sum[:]), Source: agent.SourceAdmin, Cmd: "goose"}}
	defer test.MockVariableValue(&agent.EnginePin, func(name string) (agent.ACPAgent, bool) {
		pin := agent.ACPAgent{ID: agent.EngineAntigravity, Name: "Antigravity", Version: "1.0.0", Revision: 1, Kind: agent.ACPBinary, Downloads: downloads}
		return pin, name == agent.EngineAntigravity
	})()
	spec, _ := agent.EngineByName(agent.EngineAntigravity)
	dir := t.TempDir()
	start := func(sb *acpTestSandbox) *Runner {
		r := New(&Config{SpoolDir: t.TempDir(), ACPAgentsDir: dir, MaxParallel: 1}, []Engine{listEngine{spec}}, io.Discard)
		r.sandbox = sb
		r.WithACPAgents(func(e agent.Engine) Engine { return listEngine{e} })
		r.acp.client = srv.Client()
		return r
	}
	problem := func(r *Runner) string {
		c := r.capabilities()
		require.NoError(t, c.Validate())
		p, ok := engineProblem(c, agent.EngineAntigravity)
		require.True(t, ok)
		return p
	}
	sb := &acpTestSandbox{pinned: []string{agent.EngineAntigravity}}
	r := start(sb)
	r.acpRound(t.Context())
	assert.Equal(t, agent.EngineNotInstalled, problem(r), "installed only when someone connects it")
	assert.True(t, r.mapped(1))
	assert.False(t, r.mapped(9), "an unmapped person's sign-in installs nothing")

	assert.True(t, r.connectPinned(agent.EngineAntigravity))
	assert.True(t, r.connectPinned(agent.EngineAntigravity), "asked twice: still the one install")
	assert.Equal(t, agent.EngineInstalling, problem(r))
	r.setACPAgents([]agent.ACPAgent{})
	r.acpRound(t.Context())
	assert.Empty(t, problem(r), "the list's pins don't touch it")
	in, ok := sb.installed(agent.EngineAntigravity)
	require.True(t, ok)
	assert.Equal(t, filepath.Join(dir, enginePinsDir), in.Root)
	assert.False(t, r.connectPinned(agent.EngineAntigravity), "installed: the sign-in opens")

	held, err := acpinstall.Open(in.Root, agent.EngineAntigravity, in.Digest, func(string, fs.FileInfo) error { return nil })
	require.NoError(t, err, "a turn runs it")
	sb.changed(agent.EngineAntigravity)
	assert.Equal(t, agent.EngineInstallFailed, problem(r))
	r.acpRound(t.Context())
	assert.Equal(t, agent.EngineInstallFailed, problem(r), "not installed again by itself")
	assert.True(t, r.connectPinned(agent.EngineAntigravity))
	r.acpRound(t.Context())
	assert.Empty(t, problem(r))
	_, err = os.Stat(filepath.Join(dir, enginePinsDir, agent.EngineAntigravity, "1.0.0-r2", "files", "goose"))
	require.NoError(t, err, "installed again as the next revision, beside the one still held")
	held.Release()
	r.acpRound(t.Context())
	_, err = os.Stat(filepath.Join(dir, enginePinsDir, agent.EngineAntigravity, "1.0.0-r1"))
	assert.ErrorIs(t, err, fs.ErrNotExist, "removed once let go")

	r = start(&acpTestSandbox{pinned: []string{agent.EngineAntigravity}})
	r.acpRound(t.Context())
	assert.Empty(t, problem(r), "a restarted host reuses its install")

	r = start(&acpTestSandbox{pinned: []string{agent.EngineAntigravity}, cpu: errors.New("no PCLMUL")})
	assert.Equal(t, agent.EngineBadCPU, problem(r))
	assert.False(t, r.connectPinned(agent.EngineAntigravity))
	downloads = map[string]agent.ACPDownload{"plan9-mips": downloads[platform]}
	r = start(&acpTestSandbox{pinned: []string{agent.EngineAntigravity}})
	assert.Equal(t, agent.EngineNoDownload, problem(r))
}
