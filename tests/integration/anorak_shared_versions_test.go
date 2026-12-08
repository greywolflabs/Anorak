// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	anorak_service "gitea.dev/services/anorak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakSharedUseUpdate: Ask me pins production; a promote offers the newer version, which the list tags and the
// update dialog shows; Update moves the pin and withdraws the offer.
func TestAnorakSharedUseUpdate(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		const scan = "on:\n  workflow_dispatch:\njobs:\n  scan:\n    runs-on: x\n    steps: [{run: scan}]\n"
		code, ci, first := newAnorakRepos(t, user2, "shared-update", map[string]string{"scan.yaml": scan})
		use, err := anorak_service.CreateTrigger(ctx, code, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
			Name: "scan", CIRepoID: ci.ID, CIRefType: anorak_model.CIRefBranch, Pipelines: "scan.yaml", Enabled: true,
			Events: []*anorak_model.EventConfig{{Type: "workflow_dispatch"}},
		})
		require.NoError(t, err)
		link := fmt.Sprintf("/%s/pipelines/shared/%d", code.FullName(), use.ID)
		owner := loginUser(t, user2.Name)
		current := func() *anorak_model.Trigger {
			return unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: use.ID})
		}

		owner.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"version": use.Version, "name": "scan", "ref_type": "version", "ref": "", "ask_updates": true}), http.StatusOK)
		assert.Equal(t, []any{anorak_model.CIRefVersion, first, true}, []any{current().CIRefType, current().CIRef, current().AskUpdates}, "Ask me pins production's newest")
		owner.MakeRequest(t, NewRequest(t, "GET", link+"/update"), http.StatusNotFound) // nothing newer yet

		require.NoError(t, createOrReplaceFileInBranch(user2, ci, "scan.yaml", "main", strings.Replace(scan, "run: scan", "run: scan --lockfiles", 1)))
		head, err := anorak_service.ResolveCIRef(ctx, ci, anorak_model.CIRefBranch, "")
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			offer, err := anorak_model.GetPipelineUpdate(ctx, use.ID)
			return err == nil && offer != nil && offer.ToCommit == head
		}, 10*time.Second, 50*time.Millisecond, "the promote offers its version")

		assert.Contains(t, owner.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK).Body.String(), "pb-ftag-update", "the list tags it")
		var dialog struct {
			Files []struct {
				Path  string `json:"path"`
				After string `json:"after"`
			} `json:"files"`
			NewParams []string `json:"new_params"`
		}
		DecodeJSON(t, owner.MakeRequest(t, NewRequest(t, "GET", link+"/update"), http.StatusOK), &dialog)
		require.Len(t, dialog.Files, 1)
		assert.Equal(t, "scan.yaml", dialog.Files[0].Path)
		assert.Contains(t, dialog.Files[0].After, "--lockfiles")
		assert.Empty(t, dialog.NewParams)

		owner.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"version": current().Version, "name": "scan", "ref_type": "version", "ref": head, "ask_updates": true}), http.StatusOK)
		assert.Equal(t, head, current().CIRef)
		unittest.AssertNotExistsBean(t, &anorak_model.PipelineUpdate{TriggerID: use.ID})
	})
}
