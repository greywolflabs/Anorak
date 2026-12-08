// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package builtin

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTaskLogPlain(t *testing.T) {
	tl := &taskLog{mask: newMasker("admin1", "s3cret")}
	tl.printf("Runs as %s in %s with %s", Plain("admin1"), Plain("https://x/admin1/app/agents/7"), "admin1 s3cret")
	assert.Equal(t, "Runs as admin1 in https://x/admin1/app/agents/7 with *** ***", tl.pending[0].Content, "a secret equal to a name masks only the other arguments")

	tl = &taskLog{mask: newMasker("\uE000", "admin1")}
	tl.printf("%s: %s %03d", Plain("admin1"), "a\uE000b", 7)
	assert.Equal(t, "admin1: a***b 007", tl.pending[0].Content, "the other arguments keep their verbs")
}

func TestTaskLogLines(t *testing.T) {
	tl := &taskLog{mask: newMasker("s3cret")}
	tl.printf("%s", "first s3cret.\nsecond line")
	require.Len(t, tl.pending, 2)
	assert.Equal(t, "first ***.", tl.pending[0].Content)
	assert.Equal(t, "second line", tl.pending[1].Content)
}
