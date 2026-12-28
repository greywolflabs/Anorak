// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gitea.dev/modules/anorak/pipeline"

	"github.com/stretchr/testify/assert"
)

func TestPullReviewChecked(t *testing.T) {
	defer MockPullReviewVersions(EngineCodex, []string{"0.167.", "0.171.2"})()
	for v, want := range map[string]bool{"0.167.2": true, "0.167.20": true, "0.171.2": true, "0.171.3": false, "0.1672.0": false, "0.167.2-alpha.1": false, "": false} {
		assert.Equal(t, want, PullReviewChecked(EngineCodex, v), v)
	}
	assert.False(t, PullReviewChecked(EngineClaude, "0.167.2"))
	assert.False(t, PullReviewChecked("nope", "0.167.2"))
	for v, want := range map[string]bool{"2.1.323": true, "2.1.324": true, "2.2.0": false, "2.1.324-beta.1": false} {
		assert.Equal(t, want, PullReviewChecked(EngineClaude, v), v)
	}
}

func TestEngines(t *testing.T) {
	seen := map[string]bool{}
	for _, e := range Engines() {
		assert.True(t, engineNameRe.MatchString(e.Name) && !seen[e.Name], e.Name)
		seen[e.Name] = true
		assert.NotEmpty(t, e.Display, e.Name)
		assert.Len(t, e.Letter, 1, e.Name)
		assert.NotNil(t, e.SignArgs(EngineLogin), e.Name)
		assert.True(t, e.Signs(EngineLogout), e.Name)
		proven := e.Name == EngineClaude || e.Name == EngineCodex
		assert.Equal(t, proven, ReviewsPulls(e.Name), "%s: only Claude Code and Codex have the proof", e.Name)
		assert.False(t, PullReviewChecked(e.Name, "1.0.0"), e.Name)
		for _, v := range e.PullReviewVersions {
			assert.Regexp(t, `^([0-9]+\.)+$|^[0-9]+\.[0-9]+\.[0-9]+$`, v, "%s: a prefix ending in a dot, or a whole version", e.Name)
		}
		for _, h := range e.Homes {
			assert.True(t, h.Env != "" && !strings.HasPrefix(h.Dir, "/"), e.Name)
		}
		for _, f := range e.SignOutFiles {
			assert.True(t, f != "" && filepath.IsLocal(f), e.Name)
		}
		if a := e.ACP; a != nil {
			assert.NotEmpty(t, a.Args, e.Name)
			assert.Equal(t, len(a.PlanVersions) > 0, a.PlanMode != "", e.Name)
			assert.Equal(t, len(a.EffortVersions) > 0, len(a.Efforts) > 0, e.Name)
			assert.Equal(t, e.NodeTurns, len(e.NodeVersions) > 0 && (len(a.NodeArgs) > 0 || a.Env != nil), e.Name)
			for _, v := range slices.Concat(e.NodeVersions, a.EffortVersions, a.PlanVersions, a.ResumeVersions) {
				assert.Regexp(t, `^([0-9]+\.)+$|^[0-9]+\.[0-9]+\.[0-9]+$`, v, "%s: a prefix ending in a dot, or a whole version", e.Name)
			}
			assert.NotEmpty(t, a.VersionArgs, e.Name)
			assert.Regexp(t, `^[0-9]+\.[0-9]+\.[0-9]+$`, a.MinVersion, e.Name)
			assert.NotEqual(t, len(a.Status.Args) > 0, a.Status.File != "", e.Name)
			assert.NotEmpty(t, a.Status.Rules, e.Name)
			_, err := regexp.Compile(a.SignInPrompt)
			assert.NoError(t, err, e.Name)
			for _, r := range a.Status.Rules {
				_, err := regexp.Compile(r.Match)
				assert.NoError(t, err, e.Name)
				assert.Contains(t, []Login{"", LoginSubscription, LoginAPIKey}, r.Login, e.Name)
			}
		}
	}
	assert.Nil(t, Engines()[0].SignArgs("status"))
	gemini, _ := EngineByName(EngineGemini)
	assert.Equal(t, []string{}, gemini.SignArgs(EngineLogin), "the program with no arguments")
	assert.Nil(t, gemini.SignArgs(EngineLogout), "its sign-out removes files")
	assert.Equal(t, []string{EngineClaude, EngineCodex, EngineOpenCode, EngineGemini, EngineAntigravity}, NodeEngines())
	assert.Equal(t, pipeline.NodeEngines, NodeEngines(), "the validator's copy")
	assert.Equal(t, &HistorySummaryLease{Model: "gpt-6-luna", Effort: "medium"}, HistorySummaryModel(EngineCodex))
	assert.Nil(t, HistorySummaryModel("other"))
	assert.Equal(t, "Codex", EngineDisplay(EngineCodex))
	assert.Equal(t, "other", EngineDisplay("other"))
}
