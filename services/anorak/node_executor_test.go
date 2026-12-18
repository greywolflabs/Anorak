// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	"gitea.dev/services/anorak/builtin"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReadPromptNode: a prompt node's turn has no workspace or tools, and its timeout is 5m unless set, at most 15m;
// the agent node's other inputs fail it.
func TestReadPromptNode(t *testing.T) {
	with := func(extra map[string]string) map[string]string {
		in := map[string]string{"engine": "claude", "prompt": "Summarize", "outputs": "body: text"}
		maps.Copy(in, extra)
		return in
	}
	n, err := readNode(pipeline.KindPrompt, with(nil))
	require.NoError(t, err)
	assert.True(t, n.turn.NoWorkspace)
	assert.Empty(t, n.turn.Tools)
	assert.Equal(t, 1, n.turn.MaxTurns)
	assert.Equal(t, PromptNodeTimeout, n.timeout)

	for in, want := range map[string]time.Duration{"90s": 90 * time.Second, "15m": pipeline.MaxPromptTimeout} {
		n, err := readNode(pipeline.KindPrompt, with(map[string]string{"timeout": in}))
		require.NoError(t, err, in)
		assert.Equal(t, want, n.timeout, in)
	}
	for _, in := range []string{"0", "-1m", "soon", "16m"} {
		_, err := readNode(pipeline.KindPrompt, with(map[string]string{"timeout": in}))
		assert.ErrorContains(t, err, "at most 15m", in)
	}
	for _, name := range []string{"tools", "max-turns", "secrets"} {
		_, err := readNode(pipeline.KindPrompt, with(map[string]string{name: "x"}))
		assert.ErrorContains(t, err, name+" isn't an input of anorak/prompt@v1")
	}

	assert.True(t, n.unlisted, "a prompt node's task stays out of lists by default")
	n, err = readNode(pipeline.KindPrompt, with(map[string]string{"chat": "true"}))
	require.NoError(t, err)
	assert.False(t, n.unlisted)
	n, err = readNode(pipeline.KindAgent, with(nil))
	require.NoError(t, err)
	assert.False(t, n.unlisted, "an agent node's task is listed")
	for _, name := range []string{"chat", "explain"} {
		_, err = readNode(pipeline.KindPrompt, with(map[string]string{name: "yes"}))
		assert.ErrorContains(t, err, name+" must be true or false")
	}

	n, err = readNode(pipeline.KindPrompt, with(map[string]string{"explain": "true"}))
	require.NoError(t, err)
	assert.Equal(t, []agent.NodeOutput{{Name: "body", Type: agent.OutputText}, {Name: "reason", Type: agent.OutputText}}, n.turn.Outputs)
	assert.Contains(t, nodePrompt(n, ""), "body (text), reason (text). That call is your answer: the pipeline reads nothing else. reason is a sentence")
	_, err = readNode(pipeline.KindPrompt, with(map[string]string{"explain": "true", "outputs": "reason: boolean"}))
	assert.ErrorContains(t, err, "explain returns reason as text")
	n, err = readNode(pipeline.KindAgent, with(map[string]string{"outputs": ""}))
	require.NoError(t, err)
	assert.Equal(t, []agent.NodeOutput{{Name: "summary", Type: agent.OutputText}}, n.turn.Outputs, "no outputs returns summary")
	assert.Contains(t, nodePrompt(n, ""), "summary (text). That call is your answer: the pipeline reads nothing else. summary is a few sentences")

	spec := pipeline.Kinds()[pipeline.KindPrompt]
	i := slices.IndexFunc(spec.Inputs, func(in pipeline.InputSpec) bool { return in.Name == "timeout" })
	require.GreaterOrEqual(t, i, 0)
	limit, err := time.ParseDuration(spec.Inputs[i].MaxDuration)
	require.NoError(t, err)
	assert.Equal(t, pipeline.MaxPromptTimeout, limit, "the editor and validator's limit is the executor's")
}

// TestCeilUnix: a deadline rounds up to the next whole second, also for an agent node's longest timeout.
func TestCeilUnix(t *testing.T) {
	assert.EqualValues(t, 11, ceilUnix(time.Unix(10, 1)))
	assert.EqualValues(t, 10, ceilUnix(time.Unix(10, 0)))
	now := time.Now()
	assert.Greater(t, int64(ceilUnix(now.Add(time.Duration(math.MaxInt64)))), now.Unix())
}

// TestNodeOutputsExplain: with explain, a failed node's log says why under the line saying it failed, and only then.
func TestNodeOutputsExplain(t *testing.T) {
	run := func(explain string, failed bool, raw map[string]json.Value) (actions_model.Status, []string) {
		n, err := readNode(pipeline.KindPrompt, map[string]string{"engine": "claude", "prompt": "Did it pass?", "outputs": "passed: boolean", "fail-if": "outputs.passed == false", "explain": explain})
		require.NoError(t, err)
		var lines []string
		job := &builtin.Job{
			Log:       func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) },
			Condition: func(string, map[string]any) (bool, error) { return failed, nil },
		}
		r, err := nodeOutputs(job, n, raw)
		require.NoError(t, err)
		return r.Status, lines
	}
	answer := map[string]json.Value{"passed": json.Value("false"), "reason": json.Value(`"No build result was given."`)}

	status, lines := run("true", true, answer)
	assert.Equal(t, actions_model.StatusFailure, status)
	assert.Equal(t, []string{"fail-if is true: outputs.passed == false", "Why: No build result was given."}, lines)

	_, lines = run("true", false, answer)
	assert.Empty(t, lines, "a node that passes prints no reason")

	_, lines = run("true", true, map[string]json.Value{"passed": json.Value("false")})
	assert.Equal(t, []string{"The node's agent returned outputs that don't match its outputs: give every declared output, and only those"}, lines[:1])
	assert.Len(t, lines, 1, "no reason to print")
}
