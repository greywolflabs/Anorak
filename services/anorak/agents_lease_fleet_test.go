// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strings"
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runnerfleet"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFleetToolView(t *testing.T) {
	goTpl := "# Go builds\nlabels: [go]\nimage:\n  from: golang:1.25\nrepos: [alex/webapp]\nsecrets: [NPM_TOKEN]\n"
	e := &FleetEditor{Repo: "alex/ci", Branch: "main", Commit: "abc", Files: []FleetEditorFile{
		{Path: runnerfleet.FleetFile, FleetEditResult: *fleetFileView("", []byte("go: 2\n"))},
		{Path: runnerfleet.TemplatesDir + "/go.yaml", FleetEditResult: *fleetFileView("go", []byte(goTpl))},
	}}
	job := &actions_model.ActionRunJob{Name: "build", Run: &actions_model.ActionRun{ID: 7, Repo: &repo_model.Repository{OwnerName: "alex", Name: "webapp"}}}
	s := &FleetStatus{
		ContainersOn: true,
		Head:         &FleetHeadStatus{SameCommit: true, Changes: []FleetChange{{Template: "go", Kind: FleetChangeChanged, From: 1, To: 2}}},
		Applied: &FleetAppliedStatus{Apply: &anorak_model.FleetApply{CommitSHA: "abc"}, Templates: []FleetTemplateStatus{{
			FleetSpecTemplate: anorak_model.FleetSpecTemplate{Name: "go", Count: 1}, Ready: 1,
			Runners: []FleetRunnerStatus{{
				Slot: &anorak_model.FleetSlot{}, Runner: &actions_model.ActionRunner{Name: "anorak-fleet-go-0", Version: "v1"},
				Task: &actions_model.ActionTask{Job: job},
			}},
		}}},
	}

	v := fleetToolView(t.Context(), s, e, false, true, "")
	require.Len(t, v.Templates, 1)
	tpl := v.Templates[0]
	assert.Equal(t, agent.RunnerTemplate{
		Name: "go", File: "runners/templates/go.yaml", Labels: []string{"go"}, Image: &agent.RunnerTemplateImage{From: "golang:1.25"},
		Repos: []string{"alex/webapp"}, Secrets: []string{"NPM_TOKEN"}, Count: 2, Content: goTpl,
	}, tpl)
	assert.Equal(t, "go: 2\n", v.FleetFile.Content)
	require.NotNil(t, v.Applied)
	assert.True(t, v.Applied.SameAsHead)
	assert.Equal(t, []agent.RunnerFleetAppliedTemplate{{Name: "go", Count: 1, Ready: 1, Busy: 1}}, v.Applied.Templates, "counts only")
	assert.Equal(t, []agent.RunnerFleetChange{{Template: "go", Kind: "changed", From: 1, To: 2}}, v.Changes)

	admin := fleetToolView(t.Context(), s, e, true, true, "")
	require.Len(t, admin.Applied.Templates[0].Runners, 1)
	r := admin.Applied.Templates[0].Runners[0]
	assert.Equal(t, "anorak-fleet-go-0", r.Name)
	assert.Equal(t, "alex/webapp", r.Job.Repository, "a site administrator's agent sees the job")

	e.Files[1].Content = strings.Repeat("#", maxFleetToolText) // too large together
	big := fleetToolView(t.Context(), s, e, false, true, "")
	assert.Empty(t, big.Templates[0].Content)
	assert.Nil(t, big.FleetFile)
	assert.Contains(t, big.Note, "ask with template")
	one := fleetToolView(t.Context(), s, e, false, true, "go")
	assert.NotEmpty(t, one.Templates[0].Content, "one asked for comes with its text")
	assert.NotNil(t, one.FleetFile)

	closed := fleetToolView(t.Context(), s, e, false, false, "go")
	assert.Empty(t, closed.Templates[0].Content+strings.Join(closed.Templates[0].Repos, "")+strings.Join(closed.Templates[0].Secrets, ""))
	assert.Nil(t, closed.FleetFile)
	assert.Contains(t, closed.Note, "left out")
}

func TestRunnerChangeFiles(t *testing.T) {
	head := []FleetEditorFile{
		{Path: runnerfleet.FleetFile, Blob: "f1", FleetEditResult: FleetEditResult{Content: "# kept\ngo: 2\npython: 1\n"}},
		{Path: runnerfleet.TemplatesDir + "/go.yaml", Blob: "g1", FleetEditResult: FleetEditResult{Content: "labels: [go]\n"}},
		{Path: runnerfleet.TemplatesDir + "/python.yaml", Blob: "p1", FleetEditResult: FleetEditResult{Content: "labels: [python]\n"}},
	}
	text := "labels: [maven]\nimage:\n  from: maven:3-eclipse-temurin-21\n"
	goText := "labels: [go, golang]\n"
	files, err := runnerChangeFiles(&agent.RunnerChange{
		Templates: map[string]*string{"maven": &text, "go": &goText, "python": nil},
		Counts:    map[string]int{"go": 5, "maven": 1},
	}, head)
	require.NoError(t, err)
	assert.Equal(t, []ProposalFile{
		{Path: "runners/templates/go.yaml", Op: "update", Content: []byte(goText), Blob: "g1"},
		{Path: "runners/templates/maven.yaml", Op: "create", Content: []byte(text)},
		{Path: "runners/templates/python.yaml", Op: "delete", Blob: "p1"},
		{Path: "runners/fleet.yaml", Op: "update", Content: []byte("# kept\ngo: 5\nmaven: 1\n"), Blob: "f1"},
	}, files)
	assert.Equal(t, []string{"go 2 → 5", "maven 0 → 1", "python 1 → 0"}, runnerChangeCounts(files, head))

	files, err = runnerChangeFiles(&agent.RunnerChange{Counts: map[string]int{"go": 3}}, head[1:])
	require.NoError(t, err)
	assert.Equal(t, []ProposalFile{{Path: "runners/fleet.yaml", Op: "create", Content: []byte("go: 3\n")}}, files, "a missing fleet.yaml is created")

	for _, c := range []struct {
		in   *agent.RunnerChange
		want string
	}{
		{&agent.RunnerChange{}, "give templates or counts"},
		{&agent.RunnerChange{Templates: map[string]*string{"rust": nil}}, "no template rust"},
		{&agent.RunnerChange{Templates: map[string]*string{"python": nil}, Counts: map[string]int{"python": 1}}, "takes no count"},
		{&agent.RunnerChange{Templates: map[string]*string{"Go": &text}}, "isn't a template name"},
		{&agent.RunnerChange{Counts: map[string]int{"go": 33}}, "0 to 32"},
	} {
		_, err := runnerChangeFiles(c.in, head)
		assert.ErrorContains(t, err, c.want)
	}
}
