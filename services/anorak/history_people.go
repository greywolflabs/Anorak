// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	docs_indexer "gitea.dev/modules/indexer/docs"
)

// People's search of past tasks' conversations from the task list:
// the index entries and repos agents search, each hit with the
// matching turn's snippet and who said it.

// Who said a snippet's words, from the label the index text gives each event (taskHistoryText).
const (
	SaidByPerson = "person"
	SaidByAgent  = "agent"
	SaidByPlan   = "plan"
	SaidByReview = "review"
)

// TaskConversationHit is a past task found by a person, with the first matching snippet: Seq and Said are its event's,
// empty when only the title matched.
type TaskConversationHit struct {
	Task    *anorak_model.AgentTask
	Repo    *repo_model.Repository
	Seq     int64
	Said    string
	SaidBy  string // a person's name, as the index read it
	Snippet []docs_indexer.SnippetPart
}

// TaskConversations is a page of hits. Next is the skip of the next page, 0 after the last; Repos counts the repos
// searched, LeftOut those past the search's cap.
type TaskConversations struct {
	Hits           []*TaskConversationHit
	Total, Next    int
	Repos, LeftOut int
}

// SearchTaskConversations searches the conversations of past tasks the person may read, in only or in the repos their
// dashboard lists, from the skip-th index hit on. Among hits as relevant as each other, the person's own come first.
func SearchTaskConversations(ctx context.Context, doer *user_model.User, only *repo_model.Repository, keyword string, skip int) (*TaskConversations, error) {
	var repos, leftOut []*repo_model.Repository
	if only != nil {
		if _, ok, err := canReadPastTasks(ctx, only, doer); err != nil || !ok {
			return &TaskConversations{}, err
		}
		repos = []*repo_model.Repository{only}
	} else {
		var err error
		if repos, leftOut, err = pastTaskRepos(ctx, doer, 0); err != nil {
			return nil, err
		}
	}
	res, err := searchPastTasks(ctx, repos, keyword, max(skip, 0))
	if err != nil {
		return nil, err
	}
	out := &TaskConversations{Total: res.Total, Repos: len(repos), LeftOut: len(leftOut)}
	if res.Hits > 0 && skip+res.Hits < res.Total {
		out.Next = skip + res.Hits
	}
	scores := map[*TaskConversationHit]float64{}
	for _, f := range res.Files {
		if f.Task.Unlisted {
			continue
		}
		hit := &TaskConversationHit{Task: f.Task, Repo: f.Repo}
		if len(f.Snippets) > 0 {
			s := f.Snippets[0]
			hit.Seq, hit.Snippet = s.Seq, s.Parts
			first, err := anorak_model.GetHistoryPartFirstOfSeq(ctx, f.History.ID, s.Seq)
			if err != nil {
				return nil, err
			}
			if first != nil {
				var label string
				hit.Said, hit.SaidBy, label = saidBy(first.Text)
				hit.Snippet = cutLabel(hit.Snippet, label)
			}
		}
		scores[hit] = f.Score
		out.Hits = append(out.Hits, hit)
	}
	slices.SortStableFunc(out.Hits, func(a, b *TaskConversationHit) int {
		if c := cmp.Compare(scores[b], scores[a]); c != 0 {
			return c
		}
		return cmp.Compare(notMine(a, doer), notMine(b, doer))
	})
	return out, nil
}

func notMine(h *TaskConversationHit, doer *user_model.User) int {
	if h.Task.DriverID == doer.ID {
		return 0
	}
	return 1
}

// saidBy reads who said an event's text from its label, and the label as written.
func saidBy(text string) (said, name, label string) {
	switch {
	case strings.HasPrefix(text, "Person ("):
		if n, _, ok := strings.Cut(text[len("Person ("):], "): "); ok {
			return SaidByPerson, n, "Person (" + n + "): "
		}
	case strings.HasPrefix(text, "Agent: "):
		return SaidByAgent, "", "Agent: "
	case strings.HasPrefix(text, "Plan revision "):
		if head, _, ok := strings.Cut(text, ":\n"); ok {
			return SaidByPlan, "", head + ":\n"
		}
	case strings.HasPrefix(text, "Review ("):
		if head, _, ok := strings.Cut(text, "): "); ok {
			return SaidByReview, "", head + "): "
		}
	}
	return "", "", ""
}

// cutLabel takes the label off a snippet that starts with it, matches inside it too.
func cutLabel(parts []docs_indexer.SnippetPart, label string) []docs_indexer.SnippetPart {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	if label == "" || !strings.HasPrefix(b.String(), label) {
		return parts
	}
	out := slices.Clone(parts)
	for n := len(label); n > 0 && len(out) > 0; {
		if len(out[0].Text) > n {
			out[0].Text = out[0].Text[n:]
			break
		}
		n -= len(out[0].Text)
		out = out[1:]
	}
	return out
}
