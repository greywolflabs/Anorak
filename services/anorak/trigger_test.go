// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strconv"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTriggerStageLine: a trigger saved with several files keeps them while its other fields change, and its line
// changes only to one pipeline file.
func TestTriggerStageLine(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ciRepo, codeRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}), unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
	require.NoError(t, anorak_model.MarkPipelineRepo(t.Context(), ciRepo))
	by := TriggerChangeBy{Doer: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})}
	stages := [][]string{{"build.yaml"}, {"test.yaml", "lint.yaml"}}
	tr := &anorak_model.Trigger{
		OwnerID: 2, RepoID: codeRepo.ID, Name: "old", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "master",
		Stages: stages, Params: map[string]any{"env": "prod"}, Events: []*anorak_model.EventConfig{{Type: "push"}}, Enabled: true, CreatedBy: 2,
	}
	require.NoError(t, anorak_model.InsertTrigger(t.Context(), tr))
	assert.True(t, tr.HasStageLine())

	opts := TriggerOptionsOf(tr)
	opts.Name, opts.Enabled = "renamed", false
	updated, err := UpdateTrigger(t.Context(), codeRepo, by, tr.ID, opts)
	require.NoError(t, err)
	assert.Equal(t, "renamed", updated.Name)
	assert.Equal(t, stages, updated.Stages)
	assert.Equal(t, map[string]any{"env": "prod"}, updated.Params)

	refused := func(change func(*TriggerOptions), field, msg string) {
		opts := TriggerOptionsOf(updated)
		change(&opts)
		_, err := UpdateTrigger(t.Context(), codeRepo, by, tr.ID, opts)
		var errs pipeline.FieldErrors
		require.ErrorAs(t, err, &errs)
		assert.Equal(t, pipeline.FieldErrors{{Field: field, Message: msg}}, errs)
	}
	refused(func(o *TriggerOptions) { o.Pipelines = "build.yaml test.yaml" }, "pipelines", errOnePipelineFile)
	refused(func(o *TriggerOptions) { o.Pipelines = "[build.yaml] [test.yaml lint.yaml]" }, "pipelines", errOnePipelineFile)
	refused(func(o *TriggerOptions) { o.CIRef = "nope" }, "ci_ref", "a pipeline follows production, a version or a tag, not a branch")
	refused(func(o *TriggerOptions) { o.CIRepoID = codeRepo.ID }, "ci_repo_id", "select a pipeline repo")
}

func TestTriggerService(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	repo := func(id int64) *repo_model.Repository {
		return unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: id})
	}
	ciRepo, codeRepo := repo(1), repo(2) // user2/repo1 has README.md on master and tag v1.1
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	by := TriggerChangeBy{Doer: doer}
	require.NoError(t, anorak_model.MarkPipelineRepo(t.Context(), ciRepo))
	require.NoError(t, anorak_model.MarkPipelineRepo(t.Context(), repo(3))) // org3
	require.NoError(t, anorak_model.InsertTrigger(t.Context(), &anorak_model.Trigger{OwnerID: 2, RepoID: codeRepo.ID, Name: "taken", CreatedBy: 2}))
	push := []*anorak_model.EventConfig{{Type: "push"}}
	opts := func(change func(*TriggerOptions)) TriggerOptions {
		o := TriggerOptions{Name: "build", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "master", Pipelines: "build.yaml", Events: push}
		change(&o)
		return o
	}

	tests := []struct {
		name  string
		opts  TriggerOptions
		field string
		msg   string
	}{
		{"bad name", opts(func(o *TriggerOptions) { o.Name = "a b" }), "name", "must be 1 to 64"},
		{"duplicate name", opts(func(o *TriggerOptions) { o.Name = "taken" }), "name", "another trigger"},
		{"missing pipeline repo", opts(func(o *TriggerOptions) { o.CIRepoID = 99999 }), "ci_repo_id", "select a pipeline repo"},
		{"other owner's pipeline repo", opts(func(o *TriggerOptions) { o.CIRepoID = 3 }), "ci_repo_id", "select a pipeline repo"},
		{"repo not marked as pipeline repo", opts(func(o *TriggerOptions) { o.CIRepoID = codeRepo.ID }), "ci_repo_id", "select a pipeline repo"},
		{"bad ref type", opts(func(o *TriggerOptions) { o.CIRefType = "sha" }), "ci_ref_type", "select production, a version, a tag or the newest tag"},
		{"missing tag ref", opts(func(o *TriggerOptions) { o.CIRefType, o.CIRef = anorak_model.CIRefTag, "" }), "ci_ref", "is required"},
		{"another branch", opts(func(o *TriggerOptions) { o.CIRef = "nope" }), "ci_ref", "a pipeline follows production, a version or a tag, not a branch"},
		{"a version that isn't a commit", opts(func(o *TriggerOptions) { o.CIRefType, o.CIRef = anorak_model.CIRefVersion, "master" }), "ci_ref", "is not a commit"},
		{"a version gone", opts(func(o *TriggerOptions) { o.CIRefType, o.CIRef = anorak_model.CIRefVersion, strings.Repeat("0", 40) }), "ci_ref", "version 0000000000 no longer exists"},
		{"missing tag", opts(func(o *TriggerOptions) { o.CIRefType, o.CIRef = anorak_model.CIRefTag, "v9" }), "ci_ref", "tag v9 does not exist"},
		{"no newest tag", opts(func(o *TriggerOptions) { o.CIRefType, o.CIRef = anorak_model.CIRefNewestTag, "release-*" }), "ci_ref", "no release tag matches"},
		{"bad pipelines line", opts(func(o *TriggerOptions) { o.Pipelines = "[a.yaml" }), "pipelines", "missing ]"},
		{"not a yaml file", opts(func(o *TriggerOptions) { o.Pipelines = "README.md" }), "pipelines", "not a .yaml"},
		{"file missing at the ref", opts(func(o *TriggerOptions) { o.Pipelines = "" }), "pipelines", "main.yaml is not in the pipeline repo"},
		{"no events", opts(func(o *TriggerOptions) { o.Events, o.Pipelines = nil, "README.md" }), "events", "at least one event"},
		{"several files", opts(func(o *TriggerOptions) { o.Pipelines = "build.yaml test.yaml" }), "pipelines", errOnePipelineFile},
		{"a group", opts(func(o *TriggerOptions) { o.Pipelines = "[build.yaml]" }), "pipelines", errOnePipelineFile},
		{"a workflow folder file", opts(func(o *TriggerOptions) { o.Pipelines = ".gitea/workflows/ci.yaml" }), "pipelines", errOnePipelineFile},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := CreateTrigger(t.Context(), codeRepo, by, tt.opts)
			var errs pipeline.FieldErrors
			require.ErrorAs(t, err, &errs)
			require.NotEmpty(t, errs)
			assert.Equal(t, tt.field, errs[0].Field, "%v", errs)
			assert.Contains(t, errs[0].Message, tt.msg)
		})
	}
	unittest.AssertCount(t, &anorak_model.Trigger{RepoID: codeRepo.ID}, 1)

	t.Run("resolve CI ref", func(t *testing.T) {
		gitRepo, err := git.OpenRepository(t.Context(), ciRepo)
		require.NoError(t, err)
		defer gitRepo.Close()
		master, err := gitRepo.GetBranchCommitID(t.Context(), "master")
		require.NoError(t, err)
		tag, err := gitRepo.GetTagCommitID(t.Context(), "v1.1")
		require.NoError(t, err)

		for refType, want := range map[anorak_model.CIRefType][2]string{
			anorak_model.CIRefBranch:    {"master", master},
			anorak_model.CIRefTag:       {"v1.1", tag},
			anorak_model.CIRefNewestTag: {"v*", tag},
		} {
			got, err := ResolveCIRef(t.Context(), ciRepo, refType, want[0])
			require.NoError(t, err, refType)
			assert.Equal(t, want[1], got, refType)
		}
		got, err := ResolveCIRef(t.Context(), ciRepo, anorak_model.CIRefBranch, "")
		require.NoError(t, err)
		assert.Equal(t, master, got, "an empty branch is the pipeline repo's default branch")
		_, err = ResolveCIRef(t.Context(), ciRepo, anorak_model.CIRefTag, "")
		assert.ErrorContains(t, err, "is required")
		_, err = ResolveCIRef(t.Context(), ciRepo, anorak_model.CIRefBranch, "nope")
		assert.ErrorContains(t, err, "branch nope does not exist")
	})

	t.Run("enable, list and delete", func(t *testing.T) {
		defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()
		ctx := audit.WithDoer(t.Context(), doer)
		list, err := ListTriggers(ctx, codeRepo)
		require.NoError(t, err)
		require.Len(t, list, 1)
		id := list[0].ID
		require.NoError(t, SetTriggerEnabled(ctx, codeRepo, by, id, true))
		require.NoError(t, SetTriggerEnabled(ctx, codeRepo, by, id, true)) // no change, so not recorded
		require.ErrorIs(t, SetTriggerEnabled(ctx, ciRepo, by, id, false), util.ErrNotExist)
		require.ErrorIs(t, DeleteTrigger(ctx, ciRepo, by, id), util.ErrNotExist)
		require.NoError(t, DeleteTrigger(ctx, codeRepo, by, id))
		unittest.AssertCount(t, &anorak_model.Trigger{RepoID: codeRepo.ID}, 0)

		events := auditEvents(t, codeRepo.ID)
		require.Len(t, events, 2)
		assert.Equal(t, audit_model.RepositoryAnorakTriggerEnable, events[0].Action)
		assert.Equal(t, "Enabled Anorak trigger taken in repository user2/repo2.", events[0].Message)
		assert.Equal(t, doer.ID, events[0].ActorID)
		assert.Equal(t, audit_model.RepositoryAnorakTriggerDelete, events[1].Action)
		assert.Contains(t, events[1].Metadata, `"trigger_id":`+strconv.FormatInt(id, 10))
	})

	t.Run("an update records only what changed", func(t *testing.T) {
		defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()
		tr := &anorak_model.Trigger{ID: 7, Name: "build"}
		before := map[string]string{"name": "build", "pipelines": "build.yaml", "enabled": "true"}
		recordTriggerUpdate(t.Context(), by, ciRepo, tr, triggerChanges(before, before))
		recordTriggerUpdate(t.Context(), by, ciRepo, tr, triggerChanges(before, map[string]string{"name": "build", "pipelines": "build.yaml [test.yaml lint.yaml]", "enabled": "true"}))
		events := auditEvents(t, ciRepo.ID)
		require.Len(t, events, 1, "a save that changed nothing is not recorded")
		assert.Equal(t, `Changed Anorak trigger build in repository user2/repo1: pipelines "build.yaml" → "build.yaml [test.yaml lint.yaml]".`, events[0].Message)
		assert.Contains(t, events[0].Metadata, `"before":{"pipelines":"build.yaml"}`)
		assert.NotContains(t, events[0].Metadata, `"enabled"`)
	})

	t.Run("history", func(t *testing.T) {
		tr := &anorak_model.Trigger{OwnerID: 2, RepoID: codeRepo.ID, Name: "history", Enabled: true, CreatedBy: 2}
		require.NoError(t, anorak_model.InsertTrigger(t.Context(), tr))
		viaTask := TriggerChangeBy{Doer: doer, AgentTask: 7}
		require.NoError(t, SetTriggerEnabled(t.Context(), codeRepo, by, tr.ID, false))
		require.NoError(t, SetTriggerEnabled(t.Context(), codeRepo, viaTask, tr.ID, false)) // no change, so no row
		require.NoError(t, SetTriggerEnabled(t.Context(), codeRepo, viaTask, tr.ID, true))

		rows, err := db.Find[anorak_model.TriggerHistory](t.Context(), anorak_model.FindTriggerHistoryOptions{RepoID: codeRepo.ID, TriggerID: tr.ID})
		require.NoError(t, err)
		require.Len(t, rows, 2)
		assert.Equal(t, anorak_model.TriggerHistoryEnable, rows[0].Action, "newest first")
		assert.Equal(t, int64(7), rows[0].AgentTask)
		assert.Equal(t, anorak_model.TriggerHistoryDisable, rows[1].Action)
		assert.Equal(t, doer.ID, rows[1].DoerID)
		assert.Equal(t, tr.OwnerID, rows[1].OwnerID)
		assert.Zero(t, rows[1].AgentTask)
		assert.Equal(t, []anorak_model.TriggerFieldChange{{Field: "enabled", Before: "true", After: "false"}}, rows[1].Changes)

		require.NoError(t, DeleteTrigger(t.Context(), codeRepo, by, tr.ID))
		unittest.AssertCount(t, &anorak_model.TriggerHistory{TriggerID: tr.ID}, 0)
	})

	t.Run("next scheduled run", func(t *testing.T) {
		tr := &anorak_model.Trigger{OwnerID: 2, RepoID: codeRepo.ID, Name: "nightly", Events: []*anorak_model.EventConfig{{Type: "schedule", Cron: []string{"0 3 * * *"}}}, Enabled: true, CreatedBy: 2}
		require.NoError(t, anorak_model.InsertTrigger(t.Context(), tr))
		next := func() timeutil.TimeStamp {
			return unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: tr.ID}).ScheduleNextUnix
		}
		require.NoError(t, BackfillScheduleNext(t.Context()))
		assert.Greater(t, next(), timeutil.TimeStampNow(), "saved before the column")
		require.NoError(t, SetTriggerEnabled(t.Context(), codeRepo, by, tr.ID, false))
		assert.Zero(t, next())
		require.NoError(t, SetTriggerEnabled(t.Context(), codeRepo, by, tr.ID, true))
		assert.Greater(t, next(), timeutil.TimeStampNow())
		require.NoError(t, DeleteTrigger(t.Context(), codeRepo, by, tr.ID))
	})
}

func auditEvents(t *testing.T, repoID int64) []*audit_model.Event {
	events, _, err := audit_model.FindEvents(t.Context(), &audit_model.EventSearchOptions{
		ScopeType: audit_model.ScopeRepository, ScopeID: repoID, ActionPrefix: "repository:anorak", Sort: audit_model.SortTimestampAsc,
	})
	require.NoError(t, err)
	return events
}
