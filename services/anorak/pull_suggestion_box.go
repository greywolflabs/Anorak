// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"html/template"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	user_model "gitea.dev/models/user"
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
}

// SuggestionRow is one row of the box: a replaced line ("del") numbered on the old side, or a new one ("add") on the
// new side, highlighted.
type SuggestionRow struct {
	Type     string
	Old, New int
	Code     template.HTML
}

// pullSuggestionBoxes are the boxes of the agent-made code comments in made, by comment ID.
func pullSuggestionBoxes(ctx context.Context, made map[int64]*anorak_model.AgentMadeComment) (map[int64]*SuggestionBox, error) {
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
	var by []int64
	for _, s := range found {
		if s.AppliedBy != 0 {
			by = append(by, s.AppliedBy)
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
		box := &SuggestionBox{Line: s.Line, EndLine: max(s.EndLine, s.Line), AppliedSHA: s.AppliedSHA}
		if s.AppliedSHA != "" {
			if box.AppliedBy = people[s.AppliedBy]; box.AppliedBy == nil {
				box.AppliedBy = user_model.NewGhostUser()
			}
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
