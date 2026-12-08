// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPositionEdits(t *testing.T) {
	const placed = "jobs:\n  # builds it\n  # anorak:at 1,2\n  a:\n    runs-on: x\n    steps:\n      - run: a\n\n  # anorak:at 9,9\n\n  b:\n    runs-on: x\n    steps:\n      - run: b # anorak:at 5,5\n"
	const dup = "jobs:\n  # anorak:at 1,2\n  # note\n  # anorak:at 3,4\n  a:\n    runs-on: x\n    steps:\n      - run: a\n"
	move := func(at map[string]Point) func([]byte) ([]byte, error) {
		return func(c []byte) ([]byte, error) { return SetPositions(c, at) }
	}
	runEditCases(t, []editCase{
		{"place the first job", twoJobs, move(map[string]Point{"a": {-64, 0}}), []string{"jobs:\n  a:", "jobs:\n  # anorak:at -64,0\n  a:"}},
		{"place two jobs", twoJobs, move(map[string]Point{"a": {0, 0}, "b": {150, 76}}), []string{"  a:", "  # anorak:at 0,0\n  a:", "  b:", "  # anorak:at 150,76\n  b:"}},
		{"move a placed job, keeping its comment", placed, move(map[string]Point{"a": {30, 40}}), []string{"  # anorak:at 1,2\n  a:", "  # anorak:at 30,40\n  a:"}},
		{"a marker past a blank line isn't the job's", placed, move(map[string]Point{"b": {7, 8}}), []string{"\n  b:", "\n  # anorak:at 7,8\n  b:"}},
		{"stale markers go too", dup, move(map[string]Point{"a": {5, 6}}), []string{"  # anorak:at 1,2\n  # note\n  # anorak:at 3,4\n  a:", "  # note\n  # anorak:at 5,6\n  a:"}},
		{"tidy up", placed, ClearPositions, []string{"  # builds it\n  # anorak:at 1,2\n", "  # builds it\n"}},
		{"tidy up stale markers", dup, ClearPositions, []string{"  # anorak:at 1,2\n  # note\n  # anorak:at 3,4\n", "  # note\n"}},
		{
			"add a placed node", twoJobs,
			func(c []byte) ([]byte, error) {
				return AddNode(c, NewNode{ID: "c", RunsOn: "x", Steps: []NewStep{{Run: "c"}}, At: &Point{16, 152}})
			},
			[]string{"      - run: b\n", "      - run: b\n  # anorak:at 16,152\n  c:\n    runs-on: x\n    steps:\n      - run: c\n"},
		},
		{"remove a placed node", placed, func(c []byte) ([]byte, error) { return RemoveNode(c, "a") }, []string{"  # builds it\n  # anorak:at 1,2\n  a:\n    runs-on: x\n    steps:\n      - run: a\n", ""}},
		{"rename keeps the spot", placed, func(c []byte) ([]byte, error) { return RenameNode(c, "a", "c") }, []string{"  a:", "  c:"}},
	}, true)

	t.Run("no final newline", func(t *testing.T) {
		out, err := SetPositions([]byte("jobs:\n  a:\n    runs-on: x\n    steps:\n      - run: a"), map[string]Point{"a": {1, 1}})
		require.NoError(t, err)
		assert.Equal(t, "jobs:\n  # anorak:at 1,1\n  a:\n    runs-on: x\n    steps:\n      - run: a", string(out))
	})

	t.Run("read", func(t *testing.T) {
		at := func(content string) map[string]*Point {
			g, _ := ParseGraph("a.yaml", []byte(content))
			require.NotNil(t, g)
			out := map[string]*Point{}
			for _, n := range g.Nodes {
				out[n.ID] = n.At
			}
			return out
		}
		assert.Equal(t, map[string]*Point{"a": {1, 2}, "b": nil}, at(placed))
		assert.Equal(t, map[string]*Point{"a": {3, 4}}, at(dup), "the nearest marker wins")
		assert.Nil(t, at("jobs:\n  # anorak:at 1,99999\n  a:\n    runs-on: x\n")["a"], "out of range")
		assert.Equal(t, &Point{1, 2}, at("jobs:\n  # anorak:at 1,99999\n  # anorak:at 1,2\n  # anorak:at nope\n  a:\n    runs-on: x\n")["a"], "a malformed one is skipped")
		assert.Nil(t, at("jobs:\n# anorak:at 1,2\n  a:\n    runs-on: x\n")["a"], "another indentation")
		assert.Nil(t, at("jobs: {a: {runs-on: x}}\n")["a"])
	})

	t.Run("refusals", func(t *testing.T) {
		_, err := SetPositions([]byte("jobs: {a: {runs-on: x, steps: [{run: a}]}}\n"), map[string]Point{"a": {1, 1}})
		assert.ErrorContains(t, err, "flow style")
		_, err = SetPositions([]byte(twoJobs), map[string]Point{"nope": {1, 1}})
		assert.ErrorContains(t, err, "no node")
		_, err = SetPositions([]byte(twoJobs), map[string]Point{"a": {MaxPointX + 1, 0}})
		assert.ErrorContains(t, err, "canvas spot")
		_, err = SetPositions([]byte(twoJobs), map[string]Point{"a": {0, -1}})
		assert.ErrorContains(t, err, "canvas spot")
		_, err = AddNode([]byte(twoJobs), NewNode{ID: "c", RunsOn: "x", Steps: []NewStep{{Run: "c"}}, At: &Point{0, MaxPointY + 1}})
		assert.ErrorContains(t, err, "canvas spot")
		out, err := ClearPositions([]byte("jobs: {a: {runs-on: x}}\n"))
		require.NoError(t, err)
		assert.Equal(t, "jobs: {a: {runs-on: x}}\n", string(out))
	})

	t.Run("Edit in YAML", func(t *testing.T) {
		text, err := NodeText([]byte(placed), "a")
		require.NoError(t, err)
		assert.Equal(t, "  # builds it\n  a:\n    runs-on: x\n    steps:\n      - run: a", text, "the pane leaves the spot out")
		out, err := ReplaceNode([]byte(placed), "a", "  # builds it\n  a:\n    runs-on: y\n    steps:\n      - run: a")
		require.NoError(t, err)
		assert.Contains(t, string(out), "  # builds it\n  # anorak:at 1,2\n  a:\n    runs-on: y\n", "the spot is kept")
		out, err = ReplaceNode([]byte(placed), "a", "  # anorak:at 7,7\n  a:\n    runs-on: y\n    steps:\n      - run: a")
		require.NoError(t, err)
		assert.Contains(t, string(out), "jobs:\n  # anorak:at 7,7\n  a:\n", "a spot written in the pane wins")
		out, err = ReplaceNode([]byte(placed), "a", "  # anorak:at 7,7\n\n  a:\n    runs-on: y\n    steps:\n      - run: a")
		require.NoError(t, err)
		assert.Contains(t, string(out), "  # anorak:at 7,7\n\n  # anorak:at 1,2\n  a:\n", "a marker past a blank line isn't the node's")
		out, err = ReplaceNode([]byte(placed), "a", "    # anorak:at 7,7\n  a:\n    runs-on: y\n    steps:\n      - run: a")
		require.NoError(t, err)
		assert.Contains(t, string(out), "    # anorak:at 7,7\n  # anorak:at 1,2\n  a:\n", "nor one at another indentation")
		out, err = ReplaceNode([]byte(twoJobs), "a", "  a:\n    runs-on: y\n    steps:\n      - run: a")
		require.NoError(t, err)
		assert.NotContains(t, string(out), "anorak:at")
	})
}
