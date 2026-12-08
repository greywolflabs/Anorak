// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"bytes"
	"fmt"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"
)

func layoutFiles(t *testing.T) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	for _, name := range []string{"build-test-deploy.yaml", "dev-flow.yaml", "nightly-deps.yaml", "deploy.yaml"} {
		_, content := readMockup(t, name)
		files[name] = content
	}
	content, err := os.ReadFile("testdata/edit/layouts.yaml")
	require.NoError(t, err)
	files["layouts.yaml"] = content
	files["layouts-crlf.yaml"] = bytes.ReplaceAll(content, []byte("\n"), []byte("\r\n"))
	files["no-final-newline.yaml"] = []byte("jobs:\n  a:\n    runs-on: x\n    steps:\n      - run: |\n          echo")
	return files
}

func TestNodeTreeRoundTripRewrites(t *testing.T) {
	for name, content := range layoutFiles(t) {
		var doc yaml.Node
		require.NoError(t, yaml.Unmarshal(content, &doc), name)
		out, err := yaml.Marshal(&doc)
		require.NoError(t, err, name)
		assert.NotEqual(t, string(content), string(out), "%s: a node-tree round trip rewrites the file, so edits splice instead", name)
	}
}

// TestExtents replaces each node's extent, one at a time, with a new scalar and checks the file then reads as before
// with only that node changed: the extent covers exactly the node's text.
func TestExtents(t *testing.T) {
	for name, content := range layoutFiles(t) {
		var doc yaml.Node
		require.NoError(t, yaml.Unmarshal(content, &doc), name)
		m, err := measure(newText(content), &doc)
		require.NoError(t, err, name)
		var nodes []*yaml.Node
		var collect func(n *yaml.Node)
		collect = func(n *yaml.Node) {
			nodes = append(nodes, n)
			for _, c := range n.Content {
				collect(c)
			}
		}
		collect(doc.Content[0])
		for i, n := range nodes {
			if holdsAnchor(n) || n.Kind == yaml.AliasNode && n.Alias.Kind == yaml.MappingNode {
				continue // later aliases need the anchor, and a merge needs a mapping
			}
			e, err := m.of(n)
			require.NoError(t, err, name)
			marker := fmt.Sprintf("zq%d", i)
			repl := marker
			if e.start == e.end {
				repl = " " + marker
				if content[e.start-1] != ':' {
					repl = ": " + marker
				}
			}
			edited := string(content[:e.start]) + repl + string(content[e.end:])
			var got yaml.Node
			if !assert.NoError(t, yaml.Unmarshal([]byte(edited), &got), "%s: node %d at %d:%d\n%s", name, i, n.Line, n.Column, edited) {
				continue
			}
			assert.NoError(t, sameExcept(doc.Content[0], got.Content[0], n, marker), "%s: node %d (%q) at %d:%d, extent %q", name, i, n.Value, n.Line, n.Column, content[e.start:e.end])
		}
	}
}

// sameExcept compares two trees, where target in a must have become a scalar with the value marker in b.
func sameExcept(a, b, target *yaml.Node, marker string) error {
	if a == target {
		if b.Kind != yaml.ScalarNode || b.Value != marker {
			return fmt.Errorf("line %d: want %s, got %q", b.Line, marker, b.Value)
		}
		return nil
	}
	if a.Kind != b.Kind || a.Value != b.Value || a.Tag != b.Tag || a.Anchor != b.Anchor || a.Style != b.Style || len(a.Content) != len(b.Content) {
		return fmt.Errorf("line %d: %q (%d children) became %q (%d children) at line %d", a.Line, a.Value, len(a.Content), b.Value, len(b.Content), b.Line)
	}
	for i := range a.Content {
		if err := sameExcept(a.Content[i], b.Content[i], target, marker); err != nil {
			return err
		}
	}
	return nil
}
