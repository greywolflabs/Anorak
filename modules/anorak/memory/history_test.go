// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package memory

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParseMessage(t *testing.T) {
	for subject, want := range map[string]Author{
		"add by task tj/app#12":                          {Action: "add", By: "task", Repo: "tj/app", Index: 12},
		"replace by review of task tj/app#3":             {Action: "replace", By: "review", Repo: "tj/app", Index: 3},
		"remove by task tj/my.app#7":                     {Action: "remove", By: "task", Repo: "tj/my.app", Index: 7},
		EditedByOwner:                                    {Action: "edit", By: "owner"},
		UndoneByOwner:                                    {Action: "undo", By: "owner"},
		RestoredByOwner:                                  {Action: "restore", By: "owner"},
		"remove the note of tj/app, deleted":             {},
		"add by task tj/app#12 and more":                 {},
		"add by task tj/app#99999999999999999999":        {},
		WithBy(EditedByOwner, 12):                        {Action: "edit", By: "owner", UserID: 12},
		WithBy("add by task tj/app#12", 5):               {Action: "add", By: "task", Repo: "tj/app", Index: 12, UserID: 5},
		UndoneByOwner + "\n\nBy: 0\n":                    {Action: "undo", By: "owner"},
		UndoneByOwner + "\n\nBy: sam\n":                  {Action: "undo", By: "owner"},
		UndoneByOwner + "\n\nBy: 99999999999999999999\n": {Action: "undo", By: "owner"},
		UndoneByOwner + "\n\nBy: 3\n\nmore text\n":       {Action: "undo", By: "owner"}, // a trailer is in the last paragraph
		"remove the note of tj/app, deleted\n\nBy: 3\n":  {},
		WithBy(CopiedFromOwner, 1):                       {Action: "copy", By: "owner", UserID: 1},
		MovedToRepo + "\n":                               {Action: "move", By: "owner"},
	} {
		assert.Equal(t, want, ParseMessage(subject), subject)
	}
}

func TestTrailers(t *testing.T) {
	commit := strings.Repeat("ab", 20)
	full := Trailers{By: 5, RepoID: 7, Index: 418, Attempt: "0192f0c4-7d1e-7a3b-8c4d-5e6f7a8b9c0d", Call: "toolu_01:x", MovedFrom: 1, MovedAt: commit}
	message := full.Message("add by task tj/app#418")
	assert.Equal(t, full, ParseTrailers(message))
	assert.Equal(t, Author{Action: "add", By: "task", Repo: "tj/app", Index: 418, UserID: 5}, ParseMessage(message))

	for message, want := range map[string]Trailers{
		"edited by the owner":                           {},
		"add by task tj/app#1\n":                        {},
		"x\n\nTask: 7\nCall: a b\nAttempt: \n":          {}, // malformed
		"x\n\nTask: 0#3\nBy: -1\n":                      {},
		"x\n\nMoved-From: 1@abc\n":                      {},
		"x\n\nTask: 7#2\n\nlater text\n":                {}, // not the last paragraph
		"x\n\nCall: " + strings.Repeat("c", 129) + "\n": {},
		"x\n\nBy: 3\nTask: 7#2\n":                       {By: 3, RepoID: 7, Index: 2},
	} {
		assert.Equal(t, want, ParseTrailers(message), message)
	}
}

func TestDiffEntries(t *testing.T) {
	for _, c := range []struct {
		name                          string
		before, after, added, removed []string
	}{
		{"add", []string{"a"}, []string{"a", "b"}, []string{"b"}, nil},
		{"replace", []string{"a", "b", "c"}, []string{"a", "B", "c"}, []string{"B"}, []string{"b"}},
		{"moved", []string{"a", "b", "c"}, []string{"c", "a", "b"}, []string{"c"}, []string{"c"}},
		{"duplicate", []string{"a", "b"}, []string{"a", "b", "a"}, []string{"a"}, nil},
		{"removed note", []string{"a", "b"}, nil, nil, []string{"a", "b"}},
		{"same", []string{"a"}, []string{"a"}, nil, nil},
	} {
		added, removed := DiffEntries(c.before, c.after)
		assert.Equal(t, c.added, added, c.name)
		assert.Equal(t, c.removed, removed, c.name)
	}
}
