// Copyright 2026 GreyWolf Labs. All rights reserved.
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

// TestUnsavedTools: only a turn the person drives on their own account gets them, a planning turn only the reads, and
// a read sends its lease request with no card.
func TestUnsavedTools(t *testing.T) {
	f := &fakeCards{}
	names := func(tools []Tool) []string {
		var out []string
		for _, tool := range tools {
			out = append(out, tool.Name)
		}
		return out
	}
	assert.Empty(t, unsavedTools(&agent.Lease{Mode: agent.PhaseBuild}, f.calls()))
	reads := []string{"list_unsaved_pipeline_changes", "read_unsaved_pipeline_change", "check_unsaved_pipeline_changes"}
	assert.Equal(t, reads, names(unsavedTools(&agent.Lease{Mode: agent.PhasePlan, UnsavedChanges: true}, f.calls())))
	build := toolsByName(unsavedTools(&agent.Lease{Mode: agent.PhaseBuild, UnsavedChanges: true}, f.calls()))
	assert.Len(t, build, 9)

	out, err := build["read_unsaved_pipeline_change"].Call(t.Context(), json.Value(`{"path":"pipelines/a.yaml"}`))
	require.NoError(t, err)
	assert.Contains(t, out, "The person's unsaved changes, private to them:")
	require.Len(t, f.sent, 1)
	assert.Equal(t, agent.LeaseRequest{Method: http.MethodGet, Path: "/unsaved/file", Query: map[string]string{"repo": "", "path": "pipelines/a.yaml"}}, f.sent[0].req)
	assert.Empty(t, f.asked, "a read shows no card")
	_, err = build["read_unsaved_pipeline_change"].Call(t.Context(), json.Value(`{}`))
	assert.EqualError(t, err, "give path, the pipeline's path as listed")
}
