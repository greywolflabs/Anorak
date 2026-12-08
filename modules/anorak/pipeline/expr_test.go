// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRefs(t *testing.T) {
	for expr, want := range map[string][]Ref{
		"needs.plan-review.outputs.verdict == 'ok'":     {{Node: "plan-review", Output: "verdict"}},
		"needs['plan-review'].outputs['verdict']":       {{Node: "plan-review", Output: "verdict"}},
		"'needs.fake.outputs.x' == needs.a.result":      {{Node: "a"}},
		"contains(needs.a.outputs.list, 'it''s')":       {{Node: "a", Output: "list"}},
		"fromJSON(needs.a.outputs.m) && needs.b.result": {{Node: "a", Output: "m"}, {Node: "b"}},
		"toJSON(needs)":                 {{Dynamic: true}},
		"needs.*.result":                {{Dynamic: true}},
		"needs[matrix.job].outputs.y":   {{Dynamic: true}},
		"needs.a.outputs[matrix.key]":   {{Node: "a", Dynamic: true}},
		"needs.a.outputs.*":             {{Node: "a", Dynamic: true}},
		"needs.a[matrix.prop]":          {{Node: "a", Dynamic: true}},
		"steps.report.outputs.coverage": nil,
		"github.event.needs.x":          nil,
		"github.event. needs.x":         nil,
	} {
		assert.Equal(t, want, refs(expr, "needs"), expr)
	}
	assert.Equal(t, []Ref{{Output: "verdict"}}, refs("outputs.verdict == 'fail'", "outputs"))
	assert.Equal(t, []Ref{{Output: "verdict"}}, refs("outputs['verdict'] == 'fail'", "outputs"))
}

func TestRenameContext(t *testing.T) {
	assert.Equal(t, "runner.verdict == 'outputs.x' && github.outputs && runner['n'] > 1", RenameContext("outputs.verdict == 'outputs.x' && github.outputs && Outputs['n'] > 1", "outputs", "runner"))
}

func TestExprBodies(t *testing.T) {
	assert.Equal(t, []string{" a ", " b "}, exprBodies("x ${{ a }} y ${{ b }}"))
	assert.Equal(t, []string{" '}}' "}, exprBodies("${{ '}}' }}"))
	assert.Nil(t, exprBodies("no expression"))
	assert.Nil(t, exprBodies("${{ unclosed"))
}
