// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"bytes"
	"strings"
	"time"
	"unicode/utf8"

	"gitea.dev/modules/json"
)

// LinkedIssue is one of a task's linked issues as a turn's lease carries it (docs/anorak/agents.md, "Linked issues").
// A private one, which some reader of the task can't read, holds only its ID.
type LinkedIssue struct {
	IssueID  int64          `json:"issue_id"`
	Private  bool           `json:"private,omitzero"`
	Repo     string         `json:"repo,omitzero"` // owner/name
	Number   int64          `json:"number,omitzero"`
	Title    string         `json:"title,omitzero"`
	State    string         `json:"state,omitzero"` // open or closed
	Body     string         `json:"body,omitzero"`
	Comments []IssueComment `json:"comments,omitzero"` // the newest, oldest first
	Trimmed  bool           `json:"trimmed,omitzero"`  // body and comments left out for size
}

// IssueComment is a comment of a LinkedIssue.
type IssueComment struct {
	Author  string    `json:"author"`
	Writer  bool      `json:"writer,omitzero"` // the author can write to the issue's repo's code
	Created time.Time `json:"created"`
	Body    string    `json:"body"`
}

// What a lease's linked issues hold at most.
const (
	MaxIssueTitle    = 256
	MaxIssueBody     = 8 * 1024
	MaxIssueComments = 10
	MaxIssueComment  = 2 * 1024
	MaxIssuesBytes   = 64 * 1024 // of LinkedIssuesJSON
	CutMarker        = " […]"
)

// CutText shortens s to at most n bytes on a character's boundary, marked as cut.
func CutText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	n -= len(CutMarker)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:max(n, 0)] + CutMarker
}

// LinkedIssuesJSON is the issues as the engine gets them: JSON with < escaped, so no text can close the block.
func LinkedIssuesJSON(issues []LinkedIssue) ([]byte, error) {
	raw, err := json.Marshal(issues)
	if err != nil {
		return nil, err
	}
	return bytes.ReplaceAll(raw, []byte("<"), []byte(`\u003c`)), nil
}

// TrimLinkedIssues cuts each issue's text to its limits, then, while all of them are over MaxIssuesBytes, drops the
// oldest comment of the last issue that still has one, and then, from the last issue backwards, an issue's body.
func TrimLinkedIssues(issues []LinkedIssue) []LinkedIssue {
	clean := func(s string, n int) string { return CutText(strings.ToValidUTF8(s, "\uFFFD"), n) }
	for i := range issues {
		is := &issues[i]
		is.Title, is.Body = clean(is.Title, MaxIssueTitle), clean(is.Body, MaxIssueBody)
		is.Comments = is.Comments[max(len(is.Comments)-MaxIssueComments, 0):]
		for j := range is.Comments {
			is.Comments[j].Author, is.Comments[j].Body = strings.ToValidUTF8(is.Comments[j].Author, "\uFFFD"), clean(is.Comments[j].Body, MaxIssueComment)
		}
		is.Repo, is.State = strings.ToValidUTF8(is.Repo, "\uFFFD"), strings.ToValidUTF8(is.State, "\uFFFD")
	}
	over := func() bool {
		raw, err := LinkedIssuesJSON(issues)
		return err != nil || len(raw) > MaxIssuesBytes
	}
	for i := len(issues) - 1; i >= 0 && over(); {
		if len(issues[i].Comments) == 0 {
			i--
			continue
		}
		if issues[i].Comments = issues[i].Comments[1:]; len(issues[i].Comments) == 0 {
			issues[i].Comments = nil // omitted, as an issue without comments
		}
	}
	for i := len(issues) - 1; i >= 0 && over(); i-- {
		if is := issues[i]; !is.Private {
			issues[i] = LinkedIssue{IssueID: is.IssueID, Repo: is.Repo, Number: is.Number, Title: is.Title, State: is.State, Trimmed: true}
		}
	}
	return issues
}

// LeaseEpic is the epic a step task's step belongs to, as its lease carries it (docs/anorak/agents.md, "Starting the
// next step"). A private one, which some reader of the task can't read, holds only its ID.
type LeaseEpic struct {
	Issue   int64      `json:"issue"` // the epic issue's ID
	Private bool       `json:"private,omitzero"`
	Repo    string     `json:"repo,omitzero"` // owner/name, of the steps too
	Number  int64      `json:"number,omitzero"`
	Title   string     `json:"title,omitzero"`
	Body    string     `json:"body,omitzero"` // without the checklist block
	Step    int        `json:"step,omitzero"` // the task's
	Steps   []EpicStep `json:"steps,omitzero"`
}

// EpicStep is one step of a LeaseEpic.
type EpicStep struct {
	Number int    `json:"number"`
	Issue  int64  `json:"issue"` // its issue's number in the epic's repo
	Title  string `json:"title"`
	State  string `json:"state"` // todo, doing or done
}

// TrimLeaseEpic cuts the epic's text to the linked issues' limits.
func TrimLeaseEpic(e *LeaseEpic) {
	clean := func(s string, n int) string { return CutText(strings.ToValidUTF8(s, "�"), n) }
	e.Repo, e.Title, e.Body = strings.ToValidUTF8(e.Repo, "�"), clean(e.Title, MaxIssueTitle), clean(e.Body, MaxIssueBody)
	for i := range e.Steps {
		e.Steps[i].Title = clean(e.Steps[i].Title, MaxIssueTitle)
	}
}

// LeaseEpicJSON is the epic as the engine gets it: JSON with < escaped, so no text can close the block.
func LeaseEpicJSON(e *LeaseEpic) ([]byte, error) {
	raw, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	return bytes.ReplaceAll(raw, []byte("<"), []byte(`\u003c`)), nil
}
