// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentJournalMigration(t *testing.T) {
	f := newAgentsFixture(t)
	first := f.create()
	f.makeLegacy()
	second := f.create()
	migrateSweepCursor.Store(0)
	require.NoError(t, db.TruncateBeans(f.ctx, new(system_model.Notice)))
	var third int64
	defer test.MockVariableValue(&afterJournalMigrationStep, func(step string) {
		if step == "copied" { // writes during the copy land in the code repo, and the finish carries them over
			anorak_model.AgentsINI = optional.Some(true)
			f.must(first, AgentCommand{Op: OpComment, Text: "during the copy"})
			third = f.create()
			anorak_model.AgentsINI = optional.Some(false)
		}
	})()
	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))() // it runs while agents are off too

	require.NoError(t, MigrateAgentJournals(f.ctx))

	codeRefs, err := journal.TaskRefs(f.ctx, f.repo)
	require.NoError(t, err)
	assert.Empty(t, codeRefs, "nothing left in the code repo")
	j := f.resolved()
	require.True(t, j.inStore)
	for _, index := range []int64{first, second, third} {
		head, err := journal.Head(f.ctx, f.journal(), index)
		require.NoError(t, err)
		assert.Equal(t, f.task(index).HeadCommit, head)
	}
	notices, err := db.GetEngine(f.ctx).Count(new(system_model.Notice))
	require.NoError(t, err)
	assert.Zero(t, notices, "a task made during the copy isn't damage")
	row, has, err := anorak_model.GetAgentJournalStore(f.ctx, f.repo.ID)
	require.NoError(t, err)
	require.True(t, has)
	assert.Equal(t, anorak_model.AgentJournalInStore, row.State)
	assert.Equal(t, j.digest(), row.ManifestDigest)
	ready, _, err := gitcmd.NewCommand("config", "--get", "anorak.ready").WithRepo(f.journal()).RunStdString(f.ctx)
	require.NoError(t, err)
	assert.True(t, strings.HasSuffix(strings.TrimSpace(ready), " "+row.ManifestDigest), "the store records what it was filled with")

	anorak_model.AgentsINI = optional.Some(true)
	f.must(second, AgentCommand{Op: OpComment, Text: "after"})
	head, err := journal.Head(f.ctx, f.journal(), second)
	require.NoError(t, err)
	assert.Equal(t, f.task(second).HeadCommit, head, "writes go on in the store")
	require.NoError(t, MigrateAgentJournals(f.ctx), "a migrated repo has nothing left to do")
}

func TestAgentJournalMigrationAfterACrash(t *testing.T) {
	crashAt := func(t *testing.T, f *agentsFixture, step string) {
		ctx, cancel := context.WithCancel(f.ctx)
		defer cancel()
		defer test.MockVariableValue(&afterJournalMigrationStep, func(at string) {
			if at == step {
				cancel()
			}
		})()
		require.Error(t, migrateAgentJournals(ctx, f.repo.ID))
	}
	t.Run("before the activation", func(t *testing.T) {
		f := newAgentsFixture(t)
		index := f.create()
		f.makeLegacy()
		crashAt(t, f, "copied")
		assert.False(t, f.resolved().inStore, "the journals stay in the code repo")
		row, _, err := anorak_model.GetAgentJournalStore(f.ctx, f.repo.ID)
		require.NoError(t, err)
		assert.Equal(t, anorak_model.AgentJournalCopying, row.State)
		f.must(index, AgentCommand{Op: OpComment, Text: "in between"})

		require.NoError(t, MigrateAgentJournals(f.ctx), "the next pass finds the half-migrated repo")
		assert.True(t, f.resolved().inStore)
		head, err := journal.Head(f.ctx, f.journal(), index)
		require.NoError(t, err)
		assert.Equal(t, f.task(index).HeadCommit, head)
	})
	t.Run("after the activation", func(t *testing.T) {
		f := newAgentsFixture(t)
		index := f.create()
		f.makeLegacy()
		require.NoError(t, gitcmd.NewCommand("update-ref").AddDynamicArguments("refs/anorak/tasks/stray", f.task(index).HeadCommit).WithRepo(f.repo).Run(f.ctx))
		require.NoError(t, db.TruncateBeans(f.ctx, new(system_model.Notice)))
		crashAt(t, f, "activated")
		assert.True(t, f.resolved().inStore, "the store is the journal")
		f.must(index, AgentCommand{Op: OpComment, Text: "after the activation"}) // its store ref moves past the code repo's
		row, _, err := anorak_model.GetAgentJournalStore(f.ctx, f.repo.ID)
		require.NoError(t, err)
		assert.Equal(t, anorak_model.AgentJournalCopying, row.State, "a write leaves the migration's record to it")
		_, err = db.GetEngine(f.ctx).Table("repository").Where("id = ?", f.repo.ID).Update(map[string]any{"size": 0, "git_size": 0})
		require.NoError(t, err)

		require.NoError(t, MigrateAgentJournals(f.ctx), "the next pass finishes it")
		codeRefs, err := journal.TaskRefs(f.ctx, f.repo)
		require.NoError(t, err)
		assert.Empty(t, codeRefs, "the code repo's copies go, also one the store grew past")
		row, _, err = anorak_model.GetAgentJournalStore(f.ctx, f.repo.ID)
		require.NoError(t, err)
		assert.Equal(t, anorak_model.AgentJournalInStore, row.State)
		var notices []*system_model.Notice
		require.NoError(t, db.GetEngine(f.ctx).Find(&notices))
		require.Len(t, notices, 1, "the damage is still reported")
		assert.Contains(t, notices[0].Description, "refs/anorak/tasks/stray names no task journal")
		assert.Positive(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: f.repo.ID}).Size, "and the size counted")
		require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentJournalStore))) // as if the pass crashed before its record
		storeRefs, err := journal.TaskRefs(f.ctx, f.journal())
		require.NoError(t, err)
		require.NoError(t, gitcmd.NewCommand("update-ref").AddDynamicArguments("refs/anorak/tasks/stray", storeRefs["refs/anorak/tasks/stray"]).WithRepo(f.repo).Run(f.ctx))
		require.NoError(t, anorak_model.SetAgentJournalStore(f.ctx, &anorak_model.AgentJournalStore{RepoID: f.repo.ID, State: anorak_model.AgentJournalCopying}))
		require.NoError(t, migrateAgentJournals(f.ctx, f.repo.ID))
		count, err := db.GetEngine(f.ctx).Count(new(system_model.Notice))
		require.NoError(t, err)
		assert.EqualValues(t, 1, count, "never twice")
	})
	t.Run("a code ref that moved after the activation", func(t *testing.T) {
		f := newAgentsFixture(t)
		first, second := f.create(), f.create()
		f.makeLegacy()
		other := f.task(first).HeadCommit
		defer test.MockVariableValue(&afterJournalMigrationStep, func(step string) {
			if step == "activated" {
				require.NoError(t, gitcmd.NewCommand("update-ref").AddDynamicArguments(agent.TaskRef(second), other).WithRepo(f.repo).Run(f.ctx))
			}
		})()
		require.NoError(t, migrateAgentJournals(f.ctx, f.repo.ID))
		codeRefs, err := journal.TaskRefs(f.ctx, f.repo)
		require.NoError(t, err)
		assert.Equal(t, map[string]string{agent.TaskRef(second): other}, codeRefs, "is left for the admin, never deleted")
	})
}

func TestAgentJournalMigrationCarriesDamageOver(t *testing.T) {
	f := newAgentsFixture(t)
	first, second := f.create(), f.create()
	f.makeLegacy()
	f.dropCodeRef(second) // history with no journal
	require.NoError(t, gitcmd.NewCommand("update-ref").AddDynamicArguments("refs/anorak/tasks/stray", f.task(first).HeadCommit).WithRepo(f.repo).Run(f.ctx))
	blob, _, blobErr := gitcmd.NewCommand("hash-object", "-w", "--stdin").WithRepo(f.repo).WithStdinBytes([]byte("not a commit")).RunStdString(f.ctx)
	require.NoError(t, blobErr)
	require.NoError(t, gitcmd.NewCommand("update-ref").AddDynamicArguments(agent.TaskRef(99), strings.TrimSpace(blob)).WithRepo(f.repo).Run(f.ctx))
	require.NoError(t, db.TruncateBeans(f.ctx, new(system_model.Notice)))

	require.NoError(t, migrateAgentJournals(f.ctx, f.repo.ID))
	assert.True(t, f.resolved().inStore, "the repo migrates")
	storeRefs, err := journal.TaskRefs(f.ctx, f.journal())
	require.NoError(t, err)
	assert.Contains(t, storeRefs, "refs/anorak/tasks/stray", "carried over as it was")
	assert.Contains(t, storeRefs, agent.TaskRef(99))
	var notices []*system_model.Notice
	require.NoError(t, db.GetEngine(f.ctx).Find(&notices))
	require.Len(t, notices, 1, "one notice for the repo")
	for _, damage := range []string{"refs/anorak/tasks/stray names no task journal", "task 99 breaks the journal layout", fmt.Sprintf("task %d has history but no journal", second)} {
		assert.Contains(t, notices[0].Description, damage)
	}
}

func TestAgentJournalMigrationNeverActivatesAnIncompleteCopy(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	f.makeLegacy()
	defer test.MockVariableValue(&afterJournalMigrationStep, func(step string) {
		if step == "copied" { // the copy's objects go missing, packed or loose
			objects := filepath.Join(gitrepo.RepoLocalPath(f.journal()), "objects")
			packed, err := filepath.Glob(filepath.Join(objects, "pack", "*"))
			require.NoError(t, err)
			loose, err := filepath.Glob(filepath.Join(objects, "[0-9a-f][0-9a-f]"))
			require.NoError(t, err)
			require.NotEmpty(t, append(packed, loose...))
			for _, path := range append(packed, loose...) {
				require.NoError(t, os.RemoveAll(path))
			}
		}
	})()
	if err := migrateAgentJournals(f.ctx, f.repo.ID); err != nil {
		assert.False(t, f.resolved().inStore, "the journals stay in the code repo")
	} else { // an older git's second fetch takes the missing objects again, which makes the copy whole first
		require.True(t, f.resolved().inStore)
		require.NoError(t, gitcmd.NewCommand("fsck", "--connectivity-only", "--no-dangling").WithRepo(f.journal()).Run(f.ctx), "an activated store holds every object")
	}
	f.must(index, AgentCommand{Op: OpComment, Text: "still works"})
}

func TestAgentJournalMigrationSkipsPullMirrors(t *testing.T) {
	f := newAgentsFixture(t)
	f.create()
	f.makeLegacy()
	_, err := db.GetEngine(f.ctx).Table("repository").Where("id = ?", f.repo.ID).Update(map[string]any{"is_mirror": true})
	require.NoError(t, err)
	require.NoError(t, migrateAgentJournals(f.ctx, f.repo.ID))
	assert.NoDirExists(t, gitrepo.RepoLocalPath(f.journal()), "a mirror fetches its upstream's refs again")
}

func TestAgentJournalMigrationCandidates(t *testing.T) {
	f := newAgentsFixture(t)
	f.create()
	f.makeLegacy()
	defer test.MockVariableValue(&migrateSweepBatch, 2)()
	sweep := func() []int64 {
		ids, err := journalMigrationCandidates(f.ctx)
		require.NoError(t, err)
		return ids
	}
	migrateSweepCursor.Store(f.repo.ID)
	assert.Contains(t, sweep(), f.repo.ID, "a repo with tasks not recorded in its store, wherever the sweep is")

	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID)) // its agent rows lost
	migrateSweepCursor.Store(0)
	assert.Contains(t, sweep(), f.repo.ID, "the sweep finds it all the same")
	assert.Positive(t, migrateSweepCursor.Load(), "and goes on from where it stopped")
	for range 1000 {
		if migrateSweepCursor.Load() == 0 {
			break
		}
		sweep()
	}
	assert.Zero(t, migrateSweepCursor.Load(), "starting over after the last repo")
	require.NoError(t, migrateAgentJournals(f.ctx, f.repo.ID))
	assert.True(t, f.resolved().inStore)
	migrateSweepCursor.Store(f.repo.ID)
	assert.NotContains(t, sweep(), f.repo.ID, "a migrated repo is a candidate only for the sweep")
}
