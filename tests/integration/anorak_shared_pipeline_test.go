// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	anorak_service "gitea.dev/services/anorak"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAnorakSharedPipelinePage(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		const scan = "on:\n  workflow_call:\n    inputs:\n      severity:\n        type: string\n        default: high\njobs:\n  scan:\n    runs-on: x\n    steps: [{run: make}]\n"
		code, ci, _ := newAnorakRepos(t, user2, "shared-page", map[string]string{"scan.yaml": scan})
		use, err := anorak_service.CreateTrigger(ctx, code, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
			Name: "security-scan", CIRepoID: ci.ID, CIRefType: anorak_model.CIRefBranch, Pipelines: "scan.yaml", Enabled: true,
			Events: []*anorak_model.EventConfig{{Type: "pull_request", ActivityTypes: []string{"opened", "synchronize"}}},
		})
		require.NoError(t, err)
		link := fmt.Sprintf("/%s/pipelines/shared/%d", code.FullName(), use.ID)
		type card struct {
			Version        int64 `json:"version"`
			CanEdit        bool  `json:"can_edit"`
			EventsEditable bool  `json:"events_editable"`
			Params         []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"params"`
		}
		page := func(sess *TestSession) (*goquery.Document, card) {
			doc := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK).Body).doc
			var c card
			require.NoError(t, json.Unmarshal([]byte(doc.Find("#pb-shared-card").AttrOr("data-card", "")), &c))
			return doc, c
		}
		owner, reader := loginUser(t, "user2"), loginUser(t, "user4")

		t.Run("Admin", func(t *testing.T) {
			doc, c := page(owner)
			assert.Equal(t, "security-scan", doc.Find(".pb-shared-bar h2").Text())
			assert.Equal(t, "from "+ci.FullName(), doc.Find(".pb-shared-from").Text())
			assert.Equal(t, "/"+ci.FullName()+"/pipelines?file=scan.yaml", doc.Find(`.pb-sub a[href*="file="]`).AttrOr("href", ""), "Edit it in opens the file where it is edited")
			assert.Contains(t, doc.Find(".pb-sub").Text(), "Used by 1 repository")
			assert.NotContains(t, doc.Find(".pb-sub").Text(), "%!", "the count fills its place")
			list := NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", "/"+ci.FullName()+"/pipelines"), http.StatusOK).Body).doc
			assert.Equal(t, "used by 1 repository", list.Find(`.pb-f[data-path="scan.yaml"] small`).Text())
			assert.Equal(t, 1, doc.Find("#pipeline-graph").Length(), "its graph, read-only")
			assert.Empty(t, doc.Find("#pipeline-graph").AttrOr("data-editor", ""))
			assert.Equal(t, 1, doc.Find(`[data-modal-confirm="#pb-stop-using-modal"]`).Length())
			assert.True(t, c.CanEdit)
			assert.True(t, c.EventsEditable)
			require.Len(t, c.Params, 1)
			assert.Equal(t, "high", c.Params[0].Value, "the file's default until the use sets one")
		})

		t.Run("Reader", func(t *testing.T) {
			doc, c := page(reader)
			assert.False(t, c.CanEdit)
			assert.Empty(t, c.Params, "a use's settings are the admins' to see")
			assert.Equal(t, 0, doc.Find(`[data-modal-confirm="#pb-stop-using-modal"]`).Length())
			assert.Equal(t, 1, doc.Find("#pipeline-graph").Length())
			reader.MakeRequest(t, NewRequestWithJSON(t, "POST", link+"/on", map[string]any{"version": use.Version, "on_ops": []map[string]any{{"op": "add_event", "event": "push"}}}), http.StatusNotFound)
			reader.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"version": use.Version, "name": "x"}), http.StatusNotFound)
			reader.MakeRequest(t, NewRequest(t, "GET", link+"/edit"), http.StatusNotFound)
		})

		t.Run("ReaderCantReadThePipelineRepo", func(t *testing.T) {
			ci.IsPrivate = true
			_, err := db.GetEngine(ctx).ID(ci.ID).Cols("is_private").Update(ci)
			require.NoError(t, err)
			defer func() {
				ci.IsPrivate = false
				_, err := db.GetEngine(ctx).ID(ci.ID).Cols("is_private").Update(ci)
				require.NoError(t, err)
			}()
			doc, _ := page(reader)
			assert.Equal(t, 0, doc.Find("#pipeline-graph").Length())
			assert.Contains(t, doc.Find(".pb-shared-note").Text(), "You can't read "+ci.FullName())
			assert.Equal(t, 0, doc.Find(`.pb-sub a[href*="file="]`).Length())
		})

		edit := func(version int64, ops ...map[string]any) int {
			return owner.MakeRequest(t, NewRequestWithJSON(t, "POST", link+"/on", map[string]any{"version": version, "on_ops": ops}), NoExpectedStatus).Code
		}
		current := func() *anorak_model.Trigger {
			return unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: use.ID})
		}
		event := func(typ string) *anorak_model.EventConfig { // on: reads back in its own order
			for _, ev := range current().Events {
				if ev.Type == typ {
					return ev
				}
			}
			return &anorak_model.EventConfig{}
		}

		t.Run("EventsSaveAtOnce", func(t *testing.T) {
			v := current().Version
			require.Equal(t, http.StatusOK, edit(v, map[string]any{"op": "add_event", "event": "push"}, map[string]any{"op": "set_field", "event": "push", "field": "branches", "values": []string{"main"}}))
			got := current()
			require.Len(t, got.Events, 2)
			assert.Equal(t, []string{"main"}, event("push").Branches)
			assert.Greater(t, got.Version, v)
			assert.Equal(t, http.StatusConflict, edit(v, map[string]any{"op": "remove_event", "event": "push"}), "an edit from before that save")
			assert.Len(t, current().Events, 2)
			require.Equal(t, http.StatusOK, edit(got.Version, map[string]any{"op": "set_field", "event": "pull_request", "field": "types", "values": []string{"opened"}}))
			assert.Equal(t, []string{"opened"}, event("pull_request").ActivityTypes)
			assert.Equal(t, http.StatusBadRequest, edit(current().Version, map[string]any{"op": "set_anorak", "status": "x"}), "the name changes with the card's Save")
			assert.Equal(t, http.StatusBadRequest, edit(current().Version, map[string]any{"op": "set_field", "event": "push", "field": "branches", "values": []string{"[bad"}}))
			assert.Equal(t, []string{"main"}, event("push").Branches, "nothing saved")
		})

		t.Run("VersionAndSettingsSave", func(t *testing.T) {
			resp := owner.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"version": current().Version, "ref_type": "tag", "ref": "nope", "check": true}), http.StatusOK)
			assert.Contains(t, resp.Body.String(), `"ci_ref"`, "a version that doesn't resolve is said on its field")
			resp = owner.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{
				"version": current().Version, "name": "scan2", "cancel_older": true, "ref_type": "branch", "ref": "", "params": map[string]string{"severity": "low"},
			}), http.StatusOK)
			assert.Contains(t, resp.Body.String(), `"name":"scan2"`)
			got := current()
			assert.Equal(t, "scan2", got.Name)
			assert.True(t, got.CancelOlder)
			assert.Equal(t, map[string]any{"severity": "low"}, got.Params)
			resp = owner.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"version": current().Version, "name": "a b", "ref_type": "branch"}), http.StatusBadRequest)
			assert.Contains(t, resp.Body.String(), `"name"`)
		})

		t.Run("InTheList", func(t *testing.T) {
			list := NewHTMLParser(t, reader.MakeRequest(t, NewRequest(t, "GET", "/"+code.FullName()+"/pipelines"), http.StatusOK).Body)
			row := list.Find(fmt.Sprintf(`.pb-shared-list [data-use="%d"]`, use.ID))
			assert.Equal(t, link, row.AttrOr("href", ""))
			assert.Contains(t, row.Text(), "from "+ci.FullName())
			assert.Zero(t, list.Find(`a[href$="/pipelines/shared/new"]`).Length(), "Use a shared pipeline is for admins")
			doc, _ := page(owner)
			assert.Equal(t, 1, doc.Find(fmt.Sprintf(`.pb-shared-list .pb-f.on[data-use="%d"]`, use.ID)).Length(), "its row is open beside its page")
			assert.Equal(t, 1, doc.Find(`a[href$="/pipelines/shared/new"]`).Length())
			old := fmt.Sprintf("/%s/pipelines?ci=%s&file=scan.yaml", code.FullName(), ci.FullName())
			assert.Equal(t, link, owner.MakeRequest(t, NewRequest(t, "GET", old), http.StatusFound).Header().Get("Location"), "the picker's old address of a used file opens its use")
		})

		t.Run("NotTheOwnStore", func(t *testing.T) {
			store, _, err := anorak_service.EnsureOwnStore(ctx, user2, code)
			require.NoError(t, err)
			err = anorak_service.RefuseOwnStore(ctx, code, store.ID)
			assert.ErrorContains(t, err, "own pipeline store")
			require.NoError(t, anorak_service.RefuseOwnStore(ctx, code, ci.ID))
		})

		t.Run("StopUsing", func(t *testing.T) {
			resp := owner.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/%s/triggers/%d/delete", code.FullName(), use.ID)), http.StatusOK)
			assert.Contains(t, resp.Body.String(), `"/`+code.FullName()+`/pipelines"`, "back to the Pipelines page")
			unittest.AssertNotExistsBean(t, &anorak_model.Trigger{ID: use.ID})
			owner.MakeRequest(t, NewRequest(t, "GET", link), http.StatusNotFound)
		})
	})
}
