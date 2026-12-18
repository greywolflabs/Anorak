// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/anorak/putlive"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/cron"
	repo_service "gitea.dev/services/repository"
)

const (
	// MaxUnsavedFiles and MaxUnsavedSize bound one row of unsaved changes, each file within the pipeline file limit.
	MaxUnsavedFiles = 200
	MaxUnsavedSize  = 5 * 1024 * 1024
	// MaxUnsavedBody bounds a request carrying a row: JSON can double its text with escapes
	MaxUnsavedBody = 2*MaxUnsavedSize + 2*maxPipelineFileSize + 64*1024
	// UnsavedKept is how long a row untouched is kept.
	UnsavedKept = 90 * 24 * time.Hour
)

// MaxUnsavedRows bounds the pipelines a person has unsaved changes to in one repository, and so what they store there.
var MaxUnsavedRows = 100

var unsavedLimits = changesetLimits{files: MaxUnsavedFiles, size: MaxUnsavedSize, what: "one pipeline's unsaved changes", tooLarge: "the unsaved changes are over 5 MiB"}

// UnsavedFile is one file of a row: as a page's changeset has it, with the blob it started from at the row's base.
type UnsavedFile struct {
	Path    string `json:"path"`
	Op      string `json:"op"` // create, update, rename or delete
	From    string `json:"from,omitempty"`
	Content string `json:"content"`
	Blob    string `json:"blob,omitempty"`
	Count   int    `json:"count,omitempty"` // the edits in it, as the editor's bar counts them
}

// Unsaved is a person's unsaved changes to one pipeline, as they get them back.
type Unsaved struct {
	Path          string        `json:"path"`
	Version       int64         `json:"version"`
	Base          string        `json:"base"`
	Files         []UnsavedFile `json:"files"` // without Content in a list
	Size          int64         `json:"size"`
	UpdatedUnix   int64         `json:"updated_unix"`
	KeptUntilUnix int64         `json:"kept_until_unix"`
	FromOldDraft  bool          `json:"from_old_draft,omitempty"`
}

// OldDraft is a branch of a person's offered once as unsaved changes: their draft from before Save went live, or a Save
// and ask whose pull request was closed (Pull).
type OldDraft struct {
	Branch  string        `json:"branch"`
	Head    string        `json:"head"`
	Base    string        `json:"base"`
	Changes []DraftChange `json:"changes"`
	Problem string        `json:"problem,omitempty"` // why it can't be taken in
	Pull    int64         `json:"pull,omitempty"`    // a taken-back Save and ask's closed pull request
}

// UnsavedList is what a person has unsaved in a repository.
type UnsavedList struct {
	Unsaved   []*Unsaved  `json:"unsaved"`
	OldDraft  *OldDraft   `json:"old_draft,omitempty"`
	TakenBack []*OldDraft `json:"taken_back,omitempty"` // Save and asks whose pull request closed, newest first
}

// UnsavedChanged refuses a write or discard from a copy older than the stored one, as from another tab. Current is the
// stored row, nil when it was discarded or saved meanwhile.
type UnsavedChanged struct {
	Path    string // the row's page
	Current *Unsaved
}

func (e *UnsavedChanged) Error() string {
	if e.Current == nil {
		return "these unsaved changes were saved or discarded in another tab or on another device"
	}
	return "these unsaved changes changed in another tab or on another device"
}

func unsavedLock(ctx context.Context, repoID, userID int64) (globallock.ReleaseFunc, error) {
	return globallock.Lock(ctx, fmt.Sprintf("anorak_unsaved:%d:%d", repoID, userID))
}

// unsavedAccess checks doer may keep unsaved changes in repo now: a pipeline repository where they save their own
// changes, which a store's draft-only people do too. Anything else is util.ErrNotExist, so a row of theirs they lost
// access to reads as gone. write refuses an archived repository, where they may still read and discard.
func unsavedAccess(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, write bool) error {
	if doer == nil {
		return util.ErrNotExist
	}
	if isCI, err := anorak_model.IsPipelineRepo(ctx, repo.ID); err != nil {
		return err
	} else if !isCI {
		return util.ErrNotExist
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return err
	}
	if !perm.CanRead(unit_model.TypeCode) {
		return util.ErrNotExist
	}
	if may, err := perm.CanWriteRef(ctx, repo.ID, doer, git.RefNameFromBranch(putlive.DraftBranch(doer.ID))); err != nil {
		return err
	} else if !may {
		return util.ErrNotExist
	}
	if write && repo.IsArchived {
		return &ProposalRefused{Message: "the repository is archived: you can still read and discard your unsaved changes"}
	}
	return nil
}

func unsavedOf(row *anorak_model.PipelineUnsaved, content bool) (*Unsaved, error) {
	var files []UnsavedFile
	if err := json.Unmarshal([]byte(row.Files), &files); err != nil {
		return nil, err
	}
	if !content {
		for i := range files {
			files[i].Content = ""
		}
	}
	return &Unsaved{
		Path: row.Path, Version: row.Version, Base: row.Base, Files: files, Size: row.Size, UpdatedUnix: int64(row.Updated),
		KeptUntilUnix: int64(row.Updated.AddDuration(UnsavedKept)), FromOldDraft: row.ImportID != 0,
	}, nil
}

// ListUnsaved is what doer has unsaved in repo, without the files' text, and their old draft when one is offered.
func ListUnsaved(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) (*UnsavedList, error) {
	if err := unsavedAccess(ctx, doer, repo, false); err != nil {
		return nil, err
	}
	rows, err := anorak_model.ListPipelineUnsaved(ctx, repo.ID, doer.ID)
	if err != nil {
		return nil, err
	}
	out := &UnsavedList{Unsaved: make([]*Unsaved, 0, len(rows))}
	for _, row := range rows {
		u, err := unsavedOf(row, false)
		if err != nil {
			return nil, err
		}
		out.Unsaved = append(out.Unsaved, u)
	}
	if !repo.IsArchived {
		if out.OldDraft, err = oldDraftOffer(ctx, doer, repo, putlive.DraftBranch(doer.ID)); err != nil {
			return nil, err
		}
		if out.TakenBack, err = takenBackOffers(ctx, doer, repo); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// GetUnsaved is doer's unsaved changes to the page at path, util.ErrNotExist without any.
func GetUnsaved(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, path string) (*Unsaved, error) {
	if err := unsavedAccess(ctx, doer, repo, false); err != nil {
		return nil, err
	}
	row, has, err := anorak_model.GetPipelineUnsaved(ctx, repo.ID, doer.ID, path)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, util.ErrNotExist
	}
	return unsavedOf(row, true)
}

// PutUnsavedInput is a page's unsaved changes written over the version the page read (0 for none yet).
type PutUnsavedInput struct {
	Doer    *user_model.User
	Repo    *repo_model.Repository
	Path    string
	Version int64
	Base    string
	Files   []UnsavedFile
}

// PutUnsaved keeps a page's unsaved changes: each file within the limits and starting from its blob at Base. A write
// over another version than the stored one is UnsavedChanged.
func PutUnsaved(ctx context.Context, in *PutUnsavedInput) (*Unsaved, error) {
	if err := unsavedAccess(ctx, in.Doer, in.Repo, true); err != nil {
		return nil, err
	}
	if !CanonicalChangesetPath(in.Path) || !pipelineFile(in.Path) {
		return nil, &ChangesetError{Message: in.Path + " isn't a pipeline, node or MCP server file's path"}
	}
	if len(in.Files) == 0 {
		return nil, &ChangesetError{Message: "there is nothing to keep: discard the unsaved changes instead"}
	}
	if !fullCommitID.MatchString(in.Base) {
		return nil, &ChangesetError{Message: "say which commit the changes start from"}
	}
	drafts := make(map[string]FileDraft, len(in.Files))
	var size int64
	for _, f := range in.Files {
		if _, dup := drafts[f.Path]; dup {
			return nil, &ChangesetError{Message: f.Path + " is in the changes twice"}
		}
		if !pipelineFile(f.Path) || f.From != "" && !pipelineFile(f.From) {
			return nil, &ChangesetError{Message: f.Path + ": only pipeline, node and MCP server files are kept here"}
		}
		if (f.Op == "create") != (f.Blob == "") {
			return nil, &ChangesetError{Message: f.Path + ": a new file has no blob, and every other file the one it starts from"}
		}
		drafts[f.Path] = FileDraft{Op: f.Op, From: f.From, Content: f.Content}
		size += int64(len(f.Content))
	}
	if err := checkChangesetWithin(drafts, unsavedLimits); err != nil {
		return nil, err
	}

	release, err := unsavedLock(ctx, in.Repo.ID, in.Doer.ID)
	if err != nil {
		return nil, err
	}
	defer release()
	row, has, err := anorak_model.GetPipelineUnsaved(ctx, in.Repo.ID, in.Doer.ID, in.Path)
	if err != nil {
		return nil, err
	}
	if !has && in.Version != 0 {
		return nil, &UnsavedChanged{Path: in.Path}
	}
	if has && in.Version != row.Version {
		cur, err := unsavedOf(row, true)
		if err != nil {
			return nil, err
		}
		return nil, &UnsavedChanged{Path: in.Path, Current: cur}
	}
	if !has {
		if n, err := anorak_model.CountPipelineUnsaved(ctx, in.Repo.ID, in.Doer.ID); err != nil {
			return nil, err
		} else if n >= int64(MaxUnsavedRows) {
			return nil, &ProposalRefused{Message: fmt.Sprintf("you have unsaved changes to %d pipelines here: save or discard some first", MaxUnsavedRows)}
		}
	}
	if err := checkUnsavedBlobs(ctx, in.Repo, row, has, in.Base, in.Files); err != nil {
		return nil, err
	}
	files, err := json.Marshal(in.Files)
	if err != nil {
		return nil, err
	}
	if !has {
		row = &anorak_model.PipelineUnsaved{RepoID: in.Repo.ID, UserID: in.Doer.ID, Path: in.Path, Files: string(files), Base: in.Base, Size: size}
		if err := anorak_model.InsertPipelineUnsaved(ctx, row); err != nil {
			return nil, err
		}
		return unsavedOf(row, true)
	}
	row.Files, row.Base, row.Size = string(files), in.Base, size
	if ok, err := anorak_model.UpdatePipelineUnsaved(ctx, row); err != nil {
		return nil, err
	} else if !ok {
		return nil, &UnsavedChanged{Path: in.Path} // only a write outside the lock gets here
	}
	return unsavedOf(row, true)
}

// checkUnsavedBlobs checks each file starts from its blob at base and each new path is free there: the files the stored
// row already had the same need no look again.
func checkUnsavedBlobs(ctx context.Context, repo *repo_model.Repository, row *anorak_model.PipelineUnsaved, has bool, base string, files []UnsavedFile) error {
	var known []UnsavedFile
	if has && row.Base == base {
		if err := json.Unmarshal([]byte(row.Files), &known); err != nil {
			return err
		}
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return err
	}
	defer closer.Close()
	if _, err := gitRepo.GetCommit(ctx, base); git.IsErrNotExist(err) {
		return &ChangesetError{Message: base + " isn't a commit of " + repo.FullName()}
	} else if err != nil {
		return err
	}
	for _, f := range files {
		if slices.ContainsFunc(known, func(k UnsavedFile) bool {
			return k.Op == f.Op && k.From == f.From && k.Path == f.Path && k.Blob == f.Blob
		}) {
			continue
		}
		if f.Op == "create" || f.Op == "rename" {
			if free, err := PipelinePathFree(ctx, repo, base, f.Path); err != nil {
				return err
			} else if !free {
				return &ChangesetError{Message: "a file or folder at " + f.Path + " exists in " + base}
			}
		}
		if f.Op == "create" {
			continue
		}
		at := util.IfZero(f.From, f.Path)
		blob, err := PipelineFileBlobID(ctx, repo, base, at)
		if git.IsErrNotExist(err) || errors.Is(err, util.ErrNotExist) {
			return &ChangesetError{Message: at + " isn't in " + base}
		} else if err != nil {
			return err
		}
		if blob != f.Blob {
			return &ChangesetError{Message: f.Path + " doesn't start from its version in " + base}
		}
	}
	return nil
}

// DiscardUnsaved deletes doer's unsaved changes to the page at path, as long as they're the version the page read;
// gone already is fine.
func DiscardUnsaved(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, path string, version int64) error {
	if err := unsavedAccess(ctx, doer, repo, false); err != nil {
		return err
	}
	release, err := unsavedLock(ctx, repo.ID, doer.ID)
	if err != nil {
		return err
	}
	defer release()
	row, has, err := anorak_model.GetPipelineUnsaved(ctx, repo.ID, doer.ID, path)
	if err != nil || !has {
		return err
	}
	if row.Version != version {
		cur, err := unsavedOf(row, true)
		if err != nil {
			return err
		}
		return &UnsavedChanged{Path: path, Current: cur}
	}
	if ok, err := anorak_model.DeletePipelineUnsaved(ctx, row.ID, row.Version); err != nil || !ok {
		return err
	}
	if row.ImportID != 0 {
		finishImport(ctx, doer, repo, row.ImportID)
	}
	return nil
}

// oldDraftOffer is doer's branch to take in (their draft from before, or a taken-back Save and ask) when it has
// changes, no open pull request and wasn't taken in yet.
func oldDraftOffer(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, branch string) (*OldDraft, error) {
	if _, has, err := anorak_model.GetPipelineUnsavedImport(ctx, repo.ID, doer.ID, branch); err != nil || has {
		return nil, err
	}
	pull, err := takeInPull(ctx, doer, repo, branch)
	if err != nil {
		return nil, util.Iif(errors.Is(err, util.ErrNotExist), nil, err)
	}
	d, others, err := readOldDraft(ctx, repo, branch)
	if err != nil || d == nil {
		return nil, err
	}
	offer := &OldDraft{Branch: d.Branch, Head: d.Head, Base: d.Base, Changes: d.Changes, Pull: pull}
	if len(others) > 0 {
		offer.Problem = "it also changes " + andList(others) + ", which unsaved changes can't hold: discard it, or open it on its branch"
	}
	return offer, nil
}

// takeInPull checks branch is doer's to take in now and answers its closed pull request for a Save and ask: their own
// draft branch without an open pull request, or one of their Save and ask branches whose last pull request was closed
// without merging. Anything else is util.ErrNotExist.
func takeInPull(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, branch string) (int64, error) {
	if _, open, err := DraftPull(ctx, repo, branch); err != nil {
		return 0, err
	} else if open {
		return 0, util.ErrNotExist
	}
	if branch == putlive.DraftBranch(doer.ID) {
		return 0, nil
	}
	if putlive.AskOwnerID(branch) != doer.ID {
		return 0, util.ErrNotExist
	}
	pr, err := issues_model.GetLatestPullRequestByHeadInfo(ctx, repo.ID, branch)
	if err != nil {
		return 0, err
	} else if pr == nil || pr.HasMerged || pr.BaseRepoID != repo.ID {
		return 0, util.ErrNotExist
	}
	return pr.Index, nil
}

// takenBackOffers are doer's Save and ask branches to take in, newest pull request first.
func takenBackOffers(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) ([]*OldDraft, error) {
	out, _, runErr := gitcmd.NewCommand("for-each-ref", "--format=%(refname:strip=2)").AddDynamicArguments(git.BranchPrefix + putlive.AskBranch(doer.ID, "")).WithRepo(repo).RunStdString(ctx)
	if runErr != nil {
		return nil, runErr
	}
	var offers []*OldDraft
	for branch := range strings.FieldsSeq(out) {
		offer, err := oldDraftOffer(ctx, doer, repo, branch)
		if err != nil {
			return nil, err
		} else if offer != nil {
			offers = append(offers, offer)
		}
	}
	slices.SortFunc(offers, func(a, b *OldDraft) int { return cmp.Compare(b.Pull, a.Pull) })
	return offers, nil
}

// readOldDraft reads the draft at branch, nil when it has nothing that isn't in production, with the files it changes
// that aren't pipeline, node or MCP server files.
func readOldDraft(ctx context.Context, repo *repo_model.Repository, branch string) (*Draft, []string, error) {
	d, err := readDraft(ctx, repo, branch, func(string) bool { return true }, false)
	if err != nil || !d.Exists() || len(d.Changes) == 0 {
		return nil, nil, err
	}
	var others []string
	for _, c := range d.Changes {
		if !pipelineFile(c.Path) || c.From != "" && !pipelineFile(c.From) {
			others = append(others, c.Path)
		}
	}
	return d, others, nil
}

// ImportOldDraft takes doer's branch (their old draft when "", or a taken-back Save and ask), at the head their page
// read, in as unsaved changes: one row per file it changes, from where it left production. Its branch stays until those
// are all saved or discarded.
func ImportOldDraft(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, branch, head string) ([]*Unsaved, error) {
	if err := unsavedAccess(ctx, doer, repo, true); err != nil {
		return nil, err
	}
	release, err := unsavedLock(ctx, repo.ID, doer.ID)
	if err != nil {
		return nil, err
	}
	defer release()
	branch = util.IfZero(branch, putlive.DraftBranch(doer.ID))
	releaseDraft, err := draftLock(ctx, repo.ID, branch)
	if err != nil {
		return nil, err
	}
	defer releaseDraft()
	if _, has, err := anorak_model.GetPipelineUnsavedImport(ctx, repo.ID, doer.ID, branch); err != nil {
		return nil, err
	} else if has {
		return nil, &ProposalRefused{Message: branch + " is in your unsaved changes already"}
	}
	if _, err := takeInPull(ctx, doer, repo, branch); errors.Is(err, util.ErrNotExist) {
		return nil, &ProposalRefused{Message: branch + " has an open pull request, or isn't yours to take in: finish or close it there"}
	} else if err != nil {
		return nil, err
	}
	d, others, err := readOldDraft(ctx, repo, branch)
	if err != nil {
		return nil, err
	} else if d == nil {
		return nil, util.ErrNotExist
	}
	if d.Head != head {
		return nil, &ProposalStale{Message: "your draft changed since this page read it, in another tab or on another device"}
	}
	if len(others) > 0 {
		return nil, &ProposalRefused{Message: "your draft also changes " + andList(others) + ", which unsaved changes can't hold"}
	}
	n, err := anorak_model.CountPipelineUnsaved(ctx, repo.ID, doer.ID)
	if err != nil {
		return nil, err
	}
	if n+int64(len(d.Changes)) > int64(MaxUnsavedRows) {
		return nil, &ProposalRefused{Message: fmt.Sprintf("your draft changes %d files and you may have unsaved changes to %d pipelines here: save or discard some first", len(d.Changes), MaxUnsavedRows)}
	}
	rows := make([]*anorak_model.PipelineUnsaved, 0, len(d.Changes))
	for _, c := range d.Changes {
		if _, has, err := anorak_model.GetPipelineUnsaved(ctx, repo.ID, doer.ID, c.Path); err != nil {
			return nil, err
		} else if has {
			return nil, &ProposalRefused{Message: "save or discard your unsaved changes to " + c.Path + " first"}
		}
		f := UnsavedFile{Path: c.Path, Op: c.Op, From: c.From}
		if c.Op != "create" {
			if f.Blob, err = PipelineFileBlobID(ctx, repo, d.Base, util.IfZero(c.From, c.Path)); err != nil {
				return nil, err
			}
		}
		if c.Op != "delete" {
			content, err := readDraftFile(ctx, repo, d.Head, c.Path)
			if err != nil {
				return nil, err
			}
			f.Content = string(content)
		}
		if err := checkChangesetWithin(map[string]FileDraft{f.Path: {Op: f.Op, From: f.From, Content: f.Content}}, unsavedLimits); err != nil {
			return nil, &ProposalRefused{Message: "your draft from before can't come into your unsaved changes: " + err.Error()}
		}
		files, err := json.Marshal([]UnsavedFile{f})
		if err != nil {
			return nil, err
		}
		rows = append(rows, &anorak_model.PipelineUnsaved{RepoID: repo.ID, UserID: doer.ID, Path: c.Path, Files: string(files), Base: d.Base, Size: int64(len(f.Content))})
	}
	err = db.WithTx(ctx, func(ctx context.Context) error {
		imp := &anorak_model.PipelineUnsavedImport{RepoID: repo.ID, UserID: doer.ID, Branch: branch, Head: d.Head}
		if err := db.Insert(ctx, imp); err != nil {
			return err
		}
		for _, row := range rows {
			row.ImportID = imp.ID
			if err := anorak_model.InsertPipelineUnsaved(ctx, row); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]*Unsaved, 0, len(rows))
	for _, row := range rows {
		u, err := unsavedOf(row, true)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, nil
}

// DiscardOldDraft deletes doer's branch offered to take in (their old draft when "", or a taken-back Save and ask), at
// the head their page read, while it's offered: not taken in, and without an open pull request.
func DiscardOldDraft(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, branch, head string) error {
	if err := unsavedAccess(ctx, doer, repo, true); err != nil {
		return err
	}
	release, err := unsavedLock(ctx, repo.ID, doer.ID)
	if err != nil {
		return err
	}
	defer release()
	branch = util.IfZero(branch, putlive.DraftBranch(doer.ID))
	if _, has, err := anorak_model.GetPipelineUnsavedImport(ctx, repo.ID, doer.ID, branch); err != nil {
		return err
	} else if has {
		return &ProposalRefused{Message: branch + " is in your unsaved changes: discard those instead"}
	}
	if _, err := takeInPull(ctx, doer, repo, branch); errors.Is(err, util.ErrNotExist) {
		return &ProposalRefused{Message: branch + " has an open pull request, or isn't yours to discard: finish or close it there"}
	} else if err != nil {
		return err
	}
	releaseDraft, err := draftLock(ctx, repo.ID, branch)
	if err != nil {
		return err
	}
	defer releaseDraft()
	err = deleteDraftBranch(ctx, doer, repo, branch, head)
	if errors.Is(err, repo_service.ErrBranchMoved) {
		return &ProposalStale{Message: "your draft changed since this page read it, in another tab or on another device"}
	}
	return err
}

// errDraftPullOpen keeps a draft branch whose pull request is open.
var errDraftPullOpen = &ProposalRefused{Message: "your draft has an open pull request: finish or close it there"}

// deleteDraftBranch deletes a draft branch while its head is still head and no pull request is open from it, both
// checked where the delete happens; gone already is fine.
func deleteDraftBranch(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, branch, head string) error {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return err
	}
	defer closer.Close()
	err = repo_service.DeleteBranchAt(ctx, doer, repo, gitRepo, branch, head, func(ctx context.Context) error {
		if _, open, err := DraftPull(ctx, repo, branch); err != nil {
			return err
		} else if open {
			return errDraftPullOpen
		}
		return nil
	})
	if git.IsErrBranchNotExist(err) {
		return nil
	}
	return err
}

// finishImport removes an old draft's branch once the last row it made was saved or discarded, unless the branch moved
// on or has an open pull request: those stay the person's. A failure leaves the import for the daily sweep. The caller
// holds the person's unsaved lock.
func finishImport(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, importID int64) {
	if err := tryFinishImport(ctx, doer, repo, importID); err != nil {
		log.Error("%s finishing old draft import %d in %s: %v", logPrefix, importID, repo.FullName(), err)
	}
}

func tryFinishImport(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, importID int64) error {
	if n, err := anorak_model.PipelineUnsavedImportRows(ctx, importID); err != nil || n > 0 {
		return err
	}
	imp, has, err := anorak_model.GetPipelineUnsavedImportByID(ctx, importID)
	if err != nil || !has {
		return err
	}
	release, err := draftLock(ctx, repo.ID, imp.Branch)
	if err != nil {
		return err
	}
	defer release()
	// a branch that moved on or has an open pull request stays the person's
	if err := deleteDraftBranch(ctx, doer, repo, imp.Branch, imp.Head); err != nil && !errors.Is(err, errDraftPullOpen) && !errors.Is(err, repo_service.ErrBranchMoved) {
		return err
	}
	return anorak_model.DeletePipelineUnsavedImport(ctx, imp.ID)
}

// SweepUnsaved deletes rows untouched for UnsavedKept and finishes the imports left without rows.
func SweepUnsaved(ctx context.Context) error {
	if err := anorak_model.DeletePipelineUnsavedOlder(ctx, timeutil.TimeStamp(time.Now().Add(-UnsavedKept).Unix())); err != nil {
		return err
	}
	if err := sweepTries(ctx); err != nil {
		log.Error("%s sweeping tries: %v", logPrefix, err)
	}
	imps, err := anorak_model.ListPipelineUnsavedImports(ctx)
	if err != nil {
		return err
	}
	for _, imp := range imps {
		if err := sweepImport(ctx, imp); err != nil {
			log.Error("%s sweeping old draft import %d: %v", logPrefix, imp.ID, err)
		}
	}
	return nil
}

func sweepImport(ctx context.Context, imp *anorak_model.PipelineUnsavedImport) error {
	repo, err := repo_model.GetRepositoryByID(ctx, imp.RepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return anorak_model.DeletePipelineUnsavedImport(ctx, imp.ID)
	} else if err != nil {
		return err
	}
	doer, err := user_model.GetUserByID(ctx, imp.UserID)
	if user_model.IsErrUserNotExist(err) {
		return anorak_model.DeletePipelineUnsavedImport(ctx, imp.ID)
	} else if err != nil {
		return err
	}
	release, err := unsavedLock(ctx, repo.ID, doer.ID)
	if err != nil {
		return err
	}
	defer release()
	return tryFinishImport(ctx, doer, repo, imp.ID)
}

var registerSweepUnsavedTask = func() error {
	return cron.RegisterTask("anorak_pipeline_unsaved_sweep", &cron.BaseConfig{Enabled: true, RunAtStart: false, Schedule: "@every 24h"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error { return SweepUnsaved(ctx) })
}
