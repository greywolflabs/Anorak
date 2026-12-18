// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// user2's public repos with git, which tests add to user2/repo1's tasks
const (
	utf8ID = 33
	globID = 42
)

// addedReposFixture is the agents fixture with added repos switched on, utf8 and glob able to run agents, their task
// branches from earlier tests gone, and the create push standing in for the hooks, which need a server: it makes the
// ref and the branch record the hooks would.
func addedReposFixture(t *testing.T) (*agentsFixture, *repo_model.Repository, *repo_model.Repository) {
	f := newAgentsFixture(t)
	repos := make([]*repo_model.Repository, 0, 2)
	for _, id := range []int64{utf8ID, globID} {
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: id})
		require.NoError(t, db.Insert(f.ctx, &repo_model.RepoUnit{RepoID: id, Type: unit_model.TypeAgents}))
		refs, _, err := gitcmd.NewCommand("for-each-ref", "--format=%(refname)", "refs/heads/repo1/", "refs/heads/task/").WithRepo(repo).RunStdString(f.ctx)
		require.NoError(t, err)
		for ref := range strings.FieldsSeq(refs) {
			require.NoError(t, gitcmd.NewCommand("update-ref", "-d").AddDynamicArguments(ref).WithRepo(repo).Run(f.ctx))
		}
		repos = append(repos, repo)
	}
	t.Cleanup(test.MockVariableValue(&pushRepoBranch, func(ctx context.Context, repo *repo_model.Repository, driver *user_model.User, sha, branch string) error {
		makeBranch(ctx, t, repo, branch, sha, driver.ID)
		return nil
	}))
	return f, repos[0], repos[1]
}

// makeBranch makes a branch's ref and its record as pushed by pusher now, as a push through the hooks does.
func makeBranch(ctx context.Context, t *testing.T, repo *repo_model.Repository, branch, sha string, pusher int64) {
	require.NoError(t, gitcmd.NewCommand("update-ref").AddDynamicArguments("refs/heads/"+branch, sha).WithRepo(repo).Run(ctx))
	if pusher != 0 {
		_, err := db.GetEngine(ctx).Insert(&git_model.Branch{RepoID: repo.ID, Name: branch, CommitID: sha, PusherID: pusher, CommitTime: timeutil.TimeStampNow()})
		require.NoError(t, err)
	}
}

func dropBranch(ctx context.Context, t *testing.T, repo *repo_model.Repository, branch string) {
	require.NoError(t, gitcmd.NewCommand("update-ref", "-d").AddDynamicArguments("refs/heads/"+branch).WithRepo(repo).Run(ctx))
	_, err := db.GetEngine(ctx).Where("repo_id = ? AND name = ?", repo.ID, branch).Delete(new(git_model.Branch))
	require.NoError(t, err)
}

func accessCanRead(ctx context.Context, repo *repo_model.Repository, u *user_model.User) (bool, error) {
	perm, err := access_model.GetIndividualUserRepoPermission(ctx, repo, u)
	return perm.CanRead(unit_model.TypeCode), err
}

// newCommit is a commit on top of branch's head in repo, which no branch holds.
func newCommit(ctx context.Context, t *testing.T, repo *repo_model.Repository, branch string) string {
	sha, _, err := gitcmd.NewCommand("commit-tree", "-m", "moved", "-p").AddDynamicArguments(branch, branch+"^{tree}").WithRepo(repo).
		WithEnv([]string{"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}).RunStdString(ctx)
	require.NoError(t, err)
	return strings.TrimSpace(sha)
}

func headOf(ctx context.Context, t *testing.T, repo *repo_model.Repository, branch string) string {
	head, err := taskBranchHead(ctx, repo, branch)
	require.NoError(t, err)
	return head
}

func (f *agentsFixture) taskRepo(index, addedID int64) *anorak_model.AgentTaskRepo {
	row, has, err := anorak_model.GetAgentTaskRepo(f.ctx, f.task(index).ID, addedID)
	require.NoError(f.t, err)
	require.True(f.t, has)
	return row
}

func (f *agentsFixture) createBuilding(title string, repos ...TaskRepoPick) (int64, error) {
	r, err := f.run(0, AgentCommand{Op: OpCreate, Title: title, BaseBranch: "master", Engine: "claude", Model: "opus", Text: "build it", Mode: agent.PhaseBuild, Repos: repos})
	if err != nil {
		return 0, err
	}
	return r.Index, nil
}

// TestAgentAddedReposOff: while the switch is off, nothing adds a repo.
func TestAgentAddedReposOff(t *testing.T) {
	f := newAgentsFixture(t)
	defer test.MockVariableValue(&setting.AnorakAgents.AddedRepos, false)()
	_, err := f.createBuilding("Add dark mode", TaskRepoPick{Repo: "user2/utf8"})
	assertAgentErr(t, err, "not_available")
	index := f.create()
	_, err = f.run(index, AgentCommand{Op: OpAddRepo, Repos: []TaskRepoPick{{Repo: "user2/utf8"}}})
	assertAgentErr(t, err, "not_available")
	_, err = f.run(index, AgentCommand{Op: OpRemoveRepo, Repo: "user2/utf8"})
	assertAgentErr(t, err, "not_available")
}

// TestAgentAddedReposAdd: who may add a repo, the branch named and made as the driver once home's exists, removal, and
// adding again, which takes back the branch only at the task's last checkpoint there.
func TestAgentAddedReposAdd(t *testing.T) {
	f, utf8, glob := addedReposFixture(t)
	for repo, code := range map[string]string{
		"user2/repo1": "invalid", "user2/nope": "not_found", "user2/repo16": "added_repo_private", "nope": "invalid",
		"user10/repo6": "not_found", // private, and the driver can't read it: no different from one that doesn't exist
	} {
		_, err := f.createBuilding("Add dark mode", TaskRepoPick{Repo: repo})
		assertAgentErr(t, err, code)
	}
	_, err := db.GetEngine(f.ctx).Where("repo_id = ? AND type = ?", utf8.ID, unit_model.TypeAgents).Delete(new(repo_model.RepoUnit))
	require.NoError(t, err)
	_, err = f.createBuilding("Add dark mode", TaskRepoPick{Repo: "user2/utf8"})
	assertAgentErr(t, err, "refused") // Agents off there
	require.NoError(t, db.Insert(f.ctx, &repo_model.RepoUnit{RepoID: utf8.ID, Type: unit_model.TypeAgents}))
	_, err = f.createBuilding("Add dark mode", TaskRepoPick{Repo: "user2/utf8"}, TaskRepoPick{Repo: "user2/utf8"})
	assertAgentErr(t, err, "exists")

	index, err := f.createBuilding("Add dark mode", TaskRepoPick{Repo: "user2/utf8"})
	require.NoError(t, err)
	row := f.taskRepo(index, utf8.ID)
	branch := fmt.Sprintf("repo1/task/%d-add-dark-mode", index)
	assert.Equal(t, branch, row.Branch)
	assert.Equal(t, anorak_model.TaskRepoReady, row.State, "made right after the journal write")
	assert.Equal(t, headOf(f.ctx, t, utf8, "master"), row.BranchSHA)
	assert.Equal(t, row.BranchSHA, headOf(f.ctx, t, utf8, branch))
	assert.Equal(t, ".anorak-repos/user2/utf8", row.Folder)
	assert.Empty(t, row.PublicName, "repo1 and utf8 are both public")

	f.must(index, AgentCommand{Op: OpAddRepo, Repos: []TaskRepoPick{{Repo: "user2/glob"}}})
	assert.Equal(t, anorak_model.TaskRepoReady, f.taskRepo(index, glob.ID).State)
	_, err = f.run(index, AgentCommand{Op: OpAddRepo, Repos: []TaskRepoPick{{Repo: "user2/glob"}}})
	assertAgentErr(t, err, "exists")
	f.must(index, AgentCommand{Op: OpRemoveRepo, Repo: "user2/glob"})
	assert.True(t, f.taskRepo(index, glob.ID).Removed)
	globBranch := fmt.Sprintf("repo1/task/%d-add-dark-mode", index)
	assert.NotEmpty(t, headOf(f.ctx, t, glob, globBranch), "removing keeps the branch")
	f.must(index, AgentCommand{Op: OpAddRepo, Repos: []TaskRepoPick{{Repo: "user2/glob"}}})
	assert.Equal(t, globBranch+"-2", f.taskRepo(index, glob.ID).Branch, "at a base commit alone, which anyone could have made it at")
	f.must(index, AgentCommand{Op: OpRemoveRepo, Repo: "user2/glob"})
	_, err = db.GetEngine(f.ctx).ID(f.taskRepo(index, glob.ID).ID).Cols("checkpoint_sha").Update(&anorak_model.AgentTaskRepo{CheckpointSHA: headOf(f.ctx, t, glob, globBranch+"-2")})
	require.NoError(t, err)
	f.must(index, AgentCommand{Op: OpAddRepo, Repos: []TaskRepoPick{{Repo: "user2/glob"}}})
	again := f.taskRepo(index, glob.ID)
	assert.Equal(t, globBranch+"-2", again.Branch, "the task's own branch, taken back at its checkpoint")
	assert.Equal(t, anorak_model.TaskRepoReady, again.State)
	assert.False(t, again.Removed)
	_, err = f.run(index, AgentCommand{Op: OpRemoveRepo, Repo: "user2/nope"})
	assertAgentErr(t, err, "not_found")

	// a planning task's repos get their branches with home's
	planned := f.must(0, AgentCommand{Op: OpCreate, Title: "Plan it", BaseBranch: "master", Engine: "claude", Model: "opus", Text: "plan it", Repos: []TaskRepoPick{{Repo: "user2/utf8"}}}).Index
	assert.Empty(t, f.taskRepo(planned, utf8.ID).Branch)
	assert.Equal(t, anorak_model.TaskRepoReserved, f.taskRepo(planned, utf8.ID).State)
	addExtension(t, f)
	attempt, gen := f.lease(planned) // a planning turn needs no branch there
	_, err = IngestRunnerBatch(f.ctx, f.repo, planned, 1, attempt, gen, []RunnerEvent{runnerEvent(agent.KindTurnCompleted, f.task(planned).TurnID, agent.TurnCompleted{})})
	require.NoError(t, err)
	off := test.MockVariableValue(&setting.AnorakAgents.AddedRepos, false)
	_, err = f.run(planned, AgentCommand{Op: OpMessage, Text: "build it", Mode: agent.PhaseBuild, AfterSeq: f.task(planned).HeadSeq})
	assertAgentErr(t, err, "not_available") // its added repo's branch would be named
	off()
	f.must(planned, AgentCommand{Op: OpMessage, Text: "build it", Mode: agent.PhaseBuild, AfterSeq: f.task(planned).HeadSeq})
	row = f.taskRepo(planned, utf8.ID)
	assert.Equal(t, fmt.Sprintf("repo1/task/%d-plan-it", planned), row.Branch)

	// the locks a command takes before home's: an add's lifecycle lock, then the naming lock of each repo it may name
	keys, err := commandRepoLocks(f.ctx, f.repo, index, AgentCommand{Op: OpAddRepo, Repos: []TaskRepoPick{{Repo: "user2/utf8"}}})
	require.NoError(t, err)
	assert.Equal(t, []string{taskRepoLockKey(f.repo.ID, index, utf8.ID), repoBranchNamesLockKey(utf8.ID)}, keys)
	other := f.must(0, AgentCommand{Op: OpCreate, Title: "Plan more", BaseBranch: "master", Engine: "claude", Model: "opus", Text: "plan it", Repos: []TaskRepoPick{{Repo: "user2/glob"}, {Repo: "user2/utf8"}}}).Index
	keys, err = commandRepoLocks(f.ctx, f.repo, other, AgentCommand{Op: OpMessage})
	require.NoError(t, err)
	assert.Equal(t, []string{repoBranchNamesLockKey(utf8.ID), repoBranchNamesLockKey(glob.ID)}, keys, "named with home's branch, by repo ID")
	assert.Equal(t, anorak_model.TaskRepoReady, row.State)
}

// addExtension has host 1 work in added repos.
func addExtension(t *testing.T, f *agentsFixture) {
	runner := fixtureRunner(t, f)
	runner.Capabilities.Extensions = append(runner.Capabilities.Extensions, agent.ExtensionAddedRepos)
	_, err := db.GetEngine(f.ctx).ID(runner.ID).Cols("capabilities").Update(runner)
	require.NoError(t, err)
}

// TestAgentAddedRepoNames: a repo more open than home gets a name that says nothing of home, from the linked issue's
// number or the task's, and the generic name asked or the title's; names taken are skipped.
func TestAgentAddedRepoNames(t *testing.T) {
	f, utf8, _ := addedReposFixture(t)
	_, err := db.GetEngine(f.ctx).ID(f.repo.ID).Cols("is_private").Update(&repo_model.Repository{IsPrivate: true})
	require.NoError(t, err)
	_, err = f.createBuilding("Add dark mode", TaskRepoPick{Repo: "user2/utf8"})
	assertAgentErr(t, err, "name_needed") // never the title unasked
	assert.Contains(t, err.Error(), `"Add dark mode"`, "the title, suggested")
	index, err := f.createBuilding("Add dark mode", TaskRepoPick{Repo: "user2/utf8", Name: "Add dark mode"})
	require.NoError(t, err)
	row := f.taskRepo(index, utf8.ID)
	assert.Equal(t, fmt.Sprintf("%d-add-dark-mode", index), row.PublicName)
	assert.Equal(t, "task/"+row.PublicName, row.Branch)

	r, err := f.run(0, AgentCommand{
		Op: OpCreate, Title: "Secret plan", BaseBranch: "master", Engine: "claude", Model: "opus", Text: "build it", Mode: agent.PhaseBuild,
		Issues: []agent.IssueLink{{IssueID: 1, Closes: true}}, Repos: []TaskRepoPick{{Repo: "user2/utf8", Name: "Fix refunds"}},
	})
	require.NoError(t, err)
	assert.Equal(t, "1-fix-refunds", f.taskRepo(r.Index, utf8.ID).PublicName, "issue #1, the name asked")

	home := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: f.repo.ID}) // private now
	picker, err := PickRepos(f.ctx, f.user, home, RepoPickerAsk{Text: "Another thing\nmore", Issues: []int64{1, 9999}, Picked: []RepoPickID{{ID: utf8.ID, Name: "Fix refunds"}, {ID: 9999}}})
	require.NoError(t, err)
	assert.Equal(t, agent.Slug(unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 1}).Title), picker.NameDefault, "the one linked issue names the task, as the create's")
	require.Len(t, picker.Picked, 1, "a repo that isn't there is left out")
	pick := picker.Picked[0]
	assert.True(t, pick.MoreOpen)
	assert.Equal(t, "1-fix-refunds-2", pick.PublicName, "the name the add would take now")
	assert.NotContains(t, repoIDsOf(picker.Found), f.repo.ID, "never home")
	assert.NotContains(t, repoIDsOf(picker.Found), utf8.ID, "nor a pick")
	other, err := PickRepos(f.ctx, f.user, home, RepoPickerAsk{Picked: []RepoPickID{{ID: utf8.ID, Name: "Other"}, {ID: utf8.ID}}})
	require.NoError(t, err)
	require.Len(t, other.Picked, 1, "once each")
	assert.Equal(t, fmt.Sprintf("%d-other", f.nextIndex()), other.Picked[0].PublicName, "each pick its own name, the next task's number without an issue")

	stale := AgentCommand{
		Op: OpCreate, Title: "Another", BaseBranch: "master", Engine: "claude", Model: "opus", Text: "build it", Mode: agent.PhaseBuild,
		Issues: []agent.IssueLink{{IssueID: 1, Closes: true}}, Repos: []TaskRepoPick{{Repo: "user2/utf8", Name: "Fix refunds", Expect: "1-fix-refunds"}},
	}
	_, err = f.run(0, stale)
	assertAgentErr(t, err, "name_changed")
	if changed, ok := errors.AsType[*AgentError](err); assert.True(t, ok) {
		assert.Equal(t, "1-fix-refunds-2", changed.Current["public_name"], "the name to show instead")
	}
	stale.Repos[0].Expect = pick.PublicName
	r, err = f.run(0, stale)
	require.NoError(t, err)
	assert.Equal(t, "task/1-fix-refunds-2", f.taskRepo(r.Index, utf8.ID).Branch, "the name is taken")
}

func repoIDsOf(picks []*RepoPick) []int64 {
	ids := make([]int64, 0, len(picks))
	for _, p := range picks {
		ids = append(ids, p.Repo.ID)
	}
	return ids
}

func (f *agentsFixture) nextIndex() int64 {
	top, err := anorak_model.AgentTaskMaxIndex(f.ctx, f.repo.ID)
	require.NoError(f.t, err)
	return top + 1
}

// TestComparePrivacy: more private and more open come from who can read each repo's code.
func TestComparePrivacy(t *testing.T) {
	f, utf8, _ := addedReposFixture(t)
	repo16 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 16})
	check := func(added *repo_model.Repository, private, open Sureness) {
		t.Helper()
		home := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: f.repo.ID})
		p, o := comparePrivacy(f.ctx, home, added)
		assert.Equal(t, []Sureness{private, open}, []Sureness{p, o})
	}
	check(utf8, SureNo, SureNo)
	check(repo16, SureYes, SureNo)
	_, err := db.GetEngine(f.ctx).ID(f.repo.ID).Cols("is_private").Update(&repo_model.Repository{IsPrivate: true})
	require.NoError(t, err)
	check(utf8, SureNo, SureYes)

	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	require.NoError(t, repo_service.AddOrUpdateCollaborator(f.ctx, f.repo, user4, perm_model.AccessModeRead))
	homePerm, err := accessCanRead(f.ctx, f.repo, user4)
	require.NoError(t, err)
	require.True(t, homePerm)
	can, err := accessCanRead(f.ctx, repo16, user4)
	require.NoError(t, err)
	require.False(t, can)
	home := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: f.repo.ID})
	p, _ := comparePrivacy(f.ctx, home, repo16)
	assert.Equal(t, SureYes, p, "user4 reads repo1's code and not repo16's")
	defer test.MockVariableValue(&privacyBound, 0)()
	check(repo16, Unsure, Unsure)
}

// TestComparePrivacyRestricted: a restricted person given access to a private repo makes it more open than a repo
// everyone signed in reads, which they can't.
func TestComparePrivacyRestricted(t *testing.T) {
	f, _, _ := addedReposFixture(t)
	defer test.MockVariableValue(&setting.Service.RequireSignInViewStrict, true)()
	home := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: f.repo.ID})
	repo16 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 16})
	p, o := comparePrivacy(f.ctx, home, repo16)
	assert.Equal(t, []Sureness{SureYes, SureNo}, []Sureness{p, o})
	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	_, err := db.GetEngine(f.ctx).ID(user4.ID).Cols("is_restricted").Update(&user_model.User{IsRestricted: true})
	require.NoError(t, err)
	require.NoError(t, repo_service.AddOrUpdateCollaborator(f.ctx, repo16, user4, perm_model.AccessModeRead))
	p, o = comparePrivacy(f.ctx, home, repo16)
	assert.Equal(t, []Sureness{SureYes, SureYes}, []Sureness{p, o}, "user4, restricted, reads repo16 and not repo1")
}

// TestAgentAddedRepoRecovery: each row is recovered alone, from a crash anywhere between the journal write and the
// branch, and a branch the server can't prove is the task's is never taken.
func TestAgentAddedRepoRecovery(t *testing.T) {
	f, utf8, glob := addedReposFixture(t)
	index, err := f.createBuilding("Add dark mode")
	require.NoError(t, err)
	branch := fmt.Sprintf("repo1/task/%d-add-dark-mode", index)
	base := headOf(f.ctx, t, utf8, "master")
	add := func(repo *repo_model.Repository) agent.RepoAdded {
		d := agent.RepoAdded{RepoID: repo.ID, FullName: repo.FullName(), Folder: agent.AddedRepoFolder(repo.FullName()), BaseBranch: "master", BaseSHA: base, AddedBy: agent.AddedByPerson}
		d.Branch, d.BranchSHA = branch, headOf(f.ctx, t, repo, "master")
		return d
	}
	ensure := func() { require.NoError(t, ensureTaskRepoBranches(f.ctx, f.repo, index)) }

	// the process stopped after the journal write, before any push; a retry keeps the first start
	started := time.Now().Add(-time.Minute).UTC()
	require.NoError(t, f.writeRaw(index, repoEvent(agent.KindRepoAdded, repoUser, add(utf8)),
		repoEvent(agent.KindRepoBranchCreating, repoSystem, agent.RepoBranchCreating{RepoID: utf8.ID, Started: started})))
	off := test.MockVariableValue(&setting.AnorakAgents.AddedRepos, false)
	reconcileTaskRepos(f.ctx, map[int64]bool{})
	ensure()
	assert.Empty(t, headOf(f.ctx, t, utf8, branch), "nothing is pushed with the switch off")
	off()
	ensure()
	assert.Equal(t, anorak_model.TaskRepoReady, f.taskRepo(index, utf8.ID).State)
	assert.Equal(t, started.Unix(), f.taskRepo(index, utf8.ID).CreateStartedUnix)
	assert.Equal(t, base, headOf(f.ctx, t, utf8, branch))

	// and after the push, before branch_made: the driver's branch, pushed since, at the commit asked, is the task's
	d := add(glob)
	require.NoError(t, f.writeRaw(index, repoEvent(agent.KindRepoAdded, repoUser, d),
		repoEvent(agent.KindRepoBranchCreating, repoSystem, agent.RepoBranchCreating{RepoID: glob.ID, Started: time.Now().Add(-time.Minute).UTC()})))
	makeBranch(f.ctx, t, glob, branch, d.BranchSHA, 0)
	ensure()
	assert.Equal(t, anorak_model.TaskRepoCreating, f.taskRepo(index, glob.ID).State, "no record of who pushed it yet: looked at again later")
	_, err = db.GetEngine(f.ctx).Insert(&git_model.Branch{RepoID: glob.ID, Name: branch, CommitID: d.BranchSHA, PusherID: 2, CommitTime: timeutil.TimeStampNow()})
	require.NoError(t, err)
	ensure()
	assert.Equal(t, anorak_model.TaskRepoReady, f.taskRepo(index, glob.ID).State)

	// someone else's branch of the name is never taken
	f.must(index, AgentCommand{Op: OpRemoveRepo, Repo: "user2/glob"})
	dropBranch(f.ctx, t, glob, branch)
	require.NoError(t, f.writeRaw(index, repoEvent(agent.KindRepoAdded, repoUser, d),
		repoEvent(agent.KindRepoBranchCreating, repoSystem, agent.RepoBranchCreating{RepoID: glob.ID, Started: time.Now().UTC()})))
	makeBranch(f.ctx, t, glob, branch, d.BranchSHA, 4)
	ensure()
	assert.Equal(t, anorak_model.TaskRepoCollision, f.taskRepo(index, glob.ID).State)
	assertBlocked(t, f, index, PausedAddedRepoCollision, "user2/glob")

	// a branch whose record never came is someone else's after a while
	f.must(index, AgentCommand{Op: OpRemoveRepo, Repo: "user2/glob"})
	dropBranch(f.ctx, t, glob, branch)
	require.NoError(t, f.writeRaw(index, repoEvent(agent.KindRepoAdded, repoUser, d),
		repoEvent(agent.KindRepoBranchCreating, repoSystem, agent.RepoBranchCreating{RepoID: glob.ID, Started: time.Now().Add(-unrecordedBranchWait - time.Minute).UTC()})))
	makeBranch(f.ctx, t, glob, branch, d.BranchSHA, 0)
	ensure()
	assert.Equal(t, anorak_model.TaskRepoCollision, f.taskRepo(index, glob.ID).State)

	f.must(index, AgentCommand{Op: OpRemoveRepo, Repo: "user2/glob"})
	require.NoError(t, f.writeRaw(index, repoEvent(agent.KindRepoAdded, repoUser, d)))
	ensure()
	assert.Equal(t, anorak_model.TaskRepoCollision, f.taskRepo(index, glob.ID).State, "there before the task began making it")
	f.must(index, AgentCommand{Op: OpRemoveRepo, Repo: "user2/glob"})
	f.must(index, AgentCommand{Op: OpAddRepo, Repos: []TaskRepoPick{{Repo: "user2/glob"}}})
	assert.Equal(t, branch+"-2", f.taskRepo(index, glob.ID).Branch, "adding again takes the next free name")
	assert.Equal(t, anorak_model.TaskRepoReady, f.taskRepo(index, glob.ID).State)

	// a made branch moved by someone before the task used it is a collision; one deleted after is missing, never
	// made again at an older commit, and Restore makes it at the last checkpoint
	makeBranch(f.ctx, t, glob, branch+"-2", newCommit(f.ctx, t, glob, "master"), 0)
	ensure()
	assert.Equal(t, anorak_model.TaskRepoCollision, f.taskRepo(index, glob.ID).State)
	require.NoError(t, f.writeRaw(index, repoEvent(agent.KindRepoUsed, repoSystem, agent.RepoUsed{RepoID: utf8.ID, BaseSHA: base})))
	dropBranch(f.ctx, t, utf8, branch)
	ensure()
	assert.Equal(t, anorak_model.TaskRepoMissing, f.taskRepo(index, utf8.ID).State)
	assert.Empty(t, headOf(f.ctx, t, utf8, branch))
	assertBlocked(t, f, index, PausedAddedRepoMissing, "user2/utf8")
	assertAgentErr(t, RestoreTaskRepo(f.ctx, f.user, f.perm, f.repo, index, "user2/utf8"), "no_checkpoint")
	_, err = db.GetEngine(f.ctx).ID(f.taskRepo(index, utf8.ID).ID).Cols("checkpoint_sha").Update(&anorak_model.AgentTaskRepo{CheckpointSHA: base})
	require.NoError(t, err)
	require.NoError(t, RestoreTaskRepo(f.ctx, f.user, f.perm, f.repo, index, "user2/utf8"))
	assert.Equal(t, anorak_model.TaskRepoReady, f.taskRepo(index, utf8.ID).State)
	assert.Equal(t, base, headOf(f.ctx, t, utf8, branch))
	assertAgentErr(t, RestoreTaskRepo(f.ctx, f.user, f.perm, f.repo, index, "user2/utf8"), "not_missing")
}

func assertBlocked(t *testing.T, f *agentsFixture, index int64, code, repo string) {
	t.Helper()
	task := f.task(index)
	turn, _, err := anorak_model.GetAgentTurn(f.ctx, task.TurnID)
	require.NoError(t, err)
	addExtension(t, f)
	b, err := taskReposBlocker(f.ctx, f.repo, task, turn, fixtureRunner(t, f))
	require.NoError(t, err)
	if code == "" {
		assert.Nil(t, b)
	} else if assert.NotNil(t, b) {
		assert.Equal(t, RepoBlocker{Code: code, Repo: repo}, *b)
	}
}

// TestAgentAddedRepoAccess: a lease goes only to a host that works in added repos, and the push token reaches an added
// repo's branch only while every rule of adding it still holds.
func TestAgentAddedRepoAccess(t *testing.T) {
	f, utf8, _ := addedReposFixture(t)
	index, err := f.createBuilding("Add dark mode", TaskRepoPick{Repo: "user2/utf8"})
	require.NoError(t, err)
	task := f.task(index)
	setBranch(t, f, task.Branch, task.BranchSHA)
	defer setBranch(t, f, task.Branch, "")

	_, _, _, err = GrantLease(f.ctx, f.repo, index, 1, 1)
	assertAgentErr(t, err, "added_repos")
	assertBlocked(t, f, index, "", "") // with the extension nothing blocks it
	attempt, _ := f.lease(index)

	row := f.taskRepo(index, utf8.ID)
	access := func(push bool) (string, error) {
		_, branch, err := CheckAgentGitAccessBranch(f.ctx, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: utf8.ID}), f.user, attempt, push)
		return branch, err
	}
	branch, err := access(true)
	require.NoError(t, err)
	assert.Equal(t, row.Branch, branch)
	_, err = access(false)
	require.NoError(t, err)

	_, err = db.GetEngine(f.ctx).ID(utf8.ID).Cols("default_branch").Update(&repo_model.Repository{DefaultBranch: row.Branch})
	require.NoError(t, err)
	for _, push := range []bool{true, false} {
		_, err = access(push)
		assertAgentErr(t, err, "push_refused")
	}
	_, err = db.GetEngine(f.ctx).ID(utf8.ID).Cols("default_branch").Update(&repo_model.Repository{DefaultBranch: "master"})
	require.NoError(t, err)

	_, err = db.GetEngine(f.ctx).ID(utf8.ID).Cols("is_private").Update(&repo_model.Repository{IsPrivate: true})
	require.NoError(t, err)
	_, err = access(false)
	assertAgentErr(t, err, "push_refused") // private, and home public
	_, err = db.GetEngine(f.ctx).ID(utf8.ID).Cols("is_private").Update(&repo_model.Repository{IsPrivate: false})
	require.NoError(t, err)

	defer test.MockVariableValue(&setting.AnorakAgents.AddedRepos, false)()
	_, err = access(false)
	assertAgentErr(t, err, "push_refused") // off, it's no repo of the task's
}

// TestAgentAddedRepoLease: a build turn's lease names each added repo with its folder, branch and the head it starts
// from, the first one marks the row used, the branch call answers where each branch stands, and a checkpoint of one
// moves its row's.
func TestAgentAddedRepoLease(t *testing.T) {
	f, utf8, _ := addedReposFixture(t)
	addExtension(t, f)
	index, err := f.createBuilding("Add dark mode", TaskRepoPick{Repo: "user2/utf8"})
	require.NoError(t, err)
	row := f.taskRepo(index, utf8.ID)
	task := f.task(index)
	setBranch(t, f, task.Branch, task.BranchSHA) // home's push needs the hooks of a built binary
	defer setBranch(t, f, task.Branch, "")
	attempt, gen := f.lease(index)
	l, err := leaseOf(f.ctx, f.repo, attempt, gen, time.Now().Add(time.Hour), nil)
	require.NoError(t, err)
	assert.Equal(t, []agent.LeaseAddedRepo{{
		ID: utf8.ID, Owner: "user2", Name: "utf8", CloneURL: repo_model.ComposeHTTPSCloneURL(f.ctx, "user2", "utf8"),
		Folder: row.Folder, BaseBranch: "master", Branch: row.Branch, BaseSHA: row.BranchSHA, AddedSeq: row.AddedSeq,
	}}, l.Repos)
	assert.True(t, f.taskRepo(index, utf8.ID).Used, "its first build turn uses it")

	runner := fixtureRunner(t, f)
	b, err := AgentLeaseBranch(f.ctx, runner, attempt, gen)
	require.NoError(t, err)
	assert.Equal(t, agent.LeaseBranch{Head: row.BranchSHA, Checkpoint: row.BranchSHA}, b.Repos[utf8.ID])
	moved := newCommit(f.ctx, t, utf8, row.Branch)
	require.NoError(t, gitcmd.NewCommand("update-ref").AddDynamicArguments("refs/heads/"+row.Branch, moved).WithRepo(utf8).Run(f.ctx))
	b, err = AgentLeaseBranch(f.ctx, runner, attempt, gen)
	require.NoError(t, err)
	assert.Equal(t, moved, b.Repos[utf8.ID].Head)

	task = f.task(index)
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{runnerEvent(agent.KindCheckpoint, task.TurnID, agent.Checkpoint{
		SHA: task.BranchSHA, Branch: task.Branch, Repos: map[int64]agent.RepoCheckpoint{utf8.ID: {SHA: moved, AddedSeq: row.AddedSeq}},
	})})
	require.NoError(t, err)
	assert.Equal(t, moved, f.taskRepo(index, utf8.ID).CheckpointSHA)

	a, _, err := anorak_model.GetAgentAttempt(f.ctx, attempt)
	require.NoError(t, err)
	a.Repos[0].AddedSeq-- // an earlier add's, as after a removal and an add again, which reach the next turn
	require.NoError(t, anorak_model.SetAgentAttemptRepos(f.ctx, a))
	b, err = AgentLeaseBranch(f.ctx, runner, attempt, gen)
	require.NoError(t, err)
	assert.NotContains(t, b.Repos, utf8.ID)
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{runnerEvent(agent.KindCheckpoint, task.TurnID, agent.Checkpoint{
		SHA: task.BranchSHA, Branch: task.Branch, Repos: map[int64]agent.RepoCheckpoint{utf8.ID: {SHA: row.BranchSHA, AddedSeq: row.AddedSeq}},
	})})
	require.NoError(t, err, "a checkpoint queued before the change doesn't stop the turn")
	assert.Equal(t, moved, f.taskRepo(index, utf8.ID).CheckpointSHA, "and moves nothing")
}
