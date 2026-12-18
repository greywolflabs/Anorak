// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build anorak_saved_work_test && linux

package integration

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/runnertest"
	"gitea.dev/modules/anorak/runner/sandbox"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// addedReposPush commits and pushes in the task's folder and in its added repo's, then leaves work unsaved there.
const addedReposPush = `exec 2>&1
set -ex
c() { git -c user.name=t -c user.email=t@t "$@"; }
echo home > home.txt && git add home.txt && c commit -qm home && git push -q origin "HEAD:$(git symbolic-ref --short HEAD)"
cd .anorak-repos/user2/billing
echo billing > billing.txt && git add billing.txt && c commit -qm billing && git push -q origin "HEAD:$(git symbolic-ref --short HEAD)"
echo wip > wip.txt
echo pushed`

// TestAnorakAgentAddedReposHost: a real agent host runs a build turn of a task with an added repo, whose engine commits
// and pushes in both folders, and the checkpoint records both; once the task is deleted, the host keeps the added repo's
// unsaved work in that repo's own mirror before its folder goes with the task's.
func TestAnorakAgentAddedReposHost(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		defer test.MockVariableValue(&runner.PollEvery, 50*time.Millisecond)()
		defer test.MockVariableValue(&runner.RenewEvery, 200*time.Millisecond)()
		t.Cleanup(runner.SetE2ETimings(100*time.Millisecond, 100*time.Millisecond))
		home := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		billing, err := repo_service.CreateRepository(ctx, user2, user2, repo_service.CreateRepoOptions{Name: "billing", AutoInit: true, Readme: "Default"}) // with hooks, which fixtures lack
		require.NoError(t, err)
		require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: billing.ID, Type: unit_model.TypeAgents}))
		perm, err := access_model.GetDoerRepoPermission(ctx, home, user2)
		require.NoError(t, err)

		me, err := user.Current()
		require.NoError(t, err)
		root := filepath.Join(t.TempDir(), "sandboxes")
		cfgPath := filepath.Join(t.TempDir(), "sandbox.json")
		b, err := json.Marshal(sandbox.AdminConfig{Users: map[string]string{"2": me.Username}, Root: root, Engines: map[string]string{"sh": "/bin/sh"}})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(cfgPath, b, 0o644))
		sb, restore, err := sandbox.NewCurrentUserForE2E(cfgPath)
		t.Cleanup(restore)
		require.NoError(t, err)
		spool := t.TempDir()
		require.NoError(t, os.Chmod(spool, 0o700))
		sb.KeepRecordsIn(filepath.Join(spool, "workspace-records"))
		sb.KeepSavesIn(filepath.Join(spool, "saved-work"), 0, 0)

		pushed := make(chan string, 1)
		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
			out := ""
			p, err := s.Turn.Worktree.Start(ctx, "sh", "-c", addedReposPush)
			if err == nil {
				_ = p.Stdin.Close()
				b, _ := io.ReadAll(p.Stdout)
				out = string(b)
				if err = p.Wait(); err != nil {
					out += err.Error()
				}
			} else {
				out = err.Error()
			}
			pushed <- out
			s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
		}}
		people, err := sb.People()
		require.NoError(t, err)
		_, regToken, err := anorak_service.CreateRunnerRegistrationToken(ctx, anorak_model.HostScope{Level: anorak_model.HostLevelInstance})
		require.NoError(t, err)
		cfg, err := runner.RegisterRunner(ctx, u.String(), regToken, "laptop", 1, []runner.Engine{engine}, people)
		require.NoError(t, err)
		cfg.SpoolDir = spool
		require.NoError(t, anorak_service.SetRepoAgentHost(ctx, home, cfg.ID))
		require.NoError(t, db.Insert(ctx, &anorak_model.AgentConnection{OwnerID: user2.ID, RunnerID: cfg.ID, Engine: "claude", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
		var logged syncBuffer
		runCtx, stopRunner := context.WithCancel(ctx)
		stopped := make(chan error, 1)
		go func() { stopped <- runner.New(cfg, []runner.Engine{engine}, &logged).WithSandbox(sb).Run(runCtx) }()
		defer func() {
			stopRunner()
			require.NoError(t, <-stopped)
		}()

		result, err := anorak_service.RunAgentCommand(ctx, user2, perm, home, 0, anorak_service.AgentCommand{
			Op: anorak_service.OpCreate, Title: "Add refunds", BaseBranch: "master", Engine: "claude", Text: "build it", Mode: agent.PhaseBuild,
			Repos: []anorak_service.TaskRepoPick{{Repo: "user2/billing"}}, IdempotencyKey: uuid.NewString(),
		})
		require.NoError(t, err)
		select {
		case out := <-pushed:
			require.Contains(t, out, "pushed", "log:\n%s", logged.String())
		case <-time.After(30 * time.Second):
			t.Fatalf("the turn never ran; log:\n%s", logged.String())
		}
		task, _, err := anorak_model.GetAgentTask(ctx, home.ID, result.Index)
		require.NoError(t, err)
		row, _, err := anorak_model.GetAgentTaskRepo(ctx, task.ID, billing.ID)
		require.NoError(t, err)
		gitRepo, err := git.OpenRepository(ctx, billing)
		require.NoError(t, err)
		defer gitRepo.Close()
		head, err := gitRepo.GetBranchCommitID(ctx, row.Branch)
		require.NoError(t, err)
		assert.NotEqual(t, row.BranchSHA, head, "the engine pushed to its branch in the added repo")
		require.Eventually(t, func() bool {
			row, _, err := anorak_model.GetAgentTaskRepo(ctx, task.ID, billing.ID)
			require.NoError(t, err)
			return row.CheckpointSHA == head && row.Used
		}, 20*time.Second, 50*time.Millisecond, "the checkpoint records it; log:\n%s", logged.String())

		folder := filepath.Join(root, me.Username, "worktrees", "1", strconv.FormatInt(result.Index, 10))
		require.FileExists(t, filepath.Join(folder, ".anorak-repos", "user2", "billing", "wip.txt"))
		require.Eventually(t, func() bool {
			active, err := db.Exist[anorak_model.AgentLease](ctx, builder.Eq{"state": anorak_model.LeaseActive})
			require.NoError(t, err)
			return !active
		}, 20*time.Second, 50*time.Millisecond, "the turn ended")
		require.NoError(t, anorak_service.DeleteAgentTask(ctx, user2, perm, home, result.Index, false)) // a closed task's folders wait a week for a reopen
		mirror := filepath.Join(root, me.Username, "mirrors", strconv.FormatInt(billing.ID, 10)+".git")
		require.Eventually(t, func() bool {
			_, err := os.Stat(folder)
			return os.IsNotExist(err)
		}, 60*time.Second, 100*time.Millisecond, "the task's folder goes; log:\n%s", logged.String())
		refs, err := exec.CommandContext(ctx, "git", "--git-dir="+mirror, "for-each-ref", "--format=%(refname)", "refs/anorak/saved/added/").Output()
		require.NoError(t, err)
		kept := strings.Fields(string(refs))
		require.Len(t, kept, 1, "the added repo's unsaved work is kept in its own mirror")
		wip, err := exec.CommandContext(ctx, "git", "--git-dir="+mirror, "show", kept[0]+":wip.txt").Output()
		require.NoError(t, err)
		assert.Equal(t, "wip\n", string(wip))
	})
}

// shellIn runs script with sh in the turn's task folder and answers its output.
func shellIn(ctx context.Context, s *runnertest.Session, script string) string {
	p, err := s.Turn.Worktree.Start(ctx, "sh", "-c", "exec 2>&1\n"+script)
	if err != nil {
		return err.Error()
	}
	_ = p.Stdin.Close()
	b, _ := io.ReadAll(p.Stdout)
	if err := p.Wait(); err != nil {
		return string(b) + err.Error()
	}
	return string(b)
}

const pushBilling = `cd .anorak-repos/user2/billing
echo $(date +%s%N) >> billing.txt && git add billing.txt && git -c user.name=t -c user.email=t@t commit -qm billing
git push -q origin "HEAD:$(git symbolic-ref --short HEAD)" && echo pushed || echo refused`

// TestAnorakAgentAddsRepo: the agent asks on a card to add a repo in its running turn; once the driver allows it, the
// repo's folder is made in the turn and the agent pushes there at once; once the driver removes it, the next push is
// refused.
func TestAnorakAgentAddsRepo(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		defer test.MockVariableValue(&runner.PollEvery, 50*time.Millisecond)()
		defer test.MockVariableValue(&runner.RenewEvery, 200*time.Millisecond)()
		t.Cleanup(runner.SetE2ETimings(100*time.Millisecond, 100*time.Millisecond))
		home := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		billing, err := repo_service.CreateRepository(ctx, user2, user2, repo_service.CreateRepoOptions{Name: "billing", AutoInit: true, Readme: "Default"})
		require.NoError(t, err)
		require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: billing.ID, Type: unit_model.TypeAgents}))
		perm, err := access_model.GetDoerRepoPermission(ctx, home, user2)
		require.NoError(t, err)

		me, err := user.Current()
		require.NoError(t, err)
		cfgPath := filepath.Join(t.TempDir(), "sandbox.json")
		b, err := json.Marshal(sandbox.AdminConfig{Users: map[string]string{"2": me.Username}, Root: filepath.Join(t.TempDir(), "sandboxes"), Engines: map[string]string{"sh": "/bin/sh"}})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(cfgPath, b, 0o644))
		sb, restore, err := sandbox.NewCurrentUserForE2E(cfgPath)
		t.Cleanup(restore)
		require.NoError(t, err)
		spool := t.TempDir()
		require.NoError(t, os.Chmod(spool, 0o700))
		sb.KeepRecordsIn(filepath.Join(spool, "workspace-records"))
		sb.KeepSavesIn(filepath.Join(spool, "saved-work"), 0, 0)

		asked, said, removed := make(chan string, 2), make(chan string, 4), make(chan struct{})
		input := json.Value(`{"repo":"user2/billing","why":"refunds are paid there"}`)
		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
			defer s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
			var tool *runner.Tool
			for i := range s.Turn.Tools {
				if s.Turn.Tools[i].Name == agent.ToolAddRepo {
					tool = &s.Turn.Tools[i]
				}
			}
			if tool == nil {
				said <- "no add_repo"
				return
			}
			ask := func(callID string) (bool, error) {
				return tool.Ask(ctx, callID, input, func(card runner.Asked) (string, bool, error) {
					id := uuid.Must(uuid.NewV7()).String()
					s.Event(agent.KindApprovalRequested, agent.ApprovalRequested{
						RequestID: id, CallID: callID, Tool: agent.ToolAddRepo, Summary: card.Summary,
						Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}, Pin: card.Pin, Seal: card.Seal, Edit: card.Edit,
					})
					asked <- id
					a, ok := s.WaitAnswer()
					return id, ok && a.Decision == agent.AllowOnce, nil
				})
			}
			if allowed, err := ask("c1"); err != nil || allowed {
				said <- fmt.Sprintf("denied: %v %v", allowed, err)
				return
			}
			_, err := tool.Call(ctx, input)
			said <- fmt.Sprintf("denied then called: %v", err)
			if allowed, err := ask("c2"); err != nil || !allowed {
				said <- fmt.Sprintf("allowed: %v %v", allowed, err)
				return
			}
			out, err := tool.Call(ctx, input)
			if err != nil {
				said <- "add_repo: " + err.Error()
				return
			}
			said <- out + "\n" + shellIn(ctx, s, pushBilling)
			<-removed
			last := ""
			for range 100 { // the removal reaches the host with a renewal
				if last = shellIn(ctx, s, pushBilling); strings.Contains(last, "refused") {
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			said <- last
		}}
		people, err := sb.People()
		require.NoError(t, err)
		_, regToken, err := anorak_service.CreateRunnerRegistrationToken(ctx, anorak_model.HostScope{Level: anorak_model.HostLevelInstance})
		require.NoError(t, err)
		cfg, err := runner.RegisterRunner(ctx, u.String(), regToken, "laptop", 1, []runner.Engine{engine}, people)
		require.NoError(t, err)
		cfg.SpoolDir = spool
		require.NoError(t, anorak_service.SetRepoAgentHost(ctx, home, cfg.ID))
		require.NoError(t, db.Insert(ctx, &anorak_model.AgentConnection{OwnerID: user2.ID, RunnerID: cfg.ID, Engine: "claude", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
		var logged syncBuffer
		runCtx, stopRunner := context.WithCancel(ctx)
		stopped := make(chan error, 1)
		go func() { stopped <- runner.New(cfg, []runner.Engine{engine}, &logged).WithSandbox(sb).Run(runCtx) }()
		defer func() {
			stopRunner()
			require.NoError(t, <-stopped)
		}()

		run := func(index int64, cmd anorak_service.AgentCommand) int64 {
			cmd.IdempotencyKey = uuid.NewString()
			r, err := anorak_service.RunAgentCommand(ctx, user2, perm, home, index, cmd)
			require.NoError(t, err)
			return r.Index
		}
		wait := func(ch <-chan string) string {
			select {
			case v := <-ch:
				return v
			case <-time.After(30 * time.Second):
				t.Fatalf("the engine never got there; log:\n%s", logged.String())
				return ""
			}
		}
		answer := func(index int64, requestID string, decision agent.ApprovalDecision) {
			require.Eventually(t, func() bool { // once the host's batch carrying the card is in
				_, err := anorak_service.RunAgentCommand(ctx, user2, perm, home, index, anorak_service.AgentCommand{Op: anorak_service.OpAnswer, RequestID: requestID, Decision: decision, IdempotencyKey: uuid.NewString()})
				return err == nil
			}, 10*time.Second, 50*time.Millisecond, "log:\n%s", logged.String())
		}
		index := run(0, anorak_service.AgentCommand{Op: anorak_service.OpCreate, Title: "Add refunds", BaseBranch: "master", Engine: "claude", Text: "build it", Mode: agent.PhaseBuild})
		task, _, err := anorak_model.GetAgentTask(ctx, home.ID, index)
		require.NoError(t, err)

		answer(index, wait(asked), agent.Deny)
		assert.Contains(t, wait(said), "not approved", "a denied card runs nothing")
		_, has, err := anorak_model.GetAgentTaskRepo(ctx, task.ID, billing.ID)
		require.NoError(t, err)
		assert.False(t, has, "and adds nothing")

		answer(index, wait(asked), agent.AllowOnce)
		out := wait(said)
		require.Contains(t, out, "Its folder is .anorak-repos/user2/billing", "log:\n%s", logged.String())
		require.True(t, strings.HasSuffix(strings.TrimSpace(out), "pushed"), "pushed in the same turn: %s\nlog:\n%s", out, logged.String())
		row, _, err := anorak_model.GetAgentTaskRepo(ctx, task.ID, billing.ID)
		require.NoError(t, err)
		gitRepo, err := git.OpenRepository(ctx, billing)
		require.NoError(t, err)
		defer gitRepo.Close()
		head, err := gitRepo.GetBranchCommitID(ctx, row.Branch)
		require.NoError(t, err)
		assert.NotEqual(t, row.BranchSHA, head, "the engine pushed to its branch in the added repo")

		run(index, anorak_service.AgentCommand{Op: anorak_service.OpRemoveRepo, Repo: "user2/billing"})
		close(removed)
		assert.Contains(t, wait(said), "refused", "the next push after the removal; log:\n%s", logged.String())
		after, err := gitRepo.GetBranchCommitID(ctx, row.Branch)
		require.NoError(t, err)
		assert.Equal(t, head, after)
	})
}
