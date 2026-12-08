// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	docs_indexer "gitea.dev/modules/indexer/docs"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// indexConversation indexes a task of a repo driven by driverID with parts, each from the next event but a text after
// "+", which goes on with the event before.
func indexConversation(ctx context.Context, t *testing.T, repoID, index, driverID int64, updated timeutil.TimeStamp, texts ...string) int64 {
	task := &anorak_model.AgentTask{OwnerID: driverID, DriverID: driverID, RepoID: repoID, Index: index, Title: "Upload fix", Phase: agent.PhasePlan, Status: agent.StatusStopped}
	require.NoError(t, db.Insert(ctx, task))
	s := &anorak_model.HistorySearch{Kind: anorak_model.HistoryTask, ItemID: task.ID, RepoID: repoID, Gen: 1, Title: task.Title, Updated: updated}
	require.NoError(t, db.Insert(ctx, s))
	parts := make([]*anorak_model.HistoryPart, len(texts))
	var seq int64
	for i, text := range texts {
		text, more := strings.CutPrefix(text, "+")
		if !more {
			seq++
		}
		parts[i] = &anorak_model.HistoryPart{Page: 1, Seq: seq, Text: text}
	}
	require.NoError(t, anorak_model.SaveHistoryText(ctx, s, false, parts))
	require.NoError(t, publishHistory(ctx, s))
	return task.ID
}

func joinSnippet(parts []docs_indexer.SnippetPart) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

// TestSearchTaskConversations: a person finds past tasks of the repos they may read by what was said, their own first
// among equally good hits, with who said it and the event; never a repo they can't read; narrowed to one repo.
func TestSearchTaskConversations(t *testing.T) {
	f := newAgentsFixture(t)
	openHistoryIndex(f.ctx, t)
	t.Cleanup(func() {
		for _, id := range []int64{16, 39} {
			_ = anorak_model.DeleteAgentRowsByRepo(context.Background(), id)
		}
	})
	now := timeutil.TimeStampNow()
	mine := indexConversation(f.ctx, t, f.repo.ID, 1, f.user.ID, now, "Person (user2): the walrus test fails", "Agent: Retrying fixed it.", "Agent: Long answer starts here", "+and the orca part follows")
	theirs := indexConversation(f.ctx, t, 16, 1, 5, now+60, "Person (user2): the walrus test fails", "Agent: Retrying fixed it.", "Agent: Long answer starts here", "+and the orca part follows")
	indexConversation(f.ctx, t, 39, 1, 5, now, "Person (user5): the walrus secret") // limited_org's private repo, which user2 can't read

	res, err := SearchTaskConversations(f.ctx, f.user, nil, "walrus", 0)
	require.NoError(t, err)
	require.Len(t, res.Hits, 2, "never a repo the person can't read")
	assert.Equal(t, []int64{mine, theirs}, []int64{res.Hits[0].Task.ID, res.Hits[1].Task.ID}, "their own first, though older")
	hit := res.Hits[0]
	assert.Equal(t, []any{int64(1), SaidByPerson, "user2"}, []any{hit.Seq, hit.Said, hit.SaidBy})
	assert.Equal(t, "the walrus test fails", joinSnippet(hit.Snippet), "without its label")
	assert.Equal(t, 0, res.Next)

	res, err = SearchTaskConversations(f.ctx, f.user, f.repo, "retrying", 0)
	require.NoError(t, err)
	require.Len(t, res.Hits, 1, "narrowed to one repo")
	assert.Equal(t, []any{mine, int64(2), SaidByAgent}, []any{res.Hits[0].Task.ID, res.Hits[0].Seq, res.Hits[0].Said})

	res, err = SearchTaskConversations(f.ctx, f.user, f.repo, "orca", 0)
	require.NoError(t, err)
	require.Len(t, res.Hits, 1)
	assert.Equal(t, []any{int64(3), SaidByAgent}, []any{res.Hits[0].Seq, res.Hits[0].Said}, "a part going on from the one before says who as that one")
	assert.Equal(t, "and the orca part follows", joinSnippet(res.Hits[0].Snippet))

	limited := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 39})
	res, err = SearchTaskConversations(f.ctx, f.user, limited, "walrus", 0)
	require.NoError(t, err)
	assert.Empty(t, res.Hits)
}

func TestSaidBy(t *testing.T) {
	for _, c := range []struct{ text, said, name, label string }{
		{"Person (alex): hi", SaidByPerson, "alex", "Person (alex): "},
		{"Agent: done", SaidByAgent, "", "Agent: "},
		{"Plan revision 2:\n1. Fix", SaidByPlan, "", "Plan revision 2:\n"},
		{"Review (sign_off): fine", SaidByReview, "", "Review (sign_off): "},
		{"and more text", "", "", ""},
	} {
		said, name, label := saidBy(c.text)
		assert.Equal(t, []string{c.said, c.name, c.label}, []string{said, name, label}, c.text)
	}
	cut := cutLabel([]docs_indexer.SnippetPart{{Text: "Agent", Match: true}, {Text: ": fixed "}, {Text: "it", Match: true}}, "Agent: ")
	assert.Equal(t, []docs_indexer.SnippetPart{{Text: "fixed "}, {Text: "it", Match: true}}, cut, "a match in the label goes with it")
	kept := []docs_indexer.SnippetPart{{Text: "…the "}, {Text: "agent", Match: true}}
	assert.Equal(t, kept, cutLabel(kept, "Agent: "), "a snippet cut after its label keeps its text")
}
