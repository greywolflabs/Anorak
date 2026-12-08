// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/git"
	"gitea.dev/services/audit"
)

// SetFleetRepo saves the CI repo whose runners/ folder holds the instance fleet's runner templates, 0 for none.
// anorak_model.ErrNotCIRepo when it isn't a CI repo. Only a change is recorded. It takes the fleet lock, so it never
// lands in the middle of an apply or a deploy.
func SetFleetRepo(ctx context.Context, doer *user_model.User, repoID int64) error {
	return anorak_model.WithFleet(ctx, func(ctx context.Context) error { return setFleetRepoLocked(ctx, doer, repoID) })
}

func setFleetRepoLocked(ctx context.Context, doer *user_model.User, repoID int64) error {
	old, err := anorak_model.GetFleetRepoID(ctx, 0)
	if err != nil {
		return err
	}
	var repo *repo_model.Repository
	if repoID != 0 {
		if repo, err = repo_model.GetRepositoryByID(ctx, repoID); repo_model.IsErrRepoNotExist(err) {
			return anorak_model.ErrNotCIRepo
		} else if err != nil {
			return err
		}
	}
	if err := anorak_model.SetFleetRepoID(ctx, 0, repoID); err != nil {
		return err
	}
	switch {
	case old == repoID:
	case repo == nil:
		audit.RecordAs(ctx, doer, audit_model.SystemAnorakFleetRepoClear, nil)
	default:
		audit.RecordAs(ctx, doer, audit_model.SystemAnorakFleetRepoSet, nil, "fleet_repo", repo.FullName(), "fleet_repo_id", repo.ID)
	}
	return nil
}

// FleetRepo is the instance fleet's CI repo, nil when none is saved. gone reports a saved one that was deleted or is
// no longer a CI repo, which an unmark or delete normally clears already.
func FleetRepo(ctx context.Context) (repo *repo_model.Repository, gone bool, _ error) {
	id, err := anorak_model.GetFleetRepoID(ctx, 0)
	if err != nil || id == 0 {
		return nil, false, err
	}
	repo, err = repo_model.GetRepositoryByID(ctx, id)
	if repo_model.IsErrRepoNotExist(err) {
		return nil, true, nil
	} else if err != nil {
		return nil, false, err
	}
	if is, err := anorak_model.IsPipelineRepo(ctx, id); err != nil {
		return nil, false, err
	} else if !is {
		return nil, true, nil
	}
	return repo, false, nil
}

// ReadFleet reads the fleet in runners/ on the repo's default branch, with the commit it read, "" for an empty repo.
// Problems in the files come back as runnerfleet.Errors.
func ReadFleet(ctx context.Context, repo *repo_model.Repository) (*runnerfleet.Fleet, string, error) {
	if repo.IsEmpty {
		fleet, _ := runnerfleet.Load(nil)
		return fleet, "", nil
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return nil, "", err
	}
	defer closer.Close()
	commit, err := gitRepo.GetBranchCommit(ctx, repo.DefaultBranch)
	if err != nil {
		return nil, "", err
	}
	return readFleetCommit(ctx, gitRepo, commit)
}

// readFleetCommit reads and checks the fleet in runners/ at a commit, as ReadFleet does
func readFleetCommit(ctx context.Context, gitRepo *git.Repository, commit *git.Commit) (*runnerfleet.Fleet, string, error) {
	sha := commit.ID.String()
	entries, err := fleetEntries(ctx, gitRepo, commit)
	if err != nil {
		return nil, sha, err
	}
	fleet, problems := runnerfleet.Load(entries)
	if problems != nil {
		return nil, sha, problems
	}
	if err := checkFleetRecipes(ctx, gitRepo, commit, fleet); err != nil {
		return nil, sha, err
	}
	return fleet, sha, nil
}

// Build context limits: a template's folder is sent to the builder whole
const (
	maxContextFiles = 1000
	maxContextBytes = 256 * 1024 * 1024
	maxContextDepth = 8
)

// checkFleetRecipes checks each containerfile template's build context folder and its Containerfile, and notes the
// folder's tree ID, which the template's source hash covers
func checkFleetRecipes(ctx context.Context, gitRepo *git.Repository, commit *git.Commit, fleet *runnerfleet.Fleet) error {
	var problems runnerfleet.Errors
	for _, t := range fleet.Templates {
		if t.Image.Containerfile == "" {
			continue
		}
		dir := runnerfleet.TemplatesDir + "/" + t.Name
		te, files, cerrs, err := fleetContext(ctx, gitRepo, commit, dir)
		if err != nil {
			return err
		}
		if problems = append(problems, cerrs...); len(cerrs) > 0 {
			continue
		}
		t.Context = te.ID.String()
		for _, f := range files {
			if f.Name() != t.Image.Containerfile {
				continue
			}
			data, err := f.Blob(gitRepo).GetBlobBytes(ctx, runnerfleet.MaxFileSize+1)
			if err != nil {
				return err
			}
			_, cfErrs := runnerfleet.CheckContainerfile(dir+"/"+f.Name(), data)
			problems = append(problems, cfErrs...)
		}
	}
	if len(problems) > 0 {
		return problems
	}
	return nil
}

// fleetContext lists a template's build context folder whole: regular files only, a link or submodule anywhere in it
// is refused, as is a folder over the limits
func fleetContext(ctx context.Context, gitRepo *git.Repository, commit *git.Commit, dir string) (*git.TreeEntry, git.Entries, runnerfleet.Errors, error) {
	te, err := commit.GetTreeEntryByPath(ctx, gitRepo, dir)
	if err != nil {
		return nil, nil, nil, err
	}
	all, err := te.Tree(ctx, gitRepo).ListEntriesRecursiveWithSize(ctx, gitRepo)
	if err != nil {
		return nil, nil, nil, err
	}
	var problems runnerfleet.Errors
	fail := func(file, format string, args ...any) {
		problems = append(problems, &runnerfleet.Error{File: file, Message: fmt.Sprintf(format, args...)})
	}
	var files git.Entries
	var total int64
	for _, e := range all {
		switch {
		case e.IsDir():
			continue
		case e.IsLink() || e.IsSubModule():
			fail(dir+"/"+e.Name(), "isn't a regular file: links and submodules aren't read here")
			continue
		case strings.Count(e.Name(), "/") >= maxContextDepth:
			fail(dir+"/"+e.Name(), "is more than %d folders deep", maxContextDepth)
			continue
		}
		total += e.GetSize(ctx, gitRepo)
		files = append(files, e)
	}
	if len(files) > maxContextFiles {
		fail(dir, "holds %d files, at most %d", len(files), maxContextFiles)
	}
	if total > maxContextBytes {
		fail(dir, "holds over 256 MiB")
	}
	return te, files, problems, nil
}

// fleetEntries lists runners/, runners/templates/ and each template's build context folder, one level each, reading
// the .yaml files of the first two. Each folder's size is checked by ID before it is parsed.
func fleetEntries(ctx context.Context, gitRepo *git.Repository, commit *git.Commit) ([]runnerfleet.Entry, error) {
	top, err := commit.GetTreeEntryByPath(ctx, gitRepo, runnerfleet.Dir)
	if git.IsErrNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	entries := []runnerfleet.Entry{{Path: runnerfleet.Dir, Kind: entryKind(top)}}
	if !top.IsDir() {
		return entries, nil
	}
	dirIDs := map[string]git.ObjectID{runnerfleet.Dir: top.ID}
	list := func(dir string, read bool) ([]runnerfleet.Entry, error) {
		if size, err := treeSize(gitRepo, dirIDs[dir]); err != nil {
			return nil, err
		} else if size > maxTreeSize {
			return nil, runnerfleet.Errors{{File: dir, Message: fmt.Sprintf("holds over %d entries", runnerfleet.MaxEntries)}}
		}
		tree, err := gitRepo.GetTree(ctx, dirIDs[dir].String())
		if err != nil {
			return nil, err
		}
		tes, err := tree.ListEntries(ctx, gitRepo)
		if err != nil {
			return nil, err
		}
		if len(tes) > runnerfleet.MaxEntries {
			return nil, runnerfleet.Errors{{File: dir, Message: fmt.Sprintf("holds over %d entries", runnerfleet.MaxEntries)}}
		}
		out := make([]runnerfleet.Entry, 0, len(tes))
		for _, te := range tes {
			e := runnerfleet.Entry{Path: dir + "/" + te.Name(), Kind: entryKind(te)}
			switch {
			case e.Kind == runnerfleet.EntryDir:
				dirIDs[e.Path] = te.ID
			case e.Kind != runnerfleet.EntryFile:
			case read && strings.HasSuffix(te.Name(), ".yaml"):
				data, err := te.Blob(gitRepo).GetBlobContent(ctx, runnerfleet.MaxFileSize+1)
				if err != nil {
					return nil, err
				}
				e.Data, e.Size = []byte(data), int64(len(data))
			case !read:
				e.Size = te.GetSize(ctx, gitRepo)
			}
			out = append(out, e)
		}
		return out, nil
	}
	top1, err := list(runnerfleet.Dir, true)
	if err != nil {
		return nil, err
	}
	entries = append(entries, top1...)
	var templates []runnerfleet.Entry
	for _, e := range top1 {
		if e.Path == runnerfleet.TemplatesDir && e.Kind == runnerfleet.EntryDir {
			if templates, err = list(runnerfleet.TemplatesDir, true); err != nil {
				return nil, err
			}
		}
	}
	entries = append(entries, templates...)
	files := map[string]bool{}
	for _, e := range templates {
		files[e.Path] = e.Kind == runnerfleet.EntryFile
	}
	for _, e := range templates {
		if e.Kind == runnerfleet.EntryDir && files[e.Path+".yaml"] {
			folder, err := list(e.Path, false)
			if err != nil {
				return nil, err
			}
			entries = append(entries, folder...)
		}
	}
	return entries, nil
}

// maxTreeSize is the most a tree of MaxEntries entries can take (mode, a 255-byte name and a SHA-256 ID each), so a
// bigger folder is refused before it is listed.
const maxTreeSize = runnerfleet.MaxEntries * 300

func treeSize(gitRepo *git.Repository, id git.ObjectID) (int64, error) {
	batch, cancel, err := gitRepo.CatFileBatch()
	if err != nil {
		return 0, err
	}
	defer cancel()
	info, err := batch.QueryInfo(id.String())
	if err != nil {
		return 0, err
	}
	return info.Size, nil
}

func entryKind(te *git.TreeEntry) runnerfleet.EntryKind {
	switch {
	case te.IsDir():
		return runnerfleet.EntryDir
	case te.IsRegular() || te.IsExecutable():
		return runnerfleet.EntryFile
	}
	return runnerfleet.EntryOther
}
