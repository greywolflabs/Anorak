// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"io"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestAgentLeaseSavedWork reads saved work back through a lease, as its turn's credential owner sees it.
func TestAgentLeaseSavedWork(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentSave)))
	bundles := map[int64][]byte{}
	save := func(repoID, userID int64, kind agent.WorkspaceKind, task int64, state anorak_model.SaveState) *anorak_model.AgentSave {
		content := []byte("bundle " + newAgentID())
		path := "lease-test/" + newAgentID() + ".bundle"
		_, err := storage.AnorakSavedWork.Save(path, bytes.NewReader(content), int64(len(content)))
		require.NoError(t, err)
		s := &anorak_model.AgentSave{
			Operation: newAgentID(), SubjectKey: newAgentID(), RepoID: repoID, UserID: userID, Kind: kind, Task: task, Gen: 1, Reason: agent.SaveMoved, State: state,
			Size: int64(len(content)), Checksum: checksum(content), StoragePath: path, CompletedUnix: timeutil.TimeStampNow(),
			Manifest: &agent.SaveManifest{Version: 1, Kind: kind, Refs: []agent.SavedRef{{Name: "refs/heads/main", SHA: "0123456789abcdef0123456789abcdef01234567"}}},
		}
		require.NoError(t, db.Insert(f.ctx, s))
		bundles[s.ID] = content
		return s
	}
	own := save(1, 2, agent.WorkspaceBuild, 1, anorak_model.SaveComplete)
	mirror := save(1, 2, agent.WorkspaceMirror, 0, anorak_model.SaveComplete)
	theirs := save(1, 4, agent.WorkspaceBuild, 2, anorak_model.SaveComplete)
	pending := save(1, 2, agent.WorkspaceBuild, 3, anorak_model.SavePending)
	elsewhere := save(3, 2, agent.WorkspaceBuild, 1, anorak_model.SaveComplete)
	ids := func(page *agent.SavedWorkPage) (out []int64) {
		for _, s := range page.Saves {
			out = append(out, s.ID)
		}
		return out
	}

	// a collaborator's lease sees only their own, as its credential owner, not what the host or the repo's owner sees
	runner := connectUser(t, f, 4)
	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	require.NoError(t, db.Insert(f.ctx, &repo_model.Collaboration{RepoID: 1, UserID: 4, Mode: 2}))
	require.NoError(t, access_model.RecalculateUserAccess(f.ctx, f.repo, 4))
	perm4, err := access_model.GetDoerRepoPermission(f.ctx, f.repo, user4)
	require.NoError(t, err)
	_, err = RunAgentCommand(f.ctx, user4, perm4, f.repo, 0, AgentCommand{Op: OpCreate, IdempotencyKey: newAgentID(), Title: "x", BaseBranch: "master", Engine: "claude", Text: "plan it"})
	require.NoError(t, err)
	lease4, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	page, err := AgentLeaseSavedWork(f.ctx, runner, lease4.Attempt, lease4.Gen, 0, 0)
	require.NoError(t, err)
	assert.Equal(t, []int64{theirs.ID}, ids(page))
	_, _, _, err = OpenAgentLeaseSavedWork(f.ctx, runner, lease4.Attempt, lease4.Gen, own.ID)
	assertAgentErr(t, err, "not_found")

	// the repo's owner's lease, an admin's, also sees only their own complete saves, repo-only ones too, newest first, page
	// by page: what an agent's tools answer goes into the task's conversation, which every reader of the code reads
	f.create()
	lease2, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	page, err = AgentLeaseSavedWork(f.ctx, runner, lease2.Attempt, lease2.Gen, 0, 1)
	require.NoError(t, err)
	assert.Equal(t, []int64{mirror.ID}, ids(page))
	assert.Equal(t, agent.SavedWork{ID: mirror.ID, Person: 2, Kind: agent.WorkspaceMirror, Reason: agent.SaveMoved, Tasks: []int64{}, Size: mirror.Size, Checksum: mirror.Checksum, Saved: int64(mirror.CompletedUnix)}, page.Saves[0])
	page, err = AgentLeaseSavedWork(f.ctx, runner, lease2.Attempt, lease2.Gen, page.Next, 2)
	require.NoError(t, err)
	assert.Equal(t, []int64{own.ID}, ids(page))
	assert.Zero(t, page.Next)

	meta, bundle, still, err := OpenAgentLeaseSavedWork(f.ctx, runner, lease2.Attempt, lease2.Gen, mirror.ID)
	require.NoError(t, err)
	got, err := io.ReadAll(bundle)
	require.NoError(t, bundle.Close())
	require.NoError(t, err)
	assert.Equal(t, bundles[mirror.ID], got)
	assert.Equal(t, mirror.Manifest, meta.Manifest)
	require.NoError(t, still(f.ctx))
	for _, id := range []int64{theirs.ID, pending.ID, elsewhere.ID, elsewhere.ID + 100} {
		_, _, _, err = OpenAgentLeaseSavedWork(f.ctx, runner, lease2.Attempt, lease2.Gen, id)
		assertAgentErr(t, err, "not_found")
	}

	// a stale generation, another host, or the lease ending before the stream does, are fenced
	_, err = AgentLeaseSavedWork(f.ctx, runner, lease2.Attempt, lease2.Gen+1, 0, 0)
	assertAgentErr(t, err, "fenced")
	other := &anorak_model.AgentRunner{OwnerID: 2, UUID: newAgentID(), TokenHash: newAgentID()}
	require.NoError(t, db.Insert(f.ctx, other))
	_, _, _, err = OpenAgentLeaseSavedWork(f.ctx, other, lease2.Attempt, lease2.Gen, mirror.ID)
	assertAgentErr(t, err, "fenced")
	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentLease)).Where(builder.Eq{"attempt_id": lease2.Attempt}).Update(map[string]any{"expires_at": time.Now().Add(-time.Second).UnixMilli()})
	require.NoError(t, err)
	assertAgentErr(t, still(f.ctx), "fenced")
}
