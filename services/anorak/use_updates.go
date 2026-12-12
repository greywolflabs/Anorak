// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
)

// UseUpdate is what a pinned use's pipeline repo has promoted since its version.
type UseUpdate struct {
	From  *Version   // the pinned version
	To    *Version   // production's newest
	Newer []*Version // the versions after From that change the pipeline (versionAffects), newest first
}

// Pending reports whether newer versions change the use's pipeline.
func (u UseUpdate) Pending() bool { return len(u.Newer) > 0 }

// PendingUseUpdate is what production has that a pinned use doesn't; nothing is pending for a use that follows
// production or a tag, runs the newest version, or stays on a version that's no longer in the history.
func PendingUseUpdate(ctx context.Context, ciRepo *repo_model.Repository, t *anorak_model.Trigger) (UseUpdate, error) {
	if t.CIRefType != anorak_model.CIRefVersion {
		return UseUpdate{}, nil
	}
	commits, err := readVersions(ctx, ciRepo)
	if err != nil {
		return UseUpdate{}, err
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, ciRepo)
	if err != nil {
		return UseUpdate{}, err
	}
	defer closer.Close()
	return pendingUseUpdate(ctx, ciRepo, gitRepo, commits, t, map[string]map[string]bool{})
}

// PendingUseUpdates is PendingUseUpdate for several uses of one pipeline repo, which it reads once. Each Ask me use's
// offer is brought in line on the way, so an offer a failed refresh left behind heals when the list is shown.
func PendingUseUpdates(ctx context.Context, ciRepo *repo_model.Repository, uses []*anorak_model.Trigger) (map[int64]UseUpdate, error) {
	out := make(map[int64]UseUpdate, len(uses))
	commits, err := readVersions(ctx, ciRepo)
	if err != nil {
		return nil, err
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, ciRepo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	reaches := map[string]map[string]bool{}
	for _, t := range uses {
		u, err := pendingUseUpdate(ctx, ciRepo, gitRepo, commits, t, reaches)
		if err != nil {
			return nil, err
		}
		out[t.ID] = u
		if asksUpdates(t) {
			healOffer(ctx, t, u)
		}
	}
	return out, nil
}

// healOffer sets a use's offer to what's pending when the stored one differs, as a refresh would have.
func healOffer(ctx context.Context, t *anorak_model.Trigger, u UseUpdate) {
	to := ""
	if u.Pending() {
		to = u.To.Commit
	}
	old, err := anorak_model.GetPipelineUpdate(ctx, t.ID)
	if err != nil {
		log.Error("%s GetPipelineUpdate(%d): %v", logPrefix, t.ID, err)
		return
	}
	if old == nil && to == "" || old != nil && old.ToCommit == to {
		return
	}
	refreshUseOffer(ctx, t) // under the lock, from production as it is now
}

// pendingUseUpdate is PendingUseUpdate on versions already read, with the reach of each pipeline file kept in reaches.
func pendingUseUpdate(ctx context.Context, ciRepo *repo_model.Repository, gitRepo *git.Repository, commits []versionCommit, t *anorak_model.Trigger, reaches map[string]map[string]bool) (UseUpdate, error) {
	at := slices.IndexFunc(commits, func(c versionCommit) bool { return c.sha == t.CIRef })
	if t.CIRefType != anorak_model.CIRefVersion || at <= 0 {
		return UseUpdate{}, nil
	}
	file := t.PipelineFile()
	reach, ok := reaches[file]
	if !ok {
		reach = pipelineReach(ctx, gitRepo, commits[0].sha, file)
		reaches[file] = reach
	}
	var u UseUpdate
	for i, c := range commits[:at] {
		if versionAffects(c.files, reach) {
			u.Newer = append(u.Newer, versionOf(c, len(commits)-i))
		}
	}
	if !u.Pending() {
		return UseUpdate{}, nil
	}
	u.From, u.To = versionOf(commits[at], len(commits)-at), versionOf(commits[0], len(commits))
	return u, fillVersionPeople(ctx, ciRepo, append([]*Version{u.From, u.To}, u.Newer...))
}

// offerUseUpdates moves the offers of a pipeline repo's Ask me uses to its production, after production moved: one
// for each use whose pipeline newer versions change, none for the others.
func offerUseUpdates(ctx context.Context, ciRepo *repo_model.Repository) {
	triggers, err := anorak_model.TriggersOfCIRepo(ctx, ciRepo.ID)
	if err == nil {
		err = offerUpdates(ctx, ciRepo, slices.DeleteFunc(triggers, func(t *anorak_model.Trigger) bool { return !asksUpdates(t) }))
	}
	if err != nil {
		log.Error("%s offer the updates of %s: %v", logPrefix, ciRepo.FullName(), err)
	}
}

// refreshUseOffer brings one use's offer in line with what it is now, after it was saved.
func refreshUseOffer(ctx context.Context, t *anorak_model.Trigger) {
	var err error
	if asksUpdates(t) {
		var ciRepo *repo_model.Repository
		if ciRepo, err = repo_model.GetRepositoryByID(ctx, t.CIRepoID); err == nil {
			err = offerUpdates(ctx, ciRepo, []*anorak_model.Trigger{t})
		}
	} else {
		err = setOffer(ctx, t, "")
	}
	if err != nil && !repo_model.IsErrRepoNotExist(err) {
		log.Error("%s refresh the update offer of trigger %d: %v", logPrefix, t.ID, err)
	}
}

// setOffer offers toCommit to a use, or withdraws its offer for "", telling its admins when that changes anything.
func setOffer(ctx context.Context, t *anorak_model.Trigger, toCommit string) error {
	old, err := anorak_model.GetPipelineUpdate(ctx, t.ID)
	if err != nil {
		return err
	}
	switch {
	case old == nil && toCommit == "", old != nil && old.ToCommit == toCommit:
		return nil
	case toCommit == "":
		err = anorak_model.DeletePipelineUpdate(ctx, t.ID)
	default:
		err = anorak_model.SetPipelineUpdate(ctx, &anorak_model.PipelineUpdate{TriggerID: t.ID, RepoID: t.RepoID, CIRepoID: t.CIRepoID, ToCommit: toCommit})
	}
	if err == nil {
		publishUpdateOffer(ctx, t)
	}
	return err
}

// offerUpdates offers production to each of a pipeline repo's Ask me uses while newer versions change its pipeline,
// and withdraws the offer otherwise. Production is read under a lock per pipeline repo, so an offer never moves back.
func offerUpdates(ctx context.Context, ciRepo *repo_model.Repository, uses []*anorak_model.Trigger) error {
	if len(uses) == 0 {
		return nil
	}
	release, err := globallock.Lock(ctx, fmt.Sprintf("anorak_update_offers:%d", ciRepo.ID))
	if err != nil {
		return err
	}
	defer release()
	commits, err := logVersionsNow(ctx, ciRepo)
	if err != nil {
		return err
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, ciRepo)
	if err != nil {
		return err
	}
	defer closer.Close()
	reaches := map[string]map[string]bool{}
	var errs []error
	for _, t := range uses {
		u, err := pendingUseUpdate(ctx, ciRepo, gitRepo, commits, t, reaches)
		if err == nil {
			to := ""
			if u.Pending() {
				to = u.To.Commit
			}
			err = setOffer(ctx, t, to)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// logVersionsNow is readVersions without the request's cache, for a head read under a lock.
func logVersionsNow(ctx context.Context, repo *repo_model.Repository) ([]versionCommit, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return nil, err
	}
	head, err := gitRepo.GetBranchCommitID(ctx, repo.DefaultBranch)
	closer.Close()
	if err != nil {
		return nil, err
	}
	return logVersions(ctx, repo, head)
}

// asksUpdates reports whether a use stays on a version and asks about newer ones.
func asksUpdates(t *anorak_model.Trigger) bool {
	return t.CIRefType == anorak_model.CIRefVersion && t.AskUpdates && t.Enabled && !t.IsFileOwned()
}

// UseUpdateFile is one file an update changes, as the update dialog shows it.
type UseUpdateFile struct {
	DraftChange
	Before   string `json:"before"`
	After    string `json:"after"`
	TooLarge bool   `json:"too_large,omitempty"` // shown without its lines
}

// maxUpdateFiles and maxUpdateFileSize bound what the update dialog reads.
const (
	maxUpdateFiles    = 20
	maxUpdateFileSize = 256 * 1024
)

// UseUpdateFiles are the files that change a use's pipeline between two versions (versionAffects), with their text
// before and after, at most maxUpdateFiles.
func UseUpdateFiles(ctx context.Context, ciRepo *repo_model.Repository, t *anorak_model.Trigger, from, to string) ([]UseUpdateFile, bool, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, ciRepo)
	if err != nil {
		return nil, false, err
	}
	defer closer.Close()
	changes, err := draftChanges(ctx, gitRepo, from, to, pipelineFile)
	if err != nil {
		return nil, false, err
	}
	reach := pipelineReach(ctx, gitRepo, to, t.PipelineFile())
	changes = slices.DeleteFunc(changes, func(c DraftChange) bool {
		return !versionAffects([]string{c.Path}, reach) && (c.From == "" || !versionAffects([]string{c.From}, reach))
	})
	more := len(changes) > maxUpdateFiles
	changes = changes[:min(len(changes), maxUpdateFiles)]
	fromCommit, err := gitRepo.GetCommit(ctx, from)
	if err != nil {
		return nil, false, err
	}
	toCommit, err := gitRepo.GetCommit(ctx, to)
	if err != nil {
		return nil, false, err
	}
	read := func(c *git.Commit, p string) (string, bool, error) { // the diff tree named it, so it is there
		entry, err := c.GetTreeEntryByPath(ctx, gitRepo, p)
		if err != nil {
			return "", false, err
		}
		if entry.Blob(gitRepo).Size(ctx) > maxUpdateFileSize {
			return "", true, nil
		}
		content, err := c.GetFileContent(ctx, gitRepo, p, maxUpdateFileSize)
		return content, false, err
	}
	out := make([]UseUpdateFile, 0, len(changes))
	for _, c := range changes {
		f := UseUpdateFile{DraftChange: c}
		var bigBefore, bigAfter bool
		if c.Op != "create" {
			if f.Before, bigBefore, err = read(fromCommit, cmp.Or(c.From, c.Path)); err != nil {
				return nil, false, err
			}
		}
		if c.Op != "delete" {
			if f.After, bigAfter, err = read(toCommit, c.Path); err != nil {
				return nil, false, err
			}
		}
		f.TooLarge = bigBefore || bigAfter
		if f.TooLarge {
			f.Before, f.After = "", ""
		}
		out = append(out, f)
	}
	return out, more, nil
}
