// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/test"
	"gitea.dev/modules/util"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const setupGo = "name: Setup Go\ninputs:\n  go-version:\n    description: The Go version\n  cache:\n    default: 'true'\n  token:\n    required: true\n"

func TestParseActionInputs(t *testing.T) {
	specs, err := parseActionInputs([]byte(setupGo))
	require.NoError(t, err)
	require.Len(t, specs, 3)
	assert.Equal(t, pipeline.InputSpec{Name: "go-version", Description: "The Go version", Type: pipeline.InputString}, specs[0])
	assert.Equal(t, pipeline.InputSpec{Name: "cache", Default: "true", Type: pipeline.InputString}, specs[1], "inputs are strings, whatever their default")
	assert.True(t, specs[2].Required)

	_, err = parseActionInputs([]byte("inputs:\n  a: &x {default: 1}\n  b: *x\n"))
	require.Error(t, err, "aliases aren't read")
	var many strings.Builder
	many.WriteString("inputs:\n")
	for i := range maxActionInputs + 1 {
		fmt.Fprintf(&many, "  i%d: {}\n", i)
	}
	_, err = parseActionInputs([]byte(many.String()))
	require.Error(t, err)
	specs, err = parseActionInputs([]byte("name: x\n"))
	require.NoError(t, err)
	assert.Empty(t, specs)
}

func TestReadActionInputs(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/actions/setup-go/v5/action.yml", "/o/mono/v1/sub/action.yaml":
			_, _ = w.Write([]byte(setupGo))
		case "/o/plain/v1/action.yml":
			_, _ = w.Write([]byte("name: plain\n"))
		case "/o/big/v1/action.yml":
			_, _ = w.Write([]byte("inputs:\n" + strings.Repeat("# pad\n", maxActionFile)))
		case "/o/moved/v1/action.yml":
			http.Redirect(w, r, "/actions/setup-go/v5/action.yml", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	defer test.MockVariableValue(&rawGitHubURL, srv.URL)()
	local := func(p string) ([]byte, error) {
		if p == "tools/lint/action.yml" {
			return []byte("inputs:\n  level: {default: warn}\n"), nil
		}
		return nil, util.ErrNotExist
	}

	got := ReadActionInputs(t.Context(), nil, local, []string{
		"actions/setup-go@v5", "o/mono/sub@v1", "o/plain@v1", "o/big@v1", "o/moved@v1", "o/gone@v1",
		"o/branchy@feat/x", "./tools/lint", "./missing", "docker://alpine:3", "../x@v1",
	})
	assert.Equal(t, "ok", got["actions/setup-go@v5"].Status)
	assert.Len(t, got["actions/setup-go@v5"].Inputs, 3)
	assert.Equal(t, "ok", got["o/mono/sub@v1"].Status, "action.yaml after a missing action.yml, in a subfolder")
	assert.Equal(t, "none", got["o/plain@v1"].Status)
	assert.Equal(t, "unreadable", got["o/big@v1"].Status, "over 64 KiB")
	assert.Equal(t, "unreadable", got["o/moved@v1"].Status, "redirects aren't followed")
	assert.Equal(t, "unreadable", got["o/gone@v1"].Status)
	assert.Equal(t, "unreadable", got["o/branchy@feat/x"].Status, "a ref with a slash isn't fetched")
	assert.Equal(t, "warn", got["./tools/lint"].Inputs[0].Default)
	assert.Equal(t, "unreadable", got["./missing"].Status)
	assert.Empty(t, got["docker://alpine:3"].Status)
	assert.Empty(t, got["../x@v1"].Status)

	before := hits.Load()
	got = ReadActionInputs(t.Context(), nil, local, []string{"actions/setup-go@v5", "o/gone@v1"})
	assert.Equal(t, "ok", got["actions/setup-go@v5"].Status)
	assert.Equal(t, before, hits.Load(), "found and missing actions are cached")

	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
		_, _ = w.Write([]byte(setupGo))
	}))
	defer slow.Close()
	defer test.MockVariableValue(&rawGitHubURL, slow.URL)()
	first := make(chan ActionInputs)
	go func() { first <- ReadActionInputs(t.Context(), nil, nil, []string{"o/slow@v1"})["o/slow@v1"] }()
	waiter, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	assert.Equal(t, "unreadable", readActionInputs(waiter, nil, nil, "o/slow@v1").Status, "a waiter stops at its own deadline")
	close(release)
	assert.Equal(t, "ok", (<-first).Status, "the read it waited on still finishes for the first caller")
	defer test.MockVariableValue(&rawGitHubURL, srv.URL)()

	var uses []string
	for i := range maxActionsPerView + 2 {
		uses = append(uses, fmt.Sprintf("o/n%d@v1", i))
	}
	before = hits.Load()
	got = ReadActionInputs(t.Context(), nil, local, uses)
	assert.Equal(t, "unreadable", got[uses[len(uses)-1]].Status)
	assert.LessOrEqual(t, hits.Load()-before, int32(2*maxActionsPerView), "at most 20 actions per view, two files each")
}
