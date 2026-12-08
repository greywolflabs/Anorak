// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"os"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentLeaseHistory: a turn whose runner asks searches the repo's past tasks, issues and pull requests and reads
// each, page by page, as its driver may on the web; an older runner never gets them, and a unit the driver can't read
// is refused or missing.
func TestAgentLeaseHistory(t *testing.T) {
	f := newAgentsFixture(t)
	openHistoryIndex(f.ctx, t)
	past := f.must(0, AgentCommand{Op: OpCreate, Title: "Fix the flaky upload", BaseBranch: "master", Engine: "claude", Model: "opus", Text: "the zebrafish test fails"}).Index
	f.must(past, AgentCommand{Op: OpStop})
	node := f.must(0, AgentCommand{Op: OpCreate, Title: "Pipeline", BaseBranch: "master", Engine: "claude", Model: "opus", Text: "a zebrafish in a pipeline"}).Index
	f.must(node, AgentCommand{Op: OpStop})
	nodeTask := f.task(node)
	nodeTask.NodeRunID = 7
	_, err := db.GetEngine(f.ctx).ID(nodeTask.ID).Cols("node_run_id").Update(nodeTask)
	require.NoError(t, err)
	require.NoError(t, db.Insert(f.ctx, &issues_model.Issue{RepoID: f.repo.ID, Index: 1000, PosterID: 2, Title: "Walrus crash", Content: "the walrus crashes on start"}))
	require.NoError(t, db.Insert(f.ctx, &issues_model.Issue{RepoID: f.repo.ID, Index: 1001, PosterID: 2, Title: "Fix the walrus", Content: "a walrus fix", IsPull: true}))
	catchUpAllHistory(f.ctx, t)

	runner := fixtureRunner(t, f)
	f.create()
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	require.True(t, lease.DocsHistory)
	search := func(in, query string, history bool) (*agent.DriveSearch, error) {
		return AgentLeaseDriveSearch(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, in, query, 0, true, false, history)
	}
	read := func(task, issue int64, history bool, pages, next string) (*agent.DriveText, error) {
		return AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, "", task, 0, issue, false, history, "", pages, next)
	}

	res, err := search("", "zebrafish", true)
	require.NoError(t, err)
	require.Len(t, res.Files, 1, "never the node task")
	assert.Equal(t, agent.HitTask, res.Files[0].Kind)
	assert.Equal(t, past, res.Files[0].Task)
	assert.Equal(t, "Fix the flaky upload", res.Files[0].TaskTitle)
	assert.Equal(t, string(agent.StatusStopped), res.Files[0].Status)
	assert.NotEmpty(t, res.Files[0].Updated)
	require.NotEmpty(t, res.Files[0].Snippets)
	assert.Equal(t, 1, res.Files[0].Snippets[0].Page)
	res, err = search("", "zebrafish", false)
	require.NoError(t, err)
	assert.Empty(t, res.Files, "an older runner never gets past work")

	res, err = search(agent.DriveInIssues, "walrus", true)
	require.NoError(t, err)
	require.Len(t, res.Files, 1)
	hit := res.Files[0]
	assert.Equal(t, []any{agent.HitIssue, int64(1000), "Walrus crash", "open", ""}, []any{hit.Kind, hit.Issue, hit.Title, hit.State, hit.Path})
	res, err = search(agent.DriveInPulls, "walrus", true)
	require.NoError(t, err)
	require.Len(t, res.Files, 1)
	assert.Equal(t, agent.HitPull, res.Files[0].Kind)
	assert.Equal(t, int64(1001), res.Files[0].Issue)
	for _, c := range []struct {
		in      string
		history bool
	}{{agent.DriveInTasks, false}, {"wiki", true}} {
		_, err = search(c.in, "x", c.history)
		assertAgentErr(t, err, "invalid")
	}
	_, err = AgentLeaseDriveSearch(f.ctx, runner, lease.Attempt, lease.Gen, "", 3, agent.DriveInTasks, "x", 0, true, true, true)
	assertAgentErr(t, err, "invalid")

	conv, err := read(past, 0, true, "", "")
	require.NoError(t, err)
	assert.Equal(t, agent.HitTask, conv.Kind)
	assert.Equal(t, past, conv.Task)
	assert.Equal(t, 1, conv.Pages)
	require.NotEmpty(t, conv.Parts)
	assert.Equal(t, "Person ("+f.user.Name+"): the zebrafish test fails", conv.Parts[0].Text)
	assert.Equal(t, int64(1), conv.Parts[0].Seq, "task.created, the journal's first event, which read_task opens after 0")
	_, err = read(past, 0, false, "", "")
	assertAgentErr(t, err, "invalid")
	_, err = read(node, 0, true, "", "")
	assertAgentErr(t, err, "not_found")
	issue, err := read(0, 1000, true, "1", "")
	require.NoError(t, err)
	assert.Equal(t, agent.HitIssue, issue.Kind)
	assert.Equal(t, "Walrus crash", issue.Title)
	require.Len(t, issue.Parts, 1)
	assert.True(t, strings.HasSuffix(issue.Parts[0].Text, "the walrus crashes on start"))
	_, err = read(0, 9999, true, "", "")
	assertAgentErr(t, err, "not_found")
	_, err = AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, "", past, 0, 1000, false, true, "", "", "")
	assertAgentErr(t, err, "invalid")

	// a repo without issues: searching them is refused, reading one is missing, pull requests stay
	_, err = db.GetEngine(f.ctx).Where("repo_id = ? AND type = ?", f.repo.ID, unit_model.TypeIssues).Delete(new(repo_model.RepoUnit))
	require.NoError(t, err)
	_, err = search(agent.DriveInIssues, "walrus", true)
	assertAgentErr(t, err, "refused")
	_, err = read(0, 1000, true, "", "")
	assertAgentErr(t, err, "not_found")
	res, err = search("", "walrus", true)
	require.NoError(t, err)
	require.Len(t, res.Files, 1)
	assert.Equal(t, agent.HitPull, res.Files[0].Kind)
}

// otherAgentsRepo readies another repo for tasks, empty, on the fixture's host, as newAgentsFixture readies its own.
func otherAgentsRepo(t *testing.T, f *agentsFixture, id int64) (*repo_model.Repository, access_model.Permission) {
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: id})
	reset := func(ctx context.Context) { // rows and journals both, or a later test's catch-up brings the tasks back
		require.NoError(t, anorak_model.DeleteAgentRowsByRepo(ctx, id))
		require.NoError(t, os.RemoveAll(gitrepo.RepoLocalPath(repo.AgentsStorageRepo())))
		for _, key := range []string{"anorak.agentsincarnation", "anorak.journalstore"} {
			if err := gitcmd.NewCommand("config", "--local", "--unset-all").AddDynamicArguments(key).WithRepo(repo).Run(ctx); !gitcmd.IsErrorExitCode(err, 5) {
				require.NoError(t, err)
			}
		}
	}
	reset(f.ctx)
	t.Cleanup(func() { reset(context.Background()) })
	require.NoError(t, db.Insert(f.ctx, &repo_model.RepoUnit{RepoID: id, Type: unit_model.TypeAgents}))
	require.NoError(t, SetRepoAgentHost(f.ctx, repo, fixtureRunner(t, f).ID))
	perm, err := access_model.GetDoerRepoPermission(f.ctx, repo, f.user)
	require.NoError(t, err)
	return repo, perm
}

// indexPastTask indexes a people's task of a repo with one line of text and no journal: enough for search, never for a
// read.
func indexPastTask(ctx context.Context, t *testing.T, repoID, index int64, text string, updated timeutil.TimeStamp) {
	task := &anorak_model.AgentTask{OwnerID: 2, DriverID: 2, RepoID: repoID, Index: index, Title: "Past " + text, Phase: agent.PhasePlan, Status: agent.StatusStopped}
	require.NoError(t, db.Insert(ctx, task))
	s := &anorak_model.HistorySearch{Kind: anorak_model.HistoryTask, ItemID: task.ID, RepoID: repoID, Gen: 1, Title: task.Title, Updated: updated}
	require.NoError(t, db.Insert(ctx, s))
	require.NoError(t, anorak_model.SaveHistoryText(ctx, s, false, []*anorak_model.HistoryPart{{Page: 1, Text: "Person (user2): " + text}}))
	require.NoError(t, publishHistory(ctx, s))
}

// TestAgentLeaseHistoryRepos: a person's turn on their own account searches past tasks of their other repos with scope
// repos and reads one, each hit naming its repo; never this repo's, never a repo they can't read, which is missing
// like one that doesn't exist; the cap keeps the newest repos and names some it left out.
func TestAgentLeaseHistoryRepos(t *testing.T) {
	f := newAgentsFixture(t)
	openHistoryIndex(f.ctx, t)
	runner := fixtureRunner(t, f)
	repo2, perm2 := otherAgentsRepo(t, f, 2)
	created, err := RunAgentCommand(f.ctx, f.user, perm2, repo2, 0, AgentCommand{Op: OpCreate, IdempotencyKey: newAgentID(), Title: "Fix the narwhal upload", BaseBranch: "master", Engine: "claude", Model: "opus", Text: "the narwhal test fails"})
	require.NoError(t, err)
	_, err = RunAgentCommand(f.ctx, f.user, perm2, repo2, created.Index, AgentCommand{Op: OpStop, IdempotencyKey: newAgentID()})
	require.NoError(t, err)
	here := f.must(0, AgentCommand{Op: OpCreate, Title: "Here", BaseBranch: "master", Engine: "claude", Model: "opus", Text: "a narwhal here too"}).Index
	f.must(here, AgentCommand{Op: OpStop})
	catchUpAllHistory(f.ctx, t)
	t.Cleanup(func() { // later tests see user2's tasks in every repo
		for _, id := range []int64{15, 16, 31, 39} {
			_ = anorak_model.DeleteAgentRowsByRepo(context.Background(), id)
		}
	})
	limited := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 39}) // limited_org's private repo, which user2 can't read
	indexPastTask(f.ctx, t, limited.ID, 1, "narwhal secret", timeutil.TimeStampNow()+300)

	f.create()
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	require.True(t, lease.DocsHistoryRepos)
	search := func(scope, repo, in string, history bool) (*agent.DriveSearch, error) {
		return AgentLeaseHistoryReposSearch(f.ctx, runner, lease.Attempt, lease.Gen, scope, repo, 0, in, "narwhal", 0, history)
	}
	read := func(repo string, task int64) (*agent.DriveText, error) {
		return AgentLeaseHistoryReposText(f.ctx, runner, lease.Attempt, lease.Gen, "", repo, task, 0, 0, true, "", "", "")
	}

	res, err := search(agent.DriveScopeRepos, "", "", true)
	require.NoError(t, err)
	assert.Equal(t, 1, res.Repos, "repo2 alone: never this repo, never one the driver can't read")
	require.Len(t, res.Files, 1)
	hit := res.Files[0]
	assert.Equal(t, []any{agent.HitTask, "user2/repo2", created.Index, "Fix the narwhal upload"}, []any{hit.Kind, hit.Repo, hit.Task, hit.TaskTitle})
	assert.NotEmpty(t, hit.Snippets)
	res, err = search("", "user2/repo2", agent.DriveInTasks, true)
	require.NoError(t, err)
	assert.Len(t, res.Files, 1, "repo alone means scope repos")
	for _, name := range []string{limited.FullName(), "user2/nothing", "nothing"} {
		_, err = search(agent.DriveScopeRepos, name, "", true)
		assertAgentErr(t, err, "not_found")
	}
	_, err = search(agent.DriveScopeRepos, f.repo.FullName(), "", true)
	assertAgentErr(t, err, "invalid")
	for _, c := range []struct {
		scope, in string
		history   bool
	}{{agent.DriveScopeRepos, agent.DriveInIssues, true}, {agent.DriveScopeRepos, "", false}, {agent.DriveScopeMine, "", true}} {
		_, err = search(c.scope, "", c.in, c.history)
		assertAgentErr(t, err, "invalid")
	}
	_, err = AgentLeaseHistoryReposSearch(f.ctx, runner, lease.Attempt, lease.Gen, agent.DriveScopeRepos, "", 3, "", "narwhal", 0, true)
	assertAgentErr(t, err, "invalid")

	conv, err := read("user2/repo2", created.Index)
	require.NoError(t, err)
	assert.Equal(t, []any{agent.HitTask, "user2/repo2", created.Index}, []any{conv.Kind, conv.Repo, conv.Task})
	require.NotEmpty(t, conv.Parts)
	assert.Equal(t, "Person ("+f.user.Name+"): the narwhal test fails", conv.Parts[0].Text)
	_, err = read(limited.FullName(), 1)
	assertAgentErr(t, err, "not_found")
	_, err = read("user2/repo2", 999)
	assertAgentErr(t, err, "not_found")
	_, err = read("user2/repo2", 0)
	assertAgentErr(t, err, "invalid")

	// the cap keeps the newest repos, by task activity, and names the next
	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.HistorySearch)).Where("repo_id = ?", repo2.ID).Update(map[string]any{"updated": 1})
	require.NoError(t, err)
	indexPastTask(f.ctx, t, 15, 1, "narwhal fifteen", 4) // no code unit: never searched
	indexPastTask(f.ctx, t, 31, 1, "narwhal twenty", 2)
	indexPastTask(f.ctx, t, 16, 1, "narwhal sixteen", 3)
	defer test.MockVariableValue(&historyReposMax, 1)()
	defer test.MockVariableValue(&historyReposLeftOut, 1)()
	res, err = search(agent.DriveScopeRepos, "", "", true)
	require.NoError(t, err)
	assert.Equal(t, 1, res.Repos)
	assert.Equal(t, []string{"user2/repo20"}, res.ReposLeftOut)
	require.Len(t, res.Files, 1)
	assert.Equal(t, "user2/repo16", res.Files[0].Repo)

	t.Run("only a person's own task on their own account", func(t *testing.T) {
		task := &anorak_model.AgentTask{DriverID: f.user.ID}
		turn := &anorak_model.AgentTurn{Mode: agent.PhasePlan, Identity: agent.TurnIdentity{DriverID: f.user.ID, CredentialOwnerID: f.user.ID}}
		assert.True(t, leaseHistoryRepos(task, turn))
		turn.Identity.CredentialOwnerID = 4
		assert.False(t, leaseHistoryRepos(task, turn), "a turn run on another person's account")
		turn.Identity.CredentialOwnerID = f.user.ID
		task.NodeRunID = 7
		assert.False(t, leaseHistoryRepos(task, turn), "a pipeline's node turn")
		task.NodeRunID = 0
		task.DriverID = 4
		assert.False(t, leaseHistoryRepos(task, turn), "a task someone else took over")
		task.DriverID = f.user.ID
		turn.Mode = agent.PhaseReview
		assert.False(t, leaseHistoryRepos(task, turn), "a review turn")
	})
}
