// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"
	"slices"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentAddRepo: the agent's add_repo asks on a card the server makes whatever the driver's settings, adds nothing
// unless allowed, adds once what the card showed and joins the running attempt, and refuses once the card's facts
// changed or the repo was removed.
func TestAgentAddRepo(t *testing.T) {
	f, utf8, glob := addedReposFixture(t)
	addExtension(t, f)
	index, err := f.createBuilding("Add dark mode")
	require.NoError(t, err)
	task := f.task(index)
	setBranch(t, f, task.Branch, task.BranchSHA) // home's push needs the hooks of a built binary
	defer setBranch(t, f, task.Branch, "")
	attempt, gen := f.lease(index)
	runner := fixtureRunner(t, f)

	l, err := leaseOf(f.ctx, f.repo, attempt, gen, time.Now().Add(time.Hour), nil)
	require.NoError(t, err)
	assert.True(t, l.AddRepo)
	off := test.MockVariableValue(&setting.AnorakAgents.AddedRepos, false)
	l, err = leaseOf(f.ctx, f.repo, attempt, gen, time.Now().Add(time.Hour), nil)
	require.NoError(t, err)
	assert.False(t, l.AddRepo, "switched off")
	off()

	// every group at Do it, and still a card
	task = f.task(index)
	task.Permissions = agent.Permissions{}.Resolve(true)
	for g := range task.Permissions {
		task.Permissions[g] = agent.PermissionDo
	}
	_, err = db.GetEngine(f.ctx).ID(task.ID).Cols("permissions").Update(task)
	require.NoError(t, err)

	cardOf := func(input string) (*agent.ToolCard, error) {
		return AgentLeaseToolCard(f.ctx, runner, attempt, gen, agent.ToolCardAsk{Tool: agent.ToolAddRepo, Input: json.Value(input)})
	}
	for input, code := range map[string]string{
		`{"repo":"user2/repo16","why":"x"}`: "added_repo_private",
		`{"repo":"user10/repo6","why":"x"}`: "not_found", // private and unreadable: as one that doesn't exist
		`{"repo":"user2/nope","why":"x"}`:   "not_found",
		`{"repo":"user2/repo1","why":"x"}`:  "invalid",
		`{"repo":"user2/utf8"}`:             "invalid", // no reason
	} {
		_, err := cardOf(input)
		assertAgentErr(t, err, code)
	}
	card, err := cardOf(`{"repo":"user2/utf8","why":"the API lives there"}`)
	require.NoError(t, err)
	branch := fmt.Sprintf("repo1/task/%d-add-dark-mode", index)
	assert.Equal(t, fmt.Sprintf("Add user2/utf8 to this task so the agent can change it there, on the branch %s, starting from master. Its pull request opens with this task's.\nThe agent says: \"the API lives there\"", branch), card.Summary)
	assert.Empty(t, card.Edit)
	assert.Equal(t, "/repos", card.Request.Path)

	ask := func(c *agent.ToolCard, decision agent.ApprovalDecision) string {
		t.Helper()
		id := newAgentID()
		r := agent.ApprovalRequested{RequestID: id, CallID: "c-" + id, Tool: agent.ToolAddRepo, Summary: c.Summary, Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}, Pin: c.Pin, Seal: c.Seal, Edit: c.Edit}
		_, err := IngestAgentLease(f.ctx, runner, attempt, &agent.EventBatch{Gen: gen, Events: []agent.RunnerEvent{runnerEvent(agent.KindApprovalRequested, f.task(index).TurnID, r)}})
		require.NoError(t, err)
		f.must(index, AgentCommand{Op: OpAnswer, RequestID: id, Decision: decision})
		return id
	}
	call := func(id string, body json.Value) (*agent.LeaseAddedRepo, error) {
		var in agent.AddRepoCall
		require.NoError(t, json.Unmarshal(body, &in))
		return AgentLeaseAddRepo(pinnedCall(f.ctx, t, id, "POST", "/repos", body), runner, attempt, gen, in)
	}
	added := func() int64 {
		n, err := db.GetEngine(f.ctx).Where("task_id = ? AND kind = ?", task.ID, agent.KindRepoAdded).Count(new(anorak_model.AgentEvent))
		require.NoError(t, err)
		return n
	}

	_, err = call("", card.Request.Body)
	assertAgentErr(t, err, "refused") // no card
	denied := ask(card, agent.Deny)
	_, err = call(denied, card.Request.Body)
	assertAgentErr(t, err, "refused")
	assert.Zero(t, added(), "a denied card adds nothing")

	allowed := ask(card, agent.AllowOnce)
	_, err = call(allowed, json.Value(`{"repo":"user2/glob","repo_id":42}`))
	assert.ErrorIs(t, err, errCardMismatch, "another repo than the card's")
	entry, err := call(allowed, card.Request.Body)
	require.NoError(t, err)
	row := f.taskRepo(index, utf8.ID)
	assert.Equal(t, agent.LeaseAddedRepo{
		ID: utf8.ID, Owner: "user2", Name: "utf8", CloneURL: repo_model.ComposeHTTPSCloneURL(f.ctx, "user2", "utf8"),
		Folder: ".anorak-repos/user2/utf8", BaseBranch: "master", Branch: branch, BaseSHA: row.BranchSHA, AddedSeq: row.AddedSeq,
	}, *entry)
	assert.True(t, row.Used)
	again, err := call(allowed, card.Request.Body)
	require.NoError(t, err, "a retry under the card answers what it did")
	assert.Equal(t, entry, again)
	assert.EqualValues(t, 1, added(), "once")
	l, err = leaseOf(f.ctx, f.repo, attempt, gen, time.Now().Add(time.Hour), nil)
	require.NoError(t, err)
	assert.Equal(t, []agent.LeaseAddedRepo{*entry}, l.Repos, "the attempt has it, as if its lease had named it")
	resumed, err := AgentLeaseRepos(f.ctx, runner, attempt, gen)
	require.NoError(t, err)
	assert.Equal(t, []agent.LeaseAddedRepo{*entry}, resumed)
	b, err := AgentLeaseBranch(f.ctx, runner, attempt, gen)
	require.NoError(t, err)
	assert.Equal(t, row.BranchSHA, b.Repos[utf8.ID].Head, "the branch watch sees it")

	// the repo leaves the task: the renewal says so, and the card adds it no more
	f.must(index, AgentCommand{Op: OpRemoveRepo, Repo: "user2/utf8"})
	renewal, err := RenewAgentLease(f.ctx, runner, attempt, &agent.RenewRequest{Gen: gen})
	require.NoError(t, err)
	assert.True(t, slices.ContainsFunc(renewal.Commands, func(c agent.Command) bool {
		return c.Op == agent.CommandRepoRemoved && c.RepoID == utf8.ID
	}))
	_, err = call(allowed, card.Request.Body)
	assertAgentErr(t, err, "removed")
	resumed, err = AgentLeaseRepos(f.ctx, runner, attempt, gen)
	require.NoError(t, err)
	assert.Empty(t, resumed, "a host resuming the attempt doesn't make it again")
	f.must(index, AgentCommand{Op: OpAddRepo, Repos: []TaskRepoPick{{Repo: "user2/utf8"}}})
	resumed, err = AgentLeaseRepos(f.ctx, runner, attempt, gen)
	require.NoError(t, err)
	assert.Empty(t, resumed, "nor takes the driver's add again for the attempt's earlier one: it is in the next turn")
	_, err = call(allowed, card.Request.Body)
	assertAgentErr(t, err, "removed")

	// what the card showed changed before the call: glob became more open than home
	globCard, err := cardOf(`{"repo":"user2/glob","why":"docs"}`)
	require.NoError(t, err)
	globAllowed := ask(globCard, agent.AllowOnce)
	_, err = db.GetEngine(f.ctx).ID(f.repo.ID).Cols("is_private").Update(&repo_model.Repository{IsPrivate: true})
	require.NoError(t, err)
	_, err = call(globAllowed, globCard.Request.Body)
	assertAgentErr(t, err, "conflict")
	_, has, err := anorak_model.GetAgentTaskRepo(f.ctx, task.ID, glob.ID)
	require.NoError(t, err)
	assert.False(t, has)

	// more open now: the card shows the public name, from the title unless the agent gave one, and offers to edit it
	globCard, err = cardOf(`{"repo":"user2/glob","why":"docs"}`)
	require.NoError(t, err)
	public := fmt.Sprintf("%d-add-dark-mode", index)
	assert.Contains(t, globCard.Summary, fmt.Sprintf("In user2/glob, the branch will be called task/%s and the pull request %s, from the task's title.", public, public))
	assert.Equal(t, public, globCard.Edit)
	assert.True(t, checkCardSeal(attempt, &agent.ApprovalRequested{Tool: agent.ToolAddRepo, Summary: globCard.Summary, Pin: globCard.Pin, Seal: globCard.Seal, Edit: globCard.Edit}))
	assert.False(t, checkCardSeal(attempt, &agent.ApprovalRequested{Tool: agent.ToolAddRepo, Summary: globCard.Summary, Pin: globCard.Pin, Seal: globCard.Seal, Edit: "other"}), "the name is sealed")
	named, err := cardOf(`{"repo":"user2/glob","why":"docs","name":"Docs fix"}`)
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("%d-docs-fix", index), named.Edit)
	entry, err = call(ask(named, agent.AllowOnce), named.Request.Body)
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("task/%d-docs-fix", index), entry.Branch)
}

// TestAgentAddRepoProjection: repo.used with an attempt adds the repo to that attempt, from a ready row not used yet;
// an old repo.used without one changes no attempt.
func TestAgentAddRepoProjection(t *testing.T) {
	f, utf8, _ := addedReposFixture(t)
	addExtension(t, f)
	index, err := f.createBuilding("Add dark mode", TaskRepoPick{Repo: "user2/utf8"})
	require.NoError(t, err)
	task := f.task(index)
	setBranch(t, f, task.Branch, task.BranchSHA)
	defer setBranch(t, f, task.Branch, "")
	attempt, _ := f.lease(index)
	row := f.taskRepo(index, utf8.ID)
	require.True(t, row.Used, "its lease named it")
	rows := taskRepos{utf8.ID: row}
	data, err := json.Marshal(agent.RepoUsed{RepoID: utf8.ID, BaseSHA: row.BranchSHA, Attempt: attempt})
	require.NoError(t, err)
	e := &agent.Envelope{Kind: agent.KindRepoUsed, Actor: agent.Actor{Type: agent.ActorSystem}, Data: data}
	require.NoError(t, checkRepoEvent(task, e))
	_, err = applyRepoEvent(rows, task, e)
	require.ErrorIs(t, err, agent.ErrDamaged, "used already")
	row.Used, row.State = false, anorak_model.TaskRepoCreating
	_, err = applyRepoEvent(rows, task, e)
	require.ErrorIs(t, err, agent.ErrDamaged, "its branch isn't made")
	row.State = anorak_model.TaskRepoReady
	_, err = applyRepoEvent(rows, task, e)
	require.NoError(t, err)
	bad, _ := json.Marshal(agent.RepoUsed{RepoID: utf8.ID, BaseSHA: row.BranchSHA, Attempt: "not an id"})
	require.ErrorIs(t, checkRepoEvent(task, &agent.Envelope{Kind: agent.KindRepoUsed, Actor: agent.Actor{Type: agent.ActorSystem}, Data: bad}), agent.ErrDamaged)

	a, _, err := anorak_model.GetAgentAttempt(f.ctx, attempt)
	require.NoError(t, err)
	require.ErrorIs(t, attemptTakesRepo(f.ctx, task, e, row, agent.RepoUsed{RepoID: utf8.ID, BaseSHA: row.BranchSHA, Attempt: attempt}), agent.ErrDamaged, "the attempt has it")
	a.Repos[0].AddedSeq-- // an earlier add's, removed since
	require.NoError(t, anorak_model.SetAgentAttemptRepos(f.ctx, a))
	require.NoError(t, attemptTakesRepo(f.ctx, task, e, row, agent.RepoUsed{RepoID: utf8.ID, BaseSHA: row.BranchSHA, Attempt: attempt}))
	a, _, err = anorak_model.GetAgentAttempt(f.ctx, attempt)
	require.NoError(t, err)
	require.Len(t, a.Repos, 1, "in place of the earlier add's")
	assert.Equal(t, []int64{utf8.ID, row.AddedSeq}, []int64{a.Repos[0].RepoID, a.Repos[0].AddedSeq})
}
