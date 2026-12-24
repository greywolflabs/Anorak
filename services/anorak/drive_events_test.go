// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// driveSignals turns Drive change recording on, with timers that never fire.
func driveSignals(t *testing.T) {
	driveSignalsOn.Store(true)
	t.Cleanup(test.MockVariableValue(&driveAfter, func(time.Duration, func()) *time.Timer { return time.AfterFunc(time.Hour, func() {}) }))
	t.Cleanup(func() {
		driveSignalsOn.Store(false)
		driveTimers.Lock()
		for id, tm := range driveTimers.m {
			tm.timer.Stop()
			delete(driveTimers.m, id)
		}
		driveTimers.Unlock()
	})
}

func addDriveTrigger(t *testing.T, name string, ev *anorak_model.EventConfig) {
	require.NoError(t, anorak_model.InsertTrigger(t.Context(), &anorak_model.Trigger{
		OwnerID: 2, RepoID: 1, Name: name, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Enabled: true, CreatedBy: 1,
		Stages: [][]string{{name + ".yaml"}}, Events: []*anorak_model.EventConfig{ev},
	}))
}

func driveChanges(t *testing.T) (out []string) {
	changes, err := anorak_model.ListDriveChanges(t.Context(), 1)
	require.NoError(t, err)
	for _, c := range changes {
		s := c.Activity + " " + string(c.Kind) + " " + c.Path
		if c.OldPath != "" {
			s += " from " + c.OldPath
		}
		out = append(out, s)
	}
	return out
}

// TestDriveChangesRecorded: every write to a repo's Drive records its changes once, in its own transaction, while the
// repo has a drive trigger; unchanged writes, personal Drives and processes that run no triggers record nothing.
func TestDriveChangesRecorded(t *testing.T) {
	f := newDocsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.DriveChange), new(anorak_model.Trigger)))
	driveSignals(t)
	d := RepoDrive(f.repo)

	_, _, err := f.put(f.owner, "specs/a.md", "one")
	require.NoError(t, err)
	assert.Empty(t, driveChanges(t), "no drive trigger yet")
	addDriveTrigger(t, "drive", &anorak_model.EventConfig{Type: "drive", ActivityTypes: []string{"uploaded"}})

	doc, rev1, err := f.put(f.owner, "specs/b.md", "one")
	require.NoError(t, err)
	_, _, err = f.put(f.owner, "specs/b.md", "one")
	require.NoError(t, err)
	_, _, err = f.put(f.owner, "specs/b.md", "two")
	require.NoError(t, err)
	_, err = MoveDoc(f.ctx, d, f.owner, doc.ID, "specs/c.md")
	require.NoError(t, err)
	_, err = RenameDoc(f.ctx, d, f.owner, doc.ID, "d.md")
	require.NoError(t, err)
	_, _, err = RestoreDocRevision(f.ctx, d, f.owner, doc.ID, rev1.ID, 0)
	require.NoError(t, err)
	_, _, err = f.put(f.owner, "old/x.txt", "x")
	require.NoError(t, err)
	_, err = MoveFolder(f.ctx, d, f.owner, "old", "new")
	require.NoError(t, err)
	gone, err := DeleteFolder(f.ctx, d, f.owner, "new")
	require.NoError(t, err)
	require.NoError(t, DeleteDoc(f.ctx, d, f.owner, doc.ID))
	_, err = RestoreFromBin(f.ctx, d, f.owner, doc.ID, "", false)
	require.NoError(t, err)
	require.NoError(t, PurgeFromBin(f.ctx, d, f.owner, gone[0].ID)) // goes for good: nothing to record
	assert.Equal(t, []string{
		"uploaded doc specs/b.md", "changed doc specs/b.md", "moved doc specs/c.md from specs/b.md", "moved doc specs/d.md from specs/c.md",
		"changed doc specs/d.md", "uploaded doc old/x.txt", "moved doc new/x.txt from old/x.txt", "deleted doc new/x.txt", "deleted doc specs/d.md",
		"uploaded doc specs/d.md",
	}, driveChanges(t))

	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.DriveChange)))
	w := f.task(1)
	_, err = db.GetEngine(f.ctx).ID(w.Task.ID).Cols("node_run_id").Update(&anorak_model.AgentTask{NodeRunID: 791})
	require.NoError(t, err)
	cause := &anorak_model.Run{OwnerID: 2, RepoID: 1, TriggerID: 1, Status: anorak_model.RunRunning, TriggerUserID: 2}
	require.NoError(t, anorak_model.InsertRun(f.ctx, cause))
	require.NoError(t, anorak_model.InsertRunFile(f.ctx, &anorak_model.RunFile{RunID: cause.ID, File: "build.yaml", ActionRunID: 791}))
	_, _, err = f.put(w, "report.html", "<p>hi</p>")
	require.NoError(t, err)
	changes, err := anorak_model.ListDriveChanges(f.ctx, 1)
	require.NoError(t, err)
	require.Len(t, changes, 1)
	assert.Equal(t, docs.KindArtifact, changes[0].Kind)
	assert.Equal(t, w.Task.ID, changes[0].TaskID)
	assert.Equal(t, cause.ID, changes[0].CauseRunID, "an agent node's write is its run's")
	assert.Equal(t, int64(2), changes[0].DoerID)

	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.DriveChange)))
	_, _, err = PutDoc(f.ctx, PersonalDrive(f.owner.Doer), f.owner, PutDocOptions{Path: "mine.md", Content: strings.NewReader("m"), Size: -1})
	require.NoError(t, err)
	driveSignalsOn.Store(false)
	_, _, err = f.put(f.owner, "later.md", "l")
	require.NoError(t, err)
	assert.Empty(t, driveChanges(t), "a personal Drive, and a process that runs no triggers")

	driveTimers.Lock()
	_, ok := driveTimers.m[1]
	driveTimers.Unlock()
	assert.True(t, ok, "a recorded change arms the repo's flush")
}

// TestFoldDriveChanges: a burst's changes of one file fold into what it went through.
func TestFoldDriveChanges(t *testing.T) {
	type c = anorak_model.DriveChange
	fold := func(changes ...*c) (out []string) {
		for i, ch := range changes {
			ch.ID, ch.Kind = int64(i+1), docs.KindDoc
		}
		for _, f := range foldDriveChanges(changes) {
			s := f.Activity + " " + f.Path
			if f.OldPath != "" {
				s += " from " + f.OldPath
			}
			out = append(out, s)
		}
		return out
	}
	assert.Equal(t, []string{"uploaded a"}, fold(&c{DocID: 1, Activity: "uploaded", Path: "a"}, &c{DocID: 1, Activity: "changed", Path: "a"}), "WebDAV's placeholder, then the content")
	assert.Empty(t, fold(&c{DocID: 1, Activity: "uploaded", Path: "a"}, &c{DocID: 1, Activity: "deleted", Path: "a"}))
	assert.Equal(t, []string{"uploaded b"}, fold(&c{DocID: 1, Activity: "uploaded", Path: "a"}, &c{DocID: 1, Activity: "moved", Path: "b", OldPath: "a"}))
	assert.Equal(t, []string{"deleted a"}, fold(&c{DocID: 1, Activity: "moved", Path: "b", OldPath: "a"}, &c{DocID: 1, Activity: "deleted", Path: "b"}), "where it was before the burst")
	assert.Equal(t, []string{"moved c from a"}, fold(&c{DocID: 1, Activity: "moved", Path: "b", OldPath: "a"}, &c{DocID: 1, Activity: "moved", Path: "c", OldPath: "b"}))
	assert.Empty(t, fold(&c{DocID: 1, Activity: "moved", Path: "b", OldPath: "a"}, &c{DocID: 1, Activity: "moved", Path: "a", OldPath: "b"}), "moved back")
	assert.Equal(t, []string{"moved b from a", "changed b", "changed x"}, fold(
		&c{DocID: 1, Activity: "changed", Path: "a"}, &c{DocID: 2, Activity: "changed", Path: "x"}, &c{DocID: 1, Activity: "moved", Path: "b", OldPath: "a"},
	))
}

// TestDriveTriggers: once the Drive is quiet, each drive trigger runs once on the default branch's head with no commit
// status and the files it matches; the changes are claimed once.
func TestDriveTriggers(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.DriveChange), new(anorak_model.Trigger)))
	driveSignals(t)
	var got []*RunRequest
	defer test.MockVariableValue(&executeRun, func(_ context.Context, req *RunRequest) { got = append(got, req) })()
	addDriveTrigger(t, "content", &anorak_model.EventConfig{Type: "drive", ActivityTypes: []string{"uploaded", "changed"}})
	addDriveTrigger(t, "specs", &anorak_model.EventConfig{Type: "drive", ActivityTypes: []string{"uploaded", "changed", "moved", "deleted"}, Paths: []string{"specs/**"}, DriveKinds: []string{"doc"}})
	addDriveTrigger(t, "images", &anorak_model.EventConfig{Type: "drive", ActivityTypes: []string{"uploaded", "changed"}, MediaTypes: []string{"image/*"}, If: "contains(github.event.files.*.path, 'img/x.png')"})
	addDriveTrigger(t, "never", &anorak_model.EventConfig{Type: "drive", ActivityTypes: []string{"uploaded", "changed"}, If: "github.event.total > 100"})
	addDriveTrigger(t, "gone artifacts", &anorak_model.EventConfig{Type: "drive", ActivityTypes: []string{"deleted"}, DriveKinds: []string{"artifact"}})
	addDriveTrigger(t, "pushes", &anorak_model.EventConfig{Type: "push"})

	start := time.Now().Add(-time.Minute)
	insert := func(at time.Time, changes ...*anorak_model.DriveChange) {
		for _, c := range changes {
			c.RepoID, c.CreatedUnix = 1, timeutil.TimeStamp(at.Unix())
			if c.Kind == "" {
				c.Kind = docs.KindDoc
			}
			if c.DoerID == 0 {
				c.DoerID = 2
			}
		}
		_, err := db.GetEngine(ctx).NoAutoTime().Insert(changes)
		require.NoError(t, err)
	}
	flush := func(now time.Time) (names []string) {
		got = nil
		defer test.MockVariableValue(&driveNow, func() time.Time { return now })()
		require.NoError(t, flushDriveChanges(ctx, 1))
		for _, r := range got {
			names = append(names, r.TriggerName)
		}
		return names
	}
	files := func(req *RunRequest) (out []string) {
		payload, err := req.Payload()
		require.NoError(t, err)
		assert.Equal(t, "drive", payload.TriggerEvent)
		checkEventFields(t, payload.TriggerEvent, payload.JSON)
		var p struct {
			Files []struct {
				Path     string `json:"path"`
				Activity string `json:"activity"`
				Kind     string `json:"kind"`
			} `json:"files"`
			Total int `json:"total"`
		}
		require.NoError(t, json.Unmarshal([]byte(payload.JSON), &p))
		assert.Len(t, p.Files, p.Total)
		for _, f := range p.Files {
			out = append(out, f.Activity+" "+f.Kind+" "+f.Path)
		}
		return out
	}

	insert(start,
		&anorak_model.DriveChange{DocID: 1, Activity: "uploaded", Path: "specs/a.md", MediaType: "text/markdown"},
		&anorak_model.DriveChange{DocID: 2, Activity: "changed", Path: "img/x.png", MediaType: "image/png"},
		&anorak_model.DriveChange{DocID: 3, Kind: docs.KindArtifact, Activity: "deleted", Path: "report.html", MediaType: "text/html", DoerID: 4},
	)
	assert.Empty(t, flush(start.Add(driveQuiet-time.Second)), "not quiet yet")
	assert.Len(t, driveChanges(t), 3)

	assert.Equal(t, []string{"content", "specs", "images", "gone artifacts"}, flush(start.Add(driveQuiet)))
	assert.Empty(t, driveChanges(t), "claimed")
	assert.Equal(t, []string{"uploaded doc specs/a.md", "changed doc img/x.png"}, files(got[0]))
	assert.Equal(t, []string{"uploaded doc specs/a.md"}, files(got[1]))
	assert.Equal(t, []string{"changed doc img/x.png"}, files(got[2]))
	assert.Equal(t, []string{"deleted artifact report.html"}, files(got[3]))
	assert.Equal(t, git.RefName("refs/heads/master"), got[0].Ref)
	assert.True(t, got[0].NoStatus)
	assert.Equal(t, int64(2), got[0].Doer.ID)
	assert.False(t, got[0].NeedApproval, "the owner writes the repo")
	assert.Equal(t, []anorak_model.TriggerFieldChange{
		{Field: "event", After: "drive"}, {Field: "files", After: "2"}, {Field: "paths", After: "specs/a.md, img/x.png"}, {Field: "commit", After: got[0].CommitSHA},
	}, got[0].History.Changes)
	assert.Equal(t, int64(4), got[3].Doer.ID)
	assert.True(t, got[3].NeedApproval, "someone who can't write the repo's code waits")
	assert.Empty(t, flush(start.Add(time.Hour)), "nothing left")

	insert(start.Add(-driveMaxWait), &anorak_model.DriveChange{DocID: 1, Activity: "changed", Path: "specs/a.md"})
	insert(time.Now(), &anorak_model.DriveChange{DocID: 1, Activity: "changed", Path: "specs/a.md"})
	assert.Equal(t, []string{"content", "specs"}, flush(time.Now()), "a Drive that never goes quiet runs after five minutes")
	assert.Equal(t, []string{"changed doc specs/a.md"}, files(got[0]))

	cause := &anorak_model.Run{OwnerID: 2, RepoID: 1, TriggerID: 1, Status: anorak_model.RunRunning, Depth: 1}
	require.NoError(t, anorak_model.InsertRun(ctx, cause))
	insert(start, &anorak_model.DriveChange{DocID: 1, Activity: "changed", Path: "specs/a.md", CauseRunID: cause.ID})
	flush(start.Add(driveQuiet))
	require.Len(t, got, 2)
	require.NotNil(t, got[0].Cause, "an agent node's write is the loop guard's cause")
	assert.Equal(t, cause.ID, got[0].Cause.ID)

	insert(start, &anorak_model.DriveChange{DocID: 1, Activity: "changed", Path: "a"}, &anorak_model.DriveChange{DocID: 2, Activity: "changed", Path: "b"})
	read, err := anorak_model.ListDriveChanges(ctx, 1)
	require.NoError(t, err)
	_, err = anorak_model.DeleteDriveChangesByID(ctx, []int64{read[0].ID}) // another instance's claim
	require.NoError(t, err)
	ok, err := claimDriveChanges(ctx, read)
	require.NoError(t, err)
	assert.False(t, ok, "a claim that lost a change to another instance claims none")
	assert.Equal(t, []string{"changed doc b"}, driveChanges(t))
}
