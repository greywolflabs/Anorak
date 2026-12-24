// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUseEventsRoundTrip(t *testing.T) {
	events := []*anorak_model.EventConfig{
		{Type: "push", Branches: []string{"main", "!wip/**"}, Paths: []string{"src/**"}},
		{Type: "pull_request", ActivityTypes: []string{"opened"}, Branches: []string{"main"}, If: "!github.event.pull_request.draft"},
		{Type: "issues", ActivityTypes: []string{"labeled"}, Labels: []string{"bug"}, Inputs: []string{"title=${{ github.event.issue.title }}: new", "dry=true"}},
		{Type: "issue_comment", ActivityTypes: []string{"created", "edited", "deleted"}, If: "github.event.command.name == '/deploy'", Inputs: []string{"env=${{ github.event.command.args }}"}},
		{Type: "schedule", Cron: []string{"0 2 * * *"}},
		{Type: "workflow_dispatch"},
		{Type: "drive", DriveKinds: []string{"doc"}, Paths: []string{"handbook/**"}},
	}
	require.Empty(t, normalizeEvents(events))
	content, err := UseOnContent(events)
	require.NoError(t, err)
	back, problems := UseEventsOf(content)
	assert.Empty(t, problems)
	want, _ := json.Marshal(events)
	got, _ := json.Marshal(back)
	assert.True(t, sameEvents(events, back), "each event and filter reads back as stored:\n%s\n%s", want, got)
	assert.True(t, UseEventsEditable(&anorak_model.Trigger{Events: events}))

	twice := []*anorak_model.EventConfig{{Type: "push", Branches: []string{"main"}}, {Type: "push", Branches: []string{"dev"}}}
	assert.False(t, UseEventsEditable(&anorak_model.Trigger{Events: twice}), "on: has each event once")
}

func TestOnEditsEventValues(t *testing.T) {
	content, err := UseOnContent([]*anorak_model.EventConfig{{Type: "issue_comment", ActivityTypes: []string{"created"}}})
	require.NoError(t, err)
	edit := func(op OnEditOp) *anorak_model.EventConfig {
		t.Helper()
		op.Event = "issue_comment"
		content, err = ApplyOnEditsTo(pipeline.PipelineOn, content, []OnEditOp{op})
		require.NoError(t, err)
		events, problems := UseEventsOf(content)
		require.Empty(t, problems)
		return events[0]
	}
	assert.Equal(t, "!github.event.is_pull", edit(OnEditOp{Op: "set_if", Rows: []pipeline.EventCondRow{{Field: "on_pull", Op: pipeline.CondIs, Value: "false"}}}).If)
	assert.Equal(t, []string{"env=${{ github.event.command.args }}"}, edit(OnEditOp{Op: "set_setting", Name: "env", Value: "${{ github.event.command.args }}"}).Inputs)
	assert.Equal(t, "github.actor == 'a' || github.event.is_pull", edit(OnEditOp{Op: "set_if", Value: "github.actor == 'a' || github.event.is_pull"}).If)
	assert.Empty(t, edit(OnEditOp{Op: "set_setting", Name: "env"}).Inputs)
	assert.Empty(t, edit(OnEditOp{Op: "set_if"}).If)

	twice := []*anorak_model.EventConfig{{Type: "push"}, {Type: "issue_comment", If: "github.event.is_pull"}, {Type: "issue_comment", Inputs: []string{"#a=1"}}}
	view, err := UseOnView(twice)
	require.NoError(t, err)
	require.Len(t, view.Events, 3, "an event stored twice shows twice")
	assert.Equal(t, "github.event.is_pull", view.Events[1].If)
	assert.Equal(t, []pipeline.OnSetting{{Name: "#a", Value: "1"}}, view.Events[2].Settings)

	_, err = ApplyOnEdits([]byte("on:\n  push:\njobs: {}\n"), []OnEditOp{{Op: "set_if", Event: "push", Value: "true"}})
	require.ErrorContains(t, err, "only a pipeline file")
}
