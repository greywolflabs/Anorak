// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"maps"
	"slices"
	"testing"

	"gitea.dev/actionslib/pkg/model"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/actions/jobparser"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"
)

// startRuleFile has every word Actions doesn't know: Anorak's filters, its events and its anorak: block.
const startRuleFile = `name: build
on:
  push:
    branches: [main]
  pull_request:
    types: [opened, synchronize, labeled]
    labels: [deploy-preview]
  pull_request_review:
    review_states: [approved]
    branches: [main]
  registry_package:
    package_types: [container]
    package_names: [app]
  drive:
    paths: ["specs/**"]
    media_types: [text/*]
  issue_comment:
    commands: [/deploy]
  workflow_run:
    triggers: [lint]
    results: [success, failure]
  repository_dispatch:
    types: [deploy]
    branches: ["release/*"]
  workflow_call:
    inputs:
      env:
        default: dev
anorak:
  status: ci
  cancel-older: true
  runs-here: true
jobs:
  test:
    runs-on: linux
    steps:
      - run: echo hi
`

func TestStartRuleOf(t *testing.T) {
	r := StartRuleOf("pipelines/build.yaml", []byte(startRuleFile))
	require.Empty(t, r.Problems)
	assert.Empty(t, r.Notes)
	assert.Equal(t, "ci", r.Name)
	assert.True(t, r.CancelOlder)
	assert.True(t, r.RunsHere)
	assert.Equal(t, []*anorak_model.EventConfig{
		{Type: "push", Branches: []string{"main"}},
		{Type: "pull_request", ActivityTypes: []string{"opened", "synchronize", "labeled"}, Labels: []string{"deploy-preview"}},
		{Type: "pull_request_review", ActivityTypes: []string{"submitted", "edited", "dismissed"}, ReviewStates: []string{"approved"}, Branches: []string{"main"}},
		{Type: "registry_package", ActivityTypes: []string{"published", "deleted"}, PackageTypes: []string{"container"}, PackageNames: []string{"app"}},
		{Type: "drive", ActivityTypes: []string{"uploaded", "changed"}, Paths: []string{"specs/**"}, MediaTypes: []string{"text/*"}},
		{Type: "issue_comment", ActivityTypes: []string{"created", "edited", "deleted"}, Commands: []string{"/deploy"}},
		{Type: "workflow_run", Triggers: []string{"lint"}, Results: []string{"success", "failure"}},
		{Type: "repository_dispatch", EventTypes: []string{"deploy"}, Branches: []string{"release/*"}},
	}, r.Events)
	assert.True(t, UseEventsEditable(&anorak_model.Trigger{Events: r.Events[len(r.Events)-1:]}), "a webhook's event types and branches write back to on: as they are")

	for _, tt := range []struct {
		name, file string
		events     int
		problem    string // "" for none
		note       string
	}{
		{"no on: starts nothing", "jobs: {}\n", 0, "", ""},
		{"workflow_call alone starts nothing", "on:\n  workflow_call:\njobs: {}\n", 0, "", ""},
		{"by hand", "on:\n  workflow_call:\n  workflow_dispatch:\njobs: {}\n", 1, "", ""},
		{"default status is the file's name", "on: push\njobs: {}\n", 1, "", ""},
		{"a typo in a filter blocks", "on:\n  push:\n    branchs: [main]\njobs: {}\n", 0, "branchs is not supported", ""},
		{"a label without its activity type blocks", "on:\n  pull_request:\n    labels: [x]\njobs: {}\n", 1, "labeled and unlabeled", ""},
		{"an event that starts no pipeline is a note", "on:\n  push:\n  pull_request_target:\njobs: {}\n", 1, "", "pull_request_target"},
		{"unknown anorak key", "on: push\nanorak:\n  statuss: x\njobs: {}\n", 1, "anorak.statuss", ""},
		{"runs-here is true or false", "on: push\nanorak:\n  runs-here: yes please\njobs: {}\n", 1, "anorak.runs-here", ""},
		{"bad status", "on: push\nanorak:\n  status: 'a b'\njobs: {}\n", 1, "can't be a status name", ""},
		{"a required setting without a default", "on:\n  push:\n  workflow_call:\n    inputs:\n      env:\n        required: true\njobs: {}\n", 1, "give it a default", ""},
		{"by hand asks for required settings", "on:\n  workflow_call:\n    inputs:\n      env:\n        required: true\n  workflow_dispatch:\njobs: {}\n", 1, "", ""},
		{"a condition and settings", "on:\n  issue_comment:\n    if: github.event.is_pull\n    inputs:\n      env: ${{ github.event.command.args }}\n  workflow_call:\n    inputs:\n      env:\n        required: true\njobs: {}\n", 1, "", ""},
		{"a condition that isn't one", "on:\n  push:\n    if: vars.X\njobs: {}\n", 0, "vars isn't known", ""},
		{"an unknown setting", "on:\n  push:\n    inputs:\n      env: dev\njobs: {}\n", 1, "push.inputs[0]: the pipeline has no setting env", ""},
		{"settings that aren't a mapping", "on:\n  push:\n    inputs: [env]\njobs: {}\n", 0, "must be a mapping", ""},
		{"not YAML", "on: [\n", 0, "isn't valid YAML", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := StartRuleOf("deploy.yml", []byte(tt.file))
			assert.Len(t, r.Events, tt.events)
			if tt.problem == "" {
				assert.Empty(t, r.Problems)
			} else {
				require.Len(t, r.Problems, 1, "%q", r.Problems)
				assert.Contains(t, r.Problems[0], tt.problem)
			}
			if tt.note != "" {
				require.Len(t, r.Notes, 1)
				assert.Contains(t, r.Notes[0], tt.note)
			}
			assert.Equal(t, tt.problem == "", r.HasRow(), "every usable file gets a row, for ▶ Run now")
			assert.Equal(t, tt.problem == "" && slices.ContainsFunc(r.Events, func(e *anorak_model.EventConfig) bool { return e.Type != "workflow_dispatch" }), r.Starts())
			if tt.problem == "" {
				assert.NotEmpty(t, r.RowEvents(), "a file without events gets workflow_dispatch")
			}
		})
	}
	assert.Equal(t, "deploy", StartRuleOf("ci/deploy.yml", []byte("on: push\njobs: {}\n")).Name)
}

// A workflow's own on: has no conditions or settings: Actions says so instead of starting it on everything.
func TestWorkflowOnRefusesEventValues(t *testing.T) {
	const values = "  push:\n    inputs:\n      env: dev\n"
	_, err := jobparser.ValidateWorkflowStatic([]byte("on:\n" + values + "jobs:\n  a:\n    runs-on: x\n    steps: [{run: a}]\n"))
	require.Error(t, err)
	var on yaml.Node
	require.NoError(t, yaml.Unmarshal([]byte(values), &on))
	events, notes := eventsFromOn(on.Content[0])
	assert.Empty(t, events)
	assert.Len(t, notes, 1)

	sws, err := jobparser.Parse([]byte("on:\n" + values + "    if: github.ref_name == 'x'\njobs:\n  a:\n    runs-on: x\n    steps: [{run: a}]\n"))
	require.NoError(t, err, "running a pipeline file takes them")
	require.Len(t, sws, 1)
	payload, err := sws[0].Marshal()
	require.NoError(t, err)
	_, err = model.ReadWorkflow(bytes.NewReader(payload))
	require.NoError(t, err)
}

// Actions never starts a pipeline file, but runs it: the job parser and the runner must take Anorak's words.
func TestStartRuleWordsRun(t *testing.T) {
	_, err := jobparser.ValidateWorkflowStatic([]byte(startRuleFile))
	require.NoError(t, err)
	sws, err := jobparser.Parse([]byte(startRuleFile))
	require.NoError(t, err)
	require.Len(t, sws, 1)
	payload, err := sws[0].Marshal()
	require.NoError(t, err)
	w, err := model.ReadWorkflow(bytes.NewReader(payload))
	require.NoError(t, err, "payload:\n%s", payload)
	assert.Contains(t, w.On(), "drive")
	assert.Contains(t, w.On(), "push")
}

func TestHomeRules(t *testing.T) {
	read := func() map[string]*StartRule {
		return map[string]*StartRule{
			"here.yaml":   StartRuleOf("here.yaml", []byte("on: push\nanorak:\n  runs-here: true\njobs: {}\n")),
			"shared.yaml": StartRuleOf("shared.yaml", []byte("on: push\njobs: {}\n")),
			"broken.yaml": StartRuleOf("broken.yaml", []byte("on: [\n")),
		}
	}
	shared := read()
	homeRules(shared, true, map[string]bool{"broken.yaml": true})
	assert.ElementsMatch(t, []string{"here.yaml", "broken.yaml"}, slices.Collect(maps.Keys(shared)), "a file that can't be read keeps its row's last good rule")
	shared = read()
	homeRules(shared, true, nil)
	assert.ElementsMatch(t, []string{"here.yaml"}, slices.Collect(maps.Keys(shared)))
}
