// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"os"
	"slices"
	"strings"
	"testing"

	"gitea.dev/modules/anorak/pipeline"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const nodeEditorFile = `on: workflow_call
jobs:
  build:
    runs-on: pmox-runner
    outputs:
      sha: ${{ steps.s.outputs.sha }}
    steps:
      - uses: actions/setup-go@v5
        with:
          go-version: '1.25'
      - id: s
        run: make build
  test:
    needs: build
    runs-on: pmox-runner
    env: {A: b}
    steps:
      - run: make test
  lint:
    runs-on: pmox-runner
    steps:
      - run: make lint
  deploy:
    needs: [test, lint]
    if: failure()
    runs-on: pmox-runner
    steps:
      - run: ./deploy.sh
  review:
    needs: test
    runs-on: anorak
    steps:
      - uses: anorak/approval@v1
        with:
          approvers: alice
`

func TestNodeEditor(t *testing.T) {
	view := func(content, node string) *NodeView {
		v, err := BuildNodeView(NodeViewInput{File: "pipelines/a.yaml", Content: []byte(content), Node: node, Labels: pipeline.Labels{Known: true, Names: []string{"pmox-runner", "big"}}})
		require.NoError(t, err)
		return v
	}

	test := view(nodeEditorFile, "test")
	assert.Equal(t, []string{"lint"}, test.MayNeed, "not itself, its needs or the nodes that need it")
	assert.Equal(t, []string{"env"}, test.ExtraKeys)
	assert.Equal(t, "pmox-runner", test.Job.RunsOn)
	assert.Equal(t, []string{"big", "pmox-runner"}, test.Job.Labels)
	var exprs []string
	for _, v := range test.Values {
		if v.Node != "" {
			exprs = append(exprs, v.Expr)
		}
	}
	assert.Equal(t, []string{"needs.build.outputs.sha"}, exprs)

	deploy := view(nodeEditorFile, "deploy")
	assert.True(t, deploy.IfRaw, "failure() reads every ancestor, so it stays YAML")
	var further []string
	for _, v := range deploy.Values {
		if v.Node != "" && !v.Direct {
			further = append(further, v.Expr)
		}
	}
	assert.Equal(t, []string{"needs.build.outputs.sha"}, further, "build is further up, through test")

	build := view(nodeEditorFile, "build")
	require.Len(t, build.Job.Steps, 2)
	assert.Equal(t, "go-version", build.Job.Steps[0].With[0].Name)
	assert.Equal(t, "1.25", build.Job.Steps[0].With[0].Value)

	review := view(nodeEditorFile, "review")
	assert.Equal(t, "approvers", review.Inputs[0].Name)
	assert.Equal(t, "alice", review.Inputs[0].Value)
	for _, v := range review.Values {
		assert.NotEqual(t, "review", v.Node, "a node offers no values of its own")
	}

	edited, err := ApplyNodeEdits([]byte(nodeEditorFile), "deploy", []NodeEditOp{
		{Op: "set_if", Rows: []pipeline.CondRow{{Node: "test", Op: pipeline.CondFailed}}},
		{Op: "set_field", Field: "timeout-minutes", Value: "45"},
	})
	require.NoError(t, err)
	deploy = view(string(edited), "deploy")
	assert.Equal(t, []pipeline.CondRow{{Node: "test", Op: pipeline.CondFailed}}, deploy.IfRows)
	assert.Equal(t, "45", deploy.Job.Timeout)
	assert.Contains(t, deploy.YAML, "if: ${{ !cancelled() && needs.test.result == 'failure' }}")

	_, err = ApplyNodeEdits([]byte(nodeEditorFile), "deploy", []NodeEditOp{{Op: "replace_node", Text: "  ship:\n    runs-on: x"}})
	require.EqualError(t, err, `the YAML names "ship"; rename deploy on the canvas instead`)
	_, err = ApplyNodeEdits([]byte(nodeEditorFile), "deploy", []NodeEditOp{{Op: "nope"}})
	require.Error(t, err)
	_, err = ApplyNodeEdits([]byte(nodeEditorFile), "deploy", make([]NodeEditOp, MaxNodeEditOps+1))
	require.Error(t, err)
	_, err = ApplyNodeEdits([]byte(nodeEditorFile), "deploy", []NodeEditOp{{Op: "set_field", Field: "name", Value: strings.Repeat("x", MaxPipelineFileSize)}})
	require.ErrorIs(t, err, ErrPipelineFileTooLarge)
	noRunners, err := BuildNodeView(NodeViewInput{File: "pipelines/a.yaml", Content: []byte(nodeEditorFile), Node: "lint"})
	require.NoError(t, err)
	assert.NotNil(t, noRunners.Job.Labels, "the form reads a list, never null")
	_, err = BuildNodeView(NodeViewInput{File: "pipelines/a.yaml", Content: []byte(nodeEditorFile), Node: "gone"})
	require.ErrorIs(t, err, ErrNodeGone)
}

func TestNodeEditorBuiltinCards(t *testing.T) {
	const file = `on: workflow_call
jobs:
  review:
    runs-on: anorak
    steps:
      - uses: anorak/agent@v1
        with:
          engine: claude
          prompt: Review it
          outputs: |
            verdict: text
          fail-if: outputs.verdict == 'fail'
  comment:
    needs: review
    runs-on: anorak
    steps:
      - uses: anorak/tool@v1
        with:
          tool: read_pull_request
          number: '3'
          extra: x
  approve:
    needs: comment
    runs-on: anorak
    steps:
      - uses: anorak/approval@v1
        with:
          approvers: alice
`
	view := func(content, node string) *NodeView {
		v, err := BuildNodeView(NodeViewInput{File: "pipelines/a.yaml", Content: []byte(content), Node: node})
		require.NoError(t, err)
		return v
	}

	review := view(file, "review")
	assert.Equal(t, []pipeline.CondRow{{Output: "verdict", Op: pipeline.CondEquals, Value: "fail"}}, review.FailIfRows)
	assert.False(t, review.FailIfRaw)

	comment := view(file, "comment")
	var names []string
	for _, in := range comment.Inputs {
		names = append(names, in.Name)
		if in.Name == "number" {
			assert.True(t, in.ToolField)
			assert.Equal(t, "3", in.Value)
		}
		assert.Equal(t, in.Name == "extra", in.Extra, in.Name)
	}
	assert.Equal(t, []string{"tool", "runs-as", "when-no-starter", "number", "extra"}, names, "the registry's inputs, the tool's fields, then the rest")

	var outs []string
	for _, v := range view(file, "approve").Values {
		if v.Node == "comment" {
			outs = append(outs, v.Output)
		}
	}
	tool, _ := pipeline.LookupTool("read_pull_request")
	assert.Equal(t, tool.Outputs, outs, "a tool node returns its tool's outputs")

	edited, err := ApplyNodeEdits([]byte(file), "review", []NodeEditOp{{Op: "set_fail_if", Rows: []pipeline.CondRow{{Output: "verdict", Op: pipeline.CondIsNot, Value: "pass"}}}})
	require.NoError(t, err)
	assert.Contains(t, string(edited), "fail-if: outputs.verdict != 'pass'")
	boolFile := strings.Replace(file, "verdict: text\n", "verdict: text\n            passed: boolean\n", 1)
	edited, err = ApplyNodeEdits([]byte(boolFile), "review", []NodeEditOp{{Op: "set_fail_if", Rows: []pipeline.CondRow{{Output: "passed", Op: pipeline.CondEquals, Value: "false"}}}})
	require.NoError(t, err)
	assert.Contains(t, string(edited), "fail-if: outputs.passed == false", "a boolean compares with a bare false")
	edited, err = ApplyNodeEdits(edited, "review", []NodeEditOp{{Op: "set_fail_if", Rows: []pipeline.CondRow{}}})
	require.NoError(t, err)
	assert.NotContains(t, string(edited), "fail-if")
}

func TestNodeEditorCustomNode(t *testing.T) {
	const file = "on: workflow_call\njobs:\n  notes:\n    runs-on: anorak\n    steps:\n      - uses: ./nodes/notes.yaml\n        with: {changes: fixed it, colour: red, when-no-starter: alice}\n"
	read := func(p string) ([]byte, error) {
		if p == "nodes/notes.yaml" {
			return []byte("name: Release notes\ninputs:\n  changes: {type: text, required: true}\n  audience: {type: choice, options: [users, developers], default: users}\nruns:\n  using: anorak/prompt@v1\n  with: {engine: claude, prompt: '${{ inputs.changes }} ${{ inputs.audience }}'}\n"), nil
		}
		return nil, os.ErrNotExist
	}
	v, err := BuildNodeView(NodeViewInput{File: "pipelines/a.yaml", Content: []byte(file), Node: "notes", Read: read})
	require.NoError(t, err)
	assert.Equal(t, &NodeFileRef{Path: "nodes/notes.yaml", Title: "Release notes", Kind: pipeline.KindPrompt, Outputs: []string{"summary"}}, v.NodeFile, "no outputs returns summary")
	var names []string
	for _, in := range v.Inputs {
		names = append(names, in.Name)
	}
	assert.Equal(t, []string{"changes", "audience", "runs-as", "when-no-starter", "colour"}, names, "the file's inputs, Run as, then the keys it doesn't declare")
	assert.Equal(t, "fixed it", v.Inputs[0].Value)
	assert.Equal(t, []string{"users", "developers"}, v.Inputs[1].Choices)
	assert.True(t, v.Inputs[4].Extra)
	assert.True(t, slices.ContainsFunc(v.Findings, func(f NodeFinding) bool {
		return f.Field == "jobs.notes.steps[0].with.colour" && f.Message == "isn't an input of nodes/notes.yaml"
	}), "%v", v.Findings)

	v, err = BuildNodeView(NodeViewInput{File: "pipelines/a.yaml", Content: []byte(file), Node: "notes", Read: func(string) ([]byte, error) { return nil, os.ErrNotExist }})
	require.NoError(t, err)
	assert.Equal(t, "nodes/notes.yaml isn't in this branch", v.NodeFile.Problem)
}

func TestNodeFileForm(t *testing.T) {
	src, err := os.ReadFile("../../modules/anorak/pipeline/testdata/nodes/security-review.yaml")
	require.NoError(t, err)
	got, err := ApplyNodeFileEdits(src, []NodeFileEditOp{
		{Op: "set_fail_if", Rows: []pipeline.CondRow{{Output: "verdict", Op: pipeline.CondIsNot, Value: "pass"}}},
		{Op: "set_input", ID: "fail-on", Key: "default", Value: "medium"},
	})
	require.NoError(t, err)
	assert.Equal(t, strings.NewReplacer("fail-if: outputs.verdict == 'fail'", "fail-if: outputs.verdict != 'pass'", "default: high", "default: medium").Replace(string(src)), string(got))
	_, err = ApplyNodeFileEdits(src, []NodeFileEditOp{{Op: "set_meta", Field: "using"}})
	require.EqualError(t, err, "using isn't name or description")

	v := BuildNodeFileView("nodes/security-review.yaml", got)
	assert.Equal(t, "Security review", v.Name)
	assert.Equal(t, []pipeline.CondRow{{Output: "verdict", Op: pipeline.CondIsNot, Value: "pass"}}, v.FailIfRows)
	assert.Equal(t, "inputs.pr", v.Values[0].Expr)
	names := []string{}
	for _, f := range v.Fields {
		names = append(names, f.Name)
	}
	assert.Contains(t, names, "engine")
	assert.NotContains(t, names, "runs-as", "a node file sets no Runs as")
	assert.NotContains(t, names, "secrets")
	assert.Empty(t, BuildNodeFileView("nodes/x.yaml", []byte("- a")).Fields)
	assert.NotEmpty(t, BuildNodeFileView("nodes/x.yaml", []byte("- a")).YAMLError)
}
