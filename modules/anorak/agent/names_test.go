// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
)

func TestShortTitle(t *testing.T) {
	assert.Equal(t, "Pipeline triggers", ShortTitle("  Pipeline\n\ttriggers "))
	assert.Equal(t, strings.Repeat("é", MaxShortTitle), ShortTitle(strings.Repeat("é", MaxShortTitle+5)))
	assert.Empty(t, ShortTitle(" \n "))
	assert.Empty(t, ShortTitle("[anorak: omitted 40 bytes]"), "a title the turn's budget dropped")
}

func TestShortHeadline(t *testing.T) {
	assert.Equal(t, "Asks: tags too?", ShortHeadline("  Asks:\u202e\u0007 tags\n too? "))
	assert.Equal(t, strings.Repeat("é", MaxHeadline), ShortHeadline(strings.Repeat("é", MaxHeadline+5)))
	assert.Empty(t, ShortHeadline("[anorak: omitted 40 bytes]"))
	assert.Empty(t, ShortHeadline(" \u0007[anorak: omitted 40 bytes]"), "a padded marker too")
}

func TestTitleFromText(t *testing.T) {
	long := strings.Repeat("word ", 30)
	for text, want := range map[string]string{
		"Add a dark mode toggle.\nThen test it.":         "Add a dark mode toggle.",
		"\n\n   \n  Fix   the\tflaky test  ":             "Fix the flaky test",
		"## Plan\nlater":                                 "Plan",
		"> - [ ] **Bump** the `go` version":              "Bump the go version",
		"1. See [the docs](https://x.test/a) and ![](i)": "See the docs and",
		"```go\nfunc main() {}\n```\nRefactor main":      "Refactor main",
		"```x``` is broken\nlater":                       "x is broken",
		"Rename __init__.py":                             "Rename __init__.py",
		strings.Repeat("a", 70) + " x C++ more":          strings.Repeat("a", 70) + " x C++…",
		"https://example.test/issues/3":                  "https://example.test/issues/3",
		"---\n***\n":                                     "New task",
		"":                                               "New task",
		"Fix\u00a0the\u2003spacing":                      "Fix the spacing",
		long:                                             strings.TrimSpace(strings.Repeat("word ", 15)) + "…",
		strings.Repeat("漢", 100):                         strings.Repeat("漢", 79) + "…",
	} {
		got := TitleFromText(text, "New task")
		assert.Equal(t, want, got, text)
		assert.LessOrEqual(t, utf8.RuneCountInString(got), MaxTaskTitle)
	}
}

func TestCleanAutoTitle(t *testing.T) {
	for _, c := range []struct{ title, request, want string }{
		{"Fix login redirect loop", "", "Fix login redirect loop"},
		{"  \n\"Title: Fix the login loop.\"\nmore", "", "Fix the login loop"},
		{"Can you add dark mode?", "", "Add dark mode"},
		{"please, help me bump Go", "", "Bump Go"},
		{"I want to rename tasks!", "", "Rename tasks"},
		{"Pleased users list", "", "Pleased users list"},
		{"**Models the host offers**", "", "Models the host offers"},
		{"Dark mode\u202e toggle", "", "Dark mode toggle"},
		{"fix login", "", "Fix login"},
		{"`Pipeline From Issue Template`", "", "Pipeline from issue template"},
		{"Fix HTTP Client Timeouts", "", "Fix HTTP client timeouts"},
		{"Add GitHub Login Button", "", "Add GitHub login button"},
		{"Fix Forgejo Client Timeouts", "our Forgejo client times out", "Fix Forgejo client timeouts"},
		{"Implement exponential backoff for webhook retries", "", "Implement exponential backoff for"},
		{"修复登录重定向。", "", "修复登录重定向"},
		{"修", "", ""},
		{"Refactor", "", ""},
		{"one two three four five six", "", ""},
		{strings.Repeat("ab ", 25), "", ""},
		{"[anorak: omitted 40 bytes]", "", ""},
		{" \n \"\" ", "", ""},
	} {
		assert.Equal(t, c.want, CleanAutoTitle(c.title, c.request), "%q", c.title)
	}
}
