// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/git"
)

// A repo's journals are in its agents store once the code repo
// records the store's activation, and before that in the code repo while it holds task refs, until they are migrated.
// A repo with neither makes and activates its store with its first journal write.

// errJournalMissing is a repo whose journals can't be found where they must be: an activated store that is gone or
// isn't the repo's, a bound store holding journals nothing activated, or projected history with no journal at all.
var errJournalMissing = agentErr(http.StatusInternalServerError, "journal_missing", "the repo's agent journals are missing")

// agentJournal is where one operation reads and writes a repo's journals, resolved once for it. git is nil while the
// repo has no journal, which reads as no tasks until history shows a first write landed since. token is the code
// repo's activation record when it was resolved.
type agentJournal struct {
	code    *repo_model.Repository
	git     git.RepositoryFacade
	inStore bool
	token   string
}

// afterJournalRouting lets a test write between a resolution's routing read and the checks after it, and
// afterAgentJournalStep at a named step of an operation on the journals.
var (
	afterJournalRouting   func()
	afterAgentJournalStep func(step string)
)

func agentJournalStep(step string) {
	if afterAgentJournalStep != nil {
		afterAgentJournalStep(step)
	}
}

// maxJournalResolves bounds how often a resolution starts over because the routing changed under it, as a repo's
// first write changes it under a reader that takes no lock.
const maxJournalResolves = 3

// resolveAgentJournal finds the repo's journals. It never makes a store, and before it finds them missing it reads
// the routing again, starting over when it changed.
func resolveAgentJournal(ctx context.Context, repo *repo_model.Repository) (*agentJournal, error) {
	routing, err := journal.ReadRouting(ctx, repo)
	if err != nil {
		return nil, err
	}
	for range maxJournalResolves {
		if afterJournalRouting != nil {
			afterJournalRouting()
		}
		j, err := resolveAgentJournalAt(ctx, repo, routing)
		if !errors.Is(err, errJournalMissing) {
			return j, err
		}
		again, readErr := journal.ReadRouting(ctx, repo)
		if readErr != nil {
			return nil, readErr
		}
		if again == routing {
			return nil, err
		}
		routing = again
	}
	return nil, errAgentsBusy
}

// resolveAgentJournalAt finds the repo's journals with the routing it read.
func resolveAgentJournalAt(ctx context.Context, repo *repo_model.Repository, routing journal.Routing) (*agentJournal, error) {
	activated, err := routing.Activated()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errJournalMissing, err)
	}
	store := repo.AgentsStorageRepo()
	if activated {
		has, err := journal.CheckStoreOf(ctx, routing, store, repo.ID)
		if err != nil && !errors.Is(err, journal.ErrStoreMissing) && !errors.Is(err, journal.ErrStoreCollision) {
			return nil, err
		}
		if !has {
			return nil, fmt.Errorf("%w: the activated store: %w", errJournalMissing, err)
		}
		return &agentJournal{code: repo, git: store, inStore: true, token: routing.Activation}, nil
	}
	indexes, err := journal.List(ctx, repo)
	if err != nil {
		return nil, err
	}
	if len(indexes) > 0 {
		return &agentJournal{code: repo, git: repo, token: routing.Activation}, nil
	}
	if routing.Incarnation != "" {
		has, err := journal.CheckStoreOf(ctx, routing, store, repo.ID)
		if err != nil && !errors.Is(err, journal.ErrStoreMissing) && !errors.Is(err, journal.ErrStoreCollision) {
			return nil, err
		}
		if has {
			hasRefs, err := journal.HasRefs(ctx, store)
			if err != nil {
				return nil, err
			}
			if hasRefs {
				return nil, fmt.Errorf("%w: the store holds journals nothing activated", errJournalMissing)
			}
		}
	}
	history, err := anorak_model.HasAgentTaskHistory(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	if history {
		return nil, fmt.Errorf("%w: the projection has history", errJournalMissing)
	}
	return &agentJournal{code: repo, token: routing.Activation}, nil
}

// sync resolves again a journal resolved as none that met history, which a first write that landed since made, so
// the rest of the operation reads where it went.
func (j *agentJournal) sync(ctx context.Context) error {
	if j.git != nil {
		return nil
	}
	fresh, err := resolveAgentJournal(ctx, j.code)
	if err != nil {
		return err
	}
	if fresh.git == nil {
		return fmt.Errorf("%w: history without a journal", errJournalMissing)
	}
	*j = *fresh
	return nil
}

// activateAgentStore makes the repo's store, or adopts its own empty one, and activates it, for the repo's first
// journal write. The caller holds the repo's agent lock and resolved no journal.
func activateAgentStore(ctx context.Context, repo *repo_model.Repository) (*agentJournal, error) {
	store := repo.AgentsStorageRepo()
	if err := journal.CreateStore(ctx, repo, store, repo.ID, repo.ObjectFormatName); err != nil {
		return nil, err
	}
	routing, err := journal.ReadRouting(ctx, repo)
	if err != nil {
		return nil, err
	}
	if err := journal.Activate(ctx, repo, routing.Incarnation, journal.ManifestDigest(nil)); err != nil {
		return nil, err
	}
	return resolveAgentJournal(ctx, repo)
}

// recordAgentJournal brings the repo's bookkeeping row up to a store journal it resolved, except a row a migration
// still finishes, which it records itself once done. The caller holds the repo's agent lock.
func recordAgentJournal(ctx context.Context, repo *repo_model.Repository, j *agentJournal) error {
	if !j.inStore {
		return nil
	}
	routing, err := journal.ReadRouting(ctx, repo)
	if err != nil {
		return err
	}
	row := &anorak_model.AgentJournalStore{RepoID: repo.ID, State: anorak_model.AgentJournalInStore, Incarnation: routing.Incarnation, ManifestDigest: j.digest()}
	saved, has, err := anorak_model.GetAgentJournalStore(ctx, repo.ID)
	if err != nil || has && (saved.State == anorak_model.AgentJournalCopying ||
		saved.State == row.State && saved.Incarnation == row.Incarnation && saved.ManifestDigest == row.ManifestDigest) {
		return err
	}
	return anorak_model.SetAgentJournalStore(ctx, row)
}

// digest is the manifest digest the activation record names.
func (j *agentJournal) digest() string {
	if fields := strings.Fields(j.token); len(fields) == 3 {
		return fields[2]
	}
	return ""
}

func (j *agentJournal) head(ctx context.Context, index int64) (string, error) {
	if j.git == nil {
		return "", nil
	}
	return journal.Head(ctx, j.git, index)
}

func (j *agentJournal) heads(ctx context.Context) (map[int64]string, error) {
	if j.git == nil {
		return map[int64]string{}, nil
	}
	return journal.Heads(ctx, j.git)
}

func (j *agentJournal) list(ctx context.Context) ([]int64, error) {
	if j.git == nil {
		return nil, nil
	}
	return journal.List(ctx, j.git)
}

// moved reports whether the repo's journals moved since j was resolved, resolving j again in place when they did.
func (j *agentJournal) moved(ctx context.Context) (bool, error) {
	routing, err := journal.ReadRouting(ctx, j.code)
	if err != nil || routing.Activation == j.token {
		return false, err
	}
	fresh, err := resolveAgentJournal(ctx, j.code)
	if err != nil {
		return false, err
	}
	before := j.inStore
	*j = *fresh
	return j.inStore != before, nil
}

// changedSince reports whether the repo's routing differs from the activation start an operation began with,
// resolving j again in place when it does, however the operation moved j meanwhile.
func (j *agentJournal) changedSince(ctx context.Context, start string) (bool, error) {
	routing, err := journal.ReadRouting(ctx, j.code)
	if err != nil || routing.Activation == start {
		return false, err
	}
	fresh, err := resolveAgentJournal(ctx, j.code)
	if err != nil {
		return false, err
	}
	*j = *fresh
	return true, nil
}

// stably runs op, which enumerates or catches up the repo's tasks in j, again in the journals' new place while they
// moved under it, so a migration never makes a task look absent.
func (j *agentJournal) stably(ctx context.Context, op func() error) error {
	for range maxJournalResolves {
		start := j.token
		if err := op(); err != nil {
			return err
		}
		if changed, err := j.changedSince(ctx, start); err != nil || !changed {
			return err
		}
	}
	return errAgentsBusy
}

// read and readUntil read a task the caller knows of, so they sync a journal resolved as none first.
func (j *agentJournal) read(ctx context.Context, index int64, since string, sinceSeq int64) ([]journal.Commit, error) {
	if err := j.sync(ctx); err != nil {
		return nil, err
	}
	return journal.Read(ctx, j.git, index, since, sinceSeq)
}

func (j *agentJournal) readUntil(ctx context.Context, index int64, since string, sinceSeq, until int64) ([]journal.Commit, error) {
	if err := j.sync(ctx); err != nil {
		return nil, err
	}
	return journal.ReadUntil(ctx, j.git, index, since, sinceSeq, until)
}

// facade is the journal's git repo, for reading a commit the caller knows of directly.
func (j *agentJournal) facade(ctx context.Context) (git.RepositoryFacade, error) {
	if err := j.sync(ctx); err != nil {
		return nil, err
	}
	return j.git, nil
}
