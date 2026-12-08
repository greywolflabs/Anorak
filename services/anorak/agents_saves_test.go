// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// savedBundle is a self-contained bundle of one saved ref, and a second bundle that needs the first's commit.
type savedBundle struct {
	whole, thin []byte
	dotgit      []byte // a bundle of the same ref whose commit's tree has an entry named .git
	dotgitSHA   string
	refs        []agent.SavedRef
}

func makeSavedBundle(t *testing.T) savedBundle {
	dir := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=a", "-c", "user.email=a@b.c", "-c", "init.defaultBranch=main"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.Output()
		require.NoError(t, err, args)
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one"), 0o644))
	git("add", "a.txt")
	git("commit", "-qm", "one")
	first := git("rev-parse", "HEAD")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two"), 0o644))
	git("commit", "-qam", "two")
	ref := "refs/anorak/saved/task-1/1"
	git("update-ref", ref, "HEAD")
	git("bundle", "create", "whole", ref)
	git("bundle", "create", "thin", first+".."+ref)
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		return b
	}
	sha := git("rev-parse", ref)
	blob := git("rev-parse", "HEAD:a.txt")
	cmd := exec.Command("git", "mktree")
	cmd.Dir, cmd.Stdin = dir, strings.NewReader("100644 blob "+blob+"\t.git\n")
	tree, err := cmd.Output()
	require.NoError(t, err)
	git("update-ref", ref, git("commit-tree", "-m", "dotgit", strings.TrimSpace(string(tree))))
	dotgitSHA := git("rev-parse", ref)
	git("bundle", "create", "dotgit", ref)
	return savedBundle{whole: read("whole"), thin: read("thin"), dotgit: read("dotgit"), dotgitSHA: dotgitSHA, refs: []agent.SavedRef{{Name: ref, SHA: sha}}}
}

var savedReport = agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 1, Kind: agent.WorkspaceBuild, Task: 1, Gen: 3}

func savedManifest(b savedBundle) *agent.SaveManifest {
	return &agent.SaveManifest{
		Version: agent.SaveManifestVersion, Kind: agent.WorkspaceBuild, Head: b.refs[0].SHA, Branch: "anorak/task-1",
		Snapshot: &agent.SaveSnapshot{Commit: b.refs[0].SHA, Roles: []agent.SnapshotRole{agent.SnapshotHead, agent.SnapshotStaged}},
		Refs:     b.refs, Tasks: []int64{1},
	}
}

func checksum(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (f *agentsFixture) host() *anorak_model.AgentRunner {
	host, has, err := db.GetByID[anorak_model.AgentRunner](f.ctx, 1)
	require.NoError(f.t, err)
	require.True(f.t, has)
	return host
}

func (f *agentsFixture) uploadSave(save *anorak_model.AgentSave, manifest *agent.SaveManifest, bundle []byte, sum string, size int64) (*agent.SaveReceipt, error) {
	raw, err := json.Marshal(manifest)
	require.NoError(f.t, err)
	return UploadAgentSave(f.ctx, f.host(), save.Operation, AgentSaveUpload{
		Token: AgentSaveToken(f.host(), save.Operation, time.Now()), Checksum: sum, Size: size,
		Parts: func() ([]byte, io.Reader, error) { return raw, bytes.NewReader(bundle), nil },
	})
}

func (f *agentsFixture) freeze(save *anorak_model.AgentSave, tasks ...int64) {
	require.NoError(f.t, FreezeAgentSaveTasks(f.ctx, f.host(), save.Operation, AgentSaveToken(f.host(), save.Operation, time.Now()), tasks))
}

func savedObjects(t *testing.T, save *anorak_model.AgentSave) []string {
	var paths []string
	require.NoError(t, storage.AnorakSavedWork.IterateObjects(save.StoragePrefix(), func(path string, _ storage.Object) error {
		paths = append(paths, path)
		return nil
	}))
	return paths
}

func TestAgentSaveToken(t *testing.T) {
	f := newAgentsFixture(t)
	host := f.host()
	now := time.Now()
	token := AgentSaveToken(host, "op-1", now)
	assert.True(t, checkAgentSaveToken(host, "op-1", token, now))
	assert.True(t, checkAgentSaveToken(host, "op-1", AgentSaveToken(host, "op-1", now.Add(time.Minute)), now), "a replacement works the same")
	assert.False(t, checkAgentSaveToken(host, "op-1", token, now.Add(agentSaveTokenTTL)), "it expires")
	assert.False(t, checkAgentSaveToken(host, "op-2", token, now), "it is bound to its operation")
	other := *host
	other.ID = 2
	assert.False(t, checkAgentSaveToken(&other, "op-1", token, now), "and to its host")
	other = *host
	other.TokenHash = "registered-again"
	assert.False(t, checkAgentSaveToken(&other, "op-1", token, now), "and to the host's credentials")
	expires, _, _ := strings.Cut(strings.TrimPrefix(token, "anorak-save-"), "-")
	assert.False(t, checkAgentSaveToken(host, "op-1", "anorak-save-9"+expires+token[len("anorak-save-")+len(expires):], now), "a later expiry breaks the MAC")
	assert.False(t, checkAgentSaveToken(host, "op-1", "anorak-save-x", now))
}

func TestEnsureAgentSave(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentSave)))
	host := f.host()
	_, err := EnsureAgentSave(f.ctx, host, savedReport, agent.SaveRemoved, []int64{1})
	require.ErrorIs(t, err, errSaveNoEvidence)

	require.NoError(t, anorak_model.RecordAgentHostWorkspace(f.ctx, host.ID, 1, 2))
	save, err := EnsureAgentSave(f.ctx, host, savedReport, agent.SaveRemoved, []int64{3, 1, 3})
	require.NoError(t, err)
	assert.Equal(t, anorak_model.SavePending, save.State)
	assert.Equal(t, []int64{1, 3}, save.Tasks)
	assert.Equal(t, f.repo.OwnerID, save.OwnerID)
	again, err := EnsureAgentSave(f.ctx, host, savedReport, agent.SaveRetired, nil)
	require.NoError(t, err)
	assert.Equal(t, save.Operation, again.Operation, "asking again finds the same save")
	assert.Equal(t, agent.SaveRemoved, again.Reason, "with its first reason")

	newer := savedReport
	newer.Gen++
	other, err := EnsureAgentSave(f.ctx, host, newer, agent.SaveRemoved, nil)
	require.NoError(t, err)
	assert.NotEqual(t, save.Operation, other.Operation, "a folder made again is another save")

	mirror := savedReport
	mirror.Kind = agent.WorkspaceMirror
	_, err = EnsureAgentSave(f.ctx, host, mirror, agent.SaveRemoved, nil)
	require.ErrorIs(t, err, errSaveBadArguments, "a mirror has no task")
	mirror.Task = 0
	_, err = EnsureAgentSave(f.ctx, host, mirror, agent.SaveRemoved, nil)
	require.NoError(t, err)
	_, err = EnsureAgentSave(f.ctx, host, newer, "bored", nil)
	require.ErrorIs(t, err, errSaveBadArguments)

	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, 1))
	newer.Gen++
	_, err = EnsureAgentSave(f.ctx, host, newer, agent.SaveRemoved, nil)
	require.ErrorIs(t, err, errSaveRepoDeleted, "a deleted repo's workspaces go without a save")
}

func TestUploadAgentSave(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentSave), new(anorak_model.AgentSaveUpload)))
	require.NoError(t, anorak_model.RecordAgentHostWorkspace(f.ctx, 1, 1, 2))
	b := makeSavedBundle(t)
	manifest := savedManifest(b)
	newSave := func(gen int64) *anorak_model.AgentSave {
		r := savedReport
		r.Gen = gen
		save, err := EnsureAgentSave(f.ctx, f.host(), r, agent.SaveRemoved, []int64{1})
		require.NoError(t, err)
		f.freeze(save, 1)
		return save
	}
	save := newSave(1)
	size := int64(len(b.whole))

	t.Run("Refused", func(t *testing.T) {
		_, err := UploadAgentSave(f.ctx, f.host(), save.Operation, AgentSaveUpload{Token: AgentSaveToken(f.host(), "other", time.Now())})
		assertAgentErr(t, err, "invalid_token")
		other := f.host()
		other.ID = 99
		_, err = UploadAgentSave(f.ctx, other, save.Operation, AgentSaveUpload{Token: AgentSaveToken(other, save.Operation, time.Now())})
		assertAgentErr(t, err, "not_found")

		_, err = f.uploadSave(save, manifest, b.whole, checksum(b.whole[1:]), size)
		assertAgentErr(t, err, "invalid")
		_, err = f.uploadSave(save, manifest, b.whole, checksum(b.whole), size-1)
		assertAgentErr(t, err, "invalid")
		_, err = f.uploadSave(save, manifest, append(b.whole, 'x'), checksum(b.whole), size)
		assertAgentErr(t, err, "invalid")
		_, err = f.uploadSave(save, manifest, b.thin, checksum(b.thin), int64(len(b.thin)))
		assertAgentErr(t, err, "invalid")
		header := b.whole[:bytes.Index(b.whole, []byte("\n\n"))+2]
		_, err = f.uploadSave(save, manifest, header, checksum(header), int64(len(header)))
		assertAgentErr(t, err, "invalid") // a header without its pack
		corrupt := bytes.Clone(b.whole)
		corrupt[len(corrupt)-30] ^= 0xff
		_, err = f.uploadSave(save, manifest, corrupt, checksum(corrupt), size)
		assertAgentErr(t, err, "invalid")
		absent := strings.Repeat("1", 40)
		missing := bytes.Replace(b.whole, []byte(b.refs[0].SHA), []byte(absent), 1)
		lying := *manifest
		lying.Refs = []agent.SavedRef{{Name: b.refs[0].Name, SHA: absent}}
		lying.Snapshot, lying.Head = nil, ""
		_, err = f.uploadSave(save, &lying, missing, checksum(missing), size)
		assertAgentErr(t, err, "invalid") // a ref whose commit isn't in the pack
		dotgit := *manifest
		dotgit.Refs = []agent.SavedRef{{Name: b.refs[0].Name, SHA: b.dotgitSHA}}
		dotgit.Snapshot, dotgit.Head = nil, ""
		_, err = f.uploadSave(save, &dotgit, b.dotgit, checksum(b.dotgit), int64(len(b.dotgit)))
		assertAgentErr(t, err, "invalid") // a tree entry no working tree can hold

		for range agentSaveVerifyParallel {
			agentSaveVerifySlots <- struct{}{}
		}
		_, err = f.uploadSave(save, manifest, b.whole, checksum(b.whole), size)
		assertAgentErr(t, err, "busy")
		for range agentSaveVerifyParallel {
			<-agentSaveVerifySlots
		}

		renamed := *manifest
		renamed.Refs = []agent.SavedRef{{Name: "refs/anorak/saved/task-1/2", SHA: b.refs[0].SHA}}
		renamed.Snapshot = nil
		_, err = f.uploadSave(save, &renamed, b.whole, checksum(b.whole), size)
		assertAgentErr(t, err, "invalid")
		mirror := *manifest
		mirror.Kind = agent.WorkspaceMirror
		_, err = f.uploadSave(save, &mirror, b.whole, checksum(b.whole), size)
		assertAgentErr(t, err, "invalid")

		func() {
			defer test.MockVariableValue(&setting.AnorakAgents.SavedWorkMaxObjectSize, 64)()
			_, err = f.uploadSave(save, manifest, b.whole, checksum(b.whole), size)
			assertAgentErr(t, err, "oversized") // its commits are larger than that
		}()

		defer test.MockVariableValue(&setting.AnorakAgents.SavedWorkMaxSize, size-1)()
		_, err = f.uploadSave(save, manifest, b.whole, checksum(b.whole), size)
		assertAgentErr(t, err, "oversized")

		assert.Empty(t, savedObjects(t, save), "nothing refused is kept")
		save = unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentSave{ID: save.ID})
		assert.Equal(t, anorak_model.SavePending, save.State)
	})

	receipt, err := f.uploadSave(save, manifest, b.whole, checksum(b.whole), size)
	require.NoError(t, err)
	assert.Equal(t, agent.SaveReceipt{Operation: save.Operation, SavedID: save.ID, Checksum: checksum(b.whole)}, *receipt)
	save = unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentSave{ID: save.ID})
	assert.Equal(t, anorak_model.SaveComplete, save.State)
	assert.Equal(t, manifest, save.Manifest)
	obj, err := storage.AnorakSavedWork.Open(save.StoragePath)
	require.NoError(t, err)
	stored, err := io.ReadAll(obj)
	obj.Close()
	require.NoError(t, err)
	assert.Equal(t, b.whole, stored)

	again, err := f.uploadSave(save, manifest, nil, checksum(b.whole), size)
	require.NoError(t, err, "a lost receipt is answered again, without reading the bundle")
	assert.Equal(t, receipt, again)
	_, err = f.uploadSave(save, manifest, b.thin, checksum(b.thin), int64(len(b.thin)))
	assertAgentErr(t, err, "save_conflict")
	changed := *manifest
	changed.Tasks = []int64{1, 2}
	_, err = f.uploadSave(save, &changed, b.whole, checksum(b.whole), size)
	assertAgentErr(t, err, "save_conflict")
	assert.Len(t, savedObjects(t, save), 1)

	t.Run("ReclaimedBeforeCompletion", func(t *testing.T) {
		slow := newSave(4)
		defer test.MockVariableValue(&beforeSaveComplete, func() {
			ageClaims(t, f)
			require.NoError(t, sweepAgentSaves(f.ctx))
		})()
		_, err := f.uploadSave(slow, manifest, b.whole, checksum(b.whole), size)
		assertAgentErr(t, err, "busy")
		assert.Empty(t, savedObjects(t, slow), "the sweep deleted what it reclaimed")
		assert.Equal(t, anorak_model.SavePending, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentSave{ID: slow.ID}).State, "and the save can't complete on it")
	})

	t.Run("LosesToHostRemoval", func(t *testing.T) {
		late := newSave(3)
		defer test.MockVariableValue(&beforeSaveComplete, func() {
			_, err := db.GetEngine(f.ctx).Where("host_id = 1").Delete(new(anorak_model.AgentHostWorkspace))
			require.NoError(t, err)
		})()
		_, err := f.uploadSave(late, manifest, b.whole, checksum(b.whole), size)
		assertAgentErr(t, err, "cancelled")
		assert.Empty(t, savedObjects(t, late))
		assert.Equal(t, anorak_model.SavePending, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentSave{ID: late.ID}).State)
		require.NoError(t, anorak_model.RecordAgentHostWorkspace(f.ctx, 1, 1, 2))
	})

	t.Run("LosesToRepoDeletion", func(t *testing.T) {
		late := newSave(2)
		defer test.MockVariableValue(&beforeSaveComplete, func() { require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, 1)) })()
		_, err := f.uploadSave(late, manifest, b.whole, checksum(b.whole), size)
		assertAgentErr(t, err, "cancelled")
		assert.Empty(t, savedObjects(t, late), "the upload deletes what it stored")
	})
}

// ageClaims makes every upload's claim look as old as the sweep reclaims.
func ageClaims(t *testing.T, f *agentsFixture) {
	_, err := db.GetEngine(f.ctx).Table(new(anorak_model.AgentSaveUpload)).Where("1 = 1").
		Update(map[string]any{"created_unix": time.Now().Add(-agentSaveClaimAge - time.Minute).Unix()})
	require.NoError(t, err)
}

func TestSweepAgentSaves(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentSave), new(anorak_model.AgentSaveUpload)))
	require.NoError(t, anorak_model.RecordAgentHostWorkspace(f.ctx, 1, 1, 2))
	b := makeSavedBundle(t)
	done, err := EnsureAgentSave(f.ctx, f.host(), savedReport, agent.SaveRemoved, nil)
	require.NoError(t, err)
	f.freeze(done, 1)
	_, err = f.uploadSave(done, savedManifest(b), b.whole, checksum(b.whole), int64(len(b.whole)))
	require.NoError(t, err)
	done = unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentSave{ID: done.ID})
	r := savedReport
	r.Gen++
	pending, err := EnsureAgentSave(f.ctx, f.host(), r, agent.SaveRemoved, nil)
	require.NoError(t, err)
	store := func(path string) {
		_, err := storage.AnorakSavedWork.Save(path, bytes.NewReader(b.whole), int64(len(b.whole)))
		require.NoError(t, err)
	}
	uploading := pending.StoragePrefix() + "uploading.bundle" // an upload that stored its bundle and hasn't completed
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentSaveUpload{SaveID: pending.ID, Path: uploading}))
	lost := done.StoragePrefix() + "lost.bundle" // left by an upload whose delete failed
	nobody := "01234567-89ab-cdef-0123-456789abcdef/late.bundle"
	for _, path := range []string{uploading, lost, nobody} {
		store(path)
	}
	// the storage's own files, such as local storage's temporary file of a write under way, are never touched
	staging := filepath.Join(setting.AnorakAgents.SavedWorkStorage.Path, "tmp", "upload-123")
	require.NoError(t, os.MkdirAll(filepath.Dir(staging), 0o755))
	require.NoError(t, os.WriteFile(staging, []byte("x"), 0o644))
	defer os.Remove(staging)
	require.NoError(t, sweepAgentSaves(f.ctx))
	assert.FileExists(t, staging)
	assert.Equal(t, []string{done.StoragePath}, savedObjects(t, done), "only the bundle its complete save names stays")
	assert.Equal(t, []string{uploading}, savedObjects(t, pending), "an upload's claimed bundle stays")
	assert.Empty(t, savedObjects(t, &anorak_model.AgentSave{Operation: "01234567-89ab-cdef-0123-456789abcdef"}), "one no save holds goes")

	ageClaims(t, f)
	require.NoError(t, sweepAgentSaves(f.ctx))
	assert.Empty(t, savedObjects(t, pending), "a claim held too long is reclaimed")
	unittest.AssertNotExistsBean(t, &anorak_model.AgentSaveUpload{Path: uploading})

	kept := &anorak_model.AgentSave{Operation: newAgentID(), SubjectKey: "kept", RepoID: 2, State: anorak_model.SaveComplete, Kind: agent.WorkspaceBuild, Task: 1, Gen: 1}
	require.NoError(t, db.Insert(f.ctx, kept))
	inflight := pending.StoragePrefix() + "inflight.bundle"
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentSaveUpload{SaveID: pending.ID, Path: inflight}))
	store(inflight)
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, 1))
	for _, s := range []*anorak_model.AgentSave{done, pending} {
		assert.Equal(t, anorak_model.SaveCancelled, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentSave{ID: s.ID}).State)
	}
	_, err = f.uploadSave(pending, savedManifest(b), b.whole, checksum(b.whole), int64(len(b.whole)))
	assertAgentErr(t, err, "cancelled")
	require.NoError(t, sweepAgentSaves(f.ctx))
	assert.Empty(t, savedObjects(t, done), "a deleted repo's bundles go at once")
	assert.Empty(t, savedObjects(t, pending), "also one an upload still claims")
	unittest.AssertNotExistsBean(t, &anorak_model.AgentSave{ID: done.ID})
	unittest.AssertNotExistsBean(t, &anorak_model.AgentSave{ID: pending.ID})

	// a save created while its repo was being deleted, after the deletion cancelled the others
	late := &anorak_model.AgentSave{Operation: newAgentID(), SubjectKey: "late", RepoID: 99999, State: anorak_model.SaveComplete, Kind: agent.WorkspaceBuild, Task: 1, Gen: 1}
	require.NoError(t, db.Insert(f.ctx, late))
	require.NoError(t, sweepAgentSaves(f.ctx))
	unittest.AssertNotExistsBean(t, &anorak_model.AgentSave{ID: late.ID})
	assert.Equal(t, anorak_model.SaveComplete, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentSave{ID: kept.ID}).State, "a live repo's save stays")
}

func TestCanSeeAgentSave(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentSave)))
	// repo 3 belongs to org3: user2 owns the org, user4 is a collaborator, user5 has no access to it
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3})
	save := &anorak_model.AgentSave{Operation: newAgentID(), SubjectKey: "k", RepoID: repo.ID, UserID: 4, State: anorak_model.SaveComplete, Kind: agent.WorkspaceBuild, Task: 1, Gen: 1}
	require.NoError(t, db.Insert(f.ctx, save))
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentSave{Operation: newAgentID(), SubjectKey: "k2", RepoID: repo.ID, UserID: 2, State: anorak_model.SaveComplete, Kind: agent.WorkspaceBuild, Task: 2, Gen: 1}))
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentSave{Operation: newAgentID(), SubjectKey: "k3", RepoID: repo.ID, UserID: 4, State: anorak_model.SavePending, Kind: agent.WorkspaceBuild, Task: 3, Gen: 1}))

	for _, c := range []struct {
		user  int64
		sees  bool
		count int
	}{
		{1, true, 2},  // a site admin
		{2, true, 2},  // the organization's owner
		{4, true, 1},  // the author, who can read the code: only their own
		{5, false, 0}, // no access
	} {
		doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: c.user})
		perm, err := access_model.GetDoerRepoPermission(f.ctx, repo, doer)
		require.NoError(t, err)
		assert.Equal(t, c.sees, CanSeeAgentSave(f.ctx, doer, perm, save), "user %d", c.user)
		saves, _, err := ListAgentSaves(f.ctx, doer, perm, repo, 0, 0)
		require.NoError(t, err)
		assert.Len(t, saves, c.count, "user %d", c.user)
	}
	author := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	assert.False(t, CanSeeAgentSave(f.ctx, author, access_model.Permission{}, save), "the author no longer sees it once they can't read the repo")
	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
	assert.False(t, CanSeeAgentSave(f.ctx, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1}), access_model.Permission{}, save))
}

// TestSaveTasksAndEmpty freezes a save's tasks once, holds an upload to them, and resolves a save with nothing to
// save as empty, never alongside a bundle.
func TestSaveTasksAndEmpty(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentSave), new(anorak_model.AgentSaveUpload)))
	require.NoError(t, anorak_model.RecordAgentHostWorkspace(f.ctx, 1, 1, 2))
	b := makeSavedBundle(t)
	newSave := func(gen int64) *anorak_model.AgentSave {
		r := savedReport
		r.Gen = gen
		save, err := EnsureAgentSave(f.ctx, f.host(), r, agent.SaveRemoved, []int64{9})
		require.NoError(t, err)
		return save
	}
	token := func(save *anorak_model.AgentSave) string { return AgentSaveToken(f.host(), save.Operation, time.Now()) }
	freeze := func(save *anorak_model.AgentSave, tasks ...int64) error {
		return FreezeAgentSaveTasks(f.ctx, f.host(), save.Operation, token(save), tasks)
	}
	empty := func(save *anorak_model.AgentSave) (*agent.SaveReceipt, error) {
		return EmptyAgentSave(f.ctx, f.host(), save.Operation, token(save))
	}
	size := int64(len(b.whole))

	save := newSave(1)
	_, err := f.uploadSave(save, savedManifest(b), b.whole, checksum(b.whole), size)
	assertAgentErr(t, err, "invalid") // no frozen tasks yet
	_, err = empty(save)
	assertAgentErr(t, err, "invalid")
	assertAgentErr(t, freeze(save, 0), "invalid")
	require.NoError(t, freeze(save, 3, 1, 3))
	require.NoError(t, freeze(save, 1, 3), "the same list again is answered the same")
	assertAgentErr(t, freeze(save, 1), "save_conflict")
	assert.Equal(t, []int64{1, 3}, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentSave{ID: save.ID}).Tasks, "they replace the report's")
	_, err = f.uploadSave(save, savedManifest(b), b.whole, checksum(b.whole), size) // names task 1 only
	assertAgentErr(t, err, "save_conflict")
	m := savedManifest(b)
	m.Tasks = []int64{3, 1}
	_, err = f.uploadSave(save, m, b.whole, checksum(b.whole), size)
	require.NoError(t, err, "a manifest naming exactly the frozen tasks, in any order")
	_, err = empty(save)
	assertAgentErr(t, err, "save_conflict") // a save with a bundle isn't also empty

	nothing := newSave(2)
	require.NoError(t, freeze(nothing))
	assert.True(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentSave{ID: nothing.ID}).TasksFrozen, "an empty list is frozen too")
	receipt, err := empty(nothing)
	require.NoError(t, err)
	assert.Equal(t, agent.SaveReceipt{Operation: nothing.Operation, Empty: true}, *receipt)
	again, err := empty(nothing)
	require.NoError(t, err)
	assert.Equal(t, receipt, again, "asking again is answered the same")
	untasked := savedManifest(b)
	untasked.Tasks = nil
	func() {
		defer test.MockVariableValue(&beforeSaveComplete, func() { t.Error("an empty save's upload got as far as storing a bundle") })()
		_, err = f.uploadSave(nothing, untasked, b.whole, checksum(b.whole), size)
		assertAgentErr(t, err, "save_conflict") // nor is an empty save given a bundle
	}()
	require.NoError(t, freeze(nothing), "its frozen tasks are answered the same")

	t.Run("UploadLosesToEmpty", func(t *testing.T) {
		late := newSave(3)
		require.NoError(t, freeze(late, 1))
		defer test.MockVariableValue(&beforeSaveComplete, func() {
			_, err := empty(late)
			require.NoError(t, err)
		})()
		_, err := f.uploadSave(late, savedManifest(b), b.whole, checksum(b.whole), size)
		assertAgentErr(t, err, "save_conflict")
		assert.Empty(t, savedObjects(t, late), "the losing upload deletes what it stored")
	})

	t.Run("HostRemoved", func(t *testing.T) {
		unfrozen, frozen := newSave(6), newSave(7)
		require.NoError(t, freeze(frozen, 1))
		_, err := db.GetEngine(f.ctx).Where("host_id = 1").Delete(new(anorak_model.AgentHostWorkspace))
		require.NoError(t, err)
		defer func() { require.NoError(t, anorak_model.RecordAgentHostWorkspace(f.ctx, 1, 1, 2)) }()
		assertAgentErr(t, freeze(unfrozen, 1), "cancelled")
		_, err = empty(frozen)
		assertAgentErr(t, err, "cancelled")
		assert.False(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentSave{ID: unfrozen.ID}).TasksFrozen, "nothing is frozen")
		assert.Equal(t, anorak_model.SavePending, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentSave{ID: frozen.ID}).State, "nor resolved")
	})

	t.Run("Cancelled", func(t *testing.T) {
		gone := newSave(4)
		other := newSave(5)
		require.NoError(t, freeze(other))
		require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, 1))
		assertAgentErr(t, freeze(gone, 1), "cancelled")
		_, err := empty(other)
		assertAgentErr(t, err, "cancelled")
	})
}
