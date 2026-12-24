// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	api "gitea.dev/modules/structs"

	"github.com/stretchr/testify/assert"
)

func TestParseProjectLog(t *testing.T) {
	// as git log -z prints it: a merge (against its first parent only) whose subject and file names hold control
	// characters, an empty commit with no subject, then the first commit
	out := "\x00m1 p1 s1\x001797901691\x00Alex\x00alex@example.com\x00odd \x1e sub\x1fject\x00\x00\nD\x00a.md\x00A\x00b\x1ec\x1f.md\x00M\x00D\x00" +
		"\x00\x00e1 m1\x001797901650\x00Alex\x00alex@example.com\x00\x00" +
		"\x00\x00f1\x001797901600\x00Sam\x00sam@example.com\x00first\x00\x00\nA\x00a.md\x00"
	changes, emails := parseProjectLog(out)
	assert.Equal(t, []string{"alex@example.com", "alex@example.com", "sam@example.com"}, emails)
	if assert.Len(t, changes, 3) {
		assert.Equal(t, []any{"m1", "p1", int64(1797901691), "odd \x1e sub\x1fject"}, []any{changes[0].Commit, changes[0].Parent, changes[0].Time.Unix(), changes[0].Message})
		assert.Equal(t, api.AgentProjectFiles{Added: 1, Changed: 1, Deleted: 1}, changes[0].Files)
		assert.Equal(t, []string{"a.md", "b\x1ec\x1f.md", "D"}, changes[0].Paths, "a file named D is a path")
		assert.Equal(t, []any{"e1", "", api.AgentProjectFiles{}}, []any{changes[1].Commit, changes[1].Message, changes[1].Files})
		assert.Equal(t, []any{"", api.AgentProjectFiles{Added: 1}}, []any{changes[2].Parent, changes[2].Files})
	}
	changes, _ = parseProjectLog("")
	assert.Empty(t, changes)
}
