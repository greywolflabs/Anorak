// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"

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
			Events: []*anorak_model.EventConfig{{Type: "pull_request", ActivityTypes: []string{"opened", "synchronize"}, Inputs: []string{"severity=from-the-event"}}},
		})
		require.NoError(t, err)
		link := fmt.Sprintf("/%s/pipelines/shared/%d", code.FullName(), use.ID)
		type card struct {
			Version        int64  `json:"version"`
			CanEdit        bool   `json:"can_edit"`
			EventsEditable bool   `json:"events_editable"`
			StopLink       string `json:"stop_link"`
			OwnRuleLink    string `json:"own_rule_link"`
			Params         []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"params"`
		}
		pageAt := func(sess *TestSession, link string) (*goquery.Document, card) {
			doc := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK).Body).doc
			var c card
			require.NoError(t, json.Unmarshal([]byte(doc.Find("#pb-shared-card").AttrOr("data-card", "")), &c))
			return doc, c
		}
		page := func(sess *TestSession) (*goquery.Document, card) { return pageAt(sess, link) }
		owner, reader := loginUser(t, "user2"), loginUser(t, "user4")

		t.Run("Admin", func(t *testing.T) {
			doc, c := page(owner)
			assert.Equal(t, "scan.yaml", doc.Find(".pb-head h2").Text(), "the page is the file's, not the typed name's")
			assert.Equal(t, "/"+ci.FullName()+"/pipelines?file=scan.yaml", doc.Find(`[data-testid="kept-in"] a`).AttrOr("href", ""), "Kept in opens the file where it is edited")
			assert.Contains(t, doc.Find(`[data-testid="use-starts-on"]`).Text(), "Pull request", "what starts it here")
			assert.Regexp(t, `Read-only: version \d+ runs here`, doc.Find(`[data-testid="read-only"]`).Text(), "the graph is production's newest version")
			assert.Equal(t, "Used by 1 repository", doc.Find(`#pb-side [data-testid="used-by"]`).Text())
			assert.Equal(t, 1, doc.Find("#pb-tab-graph.on").Length(), "it opens on its graph")
			assert.Equal(t, 1, doc.Find("#pb-pane-repo.tw-hidden").Length())
			assert.Contains(t, doc.Find("#pipeline-graph").AttrOr("data-graph", ""), `"link":"#pb-pane-repo"`, "the graph's Starts on card opens This repo")
			list := NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", "/"+ci.FullName()+"/pipelines"), http.StatusOK).Body).doc
			assert.Equal(t, "used by 1 repository", list.Find(`.pb-f[data-path="scan.yaml"] small`).Text())
			assert.Equal(t, 1, doc.Find("#pipeline-graph").Length(), "its graph, read-only")
			assert.Empty(t, doc.Find("#pipeline-graph").AttrOr("data-editor", ""))
			assert.Equal(t, 1, doc.Find("#pb-stop-using-modal").Length())
			assert.Equal(t, fmt.Sprintf("/%s/triggers/%d/delete", code.FullName(), use.ID), c.StopLink)
			assert.True(t, c.CanEdit)
			assert.True(t, c.EventsEditable)
			require.Len(t, c.Params, 1)
			assert.Equal(t, "high", c.Params[0].Value, "the file's default until the use sets one")
			assert.Contains(t, doc.Find("#pb-shared-card").AttrOr("data-card", ""), "from-the-event")
		})

		t.Run("Reader", func(t *testing.T) {
			doc, c := page(reader)
			assert.False(t, c.CanEdit)
			assert.Empty(t, c.Params, "a use's settings are the admins' to see")
			assert.NotContains(t, doc.Find("#pb-shared-card").AttrOr("data-card", ""), "from-the-event", "and what an event fills them with")
			assert.Equal(t, 0, doc.Find("#pb-stop-using-modal").Length())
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
			assert.Equal(t, 0, doc.Find("#pipeline-graph, #pb-tab-graph, #pb-side").Length())
			assert.Contains(t, doc.Find(`[data-testid="shared-use-unreadable"]`).Text(), "You can't read "+ci.FullName())
			assert.Equal(t, 0, doc.Find(`[data-testid="kept-in"] a`).Length())
			assert.Equal(t, 1, doc.Find("#pb-tab-repo.on").Length(), "This repo is all there is to show")
			assert.Equal(t, 0, doc.Find("#pb-pane-repo.tw-hidden").Length())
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
			row := list.Find(fmt.Sprintf(`[data-pb-use-group="%s"] + .pb-file-list [data-use="%d"]`, ci.FullName(), use.ID))
			assert.Equal(t, link, row.AttrOr("href", ""))
			assert.Equal(t, "scan.yaml", row.Find(".tw-font-mono").Text(), "a row is its file, under From its repository")
			assert.NotContains(t, row.Text(), "scan2", "its typed name shows only where a file has several rows")
			assert.Equal(t, "live", row.Find(".pb-ftag").Text())
			assert.Zero(t, list.Find(`a[href$="/pipelines/shared/new"]`).Length(), "Use one file is for admins")
			doc, _ := page(owner)
			assert.Equal(t, 1, doc.Find(fmt.Sprintf(`.pb-f.on[data-use="%d"]`, use.ID)).Length(), "its row is open beside its page")
			assert.Equal(t, "Use one file", doc.Find(`[data-linked-foot] a[href$="/pipelines/shared/new"]`).Text())
			old := fmt.Sprintf("/%s/pipelines?ci=%s&file=scan.yaml", code.FullName(), ci.FullName())
			assert.Equal(t, link, owner.MakeRequest(t, NewRequest(t, "GET", old), http.StatusFound).Header().Get("Location"), "the picker's old address of a used file opens its use")
		})

		t.Run("StopUsing", func(t *testing.T) {
			resp := owner.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/%s/triggers/%d/delete", code.FullName(), use.ID)), http.StatusOK)
			assert.Contains(t, resp.Body.String(), `"/`+code.FullName()+`/pipelines"`, "back to the Pipelines page")
			unittest.AssertNotExistsBean(t, &anorak_model.Trigger{ID: use.ID})
			owner.MakeRequest(t, NewRequest(t, "GET", link), http.StatusNotFound)
		})

		t.Run("OnItsLinkedFilesPage", func(t *testing.T) {
			use, err := anorak_service.CreateTrigger(ctx, code, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
				Name: "scan-here", CIRepoID: ci.ID, CIRefType: anorak_model.CIRefBranch, Pipelines: "scan.yaml", Enabled: true,
				Events: []*anorak_model.EventConfig{{Type: "push", Branches: []string{"main"}}},
			})
			require.NoError(t, err)
			link := fmt.Sprintf("/%s/pipelines/shared/%d", code.FullName(), use.ID)
			require.NoError(t, anorak_service.LinkCIRepo(ctx, user2, code, ci))
			q := url.Values{"ci": {ci.FullName()}, "file": {"scan.yaml"}}
			file := "/" + code.FullName() + "/pipelines?" + q.Encode()
			assert.Equal(t, file, owner.MakeRequest(t, NewRequest(t, "GET", link), http.StatusSeeOther).Header().Get("Location"), "the use that stands in for a linked file opens on the file's page")
			assert.Equal(t, file+"&tab=repo&update=1", owner.MakeRequest(t, NewRequest(t, "GET", link+"?update=1"), http.StatusSeeOther).Header().Get("Location"))
			doc, c := pageAt(owner, file)
			assert.Equal(t, 1, doc.Find("#pb-tab-graph.on").Length())
			assert.Equal(t, 1, doc.Find("#pb-tab-repo").Length())
			assert.Contains(t, doc.Find("#pipeline-graph").AttrOr("data-graph", ""), `"link":"#pb-pane-repo"`)
			assert.Contains(t, doc.Find(".pb-hchips").Text(), "Push: main", "the head says what starts it here, not the file's on:")
			assert.Equal(t, link+"/to-linked", c.StopLink, "Stop using leaves the file to its own start rule")
			assert.Contains(t, c.OwnRuleLink, "/scan.yaml/~on")
			doc, _ = pageAt(owner, file+"&tab=repo")
			assert.Equal(t, 1, doc.Find("#pb-tab-repo.on").Length())
			assert.Equal(t, 1, doc.Find("#pipeline-graph.tw-hidden").Length())
			assert.Equal(t, 0, doc.Find("#pb-pane-repo.tw-hidden").Length())

			owner.MakeRequest(t, NewRequest(t, "POST", c.StopLink), http.StatusOK)
			unittest.AssertNotExistsBean(t, &anorak_model.Trigger{ID: use.ID})
			rows, err := anorak_model.ListFileTriggers(ctx, code.ID, ci.ID)
			require.NoError(t, err)
			require.Len(t, rows, 1, "the file starts by its own rule again")
			plain := NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", file), http.StatusOK).Body)
			assert.Zero(t, plain.Find("#pb-tab-repo").Length(), "and its page is a plain linked file's")
		})
	})
}

// TestAnorakPipelinesListRows: a code repository's list has a row per file under the pipeline repository it comes from,
// saying what starts it there, and names the rows of a file it uses more than once.
func TestAnorakPipelinesListRows(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		const wf = "on:\n  push:\n    branches: [main]\n  workflow_dispatch:\njobs:\n  a:\n    runs-on: x\n    steps: [{run: make}]\n"
		code, ci, first := newAnorakRepos(t, user2, "list-rows", map[string]string{"build.yaml": wf, "ops/deploy.yaml": wf})
		pipelineRepo := func(name string, files map[string]string) *repo_model.Repository {
			repo, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: name, AutoInit: files != nil, Readme: "Default", DefaultBranch: "main"}, true)
			require.NoError(t, err)
			require.NoError(t, anorak_model.MarkPipelineRepo(ctx, repo))
			if files != nil {
				testCreateFileInBranch(t, user2, repo, createFileInBranchOptions{OldBranch: "main"}, files)
			}
			return repo
		}
		other, empty := pipelineRepo("list-rows-other", map[string]string{"deploy.yaml": wf}), pipelineRepo("list-rows-empty", nil)
		use := func(opts anorak_service.TriggerOptions) *anorak_model.Trigger {
			opts.Enabled = true
			if opts.CIRefType == "" {
				opts.CIRefType = anorak_model.CIRefBranch
			}
			u, err := anorak_service.CreateTrigger(ctx, code, anorak_service.TriggerChangeBy{Doer: user2}, opts)
			require.NoError(t, err)
			return u
		}
		byHand := []*anorak_model.EventConfig{{Type: "workflow_dispatch"}}
		onTags := []*anorak_model.EventConfig{{Type: "push", Tags: []string{"v*"}}}
		use(anorak_service.TriggerOptions{Name: "deploy-staging", CIRepoID: other.ID, Pipelines: "deploy.yaml", Events: byHand})
		prod := use(anorak_service.TriggerOptions{Name: "deploy-prod", CIRepoID: other.ID, Pipelines: "deploy.yaml", Events: onTags})
		owner := loginUser(t, "user2")
		list := func(query string) *HTMLDoc {
			return NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", "/"+code.FullName()+"/pipelines"+query), http.StatusOK).Body)
		}
		texts := func(rows *goquery.Selection) []string {
			return rows.Map(func(_ int, r *goquery.Selection) string {
				return r.Find(".tw-font-mono").Text() + " " + r.Find(".pb-ftag").Text() + " | " + r.Find("small").Text()
			})
		}
		useLink := func(u *anorak_model.Trigger) string {
			return fmt.Sprintf("/%s/pipelines/shared/%d", code.FullName(), u.ID)
		}

		t.Run("NothingLinked", func(t *testing.T) {
			doc := list("")
			rows := doc.Find(fmt.Sprintf(`[data-pb-use-group="%s"] + .pb-file-list .pb-f`, other.FullName()))
			assert.Equal(t, []string{"deploy.yaml live | deploy-staging · Only ▶ Run now", "deploy.yaml live | deploy-prod · Tag: v*"}, texts(rows), "a file used twice names each row")
			assert.Equal(t, useLink(prod), rows.Last().AttrOr("href", ""))
			foot := doc.Find("[data-linked-foot]")
			assert.Contains(t, foot.Text(), "Nothing linked")
			assert.Contains(t, foot.Text(), "Link one")
			assert.Equal(t, "Use one file", foot.Find(`a[href$="/pipelines/shared/new"]`).Text())
		})

		t.Run("BesideAnEmptyLinkedRepository", func(t *testing.T) {
			_, err := anorak_model.AddCILink(ctx, code.ID, empty.ID, user2.ID)
			require.NoError(t, err)
			doc := list("")
			assert.Contains(t, doc.Find(fmt.Sprintf(`[data-pb-group="%s"] + .pb-none`, empty.FullName())).Text(), "None yet")
			assert.Equal(t, 2, doc.Find(fmt.Sprintf(`[data-pb-use-group="%s"] + .pb-file-list .pb-f[data-use]`, other.FullName())).Length(), "what it uses from another repository stays listed")
			assert.Contains(t, doc.Find("[data-linked-foot]").Text(), "Link another")
		})

		linked := "?ci=" + url.QueryEscape(ci.FullName()) + "&file=build.yaml"
		t.Run("Linked", func(t *testing.T) {
			build := use(anorak_service.TriggerOptions{Name: "build-here", CIRepoID: ci.ID, Pipelines: "build.yaml", Events: onTags})
			pinned := use(anorak_service.TriggerOptions{Name: "deploy-pinned", CIRepoID: ci.ID, CIRefType: anorak_model.CIRefVersion, CIRef: first, Pipelines: "ops/deploy.yaml", Events: byHand})
			require.NoError(t, anorak_service.LinkCIRepo(ctx, user2, code, ci))
			doc := list(linked)
			rows := doc.Find(fmt.Sprintf(`[data-pb-group="%s"] + .pb-file-list .pb-f`, ci.FullName()))
			got := texts(rows)
			require.Len(t, got, 3)
			assert.Equal(t, "build.yaml live | Tag: v*", got[0], "the use that stands in for a file's start rule is the file's row")
			assert.Equal(t, 1, doc.Find(`.pb-f.on[data-path="build.yaml"]`).Length(), "which opens the file's page")
			assert.Zero(t, doc.Find(fmt.Sprintf(`[data-use="%d"]`, build.ID)).Length())
			assert.Equal(t, "deploy.yaml live | Push: main", got[1], "a file that starts by its own rule keeps its row")
			assert.Regexp(t, `^deploy\.yaml live \| deploy-pinned · v\d+ · Only ▶ Run now$`, got[2], "and its other use has the row after it")
			assert.Equal(t, []string{useLink(pinned), "ops"}, []string{rows.Last().AttrOr("href", ""), rows.Last().AttrOr("data-folder", "")})
		})

		t.Run("NotAvailableAnyMore", func(t *testing.T) {
			require.NoError(t, anorak_model.UnmarkPipelineRepo(ctx, other.ID))
			doc := list(linked)
			assert.Contains(t, doc.Find(`[data-pb-use-group=""]`).Text(), "Not available any more")
			tags := doc.Find(`[data-pb-use-group=""] + .pb-file-list .pb-f .pb-ftag`)
			assert.Equal(t, "offoff", tags.Text())
			assert.Contains(t, tags.First().AttrOr("title", ""), "can use any more", "why shows on hover")
			assert.NotContains(t, doc.Find("#pb-list").Text(), other.Name, "nothing names its repository")
		})
	})
}
