// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"golang.org/x/mod/semver"
)

// DefaultFile runs when a trigger's pipelines value is empty.
const DefaultFile = "main.yaml"

// ParseStages reads a pipelines value: one file now, or a line like "build.yaml [test.yaml lint.yaml]" that a trigger saved
// before stage lines went may still hold, of files in order with bracketed groups in parallel.
func ParseStages(line string) ([][]string, error) {
	var stages [][]string
	var group []string
	inGroup := false
	for tok := range strings.FieldsSeq(strings.NewReplacer("[", " [ ", "]", " ] ").Replace(line)) {
		switch tok {
		case "[":
			if inGroup {
				return nil, errors.New("groups cannot be nested")
			}
			inGroup, group = true, nil
		case "]":
			if !inGroup {
				return nil, errors.New("unexpected ]")
			}
			if len(group) == 0 {
				return nil, errors.New("empty group []")
			}
			inGroup = false
			stages = append(stages, group)
		default:
			if err := checkFilePath(tok); err != nil {
				return nil, err
			}
			if slices.ContainsFunc(stages, func(s []string) bool { return slices.Contains(s, tok) }) || slices.Contains(group, tok) {
				return nil, fmt.Errorf("%s is listed twice", tok)
			}
			if inGroup {
				group = append(group, tok)
			} else {
				stages = append(stages, []string{tok})
			}
		}
	}
	if inGroup {
		return nil, errors.New("missing ]")
	}
	if len(stages) == 0 {
		stages = [][]string{{DefaultFile}}
	}
	return stages, nil
}

func checkFilePath(p string) error {
	if strings.HasPrefix(p, "/") || slices.Contains(strings.Split(p, "/"), "..") || slices.Contains(strings.Split(p, "/"), "") {
		return fmt.Errorf("%s is not a path inside the pipeline repo", p)
	}
	if !strings.HasSuffix(p, ".yaml") && !strings.HasSuffix(p, ".yml") {
		return fmt.Errorf("%s is not a .yaml or .yml file", p)
	}
	return nil
}

// FormatStages is the inverse of ParseStages.
func FormatStages(stages [][]string) string {
	parts := make([]string, len(stages))
	for i, s := range stages {
		if len(s) == 1 {
			parts[i] = s[0]
		} else {
			parts[i] = "[" + strings.Join(s, " ") + "]"
		}
	}
	return strings.Join(parts, " ")
}

// NewestTag returns the highest semver tag that match accepts, skipping pre-releases and tags that are not semver. A leading "v" is optional.
func NewestTag(tags []string, match func(string) bool) (string, bool) {
	newest, newestVersion := "", ""
	for _, tag := range tags {
		v := "v" + strings.TrimPrefix(tag, "v")
		if !semver.IsValid(v) || semver.Prerelease(v) != "" || !match(tag) {
			continue
		}
		if newest == "" || semver.Compare(v, newestVersion) > 0 {
			newest, newestVersion = tag, v
		}
	}
	return newest, newest != ""
}

// ValidateParams checks values against a pipeline file's params.
func ValidateParams(params []Param, values map[string]any) error {
	return (&Pipeline{Params: params}).Validate(values)
}
