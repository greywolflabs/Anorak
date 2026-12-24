// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"gitea.dev/modules/json"
)

// MaxPatternBytes bounds how long a redaction match can be, which is how much a stream holds back.
const MaxPatternBytes = 4 * 1024

// MaxSecretBytes bounds an exact secret registered for a task.
const MaxSecretBytes = 4 * 1024

// Rule is one redaction pattern with the longest match it can produce, in bytes.
type Rule struct {
	Name     string
	Pattern  string
	maxBytes int
	// A built-in rule can extend its match within maxBytes, for secrets longer than RE2's repeat limit allows. When
	// extend does not match and failSafe is set, the whole window is redacted.
	extend   *regexp.Regexp
	failSafe bool
}

var errUnbounded = errors.New("has no finite maximum length")

// CompileRule checks pattern, in Go RE2 syntax, and computes its maximum match length from the syntax tree. A pattern
// without a finite one, or one over MaxPatternBytes, is refused, because a stream could not hold back enough for it.
// So is one with anchors or word boundaries, which would depend on text a stream has already emitted.
func CompileRule(name, pattern string) (Rule, error) {
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return Rule{}, fmt.Errorf("redaction pattern %s: %w", name, err)
	}
	if hasAssertion(re) {
		return Rule{}, fmt.Errorf("redaction pattern %s uses an anchor or word boundary", name)
	}
	n, err := maxMatchBytes(re)
	if err != nil {
		return Rule{}, fmt.Errorf("redaction pattern %s %w", name, err)
	}
	if n <= 0 || n > MaxPatternBytes {
		return Rule{}, fmt.Errorf("redaction pattern %s can match %d bytes, it must be between 1 and %d", name, n, MaxPatternBytes)
	}
	if minMatchBytes(re) == 0 {
		return Rule{}, fmt.Errorf("redaction pattern %s can match without consuming text", name)
	}
	if _, err := regexp.Compile(pattern); err != nil {
		return Rule{}, fmt.Errorf("redaction pattern %s: %w", name, err)
	}
	return Rule{Name: name, Pattern: pattern, maxBytes: n}, nil
}

func hasAssertion(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return true
	}
	return slices.ContainsFunc(re.Sub, hasAssertion)
}

func maxMatchBytes(re *syntax.Regexp) (int, error) {
	switch re.Op {
	case syntax.OpNoMatch, syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText,
		syntax.OpEndText, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return 0, nil
	case syntax.OpLiteral:
		n := 0
		for _, r := range re.Rune {
			if re.Flags&syntax.FoldCase != 0 {
				n += utf8.UTFMax // a case-folded rune can match a longer encoding
			} else {
				n += runeBytes(r)
			}
		}
		return n, nil
	case syntax.OpCharClass:
		if len(re.Rune) == 0 {
			return 0, nil
		}
		return runeBytes(re.Rune[len(re.Rune)-1]), nil // ranges are sorted, so the last end is the widest
	case syntax.OpAnyCharNotNL, syntax.OpAnyChar:
		return utf8.UTFMax, nil
	case syntax.OpCapture, syntax.OpQuest:
		return maxMatchBytes(re.Sub[0])
	case syntax.OpStar, syntax.OpPlus:
		return 0, errUnbounded
	case syntax.OpRepeat:
		if re.Max < 0 {
			return 0, errUnbounded
		}
		n, err := maxMatchBytes(re.Sub[0])
		return n * re.Max, err
	case syntax.OpConcat, syntax.OpAlternate:
		total := 0
		for _, sub := range re.Sub {
			n, err := maxMatchBytes(sub)
			if err != nil {
				return 0, err
			}
			if re.Op == syntax.OpConcat {
				total += n
			} else {
				total = max(total, n)
			}
		}
		return total, nil
	}
	return 0, fmt.Errorf("uses an unsupported operator %v", re.Op)
}

// runeBytes is the encoded width of r by its range, also for surrogates and other values utf8.RuneLen refuses.
func runeBytes(r rune) int {
	switch {
	case r < 0x80:
		return 1
	case r < 0x800:
		return 2
	case r < 0x10000:
		return 3
	}
	return utf8.UTFMax
}

// minMatchBytes is the fewest bytes a match must consume. A rule that can consume none, such as \b|x, is refused.
func minMatchBytes(re *syntax.Regexp) int {
	switch re.Op {
	case syntax.OpLiteral:
		return len(re.Rune)
	case syntax.OpCharClass, syntax.OpAnyCharNotNL, syntax.OpAnyChar:
		return 1
	case syntax.OpCapture, syntax.OpPlus:
		return minMatchBytes(re.Sub[0])
	case syntax.OpRepeat:
		return re.Min * minMatchBytes(re.Sub[0])
	case syntax.OpConcat:
		n := 0
		for _, sub := range re.Sub {
			n += minMatchBytes(sub)
		}
		return n
	case syntax.OpAlternate:
		n := -1
		for _, sub := range re.Sub {
			if m := minMatchBytes(sub); n < 0 || m < n {
				n = m
			}
		}
		return max(n, 0)
	}
	return 0 // empty matches, assertions, star and quest
}

// BuiltinRules are the patterns every sanitizer uses. They avoid anchors and word boundaries, so a stream redacts
// exactly what a whole string would. Detection is heuristic: these catch common credential formats, not every secret.
var BuiltinRules = []Rule{
	mustRule("anthropic_key", `sk-ant-[A-Za-z0-9_-]{20,200}`),
	mustRule("openai_key", `sk-(?:proj-|svcacct-)?[A-Za-z0-9_-]{20,200}`),
	mustRule("github_token", `gh[pousr]_[A-Za-z0-9]{36,255}|github_pat_[A-Za-z0-9_]{22,255}`),
	mustRule("aws_access_key", `(?:AKIA|ASIA)[A-Z0-9]{16}`),
	extendedRule("private_key", `-----BEGIN [A-Z ]{0,40}PRIVATE KEY-----`, `^[\s\S]*?-----END [A-Z ]{0,40}PRIVATE KEY-----`, true),
	extendedRule("jwt", `eyJ[A-Za-z0-9_-]{8,1000}\.eyJ`, `^[A-Za-z0-9_.-]*`, false),
	mustRule("slack_token", `xox[abprs]-[A-Za-z0-9-]{10,200}`),
	mustRule("anorak_push_token", `anorak-push-[0-9a-fA-F]{72}`), // every attempt's, not only the ones a task registers
	mustRule("anorak_read_token", `anorak-read-[0-9a-fA-F]{72}`),
	mustRule("anorak_terminal_token", `anorak-term-[0-9a-fA-F]{120}`),
}

func mustRule(name, pattern string) Rule {
	rule, err := CompileRule(name, pattern)
	if err != nil {
		panic(err)
	}
	return rule
}

func extendedRule(name, start, extend string, failSafe bool) Rule {
	rule := mustRule(name, start)
	rule.maxBytes, rule.extend, rule.failSafe = MaxPatternBytes, regexp.MustCompile(extend), failSafe
	return rule
}

// Sanitizer redacts a task's registered secrets and every rule. It is safe for concurrent use.
type Sanitizer struct {
	rules    []Rule
	res      []*regexp.Regexp // by rule, nil for a registered secret
	holdback int              // bytes a stream keeps back: the longest match plus a rune of lookahead
}

// NewSanitizer redacts the exact secrets, as written and URL-encoded, and every rule.
func NewSanitizer(rules []Rule, secrets ...string) (*Sanitizer, error) {
	s := &Sanitizer{holdback: utf8.UTFMax} // even with nothing to redact, a stream never splits a character
	add := func(rule Rule, re *regexp.Regexp) {
		s.rules, s.res = append(s.rules, rule), append(s.res, re)
		s.holdback = max(s.holdback, rule.maxBytes+utf8.UTFMax)
	}
	for _, secret := range secrets {
		if secret == "" || len(secret) > MaxSecretBytes {
			return nil, fmt.Errorf("a registered secret must be between 1 and %d bytes", MaxSecretBytes)
		}
		forms := []string{secret, url.QueryEscape(secret), url.PathEscape(secret)}
		for i, form := range forms {
			if !slices.Contains(forms[:i], form) {
				add(Rule{Name: "secret", Pattern: form, maxBytes: len(form)}, nil)
			}
		}
	}
	for _, rule := range rules {
		re, err := regexp.Compile(rule.Pattern)
		if err != nil {
			return nil, err
		}
		add(rule, re)
	}
	return s, nil
}

func redactionMarker(rule string) string {
	return "[REDACTED:" + rule + "]"
}

// String redacts a complete value.
func (s *Sanitizer) String(in string) string {
	st := s.Stream()
	return string(st.Write([]byte(in))) + string(st.Flush())
}

// Stream redacts text that arrives in chunks, such as an engine's streamed output.
func (s *Sanitizer) Stream() *Stream {
	return &Stream{s: s, resume: make([]int, len(s.rules))}
}

// Stream redacts the union of every rule's matches, so a match ending inside another secret cannot let the rest of it
// through. Each rule searches forward once, leftmost and without overlap as regexp.FindAll does, and a registered
// secret also finds copies that overlap each other. Only matches starting before the cut are taken, and each lies
// wholly in the buffer. A redacted run reaching past the cut stays covered in the next chunk instead of being held,
// so the buffer stays bounded. It never splits a UTF-8 character, and never emits raw text, even partially.
type Stream struct {
	s       *Sanitizer
	buf     []byte
	resume  []int // by rule, where its next search starts in buf
	covered int   // the start of buf up to here is inside the last emitted marker
}

// Write adds a chunk and returns the text that is now safe to emit.
func (st *Stream) Write(chunk []byte) []byte {
	st.buf = append(st.buf, chunk...)
	return st.drain(len(st.buf) - st.s.holdback)
}

// Flush scans what is held back, at the end of a stream or when it is cancelled, and returns it.
func (st *Stream) Flush() []byte {
	return st.drain(len(st.buf))
}

type span struct {
	start, end int
	rule       int // index into Sanitizer.rules, which also orders equal spans
}

func (st *Stream) drain(cut int) []byte {
	if cut <= 0 {
		return nil
	}
	for cut < len(st.buf) && !utf8.RuneStart(st.buf[cut]) {
		cut--
	}
	var out []byte
	next, covered := 0, st.covered
	for _, sp := range mergeSpans(st.spans(cut)) {
		if sp.start < covered {
			covered = max(covered, sp.end)
			continue
		}
		out = append(out, st.buf[max(next, covered):sp.start]...)
		out = append(out, redactionMarker(st.s.rules[sp.rule].Name)...)
		next, covered = sp.end, sp.end
	}
	if start := max(next, covered); start < cut {
		out = append(out, st.buf[start:cut]...)
	}
	st.covered = max(covered-cut, 0)
	for i := range st.resume {
		st.resume[i] = max(st.resume[i]-cut, 0)
	}
	st.buf = append(st.buf[:0], st.buf[cut:]...)
	return out
}

// spans takes, for each rule, the matches starting before cut, and moves the rule's resume point past them.
func (st *Stream) spans(cut int) []span {
	var spans []span
	for i, rule := range st.s.rules {
		re, p := st.s.res[i], st.resume[i]
		for p < cut {
			var start, end int
			if re == nil {
				at := bytes.Index(st.buf[p:], []byte(rule.Pattern))
				if at < 0 {
					p = cut
					break
				}
				start, end = p+at, p+at+len(rule.Pattern)
			} else {
				loc := re.FindIndex(st.buf[p:])
				if loc == nil {
					p = cut
					break
				}
				start, end = p+loc[0], p+loc[1]
			}
			if start >= cut {
				p = max(p, cut) // no match starts before cut, and one starting later may still grow
				break
			}
			if rule.extend != nil {
				window := st.buf[end:min(start+rule.maxBytes, len(st.buf))]
				if ext := rule.extend.FindIndex(window); ext != nil {
					end += ext[1]
				} else if rule.failSafe {
					end += len(window)
				}
				for end < len(st.buf) && !utf8.RuneStart(st.buf[end]) {
					end++ // never leave the tail of a character behind
				}
			}
			spans = append(spans, span{start, end, i})
			if re == nil {
				p = start + 1 // copies of a secret can overlap
			} else {
				p = max(end, start+1)
			}
		}
		st.resume[i] = p
	}
	return spans
}

// mergeSpans joins overlapping spans, in order, under the name of the first. Ties go to the earlier rule, so the
// name does not depend on how the text was chunked.
func mergeSpans(spans []span) []span {
	slices.SortFunc(spans, func(a, b span) int {
		return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(b.end, a.end), cmp.Compare(a.rule, b.rule))
	})
	var merged []span
	for _, sp := range spans {
		if n := len(merged); n > 0 && sp.start < merged[n-1].end {
			merged[n-1].end = max(merged[n-1].end, sp.end)
			continue
		}
		merged = append(merged, sp)
	}
	return merged
}

// The size limits of docs/anorak/agents.md.
const (
	MaxFieldBytes = 64 * 1024
	MaxEventBytes = 1024 * 1024
	MaxTurnBytes  = 8 * 1024 * 1024
)

// ErrTooLarge refuses a user's instruction, comment or plan edit over MaxFieldBytes. User text is never cut.
var ErrTooLarge = errors.New("text is over its size limit")

func CheckUserText(text string) error {
	if len(text) > MaxFieldBytes {
		return ErrTooLarge
	}
	return nil
}

// IsBinary reports whether output is not text: it has a NUL byte or is not valid UTF-8.
func IsBinary(b []byte) bool {
	return bytes.IndexByte(b, 0) >= 0 || !utf8.Valid(b)
}

// IsOmitted reports whether a text is the marker OmitContent put in place of what it dropped.
func IsOmitted(s string) bool { return strings.HasPrefix(s, "[anorak: omitted ") }

func omittedMarker(n int, binary bool) string {
	if binary {
		return "[anorak: omitted " + strconv.Itoa(n) + " bytes of binary output]"
	}
	return "[anorak: omitted " + strconv.Itoa(n) + " bytes]"
}

// LimitOutput replaces binary agent output with a marker, and cuts text to limit bytes on a rune boundary with a
// marker for the rest. It returns the result and how many bytes it left out.
func LimitOutput(out string, limit int) (string, int) {
	if IsBinary([]byte(out)) {
		return omittedMarker(len(out), true), len(out)
	}
	if len(out) <= limit {
		return out, 0
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(out[cut]) {
		cut--
	}
	if open := strings.LastIndexByte(out[:cut], '['); open >= 0 && strings.HasPrefix(out[open:], "[REDACTED:") &&
		!strings.Contains(out[open:cut], "]") {
		cut = open // keep a redaction marker whole
	}
	return out[:cut] + omittedMarker(len(out)-cut, false), len(out) - cut
}

// NewTurnBudget continues a turn that has already used some content bytes, for example after a restart.
func NewTurnBudget(used int) *TurnBudget {
	return &TurnBudget{used: used}
}

// TurnBudget counts a turn's content bytes against MaxTurnBytes. A retried event gets the answer it got the first time.
type TurnBudget struct {
	used    int
	allowed map[string]int
}

// Take reports how many of n content bytes of event id fit in what is left of the turn.
func (b *TurnBudget) Take(id string, n int) int {
	if allowed, ok := b.allowed[id]; ok {
		return allowed
	}
	if b.allowed == nil {
		b.allowed = map[string]int{}
	}
	allowed := min(n, max(MaxTurnBytes-b.used, 0))
	b.allowed[id] = allowed
	b.used += allowed
	return allowed
}

// structuralKeys are the top-level data fields that hold IDs, SHAs and enums rather than content, so redaction leaves
// them alone. Ingest checks each one's strict format, which no secret can pass. Free-form names, like a tool call's
// ID or a tool's name, are redacted like any content. Inside content, such as a tool's input, every string
// and every key is redacted.
var structuralKeys = map[string]bool{
	"request_id": true, "revision_id": true, "based_on": true, "sha": true, "base_sha": true, "branch": true,
	"branch_sha": true, "attempt": true, "turn": true, "decision": true, "status": true, "mode": true, "engine": true,
	"login": true, "options": true, "checkpoint": true, "expires_at": true, "head_sha": true, "verdict": true, "permission_pin": true, "pin": true, "seal": true,
}

// keptKeys are the agent's names that place its events: a call's ID, the sub-agent call it was made under, and a
// sub-agent's type, model and effort. They are redacted as content, but kept when a turn's content is left out, so its
// calls still pair with their results and its sub-agents can be found, counted and closed.
var (
	keptKeys     = map[string]bool{"call_id": true, "parent": true}
	keptSubAgent = map[string]bool{"type": true, "model": true, "effort": true}
)

func keptKey(depth int, top, key string) bool {
	return depth == 1 && keptKeys[key] || depth == 2 && top == "sub_agent" && keptSubAgent[key]
}

// SanitizeData redacts every string in an event's data except the top-level structural fields, and leaves numbers
// exactly as they were. Agent output is cut to MaxFieldBytes per field, binary output becomes a marker, and an agent
// event over MaxEventBytes has its content fields replaced by markers. A user's text over a limit is refused with
// ErrTooLarge instead. It returns the data and its content bytes, which count against the turn's TurnBudget.
func (s *Sanitizer) SanitizeData(data json.Value, fromAgent bool) (json.Value, int, error) {
	if len(data) == 0 {
		return data, 0, nil
	}
	w := &dataWalker{s: s, fromAgent: fromAgent}
	v, err := w.walk(data, 0, "", "")
	if err != nil {
		return nil, 0, err
	}
	out, err := json.MarshalDeterministic(v)
	if err != nil {
		return nil, 0, err
	}
	if len(out) <= MaxEventBytes {
		return out, w.contentBytes, nil
	}
	top, ok := v.(map[string]any)
	if !fromAgent || !ok {
		return nil, 0, ErrTooLarge
	}
	for k, sub := range top {
		if structuralKeys[k] || keptKeys[k] {
			continue
		}
		b, _ := json.MarshalDeterministic(sub)
		if k == "sub_agent" { // its shape stays, with its name left out
			if kept, err := (&dataWalker{omit: true}).walk(b, 1, k, k); err == nil {
				top[k] = kept
				continue
			}
		}
		top[k] = omittedMarker(len(b), false)
	}
	if out, err = json.MarshalDeterministic(top); err != nil || len(out) > MaxEventBytes {
		return nil, 0, cmp.Or(err, ErrTooLarge)
	}
	return out, w.contentBytes, nil
}

type dataWalker struct {
	s            *Sanitizer // nil only counts
	fromAgent    bool
	omit         bool
	contentBytes int
}

// walk decodes one JSON value under the top-level key top. Numbers, booleans and null stay as raw JSON, so they keep
// their exact form.
func (w *dataWalker) walk(raw json.Value, depth int, top, key string) (any, error) {
	switch first := firstByte(raw); first {
	case '{':
		var m map[string]json.Value
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}
		out := make(map[string]any, len(m))
		for k, sub := range m {
			under := top
			if depth == 0 {
				under = k
			}
			v, err := w.walk(sub, depth+1, under, k)
			if err != nil {
				return nil, err
			}
			if depth > 0 && !w.omit && (depth > 1 || top != "sub_agent") { // sub_agent's keys are its schema's
				k, err = w.text(k)
				if err != nil {
					return nil, err
				}
				for _, taken := out[k]; taken; _, taken = out[k] {
					k += "'" // two keys redacted to the same text stay apart
				}
			}
			out[k] = v
		}
		return out, nil
	case '[':
		var a []json.Value
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		out := make([]any, len(a))
		for i, sub := range a {
			v, err := w.walk(sub, depth+1, top, key)
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return out, nil
	case '"':
		var str string
		if err := json.Unmarshal(raw, &str); err != nil {
			return nil, err
		}
		if depth == 1 && structuralKeys[key] {
			return str, nil
		}
		if w.omit && keptKey(depth, top, key) {
			w.contentBytes += len(str)
			return str, nil
		}
		return w.text(str)
	}
	return raw, nil
}

// CanonicalJSON is data as deterministic JSON, with numbers kept exactly, so a digest does not depend on whitespace or
// key order.
func CanonicalJSON(data json.Value) (json.Value, error) {
	if len(data) == 0 {
		return data, nil
	}
	v, err := (&dataWalker{}).walk(data, 0, "", "")
	if err != nil {
		return nil, err
	}
	return json.MarshalDeterministic(v)
}

// ContentBytes counts the content bytes of an event's data the way SanitizeData does, so a turn's budget can be
// rebuilt from the journal.
func ContentBytes(data json.Value) int {
	if len(data) == 0 {
		return 0
	}
	w := &dataWalker{}
	if _, err := w.walk(data, 0, "", ""); err != nil {
		return len(data)
	}
	return w.contentBytes
}

// OmitContent replaces every content string of an event's data with an omission marker, for output past the turn's
// budget. Structural fields and keptKeys stay.
func OmitContent(data json.Value) json.Value {
	w := &dataWalker{omit: true}
	v, err := w.walk(data, 0, "", "")
	if err != nil {
		return json.Value(`{}`)
	}
	out, err := json.MarshalDeterministic(v)
	if err != nil {
		return json.Value(`{}`)
	}
	return out
}

func (w *dataWalker) text(text string) (string, error) {
	w.contentBytes += len(text)
	if w.omit {
		return omittedMarker(len(text), false), nil
	}
	if w.s == nil {
		return text, nil
	}
	if !w.fromAgent {
		if err := CheckUserText(text); err != nil {
			return "", err
		}
		return w.s.String(text), nil
	}
	if IsBinary([]byte(text)) {
		return omittedMarker(len(text), true), nil
	}
	out, _ := LimitOutput(w.s.String(text), MaxFieldBytes)
	return out, nil
}

func firstByte(raw json.Value) byte {
	for _, b := range raw {
		if b != ' ' && b != '\t' && b != '\n' && b != '\r' {
			return b
		}
	}
	return 0
}
