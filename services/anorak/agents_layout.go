// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strconv"

	user_model "gitea.dev/models/user"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
)

// A person's layout of the AI pages' side panels (docs/anorak/agents.md, "The side panels' layout"): one user setting,
// changed one list at a time under a lock per person.
const (
	settingLayout = "anorak.agents.layout"

	// AgentLayoutBodyMax is the most a change's body may be.
	AgentLayoutBodyMax = 16 * 1024
	// AgentLayoutListMax is the most ids an open list (repositories, pinned tasks) keeps.
	AgentLayoutListMax = 200
)

// AgentLayoutCards are the cards beside a task's chat, and AgentLayoutSections the task list's sections, each in
// Anorak's own order.
var (
	AgentLayoutCards    = []string{"artifacts", "epic", "issues", "repos", "project", "branch", "commits", "changes", "pull", "ci", "upstream", "runs", "agents", "context", "mcp"}
	AgentLayoutSections = []string{"pinned", "needs", "review", "running", "projects", "repos"}
)

// AgentLayout is a person's layout as stored: a list a person never changed is left out.
type AgentLayout struct {
	Task AgentTaskLayout `json:"task,omitzero"`
	List AgentListLayout `json:"list,omitzero"`
}

// AgentTaskLayout is the column beside a task's chat.
type AgentTaskLayout struct {
	Order  []string `json:"order,omitempty"`
	Hidden []string `json:"hidden,omitempty"`
}

// AgentListLayout is the task list. No Repos means the automatic order.
type AgentListLayout struct {
	Sections []string `json:"sections,omitempty"`
	Repos    []int64  `json:"repos,omitempty"`
	Pins     []int64  `json:"pins,omitempty"`
}

// Own reports whether the person changed the task list's order.
func (l AgentListLayout) Own() bool {
	return len(l.Repos)+len(l.Pins) > 0 || !slices.Equal(CompleteLayoutOrder(AgentLayoutSections, l.Sections), AgentLayoutSections)
}

// AgentLayoutChange is one change to a layout: a move of a list's shown things into the order given (cards and sections
// by Names, repositories and pins by IDs), one card hidden or shown, or the reset of a side.
type AgentLayoutChange struct {
	Kind  string   `json:"kind"`
	List  string   `json:"list,omitempty"`
	Names []string `json:"names,omitempty"`
	IDs   []int64  `json:"ids,omitempty"`
	Card  string   `json:"card,omitempty"`
	Side  string   `json:"side,omitempty"`
}

// Full is the layout with its closed lists completed, as a page draws it.
func (l AgentLayout) Full() AgentLayout {
	l.Task.Order = CompleteLayoutOrder(AgentLayoutCards, l.Task.Order)
	l.Task.Hidden = KnownLayoutNames(AgentLayoutCards, l.Task.Hidden)
	l.List.Sections = CompleteLayoutOrder(AgentLayoutSections, l.List.Sections)
	return l
}

// KnownLayoutNames is names without the ones known lacks and without repeats.
func KnownLayoutNames(known, names []string) []string {
	out := make([]string, 0, len(names))
	for _, name := range names {
		if slices.Contains(known, name) && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// CompleteLayoutOrder is a saved order of a closed list with every name it lacks: each goes right after the nearest
// name before it in the known order, or at the front when it is the known order's first.
func CompleteLayoutOrder(known, saved []string) []string {
	out := KnownLayoutNames(known, saved)
	for i, name := range known {
		if slices.Contains(out, name) {
			continue
		}
		at := 0
		if i > 0 {
			at = slices.Index(out, known[i-1]) + 1
		}
		out = slices.Insert(out, at, name)
	}
	return out
}

// MoveLayoutOrder is the move rule: the things a page showed take, in the order it sent, the places they hold in the
// saved order, so the others keep theirs; one the saved order lacks goes right after the one sent before it, or at
// the front when it was sent first. shown has no repeats.
func MoveLayoutOrder[T comparable](saved, shown []T) []T {
	out := slices.Clone(saved)
	at := 0
	for i, s := range saved {
		if !slices.Contains(shown, s) {
			continue
		}
		for !slices.Contains(saved, shown[at]) {
			at++
		}
		out[i] = shown[at]
		at++
	}
	for i, s := range shown {
		if slices.Contains(out, s) {
			continue
		}
		to := 0
		if i > 0 {
			to = slices.Index(out, shown[i-1]) + 1
		}
		out = slices.Insert(out, to, s)
	}
	return out
}

// BoundLayoutOrder keeps an open list within limit: the ones not on the page are dropped from the end.
func BoundLayoutOrder[T comparable](order, onPage []T, limit int) []T {
	out := slices.Clone(order)
	for i := len(out) - 1; i >= 0 && len(out) > limit; i-- {
		if !slices.Contains(onPage, out[i]) {
			out = slices.Delete(out, i, i+1)
		}
	}
	return out
}

// SortLayoutOrder puts the listed things of an open list in its saved order. One the order lacks is new to the list and
// goes on top, the new ones in the order they are listed.
func SortLayoutOrder[T any](listed []T, saved []int64, id func(T) int64) {
	place := make(map[int64]int, len(saved))
	for i, s := range saved {
		place[s] = i + 1
	}
	slices.SortStableFunc(listed, func(a, b T) int { return cmp.Compare(place[id(a)], place[id(b)]) })
}

// layoutIDs is the ids a page sent for an open list, each once and no more than the list keeps.
func layoutIDs(ids []int64) []int64 {
	out := make([]int64, 0, min(len(ids), AgentLayoutListMax))
	for _, id := range ids {
		if id > 0 && len(out) < AgentLayoutListMax && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// moveOpenLayout moves the things a page showed of an open list, within the list's bound.
func moveOpenLayout(saved, ids []int64) []int64 {
	shown := layoutIDs(ids)
	return BoundLayoutOrder(MoveLayoutOrder(saved, shown), shown, AgentLayoutListMax)
}

// moveClosedLayout moves the things a page showed of a closed list, whose order is stored complete.
func moveClosedLayout(known, saved, names []string) []string {
	return MoveLayoutOrder(CompleteLayoutOrder(known, saved), KnownLayoutNames(known, names))
}

func storedAgentLayout(ctx context.Context, userID int64) (AgentLayout, error) {
	value, err := user_model.GetUserSetting(ctx, userID, settingLayout)
	if err != nil {
		return AgentLayout{}, err
	}
	var layout AgentLayout
	if value == "" || json.Unmarshal([]byte(value), &layout) != nil {
		return AgentLayout{}, nil // a value that doesn't read is Anorak's layout
	}
	return layout, nil
}

// AgentLayoutOf is the person's layout, complete.
func AgentLayoutOf(ctx context.Context, userID int64) (AgentLayout, error) {
	layout, err := storedAgentLayout(ctx, userID)
	return layout.Full(), err
}

// LockAgentLayout runs one change of how the person arranged the side panels at a time.
func LockAgentLayout(ctx context.Context, userID int64, change func(context.Context) error) error {
	return globallock.LockAndDo(ctx, "anorak_agents_layout_"+strconv.FormatInt(userID, 10), change)
}

// ChangeAgentLayout applies one change to the person's layout and answers the layout after it. Changes of one person
// run one at a time, and each touches only its own list.
func ChangeAgentLayout(ctx context.Context, userID int64, change AgentLayoutChange) (layout AgentLayout, err error) {
	switch {
	case change.Kind == "move" && slices.Contains([]string{"cards", "sections", "repos", "pins"}, change.List):
	case change.Kind == "reset" && (change.Side == "task" || change.Side == "list"):
	case (change.Kind == "hide" || change.Kind == "show") && slices.Contains(AgentLayoutCards, change.Card):
	default:
		return layout, agentErr(http.StatusUnprocessableEntity, "invalid", "a change is {kind: move, list: cards or sections, names}, {kind: move, list: repos or pins, ids}, {kind: hide or show, card} or {kind: reset, side: task or list}")
	}
	err = LockAgentLayout(ctx, userID, func(ctx context.Context) error {
		if layout, err = storedAgentLayout(ctx, userID); err != nil {
			return err
		}
		switch {
		case change.Kind == "reset" && change.Side == "list":
			layout.List = AgentListLayout{}
		case change.Kind == "reset":
			layout.Task = AgentTaskLayout{}
		case change.Kind == "hide":
			layout.Task.Hidden = KnownLayoutNames(AgentLayoutCards, append(layout.Task.Hidden, change.Card))
		case change.Kind == "show":
			layout.Task.Hidden = slices.DeleteFunc(KnownLayoutNames(AgentLayoutCards, layout.Task.Hidden), func(name string) bool { return name == change.Card })
		case change.List == "repos":
			layout.List.Repos = moveOpenLayout(layout.List.Repos, change.IDs)
		case change.List == "pins":
			layout.List.Pins = moveOpenLayout(layout.List.Pins, change.IDs)
		case change.List == "sections":
			layout.List.Sections = moveClosedLayout(AgentLayoutSections, layout.List.Sections, change.Names)
		default:
			layout.Task.Order = moveClosedLayout(AgentLayoutCards, layout.Task.Order, change.Names)
		}
		return user_model.SetUserSettingJSON(ctx, userID, settingLayout, layout)
	})
	return layout.Full(), err
}
