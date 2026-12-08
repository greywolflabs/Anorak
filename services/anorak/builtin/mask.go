// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package builtin

import (
	"cmp"
	"slices"
	"strings"

	"gitea.dev/modules/json"
)

// masker hides secret values, as the act runner does: whole values, and each line of a multi-line one.
type masker struct{ values []string }

func newMasker(values ...string) *masker {
	m := &masker{}
	for _, v := range values {
		if v == "" {
			continue
		}
		m.values = append(m.values, v)
		if strings.Contains(v, "\n") {
			for line := range strings.SplitSeq(v, "\n") {
				if line = strings.TrimSpace(line); len(line) >= 4 {
					m.values = append(m.values, line)
				}
			}
		}
	}
	slices.SortFunc(m.values, func(a, b string) int { return cmp.Compare(len(b), len(a)) }) // longest first, so a part never leaves the rest showing
	return m
}

// Mask hides values as the log does, also as they read inside a JSON string, for what an executor stores or returns.
func Mask(values ...string) func(string) string {
	all := slices.Clone(values)
	for _, v := range values {
		if b, err := json.Marshal(v); err == nil && len(b) > 2 {
			all = append(all, string(b[1:len(b)-1]))
		}
	}
	return newMasker(all...).mask
}

func (m *masker) mask(s string) string {
	for _, v := range m.values {
		s = strings.ReplaceAll(s, v, "***")
	}
	return s
}

func (m *masker) holds(s string) bool {
	return slices.ContainsFunc(m.values, func(v string) bool { return strings.Contains(s, v) })
}

// holdsDecoded is holds also for each text of a JSON list, whose escaping can hide a secret's quotes or backslashes.
func (m *masker) holdsDecoded(s string) bool {
	var items []string
	return m.holds(s) || json.Unmarshal([]byte(s), &items) == nil && slices.ContainsFunc(items, m.holds)
}
