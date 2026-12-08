// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package memory

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParseMessage(t *testing.T) {
	for subject, want := range map[string]Author{
		"add by task tj/app#12":                   {Action: "add", By: "task", Repo: "tj/app", Index: 12},
		"replace by review of task tj/app#3":      {Action: "replace", By: "review", Repo: "tj/app", Index: 3},
		"remove by task tj/my.app#7":              {Action: "remove", By: "task", Repo: "tj/my.app", Index: 7},
		EditedByOwner:                             {Action: "edit", By: "owner"},
		UndoneByOwner:                             {Action: "undo", By: "owner"},
		RestoredByOwner:                           {Action: "restore", By: "owner"},
		"remove the note of tj/app, deleted":      {},
		"add by task tj/app#12 and more":          {},
		"add by task tj/app#99999999999999999999": {},
	} {
		assert.Equal(t, want, ParseMessage(subject), subject)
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
