// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/services/cron"

	"xorm.io/builder"
)

// Journals a repo's code repo held before its agents store existed move into the store in the background
//, also while agents are off, as docs/anorak/agents.md ("Git
// layout") says: copied as they are, checked, activated, and only then removed from the code repo.

var registerMigrateAgentJournalsTask = func() error {
	return cron.RegisterTask("anorak_migrate_agent_journals", &cron.BaseConfig{Enabled: true, RunAtStart: true, Schedule: "@every 10m"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error {
			return MigrateAgentJournals(ctx)
		})
}

// migrateSweepBatch bounds the repos one pass looks at besides those a crash left half migrated, so a large instance
// is swept a part at a time; migrateSweepCursor is the last repo ID the sweep looked at.
var (
	migrateSweepBatch  = 200
	migrateSweepCursor atomic.Int64
)

// afterJournalMigrationStep lets a test act at a named step of a repo's migration.
var afterJournalMigrationStep func(step string)

func journalMigrationStep(step string) {
	if afterJournalMigrationStep != nil {
		afterJournalMigrationStep(step)
	}
}

// maxDamageListed bounds the damage one notice names.
const maxDamageListed = 50

// MigrateAgentJournals moves the journals of the repos a crash left half migrated, of those whose tasks aren't recorded
// in their store yet, and of the sweep's next repos, which finds those whose agent rows are gone.
func MigrateAgentJournals(ctx context.Context) error {
	ids, err := journalMigrationCandidates(ctx)
	if err != nil {
		return err
	}
	var failed []error
	for _, id := range ids {
		if err := migrateAgentJournals(ctx, id); err != nil {
			log.Error("Migrating the agent journals of repo %d: %v", id, err)
			failed = append(failed, err)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("the agent journals of %d repos didn't migrate, the first: %w", len(failed), failed[0])
	}
	return nil
}

func journalMigrationCandidates(ctx context.Context) ([]int64, error) {
	inStore := builder.Select("repo_id").From("anorak_agent_journal_store").Where(builder.Eq{"state": anorak_model.AgentJournalInStore})
	var known []int64
	if err := db.GetEngine(ctx).Table(new(anorak_model.AgentTask)).Where(builder.NotIn("repo_id", inStore)).Distinct("repo_id").Find(&known); err != nil {
		return nil, err
	}
	var pending []int64
	if err := db.GetEngine(ctx).Table(new(anorak_model.AgentJournalStore)).Where("state <> ?", anorak_model.AgentJournalInStore).Cols("repo_id").Find(&pending); err != nil {
		return nil, err
	}
	var batch []int64
	if err := db.GetEngine(ctx).Table(new(repo_model.Repository)).Where("id > ? AND is_mirror = ?", migrateSweepCursor.Load(), false).
		OrderBy("id").Limit(migrateSweepBatch).Cols("id").Find(&batch); err != nil {
		return nil, err
	}
	if len(batch) < migrateSweepBatch {
		migrateSweepCursor.Store(0)
	} else {
		migrateSweepCursor.Store(batch[len(batch)-1])
	}
	return slices.Compact(slices.Sorted(slices.Values(slices.Concat(known, pending, batch)))), nil
}

// journalMigration is what a repo's migration has left to do.
type journalMigration int

const (
	migrationDone   journalMigration = iota
	migrationCopy                    // copy, check and activate, then finish
	migrationFinish                  // the store is activated: clean up, report and record
)

// migrateAgentJournals moves one repo's journals. It holds the owner's lock and the repo's migration lock throughout,
// so no rename of either, transfer or deletion moves the store while it is filled, and the repo's agent lock only to
// make the store and to activate and clean up, so the long copy never holds up agent writes, which go on landing in
// the code repo until the activation and are copied again under that lock. The repo stays recorded as copying until
// its damage is reported and its size counted, so a crash after the activation is finished by the next pass too.
func migrateAgentJournals(ctx context.Context, repoID int64) error {
	repo, err := repo_model.GetRepositoryByID(ctx, repoID)
	if repo_model.IsErrRepoNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if repo.IsMirror { // it fetches upstream's refs/anorak/* again as plain remote data, and never runs agents
		return nil
	}
	row, has, err := anorak_model.GetAgentJournalStore(ctx, repo.ID)
	if err != nil {
		return err
	}
	pending := has && row.State != anorak_model.AgentJournalInStore
	refs, err := journal.TaskRefs(ctx, repo)
	if err != nil && !pending {
		log.Warn("Repo %d: its code repo can't be read for agent journals to migrate: %v", repo.ID, err)
		return nil // one git can't read has nothing to move, as a repo left half made has no git directory
	}
	if err != nil {
		return err
	}
	if len(refs) == 0 && !pending {
		if has {
			return nil
		}
		return recordActivatedJournal(ctx, repo) // so a repo whose row is gone leaves the candidates
	}
	releaseOwner, err := globallock.Lock(ctx, anorak_model.AgentOwnerLockKey(repo.OwnerID))
	if err != nil {
		return err
	}
	defer releaseOwner()
	release, err := globallock.Lock(ctx, anorak_model.AgentJournalMigrationLockKey(repo.ID))
	if err != nil {
		return err
	}
	defer release()
	fresh, err := repo_model.GetRepositoryByID(ctx, repo.ID)
	if repo_model.IsErrRepoNotExist(err) || err == nil && fresh.OwnerID != repo.OwnerID {
		return nil // gone, or moved to another owner, whose lock the next pass takes
	}
	if err != nil {
		return err
	}
	repo = fresh

	var todo journalMigration
	if err := globallock.LockAndDo(ctx, anorak_model.AgentRepoLockKey(repo.ID), func(ctx context.Context) error {
		todo, err = startJournalMigration(ctx, repo)
		return err
	}); err != nil || todo == migrationDone {
		return err
	}
	store := repo.AgentsStorageRepo()
	if todo == migrationCopy {
		if err := journal.CopyTaskRefs(ctx, repo, store); err != nil {
			return err
		}
		journalMigrationStep("copied")
	}
	damage, err := layoutDamage(ctx, store)
	if err != nil {
		return err
	}
	if err := globallock.LockAndDo(ctx, anorak_model.AgentRepoLockKey(repo.ID), func(ctx context.Context) error {
		if todo == migrationCopy {
			if err := activateMigratedJournals(ctx, repo); err != nil {
				return err
			}
			journalMigrationStep("activated")
		}
		missing, err := missingJournals(ctx, repo)
		if err != nil {
			return err
		}
		damage = append(damage, missing...)
		return cleanUpMigratedJournals(ctx, repo)
	}); err != nil {
		return err
	}
	if len(damage) > 0 {
		if err := reportJournalDamage(ctx, repo, damage); err != nil {
			return err
		}
	}
	if err := repo_module.UpdateRepoSize(ctx, repo); err != nil {
		return err
	}
	return recordActivatedJournal(ctx, repo)
}

// startJournalMigration makes the repo's store, or adopts its own empty one, for a repo whose code repo holds
// journals, and says what is left to do. The caller holds the repo's agent lock.
func startJournalMigration(ctx context.Context, repo *repo_model.Repository) (journalMigration, error) {
	routing, err := journal.ReadRouting(ctx, repo)
	if err != nil {
		return migrationDone, err
	}
	if activated, err := routing.Activated(); err != nil {
		return migrationDone, err
	} else if activated {
		return migrationFinish, nil
	}
	if refs, err := journal.TaskRefs(ctx, repo); err != nil {
		return migrationDone, err
	} else if len(refs) == 0 {
		return migrationDone, anorak_model.DeleteAgentJournalStore(ctx, repo.ID)
	}
	if err := anorak_model.SetAgentJournalStore(ctx, &anorak_model.AgentJournalStore{RepoID: repo.ID, State: anorak_model.AgentJournalCopying}); err != nil {
		return migrationDone, err
	}
	return migrationCopy, journal.CreateStore(ctx, repo, repo.AgentsStorageRepo(), repo.ID, repo.ObjectFormatName)
}

// activateMigratedJournals copies what agent writes added since the bulk copy, checks the store holds exactly the
// code repo's journals and every object they reach, and activates it. The caller holds the repo's agent lock.
func activateMigratedJournals(ctx context.Context, repo *repo_model.Repository) error {
	routing, err := journal.ReadRouting(ctx, repo)
	if err != nil {
		return err
	}
	store := repo.AgentsStorageRepo()
	if has, err := journal.CheckStoreOf(ctx, routing, store, repo.ID); err != nil || !has {
		return errors.Join(errors.New("the store went away during the migration"), err)
	}
	if activated, err := routing.Activated(); err != nil || activated {
		return errors.Join(errors.New("the store was activated during the migration"), err)
	}
	manifest, err := journal.TaskRefs(ctx, repo)
	if err != nil {
		return err
	}
	if err := journal.CopyTaskRefs(ctx, repo, store); err != nil {
		return err
	}
	if err := journal.VerifyTaskRefs(ctx, store, manifest); err != nil {
		return err
	}
	heads, err := journal.Heads(ctx, repo)
	if err != nil {
		return err
	}
	digest := journal.ManifestDigest(heads)
	if err := journal.MarkReady(ctx, store, repo.ID, routing.Incarnation, repo.ObjectFormatName, digest); err != nil {
		return err
	}
	return journal.Activate(ctx, repo, routing.Incarnation, digest)
}

// cleanUpMigratedJournals removes the code repo's journals the activated store holds, and leaves and logs any other.
// The caller holds the repo's agent lock.
func cleanUpMigratedJournals(ctx context.Context, repo *repo_model.Repository) error {
	left, err := journal.DropTaskRefs(ctx, repo, repo.AgentsStorageRepo())
	if err != nil {
		return err
	}
	if len(left) > 0 {
		log.Error("Repo %d keeps %d agent journal refs in its code repo that its store doesn't hold: %s", repo.ID, len(left), strings.Join(left, ", "))
	}
	return nil
}

// recordActivatedJournal records the repo as in its store once its store is activated.
func recordActivatedJournal(ctx context.Context, repo *repo_model.Repository) error {
	routing, err := journal.ReadRouting(ctx, repo)
	if err != nil {
		return err
	}
	if activated, err := routing.Activated(); err != nil || !activated {
		return err
	}
	_, rest, _ := strings.Cut(routing.Activation, " ")
	_, digest, _ := strings.Cut(rest, " ")
	return anorak_model.SetAgentJournalStore(ctx, &anorak_model.AgentJournalStore{RepoID: repo.ID, State: anorak_model.AgentJournalInStore, Incarnation: routing.Incarnation, ManifestDigest: digest})
}

// layoutDamage lists what the store carries over as it was: refs under refs/anorak/tasks/ that name no task journal,
// and tasks whose history breaks the layout. Damaged history takes no writes, so a copy that agent writes move on
// meanwhile still shows it. It names refs and task indexes only, never what a journal holds.
func layoutDamage(ctx context.Context, store git.RepositoryFacade) ([]string, error) {
	refs, err := journal.TaskRefs(ctx, store)
	if err != nil {
		return nil, err
	}
	var damage []string
	for _, ref := range slices.Sorted(maps.Keys(refs)) {
		index, err := strconv.ParseInt(strings.TrimPrefix(ref, agent.TaskRefPrefix+"tasks/"), 10, 64)
		if err != nil || index <= 0 || agent.TaskRef(index) != ref {
			damage = append(damage, ref+" names no task journal")
			continue
		}
		if _, err := journal.Read(ctx, store, index, "", 0); errors.Is(err, journal.ErrDamaged) {
			damage = append(damage, fmt.Sprintf("task %d breaks the journal layout", index))
		} else if err != nil {
			return nil, err
		}
	}
	return damage, nil
}

// missingJournals lists the repo's tasks with history but no journal in its store. The caller holds the repo's agent
// lock, so no task is created between the two reads.
func missingJournals(ctx context.Context, repo *repo_model.Repository) ([]string, error) {
	refs, err := journal.TaskRefs(ctx, repo.AgentsStorageRepo())
	if err != nil {
		return nil, err
	}
	var projected []int64
	if err := db.GetEngine(ctx).Table(new(anorak_model.AgentTask)).Where("repo_id = ? AND head_seq > 0", repo.ID).Cols("`index`").OrderBy("`index`").Find(&projected); err != nil {
		return nil, err
	}
	var missing []string
	for _, index := range projected {
		if _, has := refs[agent.TaskRef(index)]; !has {
			missing = append(missing, fmt.Sprintf("task %d has history but no journal", index))
		}
	}
	return missing, nil
}

// reportJournalDamage tells the site admins what a repo's migration carried over damaged, which stays readable as far
// as it is valid and takes no writes, as it did in the code repo. A pass that finishes a crashed one adds no second
// notice for the repo, also after a rename or transfer.
func reportJournalDamage(ctx context.Context, repo *repo_model.Repository, damage []string) error {
	prefix := fmt.Sprintf("Migrate agent journals of repo %d (", repo.ID)
	listed := damage[:min(len(damage), maxDamageListed)]
	desc := prefix + fmt.Sprintf("%s): moved to its store with damage carried over as it was: %s", repo.FullName(), strings.Join(listed, "; "))
	if more := len(damage) - len(listed); more > 0 {
		desc += fmt.Sprintf("; and %d more", more)
	}
	if has, err := db.GetEngine(ctx).Where("type = ? AND description LIKE ?", system_model.NoticeRepository, prefix+"%").Exist(new(system_model.Notice)); err != nil || has {
		return err
	}
	log.Warn("%s", desc)
	return system_model.CreateRepositoryNotice(desc)
}
