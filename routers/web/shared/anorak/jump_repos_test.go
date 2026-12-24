// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"gitea.dev/modules/util"

	"github.com/stretchr/testify/assert"
)

func TestJumpTier(t *testing.T) {
	for _, c := range []struct {
		q, owner, name string
		tier           int
	}{
		{"webapp", "alex", "webapp", 1},
		{"WebA", "alex", "webapp", 2},
		{"al", "Alex", "webapp", 3},
		{"bap", "alex", "webapp", 4},
		{"lex", "alex", "webapp", 4},
		{"alex/webapp", "Alex", "webapp", 1},
		{"alex/web", "alex", "webapp", 3},
		{"alex/", "alex", "webapp", 3},
		{"lex/web", "alex", "webapp", 4},
		{"/web", "alex", "webapp", 4},
		{"x/app", "alex", "webapp", 0},
		{"api", "alex", "webapp", 0},
	} {
		j, ok := parseJumpName(c.q)
		assert.True(t, ok)
		assert.Equal(t, c.tier, j.tier(c.owner, c.name), c.q)
		assert.Len(t, j.conds(), util.Iif(j.slash, 3, 4), c.q) // a name holds no slash: none starts with one
	}
	_, ok := parseJumpName("a/b/c")
	assert.False(t, ok, "a name holds no slash")
}

func TestSplitParts(t *testing.T) {
	owner, name := splitParts(markParts("alex/webapp", "x/we"), len("alex")+1)
	assert.Equal(t, []JumpPart{{Text: "ale"}, {Text: "x/", Mark: true}}, owner)
	assert.Equal(t, []JumpPart{{Text: "we", Mark: true}, {Text: "bapp"}}, name)
	owner, name = splitParts(markParts("alex/webapp", "zz"), len("alex")+1)
	assert.Equal(t, []JumpPart{{Text: "alex/"}}, owner)
	assert.Equal(t, []JumpPart{{Text: "webapp"}}, name)
}
