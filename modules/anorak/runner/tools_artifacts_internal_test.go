// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestArtifactTools: publish_artifact comes only with the lease's flag, offers a path only when the sandbox reads files,
// counts an attempt's publishes but not failed ones, and turns failures into sentences without the server's or the
// host's details.
func TestArtifactTools(t *testing.T) {
	assert.Nil(t, artifactTools(&agent.Lease{}, artifactCalls{}))
	lease := &agent.Lease{ArtifactsTools: true}
	var fail error
	cards := &fakeCards{answer: func(agent.LeaseRequest) (any, error) {
		return agent.ArtifactAnswer{Path: "a.md", Revision: 1}, fail
	}}
	contentOnly := artifactTools(lease, artifactCalls{cardCalls: cards.calls()})
	require.Len(t, contentOnly, 1)
	assert.NotContains(t, string(contentOnly[0].InputSchema), `"path"`)

	var fileErr error
	tool := artifactTools(lease, artifactCalls{cardCalls: cards.calls(), read: func(ctx context.Context, path string, send func(int64, io.Reader) error) error {
		if fileErr != nil {
			return fileErr
		}
		return readHostFile(ctx, path, send)
	}})[0]
	assert.Contains(t, string(tool.InputSchema), `"path"`)
	approved := approvedCtx(t.Context(), jsonText(cards.request("publish_artifact")))
	call := func(input string) (string, error) { return tool.Call(approved, json.Value(input)) }

	fileErr = &ArtifactFileError{Msg: "not a regular file: give a file, not a folder, a device or a pipe"}
	_, _, err := tool.Card(t.Context(), json.Value(`{"name":"d","path":"/home/u/dir"}`))
	assert.EqualError(t, err, fileErr.Error(), "the card reads the file")
	_, err = call(`{"name":"d","path":"/home/u/dir"}`)
	assert.EqualError(t, err, fileErr.Error())
	fileErr = nil
	for _, c := range []struct {
		err  error
		want string
	}{
		{&APIError{Status: http.StatusRequestEntityTooLarge, ProtocolError: agent.ProtocolError{Code: "quota", Message: "the repository has no room left for this file"}}, "no room left"},
		{&APIError{Status: http.StatusConflict, ProtocolError: agent.ProtocolError{Code: "fenced"}}, "lease has ended"},
		{&APIError{Status: http.StatusNotFound, ProtocolError: agent.ProtocolError{Code: "http"}}, "doesn't take artifacts"},
		{errors.New("Post https://anorak.internal:3000/api: connection refused"), "couldn't be published now"},
	} {
		fail = c.err
		_, err := call(`{"name":"a.md","content":"a"}`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), c.want)
		assert.NotContains(t, err.Error(), "anorak.internal")
	}
	fail = nil
	for range agent.ArtifactPublishesMax {
		_, err := call(`{"name":"a.md","content":"a"}`)
		require.NoError(t, err, "failed ones didn't count")
	}
	_, err = call(`{"name":"a.md","content":"a"}`)
	assert.ErrorContains(t, err, "at most 30 times")
}
