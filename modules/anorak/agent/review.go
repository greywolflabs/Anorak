// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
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

// ExtensionPullReviews is a host that runs pull request review and reply turns (docs/anorak/agents.md, "Pull request
// reviews").
const ExtensionPullReviews = ExtensionCapabilityPrefix + "pull-reviews"

// MaxReviewRounds is how many times the coding model fixes what reviewers found, each fix re-checked, before the loop
// stops and asks the person.
const MaxReviewRounds = 2

// ReviewRange is the change a review turn reads: the branch from BaseSHA to HeadSHA, after Round fix turns, by the
// reviewer at Index of the task's reviewers.
type ReviewRange struct {
	BaseSHA string      `json:"base_sha"`
	HeadSHA string      `json:"head_sha"`
	Round   int         `json:"round,omitzero"`
	Index   int         `json:"index,omitzero"`
	Pull    *PullReview `json:"pull,omitzero"` // a pull request's review turn
}

// ReviewRequested starts a review turn of the change, by the reviewer (without its instructions). A pull request's
// round names every request it stands for, its own ID first.
type ReviewRequested struct {
	Reviewer Copy `json:"reviewer"`
	ReviewRange
	RequestIDs []string `json:"request_ids,omitzero"`
}

// PullReview is the pull request a review or reply turn reads.
type PullReview struct {
	Number  int64         `json:"number"`
	PullRef string        `json:"pull_ref"`
	Title   string        `json:"title"`
	Body    string        `json:"body,omitzero"`
	Author  string        `json:"author"`
	Base    string        `json:"base"`
	BaseSeq int64         `json:"base_seq,omitzero"`
	Full    bool          `json:"full,omitzero"` // the whole pull request was asked for
	Open    []OpenFinding `json:"open,omitzero"` // a review of new commits only: the reviewer's findings still open
	Reply   *PullReply    `json:"reply,omitzero"`
}

// OpenFinding is a finding of the reviewer's that is still open, by its ref, "<turn ID>#<n>".
type OpenFinding struct {
	Ref      string `json:"ref"`
	Severity string `json:"severity"`
	File     string `json:"file,omitzero"`
	Line     int    `json:"line,omitzero"`
	Text     string `json:"text"`
}

// PullReply is the comment a reply turn answers, whose conversation is in its pull.reply_requested.
type PullReply struct {
	CommentID int64 `json:"comment_id"`
}

// Limits of a pull request's review.
const (
	MaxPullTitle      = 255
	MaxPullBody       = 16 * 1024
	MaxFindingRange   = 50 // lines, both ends counted
	MaxSuggestion     = 4 * 1024
	MaxRequestIDs     = 50
	MaxRequestIDBytes = 100
	// MaxPullReviewCalls bounds a pull request turn's tool calls, its answer not counted.
	MaxPullReviewCalls = 60
)

var requestIDRe = regexp.MustCompile(`^(comment:[1-9][0-9]{0,18}|key:[0-9a-f]{64}|auto:[0-9a-f]{40}([0-9a-f]{24})?:[0-9]{1,19})$`)

// CheckRequestIDs reports whether a round's requests have the contract's form: at most 50 IDs, each once.
func CheckRequestIDs(ids []string) error {
	if len(ids) > MaxRequestIDs {
		return fmt.Errorf("a round stands for at most %d requests", MaxRequestIDs)
	}
	for i, id := range ids {
		if len(id) > MaxRequestIDBytes || !requestIDRe.MatchString(id) || slices.Contains(ids[:i], id) {
			return fmt.Errorf("request ID %q is not comment:<id>, key:<digest> or auto:<head>:<seq>, or is repeated", id)
		}
	}
	return nil
}

// ValidFindingRef reports whether ref names a finding: its review turn's ID and its number there, from 1.
func ValidFindingRef(ref string) bool {
	turn, n, ok := strings.Cut(ref, "#")
	i, err := strconv.Atoi(n)
	return ok && ValidID(turn) && err == nil && i >= 1 && i <= MaxReviewFindings && strconv.Itoa(i) == n
}

// Check reports whether the pull request has the contract's form.
func (p *PullReview) Check() error {
	if p.Number <= 0 || p.PullRef != "refs/pull/"+strconv.FormatInt(p.Number, 10)+"/head" || !ValidPullRef(p.PullRef) {
		return errors.New("a pull request review names its number and refs/pull/<number>/head")
	}
	if strings.TrimSpace(p.Title) == "" || len(p.Title) > MaxPullTitle || len(p.Body) > MaxPullBody ||
		p.Author == "" || len(p.Author) > 255 || p.Base == "" || len(p.Base) > 255 || p.BaseSeq < 0 {
		return errors.New("a pull request review needs a title of at most 255 bytes, a body of at most 16 KiB, an author and a base branch")
	}
	if len(p.Open) > MaxReviewFindings || len(p.Open) > 0 && p.Full {
		return errors.New("only a review of new commits names open findings, at most 30")
	}
	for i, f := range p.Open {
		if !ValidFindingRef(f.Ref) || slices.ContainsFunc(p.Open[:i], func(o OpenFinding) bool { return o.Ref == f.Ref }) ||
			(&ReviewFinding{Severity: f.Severity, File: f.File, Line: f.Line, Text: f.Text}).check() != nil {
			return errors.New("an open finding has a ref of its own, a severity, a text, and an optional file and line")
		}
	}
	if p.Reply != nil && p.Reply.CommentID <= 0 {
		return errors.New("a reply names its comment")
	}
	return nil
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
	// a pull request review's: the range's last line on the new side, and the lines that replace line to it, where
	// empty removes them
	EndLine    int     `json:"end_line,omitzero"`
	Suggestion *string `json:"suggestion,omitzero"`
}

// LastLine is the last line the finding is on: its end_line, or its line when it names no range.
func (f *ReviewFinding) LastLine() int {
	if f.EndLine == 0 {
		return f.Line
	}
	return f.EndLine
}

func (f *ReviewFinding) check() error {
	if !slices.Contains(findingSeverities, f.Severity) || strings.TrimSpace(f.Text) == "" || len(f.Text) > 4*1024 || len(f.File) > 4096 || f.Line < 0 {
		return errors.New("a finding needs a severity of high, medium or low, a text, and an optional file and line")
	}
	if f.EndLine == 0 && f.Suggestion == nil {
		return nil
	}
	if f.File == "" || f.Line == 0 || f.EndLine < 0 || f.LastLine() < f.Line || f.LastLine() >= f.Line+MaxFindingRange {
		return fmt.Errorf("end_line and suggestion need a file and a line, and end_line is from line to line + %d", MaxFindingRange-1)
	}
	if f.Suggestion != nil && (len(*f.Suggestion) > MaxSuggestion || strings.ContainsRune(*f.Suggestion, 0)) {
		return errors.New("a suggestion is at most 4 KiB, without NUL")
	}
	return nil
}

// ReviewCompleted is a reviewer's answer: its verdict, a summary and its findings, and on a review of a pull request's
// new commits the refs of its open findings that aren't fixed (present and empty when none is).
type ReviewCompleted struct {
	Verdict   ReviewVerdict   `json:"verdict"`
	Summary   string          `json:"summary"`
	Findings  []ReviewFinding `json:"findings,omitzero"`
	StillOpen []string        `json:"still_open,omitzero"`
}

// Check reports whether the answer has the contract's form.
func (r *ReviewCompleted) Check() error {
	if !r.Verdict.Valid() {
		return errors.New("verdict must be sign_off or changes_needed")
	}
	if strings.TrimSpace(r.Summary) == "" || len(r.Summary) > 16*1024 || len(r.Findings) > MaxReviewFindings {
		return errors.New("a review needs a summary of at most 16 KiB and at most 30 findings")
	}
	for i := range r.Findings {
		if err := r.Findings[i].check(); err != nil {
			return err
		}
	}
	if len(r.StillOpen) > MaxReviewFindings {
		return errors.New("still_open names at most 30 findings")
	}
	for i, ref := range r.StillOpen {
		if !ValidFindingRef(ref) || slices.Contains(r.StillOpen[:i], ref) {
			return fmt.Errorf("still_open names findings by their ref, each once, not %q", ref)
		}
	}
	return nil
}

// CheckOpen reports whether the answer settles the open findings the review turn was given: it names which aren't
// fixed, only refs it was given, and doesn't sign off while a High one stays open.
func (r *ReviewCompleted) CheckOpen(open []OpenFinding) error {
	if len(open) > 0 && r.StillOpen == nil {
		return errors.New("say in still_open which of your open findings aren't fixed: an empty list when all are")
	}
	for _, ref := range r.StillOpen {
		i := slices.IndexFunc(open, func(f OpenFinding) bool { return f.Ref == ref })
		if i < 0 {
			return fmt.Errorf("still_open names %s, which isn't one of your open findings", ref)
		}
		if open[i].Severity == "high" && r.Verdict == VerdictSignOff {
			return fmt.Errorf("you can't sign off while %s, a High finding, is still open", ref)
		}
	}
	return nil
}

// WithoutPullFields is the answer as a task's own review keeps it: no ranges, suggestions or open findings, which only
// a pull request's review turn is offered.
func (r *ReviewCompleted) WithoutPullFields() {
	r.StillOpen = nil
	for i := range r.Findings {
		r.Findings[i].EndLine, r.Findings[i].Suggestion = 0, nil
	}
}

// leakedFindings is a submit_review call whose summary was closed with the wrong tag, so the model's tool-call markup and
// its findings array ended up inside the summary.
var leakedFindings = regexp.MustCompile(`(?s)\s*(?:</[A-Za-z_]+>)?\s*<parameter name="findings">\s*(\[.*\])\s*(?:</parameter>)?\s*$`)

// LeakedMarkup reports whether the summary still ends in leaked findings, which RecoverFindings couldn't move.
func (r *ReviewCompleted) LeakedMarkup() bool {
	return leakedFindings.MatchString(r.Summary)
}

// RecoverFindings moves findings that leaked into the summary as tool-call markup back into Findings, when the review
// has none of its own and the result has the contract's form; without pull, as a task's review keeps it.
func (r *ReviewCompleted) RecoverFindings(pull bool) {
	m := leakedFindings.FindStringSubmatchIndex(r.Summary)
	if m == nil || len(r.Findings) > 0 {
		return
	}
	fixed := ReviewCompleted{Verdict: r.Verdict, Summary: strings.TrimSpace(r.Summary[:m[0]]), StillOpen: r.StillOpen}
	if json.Unmarshal([]byte(r.Summary[m[2]:m[3]]), &fixed.Findings) != nil {
		return
	}
	if !pull {
		fixed.WithoutPullFields()
	}
	if fixed.Check() == nil {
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

// ReviewSkipped is a review that didn't run, or ended without an answer; with RequestIDs, a pull request's round whose
// reviewer couldn't run, as ReviewRequested names them.
type ReviewSkipped struct {
	Reviewer   Copy     `json:"reviewer"`
	Reason     string   `json:"reason"`
	RequestIDs []string `json:"request_ids,omitzero"`
}

// Why a pull request's answer was never posted.
const (
	PullDropClosed      = "closed"
	PullDropMerged      = "merged"
	PullDropCannotPost  = "cannot_post"
	PullDropNotEligible = "not_eligible"
	PullDropNotCleared  = "not_cleared"
)

var pullDropReasons = []string{PullDropClosed, PullDropMerged, PullDropCannotPost, PullDropNotEligible, PullDropNotCleared}

// MaxPullThread is how many comments of a conversation a reply turn reads, its last ones.
const MaxPullThread = 20

// PullReviewPosted is a review turn's answer posted on the pull request: by the reviewer agent, at the head and base
// it read, with its code comments, and the approvals this posting withdrew.
type PullReviewPosted struct {
	Turn      string  `json:"turn"`
	Reviewer  int64   `json:"reviewer"`
	Head      string  `json:"head"`
	BaseSeq   int64   `json:"base_seq,omitzero"`
	ReviewID  int64   `json:"review_id"`
	Comments  []int64 `json:"comments,omitzero"`
	Approved  bool    `json:"approved,omitzero"`
	Dismissed []int64 `json:"dismissed,omitzero"`
}

func (d *PullReviewPosted) Check() error {
	positive := func(id int64) bool { return id > 0 }
	if !ValidID(d.Turn) || d.Reviewer <= 0 || !commitRe.MatchString(d.Head) || d.BaseSeq < 0 || d.ReviewID <= 0 ||
		len(d.Comments) > MaxReviewFindings || len(d.Dismissed) > MaxRequestIDs ||
		!allOf(d.Comments, positive) || !allOf(d.Dismissed, positive) {
		return errors.New("a posted review names its turn, reviewer, head, review and comments")
	}
	return nil
}

// PullReviewDropped is a review turn's answer that will never be posted.
type PullReviewDropped struct {
	Turn   string `json:"turn"`
	Reason string `json:"reason"`
}

func (d *PullReviewDropped) Check() error {
	if !ValidID(d.Turn) || !slices.Contains(pullDropReasons, d.Reason) {
		return errors.New("a dropped review names its turn and why")
	}
	return nil
}

// PullThreadComment is one comment of a conversation a reply turn reads.
type PullThreadComment struct {
	Author string `json:"author"`
	Text   string `json:"text"`
}

// PullReplyRequested starts a reply turn on the newest reply of a conversation the reviewer started, with the
// conversation through the comment Through, at most its last 20 comments.
type PullReplyRequested struct {
	CommentID int64               `json:"comment_id"`
	Through   int64               `json:"through"`
	Path      string              `json:"path,omitzero"`
	Line      int                 `json:"line,omitzero"`
	Thread    []PullThreadComment `json:"thread"`
}

func (d *PullReplyRequested) Check() error {
	if d.CommentID <= 0 || d.Through < d.CommentID || len(d.Path) > 4096 || d.Line < 0 || len(d.Thread) == 0 || len(d.Thread) > MaxPullThread ||
		!allOf(d.Thread, func(c PullThreadComment) bool { return c.Author != "" && len(c.Author) <= 255 && len(c.Text) <= 4*1024 }) {
		return errors.New("a reply request names its comment and the conversation's last 20 comments, each at most 4 KiB")
	}
	return nil
}

// PullReplied is a reply turn's answer, once.
type PullReplied struct {
	Text string `json:"text"`
}

func (d *PullReplied) Check() error {
	if strings.TrimSpace(d.Text) == "" || len(d.Text) > 4*1024 {
		return errors.New("a reply is a text of at most 4 KiB")
	}
	return nil
}

// PullReplyPosted is a reply turn's answer posted as CommentID, or with 0 and the reason it was dropped.
type PullReplyPosted struct {
	Turn      string `json:"turn"`
	CommentID int64  `json:"comment_id"`
	Reason    string `json:"reason,omitzero"`
}

func (d *PullReplyPosted) Check() error {
	posted := d.CommentID > 0 && d.Reason == ""
	dropped := d.CommentID == 0 && slices.Contains(pullDropReasons, d.Reason)
	if !ValidID(d.Turn) || !posted && !dropped {
		return errors.New("a posted reply names its turn and its comment, or why it was dropped")
	}
	return nil
}

// The reasons of pull.fix_held (docs/anorak/agents.md, "Fix with an agent"): the first five hold the fix, the last two
// say it failed.
const (
	FixMoved      = "moved"
	FixRewritten  = "rewritten"
	FixClosed     = "closed"
	FixNoPush     = "no_push"
	FixProtected  = "protected"
	FixNoChange   = "no_change"
	FixTurnFailed = "turn_failed"
)

var fixHeldReasons = []string{FixMoved, FixRewritten, FixClosed, FixNoPush, FixProtected, FixNoChange, FixTurnFailed}

// FixFailed reports whether a pull.fix_held reason says the fix failed rather than was held.
func FixFailed(reason string) bool { return reason == FixNoChange || reason == FixTurnFailed }

// PullFixLanding is the commit a fix task is about to push to its pull request's head branch, recorded before the push,
// and the commit the task started from.
type PullFixLanding struct {
	CommentID int64  `json:"comment_id"`
	SHA       string `json:"sha"`
	From      string `json:"from"`
}

func (d *PullFixLanding) Check() error {
	if d.CommentID <= 0 || !commitRe.MatchString(d.SHA) || !commitRe.MatchString(d.From) || d.SHA == d.From {
		return errors.New("a fix's landing names its comment, the commit it pushes and the commit it started from")
	}
	return nil
}

// PullFixLanded is a fix task's commit on its pull request's head branch.
type PullFixLanded struct {
	CommentID int64  `json:"comment_id"`
	SHA       string `json:"sha"`
}

func (d *PullFixLanded) Check() error {
	if d.CommentID <= 0 || !commitRe.MatchString(d.SHA) {
		return errors.New("a landed fix names its comment and its commit")
	}
	return nil
}

// PullFixHeld is why a fix task's work didn't land; Message is branch protection's own sentence for protected.
type PullFixHeld struct {
	CommentID int64  `json:"comment_id"`
	Reason    string `json:"reason"`
	Message   string `json:"message,omitzero"`
}

func (d *PullFixHeld) Check() error {
	if d.CommentID <= 0 || !slices.Contains(fixHeldReasons, d.Reason) || d.Message != "" && d.Reason != FixProtected || len(d.Message) > 500 {
		return errors.New("a held fix names its comment and why, with branch protection's sentence only when it refused")
	}
	return nil
}

func allOf[T any](s []T, ok func(T) bool) bool {
	return !slices.ContainsFunc(s, func(v T) bool { return !ok(v) })
}
