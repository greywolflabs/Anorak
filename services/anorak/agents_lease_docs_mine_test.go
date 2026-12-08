// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentLeaseDriveMine: scope=mine reads the own Drive of the person whose turn it is, never another person's, and
// only in a person's task run on their own account; the repo's Drive stays the default.
func TestAgentLeaseDriveMine(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.Doc), new(anorak_model.DocRevision), new(anorak_model.DocText), new(anorak_model.DocTextPart), new(anorak_model.DocSearch)))
	require.NoError(t, storage.Clean(storage.AnorakDocs))
	d := &docsFixture{t: t, ctx: f.ctx, repo: f.repo, owner: DocWriter{Doer: f.user}}
	d.openIndex()
	bob := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	for drive, content := range map[Drive]string{PersonalDrive(f.user): "zebra of the driver", PersonalDrive(bob): "zebra of bob", RepoDrive(f.repo): "zebra of the repo"} {
		w := DocWriter{Doer: f.user}
		if drive.Person != nil {
			w.Doer = drive.Person
		}
		_, _, err := PutDoc(f.ctx, drive, w, PutDocOptions{Path: "notes/zebra.md", Content: strings.NewReader(content), Size: -1})
		require.NoError(t, err)
	}
	d.index()

	runner := fixtureRunner(t, f)
	f.create()
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	require.True(t, lease.DocsMine)
	read := func(scope string, task int64) (string, error) {
		got, err := AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, scope, task, 0, 0, false, false, "notes/zebra.md", "", "")
		if err != nil {
			return "", err
		}
		var b strings.Builder
		for _, p := range got.Parts {
			b.WriteString(p.Text)
		}
		return b.String(), nil
	}

	got, err := read(agent.DriveScopeMine, 0)
	require.NoError(t, err)
	assert.Equal(t, "zebra of the driver", got)
	for _, scope := range []string{"", "repo"} {
		got, err = read(scope, 0)
		require.NoError(t, err)
		assert.Equal(t, "zebra of the repo", got)
	}
	_, err = read("theirs", 0)
	assert.ErrorIs(t, err, errDriveScope)
	_, err = read(agent.DriveScopeMine, 1)
	assert.ErrorIs(t, err, errDriveMineTask)
	_, err = AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, agent.DriveScopeMine, 0, 0, 0, false, false, "missing.md", "", "")
	assert.ErrorIs(t, err, errNoSuchMineFile)

	list, err := AgentLeaseDriveList(f.ctx, runner, lease.Attempt, lease.Gen, agent.DriveScopeMine, 0, 0, false, "notes", "")
	require.NoError(t, err)
	require.Len(t, list.Files, 1)
	assert.Equal(t, "notes/zebra.md", list.Files[0].Path)
	res, err := AgentLeaseDriveSearch(f.ctx, runner, lease.Attempt, lease.Gen, agent.DriveScopeMine, 0, "", "zebra", 0, true, false, false)
	require.NoError(t, err)
	require.Len(t, res.Files, 1)
	assert.Contains(t, res.Files[0].Snippets[0].Text, "of the driver", "bob's own Drive and the repo's stay out")
	_, _, _, err = OpenAgentLeaseDriveFile(f.ctx, runner, lease.Attempt, lease.Gen, 0, "notes/zebra.md")
	require.NoError(t, err, "a fetch reads the repo's Drive alone")

	t.Run("only a person's own task on their own account", func(t *testing.T) {
		task := &anorak_model.AgentTask{DriverID: f.user.ID}
		turn := &anorak_model.AgentTurn{Identity: agent.TurnIdentity{DriverID: f.user.ID, CredentialOwnerID: f.user.ID}}
		assert.True(t, leaseDriveMine(task, turn, f.user))
		turn.Identity.CredentialOwnerID = bob.ID
		assert.False(t, leaseDriveMine(task, turn, f.user), "a turn run on another person's account")
		turn.Identity.CredentialOwnerID = f.user.ID
		task.NodeRunID = 7
		assert.False(t, leaseDriveMine(task, turn, f.user), "a pipeline's node turn, which other people's pushes start")
		task.NodeRunID = 0
		task.DriverID = bob.ID
		assert.False(t, leaseDriveMine(task, turn, f.user), "a task someone else took over")
	})

	t.Run("off", func(t *testing.T) {
		defer test.MockVariableValue(&setting.AnorakDocs.MaxPersonalSize, 0)()
		_, err := read(agent.DriveScopeMine, 0)
		assert.ErrorIs(t, err, errDriveMineOff)
		got, err := read("", 0)
		require.NoError(t, err)
		assert.Equal(t, "zebra of the repo", got)
	})
}
