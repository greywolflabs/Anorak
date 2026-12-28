// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

// EventFieldKind is what a condition on an event's field compares.
type EventFieldKind string

const (
	EventFieldText EventFieldKind = "text"  // is, is not or contains a text
	EventFieldBool EventFieldKind = "yesno" // is yes or no
	EventFieldList EventFieldKind = "list"  // contains a text
	EventFieldWho  EventFieldKind = "who"   // can or can't write the code or manage the repository
)

// EventField is one thing an event knows, as the Starts on page's Only if and Settings for this event name it.
type EventField struct {
	Key  string // the end of its label's locale key
	Expr string
	Kind EventFieldKind
	// From says who writes its text when that may be somebody outside: comment, issue, pull or commit
	From string
	Cond bool // offered under Only if
	Fill bool // offered to fill a setting
}

var eventWho = EventField{Key: "who", Kind: EventFieldWho, Cond: true}

// whoExprs are the event's fields a who row reads, by the row's value.
var whoExprs = map[string]string{"write": "github.event.sender_can_write", "admin": "github.event.sender_is_admin"}

func textField(key, expr, from string) EventField {
	return EventField{Key: key, Expr: expr, Kind: EventFieldText, From: from, Cond: true, Fill: true}
}

func fillField(key, expr, from string) EventField {
	return EventField{Key: key, Expr: expr, Kind: EventFieldText, From: from, Fill: true}
}

func condField(key, expr string, kind EventFieldKind) EventField {
	return EventField{Key: key, Expr: expr, Kind: kind, Cond: true}
}

// eventFieldsOf are each event's fields, in the order the page offers them. TestMatch* check them against real payloads.
var eventFieldsOf = map[string][]EventField{
	"push": {
		eventWho,
		textField("ref", "github.ref_name", ""),
		textField("commit_message", "github.event.head_commit.message", "commit"),
		textField("pusher", "github.actor", ""),
		fillField("sha", "github.sha", ""),
	},
	"pull_request": {
		eventWho,
		textField("pull_title", "github.event.pull_request.title", "pull"),
		fillField("pull_number", "github.event.pull_request.number", ""),
		textField("pull_author", "github.event.pull_request.user.login", ""),
		textField("pull_head", "github.event.pull_request.head.ref", "pull"),
		textField("pull_base", "github.event.pull_request.base.ref", ""),
		condField("labels", "github.event.pull_request.labels.*.name", EventFieldList),
		condField("draft", "github.event.pull_request.draft", EventFieldBool),
	},
	"pull_request_review": {
		eventWho,
		textField("review_state", "github.event.review.state", ""),
		textField("review_text", "github.event.review.body", "comment"),
		textField("reviewer", "github.event.review.user.login", ""),
		textField("pull_title", "github.event.pull_request.title", "pull"),
		fillField("pull_number", "github.event.pull_request.number", ""),
		textField("pull_author", "github.event.pull_request.user.login", ""),
		textField("pull_base", "github.event.pull_request.base.ref", ""),
		condField("labels", "github.event.pull_request.labels.*.name", EventFieldList),
	},
	"create": {
		eventWho,
		textField("ref", "github.ref_name", ""),
		textField("ref_type", "github.event.ref_type", ""),
	},
	"delete": {
		eventWho,
		textField("ref_full", "github.event.ref", ""),
		textField("ref_type", "github.event.ref_type", ""),
	},
	"release": {
		eventWho,
		textField("release_tag", "github.event.release.tag_name", ""),
		textField("release_title", "github.event.release.name", ""),
		condField("prerelease", "github.event.release.prerelease", EventFieldBool),
	},
	"registry_package": {
		eventWho,
		textField("package_name", "github.event.package.name", ""),
		textField("package_version", "github.event.package.version", ""),
		textField("package_type", "github.event.package.type", ""),
	},
	"drive": {
		eventWho,
		textField("drive_file", "github.event.files[0].path", ""),
	},
	"issues": {
		eventWho,
		textField("issue_title", "github.event.issue.title", "issue"),
		fillField("issue_number", "github.event.issue.number", ""),
		textField("issue_text", "github.event.issue.body", "issue"),
		textField("issue_author", "github.event.issue.user.login", ""),
		condField("labels", "github.event.issue.labels.*.name", EventFieldList),
	},
	"issue_comment": {
		eventWho,
		condField("command", "github.event.command.name", EventFieldText),
		condField("command_args", "github.event.command.args", EventFieldText),
		condField("comment_text", "github.event.comment.body", EventFieldText),
		condField("commenter", "github.event.comment.user.login", EventFieldText),
		condField("issue_or_pull_title", "github.event.issue.title", EventFieldText),
		condField("labels", "github.event.issue.labels.*.name", EventFieldList),
		condField("on_pull", "github.event.is_pull", EventFieldBool),
		fillField("command_args", "github.event.command.args", "comment"),
		fillField("command", "github.event.command.name", "comment"),
		fillField("commenter", "github.event.comment.user.login", ""),
		fillField("issue_or_pull_number", "github.event.issue.number", ""),
		fillField("comment_text", "github.event.comment.body", "comment"),
	},
	"workflow_run": {
		eventWho,
		textField("run_pipeline", "github.event.trigger_run.trigger", ""),
		textField("run_result", "github.event.trigger_run.result", ""),
		fillField("run_commit", "github.event.trigger_run.commit", ""),
	},
	"before_publishing": {
		fillField("ref", "github.event.ref_name", ""),
		fillField("sha", "github.event.commit", ""),
	},
	"repository_dispatch": {
		textField("call_type", "github.event.action", ""),
	},
}

// EventFields are what the Starts on page offers of an event, nothing for one without an event to read.
func EventFields(event string) []EventField { return eventFieldsOf[event] }

// EventCondRow is one row of an event's Only if: a field of it, compared by Op with Value. A who row's Op is can or
// cannot and its Value write or admin; a yesno row's Value is true or false.
type EventCondRow struct {
	Field string `json:"field"`
	Op    CondOp `json:"op"`
	Value string `json:"value"`
}

const (
	CondIs     CondOp = "is"
	CondCan    CondOp = "can"
	CondCannot CondOp = "cannot"
)

const quoted = `('(?:[^']|'')*')`

var (
	eventCondValue    = regexp.MustCompile(`^(\S+)\s*(==|!=)\s*` + quoted + `$`)
	eventCondContains = regexp.MustCompile(`^contains\(\s*([^\s,]+)\s*,\s*` + quoted + `\s*\)$`)
)

// EventCondRows reads an event's condition as the page's rows, all of which must hold; ok is false when rows can't show
// it exactly, so the page keeps it as text.
func EventCondRows(event, cond string) (rows []EventCondRow, ok bool) {
	if cond = stripExpr(cond); cond == "" {
		return nil, true
	}
	for _, term := range splitAnd(cond) {
		row, ok := eventCondRow(event, term)
		if !ok {
			return nil, false
		}
		rows = append(rows, row)
	}
	return rows, true
}

func eventCondRow(event, term string) (EventCondRow, bool) {
	if m := eventCondValue.FindStringSubmatch(term); m != nil {
		f := condFieldBy(event, func(f EventField) bool { return f.Expr == m[1] && f.Kind == EventFieldText })
		op := CondIs
		if m[2] == "!=" {
			op = CondIsNot
		}
		return EventCondRow{f.Key, op, unquote(m[3])}, f.Key != ""
	}
	if m := eventCondContains.FindStringSubmatch(term); m != nil {
		f := condFieldBy(event, func(f EventField) bool {
			return f.Expr == m[1] && (f.Kind == EventFieldText || f.Kind == EventFieldList)
		})
		return EventCondRow{f.Key, CondContains, unquote(m[2])}, f.Key != ""
	}
	expr, not := strings.CutPrefix(term, "!")
	for value, who := range whoExprs {
		if expr == who {
			f := condFieldBy(event, func(f EventField) bool { return f.Kind == EventFieldWho })
			if not {
				return EventCondRow{f.Key, CondCannot, value}, f.Key != ""
			}
			return EventCondRow{f.Key, CondCan, value}, f.Key != ""
		}
	}
	f := condFieldBy(event, func(f EventField) bool { return f.Expr == expr && f.Kind == EventFieldBool })
	if not {
		return EventCondRow{f.Key, CondIs, "false"}, f.Key != ""
	}
	return EventCondRow{f.Key, CondIs, "true"}, f.Key != ""
}

// condFieldBy is the event's field Only if offers that match accepts, a zero one when none.
func condFieldBy(event string, match func(EventField) bool) EventField {
	fields := eventFieldsOf[event]
	if i := slices.IndexFunc(fields, func(f EventField) bool { return f.Cond && match(f) }); i >= 0 {
		return fields[i]
	}
	return EventField{}
}

// EventCondText writes rows as a condition that EventCondRows reads back to the same rows; no rows is no condition.
func EventCondText(event string, rows []EventCondRow) (string, error) {
	terms := make([]string, 0, len(rows))
	for _, r := range rows {
		f := condFieldBy(event, func(f EventField) bool { return f.Key == r.Field })
		term := ""
		switch {
		case f.Kind == EventFieldWho && (r.Op == CondCan || r.Op == CondCannot):
			if term = whoExprs[r.Value]; term != "" && r.Op == CondCannot {
				term = "!" + term
			}
		case f.Kind == EventFieldBool && r.Op == CondIs && r.Value == "true":
			term = f.Expr
		case f.Kind == EventFieldBool && r.Op == CondIs && r.Value == "false":
			term = "!" + f.Expr
		case f.Kind == EventFieldText && r.Op == CondIs:
			term = f.Expr + " == " + singleQuoted(r.Value)
		case f.Kind == EventFieldText && r.Op == CondIsNot:
			term = f.Expr + " != " + singleQuoted(r.Value)
		case (f.Kind == EventFieldText || f.Kind == EventFieldList) && r.Op == CondContains:
			term = "contains(" + f.Expr + ", " + singleQuoted(r.Value) + ")"
		}
		if term == "" {
			return "", errors.New(event + " has no such condition: " + r.Field + " " + string(r.Op) + " " + r.Value)
		}
		terms = append(terms, term)
	}
	return strings.Join(terms, " && "), nil
}
