// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build unix

package acpinstall

import (
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInstallOpenSweep(t *testing.T) {
	archive, err := os.ReadFile(tarGz(t, tarEntry{name: "goose", mode: 0o755, body: "#!/bin/sh\necho goose\n"}))
	require.NoError(t, err)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive) }))
	defer srv.Close()
	pin := agent.ACPAgent{ID: "goose", Name: "goose", Version: "1.62.0", Revision: 1, Kind: agent.ACPBinary, Downloads: map[string]agent.ACPDownload{
		"linux-x86_64": {URL: srv.URL + "/goose.tar.gz", SHA256: sum(archive), Source: agent.SourceList, Cmd: "./goose", Args: []string{"acp"}},
	}}
	root := t.TempDir()
	anyone := func(string, fs.FileInfo) error { return nil }

	_, err = Install(t.Context(), srv.Client(), root, pin, "darwin-aarch64", DefaultLimits)
	require.ErrorIs(t, err, ErrNoDownload)
	digest, err := Install(t.Context(), srv.Client(), root, pin, "linux-x86_64", DefaultLimits)
	require.NoError(t, err)

	o, err := Open(root, "goose", digest, anyone)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(root, "goose", "1.62.0-r1", "files", "goose"), o.Program)
	assert.Equal(t, pin.Version, o.Record.Pin.Version)
	o.Release()

	again, ok := Reuse(root, pin, "linux-x86_64")
	assert.True(t, ok)
	assert.Equal(t, digest, again)
	other := pin
	other.Revision = 2
	_, ok = Reuse(root, other, "linux-x86_64")
	assert.False(t, ok, "another revision installs again")

	unknown := "0" + digest[1:]
	if digest[0] == '0' {
		unknown = "1" + digest[1:]
	}
	_, err = Open(root, "goose", unknown, anyone)
	require.ErrorIs(t, err, ErrChanged, "a record the runner didn't install")
	refused := errors.New("refused")
	_, err = Open(root, "goose", digest, func(p string, _ fs.FileInfo) error {
		if p == filepath.Join(root, "goose") {
			return refused
		}
		return nil
	})
	require.ErrorIs(t, err, refused, "every folder on the way is checked")

	program := filepath.Join(root, "goose", "1.62.0-r1", "files", "goose")
	require.NoError(t, os.WriteFile(program, []byte("#!/bin/sh\necho changed\n"), 0o755))
	_, err = Open(root, "goose", digest, anyone)
	require.ErrorIs(t, err, ErrChanged)
	_, ok = Reuse(root, pin, "linux-x86_64")
	assert.False(t, ok)

	pin.Revision = 2
	digest2, err := Install(t.Context(), srv.Client(), root, pin, "linux-x86_64", DefaultLimits)
	require.NoError(t, err)
	held, err := Open(root, "goose", digest2, anyone)
	require.NoError(t, err)
	require.NoError(t, Sweep(root, "goose", false))
	_, err = os.Stat(filepath.Join(root, "goose", "1.62.0-r1"))
	assert.ErrorIs(t, err, fs.ErrNotExist, "the old revision goes")
	require.Error(t, Sweep(root, "goose", true), "the one held stays")
	_, err = os.Stat(held.Program)
	require.NoError(t, err)
	held.Release()
	require.NoError(t, Sweep(root, "goose", true))
	_, err = os.Stat(filepath.Join(root, "goose"))
	assert.ErrorIs(t, err, fs.ErrNotExist)

	bad := pin
	bad.Revision = 3
	d := bad.Downloads["linux-x86_64"]
	d.SHA256 = sum([]byte("something else"))
	bad.Downloads = map[string]agent.ACPDownload{"linux-x86_64": d}
	_, err = Install(t.Context(), srv.Client(), root, bad, "linux-x86_64", DefaultLimits)
	require.ErrorIs(t, err, ErrMismatch)
	entries, _ := os.ReadDir(filepath.Join(root, "goose"))
	assert.Empty(t, entries, "nothing of a download that didn't match stays")

	noProgram := pin
	noProgram.Revision = 4
	d = noProgram.Downloads["linux-x86_64"]
	d.Cmd = "./bin/goose"
	noProgram.Downloads = map[string]agent.ACPDownload{"linux-x86_64": d}
	_, err = Install(t.Context(), srv.Client(), root, noProgram, "linux-x86_64", DefaultLimits)
	require.ErrorContains(t, err, "no program")
}
