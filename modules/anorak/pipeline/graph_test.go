// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"fmt"
	"os"
	"path"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func readMockup(t *testing.T, name string) (string, []byte) {
	t.Helper()
	content, err := os.ReadFile("testdata/pipelines/" + name)
	require.NoError(t, err)
	return path.Join("pipelines", name), content
}

func parseMockup(t *testing.T, name string) *Graph {
	t.Helper()
	p, content := readMockup(t, name)
	g, err := ParseGraph(p, content)
	require.NoError(t, err)
	return g
}

func TestParseGraphMockup(t *testing.T) {
	kinds := func(g *Graph) map[string]Kind {
		m := map[string]Kind{}
		for _, n := range g.Nodes {
			m[n.ID] = n.Kind
		}
		return m
	}
	node := func(g *Graph, id string) Node {
		for _, n := range g.Nodes {
			if n.ID == id {
				return n
			}
		}
		t.Fatalf("no node %s", id)
		return Node{}
	}

	g := parseMockup(t, "build-test-deploy.yaml")
	assert.Equal(t, "build-test-deploy", g.Name)
	assert.Equal(t, "Build, test, AI review, deploy after approval", g.Description)
	assert.True(t, g.Called)
	assert.Equal(t, map[string]Kind{"build": KindJob, "test": KindJob, "lint": KindJob, "review": KindAgent, "comment": KindTool, "approve": KindApproval, "deploy": KindWorkflow}, kinds(g))
	assert.Equal(t, []string{"test", "lint"}, node(g, "review").Needs)
	assert.Equal(t, "pipelines/deploy.yaml", node(g, "deploy").Uses)
	assert.Equal(t, "anorak/agent@v1", node(g, "review").Uses)
	assert.Equal(t, []string{"verdict", "notes"}, entryKeys(node(g, "review").Outputs))
	assert.Equal(t, []string{"coverage"}, entryKeys(node(g, "test").Outputs))
	assert.Equal(t, "report", node(g, "test").Steps[3].ID)
	assert.Contains(t, g.Wires, Wire{From: "review", To: "comment", Label: "if review failed", Dashed: true})
	assert.Contains(t, g.Wires, Wire{From: "review", To: "approve"})

	g = parseMockup(t, "deploy.yaml")
	assert.Equal(t, []Param{{Name: "environment", Type: ParamString, HasDefault: true, Default: "production"}}, g.CallInputs)
	assert.Empty(t, g.DispatchInputs)

	g = parseMockup(t, "dev-flow.yaml")
	assert.Equal(t, KindWorkflow, kinds(g)["ci"])
	assert.Equal(t, []string{"code", "ci"}, node(g, "pr-review").Needs)

	g = parseMockup(t, "nightly-deps.yaml")
	assert.Equal(t, KindPrompt, kinds(g)["summarize"])
	assert.Equal(t, []string{"body"}, entryKeys(node(g, "summarize").Outputs))

	explain := func(outputs string) Node {
		g, err := ParseGraph("x.yaml", []byte("jobs:\n  a:\n    runs-on: anorak\n    steps:\n      - uses: anorak/prompt@v1\n        with: {engine: claude, prompt: hi, explain: true"+outputs+"}\n"))
		require.NoError(t, err)
		return node(g, "a")
	}
	assert.Equal(t, map[string]string{"summary": "text", "reason": "text"}, OutputTypesOf(explain("").Outputs), "no outputs returns summary, and explain adds reason")
	assert.Equal(t, map[string]string{"passed": "boolean", "reason": "text"}, OutputTypesOf(explain(", outputs: 'passed: boolean'").Outputs))
	assert.Equal(t, map[string]string{"reason": "number"}, OutputTypesOf(explain(", outputs: 'reason: number'").Outputs), "a declared reason stays as declared")
}

func TestParseGraphSpans(t *testing.T) {
	p, content := readMockup(t, "build-test-deploy.yaml")
	g, err := ParseGraph(p, content)
	require.NoError(t, err)
	lines := strings.Split(string(content), "\n")
	lineOf := func(text string) int {
		for i, l := range lines {
			if l == text {
				return i + 1
			}
		}
		t.Fatalf("no line %q", text)
		return 0
	}
	for i, n := range g.Nodes {
		assert.Equal(t, Pos{lineOf("  " + n.ID + ":"), 3}, n.Span.Start, n.ID)
		if i+1 < len(g.Nodes) {
			assert.Equal(t, g.Nodes[i+1].Span.Start, n.Span.End, n.ID)
		}
	}
	assert.Equal(t, Pos{len(lines), 1}, g.Nodes[len(g.Nodes)-1].Span.End, "the last node runs to the end of the file")
	assert.Equal(t, Pos{2, 3}, endPos("a\nbc"))
	assert.Equal(t, Pos{1, 3}, endPos("é→"))
}

func TestSource(t *testing.T) {
	src := "jobs:\n  a:\n    runs-on: x\n    steps:\n      - run: echo }\n  b: {runs-on: y}\n  c:\n    runs-on: z"
	g, err := ParseGraph("pipelines/x.yaml", []byte(src))
	require.NoError(t, err)
	got := map[string]string{}
	for _, n := range g.Nodes {
		got[n.ID] = n.Source([]byte(src))
	}
	assert.Equal(t, map[string]string{
		"a": "  a:\n    runs-on: x\n    steps:\n      - run: echo }", // a block job keeps its own brackets
		"b": "  b: {runs-on: y}",
		"c": "  c:\n    runs-on: z", // the last job, at a file end with no newline
	}, got)

	flow := "jobs: {a: {runs-on: x}, b: {runs-on: y}}\n"
	g, err = ParseGraph("pipelines/x.yaml", []byte(flow))
	require.NoError(t, err)
	assert.Equal(t, "a: {runs-on: x}", g.Nodes[0].Source([]byte(flow)))
	assert.Equal(t, "b: {runs-on: y}", g.Nodes[1].Source([]byte(flow)), "the last entry stops before the parent's brace")

	multiline := "jobs: {\n  build: {runs-on: x}\n}\n"
	g, err = ParseGraph("pipelines/x.yaml", []byte(multiline))
	require.NoError(t, err)
	assert.Equal(t, "  build: {runs-on: x}", g.Nodes[0].Source([]byte(multiline)), "a flow mapping over several lines")

	quoted := "jobs: {\n  build: {runs-on: x, name: \"{\", tag: 'a]'} # }\n}\n"
	g, err = ParseGraph("pipelines/x.yaml", []byte(quoted))
	require.NoError(t, err)
	assert.Equal(t, `  build: {runs-on: x, name: "{", tag: 'a]'} # }`, g.Nodes[0].Source([]byte(quoted)), "brackets in quotes and comments aren't syntax")

	closer := "jobs: {build: {runs-on: x, name: \"}\"}, test: {runs-on: x, name: \"{\"}}\n"
	g, err = ParseGraph("pipelines/x.yaml", []byte(closer))
	require.NoError(t, err)
	assert.Equal(t, `build: {runs-on: x, name: "}"}`, g.Nodes[0].Source([]byte(closer)))
	assert.Equal(t, `test: {runs-on: x, name: "{"}`, g.Nodes[1].Source([]byte(closer)), "a quoted bracket keeps no parent brace")

	plain := "jobs: {build: {runs-on: x, name: don't}}\n"
	g, err = ParseGraph("pipelines/x.yaml", []byte(plain))
	require.NoError(t, err)
	assert.Equal(t, "build: {runs-on: x, name: don't}", g.Nodes[0].Source([]byte(plain)), "an apostrophe inside a plain scalar opens no quote")
}

func TestParseGraphAliases(t *testing.T) {
	_, err := ParseGraph("pipelines/x.yaml", []byte("a: &a [*a]\njobs: {}\n"))
	assert.Error(t, err)

	var bomb strings.Builder
	bomb.WriteString("a0: &a0 [x, x, x, x, x, x, x, x, x, x]\n")
	for i := 1; i < 7; i++ {
		fmt.Fprintf(&bomb, "a%d: &a%d [%s]\n", i, i, strings.TrimSuffix(strings.Repeat(fmt.Sprintf("*a%d, ", i-1), 10), ", "))
	}
	bomb.WriteString("jobs: {}\n")
	_, err = ParseGraph("pipelines/x.yaml", []byte(bomb.String()))
	assert.ErrorContains(t, err, "too many aliases")
}

func TestParseGraphWiresAndDescription(t *testing.T) {
	g, err := ParseGraph("pipelines/x.yaml", []byte(`# yaml-language-server: $schema=x
jobs:
  a: {runs-on: x}
  b: {runs-on: x, needs: [a, a, ghost], if: "!failure()"}
`))
	require.NoError(t, err)
	assert.Empty(t, g.Description, "only a pipelines/<file>: comment is a description")
	assert.Equal(t, []Wire{{From: "a", To: "b", Dashed: true}}, g.Wires)
}

func TestParseGraphCallInputs(t *testing.T) {
	_, err := ParseGraph("pipelines/x.yaml", []byte(`
on:
  workflow_call:
    inputs:
      env: { type: choice, options: [a, b] }
jobs: {}
`))
	assert.ErrorContains(t, err, "on.workflow_call.inputs.env.type: a workflow_call input is boolean, number or string")

	g, err := ParseGraph("pipelines/x.yaml", []byte(`
on:
  workflow_call:
    inputs:
      env: { type: string, required: true }
    outputs:
      url: { value: "${{ jobs.deploy.outputs.url }}" }
  workflow_dispatch:
    inputs:
      target: { type: choice, options: [a, b] }
jobs: {}
`))
	require.NoError(t, err)
	assert.Equal(t, "target", g.DispatchInputs[0].Name)
	assert.Equal(t, []Param{{Name: "env", Type: ParamString, Required: true}}, g.CallInputs)
	assert.Equal(t, []string{"url"}, entryKeys(g.CallOutputs))
	assert.Equal(t, Pos{8, 3}, g.CallOutputs[0].Span.End, "the last output ends where workflow_dispatch starts")
}

func TestLocalPath(t *testing.T) {
	for uses, want := range map[string]string{
		"./pipelines/x.yaml":             "pipelines/x.yaml",
		"$/pipelines/x.yaml":             "pipelines/x.yaml",
		"./pipelines/../x.yaml":          "x.yaml",
		"./../x.yaml":                    "",
		"./pipelines/x.yaml@main":        "",
		"owner/repo/pipelines/x.yaml@v1": "",
	} {
		got, ok := localPath(uses)
		assert.Equal(t, want, got, uses)
		assert.Equal(t, want != "", ok, uses)
	}
}

func entryKeys(es []Entry) []string {
	var ks []string
	for _, e := range es {
		ks = append(ks, e.Key)
	}
	return ks
}

func TestIsPipelinePath(t *testing.T) {
	for p, want := range map[string]bool{
		"build.yaml": true, "team-a/build.yml": true, "pipelines/deploy.yaml": true, ".gitea/other.yaml": true,
		".gitea/workflows/self-lint.yml": false, ".github/workflows/ci.yaml": false, ".gitea/scoped_workflows/x.yaml": false,
		"nodes/review.yaml": false, "mcp/slack.yaml": false, "README.md": false, "../x.yaml": false, "/x.yaml": false,
	} {
		assert.Equal(t, want, IsPipelinePath(p), p)
	}
	defer func(old func() []string) { WorkflowDirs = old }(WorkflowDirs)
	WorkflowDirs = func() []string { return []string{"./ci/"} }
	assert.False(t, IsPipelinePath("ci/build.yaml"), "a configured dir counts however it is spelled")
	assert.True(t, IsPipelinePath(".gitea/workflows/ci.yaml"), "a folder that isn't configured is an ordinary one")
}
