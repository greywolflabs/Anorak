// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/anorak/runnerfleet"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFleetSuggestion(t *testing.T) {
	const fleet = runnerfleet.FleetFile
	tpl := func(name string) string { return runnerfleet.TemplatesDir + "/" + name + ".yaml" }
	file := func(path, op, content string) ProposalFile {
		return ProposalFile{Path: path, Op: op, Content: []byte(content)}
	}
	old := map[string][]byte{fleet: []byte("go: 2\ndeploy: 1\npython: 1\n")}
	for _, c := range []struct {
		name              string
		files             []ProposalFile
		title, slug, body string
	}{
		{
			"a count",
			[]ProposalFile{file(fleet, "update", "go: 5\ndeploy: 1\npython: 1\n")},
			"ci(runners): set go to 5 runners", "go-5", "Proposed from the Fleet page: changes `runners/fleet.yaml` (go 2 → 5).",
		},
		{
			"one runner",
			[]ProposalFile{file(fleet, "update", "go: 1\ndeploy: 1\npython: 1\n")},
			"ci(runners): set go to 1 runner", "go-1", "Proposed from the Fleet page: changes `runners/fleet.yaml` (go 2 → 1).",
		},
		{
			"a new template with its count",
			[]ProposalFile{file(tpl("maven"), "create", "labels: [maven]\n"), file(fleet, "update", "go: 2\ndeploy: 1\npython: 1\nmaven: 2\n")},
			"ci(runners): add the maven template", "add-maven",
			"Proposed from the Fleet page: changes `runners/fleet.yaml` (maven 0 → 2); adds `runners/templates/maven.yaml`.",
		},
		{
			"a changed template",
			[]ProposalFile{file(tpl("deploy"), "update", "labels: [deploy]\n")},
			"ci(runners): change deploy", "change-deploy", "Proposed from the Fleet page: changes `runners/templates/deploy.yaml`.",
		},
		{
			"a removed template",
			[]ProposalFile{file(tpl("python"), "delete", ""), file(fleet, "update", "go: 2\ndeploy: 1\n")},
			"ci(runners): remove python", "remove-python",
			"Proposed from the Fleet page: changes `runners/fleet.yaml` (python 1 → 0); removes `runners/templates/python.yaml`.",
		},
		{
			"two templates",
			[]ProposalFile{file(tpl("deploy"), "update", "labels: [deploy]\n"), file(fleet, "update", "go: 3\ndeploy: 1\npython: 1\n")},
			"ci(runners): change deploy and go", "deploy-go",
			"Proposed from the Fleet page: changes `runners/fleet.yaml` (go 2 → 3); changes `runners/templates/deploy.yaml`.",
		},
		{
			"four templates",
			[]ProposalFile{file(fleet, "update", "go: 3\ndeploy: 2\npython: 0\nmaven: 1\n")},
			"ci(runners): update 4 templates", "update-4-templates",
			"Proposed from the Fleet page: changes `runners/fleet.yaml` (deploy 1 → 2, go 2 → 3, maven 0 → 1, python 1 → 0).",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			title, slug := fleetSuggestion(c.files, old)
			assert.Equal(t, []string{c.title, c.slug}, []string{title, slug})
			assert.Equal(t, c.body, fleetProposalBody(c.files, old, false))
		})
	}
}

func TestFleetDraftFindings(t *testing.T) {
	entries := []runnerfleet.Entry{
		{Path: runnerfleet.Dir, Kind: runnerfleet.EntryDir},
		{Path: runnerfleet.FleetFile, Kind: runnerfleet.EntryFile, Data: []byte("go: 1\n")},
		{Path: runnerfleet.TemplatesDir, Kind: runnerfleet.EntryDir},
		{Path: runnerfleet.TemplatesDir + "/go.yaml", Kind: runnerfleet.EntryFile, Data: []byte("labels: [go]\nimage: {from: golang:1.27}\n")},
	}
	draft := []ProposalFile{
		{Path: runnerfleet.FleetFile, Op: "update", Content: []byte("go: 33\nmaven: 1\n")},
		{Path: runnerfleet.TemplatesDir + "/maven.yaml", Op: "create", Content: []byte("labels: [maven]\nimage: {from: maven:3}\nlifetime: forever\n")},
	}
	_, problems := runnerfleet.Load(overlayFleetEntries(entries, draft))
	assert.Equal(t, []ProposalFinding{
		{File: "runners/fleet.yaml", Line: 1, Node: "go", Field: "go", Message: "must be a whole number of runners from 0 to 32"},
		{File: "runners/templates/maven.yaml", Line: 3, Node: "maven", Field: "lifetime", Message: "must be per-job or long-lived"},
	}, fleetFindings(problems))

	fleet, problems := runnerfleet.Load(overlayFleetEntries(nil, []ProposalFile{
		{Path: runnerfleet.TemplatesDir + "/go.yaml", Op: "create", Content: []byte("labels: [go]\nimage: {from: golang:1.27}\n")},
		{Path: runnerfleet.FleetFile, Op: "create", Content: []byte("go: 2\n")},
	}))
	require.Empty(t, problems, "a first fleet in a repo without runners/")
	assert.Equal(t, 2, fleet.Total())
	_, problems = runnerfleet.Load(overlayFleetEntries(entries, []ProposalFile{{Path: runnerfleet.TemplatesDir + "/go.yaml", Op: "delete"}}))
	assert.Equal(t, "runners/fleet.yaml:1: go: no template runners/templates/go.yaml", problems.Error())
}

func TestApplyFleetEdits(t *testing.T) {
	res, err := ApplyFleetEdits(runnerfleet.TemplatesDir+"/maven.yaml", nil, []FleetEditOp{
		{Op: "new_template", Fields: &pipeline.RunnerTemplateFields{Labels: []string{"maven"}, From: "maven:3", CPU: "0.5", Memory: "1G", Lifetime: "long-lived"}},
		{Op: "set_list", Field: "image.packages", Values: []string{"git"}},
	})
	require.NoError(t, err)
	assert.Empty(t, res.Problems)
	tpl, errs := runnerfleet.ParseTemplate("maven", []byte(res.Content))
	require.Empty(t, errs)
	assert.Equal(t, []any{0.5, int64(1024 * 1024 * 1024), runnerfleet.LongLived, []string{"git"}}, []any{tpl.CPU, tpl.Memory, tpl.Lifetime, tpl.Image.Packages})

	res, err = ApplyFleetEdits(runnerfleet.FleetFile, []byte("go: 2\n"), []FleetEditOp{{Op: "set_count", Template: "go", Count: 40}})
	require.NoError(t, err)
	assert.Equal(t, "go: 40\n", res.Content)
	assert.Equal(t, []ProposalFinding{{File: "runners/fleet.yaml", Line: 1, Node: "go", Field: "go", Message: "must be a whole number of runners from 0 to 32"}}, res.Problems)

	_, err = ApplyFleetEdits(runnerfleet.FleetFile, nil, []FleetEditOp{{Op: "set_field", Field: "lifetime", Value: "per-job"}})
	require.EqualError(t, err, `"set_field" isn't a change runners/fleet.yaml takes`)
	_, err = ApplyFleetEdits("runners/other.yaml", nil, nil)
	require.EqualError(t, err, "runners/other.yaml isn't runners/fleet.yaml or runners/templates/<name>.yaml")
}

func TestCheckFleetTarget(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	require.NoError(t, anorak_model.MarkPipelineRepo(ctx, repo))
	require.NoError(t, anorak_model.SetFleetRepoID(ctx, 0, repo.ID))
	t.Cleanup(func() { require.NoError(t, anorak_model.UnmarkPipelineRepo(context.Background(), repo.ID)) })
	require.NoError(t, checkFleetTarget(ctx, repo.ID, repo.DefaultBranch))
	require.ErrorIs(t, checkFleetTarget(ctx, repo.ID, "main"), ErrProposalStale, "its default branch changed")
	require.ErrorIs(t, checkFleetTarget(ctx, 2, repo.DefaultBranch), ErrProposalStale, "another fleet repository")
	require.NoError(t, anorak_model.SetFleetRepoID(ctx, 0, 0))
	require.ErrorIs(t, checkFleetTarget(ctx, repo.ID, repo.DefaultBranch), ErrProposalStale, "no fleet repository")
}
