// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/test"
	"gitea.dev/modules/util"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWebhookRuns(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	var got []*RunRequest
	defer test.MockVariableValue(&startWebhookRun, func(_ context.Context, req *RunRequest) *anorak_model.Run {
		got = append(got, req)
		return &anorak_model.Run{ID: int64(len(got))}
	})()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // user2/repo1, default branch master
	require.NoError(t, db.Insert(t.Context(), &anorak_model.PipelineRepo{OwnerID: 2, RepoID: 2}))
	gitRepo, err := git.OpenRepository(t.Context(), repo)
	require.NoError(t, err)
	defer gitRepo.Close()
	master, err := gitRepo.GetBranchCommitID(t.Context(), "master")
	require.NoError(t, err)
	develop, err := gitRepo.GetBranchCommitID(t.Context(), "develop")
	require.NoError(t, err)

	hook := &anorak_model.EventConfig{Type: webhookEvent, Branches: []string{"dev*", "!devops"}}
	tr := &anorak_model.Trigger{
		OwnerID: 2, RepoID: repo.ID, Name: "deploy", CIRepoID: 2, CIRefType: anorak_model.CIRefBranch, Stages: [][]string{{"deploy.yaml"}},
		Params: map[string]any{"env": "staging"}, Enabled: true, CreatedBy: 2, Events: []*anorak_model.EventConfig{hook},
	}
	require.NoError(t, anorak_model.InsertTrigger(t.Context(), tr))
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	url, err := NewWebhookURL(t.Context(), repo, TriggerChangeBy{Doer: doer}, tr)
	require.NoError(t, err)
	token := url[len(url)-40:]
	assert.True(t, IsNewWebhookURL(url))
	stored := unittest.AssertExistsAndLoadBean(t, &anorak_model.TriggerWebhook{TriggerID: tr.ID})
	assert.NotContains(t, stored.TokenHash, token, "only the hash is kept")
	assert.Equal(t, token[36:], stored.TokenLastFour)

	target, err := FindWebhookTarget(t.Context(), token)
	require.NoError(t, err)
	call := func(body string) (*WebhookResult, *RunRequest, error) {
		t.Helper()
		got = nil
		res, err := StartWebhookRun(t.Context(), target, []byte(body), "")
		if len(got) == 1 {
			return res, got[0], err
		}
		require.Empty(t, got)
		return res, nil, err
	}
	type payload struct {
		Action        string         `json:"action"`
		Branch        string         `json:"branch"`
		ClientPayload map[string]any `json:"client_payload"`
		Repository    struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
		Webhook struct {
			Ref    string         `json:"ref"`
			Inputs map[string]any `json:"inputs"`
		} `json:"webhook"`
	}
	decode := func(req *RunRequest) (p payload) {
		t.Helper()
		ep, err := req.Payload()
		require.NoError(t, err)
		assert.Equal(t, webhookEvent, ep.TriggerEvent)
		checkEventFields(t, ep.TriggerEvent, ep.JSON)
		require.NoError(t, json.Unmarshal([]byte(ep.JSON), &p))
		return p
	}

	t.Run("any JSON runs on the default branch head", func(t *testing.T) {
		res, req, err := call(`{"heartbeat": {"status": 0}, "msg": "down"}`)
		require.NoError(t, err)
		require.NotNil(t, req)
		assert.Equal(t, int64(1), res.RunID)
		assert.Equal(t, git.RefNameFromBranch("master"), req.Ref)
		assert.Equal(t, master, req.CommitSHA)
		assert.True(t, req.NoStatus)
		assert.False(t, req.CancelOlder)
		assert.Nil(t, req.Doer, "nobody starts it, as a schedule")
		assert.False(t, req.NeedApproval)
		assert.Equal(t, map[string]any{"env": "staging"}, req.Params)
		require.NotNil(t, req.History)
		assert.Contains(t, req.History.Changes, anorak_model.TriggerFieldChange{Field: "event", After: webhookEvent})
		p := decode(req)
		assert.Equal(t, "webhook", p.Action)
		assert.Equal(t, "master", p.Branch)
		assert.Equal(t, "down", p.ClientPayload["msg"], "the whole body")
		assert.Equal(t, "user2/repo1", p.Repository.FullName)
	})

	t.Run("GitHub's dispatch body, a ref and inputs", func(t *testing.T) {
		_, req, err := call(`{"event_type": "release", "client_payload": {"version": "1.2"}, "ref": "refs/heads/develop", "inputs": {"env": "prod"}}`)
		require.NoError(t, err)
		require.NotNil(t, req)
		assert.Equal(t, develop, req.CommitSHA)
		assert.Equal(t, map[string]any{"env": "prod"}, req.Params, "inputs over the saved params")
		assert.Contains(t, req.History.Changes, anorak_model.TriggerFieldChange{Field: "event_type", After: "release"})
		p := decode(req)
		assert.Equal(t, "release", p.Action)
		assert.Equal(t, map[string]any{"version": "1.2"}, p.ClientPayload)
		assert.Equal(t, "refs/heads/develop", p.Webhook.Ref)
		assert.Equal(t, map[string]any{"env": "prod"}, p.Webhook.Inputs)
	})

	t.Run("a condition and settings from the body", func(t *testing.T) {
		defer func() { hook.If, hook.Inputs = "", nil }()
		hook.If, hook.Inputs = "github.event.client_payload.deploy", []string{"env=${{ github.event.client_payload.env }}", "by=hook"}
		target.events = []*anorak_model.EventConfig{hook}
		res, req, err := call(`{"deploy": false}`)
		require.NoError(t, err)
		assert.Nil(t, req)
		assert.Contains(t, res.Reason, "condition")
		_, req, err = call(`{"deploy": true, "env": "test"}`)
		require.NoError(t, err)
		assert.Equal(t, map[string]any{"env": "test", "by": "hook"}, req.Params)
		_, req, err = call(`{"deploy": true, "env": "test", "inputs": {"env": "prod"}}`)
		require.NoError(t, err)
		assert.Equal(t, map[string]any{"env": "prod", "by": "hook"}, req.Params, "the call's own inputs win")

		// the first one the call's event_type, ref and data all fit starts it
		target.events = []*anorak_model.EventConfig{
			hook,
			{Type: webhookEvent, EventTypes: []string{"release"}, Inputs: []string{"by=release"}},
			{Type: webhookEvent, Branches: []string{"develop"}, Inputs: []string{"by=second"}},
		}
		_, req, err = call(`{"deploy": false}`)
		require.NoError(t, err)
		assert.Equal(t, "second", req.Params["by"])
		_, req, err = call(`{"event_type": "release"}`)
		require.NoError(t, err)
		assert.Equal(t, "release", req.Params["by"])
		_, req, err = call(`{"event_type": "release", "ref": "develop"}`)
		require.NoError(t, err)
		assert.Equal(t, "second", req.Params["by"])
		target.events = target.events[:1]
	})

	t.Run("empty body", func(t *testing.T) {
		_, req, err := call("")
		require.NoError(t, err)
		require.NotNil(t, req)
		assert.Empty(t, decode(req).ClientPayload)
	})

	for _, tt := range []struct{ name, body, field string }{
		{"a branch the webhook doesn't allow", `{"ref": "branch2"}`, "ref"},
		{"an excluded branch", `{"ref": "devops"}`, "ref"},
		{"a missing branch", `{"ref": "dev-gone"}`, "ref"},
		{"a tag", `{"ref": "refs/tags/v1.1"}`, "ref"},
		{"a ref that isn't a string", `{"ref": 1}`, "ref"},
		{"inputs that aren't an object", `{"inputs": [1]}`, "inputs"},
		{"an event type with a space", `{"event_type": "go live"}`, "event_type"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, req, err := call(tt.body)
			fieldErrs, ok := errors.AsType[pipeline.FieldErrors](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, tt.field, fieldErrs[0].Field)
			assert.Nil(t, req)
		})
	}
	for _, body := range []string{"not json", `{"a": 1} {"b": 2}`} {
		_, req, err := call(body)
		require.ErrorIs(t, err, ErrWebhookBody, body)
		assert.Nil(t, req)
	}

	t.Run("event types", func(t *testing.T) {
		target.events[0].EventTypes = []string{"deploy"}
		defer func() { target.events[0].EventTypes = nil }()
		res, req, err := call(`{"event_type": "rollback"}`)
		require.NoError(t, err)
		assert.Nil(t, req)
		assert.Zero(t, res.RunID)
		assert.Contains(t, res.Reason, "rollback")
		_, req, err = call(`{"event_type": "deploy"}`)
		require.NoError(t, err)
		assert.NotNil(t, req)
	})

	t.Run("a run's token makes it the cause", func(t *testing.T) {
		cause := &anorak_model.Run{OwnerID: 2, RepoID: repo.ID, TriggerName: "build", CIRepoID: 2, Status: anorak_model.RunRunning, TriggerUserID: 2, PipelinePath: "build.yaml", Depth: maxLoopDepth}
		require.NoError(t, anorak_model.InsertRun(t.Context(), cause))
		actionRun := &actions_model.ActionRun{RepoID: repo.ID, OwnerID: 2, TriggerUserID: 2, Status: actions_model.StatusRunning, Index: 9001}
		require.NoError(t, db.Insert(t.Context(), actionRun))
		require.NoError(t, anorak_model.InsertRunFile(t.Context(), &anorak_model.RunFile{RunID: cause.ID, File: "build.yaml", ActionRunID: actionRun.ID}))
		job := &actions_model.ActionRunJob{RunID: actionRun.ID, RepoID: repo.ID, OwnerID: 2, Status: actions_model.StatusRunning}
		require.NoError(t, db.Insert(t.Context(), job))
		task := &actions_model.ActionTask{JobID: job.ID, RepoID: repo.ID, OwnerID: 2, Status: actions_model.StatusRunning}
		task.GenerateAndFillToken()
		require.NoError(t, db.Insert(t.Context(), task))

		got = nil
		_, err := StartWebhookRun(t.Context(), target, nil, task.Token)
		require.NoError(t, err)
		require.Len(t, got, 1)
		require.NotNil(t, got[0].Cause)
		assert.Equal(t, cause.ID, got[0].Cause.ID)
		assert.NotEmpty(t, got[0].LoopGuard, "past the depth a chain may go")

		got = nil
		_, err = StartWebhookRun(t.Context(), target, nil, "not-a-token")
		require.NoError(t, err, "a token that isn't a run's doesn't refuse the call")
		require.Len(t, got, 1)
		assert.Nil(t, got[0].Cause)
	})

	t.Run("refused targets", func(t *testing.T) {
		_, err := FindWebhookTarget(t.Context(), "0123456789abcdef0123456789abcdef01234567")
		require.ErrorIs(t, err, ErrWebhookNotFound)
		_, err = FindWebhookTarget(t.Context(), "short")
		require.ErrorIs(t, err, ErrWebhookNotFound)

		tr.Enabled = false
		require.NoError(t, anorak_model.UpdateTrigger(t.Context(), tr, "enabled"))
		_, err = FindWebhookTarget(t.Context(), token)
		require.ErrorIs(t, err, ErrWebhookDisabled)
		tr.Enabled = true
		require.NoError(t, anorak_model.UpdateTrigger(t.Context(), tr, "enabled"))

		again, err := NewWebhookURL(t.Context(), repo, TriggerChangeBy{Doer: doer}, tr)
		require.NoError(t, err)
		_, err = FindWebhookTarget(t.Context(), token)
		require.ErrorIs(t, err, ErrWebhookNotFound, "Regenerate stops the old URL")
		_, err = FindWebhookTarget(t.Context(), again[len(again)-40:])
		require.NoError(t, err)
		require.NoError(t, anorak_model.DeleteTrigger(t.Context(), repo.ID, tr.ID))
		unittest.AssertNotExistsBean(t, &anorak_model.TriggerWebhook{TriggerID: tr.ID})
		_, err = anorak_model.GetTriggerWebhook(t.Context(), repo.ID, tr.ID)
		require.ErrorIs(t, err, util.ErrNotExist)
	})
}

func TestWebhookBranch(t *testing.T) {
	repo := &repo_model.Repository{DefaultBranch: "main"}
	none := &anorak_model.EventConfig{Type: webhookEvent}
	branch, err := webhookBranch(repo, none, "")
	require.NoError(t, err)
	assert.Equal(t, "main", branch)
	branch, err = webhookBranch(repo, none, "refs/heads/main")
	require.NoError(t, err)
	assert.Equal(t, "main", branch)
	_, err = webhookBranch(repo, none, "feature")
	require.Error(t, err, "without Branches only the default branch runs")
	release := &anorak_model.EventConfig{Type: webhookEvent, Branches: []string{"release/*"}}
	branch, err = webhookBranch(repo, release, "release/1.2")
	require.NoError(t, err)
	assert.Equal(t, "release/1.2", branch)
	branch, err = webhookBranch(repo, release, "main")
	require.NoError(t, err, "the default branch always may")
	assert.Equal(t, "main", branch)
}

func TestWebhookLimits(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	defer test.MockVariableValue(&limiterNow, func() time.Time { return now })()
	defer test.MockVariableValue(&webhookGuesses, &minuteLimiter{limit: webhookGuessesPerMinute})()
	defer test.MockVariableValue(&webhookCalls, &minuteLimiter{limit: webhookCallsPerMinute})()

	right, ok, _ := TakeWebhookGuess("10.0.0.1")
	require.True(t, ok)
	right.Right() // a right token isn't a guess
	for range webhookGuessesPerMinute {
		_, ok, _ := TakeWebhookGuess("10.0.0.1")
		require.True(t, ok)
	}
	now = now.Add(15 * time.Second)
	_, ok, wait := TakeWebhookGuess("10.0.0.1")
	assert.False(t, ok)
	assert.Equal(t, 45*time.Second, wait)
	late, ok, _ := TakeWebhookGuess("10.0.0.2")
	assert.True(t, ok, "per address")

	for range webhookCallsPerMinute {
		ok, _ := TakeWebhookCall(7)
		require.True(t, ok)
	}
	ok, _ = TakeWebhookCall(7)
	assert.False(t, ok)
	ok, _ = TakeWebhookCall(8)
	assert.True(t, ok, "per trigger")

	now = now.Add(45 * time.Second)
	_, ok, _ = TakeWebhookGuess("10.0.0.2")
	assert.True(t, ok, "a new minute")
	late.Right()
	assert.Equal(t, 1, webhookGuesses.counts["10.0.0.2"], "a guess from the last minute isn't given back in this one")
	ok, _ = TakeWebhookCall(7)
	assert.False(t, ok, "the calls' minute began at their first call")
	now = now.Add(15 * time.Second)
	ok, _ = TakeWebhookCall(7)
	assert.True(t, ok)
}
