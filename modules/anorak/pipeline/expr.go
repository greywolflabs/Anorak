// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import "strings"

// Ref is one read of a context in an expression: needs.<Node>.outputs.<Output>, or outputs.<Output> in a fail-if.
type Ref struct {
	Node    string
	Output  string
	Dynamic bool // a computed key, a wildcard or the whole context, which can't be checked statically
}

// exprBodies returns the text inside each ${{ }} of s.
func exprBodies(s string) []string {
	var bodies []string
	for {
		start := strings.Index(s, "${{")
		if start < 0 {
			return bodies
		}
		s = s[start+3:]
		end := closeIndex(s)
		if end < 0 {
			return bodies
		}
		bodies = append(bodies, s[:end])
		s = s[end+2:]
	}
}

// closeIndex finds the }} that ends an expression, skipping string literals.
func closeIndex(s string) int {
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\'':
			i = skipString(s, i) - 1
		case strings.HasPrefix(s[i:], "}}"):
			return i
		}
	}
	return -1
}

// skipString returns the index after the single-quoted string at s[i], where a doubled quote is an escaped one.
func skipString(s string, i int) int {
	for j := i + 1; j < len(s); j++ {
		if s[j] != '\'' {
			continue
		}
		if j+1 < len(s) && s[j+1] == '\'' {
			j++
			continue
		}
		return j + 1
	}
	return len(s)
}

func isIdentStart(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
}

func isIdent(c byte) bool {
	return isIdentStart(c) || c >= '0' && c <= '9' || c == '-'
}

// refs finds the reads of root (needs, or outputs in a fail-if) in one expression body. It doesn't evaluate anything.
func refs(expr, root string) []Ref {
	var out []Ref
	for i := 0; i < len(expr); {
		c := expr[i]
		switch {
		case c == '\'':
			i = skipString(expr, i)
		case isIdentStart(c):
			j := i
			for j < len(expr) && isIdent(expr[j]) {
				j++
			}
			if !afterDot(expr, i) && strings.EqualFold(expr[i:j], root) {
				var r Ref
				r, j = readRef(expr, j, root)
				out = append(out, r)
			}
			i = j
		default:
			i++
		}
	}
	return out
}

// RenameContext renames the context root to to in one expression body, leaving strings and properties alone.
func RenameContext(expr, root, to string) string {
	var b strings.Builder
	for i := 0; i < len(expr); {
		c := expr[i]
		switch {
		case c == '\'':
			j := skipString(expr, i)
			b.WriteString(expr[i:j])
			i = j
		case isIdentStart(c):
			j := i
			for j < len(expr) && isIdent(expr[j]) {
				j++
			}
			if !afterDot(expr, i) && strings.EqualFold(expr[i:j], root) {
				b.WriteString(to)
			} else {
				b.WriteString(expr[i:j])
			}
			i = j
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String()
}

func readRef(expr string, i int, root string) (Ref, int) {
	key, i, dynamic, ok := accessor(expr, i)
	if !ok || dynamic {
		return Ref{Dynamic: true}, i
	}
	if root != "needs" {
		return Ref{Output: key}, i
	}
	r := Ref{Node: key}
	prop, j, dynamic, ok := accessor(expr, i)
	if !ok {
		return r, i
	}
	if dynamic || prop != "outputs" {
		r.Dynamic = dynamic
		return r, j
	}
	name, k, dynamic, ok := accessor(expr, j)
	if !ok {
		return r, j
	}
	if dynamic {
		r.Dynamic = true
	} else {
		r.Output = name
	}
	return r, k
}

// afterDot reports whether the word at expr[i] follows a dot, so it's a property, not a context like needs.
func afterDot(expr string, i int) bool {
	for i > 0 && expr[i-1] == ' ' {
		i--
	}
	return i > 0 && expr[i-1] == '.'
}

// accessor reads one .name, .* or [key] at s[i]. A computed [key] or .* is dynamic.
func accessor(s string, i int) (key string, next int, dynamic, ok bool) {
	if i >= len(s) {
		return "", i, false, false
	}
	switch s[i] {
	case '.':
		if i+1 < len(s) && s[i+1] == '*' {
			return "", i + 2, true, true
		}
		j := i + 1
		for j < len(s) && isIdent(s[j]) {
			j++
		}
		if j == i+1 {
			return "", i, false, false
		}
		return s[i+1 : j], j, false, true
	case '[':
		j := i + 1
		for j < len(s) && s[j] == ' ' {
			j++
		}
		if j < len(s) && s[j] == '\'' {
			end := skipString(s, j)
			lit := strings.ReplaceAll(s[j+1:max(end-1, j+1)], "''", "'")
			k := end
			for k < len(s) && s[k] == ' ' {
				k++
			}
			if k < len(s) && s[k] == ']' {
				return lit, k + 1, false, true
			}
		}
		depth := 0
		for k := i; k < len(s); k++ {
			switch s[k] {
			case '\'':
				k = skipString(s, k) - 1
			case '[':
				depth++
			case ']':
				depth--
				if depth == 0 {
					return "", k + 1, true, true
				}
			}
		}
		return "", len(s), true, true
	}
	return "", i, false, false
}
