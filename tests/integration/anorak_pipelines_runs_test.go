// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/timeutil"
	repo_service "gitea.dev/services/repository"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakPipelinesRuns checks Pipelines › Runs: workflow and trigger runs merged in one order across pages, rows that
// started nothing, filters, a pipeline repo's runs from readable repos, Show on graph and the old lists' redirects.
func TestAnorakPipelinesRuns(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		owner, reader := loginUser(t, user2.Name), loginUser(t, "user4")
		const job = "on: workflow_dispatch\njobs:\n  build:\n    runs-on: x\n    steps: [{run: make}]\n"
		code, ci, ciSHA := newAnorakRepos(t, user2, "runs", map[string]string{"build.yaml": job, "deploy.yaml": job})
		_, err := anorak_model.AddCILink(ctx, code.ID, ci.ID, user2.ID)
		require.NoError(t, err)
		hidden, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: "runs-hidden", AutoInit: true, Readme: "Default", DefaultBranch: "main", IsPrivate: true}, true)
		require.NoError(t, err)

		at := timeutil.TimeStampNow() - 1000
		workflowRun := func(repo *repo_model.Repository, title, workflow string, created timeutil.TimeStamp, status actions_model.Status) *actions_model.ActionRun {
			index, err := db.GetNextResourceIndex(ctx, "action_run_index", repo.ID)
			require.NoError(t, err)
			run := &actions_model.ActionRun{
				Title: title, RepoID: repo.ID, OwnerID: repo.OwnerID, WorkflowID: workflow, Index: index, TriggerUserID: user2.ID,
				Ref: "refs/heads/main", CommitSHA: strings.Repeat("a", 40), Event: "push", TriggerEvent: "push", Status: status,
			}
			require.NoError(t, db.Insert(ctx, run))
			_, err = db.GetEngine(ctx).ID(run.ID).Cols("created").NoAutoTime().Update(&actions_model.ActionRun{Version: run.Version, Created: created})
			require.NoError(t, err)
			return run
		}
		triggerRun := func(repo *repo_model.Repository, title string, created timeutil.TimeStamp, r anorak_model.Run, actionRun *actions_model.ActionRun) *anorak_model.Run {
			r.OwnerID, r.RepoID, r.CIRepoID, r.CICommitSHA, r.CommitSHA, r.Title = repo.OwnerID, repo.ID, ci.ID, ciSHA, strings.Repeat("b", 40), title
			r.TriggerID, r.TriggerName, r.Ref, r.TriggerEvent, r.TriggerUserID = 1, "CI", "refs/heads/main", "push", user2.ID
			r.Status = cmp.Or(r.Status, anorak_model.RunSuccess)
			require.NoError(t, anorak_model.InsertRun(ctx, &r))
			_, err := db.GetEngine(ctx).ID(r.ID).Cols("created_unix").NoAutoTime().Update(&anorak_model.Run{CreatedUnix: created})
			require.NoError(t, err)
			if actionRun != nil {
				require.NoError(t, anorak_model.InsertRunFile(ctx, &anorak_model.RunFile{RunID: r.ID, File: r.PipelinePath, ActionRunID: actionRun.ID}))
			}
			return &r
		}

		// four rows made in the same second, and one older; the trigger run's own Actions run is no row of its own
		wfA := workflowRun(code, "wf a", "ci.yml", at, actions_model.StatusSuccess)
		singleAction := workflowRun(code, "scoped", "build.yaml", at, actions_model.StatusSuccess)
		single := triggerRun(code, "tr single", at, anorak_model.Run{PipelinePath: "build.yaml"}, singleAction)
		wfB := workflowRun(code, "wf b", "release.yml", at, actions_model.StatusFailure)
		stages := triggerRun(code, "tr stages", at, anorak_model.Run{Stages: [][]string{{"build.yaml"}, {"deploy.yaml"}}}, workflowRun(code, "scoped", "build.yaml", at, actions_model.StatusSuccess))
		never := triggerRun(code, "tr never", at-60, anorak_model.Run{Status: anorak_model.RunFailure, Message: "ref v2 not found", PipelinePath: "deploy.yaml"}, nil)
		other := triggerRun(hidden, "tr hidden", at, anorak_model.Run{PipelinePath: "build.yaml"}, nil)

		base := "/" + code.FullName() + "/pipelines/runs"
		rows := func(sess *TestSession, link string) *goquery.Selection {
			return NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK).Body).Find(".pipelines-rr")
		}
		keys := func(sel *goquery.Selection) []string {
			return sel.Map(func(_ int, s *goquery.Selection) string { return s.AttrOr("id", "") })
		}
		wf := func(r *actions_model.ActionRun) string { return fmt.Sprintf("run-wf-%d", r.ID) }
		tr := func(r *anorak_model.Run) string { return fmt.Sprintf("run-tr-%d", r.ID) }

		t.Run("MergedOrder", func(t *testing.T) {
			want := []string{tr(stages), tr(single), wf(wfB), wf(wfA), tr(never)} // ties: trigger runs first, then newest ID
			assert.Equal(t, want, keys(rows(owner, base)))
			var paged []string
			for page := 1; page <= 5; page++ {
				paged = append(paged, keys(rows(owner, fmt.Sprintf("%s?limit=1&page=%d", base, page)))...)
			}
			assert.Equal(t, want, paged, "a tie across a page boundary neither repeats nor drops a row")
			assert.Empty(t, keys(rows(owner, base+"?limit=50&page=101")), "pages stop at 5000 rows")
			assert.Empty(t, keys(rows(owner, base+"?page=9223372036854775807")), "without overflowing")
		})

		t.Run("Rows", func(t *testing.T) {
			doc := NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", base), http.StatusOK).Body)
			row := func(key string) *goquery.Selection { return doc.Find("#" + key) }
			assert.Equal(t, "Didn't start", strings.TrimSpace(row(tr(never)).Find(".pipelines-rr-title").Text()))
			assert.Contains(t, row(tr(never)).Find(".pipelines-rr-file").Text(), "ref v2 not found")
			assert.Contains(t, row(tr(single)).Find(".pipelines-rr-file").Text(), "CI → build.yaml")
			assert.Equal(t, fmt.Sprintf("/%s/pipelines?ci=%s&file=build.yaml&run=%d", code.FullName(), url.QueryEscape(ci.FullName()), single.ID), row(tr(single)).Find("a.pb-btn").AttrOr("href", ""))
			assert.Zero(t, row(tr(stages)).Find("a.pb-btn").Length(), "a stage-line run has no single graph")
			assert.Zero(t, row(tr(never)).Find("a.pb-btn").Length())
			assert.Equal(t, 1, row(wf(wfA)).Find(".pipelines-kt-wf").Length())
			assert.Equal(t, fmt.Sprintf("/%s/actions/runs/%d", code.FullName(), wfA.ID), row(wf(wfA)).Find(".pipelines-rr-title").AttrOr("href", ""))
			assert.Equal(t, fmt.Sprintf("/%s/triggers/runs/%d", code.FullName(), never.ID), row(tr(never)).Find(".pipelines-rr-title").AttrOr("href", ""))
			assert.Equal(t, "/"+code.FullName()+"/actions/job_queue", doc.Find(".pipelines-subnav .pipelines-subnav-btn").AttrOr("href", ""))
			singleRun := fmt.Sprintf("/%s/actions/runs/%d", code.FullName(), singleAction.ID)
			assert.Equal(t, singleRun, row(tr(single)).Find(".pipelines-rr-title").AttrOr("href", ""), "a trigger run opens its Actions run")
			assert.Equal(t, singleRun+"/delete", row(tr(single)).Find(".pipelines-rr-more a.negative").AttrOr("data-url", ""), "and keeps the Actions list's Delete")
			assert.Equal(t, 1, row(tr(stages)).Find(".pipelines-rr-more").Length())
			assert.Zero(t, row(tr(stages)).Find(".pipelines-rr-more a.negative").Length(), "a stage-line run has several Actions runs to delete")
		})

		t.Run("Filters", func(t *testing.T) {
			assert.Equal(t, []string{wf(wfA)}, keys(rows(owner, base+"?file=ci.yml")))
			assert.Equal(t, []string{tr(stages), tr(single), tr(never)}, keys(rows(owner, base+"?trigger=1")))
			assert.Equal(t, []string{wf(wfB), tr(never)}, keys(rows(owner, base+"?status=failure")))
			assert.Len(t, keys(rows(owner, base+"?ref=main")), 5)
			assert.Empty(t, keys(rows(owner, base+"?ref=dev")))
			assert.Equal(t, []string{tr(single)}, keys(rows(owner, base+"?q=SINGLE")), "search reads titles")
			assert.Len(t, keys(rows(owner, base+"?q=user2")), 5, "and the starter's login")
			assert.Equal(t, []string{wf(wfA)}, keys(rows(owner, base+"?file=ci.yml&status=success&ref=main")), "filters combine")
			assert.Equal(t, []string{tr(never)}, keys(rows(owner, base+"?trigger=1&status=failure&q=never")))
			doc := NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", base+"?actor=2&status=success"), http.StatusOK).Body)
			assert.Equal(t, base+"?status=success", doc.Find("[data-test-id=filter-actor] a").AttrOr("href", ""), "an old link's actor is a chip that drops it")
			assert.Contains(t, doc.Find("[data-test-id=filter-branch] .menu").Text(), "main")
		})

		t.Run("PipelineRepo", func(t *testing.T) {
			ciRuns := "/" + ci.FullName() + "/pipelines/runs"
			assert.Equal(t, []string{tr(other), tr(stages), tr(single), tr(never)}, keys(rows(owner, ciRuns)))
			sel := rows(owner, ciRuns)
			assert.Equal(t, code.FullName(), strings.TrimSpace(sel.Filter("#"+tr(single)).Find(".pipelines-kt-tr").Text()))
			assert.Equal(t, fmt.Sprintf("/%s/pipelines?file=build.yaml&run=%d", ci.FullName(), single.ID), sel.Filter("#"+tr(single)).Find("a.pb-btn").AttrOr("href", ""))
			assert.Equal(t, []string{tr(stages), tr(single), tr(never)}, keys(rows(reader, ciRuns)), "a run from a repo the reader can't read doesn't show")
			assert.Equal(t, []string{tr(other)}, keys(rows(owner, fmt.Sprintf("%s?from=%d", ciRuns, hidden.ID))), "Started from")
			assert.Equal(t, []string{tr(other), tr(single)}, keys(rows(owner, ciRuns+"?file=build.yaml")))
		})

		t.Run("ShowOnGraph", func(t *testing.T) {
			follow := func(link string, status int) *HTMLDoc { // a linked pipeline repo opens on the code repo's tab
				return NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", link), status).Body)
			}
			link := fmt.Sprintf("/%s/pipelines?ci=%s&file=build.yaml&run=%d", code.FullName(), url.QueryEscape(ci.FullName()), single.ID)
			doc := follow(link, http.StatusOK)
			assert.Equal(t, 1, doc.Find("#pb-trace-toggle[data-open]").Length(), "the run's trace opens with the page")
			follow(strings.Replace(link, "build.yaml", "deploy.yaml", 1), http.StatusNotFound)
			owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/pipelines?file=build.yaml&run=%d", ci.FullName(), other.ID+1000)), http.StatusNotFound) // missing, as hidden below
			follow(fmt.Sprintf("/%s/pipelines?ci=%s&file=build.yaml&run=%d", code.FullName(), url.QueryEscape(ci.FullName()), other.ID), http.StatusNotFound)  // another repo's run: on the pipeline repo's tab
			owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/pipelines?file=build.yaml&run=%d", ci.FullName(), other.ID)), http.StatusOK)
			reader.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/pipelines?file=build.yaml&run=%d", ci.FullName(), other.ID)), http.StatusNotFound)
		})

		t.Run("Refresh", func(t *testing.T) {
			running := triggerRun(code, "tr running", timeutil.TimeStampNow(), anorak_model.Run{Status: anorak_model.RunRunning, PipelinePath: "build.yaml"}, nil)
			list := NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", base), http.StatusOK).Body).Find(".pipelines-run-list")
			refresh := list.AttrOr("data-action-runs-refresh-link", "")
			assert.Contains(t, refresh, fmt.Sprintf("trigger_run_ids=%d", running.ID))
			assert.Equal(t, keys(list.Find(".pipelines-rr")), keys(rows(owner, refresh)), "every row of the page, so finished ones stay")
			refresh = NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", base+"?status=running"), http.StatusOK).Body).Find(".pipelines-run-list").AttrOr("data-action-runs-refresh-link", "")
			_, err := anorak_model.FinishRun(ctx, running.ID, anorak_model.RunSuccess, "")
			require.NoError(t, err)
			assert.Equal(t, "success", rows(owner, refresh).Filter("#"+tr(running)).AttrOr("data-status", ""), "a row that just finished shows how it ended, filters aside")
			assert.Empty(t, keys(rows(owner, fmt.Sprintf("%s?run_ids=&trigger_run_ids=%d", base, other.ID))), "another repo's run isn't this list's")
			assert.Empty(t, keys(rows(reader, fmt.Sprintf("/%s/pipelines/runs?run_ids=&trigger_run_ids=%d", ci.FullName(), other.ID))), "nor one from a repo the reader can't read")
			assert.Empty(t, keys(rows(owner, fmt.Sprintf("%s?run_ids=%d&trigger_run_ids=", base, singleAction.ID))), "nor a trigger run's own Actions run")
		})

		t.Run("Statuses", func(t *testing.T) {
			blocked := workflowRun(code, "wf blocked", "ci.yml", timeutil.TimeStampNow(), actions_model.StatusBlocked)
			cancelling := workflowRun(code, "wf cancelling", "ci.yml", timeutil.TimeStampNow(), actions_model.StatusCancelling)
			waiting := keys(rows(owner, base+"?status=waiting"))
			assert.Contains(t, waiting, wf(blocked))
			assert.NotContains(t, waiting, wf(cancelling))
			assert.Subset(t, keys(rows(owner, base+"?status=running")), []string{wf(cancelling)})
			doc := NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", base), http.StatusOK).Body)
			assert.Equal(t, "waiting", doc.Find("#"+wf(blocked)).AttrOr("data-status", ""))
			assert.Equal(t, "running", doc.Find("#"+wf(cancelling)).AttrOr("data-status", ""))

			// a trigger run that asked for approval waits only while its Actions run does
			asking := func(title string, approved bool) *anorak_model.Run {
				status := actions_model.StatusBlocked
				if approved {
					status = actions_model.StatusRunning
				}
				ar := workflowRun(code, title, "build.yaml", timeutil.TimeStampNow(), status)
				_, err := db.GetEngine(ctx).ID(ar.ID).Cols("need_approval").Update(&actions_model.ActionRun{Version: ar.Version + 1, NeedApproval: !approved})
				require.NoError(t, err)
				return triggerRun(code, title, timeutil.TimeStampNow(), anorak_model.Run{Status: anorak_model.RunRunning, NeedApproval: true, PipelinePath: "build.yaml"}, ar)
			}
			pending, approved := asking("tr pending", false), asking("tr approved", true)
			waiting = keys(rows(owner, base+"?status=waiting"))
			running := keys(rows(owner, base+"?status=running"))
			assert.Contains(t, waiting, tr(pending))
			assert.NotContains(t, running, tr(pending))
			assert.Contains(t, running, tr(approved), "approved, it runs")
			assert.NotContains(t, waiting, tr(approved))
			doc = NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", base), http.StatusOK).Body)
			assert.Equal(t, "waiting", doc.Find("#"+tr(pending)).AttrOr("data-status", ""))
			assert.Equal(t, "running", doc.Find("#"+tr(approved)).AttrOr("data-status", ""))
		})

		t.Run("LiveTrace", func(t *testing.T) {
			now := timeutil.TimeStampNow()
			early := triggerRun(code, "tr early", now, anorak_model.Run{Status: anorak_model.RunRunning, PipelinePath: "build.yaml"}, nil)
			doc := NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", "/"+ci.FullName()+"/pipelines?file=build.yaml"), http.StatusOK).Body)
			assert.Contains(t, doc.Find("#pb-trace-toggle").AttrOr("data-live", ""), fmt.Sprintf("run=%d", early.ID), "a run whose Actions run is still to come goes live too")
			assert.JSONEq(t, `{"done":false,"statuses":{}}`, owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/pipelines/trace?file=build.yaml&run=%d", ci.FullName(), early.ID)), http.StatusOK).Body.String())
			_, err := anorak_model.FinishRun(ctx, early.ID, anorak_model.RunFailure, "")
			require.NoError(t, err)

			ar := workflowRun(code, "live", "build.yaml", now, actions_model.StatusRunning)
			require.NoError(t, db.Insert(ctx, &actions_model.ActionRunJob{RunID: ar.ID, RepoID: code.ID, OwnerID: code.OwnerID, CommitSHA: ar.CommitSHA, Name: "build", JobID: "build", Status: actions_model.StatusRunning, Started: now - 41}))
			live := triggerRun(code, "tr live", now, anorak_model.Run{Status: anorak_model.RunRunning, PipelinePath: "build.yaml"}, ar)
			files := fmt.Sprintf("/%s/pipelines?ci=%s&file=build.yaml", code.FullName(), url.QueryEscape(ci.FullName()))
			assert.Contains(t, NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", files), http.StatusOK).Body).Find("#pb-trace-toggle").AttrOr("data-live", ""), "ci="+url.QueryEscape(ci.FullName()), "a linked pipeline repo's file opens on the code repo's tab, its live run followed there")
			link := fmt.Sprintf("/%s/pipelines/trace?file=build.yaml&run=%d", ci.FullName(), live.ID)

			doc = NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", "/"+ci.FullName()+"/pipelines?file=build.yaml"), http.StatusOK).Body)
			toggle := doc.Find("#pb-trace-toggle[data-open]")
			assert.Equal(t, link, toggle.AttrOr("data-live", ""), "a run still going opens with its trace, following it")
			assert.Equal(t, []string{"Show run results", "Hide run results"}, []string{toggle.AttrOr("data-show", ""), toggle.AttrOr("data-hide", "")}, "on the graph its owner edits")
			assert.Equal(t, fmt.Sprintf("Live · run #%d", live.ID), strings.TrimSpace(doc.Find("#pb-live").Text()))
			assert.Contains(t, doc.Find(".pb-hchips").Text(), fmt.Sprintf("Run #%d from %s ·", live.ID, code.FullName()))

			type node struct {
				St   string `json:"st"`
				Job  int64  `json:"job"`
				Secs int64  `json:"secs"`
			}
			type trace struct {
				Done     bool            `json:"done"`
				Statuses map[string]node `json:"statuses"`
			}
			got := DecodeJSON(t, owner.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK), &trace{})
			assert.False(t, got.Done)
			assert.Equal(t, "run", got.Statuses["build"].St)
			assert.NotZero(t, got.Statuses["build"].Job)
			assert.GreaterOrEqual(t, got.Statuses["build"].Secs, int64(41), "running since its job started")

			owner.MakeRequest(t, NewRequest(t, "GET", strings.Replace(link, "build.yaml", "deploy.yaml", 1)), http.StatusNotFound)
			owner.MakeRequest(t, NewRequest(t, "GET", strings.Replace(link, "file=build.yaml", "file=../build.yaml", 1)), http.StatusNotFound)
			owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/pipelines/trace?ci=%s&file=build.yaml&run=%d", code.FullName(), url.QueryEscape(ci.FullName()), other.ID)), http.StatusNotFound)    // another repo's run: the pipeline repo's own trace has it
			owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/pipelines/trace?ci=%s&file=build.yaml&run=%d", code.FullName(), url.QueryEscape(hidden.FullName()), live.ID)), http.StatusNotFound) // not a linked pipeline repo
			owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/pipelines/trace?file=build.yaml&run=%d", ci.FullName(), other.ID+1000)), http.StatusNotFound)
			owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/pipelines/trace?file=build.yaml&run=%d", ci.FullName(), other.ID)), http.StatusOK)
			reader.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/pipelines/trace?file=build.yaml&run=%d", ci.FullName(), other.ID)), http.StatusNotFound) // from a repo the reader can't read

			require.NoError(t, repo_service.UpdateRepositoryUnits(ctx, code, nil, []unit_model.Type{unit_model.TypeActions}))
			got = DecodeJSON(t, owner.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK), &trace{})
			assert.Equal(t, "run", got.Statuses["build"].St)
			assert.Zero(t, got.Statuses["build"].Job, "no job IDs without Actions read")
			require.NoError(t, repo_service.UpdateRepositoryUnits(ctx, code, []repo_model.RepoUnit{{RepoID: code.ID, Type: unit_model.TypeActions, Config: &repo_model.ActionsConfig{}}}, nil))

			_, err = anorak_model.FinishRun(ctx, live.ID, anorak_model.RunSuccess, "")
			require.NoError(t, err)
			assert.True(t, DecodeJSON(t, owner.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK), &trace{}).Done, "the poll stops once the run ends")
			doc = NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", "/"+ci.FullName()+"/pipelines?file=build.yaml"), http.StatusOK).Body)
			assert.Zero(t, doc.Find("#pb-live").Length())
			assert.Zero(t, doc.Find("#pb-trace-toggle[data-live], #pb-trace-toggle[data-open]").Length(), "a finished run's trace waits for Show last run")
		})

		t.Run("Redirects", func(t *testing.T) {
			resp := owner.MakeRequest(t, NewRequest(t, "GET", "/"+code.FullName()+"/triggers/runs?trigger=1&status=failure"), http.StatusFound)
			assert.Equal(t, base+"?trigger=1&status=failure", resp.Header().Get("Location"))
			resp = owner.MakeRequest(t, NewRequest(t, "GET", "/"+code.FullName()+"/actions?workflow=ci.yml&status=2&actor=2&branch=main"), http.StatusFound)
			assert.Equal(t, base+"?actor=2&file=ci.yml&ref=main&status=failure", resp.Header().Get("Location"))
			owner.MakeRequest(t, NewRequest(t, "GET", "/"+code.FullName()+"/actions?run_ids=1"), http.StatusOK) // the old list's own refresh
		})
	})
}
