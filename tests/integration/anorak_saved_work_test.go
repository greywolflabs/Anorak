// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build anorak_saved_work_test && linux

package integration

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/runnertest"
	"gitea.dev/modules/anorak/runner/sandbox"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

func init() { sandbox.RunE2ELauncher() }

// TestAnorakSavedWork saves a person's work on the server when their repo moves off the host, end to end with the
// real server, runner and sandbox (as the current account): a heartbeat answers a save, the host drains the folder,
// freezes and sends its tasks, exports and uploads the bundle, and the next heartbeat's saved removal, naming the
// receipt, removes the folder; the mirror is saved and removed once no folder uses it. Built only with the
// anorak_saved_work_test tag, for the agent host's test helpers; the server is the one every build ships.
func TestAnorakSavedWork(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		defer test.MockVariableValue(&runner.PollEvery, 50*time.Millisecond)()
		defer test.MockVariableValue(&runner.RenewEvery, 200*time.Millisecond)()
		defer test.MockVariableValue(&setting.AnorakAgents.SavedWorkMaxSize, int64(64*1024*1024))()
		t.Cleanup(runner.SetE2ETimings(100*time.Millisecond, 100*time.Millisecond))
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, user2)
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
		removing, releaseRemoval := make(chan struct{}, 1), make(chan struct{})
		t.Cleanup(sandbox.HoldRemovalsForE2E(func(e runner.InventoryEntry) {
			if e.Kind == agent.WorkspacePlan && e.Task == 1 { // the first folder's removal waits for the test
				select {
				case removing <- struct{}{}:
				default:
				}
				<-releaseRemoval
			}
		}))
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseRemoval) }) }
		var drains, frozenDrains atomic.Int32
		t.Cleanup(sandbox.WatchMirrorDrainsForE2E(func(frozen bool) {
			drains.Add(1)
			if frozen {
				frozenDrains.Add(1)
			}
		}))
		spool := t.TempDir()
		require.NoError(t, os.Chmod(spool, 0o700)) // the runner keeps its spool to itself
		sb.KeepRecordsIn(filepath.Join(spool, "workspace-records"))
		sb.KeepSavesIn(filepath.Join(spool, "saved-work"), 0, 0)

		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
			_ = os.WriteFile(filepath.Join(s.Turn.Worktree.Dir(), "unsaved.txt"), []byte("work in progress\n"), 0o644)
			s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
		}}
		people, err := sb.People()
		require.NoError(t, err)
		_, regToken, err := anorak_service.CreateRunnerRegistrationToken(ctx, anorak_model.HostScope{Level: anorak_model.HostLevelInstance})
		require.NoError(t, err)
		cfg, err := runner.RegisterRunner(ctx, u.String(), regToken, "laptop", 1, []runner.Engine{engine}, people)
		require.NoError(t, err)
		cfg.SpoolDir = spool
		require.NoError(t, anorak_service.SetRepoAgentHost(ctx, repo, cfg.ID))
		require.NoError(t, db.Insert(ctx, &anorak_model.AgentConnection{OwnerID: user2.ID, RunnerID: cfg.ID, Engine: "claude", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
		var logged syncBuffer
		runCtx, stopRunner := context.WithCancel(ctx)
		stopped := make(chan error, 1)
		go func() { stopped <- runner.New(cfg, []runner.Engine{engine}, &logged).WithSandbox(sb).Run(runCtx) }()
		defer func() {
			release() // a held removal would keep the runner from stopping
			stopRunner()
			require.NoError(t, <-stopped)
		}()

		_, err = anorak_service.RunAgentCommand(ctx, user2, perm, repo, 0, anorak_service.AgentCommand{
			Op: anorak_service.OpCreate, Title: "Save me", BaseBranch: "master", Engine: "claude", Text: "plan it", IdempotencyKey: uuid.NewString(),
		})
		require.NoError(t, err)
		folder := filepath.Join(root, me.Username, "worktrees", "1", "plan-1")
		mirror := filepath.Join(root, me.Username, "mirrors", "1.git")
		require.Eventually(t, func() bool {
			_, err := os.Stat(filepath.Join(folder, "unsaved.txt"))
			return err == nil && len(engine.Sessions()) == 1
		}, 20*time.Second, 50*time.Millisecond, "the turn left unsaved work in its folder")
		require.DirExists(t, mirror)
		turnOver := func() bool {
			active, err := db.Exist[anorak_model.AgentLease](ctx, builder.Eq{"state": anorak_model.LeaseActive})
			require.NoError(t, err)
			return !active
		}
		require.Eventually(t, turnOver, 20*time.Second, 50*time.Millisecond, "the turn ended")

		require.NoError(t, anorak_service.SetRepoAgentHost(ctx, repo, 0)) // the repo moves off the host
		// settled is no record and no bundle left: a folder's directory goes before its removal is finished
		settled := func() bool {
			entries, err := sb.Inventory()
			require.NoError(t, err)
			left, err := os.ReadDir(filepath.Join(spool, "saved-work"))
			return len(entries) == 0 && (os.IsNotExist(err) || err == nil && len(left) == 0)
		}
		saves := func() []*anorak_model.AgentSave {
			var rows []*anorak_model.AgentSave
			require.NoError(t, db.GetEngine(ctx).Where("host_id = ?", cfg.ID).OrderBy("id").Find(&rows))
			return rows
		}
		select {
		case <-removing:
		case <-time.After(30 * time.Second):
			t.Fatalf("the folder's saved removal never began; log:\n%s", logged.String())
		}
		mirrorSave := func() *anorak_model.AgentSave {
			for _, s := range saves() {
				if s.Kind == agent.WorkspaceMirror {
					return s
				}
			}
			return nil
		}
		require.NotNil(t, mirrorSave(), "the mirror was asked for too")
		heldFrom := drains.Load()
		require.Eventually(t, func() bool { return drains.Load() >= heldFrom+3 }, 10*time.Second, 50*time.Millisecond, "the mirror's save tries to drain meanwhile")
		assert.Zero(t, frozenDrains.Load(), "and never freezes while a folder made from it is left")
		bound, err := sb.Saves()
		require.NoError(t, err)
		require.True(t, slices.ContainsFunc(bound, func(s runner.BoundSave) bool { return s.Kind == agent.WorkspaceMirror && !s.TasksFrozen }), "its tasks unfrozen on the host")
		require.Equal(t, anorak_model.SavePending, mirrorSave().State)
		require.False(t, mirrorSave().TasksFrozen)
		require.DirExists(t, folder)
		release()
		require.Eventually(t, func() bool {
			_, folderErr := os.Stat(folder)
			_, mirrorErr := os.Stat(mirror)
			return os.IsNotExist(folderErr) && os.IsNotExist(mirrorErr) && settled()
		}, 60*time.Second, 100*time.Millisecond, "the folder and the mirror go once their saves are confirmed; log:\n%s", logged.String())

		rows := saves()
		require.Len(t, rows, 2, "one save each, never a second one")
		byKind := map[agent.WorkspaceKind]*anorak_model.AgentSave{}
		for _, s := range rows {
			byKind[s.Kind] = s
			assert.Equal(t, agent.SaveMoved, s.Reason)
			assert.True(t, s.TasksFrozen)
		}
		plan := byKind[agent.WorkspacePlan]
		require.NotNil(t, plan)
		assert.Equal(t, anorak_model.SaveComplete, plan.State)
		assert.Equal(t, []int64{1}, plan.Tasks, "the frozen tasks name the task whose turn used the folder")
		require.NotNil(t, plan.Manifest)
		require.NotNil(t, plan.Manifest.Snapshot)
		assert.Equal(t, "work in progress\n", savedFile(t, plan, "unsaved.txt"), "the unsaved file is in the bundle, as untracked")
		require.NotNil(t, byKind[agent.WorkspaceMirror])
		assert.Contains(t, []anorak_model.SaveState{anorak_model.SaveComplete, anorak_model.SaveEmpty}, byKind[agent.WorkspaceMirror].State)

		entries, err := sb.Inventory()
		require.NoError(t, err)
		assert.Empty(t, entries, "no record is left")
		left, err := os.ReadDir(filepath.Join(spool, "saved-work"))
		require.NoError(t, err)
		assert.Empty(t, left, "nor a bundle in the spool")

		// a deleted repo's folder and mirror go without a save, the mirror on the record's kept word
		require.NoError(t, anorak_service.SetRepoAgentHost(ctx, repo, cfg.ID))
		_, err = anorak_service.RunAgentCommand(ctx, user2, perm, repo, 0, anorak_service.AgentCommand{
			Op: anorak_service.OpCreate, Title: "Then delete", BaseBranch: "master", Engine: "claude", Text: "plan it", IdempotencyKey: uuid.NewString(),
		})
		require.NoError(t, err)
		second := filepath.Join(root, me.Username, "worktrees", "1", "plan-2")
		require.Eventually(t, func() bool {
			_, err := os.Stat(filepath.Join(second, "unsaved.txt"))
			return err == nil && len(engine.Sessions()) == 2
		}, 20*time.Second, 50*time.Millisecond)
		require.DirExists(t, mirror)
		require.Eventually(t, turnOver, 20*time.Second, 50*time.Millisecond)
		require.NoError(t, anorak_model.DeleteAgentRowsByRepo(ctx, repo.ID)) // as the repo's deletion does
		require.Eventually(t, func() bool {
			_, folderErr := os.Stat(second)
			_, mirrorErr := os.Stat(mirror)
			return os.IsNotExist(folderErr) && os.IsNotExist(mirrorErr) && settled()
		}, 60*time.Second, 100*time.Millisecond, "log:\n%s", logged.String())
		assert.Len(t, saves(), 2, "and nothing more is saved")
		entries, err = sb.Inventory()
		require.NoError(t, err)
		assert.Empty(t, entries)
	})
}

// savedFile reads a file from the untracked part of a saved folder's snapshot, out of the bundle the server stored.
func savedFile(t *testing.T, save *anorak_model.AgentSave, name string) string {
	t.Helper()
	obj, err := storage.AnorakSavedWork.Open(save.StoragePath)
	require.NoError(t, err)
	defer obj.Close()
	dir := t.TempDir()
	bundle := filepath.Join(dir, "saved.bundle")
	f, err := os.Create(bundle)
	require.NoError(t, err)
	_, err = io.Copy(f, obj)
	require.NoError(t, errors.Join(err, f.Close()))
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", filepath.Join(dir, "repo")}, args...)...)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
		return string(out)
	}
	require.NoError(t, exec.Command("git", "init", "-q", filepath.Join(dir, "repo")).Run())
	git("fetch", "-q", bundle, "+refs/*:refs/saved/*")
	snap := save.Manifest.Snapshot
	untracked := slices.Index(snap.Roles, agent.SnapshotUntracked)
	require.GreaterOrEqual(t, untracked, 0)
	return git("show", fmt.Sprintf("%s^%d:%s", snap.Commit, untracked+1, name))
}
