// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	packages_model "gitea.dev/models/packages"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/json"
	container_module "gitea.dev/modules/packages/container"
	"gitea.dev/modules/repository"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMatchEventConfig(t *testing.T) {
	files := func(f ...string) func() ([]string, bool) { return func() ([]string, bool) { return f, true } }
	unknownFiles := func() ([]string, bool) { return nil, false }
	branch, tag := git.RefNameFromBranch, git.RefNameFromTag
	push := func(ref git.RefName, changed func() ([]string, bool)) *matchEvent {
		return &matchEvent{typ: "push", ref: ref, changedFiles: changed}
	}
	pr := func(activity, target string, changed func() ([]string, bool)) *matchEvent {
		return &matchEvent{typ: "pull_request", activity: activity, ref: branch(target), changedFiles: changed}
	}
	defaultPR := []string{"opened", "synchronize", "reopened"}
	labelsEv := anorak_model.EventConfig{Type: "pull_request", ActivityTypes: []string{"synchronize", "labeled", "unlabeled"}, Labels: []string{"deploy-preview"}}
	prLabels := func(activity string, labels ...string) *matchEvent {
		e := pr(activity, "main", files("a"))
		e.labels = labels
		return e
	}

	tests := []struct {
		name  string
		ev    anorak_model.EventConfig
		event *matchEvent
		want  bool
	}{
		{"push, no filters, branch", anorak_model.EventConfig{Type: "push"}, push(branch("dev"), files("a")), true},
		{"push, no filters, tag", anorak_model.EventConfig{Type: "push"}, push(tag("v1"), files("a")), true},
		{"other type", anorak_model.EventConfig{Type: "pull_request", ActivityTypes: defaultPR}, push(branch("main"), files("a")), false},
		{"branch glob matches", anorak_model.EventConfig{Type: "push", Branches: []string{"release/**"}}, push(branch("release/1.2"), files("a")), true},
		{"branch glob misses", anorak_model.EventConfig{Type: "push", Branches: []string{"main"}}, push(branch("dev"), files("a")), false},
		{"branch negated", anorak_model.EventConfig{Type: "push", Branches: []string{"**", "!wip/*"}}, push(branch("wip/x"), files("a")), false},
		{"branch not negated", anorak_model.EventConfig{Type: "push", Branches: []string{"**", "!wip/*"}}, push(branch("main"), files("a")), true},
		{"only branches set, tag push", anorak_model.EventConfig{Type: "push", Branches: []string{"main"}}, push(tag("v1"), files("a")), false},
		{"only tags set, branch push", anorak_model.EventConfig{Type: "push", Tags: []string{"v*"}}, push(branch("main"), files("a")), false},
		{"tag glob matches", anorak_model.EventConfig{Type: "push", Tags: []string{"v*"}}, push(tag("v1.0"), files("a")), true},
		{"tag glob misses", anorak_model.EventConfig{Type: "push", Tags: []string{"v*"}}, push(tag("x"), files("a")), false},
		{"both set, branch push", anorak_model.EventConfig{Type: "push", Branches: []string{"main"}, Tags: []string{"v*"}}, push(branch("main"), files("a")), true},
		{"both set, tag push", anorak_model.EventConfig{Type: "push", Branches: []string{"main"}, Tags: []string{"v*"}}, push(tag("v2"), files("a")), true},
		{"paths match", anorak_model.EventConfig{Type: "push", Paths: []string{"src/**"}}, push(branch("main"), files("README.md", "src/a.go")), true},
		{"paths miss", anorak_model.EventConfig{Type: "push", Paths: []string{"src/**"}}, push(branch("main"), files("README.md")), false},
		{"paths negated", anorak_model.EventConfig{Type: "push", Paths: []string{"**", "!docs/**"}}, push(branch("main"), files("docs/a.md")), false},
		{"paths unknown", anorak_model.EventConfig{Type: "push", Paths: []string{"src/**"}}, push(branch("main"), unknownFiles), true},
		{"paths ignored on tags", anorak_model.EventConfig{Type: "push", Paths: []string{"src/**"}}, push(tag("v1"), files("README.md")), true},
		{"pr default types", anorak_model.EventConfig{Type: "pull_request", ActivityTypes: defaultPR}, pr("synchronize", "main", files("a")), true},
		{"pr type not selected", anorak_model.EventConfig{Type: "pull_request", ActivityTypes: []string{"opened"}}, pr("reopened", "main", files("a")), false},
		{"pr target branch matches", anorak_model.EventConfig{Type: "pull_request", ActivityTypes: defaultPR, Branches: []string{"main"}}, pr("opened", "main", files("a")), true},
		{"pr target branch misses", anorak_model.EventConfig{Type: "pull_request", ActivityTypes: defaultPR, Branches: []string{"main"}}, pr("opened", "dev", files("a")), false},
		{"pr paths miss", anorak_model.EventConfig{Type: "pull_request", ActivityTypes: defaultPR, Paths: []string{"src/**"}}, pr("opened", "main", files("a")), false},
		{"pr paths unknown", anorak_model.EventConfig{Type: "pull_request", ActivityTypes: defaultPR, Paths: []string{"src/**"}}, pr("opened", "main", unknownFiles), true},
		{"pr label in filter", labelsEv, prLabels("labeled", "bug", "Deploy-Preview"), true},
		{"pr label not in filter", labelsEv, prLabels("labeled", "bug"), false},
		{"pr removed label in filter", labelsEv, prLabels("unlabeled", "deploy-preview"), true},
		{"pr labels filter ignored by other types", labelsEv, pr("synchronize", "main", files("a")), true},
		{"pr no labels filter", anorak_model.EventConfig{Type: "pull_request", ActivityTypes: []string{"labeled"}}, prLabels("labeled", "bug"), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, matchEventConfig(&tt.ev, tt.event))
		})
	}

	t.Run("changed files are not computed without a path filter", func(t *testing.T) {
		called := false
		e := push(branch("main"), func() ([]string, bool) { called = true; return nil, true })
		assert.True(t, matchEventConfig(&anorak_model.EventConfig{Type: "push"}, e))
		assert.False(t, called)
	})
}

func TestMatchTriggers(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	repo := func(id int64) *repo_model.Repository {
		return unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: id})
	}
	ciRepo, codeRepo := repo(1), repo(2) // user2/repo1 has branch master and tag v1.1
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	require.NoError(t, anorak_model.MarkPipelineRepo(t.Context(), ciRepo))
	gitRepo, err := git.OpenRepository(t.Context(), ciRepo)
	require.NoError(t, err)
	defer gitRepo.Close()
	master, err := gitRepo.GetBranchCommitID(t.Context(), "master")
	require.NoError(t, err)
	tag, err := gitRepo.GetTagCommitID(t.Context(), "v1.1")
	require.NoError(t, err)

	stages := [][]string{{"build.yaml"}}
	addTrigger := func(name string, refType anorak_model.CIRefType, ref string, enabled bool, events ...*anorak_model.EventConfig) *anorak_model.Trigger {
		tr := &anorak_model.Trigger{
			OwnerID: 2, RepoID: codeRepo.ID, Name: name, CIRepoID: ciRepo.ID, CIRefType: refType, CIRef: ref,
			Stages: stages, Params: map[string]any{"k": "v"}, Events: events, Enabled: enabled, CreatedBy: 2,
		}
		require.NoError(t, anorak_model.InsertTrigger(t.Context(), tr))
		return tr
	}
	branch := addTrigger("branch", anorak_model.CIRefBranch, "master", true, &anorak_model.EventConfig{Type: "push", Branches: []string{"main"}}, &anorak_model.EventConfig{Type: "push", Paths: []string{"**"}})
	newest := addTrigger("newest", anorak_model.CIRefNewestTag, "v*", true, &anorak_model.EventConfig{Type: "push"})
	addTrigger("disabled", anorak_model.CIRefBranch, "master", false, &anorak_model.EventConfig{Type: "push"})
	addTrigger("filtered", anorak_model.CIRefBranch, "master", true, &anorak_model.EventConfig{Type: "push", Branches: []string{"dev"}})
	addTrigger("gone", anorak_model.CIRefBranch, "deleted-branch", true, &anorak_model.EventConfig{Type: "push"})

	var got []*RunRequest
	defer test.MockVariableValue(&executeRun, func(_ context.Context, req *RunRequest) { got = append(got, req) })()
	n := &Notifier{}
	pushTo := func(r *repo_model.Repository, ref git.RefName, after string) {
		got = nil
		n.PushCommits(t.Context(), doer, r, &repository.PushUpdateOptions{RefFullName: ref, OldCommitID: git.Sha1ObjectFormat.EmptyObjectID().String(), NewCommitID: after}, repository.NewPushCommits())
	}

	t.Run("one request per matching trigger, CI ref resolved at match time", func(t *testing.T) {
		got = nil
		matchPush(t.Context(), doer, codeRepo, &repository.PushUpdateOptions{RefFullName: git.RefNameFromBranch("main"), NewCommitID: "abc"}, repository.NewPushCommits())
		require.Len(t, got, 3, "two matching configs on one trigger give one request; disabled and filtered-out triggers give none")
		require.NotNil(t, got[0].Payload)
		got[0].Payload = nil // funcs cannot be compared
		assert.Equal(t, RunRequest{
			TriggerID: branch.ID, TriggerName: "branch", Repo: codeRepo, Doer: doer, Event: "push", Ref: "refs/heads/main", CommitSHA: "abc",
			CIRepo: ciRepo, CICommitSHA: master, Stages: stages, Params: map[string]any{"k": "v"},
		}, *got[0])
		assert.Equal(t, newest.ID, got[1].TriggerID)
		assert.Equal(t, tag, got[1].CICommitSHA, "newest_tag resolves to the highest release tag")
		assert.Equal(t, "gone", got[2].TriggerName)
		require.Error(t, got[2].Err, "an unresolvable CI ref is reported by the run, not skipped")
	})

	t.Run("an empty branch follows the pipeline repo's default branch", func(t *testing.T) {
		addTrigger("follows", anorak_model.CIRefBranch, "", true, &anorak_model.EventConfig{Type: "push", Branches: []string{"follow"}})
		match := func() *RunRequest {
			got = nil
			matchPush(t.Context(), doer, codeRepo, &repository.PushUpdateOptions{RefFullName: git.RefNameFromBranch("follow"), NewCommitID: "abc"}, repository.NewPushCommits())
			i := slices.IndexFunc(got, func(r *RunRequest) bool { return r.TriggerName == "follows" })
			require.GreaterOrEqual(t, i, 0)
			require.NoError(t, got[i].Err)
			return got[i]
		}
		assert.Equal(t, master, match().CICommitSHA)

		setDefault := func(branch string) {
			ciRepo.DefaultBranch = branch
			require.NoError(t, repo_model.UpdateRepositoryColsNoAutoTime(t.Context(), ciRepo, "default_branch"))
		}
		setDefault("branch2")
		defer setDefault("master")
		branch2, err := gitRepo.GetBranchCommitID(t.Context(), "branch2")
		require.NoError(t, err)
		assert.Equal(t, branch2, match().CICommitSHA, "a new default branch is followed without editing the trigger")
	})

	t.Run("events by the Actions bot start nothing", func(t *testing.T) {
		got = nil
		matchPush(t.Context(), user_model.NewActionsUser(), codeRepo, &repository.PushUpdateOptions{RefFullName: git.RefNameFromBranch("main"), NewCommitID: "abc"}, repository.NewPushCommits())
		assert.Empty(t, got, "a CI file that pushes with its token cannot start itself again")
	})

	t.Run("a pull mirror's sync matches like a push", func(t *testing.T) {
		got = nil
		n.SyncPushCommits(t.Context(), doer, codeRepo, &repository.PushUpdateOptions{RefFullName: git.RefNameFromBranch("main"), NewCommitID: "abc"}, repository.NewPushCommits())
		require.Len(t, got, 3)
		assert.Equal(t, "push", got[0].Event)
		assert.Equal(t, "abc", got[0].CommitSHA)
	})

	t.Run("a required trigger its filters leave out gets a skipped status", func(t *testing.T) {
		var posted []*git_model.CommitStatus
		defer test.MockVariableValue(&createStatus, func(_ context.Context, _ *repo_model.Repository, _ *user_model.User, sha string, status *git_model.CommitStatus) error {
			assert.Equal(t, "abc", sha)
			posted = append(posted, status)
			return nil
		})()
		require.NoError(t, git_model.UpdateProtectBranch(t.Context(), codeRepo, &git_model.ProtectedBranch{
			RepoID: codeRepo.ID, RuleName: "main", EnableStatusCheck: true, StatusCheckContexts: []string{"anorak/filtered", "anorak/branch", "anorak/disabled"},
		}, git_model.WhitelistOptions{}))
		got = nil
		matchPush(t.Context(), doer, codeRepo, &repository.PushUpdateOptions{RefFullName: git.RefNameFromBranch("main"), NewCommitID: "abc"}, repository.NewPushCommits())
		require.Len(t, got, 3)
		require.Len(t, posted, 1, "only the trigger whose branches filter left the push out; the one that runs posts its own status, a disabled one nothing")
		assert.Equal(t, commitstatus.CommitStatusSkipped, posted[0].State)
		assert.Equal(t, "anorak/filtered", posted[0].Context)
	})

	t.Run("deletions are skipped", func(t *testing.T) {
		pushTo(codeRepo, git.RefNameFromBranch("main"), git.Sha1ObjectFormat.EmptyObjectID().String())
		assert.Empty(t, got)
	})

	t.Run("Pipeline repos never run", func(t *testing.T) {
		require.NoError(t, anorak_model.InsertTrigger(t.Context(), &anorak_model.Trigger{
			OwnerID: 2, RepoID: ciRepo.ID, Name: "x", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "master",
			Events: []*anorak_model.EventConfig{{Type: "push"}}, Enabled: true, CreatedBy: 2,
		}))
		pushTo(ciRepo, git.RefNameFromBranch("master"), "abc")
		assert.Empty(t, got)
	})
}

func TestMatchPullRequestFork(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	var got []*RunRequest
	defer test.MockVariableValue(&executeRun, func(_ context.Context, req *RunRequest) { got = append(got, req) })()
	pull := func(id int64) *issues_model.PullRequest {
		pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: id})
		require.NoError(t, anorak_model.InsertTrigger(t.Context(), &anorak_model.Trigger{
			RepoID: pr.BaseRepoID, Name: "build", CIRefType: anorak_model.CIRefBranch, CIRef: "main",
			Events: []*anorak_model.EventConfig{{Type: "pull_request", ActivityTypes: []string{"opened"}}}, Enabled: true, CreatedBy: 1,
		}))
		return pr
	}
	match := func(doer *user_model.User, pr *issues_model.PullRequest) []*RunRequest {
		got = nil
		matchPullRequest(t.Context(), doer, pr, &pullActivity{name: "opened", head: "abc"})
		return got
	}
	user := func(id int64) *user_model.User { return unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: id}) }

	fork := pull(3) // user13/repo11 into user12/repo10, opened by user11, who cannot write repo10 and has nothing merged there
	reqs := match(user(12), fork)
	require.Len(t, reqs, 1)
	assert.True(t, reqs[0].ForkPullRequest)
	assert.True(t, reqs[0].NeedApproval, "the repo owner pushing to it does not vouch for its author")

	own := pull(1) // a branch of user2/repo1 into itself
	reqs = match(user(1), own)
	require.Len(t, reqs, 1)
	assert.False(t, reqs[0].ForkPullRequest)
	assert.False(t, reqs[0].NeedApproval)

	assert.Empty(t, match(user_model.NewActionsUser(), own), "pull request events by the Actions bot start nothing")
}

func TestNeedsApproval(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // user2's, with Actions
	user := func(id int64) *user_model.User { return unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: id}) }
	for _, tt := range []struct {
		name  string
		users []*user_model.User
		want  bool
	}{
		{"can write Actions", []*user_model.User{user(2)}, false},
		{"no write access and nothing merged", []*user_model.User{user(11)}, true},
		{"restricted", []*user_model.User{user(29)}, true},
		{"any one of them", []*user_model.User{user(2), user(11)}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			need, err := needsApproval(t.Context(), repo, tt.users...)
			require.NoError(t, err)
			assert.Equal(t, tt.want, need)
		})
	}
}

// TestMatchSkipCI: a skip string in the head commit's message, or a pull request's title, starts nothing, as Actions.
func TestMatchSkipCI(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	var got []*RunRequest
	defer test.MockVariableValue(&executeRun, func(_ context.Context, req *RunRequest) { got = append(got, req) })()
	messages := map[string]string{"skip": "Fix the typo [skip ci]\n", "run": "Fix the typo\n\nno ci strings here\n"}
	defer test.MockVariableValue(&commitMessage, func(_ context.Context, _ *repo_model.Repository, sha string) (string, error) {
		return messages[sha], nil
	})()
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 1}) // a branch of user2/repo1 into itself
	require.NoError(t, pr.LoadIssue(t.Context()))
	require.NoError(t, anorak_model.InsertTrigger(t.Context(), &anorak_model.Trigger{
		OwnerID: 2, RepoID: pr.BaseRepoID, Name: "build", CIRefType: anorak_model.CIRefBranch, CIRef: "main", Enabled: true, CreatedBy: 1,
		Events: []*anorak_model.EventConfig{{Type: "push"}, {Type: "pull_request", ActivityTypes: []string{"opened", "synchronize"}}},
	}))
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: pr.BaseRepoID})
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	n := &Notifier{}
	push := func(sync bool, sha string) []*RunRequest {
		got = nil
		opts := &repository.PushUpdateOptions{RefFullName: git.RefNameFromBranch("master"), NewCommitID: sha}
		if sync {
			n.SyncPushCommits(t.Context(), doer, repo, opts, repository.NewPushCommits())
		} else {
			n.PushCommits(t.Context(), doer, repo, opts, repository.NewPushCommits())
		}
		return got
	}
	pull := func(title, sha string) []*RunRequest {
		got = nil
		pr.Issue.Title = title
		matchPullRequest(t.Context(), doer, pr, &pullActivity{name: "synchronize", head: sha})
		return got
	}

	assert.Empty(t, push(false, "skip"))
	assert.Empty(t, push(true, "skip"), "a pull mirror's sync too")
	assert.Len(t, push(false, "run"), 1)
	assert.Empty(t, pull("Fix it", "skip"), "the pull request's head commit")
	assert.Empty(t, pull("Fix it [no ci]", "run"), "or its title")
	assert.Len(t, pull("Fix it", "run"), 1)
}

// TestMatchPullRequestEdited: a retarget or a title or description edit runs the triggers of the (new) target branch
// that take edited, as Actions; the default activity types don't.
func TestMatchPullRequestEdited(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	var got []*RunRequest
	defer test.MockVariableValue(&executeRun, func(_ context.Context, req *RunRequest) { got = append(got, req) })()
	defer test.MockVariableValue(&commitMessage, func(context.Context, *repo_model.Repository, string) (string, error) { return "", nil })()
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 1}) // a branch of user2/repo1 into master
	require.NoError(t, pr.LoadIssue(t.Context()))
	add := func(name string, ev *anorak_model.EventConfig) {
		require.NoError(t, anorak_model.InsertTrigger(t.Context(), &anorak_model.Trigger{
			OwnerID: 2, RepoID: pr.BaseRepoID, Name: name, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Enabled: true, CreatedBy: 1,
			Events: []*anorak_model.EventConfig{ev},
		}))
	}
	add("edits", &anorak_model.EventConfig{Type: "pull_request", ActivityTypes: []string{"edited"}, Branches: []string{"master"}})
	add("defaults", &anorak_model.EventConfig{Type: "pull_request", ActivityTypes: []string{"opened", "synchronize", "reopened"}})
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	n := &Notifier{}
	names := func() (out []string) {
		for _, r := range got {
			out = append(out, r.TriggerName)
		}
		got = nil
		return out
	}

	n.PullRequestChangeTargetBranch(t.Context(), doer, pr, "develop")
	assert.Equal(t, []string{"edits"}, names(), "retargeted into master")
	payload, err := pullRequestPayloadFunc(t.Context(), doer, pr, &pullActivity{name: "edited", oldBase: "develop"})()
	require.NoError(t, err)
	assert.Contains(t, payload.JSON, `"action":"edited"`)
	assert.Contains(t, payload.JSON, `"from":"develop"`)

	n.IssueChangeTitle(t.Context(), doer, pr.Issue, "old title")
	assert.Equal(t, []string{"edits"}, names())

	pr.BaseBranch = "branch2"
	n.PullRequestChangeTargetBranch(t.Context(), doer, pr, "master")
	assert.Empty(t, names(), "retargeted out of the branch filter")
	pr.BaseBranch = "master"

	pr.Issue.IsClosed = true
	n.IssueChangeContent(t.Context(), doer, pr.Issue, "old body")
	assert.Empty(t, names(), "a closed pull request's edits run nothing")
}

// TestMatchPullRequestActivities: Gitea's notifications for a pull request's close, merge, labels, assignees,
// milestone and review requests run the triggers taking that activity type, on the head, with Actions' payload.
func TestMatchPullRequestActivities(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	var got []*RunRequest
	defer test.MockVariableValue(&executeRun, func(_ context.Context, req *RunRequest) { got = append(got, req) })()
	defer test.MockVariableValue(&commitMessage, func(context.Context, *repo_model.Repository, string) (string, error) { return "", nil })()
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 1}) // a branch of user2/repo1 into master
	require.NoError(t, pr.LoadIssue(t.Context()))
	require.NoError(t, pr.LoadBaseRepo(t.Context()))
	pr.HasMerged = false // the fixture's is merged
	for _, act := range []string{"closed", "labeled", "unlabeled", "assigned", "unassigned", "milestoned", "demilestoned", "review_requested", "review_request_removed"} {
		ev := &anorak_model.EventConfig{Type: "pull_request", ActivityTypes: []string{act}}
		if act == "labeled" {
			ev.Labels = []string{"LABEL1"}
		}
		require.NoError(t, anorak_model.InsertTrigger(t.Context(), &anorak_model.Trigger{
			OwnerID: 2, RepoID: pr.BaseRepoID, Name: act, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Enabled: true, CreatedBy: 1,
			Events: []*anorak_model.EventConfig{ev},
		}))
	}
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	label1 := unittest.AssertExistsAndLoadBean(t, &issues_model.Label{ID: 1})
	label2 := unittest.AssertExistsAndLoadBean(t, &issues_model.Label{ID: 2})
	n := &Notifier{}
	run := func(notify func()) (names []string, payload string) {
		got = nil
		notify()
		for _, r := range got {
			names = append(names, r.TriggerName)
			assert.Equal(t, pr.GetGitHeadRefName(), r.Ref.String())
			p, err := r.Payload()
			require.NoError(t, err)
			checkEventFields(t, p.TriggerEvent, p.JSON)
			payload = string(p.HookEvent) + " " + p.JSON
		}
		return names, payload
	}
	expect := func(want string, notify func(), contains ...string) {
		t.Helper()
		names, payload := run(notify)
		assert.Equal(t, []string{want}, names)
		for _, c := range contains {
			assert.Contains(t, payload, c)
		}
	}

	expect("labeled", func() { n.IssueChangeLabels(t.Context(), doer, pr.Issue, []*issues_model.Label{label1}, nil) },
		"pull_request_label ", `"action":"label_updated"`, `"added_labels":[{"id":1`)
	names, _ := run(func() { n.IssueChangeLabels(t.Context(), doer, pr.Issue, []*issues_model.Label{label2}, nil) })
	assert.Empty(t, names, "a label outside the filter")
	names, _ = run(func() {
		n.IssueChangeLabels(t.Context(), doer, pr.Issue, []*issues_model.Label{label1, label2}, []*issues_model.Label{label1, label2})
	})
	assert.Empty(t, names, "a replace that changed nothing")
	expect("unlabeled", func() { n.IssueChangeLabels(t.Context(), doer, pr.Issue, nil, []*issues_model.Label{label2}) }, `"removed_labels":[{"id":2`)
	got = nil
	n.IssueChangeLabels(t.Context(), doer, pr.Issue, []*issues_model.Label{label1}, []*issues_model.Label{label2})
	require.Len(t, got, 2, "a swap runs labeled and unlabeled")
	for _, r := range got {
		p, err := r.Payload()
		require.NoError(t, err)
		assert.Contains(t, p.JSON, `"added_labels":[{"id":1`, "%s carries the whole change", r.TriggerName)
		assert.Contains(t, p.JSON, `"removed_labels":[{"id":2`, r.TriggerName)
	}
	pr.Issue.Labels = []*issues_model.Label{label1}
	expect("unlabeled", func() { n.IssueClearLabels(t.Context(), doer, pr.Issue) }, `"action":"label_cleared"`)
	expect("assigned", func() { n.IssueChangeAssignee(t.Context(), doer, pr.Issue, doer, false, nil) }, "pull_request_assign ", `"action":"assigned"`)
	expect("unassigned", func() { n.IssueChangeAssignee(t.Context(), doer, pr.Issue, doer, true, nil) })
	pr.Issue.MilestoneID = 1
	expect("milestoned", func() { n.IssueChangeMilestone(t.Context(), doer, pr.Issue, 0) }, "pull_request_milestone ")
	pr.Issue.MilestoneID = 0
	expect("demilestoned", func() { n.IssueChangeMilestone(t.Context(), doer, pr.Issue, 1) })
	expect("review_requested", func() { n.PullRequestReviewRequest(t.Context(), doer, pr.Issue, doer, true, nil) },
		"pull_request_review_request ", `"requested_reviewer":{"id":2`)
	expect("review_request_removed", func() { n.PullRequestReviewRequest(t.Context(), doer, pr.Issue, doer, false, nil) })

	pr.Issue.IsClosed = true
	expect("closed", func() { n.IssueChangeStatus(t.Context(), doer, "", pr.Issue, nil, true) }, `"action":"closed"`, `"merged":false`)
	names, _ = run(func() { n.IssueChangeLabels(t.Context(), doer, pr.Issue, []*issues_model.Label{label1}, nil) })
	assert.Empty(t, names, "a closed pull request runs only closed")
	pr.HasMerged = true
	expect("closed", func() { n.MergePullRequest(t.Context(), doer, pr) }, `"merged":true`)
}

// TestMatchRelease: release activities run the triggers taking them on the tag's commit, with no branch, tag or path
// filters, as Actions; a deleted release whose tag is gone runs on the default branch's head with no commit status.
func TestMatchRelease(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	var got []*RunRequest
	defer test.MockVariableValue(&executeRun, func(_ context.Context, req *RunRequest) { got = append(got, req) })()
	rel := unittest.AssertExistsAndLoadBean(t, &repo_model.Release{ID: 1}) // v1.1 of user2/repo1, published by user2
	add := func(name string, types ...string) {
		require.NoError(t, anorak_model.InsertTrigger(t.Context(), &anorak_model.Trigger{
			OwnerID: 2, RepoID: rel.RepoID, Name: name, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Enabled: true, CreatedBy: 1,
			Events: []*anorak_model.EventConfig{{Type: "release", ActivityTypes: types}},
		}))
	}
	for _, typ := range []string{"published", "edited", "deleted", "prereleased", "released"} {
		add(typ, typ)
	}
	require.NoError(t, anorak_model.InsertTrigger(t.Context(), &anorak_model.Trigger{
		OwnerID: 2, RepoID: rel.RepoID, Name: "pushes", CIRefType: anorak_model.CIRefBranch, CIRef: "main", Enabled: true, CreatedBy: 1,
		Events: []*anorak_model.EventConfig{{Type: "push"}},
	}))
	n := &Notifier{}
	run := func(f func()) (names, actions []string) {
		got = nil
		f()
		for _, r := range got {
			payload, err := r.Payload()
			require.NoError(t, err)
			checkEventFields(t, payload.TriggerEvent, payload.JSON)
			var fields struct {
				Action string `json:"action"`
			}
			require.NoError(t, json.Unmarshal([]byte(payload.JSON), &fields))
			names, actions = append(names, r.TriggerName), append(actions, fields.Action)
		}
		return names, actions
	}
	with := func(prerelease, draft bool) *repo_model.Release {
		r := *rel
		r.IsPrerelease, r.IsDraft = prerelease, draft
		return &r
	}

	names, actions := run(func() { n.NewRelease(t.Context(), rel) })
	assert.Equal(t, []string{"published", "released"}, names)
	assert.Equal(t, []string{"published", "released"}, actions)
	assert.Equal(t, git.RefName("refs/tags/v1.1"), got[0].Ref)
	assert.Equal(t, rel.Sha1, got[0].CommitSHA)
	assert.Equal(t, int64(2), got[0].Doer.ID, "its publisher")
	assert.False(t, got[0].NoStatus)
	names, _ = run(func() { n.NewRelease(t.Context(), with(true, false)) })
	assert.Equal(t, []string{"published", "prereleased"}, names)

	names, actions = run(func() { n.ChangeRelease(t.Context(), rel.Publisher, rel, rel) })
	assert.Equal(t, []string{"edited"}, names)
	assert.Equal(t, []string{"updated"}, actions, "Gitea's name for an edit, as its Actions sends")
	names, _ = run(func() { n.ChangeRelease(t.Context(), rel.Publisher, with(true, false), rel) })
	assert.Equal(t, []string{"edited", "released"}, names, "a prerelease made a release")
	names, _ = run(func() { n.ChangeRelease(t.Context(), rel.Publisher, rel, with(true, false)) })
	assert.Equal(t, []string{"edited"}, names, "a release made a prerelease is only an edit, as GitHub")
	names, _ = run(func() { n.ChangeRelease(t.Context(), rel.Publisher, with(true, true), with(true, false)) })
	assert.Equal(t, []string{"published", "prereleased"}, names, "a draft on an existing tag published")
	names, _ = run(func() { n.ChangeRelease(t.Context(), user_model.NewActionsUser(), rel, rel) })
	assert.Empty(t, names, "the Actions bot's edits start nothing")

	names, actions = run(func() { n.DeleteRelease(t.Context(), rel.Publisher, rel) })
	assert.Equal(t, []string{"deleted"}, names)
	assert.Equal(t, []string{"deleted"}, actions)
	assert.Equal(t, git.RefName("refs/tags/v1.1"), got[0].Ref, "its tag is still there")
	assert.Equal(t, rel.Sha1, got[0].CommitSHA)
	assert.False(t, got[0].NoStatus)

	gone := unittest.AssertExistsAndLoadBean(t, &repo_model.Release{ID: 5}) // v1.0, a release whose tag isn't in git
	gitRepo, err := git.OpenRepository(t.Context(), rel.Repo)
	require.NoError(t, err)
	defer gitRepo.Close()
	master, err := gitRepo.GetBranchCommitID(t.Context(), "master")
	require.NoError(t, err)
	names, _ = run(func() { n.DeleteRelease(t.Context(), rel.Publisher, gone) })
	assert.Equal(t, []string{"deleted"}, names)
	assert.Equal(t, git.RefName("refs/heads/master"), got[0].Ref, "on the default branch")
	assert.Equal(t, master, got[0].CommitSHA)
	assert.True(t, got[0].NoStatus)
	require.NotNil(t, got[0].History)
	assert.Equal(t, []anorak_model.TriggerFieldChange{{Field: "event", After: "release"}, {Field: "ref", After: "refs/tags/v1.0"}, {Field: "commit", After: master}}, got[0].History.Changes)

	names, _ = run(func() {
		n.DeleteRelease(t.Context(), rel.Publisher, &repo_model.Release{ID: 9999, RepoID: rel.RepoID, TagName: "v9", IsTag: true})
	})
	assert.Empty(t, names, "a deleted tag's own row is gone: it was never a release")
}

// TestMatchPackage: a version of a package linked to the code repo published or deleted runs registry_package triggers
// on the default branch head without a status, filtered by type, name and version; a run's Actions token counts as the
// person who started that run, an Anorak run being the loop guard's cause.
func TestMatchPackage(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	var got []*RunRequest
	defer test.MockVariableValue(&executeRun, func(_ context.Context, req *RunRequest) { got = append(got, req) })()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // user2/repo1, default branch master
	user := func(id int64) *user_model.User { return unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: id}) }
	add := func(name string, ev *anorak_model.EventConfig) {
		require.NoError(t, anorak_model.InsertTrigger(t.Context(), &anorak_model.Trigger{
			OwnerID: 2, RepoID: repo.ID, Name: name, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Enabled: true, CreatedBy: 1,
			Events: []*anorak_model.EventConfig{ev},
		}))
	}
	add("published", &anorak_model.EventConfig{Type: "registry_package", ActivityTypes: []string{"published"}})
	add("deleted", &anorak_model.EventConfig{Type: "registry_package", ActivityTypes: []string{"deleted"}})
	add("app images", &anorak_model.EventConfig{
		Type: "registry_package", ActivityTypes: []string{"published"}, PackageTypes: []string{"container"},
		PackageNames: []string{"acme/**", "!acme/test"}, PackageVersions: []string{"v1.*"},
	})
	add("pushes", &anorak_model.EventConfig{Type: "push"})
	gitRepo, err := git.OpenRepository(t.Context(), repo)
	require.NoError(t, err)
	defer gitRepo.Close()
	master, err := gitRepo.GetBranchCommitID(t.Context(), "master")
	require.NoError(t, err)

	pkg := func(typ packages_model.Type, name, version string, tagged bool) *packages_model.PackageDescriptor {
		pd := &packages_model.PackageDescriptor{
			Package:    &packages_model.Package{OwnerID: 2, RepoID: repo.ID, Type: typ, Name: name, LowerName: strings.ToLower(name)},
			Version:    &packages_model.PackageVersion{Version: version, LowerVersion: strings.ToLower(version)},
			Owner:      user(2),
			Repository: repo,
			Creator:    user(2),
		}
		if typ == packages_model.TypeContainer {
			pd.Metadata = &container_module.Metadata{IsTagged: tagged}
		}
		return pd
	}
	n := &Notifier{}
	run := func(f func()) (names []string) {
		got = nil
		f()
		for _, r := range got {
			names = append(names, r.TriggerName)
		}
		return names
	}

	app := pkg(packages_model.TypeContainer, "acme/app", "v1.2", true)
	assert.Equal(t, []string{"published", "app images"}, run(func() { n.PackageCreate(t.Context(), user(2), app) }))
	assert.Equal(t, git.RefName("refs/heads/master"), got[0].Ref)
	assert.Equal(t, master, got[0].CommitSHA)
	assert.True(t, got[0].NoStatus)
	assert.False(t, got[0].NeedApproval, "the owner writes the repo")
	assert.Nil(t, got[0].Cause)
	assert.Equal(t, []anorak_model.TriggerFieldChange{
		{Field: "event", After: "registry_package"}, {Field: "package", After: "container acme/app"}, {Field: "version", After: "v1.2"}, {Field: "commit", After: master},
	}, got[0].History.Changes)
	payload, err := got[0].Payload()
	require.NoError(t, err)
	assert.Equal(t, "registry_package", payload.TriggerEvent)
	assert.Equal(t, "Package acme/app v1.2 published", payload.Title)
	checkEventFields(t, payload.TriggerEvent, payload.JSON)
	var fields struct {
		Action  string `json:"action"`
		Package struct {
			Type    string `json:"type"`
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"package"`
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
	}
	require.NoError(t, json.Unmarshal([]byte(payload.JSON), &fields))
	assert.Equal(t, "published", fields.Action)
	assert.Equal(t, "container", fields.Package.Type)
	assert.Equal(t, "acme/app", fields.Package.Name)
	assert.Equal(t, "v1.2", fields.Package.Version)
	assert.Equal(t, "user2/repo1", fields.Repository.FullName)

	assert.Equal(t, []string{"published"}, run(func() {
		n.PackageCreate(t.Context(), user(2), pkg(packages_model.TypeContainer, "acme/test", "v1.2", true))
	}), "excluded name")
	assert.Equal(t, []string{"published"}, run(func() {
		n.PackageCreate(t.Context(), user(2), pkg(packages_model.TypeContainer, "acme/app", "v2.0", true))
	}), "other version")
	assert.Equal(t, []string{"published"}, run(func() { n.PackageCreate(t.Context(), user(2), pkg(packages_model.TypeNpm, "acme/app", "v1.2", false)) }), "other type")
	assert.Empty(t, run(func() {
		n.PackageCreate(t.Context(), user(2), pkg(packages_model.TypeContainer, "acme/app", "sha256:0123", false))
	}), "one platform's untagged manifest")
	assert.Empty(t, run(func() {
		n.PackageCreate(t.Context(), user(2), pkg(packages_model.TypeContainer, anorak_model.FleetImagePackage, "abc", true))
	}), "the runner image store")
	unlinked := pkg(packages_model.TypeGeneric, "tool", "1.0", false)
	unlinked.Repository = nil
	assert.Empty(t, run(func() { n.PackageCreate(t.Context(), user(2), unlinked) }), "a package linked to no repo")

	assert.Equal(t, []string{"deleted"}, run(func() { n.PackageDelete(t.Context(), user(2), app) }))
	payload, err = got[0].Payload()
	require.NoError(t, err)
	assert.Contains(t, payload.JSON, `"action":"deleted"`)

	run(func() { n.PackageCreate(t.Context(), user(4), app) })
	require.Len(t, got, 2)
	assert.True(t, got[0].NeedApproval, "a publisher who can't write the repo's code waits")
	assert.Equal(t, int64(4), got[0].Doer.ID)

	bot := user_model.NewActionsUserWithTaskID(47) // job 192 of Actions run 791 in user5/repo4, started by user1
	run(func() { n.PackageCreate(t.Context(), bot, app) })
	require.Len(t, got, 2, "a Gitea Actions run Anorak didn't start runs as who started it")
	assert.Equal(t, int64(1), got[0].Doer.ID)
	assert.False(t, got[0].NeedApproval)
	assert.Nil(t, got[0].Cause)

	cause := &anorak_model.Run{OwnerID: 2, RepoID: repo.ID, TriggerID: 1, Status: anorak_model.RunRunning, TriggerUserID: 4, Depth: 1}
	require.NoError(t, anorak_model.InsertRun(t.Context(), cause))
	require.NoError(t, anorak_model.InsertRunFile(t.Context(), &anorak_model.RunFile{RunID: cause.ID, File: "build.yaml", ActionRunID: 791}))
	run(func() { n.PackageCreate(t.Context(), bot, app) })
	require.Len(t, got, 2)
	assert.Equal(t, int64(4), got[0].Doer.ID, "who started the Anorak run that published it")
	assert.True(t, got[0].NeedApproval)
	require.NotNil(t, got[0].Cause, "the publishing run is the loop guard's cause")
	assert.Equal(t, cause.ID, got[0].Cause.ID)

	_, err = db.GetEngine(t.Context()).ID(cause.ID).Cols("trigger_user_id").Update(&anorak_model.Run{TriggerUserID: 0})
	require.NoError(t, err)
	run(func() { n.PackageCreate(t.Context(), bot, app) })
	require.Len(t, got, 2, "a scheduled run's publish runs with nobody to approve")
	assert.Nil(t, got[0].Doer)
	assert.False(t, got[0].NeedApproval)
	assert.NotNil(t, got[0].Cause)

	assert.Empty(t, run(func() { n.PackageCreate(t.Context(), user_model.NewActionsUser(), app) }), "the Actions bot without a task")
	assert.Empty(t, run(func() { n.PackageCreate(t.Context(), user_model.NewActionsUserWithTaskID(99999), app) }), "a task that's gone")
}

// TestMatchPullRequestReview: a submitted, edited or dismissed review runs the triggers taking it on the pull request's
// head, also once it is closed, filtered by the review's verdict; a push's dismissal runs on that push's commit.
func TestMatchPullRequestReview(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	var got []*RunRequest
	defer test.MockVariableValue(&executeRun, func(_ context.Context, req *RunRequest) { got = append(got, req) })()
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2}) // branch2 of user2/repo1 into master
	require.NoError(t, pr.LoadIssue(t.Context()))
	add := func(name string, ev *anorak_model.EventConfig) {
		require.NoError(t, anorak_model.InsertTrigger(t.Context(), &anorak_model.Trigger{
			OwnerID: 2, RepoID: pr.BaseRepoID, Name: name, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Enabled: true, CreatedBy: 1,
			Events: []*anorak_model.EventConfig{ev},
		}))
	}
	add("approved", &anorak_model.EventConfig{Type: "pull_request_review", ActivityTypes: []string{"submitted", "dismissed"}, ReviewStates: []string{"approved"}})
	add("any", &anorak_model.EventConfig{Type: "pull_request_review", ActivityTypes: []string{"submitted", "edited", "dismissed"}})
	add("other branch", &anorak_model.EventConfig{Type: "pull_request_review", Branches: []string{"develop"}, ActivityTypes: []string{"submitted"}})
	user := func(id int64) *user_model.User { return unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: id}) }
	n := &Notifier{}
	names := func() (out []string) {
		for _, r := range got {
			out = append(out, r.TriggerName)
		}
		return out
	}
	type login struct {
		Login string `json:"login"`
	}
	type reviewEvent struct {
		Action string `json:"action"`
		Sender login  `json:"sender"`
		Review struct {
			Type     string `json:"type"`
			State    string `json:"state"`
			Body     string `json:"body"`
			CommitID string `json:"commit_id"`
			User     login  `json:"user"`
		} `json:"review"`
	}
	event := func(r *RunRequest) (e reviewEvent) {
		p, err := r.Payload()
		require.NoError(t, err)
		assert.Equal(t, "pull_request_review", p.TriggerEvent)
		checkEventFields(t, p.TriggerEvent, p.JSON)
		require.NoError(t, json.Unmarshal([]byte(p.JSON), &e))
		return e
	}
	const head = "985f0301dba5e7b34be866819cd15ad3d8f508ee" // refs/pull/3/head

	approval := &issues_model.Review{ID: 1001, Type: issues_model.ReviewTypeApprove, ReviewerID: 5, IssueID: pr.IssueID, Content: "LGTM", CommitID: head}
	got = nil
	n.PullRequestReview(t.Context(), pr, approval, nil, nil)
	assert.Equal(t, []string{"approved", "any"}, names())
	assert.Equal(t, head, got[0].CommitSHA)
	assert.Equal(t, git.RefName("refs/pull/3/head"), got[0].Ref)
	assert.Equal(t, "user5", got[0].Doer.Name)
	e := event(got[0])
	assert.Equal(t, "submitted", e.Action)
	assert.Equal(t, "pull_request_review_approved", e.Review.Type, "Gitea Actions' own field")
	assert.Equal(t, "approved", e.Review.State)
	assert.Equal(t, "LGTM", e.Review.Body)
	assert.Equal(t, head, e.Review.CommitID)
	assert.Equal(t, "user5", e.Review.User.Login)

	got = nil
	n.PullRequestReview(t.Context(), pr, &issues_model.Review{ID: 1002, Type: issues_model.ReviewTypePending, ReviewerID: 5, IssueID: pr.IssueID}, nil, nil)
	n.PullRequestReview(t.Context(), pr, &issues_model.Review{ID: 1003, Type: issues_model.ReviewTypeApprove, ReviewerID: user_model.ActionsUserID, IssueID: pr.IssueID}, nil, nil)
	assert.Empty(t, got, "neither a pending review nor the Actions bot's starts anything")

	comment := unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ID: 10}) // the summary of review 21, a comment review on this pull request
	got = nil
	n.UpdateComment(t.Context(), user(5), comment, comment.Content)
	assert.Empty(t, got, "the text didn't change")
	n.UpdateComment(t.Context(), user(5), unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ID: 2}), "old")
	assert.Empty(t, got, "not a review's summary")
	n.UpdateComment(t.Context(), user(5), comment, "old")
	assert.Equal(t, []string{"any"}, names(), "a comment review is not an approval")
	assert.Equal(t, "edited", event(got[0]).Action)

	_, err := db.GetEngine(t.Context()).ID(pr.IssueID).Cols("is_closed").Update(&issues_model.Issue{IsClosed: true})
	require.NoError(t, err)
	got = nil
	n.PullReviewDismiss(t.Context(), user(1), approval, &issues_model.Comment{})
	assert.Equal(t, []string{"approved", "any"}, names(), "a dismissed approval keeps its verdict, also on a closed pull request")
	e = event(got[0])
	assert.Equal(t, "dismissed", e.Action)
	assert.Equal(t, "user1", e.Sender.Login, "who dismissed it")
	assert.Equal(t, "dismissed", e.Review.State)
	assert.Equal(t, "user5", e.Review.User.Login, "who wrote it")

	// a tool node's push from old to pushed, which dismissed the approval
	const old, pushed = "4a357436d925b5c974181ff12a994538ddc5a269", "62fb502a7172d4453f0322a2cc85bddffa57f07a"
	cause := &anorak_model.Run{OwnerID: 2, RepoID: pr.BaseRepoID, TriggerID: 1, Status: anorak_model.RunRunning, Depth: 1}
	require.NoError(t, db.Insert(t.Context(), cause))
	require.NoError(t, db.Insert(t.Context(), &anorak_model.NodeToolCall{
		ActionsTaskID: 9001, RepoID: pr.BaseRepoID, ActorID: 2, Tool: "push", RunID: cause.ID, Ref: "refs/heads/branch2", OldSHA: old, SHA: pushed, Done: true,
	}))
	got = nil
	n.PullReviewDismiss(t.Context(), user(2), approval, &issues_model.Comment{OldCommit: old, NewCommit: pushed})
	require.Len(t, got, 2)
	assert.Equal(t, pushed, got[0].CommitSHA, "the push's commit, not the head ref")
	require.NotNil(t, got[0].Cause)
	assert.Equal(t, cause.ID, got[0].Cause.ID)
	got = nil
	n.PullReviewDismiss(t.Context(), user(2), approval, &issues_model.Comment{OldCommit: head, NewCommit: pushed})
	require.Len(t, got, 2)
	assert.Nil(t, got[0].Cause, "the same commit pushed from elsewhere isn't that node's push")
}

// TestMatchCreateDeleteRef: a new branch or tag runs create triggers on its commit; a deleted one runs delete triggers
// on the default branch's head with no commit status, both filtered by the ref.
func TestMatchCreateDeleteRef(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	var got []*RunRequest
	defer test.MockVariableValue(&executeRun, func(_ context.Context, req *RunRequest) { got = append(got, req) })()
	var posted []string
	defer test.MockVariableValue(&createStatus, func(_ context.Context, _ *repo_model.Repository, _ *user_model.User, _ string, status *git_model.CommitStatus) error {
		posted = append(posted, status.Context)
		return nil
	})()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // user2/repo1: default branch master, tag v1.1
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	gitRepo, err := git.OpenRepository(t.Context(), repo)
	require.NoError(t, err)
	defer gitRepo.Close()
	master, err := gitRepo.GetBranchCommitID(t.Context(), "master")
	require.NoError(t, err)
	add := func(name string, events ...*anorak_model.EventConfig) {
		require.NoError(t, anorak_model.InsertTrigger(t.Context(), &anorak_model.Trigger{
			OwnerID: 2, RepoID: repo.ID, Name: name, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Enabled: true, CreatedBy: 1, Events: events,
		}))
	}
	add("created", &anorak_model.EventConfig{Type: "create"})
	add("previews", &anorak_model.EventConfig{Type: "create", Branches: []string{"preview/**"}})
	add("releases", &anorak_model.EventConfig{Type: "create", Tags: []string{"v*"}})
	add("deleted", &anorak_model.EventConfig{Type: "delete"})
	add("preview cleanup", &anorak_model.EventConfig{Type: "delete", Branches: []string{"preview/**"}})
	add("pushes", &anorak_model.EventConfig{Type: "push"})
	require.NoError(t, git_model.UpdateProtectBranch(t.Context(), repo, &git_model.ProtectedBranch{
		RepoID: repo.ID, RuleName: "master", EnableStatusCheck: true, StatusCheckContexts: []string{"anorak/previews", "anorak/preview cleanup"},
	}, git_model.WhitelistOptions{}))
	n := &Notifier{}
	names := func() (out []string) {
		for _, r := range got {
			out = append(out, r.TriggerName)
		}
		return out
	}
	payload := func(r *RunRequest) (p *EventPayload, fields map[string]any) {
		p, err := r.Payload()
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal([]byte(p.JSON), &fields))
		checkEventFields(t, p.TriggerEvent, p.JSON)
		return p, fields
	}

	got, posted = nil, nil
	n.CreateRef(t.Context(), doer, repo, git.RefNameFromBranch("preview/x"), master)
	assert.Equal(t, []string{"created", "previews"}, names(), "a push trigger runs on the push, not on CreateRef")
	assert.Equal(t, git.RefName("refs/heads/preview/x"), got[0].Ref)
	assert.Equal(t, master, got[0].CommitSHA)
	assert.False(t, got[0].NoStatus)
	assert.Nil(t, got[0].History)
	p, fields := payload(got[0])
	assert.Equal(t, "create", p.TriggerEvent)
	assert.Equal(t, "Branch preview/x created", p.Title)
	assert.Equal(t, "refs/heads/preview/x", fields["ref"], "the full ref, as Gitea Actions sends")
	assert.Equal(t, "branch", fields["ref_type"])
	assert.Equal(t, master, fields["sha"])
	assert.Equal(t, "master", fields["master_branch"])
	assert.Empty(t, posted, "the trigger that filtered it out isn't required anywhere")

	got = nil
	n.CreateRef(t.Context(), doer, repo, git.RefNameFromBranch("feature"), master)
	assert.Equal(t, []string{"created"}, names(), "only branches set: tags never match, and the reverse")
	assert.Equal(t, []string{"anorak/previews"}, posted, "a required trigger its filters leave out gets skipped, as for a push")

	got = nil
	n.SyncCreateRef(t.Context(), doer, repo, git.RefNameFromTag("v2.0"), master)
	assert.Equal(t, []string{"created", "releases"}, names(), "a pull mirror's new ref counts")

	runGit := func(cmd *gitcmd.Command) string {
		out, _, err := cmd.WithRepo(repo).WithEnv([]string{"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}).RunStdString(t.Context())
		require.NoError(t, err)
		return strings.TrimSpace(out)
	}
	runGit(gitcmd.NewCommand("tag", "-a", "-m", "annotated").AddDynamicArguments("v751", master))
	defer runGit(gitcmd.NewCommand("tag", "-d").AddDynamicArguments("v751"))
	tagObject := runGit(gitcmd.NewCommand("rev-parse").AddDynamicArguments("refs/tags/v751"))
	require.NotEqual(t, master, tagObject)
	got = nil
	n.CreateRef(t.Context(), doer, repo, git.RefNameFromTag("v751"), tagObject)
	require.Equal(t, []string{"created", "releases"}, names())
	assert.Equal(t, master, got[0].CommitSHA, "an annotated tag runs on its commit")
	_, fields = payload(got[0])
	assert.Equal(t, master, fields["sha"], "the commit it runs on, which its status is posted on")

	got, posted = nil, nil
	n.DeleteRef(t.Context(), doer, repo, git.RefNameFromBranch("preview/x"))
	assert.Equal(t, []string{"deleted", "preview cleanup"}, names())
	assert.Equal(t, git.RefName("refs/heads/master"), got[0].Ref, "on the default branch")
	assert.Equal(t, master, got[0].CommitSHA)
	assert.True(t, got[0].NoStatus)
	require.NotNil(t, got[0].History)
	assert.Equal(t, []anorak_model.TriggerFieldChange{{Field: "event", After: "delete"}, {Field: "ref", After: "refs/heads/preview/x"}, {Field: "commit", After: master}}, got[0].History.Changes)
	p, fields = payload(got[0])
	assert.Equal(t, "delete", p.TriggerEvent)
	assert.Equal(t, "Branch preview/x deleted", p.Title)
	assert.Equal(t, "refs/heads/preview/x", fields["ref"])
	assert.Equal(t, "user", fields["pusher_type"])

	got = nil
	n.SyncDeleteRef(t.Context(), doer, repo, git.RefNameFromTag("v2.0"))
	assert.Equal(t, []string{"deleted"}, names())
	assert.Empty(t, posted, "a filtered delete has no commit to post skipped on")

	got = nil
	repo.DefaultBranch = "gone"
	n.DeleteRef(t.Context(), doer, repo, git.RefNameFromBranch("preview/x"))
	repo.DefaultBranch = "master"
	assert.Empty(t, got, "a default branch that doesn't exist gives no commit to run on")

	got = nil
	n.CreateRef(t.Context(), user_model.NewActionsUser(), repo, git.RefNameFromBranch("bot"), master)
	n.DeleteRef(t.Context(), user_model.NewActionsUser(), repo, git.RefNameFromBranch("bot"))
	n.CreateRef(t.Context(), doer, repo, git.RefNameFromBranch("zero"), git.Sha1ObjectFormat.EmptyObjectID().String())
	assert.Empty(t, got, "the Actions bot's refs start nothing")

	ciRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
	require.NoError(t, anorak_model.MarkPipelineRepo(t.Context(), ciRepo))
	require.NoError(t, anorak_model.InsertTrigger(t.Context(), &anorak_model.Trigger{
		OwnerID: 2, RepoID: ciRepo.ID, Name: "x", CIRefType: anorak_model.CIRefBranch, CIRef: "master", Enabled: true, CreatedBy: 1,
		Events: []*anorak_model.EventConfig{{Type: "create"}, {Type: "delete"}},
	}))
	n.CreateRef(t.Context(), doer, ciRepo, git.RefNameFromBranch("x"), master)
	n.DeleteRef(t.Context(), doer, ciRepo, git.RefNameFromBranch("x"))
	assert.Empty(t, got, "pipeline repos never run")

	cause := &anorak_model.Run{OwnerID: 2, RepoID: repo.ID, TriggerID: 1, Status: anorak_model.RunRunning}
	require.NoError(t, db.Insert(t.Context(), cause))
	require.NoError(t, db.Insert(t.Context(), &anorak_model.NodeToolCall{
		ActionsTaskID: 9101, RepoID: repo.ID, ActorID: doer.ID, Tool: "push", RunID: cause.ID, Ref: "refs/heads/node-branch", SHA: master, Done: true,
	}))
	n.CreateRef(t.Context(), doer, repo, git.RefNameFromBranch("node-branch"), master)
	require.Len(t, got, 1)
	require.NotNil(t, got[0].Cause, "a tool node's push made the branch")
	assert.Equal(t, cause.ID, got[0].Cause.ID)
}

// TestMatchIssues: issue activity runs issues triggers on the default branch's head with no commit status, never for a
// pull request; people who can't write the code wait for approval, and a pipeline's write is the loop guard's cause.
func TestMatchIssues(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	var got []*RunRequest
	defer test.MockVariableValue(&executeRun, func(_ context.Context, req *RunRequest) { got = append(got, req) })()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // user2/repo1, default branch master
	user := func(id int64) *user_model.User { return unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: id}) }
	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 1}) // #1 of user2/repo1, by user1
	pull := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 2})
	label1 := unittest.AssertExistsAndLoadBean(t, &issues_model.Label{ID: 1})
	label2 := unittest.AssertExistsAndLoadBean(t, &issues_model.Label{ID: 2})
	gitRepo, err := git.OpenRepository(t.Context(), repo)
	require.NoError(t, err)
	defer gitRepo.Close()
	master, err := gitRepo.GetBranchCommitID(t.Context(), "master")
	require.NoError(t, err)
	n, doer := &Notifier{}, user(2)

	n.NewIssue(t.Context(), issue, nil)
	assert.Empty(t, got, "no issues trigger")
	for _, act := range []string{"opened", "edited", "closed", "reopened", "labeled", "unlabeled", "assigned", "unassigned", "milestoned", "demilestoned"} {
		ev := &anorak_model.EventConfig{Type: "issues", ActivityTypes: []string{act}}
		if act == "labeled" {
			ev.Labels = []string{"LABEL1"}
		}
		require.NoError(t, anorak_model.InsertTrigger(t.Context(), &anorak_model.Trigger{
			OwnerID: 2, RepoID: repo.ID, Name: act, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Enabled: true, CreatedBy: 1,
			Events: []*anorak_model.EventConfig{ev}, CancelOlder: true,
		}))
	}
	run := func(notify func()) (names []string, payload string) {
		got = nil
		notify()
		for _, r := range got {
			names = append(names, r.TriggerName)
			p, err := r.Payload()
			require.NoError(t, err)
			checkEventFields(t, p.TriggerEvent, p.JSON)
			payload = string(p.HookEvent) + " " + p.JSON
		}
		return names, payload
	}
	expect := func(want string, notify func(), contains ...string) {
		t.Helper()
		names, payload := run(notify)
		assert.Equal(t, []string{want}, names)
		for _, c := range contains {
			assert.Contains(t, payload, c)
		}
	}

	expect("opened", func() { n.NewIssue(t.Context(), issue, nil) }, "issues ", `"action":"opened"`, `"number":1`)
	assert.Equal(t, git.RefName("refs/heads/master"), got[0].Ref)
	assert.Equal(t, master, got[0].CommitSHA)
	assert.True(t, got[0].NoStatus)
	assert.False(t, got[0].CancelOlder, "another issue's run is no older run of this one")
	assert.Equal(t, int64(1), got[0].Doer.ID, "its author")
	assert.False(t, got[0].NeedApproval, "an admin")
	assert.Nil(t, got[0].Cause)
	assert.Equal(t, []anorak_model.TriggerFieldChange{
		{Field: "event", After: "issues"}, {Field: "issue", After: "#1 " + issue.Title}, {Field: "commit", After: master},
	}, got[0].History.Changes)
	payload, err := got[0].Payload()
	require.NoError(t, err)
	assert.Equal(t, "issues", payload.TriggerEvent)
	assert.Equal(t, issue.Title, payload.Title)

	expect("edited", func() { n.IssueChangeTitle(t.Context(), doer, issue, "old title") }, `"title":{"from":"old title"}`)
	expect("edited", func() { n.IssueChangeContent(t.Context(), doer, issue, "old body") }, `"body":{"from":"old body"}`)
	expect("closed", func() { n.IssueChangeStatus(t.Context(), doer, "abc123", issue, nil, true) }, `"action":"closed"`, `"commit_id":"abc123"`)
	expect("reopened", func() { n.IssueChangeStatus(t.Context(), doer, "", issue, nil, false) }, `"action":"reopened"`)
	expect("labeled", func() { n.IssueChangeLabels(t.Context(), doer, issue, []*issues_model.Label{label1}, nil) },
		"issue_label ", `"action":"label_updated"`, `"added_labels":[{"id":1`)
	names, _ := run(func() { n.IssueChangeLabels(t.Context(), doer, issue, []*issues_model.Label{label2}, nil) })
	assert.Empty(t, names, "a label outside the filter")
	expect("unlabeled", func() { n.IssueChangeLabels(t.Context(), doer, issue, nil, []*issues_model.Label{label2}) }, `"removed_labels":[{"id":2`)
	issue.Labels = []*issues_model.Label{label1}
	expect("unlabeled", func() { n.IssueClearLabels(t.Context(), doer, issue) }, `"action":"label_cleared"`)
	expect("assigned", func() { n.IssueChangeAssignee(t.Context(), doer, issue, doer, false, nil) }, "issue_assign ", `"action":"assigned"`)
	expect("unassigned", func() { n.IssueChangeAssignee(t.Context(), doer, issue, doer, true, nil) })
	issue.MilestoneID = 1
	expect("milestoned", func() { n.IssueChangeMilestone(t.Context(), doer, issue, 0) }, "issue_milestone ")
	issue.MilestoneID = 0
	expect("demilestoned", func() { n.IssueChangeMilestone(t.Context(), doer, issue, 1) })
	issue.IsClosed = true
	names, _ = run(func() { n.IssueChangeLabels(t.Context(), doer, issue, []*issues_model.Label{label1}, nil) })
	assert.Equal(t, []string{"labeled"}, names, "a closed issue runs too")
	issue.IsClosed = false

	names, _ = run(func() { n.IssueChangeAssignee(t.Context(), doer, pull, doer, false, nil) })
	assert.Empty(t, names, "a pull request sends pull_request")

	expect("edited", func() { n.IssueChangeTitle(t.Context(), user(4), issue, "x") })
	assert.True(t, got[0].NeedApproval, "someone who can't write the code waits")
	assert.Equal(t, int64(4), got[0].Doer.ID)

	cause := &anorak_model.Run{OwnerID: 2, RepoID: repo.ID, TriggerID: 1, Status: anorak_model.RunRunning, TriggerUserID: 4, Depth: 1}
	require.NoError(t, anorak_model.InsertRun(t.Context(), cause))
	require.NoError(t, anorak_model.InsertRunFile(t.Context(), &anorak_model.RunFile{RunID: cause.ID, File: "build.yaml", ActionRunID: 791}))
	bot := user_model.NewActionsUserWithTaskID(47) // job 192 of Actions run 791, now this Anorak run's
	expect("closed", func() { n.IssueChangeStatus(t.Context(), bot, "", issue, nil, true) })
	assert.Equal(t, int64(4), got[0].Doer.ID, "a run's token acts for who started the run")
	assert.True(t, got[0].NeedApproval)
	require.NotNil(t, got[0].Cause)
	assert.Equal(t, cause.ID, got[0].Cause.ID)

	require.NoError(t, db.Insert(t.Context(), &anorak_model.NodeToolCall{
		ActionsTaskID: 9101, RepoID: repo.ID, ActorID: 1, Tool: "open_issue", WrittenID: issue.ID, RunID: cause.ID, Done: true,
	}))
	expect("opened", func() { n.NewIssue(t.Context(), issue, nil) })
	require.NotNil(t, got[0].Cause, "a node's open_issue opened it")
	assert.Equal(t, cause.ID, got[0].Cause.ID)
	require.NoError(t, db.Insert(t.Context(), &anorak_model.NodeToolCall{
		ActionsTaskID: 9102, RepoID: repo.ID, ActorID: doer.ID, Tool: "add_label", WrittenID: issue.ID, RunID: cause.ID,
	}))
	expect("labeled", func() { n.IssueChangeLabels(t.Context(), doer, issue, []*issues_model.Label{label1}, nil) })
	require.NotNil(t, got[0].Cause, "a node's add_label still running labelled it")
	assert.Equal(t, cause.ID, got[0].Cause.ID)
}

func TestMatchComments(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	var got []*RunRequest
	defer test.MockVariableValue(&executeRun, func(_ context.Context, req *RunRequest) { got = append(got, req) })()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // user2/repo1, default branch master
	user := func(id int64) *user_model.User { return unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: id}) }
	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 1})
	pull := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 2})
	gitRepo, err := git.OpenRepository(t.Context(), repo)
	require.NoError(t, err)
	defer gitRepo.Close()
	master, err := gitRepo.GetBranchCommitID(t.Context(), "master")
	require.NoError(t, err)
	pullHead, err := gitRepo.GetRefCommitID(t.Context(), "refs/pull/2/head")
	require.NoError(t, err)
	n, doer := &Notifier{}, user(2)
	comment := func(issueID int64, body string) *issues_model.Comment {
		return &issues_model.Comment{ID: 9000 + issueID, Type: issues_model.CommentTypeComment, IssueID: issueID, Content: body}
	}
	run := func(notify func()) (names []string, payload string) {
		got = nil
		notify()
		for _, r := range got {
			names = append(names, r.TriggerName)
			p, err := r.Payload()
			require.NoError(t, err)
			checkEventFields(t, p.TriggerEvent, p.JSON)
			payload = string(p.HookEvent) + " " + p.JSON
		}
		return names, payload
	}
	expect := func(want []string, notify func(), contains ...string) {
		t.Helper()
		names, payload := run(notify)
		assert.Equal(t, want, names)
		for _, c := range contains {
			assert.Contains(t, payload, c)
		}
	}
	none := func(notify func(), why string) {
		t.Helper()
		names, _ := run(notify)
		assert.Empty(t, names, why)
	}

	none(func() { n.CreateIssueComment(t.Context(), doer, repo, issue, comment(1, "/deploy x"), nil) }, "no issue_comment trigger")
	for name, ev := range map[string]*anorak_model.EventConfig{
		"deploy": {Type: "issue_comment", ActivityTypes: []string{"created"}, Commands: []string{"/deploy"}},
		"run":    {Type: "issue_comment", ActivityTypes: []string{"created", "edited", "deleted"}, Commands: []string{"/run *"}},
	} {
		require.NoError(t, anorak_model.InsertTrigger(t.Context(), &anorak_model.Trigger{
			OwnerID: 2, RepoID: repo.ID, Name: name, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Enabled: true, CreatedBy: 1,
			Events: []*anorak_model.EventConfig{ev}, CancelOlder: true,
		}))
	}

	expect([]string{"deploy"}, func() {
		n.CreateIssueComment(t.Context(), doer, repo, issue, comment(1, "/deploy staging\nplease"), nil)
	},
		"issue_comment ", `"action":"created"`, `"is_pull":false`, `"name":"/deploy"`, `"args":"staging"`)
	assert.Equal(t, git.RefName("refs/heads/master"), got[0].Ref)
	assert.Equal(t, master, got[0].CommitSHA)
	assert.True(t, got[0].NoStatus)
	assert.False(t, got[0].CancelOlder, "another issue's run is no older run of this one")
	assert.False(t, got[0].NeedApproval, "the owner")
	assert.Nil(t, got[0].Cause)
	assert.Equal(t, []anorak_model.TriggerFieldChange{
		{Field: "event", After: "issue_comment"}, {Field: "issue", After: "#1 " + issue.Title}, {Field: "comment", After: "/deploy staging"}, {Field: "commit", After: master},
	}, got[0].History.Changes)
	payload, err := got[0].Payload()
	require.NoError(t, err)
	assert.Equal(t, "issue_comment", payload.TriggerEvent)

	none(func() { n.CreateIssueComment(t.Context(), doer, repo, issue, comment(1, "LGTM\n/deploy"), nil) }, "the command must be the first line")
	expect([]string{"run"}, func() { n.CreateIssueComment(t.Context(), doer, repo, issue, comment(1, "/run e2e/smoke"), nil) })
	none(func() { n.CreateIssueComment(t.Context(), doer, repo, issue, comment(1, "/run"), nil) }, "/run * needs an argument")
	expect([]string{"run"}, func() { n.UpdateComment(t.Context(), doer, comment(1, "/run e2e"), "/run e2") }, `"action":"edited"`, `"body":{"from":"/run e2"}`)
	none(func() { n.UpdateComment(t.Context(), doer, comment(1, "/run e2e"), "/run e2e") }, "an unchanged body")
	none(func() { n.UpdateComment(t.Context(), doer, comment(1, "/deploy x"), "/deploy") }, "deploy takes created only")
	expect([]string{"run"}, func() { n.DeleteComment(t.Context(), doer, comment(1, "/run e2e")) }, `"action":"deleted"`)

	code := comment(2, "/deploy x")
	code.Type = issues_model.CommentTypeCode
	none(func() { n.CreateIssueComment(t.Context(), doer, repo, pull, code, nil) }, "a code comment")
	review := comment(2, "/deploy x")
	review.Type = issues_model.CommentTypeReview
	none(func() { n.UpdateComment(t.Context(), doer, review, "") }, "a review summary")

	expect([]string{"deploy"}, func() { n.CreateIssueComment(t.Context(), user(4), repo, issue, comment(1, "/deploy x"), nil) })
	assert.True(t, got[0].NeedApproval, "someone who can't write the code waits")
	assert.Equal(t, int64(4), got[0].Doer.ID)

	cause := &anorak_model.Run{OwnerID: 2, RepoID: repo.ID, TriggerID: 1, Status: anorak_model.RunRunning, TriggerUserID: 4, Depth: 1}
	require.NoError(t, anorak_model.InsertRun(t.Context(), cause))
	require.NoError(t, anorak_model.InsertRunFile(t.Context(), &anorak_model.RunFile{RunID: cause.ID, File: "build.yaml", ActionRunID: 791}))
	bot := user_model.NewActionsUserWithTaskID(47) // job 192 of Actions run 791, now this Anorak run's
	expect([]string{"deploy"}, func() { n.CreateIssueComment(t.Context(), bot, repo, issue, comment(1, "/deploy x"), nil) })
	assert.Equal(t, int64(4), got[0].Doer.ID, "a run's token acts for who started the run")
	require.NotNil(t, got[0].Cause)
	assert.Equal(t, cause.ID, got[0].Cause.ID)

	require.NoError(t, db.Insert(t.Context(), &anorak_model.NodeToolCall{
		ActionsTaskID: 9101, RepoID: repo.ID, ActorID: doer.ID, Tool: "comment_on_issue", WrittenID: 9001, RunID: cause.ID,
	}))
	expect([]string{"deploy"}, func() { n.CreateIssueComment(t.Context(), doer, repo, issue, comment(1, "/deploy x"), nil) })
	require.NotNil(t, got[0].Cause, "a node's comment_on_issue still running wrote it")
	assert.Equal(t, cause.ID, got[0].Cause.ID)

	expect([]string{"deploy"}, func() { n.CreateIssueComment(t.Context(), doer, repo, pull, comment(2, "/deploy x"), nil) },
		"pull_request_comment ", `"is_pull":true`, `"pull_request":{`)
	assert.Equal(t, git.RefName("refs/pull/2/head"), got[0].Ref, "a merged pull request's comment runs on its head too")
	assert.Equal(t, pullHead, got[0].CommitSHA)
	require.NotNil(t, got[0].PullRequest)
	assert.Equal(t, int64(1), got[0].PullRequest.ID)
	assert.False(t, got[0].NoStatus)
	assert.Nil(t, got[0].History)
	assert.False(t, got[0].ForkPullRequest)
	assert.False(t, got[0].NeedApproval)
	_, filtered, err := matchTriggers(t.Context(), repo, &matchEvent{typ: "issue_comment", activity: "created", command: "LGTM"}, func() *RunRequest { return &RunRequest{} })
	require.NoError(t, err)
	assert.Empty(t, filtered, "a comment that isn't a command posts no skipped status")

	fork := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 3}) // user13/repo11 into user12/repo10, opened by user11
	forkRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: fork.BaseRepoID})
	forkGit, err := git.OpenRepository(t.Context(), forkRepo)
	require.NoError(t, err)
	defer forkGit.Close()
	forkHead, err := forkGit.GetBranchCommitID(t.Context(), "master")
	require.NoError(t, err)
	require.NoError(t, git.UpdateRef(t.Context(), forkRepo, fork.GetGitHeadRefName(), forkHead))
	require.NoError(t, anorak_model.InsertTrigger(t.Context(), &anorak_model.Trigger{
		OwnerID: forkRepo.OwnerID, RepoID: forkRepo.ID, Name: "deploy", CIRefType: anorak_model.CIRefBranch, CIRef: "main", Enabled: true, CreatedBy: 1,
		Events: []*anorak_model.EventConfig{{Type: "issue_comment", ActivityTypes: []string{"created"}}},
	}))
	expect([]string{"deploy"}, func() {
		n.CreateIssueComment(t.Context(), user(12), forkRepo, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: fork.IssueID}), comment(fork.IssueID, "/deploy"), nil)
	})
	assert.True(t, got[0].ForkPullRequest)
	assert.True(t, got[0].NeedApproval, "the repo owner's command doesn't vouch for the fork's author")
}
