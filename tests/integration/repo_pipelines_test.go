// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	release_service "gitea.dev/services/release"
	repo_service "gitea.dev/services/repository"
	"gitea.dev/tests"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRepoPipelines(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	codeRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // user2/repo1
	ciRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})   // user2/repo2
	require.NoError(t, anorak_model.MarkPipelineRepo(t.Context(), ciRepo))
	_, err := repo_module.SyncRepoBranches(t.Context(), ciRepo.ID, user2.ID) // the fixture has no branch rows for repo2
	require.NoError(t, err)
	testCreateFileInBranch(t, user2, ciRepo, createFileInBranchOptions{OldBranch: "master"}, map[string]string{
		"build.yaml":                     "on:\n  workflow_dispatch:\n    inputs:\n      env:\n        type: choice\n        options: [dev, prod]\n        required: true\n",
		"ci/test.yaml":                   "on:\n  workflow_dispatch:\n    inputs:\n      target:\n        description: Shown in the run\n",
		"lint.yaml":                      "on: push\n",
		"pr.yaml":                        "on:\n  pull_request:\n    branches: [master]\n",
		"release.yaml":                   "on:\n  release:\n  schedule:\n    - cron: '0 3 * * 1'\n",
		"watch.yaml":                     "on: watch\n",
		"both.yaml":                      "on:\n  push:\n    branches: [master]\n  watch:\n",
		".gitea/workflows/self-lint.yml": "on: workflow_dispatch\n",
	})
	// the fixture's v1.1 points before these files, so newest_tag v* only finds them through v2.0.0
	require.NoError(t, release_service.CreateNewTag(t.Context(), user2, ciRepo, "master", "v2.0.0", ""))
	require.NoError(t, release_service.CreateNewTag(t.Context(), user2, ciRepo, "master~1", "v3.0.0-rc.1", ""))

	pageURL := "/user2/repo1/triggers" // its run, history, enable, disable and delete addresses stay
	listURL, newURL := "/user2/repo1/pipelines", "/user2/repo1/pipelines/shared/new"
	sourceKey := func(v url.Values) string {
		sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s\x00%s", v.Get("ci_repo"), v.Get("ci_ref_type"), v.Get("ci_ref"), v.Get("pipelines")))
		return hex.EncodeToString(sum[:])
	}
	form := func(extra url.Values) url.Values {
		v := url.Values{
			"name": {"build"}, "ci_repo": {strconv.FormatInt(ciRepo.ID, 10)}, "ci_ref_type": {"branch"}, "ci_ref": {"master"},
			"pipelines": {"build.yaml"}, "enabled": {"on"}, "events": {"push"}, "push.branches": {"master"},
		}
		maps.Copy(v, extra)
		if _, ok := extra["source_for"]; !ok {
			v.Set("source_for", sourceKey(v))
		}
		return v
	}

	var triggerID int64
	t.Run("AdminAddEdit", func(t *testing.T) {
		sess := loginUser(t, "user2")
		body := sess.MakeRequest(t, NewRequest(t, "GET", newURL), http.StatusOK).Body.String()
		assert.Contains(t, body, `name="push.branches" value="master"`, "a new trigger starts with push on the default branch")
		assert.Contains(t, body, `<option value="2" selected>repo2</option>`, "the only pipeline repo is picked")
		assert.Contains(t, body, `<option value="" selected>Default branch (master)</option>`, "which follows its default branch until another is picked")
		assert.Contains(t, body, `<input id="release-deleted" type="checkbox" name="release.activity_types" value="deleted">`, "every release activity type can be picked")

		body = sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", newURL, form(url.Values{"refresh": {"1"}})), http.StatusOK).Body.String()
		assert.Contains(t, body, `<option value="prod">prod</option>`, "a refresh shows the file's params")
		assert.Contains(t, body, `<option value="master" selected>master</option>`, "the default lists the pipeline repo's branches, and a branch picked by name stays picked")
		assert.NotContains(t, body, "is required", "a refresh does not report missing values")
		assert.Contains(t, body, `name="source_for" value="`+sourceKey(form(nil))+`"`, "the page sends back the key a save is checked against")
		unittest.AssertCount(t, &anorak_model.Trigger{}, 0)
		body = sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", newURL, form(url.Values{"refresh": {"1"}, "ci_ref_type": {"tag"}, "ci_ref": {""}})), http.StatusOK).Body.String()
		assert.Contains(t, body, `<select id="ci_ref" name="ci_ref"`)
		assert.Contains(t, body, `<option value="" selected>Select a branch or tag</option>`, "a tag is picked, not guessed")
		assert.Contains(t, body, `<option value="v2.0.0">v2.0.0</option>`)
		assert.NotContains(t, body, "is required", "switching the ref type leaves nothing picked, which is not an error yet")
		body = sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", newURL, form(url.Values{"refresh": {"1"}, "ci_ref_type": {"newest_tag"}, "ci_ref": {""}})), http.StatusOK).Body.String()
		assert.Contains(t, body, `<input id="ci_ref" name="ci_ref"`, "Newest tag takes a pattern")

		body = sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", newURL, form(url.Values{
			"name": {"a b"}, "pipelines": {"missing.yaml"}, "push.branches": {"[bad"},
		})), http.StatusOK).Body.String()
		assert.Contains(t, body, "must be 1 to 64 letters")
		assert.Contains(t, body, "missing.yaml is not in the pipeline repo at this ref")
		assert.Contains(t, body, "&#34;[bad&#34;: invalid pattern", "the service's errors are shown with the form's own")
		body = sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", newURL, form(url.Values{"pipelines": {"build.yaml [ci/test.yaml lint.yaml]"}})), http.StatusOK).Body.String()
		assert.Contains(t, body, "a trigger runs one pipeline file; call the others from it")
		unittest.AssertCount(t, &anorak_model.Trigger{}, 0)

		body = sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", newURL, form(nil)), http.StatusOK).Body.String()
		assert.Contains(t, body, "is required", "params are validated against the file")

		sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", newURL, form(url.Values{"params.env": {"prod"}})), http.StatusSeeOther)
		trigger := unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{RepoID: codeRepo.ID, Name: "build"})
		triggerID = trigger.ID
		assert.Equal(t, ciRepo.ID, trigger.CIRepoID)
		assert.Equal(t, anorak_model.CIRefBranch, trigger.CIRefType)
		assert.Equal(t, "master", trigger.CIRef)
		assert.Equal(t, [][]string{{"build.yaml"}}, trigger.Stages)
		assert.Equal(t, map[string]any{"env": "prod"}, trigger.Params)
		assert.True(t, trigger.Enabled)

		editURL := fmt.Sprintf("/user2/repo1/pipelines/shared/%d/edit", trigger.ID)
		body = sess.MakeRequest(t, NewRequest(t, "GET", editURL), http.StatusOK).Body.String()
		assert.Contains(t, body, `id="pipelines" name="pipelines" value="build.yaml"`, "the fixture's files have no jobs, so none are listed and the path is typed")
		assert.Contains(t, body, `<option value="prod" selected>prod</option>`, "editing shows the saved values")

		saved := url.Values{"params.env": {"prod"}, "params.target": {"./..."}}
		changed := form(url.Values{"ci_ref_type": {"newest_tag"}, "ci_ref": {"v*"}, "pipelines": {"ci/test.yaml"}, "source_for": {sourceKey(form(nil))}})
		maps.Copy(changed, saved)
		body = sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", editURL, changed), http.StatusOK).Body.String()
		assert.Contains(t, body, "has no params named env, so their values were removed")
		assert.Contains(t, body, `name="params.target" value="./..."`, "values the new file still declares are kept")
		assert.Equal(t, "master", unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: trigger.ID}).CIRef, "nothing is saved")

		sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", editURL, form(url.Values{
			"ci_ref_type": {"newest_tag"}, "ci_ref": {"v*"}, "pipelines": {""}, "params.target": {"x"},
		})), http.StatusOK)
		sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", editURL, form(url.Values{
			"ci_ref_type": {"newest_tag"}, "ci_ref": {"v*"}, "pipelines": {"ci/test.yaml"}, "params.target": {"x"}, "enabled": {""}, "cancel_older": {"on"},
		})), http.StatusSeeOther)
		trigger = unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: trigger.ID})
		assert.Equal(t, anorak_model.CIRefNewestTag, trigger.CIRefType)
		assert.Equal(t, [][]string{{"ci/test.yaml"}}, trigger.Stages)
		assert.False(t, trigger.Enabled)
		assert.True(t, trigger.CancelOlder)
		assert.Contains(t, sess.MakeRequest(t, NewRequest(t, "GET", editURL), http.StatusOK).Body.String(), `name="version" value="1"`)
		body = sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", editURL, form(url.Values{
			"ci_ref_type": {"newest_tag"}, "ci_ref": {"v*"}, "pipelines": {"ci/test.yaml"}, "params.target": {"y"}, "version": {"0"},
		})), http.StatusOK).Body.String()
		assert.Contains(t, body, "This changed since you opened it", "a form opened before the save above")
		assert.Equal(t, "x", unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: trigger.ID}).Params["target"], "and nothing is saved")

		sess.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("%s/%d/enable", pageURL, trigger.ID)), http.StatusOK)
		assert.True(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: trigger.ID}).Enabled)

		body = sess.MakeRequest(t, NewRequest(t, "GET", listURL), http.StatusOK).Body.String()
		row := NewHTMLParser(t, strings.NewReader(body)).Find(fmt.Sprintf(`.pb-shared-list [data-use="%d"]`, trigger.ID))
		assert.Contains(t, row.Text(), "from user2/repo2", "the list's Shared section names where it comes from")
		assert.Contains(t, row.Find(".pb-ftag-shared").Text(), "shared")
		assert.Contains(t, body, newURL)

		events, _, err := audit_model.FindEvents(t.Context(), &audit_model.EventSearchOptions{
			ScopeType: audit_model.ScopeRepository, ScopeID: codeRepo.ID, ActionPrefix: "repository:anorak:trigger", Sort: audit_model.SortTimestampAsc,
		})
		require.NoError(t, err)
		require.Len(t, events, 3, "create, update and enable")
		assert.Equal(t, audit_model.RepositoryAnorakTriggerCreate, events[0].Action)
		assert.Equal(t, user2.ID, events[0].ActorID, "the signed-in user is the actor")
		assert.Contains(t, events[1].Message, `ci_ref_type "branch" → "newest_tag"`)
		assert.Contains(t, events[1].Message, `enabled "true" → "false"`)
		assert.Equal(t, audit_model.RepositoryAnorakTriggerEnable, events[2].Action)

		lint := form(url.Values{"name": {"lint"}, "pipelines": {"lint.yaml"}, "source_for": {sourceKey(form(nil))}})
		body = sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", newURL, lint), http.StatusOK).Body.String()
		assert.Contains(t, body, "Your events were kept. The on: of lint.yaml suggests: Push.", "a tab opened before the form had events_key is not filled")
		assert.Contains(t, body, `name="events_key" value="touched"`)
		assert.Contains(t, body, `name="push.branches" value="master"`)
		lint.Set("push.branches", "")
		sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", newURL, lint), http.StatusSeeOther)
		unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{RepoID: codeRepo.ID, Name: "lint"}) // files without params and nothing to show save at once, even right after changing them
	})

	t.Run("NewFillsEventsFromOn", func(t *testing.T) {
		sess := loginUser(t, "user2")
		newForm := func() *HTMLDoc {
			return NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", newURL), http.StatusOK).Body)
		}
		post := func(v url.Values, status int) *HTMLDoc {
			return NewHTMLParser(t, sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", newURL, v), status).Body)
		}
		// the form as doc rendered it, posted for line
		next := func(doc *HTMLDoc, line string, extra url.Values) url.Values {
			v := form(url.Values{
				"name": {"fill"}, "pipelines": {line}, "source_for": {doc.GetInputValueByName("source_for")},
				"events_key": {doc.GetInputValueByName("events_key")}, "events_from": {doc.GetInputValueByName("events_from")},
			})
			maps.Copy(v, extra)
			return v
		}
		notice := func(doc *HTMLDoc) string { return doc.Find(".pipeline-events-notice").Text() }
		selected := func(doc *HTMLDoc) []string {
			return doc.Find(`input[name="events"][checked]`).Map(func(_ int, s *goquery.Selection) string { return s.AttrOr("value", "") })
		}
		rows := func(doc *HTMLDoc, name string) []string {
			return doc.Find(`.pipeline-filter-rows input[name="` + name + `"]`).Map(func(_ int, s *goquery.Selection) string { return s.AttrOr("value", "") })
		}

		filled := post(next(newForm(), "lint.yaml", nil), http.StatusOK)
		assert.Contains(t, notice(filled), "Events copied from the on: of lint.yaml.", "the first resolution fills")
		assert.Equal(t, []string{"push"}, selected(filled))
		assert.Empty(t, rows(filled, "push.branches"))
		unittest.AssertNotExistsBean(t, &anorak_model.Trigger{RepoID: codeRepo.ID, Name: "fill"}) // and re-renders without saving

		untouched := url.Values{"push.branches": {""}}
		post(next(filled, "lint.yaml", untouched), http.StatusSeeOther)
		assert.Equal(t, []*anorak_model.EventConfig{{Type: "push"}}, unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{RepoID: codeRepo.ID, Name: "fill"}).Events, "an unchanged re-post saves")

		edited := url.Values{"name": {"edited"}, "push.branches": {"dev"}}
		doc := post(next(filled, "pr.yaml", edited), http.StatusOK)
		assert.Contains(t, notice(doc), "Your events were kept. The on: of pr.yaml suggests: Pull request (Activity types: opened, reopened, synchronize; Branches: master).")
		doc = post(next(doc, "release.yaml", edited), http.StatusOK)
		assert.Contains(t, notice(doc), "The on: of release.yaml suggests: Schedule (Cron expressions: 0 3 * * 1); Release (Activity types: published, edited, deleted, prereleased, released).")
		assert.NotContains(t, notice(doc), "doesn't run yet")
		assert.Equal(t, []string{"dev"}, rows(doc, "push.branches"), "an edit survives every change of file")
		assert.Equal(t, filled.GetInputValueByName("events_key"), doc.GetInputValueByName("events_key"), "against the events last filled")

		equal := url.Values{"name": {"equal"}}
		doc = post(next(filled, "both.yaml", equal), http.StatusOK)
		assert.Equal(t, "Not copied: watch (not a pipeline event).", strings.TrimSpace(notice(doc)), "events equal to the file's still show what it left out")
		post(next(doc, "both.yaml", equal), http.StatusSeeOther)
		unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{RepoID: codeRepo.ID, Name: "equal"})

		doc = post(next(filled, "pr.yaml", untouched), http.StatusOK)
		assert.Contains(t, notice(doc), "Events copied from the on: of pr.yaml.", "untouched events refill from a new file")
		assert.Equal(t, []string{"pull_request"}, selected(doc))
		assert.Equal(t, []string{"master"}, rows(doc, "pull_request.branches"))

		kept := url.Values{"name": {"kept"}}
		doc = post(next(newForm(), "watch.yaml", kept), http.StatusOK)
		assert.Contains(t, notice(doc), "watch.yaml has no events in its on: to copy, so the events below were kept. Not copied: watch (not a pipeline event).")
		assert.Equal(t, []string{"master"}, rows(doc, "push.branches"))
		post(next(doc, "watch.yaml", kept), http.StatusSeeOther)
		assert.Equal(t, []string{"master"}, unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{RepoID: codeRepo.ID, Name: "kept"}).Events[0].Branches)

		later := url.Values{"name": {"later"}}
		doc = post(next(newForm(), "later.yaml", later), http.StatusOK)
		assert.Contains(t, doc.Find(".field.error").Text(), "later.yaml is not in the pipeline repo at this ref")
		testCreateFileInBranch(t, user2, ciRepo, createFileInBranchOptions{OldBranch: "master"}, map[string]string{"later.yaml": "on: workflow_dispatch\n"})
		doc = post(next(doc, "later.yaml", later), http.StatusOK)
		assert.Contains(t, notice(doc), "Events copied from the on: of later.yaml.", "a source that failed before fills once it resolves")
		assert.Equal(t, []string{"workflow_dispatch"}, selected(doc))

		self := form(url.Values{"name": {"self"}, "pipelines": {".gitea/workflows/self-lint.yml"}})
		assert.Contains(t, sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", newURL, self), http.StatusOK).Body.String(), "a trigger runs one pipeline file")
		unittest.AssertNotExistsBean(t, &anorak_model.Trigger{RepoID: codeRepo.ID, Name: "self"})
		trigger := unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{RepoID: codeRepo.ID, Name: "kept"})
		trigger.Stages = [][]string{{".gitea/workflows/self-lint.yml"}} // saved before the rule
		require.NoError(t, anorak_model.UpdateTrigger(t.Context(), trigger, "stages"))
		sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", fmt.Sprintf("%s/%d/edit", pageURL, trigger.ID), form(url.Values{
			"name": {"kept"}, "pipelines": {".gitea/workflows/self-lint.yml"}, "enabled": {""}, "version": {strconv.FormatInt(trigger.Version, 10)},
		})), http.StatusSeeOther)
		assert.False(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: trigger.ID}).Enabled, "a trigger with one stays editable")
	})

	t.Run("DriveCard", func(t *testing.T) {
		sess := loginUser(t, "user2")
		body := sess.MakeRequest(t, NewRequest(t, "GET", newURL), http.StatusOK).Body.String()
		assert.Contains(t, body, `<input id="drive-artifact" type="checkbox" name="drive.drive_kinds" value="artifact" checked>`, "a new Drive card takes both kinds")
		drive := url.Values{
			"name": {"docs"}, "params.env": {"prod"}, "events": {"drive"}, "push.branches": {""},
			"drive.activity_types": {"uploaded", "deleted"}, "drive.paths": {"specs/**"}, "drive.media_types": {"application/pdf"},
		}
		body = sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", newURL, form(drive)), http.StatusOK).Body.String()
		assert.Contains(t, body, "select docs, artifacts or both")
		drive.Set("drive.drive_kinds", "artifact")
		sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", newURL, form(drive)), http.StatusSeeOther)
		trigger := unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{RepoID: codeRepo.ID, Name: "docs"})
		assert.Equal(t, []*anorak_model.EventConfig{{
			Type: "drive", ActivityTypes: []string{"uploaded", "deleted"}, Paths: []string{"specs/**"}, MediaTypes: []string{"application/pdf"}, DriveKinds: []string{"artifact"},
		}}, trigger.Events)
		require.NoError(t, anorak_model.DeleteTrigger(t.Context(), codeRepo.ID, trigger.ID))
	})

	t.Run("CommentCard", func(t *testing.T) {
		sess := loginUser(t, "user2")
		comment := url.Values{
			"name": {"chatops"}, "params.env": {"prod"}, "events": {"issue_comment"}, "push.branches": {""},
			"issue_comment.activity_types": {"created"}, "issue_comment.commands": {"/deploy *", "/run ["},
		}
		body := sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", newURL, form(comment)), http.StatusOK).Body.String()
		assert.Contains(t, body, "invalid pattern")
		comment["issue_comment.commands"] = []string{"/deploy *", " /run e2e "}
		sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", newURL, form(comment)), http.StatusSeeOther)
		trigger := unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{RepoID: codeRepo.ID, Name: "chatops"})
		assert.Equal(t, []*anorak_model.EventConfig{{Type: "issue_comment", ActivityTypes: []string{"created"}, Commands: []string{"/deploy *", "/run e2e"}}}, trigger.Events)
		require.NoError(t, anorak_model.DeleteTrigger(t.Context(), codeRepo.ID, trigger.ID))
	})

	t.Run("TriggerRunCard", func(t *testing.T) {
		sess := loginUser(t, "user2")
		build := &anorak_model.Trigger{OwnerID: codeRepo.OwnerID, RepoID: codeRepo.ID, Name: "build", CIRefType: anorak_model.CIRefBranch, CreatedBy: 2}
		require.NoError(t, anorak_model.InsertTrigger(t.Context(), build))
		chained := url.Values{
			"name": {"deploy"}, "params.env": {"prod"}, "events": {"workflow_run"}, "push.branches": {""},
			"workflow_run.triggers": {"nope", "user2/repo2/x"},
		}
		body := sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", newURL, form(chained)), http.StatusOK).Body.String()
		assert.Contains(t, body, "this repository has no trigger nope")
		assert.Contains(t, body, "no trigger user2/repo2/x that you can read")
		assert.Contains(t, body, "select at least one result")
		chained["workflow_run.triggers"] = []string{" user2/repo1/build "}
		chained["workflow_run.results"] = []string{"success", "failure"}
		sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", newURL, form(chained)), http.StatusSeeOther)
		trigger := unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{RepoID: codeRepo.ID, Name: "deploy"})
		assert.Equal(t, []*anorak_model.EventConfig{{Type: "workflow_run", Triggers: []string{"build"}, Results: []string{"success", "failure"}}}, trigger.Events)
		require.NoError(t, anorak_model.DeleteTrigger(t.Context(), codeRepo.ID, trigger.ID))
		require.NoError(t, anorak_model.DeleteTrigger(t.Context(), codeRepo.ID, build.ID))
	})

	t.Run("WebhookCard", func(t *testing.T) {
		sess := loginUser(t, "user2")
		hook := url.Values{
			"name": {"hook"}, "params.env": {"prod"}, "events": {"repository_dispatch"}, "push.branches": {""},
			"repository_dispatch.event_types": {" deploy ", "go live"}, "repository_dispatch.branches": {"release/*"},
		}
		body := sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", newURL, form(hook)), http.StatusOK).Body.String()
		assert.Contains(t, body, "is not an event type")
		hook["repository_dispatch.event_types"] = []string{" deploy "}
		resp := sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", newURL, form(hook)), http.StatusSeeOther)
		trigger := unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{RepoID: codeRepo.ID, Name: "hook"})
		assert.Equal(t, []*anorak_model.EventConfig{{Type: "repository_dispatch", EventTypes: []string{"deploy"}, Branches: []string{"release/*"}}}, trigger.Events)
		assert.Equal(t, fmt.Sprintf("%s/shared/%d", listURL, trigger.ID), resp.Header().Get("Location"), "the new URL shows on the shared pipeline's page")
		doc := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", resp.Header().Get("Location")), http.StatusOK).Body)
		shown, _ := doc.Find(".pipeline-webhook-new input").Attr("value")
		assert.True(t, anorak_service.IsNewWebhookURL(shown), shown)
		require.NoError(t, anorak_model.DeleteTrigger(t.Context(), codeRepo.ID, trigger.ID))
	})

	t.Run("ReaderCanOnlyView", func(t *testing.T) {
		sess := loginUser(t, "user4") // not a collaborator on the public user2/repo1
		body := sess.MakeRequest(t, NewRequest(t, "GET", listURL), http.StatusOK).Body.String()
		assert.Equal(t, 1, NewHTMLParser(t, strings.NewReader(body)).Find(fmt.Sprintf(`.pb-shared-list [data-use="%d"]`, triggerID)).Length(), "readers see what the repo uses")
		assert.NotContains(t, body, newURL)
		sess.MakeRequest(t, NewRequest(t, "GET", newURL), http.StatusNotFound)
		sess.MakeRequest(t, NewRequestWithURLValues(t, "POST", newURL, form(nil)), http.StatusNotFound)
		sess.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/%d/edit", pageURL, triggerID)), http.StatusNotFound)
		for _, action := range []string{"disable", "delete"} {
			sess.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("%s/%d/%s", pageURL, triggerID, action)), http.StatusNotFound)
		}
		assert.True(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: triggerID}).Enabled)
	})

	t.Run("AdminDelete", func(t *testing.T) {
		sess := loginUser(t, "user2")
		sess.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("%s/%d/delete", pageURL, triggerID)), http.StatusOK)
		unittest.AssertNotExistsBean(t, &anorak_model.Trigger{ID: triggerID})
	})

	t.Run("ArchivedRepoIsReadOnly", func(t *testing.T) {
		require.NoError(t, repo_model.SetArchiveRepoState(t.Context(), codeRepo, true))
		defer func() { require.NoError(t, repo_model.SetArchiveRepoState(t.Context(), codeRepo, false)) }()
		sess := loginUser(t, "user2")
		assert.NotContains(t, sess.MakeRequest(t, NewRequest(t, "GET", listURL), http.StatusOK).Body.String(), newURL)
		sess.MakeRequest(t, NewRequest(t, "GET", newURL), http.StatusNotFound)
	})

	t.Run("OnePipelinesTab", func(t *testing.T) {
		sess := loginUser(t, "user2")
		sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo2/triggers"), http.StatusNotFound) // a CI repo has Used by instead
		doc := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo2/pipelines"), http.StatusOK).Body)
		assert.Zero(t, doc.Find(`.overflow-menu-items > a.item[href="/user2/repo2/pipelines"]`).Length(), "the fixture's repo2 has Actions off, which hides the tab, not the page")
		require.NoError(t, repo_service.UpdateRepositoryUnits(t.Context(), ciRepo, []repo_model.RepoUnit{{RepoID: ciRepo.ID, Type: unit.TypeActions, Config: &repo_model.ActionsConfig{}}}, nil))
		for _, repo := range []string{"/user2/repo1", "/user2/repo2"} {
			tabs := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", repo+"/pipelines"), http.StatusOK).Body).Find(".overflow-menu-items > a.item")
			assert.Equal(t, 1, tabs.Filter(`.active[href="`+repo+`/pipelines"]`).Length(), repo)
			assert.Zero(t, tabs.Filter(`[href="`+repo+`/triggers"], [href="`+repo+`/actions"]`).Length(), "Pipelines takes the Actions tab's place: %s", repo)
		}
		for _, page := range []string{"/user2/repo1/pipelines", "/user2/repo1/pipelines/runs", "/user2/repo2/pipelines/runs", "/user2/repo2/pipelines/used-by"} {
			doc := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body)
			assert.Equal(t, 1, doc.Find(`.overflow-menu-items > a.active.item[href$="/pipelines"]`).Length(), "%s lights Pipelines", page)
			assert.Equal(t, 1, doc.Find(".pipelines-subnav > a.on").Length(), page)
		}
		sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/pipelines/used-by"), http.StatusNotFound) // a code repo's uses are in its list
	})
}

func TestAnorakRunList(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // user2/repo1
	var ids []int64
	for _, r := range []*anorak_model.Run{
		{TriggerID: 1, TriggerName: "build", Ref: "refs/heads/master", Status: anorak_model.RunSuccess, Title: "first"},
		{TriggerID: 1, TriggerName: "build", Ref: "refs/pull/2/head", Status: anorak_model.RunFailure, Title: "second", Message: "test.yaml failed"},
		{TriggerID: 2, TriggerName: "lint", Ref: "refs/heads/master", Status: anorak_model.RunRunning, Title: "third"},
	} {
		r.OwnerID, r.RepoID, r.CommitSHA, r.TriggerUserID, r.Stages = repo.OwnerID, repo.ID, "65f1bf27bc3bf70f64657658635e66094edbcb4d", 2, [][]string{{"build.yaml"}}
		require.NoError(t, anorak_model.InsertRun(t.Context(), r))
		ids = append(ids, r.ID)
	}
	listed := func(query string) []string {
		page := NewHTMLParser(t, MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/pipelines/runs"+query), http.StatusOK).Body)
		return page.Find(`.pipelines-rr[id^="run-tr-"]`).Map(func(_ int, s *goquery.Selection) string { return s.AttrOr("id", "") })
	}
	row := func(i int) string { return fmt.Sprintf("run-tr-%d", ids[i]) }
	assert.Equal(t, []string{row(2), row(1), row(0)}, listed(""), "newest first, for anyone who can read the code")
	assert.Len(t, listed("?trigger=1"), 2)
	assert.Equal(t, []string{row(1)}, listed("?status=failure"))
	assert.Len(t, listed("?ref=master"), 2, "a branch name matches its full ref")
	assert.Len(t, listed("?ref=refs/pull/2/head"), 1)

	old := MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/triggers/runs?trigger=1"), http.StatusFound)
	assert.Equal(t, "/user2/repo1/pipelines/runs?trigger=1", old.Header().Get("Location"), "links from before Runs, like stored commit statuses")
	MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/pipelines"), http.StatusOK) // the builder page, here offering a CI repo
	MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/pipelines/%2E%2E/%2E%2E/user5"), http.StatusNotFound)
	loginUser(t, "user2").MakeRequest(t, NewRequest(t, "POST", "/user2/repo1/pipelines/1/delete"), http.StatusMethodNotAllowed)
}
