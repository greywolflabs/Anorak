// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const onJobs = "jobs:\n  build:\n    runs-on: x\n    steps:\n      - run: make\n"

func TestReadOn(t *testing.T) {
	v := ReadOn([]byte(`name: ci
on:
  push:
    branches: [main]
    tags: v*
  pull_request:
    branches-ignore: [docs/**]
    branches: [x]
  workflow_dispatch:
    inputs:
      env:
        type: choice
        options: [staging, prod]
        default: staging
        required: true
      odd:
        type: string
        deprecationMessage: no
  schedule:
    - cron: '0 3 * * *'
  workflow_call:
  watch:
` + onJobs))
	require.Empty(t, v.Locked)
	require.Len(t, v.Events, 4)
	assert.Equal(t, []string{"push", "pull_request", "workflow_dispatch", "schedule"}, []string{v.Events[0].Name, v.Events[1].Name, v.Events[2].Name, v.Events[3].Name})
	assert.Equal(t, map[string][]string{"branches": {"main"}, "tags": {"v*"}}, v.Events[0].Fields)
	assert.Equal(t, []string{"branches"}, v.Events[1].Locked, "branches beside branches-ignore")
	assert.Equal(t, []OnInput{{Name: "env", Type: "choice", Options: []string{"staging", "prod"}, Default: "staging", Required: true}, {Name: "odd", Type: "string", Locked: true}}, v.Events[2].Inputs)
	assert.Equal(t, []string{"0 3 * * *"}, v.Events[3].Fields["cron"])
	assert.Equal(t, []string{"pull_request.branches-ignore", "workflow_call", "watch"}, v.Kept)
	assert.True(t, strings.HasPrefix(v.Text, "on:\n  push:"))
	assert.NotContains(t, v.Text, "jobs:")

	assert.Equal(t, []OnEvent{{Name: "push"}, {Name: "pull_request"}}, ReadOn([]byte("on: [push, pull_request]\n"+onJobs)).Events)
	review := ReadOn([]byte("on:\n  pull_request_review:\n    types: [submitted]\n" + onJobs))
	assert.Equal(t, []OnEvent{{Name: "pull_request_review", Fields: map[string][]string{"types": {"submitted"}}}}, review.Events)
	assert.Empty(t, review.Kept)
	comment := ReadOn([]byte("on:\n  issue_comment:\n    types: [created, edited]\n" + onJobs))
	assert.Equal(t, []OnEvent{{Name: "issue_comment", Fields: map[string][]string{"types": {"created", "edited"}}}}, comment.Events)
	assert.Empty(t, comment.Kept)
	refs := ReadOn([]byte("on:\n  delete:\n    branches: [preview/**]\n  create:\n    tags: [v*]\n" + onJobs))
	assert.Equal(t, []OnEvent{{Name: "create", Fields: map[string][]string{"tags": {"v*"}}}, {Name: "delete", Fields: map[string][]string{"branches": {"preview/**"}}}}, refs.Events)
	assert.Empty(t, refs.Kept)
	assert.Equal(t, []string{"branches"}, ReadOn([]byte("on:\n  pull_request:\n    branches-ignore: [x]\n" + onJobs)).Events[0].Locked, "the -ignore twin alone locks its field")
	assert.Equal(t, []string{"workflow_call"}, ReadOn([]byte("on: workflow_call\n"+onJobs)).Kept)
	assert.NotEmpty(t, ReadOn([]byte("x: &a [push]\non: *a\n"+onJobs)).Locked)
}

func TestOnEdits(t *testing.T) {
	out, err := AddOnEvent([]byte("on: push\n"+onJobs), "pull_request")
	require.NoError(t, err)
	assert.Equal(t, "on:\n  push:\n  pull_request:\n"+onJobs, string(out), "a name becomes a mapping")

	out, err = AddOnEvent([]byte("name: x\n"+onJobs), "workflow_dispatch")
	require.NoError(t, err)
	assert.Equal(t, "name: x\non:\n  workflow_dispatch:\n"+onJobs, string(out), "on: goes before jobs:")

	src := "on:\n  # build on main\n  push:\n    paths: [src/**] # only code\n  workflow_call:\n" + onJobs
	out, err = SetOnField([]byte(src), "push", "branches", []string{"main", "release/*"})
	require.NoError(t, err)
	assert.Contains(t, string(out), "# build on main")
	assert.Contains(t, string(out), "# only code")
	v := ReadOn(out)
	assert.Equal(t, map[string][]string{"branches": {"main", "release/*"}, "paths": {"src/**"}}, v.Events[0].Fields)
	assert.Equal(t, []string{"workflow_call"}, v.Kept, "what the page doesn't edit stays")

	out, err = SetOnField(out, "push", "paths", nil)
	require.NoError(t, err)
	assert.NotContains(t, string(out), "paths")

	out, err = SetOnField([]byte("on:\n  push:\n"+onJobs), "push", "tags", []string{"v*"})
	require.NoError(t, err)
	assert.Equal(t, map[string][]string{"tags": {"v*"}}, ReadOn(out).Events[0].Fields)
	out, err = SetOnField(out, "push", "tags", nil)
	require.NoError(t, err)
	assert.Equal(t, []OnEvent{{Name: "push"}}, ReadOn(out).Events, "the event stays, empty")

	_, err = SetOnField([]byte("on:\n  pull_request:\n    branches-ignore: [x]\n"+onJobs), "pull_request", "branches", []string{"main"})
	assert.ErrorContains(t, err, "branches-ignore")

	out, err = SetOnField([]byte("on: push\n"+onJobs), "schedule", "cron", []string{"0 4 * * 1"})
	require.NoError(t, err)
	assert.Equal(t, []string{"0 4 * * 1"}, ReadOn(out).Events[1].Fields["cron"])
	_, err = SetOnField(out, "schedule", "cron", []string{"every night"})
	assert.ErrorContains(t, err, "five fields")
	commentedCron := []byte("on:\n  schedule:\n    - cron: '0 3 * * *' # nightly\n" + onJobs)
	assert.Equal(t, []string{"cron"}, ReadOn(commentedCron).Events[0].Locked)
	_, err = SetOnField(commentedCron, "schedule", "cron", []string{"0 4 * * *"})
	assert.ErrorContains(t, err, "comments")

	_, err = RemoveOnEvent([]byte("on:\n  push:\n"+onJobs), "push")
	assert.ErrorContains(t, err, "needs an event")
	out, err = RemoveOnEvent([]byte("on: [push, release]\n"+onJobs), "release")
	require.NoError(t, err)
	assert.Equal(t, []OnEvent{{Name: "push"}}, ReadOn(out).Events)
}

func TestOnInputs(t *testing.T) {
	out, err := SetOnInput([]byte("on: push\n"+onJobs), OnInput{Name: "env", Type: "choice", Options: []string{"staging", "prod"}, Default: "staging", Required: true})
	require.NoError(t, err)
	v := ReadOn(out)
	require.Len(t, v.Events, 2)
	assert.Equal(t, []OnInput{{Name: "env", Type: "choice", Options: []string{"staging", "prod"}, Default: "staging", Required: true}}, v.Events[1].Inputs)

	out, err = SetOnInput(out, OnInput{Name: "dry", Type: "boolean", Default: "false"})
	require.NoError(t, err)
	out, err = SetOnInput(out, OnInput{Name: "env", Type: "string", Description: "Where to"})
	require.NoError(t, err)
	inputs := ReadOn(out).Events[1].Inputs
	assert.Equal(t, []OnInput{{Name: "env", Type: "string", Description: "Where to"}, {Name: "dry", Type: "boolean", Default: "false"}}, inputs, "rewritten in its place")

	_, err = SetOnInput(out, OnInput{Name: "c", Type: "choice"})
	assert.ErrorContains(t, err, "needs options")
	_, err = SetOnInput(out, OnInput{Name: "1x"})
	assert.ErrorContains(t, err, "isn't an input name")

	_, err = AddOnInput(out, OnInput{Name: "env", Type: "string"})
	assert.ErrorContains(t, err, "already exists", "adding never overwrites")
	_, err = SetOnInput([]byte("on:\n  workflow_dispatch:\n    inputs:\n      odd:\n        type: string\n        deprecationMessage: no\n"+onJobs), OnInput{Name: "odd", Type: "number"})
	assert.ErrorContains(t, err, "can't edit", "a locked input stays as written")

	commented := "on:\n  workflow_dispatch:\n    inputs:\n      env: # where it goes\n        # staging first\n        type: string\n        default: staging # the safe one\n" + onJobs
	kept, err := SetOnInput([]byte(commented), OnInput{Name: "env", Type: "string", Default: "prod", Description: "Where"})
	require.NoError(t, err)
	for _, c := range []string{"# where it goes", "# staging first"} {
		assert.Contains(t, string(kept), c)
	}
	assert.Equal(t, []OnInput{{Name: "env", Type: "string", Default: "prod", Description: "Where"}}, ReadOn(kept).Events[0].Inputs)

	empty, err := SetOnInput([]byte("on:\n  workflow_dispatch:\n    inputs:\n      # notify them\n      who: # a person\n"+onJobs), OnInput{Name: "who", Type: "string", Description: "Who"})
	require.NoError(t, err)
	assert.Contains(t, string(empty), "      # notify them\n      who: # a person\n        description: Who\n")
	assert.Equal(t, []OnInput{{Name: "who", Type: "string", Description: "Who"}}, ReadOn(empty).Events[0].Inputs, "an empty input becomes a mapping")
	falseKept, err := SetOnInput([]byte("on:\n  workflow_dispatch:\n    inputs:\n      x:\n        type: string\n        required: false # explicit\n"+onJobs), OnInput{Name: "x", Type: "string", Default: "y"})
	require.NoError(t, err)
	assert.Contains(t, string(falseKept), "required: false # explicit")

	out, err = RemoveOnInput(out, "env")
	require.NoError(t, err)
	out, err = RemoveOnInput(out, "dry")
	require.NoError(t, err)
	assert.Equal(t, "on:\n  push:\n  workflow_dispatch:\n"+onJobs, string(out), "the last input takes inputs: along")
}

func TestPipelineOnEdits(t *testing.T) {
	content := []byte("name: build\non:\n  workflow_call:\n" + onJobs)
	var err error
	content, err = PipelineOn.SetField(content, "pull_request", "labels", []string{"deploy"})
	require.NoError(t, err)
	content, err = PipelineOn.SetField(content, "drive", "media_types", []string{"text/*"})
	require.NoError(t, err)
	v := PipelineOn.Read(content)
	require.Len(t, v.Events, 2)
	assert.Equal(t, "pull_request", v.Events[0].Name)
	assert.Equal(t, []string{"deploy"}, v.Events[0].Fields["labels"])
	assert.Equal(t, []string{"text/*"}, v.Events[1].Fields["media_types"])
	assert.Equal(t, []string{"workflow_call"}, v.Kept, "kept as written")
	w := WorkflowOn.Read(content)
	require.Len(t, w.Events, 1)
	assert.Contains(t, w.Kept, "drive", "a workflow's on: has no drive event")
	assert.Contains(t, w.Kept, "pull_request.labels")

	_, err = WorkflowOn.SetField(content, "pull_request", "labels", []string{"x"})
	require.Error(t, err, "a workflow's on: has no labels")

	one := []byte("name: build\non:\n  push:\n" + onJobs)
	out, err := PipelineOn.RemoveEvent(one, "push")
	require.NoError(t, err)
	assert.Equal(t, "name: build\non:\n  workflow_dispatch:\n"+onJobs, string(out), "a pipeline file's last event leaves ▶ Run now")
	v = PipelineOn.Read(out)
	assert.Equal(t, []any{0, 0, true}, []any{len(v.Events), len(v.Kept), v.ByHand}, "workflow_dispatch is neither shown nor kept")
	out, err = PipelineOn.AddEvent([]byte("name: build\n"+onJobs), "workflow_dispatch")
	require.NoError(t, err)
	assert.True(t, PipelineOn.Read(out).ByHand, "an event-less file can be given ▶ Run now")
	_, err = WorkflowOn.RemoveEvent(one, "push")
	require.Error(t, err, "a workflow keeps one")
	assert.Len(t, WorkflowOn.Read(out).Events, 1, "a workflow's Run by hand stays as on GitHub")
}

func TestSetAnorakBlock(t *testing.T) {
	content := []byte("name: build\non:\n  push:\n" + onJobs)
	out, err := SetAnorakBlock(content, AnorakBlock{Status: "ci", CancelOlder: true, RunsHere: true})
	require.NoError(t, err)
	assert.Contains(t, string(out), "on:\n  push:\nanorak:\n  status: ci\n  cancel-older: true\n  runs-here: true\njobs:")
	assert.True(t, RunsHereOf(out))
	out, err = SetAnorakBlock(out, AnorakBlock{CancelOlder: true})
	require.NoError(t, err)
	assert.Contains(t, string(out), "anorak:\n  cancel-older: true\njobs:")
	assert.False(t, RunsHereOf(out))
	out, err = SetAnorakBlock(out, AnorakBlock{})
	require.NoError(t, err)
	assert.Equal(t, string(content), string(out), "a block left with nothing goes")
	out, err = SetAnorakBlock(content, AnorakBlock{})
	require.NoError(t, err)
	assert.Equal(t, string(content), string(out))
}

func TestEventCondRows(t *testing.T) {
	const cond = "github.event.sender_can_write && !github.event.sender_is_admin && github.event.command.name == '/it''s && x' && " +
		"github.event.comment.user.login != 'bot' && contains(github.event.issue.labels.*.name, 'a, b') && !github.event.is_pull"
	rows, ok := EventCondRows("issue_comment", "${{ "+cond+" }}")
	require.True(t, ok)
	assert.Equal(t, []EventCondRow{
		{"who", CondCan, "write"},
		{"who", CondCannot, "admin"},
		{"command", CondIs, "/it's && x"},
		{"commenter", CondIsNot, "bot"},
		{"labels", CondContains, "a, b"},
		{"on_pull", CondIs, "false"},
	}, rows)
	text, err := EventCondText("issue_comment", rows)
	require.NoError(t, err)
	assert.Equal(t, cond, text)

	for _, raw := range []string{"github.event.is_pull || github.event.sender_can_write", "github.event.is_pull == 'x'", "github.event.other == 'x'", "startsWith(github.actor, 'a')", "true"} {
		_, ok := EventCondRows("issue_comment", raw)
		assert.False(t, ok, raw)
	}
	for _, r := range []EventCondRow{{"who", CondIs, "write"}, {"who", CondCan, "x"}, {"labels", CondIs, "a"}, {"on_pull", CondIs, "maybe"}, {"draft", CondIs, "true"}, {}} {
		_, err := EventCondText("issue_comment", []EventCondRow{r})
		assert.Error(t, err, "%v", r)
	}

	content := []byte("on:\n  issue_comment:\n    if: ${{ !github.event.is_pull }}\n    inputs:\n      env: ${{ github.event.command.args }}\n  issues:\n    if: failure()\n    inputs: [a]\n  workflow_call:\n    inputs:\n      env:\n        type: string\n        default: dev\n" + onJobs)
	v := PipelineOn.Read(content)
	require.Len(t, v.Events, 2)
	assert.Equal(t, []any{"failure()", true}, []any{v.Events[0].If, v.Events[0].IfRaw})
	assert.Equal(t, []EventCondRow{{"on_pull", CondIs, "false"}}, v.Events[1].IfRows)
	assert.Equal(t, []OnSetting{{"env", "${{ github.event.command.args }}"}}, v.Events[1].Settings)
	assert.ElementsMatch(t, []string{"issues.inputs", "workflow_call"}, v.Kept)
	require.Len(t, v.Params, 1)
	assert.Equal(t, "dev", v.Params[0].Default)
	assert.Contains(t, WorkflowOn.Read(content).Kept, "issue_comment.if", "a workflow has no such condition")
}
