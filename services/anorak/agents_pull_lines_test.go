// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/references"
	"gitea.dev/modules/setting"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRewritePullBlock(t *testing.T) {
	block := pullBlock([]string{"Close #1", "Refs o/r#2"})
	inner := "Close #1\nRefs o/r#2\n"
	for _, c := range []struct {
		name, body, block, want string
		changed                 bool
	}{
		{"empty body", "", block, block, true},
		{"appended", "Opened from Anorak task u", block, "Opened from Anorak task u\n\n" + block, true},
		{"after a blank line", "a\n\n", block, "a\n\n" + block, true},
		{"trailing spaces kept", "a  \n", block, "a  \n\n" + block, true},
		{"between markers, text around kept", "a\n" + pullBlockStart + "\nRefs #9\n" + pullBlockEnd + "\nb", block, "a\n" + pullBlockStart + "\n" + inner + pullBlockEnd + "\nb", true},
		{"same lines", "a\n\n" + block, block, "a\n\n" + block, false},
		{"emptied, markers kept", "a\n\n" + block, "", "a\n\n" + pullBlockStart + "\n" + pullBlockEnd, true},
		{"nothing to add", "a", "", "a", false},
		{"only the end marker", "a\n" + pullBlockEnd, block, "a\n" + pullBlockEnd + "\n\n" + block, true},
		{"markers reversed", pullBlockEnd + "\n" + pullBlockStart, block, pullBlockEnd + "\n" + pullBlockStart + "\n\n" + block, true},
		{"marker inside a line", "see " + pullBlockStart + " x\n" + pullBlockEnd, block, "see " + pullBlockStart + " x\n" + pullBlockEnd + "\n\n" + block, true},
		{"CRLF", "a\r\n" + pullBlockStart + "\r\nRefs #9\r\n" + pullBlockEnd + "\r\n", block, "a\r\n" + pullBlockStart + "\r\n" + inner + pullBlockEnd + "\r\n", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, changed := rewritePullBlock(c.body, c.block)
			assert.Equal(t, c.want, got)
			assert.Equal(t, c.changed, changed)
			again, changed := rewritePullBlock(got, c.block)
			assert.Equal(t, got, again, "a second write changes nothing")
			assert.False(t, changed)
		})
	}
}

func TestCloseWord(t *testing.T) {
	assert.Equal(t, "Close", closeWord([]string{"close", "closes", "fix"}))
	assert.Equal(t, "Fix", closeWord([]string{"fix-it", " fix ", "resolve"}), "the first Gitea's parser takes")
	assert.Empty(t, closeWord(nil))
	assert.Empty(t, closeWord([]string{"1x"}))
	refs := references.FindAllIssueReferences(closeWord(setting.Repository.PullRequest.CloseKeywords) + " #1")
	require.Len(t, refs, 1)
	assert.Equal(t, references.XRefActionCloses, refs[0].Action, "the default line closes")
}

func TestPullLine(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	repo1 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	issue := func(id int64) *issues_model.Issue {
		i := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: id})
		require.NoError(t, i.LoadRepo(ctx))
		return i
	}
	own, glob, private := issue(1), issue(10), issue(4) // repo1's; user2/glob's, public, by a deleted account; private repo2's
	check := func(driver *user_model.User, refsOnly bool, i *issues_model.Issue, closes bool, line, note string) {
		t.Helper()
		gotLine, gotNote, err := newPullLines(driver, repo1, refsOnly).line(ctx, i, closes)
		require.NoError(t, err)
		assert.Equal(t, [2]string{line, note}, [2]string{gotLine, gotNote})
	}
	check(user2, false, own, true, "Close #1", "")
	check(user4, false, own, false, "Refs #1", "")
	check(user2, false, glob, true, "Close user2/glob#1", "")
	check(user4, false, glob, true, "Refs user2/glob#1", PullNoteCantClose)
	check(user4, false, glob, false, "Refs user2/glob#1", "")
	check(user2, true, glob, true, "Refs user2/glob#1", "") // a CI repo's
	check(user2, false, private, false, "", PullNotePrivate)
	check(nil, false, glob, false, "", PullNoteCantReference)
	require.NoError(t, db.Insert(ctx, &user_model.Blocking{BlockerID: 2, BlockeeID: 4}))
	check(user4, false, glob, false, "", PullNoteCantReference)
}
