// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMaskValues(t *testing.T) {
	mask := maskValues([]string{"abc", "abcdef", `q"x`, ""})
	assert.Equal(t, "*** and ***", mask("abcdef and abc"), "a longer secret is hidden whole, whatever the order")
	assert.JSONEq(t, `{"t":"***"}`, mask(`{"t":"q\"x"}`), "also as JSON escapes it")
}
