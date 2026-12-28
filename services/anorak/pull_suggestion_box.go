// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"html/template"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/highlight"
	"gitea.dev/modules/htmlutil"
	"gitea.dev/modules/setting"
)

// SuggestionBox is a code comment's suggested change as the page draws it (docs/anorak/agents.md, "The pull request
// page and the settings section"): its lines, the lines it replaces and the new ones as diff rows, and who applied it.
type SuggestionBox struct {
	Line, EndLine int
	Rows          []SuggestionRow
	AppliedSHA    string
	AppliedBy     *user_model.User
	Fixing        bool           // an agent's fix works on it or landed, so neither Apply nor Fix with an agent is offered
	Fix           *SuggestionFix // nil while Fix with an agent is off or none was asked
}

// SuggestionFix is the latest fix task of a suggestion as the box says it: the state's sentence as a locale key, the
// task, its title while it works and a link to it for those who may read tasks, and the commit it landed.
type SuggestionFix struct {
	State, Key    string
	Task          int64
	Readable      bool
	Title         string
	SHA, ShortSHA string
}

// SuggestionRow is one row of the box: a replaced line ("del") numbered on the old side, or a new one ("add") on the
// new side, highlighted.
type SuggestionRow struct {
	Type     string
	Old, New int
	Code     template.HTML
}

// pullSuggestionBoxes are the boxes of the agent-made code comments in made, by comment ID.
// Tasks are read with Code read, so a fix's task is named and linked only when readTasks.
func pullSuggestionBoxes(ctx context.Context, repo *repo_model.Repository, made map[int64]*anorak_model.AgentMadeComment, readTasks bool) (map[int64]*SuggestionBox, error) {
	var ids []int64
	for id, m := range made {
		if m.Kind == anorak_model.MadeCommentCode {
			ids = append(ids, id)
		}
	}
	found, err := anorak_model.PullSuggestionsByComment(ctx, ids)
	if err != nil || len(found) == 0 {
		return nil, err
	}
	var by, working []int64
	for _, s := range found {
		if s.AppliedBy != 0 {
			by = append(by, s.AppliedBy)
		}
		if s.FixState == anorak_model.FixWorking {
			working = append(working, s.FixTaskIndex)
		}
	}
	titles := map[int64]string{}
	if fixesOn() && readTasks && len(working) > 0 {
		var err error
		if titles, err = anorak_model.AgentTaskTitles(ctx, repo.ID, working); err != nil {
			return nil, err
		}
	}
	people := map[int64]*user_model.User{}
	if len(by) > 0 {
		users, err := user_model.GetPossibleUserByIDs(ctx, by)
		if err != nil {
			return nil, err
		}
		for _, u := range users {
			people[u.ID] = u
		}
	}
	boxes := make(map[int64]*SuggestionBox, len(found))
	for id, s := range found {
		box := &SuggestionBox{Line: s.Line, EndLine: max(s.EndLine, s.Line), AppliedSHA: s.AppliedSHA, Fixing: s.FixState == anorak_model.FixWorking || s.FixState == anorak_model.FixFixed}
		if s.AppliedSHA != "" {
			if box.AppliedBy = people[s.AppliedBy]; box.AppliedBy == nil {
				box.AppliedBy = user_model.NewGhostUser()
			}
		}
		if key := fixKey(s.FixState, s.FixReason); key != "" && fixesOn() {
			box.Fix = &SuggestionFix{State: s.FixState, Key: key, Task: s.FixTaskIndex, Readable: readTasks, Title: titles[s.FixTaskIndex], SHA: s.FixedSHA, ShortSHA: s.FixedSHA[:min(7, len(s.FixedSHA))]}
		}
		lexer := highlight.DetectChromaLexerByFileName(s.Path, "")
		code := func(line string) template.HTML {
			if line = strings.TrimSuffix(line, "\r"); setting.Git.DisableDiffHighlight {
				return htmlutil.EscapeString(line)
			}
			return highlight.RenderCodeByLexer(lexer, line)
		}
		for i, line := range s.OldLines {
			box.Rows = append(box.Rows, SuggestionRow{Type: "del", Old: s.Line + i, Code: code(line)})
		}
		for i, line := range s.NewLines {
			box.Rows = append(box.Rows, SuggestionRow{Type: "add", New: s.Line + i, Code: code(line)})
		}
		boxes[id] = box
	}
	return boxes, nil
}

// fixKey is the locale key of a fix's sentence on the page (docs/anorak/agents.md, "Fix with an agent", the state's
// table); a reason this server doesn't know reads as its state's plainest sentence.
func fixKey(state, reason string) string {
	switch state {
	case anorak_model.FixHeld:
		switch reason {
		case agent.FixMoved, agent.FixRewritten, agent.FixClosed, agent.FixNoPush, agent.FixProtected:
			return "agents.pull_review.fix.held_" + reason
		}
		return "agents.pull_review.fix.held"
	case anorak_model.FixFailed:
		if reason == agent.FixNoChange {
			return "agents.pull_review.fix.failed_no_change"
		}
		return "agents.pull_review.fix.failed"
	case anorak_model.FixWorking, anorak_model.FixFixed, anorak_model.FixStopped:
		return "agents.pull_review.fix." + state
	}
	return ""
}

// mayApplySuggestion says whether doer may apply suggested changes on the pull request now: the rule of Apply
// (docs/anorak/agents.md, "Apply") but for the lines, which the click checks.
func mayApplySuggestion(ctx context.Context, pr *issues_model.PullRequest, doer *user_model.User) (bool, error) {
	if doer == nil || pr.Issue.IsClosed || pr.HasMerged || pr.Flow == issues_model.PullRequestFlowAGit {
		return false, nil
	}
	if err := pr.LoadHeadRepo(ctx); err != nil {
		return false, err
	}
	return mayPushPullHead(ctx, pr, doer)
}
