// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTrimLinkedIssues(t *testing.T) {
	comment := func(body string) IssueComment {
		return IssueComment{Author: "user2", Created: time.Unix(1700000000, 0).UTC(), Body: body}
	}
	t.Run("cuts", func(t *testing.T) {
		comments := make([]IssueComment, 12)
		for i := range comments {
			comments[i] = comment(string(rune('a' + i)))
		}
		comments[11].Body = strings.Repeat("é", MaxIssueComment)
		got := TrimLinkedIssues([]LinkedIssue{
			{IssueID: 1, Repo: "o/r", Number: 1, Title: strings.Repeat("t", 300), State: "open", Body: strings.Repeat("é", MaxIssueBody), Comments: comments},
			{IssueID: 2, Private: true},
		})
		assert.Len(t, got[0].Title, MaxIssueTitle)
		assert.True(t, strings.HasSuffix(got[0].Title, CutMarker))
		assert.LessOrEqual(t, len(got[0].Body), MaxIssueBody)
		assert.True(t, utf8.ValidString(got[0].Body), "cut on a character's boundary")
		require.Len(t, got[0].Comments, MaxIssueComments, "the newest")
		assert.Equal(t, "c", got[0].Comments[0].Body)
		assert.LessOrEqual(t, len(got[0].Comments[9].Body), MaxIssueComment)
		assert.True(t, strings.HasSuffix(got[0].Comments[9].Body, CutMarker))
		assert.False(t, got[0].Trimmed)
		assert.Equal(t, LinkedIssue{IssueID: 2, Private: true}, got[1])
	})
	t.Run("budget", func(t *testing.T) {
		big := func(id int64) LinkedIssue {
			comments := make([]IssueComment, MaxIssueComments)
			for i := range comments {
				comments[i] = comment(strings.Repeat("<", MaxIssueComment)) // escaped, so six bytes each
				comments[i].Author = fmt.Sprintf("u%d", i)
			}
			return LinkedIssue{IssueID: id, Repo: "o/r", Number: id, Title: "T", State: "open", Body: strings.Repeat("b", MaxIssueBody), Comments: comments}
		}
		issues := TrimLinkedIssues([]LinkedIssue{big(1), big(2), {IssueID: 3, Private: true}})
		raw, err := LinkedIssuesJSON(issues)
		require.NoError(t, err)
		assert.LessOrEqual(t, len(raw), MaxIssuesBytes)
		assert.Contains(t, string(raw), `\u003c`)
		assert.Nil(t, issues[1].Comments, "the last issue's comments go first")
		require.NotEmpty(t, issues[0].Comments)
		assert.Less(t, len(issues[0].Comments), MaxIssueComments, "then the one before's, oldest first")
		assert.Equal(t, "u9", issues[0].Comments[len(issues[0].Comments)-1].Author)
		assert.NotEmpty(t, issues[1].Body, "bodies stay while dropping comments is enough")
		assert.False(t, issues[0].Trimmed || issues[1].Trimmed)

		many := make([]LinkedIssue, 10)
		for i := range many {
			many[i] = big(int64(i + 1))
		}
		many = TrimLinkedIssues(many)
		raw, err = LinkedIssuesJSON(many)
		require.NoError(t, err)
		assert.LessOrEqual(t, len(raw), MaxIssuesBytes)
		for _, is := range many {
			assert.Nil(t, is.Comments, "every comment goes before any body")
		}
		assert.True(t, many[9].Trimmed, "then bodies, from the last issue backwards")
		assert.Equal(t, LinkedIssue{IssueID: 10, Repo: "o/r", Number: 10, Title: "T", State: "open", Trimmed: true}, many[9])
		assert.False(t, many[0].Trimmed)
		assert.NotEmpty(t, many[0].Body)
	})
}

func TestIssueContextItem(t *testing.T) {
	assert.True(t, (&ContextItem{Kind: ContextIssue, Issue: 4}).Valid())
	assert.True(t, (&ContextItem{Kind: ContextIssue, Issue: 4, Confirmed: true}).Valid())
	assert.False(t, (&ContextItem{Kind: ContextIssue}).Valid())
	assert.False(t, (&ContextItem{Kind: ContextIssue, Issue: 4, Task: 2}).Valid())
	assert.False(t, (&ContextItem{Kind: ContextIssue, Issue: 4, Path: "x"}).Valid())
	assert.False(t, (&ContextItem{Kind: ContextTasksSnapshot, Issue: 4}).Valid())
	assert.False(t, (&ContextItem{Kind: "skill", Name: "s", Scope: ContextScopeRepo, Issue: 4}).Valid())
}
