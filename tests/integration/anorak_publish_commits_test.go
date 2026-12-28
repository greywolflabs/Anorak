// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/json"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakPublishCommits: with Check and add commits the agent's task adds commits that land on the branch through
// the normal push and go out together, without another attempt; a no holds; a branch that moved drops them and checks
// the new commit; protection holds and keeps the task's branch; a crash after the landing was recorded pushes that
// commit.
func TestAnorakPublishCommits(t *testing.T) {
	onGiteaRun(t, testAnorakPublishCommits) // landing and a person's push go through the hooks
}

func testAnorakPublishCommits(t *testing.T, _ *url.URL) {
	ctx := t.Context()
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentInstance)))
	t.Cleanup(func() {
		ctx := context.Background()
		require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentInstance), new(anorak_model.Publish), new(anorak_model.PublishAttempt), new(anorak_model.PublishMove), new(anorak_model.GitHostSignIn)))
		require.NoError(t, anorak_model.DeleteAgentRowsByRepo(ctx, 1))
	})
	require.NoError(t, anorak_model.SetAgentInstance(ctx, 0, 2, anorak_model.AgentPolicyWriters))
	enableAnorakAgents(t, 1)
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	conn := connectAnorakEngine(t, repo.ID, admin.ID)
	host, _, err := db.GetByID[anorak_model.AgentRunner](ctx, conn.RunnerID)
	require.NoError(t, err)
	host.Capabilities.Extensions = append(host.Capabilities.Extensions, agent.ExtensionPublishAnswer)
	_, err = db.GetEngine(ctx).ID(host.ID).Cols("capabilities").Update(host)
	require.NoError(t, err)

	dir := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		app := map[string]any{"id": 7, "name": "app", "default_branch": "master", "owner": map[string]string{"login": "tj"}, "permissions": map[string]bool{"push": true}}
		switch {
		case r.URL.Path == "/user":
			_ = json.NewEncoder(w).Encode(map[string]string{"login": "tj"})
		case r.URL.Path == "/user/repos" && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(app)
		case strings.HasPrefix(r.URL.Path, "/repositories/"), strings.HasPrefix(r.URL.Path, "/repos/"):
			_ = json.NewEncoder(w).Encode(app)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	defer anorak_service.MockGitHub(srv.URL, "file://"+dir+"/")()
	enc, err := secret.EncryptSecret(setting.SecretKey, "ghp_commits1234")
	require.NoError(t, err)
	require.NoError(t, anorak_model.SaveGitHostSignIn(ctx, &anorak_model.GitHostSignIn{UserID: admin.ID, Host: "github", Kind: "classic", TokenEnc: enc, TokenHint: "1234", Login: "tj"}))
	hostRepo := filepath.Join(dir, "tj", "app.git")
	_, _, err = gitcmd.NewCommand("init", "--bare", "--quiet").AddDynamicArguments(hostRepo).RunStdString(ctx)
	require.NoError(t, err)

	local := gitrepo.RepoLocalPath(repo)
	gitIn := func(gitDir, stdin string, args ...string) string {
		t.Helper()
		out, _, err := gitcmd.NewCommand(gitcmd.ToTrustedCmdArgs(args)...).WithDir(gitDir).WithStdinBytes([]byte(stdin)).RunStdString(ctx)
		require.NoError(t, err, args)
		return strings.TrimSpace(out)
	}
	addFile := func(parent, file string) string { // a commit on parent with one more file, without moving any ref
		file = uuid.NewString()[:8] + "-" + file // a tree never holds a name twice, which a host's fsck refuses
		blob := gitIn(local, file+"\n", "hash-object", "-w", "--stdin")
		tree := gitIn(local, gitIn(local, "", "ls-tree", parent)+"\n100644 blob "+blob+"\t"+file+"\n", "mktree")
		return gitIn(local, "", "-c", "user.name=Agent", "-c", "user.email=agent@example.com", "commit-tree", tree, "-p", parent, "-m", "add "+file)
	}
	master := func() string { return gitIn(local, "", "rev-parse", "refs/heads/master") }
	theirs := func() string {
		out, _, _ := gitcmd.NewCommand("rev-parse", "--verify", "--quiet", "refs/heads/master").WithDir(hostRepo).RunStdString(ctx)
		return strings.TrimSpace(out)
	}
	personPush := func() string { // someone's push to master, through the hooks
		t.Helper()
		c := addFile(master(), "push.txt")
		require.NoError(t, git.PushFromLocal(ctx, local, repo, git.PushOptions{LocalRefName: c, Branch: "refs/heads/master", Env: repo_module.PushingEnvironment(admin, repo)}))
		return c
	}
	attempt := func() *anorak_model.PublishAttempt {
		a := &anorak_model.PublishAttempt{}
		has, err := db.GetEngine(ctx).Where("repo_id = ? AND ref = ?", repo.ID, "refs/heads/master").Get(a)
		require.NoError(t, err)
		require.True(t, has)
		return a
	}
	// state says where an attempt and its task stand, for a wait that fails
	state := func() string {
		a := attempt()
		task, has, _ := anorak_model.GetAgentTask(ctx, repo.ID, a.TaskIndex)
		if !has {
			return fmt.Sprintf("attempt %s %s %q, no task", a.State, a.Reason, a.Message)
		}
		turn, has, _ := anorak_model.GetAgentTurn(ctx, task.TurnID)
		if !has {
			turn = &anorak_model.AgentTurn{}
		}
		row := &anorak_model.Publish{}
		_, _ = db.GetEngine(ctx).Where("repo_id = ?", repo.ID).Get(row)
		return fmt.Sprintf("publish %s %s %q wanted=%v next=%d approved_only=%v; attempt approved=%s landed=%s object=%s; ", row.State, row.Reason, row.Detail, row.PushWanted, row.NextTryUnix, row.ApprovedOnly, a.Approved, a.Landed, a.Object) + fmt.Sprintf("attempt %s %s %q landing=%s; task %d %s driver %d turn %s mode %s publish %+v", a.State, a.Reason, a.Message, a.Landing, task.Index, task.Status, task.DriverID, task.TurnID, turn.Mode, turn.Publish)
	}
	taskFor := func(commit string) *anorak_model.AgentTask { // the agent's task once the attempt on commit has it
		t.Helper()
		require.Eventually(t, func() bool {
			a := attempt()
			return a.CommitSHA == commit && a.State == "running" && a.TaskIndex != 0
		}, 10*time.Second, 20*time.Millisecond, "%s", stateNow{state})
		task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, attempt().TaskIndex)
		require.NoError(t, err)
		require.True(t, has)
		return task
	}
	// answer runs the task's Work turn: its branch moves to move, and it ends with the agent's answer
	answer := func(task *anorak_model.AgentTask, move string, ok bool, reason string) {
		t.Helper()
		lease, gen, _, err := anorak_service.GrantLease(ctx, repo, task.Index, conn.RunnerID, conn.ID)
		require.NoError(t, err)
		task, _, err = anorak_model.GetAgentTask(ctx, repo.ID, task.Index) // the turn the lease is for
		require.NoError(t, err)
		if move != "" {
			gitIn(local, "", "update-ref", "refs/heads/"+task.Branch, move)
		}
		data, err := json.Marshal(agent.TurnCompleted{Publish: &agent.PublishAnswer{OK: ok, Reason: reason}})
		require.NoError(t, err)
		acks, err := anorak_service.IngestRunnerBatch(ctx, repo, task.Index, conn.RunnerID, lease, gen, []anorak_service.RunnerEvent{
			{ID: uuid.Must(uuid.NewV7()).String(), Kind: agent.KindTurnCompleted, Turn: task.TurnID, Data: json.Value(data)},
		})
		require.NoError(t, err)
		require.Len(t, acks, 1)
	}
	publishTasks := func() int64 {
		n, err := db.GetEngine(ctx).Where("repo_id = ? AND publish_attempt <> ''", repo.ID).Count(new(anorak_model.AgentTask))
		require.NoError(t, err)
		return n
	}

	start := master()
	_, err = anorak_service.Publish(ctx, admin, repo, api.PublishOption{Owner: "tj", Name: "app", BeforePush: &api.PublishBeforePushOption{
		Kind: "agent", Engine: "claude", Prompt: "Add release notes for what goes out.", Mode: "commits",
	}})
	require.NoError(t, err)

	{ // Landed: the notes land on master here and go out together, and the landing starts no other attempt
		task := taskFor(start)
		assert.Equal(t, admin.ID, task.DriverID)
		assert.Equal(t, start, task.BranchSHA)
		notes := addFile(start, "NOTES.md")
		answer(task, notes, true, "Release notes added.")
		require.Eventually(t, func() bool { return theirs() == notes }, 10*time.Second, 20*time.Millisecond, "%s", stateNow{state})
		assert.Equal(t, notes, master())
		a := attempt()
		assert.Equal(t, []string{"passed", notes, notes}, []string{a.State, a.Landed, a.Approved})
		assert.Equal(t, int64(1), publishTasks())
		assert.Equal(t, task.Branch, gitIn(local, "", "for-each-ref", "--format=%(refname:lstrip=2)", "refs/heads/"+task.Branch), "the task's branch stays, as any task's")
	}
	{ // SaidNo: held with the reason, nothing lands
		c := personPush()
		task := taskFor(c)
		answer(task, addFile(c, "NOTES.md"), false, "The changelog isn't ready.")
		require.Eventually(t, func() bool { return attempt().State == "held" }, 10*time.Second, 20*time.Millisecond, "%s", stateNow{state})
		a := attempt()
		assert.Equal(t, []string{"said_no", "The changelog isn't ready."}, []string{a.Reason, a.Message})
		assert.Equal(t, c, master())
		assert.NotEqual(t, c, theirs())
	}
	{ // Moved: a push while the agent works drops its commits and checks the new commit
		c := personPush()
		task := taskFor(c)
		notes := addFile(c, "NOTES.md")
		moved := personPush()
		answer(task, notes, true, "Notes added.")
		next := taskFor(moved)
		assert.NotEqual(t, task.Index, next.Index)
		assert.Equal(t, moved, master())

		// Protected: held with the reason, its branch kept
		rule := &git_model.ProtectedBranch{RepoID: repo.ID, RuleName: "master"}
		require.NoError(t, git_model.UpdateProtectBranch(ctx, repo, rule, git_model.WhitelistOptions{}))
		notes = addFile(moved, "NOTES.md")
		answer(next, notes, true, "Notes added.")
		require.Eventually(t, func() bool { return attempt().State == "held" }, 10*time.Second, 20*time.Millisecond, "%s", stateNow{state})
		require.NoError(t, git_model.DeleteProtectedBranch(ctx, repo, rule.ID))
		assert.Equal(t, "protected", attempt().Reason)
		assert.Equal(t, moved, master())
		assert.Equal(t, notes, gitIn(local, "", "rev-parse", "refs/heads/"+next.Branch))
	}
	{ // CrashBeforeThePush: the recorded commit is the one that lands, once
		c := personPush()
		task := taskFor(c)
		resume := anorak_service.PausePublishLanding()
		notes := addFile(c, "NOTES.md")
		answer(task, notes, true, "Notes added.")
		restore := anorak_service.MockLanding(func(context.Context) error { return errors.New("crash") }, nil)
		require.Error(t, anorak_service.LandPublishTask(ctx, repo, task.Index))
		restore()
		assert.Equal(t, notes, attempt().Landing)
		assert.Equal(t, c, master())
		gitIn(local, "", "update-ref", "refs/heads/"+task.Branch, addFile(notes, "LATER.md")) // never the tip now
		require.NoError(t, anorak_service.LandPublishTask(ctx, repo, task.Index))
		resume()
		assert.Equal(t, notes, master())
		require.Eventually(t, func() bool { return theirs() == notes }, 10*time.Second, 20*time.Millisecond, "%s", stateNow{state})
	}
}

// stateNow formats as its func's answer when a failed wait prints it.
type stateNow struct{ f func() string }

func (s stateNow) String() string { return s.f() }
