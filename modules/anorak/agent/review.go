// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"errors"
	"regexp"
	"slices"
	"strings"

	"gitea.dev/modules/json"
)

// Reviews of a task's build turns by its reviewer models: after
// a build turn that moved the task's branch, the server starts a review turn on a reviewer's model, which reads the
// change in a planning copy, changes nothing, and answers with one review.completed.

// PhaseReview is a review turn's mode. Only the server starts one, never a person's command.
const PhaseReview Phase = "review"

// ExtensionReviewTurns is a host that runs review turns, and ExtensionReviewFixes one that runs fix turns; the server
// dispatches them to no other.
const (
	ExtensionReviewTurns = ExtensionCapabilityPrefix + "review-turns"
	ExtensionReviewFixes = ExtensionCapabilityPrefix + "review-fixes"
)

// MaxReviewRounds is how many times the coding model fixes what reviewers found, each fix re-checked, before the loop
// stops and asks the person.
const MaxReviewRounds = 2

// ReviewRange is the change a review turn reads: the branch from BaseSHA to HeadSHA, after Round fix turns, by the
// reviewer at Index of the task's reviewers.
type ReviewRange struct {
	BaseSHA string `json:"base_sha"`
	HeadSHA string `json:"head_sha"`
	Round   int    `json:"round,omitzero"`
	Index   int    `json:"index,omitzero"`
}

// ReviewRequested starts a review turn of the change, by the reviewer (without its instructions).
type ReviewRequested struct {
	Reviewer Copy `json:"reviewer"`
	ReviewRange
}

type ReviewVerdict string

const (
	VerdictSignOff       ReviewVerdict = "sign_off"
	VerdictChangesNeeded ReviewVerdict = "changes_needed"
)

func (v ReviewVerdict) Valid() bool { return v == VerdictSignOff || v == VerdictChangesNeeded }

// MaxReviewFindings is how many findings one review holds.
const MaxReviewFindings = 30

var findingSeverities = []string{"high", "medium", "low"}

// ReviewFinding is one thing a reviewer wants changed, at a place in the change when it has one.
type ReviewFinding struct {
	Severity string `json:"severity"` // high, medium or low
	File     string `json:"file,omitzero"`
	Line     int    `json:"line,omitzero"`
	Text     string `json:"text"`
}

// ReviewCompleted is a reviewer's answer: its verdict, a summary and its findings.
type ReviewCompleted struct {
	Verdict  ReviewVerdict   `json:"verdict"`
	Summary  string          `json:"summary"`
	Findings []ReviewFinding `json:"findings,omitzero"`
}

// Check reports whether the answer has the contract's form.
func (r *ReviewCompleted) Check() error {
	if !r.Verdict.Valid() {
		return errors.New("verdict must be sign_off or changes_needed")
	}
	if strings.TrimSpace(r.Summary) == "" || len(r.Summary) > 16*1024 || len(r.Findings) > MaxReviewFindings {
		return errors.New("a review needs a summary of at most 16 KiB and at most 30 findings")
	}
	for _, f := range r.Findings {
		if !slices.Contains(findingSeverities, f.Severity) || strings.TrimSpace(f.Text) == "" || len(f.Text) > 4*1024 || len(f.File) > 4096 || f.Line < 0 {
			return errors.New("a finding needs a severity of high, medium or low, a text, and an optional file and line")
		}
	}
	return nil
}

// leakedFindings is a submit_review call whose summary was closed with the wrong tag, so the model's tool-call markup and
// its findings array ended up inside the summary.
var leakedFindings = regexp.MustCompile(`(?s)\s*(?:</[A-Za-z_]+>)?\s*<parameter name="findings">\s*(\[.*\])\s*(?:</parameter>)?\s*$`)

// LeakedMarkup reports whether the summary still ends in leaked findings, which RecoverFindings couldn't move.
func (r *ReviewCompleted) LeakedMarkup() bool {
	return leakedFindings.MatchString(r.Summary)
}

// RecoverFindings moves findings that leaked into the summary as tool-call markup back into Findings, when the review
// has none of its own and the result has the contract's form.
func (r *ReviewCompleted) RecoverFindings() {
	m := leakedFindings.FindStringSubmatchIndex(r.Summary)
	if m == nil || len(r.Findings) > 0 {
		return
	}
	fixed := ReviewCompleted{Verdict: r.Verdict, Summary: strings.TrimSpace(r.Summary[:m[0]])}
	if json.Unmarshal([]byte(r.Summary[m[2]:m[3]]), &fixed.Findings) == nil && fixed.Check() == nil {
		*r = fixed
	}
}

// ReviewFix is a fix turn's place in the loop: its round, and how many findings it was given.
type ReviewFix struct {
	Round    int `json:"round"`
	Findings int `json:"findings"`
}

// ReviewSummary is one review a fix turn answers.
type ReviewSummary struct {
	Reviewer Copy          `json:"reviewer"`
	Verdict  ReviewVerdict `json:"verdict"`
	Summary  string        `json:"summary"`
}

// FixFinding is a finding a fix turn is given, numbered from 1, with the review it comes from.
type FixFinding struct {
	ID       int `json:"id"`
	Reviewer int `json:"reviewer"` // its review's index in ReviewFixes.Reviews
	ReviewFinding
}

// ReviewFixes starts a fix turn on the task's coding model with what the reviews found.
type ReviewFixes struct {
	Round    int             `json:"round"`
	Reviews  []ReviewSummary `json:"reviews"`
	Findings []FixFinding    `json:"findings"`
}

// ReviewDisputed is a fix turn's coding model disagreeing with a finding, which stops the loop for the person.
type ReviewDisputed struct {
	Finding int    `json:"finding"`
	Reason  string `json:"reason"`
}

// Why the loop stopped to ask the person.
const (
	StalledRounds          = "rounds"           // the reviews still want changes after MaxReviewRounds fixes
	StalledDisputed        = "disputed"         // the coding model disputed a finding
	StalledNoChange        = "no_change"        // the fix turn changed nothing
	StalledHostUnsupported = "host_unsupported" // the repo's host doesn't run fix turns
	StalledNotConnected    = "not_connected"    // the driver has no login for the coding model's engine on the repo's host
)

// ReviewStalled is the loop stopping to ask the person.
type ReviewStalled struct {
	Reason string `json:"reason"`
}

// Why a review didn't run, or ended without an answer.
const (
	ReviewNotConnected    = "not_connected"    // the driver has no login for the reviewer's engine on the repo's host
	ReviewHostUnsupported = "host_unsupported" // the repo's host doesn't run review turns
	ReviewNoReviews       = "no_reviews"       // Anorak runs no review turns on the reviewer's engine (Reviews)
	ReviewNoVerdict       = "no_verdict"       // the review turn ended without a review.completed
)

// ReviewSkipped is a review that didn't run, or ended without an answer.
type ReviewSkipped struct {
	Reviewer Copy   `json:"reviewer"`
	Reason   string `json:"reason"`
}
