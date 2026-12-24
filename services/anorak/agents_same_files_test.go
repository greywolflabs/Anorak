// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sameFilesCreate() AgentCommand {
	return AgentCommand{Op: OpCreate, Title: "Write the plan", BaseBranch: "master", Engine: "claude", Model: "opus", Text: "write it", Mode: agent.PhaseBuild, WorkspaceMode: agent.WorkspaceSameFiles}
}

// sameFilesHost makes the fixture's host one that runs same-files chats, or one too old for them.
func sameFilesHost(t *testing.T, f *agentsFixture, runs bool) *anorak_model.AgentRunner {
	runner := fixtureRunner(t, f)
	runner.Capabilities.Extensions = nil
	if runs {
		runner.Capabilities.Extensions = []string{agent.ExtensionSameFiles}
	}
	_, err := db.GetEngine(f.ctx).ID(runner.ID).Cols("capabilities").Update(runner)
	require.NoError(t, err)
	return runner
}

// newSameFilesFixture is a same-files chat of a project, in its first Work turn on a host that runs same files.
func newSameFilesFixture(t *testing.T) *addFixture {
	base := newAgentsFixture(t)
	require.NoError(t, anorak_model.MarkProject(base.ctx, base.repo, "Home lab plans"))
	sameFilesHost(t, base, true)
	f := &addFixture{queueFixture: &queueFixture{base, base.must(0, sameFilesCreate()).Index}, step: map[string]func(){}}
	f.mockPushes(f.main())
	f.lease(f.index)
	return f
}

// turnSave is a host's save: a commit on the main branch's head by who, as a bundle, and its turn.completed.
type turnSave struct {
	commit, parent string
	bundle         []byte
	declared       []byte // what the headers' size and checksum are of, when not the bundle
	completed      RunnerEvent
}

// saveOf is the save a host makes of files, its commit by the driver with the trailers the server checks.
func (f *addFixture) saveOf(files map[string]string) *turnSave {
	task := f.task(f.index)
	return f.saveAs(gitAuthor(f.user), fmt.Sprintf("Write the plan\n\n%s: %d\n%s: %s\n", agent.TaskCommitTrailer, task.Index, agent.TurnSaveCommitTrailer, task.TurnID), f.main(), files)
}

func (f *addFixture) saveAs(who *agent.LeaseAuthor, message, parent string, files map[string]string) *turnSave {
	f.t.Helper()
	commit := commitAs(f.ctx, f.t, f.repo, parent, who, message, files)
	return &turnSave{commit: commit, parent: parent, bundle: f.bundleOf(commit, parent), completed: runnerEvent(agent.KindTurnCompleted, f.task(f.index).TurnID, agent.TurnCompleted{})}
}

// bundleOf is a bundle of what commit adds to parent, as a host's save sends it.
func (f *addFixture) bundleOf(commit, parent string) []byte {
	f.t.Helper()
	const ref = "refs/anorak/test-save"
	require.NoError(f.t, gitcmd.NewCommand("update-ref").AddDynamicArguments(ref, commit).WithRepo(f.repo).Run(f.ctx))
	defer func() {
		require.NoError(f.t, gitcmd.NewCommand("update-ref", "-d").AddDynamicArguments(ref).WithRepo(f.repo).Run(f.ctx))
	}()
	path := filepath.Join(f.t.TempDir(), "save.bundle")
	require.NoError(f.t, gitcmd.NewCommand("bundle", "create", "--quiet").AddDynamicArguments(path, ref, "^"+parent).WithRepo(f.repo).Run(f.ctx))
	b, err := os.ReadFile(path)
	require.NoError(f.t, err)
	return b
}

// send is the host's save call for the chat's current attempt.
func (f *addFixture) send(s *turnSave) (*agent.TurnSaveResult, error) {
	lease, has, err := anorak_model.GetAgentLease(f.ctx, f.task(f.index).ID)
	require.NoError(f.t, err)
	require.True(f.t, has)
	declared := s.bundle
	if s.declared != nil {
		declared = s.declared
	}
	sum := sha256.Sum256(declared)
	meta, err := json.Marshal(agent.TurnSaveMetadata{Commit: s.commit, Parent: s.parent})
	require.NoError(f.t, err)
	completed, err := json.Marshal(s.completed)
	require.NoError(f.t, err)
	return SaveProjectTurn(f.ctx, fixtureRunner(f.t, f.agentsFixture), lease.AttemptID, TurnSaveCall{
		Gen: lease.Gen, Size: int64(len(declared)), Checksum: hex.EncodeToString(sum[:]),
		Parts: func() ([]byte, []byte, io.Reader, error) { return meta, completed, bytes.NewReader(s.bundle), nil },
	})
}

// saved is the chat's x.project.saved events.
func (f *addFixture) saved() (commits []string) {
	f.t.Helper()
	task := f.task(f.index)
	events, _, err := listAgentEventsUntil(f.ctx, f.resolved(), task, 0, task.HeadSeq, 0)
	require.NoError(f.t, err)
	for _, e := range events {
		if e.Kind == agent.KindProjectSaved {
			var d agent.ProjectSaved
			require.NoError(f.t, json.Unmarshal(e.Data, &d))
			commits = append(commits, d.Commit)
		}
	}
	return commits
}

// TestSameFilesCreate: only a project's person's chat on its main branch works on the same files, with no reviewers or
// other repositories, and only on a host that runs it; it never has a branch.
func TestSameFilesCreate(t *testing.T) {
	f := newAgentsFixture(t)
	_, err := f.run(0, sameFilesCreate())
	assertAgentErr(t, err, "not_a_project")
	require.NoError(t, anorak_model.MarkProject(f.ctx, f.repo, "Home lab plans"))
	for name, change := range map[string]func(*AgentCommand){
		"another base branch": func(c *AgentCommand) { c.BaseBranch = "branch2" },
		"reviewers":           func(c *AgentCommand) { c.Reviewers = &[]int64{1} },
		"another repository":  func(c *AgentCommand) { c.Repos = []TaskRepoPick{{Repo: "user2/utf8"}} },
		"a mode nobody knows": func(c *AgentCommand) { c.WorkspaceMode = "elsewhere" },
	} {
		cmd := sameFilesCreate()
		change(&cmd)
		_, err := f.run(0, cmd)
		assertAgentErr(t, err, "invalid")
		assert.NotEmpty(t, name)
	}
	_, err = f.run(0, sameFilesCreate())
	assertAgentErr(t, err, "host_too_old")

	sameFilesHost(t, f, true)
	index := f.must(0, sameFilesCreate()).Index
	task := f.task(index)
	assert.Equal(t, agent.WorkspaceSameFiles, task.WorkspaceMode)
	assert.Empty(t, task.Branch)
	reviews := true
	_, err = f.run(index, AgentCommand{Op: OpSettings, Reviews: &reviews})
	assertAgentErr(t, err, "invalid")

	old := sameFilesHost(t, f, false) // the host went back to an older version before the turn started
	turn, has, err := anorak_model.GetAgentTurn(f.ctx, task.TurnID)
	require.NoError(t, err)
	require.True(t, has)
	_, reason, err := placement(f.ctx, old, f.repo, task, turn)
	require.NoError(t, err)
	assert.Equal(t, PausedHostTooOld, reason)
	sameFilesHost(t, f, true)
	attempt, _ := f.lease(index)
	assert.Equal(t, headOf(f.ctx, t, f.repo, "master"), attemptRow(t, f, attempt).BaseSHA, "it starts at the main branch's head")
	_, err = CheckAgentGitAccess(f.ctx, f.repo, f.user, attempt, true)
	assertAgentErr(t, err, "push_refused")
	_, err = CheckAgentGitAccess(f.ctx, f.repo, f.user, attempt, false)
	require.NoError(t, err, "it may fetch")
}

// TestSameFilesSave: a Work turn's save goes on the main branch as its one commit and ends the turn in the same answer;
// the host asking again gets the same answer, and the next turn starts from it.
func TestSameFilesSave(t *testing.T) {
	f := newSameFilesFixture(t)
	s := f.saveOf(map[string]string{"plan.md": "a plan\n"})
	r, err := f.send(s)
	require.NoError(t, err)
	assert.Equal(t, s.commit, r.Commit)
	assert.Equal(t, s.commit, f.main())
	task := f.task(f.index)
	assert.Equal(t, agent.StatusIdle, task.Status)
	require.NotNil(t, task.Saved)
	assert.Equal(t, []any{s.commit, s.parent, agent.ProjectFiles{Added: 1}}, []any{task.Saved.Commit, task.Saved.Parent, task.Saved.Files})
	assert.Equal(t, []string{s.commit}, f.saved())

	r, err = f.send(s)
	require.NoError(t, err, "its answer was lost")
	assert.Equal(t, s.commit, r.Commit)
	assert.Equal(t, 1, f.pushes)
	assert.Equal(t, []string{s.commit}, f.saved())

	g, err := AgentTaskGit(f.ctx, f.user, f.perm, f.repo, task)
	require.NoError(t, err)
	assert.Equal(t, "same_files", g.Blocker)
	require.Len(t, g.SameFiles.Saves, 1)
	assert.Equal(t, s.commit, g.SameFiles.Saves[0].Commit)
	assert.Equal(t, s.commit, g.Files.SHA, "its files are the project's")

	f.must(f.index, AgentCommand{Op: OpMessage, Text: "and a budget", Mode: agent.PhaseBuild, AfterSeq: f.task(f.index).HeadSeq})
	attempt, _ := f.lease(f.index)
	assert.Equal(t, s.commit, attemptRow(t, f.agentsFixture, attempt).BaseSHA)
}

// TestSameFilesSaveRefused: only one commit of the driver's naming this chat and turn, on the head, changing something,
// is a save; anything else leaves the main branch and the turn as they were.
func TestSameFilesSaveRefused(t *testing.T) {
	f := newSameFilesFixture(t)
	was := f.main()
	task := f.task(f.index)
	files := map[string]string{"plan.md": "a plan\n"}
	trailers := fmt.Sprintf("Write the plan\n\n%s: %d\n%s: %s\n", agent.TaskCommitTrailer, task.Index, agent.TurnSaveCommitTrailer, task.TurnID)
	other := &agent.LeaseAuthor{Name: "Someone Else", Email: "else@example.com"}
	twice := f.saveAs(gitAuthor(f.user), trailers, commitFiles(f.ctx, t, f.repo, was, map[string]string{"a.md": "a\n"}), files)
	twice.parent, twice.bundle = was, f.bundleOf(twice.commit, was)
	for name, s := range map[string]*turnSave{
		"another author":        f.saveAs(other, trailers, was, files),
		"another chat's":        f.saveAs(gitAuthor(f.user), fmt.Sprintf("x\n\n%s: %d\n%s: %s\n", agent.TaskCommitTrailer, task.Index+1, agent.TurnSaveCommitTrailer, task.TurnID), was, files),
		"two turns' trailers":   f.saveAs(gitAuthor(f.user), trailers+agent.TurnSaveCommitTrailer+": "+newAgentID()+"\n", was, files),
		"no trailers":           f.saveAs(gitAuthor(f.user), "Write the plan\n", was, files),
		"nothing changed":       f.saveAs(gitAuthor(f.user), trailers, was, nil),
		"two commits":           twice,
		"another turn's finish": func() *turnSave { s := f.saveOf(files); s.completed.Turn = newAgentID(); return s }(),
		"a finish that isn't one": func() *turnSave {
			s := f.saveOf(files)
			s.completed.Data = []byte(`{"close":"yes"}`)
			return s
		}(),
	} {
		_, err := f.send(s)
		assertAgentErr(t, err, "invalid")
		assert.Equal(t, was, f.main(), name)
	}
	s := f.saveOf(files)
	s.declared = s.bundle
	s.bundle = append(s.bundle[:len(s.bundle)-1:len(s.bundle)-1], s.bundle[len(s.bundle)-1]^1)
	_, err := f.send(s)
	assertAgentErr(t, err, "invalid")

	moved := commitFiles(f.ctx, t, f.repo, was, map[string]string{"budget.md": "a budget\n"})
	s = f.saveOf(files)
	f.setRef("master", moved)
	_, err = f.send(s)
	var ae *AgentError
	require.ErrorAs(t, err, &ae)
	assert.Equal(t, []any{"moved", moved}, []any{ae.Code, ae.Current["head"]})
	assert.Equal(t, 0, f.pushes, "it never pushed")

	s = f.saveOf(files)
	f.push = func(*anorak_model.ProjectOp, git.RepositoryFacade) projectPush {
		return projectPush{refused: true, words: "master is protected"}
	}
	_, err = f.send(s)
	assertAgentErr(t, err, anorak_model.ProjectOpProtected)
	f.push = nil
	s = f.saveOf(files)
	f.step["reserved"] = func() { // the main branch moves between the check and the push
		f.setRef("master", commitFiles(f.ctx, t, f.repo, moved, map[string]string{"c.md": "c\n"}))
	}
	_, err = f.send(s)
	assertAgentErr(t, err, "moved")
	assert.Empty(t, f.saved())
	assert.Equal(t, agent.StatusRunning, f.task(f.index).Status, "the turn goes on: the host saves again on top")
	unittest.AssertNotExistsBean(t, &anorak_model.ProjectOp{LiveKey: task.ID})
}

// TestSameFilesSaveFenced: a turn stopped or out of time before the push's fence saves nothing, though the host made its
// save first; a stop once the push is past the fence waits for it.
func TestSameFilesSaveFenced(t *testing.T) {
	for _, at := range []string{"reserved", "fenced"} {
		t.Run("stopped at "+at, func(t *testing.T) {
			f := newSameFilesFixture(t)
			defer globallock.MockLocker(lostLocker{})()
			was := f.main()
			s := f.saveOf(map[string]string{"plan.md": "a plan\n"})
			var stop error
			f.step[at] = func() { _, stop = f.run(f.index, AgentCommand{Op: OpStop}) }
			_, err := f.send(s)
			if at == "reserved" {
				require.NoError(t, stop)
				assertAgentErr(t, err, "fenced")
				assert.Equal(t, was, f.main())
				assert.Empty(t, f.saved())
				return
			}
			assertAgentErr(t, stop, "busy") // a stop waits for a push past the fence
			require.NoError(t, err, "past the fence the save is the project's")
			assert.Equal(t, s.commit, f.main())
			assert.Equal(t, []string{s.commit}, f.saved())
			assert.Equal(t, agent.StatusIdle, f.task(f.index).Status)
		})
	}
	t.Run("out of time", func(t *testing.T) {
		f := newSameFilesFixture(t)
		was := f.main()
		s := f.saveOf(map[string]string{"plan.md": "a plan\n"})
		f.step["reserved"] = func() {
			_, err := db.GetEngine(f.ctx).Table(new(anorak_model.AgentLease)).Where("task_id = ?", f.task(f.index).ID).Update(map[string]any{"expires_at": int64(1)})
			require.NoError(t, err)
		}
		_, err := f.send(s)
		assertAgentErr(t, err, "fenced")
		assert.Equal(t, was, f.main())
		assert.Empty(t, f.saved())
	})
}

// TestSameFilesSaveCrash: a save cut off after its push lands is written down by the chat's next write, once.
func TestSameFilesSaveCrash(t *testing.T) {
	f := newSameFilesFixture(t)
	s := f.saveOf(map[string]string{"plan.md": "a plan\n"})
	f.step["pushed"] = func() { panic("crash") }
	assert.PanicsWithValue(t, "crash", func() { _, _ = f.send(s) })
	assert.Equal(t, s.commit, f.main())
	assert.Empty(t, f.saved())
	r, err := f.send(s)
	require.NoError(t, err, "the host asks again")
	assert.Equal(t, s.commit, r.Commit)
	assert.Equal(t, []string{s.commit}, f.saved())
	assert.Equal(t, agent.StatusIdle, f.task(f.index).Status)
}

// TestSameFilesUnsaved: the host's word that a turn's work wasn't saved is kept until the next save, and only for a
// same-files Work turn.
func TestSameFilesUnsaved(t *testing.T) {
	f := newSameFilesFixture(t)
	f.ingest(runnerEvent(agent.KindProjectUnsaved, "", agent.ProjectUnsaved{Reason: agent.UnsavedClash, Paths: []string{"plan.md"}}))
	u := f.task(f.index).Unsaved
	require.NotNil(t, u)
	assert.Equal(t, []any{agent.UnsavedClash, []string{"plan.md"}}, []any{u.Reason, u.Paths})
	_, err := IngestRunnerBatch(f.ctx, f.repo, f.index, 1, f.lease2(), 1, []RunnerEvent{runnerEvent(agent.KindProjectUnsaved, f.task(f.index).TurnID, agent.ProjectUnsaved{Reason: "because"})})
	assertAgentErr(t, err, "invalid")
	_, err = f.send(f.saveOf(map[string]string{"plan.md": "a plan\n"}))
	require.NoError(t, err)
	assert.Nil(t, f.task(f.index).Unsaved)

	b := newQueueFixture(t) // an own-branch chat
	b.lease(b.index)
	task := b.task(b.index)
	lease, _, err := anorak_model.GetAgentLease(b.ctx, task.ID)
	require.NoError(t, err)
	_, err = IngestRunnerBatch(b.ctx, b.repo, b.index, 1, lease.AttemptID, lease.Gen, []RunnerEvent{runnerEvent(agent.KindProjectUnsaved, task.TurnID, agent.ProjectUnsaved{Reason: agent.UnsavedClash})})
	assertAgentErr(t, err, "invalid")
}

// lease2 is the chat's current attempt.
func (f *addFixture) lease2() string {
	lease, _, err := anorak_model.GetAgentLease(f.ctx, f.task(f.index).ID)
	require.NoError(f.t, err)
	return lease.AttemptID
}

// TestSameFilesUnsavedClears: work a turn left unsaved stays said until a later Work turn completes with nothing left
// unsaved, and a turn that fails before its save says it was interrupted.
func TestSameFilesUnsavedClears(t *testing.T) {
	f := newSameFilesFixture(t)
	f.end(agent.TurnCompleted{}, runnerEvent(agent.KindProjectUnsaved, "", agent.ProjectUnsaved{Reason: agent.UnsavedClash, Paths: []string{"plan.md"}}))
	require.NotNil(t, f.task(f.index).Unsaved, "its own turn's end keeps it")
	work := func() {
		t.Helper()
		f.must(f.index, AgentCommand{Op: OpMessage, Text: "go on", Mode: agent.PhaseBuild, AfterSeq: f.task(f.index).HeadSeq})
		f.lease(f.index)
	}
	work()
	f.end(agent.TurnCompleted{}) // nothing left to save
	assert.Nil(t, f.task(f.index).Unsaved)
	work()
	f.ingest(runnerEvent(agent.KindTurnFailed, "", agent.TurnFailed{Reason: "crash"}))
	u := f.task(f.index).Unsaved
	require.NotNil(t, u)
	assert.Equal(t, agent.UnsavedInterrupted, u.Reason)
}

// TestSameFilesSaveFenceRefused: a save's push the fence refuses for any reason answers fenced, never protected.
func TestSameFilesSaveFenceRefused(t *testing.T) {
	f := newSameFilesFixture(t)
	was := f.main()
	s := f.saveOf(map[string]string{"plan.md": "a plan\n"})
	f.step["reserved"] = func() { f.repo.DefaultBranch = "elsewhere" } // the project's main branch changed under the push
	_, err := f.send(s)
	f.repo.DefaultBranch = "master"
	assertAgentErr(t, err, "fenced")
	assert.Equal(t, was, f.main())
	assert.Empty(t, f.saved())
}

// TestSameFilesMCP: a same-files chat's .mcp.json is the project's main branch's now, whatever branch it started on.
func TestSameFilesMCP(t *testing.T) {
	f := newSameFilesFixture(t)
	next := commitFiles(f.ctx, t, f.repo, f.main(), map[string]string{agent.MCPConfigFile: `{"mcpServers":{"docs":{"command":"docs"}}}`})
	f.setRef("next", next)
	repo := *f.repo
	repo.DefaultBranch = "next"
	mcp, err := TaskRepoMCP(f.ctx, &repo, f.task(f.index))
	require.NoError(t, err)
	assert.Equal(t, []string{"docs"}, mcp.Servers)
}

// TestSameFilesOwnRuns: a run on the project's main branch, where the chat's saves land, or of one of its saves, is the
// chat's own, so its agent never decides an approval that run waits on; a run on another branch is not.
func TestSameFilesOwnRuns(t *testing.T) {
	f := newSameFilesFixture(t)
	task := f.task(f.index)
	for ref, own := range map[string]bool{"refs/heads/master": true, "refs/heads/branch2": false, "refs/tags/v1": false} {
		got, err := taskOwnsActionRun(f.ctx, task, &actions_model.ActionRun{ID: 999999, RepoID: f.repo.ID, Ref: ref})
		require.NoError(t, err)
		assert.Equal(t, own, got, ref)
	}
	s := f.saveOf(map[string]string{"plan.md": "a plan\n"})
	_, err := f.send(s)
	require.NoError(t, err)
	f.repo.DefaultBranch = "renamed"
	require.NoError(t, repo_model.UpdateRepositoryColsNoAutoTime(f.ctx, f.repo, "default_branch"))
	defer func() {
		f.repo.DefaultBranch = "master"
		require.NoError(t, repo_model.UpdateRepositoryColsNoAutoTime(f.ctx, f.repo, "default_branch"))
	}()
	for ref, own := range map[string]bool{"refs/heads/master": true, "refs/heads/branch2": false} {
		got, err := taskOwnsActionRun(f.ctx, task, &actions_model.ActionRun{ID: 999999, RepoID: f.repo.ID, Ref: ref, CommitSHA: s.commit})
		require.NoError(t, err)
		assert.Equal(t, own, got, "a run of its save on %s, after the main branch was renamed", ref)
	}
}

// TestSameFilesRecordNoBranch: a same-files chat's record that names a branch is damaged, wherever it names one.
func TestSameFilesRecordNoBranch(t *testing.T) {
	for kind, data := range map[agent.Kind]string{
		agent.KindMessageUser:  `{"text":"go on","mode":"build","branch":"task/1-x","branch_sha":"65f1bf27bc3bf70f64657658635e66094edbcb4d"}`,
		agent.KindPlanApproved: `{"number":1,"branch":"task/1-x"}`,
	} {
		task := &anorak_model.AgentTask{WorkspaceMode: agent.WorkspaceSameFiles}
		err := applyEventState(task, &agent.Envelope{Kind: kind, Data: []byte(data)})
		require.ErrorIs(t, err, agent.ErrDamaged, kind)
		assert.Empty(t, task.Branch)
	}
}
