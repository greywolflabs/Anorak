// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestArtifactRead: artifact-read streams a regular file, relative to the workspace or absolute, with its size, and
// refuses a folder, a FIFO (without waiting on it), a missing file and one over the limit before any byte; a file that
// changes size while read ends with a failure, and a cancelled read stops.
func TestArtifactRead(t *testing.T) {
	l := layout{root: t.TempDir()}
	ws := l.workspace(7, agent.WorkspaceBuild, 3)
	require.NoError(t, os.MkdirAll(filepath.Join(ws, "out"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(ws, "out", "report.md"), []byte("# Report\n"), 0o600))
	elsewhere := filepath.Join(t.TempDir(), "notes.txt")
	require.NoError(t, os.WriteFile(elsewhere, []byte("notes"), 0o600))
	fifo := filepath.Join(ws, "pipe")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))

	read := func(ctx context.Context, path string, maxSize int64) (ArtifactReadHeader, string, ArtifactReadEnd, error) {
		var out bytes.Buffer
		err := l.artifactRead(ctx, &ArtifactReadRequest{Repo: 7, Kind: agent.WorkspaceBuild, Task: 3, Path: path, Max: maxSize}, &out)
		r := bufio.NewReader(&out)
		var head ArtifactReadHeader
		var end ArtifactReadEnd
		if err != nil {
			return head, "", end, err
		}
		require.NoError(t, readJSONLine(r, &head))
		body := make([]byte, head.Size)
		_, _ = io.ReadFull(r, body)
		if head.Error == "" {
			require.NoError(t, readJSONLine(r, &end))
		}
		return head, string(body), end, nil
	}

	head, body, end, err := read(t.Context(), "out/report.md", 100)
	require.NoError(t, err)
	assert.Equal(t, ArtifactReadHeader{Size: 9}, head)
	assert.Equal(t, "# Report\n", body)
	assert.Empty(t, end.Error)
	_, body, _, err = read(t.Context(), elsewhere, 100)
	require.NoError(t, err)
	assert.Equal(t, "notes", body, "any file the account reads")

	for path, want := range map[string]string{
		"out":           "not a regular file",
		"pipe":          "not a regular file",
		"missing.md":    "no such file",
		"out/report.md": "larger than the 4",
		"":              "give a file's path",
	} {
		head, _, _, err := read(t.Context(), path, 4+map[bool]int64{true: 0, false: 100}[path == "out/report.md"])
		require.NoError(t, err, path)
		assert.Contains(t, head.Error, want, path)
	}

	defer test.MockVariableValue(&afterArtifactHeader, func() {
		require.NoError(t, os.WriteFile(filepath.Join(ws, "out", "report.md"), []byte("# Report\nmore\n"), 0o600))
	})()
	_, _, end, err = read(t.Context(), "out/report.md", 100)
	require.NoError(t, err)
	assert.Equal(t, artifactChanged, end.Error)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, _, err = read(ctx, "out/report.md", 100)
	assert.ErrorIs(t, err, context.Canceled)
}

// TestUnixUserReadArtifact: the launcher reads a file of the lease's workspace as the person, its body ending only once
// the launcher said it is whole; a refusal reaches the model's words, a stale lease reads nothing, and a send that stops
// early doesn't hang.
func TestUnixUserReadArtifact(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := testSandbox(t, nil)
	l := lease(cloneURL, base, true)
	l.Attempt, l.Gen = "01a1eb52-d2a5-71c2-82d5-86848515dcd9", 3
	ws, _ := prepare(t, u, l)
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "chart.svg"), []byte("<svg/>"), 0o600))

	var got []byte
	send := func(size int64, body io.Reader) error {
		b, err := io.ReadAll(body)
		got = b
		if err == nil && int64(len(b)) != size {
			err = errors.New("short")
		}
		return err
	}
	require.NoError(t, u.ReadArtifact(t.Context(), l, "chart.svg", 1024, send))
	assert.Equal(t, "<svg/>", string(got))
	require.NoError(t, u.ReadArtifact(t.Context(), l, filepath.Join(ws.Dir(), "README.md"), 1024, send))
	assert.Equal(t, "hello\n", string(got))

	require.NoError(t, os.Mkdir(filepath.Join(ws.Dir(), "out"), 0o700))
	err := u.ReadArtifact(t.Context(), l, "out", 1024, send)
	var refused *runner.ArtifactFileError
	require.ErrorAs(t, err, &refused)
	assert.Contains(t, refused.Msg, "not a regular file")

	stale := *l
	stale.Gen = 4
	assert.ErrorContains(t, u.ReadArtifact(t.Context(), &stale, "chart.svg", 1024, send), "isn't ready for it")

	assert.EqualError(t, u.ReadArtifact(t.Context(), l, "chart.svg", 1024, func(int64, io.Reader) error { return errors.New("refused") }), "refused")
}
