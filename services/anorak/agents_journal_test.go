// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"os"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentJournalsLandInTheStore(t *testing.T) {
	f := newAgentsFixture(t)
	assert.Nil(t, f.resolved().git, "a repo without tasks has no journal")
	assert.NoDirExists(t, gitrepo.RepoLocalPath(f.journal()), "and reading makes no store")

	index := f.create()
	head, err := journal.Head(f.ctx, f.journal(), index)
	require.NoError(t, err)
	assert.Equal(t, f.task(index).HeadCommit, head)
	codeRefs, err := journal.List(f.ctx, f.repo)
	require.NoError(t, err)
	assert.Empty(t, codeRefs, "nothing in the code repo")
	row, has, err := anorak_model.GetAgentJournalStore(f.ctx, f.repo.ID)
	require.NoError(t, err)
	require.True(t, has)
	assert.Equal(t, anorak_model.AgentJournalInStore, row.State)
	assert.Equal(t, journal.ManifestDigest(nil), row.ManifestDigest)

	unset := func(key string) {
		require.NoError(t, gitcmd.NewCommand("config", "--local", "--unset").AddDynamicArguments(key).WithRepo(f.repo).Run(f.ctx))
	}
	_, err = resolveAgentJournal(f.ctx, f.repo)
	require.NoError(t, err)
	path := gitrepo.RepoLocalPath(f.journal())
	require.NoError(t, os.Rename(path, path+".away"))
	_, err = f.run(index, AgentCommand{Op: OpComment, Text: "hello"})
	require.ErrorIs(t, err, errJournalMissing, "an activated store that is gone")
	assert.NoDirExists(t, path, "is never made again")
	require.NoError(t, os.Rename(path+".away", path))
	require.NoError(t, gitcmd.NewCommand("config", "--local").AddDynamicArguments("anorak.journalstore", "1 another "+journal.ManifestDigest(nil)).WithRepo(f.repo).Run(f.ctx))
	_, err = resolveAgentJournal(f.ctx, f.repo)
	require.ErrorIs(t, err, errJournalMissing, "an activation naming another store")
	unset("anorak.journalstore")
	_, err = resolveAgentJournal(f.ctx, f.repo)
	require.ErrorIs(t, err, errJournalMissing, "a bound store holding journals nothing activated")
	require.NoError(t, os.RemoveAll(gitrepo.RepoLocalPath(f.journal())))
	unset("anorak.agentsincarnation")
	_, err = f.run(index, AgentCommand{Op: OpComment, Text: "hello"})
	require.ErrorIs(t, err, errJournalMissing, "history with no journal is never an empty one")
	assert.NoDirExists(t, gitrepo.RepoLocalPath(f.journal()))
}

// makeLegacy makes the repo one whose journals were written before the store: its task refs in the code repo, and
// no store.
func (f *agentsFixture) makeLegacy() {
	t := f.t
	_, _, fetchErr := gitcmd.NewCommand("fetch", "--quiet").AddDynamicArguments(gitrepo.RepoLocalPath(f.journal()), "refs/anorak/*:refs/anorak/*").WithRepo(f.repo).RunStdString(f.ctx)
	require.NoError(t, fetchErr)
	require.NoError(t, os.RemoveAll(gitrepo.RepoLocalPath(f.journal())))
	for _, key := range []string{"anorak.agentsincarnation", "anorak.journalstore"} {
		require.NoError(t, gitcmd.NewCommand("config", "--local", "--unset").AddDynamicArguments(key).WithRepo(f.repo).Run(f.ctx))
	}
	_, err := db.GetEngine(f.ctx).Where("repo_id = ?", f.repo.ID).Delete(new(anorak_model.AgentJournalStore))
	require.NoError(t, err)
}

// migrate moves a legacy repo's journals into the store, which it activates, and only then out of the code repo.
func (f *agentsFixture) migrate() {
	require.NoError(f.t, migrateAgentJournals(f.ctx, f.repo.ID))
}

func (f *agentsFixture) copyAndActivate() map[int64]string {
	t := f.t
	require.NoError(t, journal.CreateStore(f.ctx, f.repo, f.journal(), f.repo.ID, f.repo.ObjectFormatName))
	_, _, fetchErr := gitcmd.NewCommand("fetch", "--quiet").AddDynamicArguments(gitrepo.RepoLocalPath(f.repo), "refs/anorak/*:refs/anorak/*").WithRepo(f.journal()).RunStdString(f.ctx)
	require.NoError(t, fetchErr)
	heads, err := journal.Heads(f.ctx, f.repo)
	require.NoError(t, err)
	routing, err := journal.ReadRouting(f.ctx, f.repo)
	require.NoError(t, err)
	require.NoError(t, journal.Activate(f.ctx, f.repo, routing.Incarnation, journal.ManifestDigest(heads)))
	return heads
}

func (f *agentsFixture) dropCodeRef(index int64) {
	require.NoError(f.t, gitcmd.NewCommand("update-ref", "-d").AddDynamicArguments(agent.TaskRef(index)).WithRepo(f.repo).Run(f.ctx))
}

func TestAgentJournalsStayInALegacyCodeRepo(t *testing.T) {
	f := newAgentsFixture(t)
	first := f.create()
	f.makeLegacy()

	second := f.create()
	for _, index := range []int64{first, second} {
		head, err := journal.Head(f.ctx, f.repo, index)
		require.NoError(t, err)
		assert.Equal(t, f.task(index).HeadCommit, head)
	}
	assert.NoDirExists(t, gitrepo.RepoLocalPath(f.journal()), "until a migration moves them")
	_, has, err := anorak_model.GetAgentJournalStore(f.ctx, f.repo.ID)
	require.NoError(t, err)
	assert.False(t, has)
}

func TestAgentJournalReaderDuringTheFirstWrite(t *testing.T) {
	for name, bound := range map[string]bool{"before the store is bound": false, "once it is bound": true} {
		t.Run(name, func(t *testing.T) {
			f := newAgentsFixture(t)
			if bound {
				require.NoError(t, journal.CreateStore(f.ctx, f.repo, f.journal(), f.repo.ID, f.repo.ObjectFormatName))
			}
			var index int64
			defer test.MockVariableValue(&afterJournalRouting, func() {
				afterJournalRouting = nil // the write's own resolutions run straight through
				index = f.create()
			})()
			j, err := resolveAgentJournal(f.ctx, f.repo) // a reader that read the routing just before the write
			require.NoError(t, err)
			head, err := j.head(f.ctx, index)
			require.NoError(t, err)
			assert.Equal(t, f.task(index).HeadCommit, head)
		})
	}
}

func TestAgentJournalRecovery(t *testing.T) {
	assertInStore := func(f *agentsFixture, index int64) {
		head, err := journal.Head(f.ctx, f.journal(), index)
		require.NoError(t, err)
		assert.Equal(t, f.task(index).HeadCommit, head)
		row, has, err := anorak_model.GetAgentJournalStore(f.ctx, f.repo.ID)
		require.NoError(t, err)
		require.True(t, has)
		assert.Equal(t, anorak_model.AgentJournalInStore, row.State)
	}
	t.Run("a store bound but never activated", func(t *testing.T) {
		f := newAgentsFixture(t)
		require.NoError(t, journal.CreateStore(f.ctx, f.repo, f.journal(), f.repo.ID, f.repo.ObjectFormatName)) // a crash before activation
		assert.Nil(t, f.resolved().git)
		assertInStore(f, f.create())
	})
	t.Run("a store activated but empty, without its row", func(t *testing.T) {
		f := newAgentsFixture(t)
		require.NoError(t, journal.CreateStore(f.ctx, f.repo, f.journal(), f.repo.ID, f.repo.ObjectFormatName))
		routing, err := journal.ReadRouting(f.ctx, f.repo)
		require.NoError(t, err)
		require.NoError(t, journal.Activate(f.ctx, f.repo, routing.Incarnation, journal.ManifestDigest(nil))) // a crash before the first append
		assert.True(t, f.resolved().inStore)
		index := f.create()
		assertInStore(f, index)
		_, err = db.GetEngine(f.ctx).Where("repo_id = ?", f.repo.ID).Delete(new(anorak_model.AgentJournalStore))
		require.NoError(t, err)
		f.must(index, AgentCommand{Op: OpComment, Text: "hello"})
		assertInStore(f, index)
	})
}

func TestAgentJournalReadAfterTheFirstWrite(t *testing.T) {
	f := newAgentsFixture(t)
	read, replay := f.resolved(), f.resolved()
	require.Nil(t, read.git)
	index := f.create() // after both resolved the repo as without journals

	task, _, err := catchUpTask(f.ctx, f.repo, read, index)
	require.NoError(t, err)
	events, next, err := listAgentEventsUntil(f.ctx, read, task, 0, task.HeadSeq, 0)
	require.NoError(t, err)
	assert.Len(t, events, int(task.HeadSeq), "the events, not an empty page")
	assert.Zero(t, next)
	result, err := resultFromCommit(f.ctx, replay, index, task.HeadCommit)
	require.NoError(t, err)
	assert.Equal(t, task.HeadSeq, result.Seq)
}

func TestAgentJournalVanishedRefIsDamage(t *testing.T) {
	for name, notice := range map[string]func(f *agentsFixture) error{
		"a fence":   func(f *agentsFixture) error { return catchUpRepoAgentTasks(f.ctx, f.repo.ID) },
		"reconcile": func(f *agentsFixture) error { return catchUpChangedTasks(f.ctx) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newAgentsFixture(t)
			index := f.create()
			require.NoError(t, gitcmd.NewCommand("update-ref", "-d").AddDynamicArguments(agent.TaskRef(index)).WithRepo(f.journal()).Run(f.ctx))
			require.NoError(t, notice(f))
			assert.True(t, f.task(index).Damaged, "a task whose ref is gone")
			_, err := f.run(index, AgentCommand{Op: OpComment, Text: "hello"})
			require.ErrorIs(t, err, errAgentsDamaged)
			_, _, err = ListAgentEvents(f.ctx, f.repo, index, 0, 0)
			require.Error(t, err, "never an empty history")
		})
	}
}

func TestAgentJournalMovedUnderAReader(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	_, err := db.GetEngine(f.ctx).Table(new(anorak_model.AgentTask)).Where("repo_id = ? AND `index` = ?", f.repo.ID, index).Update(map[string]any{"published_seq": 0})
	require.NoError(t, err) // its events still to publish
	f.makeLegacy()
	j, publish, page := f.resolved(), f.resolved(), f.resolved()
	require.False(t, j.inStore)

	f.migrate()

	task, _, err := catchUpTask(f.ctx, f.repo, j, index)
	require.NoError(t, err)
	assert.False(t, task.Damaged, "the reader follows the journals, not the ref it lost")
	assert.True(t, j.inStore)
	events, _, err := listAgentEventsUntil(f.ctx, page, task, 0, task.HeadSeq, 0)
	require.NoError(t, err)
	assert.Len(t, events, int(task.HeadSeq))
	pub := &recordingPublisher{}
	defer test.MockVariableValue[AgentPublisher](&agentPublisher, pub)()
	require.NoError(t, publishAgentTask(f.ctx, f.repo, publish, task))
	assert.Len(t, pub.seqs, int(task.HeadSeq), "every event is published")
	assert.Equal(t, task.HeadSeq, f.task(index).PublishedSeq)
}

func TestAgentJournalRebuildAcrossAMigration(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	f.makeLegacy()
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID)) // a lost database
	rebuild, lookup, list := f.resolved(), f.resolved(), f.resolved()
	require.False(t, rebuild.inStore)
	f.migrate() // under a rebuild that already resolved the code repo

	task, _, err := catchUpTask(f.ctx, f.repo, lookup, index)
	require.NoError(t, err)
	require.NotNil(t, task, "a task with no projection is looked for where the journals went")
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))
	require.NoError(t, catchUpAgentTasksIn(f.ctx, f.repo, list))
	assert.Equal(t, "Add dark mode", f.task(index).Title, "and listed from there")
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))
	require.NoError(t, rebuildAgentTasks(f.ctx, f.repo, rebuild))
	assert.Equal(t, "Add dark mode", f.task(index).Title, "and rebuilt from there")
}

func TestAgentJournalCleanupUnderARebuildOrCatchUp(t *testing.T) {
	setup := func(t *testing.T) (*agentsFixture, int64, int64, *agentJournal) {
		f := newAgentsFixture(t)
		first, second := f.create(), f.create()
		f.makeLegacy()
		require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID)) // a lost database
		j := f.resolved()
		f.copyAndActivate()
		return f, first, second, j
	}
	dropAt := func(f *agentsFixture, at string, index int64) func() {
		return test.MockVariableValue(&afterAgentJournalStep, func(step string) {
			if step == at {
				afterAgentJournalStep = nil
				f.dropCodeRef(index)
			}
		})
	}
	t.Run("a rebuild that caught up a task in the store meanwhile", func(t *testing.T) {
		f, first, second, j := setup(t)
		f.dropCodeRef(second) // before the rebuild lists the code repo
		defer dropAt(f, "listed", first)()
		require.NoError(t, rebuildAgentTasks(f.ctx, f.repo, j))
		assert.Equal(t, "Add dark mode", f.task(first).Title)
		assert.Equal(t, "Add dark mode", f.task(second).Title, "a task the cleanup took before the listing")
	})
	t.Run("a catch-up between its reads of the head", func(t *testing.T) {
		f, first, _, j := setup(t)
		defer dropAt(f, "head", first)()
		task, _, err := catchUpTask(f.ctx, f.repo, j, first)
		require.NoError(t, err)
		require.NotNil(t, task)
	})
}

func TestAgentJournalCreateReplayAcrossAMigration(t *testing.T) {
	f := newAgentsFixture(t)
	f.create()
	create := AgentCommand{Op: OpCreate, IdempotencyKey: "once", Title: "Add dark mode", BaseBranch: "master", Engine: "claude", Text: "plan it"}
	second := f.must(0, create).Index
	f.makeLegacy()
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID)) // a lost database, receipts and index allocator too
	require.NoError(t, anorak_model.SetAgentRepoHost(f.ctx, f.repo.ID, 1))
	defer test.MockVariableValue(&afterAgentJournalStep, func(step string) {
		if step == "resolved" {
			afterAgentJournalStep = nil
			f.migrate() // after the retry's lookup resolved the code repo
		}
	})()

	replay := f.must(0, create)
	assert.Equal(t, second, replay.Index, "the retry finds the task its first try made, not a new one")
	assert.True(t, replay.Replayed)
}
