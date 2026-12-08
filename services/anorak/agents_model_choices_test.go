// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
)

// TestModelChoices: the hosts' models are merged by engine, each once with the first host's default and all hosts'
// efforts; an engine no host listed models of gets the CLI's aliases with its efforts, and Codex nothing.
func TestModelChoices(t *testing.T) {
	choices := ModelChoicesOf([]agent.EngineInfo{
		{Name: "claude", Efforts: []string{"low", "high"}, Models: []agent.ModelInfo{{ID: "opus", Name: "Opus 5.5", Efforts: []string{"low", "high"}, Default: true}, {ID: "claude-haiku-4-5"}}},
		{Name: "codex", Efforts: []string{"low"}},
		{Name: "claude", Efforts: []string{"max"}, Models: []agent.ModelInfo{{ID: "sonnet", Efforts: []string{"max"}, Default: true}, {ID: "opus", Name: "Opus 5"}}},
	})
	assert.Equal(t, []EngineChoices{
		{Name: "claude", Efforts: []string{"low", "high", "max"}, Models: []ModelChoice{
			{ID: "opus", Name: "Opus 5.5", Efforts: []string{"low", "high"}, Default: true},
			{ID: "claude-haiku-4-5", Name: "claude-haiku-4-5", Efforts: []string{}},
			{ID: "sonnet", Name: "sonnet", Efforts: []string{"max"}},
		}},
		{Name: "codex", Efforts: []string{"low"}, Models: []ModelChoice{}},
	}, choices)

	fallback := ModelChoicesOf([]agent.EngineInfo{{Name: "claude", Efforts: []string{"high"}}})[0]
	assert.Equal(t, []ModelChoice{{ID: "opus", Name: "opus", Efforts: []string{"high"}}, {ID: "sonnet", Name: "sonnet", Efforts: []string{"high"}}, {ID: "haiku", Name: "haiku", Efforts: []string{"high"}}}, fallback.Models)
	assert.Equal(t, "opus", ChoicesFor(nil, "claude").Models[0].ID, "an engine no host has")
	assert.Equal(t, choices[1], ChoicesFor(choices, "codex"))

	codex := WithReviewDefault(choices[1])
	assert.Equal(t, []ModelChoice{{ID: "gpt-6-luna", Name: "gpt-6-luna", Efforts: []string{"low"}}}, codex.Models, "the review's default, with its effort")
	assert.Empty(t, choices[1].Models, "a copy")
	claude := WithReviewDefault(ModelChoicesOf([]agent.EngineInfo{{Name: "claude", Models: []agent.ModelInfo{{ID: "claude-sonnet-5-5"}}}})[0])
	assert.Len(t, claude.Models, 1, "listed already")
}
