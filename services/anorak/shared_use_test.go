// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUseEventsRoundTrip(t *testing.T) {
	events := []*anorak_model.EventConfig{
		{Type: "push", Branches: []string{"main", "!wip/**"}, Paths: []string{"src/**"}},
		{Type: "pull_request", ActivityTypes: []string{"opened"}, Branches: []string{"main"}},
		{Type: "issues", ActivityTypes: []string{"labeled"}, Labels: []string{"bug"}},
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
