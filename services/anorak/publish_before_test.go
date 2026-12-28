// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/json"
	"gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"
)

type beforeRun struct{ runAs, ref, sha string }

// beforeFixture is repo1 with a GitHub sign-in and a file:// host, and the agent's run faked: each start is recorded
// (run IDs 9001 on), and its answer is what the test says.
type beforeFixture struct {
	t         *testing.T
	ctx       context.Context
	repo      *repo_model.Repository
	admin     *user_model.User
	local     string
	host      string
	runs      []beforeRun
	answers   map[int64][2]string
	runsAsErr error
	onStart   func() // runs inside the next start, before the run is attached
	n         int
}

func newBeforeFixture(t *testing.T) *beforeFixture {
	af := newAgentsFixture(t)
	f := &beforeFixture{t: t, ctx: af.ctx, repo: af.repo, admin: af.user, answers: map[int64][2]string{}}
	ctx := f.ctx
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.Publish), new(anorak_model.PublishException), new(anorak_model.PublishAttempt), new(anorak_model.PublishMove), new(anorak_model.GitHostSignIn)))
	enc, err := secret.EncryptSecret(setting.SecretKey, "ghp_beforetoken1234")
	require.NoError(t, err)
	require.NoError(t, anorak_model.SaveGitHostSignIn(ctx, &anorak_model.GitHostSignIn{UserID: f.admin.ID, Host: GitHostGitHub, Kind: "classic", TokenEnc: enc, TokenHint: "1234", Login: "tj"}))

	dir := t.TempDir()
	// the test pushes and sweeps by itself: a queue or sweep another test's Init started would race it
	t.Cleanup(test.MockVariableValue(&publishQueue, nil))
	publishSweepPaused.Store(true)
	t.Cleanup(func() { publishSweepPaused.Store(false) })
	t.Cleanup(test.MockVariableValue(&upstreamGit, "file://"+dir+"/"))
	f.local = gitrepo.RepoLocalPath(f.repo)
	refs := f.git("for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/master", "refs/tags/")
	t.Cleanup(func() { // the repository's refs as they were; the test's context is done by now
		run := func(args ...string) string {
			out, _, err := gitcmd.NewCommand(gitcmd.ToTrustedCmdArgs(args)...).WithDir(f.local).RunStdString(context.Background())
			assert.NoError(t, err, args)
			return out
		}
		for line := range strings.SplitSeq(strings.TrimSpace(run("for-each-ref", "--format=%(refname)", "refs/tags/")), "\n") {
			if line != "" && !strings.Contains(refs, line+" ") {
				run("update-ref", "-d", line)
			}
		}
		for line := range strings.SplitSeq(refs, "\n") {
			if ref, sha, ok := strings.Cut(line, " "); ok {
				run("update-ref", ref, sha)
			}
		}
	})
	f.host = filepath.Join(dir, "tj", "app.git")
	_, _, err = gitcmd.NewCommand("init", "--bare", "--quiet").AddDynamicArguments(f.host).RunStdString(ctx)
	require.NoError(t, err)
	gr := &githubRepo{ID: 101, Name: "app", DefaultBranch: "main"}
	gr.Owner.Login, gr.Permissions.Push = "tj", true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/user":
			_ = json.NewEncoder(w).Encode(map[string]string{"login": "tj"})
		case r.URL.Path == "/user/repos" && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(gr)
		case strings.HasPrefix(r.URL.Path, "/repositories/"), strings.HasPrefix(r.URL.Path, "/repos/"):
			if r.Method == http.MethodPatch {
				gr.DefaultBranch = "master"
			}
			_ = json.NewEncoder(w).Encode(gr)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(test.MockVariableValue(&githubAPI, srv.URL))

	t.Cleanup(test.MockVariableValue(&beforeEngines, func(context.Context, *repo_model.Repository, *user_model.User) ([]RepoEngine, error) {
		return []RepoEngine{{EngineChoices: EngineChoices{Name: "claude", Models: []ModelChoice{{ID: "opus", Efforts: []string{"high"}}}}, SignedIn: true}}, nil
	}))
	t.Cleanup(test.MockVariableValue(&checkBeforeRunsAs, func(context.Context, *user_model.User, *repo_model.Repository, agent.AIModel) error {
		return f.runsAsErr
	}))
	t.Cleanup(test.MockVariableValue(&startBeforeRun, func(_ context.Context, _ *repo_model.Repository, runAs *user_model.User, ref, commit, _ string, _ []byte) (int64, error) {
		f.runs = append(f.runs, beforeRun{runAs.Name, ref, commit})
		if hook := f.onStart; hook != nil {
			f.onStart = nil
			hook()
		}
		return int64(9000 + len(f.runs)), nil
	}))
	t.Cleanup(test.MockVariableValue(&approveBeforeRun, func(context.Context, *repo_model.Repository, *user_model.User, int64) error { return nil }))
	t.Cleanup(test.MockVariableValue(&readBeforeAnswer, func(_ context.Context, run *actions_model.ActionRun) (string, string, error) {
		if run == nil {
			return "", "", nil
		}
		return f.answers[run.ID][0], f.answers[run.ID][1], nil
	}))
	return f
}

func (f *beforeFixture) git(args ...string) string {
	f.t.Helper()
	out, _, err := gitcmd.NewCommand(gitcmd.ToTrustedCmdArgs(args)...).WithDir(f.local).RunStdString(f.ctx)
	require.NoError(f.t, err, args)
	return strings.TrimSpace(out)
}

// commit makes a new commit on parent, without moving any ref.
func (f *beforeFixture) commit(parent string) string {
	f.n++
	return f.git("commit-tree", f.git("rev-parse", parent+"^{tree}"), "-p", parent, "-m", "change "+strconv.Itoa(f.n))
}

// setMaster lands a new commit on master, as a push to Anorak does.
func (f *beforeFixture) setMaster() string {
	sha := f.commit("refs/heads/master")
	f.git("update-ref", "refs/heads/master", sha)
	queuePublishRef(f.ctx, f.repo, git.RefNameFromBranch("master"), sha)
	return sha
}

func (f *beforeFixture) setTag(name, sha string) {
	f.git("update-ref", "refs/tags/"+name, sha)
	queuePublishRef(f.ctx, f.repo, git.RefNameFromTag(name), sha)
}

func (f *beforeFixture) state() *api.PublishState {
	f.t.Helper()
	s, err := GetPublishState(f.ctx, f.admin, f.repo)
	require.NoError(f.t, err)
	return s
}

// run pushes as the queue would: again while a push asks for another.
func (f *beforeFixture) run() *api.PublishState {
	f.t.Helper()
	for range 3 {
		require.NoError(f.t, runPublish(f.ctx, f.repo.ID))
		row, _, err := anorak_model.GetPublish(f.ctx, f.repo.ID)
		require.NoError(f.t, err)
		if !row.PushWanted || row.NextTryUnix > timeutil.TimeStampNow() {
			break
		}
	}
	return f.state()
}

func (f *beforeFixture) theirs(ref string) string {
	out, _, _ := gitcmd.NewCommand("rev-parse", "--verify", "--quiet").AddDynamicArguments(ref).WithDir(f.host).RunStdString(f.ctx)
	return strings.TrimSpace(out)
}

// answer ends a run with the agent's ok and reason, and its notification arrives.
func (f *beforeFixture) answer(runID int64, ok, reason string) {
	f.answers[runID] = [2]string{ok, reason}
	status := actions_model.StatusSuccess
	if ok != "true" {
		status = actions_model.StatusFailure
	}
	beforeRunEnded(f.ctx, &actions_model.ActionRun{ID: runID, RepoID: f.repo.ID, WorkflowID: anorak_model.BeforePublishingWorkflow, Status: status})
}

// runOf is the run deciding the attempt.
func (f *beforeFixture) runOf(a api.PublishAttempt) int64 {
	f.t.Helper()
	id, err := strconv.ParseInt(path.Base(a.RunURL), 10, 64)
	require.NoError(f.t, err, a.RunURL)
	return id
}

func attemptOf(t *testing.T, s *api.PublishState, ref string) api.PublishAttempt {
	t.Helper()
	for _, a := range s.Attempts {
		if a.Ref == ref {
			return a
		}
	}
	require.Failf(t, "no attempt", "%s in %+v", ref, s.Attempts)
	return api.PublishAttempt{}
}

const beforeMaster = "refs/heads/master"

var beforeChoice = &api.PublishBeforePushOption{Kind: "agent", Engine: "claude", Model: "opus", Effort: "high", Prompt: "Say no to a TODO. Not ${{ secrets.X }}: \"quoted\"\nand a second line"}

// TestPublishBeforePush: one agent before each push (rule 18). The first push waits for its yes; a push landing while
// it runs is checked next, never skipped; a no holds that commit with the reason; Push anyway and Skip this time let
// one attempt's commit go; a lost engine sign-in or admin access holds until another admin runs it as them; a new
// choice, a race with it, the sweep, manual mode and Stop publishing.
func TestPublishBeforePush(t *testing.T) {
	f := newBeforeFixture(t)
	ctx, repo, admin := f.ctx, f.repo, f.admin
	attempt := func(s *api.PublishState) api.PublishAttempt { t.Helper(); return attemptOf(t, s, beforeMaster) }
	master := f.git("rev-parse", beforeMaster)

	// a choice the admin's engines don't offer, or an empty prompt, is refused
	_, err := Publish(ctx, admin, repo, api.PublishOption{Owner: "tj", Name: "app", BeforePush: &api.PublishBeforePushOption{Kind: "agent", Engine: "codex", Prompt: "p"}})
	assertAgentErr(t, err, "invalid")
	_, err = Publish(ctx, admin, repo, api.PublishOption{Owner: "tj", Name: "app", BeforePush: &api.PublishBeforePushOption{Kind: "agent", Engine: "claude", Prompt: " "}})
	assertAgentErr(t, err, "invalid")

	// the first push waits for the agent; a push landing meanwhile starts nothing and sends nothing
	s, err := Publish(ctx, admin, repo, api.PublishOption{Owner: "tj", Name: "app", BeforePush: beforeChoice})
	require.NoError(t, err)
	assert.Equal(t, api.PublishBeforePush{Kind: "agent", Engine: "claude", Model: "opus", Effort: "high", Prompt: beforeChoice.Prompt, Mode: "check", RunsAs: "user2"}, *s.BeforePush)
	a := attempt(f.run())
	assert.Equal(t, []any{master, "running", int64(9001)}, []any{a.Commit, a.State, f.runOf(a)})
	require.Len(t, f.runs, 1)
	assert.Equal(t, beforeRun{"user2", beforeMaster, master}, f.runs[0])
	assert.Empty(t, f.theirs(beforeMaster))
	second := f.setMaster()
	f.run()
	assert.Len(t, f.runs, 1)
	assert.Empty(t, f.theirs(beforeMaster))

	// yes sends what it checked and the tags it covered, then the newer commit gets its own attempt by itself
	f.answer(9001, "true", "")
	a = attempt(f.run())
	assert.Equal(t, master, f.theirs(beforeMaster))
	assert.Equal(t, master, f.theirs("refs/tags/v1.1"))
	assert.Equal(t, []any{second, "running", 1}, []any{a.Commit, a.State, a.CommitCount})
	require.Len(t, f.runs, 2)

	// no holds that commit with the agent's reason; a stale attempt key is refused; Push anyway sends that commit only
	f.answer(9002, "false", "The settings page still has a TODO.")
	a = attempt(f.run())
	assert.Equal(t, []any{"held", "said_no", "The settings page still has a TODO."}, []any{a.State, a.Reason, a.Message})
	shown, err := anorak_model.PublishAttemptsShown(ctx, repo.ID) // the header's On GitHub button
	require.NoError(t, err)
	assert.Equal(t, "held", shown)
	assert.Equal(t, master, f.theirs(beforeMaster))
	_, err = PushAnyway(ctx, admin, repo, api.PublishAttemptOption{Ref: a.Ref, Attempt: "stale"})
	assertAgentErr(t, err, "stale")
	_, err = SkipAttempt(ctx, admin, repo, api.PublishAttemptOption{Ref: a.Ref, Attempt: a.Attempt})
	assertAgentErr(t, err, "not_running")
	_, err = PushAnyway(ctx, admin, repo, api.PublishAttemptOption{Ref: a.Ref, Attempt: a.Attempt})
	require.NoError(t, err)
	a = attempt(f.run())
	assert.Equal(t, second, f.theirs(beforeMaster))
	assert.Equal(t, []any{"passed", "pushed_anyway", "user2"}, []any{a.State, a.Decision, a.DecidedBy})
	_, err = PushAnyway(ctx, admin, repo, api.PublishAttemptOption{Ref: a.Ref, Attempt: a.Attempt})
	assertAgentErr(t, err, "not_held")

	// Skip this time lets the running attempt's commit go, and only it: the next commit is checked again
	third := f.setMaster()
	a = attempt(f.run())
	require.Len(t, f.runs, 3)
	shown, err = anorak_model.PublishAttemptsShown(ctx, repo.ID)
	require.NoError(t, err)
	assert.Equal(t, "getting_ready", shown)
	_, err = SkipAttempt(ctx, admin, repo, api.PublishAttemptOption{Ref: a.Ref, Attempt: a.Attempt})
	require.NoError(t, err)
	f.answer(9003, "false", "too late: the skip came first")
	assert.Equal(t, "skipped", attempt(f.run()).Decision)
	assert.Equal(t, third, f.theirs(beforeMaster))
	f.setMaster()
	assert.Equal(t, "running", attempt(f.run()).State)
	require.Len(t, f.runs, 4)

	// the same choice again changes nothing and needs nothing of the saver's, also from another admin; a new one stops
	// the running attempt and checks the commit again, but never one the pusher started under it meanwhile
	f.runsAsErr = &NodeRunAsError{Message: "not signed in"}
	s, err = SetBeforePush(ctx, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1}), repo, *beforeChoice)
	f.runsAsErr = nil
	require.NoError(t, err)
	assert.Equal(t, "user2", s.BeforePush.RunsAs)
	assert.Equal(t, int64(9004), f.runOf(attempt(f.state())))
	row, _, err := anorak_model.GetPublish(ctx, repo.ID)
	require.NoError(t, err)
	seq := row.BeforeSeq + 1 // as if a second save came in, with an earlier one's cleanup still to come
	_, err = db.GetEngine(ctx).Where("repo_id = ?", repo.ID).Cols("before_seq").Update(&anorak_model.Publish{BeforeSeq: seq})
	require.NoError(t, err)
	_, err = db.GetEngine(ctx).Where("repo_id = ?", repo.ID).Cols("seq").Update(&anorak_model.PublishAttempt{Seq: seq})
	require.NoError(t, err)
	require.NoError(t, dropAttempts(ctx, repo.ID, false, seq))
	require.NoError(t, dropAttempts(ctx, repo.ID, false, seq-1))
	assert.Equal(t, []any{int64(9004), "running"}, []any{f.runOf(attempt(f.state())), attempt(f.state()).State})
	_, err = SetBeforePush(ctx, admin, repo, api.PublishBeforePushOption{Kind: "agent", Engine: "claude", Prompt: "Only check the docs."})
	require.NoError(t, err)
	assert.Equal(t, int64(9005), f.runOf(attempt(f.run())))

	// a choice saved while a run starts: that run is never attached, and the commit is checked under the new choice
	f.answer(9005, "true", "")
	f.onStart = func() {
		_, err := SetBeforePush(ctx, admin, repo, api.PublishBeforePushOption{Kind: "agent", Engine: "claude", Prompt: "Check the changelog."})
		assert.NoError(t, err)
	}
	f.setMaster()
	a = attempt(f.run())
	require.Len(t, f.runs, 7)
	assert.Equal(t, []any{int64(9007), "running"}, []any{f.runOf(a), a.State}, "the raced run 9006 isn't the attempt's")

	// the person it runs as loses the engine sign-in, then admin access: held with the reason, and another admin runs
	// it as them
	f.runsAsErr = &NodeRunAsError{Message: "user2 isn't signed in to claude on the agent host"}
	f.answer(9007, "true", "")
	f.setMaster()
	a = attempt(f.run())
	assert.Equal(t, []any{"held", "runs_as", "user2 isn't signed in to claude on the agent host"}, []any{a.State, a.Reason, a.Message})
	f.runsAsErr = nil
	siteAdmin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	s, err = TakeOverBeforePush(ctx, siteAdmin, repo)
	require.NoError(t, err)
	assert.Equal(t, "user1", s.BeforePush.RunsAs)
	a = attempt(f.run())
	require.Len(t, f.runs, 8)
	assert.Equal(t, []any{"user1", "running"}, []any{f.runs[7].runAs, a.State})
	f.answer(9008, "true", "")
	_, err = db.GetEngine(ctx).Where("repo_id = ?", repo.ID).Cols("before_run_as").Update(&anorak_model.Publish{BeforeRunAs: 4}) // user4 isn't an admin of repo1
	require.NoError(t, err)
	fourth := f.setMaster()
	a = attempt(f.run())
	assert.Equal(t, []any{"held", "runs_as"}, []any{a.State, a.Reason})
	assert.Contains(t, a.Message, "isn't an admin of this repository")
	_, err = TakeOverBeforePush(ctx, admin, repo)
	require.NoError(t, err)
	a = attempt(f.run())
	assert.Equal(t, []any{"user2", fourth, "running"}, []any{f.runs[len(f.runs)-1].runAs, a.Commit, a.State})

	// the sweep picks up a run that is gone, one whose end a restart missed, and one past its deadline
	require.NoError(t, sweepAttempts(ctx))
	a = attempt(f.state())
	assert.Equal(t, []any{"held", "run_failed", "The agent's run is gone: it was deleted"}, []any{a.State, a.Reason, a.Message})
	_, err = CheckAgain(ctx, admin, repo, api.PublishAttemptOption{Ref: a.Ref, Attempt: a.Attempt})
	require.NoError(t, err)
	a = attempt(f.run())
	assert.Equal(t, []any{fourth, "running"}, []any{a.Commit, a.State})
	done := &actions_model.ActionRun{
		Title: "before", RepoID: repo.ID, OwnerID: repo.OwnerID, WorkflowID: anorak_model.BeforePublishingWorkflow, Index: 99001,
		TriggerUserID: admin.ID, Ref: beforeMaster, CommitSHA: fourth, Event: beforeEvent, TriggerEvent: string(beforeEvent), Status: actions_model.StatusSuccess,
	}
	require.NoError(t, db.Insert(ctx, done))
	f.answers[done.ID] = [2]string{"true", ""}
	_, err = db.GetEngine(ctx).Where("repo_id = ?", repo.ID).Cols("action_run_id").Update(&anorak_model.PublishAttempt{ActionRunID: done.ID})
	require.NoError(t, err)
	require.NoError(t, sweepAttempts(ctx))
	assert.Equal(t, "passed", attempt(f.state()).State)
	assert.Equal(t, fourth, attempt(f.run()).Commit)
	assert.Equal(t, fourth, f.theirs(beforeMaster))
	f.setMaster()
	f.run()
	_, err = db.GetEngine(ctx).Where("repo_id = ?", repo.ID).Cols("state", "action_run_id", "deadline").Update(&anorak_model.PublishAttempt{State: attemptStarting, Deadline: timeutil.TimeStampNow() - 1})
	require.NoError(t, err)
	require.NoError(t, sweepAttempts(ctx))
	assert.Equal(t, "The agent didn't finish in time", attempt(f.state()).Message)

	// only when I press Push now: a yes sends what it approved and nothing newer, and starts nothing by itself
	_, err = ChangePublish(ctx, admin, repo, PublishSyncManual, nil)
	require.NoError(t, err)
	pressed := f.setMaster()
	f.run()
	_, err = PushNow(ctx, admin, repo, false)
	require.NoError(t, err)
	a = attempt(f.run())
	assert.Equal(t, []any{pressed, "running"}, []any{a.Commit, a.State})
	runs := len(f.runs)
	f.setMaster()
	f.answer(f.runOf(a), "true", "")
	assert.Equal(t, "passed", attempt(f.run()).State)
	assert.Equal(t, pressed, f.theirs(beforeMaster))
	assert.Len(t, f.runs, runs)
	// there, Check again and Run it as me still start the attempt they name
	_, err = PushNow(ctx, admin, repo, false)
	require.NoError(t, err)
	a = attempt(f.run())
	f.answer(f.runOf(a), "false", "A TODO is left.")
	a = attempt(f.run())
	require.Equal(t, "held", a.State)
	_, err = CheckAgain(ctx, admin, repo, api.PublishAttemptOption{Ref: a.Ref, Attempt: a.Attempt})
	require.NoError(t, err)
	a = attempt(f.run())
	assert.Equal(t, []any{"running", runs + 2}, []any{a.State, len(f.runs)})
	f.runsAsErr = &NodeRunAsError{Message: "user2 isn't signed in to claude on the agent host"}
	f.answer(f.runOf(a), "true", "")
	f.setMaster()
	_, err = PushNow(ctx, admin, repo, false)
	require.NoError(t, err)
	a = attempt(f.run())
	require.Equal(t, []any{"held", "runs_as"}, []any{a.State, a.Reason})
	f.runsAsErr = nil
	_, err = TakeOverBeforePush(ctx, siteAdmin, repo)
	require.NoError(t, err)
	a = attempt(f.run())
	assert.Equal(t, []any{"running", "user1"}, []any{a.State, f.runs[len(f.runs)-1].runAs})

	// Stop publishing drops the attempts with the row
	require.NoError(t, StopPublishing(ctx, admin, repo))
	attempts, err := anorak_model.ListPublishAttempts(ctx, repo.ID)
	require.NoError(t, err)
	assert.Empty(t, attempts)
}

// TestPublishBeforePushTags: on the first push the branch's attempt covers the tags in its history; a tag made or
// moved while it runs gets an attempt of its own, which a later branch approval never overrides.
func TestPublishBeforePushTags(t *testing.T) {
	f := newBeforeFixture(t)
	master := f.git("rev-parse", beforeMaster)
	_, err := Publish(f.ctx, f.admin, f.repo, api.PublishOption{Owner: "tj", Name: "app", BeforePush: beforeChoice})
	require.NoError(t, err)
	assert.Len(t, f.run().Attempts, 1, "v1.1 goes with master's attempt")
	f.setTag("fresh", master)
	moved := f.commit(master)
	f.setTag("v1.1", moved)
	s := f.run()
	require.Len(t, s.Attempts, 3)
	fresh, v11 := attemptOf(t, s, "refs/tags/fresh"), attemptOf(t, s, "refs/tags/v1.1")
	assert.Equal(t, []any{"running", "running", moved}, []any{fresh.State, v11.State, v11.Commit})

	// master and fresh say no; a new commit's attempt covers neither fresh nor the moved v1.1, so its yes sends master
	f.answer(f.runOf(attemptOf(t, s, beforeMaster)), "false", "not yet")
	f.answer(f.runOf(fresh), "false", "a TODO in the release")
	newer := f.setMaster()
	a := attemptOf(t, f.run(), beforeMaster)
	assert.Equal(t, newer, a.Commit)
	f.answer(f.runOf(a), "true", "")
	s = f.run()
	assert.Equal(t, newer, f.theirs(beforeMaster))
	assert.Empty(t, f.theirs("refs/tags/fresh"), "its own no holds it")
	assert.Empty(t, f.theirs("refs/tags/v1.1"), "neither where master's first attempt saw it nor unchecked where it is now")
	assert.Equal(t, "held", attemptOf(t, s, "refs/tags/fresh").State)

	// v1.1's own yes sends it where it is now
	f.answer(f.runOf(v11), "true", "")
	f.run()
	assert.Equal(t, moved, f.theirs("refs/tags/v1.1"))
	assert.Empty(t, f.theirs("refs/tags/fresh"))
}

// TestBeforeWorkflow: the agent's workflow keeps the prompt, quotes, new lines and ${{ as text, never an expression.
func TestBeforeWorkflow(t *testing.T) {
	prompt := "Branch it's \"x\": ${{ secrets.TOKEN }}\n- a list: [1]\n#not a comment"
	out, err := beforeWorkflow(&anorak_model.Publish{BeforeEngine: "claude", BeforeModel: "opus"}, prompt)
	require.NoError(t, err)
	var wf struct {
		Jobs map[string]struct {
			RunsOn string `yaml:"runs-on"`
			Steps  []struct {
				Uses string            `yaml:"uses"`
				With map[string]string `yaml:"with"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(out, &wf))
	job := wf.Jobs[beforeJobID]
	require.Len(t, job.Steps, 1)
	with := job.Steps[0].With
	assert.Equal(t, []any{"anorak", "anorak/agent@v1"}, []any{job.RunsOn, job.Steps[0].Uses})
	assert.Equal(t, "Branch it's \"x\": ${{ '${{' }} secrets.TOKEN }}\n- a list: [1]\n#not a comment", with["prompt"])
	assert.Equal(t, []string{"claude", "opus", "ok: boolean", "!outputs.ok"}, []string{with["engine"], with["model"], with["outputs"], with["fail-if"]})
	assert.NotContains(t, with, "effort")
}

// TestBeforeRunApproval: a run of the agent before each push is approved only by the person it runs as, once its
// attempt names it.
func TestBeforeRunApproval(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.PublishAttempt)))
	run := &actions_model.ActionRun{ID: 424242, RepoID: f.repo.ID, WorkflowID: anorak_model.BeforePublishingWorkflow, TriggerUserID: f.user.ID}
	hold, err := holdNodeTestApproval(f.ctx, run, f.user)
	require.NoError(t, err)
	assert.True(t, hold, "not attached to an attempt yet")
	require.NoError(t, db.Insert(f.ctx, &anorak_model.PublishAttempt{
		RepoID: f.repo.ID, RefHash: anorak_model.PublishRefHash(beforeMaster), Ref: beforeMaster,
		AttemptKey: "k", State: attemptRunning, ActionRunID: run.ID,
	}))
	hold, err = holdNodeTestApproval(f.ctx, run, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1}))
	require.NoError(t, err)
	assert.True(t, hold, "another admin")
	hold, err = holdNodeTestApproval(f.ctx, run, f.user)
	require.NoError(t, err)
	assert.False(t, hold)
}

// TestPublishBeforeCommits: with Check and add commits a branch's attempt is the agent's task, a tag's is still a
// check; a recorded landing can't be skipped; the sweep holds an attempt whose task is gone; the agent's own task
// branches are never published.
func TestPublishBeforeCommits(t *testing.T) {
	f := newBeforeFixture(t)
	ctx, repo, admin := f.ctx, f.repo, f.admin
	master := f.git("rev-parse", beforeMaster)
	type started struct{ runAs, ref, commit string }
	var tasks []started
	var texts []string
	t.Cleanup(test.MockVariableValue(&startBeforeTask, func(_ context.Context, _ *repo_model.Repository, runAs *user_model.User, _ *anorak_model.Publish, a *anorak_model.PublishAttempt, _, text string) (int64, error) {
		tasks = append(tasks, started{runAs.Name, a.Ref, a.CommitSHA})
		texts = append(texts, text)
		return int64(40 + len(tasks)), nil
	}))
	choice := *beforeChoice
	choice.Mode = BeforeModeCommits
	s, err := Publish(ctx, admin, repo, api.PublishOption{Owner: "tj", Name: "app", BeforePush: &choice})
	require.NoError(t, err)
	assert.Equal(t, BeforeModeCommits, s.BeforePush.Mode)
	a := attemptOf(t, f.run(), beforeMaster)
	assert.Equal(t, []started{{"user2", beforeMaster, master}}, tasks)
	assert.Empty(t, f.runs, "a branch's attempt is a task, not an Actions run")
	assert.Equal(t, []any{"running", int64(41), repo.Link() + "/agents/41"}, []any{a.State, a.Task, a.RunURL})
	assert.Contains(t, texts[0], "answer_push")
	assert.Contains(t, texts[0], beforeChoice.Prompt)

	// a tag is only checked
	f.setTag("fresh", f.commit(master))
	f.run()
	require.Len(t, f.runs, 1)
	assert.Equal(t, "refs/tags/fresh", f.runs[0].ref)
	assert.Len(t, tasks, 1)

	// a landing recorded is the agent's: Skip this time waits for it
	_, err = db.GetEngine(ctx).Where("repo_id = ? AND ref = ?", repo.ID, beforeMaster).Cols("landing").Update(&anorak_model.PublishAttempt{Landing: master})
	require.NoError(t, err)
	_, err = SkipAttempt(ctx, admin, repo, api.PublishAttemptOption{Ref: a.Ref, Attempt: a.Attempt})
	assertAgentErr(t, err, "not_running")

	// a start a crash kept from attaching is attached by the sweep to the task made for it
	_, err = db.GetEngine(ctx).Where("repo_id = ? AND ref = ?", repo.ID, beforeMaster).Cols("landing", "state", "task_index", "started_unix").
		Update(&anorak_model.PublishAttempt{State: attemptStarting, StartedUnix: 1})
	require.NoError(t, err)
	require.NoError(t, db.Insert(ctx, &anorak_model.AgentTask{OwnerID: admin.ID, RepoID: repo.ID, Index: 41, Phase: agent.PhaseBuild, Status: agent.StatusQueued, Branch: "task/41-x", PublishAttempt: a.Attempt}))
	require.NoError(t, sweepAttempts(ctx))
	a = attemptOf(t, f.state(), beforeMaster)
	assert.Equal(t, []any{"running", int64(41)}, []any{a.State, a.Task})

	// the sweep finds the task gone: held
	_, err = db.GetEngine(ctx).Where("repo_id = ? AND `index` = ?", repo.ID, 41).Delete(new(anorak_model.AgentTask))
	require.NoError(t, err)
	require.NoError(t, sweepAttempts(ctx))
	a = attemptOf(t, f.state(), beforeMaster)
	assert.Equal(t, []any{"held", "run_failed", "The agent's task was deleted"}, []any{a.State, a.Reason, a.Message})
	assert.Empty(t, f.theirs(beforeMaster))

	// a task branch of the agent's own is never published, also with all branches
	require.NoError(t, db.Insert(ctx, &anorak_model.AgentTask{OwnerID: admin.ID, RepoID: repo.ID, Index: 99, Phase: agent.PhaseBuild, Status: agent.StatusIdle, Branch: "anorak/publish-notes", PublishAttempt: "k9"}))
	f.git("update-ref", "refs/heads/anorak/publish-notes", master)
	t.Cleanup(func() {
		_, _, _ = gitcmd.NewCommand("update-ref", "-d", "refs/heads/anorak/publish-notes").WithDir(f.local).RunStdString(context.Background())
	})
	refs, err := localPublishRefs(ctx, repo, PublishSyncAll)
	require.NoError(t, err)
	assert.NotContains(t, refs, "refs/heads/anorak/publish-notes")
	assert.Contains(t, refs, beforeMaster)
}
