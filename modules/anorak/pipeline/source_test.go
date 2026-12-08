// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseStages(t *testing.T) {
	valid := []struct {
		line string
		want [][]string
	}{
		{"", [][]string{{"main.yaml"}}},
		{"build.yaml", [][]string{{"build.yaml"}}},
		{"build.yaml test.yml", [][]string{{"build.yaml"}, {"test.yml"}}},
		{"build.yaml [test.yaml lint.yaml] ci/deploy.yaml", [][]string{{"build.yaml"}, {"test.yaml", "lint.yaml"}, {"ci/deploy.yaml"}}},
		{"build.yaml[test.yaml  lint.yaml]", [][]string{{"build.yaml"}, {"test.yaml", "lint.yaml"}}},
		{"[solo.yaml]", [][]string{{"solo.yaml"}}},
	}
	for _, c := range valid {
		got, err := ParseStages(c.line)
		require.NoError(t, err, c.line)
		assert.Equal(t, c.want, got, c.line)
	}
	assert.Equal(t, "build.yaml [test.yaml lint.yaml] ci/deploy.yaml", FormatStages(valid[3].want))

	invalid := map[string]string{
		"[a.yaml [b.yaml]]": "nested",
		"a.yaml]":           "unexpected ]",
		"[a.yaml":           "missing ]",
		"[]":                "empty group",
		"a.yaml [a.yaml]":   "listed twice",
		"../a.yaml":         "not a path inside",
		"/a.yaml":           "not a path inside",
		"ci//a.yaml":        "not a path inside",
		"README.md":         "not a .yaml or .yml file",
	}
	for line, want := range invalid {
		_, err := ParseStages(line)
		require.Error(t, err, line)
		assert.Contains(t, err.Error(), want, line)
	}
}

func TestNewestTag(t *testing.T) {
	tags := []string{"v1.2.0", "v1.10.0", "v2.0.0-rc.1", "1.11.0", "release-3", "v1.9", "x/v9.0.0"}
	all := func(string) bool { return true }
	got, ok := NewestTag(tags, all)
	assert.True(t, ok)
	assert.Equal(t, "1.11.0", got, "semver order, pre-releases and non-semver tags skipped, v optional")

	got, ok = NewestTag(tags, func(tag string) bool { return strings.HasPrefix(tag, "v") })
	assert.True(t, ok)
	assert.Equal(t, "v1.10.0", got)

	_, ok = NewestTag(tags, func(tag string) bool { return tag == "release-3" })
	assert.False(t, ok)
}
