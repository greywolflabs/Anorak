// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	"gitea.dev/models/organization"
	perm_model "gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	actions_service "gitea.dev/services/actions"
	anorak_service "gitea.dev/services/anorak"
	release_service "gitea.dev/services/release"
	repo_service "gitea.dev/services/repository"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakPipelinesTabPages checks the Pipelines tab's pages beside the builder: Files with a repo's own workflows,
// Triggers with no pipeline repo, a pipeline repo's Used by, and who sees the tab.
func TestAnorakPipelinesTabPages(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		owner, reader := loginUser(t, user2.Name), loginUser(t, user4.Name)
		newRepo := func(name string, private, init bool) *repo_model.Repository {
			repo, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: name, AutoInit: init, Readme: "Default", DefaultBranch: "main", IsPrivate: private}, true)
			require.NoError(t, err)
			if !repo.UnitEnabled(ctx, unit.TypeActions) {
				require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: repo.ID, Type: unit.TypeActions, Config: &repo_model.ActionsConfig{}}))
			}
			return repo
		}
		page := func(sess *TestSession, link string) *HTMLDoc {
			return NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK).Body)
		}
		const job = "jobs:\n  build:\n    runs-on: x\n    steps: [{run: make}]\n"
		succeeded := func(repo *repo_model.Repository, workflow string) *actions_model.ActionRun {
			index, err := db.GetNextResourceIndex(ctx, "action_run_index", repo.ID)
			require.NoError(t, err)
			run := &actions_model.ActionRun{
				Title: workflow, RepoID: repo.ID, OwnerID: repo.OwnerID, WorkflowID: workflow, Index: index, TriggerUserID: user2.ID,
				Ref: "refs/heads/" + repo.DefaultBranch, CommitSHA: strings.Repeat("a", 40), Event: "workflow_dispatch", TriggerEvent: "workflow_dispatch", Status: actions_model.StatusSuccess,
			}
			require.NoError(t, db.Insert(ctx, run))
			return run
		}

		t.Run("Workflows", func(t *testing.T) {
			repo := newRepo("tab-files", false, true)
			testCreateFileInBranch(t, user2, repo, createFileInBranchOptions{OldBranch: "main"}, map[string]string{
				".gitea/workflows/build.yml":     "on:\n  workflow_dispatch:\n" + job,
				".gitea/workflows/nightly.yml":   "on:\n  schedule:\n    - cron: '0 3 * * *'\n" + job,
				".gitea/workflows/zz-broken.yml": "on: workflow_dispatch\njobs: [\n",
			})
			testCreateFileInBranch(t, user2, repo, createFileInBranchOptions{OldBranch: "main", NewBranch: "feature"}, map[string]string{".gitea/workflows/feature.yml": "on: workflow_dispatch\n" + job})
			run := succeeded(repo, "build.yml")
			base := "/" + repo.FullName()

			doc := page(owner, base+"/pipelines")
			assert.Equal(t, 1, doc.Find("[data-pipelines-empty]").Length(), "linking none, the tab says where Anorak pipelines live")
			assert.Zero(t, doc.Find(".pb-wf-list .pb-f.on").Length())
			doc = page(owner, base+"/pipelines?workflow=build.yml")
			assert.Equal(t, []string{"build.yml", "nightly.yml", "zz-broken.yml"}, doc.Find(".pb-wf-list .pb-f").Map(func(_ int, s *goquery.Selection) string { return s.AttrOr("data-workflow", "") }))
			assert.Equal(t, "build.yml", doc.Find(".pb-wf-list .pb-f.on").AttrOr("data-workflow", ""))
			assert.Equal(t, 1, doc.Find(`.pb-f[data-workflow="build.yml"] .pb-dot.d-ok`).Length(), "its last run")
			assert.Equal(t, 1, doc.Find(`.pb-f[data-workflow="zz-broken.yml"] small.pb-broken`).Length())
			assert.Contains(t, doc.Find("pre.pb-yaml").Text(), "workflow_dispatch")
			assert.Equal(t, fmt.Sprintf("#%d", run.Index), doc.Find(fmt.Sprintf(`.pb-hchips a[href="%s/actions/runs/%d"]`, base, run.ID)).Text())
			assert.Equal(t, base+"/_edit/main/.gitea/workflows/build.yml", doc.Find(".pb-bar a.pb-btn:not(#pb-view-latest-run)").AttrOr("href", ""))
			assert.Equal(t, fmt.Sprintf("%s/actions/runs/%d", base, run.ID), doc.Find("#pb-view-latest-run").AttrOr("href", ""), "View latest run opens the finished run")
			assert.Equal(t, 1, doc.Find(".pb-bar button.pb-bp.show-modal").Length(), "Run opens the dispatch form")
			assert.Contains(t, doc.Find("#runWorkflowDispatchForm").AttrOr("action", ""), base+"/actions/run?workflow=build.yml")
			assert.Contains(t, doc.Find("#runWorkflowDispatchForm").AttrOr("action", ""), "from=pipelines")
			assert.Equal(t, base+"/actions/disable?workflow=build.yml&from=pipelines", doc.Find(".pb-more-btn a.link-action").AttrOr("data-url", ""))
			assert.Equal(t, base+"/_new/main/?filename=.gitea%2Fworkflows%2F", doc.Find(".pb-wf-list ~ a.pb-addl").AttrOr("href", ""))
			assert.Zero(t, doc.Find(".pb-files [data-pb-new-file]").Length(), "no + New pipeline before a pipeline repository is linked")

			doc = page(emptyTestSession(t), base+"/pipelines?workflow=build.yml")
			assert.Equal(t, 1, doc.Find(`.pb-f[data-workflow="build.yml"] .pb-dot.d-ok`).Length(), "a public repo's runs are anyone's to read")
			assert.Zero(t, doc.Find(".pb-bar a.pb-btn:not(#pb-view-latest-run), .pb-bar button.pb-bp, .pb-more-btn a.link-action, a.pb-addl, #runWorkflowDispatchModal").Length(), "no edit, run or toggle for a visitor")
			assert.Equal(t, 1, doc.Find("#pb-view-latest-run").Length(), "who reads the runs can open the latest")
			assert.Equal(t, 1, doc.Find(".pb-more-btn .item.show-modal").Length(), "the status badge is anyone's, as on the Actions list")

			redirect := DecodeJSON(t, owner.MakeRequest(t, NewRequest(t, "POST", base+"/actions/disable?workflow=nightly.yml&from=pipelines"), http.StatusOK), map[string]any{})
			assert.Equal(t, base+"/pipelines?workflow=nightly.yml", redirect["redirect"], "disabling from Files comes back to it")
			doc = page(owner, base+"/pipelines?workflow=nightly.yml")
			assert.Equal(t, "disabled", strings.TrimSpace(doc.Find(`.pb-f[data-workflow="nightly.yml"] small`).Text()))
			assert.Equal(t, 1, doc.Find(".pb-bar button.pb-bp[disabled]").Length(), "a disabled workflow doesn't run")
			assert.Equal(t, base+"/actions/enable?workflow=nightly.yml&from=pipelines", doc.Find(".pb-more-btn a.link-action").AttrOr("data-url", ""))

			// the workflows' own ref: a file only on a branch opens, edits and runs there, and Run and Disable come back to it
			doc = page(owner, base+"/pipelines?wf_ref_type=branch&wf_ref=feature&workflow=feature.yml")
			assert.Equal(t, base+"/_edit/feature/.gitea/workflows/feature.yml", doc.Find(".pb-bar a.pb-btn").AttrOr("href", ""))
			assert.Equal(t, "refs/heads/feature", doc.Find(`#runWorkflowDispatchForm input[name="ref"]`).AttrOr("value", ""))
			back := base + "/pipelines?wf_ref=feature&wf_ref_type=branch&workflow=feature.yml"
			dispatched := owner.MakeRequest(t, NewRequestWithValues(t, "POST", doc.Find("#runWorkflowDispatchForm").AttrOr("action", ""), map[string]string{"ref": "refs/heads/feature"}), http.StatusSeeOther)
			assert.Equal(t, back, dispatched.Header().Get("Location"))
			toggle := DecodeJSON(t, owner.MakeRequest(t, NewRequest(t, "POST", doc.Find(".pb-more-btn a.link-action").AttrOr("data-url", "")), http.StatusOK), map[string]any{})
			assert.Equal(t, back, toggle["redirect"])
			assert.Equal(t, base+"/pipelines/runs?file=build.yml", owner.MakeRequest(t, NewRequest(t, "GET", base+"/actions?workflow=build.yml"), http.StatusFound).Header().Get("Location"))
			assert.Equal(t, base+"/pipelines?wf_ref=feature&wf_ref_type=branch&workflow=build.yml", doc.Find(`.pb-f[data-workflow="build.yml"]`).AttrOr("href", ""))
			assert.Contains(t, page(owner, base+"/pipelines?workflow=feature.yml").Find(".pb-main .pb-empty").Text(), "isn't at this ref")
			require.NoError(t, release_service.CreateNewTag(ctx, user2, repo, "main", "v1", ""))
			assert.Equal(t, "refs/tags/v1", page(owner, base+"/pipelines?wf_ref_type=tag&wf_ref=v1&workflow=build.yml").Find(`#runWorkflowDispatchForm input[name="ref"]`).AttrOr("value", ""), "a tag's workflow runs from that tag")
			owner.MakeRequest(t, NewRequest(t, "GET", base+"/pipelines?wf_ref_type=branch&wf_ref=nope"), http.StatusNotFound)

			empty := newRepo("tab-empty", false, false)
			link := page(owner, "/"+empty.FullName()+"/pipelines").Find(".pb-wf-list ~ a.pb-addl").AttrOr("href", "")
			assert.Equal(t, "/"+empty.FullName()+"/_new/main/?filename=.gitea%2Fworkflows%2F", link)
			editor := owner.MakeRequest(t, NewRequest(t, "GET", link), http.StatusSeeOther).Header().Get("Location") // the editor turns ?filename= into its path
			owner.MakeRequest(t, NewRequest(t, "GET", editor), http.StatusOK)                                        // and makes an empty repo's first file
		})

		t.Run("WorkflowsInTheEditor", func(t *testing.T) {
			repo := newRepo("tab-wf-edit", false, true)
			const lib = "on: workflow_call\n" + job
			testCreateFileInBranch(t, user2, repo, createFileInBranchOptions{OldBranch: "main"}, map[string]string{
				".gitea/workflows/ci.yml":  "on: push\n" + job,
				".gitea/workflows/lib.yml": lib,
				".github/workflows/ci.yml": "on: push\n" + job, // .gitea/workflows is the folder Actions runs
			})
			require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, repo, user4, perm_model.AccessModeRead))
			base := "/" + repo.FullName()
			wf := ".gitea/workflows/ci.yml"

			doc := page(owner, base+"/pipelines?workflow=ci.yml")
			graph := doc.Find("#pipeline-graph")
			editor := graph.AttrOr("data-editor", "")
			assert.Contains(t, editor, `"edit_link":"`+base+`/pipelines/edit"`, "a workflow saves to the repo that holds it")
			assert.Contains(t, editor, `"repo":"`+repo.FullName()+`"`)
			assert.Contains(t, editor, `"callable":["./.gitea/workflows/lib.yml"]`)
			assert.Contains(t, editor, `"off":"Move to pipelines to use agent nodes"`)
			assert.NotContains(t, editor, `"files_post"`, "no file operations: the code view renames and deletes workflows")
			assert.Equal(t, base+"/pipelines/"+wf+"/{node}?wf_ref=main&wf_ref_type=branch", graph.AttrOr("data-node-link", ""))
			assert.Equal(t, 1, doc.Find("#pb-tab-graph").Length())
			assert.Contains(t, page(reader, base+"/pipelines?workflow=ci.yml").Find("#pipeline-graph").AttrOr("data-editor", ""), `"fork":"user4/`+repo.Name+`"`, "readers propose through a fork")
			archivedFork(t, user4, repo)
			assert.Empty(t, page(reader, base+"/pipelines?workflow=ci.yml").Find("#pipeline-graph").AttrOr("data-editor", ""), "readers who can't fork see it read-only")

			node := page(owner, base+"/pipelines/"+wf+"/build")
			back := node.Find(".pb-back").AttrOr("href", "")
			assert.Equal(t, base+"/pipelines?wf_ref_type=branch&wf_ref=main&file="+url.QueryEscape(wf), back)
			assert.Equal(t, base+"/pipelines?wf_ref=main&wf_ref_type=branch&workflow=ci.yml", owner.MakeRequest(t, NewRequest(t, "GET", back), http.StatusFound).Header().Get("Location"))
			assert.Equal(t, 1, node.Find("[data-pb-test], [data-pb-test-off]").Length(), "Test this node, on or off by the push's own run")
			reader.MakeRequest(t, NewRequest(t, "GET", base+"/pipelines/"+wf+"/nope"), http.StatusNotFound)                      // a node only a writer's draft could have
			owner.MakeRequest(t, NewRequest(t, "GET", base+"/pipelines/.github/workflows/ci.yml/build"), http.StatusNotFound)    // a folder Actions doesn't run
			owner.MakeRequest(t, NewRequest(t, "GET", base+"/pipelines?file=.github%2Fworkflows%2Fci.yml"), http.StatusNotFound) // never opens its namesake

			edit := func(sess *TestSession, status int, body map[string]any) map[string]any {
				out := map[string]any{}
				_ = json.Unmarshal(sess.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"/pipelines/edit", body), status).Body.Bytes(), &out)
				return out
			}
			addNode := func(kind, uses string) map[string]any {
				return map[string]any{"branch": "main", "file": wf, "content": "on: push\n" + job, "file_ops": []any{map[string]any{"op": "add_node", "kind": kind, "uses": uses}}}
			}
			added := edit(owner, http.StatusOK, addNode("workflow", "./.gitea/workflows/lib.yml"))
			assert.Contains(t, added["content"], "uses: ./.gitea/workflows/lib.yml", "a workflow node calls another workflow file")
			assert.Contains(t, edit(owner, http.StatusBadRequest, addNode("agent", ""))["errorMessage"], "Move to pipelines")
			edit(owner, http.StatusBadRequest, addNode("workflow", "./.gitea/workflows/ci.yml"))                                                                                // not itself, and ci.yml isn't callable
			edit(owner, http.StatusNotFound, map[string]any{"branch": "main", "file": "a.yaml", "content": job})                                                                // no pipeline files in a code repo
			edit(owner, http.StatusNotFound, map[string]any{"branch": "main", "file": wf, "content": job, "overlay": map[string]any{"a.yaml": map[string]any{"op": "create"}}}) // nor in its overlay
			denied := reader.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"/pipelines/edit", addNode("workflow", "./.gitea/workflows/lib.yml")), NoExpectedStatus)
			assert.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, denied.Code)

			head, err := git.GetBranchCommitID(ctx, repo, "main")
			require.NoError(t, err)
			blob, err := anorak_service.PipelineFileBlobID(ctx, repo, head, wf)
			require.NoError(t, err)
			files := []any{map[string]any{"path": wf, "op": "update", "content": added["content"], "blob": blob}}
			var check anorak_service.ProposalCheck
			require.NoError(t, json.Unmarshal(owner.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"/pipelines/propose", map[string]any{"branch": "main", "files": files, "check": true}), http.StatusOK).Body.Bytes(), &check))
			assert.True(t, strings.HasPrefix(check.Branch, "workflow/"), check.Branch)
			assert.Empty(t, check.Files[0].Triggers, "a workflow runs on its own events")
			opened := map[string]any{}
			require.NoError(t, json.Unmarshal(owner.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"/pipelines/propose", map[string]any{"branch": "main", "files": files, "new_branch": check.Branch, "title": check.Title}), http.StatusOK).Body.Bytes(), &opened))
			assert.Contains(t, opened["url"], base+"/pulls/", "the pull request opens in the repo that holds the file")
			owner.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"/pipelines/propose", map[string]any{"branch": "main", "files": []any{map[string]any{"path": "a.yaml", "op": "create", "content": job}}, "check": true}), http.StatusNotFound)

			assert.Equal(t, base+"/pipelines?workflow=ci.yml", page(owner, base+"/src/branch/main/"+wf).Find(`a[href^="`+base+`/pipelines?workflow="]`).AttrOr("href", ""), "the code view opens it in the editor")

			// Starts on: the graph's first card and its page, which edits on: field by field
			startsOn := base + "/pipelines/" + wf + "/~on?wf_ref=main&wf_ref_type=branch"
			var card struct {
				StartsOn struct {
					Summary string `json:"summary"`
					Link    string `json:"link"`
					Action  string `json:"action"`
				} `json:"startsOn"`
			}
			data := graph.AttrOr("data-graph", "")
			require.NoError(t, json.Unmarshal([]byte(data), &card))
			assert.Equal(t, "Push", card.StartsOn.Summary, data)
			assert.Equal(t, startsOn, card.StartsOn.Link)
			assert.Equal(t, "Edit", card.StartsOn.Action)
			assert.Contains(t, page(reader, base+"/pipelines?workflow=ci.yml").Find("#pipeline-graph").AttrOr("data-graph", ""), `"action":"View"`)
			on := page(owner, startsOn).Find("#pb-starts-on").AttrOr("data-editor", "")
			assert.Contains(t, on, `"events":[{"name":"push"}]`)
			assert.Contains(t, on, `"edit_link":"`+base+`/pipelines/edit"`)
			edited := edit(owner, http.StatusOK, map[string]any{"branch": "main", "file": wf, "content": "on: push\n" + job, "starts_on": true, "on_ops": []any{
				map[string]any{"op": "set_field", "event": "push", "field": "branches", "values": []string{"main"}},
				map[string]any{"op": "set_input", "input": map[string]any{"name": "env", "type": "choice", "options": []string{"a", "b"}}},
			}})
			assert.Contains(t, edited["content"], "branches: [main]")
			assert.Contains(t, edited["content"], "options: [a, b]")
			assert.Contains(t, edit(owner, http.StatusBadRequest, map[string]any{"branch": "main", "file": wf, "content": "on: push\n" + job, "on_ops": []any{map[string]any{"op": "remove_event", "event": "push"}}})["errorMessage"], "needs an event")
			owner.MakeRequest(t, NewRequest(t, "GET", base+"/pipelines/.github/workflows/ci.yml/~on"), http.StatusNotFound)

			// the workflow's runs on its graph: Show last run, Show on graph from Runs, live polling and a job's Last run
			index, err := db.GetNextResourceIndex(ctx, "action_run_index", repo.ID)
			require.NoError(t, err)
			run := &actions_model.ActionRun{
				Title: "ci", RepoID: repo.ID, OwnerID: repo.OwnerID, WorkflowID: "ci.yml", Index: index, TriggerUserID: user2.ID,
				Ref: "refs/heads/main", CommitSHA: head, Event: "push", TriggerEvent: "push", Status: actions_model.StatusRunning,
			}
			require.NoError(t, db.Insert(ctx, run))
			require.NoError(t, db.Insert(ctx, &actions_model.ActionRunJob{RunID: run.ID, RepoID: repo.ID, OwnerID: repo.OwnerID, CommitSHA: head, Name: "build", JobID: "build", Status: actions_model.StatusSuccess}))
			filesPage := page(owner, base+"/pipelines?workflow=ci.yml")
			assert.Equal(t, 1, filesPage.Find("#pb-trace-toggle").Length(), "Show last run")
			assert.Contains(t, filesPage.Find("#pipeline-graph").AttrOr("data-trace-statuses", ""), `"build":{"st":"ok"`)
			assert.Equal(t, fmt.Sprintf("%s/pipelines/%s/{node}?wf_ref=%s&wf_ref_type=commit&wf_run=%d", base, wf, head, run.ID), filesPage.Find("#pipeline-graph").AttrOr("data-trace-node-link", ""))
			assert.Equal(t, "{}", filesPage.Find("#pipeline-graph").AttrOr("data-trace-since", ""), "its owner gets the results on the graph they edit")
			assert.Equal(t, fmt.Sprintf("%s/pipelines/%s/{node}?wf_ref=main&wf_ref_type=branch&wf_run=%d", base, wf, run.ID), filesPage.Find("#pipeline-graph").AttrOr("data-trace-run-node-link", ""))
			canvas := edit(owner, http.StatusOK, map[string]any{"branch": "main", "file": wf, "content": "on: push\n" + strings.Replace(job, "run: make", "run: make all", 1), "run_commit": head})
			drawn, _ := canvas["graph"].(map[string]any)
			assert.Equal(t, map[string]any{"build": "changed"}, drawn["since"], "a canvas edit tells what changed since the run")
			live := filesPage.Find("#pb-trace-toggle").AttrOr("data-live", "")
			assert.Equal(t, fmt.Sprintf("%s/pipelines/trace?file=%s&wf_run=%d", base, url.QueryEscape(wf), run.ID), live)
			polled := map[string]any{}
			require.NoError(t, json.Unmarshal(owner.MakeRequest(t, NewRequest(t, "GET", live), http.StatusOK).Body.Bytes(), &polled))
			assert.Equal(t, false, polled["done"])
			graphLink := page(owner, base+"/pipelines/runs").Find(fmt.Sprintf(`a.pb-btn[href*="wf_run=%d"]`, run.ID)).AttrOr("href", "")
			assert.Equal(t, fmt.Sprintf("%s/pipelines?wf_ref=%s&wf_ref_type=commit&wf_run=%d&workflow=ci.yml", base, head, run.ID), graphLink, "Show on graph opens the workflow at the run's commit")
			assert.Equal(t, 1, page(owner, graphLink).Find("#pb-trace-toggle[data-open]").Length(), "opened with that run")
			runGraph := func(id int64, query string) *actionRunGraph { // the Actions run page's graph
				return DecodeJSON(t, owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/actions/runs/%d/graph%s", base, id, query)), http.StatusOK), &actionRunGraph{})
			}
			rg := runGraph(run.ID, "")
			require.NotNil(t, rg.Graph)
			assert.Equal(t, "Push to main", rg.Graph.StartsOn.Summary, "Starts on: the run's own event")
			assert.Equal(t, "ok", rg.Statuses["build"].St)
			assert.Equal(t, graphLink, rg.FilesLink, "Open in Pipelines is Show on graph")
			assert.False(t, rg.Done)
			nodePage := page(owner, fmt.Sprintf("%s/pipelines/%s/build?wf_ref_type=commit&wf_ref=%s&wf_run=%d", base, wf, head, run.ID))
			assert.Equal(t, fmt.Sprintf("#%d", run.Index), nodePage.Find("#pb-side .pb-rhead a.pb-faint").Text(), "the job's Last run")
			assert.Equal(t, strconv.FormatInt(run.ID, 10), nodePage.Find("[data-pb-test]").AttrOr("data-run", ""), "Test this node pins this run")
			readerNode := page(reader, fmt.Sprintf("%s/pipelines/%s/build?wf_ref_type=commit&wf_ref=%s&wf_run=%d", base, wf, head, run.ID))
			assert.Contains(t, readerNode.Find("[data-pb-test-off]").AttrOr("data-pb-test-off", ""), "takes changing", "testing takes code and Actions write")
			testBody := map[string]any{"ref_type": "commit", "ref": head, "file": wf, "node": "build", "run": run.ID, "kind": "node"}
			refused := owner.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"/pipelines/node/test", testBody), http.StatusUnprocessableEntity)
			assert.Contains(t, refused.Body.String(), fmt.Sprintf("didn't run in run #%d", run.Index), "past the rights, to pinning: this job never got a task")
			deniedTest := reader.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"/pipelines/node/test", testBody), NoExpectedStatus)
			assert.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, deniedTest.Code)

			// a workflow test's run, scoped to its own repo: held from anyone but its tester, and never re-run
			heldIndex, err := db.GetNextResourceIndex(ctx, "action_run_index", repo.ID)
			require.NoError(t, err)
			held := &actions_model.ActionRun{
				Title: "Test of build", RepoID: repo.ID, OwnerID: repo.OwnerID, WorkflowID: wf, Index: heldIndex, TriggerUserID: user2.ID,
				Ref: "refs/heads/main", CommitSHA: head, Event: "push", TriggerEvent: "push", Status: actions_model.StatusWaiting,
				NeedApproval: true, IsScopedRun: true, WorkflowRepoID: repo.ID, WorkflowCommitSHA: head,
			}
			require.NoError(t, db.Insert(ctx, held))
			heldJob := &actions_model.ActionRunJob{RunID: held.ID, RepoID: repo.ID, OwnerID: repo.OwnerID, CommitSHA: head, Name: "build", JobID: "build", Status: actions_model.StatusWaiting}
			require.NoError(t, db.Insert(ctx, heldJob))
			assert.Nil(t, runGraph(held.ID, "").Graph, "a test's scoped run keeps Gitea's graph")
			nodeTest := &anorak_model.NodeTest{RepoID: repo.ID, CIRepoID: repo.ID, File: wf, NodeID: "build", Kind: anorak_model.NodeTestNode, SourceActionRunID: run.ID, DoerID: user2.ID, CICommitSHA: head}
			require.NoError(t, anorak_model.InsertNodeTest(ctx, nodeTest))
			statusCount := func() int64 {
				n, err := db.GetEngine(ctx).Where("repo_id = ?", repo.ID).Count(new(git_model.CommitStatus))
				require.NoError(t, err)
				return n
			}
			before := statusCount()
			actions_service.CreateCommitStatusForRunJobs(ctx, held, heldJob)
			assert.Equal(t, before, statusCount(), "a pending test's run posts no commit status")
			stillHeld := func(msg string) {
				assert.True(t, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: held.ID}).NeedApproval, msg)
			}
			_, err = actions_service.ApproveRuns(ctx, repo, user4, []int64{held.ID})
			require.NoError(t, err)
			stillHeld("held while its test row is pending")
			require.NoError(t, anorak_model.SetNodeTestActionRun(ctx, nodeTest.ID, held.ID))
			_, err = actions_service.ApproveRuns(ctx, repo, user4, []int64{held.ID})
			require.NoError(t, err)
			stillHeld("only its tester starts it")
			actions_service.CreateCommitStatusForRunJobs(ctx, held, heldJob)
			assert.Equal(t, before, statusCount(), "nor a linked one's")
			held.Status = actions_model.StatusSuccess
			_, err = db.GetEngine(ctx).ID(held.ID).Cols("status").Update(held)
			require.NoError(t, err)
			_, err = actions_service.RerunWorkflowRunJobs(ctx, repo, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: held.ID}), user2, []*actions_model.ActionRunJob{heldJob})
			assert.ErrorContains(t, err, "a node test isn't re-run")
			owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/pipelines?workflow=lib.yml&wf_run=%d", base, run.ID)), http.StatusNotFound) // not a run of lib.yml
			other := func(r actions_model.ActionRun) int64 {
				r.Title, r.OwnerID, r.TriggerUserID, r.Ref, r.Event, r.TriggerEvent, r.Status = "x", repo.OwnerID, user2.ID, "refs/heads/main", "push", "push", actions_model.StatusSuccess
				r.Index, err = db.GetNextResourceIndex(ctx, "action_run_index", r.RepoID)
				require.NoError(t, err)
				require.NoError(t, db.Insert(ctx, &r))
				return r.ID
			}
			for _, id := range []int64{
				other(actions_model.ActionRun{RepoID: 1, WorkflowID: "ci.yml", CommitSHA: head}),                          // another repo's
				other(actions_model.ActionRun{RepoID: repo.ID, WorkflowID: "ci.yml", CommitSHA: head, IsScopedRun: true}), // a trigger's or a test's
				other(actions_model.ActionRun{RepoID: repo.ID, WorkflowID: "ci.yml", CommitSHA: strings.Repeat("d", 40)}), // its commit is gone
			} {
				owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/pipelines?workflow=ci.yml&wf_run=%d", base, id)), http.StatusNotFound)
				owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/pipelines/trace?file=%s&wf_run=%d", base, url.QueryEscape(wf), id)), http.StatusNotFound)
				if r := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: id}); r.RepoID == repo.ID {
					assert.Nil(t, runGraph(id, "").Graph, "a run whose file can't be read keeps Gitea's graph")
				}
			}
			run.Status = actions_model.StatusSuccess
			_, err = db.GetEngine(ctx).ID(run.ID).Cols("status").Update(run)
			require.NoError(t, err)
			polled = map[string]any{}
			require.NoError(t, json.Unmarshal(owner.MakeRequest(t, NewRequest(t, "GET", live), http.StatusOK).Body.Bytes(), &polled))
			assert.Equal(t, true, polled["done"], "the poll ends with the run")
			finished := page(owner, base+"/pipelines?workflow=ci.yml")
			assert.Zero(t, finished.Find("#pb-trace-toggle").Length(), "a finished last run isn't drawn on the file")
			viewLatest := finished.Find("#pb-view-latest-run").AttrOr("href", "")
			assert.Contains(t, viewLatest, base+"/actions/runs/")
			assert.Equal(t, finished.Find(".pb-hchip a").First().AttrOr("href", ""), viewLatest, "View latest run opens the last run's page")

			// an older attempt draws its own jobs: finished while the latest runs
			againIndex, err := db.GetNextResourceIndex(ctx, "action_run_index", repo.ID)
			require.NoError(t, err)
			again := &actions_model.ActionRun{
				Title: "ci", RepoID: repo.ID, OwnerID: repo.OwnerID, WorkflowID: "ci.yml", Index: againIndex, TriggerUserID: user2.ID,
				Ref: "refs/heads/main", CommitSHA: head, Event: "push", TriggerEvent: "push", Status: actions_model.StatusRunning,
			}
			require.NoError(t, db.Insert(ctx, again))
			for n, st := range []actions_model.Status{actions_model.StatusSuccess, actions_model.StatusRunning} {
				attempt := &actions_model.ActionRunAttempt{RepoID: repo.ID, RunID: again.ID, Attempt: int64(n + 1), Status: st}
				require.NoError(t, db.Insert(ctx, attempt))
				require.NoError(t, db.Insert(ctx, &actions_model.ActionRunJob{RunID: again.ID, RunAttemptID: attempt.ID, RepoID: repo.ID, OwnerID: repo.OwnerID, CommitSHA: head, Name: "build", JobID: "build", Status: st}))
				again.LatestAttemptID = attempt.ID
			}
			_, err = db.GetEngine(ctx).ID(again.ID).Cols("latest_attempt_id").Update(again)
			require.NoError(t, err)
			older, latest := runGraph(again.ID, "?attempt=1"), runGraph(again.ID, "")
			assert.True(t, older.Done)
			assert.Equal(t, "ok", older.Statuses["build"].St)
			assert.False(t, latest.Done)
			assert.Equal(t, "run", latest.Statuses["build"].St)

			// a pipeline repo's self- workflows share its ref and save to it
			_, ci, _ := newAnorakRepos(t, user2, "tab-wf-ci", map[string]string{".gitea/workflows/self-lint.yml": "on: push\n" + job, "p.yaml": "on: workflow_call\n" + job})
			if !ci.UnitEnabled(ctx, unit.TypeActions) {
				require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: ci.ID, Type: unit.TypeActions, Config: &repo_model.ActionsConfig{}}))
			}
			graph = page(owner, "/"+ci.FullName()+"/pipelines?workflow=self-lint.yml").Find("#pipeline-graph")
			assert.Contains(t, graph.AttrOr("data-editor", ""), `"edit_link":"/`+ci.FullName()+`/pipelines/edit"`)
			assert.Equal(t, "/"+ci.FullName()+"/pipelines/.gitea/workflows/self-lint.yml/{node}?ref=main&ref_type=branch", graph.AttrOr("data-node-link", ""))
			assert.NotContains(t, graph.AttrOr("data-editor", ""), "./p.yaml", "workflow files don't call pipeline files")
		})

		t.Run("WorkflowsSaveToBranch", func(t *testing.T) {
			repo := newRepo("tab-wf-save", false, true)
			wf := ".gitea/workflows/ci.yml"
			testCreateFileInBranch(t, user2, repo, createFileInBranchOptions{OldBranch: "main"}, map[string]string{wf: "on: push\n" + job})
			require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, repo, user4, perm_model.AccessModeRead))
			link := "/" + repo.FullName() + "/pipelines/propose"
			n, sent := 0, ""
			headOf := func(branch string) string {
				head, err := git.GetBranchCommitID(ctx, repo, branch)
				require.NoError(t, err)
				return head
			}
			files := func(branch string) []any { // a change each time: a file left as it is is refused
				blob, err := anorak_service.PipelineFileBlobID(ctx, repo, headOf(branch), wf)
				require.NoError(t, err)
				n++
				sent = "on: push\n" + strings.Replace(job, "run: make", fmt.Sprintf("run: make %d", n), 1)
				return []any{map[string]any{"path": wf, "op": "update", "content": sent, "blob": blob}}
			}
			check := func(branch string) anorak_service.ProposalCheck {
				var c anorak_service.ProposalCheck
				require.NoError(t, json.Unmarshal(owner.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"branch": branch, "files": files(branch), "check": true}), http.StatusOK).Body.Bytes(), &c))
				return c
			}
			save := func(sess *TestSession, status int, branch string) map[string]any {
				out := map[string]any{}
				body := map[string]any{"branch": branch, "files": files(branch), "save": true, "title": "ci: make all"}
				_ = json.Unmarshal(sess.MakeRequest(t, NewRequestWithJSON(t, "POST", link, body), status).Body.Bytes(), &out)
				return out
			}

			c := check("main")
			require.NotNil(t, c.Save)
			assert.True(t, c.Save.CanSave, c.Save.Why)

			// a rule asking for reviews keeps it from main even for someone who may push, and so does one they can't push past
			rule := &git_model.ProtectedBranch{RepoID: repo.ID, RuleName: "main", CanPush: true, RequiredApprovals: 1}
			require.NoError(t, git_model.UpdateProtectBranch(ctx, repo, rule, git_model.WhitelistOptions{}))
			c = check("main")
			assert.False(t, c.Save.CanSave)
			assert.Contains(t, c.Save.Why, "reviews or checks")
			assert.Equal(t, "save", save(owner, http.StatusUnprocessableEntity, "main")["field"], "a forced Save is refused too")
			rule.CanPush, rule.RequiredApprovals = false, 0
			require.NoError(t, git_model.UpdateProtectBranch(ctx, repo, rule, git_model.WhitelistOptions{}))
			assert.Contains(t, check("main").Save.Why, "protected branch")
			assert.Equal(t, "save", save(owner, http.StatusUnprocessableEntity, "main")["field"])
			require.NoError(t, git_model.DeleteProtectedBranch(ctx, repo, rule.ID))

			before := headOf("main")
			forced := reader.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"branch": "main", "files": files("main"), "save": true, "title": "ci: x"}), NoExpectedStatus)
			assert.NotEqual(t, http.StatusOK, forced.Code, "a reader's changes go through a fork")
			assert.Equal(t, before, headOf("main"))
			saved := save(owner, http.StatusOK, "main")
			after := headOf("main")
			assert.NotEqual(t, before, after)
			assert.Equal(t, true, saved["saved"])
			assert.Equal(t, after, saved["commit"])
			assert.Equal(t, repo.HTMLURL()+"/commit/"+after, saved["url"])
			content, err := anorak_service.ReadPipelineSource(ctx, repo, after, wf)
			require.NoError(t, err)
			assert.Equal(t, sent, string(content))

			// a branch heading an open pull request takes the changes with Add to #N instead
			testCreateFileInBranch(t, user2, repo, createFileInBranchOptions{OldBranch: "main", NewBranch: "feature"}, map[string]string{"x.txt": "x"})
			opened := map[string]any{}
			require.NoError(t, json.Unmarshal(owner.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"branch": "feature", "files": files("feature"), "new_branch": "feature-2", "title": "ci: x"}), http.StatusOK).Body.Bytes(), &opened))
			c = check("feature-2")
			assert.Nil(t, c.Save)
			assert.NotNil(t, c.Pull)
			assert.Equal(t, "save", save(owner, http.StatusUnprocessableEntity, "feature-2")["field"])

			// pull requests off: Propose changes opens with Save alone
			require.NoError(t, repo_service.UpdateRepositoryUnits(ctx, repo, nil, []unit.Type{unit.TypePullRequests}))
			assert.Contains(t, page(owner, "/"+repo.FullName()+"/pipelines?workflow=ci.yml").Find("#pipeline-graph").AttrOr("data-editor", ""), `"propose_link":"`+link+`"`)
			assert.True(t, check("main").PullsOff)
			owner.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"branch": "main", "files": files("main"), "new_branch": "feature-3", "title": "ci: x"}), http.StatusForbidden)

			// a pipeline repo's own workflows go live through its own Save
			_, ci, _ := newAnorakRepos(t, user2, "tab-wf-save-ci", map[string]string{".gitea/workflows/self-lint.yml": "on: push\n" + job, "p.yaml": "on: workflow_call\n" + job})
			ciHead, err := git.GetBranchCommitID(ctx, ci, "main")
			require.NoError(t, err)
			blob, err := anorak_service.PipelineFileBlobID(ctx, ci, ciHead, ".gitea/workflows/self-lint.yml")
			require.NoError(t, err)
			ciBody := map[string]any{"branch": "main", "files": []any{map[string]any{"path": ".gitea/workflows/self-lint.yml", "op": "update", "content": "on: push\n" + job + "  more:\n    runs-on: x\n    steps: [{run: make}]\n", "blob": blob}}, "save": true, "title": "ci: x"}
			assert.Contains(t, owner.MakeRequest(t, NewRequestWithJSON(t, "POST", "/"+ci.FullName()+"/pipelines/propose", ciBody), http.StatusUnprocessableEntity).Body.String(), `"field":"save"`)
		})

		t.Run("NodePagesList", func(t *testing.T) {
			code, ci, _ := newAnorakRepos(t, user2, "tab-node-list", map[string]string{
				"build.yaml": "on: workflow_call\n" + job, "nodes/review.yaml": "name: review\n", "mcp/docs.yaml": "url: https://example.com/mcp\n",
			})
			testCreateFileInBranch(t, user2, ci, createFileInBranchOptions{OldBranch: "main", NewBranch: "next"}, map[string]string{"next.yaml": "on: workflow_call\n" + job})
			testCreateFileInBranch(t, user2, code, createFileInBranchOptions{OldBranch: "main", NewBranch: "wf"}, map[string]string{".gitea/workflows/ci.yml": "on: push\n" + job})
			_, err := anorak_model.AddCILink(ctx, code.ID, ci.ID, user2.ID)
			require.NoError(t, err)
			base := "/" + code.FullName() + "/pipelines"
			refs := "?ci=" + url.QueryEscape(ci.FullName()) + "&ref_type=branch&ref=next&wf_ref_type=branch&wf_ref=wf"
			on := func(doc *HTMLDoc, attr string) string { return doc.Find("#pb-list .pb-f.on").AttrOr(attr, "") }

			// each side of the list keeps its own ref: the workflows' wf_ref, the pipeline repo's ref
			doc := page(owner, base+"/next.yaml/build"+refs)
			assert.Equal(t, "next.yaml", on(doc, "data-path"), "a node page highlights its pipeline file")
			assert.Equal(t, base+"?ci="+url.QueryEscape(ci.FullName())+"&ref=next&ref_type=branch&wf_ref=wf&wf_ref_type=branch&workflow=ci.yml", doc.Find(`.pb-wf-list .pb-f[data-workflow="ci.yml"]`).AttrOr("href", ""))
			fileLink := doc.Find(`.pb-file-list .pb-f[data-path="build.yaml"]`).AttrOr("href", "")
			assert.Equal(t, base+"?ci="+url.QueryEscape(ci.FullName())+"&ref_type=branch&ref=next&wf_ref=wf&wf_ref_type=branch&file=build.yaml", fileLink)
			assert.Equal(t, 1, doc.Find("#pb-side.pb-right").Length())
			files := page(owner, fileLink) // Files from the list keeps both refs
			assert.Equal(t, 1, files.Find(`.pb-wf-list .pb-f[data-workflow="ci.yml"]`).Length())
			assert.Equal(t, 1, files.Find(`.pb-file-list .pb-f[data-path="next.yaml"]`).Length())
			assert.Contains(t, owner.MakeRequest(t, NewRequest(t, "GET", base+"/ref/branch/main"+refs), http.StatusFound).Header().Get("Location"), "&wf_ref=wf&wf_ref_type=branch", "the pipeline ref picker too")
			blank := newRepo("tab-node-list-blank-ci", false, false)
			require.NoError(t, anorak_model.MarkPipelineRepo(ctx, blank))
			_, err = anorak_model.AddCILink(ctx, code.ID, blank.ID, user2.ID)
			require.NoError(t, err)
			here := page(owner, base+"?ci="+url.QueryEscape(blank.FullName())+"&wf_ref_type=branch&wf_ref=wf")
			assert.Equal(t, 1, here.Find(`.pb-sh[data-pb-group="`+blank.FullName()+`"]`).Length(), "another linked pipeline repo opens here, under its group")
			assert.Equal(t, 1, here.Find(`.pb-wf-list .pb-f[data-workflow="ci.yml"]`).Length(), "beside the workflows at their own ref")
			withBlank := page(owner, base+"?ci="+url.QueryEscape(ci.FullName()))
			assert.Zero(t, withBlank.Find(`a.pb-addl[href*="`+url.QueryEscape(blank.FullName())+`"]`).Length(), "an empty linked repo takes no new pipeline before its first commit")

			doc = page(owner, base+"/.gitea/workflows/ci.yml/build"+refs)
			assert.Equal(t, "ci.yml", on(doc, "data-workflow"), "a workflow node page highlights its workflow")
			assert.Equal(t, 1, doc.Find(`.pb-file-list .pb-f[data-path="next.yaml"]`).Length(), "beside the pipeline repo at its own ref")
			assert.Equal(t, 1, doc.Find(`.pb-stored a[href="/`+ci.FullName()+`"]`).Length(), "named among the linked pipeline repos")

			assert.Equal(t, "nodes/review.yaml", on(page(owner, base+"/nodes/review.yaml"+refs), "data-node-path"))
			assert.Equal(t, "mcp/docs.yaml", on(page(owner, base+"/mcp/docs.yaml"+refs), "data-mcp-path"))

			// with no pipeline repo the viewer can read, the list is what Files shows then
			secret := newRepo("tab-node-list-secret", true, true)
			require.NoError(t, anorak_model.MarkPipelineRepo(ctx, secret))
			lone := newRepo("tab-node-list-lone", false, true)
			testCreateFileInBranch(t, user2, lone, createFileInBranchOptions{OldBranch: "main"}, map[string]string{".gitea/workflows/ci.yml": "on: push\n" + job})
			_, err = anorak_model.AddCILink(ctx, lone.ID, secret.ID, user2.ID)
			require.NoError(t, err)
			doc = page(reader, "/"+lone.FullName()+"/pipelines/.gitea/workflows/ci.yml/build")
			assert.Equal(t, "ci.yml", on(doc, "data-workflow"))
			assert.Zero(t, doc.Find("[data-pipelines-link]").Length(), "a linked pipeline repo the reader can't read isn't named in the list")
			assert.Zero(t, doc.Find(".pb-file-list").Length())
		})

		t.Run("TriggersPageGoes", func(t *testing.T) {
			repo := newRepo("tab-no-ci", false, true)
			for _, sess := range []*TestSession{owner, reader} {
				assert.Equal(t, "/"+repo.FullName()+"/pipelines?move=1", sess.MakeRequest(t, NewRequest(t, "GET", "/"+repo.FullName()+"/triggers?move=1"), http.StatusFound).Header().Get("Location"))
			}
		})

		t.Run("UsedBy", func(t *testing.T) {
			code, ci, _ := newAnorakRepos(t, user2, "used-by", map[string]string{"deploy.yaml": "on: workflow_dispatch\n" + job})
			hidden := newRepo("used-by-hidden", true, true)
			for _, r := range []*repo_model.Repository{code, hidden} {
				_, err := anorak_service.CreateTrigger(ctx, r, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
					Name: "deploy-" + r.Name, CIRepoID: ci.ID, CIRefType: anorak_model.CIRefBranch, Pipelines: "deploy.yaml",
					Events: []*anorak_model.EventConfig{{Type: "workflow_dispatch"}}, Enabled: true,
				})
				require.NoError(t, err)
			}
			link := "/" + ci.FullName() + "/pipelines/used-by"

			doc := page(reader, link)
			rows := doc.Find("[data-used-by] .pipelines-trow")
			require.Equal(t, 1, rows.Length(), "a private repo's trigger isn't shown, nor counted")
			assert.Contains(t, rows.Text(), code.FullName())
			assert.True(t, strings.HasPrefix(rows.Find("a.pipelines-back").AttrOr("href", ""), "/"+code.FullName()+"/pipelines/shared/"), "a reader opens the use's page too")
			assert.Equal(t, "1", doc.Find(".pipelines-subnav .cnt").Text())
			assert.NotContains(t, doc.Find(".page-content").Text(), hidden.Name)

			doc = page(owner, link)
			assert.Equal(t, 2, doc.Find("[data-used-by] .pipelines-trow").Length())
			assert.Contains(t, doc.Find("[data-used-by] a.pipelines-back").First().AttrOr("href", ""), "/pipelines/shared/", "an admin opens the use's page, which gives them its controls")

			_, lone, _ := newAnorakRepos(t, user2, "used-by-none", map[string]string{"x.yaml": "on: workflow_dispatch\n" + job})
			assert.Contains(t, page(owner, "/"+lone.FullName()+"/pipelines/used-by").Find("[data-used-by-empty]").Text(), lone.FullName())
			owner.MakeRequest(t, NewRequest(t, "GET", "/"+code.FullName()+"/pipelines/used-by"), http.StatusNotFound)
		})

		t.Run("WhoSeesTheTab", func(t *testing.T) {
			repo3 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3}) // org3's private repo, user4 through team 2
			testCreateFileInBranch(t, user2, repo3, createFileInBranchOptions{OldBranch: "master"}, map[string]string{".gitea/workflows/build.yml": "on: workflow_dispatch\n" + job})
			succeeded(repo3, "build.yml")
			_, err := db.GetEngine(ctx).ID(repo3.ID).Cols("num_action_runs", "num_closed_action_runs").Update(&repo_model.Repository{NumActionRuns: 1}) // one run going
			require.NoError(t, err)
			_, err = db.GetEngine(ctx).ID(2).Cols("authorize").Update(&organization.Team{AccessMode: perm_model.AccessModeNone})
			require.NoError(t, err)
			grant := func(tp unit.Type) {
				_, err := db.GetEngine(ctx).Where("team_id = 2").Delete(&organization.TeamUnit{})
				require.NoError(t, err)
				require.NoError(t, db.Insert(ctx, &organization.TeamUnit{OrgID: 3, TeamID: 2, Type: tp, AccessMode: perm_model.AccessModeRead}))
			}
			tab := func(doc *HTMLDoc) string {
				return doc.Find(`.overflow-menu-items > a.item[href^="/org3/repo3/pipelines"]`).AttrOr("href", "")
			}

			grant(unit.TypeCode)
			doc := page(reader, "/org3/repo3/pipelines")
			assert.Equal(t, "/org3/repo3/pipelines", tab(doc))
			assert.Zero(t, doc.Find(`.overflow-menu-items > a.item[href="/org3/repo3/pipelines"] .label`).Length(), "no count of runs without Actions read")
			assert.Equal(t, 1, doc.Find(`.pb-f[data-workflow="build.yml"]`).Length(), "workflow files are code")
			assert.Zero(t, doc.Find(".pb-dot.d-ok, .pb-hchip a[href*='/actions/runs/'], #workflow-status-badge-modal").Length(), "their runs aren't, without Actions read, nor the badge")
			assert.Equal(t, "/org3/repo3/pipelines/runs", doc.Find(`.pipelines-subnav a[href$="/runs"]`).AttrOr("href", ""))
			assert.Zero(t, page(reader, "/org3/repo3/pipelines/runs").Find(".pipelines-kt-wf").Length(), "trigger runs only, without Actions read")
			reader.MakeRequest(t, NewRequest(t, "GET", "/org3/repo3/actions"), http.StatusNotFound)

			grant(unit.TypeActions)
			doc = page(reader, "/org3/repo3/pipelines/runs")
			assert.Equal(t, "/org3/repo3/pipelines/runs", tab(doc), "an Actions reader's tab opens the runs")
			assert.Equal(t, "1", doc.Find(`.overflow-menu-items > a.item[href="/org3/repo3/pipelines/runs"] .label`).Text(), "with the running count")
			assert.Equal(t, []string{"/org3/repo3/pipelines/runs"}, doc.Find(".pipelines-subnav > a:not(.pipelines-subnav-btn)").Map(func(_ int, s *goquery.Selection) string { return s.AttrOr("href", "") }), "only the page it can open")
			assert.Equal(t, 1, doc.Find(".pipelines-kt-wf").Length(), "with the workflow runs")
			reader.MakeRequest(t, NewRequest(t, "GET", "/org3/repo3/pipelines"), http.StatusNotFound)
			reader.MakeRequest(t, NewRequest(t, "GET", "/org3/repo3/triggers"), http.StatusNotFound)

			require.NoError(t, repo_service.UpdateRepositoryUnits(ctx, repo3, nil, []unit.Type{unit.TypeActions}))
			assert.Empty(t, tab(page(owner, "/org3/repo3/pipelines")), "Actions off hides the tab, not the pages")
		})
	})
}
