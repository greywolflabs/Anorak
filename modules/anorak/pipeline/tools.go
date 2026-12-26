// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import "slices"

// ToolSpec is one tool of the Anorak tool set, which tool nodes call.
// It acts on the run's code repo only, as the person the node runs as.
type ToolSpec struct {
	Name        string      `json:"name"`
	Title       string      `json:"title"`
	Description string      `json:"description"`
	Write       bool        `json:"write,omitempty"`
	Fields      []ToolField `json:"fields"`
	Outputs     []string    `json:"outputs"`
	Implemented bool        `json:"implemented"`
	PullReviews bool        `json:"-"` // offered only while PullReviewsOn
}

// ToolField is one field of a tool's input. Actions takes only strings in with:, so a list is comma-separated.
type ToolField struct {
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Type        InputType `json:"type"` // string, text, number, boolean, list or choice
	Required    bool      `json:"required,omitempty"`
	Choices     []string  `json:"choices,omitempty"`
	PullReviews bool      `json:"-"` // offered only while PullReviewsOn
}

const runsPR = " (empty: the run's pull request)"

var (
	prNumber    = ToolField{Name: "number", Description: "The pull request's number" + runsPR, Type: InputNumber}
	issueNumber = ToolField{Name: "number", Description: "The issue's number", Type: InputNumber, Required: true}
	prOutputs   = []string{"number", "title", "body", "state", "author", "head", "base", "head_sha", "draft", "merged", "mergeable", "labels", "url"}
)

// MergeStyles are the merge styles merge_pull_request takes, as Gitea names them.
var MergeStyles = []string{"merge", "rebase", "rebase-merge", "squash", "fast-forward-only"}

var tools = []ToolSpec{
	{
		Name: "read_issue", Title: "read issue", Description: "Reads an issue of the run's repository", Implemented: true,
		Fields: []ToolField{issueNumber}, Outputs: []string{"number", "title", "body", "state", "author", "labels", "url"},
	},
	{
		Name: "read_pull_request", Title: "read pull request", Description: "Reads a pull request of the run's repository", Implemented: true,
		Fields: []ToolField{prNumber}, Outputs: prOutputs,
	},
	{
		Name: "read_diff", Title: "read diff", Description: "Reads a pull request's changes: its unified diff, cut at 256 KiB, and the files it changes", Implemented: true,
		Fields:  []ToolField{prNumber, {Name: "base", Description: "A commit of the pull request to diff from (empty: its merge base)", Type: InputString, PullReviews: true}},
		Outputs: []string{"diff", "files", "truncated"},
	},
	{
		Name: "read_pipeline_run", Title: "read pipeline run", Description: "Reads one of the repository's pipeline runs: its status, message and jobs", Implemented: true,
		Fields:  []ToolField{{Name: "run_id", Description: "The run's id", Type: InputNumber, Required: true}},
		Outputs: []string{"id", "status", "event", "ref", "sha", "started_by", "url", "pipeline", "message", "jobs"},
	},
	{
		Name: "comment_on_pull_request", Title: "comment on pull request", Description: "Comments on a pull request", Write: true, Implemented: true,
		Fields: []ToolField{prNumber, {Name: "body", Description: "The comment, in Markdown", Type: InputText, Required: true}}, Outputs: []string{"id", "url"},
	},
	{
		Name: "post_pull_review", Title: "post pull request review", Description: "Posts a review of a pull request, with its findings as comments on the changed lines; it never approves", Write: true, Implemented: true, PullReviews: true,
		Fields: []ToolField{
			prNumber,
			{Name: "verdict", Description: "sign_off or changes_needed", Type: InputChoice, Required: true, Choices: []string{"sign_off", "changes_needed"}},
			{Name: "summary", Description: "The review, in Markdown", Type: InputText, Required: true},
			{Name: "findings", Description: `A JSON array of findings: severity (high, medium or low), text, and optionally file, line, end_line and suggestion (the lines that replace line to end_line)`, Type: InputText},
		}, Outputs: []string{"id", "url"},
	},
	{
		Name: "reply_to_review_comment", Title: "reply to review comment", Description: "Replies in the conversation of a pull request's review comment", Write: true, Implemented: true, PullReviews: true,
		Fields: []ToolField{
			{Name: "comment_id", Description: "The review comment's id", Type: InputNumber, Required: true},
			{Name: "body", Description: "The reply, in Markdown", Type: InputText, Required: true},
		}, Outputs: []string{"id", "url"},
	},
	{
		Name: "comment_on_issue", Title: "comment on issue", Description: "Comments on an issue", Write: true, Implemented: true,
		Fields: []ToolField{issueNumber, {Name: "body", Description: "The comment, in Markdown", Type: InputText, Required: true}}, Outputs: []string{"id", "url"},
	},
	{
		Name: "merge_pull_request", Title: "merge pull request", Description: "Merges a pull request at the head it has when the node checks it, if its branch protection allows", Write: true, Implemented: true,
		Fields: []ToolField{
			prNumber,
			{Name: "style", Description: "How to merge (empty: the repository's default)", Type: InputChoice, Choices: MergeStyles},
			{Name: "message", Description: "The merge commit's message (empty: Gitea's)", Type: InputText},
		}, Outputs: []string{"merged", "sha"},
	},
	{
		Name: "add_label", Implemented: true, Title: "add label", Description: "Adds labels to an issue or pull request", Write: true,
		Fields:  []ToolField{{Name: "number", Description: "The issue's or pull request's number", Type: InputNumber, Required: true}, {Name: "labels", Description: "Label names", Type: InputList, Required: true}},
		Outputs: []string{"labels"},
	},
	{
		Name: "open_issue", Implemented: true, Title: "open issue", Description: "Opens an issue", Write: true,
		Fields:  []ToolField{{Name: "title", Type: InputString, Required: true}, {Name: "body", Type: InputText}, {Name: "labels", Description: "Label names", Type: InputList}},
		Outputs: []string{"number", "url"},
	},
	{
		Name: "open_pull_request", Implemented: true, Title: "open pull request", Description: "Opens a pull request between two branches of the run's repository", Write: true,
		Fields: []ToolField{
			{Name: "head", Description: "The branch with the changes", Type: InputString, Required: true},
			{Name: "base", Description: "The branch to merge into (empty: the default branch)", Type: InputString},
			{Name: "title", Type: InputString, Required: true},
			{Name: "body", Type: InputText},
			{Name: "draft", Type: InputBoolean},
		}, Outputs: []string{"number", "url"},
	},
	{
		Name: "push", Implemented: true, Title: "push", Description: "Moves a branch to a commit already in the repository, fast-forward only", Write: true,
		Fields: []ToolField{
			{Name: "branch", Type: InputString, Required: true},
			{Name: "sha", Description: "The commit", Type: InputString, Required: true},
			{Name: "create", Description: "Creates the branch when it doesn't exist", Type: InputBoolean},
		}, Outputs: []string{"branch", "sha", "previous_sha"},
	},
}

// PullReviewsOn reports setting.AnorakAgents.PullReviews, which this package can't import: the setting package sets it.
var PullReviewsOn = func() bool { return false }

// Tools returns a fresh copy of the tool set, in the picker's order, without what pull request reviews add while
// they are off.
func Tools() []ToolSpec {
	hide := !PullReviewsOn()
	out := make([]ToolSpec, 0, len(tools))
	for _, t := range tools {
		if hide && t.PullReviews {
			continue
		}
		t.Fields = slices.Clone(t.Fields)
		if hide {
			t.Fields = slices.DeleteFunc(t.Fields, func(f ToolField) bool { return f.PullReviews })
		}
		t.Outputs = slices.Clone(t.Outputs)
		out = append(out, t)
	}
	return out
}

// ToolNames are the tool set's names, the tool node's choices.
func ToolNames() []string {
	var names []string
	for _, t := range Tools() {
		names = append(names, t.Name)
	}
	return names
}

// LookupTool returns the named tool.
func LookupTool(name string) (ToolSpec, bool) {
	for _, t := range Tools() {
		if t.Name == name {
			return t, true
		}
	}
	return ToolSpec{}, false
}

// Field returns the named field.
func (t ToolSpec) Field(name string) (ToolField, bool) {
	i := slices.IndexFunc(t.Fields, func(f ToolField) bool { return f.Name == name })
	if i < 0 {
		return ToolField{}, false
	}
	return t.Fields[i], true
}

// CheckToolField checks a field's value as written in with:, "" when it's fine or comes from an expression.
func CheckToolField(f ToolField, s string) string {
	return checkInput(InputSpec{Name: f.Name, Type: f.Type, Choices: f.Choices}, Value{Kind: ValueScalar, Scalar: s})
}
