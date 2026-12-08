// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"
)

func TestTestWorkflow(t *testing.T) {
	const file = `name: ci
run-name: replaced
description: not for Actions
on:
  workflow_call:
    inputs:
      who: {type: string}
    outputs:
      verdict: {value: "${{ jobs.review.outputs.verdict }}"}
env: {A: "1"}
concurrency: ci
jobs:
  test:
    runs-on: anorak
    steps:
      - uses: anorak/agent@v1
  review:
    needs: test
    if: success()
    concurrency: review
    runs-on: anorak
    env: {COV: "${{ needs.test.outputs.coverage }}"}
    steps:
      - name: one
        run: echo 1
      - name: two
        run: echo 2
      - name: three
        run: echo 3
`
	got, err := TestWorkflow([]byte(file), "review", -1)
	require.NoError(t, err)
	var w map[string]any
	require.NoError(t, yaml.Unmarshal(got, &w))
	assert.ElementsMatch(t, []string{"name", "on", "env", "jobs"}, slices.Collect(maps.Keys(w)), "run-name, description and concurrency go")
	assert.Equal(t, map[string]any{"workflow_call": map[string]any{"inputs": map[string]any{"who": map[string]any{"type": "string"}}}}, w["on"], "workflow_call outputs go")
	var parsed struct {
		Jobs map[string]map[string]any `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(got, &parsed))
	require.Len(t, parsed.Jobs, 1)
	review := parsed.Jobs["review"]
	assert.ElementsMatch(t, []string{"runs-on", "env", "steps"}, slices.Collect(maps.Keys(review)), "needs, if and concurrency go; env keeps its needs, the payload pins them")
	assert.Len(t, review["steps"], 3)

	got, err = TestWorkflow([]byte(file), "review", 1)
	require.NoError(t, err)
	var cut struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string `yaml:"name"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(got, &cut))
	steps := cut.Jobs["review"].Steps
	require.Len(t, steps, 2, "run up to here keeps the steps up to the chosen one")
	assert.Equal(t, "two", steps[1].Name)

	for _, c := range []struct {
		content, node string
		step          int
		err           string
	}{
		{file, "deploy", -1, "deploy isn't in this file any more"},
		{file, "review", 3, "step 4 isn't in review"},
		{"jobs:\n  a: &x {runs-on: anorak}\n  b: *x\n", "a", -1, "anchors and aliases aren't supported in a test"},
		{"jobs:\n  call: {uses: ./other.yaml}\n", "call", -1, "call calls another file"},
		{"jobs:\n  m:\n    runs-on: anorak\n    strategy: {matrix: {v: \"${{ fromJSON(needs.a.outputs.m) }}\"}}\n    steps: [{run: x}]\n", "m", -1, "m's strategy comes from needs"},
		{"jobs:\n  r:\n    runs-on: \"${{ needs['a'].outputs.label }}\"\n    steps: [{run: x}]\n", "r", -1, "r's runs-on comes from needs"},
		{"jobs: [a]\n", "a", -1, "jobs must be a mapping"},
	} {
		_, err := TestWorkflow([]byte(c.content), c.node, c.step)
		assert.ErrorContains(t, err, c.err)
	}
}
