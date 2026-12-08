// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	webhook_module "gitea.dev/modules/webhook"
	"gitea.dev/services/anorak/builtin"
	issue_service "gitea.dev/services/issue"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadToolFields(t *testing.T) {
	comment, _ := pipeline.LookupTool("comment_on_issue")
	fields, err := readToolFields(comment, map[string]string{"tool": "comment_on_issue", "runs-as": "starter", "number": " 4 ", "body": "hi"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"number": "4", "body": "hi"}, fields)
	fields, err = readToolFields(comment, map[string]string{"number": "4", "body": "  indented\n\nkept\n"})
	require.NoError(t, err)
	assert.Equal(t, "  indented\n\nkept\n", fields["body"], "text keeps its indentation and newlines")

	for want, with := range map[string]map[string]string{
		"body is empty, and comment_on_issue needs it": {"number": "4", "body": " "},
		"repo isn't a field of comment_on_issue":       {"number": "4", "body": "x", "repo": "other/x"},
		"number must be a whole number from 1":         {"number": "1.5", "body": "x"},
	} {
		_, err := readToolFields(comment, with)
		assert.EqualError(t, err, want)
	}
	merge, _ := pipeline.LookupTool("merge_pull_request")
	_, err = readToolFields(merge, map[string]string{"style": "octopus"})
	assert.ErrorContains(t, err, `style "octopus" is not one of`)
}

func TestNodeToolFields(t *testing.T) {
	label, _ := pipeline.LookupTool("add_label")
	fields, err := nodeToolFields(label, json.Value(`{"number":4,"labels":["bug","good first issue"]}`))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"number": "4", "labels": "bug, good first issue"}, fields)
	for input, msg := range map[string]string{
		`{"number":4,"labels":["a,b"]}`:     "labels must be a list of names, none with a comma",
		`{"number":4.5,"labels":["a"]}`:     "number must be a whole number from 1",
		`{"number":"4","labels":["a"]}`:     "number must be a whole number from 1",
		`{"number":4,"labels":["a"],"x":1}`: "x isn't a field of add_label",
		`{"number":4}`:                      "labels is empty, and add_label needs it",
		`[]`:                                "give the fields as a JSON object",
	} {
		_, err := nodeToolFields(label, json.Value(input))
		assert.EqualError(t, err, msg, input)
	}
	push, _ := pipeline.LookupTool("push")
	fields, err = nodeToolFields(push, json.Value(`{"branch":"next","sha":"abc","create":true}`))
	require.NoError(t, err)
	assert.Equal(t, "true", fields["create"])

	var schema struct {
		Properties map[string]map[string]any `json:"properties"`
		Required   []string                  `json:"required"`
	}
	require.NoError(t, json.Unmarshal(toolInputSchema(label), &schema))
	assert.Equal(t, []string{"number", "labels"}, schema.Required)
	assert.Equal(t, "integer", schema.Properties["number"]["type"])
	assert.Equal(t, "array", schema.Properties["labels"]["type"])
	merge, _ := pipeline.LookupTool("merge_pull_request")
	require.NoError(t, json.Unmarshal(toolInputSchema(merge), &schema))
	assert.Len(t, schema.Properties["style"]["enum"], len(pipeline.MergeStyles))
}

func TestRunPullRequest(t *testing.T) {
	pr := &actions_model.ActionRun{Event: webhook_module.HookEventPullRequest, EventPayload: `{"number":7}`}
	assert.EqualValues(t, 7, runPullRequest(pr))
	assert.EqualValues(t, 9, runPullRequest(&actions_model.ActionRun{Event: webhook_module.HookEventPush, EventPayload: "{}", Ref: "refs/pull/9/head"}))
	assert.Zero(t, runPullRequest(&actions_model.ActionRun{Event: webhook_module.HookEventPush, EventPayload: "{}", Ref: "refs/heads/main"}))
}

func TestToolOutputs(t *testing.T) {
	spec, _ := pipeline.LookupTool("read_diff")
	out, err := toolOutputs(spec, map[string]any{"diff": "+a", "files": []string{"a.go", "b.go"}, "truncated": false, "extra": 1})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"diff": "+a", "files": `["a.go","b.go"]`, "truncated": "false"}, out)

	b := &limitedBuffer{max: 4}
	_, _ = b.Write([]byte("ab"))
	_, _ = b.Write([]byte("cé!")) // é is two bytes: the cut lands inside it
	assert.True(t, b.more)
	assert.Equal(t, "abc", cutText(b.Bytes()))
}

// TestToolNodeWriteOnce runs a comment tool node's write again as a retry or a restart would: it reads back what an
// earlier attempt posted, and never posts twice.
func TestToolNodeWriteOnce(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: repo.ID, Index: 1})
	count := func(body string) int {
		comments, err := issues_model.FindComments(ctx, &issues_model.FindCommentsOptions{IssueID: issue.ID, Type: issues_model.CommentTypeComment})
		require.NoError(t, err)
		n := 0
		for _, c := range comments {
			if c.Content == body {
				n++
			}
		}
		return n
	}
	run := func(taskID int64, body string) (builtin.Result, string) {
		var log strings.Builder
		job := &builtin.Job{
			Kind: pipeline.KindTool, Inputs: map[string]string{"tool": "comment_on_issue", "number": "1", "body": body},
			Task: &actions_model.ActionTask{ID: taskID}, Run: &actions_model.ActionRun{RepoID: repo.ID, Repo: repo, Event: webhook_module.HookEventPush, EventPayload: "{}"},
			Log: func(format string, args ...any) { fmt.Fprintf(&log, format+"\n", args...) },
		}
		res, err := toolExecutor{}.Run(t.Context(), job)
		require.NoError(t, err)
		return res, log.String()
	}
	reserve := func(taskID int64) *anorak_model.NodeToolCall { // as the first attempt does, before it writes
		call, err := anorak_model.ReserveNodeToolCall(ctx, &anorak_model.NodeToolCall{ActionsTaskID: taskID, RepoID: repo.ID, ActorID: user2.ID, Tool: "comment_on_issue"})
		require.NoError(t, err)
		return call
	}
	// posted is an attempt that posted its comment and stopped before storing its result
	posted := func(call *anorak_model.NodeToolCall, body string) *issues_model.Comment {
		c, err := postNodeComment(ctx, &toolCall{actor: user2, repo: repo, fields: map[string]string{"body": body}, res: call}, issue)
		require.NoError(t, err)
		return c
	}

	t.Run("CrashAfterTheWrite", func(t *testing.T) {
		mine := posted(reserve(9001), "after")
		res, log := run(9001, "after")
		assert.Equal(t, actions_model.StatusSuccess, res.Status)
		assert.Equal(t, strconv.FormatInt(mine.ID, 10), res.Outputs["id"])
		assert.Contains(t, log, "An earlier attempt already did this")
		assert.Equal(t, 1, count("after"))

		again, _ := run(9001, "after")
		assert.Equal(t, res.Outputs, again.Outputs, "a done call answers what it stored")
		assert.Equal(t, 1, count("after"))
	})

	t.Run("AnIdenticalComment", func(t *testing.T) {
		reserve(9003)
		_, err := issue_service.CreateIssueComment(ctx, user2, repo, issue, "same", nil)
		require.NoError(t, err)
		_, log := run(9003, "same")
		assert.NotContains(t, log, "earlier attempt", "the same text by the same person isn't this call's comment")
		assert.Equal(t, 2, count("same"))
	})

	t.Run("OverlappingCalls", func(t *testing.T) {
		first := reserve(9004)
		reserve(9005)
		firsts := posted(first, "twice")
		theirs, _ := run(9005, "twice") // recovers before the first does
		assert.NotEqual(t, strconv.FormatInt(firsts.ID, 10), theirs.Outputs["id"], "it posts its own")
		mine, log := run(9004, "twice")
		assert.Contains(t, log, "An earlier attempt already did this")
		assert.Equal(t, strconv.FormatInt(firsts.ID, 10), mine.Outputs["id"])
		assert.Equal(t, 2, count("twice"))
	})

	t.Run("DeletedSinceTheCrash", func(t *testing.T) {
		gone := posted(reserve(9006), "deleted")
		require.NoError(t, issues_model.DeleteComment(ctx, gone))
		res, log := run(9006, "deleted")
		assert.Equal(t, actions_model.StatusFailure, res.Status)
		assert.Contains(t, log, "the comment an earlier attempt posted was deleted")
		assert.Zero(t, count("deleted"), "never posted again")
	})

	t.Run("CrashBeforeTheWrite", func(t *testing.T) {
		reserve(9002)
		res, log := run(9002, "before")
		assert.Equal(t, actions_model.StatusSuccess, res.Status)
		assert.NotContains(t, log, "earlier attempt")
		assert.Equal(t, 1, count("before"))
		assert.Contains(t, log, "Runs as user2", "the reservation's person, fixed at the first attempt")
	})
}
