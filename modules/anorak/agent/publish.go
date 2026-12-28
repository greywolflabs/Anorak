// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"errors"
	"slices"
	"unicode/utf8"
)

// ExtensionPublishAnswer is a host that offers answer_push to a Before each push task's turns (docs/anorak/agents.md,
// "Before each push"); the server gives such a turn to no other host.
const ExtensionPublishAnswer = ExtensionCapabilityPrefix + "publish-answer"

// MaxPublishReason is the most characters answer_push's reason keeps.
const MaxPublishReason = 2000

// PublishAnswer is what a Before each push task's agent answered with answer_push in a turn: whether the push may go,
// with its commits, and why.
type PublishAnswer struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason"`
}

func (a *PublishAnswer) Check() error {
	if utf8.RuneCountInString(a.Reason) > MaxPublishReason {
		return errors.New("answer_push's reason is too long")
	}
	return nil
}

// The kinds of a Before each push task's landing, written by the server.
const (
	KindPublishLanding Kind = "publish.landing"
	KindPublishEnded   Kind = "publish.ended"
)

// How a Before each push task's attempt ended, as publish.ended says.
const (
	PublishLanded    = "landed"    // its commits are on the branch
	PublishPassed    = "passed"    // a yes without commits: the commit it checked goes
	PublishSaidNo    = "said_no"   // a no, with its reason
	PublishMoved     = "moved"     // the branch moved meanwhile: its commits were dropped
	PublishRewritten = "rewritten" // its branch no longer starts from the commit it checked
	PublishProtected = "protected" // branch protection refused its commits, with its sentence
	PublishNoAnswer  = "no_answer" // its last turn gave no answer_push
	PublishFailed    = "failed"    // its turn failed
	PublishChanged   = "changed"   // the task changed hands
	PublishRunsAs    = "runs_as"   // the person it runs as can no longer publish here
)

var publishOutcomes = []string{PublishLanded, PublishPassed, PublishSaidNo, PublishMoved, PublishRewritten, PublishProtected, PublishNoAnswer, PublishFailed, PublishChanged, PublishRunsAs}

// PublishLanding is the commit a Before each push task's work is about to land as, recorded before the push, and the
// commit the attempt checked.
type PublishLanding struct {
	Attempt string `json:"attempt"`
	SHA     string `json:"sha"`
	From    string `json:"from"`
}

func (d *PublishLanding) Check() error {
	if d.Attempt == "" || !commitRe.MatchString(d.SHA) || !commitRe.MatchString(d.From) || d.SHA == d.From {
		return errors.New("a publish landing names its attempt, the commit it pushes and the commit it started from")
	}
	return nil
}

// PublishEnded is how a Before each push task's attempt ended: SHA is the commit landed, Message the agent's reason for
// a no or branch protection's sentence.
type PublishEnded struct {
	Attempt string `json:"attempt"`
	Outcome string `json:"outcome"`
	Branch  string `json:"branch"`
	SHA     string `json:"sha,omitzero"`
	Message string `json:"message,omitzero"`
}

func (d *PublishEnded) Check() error {
	if d.Attempt == "" || d.Branch == "" || !slices.Contains(publishOutcomes, d.Outcome) || (d.Outcome == PublishLanded) != (d.SHA != "") ||
		d.SHA != "" && !commitRe.MatchString(d.SHA) || utf8.RuneCountInString(d.Message) > MaxPublishReason {
		return errors.New("a publish end names its attempt, branch and outcome, and its commit exactly when it landed")
	}
	return nil
}
