// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package memory

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The owner's own changes, as their commits name them, and the upgrade's copy of the instance owner's own note of a
// repo into its shared note and the removal of the copied note once every host reads the shared one.
const (
	EditedByOwner   = "edited by the owner"
	UndoneByOwner   = "undone by the owner"
	RestoredByOwner = "restored by the owner"
	CopiedFromOwner = "copied from the owner's own note"
	MovedToRepo     = "moved to the repository's memory"
)

// Author is who made a change and how, read from its commit's message: Action is empty for a subject Anorak didn't
// write that way.
type Author struct {
	Action string // add, replace, remove, edit, undo, restore, copy or move
	By     string // task, review or owner
	Repo   string // the task's repo, by its full name when the change was made
	Index  int64
	UserID int64 // the person the By trailer names, 0 for a message without a well-formed one
}

var (
	agentSubject = regexp.MustCompile(`^(add|replace|remove) by (review of )?task ([^\s/]+/[^\s#]+)#([0-9]+)$`)
	idPattern    = `([1-9][0-9]{0,18})`
	byTrailer    = regexp.MustCompile(`^By: ` + idPattern + `$`)
	taskTrailer  = regexp.MustCompile(`^Task: ` + idPattern + `#` + idPattern + `$`)
	callTrailer  = regexp.MustCompile(`^(Attempt|Call): ([A-Za-z0-9_.:-]{1,128})$`)
	movedTrailer = regexp.MustCompile(`^Moved-From: ` + idPattern + `@([0-9a-f]{40}|[0-9a-f]{64})$`)
)

// Trailers are what a change of a repo's shared note records in its message besides its subject: the person who made
// it, and for an agent's change its task, attempt and call, so the chat line of the change can be written again; or for
// the upgrade's copy, whose own note it copied, at which commit of their store.
type Trailers struct {
	By        int64
	RepoID    int64 // the task's repo
	Index     int64
	Attempt   string
	Call      string
	MovedFrom int64
	MovedAt   string
}

// Message is subject with the trailers set.
func (t Trailers) Message(subject string) string {
	var b strings.Builder
	b.WriteString(subject + "\n\n")
	if t.By > 0 {
		b.WriteString("By: " + strconv.FormatInt(t.By, 10) + "\n")
	}
	if t.RepoID > 0 && t.Index > 0 {
		fmt.Fprintf(&b, "Task: %d#%d\n", t.RepoID, t.Index)
	}
	if t.Attempt != "" {
		b.WriteString("Attempt: " + t.Attempt + "\n")
	}
	if t.Call != "" {
		b.WriteString("Call: " + t.Call + "\n")
	}
	if t.MovedFrom > 0 && t.MovedAt != "" {
		fmt.Fprintf(&b, "Moved-From: %d@%s\n", t.MovedFrom, t.MovedAt)
	}
	return b.String()
}

// WithBy is a change's message naming the person who made it, as a repo's shared note records every change.
func WithBy(subject string, userID int64) string {
	return Trailers{By: userID}.Message(subject)
}

// ParseTrailers reads the trailers of a message's last paragraph after its subject; a malformed one reads as unset.
func ParseTrailers(message string) Trailers {
	var t Trailers
	_, body, _ := strings.Cut(strings.TrimSpace(message), "\n")
	paragraphs := strings.Split(strings.TrimSpace(body), "\n\n")
	for line := range strings.SplitSeq(paragraphs[len(paragraphs)-1], "\n") {
		if m := byTrailer.FindStringSubmatch(line); m != nil {
			t.By, _ = strconv.ParseInt(m[1], 10, 64)
		} else if m := taskTrailer.FindStringSubmatch(line); m != nil {
			t.RepoID, _ = strconv.ParseInt(m[1], 10, 64)
			t.Index, _ = strconv.ParseInt(m[2], 10, 64)
		} else if m := callTrailer.FindStringSubmatch(line); m != nil && m[1] == "Attempt" {
			t.Attempt = m[2]
		} else if m != nil {
			t.Call = m[2]
		} else if m := movedTrailer.FindStringSubmatch(line); m != nil {
			t.MovedFrom, _ = strconv.ParseInt(m[1], 10, 64)
			t.MovedAt = m[2]
		}
	}
	return t
}

// ParseMessage reads a change's author from its message: the subject names an agent's save ("add by task
// owner/repo#12", "replace by review of task owner/repo#12") or the owner's, and a By trailer the person.
func ParseMessage(message string) Author {
	subject, _, _ := strings.Cut(strings.TrimSpace(message), "\n")
	a := parseSubject(subject)
	if a.Action != "" {
		a.UserID = ParseTrailers(message).By
	}
	return a
}

func parseSubject(subject string) Author {
	switch subject {
	case EditedByOwner:
		return Author{Action: "edit", By: "owner"}
	case UndoneByOwner:
		return Author{Action: "undo", By: "owner"}
	case RestoredByOwner:
		return Author{Action: "restore", By: "owner"}
	case CopiedFromOwner:
		return Author{Action: "copy", By: "owner"}
	case MovedToRepo:
		return Author{Action: "move", By: "owner"}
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
