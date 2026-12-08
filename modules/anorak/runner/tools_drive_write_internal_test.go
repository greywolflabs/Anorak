// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"net/http"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDriveWriteTools: the Drive write tools come only with the lease's flags, each in a group, artifact_delete in Delete
// and move's; an attempt changes the Drive a bounded number of times, failed changes not counted; refusals read as
// sentences.
func TestDriveWriteTools(t *testing.T) {
	assert.Nil(t, driveWriteTools(&agent.Lease{DocsTools: true}, artifactCalls{}))
	var fail error
	cards := &fakeCards{answer: func(agent.LeaseRequest) (any, error) {
		return agent.DriveChangeAnswer{Paths: []string{"b.md"}}, fail
	}}
	lease := &agent.Lease{DocsTools: true, DocsWrite: true, DocsArtifacts: true}
	tools := driveWriteTools(lease, artifactCalls{cardCalls: cards.calls()})
	names := make([]string, len(tools))
	for i, tool := range tools {
		names[i] = tool.Name
		assert.NotEmpty(t, agent.ToolGroups[tool.Name], "every Drive write tool is in a group")
	}
	assert.Equal(t, []string{"docs_write", "docs_move", "docs_delete", "docs_restore", "artifact_copy", "artifact_delete"}, names)
	assert.Equal(t, agent.GroupDelete, agent.ToolGroups["artifact_delete"])
	assert.Len(t, driveWriteTools(&agent.Lease{DocsTools: true, DocsWrite: true}, artifactCalls{}), 4, "artifacts only with the lease's flag")

	move := toolsByName(tools)["docs_move"]
	approved := approvedCtx(t.Context(), jsonText(cards.request("docs_move")))
	input := json.Value(`{"path":"a.md","to":"b.md"}`)
	fail = &APIError{Status: http.StatusConflict, ProtocolError: agent.ProtocolError{Code: "exists", Message: "a file already has that path"}}
	_, err := move.Call(approved, input)
	assert.EqualError(t, err, "a file already has that path")
	fail = &APIError{Status: http.StatusNotFound, ProtocolError: agent.ProtocolError{Code: "http"}}
	_, err = move.Call(approved, input)
	assert.EqualError(t, err, "not available: this Anorak server can't change the Drive")
	fail = nil
	for range agent.DriveWritesMax {
		_, err = move.Call(approved, input)
		require.NoError(t, err)
	}
	_, err = move.Call(approved, input)
	assert.ErrorContains(t, err, "at most", "failed changes didn't count")

	never := toolsByName(applyGroups(driveWriteTools(lease, artifactCalls{cardCalls: cards.calls()}), agent.Permissions{agent.GroupDrive: agent.PermissionDo, agent.GroupDelete: agent.PermissionNever}.Resolve(false)))
	_, err = never["artifact_delete"].Call(t.Context(), json.Value(`{"task":5,"path":"report.md"}`))
	assert.EqualError(t, err, `"Delete and move" is set to Never: agents don't do this for you.`)
}
