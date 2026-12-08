// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"errors"
	"regexp"
	"strings"
)

// CondOp is what a condition row checks: an output's value, or how an earlier node ended.
type CondOp string

const (
	CondEquals    CondOp = "equals"
	CondIsNot     CondOp = "is_not"
	CondContains  CondOp = "contains"
	CondFailed    CondOp = "failed"
	CondSucceeded CondOp = "succeeded"
	CondFinished  CondOp = "finished" // succeeded or failed
)

// CondRow is one row of the node page's Only if card. Output and Value are empty for the status ops.
type CondRow struct {
	Node   string `json:"node"`
	Output string `json:"output,omitempty"`
	Op     CondOp `json:"op"`
	Value  string `json:"value,omitempty"`
}

func (r CondRow) status() bool {
	return r.Op == CondFailed || r.Op == CondSucceeded || r.Op == CondFinished
}

// notCancelled leads a condition with status rows: Actions adds success() to an if without a status function, which
// would skip the node whenever a need failed, while a cancelled run should still skip it.
const notCancelled = "!cancelled()"

const ident = `[A-Za-z_][A-Za-z0-9_-]*`

var (
	condValue    = regexp.MustCompile(`^needs\.(` + ident + `)\.outputs\.(` + ident + `)\s*(==|!=)\s*('(?:[^']|'')*')$`)
	condContains = regexp.MustCompile(`^contains\(\s*needs\.(` + ident + `)\.outputs\.(` + ident + `)\s*,\s*('(?:[^']|'')*')\s*\)$`)
	condResult   = regexp.MustCompile(`^needs\.(` + ident + `)\.result\s*==\s*'(success|failure)'$`)
	condFinished = regexp.MustCompile(`^\(\s*needs\.(` + ident + `)\.result\s*==\s*'success'\s*\|\|\s*needs\.(` + ident + `)\.result\s*==\s*'failure'\s*\)$`)
	failIfValue  = regexp.MustCompile(`^outputs\.(` + ident + `)\s*(==|!=)\s*('(?:[^']|'')*'|true|false)$`)
)

// CondRows reads an if: as the rows the node page shows; ok is false when the rows can't show it exactly, so the page
// keeps it as YAML. Bare status functions like failure() read every ancestor, not one node, so they stay YAML too.
func CondRows(cond string) (rows []CondRow, ok bool) {
	cond = stripExpr(cond)
	if cond == "" {
		return nil, true
	}
	terms := splitAnd(cond)
	guarded := len(terms) > 0 && terms[0] == notCancelled
	if guarded {
		terms = terms[1:]
	}
	if len(terms) == 0 {
		return nil, false
	}
	hasStatus := false
	for _, t := range terms {
		row, ok := condRow(t)
		if !ok {
			return nil, false
		}
		hasStatus = hasStatus || row.status()
		rows = append(rows, row)
	}
	if hasStatus != guarded {
		return nil, false
	}
	return rows, true
}

func condRow(t string) (CondRow, bool) {
	if m := condValue.FindStringSubmatch(t); m != nil {
		op := CondEquals
		if m[3] == "!=" {
			op = CondIsNot
		}
		return CondRow{Node: m[1], Output: m[2], Op: op, Value: unquote(m[4])}, true
	}
	if m := condContains.FindStringSubmatch(t); m != nil {
		return CondRow{Node: m[1], Output: m[2], Op: CondContains, Value: unquote(m[3])}, true
	}
	if m := condResult.FindStringSubmatch(t); m != nil {
		op := CondSucceeded
		if m[2] == "failure" {
			op = CondFailed
		}
		return CondRow{Node: m[1], Op: op}, true
	}
	if m := condFinished.FindStringSubmatch(t); m != nil && m[1] == m[2] {
		return CondRow{Node: m[1], Op: CondFinished}, true
	}
	return CondRow{}, false
}

// CondText writes rows as an if: that CondRows reads back to the same rows; no rows is no condition.
func CondText(rows []CondRow) (string, error) {
	var terms []string
	hasStatus := false
	for _, r := range rows {
		if !jobIDPattern.MatchString(r.Node) || !r.status() && !jobIDPattern.MatchString(r.Output) {
			return "", errors.New("a condition row needs a node and, for a value, its output")
		}
		out := "needs." + r.Node + ".outputs." + r.Output
		switch r.Op {
		case CondEquals:
			terms = append(terms, out+" == "+singleQuoted(r.Value))
		case CondIsNot:
			terms = append(terms, out+" != "+singleQuoted(r.Value))
		case CondContains:
			terms = append(terms, "contains("+out+", "+singleQuoted(r.Value)+")")
		case CondFailed:
			terms = append(terms, "needs."+r.Node+".result == 'failure'")
		case CondSucceeded:
			terms = append(terms, "needs."+r.Node+".result == 'success'")
		case CondFinished:
			terms = append(terms, "(needs."+r.Node+".result == 'success' || needs."+r.Node+".result == 'failure')")
		default:
			return "", errors.New("unknown condition op " + string(r.Op))
		}
		hasStatus = hasStatus || r.status()
	}
	if hasStatus { // an if starting with ! must be inside ${{ }} or quoted
		return "${{ " + strings.Join(append([]string{notCancelled}, terms...), " && ") + " }}", nil
	}
	return strings.Join(terms, " && "), nil
}

// FailIfRows reads a fail-if as the node page's row: one of the node's outputs equals or is not a value. ok is false
// when the row can't show it, so the page keeps it as YAML: also a boolean output's value other than true or false,
// which its select can't hold. types holds the node's outputs' types.
func FailIfRows(cond string, types map[string]string) (rows []CondRow, ok bool) {
	cond = stripExpr(cond)
	if cond == "" {
		return nil, true
	}
	m := failIfValue.FindStringSubmatch(cond)
	if m == nil {
		return nil, false
	}
	op := CondEquals
	if m[2] == "!=" {
		op = CondIsNot
	}
	value := m[3]
	if strings.HasPrefix(value, "'") {
		value = unquote(value)
	}
	if types[m[1]] == "boolean" && value != "true" && value != "false" {
		return nil, false
	}
	return []CondRow{{Output: m[1], Op: op, Value: value}}, true
}

// FailIfText writes the row as a fail-if that FailIfRows reads back; no row is no fail-if. types holds the node's
// outputs' types: a boolean output is compared with a bare true or false.
func FailIfText(rows []CondRow, types map[string]string) (string, error) {
	if len(rows) == 0 {
		return "", nil
	}
	r := rows[0]
	if len(rows) > 1 || r.Node != "" || !jobIDPattern.MatchString(r.Output) {
		return "", errors.New("a fail-if row needs one of the node's outputs")
	}
	value := singleQuoted(r.Value)
	if types[r.Output] == "boolean" {
		if r.Value != "true" && r.Value != "false" {
			return "", errors.New(r.Output + " is a boolean: compare it with true or false")
		}
		value = r.Value
	}
	switch r.Op {
	case CondEquals:
		return "outputs." + r.Output + " == " + value, nil
	case CondIsNot:
		return "outputs." + r.Output + " != " + value, nil
	}
	return "", errors.New("a fail-if row checks equals or is not")
}

// FailIfQuotedBoolean is the first boolean output a fail-if body compares with 'true' or 'false', else "": Actions
// compares a boolean and text as numbers, so true and 'true' are 1 and NaN and never equal.
func FailIfQuotedBoolean(body string, types map[string]string) string {
	toks := exprTokens(body)
	for i := 0; i+2 < len(toks); i++ {
		if toks[i+1] != "==" && toks[i+1] != "!=" {
			continue
		}
		for _, pair := range [][2]string{{toks[i], toks[i+2]}, {toks[i+2], toks[i]}} {
			root, name, ok := strings.Cut(pair[0], ".")
			if ok && strings.EqualFold(root, "outputs") && types[name] == "boolean" && (strings.EqualFold(pair[1], "'true'") || strings.EqualFold(pair[1], "'false'")) {
				return name
			}
		}
	}
	return ""
}

// exprTokens splits an expression body into string literals, property chains like outputs.x, == and != and single
// characters, dropping spaces.
func exprTokens(s string) []string {
	var toks []string
	for i := 0; i < len(s); {
		j := i + 1
		switch c := s[i]; {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
			continue
		case c == '\'':
			j = skipString(s, i)
		case isIdentStart(c):
			for j < len(s) && (isIdent(s[j]) || s[j] == '.') {
				j++
			}
		case strings.HasPrefix(s[i:], "==") || strings.HasPrefix(s[i:], "!="):
			j = i + 2
		}
		toks = append(toks, s[i:j])
		i = j
	}
	return toks
}

// OutputTypesOf reads a node's outputs entries, as the graph holds an agent or prompt node's, as name to type.
func OutputTypesOf(outputs []Entry) map[string]string {
	types := make(map[string]string, len(outputs))
	for _, o := range outputs {
		types[o.Key] = o.Value.Scalar
	}
	return types
}

// splitAnd splits an expression at its top-level &&, outside parentheses and strings.
func splitAnd(s string) []string {
	var terms []string
	depth, last := 0, 0
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\'':
			i = skipString(s, i) - 1
		case s[i] == '(':
			depth++
		case s[i] == ')':
			depth--
		case depth == 0 && strings.HasPrefix(s[i:], "&&"):
			terms = append(terms, strings.TrimSpace(s[last:i]))
			last = i + 2
			i++
		}
	}
	return append(terms, strings.TrimSpace(s[last:]))
}

func unquote(s string) string {
	return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
}
