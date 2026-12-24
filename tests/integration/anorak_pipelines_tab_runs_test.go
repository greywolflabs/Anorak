// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAnorakPipelinesTabRuns(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}) // can read only public repos here
		file := "pipelines/pr.yaml"
		public, ciRepo, ciSHA := newAnorakRepos(t, user2, "tabruns", map[string]string{file: "on: workflow_call\njobs:\n  build:\n    runs-on: pmox-runner\n    steps: [{run: make}]\n"})
		private, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: "tabruns-secret", AutoInit: true, Readme: "Default", DefaultBranch: "main", IsPrivate: true}, true)
		require.NoError(t, err)

		mk := func(name string, repoID int64) *anorak_model.Trigger {
			repo := public
			if repoID == private.ID {
				repo = private
			}
			tr, err := anorak_service.CreateTrigger(ctx, repo, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
				Name: name, CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Pipelines: file,
				Events: []*anorak_model.EventConfig{{Type: "push"}, {Type: "workflow_dispatch"}}, Enabled: true,
			})
			require.NoError(t, err)
			return tr
		}
		publicTrigger := mk("ship", public.ID)
		mk("hidden-name", private.ID)
		run := func(repoID, triggerID int64, status anorak_model.RunStatus, debug bool) *anorak_model.Run {
			r := &anorak_model.Run{
				OwnerID: user2.ID, RepoID: repoID, TriggerID: triggerID, TriggerName: "x", CommitSHA: ciSHA, CIRepoID: ciRepo.ID, CICommitSHA: ciSHA,
				Status: status, Stages: [][]string{{file}}, Debug: debug,
			}
			r.PipelinePath = r.PipelineFile()
			require.NoError(t, anorak_model.InsertRun(ctx, r))
			return r
		}
		publicRun := run(public.ID, publicTrigger.ID, anorak_model.RunSuccess, false)
		privateRun := run(private.ID, 0, anorak_model.RunFailure, false) // newer, in a repo user4 can't read
		run(public.ID, publicTrigger.ID, anorak_model.RunFailure, true)  // newer still, but a debug run

		debugOnly := &anorak_model.Run{OwnerID: user2.ID, RepoID: private.ID + 1000, CommitSHA: ciSHA, CIRepoID: ciRepo.ID, CICommitSHA: ciSHA, Status: anorak_model.RunSuccess, Stages: [][]string{{file}}, PipelinePath: file, Debug: true}
		require.NoError(t, anorak_model.InsertRun(ctx, debugOnly))
		candidates, err := anorak_model.RepoIDsWithPipelineRuns(ctx, ciRepo.ID, []string{file})
		require.NoError(t, err)
		assert.NotContains(t, candidates, debugOnly.RepoID, "a repo with only debug runs takes no place under the 500-repo cap")

		page := func(user *user_model.User) *HTMLDoc {
			return NewHTMLParser(t, loginUser(t, user.Name).MakeRequest(t, NewRequest(t, "GET", "/"+ciRepo.FullName()+"/pipelines?file="+url.QueryEscape(file)), http.StatusOK).Body)
		}
		outsider := page(user4)
		sub := outsider.Find(".pb-hchips, #pb-side").Text()
		assert.Contains(t, sub, public.FullName()+" › ship")
		assert.Contains(t, sub, "#"+idText(publicRun.ID), "the last run among the repos user4 can read, debug runs left out")
		html, err := outsider.doc.Html()
		require.NoError(t, err)
		assert.NotContains(t, html, "hidden-name", "nothing from a repo user4 can't read: no trigger names")
		assert.NotContains(t, html, private.Name)
		assert.NotContains(t, outsider.doc.Text(), "#"+idText(privateRun.ID)) // text: the page escapes quotes as &#34;
		assert.Equal(t, 1, outsider.Find(".pb-f .pb-dot.d-ok").Length(), "the dot is the visible last run's")
		assert.Zero(t, outsider.Find(".pb-btn[href$='/run']").Length(), "user4 may not run the trigger")

		anonymous := NewHTMLParser(t, MakeRequest(t, NewRequest(t, "GET", "/"+ciRepo.FullName()+"/pipelines?file="+url.QueryEscape(file)), http.StatusOK).Body)
		anonHTML, err := anonymous.doc.Html()
		require.NoError(t, err)
		assert.NotContains(t, anonHTML, "hidden-name", "a signed-out viewer of the public pipeline repo learns nothing of the private repo either")
		assert.NotContains(t, anonymous.doc.Text(), "#"+idText(privateRun.ID))
		assert.Contains(t, anonymous.Find(".pb-hchips, #pb-side").Text(), "#"+idText(publicRun.ID))

		owner := page(user2)
		assert.Contains(t, owner.Find(".pb-hchips, #pb-side").Text(), "#"+idText(privateRun.ID), "user2 reads both repos: the private run is the newest")
		assert.Equal(t, 1, owner.Find(".pb-f .pb-dot.d-fail").Length())
		assert.Equal(t, 2, owner.Find(".pb-run-menu a.item[href$='/run']").Length(), "two triggers user2 may run make two Run now items")
		assert.Regexp(t, `^The live version \(\d+\), on a branch you pick`, owner.Find(".pb-run-menu a.item .pb-mi-desc").First().Text(), "Run now names the live version it runs")
		assert.Contains(t, owner.Find("[data-testid=pb-run-foot]").Text(), "Run one node: open it and use Test this node")
		_, err = anorak_model.AddCILink(ctx, public.ID, ciRepo.ID, user2.ID)
		require.NoError(t, err)
		usePage := fmt.Sprintf("/%s/pipelines/shared/%d", public.FullName(), publicTrigger.ID)
		sess := loginUser(t, user2.Name)
		filePage := func(link string) string { // a use of a linked file lives on that file's page
			return sess.MakeRequest(t, NewRequest(t, "GET", link), http.StatusSeeOther).Header().Get("Location")
		}
		fromCode := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", filePage(usePage)), http.StatusOK).Body)
		assert.Equal(t, "/"+public.FullName()+"/triggers/"+idText(publicTrigger.ID)+"/run", fromCode.Find(".pb-run-menu a.item[href$='/run']").AttrOr("href", ""))
		own := fromCode.Find(".pb-hchips").Text()
		assert.Contains(t, own, "#"+idText(publicRun.ID), "the code repo's page shows its own last run, not the private repo's newer one")
		assert.NotContains(t, own, "#"+idText(privateRun.ID))
		assert.NotContains(t, fromCode.Find(".pb-head, #pb-side").Text(), "hidden-name", "nor the other repo's trigger, which only a rename or delete warns of")
		outside := loginUser(t, user4.Name)
		at := outside.MakeRequest(t, NewRequest(t, "GET", usePage), http.StatusSeeOther).Header().Get("Location")
		assert.NotContains(t, outside.MakeRequest(t, NewRequest(t, "GET", at), http.StatusOK).Body.String(), "hidden-name", "and nothing of it anywhere in the page for who can't read that repo")
		assert.Equal(t, 1, fromCode.Find(".pb-file-list .pb-f.on .pb-dot.d-ok").Length(), "its row's dot is its own run's")
		sess.MakeRequest(t, NewRequest(t, "GET", filePage(usePage+"?run="+idText(privateRun.ID))), http.StatusNotFound) // user2 reads it, but it's another repo's run
		require.NoError(t, anorak_service.DeleteTrigger(ctx, public, anorak_service.TriggerChangeBy{Doer: user2}, publicTrigger.ID))
		afterDelete := page(user4).Find(".pb-hchips, #pb-side").Text()
		assert.NotContains(t, afterDelete, "› ship", "the deleted trigger no longer starts it")
		assert.Contains(t, afterDelete, "#"+idText(publicRun.ID), "but its run stays as history")

		old := &anorak_model.Run{OwnerID: user2.ID, RepoID: public.ID, CommitSHA: ciSHA, CIRepoID: ciRepo.ID, CICommitSHA: ciSHA, Status: anorak_model.RunSuccess, Stages: [][]string{{file}}}
		// as stored before the column existed, with spacing JSON may have
		require.NoError(t, anorak_model.InsertRun(ctx, old))
		_, err = db.GetEngine(ctx).Exec("UPDATE branci_run SET stages = ? WHERE id = ?", `[ [ "`+file+`" ] ]`, old.ID)
		require.NoError(t, err)
		require.NoError(t, anorak_model.BackfillRunPipelinePaths(ctx))
		var filled anorak_model.Run
		_, err = db.GetEngine(ctx).ID(old.ID).Get(&filled)
		require.NoError(t, err)
		assert.Equal(t, file, filled.PipelinePath)
		assert.Contains(t, page(user4).Find(".pb-hchips, #pb-side").Text(), "#"+idText(old.ID), "a backfilled run counts")
	})
}

func idText(n int64) string { return strconv.FormatInt(n, 10) }
