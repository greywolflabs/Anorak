// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// addFixture is a chat of a project, idle after a Work turn, its branch holding one file the project lacks. No hook runs
// in a unit test, so push stands in for git's and the hooks'.
type addFixture struct {
	*queueFixture
	pushes int
	push   func(op *anorak_model.ProjectOp, tmp git.RepositoryFacade) projectPush // nil: every push lands
	step   map[string]func()
}

// lostLocker is a lock that lapsed under everyone: nobody waits.
type lostLocker struct{}

func (lostLocker) Lock(context.Context, string) (globallock.ReleaseFunc, error) {
	return func() {}, nil
}

func (lostLocker) TryLock(context.Context, string) (bool, globallock.ReleaseFunc, error) {
	return true, func() {}, nil
}

func newAddFixture(t *testing.T) *addFixture {
	base := newAgentsFixture(t)
	require.NoError(t, anorak_model.MarkProject(base.ctx, base.repo, "Home lab plans"))
	master := headOf(base.ctx, t, base.repo, "master")
	index, err := base.createBuilding("Add dark mode")
	require.NoError(t, err)
	setBranch(t, base, base.task(index).Branch, master) // its push needs the hooks of a built binary
	f := &addFixture{queueFixture: &queueFixture{base, index}, step: map[string]func(){}}
	f.end(agent.TurnCompleted{})
	f.setRef(f.task(index).Branch, commitFiles(f.ctx, t, f.repo, master, map[string]string{"plan.md": "a plan\n"}))
	f.mockPushes(master)
	return f
}

// mockPushes stands in for git's and the hooks' pushes, and puts the main branch back at master after the test.
func (f *addFixture) mockPushes(master string) {
	t := f.t
	t.Cleanup(func() {
		require.NoError(t, gitcmd.NewCommand("update-ref", "refs/heads/master").AddDynamicArguments(master).WithRepo(f.repo).Run(context.WithoutCancel(f.ctx)))
	})
	t.Cleanup(test.MockVariableValue(&projectOpStep, func(step string) {
		if do := f.step[step]; do != nil {
			delete(f.step, step)
			do()
		}
	}))
	t.Cleanup(test.MockVariableValue(&pushProjectOp, func(_ context.Context, tmp git.RepositoryFacade, _ *repo_model.Repository, _ *user_model.User, op *anorak_model.ProjectOp) projectPush {
		f.pushes++
		if f.push != nil {
			return f.push(op, tmp)
		}
		return f.land(op, tmp)
	}))
}

// land is a push as git and the hooks make it: the fence, the ref's own compare-and-swap, the post-receive hook.
func (f *addFixture) land(op *anorak_model.ProjectOp, tmp git.RepositoryFacade) projectPush {
	f.t.Helper()
	if refused := f.fence(op); refused != "" {
		return projectPush{refused: true, words: refused}
	}
	if fenced := f.step["fenced"]; fenced != nil {
		delete(f.step, "fenced")
		fenced()
	}
	if headOf(f.ctx, f.t, f.repo, "master") != op.Parent {
		return projectPush{moved: true}
	}
	f.updateMain(op, tmp)
	require.NoError(f.t, ProjectOpLanded(f.ctx, f.repo, op.OpID, []string{op.Commit}))
	return projectPush{}
}

func (f *addFixture) fence(op *anorak_model.ProjectOp) string {
	f.t.Helper()
	refused, err := LandProjectOp(f.ctx, f.user, f.perm, f.repo, op.OpID, []git.RefName{git.RefName(op.Ref)}, []string{op.Parent}, []string{op.Commit})
	require.NoError(f.t, err)
	return refused
}

func (f *addFixture) updateMain(op *anorak_model.ProjectOp, tmp git.RepositoryFacade) {
	f.t.Helper()
	require.NoError(f.t, gitcmd.NewCommand("push", "--receive-pack=git -c core.hooksPath=/dev/null receive-pack").AddDashesAndList(gitrepo.RepoLocalPath(f.repo), op.Commit+":"+op.Ref).WithRepo(tmp).Run(f.ctx))
}

func (f *addFixture) setRef(branch, commit string) {
	f.t.Helper()
	require.NoError(f.t, gitcmd.NewCommand("update-ref").AddDynamicArguments(git.BranchPrefix+branch, commit).WithRepo(f.repo).Run(f.ctx))
}

// main is the main branch's head.
func (f *addFixture) main() string { return headOf(f.ctx, f.t, f.repo, "master") }

func (f *addFixture) head() string { return headOf(f.ctx, f.t, f.repo, f.task(f.index).Branch) }

func (f *addFixture) add(key string) (*AgentCommandResult, error) {
	return AddToProject(f.ctx, f.user, f.perm, f.repo, f.index, ProjectAdd{Head: f.head(), IdempotencyKey: key})
}

// crash is an Add whose process dies at the step, leaving what it wrote.
func (f *addFixture) crash(key, step string) {
	f.t.Helper()
	f.step[step] = func() { panic("crash") }
	assert.PanicsWithValue(f.t, "crash", func() { _, _ = f.add(key) })
}

// later makes every row and claim old enough for whoever comes next.
func (f *addFixture) later() {
	f.t.Helper()
	past := time.Now().Add(-2 * time.Minute).UnixMilli()
	_, err := db.GetEngine(f.ctx).Table(new(anorak_model.ProjectOp)).Where("1 = 1").Update(map[string]any{"updated_at": past})
	require.NoError(f.t, err)
	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentReceipt)).Where("1 = 1").Update(map[string]any{"claimed_at": past})
	require.NoError(f.t, err)
}

// journaled is the chat's x.project.added events and its last event's kind.
func (f *addFixture) journaled() (added []string, last agent.Kind) {
	f.t.Helper()
	task := f.task(f.index)
	events, _, err := listAgentEventsUntil(f.ctx, f.resolved(), task, 0, task.HeadSeq, 0)
	require.NoError(f.t, err)
	for _, e := range events {
		if e.Kind == agent.KindProjectAdded {
			added = append(added, e.ID)
			assert.Equal(f.t, agent.Actor{Type: agent.ActorUser, UserID: f.user.ID}, e.Actor)
		}
		last = e.Kind
	}
	return added, last
}

// write is another write for the chat, by its driver or for a takeover user 4.
func (f *addFixture) write(op string) error {
	task := f.task(f.index)
	cmd := AgentCommand{Op: op, IdempotencyKey: newAgentID(), AfterSeq: task.HeadSeq}
	who, perm := f.user, f.perm
	switch op {
	case OpMessage:
		cmd.Text, cmd.Mode = "one more thing", agent.PhaseBuild
	case OpRename:
		cmd.Title = "Dark mode, " + newAgentID()[:8]
	case OpTakeover:
		cmd.AfterSeq, cmd.DriverID = 0, task.DriverID
		who = unittest.AssertExistsAndLoadBean(f.t, &user_model.User{ID: 4})
		var err error
		if perm, err = access_model.GetDoerRepoPermission(f.ctx, f.repo, who); err != nil {
			return err
		}
	}
	repo := *f.repo
	_, err := RunAgentCommand(f.ctx, who, perm, &repo, f.index, cmd)
	return err
}

func (f *addFixture) collaborator() {
	connectUser(f.t, f.agentsFixture, 4)
	setAllowAll(f.ctx, f.t, 4, true)
	require.NoError(f.t, db.Insert(f.ctx, &repo_model.Collaboration{RepoID: f.repo.ID, UserID: 4, Mode: 2}))
	require.NoError(f.t, access_model.RecalculateUserAccess(f.ctx, f.repo, 4))
}

// TestAddToProject: one Add brings the branch in as one merge commit of the driver's and writes it down once, whoever
// asks again; work after it is not in the project until the next.
func TestAddToProject(t *testing.T) {
	f := newAddFixture(t)
	project := func() any {
		t.Helper()
		g, err := AgentTaskGit(f.ctx, f.user, f.perm, f.repo, f.task(f.index))
		require.NoError(t, err)
		require.NotNil(t, g.Project)
		return []any{g.Project.State, g.Project.Files, g.Project.Blocker, g.Project.Head == f.head(), g.Project.Added != nil}
	}
	assert.Equal(t, []any{"not_added", 1, "", true, false}, project())
	was := f.main()
	r, err := f.add("one")
	require.NoError(t, err)
	assert.Equal(t, f.main(), r.Add.Commit)
	assert.Equal(t, agent.ProjectFiles{Added: 1}, r.Add.Files)
	parents, _, err := gitcmd.NewCommand("log", "-1", "--format=%P", "master").WithRepo(f.repo).RunStdString(f.ctx)
	require.NoError(t, err)
	assert.Equal(t, was+" "+f.head(), strings.TrimSpace(parents), "a merge commit, though the branch could fast-forward")
	assert.Equal(t, []any{"added", 0, "", true, true}, project())
	added, _ := f.journaled()
	assert.Len(t, added, 1)
	assert.Equal(t, agent.StatusIdle, f.task(f.index).Status)

	again, err := f.add("one")
	require.NoError(t, err)
	assert.True(t, again.Replayed)
	assert.Equal(t, r.Add.Commit, again.Add.Commit)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentReceipt)))
	again, err = f.add("one")
	require.NoError(t, err, "found in the journal once its receipt is gone")
	assert.Equal(t, r.Add.Commit, again.Add.Commit)
	assert.Equal(t, 1, f.pushes)
	_, err = f.add("two")
	assertAgentErr(t, err, "nothing_to_add")

	f.setRef(f.task(f.index).Branch, commitFiles(f.ctx, t, f.repo, f.head(), map[string]string{"plan.md": "a better plan\n"}))
	assert.Equal(t, []any{"not_added", 1, "", true, true}, project())
	r, err = f.add("two")
	require.NoError(t, err, "a refused Add leaves its key free")
	assert.Equal(t, agent.ProjectFiles{Changed: 1}, r.Add.Files)
	added, _ = f.journaled()
	assert.Len(t, added, 2)
}

// TestProjectGitSameWork: a project that got the same work another way has nothing to add, on any git.
func TestProjectGitSameWork(t *testing.T) {
	for _, mergeTree := range []bool{true, false} {
		t.Run(fmt.Sprintf("merge-tree %t", mergeTree), func(t *testing.T) {
			f := newAddFixture(t)
			t.Cleanup(test.MockVariableValue(&git.DefaultFeatures().SupportGitMergeTree, mergeTree))
			projectFactsCache.Purge()
			f.setRef("master", commitFiles(f.ctx, t, f.repo, f.main(), map[string]string{"theirs.md": "theirs\n", "plan.md": "a plan\n"}))
			g, err := AgentTaskGit(f.ctx, f.user, f.perm, f.repo, f.task(f.index))
			require.NoError(t, err)
			assert.Equal(t, "nothing", g.Project.State)
		})
	}
}

// TestAddToProjectRefused: who may add, and when, before anything is written.
func TestAddToProjectRefused(t *testing.T) {
	f := newAddFixture(t)
	was, seq := f.main(), f.task(f.index).HeadSeq
	add := func(who *user_model.User, a ProjectAdd) string {
		t.Helper()
		perm, err := access_model.GetDoerRepoPermission(f.ctx, f.repo, who)
		require.NoError(t, err)
		a.IdempotencyKey = newAgentID()
		_, err = AddToProject(f.ctx, who, perm, f.repo, f.index, a)
		require.Error(t, err)
		return agentErrCode(err)
	}
	assert.Equal(t, "invalid", add(f.user, ProjectAdd{}))
	assert.Equal(t, "invalid", add(f.user, ProjectAdd{Head: f.head(), OnClash: "both"}))
	assert.Equal(t, "stale", add(f.user, ProjectAdd{Head: was}))
	f.collaborator()
	assert.Equal(t, "forbidden", add(unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}), ProjectAdd{Head: f.head()}), "not its driver")
	assert.Equal(t, "forbidden", add(unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1}), ProjectAdd{Head: f.head()}), "nor an admin who isn't")

	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.Project)))
	assert.Equal(t, "not_a_project", add(f.user, ProjectAdd{Head: f.head()}))
	g, err := AgentTaskGit(f.ctx, f.user, f.perm, f.repo, f.task(f.index))
	require.NoError(t, err)
	assert.Nil(t, g.Project, "a code repository's answer is as it was")
	require.NoError(t, anorak_model.MarkProject(f.ctx, f.repo, "Home lab plans"))
	assert.Equal(t, seq, f.task(f.index).HeadSeq)

	head := f.head()
	require.NoError(t, f.write(OpMessage))
	assert.Equal(t, "turn_running", add(f.user, ProjectAdd{Head: head}))
	f.must(f.index, AgentCommand{Op: OpStop})
	f.must(f.index, AgentCommand{Op: OpClose})
	assert.Equal(t, "done", add(f.user, ProjectAdd{Head: head}))
	assert.Equal(t, was, f.main())
	unittest.AssertNotExistsBean(t, new(anorak_model.ProjectOp))
}

// TestAddToProjectRaces: another write for the chat, wherever it comes and also with the lock lost, is either seen by the
// Add's checks, or keeps its push from landing, or waits until the Add is written down.
func TestAddToProjectRaces(t *testing.T) {
	refusedAs := map[string]string{OpMessage: "turn_running", OpTakeover: "forbidden", OpClose: "done"}
	for _, op := range []string{OpMessage, OpTakeover, OpClose, OpRename} {
		for _, at := range []string{"checked", "reserved", "begun", "fenced"} {
			t.Run(op+" "+at, func(t *testing.T) {
				f := newAddFixture(t)
				f.collaborator()
				defer globallock.MockLocker(lostLocker{})()
				was := f.main()
				var other error
				f.step[at] = func() { other = f.write(op) }
				_, err := f.add("one")
				added, _ := f.journaled()
				switch {
				case at == "fenced":
					assertAgentErr(t, other, "busy")
					require.NoError(t, err)
				case op == OpRename && at == "checked":
					require.NoError(t, other)
					require.NoError(t, err, "a title says nothing about the work")
				default:
					require.NoError(t, other)
					want := refusedAs[op]
					if at == "begun" {
						want = "interrupted"
					} else if op == OpRename {
						want = "busy"
					}
					assertAgentErr(t, err, want)
					assert.Equal(t, was, f.main(), "nothing reached the project")
					assert.Empty(t, added)
					unittest.AssertNotExistsBean(t, &anorak_model.ProjectOp{LiveKey: f.task(f.index).ID})
					return
				}
				assert.NotEqual(t, was, f.main())
				assert.Len(t, added, 1)
				require.NoError(t, f.write(op), "and then the other goes on")
			})
		}
	}
}

// TestAddToProjectStalledWrite: a write that read the journal before the Add began, and stalls across it, loses its
// append, and its next pass drops the Add's row.
func TestAddToProjectStalledWrite(t *testing.T) {
	f := newAddFixture(t)
	defer globallock.MockLocker(lostLocker{})()
	was, passes := f.main(), 0
	planned, resume, wrote := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	f.step["checked"] = func() {
		repo := *f.repo
		go func() {
			_, err := appendAgentTaskLocked(f.ctx, &repo, f.index, func(task *anorak_model.AgentTask) (*writePlan, error) {
				if passes++; passes == 1 {
					close(planned)
					<-resume
				}
				events, err := planCommand(f.ctx, f.user, f.perm, &repo, task, f.index, AgentCommand{Op: OpRename, Title: "Stalled"})
				return &writePlan{events: events}, err
			})
			wrote <- err
		}()
		<-planned
	}
	f.step["begun"] = func() {
		close(resume)
		require.NoError(t, <-wrote)
	}
	_, err := f.add("one")
	assertAgentErr(t, err, "interrupted")
	assert.Equal(t, 2, passes)
	assert.Equal(t, was, f.main())
}

// TestAddToProjectLockHeld: with the lock held, a write made while an Add runs comes after it.
func TestAddToProjectLockHeld(t *testing.T) {
	f := newAddFixture(t)
	sent := make(chan error, 1)
	f.step["begun"] = func() { go func() { sent <- f.write(OpRename) }() }
	_, err := f.add("one")
	require.NoError(t, err)
	require.NoError(t, <-sent)
	added, last := f.journaled()
	assert.Len(t, added, 1)
	assert.Equal(t, agent.KindTaskRenamed, last)
}

// TestAddToProjectCrash: an Add cut off anywhere either happened, and is then written down once, or didn't, and then
// never does; the same request again says which.
func TestAddToProjectCrash(t *testing.T) {
	for name, settle := range map[string]func(f *addFixture){
		"asked again":    func(f *addFixture) {},
		"another write":  func(f *addFixture) { require.NoError(f.t, f.write(OpRename)) },
		"reconciliation": func(f *addFixture) { require.NoError(f.t, ReconcileAgents(f.ctx)) },
	} {
		t.Run(name, func(t *testing.T) {
			ask := func(f *addFixture) (*AgentCommandResult, error) {
				f.later()
				settle(f)
				return f.add("one")
			}
			t.Run("before its event", func(t *testing.T) {
				f := newAddFixture(t)
				f.crash("one", "reserved")
				_, err := ask(f)
				require.NoError(t, err, "nothing of it was written, so it runs")
				added, _ := f.journaled()
				assert.Len(t, added, 1)
				assert.Equal(t, 1, f.pushes)
			})
			t.Run("before its push", func(t *testing.T) {
				f := newAddFixture(t)
				was := f.main()
				f.crash("one", "begun")
				late := unittest.AssertExistsAndLoadBean(t, new(anorak_model.ProjectOp))
				_, err := ask(f)
				assertAgentErr(t, err, "interrupted")
				assert.Equal(t, was, f.main())
				assert.Zero(t, f.pushes)
				assert.NotEmpty(t, f.fence(late), "a push arriving now is refused")
				_, err = f.add("two")
				require.NoError(t, err)
			})
			for state, push := range map[string]func(f *addFixture) func(op *anorak_model.ProjectOp, tmp git.RepositoryFacade) projectPush{
				"after its push": func(f *addFixture) func(op *anorak_model.ProjectOp, tmp git.RepositoryFacade) projectPush {
					return f.land
				},
				"between the hooks": func(f *addFixture) func(op *anorak_model.ProjectOp, tmp git.RepositoryFacade) projectPush {
					return func(op *anorak_model.ProjectOp, tmp git.RepositoryFacade) projectPush {
						assert.Empty(f.t, f.fence(op))
						f.updateMain(op, tmp)
						return projectPush{}
					}
				},
			} {
				t.Run(state, func(t *testing.T) {
					f := newAddFixture(t)
					f.push = push(f)
					f.crash("one", "pushed")
					r, err := ask(f)
					require.NoError(t, err)
					assert.Equal(t, f.main(), r.Add.Commit)
					added, _ := f.journaled()
					assert.Len(t, added, 1)
					assert.Equal(t, 1, f.pushes)
					unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentReceipt{TaskIndex: f.index, State: anorak_model.ReceiptDone})
				})
			}
		})
	}
}

// TestAddToProjectPastFence: a push that passed the fence and says nothing more keeps every write waiting a minute, and
// is then taken as lost when the main branch doesn't have it.
func TestAddToProjectPastFence(t *testing.T) {
	f := newAddFixture(t)
	was := f.main()
	f.push = func(op *anorak_model.ProjectOp, _ git.RepositoryFacade) projectPush {
		assert.Empty(t, f.fence(op))
		return projectPush{}
	}
	_, err := f.add("one")
	assertAgentErr(t, err, "busy")
	assertAgentErr(t, f.write(OpRename), "busy")
	assertAgentErr(t, DeleteAgentTask(f.ctx, f.user, f.perm, f.repo, f.index, false), "busy")
	_, err = f.add("one")
	assertAgentErr(t, err, "in_progress")
	f.later()
	_, err = f.add("one")
	assertAgentErr(t, err, "interrupted")
	assert.Equal(t, was, f.main())
	require.NoError(t, DeleteAgentTask(f.ctx, f.user, f.perm, f.repo, f.index, false))
	unittest.AssertNotExistsBean(t, new(anorak_model.ProjectOp))
}

// TestAddToProjectMainMoved: an Add the main branch moved under lands on top of the change, or says what clashes, or
// gives up after three pushes, and never drops the other change.
func TestAddToProjectMainMoved(t *testing.T) {
	for _, past := range []string{"before the fence", "after the fence"} {
		moving := func(f *addFixture, times int, files map[string]string) {
			f.push = func(op *anorak_model.ProjectOp, tmp git.RepositoryFacade) projectPush {
				if f.pushes > times {
					return f.land(op, tmp)
				}
				files["count.txt"] = strings.Repeat("moved\n", f.pushes)
				f.setRef("master", commitFiles(f.ctx, f.t, f.repo, f.main(), files))
				if past == "after the fence" {
					assert.Empty(f.t, f.fence(op))
				}
				return projectPush{moved: true}
			}
		}
		t.Run("lands on top "+past, func(t *testing.T) {
			f := newAddFixture(t)
			moving(f, 2, map[string]string{"theirs.md": "theirs\n"})
			r, err := f.add("one")
			require.NoError(t, err)
			assert.Equal(t, 3, f.pushes)
			assert.Equal(t, agent.ProjectFiles{Added: 1}, r.Add.Files)
			for _, file := range []string{"theirs.md", "plan.md", "count.txt"} {
				require.NoError(t, gitcmd.NewCommand("cat-file", "-e").AddDynamicArguments("master:"+file).WithRepo(f.repo).Run(f.ctx), file)
			}
		})
		t.Run("gives up "+past, func(t *testing.T) {
			f := newAddFixture(t)
			moving(f, 3, map[string]string{"theirs.md": "theirs\n"})
			_, err := f.add("one")
			assertAgentErr(t, err, "busy")
			assert.Equal(t, 3, f.pushes)
		})
		t.Run("clashes "+past, func(t *testing.T) {
			f := newAddFixture(t)
			moving(f, 1, map[string]string{"plan.md": "their plan\n"})
			picked := ProjectAdd{Head: f.head(), OnClash: agent.ClashChat, Base: f.main(), IdempotencyKey: "one"} // for the head before it moved
			_, err := AddToProject(f.ctx, f.user, f.perm, f.repo, f.index, picked)
			assertAgentErr(t, err, "clash")
			_, err = AddToProject(f.ctx, f.user, f.perm, f.repo, f.index, picked)
			assertAgentErr(t, err, "clash")
			ae, _ := err.(*AgentError) //nolint:errorlint // just asserted
			assert.Equal(t, map[string]any{"paths": []string{"plan.md"}, "base": f.main()}, ae.Current, "and says so again")
			assert.Equal(t, 1, f.pushes)
			added, _ := f.journaled()
			assert.Empty(t, added)
			seen := f.main()
			f.setRef("master", commitFiles(f.ctx, t, f.repo, seen, map[string]string{"plan.md": "their newer plan\n"}))
			_, err = AddToProject(f.ctx, f.user, f.perm, f.repo, f.index, ProjectAdd{Head: f.head(), OnClash: agent.ClashChat, Base: seen, IdempotencyKey: "unseen"})
			assertAgentErr(t, err, "clash")
			r, err := AddToProject(f.ctx, f.user, f.perm, f.repo, f.index, ProjectAdd{Head: f.head(), OnClash: agent.ClashChat, Base: f.main(), IdempotencyKey: "two"})
			require.NoError(t, err)
			assert.Equal(t, agent.ProjectFiles{Changed: 1}, r.Add.Files)
			assert.Equal(t, agent.ClashChat, f.task(f.index).Added.OnClash)
		})
	}
}

// TestAddToProjectHookRefused: what the hook says is the answer, and stays it.
func TestAddToProjectHookRefused(t *testing.T) {
	f := newAddFixture(t)
	f.push = func(*anorak_model.ProjectOp, git.RepositoryFacade) projectPush {
		return projectPush{refused: true, words: "Not allowed to push to protected branch master"}
	}
	for range 2 {
		_, err := f.add("one")
		assertAgentErr(t, err, "protected")
		assert.ErrorContains(t, err, "Not allowed to push to protected branch master")
	}
	assert.Equal(t, 1, f.pushes)
	f.push = func(*anorak_model.ProjectOp, git.RepositoryFacade) projectPush { return projectPush{refused: true} }
	_, err := f.add("two")
	assertAgentErr(t, err, "interrupted")
}

// TestProjectOpFence: the fence lets through the row's own push alone, by a driver who may still run agents there.
func TestProjectOpFence(t *testing.T) {
	f := newAddFixture(t)
	f.crash("one", "begun")
	op := unittest.AssertExistsAndLoadBean(t, new(anorak_model.ProjectOp))
	land := func(who *user_model.User, repo *repo_model.Repository, ref, parent, commit string) string {
		t.Helper()
		refused, err := LandProjectOp(f.ctx, who, f.perm, repo, op.OpID, []git.RefName{git.RefName(ref)}, []string{parent}, []string{commit})
		require.NoError(t, err)
		return refused
	}
	renamed := *f.repo
	renamed.DefaultBranch = "develop"
	assert.NotEmpty(t, land(unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}), f.repo, op.Ref, op.Parent, op.Commit))
	assert.NotEmpty(t, land(f.user, &renamed, op.Ref, op.Parent, op.Commit))
	assert.NotEmpty(t, land(f.user, f.repo, "refs/heads/other", op.Parent, op.Commit))
	assert.NotEmpty(t, land(f.user, f.repo, op.Ref, op.Commit, op.Commit))
	assert.NotEmpty(t, land(f.user, f.repo, op.Ref, op.Parent, op.Parent))
	require.NoError(t, anorak_model.SetAgentInstance(f.ctx, 0, 1, anorak_model.AgentPolicyOwner))
	assert.NotEmpty(t, land(f.user, f.repo, op.Ref, op.Parent, op.Commit), "the policy leaves the driver out now")
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentInstance)))
	assert.Empty(t, land(f.user, f.repo, op.Ref, op.Parent, op.Commit))
	assert.NotEmpty(t, land(f.user, f.repo, op.Ref, op.Parent, op.Commit), "once")
}

// TestAddToProjectDamaged: what landed from a task damaged since is settled without an event it can't take.
func TestAddToProjectDamaged(t *testing.T) {
	f := newAddFixture(t)
	f.crash("one", "pushed")
	task := f.task(f.index)
	task.Damaged = true
	require.NoError(t, anorak_model.UpdateAgentTaskCols(f.ctx, task, "damaged"))
	f.later()
	require.NoError(t, ReconcileAgents(f.ctx))
	assert.Equal(t, anorak_model.ProjectOpDone, unittest.AssertExistsAndLoadBean(t, new(anorak_model.ProjectOp)).State)
}

// TestAddToProjectDamagedPastFence: nor is one that passed the fence a moment ago dropped under it.
func TestAddToProjectDamagedPastFence(t *testing.T) {
	f := newAddFixture(t)
	f.push = func(op *anorak_model.ProjectOp, _ git.RepositoryFacade) projectPush {
		assert.Empty(t, f.fence(op))
		return projectPush{}
	}
	f.crash("one", "pushed")
	task := f.task(f.index)
	task.Damaged = true
	require.NoError(t, anorak_model.UpdateAgentTaskCols(f.ctx, task, "damaged"))
	op := unittest.AssertExistsAndLoadBean(t, new(anorak_model.ProjectOp))
	require.NoError(t, settleTaskProjectOp(f.ctx, f.repo, op))
	assert.Equal(t, anorak_model.ProjectOpLanding, unittest.AssertExistsAndLoadBean(t, new(anorak_model.ProjectOp)).State, "past the fence a moment ago")
	f.later()
	require.NoError(t, settleTaskProjectOp(f.ctx, f.repo, op))
	assert.Equal(t, anorak_model.ProjectOpDropped, unittest.AssertExistsAndLoadBean(t, new(anorak_model.ProjectOp)).State)
}

func TestReadProjectPush(t *testing.T) {
	line := func(what string) string { return "To /data/x.git\n!\tabc:refs/heads/main\t" + what + "\nDone\n" }
	declined := line("[remote rejected] (pre-receive hook declined)")
	said := "remote: \nremote: error:        \nremote: error: Not allowed to push to protected branch main        \nremote: error:        \nTo /data/x.git\nerror: failed to push some refs to '/data/x.git'\n"
	for name, c := range map[string]struct {
		stdout, stderr string
		want           projectPush
	}{
		"moved before":      {line("[rejected] (stale info)"), "", projectPush{moved: true}},
		"moved after":       {line("[remote rejected] (failed to update ref)"), "", projectPush{moved: true}},
		"refused":           {declined, said, projectPush{refused: true, words: "Not allowed to push to protected branch main"}},
		"the hook failed":   {declined, "remote: error:\nremote: error: Internal Server Connection Error\n", projectPush{refused: true}},
		"a hook of its own": {declined, "remote: no pushes on Fridays\n", projectPush{refused: true, words: "no pushes on Fridays"}},
		"cut off":           {"", "signal: killed", projectPush{}},
	} {
		assert.Equal(t, c.want, readProjectPush(c.stdout, c.stderr), name)
	}
}
