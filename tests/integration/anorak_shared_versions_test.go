// Copyright 2026 GreyWolf Labs. All rights reserved.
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
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	perm_model "gitea.dev/models/perm"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"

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
		asked := NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", link+"?update=1"), http.StatusOK).Body)
		assert.Contains(t, asked.Find(`[data-testid="use-update"]`).Text(), "Update: version")
		assert.False(t, asked.Find("#pb-pane-repo").HasClass("tw-hidden"), "Home's link opens on This repo, where the update is")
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

// TestAnorakNeedsYouUpdate: an Ask me offer is a Needs you line on Home and in the sidebar for the code repo's admin,
// not for a writer; "not now" hides it until a newer version is offered.
func TestAnorakNeedsYouUpdate(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		const scan = "on:\n  workflow_dispatch:\njobs:\n  scan:\n    runs-on: x\n    steps: [{run: scan}]\n"
		code, ci, first := newAnorakRepos(t, user2, "needs-update", map[string]string{"scan.yaml": scan})
		enableAnorakAgents(t, code.ID)
		connectAnorakEngine(t, code.ID, user2.ID)
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, code, user4, perm_model.AccessModeWrite))
		use, err := anorak_service.CreateTrigger(ctx, code, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
			Name: "scan", CIRepoID: ci.ID, CIRefType: anorak_model.CIRefVersion, CIRef: first, AskUpdates: true, Pipelines: "scan.yaml", Enabled: true,
			Events: []*anorak_model.EventConfig{{Type: "workflow_dispatch"}},
		})
		require.NoError(t, err)
		promote := func(run string) string {
			require.NoError(t, createOrReplaceFileInBranch(user2, ci, "scan.yaml", "main", strings.Replace(scan, "run: scan", run, 1)))
			head, err := anorak_service.ResolveCIRef(ctx, ci, anorak_model.CIRefBranch, "")
			require.NoError(t, err)
			require.Eventually(t, func() bool {
				offer, err := anorak_model.GetPipelineUpdate(ctx, use.ID)
				return err == nil && offer != nil && offer.ToCommit == head
			}, 10*time.Second, 50*time.Millisecond)
			return head
		}
		promote("run: scan --lockfiles")

		owner := loginUser(t, user2.Name)
		link := fmt.Sprintf("/%s/pipelines/shared/%d", code.FullName(), use.ID)
		row := fmt.Sprintf(`href="%s?update=1" data-dismiss-url="%s/update/dismiss"`, link, link)
		home := func() string { // the task list's Needs you, on Home and every AI page
			return owner.MakeRequest(t, NewRequest(t, "GET", "/user/agents/sidebar"), http.StatusOK).Body.String()
		}
		assert.Contains(t, home(), row)
		assert.Contains(t, home(), "agent-sidebar-update")
		jump := owner.MakeRequest(t, NewRequest(t, "GET", "/user/agents/jump"), http.StatusOK).Body.String()
		assert.Contains(t, jump, fmt.Sprintf(`href="/%s/pipelines/shared/%d?update=1"`, code.FullName(), use.ID), "and the jump box's")
		offers, err := anorak_model.VisiblePipelineUpdates(ctx, user4, 0)
		require.NoError(t, err)
		assert.Empty(t, offers, "a writer isn't asked")

		owner.MakeRequest(t, NewRequest(t, "POST", link+"/update/dismiss"), http.StatusOK)
		assert.NotContains(t, home(), row, "not now")
		promote("run: scan --lockfiles --sbom")
		assert.Contains(t, home(), row, "a newer version asks again")
	})
}

// TestAnorakUpdateTry: Try it first runs the offered version once as a debug run with no status, leaves the use's
// version alone, and a second try replaces the first.
func TestAnorakUpdateTry(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		const scan = "on:\n  workflow_dispatch:\njobs:\n  scan:\n    runs-on: x\n    steps: [{run: scan}]\n"
		code, ci, first := newAnorakRepos(t, user2, "update-try", map[string]string{"scan.yaml": scan})
		use, err := anorak_service.CreateTrigger(ctx, code, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
			Name: "scan", CIRepoID: ci.ID, CIRefType: anorak_model.CIRefVersion, CIRef: first, Pipelines: "scan.yaml", Enabled: true,
			Events: []*anorak_model.EventConfig{{Type: "workflow_dispatch"}},
		})
		require.NoError(t, err)
		require.NoError(t, createOrReplaceFileInBranch(user2, ci, "scan.yaml", "main", strings.Replace(scan, "run: scan", "run: scan --lockfiles", 1)))
		head, err := anorak_service.ResolveCIRef(ctx, ci, anorak_model.CIRefBranch, "")
		require.NoError(t, err)

		owner := loginUser(t, user2.Name)
		link := fmt.Sprintf("/%s/pipelines/shared/%d/update", code.FullName(), use.ID)
		try := func() int64 {
			var answer struct {
				Try struct {
					RunID int64 `json:"run_id"`
				} `json:"try"`
			}
			DecodeJSON(t, owner.MakeRequest(t, NewRequestWithJSON(t, "POST", link+"/try", map[string]any{"ref": "refs/heads/main", "to": head}), http.StatusOK), &answer)
			return answer.Try.RunID
		}
		owner.MakeRequest(t, NewRequestWithJSON(t, "POST", link+"/try", map[string]any{"ref": "refs/heads/main", "to": first}), http.StatusConflict) // not the offered version
		firstTry := try()
		run := unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{ID: firstTry})
		assert.Equal(t, []any{use.ID, head, true, true, true}, []any{run.TriggerID, run.CICommitSHA, run.UpdateTry, run.Debug, run.NoStatus})
		assert.Equal(t, first, unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: use.ID}).CIRef, "the use stays on its version")

		var dialog struct {
			Try struct {
				RunID int64 `json:"run_id"`
			} `json:"try"`
		}
		DecodeJSON(t, owner.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK), &dialog)
		assert.Equal(t, firstTry, dialog.Try.RunID, "the dialog shows the latest try")

		try()
		cancelled := unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{ID: firstTry})
		assert.Equal(t, anorak_model.RunCancelled, cancelled.Status, "a new try replaces the older")

		rerun, err := anorak_service.RerunRun(ctx, user2, cancelled)
		require.NoError(t, err)
		assert.Equal(t, []any{head, true, true}, []any{rerun.CICommitSHA, rerun.UpdateTry, rerun.NoStatus}, "a re-run keeps the offered version and posts no status")
		statuses, err := git_model.GetLatestCommitStatus(ctx, code.ID, rerun.CommitSHA, db.ListOptionsAll)
		require.NoError(t, err)
		assert.Empty(t, statuses, "no try, nor its re-run, posts a status")
	})
}
