// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"bytes"
	"net/url"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakConvertTriggers writes user2/conv's triggers into the pipeline files of its former store, converted at the
// upgrade, once.
func TestAnorakConvertTriggers(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		code, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: "conv", AutoInit: true, Readme: "Default", DefaultBranch: "main"}, true)
		require.NoError(t, err)
		if !code.UnitEnabled(ctx, unit_model.TypeActions) {
			require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: code.ID, Type: unit_model.TypeActions, Config: &repo_model.ActionsConfig{}}))
		}
		legacy := legacyPipelineStore(t, user2, code)
		anorak_service.ConvertOwnStores(ctx)
		store := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: legacy.ID})
		const job = "jobs:\n  build:\n    runs-on: x\n    steps:\n      - run: make\n"
		require.NoError(t, createOrReplaceFileInBranch(user2, store, "a.yaml", "main", "on:\n  workflow_call:\n"+job)) // with events, the sync would make its own start rule first
		require.NoError(t, createOrReplaceFileInBranch(user2, store, "b.yaml", "main", "on:\n  workflow_call:\n    inputs:\n      env:\n        default: dev\n"+job))
		newTrigger := func(name, file string, params map[string]any, events ...*anorak_model.EventConfig) *anorak_model.Trigger {
			tr, err := anorak_service.CreateTrigger(ctx, code, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
				Name: name, CIRepoID: store.ID, CIRefType: anorak_model.CIRefBranch, Pipelines: file, Params: params, Events: events, Enabled: true, CancelOlder: name == "build",
			})
			require.NoError(t, err)
			return tr
		}
		build := newTrigger("build", "a.yaml", nil, &anorak_model.EventConfig{Type: "push", Branches: []string{"main"}},
			&anorak_model.EventConfig{Type: "pull_request", ActivityTypes: []string{"opened", "labeled"}, Labels: []string{"deploy"}})
		second := newTrigger("second", "a.yaml", nil, &anorak_model.EventConfig{Type: "push"})
		prod := newTrigger("prod", "b.yaml", map[string]any{"env": "prod"}, &anorak_model.EventConfig{Type: "push"})
		head := func() string {
			sha, err := anorak_service.ResolveCIRef(ctx, store, anorak_model.CIRefBranch, "")
			require.NoError(t, err)
			return sha
		}
		before := head()

		var out bytes.Buffer
		totals, err := anorak_service.ConvertTriggers(ctx, anorak_service.ConvertTriggersOptions{Repos: []*repo_model.Repository{code}}, &out)
		require.NoError(t, err)
		assert.Equal(t, anorak_service.ConvertTotals{Converted: 1, Left: 2}, *totals)
		assert.Contains(t, out.String(), "user2/conv\tbuild\ta.yaml\tconverted")
		assert.Contains(t, out.String(), "labels: [deploy]")
		assert.Contains(t, out.String(), "second\ta.yaml\tleft as it is: a second trigger on the same file")
		assert.Contains(t, out.String(), "prod\tb.yaml\tleft as it is: its settings differ from the file's defaults")
		assert.Equal(t, before, head(), "a dry run writes nothing")

		out.Reset()
		_, err = anorak_service.ConvertTriggers(ctx, anorak_service.ConvertTriggersOptions{Repos: []*repo_model.Repository{code}, Write: true, Doer: user2}, &out)
		require.NoError(t, err)
		require.NotEqual(t, before, head())
		content, err := anorak_service.ReadPipelineSource(ctx, store, head(), "a.yaml")
		require.NoError(t, err)
		rule := anorak_service.StartRuleOf("a.yaml", content)
		assert.Empty(t, rule.Problems)
		assert.Equal(t, "build", rule.Name)
		assert.True(t, rule.CancelOlder)
		assert.Contains(t, string(content), "workflow_call", "it stays")
		assert.Equal(t, "a.yaml", unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: build.ID}).File)
		assert.Empty(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: second.ID}).File)
		assert.Empty(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: prod.ID}).File)

		out.Reset()
		totals, err = anorak_service.ConvertTriggers(ctx, anorak_service.ConvertTriggersOptions{Repos: []*repo_model.Repository{code}}, &out)
		require.NoError(t, err)
		assert.Zero(t, totals.Converted, "once")
		assert.Contains(t, out.String(), "second\ta.yaml\tleft as it is: a second trigger on the same file", "its file holds build's start rule now")

		_, err = db.GetEngine(ctx).ID(build.ID).Cols("file").Update(&anorak_model.Trigger{}) // as if a run stopped before marking it
		require.NoError(t, err)
		written := head()
		_, err = anorak_service.ConvertTriggers(ctx, anorak_service.ConvertTriggersOptions{Repos: []*repo_model.Repository{code}, Write: true, Doer: user2}, &out)
		require.NoError(t, err)
		assert.Equal(t, written, head(), "a file already saying it isn't committed again")
		assert.Equal(t, "a.yaml", unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: build.ID}).File, "a run again finishes it")

		require.NoError(t, createOrReplaceFileInBranch(user2, store, "d.yaml", "main", "on: push\n"+job))
		_, err = db.GetEngine(ctx).Where("repo_id = ? AND file = ?", code.ID, "d.yaml").Delete(new(anorak_model.Trigger)) // not synced yet
		require.NoError(t, err)
		out.Reset()
		totals, err = anorak_service.ConvertTriggers(ctx, anorak_service.ConvertTriggersOptions{Repos: []*repo_model.Repository{code}}, &out)
		require.NoError(t, err)
		assert.Equal(t, 1, totals.Starting)
		assert.Contains(t, out.String(), "d.yaml\tstarts running once synced")
	})
}
