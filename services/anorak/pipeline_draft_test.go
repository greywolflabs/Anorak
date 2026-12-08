// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNodeMarks(t *testing.T) {
	base := "on: push\njobs:\n  build:\n    runs-on: x\n    steps:\n      - run: make\n  test:\n    needs: build\n    runs-on: x\n    steps:\n      - run: make test\n  old:\n    runs-on: x\n    steps:\n      - run: true\n"
	cur := "on: push\njobs:\n  # anorak:at 300,40\n  build:\n    runs-on: x\n    steps:\n      - run: make\n  test:\n    needs: build\n    runs-on: x\n    steps:\n      - run: make test\n      - run: make lint\n  review:\n    needs: build\n    runs-on: x\n    steps:\n      - run: true\n"
	m := NodeMarks("p.yaml", []byte(base), []byte(cur))
	assert.Equal(t, map[string]string{"test": "changed", "review": "new"}, m.Nodes, "a moved card is no change")
	assert.Equal(t, []string{"old"}, m.Removed)
	assert.Empty(t, NodeMarks("p.yaml", []byte(base), []byte(base)).Nodes)
}
