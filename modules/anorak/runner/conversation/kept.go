// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package conversation

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
)

// The names a session's told digests are kept by: "rules." and "turn." with a part's name, a reference block's name.
const (
	toldSession = "rules."
	toldTurn    = "turn."
)

// block is a reference block of a session's first message, under the name its digest is kept by.
type block struct{ name, text string }

func referenceBlocks(turn *runner.Turn) []block {
	if l := turn.Lease; l != nil && l.Mode == agent.PhaseReview && l.Review != nil && l.Review.Pull != nil { // the pull request alone
		return nil
	}
	return []block{
		{"memory", Memory(turn.Memory)},
		{"tasks", OtherTasks(turn.Tasks)},
		{"issues", LinkedIssues(turn.Lease)},
		{"epic", Epic(turn.Lease)},
	}
}

// Digest is the SHA-256 of what a session was told, in hex.
func Digest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// References are a new session's reference blocks, which its first message opens with.
func References(turn *runner.Turn) string {
	var b strings.Builder
	for _, bl := range referenceBlocks(turn) {
		b.WriteString(bl.text)
	}
	return b.String()
}

// SessionRules are the parts of the turn's rules that hold for a whole session that may be kept, which the engine
// keeps at a continue: its system prompt's.
func SessionRules(turn *runner.Turn, planRule, reviewRule string) string {
	var b strings.Builder
	for _, p := range Parts(turn, planRule, reviewRule) {
		if p.Scope == ScopeSession {
			b.WriteString(p.Text)
		}
	}
	return strings.TrimSpace(b.String())
}

// KeptStart is what a new session that may be kept opens its first message with, the turn's rules and the reference
// blocks, and the digests of what it is told, its session rules included.
func KeptStart(turn *runner.Turn, planRule, reviewRule string) (opening string, told map[string]string) {
	told = map[string]string{}
	var each []Part
	for _, p := range Parts(turn, planRule, reviewRule) {
		if p.Scope == ScopeSession {
			told[toldSession+p.Name] = Digest(p.Text)
		} else {
			told[toldTurn+p.Name] = Digest(p.Text)
			each = append(each, p)
		}
	}
	var b strings.Builder
	b.WriteString(TurnRules(each, false))
	for _, bl := range referenceBlocks(turn) {
		b.WriteString(bl.text)
		if bl.text != "" {
			told[bl.name] = Digest(bl.text)
		}
	}
	return b.String(), told
}

// Continued is a turn's continue of a kept session as its rules and reference blocks decide it.
type Continued struct {
	Opening string            // what its message opens with: the turn's rules, then the blocks whose text changed
	Told    map[string]string // the digests of what the session is told once it has the message
	Had     []string          // the blocks it has as they are
	Changed []string          // the log's names of what it hears anew
	Gone    []string          // and of the turn's rules that no longer hold
	Why     []string          // why it can't continue, by the log's names: a session part changed, a block it has is empty now
}

// KeptContinue compares the turn's rules and reference blocks with told, what the kept session was told. Digests of
// other names in told are left to the adapter.
func KeptContinue(turn *runner.Turn, planRule, reviewRule string, told map[string]string) *Continued {
	c := &Continued{Told: map[string]string{}}
	var each []Part
	for _, p := range Parts(turn, planRule, reviewRule) {
		d := Digest(p.Text)
		if p.Scope == ScopeSession {
			c.Told[toldSession+p.Name] = d
			continue
		}
		each = append(each, p)
		if c.Told[toldTurn+p.Name] = d; told[toldTurn+p.Name] != d {
			c.Changed = append(c.Changed, "rules."+p.Name)
		}
	}
	earlier := false
	for _, k := range slices.Sorted(maps.Keys(told)) {
		name, isSession := strings.CutPrefix(k, toldSession)
		isTurn := false
		if !isSession {
			name, isTurn = strings.CutPrefix(k, toldTurn)
		}
		switch {
		case (isSession || isTurn) && !slices.Contains(PartNames, name): // the log names only known parts
			if !slices.Contains(c.Why, "state") {
				c.Why = append(c.Why, "state")
			}
		case isSession && c.Told[k] != told[k]:
			c.Why = append(c.Why, "rules."+name)
		case isTurn:
			earlier = true
			if c.Told[k] == "" {
				c.Gone = append(c.Gone, "rules."+name)
			}
		}
	}
	for _, k := range slices.Sorted(maps.Keys(c.Told)) {
		if name, ok := strings.CutPrefix(k, toldSession); ok && told[k] == "" {
			c.Why = append(c.Why, "rules."+name)
		}
	}
	var blocks strings.Builder
	for _, b := range referenceBlocks(turn) {
		if b.text == "" {
			if told[b.name] != "" {
				c.Why = append(c.Why, "block."+b.name)
			}
			continue
		}
		if c.Told[b.name] = Digest(b.text); c.Told[b.name] != told[b.name] {
			blocks.WriteString(b.text)
			c.Changed = append(c.Changed, "block."+b.name)
		} else {
			c.Had = append(c.Had, b.name)
		}
	}
	c.Opening = TurnRules(each, earlier) + blocks.String()
	return c
}

// LogContinued logs what a continued turn's session heard anew and what no longer holds, when anything did.
func (c *Continued) LogContinued(turn *runner.Turn) {
	if turn.Log == nil || len(c.Changed)+len(c.Gone) == 0 {
		return
	}
	attrs := []any{}
	if len(c.Changed) > 0 {
		attrs = append(attrs, "changed", strings.Join(c.Changed, ","))
	}
	if len(c.Gone) > 0 {
		attrs = append(attrs, "gone", strings.Join(c.Gone, ","))
	}
	turn.Log.Info("the kept session continues", attrs...)
}
