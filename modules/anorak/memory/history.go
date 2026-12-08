// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package memory

import (
	"regexp"
	"slices"
	"strconv"
)

// The owner's own changes, as their commits name them.
const (
	EditedByOwner   = "edited by the owner"
	UndoneByOwner   = "undone by the owner"
	RestoredByOwner = "restored by the owner"
)

// Author is who made a change and how, read from its commit's subject: Action is empty for a subject Anorak didn't
// write that way.
type Author struct {
	Action string // add, replace, remove, edit, undo or restore
	By     string // task, review or owner
	Repo   string // the task's repo, by its full name when the change was made
	Index  int64
}

var agentSubject = regexp.MustCompile(`^(add|replace|remove) by (review of )?task ([^\s/]+/[^\s#]+)#([0-9]+)$`)

// ParseMessage reads a change's author from its subject: an agent's save ("add by task owner/repo#12", "replace by
// review of task owner/repo#12") or the owner's.
func ParseMessage(subject string) Author {
	switch subject {
	case EditedByOwner:
		return Author{Action: "edit", By: "owner"}
	case UndoneByOwner:
		return Author{Action: "undo", By: "owner"}
	case RestoredByOwner:
		return Author{Action: "restore", By: "owner"}
	}
	m := agentSubject.FindStringSubmatch(subject)
	if m == nil {
		return Author{}
	}
	index, err := strconv.ParseInt(m[4], 10, 64)
	if err != nil {
		return Author{}
	}
	by := "task"
	if m[2] != "" {
		by = "review"
	}
	return Author{Action: m[1], By: by, Repo: m[3], Index: index}
}

// DiffEntries is what a change did to a note's entries, each side in its order: a moved entry counts as removed and
// added.
func DiffEntries(before, after []string) (added, removed []string) {
	common := make([][]int, len(before)+1) // common[i][j]: the longest common run of before[i:] and after[j:]
	for i := range common {
		common[i] = make([]int, len(after)+1)
	}
	for i, b := range slices.Backward(before) {
		for j, a := range slices.Backward(after) {
			if b == a {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}
	i, j := 0, 0
	for i < len(before) && j < len(after) {
		switch {
		case before[i] == after[j]:
			i, j = i+1, j+1
		case common[i+1][j] >= common[i][j+1]:
			removed = append(removed, before[i])
			i++
		default:
			added = append(added, after[j])
			j++
		}
	}
	return append(added, after[j:]...), append(removed, before[i:]...)
}
