// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"strings"
	"testing"

	"gitea.dev/actionslib/pkg/expreval"
	"gitea.dev/actionslib/pkg/exprparser"
	"gitea.dev/actionslib/pkg/model"
	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"
)

func TestCheckEventValues(t *testing.T) {
	for _, tt := range []struct{ cond, problem string }{
		{"github.event.sender_can_write && github.event.is_pull", ""},
		{"${{ contains(github.event.issue.labels.*.name, 'bug') }}", ""},
		{"gitea['event'].command.args == 'a=b' || startsWith(github.ref_name, 'v')", ""},
		{" ", "is empty"},
		{"github.event.is_pull &&", "nexpected"},
		{"${{ github.event.is_pull", "one expression"},
		{"${{ github.event.is_pull }} && ${{ github.event.sender_can_write }}", "one expression"},
		{"secrets.TOKEN == 'x'", "secrets isn't known"},
		{"github.token != ''", "read one of github.event"},
		{"toJSON(github) != ''", "read one of github.event"},
		{"always()", "always() only works in a job"},
		{"hashFiles('go.sum') != ''", "hashFiles() only works in a job"},
		{"github.actor == '" + strings.Repeat("x", 1000) + "'", "longer than 1000"},
	} {
		err := checkEventCond(tt.cond)
		if tt.problem == "" {
			assert.NoError(t, err, tt.cond)
		} else {
			assert.ErrorContains(t, err, tt.problem, tt.cond)
		}
	}

	name, value, err := ParseEventInput("env = ${{ github.event.action == 'x' }}")
	require.NoError(t, err)
	assert.Equal(t, [2]string{"env", "${{ github.event.action == 'x' }}"}, [2]string{name, value})
	for _, entry := range []string{"env", "=x", "env=", "a b=c", "env=${{ vars.X }}", "env=${{ github.event"} {
		_, _, err := ParseEventInput(entry)
		assert.Error(t, err, entry)
	}

	errs := normalizeEvents([]*anorak_model.EventConfig{
		{Type: "schedule", Cron: []string{"0 2 * * *"}, If: "true"},
		{Type: "push", If: "vars.X", Inputs: []string{"a=1", "a=2"}},
	})
	var fields []string
	for _, e := range errs {
		fields = append(fields, e.Field)
	}
	assert.Equal(t, []string{"events[0].if", "events[1].if", "events[1].inputs"}, fields)
}

func TestCheckEventParams(t *testing.T) {
	params := []pipeline.Param{{Name: "env", Type: pipeline.ParamChoice, Choices: []string{"dev", "prod"}, Required: true}, {Name: "note", Type: pipeline.ParamString}}
	push := &anorak_model.EventConfig{Type: "push", Inputs: []string{"env=dev"}}
	comment := &anorak_model.EventConfig{Type: "issue_comment", Inputs: []string{"env=${{ github.event.command.args }}"}}
	check := func(saved map[string]any, events ...*anorak_model.EventConfig) []string {
		settings, inputs := checkEventParams(params, saved, events)
		out := []string{}
		for _, e := range append(settings, inputs...) {
			out = append(out, e.Field)
		}
		return out
	}
	assert.Empty(t, check(nil, push, comment, &anorak_model.EventConfig{Type: "workflow_dispatch"}), "every event fills the required setting")
	assert.Equal(t, []string{"env"}, check(nil, comment, &anorak_model.EventConfig{Type: "release"}), "a release doesn't")
	assert.Empty(t, check(map[string]any{"env": "prod"}, comment, &anorak_model.EventConfig{Type: "release"}))
	assert.Equal(t, []string{"env"}, check(map[string]any{"env": "stage"}, push), "a wrong saved value stays wrong")
	assert.Equal(t, []string{"env", "events[0].inputs[0]", "events[0].inputs[1]"},
		check(nil, &anorak_model.EventConfig{Type: "push", Inputs: []string{"env=stage", "gone=1"}}, &anorak_model.EventConfig{Type: "release"}))
}

func TestEventValuesStart(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	var got []*RunRequest
	defer test.MockVariableValue(&executeRun, func(_ context.Context, req *RunRequest) { got = append(got, req) })()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	outsider := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 1})
	tr := &anorak_model.Trigger{
		OwnerID: 2, RepoID: repo.ID, Name: "deploy", CIRefType: anorak_model.CIRefBranch, CIRef: "main", Enabled: true, CreatedBy: 1,
		Params: map[string]any{"env": "dev", "note": "saved"},
	}
	require.NoError(t, anorak_model.InsertTrigger(t.Context(), tr))
	comment := func(doer *user_model.User, body string, events ...*anorak_model.EventConfig) *RunRequest {
		t.Helper()
		for _, ev := range events {
			ev.Type, ev.ActivityTypes = "issue_comment", []string{"created"}
		}
		tr.Events, got = events, nil
		require.NoError(t, anorak_model.UpdateTrigger(t.Context(), tr, "events"))
		(&Notifier{}).CreateIssueComment(t.Context(), doer, repo, issue, &issues_model.Comment{ID: 9001, Type: issues_model.CommentTypeComment, IssueID: 1, Content: body}, nil)
		if len(got) == 0 {
			return nil
		}
		require.Len(t, got, 1)
		return got[0]
	}
	type ev = anorak_model.EventConfig
	inputs := []string{"env=${{ github.event.command.args }}", "note=${{ github.event.comment.body }} by ${{ github.actor }}"}

	req := comment(owner, "/deploy prod", &ev{If: "github.event.sender_can_write && github.event.sender_is_admin", Inputs: inputs})
	require.NotNil(t, req)
	assert.Equal(t, map[string]any{"env": "prod", "note": "/deploy prod by user2"}, req.Params)
	assert.Nil(t, comment(outsider, "/deploy prod", &ev{If: "github.event.sender_can_write"}), "a false condition starts nothing")
	req = comment(outsider, "/deploy ${{ secrets.TOKEN }}", &ev{Inputs: inputs})
	require.NotNil(t, req)
	assert.True(t, req.NeedApproval, "a condition or setting never vouches for an outsider")
	assert.Equal(t, "${{ secrets.TOKEN }}", req.Params["env"], "a comment's text is not evaluated")
	assert.Equal(t, "dev", comment(owner, "/deploy", &ev{Inputs: inputs}).Params["env"], "an empty value keeps the saved one")
	stored := unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: tr.ID})
	assert.Equal(t, map[string]any{"env": "dev", "note": "saved"}, stored.Params)

	const broken = "fromJSON(github.event.comment.body)"
	second := &ev{Inputs: []string{"env=second"}}
	assert.Equal(t, "second", comment(owner, "x", &ev{If: "github.event.is_pull"}, second).Params["env"], "the first event whose condition holds")
	req = comment(owner, "x", &ev{If: broken}, second)
	assert.Equal(t, "second", req.Params["env"], "one that can't be read doesn't stop the next")
	assert.NotContains(t, req.Err.Error(), "condition", "only that its pipeline repo is gone")
	assert.Nil(t, comment(owner, "x", &ev{If: "github.event.is_pull"}, &ev{If: "github.event.is_pull"}))

	repoCI := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	start := startOf(t.Context(), repoCI, &RunRequest{Doer: owner, Ref: "refs/heads/master", Payload: func() (*EventPayload, error) {
		return &EventPayload{JSON: `{"comment":{"body":"` + strings.Repeat("x", 40*1024) + `"}}`}, nil
	}}, "issue_comment", []*ev{{If: broken}, {If: "false"}})
	require.NotNil(t, start)
	assert.ErrorContains(t, start.err, "issue_comment: its condition can't be read")
	start = startOf(t.Context(), repoCI, &RunRequest{Doer: owner, Payload: func() (*EventPayload, error) {
		return &EventPayload{JSON: `{"body":"` + strings.Repeat("x", 40*1024) + `"}`}, nil
	}}, "issue_comment", []*ev{{Inputs: []string{"note=${{ github.event.body }}"}}})
	assert.ErrorContains(t, start.err, "setting note: the event's text is too long")
}

func TestPipelineCallerKeepsText(t *testing.T) {
	for _, text := range []string{"${{ secrets.TOKEN }}", "it's ${{ github.ref }} }} 'x' ${{ '\nand more", "${{", "plain 'text'"} {
		out, err := pipelineCaller("deploy.yaml", "issue_comment", map[string]any{"note": text, "count": 3, "dry": true})
		require.NoError(t, err)
		var w struct {
			Jobs map[string]struct {
				With yaml.Node `yaml:"with"`
			} `yaml:"jobs"`
		}
		require.NoError(t, yaml.Unmarshal(out, &w))
		eval := expreval.New(exprparser.NewInterpeter(&exprparser.EvaluationEnvironment{Github: &model.GithubContext{Ref: "evaluated"}}, exprparser.Config{}).Evaluate)
		with := map[string]any{}
		require.NoError(t, model.DecodeEvaluated("with", w.Jobs[pipelineCallerJob].With, eval.EvaluateYamlNode, &with), text)
		assert.Equal(t, map[string]any{"note": text, "count": 3, "dry": true}, with)
	}
}

func TestWithEventFields(t *testing.T) {
	out, err := withEventFields(`{"inputs":{"env":"prod"},"ref":"refs/heads/main","sender":{"login":"a"}}`,
		`{"action":"created","comment":{"id":9007199254740993},"ref":"other","sender":{"login":"b"},"sender_can_write":true}`)
	require.NoError(t, err)
	assert.JSONEq(t, `{"action":"created","comment":{"id":9007199254740993},"inputs":{"env":"prod"},"ref":"refs/heads/main","sender":{"login":"a"},"sender_can_write":true}`, out)
	assert.Contains(t, out, "9007199254740993", "numbers stay exact")
}

// checkEventFields checks that a real payload of event holds everything the Starts on page offers of it.
func checkEventFields(t *testing.T, event, payload string) {
	t.Helper()
	fields := map[string]any{}
	require.NoError(t, json.Unmarshal([]byte(payload), &fields))
	require.NotEmpty(t, pipeline.EventFields(event), event)
	for _, f := range pipeline.EventFields(event) {
		if f.Expr == "" {
			continue // who, which eventPayload adds
		}
		require.NoError(t, checkEventExpr("${{ "+f.Expr+" }}"), f.Expr)
		path, ok := strings.CutPrefix(f.Expr, "github.event.")
		if !ok {
			continue
		}
		var at any = fields
		for key := range strings.SplitSeq(path, ".") {
			if key == "*" {
				assert.IsType(t, []any{}, at, "%s: %s", event, f.Expr)
				break
			}
			key, first := strings.CutSuffix(key, "[0]")
			m, _ := at.(map[string]any)
			next, has := m[key]
			if !assert.True(t, has, "%s has no %s", event, f.Expr) {
				break
			}
			if at = next; first {
				list, _ := next.([]any)
				require.NotEmpty(t, list, f.Expr)
				at = list[0]
			}
		}
	}
}
