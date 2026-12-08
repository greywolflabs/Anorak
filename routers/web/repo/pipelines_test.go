// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/url"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/pipeline"

	"github.com/stretchr/testify/assert"
)

func TestParsePipelineTriggerForm(t *testing.T) {
	opts, errs := parsePipelineTriggerForm(url.Values{
		"name":                        {" build "},
		"ci_repo":                     {"7"},
		"ci_ref_type":                 {"newest_tag"},
		"ci_ref":                      {" v* "},
		"pipelines":                   {" ci/build.yaml "},
		"enabled":                     {"on"},
		"version":                     {"4"},
		"events":                      {"release", "push", "pull_request"},
		"push.branches":               {" main ", "", "release/**"},
		"push.tags":                   {""},
		"push.cron":                   {"ignored, push has no cron"},
		"schedule.cron":               {"ignored, schedule is not selected"},
		"pull_request.activity_types": {"opened"},
		"params.env":                  {"prod"},
		"params.debug":                {"false", "true"},
		"params.dry_run":              {"false"},
		"params.note":                 {""},
		"params.":                     {"no name"},
	})
	assert.Equal(t, "build", opts.Name)
	assert.EqualValues(t, 7, opts.CIRepoID)
	assert.Equal(t, anorak_model.CIRefNewestTag, opts.CIRefType)
	assert.Equal(t, "v*", opts.CIRef)
	assert.Equal(t, "ci/build.yaml", opts.Pipelines)
	assert.True(t, opts.Enabled)
	assert.EqualValues(t, 4, opts.Version, "the version the form was opened at")
	assert.Equal(t, map[string]any{"env": "prod", "debug": "true", "dry_run": "false"}, opts.Params, "a checked box overrides its hidden false, empty fields are left out")
	assert.Equal(t, []*anorak_model.EventConfig{
		{Type: "push", Branches: []string{"main", "release/**"}, Cron: []string{"ignored, push has no cron"}},
		{Type: "pull_request", ActivityTypes: []string{"opened"}},
		{Type: "release"},
	}, opts.Events, "registry order, empty rows dropped so an empty list means all")
	assert.Equal(t, pipeline.FieldErrors{{Field: "events[2].activity_types", Message: "select at least one activity type"}}, errs)

	opts, errs = parsePipelineTriggerForm(url.Values{"ci_repo": {"x"}})
	assert.True(t, opts.CIRepoID == 0 && !opts.Enabled && opts.Events == nil && opts.Params == nil)
	assert.Empty(t, errs, "a missing pipeline repo and no events are left to the service")
}

func TestPipelineTriggerFormErrors(t *testing.T) {
	events := []*anorak_model.EventConfig{{Type: "push", Branches: []string{"main", "[bad"}}, {Type: "schedule"}}
	got := pipelineTriggerFormErrors(pipeline.FieldErrors{
		{Field: "ci_ref", Message: "branch nope does not exist"},
		{Field: "ci_repo_id", Message: "select a pipeline repo"},
		{Field: "pipelines", Message: "ci/x.yaml is not in the pipeline repo at this ref"},
		{Field: "name", Message: "another trigger has this name"},
		{Field: "params.env", Message: "is required"},
		{Field: "params.old", Message: "is not a param of this pipeline"},
		{Field: "events[0].branches[1]", Message: "invalid pattern"},
		{Field: "events[0].cron", Message: "is not allowed for push"},
		{Field: "events[1].cron", Message: "at least one cron expression is required"},
		{Field: "events[1].cron[0]", Message: "invalid cron expression"},
		{Field: "events[1].type", Message: "unknown"},
		{Field: "events[5].type", Message: "out of range"},
		{Field: "", Message: "general"},
	}, []pipeline.Param{{Name: "env"}}, events)
	assert.Equal(t, map[string]string{
		"ci_ref":        "branch nope does not exist",
		"ci_repo":       "select a pipeline repo",
		"pipelines":     "ci/x.yaml is not in the pipeline repo at this ref",
		"name":          "another trigger has this name",
		"params.env":    "is required",
		"params":        "old: is not a param of this pipeline",
		"push.branches": `"[bad": invalid pattern`,
		"push":          "cron: is not allowed for push",
		"schedule.cron": "at least one cron expression is required; invalid cron expression",
		"schedule":      "type: unknown",
		"":              "events[5].type: out of range; general",
	}, got)
}

func TestPipelineParamFields(t *testing.T) {
	params := []pipeline.Param{
		{Name: "env", Type: pipeline.ParamChoice, Required: true, HasDefault: true, Default: "dev", Choices: []string{"dev", "prod"}},
		{Name: "debug", Type: pipeline.ParamBoolean, HasDefault: true, Default: "false"},
		{Name: "retries", Type: pipeline.ParamNumber},
		{Name: "note", Type: pipeline.ParamString},
	}
	fields := pipelineParamFields(params, map[string]any{"env": "prod", "debug": true, "retries": 3.0, "gone": "x"})
	values := make([]string, len(fields))
	for i, f := range fields {
		values[i] = f.Value
	}
	assert.Equal(t, []string{"prod", "true", "3", ""}, values, "saved values win over defaults, typed values are shown as text")
	assert.Equal(t, params[0], fields[0].Param)

	fields = pipelineParamFields(params, nil)
	assert.Equal(t, "dev", fields[0].Value)
	assert.Equal(t, "false", fields[1].Value)
}

func TestToolComing(t *testing.T) {
	node := func(tool string) pipeline.Node {
		return pipeline.Node{Kind: pipeline.KindTool, With: []pipeline.Entry{{Key: "tool", Value: pipeline.Value{Kind: pipeline.ValueScalar, Scalar: tool}}}}
	}
	for _, tool := range pipeline.Tools() {
		assert.Equal(t, !tool.Implemented, toolComing(node(tool.Name)), tool.Name)
	}
	assert.False(t, toolComing(node("nope")), "an unknown tool is an error, not a coming one")
	assert.False(t, toolComing(pipeline.Node{Kind: pipeline.KindTool}))
}
