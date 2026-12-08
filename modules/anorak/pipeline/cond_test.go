// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCondRows(t *testing.T) {
	for _, c := range []struct {
		rows []CondRow
		text string
	}{
		{nil, ""},
		{[]CondRow{{Node: "review", Output: "verdict", Op: CondEquals, Value: "it's ok"}}, "needs.review.outputs.verdict == 'it''s ok'"},
		{[]CondRow{{Node: "a", Output: "x", Op: CondIsNot, Value: "1"}, {Node: "b", Output: "y", Op: CondContains, Value: "a && b"}}, "needs.a.outputs.x != '1' && contains(needs.b.outputs.y, 'a && b')"},
		{[]CondRow{{Node: "review", Op: CondFailed}}, "${{ !cancelled() && needs.review.result == 'failure' }}"},
		{[]CondRow{{Node: "a", Op: CondSucceeded}, {Node: "b", Op: CondFinished}}, "${{ !cancelled() && needs.a.result == 'success' && (needs.b.result == 'success' || needs.b.result == 'failure') }}"},
		{[]CondRow{{Node: "a", Output: "x", Op: CondEquals, Value: "v"}, {Node: "b", Op: CondFailed}}, "${{ !cancelled() && needs.a.outputs.x == 'v' && needs.b.result == 'failure' }}"},
	} {
		text, err := CondText(c.rows)
		require.NoError(t, err)
		assert.Equal(t, c.text, text)
		rows, ok := CondRows(text)
		assert.True(t, ok, text)
		assert.Equal(t, c.rows, rows, text)
		rows, ok = CondRows(stripExpr(text))
		assert.True(t, ok)
		assert.Equal(t, c.rows, rows, "with or without ${{ }}")
	}

	for _, raw := range []string{
		"failure()", "always()", "!cancelled()", "success() && needs.a.outputs.x == 'v'",
		"needs.a.result == 'failure'", // without !cancelled() it never runs on a failure
		"!cancelled() && needs.a.outputs.x == 'v'",
		"needs.a.outputs.x == 'v' || needs.b.outputs.y == 'w'",
		"needs.a.outputs.x == 81", "github.event_name == 'push'",
		"(needs.a.result == 'success' || needs.b.result == 'failure')",
	} {
		_, ok := CondRows(raw)
		assert.False(t, ok, raw)
	}

	_, err := CondText([]CondRow{{Node: "a", Op: CondEquals, Value: "v"}})
	require.Error(t, err, "a value row needs an output")
}

func TestFailIfRows(t *testing.T) {
	for _, c := range []struct {
		rows []CondRow
		text string
	}{
		{nil, ""},
		{[]CondRow{{Output: "verdict", Op: CondEquals, Value: "fail"}}, "outputs.verdict == 'fail'"},
		{[]CondRow{{Output: "notes", Op: CondIsNot, Value: "it's ok"}}, "outputs.notes != 'it''s ok'"},
		{[]CondRow{{Output: "passed", Op: CondEquals, Value: "false"}}, "outputs.passed == false"},
	} {
		text, err := FailIfText(c.rows, map[string]string{"verdict": "text", "passed": "boolean"})
		require.NoError(t, err)
		assert.Equal(t, c.text, text)
		rows, ok := FailIfRows("${{ "+text+" }}", map[string]string{"passed": "boolean"})
		assert.True(t, ok, text)
		assert.Equal(t, c.rows, rows, text)
	}
	for _, raw := range []string{"outputs.a == 'x' && outputs.b == 'y'", "outputs.score > 3", "needs.a.outputs.x == 'v'"} {
		_, ok := FailIfRows(raw, nil)
		assert.False(t, ok, raw)
	}
	_, ok := FailIfRows("outputs.passed == ''", map[string]string{"passed": "boolean"})
	assert.False(t, ok, "the boolean select has no empty value")
	rows, ok := FailIfRows("outputs.passed == 'false'", map[string]string{"passed": "boolean"})
	assert.True(t, ok, "the quoted mistake stays a row, which the next edit rewrites bare")
	assert.Equal(t, "false", rows[0].Value)
	for _, bad := range [][]CondRow{{{Output: "a", Op: CondContains, Value: "x"}}, {{Node: "a", Output: "b", Op: CondEquals}}, {{Output: "a", Op: CondEquals}, {Output: "b", Op: CondEquals}}} {
		_, err := FailIfText(bad, nil)
		assert.Error(t, err)
	}
	_, err := FailIfText([]CondRow{{Output: "passed", Op: CondEquals, Value: "no"}}, map[string]string{"passed": "boolean"})
	assert.ErrorContains(t, err, "passed is a boolean")

	types := map[string]string{"passed": "boolean", "verdict": "text"}
	assert.Equal(t, "passed", FailIfQuotedBoolean("outputs.verdict == 'x' || 'FALSE' != outputs.passed", types))
	assert.Equal(t, "passed", FailIfQuotedBoolean("outputs.passed=='true'", types))
	assert.Empty(t, FailIfQuotedBoolean("outputs.passed == false || outputs.verdict == 'x'", types))
	assert.Empty(t, FailIfQuotedBoolean("outputs.verdict == 'outputs.passed == ''false'''", types), "inside a string")
	assert.Empty(t, FailIfQuotedBoolean("outputs.passed == ''", types), "'' is 0 as a number, so it can equal false")
}
