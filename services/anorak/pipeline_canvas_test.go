// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"gitea.dev/modules/actions/jobparser"
	"gitea.dev/modules/anorak/pipeline"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCanvasEdits(t *testing.T) {
	const file = "pipelines/a.yaml"
	defaults := NewNodeDefaults{Label: "pmox-runner", Engine: "codex", Login: "alice", Callable: []string{"./deploy.yaml"}}
	apply := func(content string, ops ...FileEditOp) (string, string, error) {
		out, added, err := ApplyFileEdits(file, []byte(content), ops, defaults)
		return string(out), added, err
	}
	nodes := func(content string) map[string]pipeline.Node {
		g, err := pipeline.ParseGraph(file, []byte(content))
		require.NoError(t, err)
		out := map[string]pipeline.Node{}
		for _, n := range g.Nodes {
			out[n.ID] = n
		}
		return out
	}

	t.Run("add every kind", func(t *testing.T) {
		content := "jobs:\n  build:\n    runs-on: pmox-runner\n    steps:\n      - run: make\n"
		for _, kind := range []string{"job", "workflow", "agent", "prompt", "approval", "tool"} {
			out, added, err := apply(content, FileEditOp{Op: "add_node", Kind: kind, After: []string{"build"}, Uses: "./deploy.yaml"})
			require.NoError(t, err, kind)
			assert.Equal(t, kind, added)
			n := nodes(out)[kind]
			assert.Equal(t, pipeline.Kind(kind), n.Kind)
			assert.Equal(t, []string{"build"}, n.Needs)
			v, err := BuildNodeView(NodeViewInput{File: file, Content: []byte(out), Node: kind, Labels: pipeline.Labels{Known: true, Names: []string{"pmox-runner"}}})
			require.NoError(t, err, kind) // the node page opens it
			assert.Equal(t, pipeline.Kind(kind), v.Kind)
		}
		out, _, _ := apply(content, FileEditOp{Op: "add_node", Kind: "agent"})
		assert.Contains(t, out, "engine: codex")
		out, _, _ = apply(content, FileEditOp{Op: "add_node", Kind: "approval"})
		assert.Contains(t, out, "approvers: alice")
		out, _, _ = apply(content, FileEditOp{Op: "add_node", Kind: "job"})
		assert.Contains(t, out, "runs-on: pmox-runner")
	})

	t.Run("place nodes", func(t *testing.T) {
		content := "on: push\njobs:\n  build:\n    runs-on: pmox-runner\n    steps:\n      - run: make\n"
		out, added, err := apply(content, FileEditOp{Op: "add_node", Kind: "job", At: &pipeline.Point{X: -64, Y: 76}, Positions: map[string]pipeline.Point{"build": {X: -64}}})
		require.NoError(t, err)
		assert.Equal(t, &pipeline.Point{X: -64}, nodes(out)["build"].At)
		assert.Equal(t, &pipeline.Point{X: -64, Y: 76}, nodes(out)[added].At)
		wfs, err := jobparser.Parse([]byte(out))
		require.NoError(t, err, "Actions still reads it")
		assert.Len(t, wfs, 2)
		out, _, err = apply(out, FileEditOp{Op: "move_nodes", Positions: map[string]pipeline.Point{added: {X: 96, Y: 76}}})
		require.NoError(t, err)
		assert.Equal(t, &pipeline.Point{X: 96, Y: 76}, nodes(out)[added].At)
		out, _, err = apply(out, FileEditOp{Op: "clear_positions"})
		require.NoError(t, err)
		assert.NotContains(t, out, "anorak:at")
		_, _, err = apply(content, FileEditOp{Op: "move_nodes", Positions: map[string]pipeline.Point{"nope": {}}})
		assert.ErrorContains(t, err, "no node")
	})

	t.Run("free IDs", func(t *testing.T) {
		content := "jobs:\n  Job:\n    runs-on: x\n    steps:\n      - run: a\n  job-2:\n    runs-on: x\n    steps:\n      - run: a\n"
		_, added, err := apply(content, FileEditOp{Op: "add_node", Kind: "job"})
		require.NoError(t, err)
		assert.Equal(t, "job-3", added)
	})

	t.Run("add refusals", func(t *testing.T) {
		content := "jobs:\n  build:\n    runs-on: x\n    steps:\n      - run: a\n"
		_, _, err := apply(content, FileEditOp{Op: "add_node", Kind: "job", After: []string{"nope"}})
		assert.ErrorContains(t, err, "no node nope")
		_, _, err = apply(content, FileEditOp{Op: "add_node", Kind: "workflow", Uses: "./other.yaml"})
		assert.ErrorContains(t, err, "workflow_call")
		_, _, err = apply(content, FileEditOp{Op: "add_node", Kind: "workflow", Uses: "./" + file})
		assert.Error(t, err)
		_, _, err = apply(content, FileEditOp{Op: "add_node", Kind: "secret"})
		assert.ErrorContains(t, err, "no node kind")
		_, _, err = ApplyFileEdits(file, []byte(content), []FileEditOp{{Op: "add_node", Kind: "job"}}, NewNodeDefaults{})
		assert.ErrorContains(t, err, "add a runner")
	})

	t.Run("remove hands on needs", func(t *testing.T) {
		content := `jobs:
  build:
    runs-on: x
    steps:
      - run: a
  lint:
    runs-on: x
    steps:
      - run: a
  test:
    needs: [build, lint]
    runs-on: x
    steps:
      - run: a
  review:
    needs: [test, lint]
    runs-on: x
    steps:
      - run: a
  deploy:
    needs: test
    runs-on: x
    steps:
      - run: a
`
		out, _, err := apply(content, FileEditOp{Op: "remove_node", Node: "test"})
		require.NoError(t, err)
		got := nodes(out)
		assert.NotContains(t, got, "test")
		assert.Equal(t, []string{"build", "lint"}, got["review"].Needs) // lint once
		assert.Equal(t, []string{"build", "lint"}, got["deploy"].Needs)

		out, _, err = apply(content, FileEditOp{Op: "remove_node", Node: "build"})
		require.NoError(t, err)
		assert.Equal(t, []string{"lint"}, nodes(out)["test"].Needs)
	})

	t.Run("remove refused while read, nothing changed", func(t *testing.T) {
		content := `jobs:
  build:
    runs-on: x
    outputs:
      sha: ${{ steps.s.outputs.sha }}
    steps:
      - id: s
        run: a
  test:
    needs: build
    runs-on: x
    steps:
      - run: a
  deploy:
    needs: test
    if: needs.test.result == 'success'
    runs-on: x
    steps:
      - run: a
`
		out, _, err := apply(content, FileEditOp{Op: "remove_node", Node: "test"})
		assert.ErrorContains(t, err, "still read")
		assert.Empty(t, out)
		_, _, err = apply(content, FileEditOp{Op: "remove_node", Node: "nope"})
		assert.ErrorIs(t, err, ErrNodeGone)
	})

	t.Run("rename", func(t *testing.T) {
		content := "jobs:\n  build:\n    runs-on: x\n    steps:\n      - run: a\n  test:\n    needs: build\n    runs-on: x\n    steps:\n      - run: a\n"
		out, _, err := apply(content, FileEditOp{Op: "rename_node", Node: "build", To: "compile"})
		require.NoError(t, err)
		assert.Equal(t, []string{"compile"}, nodes(out)["test"].Needs)
		_, _, err = apply(content, FileEditOp{Op: "rename_node", Node: "build", To: "test"})
		assert.Error(t, err)
	})

	t.Run("wires", func(t *testing.T) {
		content := "jobs:\n  build:\n    runs-on: x\n    steps:\n      - run: a\n  test:\n    needs: build\n    runs-on: x\n    steps:\n      - run: a\n  review:\n    needs: test\n    runs-on: x\n    steps:\n      - run: a\n  lint:\n    runs-on: x\n    steps:\n      - run: a\n"
		out, _, err := apply(content, FileEditOp{Op: "add_need", Node: "review", Need: "lint"})
		require.NoError(t, err)
		assert.Equal(t, []string{"test", "lint"}, nodes(out)["review"].Needs)
		same, _, err := apply(content, FileEditOp{Op: "add_need", Node: "test", Need: "build"})
		require.NoError(t, err)
		assert.Equal(t, content, same, "an existing wire changes nothing")

		_, _, err = apply(content, FileEditOp{Op: "add_need", Node: "build", Need: "review"})
		assert.EqualError(t, err, "this would make a loop: build → test → review → build")
		_, _, err = apply(content, FileEditOp{Op: "add_need", Node: "test", Need: "test"})
		assert.EqualError(t, err, "this would make a loop: test → test")
		_, _, err = apply(content, FileEditOp{Op: "add_need", Node: "test", Need: "nope"})
		assert.ErrorContains(t, err, "no node nope")

		out, _, err = apply(content, FileEditOp{Op: "remove_need", Node: "review", Need: "test"})
		require.NoError(t, err)
		assert.Empty(t, nodes(out)["review"].Needs)
		same, _, err = apply(content, FileEditOp{Op: "remove_need", Node: "lint", Need: "build"})
		require.NoError(t, err)
		assert.Equal(t, content, same)
		_, _, err = apply(content, FileEditOp{Op: "remove_need", Node: "nope", Need: "build"})
		assert.ErrorIs(t, err, ErrNodeGone)
	})

	t.Run("runner label", func(t *testing.T) {
		assert.Equal(t, "b", RunnerLabel(pipeline.Labels{Names: []string{"a", "b", "b", "anorak", "anorak", "anorak"}}))
		assert.Equal(t, "a", RunnerLabel(pipeline.Labels{Names: []string{"b", "a"}}))
		assert.Empty(t, RunnerLabel(pipeline.Labels{}))
	})
}
