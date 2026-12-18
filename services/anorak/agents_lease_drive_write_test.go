// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/storage"
	"gitea.dev/services/anorak/driveplace"
	"gitea.dev/services/anorak/driveplace/placetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestAgentLeaseDriveWrite: a build turn writes, moves, deletes to Deleted files and restores Drive files, and copies
// and deletes artifacts, as its driver, each at what its card read and each by its tool's group; a planning turn
// writes nothing.
func TestAgentLeaseDriveWrite(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.Doc), new(anorak_model.DocRevision), new(anorak_model.DocText), new(anorak_model.DocTextPart), new(anorak_model.DocSearch)))
	require.NoError(t, storage.Clean(storage.AnorakDocs))
	t.Cleanup(func() {
		_ = db.TruncateBeans(f.ctx, new(anorak_model.Doc), new(anorak_model.DocRevision), new(anorak_model.DocSearch))
		_ = storage.Clean(storage.AnorakDocs)
	})
	runner := fixtureRunner(t, f)
	index := f.create()
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	assert.False(t, lease.DocsWrite, "a planning turn")
	write := func(path string, base int64, content string) (*agent.DriveChangeAnswer, error) {
		return AgentLeaseDriveWrite(f.ctx, runner, lease.Attempt, lease.Gen, AgentDriveWrite{Path: path, BaseRevision: base, CreateOnly: base == 0, Size: int64(len(content)), Body: strings.NewReader(content)})
	}
	change := func(c agent.DriveChange) (*agent.DriveChangeAnswer, error) {
		return AgentLeaseDriveChange(f.ctx, runner, lease.Attempt, lease.Gen, c)
	}
	state := func(task, deleted int64, path string) *agent.DriveState {
		t.Helper()
		st, err := AgentLeaseDriveState(f.ctx, runner, lease.Attempt, lease.Gen, "", task, deleted, path)
		require.NoError(t, err)
		return st
	}
	_, err = write("notes/plan.md", 0, "plan")
	assertAgentErr(t, err, "refused")

	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentTurn)).Where(builder.Eq{"turn_id": lease.Turn}).Update(map[string]any{"mode": agent.PhaseBuild})
	require.NoError(t, err)
	task := f.task(index)
	task.Permissions = agent.Permissions{agent.GroupDrive: agent.PermissionAsk}
	_, err = db.GetEngine(f.ctx).ID(task.ID).Cols("permissions").Update(task)
	require.NoError(t, err)
	assert.Equal(t, agent.DriveStateMissing, state(0, 0, "notes/plan.md").Kind)
	_, err = write("notes/plan.md", 0, "plan")
	assertAgentErr(t, err, "refused") // Ask me, and no card was allowed

	task.Permissions = agent.Permissions{agent.GroupDrive: agent.PermissionDo}
	_, err = db.GetEngine(f.ctx).ID(task.ID).Cols("permissions").Update(task)
	require.NoError(t, err)
	a, err := write("notes/plan.md", 0, "plan")
	require.NoError(t, err)
	assert.Equal(t, []string{"notes/plan.md"}, a.Paths)
	_, err = write("notes/plan.md", 0, "again")
	assertAgentErr(t, err, "exists")
	st := state(0, 0, "notes/plan.md")
	require.Equal(t, agent.DriveStateFile, st.Kind)
	assert.Equal(t, "user2", st.Writer)
	doc, err := GetDocByPath(f.ctx, RepoDrive(f.repo), docs.KindDoc, 0, "notes/plan.md")
	require.NoError(t, err)
	rev, err := anorak_model.GetDocRevision(f.ctx, doc.ID, doc.LatestRevisionID)
	require.NoError(t, err)
	assert.Equal(t, task.ID, rev.TaskID, "the revision records the task")
	a, err = write("notes/plan.md", st.RevisionID, "plan v2")
	require.NoError(t, err)
	assert.Equal(t, 2, a.Revision)
	_, err = write("notes/plan.md", st.RevisionID, "stale")
	assertAgentErr(t, err, "conflict")

	st = state(0, 0, "notes/plan.md")
	_, err = change(agent.DriveChange{Op: agent.DriveOpRestore, Path: "notes/plan.md", Revision: st.Kept[1].ID, ExpectRevision: st.RevisionID})
	require.NoError(t, err)
	folder := state(0, 0, "notes")
	require.Equal(t, agent.DriveStateFolder, folder.Kind)
	assert.Equal(t, 1, folder.Files)
	_, err = change(agent.DriveChange{Op: agent.DriveOpMove, Path: "notes", To: "archive/notes"})
	assertAgentErr(t, err, "invalid") // not pinned to a read
	_, err = change(agent.DriveChange{Op: agent.DriveOpMove, Path: "notes", To: "archive/notes", ExpectFolder: "stale"})
	assertAgentErr(t, err, "conflict")
	_, err = change(agent.DriveChange{Op: agent.DriveOpMove, Path: "notes", To: "archive/notes", ExpectFolder: folder.Print})
	require.NoError(t, err)

	st = state(0, 0, "archive/notes/plan.md")
	a, err = change(agent.DriveChange{Op: agent.DriveOpDelete, Path: "archive/notes/plan.md", ExpectRevision: st.RevisionID})
	require.NoError(t, err)
	assert.Equal(t, 30, a.BinDays)
	bin, err := AgentLeaseDriveDeleted(f.ctx, runner, lease.Attempt, lease.Gen, "")
	require.NoError(t, err)
	require.Len(t, bin, 1)
	assert.Equal(t, agent.DriveStateDeleted, state(0, bin[0].ID, "").Kind)
	a, err = change(agent.DriveChange{Op: agent.DriveOpRestoreDeleted, Deleted: bin[0].ID, To: "plan.md"})
	require.NoError(t, err)
	assert.Equal(t, []string{"plan.md"}, a.Paths)

	_, _, err = PutArtifact(f.ctx, f.repo, DocWriter{Doer: f.user, Task: task}, PutDocOptions{Path: "report.md", Content: strings.NewReader("# report"), Size: -1})
	require.NoError(t, err)
	art := state(index, 0, "report.md")
	a, err = change(agent.DriveChange{Op: agent.DriveOpArtifactCopy, Task: index, Path: "report.md", To: "reports/report.md", Revision: art.RevisionID})
	require.NoError(t, err)
	assert.Equal(t, []string{"reports/report.md"}, a.Paths)
	_, err = change(agent.DriveChange{Op: agent.DriveOpArtifactDelete, Task: index, Path: "report.md", ExpectRevision: art.RevisionID})
	assertAgentErr(t, err, "refused") // "Delete and move" starts at Ask me
	task.Permissions = agent.Permissions{agent.GroupDrive: agent.PermissionDo, agent.GroupDelete: agent.PermissionDo}
	_, err = db.GetEngine(f.ctx).ID(task.ID).Cols("permissions").Update(task)
	require.NoError(t, err)
	_, err = change(agent.DriveChange{Op: agent.DriveOpArtifactDelete, Task: index, Path: "report.md", ExpectRevision: art.RevisionID})
	require.NoError(t, err)
	_, err = GetDocByPath(f.ctx, RepoDrive(f.repo), docs.KindArtifact, task.ID, "report.md")
	assert.ErrorIs(t, err, ErrDocNotExist, "artifacts go for good")
}

// TestAgentLeaseDriveShare: on a Drive on a share a build turn writes there, its reads say the file is on the share and
// how its version came, a change made there since the read is refused with words the model can act on, as are an
// unreachable or full share, and a listing names at most 20 names it doesn't show, with how many more.
func TestAgentLeaseDriveShare(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.Doc), new(anorak_model.DocRevision), new(anorak_model.DocText), new(anorak_model.DocTextPart), new(anorak_model.DocSearch), new(anorak_model.DriveStorage), new(anorak_model.DriveChange)))
	require.NoError(t, storage.Clean(storage.AnorakDocs))
	t.Cleanup(func() {
		_ = db.TruncateBeans(f.ctx, new(anorak_model.Doc), new(anorak_model.DocRevision), new(anorak_model.DocSearch), new(anorak_model.DriveStorage))
		_ = storage.Clean(storage.AnorakDocs)
	})
	fake := placetest.New()
	t.Cleanup(MockSharePlace(fake))
	require.NoError(t, anorak_model.InsertDriveStorage(f.ctx, &anorak_model.DriveStorage{
		OwnerID: f.repo.OwnerID, RepoID: f.repo.ID, Kind: anorak_model.DriveStorageFolder, Address: "/srv/share", ConnectedByID: f.user.ID, Version: 1, State: anorak_model.DriveStorageOK,
	}))
	runner := fixtureRunner(t, f)
	index := f.create()
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentTurn)).Where(builder.Eq{"turn_id": lease.Turn}).Update(map[string]any{"mode": agent.PhaseBuild})
	require.NoError(t, err)
	task := f.task(index)
	task.Permissions = agent.Permissions{agent.GroupDrive: agent.PermissionDo}
	_, err = db.GetEngine(f.ctx).ID(task.ID).Cols("permissions").Update(task)
	require.NoError(t, err)
	write := func(path string, base int64, content string) (*agent.DriveChangeAnswer, error) {
		return AgentLeaseDriveWrite(f.ctx, runner, lease.Attempt, lease.Gen, AgentDriveWrite{Path: path, BaseRevision: base, CreateOnly: base == 0, Size: int64(len(content)), Body: strings.NewReader(content)})
	}
	state := func(path string) *agent.DriveState {
		t.Helper()
		st, err := AgentLeaseDriveState(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, 0, path)
		require.NoError(t, err)
		return st
	}
	assertText := func(err error, code, text string) {
		t.Helper()
		assertAgentErr(t, err, code)
		assert.ErrorContains(t, err, text)
	}

	_, err = write("a.md", 0, "mine")
	require.NoError(t, err)
	assert.Equal(t, "mine", string(fake.Data("a.md")))
	st := state("a.md")
	assert.True(t, st.OnShare)
	assert.Empty(t, st.Outside)
	assert.NotEmpty(t, st.ShareVersion)

	fake.Put("a.md", []byte("from elsewhere"))
	_, err = write("a.md", st.RevisionID, "mine again")
	assertText(err, "conflict", "This file changed on the share since you read it. Read it again, then write.")
	again := state("a.md")
	assert.Equal(t, "changed", again.Outside)
	assert.NotEqual(t, st.ShareVersion, again.ShareVersion)
	text, err := AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, 0, 0, false, false, "a.md", "", "")
	require.NoError(t, err)
	assert.True(t, text.OnShare)
	assert.Equal(t, again.ShareVersion, text.ShareVersion)
	_, err = write("a.md", again.RevisionID, "mine again")
	require.NoError(t, err, "at what it read")

	for i := range 25 {
		fake.PutLink(fmt.Sprintf("link%02d", i))
	}
	list, err := AgentLeaseDriveList(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, 0, false, "", "")
	require.NoError(t, err)
	assert.True(t, list.OnShare)
	assert.Len(t, list.Skipped, 20)
	assert.Equal(t, 5, list.SkippedMore)

	fake.SetFree(10)
	_, err = write("big.md", 0, "more than ten bytes")
	assertText(err, "share_full", "The share is full (10 B free).")
	fake.SetFree(-1)

	fake.Fail(placetest.OpStat, driveplace.ErrUnreachable, 1)
	_, err = write("b.md", 0, "b")
	assertText(err, "share_unreachable", "This Drive's share can't be reached (it doesn't answer). Try again later or tell the user.")
}
