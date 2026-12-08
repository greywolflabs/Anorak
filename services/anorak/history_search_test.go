// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	"gitea.dev/modules/anorak/agent"
	docs_indexer "gitea.dev/modules/indexer/docs"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// openHistoryIndex opens an empty index and empties the history tables, as the pass would find them.
func openHistoryIndex(ctx context.Context, t *testing.T) {
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.HistorySearch), new(anorak_model.HistoryPart)))
	for _, key := range []string{historySince, historyBackfill, historyTextAt} {
		require.NoError(t, system_model.SaveAppStateContent(ctx, key, ""))
	}
	idx := docs_indexer.NewBleveIndexer(t.TempDir())
	_, err := idx.Init(ctx)
	require.NoError(t, err)
	docsIndex.Store(&idx)
	t.Cleanup(func() {
		docsIndex.Store(nil)
		idx.Close()
	})
}

// catchUpAllHistory runs the worker on everything that lags, as the queue would, and drops what is gone.
func catchUpAllHistory(ctx context.Context, t *testing.T) {
	tasks, err := anorak_model.ListTasksBehindHistory(ctx, 0, 1000)
	require.NoError(t, err)
	for _, task := range tasks {
		require.NoError(t, catchUpHistory(ctx, anorak_model.HistoryTask, task.ID))
	}
	require.NoError(t, historyBackfillIssues(ctx))
	issues, err := anorak_model.ListHistoryRowsBehind(ctx, anorak_model.HistoryIssue, 0, 1000)
	require.NoError(t, err)
	for _, id := range issues {
		require.NoError(t, catchUpHistory(ctx, anorak_model.HistoryIssue, id))
	}
	require.NoError(t, pushHistoryBehind(ctx)) // without a queue, only its drops do anything
}

func searchHistory(ctx context.Context, t *testing.T, repo *repo_model.Repository, reader DriveReader, in, keyword string) *DriveSearchResult {
	res, err := SearchDriveIn(ctx, RepoDrive(repo), reader, DriveIn{Kind: in}, keyword, 1)
	require.NoError(t, err)
	return res
}

// TestHistorySearchTasks: a task's messages, replies and plans are found on the page of their turn by readers of tasks,
// never its tool results; a rename, a node task and a delete keep the index right.
func TestHistorySearchTasks(t *testing.T) {
	f := newAgentsFixture(t)
	openHistoryIndex(f.ctx, t)
	index := f.must(0, AgentCommand{Op: OpCreate, Title: "Fix the flaky upload", BaseBranch: "master", Engine: "claude", Model: "opus", Text: "the zebrafish test fails"}).Index
	attempt, gen := f.lease(index)
	turn := f.task(index).TurnID
	_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{
		runnerEvent(agent.KindToolCall, turn, agent.ToolCall{CallID: "c1", Tool: "shell", Title: "ls", Input: json.Value(`{"cmd":"ls"}`)}),
		runnerEvent(agent.KindToolResult, turn, agent.ToolResult{CallID: "c1", Status: agent.ToolOK, Output: "quokka.txt"}),
		runnerEvent(agent.KindMessageAgent, turn, agent.MessageAgent{Text: "Retrying the zebrafish upload fixed it."}),
	})
	require.NoError(t, err)
	catchUpAllHistory(f.ctx, t)

	tasks := DriveReader{Tasks: true}
	res := searchHistory(f.ctx, t, f.repo, tasks, "", "zebrafish")
	require.Len(t, res.Files, 1)
	hit := res.Files[0]
	require.NotNil(t, hit.Task)
	assert.Equal(t, index, hit.Task.Index)
	require.NotEmpty(t, hit.Snippets)
	for _, s := range hit.Snippets {
		assert.Equal(t, 1, s.Page, "the turn")
	}
	parts, err := anorak_model.GetHistoryParts(f.ctx, hit.History.ID)
	require.NoError(t, err)
	var text []string
	for _, p := range parts {
		text = append(text, p.Text)
	}
	assert.Equal(t, []string{"Person (" + f.user.Name + "): the zebrafish test fails", "Agent: Retrying the zebrafish upload fixed it."}, text)
	assert.Empty(t, searchHistory(f.ctx, t, f.repo, DriveReader{}, "", "zebrafish").Files, "a reader without tasks")
	assert.Empty(t, searchHistory(f.ctx, t, f.repo, tasks, DriveInIssues, "zebrafish").Files)
	assert.Empty(t, searchHistory(f.ctx, t, f.repo, tasks, "", "quokka").Files, "tool calls and results aren't indexed")
	assert.Len(t, searchHistory(f.ctx, t, f.repo, tasks, DriveInTasks, "flaky").Files, 1, "found by its title")

	f.must(index, AgentCommand{Op: OpRename, Title: "Retry uploads"})
	catchUpAllHistory(f.ctx, t)
	assert.Len(t, searchHistory(f.ctx, t, f.repo, tasks, "", "retry").Files, 1)
	assert.Empty(t, searchHistory(f.ctx, t, f.repo, tasks, "", "flaky").Files)

	task := f.task(index)
	f.must(index, AgentCommand{Op: OpStop})
	require.NoError(t, DeleteAgentTask(f.ctx, f.user, f.perm, f.repo, index, false))
	assert.Empty(t, searchHistory(f.ctx, t, f.repo, tasks, "", "zebrafish").Files, "a deleted task's hits hide at once")
	row, err := anorak_model.GetHistorySearch(f.ctx, anorak_model.HistoryTask, task.ID)
	require.NoError(t, err)
	require.NotNil(t, row)
	assert.True(t, row.Deleted)
	parts, err = anorak_model.GetHistoryParts(f.ctx, row.ID)
	require.NoError(t, err)
	assert.Empty(t, parts, "its text goes with the task")
	catchUpAllHistory(f.ctx, t)
	row, err = anorak_model.GetHistorySearch(f.ctx, anorak_model.HistoryTask, task.ID)
	require.NoError(t, err)
	assert.Nil(t, row, "and its row once its entry is gone")

	node := f.must(0, AgentCommand{Op: OpCreate, Title: "Pipeline", BaseBranch: "master", Engine: "claude", Model: "opus", Text: "the zebrafish again"}).Index
	nodeTask := f.task(node)
	nodeTask.NodeRunID = 7
	_, err = db.GetEngine(f.ctx).ID(nodeTask.ID).Cols("node_run_id").Update(nodeTask)
	require.NoError(t, err)
	catchUpAllHistory(f.ctx, t)
	assert.Empty(t, searchHistory(f.ctx, t, f.repo, tasks, "", "zebrafish").Files, "never a node task")
}

// TestHistorySearchIssues: issues and pull requests are found by readers of each, with their posts as pages; a
// comment, its delete and a pending review keep to what readers see on the issue.
func TestHistorySearchIssues(t *testing.T) {
	f := newDocsFixture(t)
	openHistoryIndex(f.ctx, t)
	issue := &issues_model.Issue{RepoID: f.repo.ID, Index: 1000, PosterID: 2, Title: "Walrus crash", Content: "the walrus crashes on start"}
	pull := &issues_model.Issue{RepoID: f.repo.ID, Index: 1001, PosterID: 2, Title: "Fix the walrus", Content: "a walrus fix", IsPull: true}
	require.NoError(t, db.Insert(f.ctx, issue))
	require.NoError(t, db.Insert(f.ctx, pull))
	catchUpAllHistory(f.ctx, t)

	issues, pulls := DriveReader{Issues: true}, DriveReader{Pulls: true}
	res := searchHistory(f.ctx, t, f.repo, issues, "", "walrus")
	require.Len(t, res.Files, 1)
	assert.Equal(t, issue.ID, res.Files[0].Issue.ID)
	res = searchHistory(f.ctx, t, f.repo, pulls, "", "walrus")
	require.Len(t, res.Files, 1)
	assert.Equal(t, pull.ID, res.Files[0].Issue.ID)
	assert.Len(t, searchHistory(f.ctx, t, f.repo, DriveReader{Issues: true, Pulls: true}, DriveInPulls, "walrus").Files, 1)
	assert.Empty(t, searchHistory(f.ctx, t, f.repo, DriveReader{}, "", "walrus").Files)

	comment := &issues_model.Comment{Type: issues_model.CommentTypeComment, IssueID: issue.ID, PosterID: 2, Content: "a narwhal saw it too"}
	require.NoError(t, db.Insert(f.ctx, comment))
	review := &issues_model.Review{Type: issues_model.ReviewTypePending, IssueID: pull.ID, ReviewerID: 2}
	require.NoError(t, db.Insert(f.ctx, review))
	require.NoError(t, db.Insert(f.ctx, &issues_model.Comment{Type: issues_model.CommentTypeCode, IssueID: pull.ID, PosterID: 2, ReviewID: review.ID, TreePath: "a.go", Line: 3, Content: "pangolin"}))
	bumpHistoryIssue(f.ctx, issue)
	bumpHistoryIssue(f.ctx, pull)
	catchUpAllHistory(f.ctx, t)
	res = searchHistory(f.ctx, t, f.repo, issues, "", "narwhal")
	require.Len(t, res.Files, 1)
	require.Len(t, res.Files[0].Snippets, 1)
	assert.Equal(t, 2, res.Files[0].Snippets[0].Page, "the issue's second post")
	assert.Empty(t, searchHistory(f.ctx, t, f.repo, pulls, "", "pangolin").Files, "a pending review only its author sees")

	review.Type = issues_model.ReviewTypeComment
	_, err := db.GetEngine(f.ctx).ID(review.ID).Cols("type").Update(review)
	require.NoError(t, err)
	bumpHistoryIssue(f.ctx, pull)
	catchUpAllHistory(f.ctx, t)
	assert.Len(t, searchHistory(f.ctx, t, f.repo, pulls, "", "pangolin").Files, 1, "once submitted")

	_, err = db.GetEngine(f.ctx).ID(comment.ID).Delete(new(issues_model.Comment))
	require.NoError(t, err)
	bumpHistoryIssue(f.ctx, issue)
	catchUpAllHistory(f.ctx, t)
	assert.Empty(t, searchHistory(f.ctx, t, f.repo, issues, "", "narwhal").Files)

	// a missed notification: the least recently read rows are read again by the pass
	_, err = db.GetEngine(f.ctx).ID(issue.ID).Cols("content").NoAutoTime().Update(&issues_model.Issue{Content: "now an otter"})
	require.NoError(t, err)
	require.NoError(t, HistorySearchPass(f.ctx))
	catchUpAllHistory(f.ctx, t)
	assert.Len(t, searchHistory(f.ctx, t, f.repo, issues, "", "otter").Files, 1)

	_, err = db.GetEngine(f.ctx).ID(issue.ID).Delete(new(issues_model.Issue))
	require.NoError(t, err)
	assert.Empty(t, searchHistory(f.ctx, t, f.repo, issues, "", "otter").Files, "a deleted issue's hit hides at once")
	catchUpAllHistory(f.ctx, t)
	row, err := anorak_model.GetHistorySearch(f.ctx, anorak_model.HistoryIssue, issue.ID)
	require.NoError(t, err)
	assert.Nil(t, row)
}

// TestHistoryTextVersion: texts read an older way are dropped once and read again.
func TestHistoryTextVersion(t *testing.T) {
	f := newDocsFixture(t)
	openHistoryIndex(f.ctx, t)
	catchUpAllHistory(f.ctx, t)
	rows, err := anorak_model.ListHistoryLeastRead(f.ctx, 1)
	require.NoError(t, err)
	require.NotEmpty(t, rows, "the fixtures' issues")
	before := rows[0]
	require.NoError(t, system_model.SaveAppStateContent(f.ctx, historyTextAt, "1"))
	require.NoError(t, resetHistoryTextIfOld(f.ctx))
	after, err := anorak_model.GetHistorySearch(f.ctx, before.Kind, before.ItemID)
	require.NoError(t, err)
	assert.Equal(t, int64(1), after.Want-before.Want, "marked for reading again")
	assert.Zero(t, after.DoneGen, "its entry hides until it is published again")
	parts, err := anorak_model.GetHistoryParts(f.ctx, after.ID)
	require.NoError(t, err)
	assert.Empty(t, parts)
	require.NoError(t, resetHistoryTextIfOld(f.ctx))
	again, err := anorak_model.GetHistorySearch(f.ctx, before.Kind, before.ItemID)
	require.NoError(t, err)
	assert.Equal(t, after.Want, again.Want, "once")
	catchUpAllHistory(f.ctx, t)
	parts, err = anorak_model.GetHistoryParts(f.ctx, after.ID)
	require.NoError(t, err)
	assert.NotEmpty(t, parts, "read again")
}

func TestAddHistoryText(t *testing.T) {
	parts, size, cut := addHistoryText(nil, 2, strings.Repeat("é", historyPartMax), 0, 1024*1024*1024, false)
	require.Len(t, parts, 2, "split at a character")
	assert.Equal(t, 2, parts[1].Page)
	assert.Equal(t, int64(2*historyPartMax), size)
	assert.False(t, cut)

	parts, size, cut = addHistoryText(nil, 1, "abcdef", 0, 4, false)
	require.Len(t, parts, 1)
	assert.Equal(t, "abcd", parts[0].Text)
	assert.Equal(t, int64(4), size)
	assert.True(t, cut)
	parts, _, cut = addHistoryText(parts, 1, "more", size, 4, cut)
	assert.Len(t, parts, 1, "nothing after the cut")
	assert.True(t, cut)
}
