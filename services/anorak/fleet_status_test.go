// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFleetChanges(t *testing.T) {
	gotpl := anorak_model.FleetSpecTemplate{Name: "go", Labels: []string{"go"}, From: "golang:1.27", CPU: 2, Memory: 3 * 1024 * 1024 * 1024, PerJob: true, Count: 2, PolicyHash: "a"}
	recipe := anorak_model.FleetSpecTemplate{Name: "py", Labels: []string{"py"}, From: "python:3", CPU: 2, Count: 1, Source: "s1", PolicyHash: "b"}
	builtRecipe := recipe
	builtRecipe.Recipe, builtRecipe.Image, builtRecipe.PolicyHash = "r", "fleet.anorak.invalid/py@sha256:1", "c"
	spec := func(ts ...anorak_model.FleetSpecTemplate) *anorak_model.FleetSpec {
		return &anorak_model.FleetSpec{Templates: ts}
	}
	with := func(t anorak_model.FleetSpecTemplate, f func(*anorak_model.FleetSpecTemplate)) anorak_model.FleetSpecTemplate {
		f(&t)
		return t
	}
	for _, c := range []struct {
		name          string
		applied, head *anorak_model.FleetSpec
		want          []FleetChange
	}{
		{"nothing changed", spec(gotpl), spec(gotpl), nil},
		{"nothing applied yet", nil, spec(gotpl), []FleetChange{{Template: "go", Kind: FleetChangeAdded, To: 2}}},
		{
			"count only", spec(gotpl), spec(with(gotpl, func(t *anorak_model.FleetSpecTemplate) { t.Count = 5 })),
			[]FleetChange{{Template: "go", Kind: FleetChangeChanged, From: 2, To: 5}},
		},
		{
			"added and removed", spec(gotpl), spec(recipe),
			[]FleetChange{{Template: "py", Kind: FleetChangeAdded, To: 1}, {Template: "go", Kind: FleetChangeRemoved, From: 2}},
		},
		{
			"labels", spec(gotpl), spec(with(gotpl, func(t *anorak_model.FleetSpecTemplate) { t.Labels = []string{"go", "golang"} })),
			[]FleetChange{{Template: "go", Kind: FleetChangeChanged, From: 2, To: 2, Fields: []string{"labels"}, MayReplace: true}},
		},
		{
			"policy repos and a count", spec(gotpl), spec(with(gotpl, func(t *anorak_model.FleetSpecTemplate) { t.Policy.Repos, t.Count = []int64{4}, 3 })),
			[]FleetChange{{Template: "go", Kind: FleetChangeChanged, From: 2, To: 3, Fields: []string{"repos"}, MayReplace: true}},
		},
		{
			"caches", spec(gotpl), spec(with(gotpl, func(t *anorak_model.FleetSpecTemplate) {
				t.Caches = []anorak_model.FleetCache{{Path: "/root/.cache", Volume: "v", Key: "k"}}
			})),
			[]FleetChange{{Template: "go", Kind: FleetChangeChanged, From: 2, To: 2, Fields: []string{"caches"}, MayReplace: true}},
		},
		{"an unchanged recipe beside its built image and its own policy hash", spec(builtRecipe), spec(recipe), nil},
		{
			"a recipe's source", spec(builtRecipe), spec(with(recipe, func(t *anorak_model.FleetSpecTemplate) { t.Source = "s2" })),
			[]FleetChange{{Template: "py", Kind: FleetChangeChanged, From: 1, To: 1, Fields: []string{"image"}, MayReplace: true}},
		},
		{
			"a change with no runners left replaces none", spec(gotpl), spec(with(gotpl, func(t *anorak_model.FleetSpecTemplate) { t.PerJob, t.Count = false, 0 })),
			[]FleetChange{{Template: "go", Kind: FleetChangeChanged, From: 2, To: 0, Fields: []string{"lifetime"}}},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, fleetChanges(c.applied, c.head))
		})
	}
}

// TestFleetHeadImageMissing is a head whose spec is the applied one while an applied image is gone: the spec doesn't
// differ and nothing changes, but the image is missing and Apply is offered, which builds it again.
func TestFleetHeadImageMissing(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	defer test.MockVariableValue(&setting.Packages.Enabled, true)()
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.FleetApply))) })
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	fleet, problems := runnerfleet.Load([]runnerfleet.Entry{
		{Path: runnerfleet.Dir, Kind: runnerfleet.EntryDir},
		{Path: runnerfleet.FleetFile, Kind: runnerfleet.EntryFile, Data: []byte("py: 1\n")},
		{Path: runnerfleet.TemplatesDir, Kind: runnerfleet.EntryDir},
		{Path: runnerfleet.TemplatesDir + "/py.yaml", Kind: runnerfleet.EntryFile, Data: []byte("labels: [py]\nimage: {from: python:3, packages: [git]}\n")},
	})
	require.Empty(t, problems)
	spec, specHash, _, err := FleetSpec(ctx, fleet, nil)
	require.NoError(t, err)
	spec.Templates[0].Image = fleetImageRef("py", "sha256:"+strings.Repeat("a", 64)) // built once, gone from the registry since
	data, err := json.Marshal(spec)
	require.NoError(t, err)
	applied := &anorak_model.FleetApply{RepoID: repo.ID, CommitSHA: "abc", How: anorak_model.FleetHowApply, State: anorak_model.FleetApplyApplied, SpecHash: specHash, Spec: string(data)}
	require.NoError(t, db.Insert(ctx, applied))
	appliedSpec, err := applied.LoadSpec()
	require.NoError(t, err)

	h := &FleetHeadStatus{}
	require.NoError(t, h.compare(ctx, fleet, repo, applied, appliedSpec))
	assert.Equal(t, []any{false, true, false}, []any{h.SpecDiffers, h.Check.ImageMissing, h.Check.Applied}, "spec differs, image missing, applied")
	assert.Empty(t, h.Changes)
	assert.Empty(t, h.Check.Gates, "nothing stops the rebuild")
	out := ToAPIFleetStatus(ctx, &FleetStatus{Head: h}, nil)
	assert.Equal(t, []any{false, true, false}, []any{out.Head.SpecDiffers, out.Head.ImageMissing, out.Head.Applied})
}
