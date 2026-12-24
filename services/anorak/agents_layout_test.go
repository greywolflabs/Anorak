// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAgentLayoutOrders(t *testing.T) {
	known := strings.Fields("a b c d e")
	order := strings.Fields

	// completing an order: a missing name goes after the nearest one before it in the known order
	assert.Equal(t, order("d e a b c"), CompleteLayoutOrder(known, order("d a")))
	assert.Equal(t, order("a c d e b"), CompleteLayoutOrder(known, order("c b")))
	assert.Equal(t, known, CompleteLayoutOrder(known, nil))
	assert.Equal(t, order("b c d e a"), CompleteLayoutOrder(known, order("b x b a")), "unknown and repeated names are dropped")

	// the move rule: the shown things take their own places in the order sent, the others keep theirs
	assert.Equal(t, order("E A C B D"), MoveLayoutOrder(order("A B C D E"), order("E A B D")))
	assert.Equal(t, order("A B C"), MoveLayoutOrder(order("A B C"), nil))
	assert.Equal(t, order("B N A C"), MoveLayoutOrder(order("A B C"), order("B N A")), "a new thing goes after the one sent before it")
	assert.Equal(t, order("N A B C"), MoveLayoutOrder(order("A B C"), order("N A")), "or at the front when it was sent first")

	// the bound: the ones not on the page go first, from the end
	ids := make([]int64, AgentLayoutListMax+3)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	last := int64(len(ids))
	bound := BoundLayoutOrder(ids, []int64{last, last - 2}, AgentLayoutListMax)
	assert.Len(t, bound, AgentLayoutListMax)
	assert.Equal(t, []int64{last - 5, last - 2, last}, bound[len(bound)-3:], "the ones on the page stay")
	assert.Equal(t, ids[:5], BoundLayoutOrder(ids[:5], nil, AgentLayoutListMax))

	// a list drawn in a saved order: new things on top as they come, a saved one that isn't listed skipped
	listed := []int64{1, 2, 3, 4, 5}
	SortLayoutOrder(listed, []int64{5, 9, 2, 3}, func(id int64) int64 { return id })
	assert.Equal(t, []int64{1, 4, 5, 2, 3}, listed)
	SortLayoutOrder(listed, nil, func(id int64) int64 { return id })
	assert.Equal(t, []int64{1, 4, 5, 2, 3}, listed, "no saved order")
	assert.Equal(t, []int64{4, 1}, layoutIDs([]int64{4, 0, -2, 1, 4}))
	assert.Len(t, layoutIDs(ids), AgentLayoutListMax)

	full := AgentLayout{Task: AgentTaskLayout{Order: []string{"pull", "issues"}, Hidden: []string{"commits", "nope", "commits"}}}.Full()
	assert.Equal(t, order("artifacts epic pull ci upstream runs agents context mcp issues repos project branch commits changes"), full.Task.Order)
	assert.Equal(t, []string{"commits"}, full.Task.Hidden)
	assert.Equal(t, AgentLayoutSections, full.List.Sections)
}
