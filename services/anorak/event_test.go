// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"os"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEventRegistry(t *testing.T) {
	content, err := os.ReadFile("../../options/locale/locale_en-US.json")
	require.NoError(t, err)
	var locale map[string]string
	require.NoError(t, json.Unmarshal(content, &locale))

	var names, active []string
	for _, et := range EventTypes() {
		names = append(names, et.Name)
		if et.Active {
			active = append(active, et.Name)
		}
		assert.Same(t, et, GetEventType(et.Name))
		assert.Contains(t, locale, et.DisplayName)
		assert.Contains(t, locale, et.Description)
		for _, def := range et.DefaultActivityTypes {
			assert.Contains(t, et.ActivityTypes, def)
			assert.False(t, et.ActivityTypeNotActive(def), "%s defaults to %s, which does not run", et.Name, def)
		}
		for _, a := range et.ActiveActivityTypes {
			assert.Contains(t, et.ActivityTypes, a)
		}
	}
	assert.Equal(t, []string{"push", "pull_request", "pull_request_review", "create", "delete", "workflow_dispatch", "schedule", "release", "registry_package", "drive", "issues", "issue_comment", "workflow_run", "before_publishing", "repository_dispatch"}, names)
	assert.Equal(t, []string{"push", "pull_request", "pull_request_review", "create", "delete", "workflow_dispatch", "schedule", "release", "registry_package", "drive", "issues", "issue_comment", "workflow_run", "before_publishing", "repository_dispatch"}, active)
	assert.Nil(t, GetEventType("watch"))
}

func TestNormalizeEvents(t *testing.T) {
	type ev = anorak_model.EventConfig
	valid := []*ev{
		{Type: "push"},
		{Type: "push", Branches: []string{"main", "release/**", "!release/old"}, Tags: []string{"v*"}, Paths: []string{"src/**"}},
		{Type: "pull_request", ActivityTypes: []string{"reopened"}, Branches: []string{"main"}},
		{Type: "pull_request", ActivityTypes: []string{"closed", "unlabeled"}, Labels: []string{"deploy-preview"}},
		{Type: "workflow_dispatch"},
		{Type: "schedule", Cron: []string{"0 0 * * *", "@daily"}},
		{Type: "release", ActivityTypes: []string{"published"}},
		{Type: "pull_request_review", ReviewStates: []string{"approved", "commented"}, Branches: []string{"main"}},
		{Type: "registry_package", PackageTypes: []string{"container", "npm"}, PackageNames: []string{"acme/**", "!acme/test"}, PackageVersions: []string{"v1.*"}},
		{Type: "drive", DriveKinds: []string{"artifact"}, Paths: []string{"specs/**", "**.pdf"}, MediaTypes: []string{"image/*", "!image/svg+xml"}},
		{Type: "issues"},
		{Type: "issues", ActivityTypes: []string{"opened", "labeled"}, Labels: []string{"triage"}},
		{Type: "issue_comment", Commands: []string{"/deploy *", "/run {e2e,unit}"}},
		{Type: "workflow_run", Triggers: []string{"build", "user2/repo2/release"}},
		{Type: "workflow_run", Triggers: []string{"build"}, Results: []string{"failure", "cancelled"}},
		{Type: "repository_dispatch"},
		{Type: "repository_dispatch", EventTypes: []string{"deploy", "uptime-kuma.down"}, Branches: []string{"release/*"}},
	}
	require.Empty(t, normalizeEvents(valid))
	assert.Equal(t, []string{"success"}, valid[13].Results, "a chain runs after a success unless asked")
	assert.Equal(t, []string{"failure", "cancelled"}, valid[14].Results)
	assert.Equal(t, []string{"created"}, valid[12].ActivityTypes)
	assert.Equal(t, []string{"uploaded", "changed"}, valid[9].ActivityTypes)
	assert.Equal(t, []string{"opened"}, valid[10].ActivityTypes)
	assert.Equal(t, []string{"submitted"}, valid[7].ActivityTypes)
	assert.Equal(t, []string{"published"}, valid[8].ActivityTypes)
	assert.Nil(t, valid[0].Branches, "an empty filter stays empty, meaning all")
	assert.Equal(t, []string{"reopened"}, valid[2].ActivityTypes)

	defaults := []struct {
		types, want []string
	}{
		{nil, []string{"published"}},
		{[]string{"edited"}, []string{"edited"}},
	}
	for _, tt := range defaults {
		events := []*ev{{Type: "release", ActivityTypes: tt.types}}
		require.Empty(t, normalizeEvents(events))
		assert.Equal(t, tt.want, events[0].ActivityTypes, "release %v", tt.types)
	}

	pr := []*ev{{Type: "pull_request"}, {Type: "pull_request"}}
	require.Empty(t, normalizeEvents(pr), "the same type may appear more than once")
	assert.Equal(t, []string{"opened", "synchronize", "reopened"}, pr[0].ActivityTypes)

	invalid := []struct {
		name   string
		events []*ev
		field  string
		msg    string
	}{
		{"no events", nil, "events", "at least one event"},
		{"unknown type", []*ev{{Type: "watch"}}, "events[0].type", `unknown event type "watch"`},
		{"activity types on push", []*ev{{Type: "push", ActivityTypes: []string{"opened"}}}, "events[0].activity_types", "not allowed for push"},
		{"filters on workflow_dispatch", []*ev{{Type: "workflow_dispatch", Branches: []string{"main"}}}, "events[0].branches", "not allowed"},
		{"tags on pull_request", []*ev{{Type: "pull_request", Tags: []string{"v*"}}}, "events[0].tags", "not allowed"},
		{"branches on release", []*ev{{Type: "release", Branches: []string{"main"}}}, "events[0].branches", "not allowed"},
		{"cron on push", []*ev{{Type: "push", Cron: []string{"@daily"}}}, "events[0].cron", "not allowed"},
		{"paths on delete", []*ev{{Type: "delete", Paths: []string{"src/**"}}}, "events[0].paths", "not allowed for delete"},
		{"activity types on create", []*ev{{Type: "create", ActivityTypes: []string{"opened"}}}, "events[0].activity_types", "not allowed for create"},
		{"review states on pull_request", []*ev{{Type: "pull_request", ReviewStates: []string{"approved"}}}, "events[0].review_states", "not allowed for pull_request"},
		{"unknown review state", []*ev{{Type: "pull_request_review", ReviewStates: []string{"approved", "dismissed"}}}, "events[0].review_states[1]", `unknown review state "dismissed"`},
		{"bad pattern", []*ev{{Type: "push"}, {Type: "push", Paths: []string{"ok/**", "src/["}}}, "events[1].paths[1]", "invalid pattern"},
		{"empty pattern", []*ev{{Type: "push", Branches: []string{""}}}, "events[0].branches[0]", "pattern is empty"},
		{"unsupported activity type", []*ev{{Type: "pull_request", ActivityTypes: []string{"ready_for_review"}}}, "events[0].activity_types[0]", `unsupported activity type "ready_for_review"`},
		{"labels on push", []*ev{{Type: "push", Labels: []string{"bug"}}}, "events[0].labels", "not allowed for push"},
		{"empty label", []*ev{{Type: "pull_request", ActivityTypes: []string{"labeled"}, Labels: []string{" "}}}, "events[0].labels[0]", "label name is empty"},
		{"labels without labeled", []*ev{{Type: "pull_request", Labels: []string{"deploy-preview"}}}, "events[0].labels", "only filters the labeled and unlabeled activity types"},
		{"issue labels without labeled", []*ev{{Type: "issues", Labels: []string{"triage"}}}, "events[0].labels", "only filters the labeled and unlabeled activity types"},
		{"paths on issues", []*ev{{Type: "issues", Paths: []string{"src/**"}}}, "events[0].paths", "not allowed for issues"},
		{"package names on push", []*ev{{Type: "push", PackageNames: []string{"app"}}}, "events[0].package_names", "not allowed for push"},
		{"unknown package type", []*ev{{Type: "registry_package", PackageTypes: []string{"container", "docker"}}}, "events[0].package_types[1]", `unknown package type "docker", one of alpine,`},
		{"bad version pattern", []*ev{{Type: "registry_package", PackageVersions: []string{"v1.["}}}, "events[0].package_versions[0]", "invalid pattern"},
		{"unknown drive kind", []*ev{{Type: "drive", DriveKinds: []string{"doc", "wiki"}}}, "events[0].drive_kinds[1]", `unknown kind "wiki", one of doc, artifact`},
		{"bad media type pattern", []*ev{{Type: "drive", MediaTypes: []string{"image/["}}}, "events[0].media_types[0]", "invalid pattern"},
		{"media types on push", []*ev{{Type: "push", MediaTypes: []string{"image/*"}}}, "events[0].media_types", "not allowed for push"},
		{"commands on push", []*ev{{Type: "push", Commands: []string{"/deploy"}}}, "events[0].commands", "not allowed for push"},
		{"empty command", []*ev{{Type: "issue_comment", Commands: []string{"/deploy", " "}}}, "events[0].commands[1]", "command is empty"},
		{"bad command pattern", []*ev{{Type: "issue_comment", Commands: []string{"/run ["}}}, "events[0].commands[0]", "invalid pattern"},
		{"workflow_run without triggers", []*ev{{Type: "workflow_run"}}, "events[0].triggers", "pick at least one trigger"},
		{"bad trigger entry", []*ev{{Type: "workflow_run", Triggers: []string{"build", "user2/build"}}}, "events[0].triggers[1]", `"user2/build" is not a trigger name or owner/repo/name`},
		{"bad trigger name", []*ev{{Type: "workflow_run", Triggers: []string{"user2/repo1/-x"}}}, "events[0].triggers[0]", `"-x" is not a trigger name`},
		{"unknown result", []*ev{{Type: "workflow_run", Triggers: []string{"build"}, Results: []string{"skipped"}}}, "events[0].results[0]", `unknown result "skipped", one of success, failure, cancelled`},
		{"triggers on push", []*ev{{Type: "push", Triggers: []string{"build"}}}, "events[0].triggers", "not allowed for push"},
		{"event type with a space", []*ev{{Type: "repository_dispatch", EventTypes: []string{"deploy", "go live"}}}, "events[0].event_types[1]", `"go live" is not an event type`},
		{"event types on push", []*ev{{Type: "push", EventTypes: []string{"deploy"}}}, "events[0].event_types", "not allowed for push"},
		{"tags on a webhook", []*ev{{Type: "repository_dispatch", Tags: []string{"v*"}}}, "events[0].tags", "not allowed for repository_dispatch"},
		{"bad cron", []*ev{{Type: "schedule", Cron: []string{"61 * * * *"}}}, "events[0].cron[0]", "invalid cron expression"},
		{"schedule without cron", []*ev{{Type: "schedule"}}, "events[0].cron", "at least one cron expression"},
		{"cron that never runs", []*ev{{Type: "schedule", Cron: []string{"0 0 30 2 *"}}}, "events[0].cron[0]", "never runs"},
		{"cron too often", []*ev{{Type: "schedule", Cron: []string{"@daily", "*/2 * * * *"}}}, "events[0].cron", "more often than every 5 minutes"},
		{"crons of two schedules too close", []*ev{{Type: "schedule", Cron: []string{"0 3 * * *"}}, {Type: "schedule", Cron: []string{"2 3 * * *"}}}, "events[1].cron", "more often than every 5 minutes"},
	}
	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			errs := normalizeEvents(tt.events)
			require.Len(t, errs, 1, "%v", errs)
			assert.Equal(t, tt.field, errs[0].Field)
			assert.Contains(t, errs[0].Message, tt.msg)
		})
	}
}

func TestEventsFromOn(t *testing.T) {
	type ev = anorak_model.EventConfig
	prDefault := []string{"opened", "reopened", "synchronize"}
	cases := []struct {
		name   string
		on     string
		events []*ev
		notes  []string // each note contains its entry
	}{
		{"no on", "", nil, nil},
		{"scalar", "on: push", []*ev{{Type: "push"}}, nil},
		{"list in registry order", "on: [release, pull_request, push, push]", []*ev{
			{Type: "push"}, {Type: "pull_request", ActivityTypes: prDefault}, {Type: "release", ActivityTypes: []string{"published", "edited", "deleted", "prereleased", "released"}},
		}, []string{"push (listed twice"}},
		{"filters as is", "on:\n  push:\n    branches: [main]\n    tags: v*\n    paths: [src/**]", []*ev{
			{Type: "push", Branches: []string{"main"}, Tags: []string{"v*"}, Paths: []string{"src/**"}},
		}, nil},
		{"tags only", "on:\n  push:\n    tags: [v*]", []*ev{{Type: "push", Tags: []string{"v*"}}}, nil},
		{"empty branches keeps tags out", "on:\n  push:\n    branches: []", []*ev{{Type: "push", Branches: []string{"**"}}}, nil},
		{"ignore alone", "on:\n  push:\n    branches-ignore: [a, b]\n    paths-ignore: [docs/**]", []*ev{
			{Type: "push", Branches: []string{"**", "!a", "!b"}, Paths: []string{"**", "!docs/**"}},
		}, nil},
		{"include and ignore", "on:\n  pull_request:\n    branches: [main, release/*]\n    branches-ignore: [release/old]", []*ev{
			{Type: "pull_request", ActivityTypes: prDefault, Branches: []string{"main", "release/*", "!release/old"}},
		}, nil},
		{"some pull request types", "on:\n  pull_request:\n    types: [labeled, synchronize, ready_for_review, opened, closed]", []*ev{
			{Type: "pull_request", ActivityTypes: []string{"opened", "closed", "synchronize", "labeled"}},
		}, []string{"pull_request types ready_for_review"}},
		{"no pull request type left", "on:\n  pull_request:\n    types: [ready_for_review]\n  workflow_dispatch:", []*ev{{Type: "workflow_dispatch"}}, []string{"pull_request (types ready_for_review"}},
		{"release types", "on:\n  release:\n    types: [released, updated, deleted, created, prereleased]", []*ev{{Type: "release", ActivityTypes: []string{"edited", "deleted", "prereleased", "released"}}}, []string{"release types created"}},
		{"registry_package types", "on:\n  registry_package:\n    types: [updated, published]", []*ev{{Type: "registry_package", ActivityTypes: []string{"published"}}}, []string{"registry_package types updated"}},
		{"registry_package without types", "on: registry_package", []*ev{{Type: "registry_package", ActivityTypes: []string{"published", "deleted"}}}, nil},
		{"issues types", "on:\n  issues:\n    types: [labeled, deleted, opened]", []*ev{{Type: "issues", ActivityTypes: []string{"opened", "labeled"}}}, []string{"issues types deleted"}},
		{"issues without types", "on: issues", []*ev{{Type: "issues", ActivityTypes: []string{
			"opened", "edited", "closed", "reopened", "assigned", "unassigned", "labeled", "unlabeled", "milestoned", "demilestoned",
		}}}, nil},
		{"issue_comment types", "on:\n  issue_comment:\n    types: [deleted, created]", []*ev{{Type: "issue_comment", ActivityTypes: []string{"created", "deleted"}}}, nil},
		{"issue_comment without types", "on: issue_comment", []*ev{{Type: "issue_comment", ActivityTypes: []string{"created", "edited", "deleted"}}}, nil},
		{"no release type left", "on:\n  release:\n    types: [unpublished]", nil, []string{"release (types unpublished"}},
		{"review without types", "on: pull_request_review", []*ev{{Type: "pull_request_review", ActivityTypes: []string{"submitted", "edited", "dismissed"}}}, nil},
		{"review types", "on:\n  pull_request_review:\n    types: [dismissed, submitted]", []*ev{{Type: "pull_request_review", ActivityTypes: []string{"submitted", "dismissed"}}}, nil},
		{"review branches", "on:\n  pull_request_review:\n    branches: [main]\n  push:", []*ev{{Type: "push"}}, []string{"pull_request_review (branches is not supported)"}},
		{"create and delete", "on:\n  delete:\n    branches-ignore: [main]\n  create:\n    tags: [v*]", []*ev{
			{Type: "create", Tags: []string{"v*"}}, {Type: "delete", Branches: []string{"**", "!main"}},
		}, nil},
		{"delete paths", "on:\n  delete:\n    paths: [src/**]\n  create:", []*ev{{Type: "create"}}, []string{"delete (paths is not supported)"}},
		{"schedule and dispatch", "on:\n  schedule:\n    - cron: '0 3 * * 1'\n  workflow_dispatch:\n    inputs:\n      env:\n        type: string", []*ev{
			{Type: "workflow_dispatch"}, {Type: "schedule", Cron: []string{"0 3 * * 1"}},
		}, nil},
		{"mixed supported and unsupported", "on:\n  watch:\n    types: [started]\n  push:\n  pull_request_target:\n  workflow_call:", []*ev{{Type: "push"}}, []string{
			"watch (not a pipeline event)", "pull_request_target (runs the base branch's file", "workflow_call (only runs from another workflow)",
		}},
		{"drive", "on:\n  drive:\n  push:", []*ev{{Type: "push"}}, []string{"drive (add it on the shared pipeline's card in the repository using it: Actions has no Drive event)"}},
		{"workflow_run", "on:\n  workflow_run:\n    workflows: [Build]\n    types: [completed]\n  push:", []*ev{{Type: "push"}}, []string{"workflow_run (add Pipeline run finished on the shared pipeline's card"}},
		{"repository_dispatch", "on:\n  repository_dispatch:\n    types: [deploy, rollback]\n  push:", []*ev{{Type: "push"}, {Type: "repository_dispatch", EventTypes: []string{"deploy", "rollback"}}}, nil},
		{"repository_dispatch with branches", "on:\n  repository_dispatch:\n    branches: [main]\n  push:", []*ev{{Type: "push"}}, []string{"repository_dispatch (branches is not supported)"}},
		{"workflow_call in a list", "on: [workflow_call, push]", []*ev{{Type: "push"}}, []string{"workflow_call"}},
		{"refused pattern", "on:\n  push:\n    paths: [ok/**, 'src/[']\n  release:", []*ev{{Type: "release", ActivityTypes: []string{"published", "edited", "deleted", "prereleased", "released"}}}, []string{`push (paths "src/[": invalid pattern`}},
		{"refused cron", "on:\n  schedule:\n    - cron: '61 * * * *'\n  push:", []*ev{{Type: "push"}}, []string{"schedule (invalid cron"}},
		{"unsupported filter", "on:\n  push:\n    types: [created]", nil, []string{"push (types is not supported)"}},
		{"value that would widen", "on:\n  push: main", nil, []string{"push (unexpected value)"}},
		{"malformed", "on: [push, {a: b}]", nil, []string{"on: "}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			p, err := pipeline.Parse([]byte(tt.on + "\njobs: {}\n"))
			require.NoError(t, err)
			events, notes := eventsFromOn(&p.On)
			assert.Equal(t, tt.events, events)
			require.Len(t, notes, len(tt.notes), "%q", notes)
			for i, want := range tt.notes {
				assert.Contains(t, notes[i], want)
			}
			if events != nil {
				require.Empty(t, normalizeEvents(events), "what is copied saves as it is")
				assert.Equal(t, tt.events, events)
			}
		})
	}
}

func TestMatchCommand(t *testing.T) {
	for _, tt := range []struct {
		patterns []string
		line     string
		want     bool
	}{
		{nil, "LGTM", true},
		{[]string{"/deploy"}, "/deploy", true},
		{[]string{"/deploy"}, "/deploy staging", true},
		{[]string{"/deploy"}, "/deployx", false},
		{[]string{"/deploy *"}, "/deploy staging", true},
		{[]string{"/deploy *"}, "/deploy eu/west now", true},
		{[]string{"/deploy *"}, "/deploy", false},
		{[]string{"/run e2e"}, "/run e2e", true},
		{[]string{"/run e2e"}, "/run e2e now", false},
		{[]string{"/run e2e", "/test"}, "/test", true},
		{[]string{"/deploy"}, "/Deploy", false},
		{[]string{"/deploy"}, "please /deploy", false},
	} {
		assert.Equal(t, tt.want, MatchCommand(tt.patterns, tt.line), "%v %q", tt.patterns, tt.line)
	}
	assert.Equal(t, "/deploy staging", commentCommand("  /deploy staging \r\nmore lines"))
	name, args := splitCommand("/deploy  eu west")
	assert.Equal(t, "/deploy", name)
	assert.Equal(t, "eu west", args)
}
