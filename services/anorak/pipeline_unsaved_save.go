// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/anorak/putlive"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/container"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/util"
	repo_service "gitea.dev/services/repository"
	files_service "gitea.dev/services/repository/files"
)

// UnsavedPick is one of the doer's unsaved changes, at the version their page read.
type UnsavedPick struct {
	Path    string `json:"path"`
	Version int64  `json:"version"`
}

// MovedFile is a file production changed after unsaved changes to it started: its text in production now, or gone.
type MovedFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Blob    string `json:"blob,omitempty"`
	Gone    bool   `json:"gone,omitempty"`
	Folder  bool   `json:"folder,omitempty"` // a folder took the path of a new or renamed file
}

// HeadMoved refuses changes whose files production changed since they started, with production's head and those files:
// the person keeps theirs (written again from Blob) or takes production's, then saves again.
type HeadMoved struct {
	Head  string      `json:"head"`
	Files []MovedFile `json:"files"`
}

func (e *HeadMoved) Error() string {
	paths := make([]string, 0, len(e.Files))
	for _, f := range e.Files {
		paths = append(paths, f.Path)
	}
	return "production changed " + andList(paths) + " since your changes started: keep yours or take production's, then save again"
}

// SaveRefused is a Save production's rules keep from going live now; CanAsk says Save and ask can take it instead.
type SaveRefused struct {
	Message string
	CanAsk  bool
}

func (e *SaveRefused) Error() string { return e.Message }

// errInProduction is a Save whose changes production has already, left by a save cut short before its rows went.
var errInProduction = &ProposalFieldError{Field: "content", Message: "production has these changes already: nothing was saved"}

// pickedUnsaved are the doer's picked rows and their files as one changeset.
type pickedUnsaved struct {
	rows  []*anorak_model.PipelineUnsaved
	files []ProposalFile
}

// pickUnsaved reads the doer's picked rows, each at its version, as one changeset; two rows changing one file refuse.
// The caller holds the unsaved lock.
func pickUnsaved(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, picks []UnsavedPick) (*pickedUnsaved, error) {
	if len(picks) == 0 {
		return nil, &ChangesetError{Message: "pick the unsaved changes to save"}
	}
	out := &pickedUnsaved{}
	owner := map[string]string{}
	for _, pick := range picks {
		row, has, err := anorak_model.GetPipelineUnsaved(ctx, repo.ID, doer.ID, pick.Path)
		if err != nil {
			return nil, err
		}
		if !has {
			return nil, &UnsavedChanged{Path: pick.Path}
		}
		if slices.ContainsFunc(out.rows, func(r *anorak_model.PipelineUnsaved) bool { return r.ID == row.ID }) {
			return nil, &ChangesetError{Message: pick.Path + " is picked twice"}
		}
		if row.Version != pick.Version {
			cur, err := unsavedOf(row, true)
			if err != nil {
				return nil, err
			}
			return nil, &UnsavedChanged{Path: pick.Path, Current: cur}
		}
		var files []UnsavedFile
		if err := json.Unmarshal([]byte(row.Files), &files); err != nil {
			return nil, err
		}
		for _, f := range files {
			for _, p := range []string{f.Path, f.From} {
				if p == "" {
					continue
				}
				if other, taken := owner[p]; taken && other != row.Path {
					return nil, &ChangesetError{Message: p + " changes in your unsaved changes to both " + other + " and " + row.Path + ": save them one at a time"}
				}
				owner[p] = row.Path
			}
			out.files = append(out.files, ProposalFile{Path: f.Path, Op: f.Op, From: f.From, Content: []byte(f.Content), Blob: f.Blob})
		}
		out.rows = append(out.rows, row)
	}
	return out, nil
}

// prepareUnsavedProposal checks the person's unsaved changes (in.Files) against production's head as a Save does: each
// file still the one it started from, new paths free, the row limits, the files valid and what starts a store's
// pipelines. A file production changed meanwhile answers HeadMoved with all such files.
func prepareUnsavedProposal(ctx context.Context, in *ProposalInput) (*proposal, error) {
	repo := in.CIRepo
	head, err := ResolvePipelineRef(ctx, repo, "branch", repo.DefaultBranch)
	if err != nil {
		return nil, err
	}
	if applied, err := unsavedApplied(ctx, repo, head.Commit, in.Files); err != nil {
		return nil, err
	} else if applied {
		return nil, errInProduction
	}
	p, err := prepareChangesetWithin(ctx, repo, repo.DefaultBranch, in.Files, true, unsavedLimits)
	if _, stale := errors.AsType[*ProposalStale](err); stale {
		ref, rerr := ResolvePipelineRef(ctx, repo, "branch", repo.DefaultBranch)
		if rerr != nil {
			return nil, rerr
		}
		if moved, err := movedFiles(ctx, repo, ref.Commit, in.Files); err != nil {
			return nil, err
		} else if moved != nil {
			return nil, moved
		}
		return nil, err
	} else if err != nil {
		return nil, err
	}
	if len(p.files) == 0 {
		return nil, errInProduction
	}
	if err := validateChangeset(ctx, repo, p.ref.Commit, p.files); err != nil {
		return nil, err
	}
	if p.starts, err = unsavedStartRules(ctx, in.Doer, repo, p.ref.Commit, p.files); err != nil {
		return nil, err
	}
	in.Files = p.files
	return p, nil
}

// unsavedApplied reports whether commit has every file as the changes leave it: a save cut short after its push, or
// someone else making the same change.
func unsavedApplied(ctx context.Context, repo *repo_model.Repository, commit string, files []ProposalFile) (bool, error) {
	for _, f := range files {
		if f.Op == "rename" {
			if _, err := ReadPipelineSource(ctx, repo, commit, f.From); !errors.Is(err, util.ErrNotExist) {
				return false, ignoreTooLarge(err)
			}
		}
		content, err := ReadPipelineSource(ctx, repo, commit, f.Path)
		if f.Op == "delete" {
			if !errors.Is(err, util.ErrNotExist) {
				return false, ignoreTooLarge(ignoreNotExist(err))
			}
			continue
		}
		if err != nil {
			return false, ignoreTooLarge(ignoreNotExist(err))
		}
		if string(content) != string(f.Content) {
			return false, nil
		}
	}
	return true, nil
}

func ignoreNotExist(err error) error {
	if errors.Is(err, util.ErrNotExist) {
		return nil
	}
	return err
}

func ignoreTooLarge(err error) error {
	if errors.Is(err, ErrPipelineFileTooLarge) {
		return nil
	}
	return err
}

// movedFiles is HeadMoved for the files head no longer has as they started, nil when none.
func movedFiles(ctx context.Context, repo *repo_model.Repository, head string, files []ProposalFile) (*HeadMoved, error) {
	moved := &HeadMoved{Head: head}
	at := func(p string) (MovedFile, bool, error) {
		content, err := ReadPipelineSource(ctx, repo, head, p)
		if errors.Is(err, util.ErrNotExist) {
			return MovedFile{Path: p, Gone: true}, false, nil
		} else if err != nil && !errors.Is(err, ErrPipelineFileTooLarge) {
			return MovedFile{}, false, err
		}
		blob, err := PipelineFileBlobID(ctx, repo, head, p)
		if err != nil {
			return MovedFile{}, false, err
		}
		return MovedFile{Path: p, Content: string(content), Blob: blob}, true, nil
	}
	for _, f := range files {
		if f.Op != "create" {
			m, ok, err := at(f.at())
			if err != nil {
				return nil, err
			}
			if !ok || m.Blob != f.Blob {
				moved.Files = append(moved.Files, m)
			}
		}
		if f.Op == "create" || f.Op == "rename" {
			if free, err := PipelinePathFree(ctx, repo, head, f.Path); err != nil {
				return nil, err
			} else if !free {
				m, isFile, err := at(f.Path)
				if err != nil {
					return nil, err
				}
				m.Gone, m.Folder = false, !isFile
				moved.Files = append(moved.Files, m)
			}
		}
	}
	if len(moved.Files) == 0 {
		return nil, nil //nolint:nilnil // nothing moved
	}
	return moved, nil
}

// unsavedStartRules is what the changes do to what starts their pipelines, refused with findings as a promote
// is: the rules at head before, and with the changes on top after.
func unsavedStartRules(ctx context.Context, doer *user_model.User, store *repo_model.Repository, head string, files []ProposalFile) (startRulesOutcome, error) {
	if is, err := anorak_model.IsPipelineRepo(ctx, store.ID); err != nil || !is {
		return startRulesOutcome{}, err
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, store)
	if err != nil {
		return startRulesOutcome{}, err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, head)
	if err != nil {
		return startRulesOutcome{}, err
	}
	before, complete, err := readStartRules(ctx, gitRepo, commit)
	if err != nil {
		return startRulesOutcome{}, err
	}
	after := maps.Clone(before)
	changes := make([]DraftChange, 0, len(files))
	for _, f := range files {
		if f.Op == "delete" || f.Op == "rename" {
			delete(after, f.at())
		}
		if f.Op != "delete" && fileKind(f.Path) == kindPipeline {
			delete(after, f.Path)
			if jobs, err := pipeline.HasJobs(f.Content); err != nil || jobs {
				after[f.Path] = StartRuleOf(f.Path, f.Content)
			}
		}
		changes = append(changes, DraftChange{Path: f.Path, Op: f.Op, From: f.From})
	}
	starts, findings, err := startRulesCheck(ctx, doer, store, gitRepo, before, after, complete, changes)
	if err != nil {
		return startRulesOutcome{}, err
	} else if len(findings) > 0 {
		return startRulesOutcome{}, &ProposalInvalid{Findings: findings}
	}
	return starts, nil
}

// UnsavedCheck is what a Save dialog shows for the picked changes: the promote dialog's check against production's head
// (Head, which Save pins), whether Save can put them live and why not, and whether Save and ask can, with who to ask.
type UnsavedCheck struct {
	*ProposalCheck
	CanSave bool   `json:"can_save"`
	Why     string `json:"why,omitempty"`
	CanAsk  bool   `json:"can_ask"`
}

// CheckUnsaved checks the doer's picked unsaved changes for the Save dialog. Nothing is written.
func CheckUnsaved(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, picks []UnsavedPick) (*UnsavedCheck, error) {
	if err := unsavedAccess(ctx, doer, repo, true); err != nil {
		return nil, err
	}
	release, err := unsavedLock(ctx, repo.ID, doer.ID)
	if err != nil {
		return nil, err
	}
	defer release()
	picked, err := pickUnsaved(ctx, doer, repo, picks)
	if err != nil {
		return nil, err
	}
	in := &ProposalInput{Doer: doer, CIRepo: repo, Branch: repo.DefaultBranch, Files: picked.files, unsaved: true}
	c, err := CheckProposal(ctx, in)
	if err != nil {
		return nil, err
	}
	c.Ask = !perm.CanPromote()
	if c.Review, err = reviewOf(ctx, doer, repo, nil, true); err != nil { // Save and ask offers who to ask
		return nil, err
	}
	out := &UnsavedCheck{ProposalCheck: c, CanAsk: repo.UnitEnabled(ctx, unit.TypePullRequests)}
	if out.Why, err = saveBlocked(ctx, doer, perm, repo, in.Files); err != nil {
		return nil, err
	}
	out.CanSave = out.Why == ""
	return out, nil
}

// SaveBlockedByRule says why the person's Save can't put changes live whatever they change, "" when it can: they may
// not put changes live here, or production asks for approvals first. Branch protection answers on the Save itself.
func SaveBlockedByRule(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository) (string, error) {
	if !perm.CanPromote() {
		return "you can't put changes live in " + repo.FullName() + ": Save and ask someone who can", nil
	}
	if _, missing, err := approvalsMissing(ctx, repo, nil); err != nil {
		return "", err
	} else if missing > 0 {
		return fmt.Sprintf("production asks for %d approval(s) before changes go live: Save and ask for a review", missing), nil
	}
	return "", nil
}

// saveBlocked says why production's rules keep doer's Save of files from going live now, "" when nothing does.
func saveBlocked(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, files []ProposalFile) (string, error) {
	if why, err := SaveBlockedByRule(ctx, perm, repo); why != "" || err != nil {
		return why, err
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return "", err
	}
	defer closer.Close()
	err = files_service.VerifyBranchProtection(ctx, repo, gitRepo, doer, repo.DefaultBranch, touchedPaths(files))
	if field, ok := errors.AsType[*ProposalFieldError](pushRefusal(err, repo.DefaultBranch)); ok {
		return field.Message, nil
	}
	return "", err
}

// SaveUnsavedInput is a Save of some of the person's unsaved changes, as one new version of production.
type SaveUnsavedInput struct {
	Doer *user_model.User
	Perm access_model.Permission
	Repo *repo_model.Repository
	Rows []UnsavedPick
	Note string // the version's note; the suggested one when empty
	Head string // when set, the production head the person was shown: another refuses
}

// Saved is the version a Save made, and the commit before it, which Undo puts back.
type Saved struct {
	Commit   string `json:"commit"`
	Previous string `json:"previous"`
	Version  int    `json:"version,omitempty"`
	// the saved pipelines the pipeline repository's own next push to its default branch (the value) runs, by file
	NextPush map[string]string `json:"next_push,omitempty"`
	// by saved file, the linking code repositories the doer can read whose next push to their default branch runs it
	NextPushIn map[string][]NextPushRepo `json:"next_push_in,omitempty"`
}

// NextPushRepo is a code repository whose next push to Branch, its default branch, runs a saved pipeline.
type NextPushRepo struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
}

// SaveUnsaved puts the picked unsaved changes live as one commit by the doer on production's head, pushed through the
// repository's normal checks (branch protection, push hooks, start-rule sync), and drops them. Anything that keeps it
// from going live refuses with the changes kept: SaveRefused (CanAsk when Save and ask can take them), HeadMoved, or
// the promote checks' findings.
func SaveUnsaved(ctx context.Context, in *SaveUnsavedInput) (*Saved, error) {
	if err := unsavedAccess(ctx, in.Doer, in.Repo, true); err != nil {
		return nil, err
	}
	release, err := unsavedLock(ctx, in.Repo.ID, in.Doer.ID)
	if err != nil {
		return nil, err
	}
	defer release()
	picked, err := pickUnsaved(ctx, in.Doer, in.Repo, in.Rows)
	if err != nil {
		return nil, err
	}
	saved, err := saveOnto(ctx, in, picked)
	if err == errInProduction { //nolint:errorlint // the sentinel itself
		dropUnsaved(ctx, in.Doer, in.Repo, picked.rows)
	}
	if err != nil {
		return nil, err
	}
	dropUnsaved(ctx, in.Doer, in.Repo, picked.rows)
	if err := SyncStartRules(ctx, in.Repo, TriggerChangeBy{Doer: in.Doer}, false); err != nil { // the push hook would retry
		log.Error("%s SyncStartRules(%s) after a save: %v", logPrefix, in.Repo.FullName(), err)
	}
	if v, err := ProductionVersion(ctx, in.Repo); err == nil && v != nil && v.Commit == saved.Commit {
		saved.Version = v.Number
	}
	if next, err := linkedNextPushes(ctx, in.Doer, in.Repo, picked.files); err != nil { // it's saved: only the toast's line is lost
		log.Error("%s linkedNextPushes(%s) after a save: %v", logPrefix, in.Repo.FullName(), err)
	} else {
		saved.NextPushIn = next
	}
	return saved, nil
}

// linkedNextPushes are, by saved file, the code repositories linking repo, which doer can read, whose next push to their
// default branch runs it as saved: the file's start rule there is on, follows production and starts on such a push.
func linkedNextPushes(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, files []ProposalFile) (map[string][]NextPushRepo, error) {
	saved := map[string]bool{}
	for _, f := range files {
		if f.Op != "delete" {
			saved[f.Path] = true
		}
	}
	triggers, err := anorak_model.TriggersOfCIRepo(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	triggers = slices.DeleteFunc(triggers, func(t *anorak_model.Trigger) bool {
		return t.RepoID == repo.ID || !t.Enabled || !saved[t.File] || !FollowsProduction(t, repo)
	})
	ids := make([]int64, 0, len(triggers))
	for _, t := range triggers {
		ids = append(ids, t.RepoID)
	}
	repos, _, _, err := readableCodeRepos(ctx, doer, ids)
	if err != nil {
		return nil, err
	}
	var out map[string][]NextPushRepo
	linked := map[int64]bool{}
	for _, t := range triggers {
		code, ok := repos[t.RepoID]
		if !ok || code.IsArchived || !slices.ContainsFunc(t.Events, func(ev *anorak_model.EventConfig) bool {
			return ev.Type == "push" && matchRefFilters(ev, git.RefNameFromBranch(code.DefaultBranch))
		}) {
			continue
		}
		is, seen := linked[code.ID]
		if !seen { // a row an unlink or transfer left behind runs nothing
			if is, err = anorak_model.IsCILinked(ctx, code.ID, repo.ID); err != nil {
				return nil, err
			}
			linked[code.ID] = is
		}
		if !is {
			continue
		}
		if out == nil {
			out = map[string][]NextPushRepo{}
		}
		out[t.File] = append(out[t.File], NextPushRepo{Repo: code.FullName(), Branch: code.DefaultBranch})
	}
	return out, nil
}

// saveOnto checks and pushes a Save under production's lock, which every promote takes.
func saveOnto(ctx context.Context, in *SaveUnsavedInput, picked *pickedUnsaved) (*Saved, error) {
	canAsk := in.Repo.UnitEnabled(ctx, unit.TypePullRequests)
	if why, err := saveBlocked(ctx, in.Doer, in.Perm, in.Repo, picked.files); err != nil {
		return nil, err
	} else if why != "" {
		return nil, &SaveRefused{Message: why, CanAsk: canAsk}
	}
	release, err := globallock.Lock(ctx, fmt.Sprintf("anorak_promote:%d", in.Repo.ID))
	if err != nil {
		return nil, err
	}
	defer release()
	pin := &ProposalInput{Doer: in.Doer, CIRepo: in.Repo, Branch: in.Repo.DefaultBranch, Files: picked.files, unsaved: true}
	p, err := prepareProposal(ctx, pin)
	if err != nil {
		return nil, err
	}
	if err := shownHead(in.Head, p); err != nil {
		return nil, err
	}
	title := strings.TrimSpace(in.Note)
	if title == "" {
		title, _ = changesetSuggestion(p.files, p.old)
	}
	if title, err = proposalTitleOf(title, false); err != nil {
		return nil, err
	}
	message := title + "\n\n" + proposalBody(p.files, p.old) + "\n\n" + FleetTrailer + ": save"
	commit, err := pushChangeset(ctx, in.Doer, in.Repo, p.ref.Commit, p.files, message, git.BranchPrefix+in.Repo.DefaultBranch, p.ref.Commit, false)
	if err != nil {
		var field *ProposalFieldError
		var refused *ProposalRefused
		switch {
		case errors.As(err, &field) && field.Field == "pull":
			return nil, &SaveRefused{Message: field.Message, CanAsk: canAsk}
		case errors.As(err, &refused):
			return nil, &SaveRefused{Message: refused.Message, CanAsk: canAsk}
		}
		return nil, err
	}
	saved := &Saved{Commit: commit, Previous: p.ref.Commit}
	for file, on := range p.starts.on {
		if on.NextPush != "" {
			if saved.NextPush == nil {
				saved.NextPush = map[string]string{}
			}
			saved.NextPush[file] = on.NextPush
		}
	}
	return saved, nil
}

// dropUnsaved deletes rows that went live or out for review, at the version read, and finishes an old draft whose last
// taken-in change they were. The caller holds the unsaved lock.
func dropUnsaved(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, rows []*anorak_model.PipelineUnsaved) {
	imports := map[int64]bool{}
	err := db.WithTx(ctx, func(ctx context.Context) error {
		for _, row := range rows {
			if _, err := anorak_model.DeletePipelineUnsaved(ctx, row.ID, row.Version); err != nil {
				return err
			}
			if row.ImportID != 0 {
				imports[row.ImportID] = true
			}
		}
		return nil
	})
	if err != nil { // they went live: a later Save finds production has them and drops them then
		log.Error("%s dropping saved unsaved changes in %s: %v", logPrefix, repo.FullName(), err)
		return
	}
	for id := range imports {
		finishImport(ctx, doer, repo, id)
	}
}

// pushChangeset writes files on top of base as one commit by doer and pushes it to ref (a full ref name) in place of
// expect ("" for a new ref). A person's push goes through the repository's hooks as theirs; internal is for a hidden
// ref, whose push runs none. The commit is built in a scratch repository that borrows repo's objects.
func pushChangeset(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, base string, files []ProposalFile, message, ref, expect string, internal bool) (string, error) {
	moved := &ProposalStale{Message: "production changed while saving: nothing was saved, try again"}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return "", err
	}
	defer closer.Close()
	if branch, ok := strings.CutPrefix(ref, git.BranchPrefix); ok && !internal {
		if err := files_service.VerifyBranchProtection(ctx, repo, gitRepo, doer, branch, touchedPaths(files)); err != nil {
			return "", pushRefusal(err, branch)
		}
	}
	tmp, _, cancel, err := repo_module.CreateTemporaryGitRepo("anorak-save")
	if err != nil {
		return "", err
	}
	defer cancel()
	if _, _, err := gitcmd.NewCommand("init", "--bare", "--quiet").AddOptionFormat("--object-format=%s", repo.ObjectFormatName).WithDir(tmp).RunStdString(ctx); err != nil {
		return "", fmt.Errorf("init: %w", err)
	}
	alternates := filepath.Join(gitrepo.RepoLocalPath(repo), "objects") + "\n" // in the scratch repo's file, not the environment the push passes on
	if err := os.WriteFile(filepath.Join(tmp, "objects", "info", "alternates"), []byte(alternates), 0o644); err != nil {
		return "", err
	}
	commit, err := commitChangeset(ctx, doer, gitRepo, tmp, filepath.Join(tmp, "anorak-index"), base, files, message)
	if err != nil {
		return "", err
	}
	pushEnv := repo_module.PushingEnvironment(doer, repo)
	if internal {
		pushEnv = repo_module.InternalPushingEnvironment(doer, repo)
	}
	if err := git.PushFromLocal(ctx, tmp, repo, git.PushOptions{LocalRefName: commit, Branch: ref, ForceWithLease: ref + ":" + expect, Env: pushEnv}); err != nil {
		return "", addPushError(err, moved)
	}
	return commit, nil
}

// AskUnsavedInput is a Save and ask of some of the person's unsaved changes: a pull request into production.
type AskUnsavedInput struct {
	Doer      *user_model.User
	Perm      access_model.Permission
	Repo      *repo_model.Repository
	Rows      []UnsavedPick
	Note      string
	Reviewers []int64
	Teams     []int64
	Head      string // when set, the production head the person was shown: another refuses
}

// shownHead refuses changes onto another production head than the one the person was shown, when they were shown one.
func shownHead(head string, p *proposal) error {
	if head != "" && head != p.ref.Commit {
		return &ProposalStale{Message: "production changed since you were asked: ask again"}
	}
	return nil
}

// AskUnsaved writes the picked unsaved changes as one commit on a new branch of the doer's from production's head, opens
// its pull request into production, asks the picked people, and drops the changes, which the pull request now holds.
// Then a promote's rules: someone who may not promote only asks; under a review rule it merges by itself once approved;
// otherwise it merges now, or by itself once production's other rules let it.
func AskUnsaved(ctx context.Context, in *AskUnsavedInput) (*Promoted, error) {
	if err := unsavedAccess(ctx, in.Doer, in.Repo, true); err != nil {
		return nil, err
	}
	if !in.Repo.UnitEnabled(ctx, unit.TypePullRequests) {
		return nil, &ProposalRefused{Message: "pull requests are off in this repository"}
	}
	release, err := unsavedLock(ctx, in.Repo.ID, in.Doer.ID)
	if err != nil {
		return nil, err
	}
	defer release()
	picked, err := pickUnsaved(ctx, in.Doer, in.Repo, in.Rows)
	if err != nil {
		return nil, err
	}
	pin := &ProposalInput{Doer: in.Doer, CIRepo: in.Repo, Branch: in.Repo.DefaultBranch, Files: picked.files, unsaved: true}
	p, err := prepareProposal(ctx, pin)
	if err == errInProduction { //nolint:errorlint // the sentinel itself
		dropUnsaved(ctx, in.Doer, in.Repo, picked.rows)
	}
	if err != nil {
		return nil, err
	}
	if err := shownHead(in.Head, p); err != nil {
		return nil, err
	}
	promote := &PromoteInput{Doer: in.Doer, Perm: in.Perm, Repo: in.Repo, Reviewers: in.Reviewers, Teams: in.Teams}
	people, teams, err := pickReviewers(ctx, promote)
	if err != nil {
		return nil, err
	}
	ask := !in.Perm.CanPromote()
	_, missing, err := approvalsMissing(ctx, in.Repo, nil)
	if err != nil {
		return nil, err
	}
	style := promoteStyle(in.Repo.MustGetUnit(ctx, unit.TypePullRequests).PullRequestsConfig())
	if style == "" {
		return nil, &ProposalRefused{Message: "the repository allows no merge style"}
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, in.Repo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	pr, head, message, err := openAsk(ctx, in.Doer, in.Repo, gitRepo, p) // one cut short after opening it carries on there
	if err != nil {
		return nil, err
	}
	if pr == nil {
		if pr, head, message, err = newAsk(ctx, in, gitRepo, picked, p); err != nil {
			return nil, err
		}
	}
	branch := pr.HeadBranch
	dropUnsaved(ctx, in.Doer, in.Repo, picked.rows)
	promote.Head = head
	answer := &Promoted{Number: pr.Index, URL: pullLink(in.Repo, pr.Index), Waiting: true}
	opened := func(err error) error { // the changes are on the pull request now, so the answer says where
		if err == nil {
			return nil
		}
		log.Error("%s save and ask #%d in %s: %v", logPrefix, pr.Index, in.Repo.FullName(), err)
		return &PromoteBlocked{Message: "your changes are on the pull request, but something after went wrong: carry on there", Pull: answer}
	}
	if err := requestReviews(ctx, promote, pr, people, teams); err != nil {
		return nil, opened(err)
	}
	if ask {
		return answer, nil
	}
	if missing > 0 {
		return answer, opened(scheduleDraftMerge(ctx, promote, pr, style, message))
	}
	err = mergeDraftPull(ctx, promote, pr, style, message, p.ref.Commit)
	if blocked, ok := errors.AsType[*PromoteBlocked](err); ok && blocked.protection {
		answer.Why = blocked.Message
		return answer, opened(scheduleDraftMerge(ctx, promote, pr, style, message))
	} else if _, behind := errors.AsType[*DraftBehind](err); behind {
		answer.Why = "production changed meanwhile: bring it in on the pull request, then merge it"
		return answer, nil
	} else if err != nil {
		return nil, opened(err)
	}
	answer.Waiting = false
	if err := SyncStartRules(ctx, in.Repo, TriggerChangeBy{Doer: in.Doer}, false); err != nil { // the push hook would retry
		log.Error("%s SyncStartRules(%s) after a save and ask: %v", logPrefix, in.Repo.FullName(), err)
	}
	if at, err := gitRepo.GetBranchCommitID(ctx, branch); err == nil && at == head {
		if err := repo_service.DeleteBranchAt(ctx, in.Doer, in.Repo, gitRepo, branch, head, func(context.Context) error { return nil }); err != nil && !git.IsErrBranchNotExist(err) {
			log.Error("%s removing %s after its save and ask merged: %v", logPrefix, branch, err)
		}
	}
	return answer, nil
}

// newAsk writes the changes as one commit on a new branch of the doer's from production's head and opens its pull
// request into production.
func newAsk(ctx context.Context, in *AskUnsavedInput, gitRepo *git.Repository, picked *pickedUnsaved, p *proposal) (*issues_model.PullRequest, string, string, error) {
	title := strings.TrimSpace(in.Note)
	if title == "" {
		title, _ = changesetSuggestion(p.files, p.old)
	}
	title, err := proposalTitleOf(title, false)
	if err != nil {
		return nil, "", "", err
	}
	branch, err := freeBranch(ctx, in.Repo, gitRepo, putlive.AskBranch(in.Doer.ID, slug(fileStem(picked.rows[0].Path))))
	if err != nil {
		return nil, "", "", err
	}
	body := proposalBody(p.files, p.old)
	message := title + "\n\n" + body
	head, err := pushChangeset(ctx, in.Doer, in.Repo, p.ref.Commit, p.files, message, git.BranchPrefix+branch, "", false)
	if field, ok := errors.AsType[*ProposalFieldError](err); ok && field.Field == "pull" {
		return nil, "", "", &ProposalRefused{Message: "the repository's branch rules keep you from writing " + branch}
	} else if err != nil {
		return nil, "", "", err
	}
	pr, err := openPull(ctx, in.Doer, in.Repo, in.Repo, branch, in.Repo.DefaultBranch, p.ref.Commit, title, body)
	if errors.Is(err, user_model.ErrBlockedUser) || errors.Is(err, issues_model.ErrMustCollaborator) {
		return nil, "", "", &ProposalRefused{Message: "the repository doesn't take a pull request from you"}
	} else if err != nil {
		return nil, "", "", err
	}
	return pr, head, message, nil
}

// openAsk is the doer's open Save and ask pull request whose one commit makes exactly these changes, with its head and
// message, nil when none does.
func openAsk(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, gitRepo *git.Repository, p *proposal) (*issues_model.PullRequest, string, string, error) {
	prefix := git.BranchPrefix + putlive.AskBranch(doer.ID, "")
	out, _, runErr := gitcmd.NewCommand("for-each-ref", "--format=%(refname:strip=2)").AddDynamicArguments(prefix).WithRepo(repo).RunStdString(ctx)
	if runErr != nil {
		return nil, "", "", runErr
	}
	touched := container.Set[string]{}
	for _, f := range p.files {
		touched.AddMultiple(f.Path, f.From)
	}
	touched.Remove("")
	for branch := range strings.FieldsSeq(out) {
		pr, has, err := DraftPull(ctx, repo, branch)
		if err != nil {
			return nil, "", "", err
		} else if !has {
			continue
		}
		commit, err := gitRepo.GetBranchCommit(ctx, branch)
		if err != nil {
			return nil, "", "", err
		}
		if commit.ParentCount() != 1 {
			continue
		}
		parent, err := commit.ParentID(0)
		if err != nil {
			return nil, "", "", err
		}
		base, _, runErr := gitcmd.NewCommand("merge-base").AddDynamicArguments(commit.ID.String(), p.ref.Commit).WithRepo(repo).RunStdString(ctx)
		if runErr != nil || strings.TrimSpace(base) != parent.String() { // else it holds more than its own commit
			continue
		}
		names, _, runErr := gitcmd.NewCommand("diff", "--name-only", "--no-renames", "-z").AddDynamicArguments(parent.String(), commit.ID.String()).WithRepo(repo).RunStdString(ctx)
		if runErr != nil {
			return nil, "", "", runErr
		}
		changed := container.SetOf(strings.Split(strings.TrimSuffix(names, "\x00"), "\x00")...)
		if len(changed) != len(touched) || !touched.Contains(changed.Values()...) {
			continue
		}
		if same, err := unsavedApplied(ctx, repo, commit.ID.String(), p.files); err != nil {
			return nil, "", "", err
		} else if same {
			return pr, commit.ID.String(), commit.MessageUTF8(), nil
		}
	}
	return nil, "", "", nil
}

// TakenBack is a Save and ask taken back: its changes as unsaved changes again, or why they couldn't come in.
type TakenBack struct {
	Unsaved []*Unsaved `json:"unsaved"`
	Problem string     `json:"problem,omitempty"`
}

// TakeBackAsk closes doer's own open Save and ask pull request, while its branch is still at head, and takes its changes
// in as unsaved changes again through the old-draft import. When they can't come in (an unsaved change to one of its
// files, say), the pull request stays closed and its branch is offered to take in, so nothing is lost and a retry is
// the same import.
func TakeBackAsk(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, number int64, head string) (*TakenBack, error) {
	if err := unsavedAccess(ctx, doer, repo, true); err != nil {
		return nil, err
	}
	pr, err := issues_model.GetPullRequestByIndex(ctx, repo.ID, number)
	if issues_model.IsErrPullRequestNotExist(err) {
		return nil, util.ErrNotExist
	} else if err != nil {
		return nil, err
	}
	if pr.HeadRepoID != repo.ID || putlive.AskOwnerID(pr.HeadBranch) != doer.ID {
		return nil, util.ErrNotExist
	}
	if err := closeAsk(ctx, doer, repo, pr, head); err != nil {
		return nil, err
	}
	rows, err := ImportOldDraft(ctx, doer, repo, pr.HeadBranch, head)
	if problem := takeInProblem(err); problem != "" {
		return &TakenBack{Unsaved: []*Unsaved{}, Problem: problem}, nil
	} else if err != nil {
		return nil, err
	}
	return &TakenBack{Unsaved: rows}, nil
}

// AskWaiting is one of a person's Save and asks whose pull request is still open, as their bar shows it.
type AskWaiting struct {
	Number int64        `json:"number"`
	URL    string       `json:"url"`
	Head   string       `json:"head"`
	Files  []string     `json:"files"`
	Review *DraftReview `json:"review,omitempty"`
}

// OpenAsks are doer's Save and asks in repo whose pull request is open, oldest first.
func OpenAsks(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) ([]*AskWaiting, error) {
	out, _, runErr := gitcmd.NewCommand("for-each-ref", "--sort=committerdate", "--format=%(refname:strip=2) %(objectname)").AddDynamicArguments(git.BranchPrefix + putlive.AskBranch(doer.ID, "")).WithRepo(repo).RunStdString(ctx)
	if runErr != nil {
		return nil, runErr
	}
	var asks []*AskWaiting
	for line := range strings.Lines(out) {
		branch, head, _ := strings.Cut(strings.TrimSpace(line), " ")
		pr, has, err := DraftPull(ctx, repo, branch)
		if err != nil {
			return nil, err
		} else if !has {
			continue
		}
		a := &AskWaiting{Number: pr.Index, URL: pullLink(repo, pr.Index), Head: head, Files: []string{}}
		d, err := readDraft(ctx, repo, branch, func(string) bool { return true }, false)
		if err != nil {
			return nil, err
		}
		for _, c := range d.Changes {
			a.Files = append(a.Files, c.Path)
		}
		if a.Review, err = ReadDraftReview(ctx, repo, pr); err != nil {
			return nil, err
		}
		asks = append(asks, a)
	}
	return asks, nil
}

// closeAsk closes a Save and ask's pull request while its branch is still at head; closed already is fine.
func closeAsk(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, pr *issues_model.PullRequest, head string) error {
	release, err := draftLock(ctx, repo.ID, pr.HeadBranch)
	if err != nil {
		return err
	}
	defer release()
	if err := pr.LoadIssue(ctx); err != nil {
		return err
	}
	if pr.HasMerged {
		return &ProposalRefused{Message: "it went live already: History puts the version before back"}
	}
	if pr.Issue.IsClosed {
		return nil
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return err
	}
	defer closer.Close()
	if at, err := gitRepo.GetBranchCommitID(ctx, pr.HeadBranch); err != nil || at != head {
		return &ProposalStale{Message: "the pull request changed since this page read it: look at it there"}
	}
	return closeWaitingPull(ctx, doer, repo, pr)
}

// takeInProblem is why an import was refused, in the person's words; "" for anything else.
func takeInProblem(err error) string {
	if refused, ok := errors.AsType[*ProposalRefused](err); ok {
		return "your request for review is closed, but its changes couldn't come back yet: " + refused.Message
	}
	if stale, ok := errors.AsType[*ProposalStale](err); ok {
		return stale.Message
	}
	if errors.Is(err, util.ErrNotExist) {
		return "your request for review is closed; it had no changes left to take back"
	}
	return ""
}

// UndoInput is an Undo of a Save: production put back to the version before it.
type UndoInput struct {
	Doer      *user_model.User
	Perm      access_model.Permission
	Repo      *repo_model.Repository
	Commit    string // the version the Save made, which must still be production's head
	Note      string
	Reviewers []int64
	Teams     []int64
}

// UndoSave puts production back to the version before Commit, as a Restore of it does, while Commit is still
// production's head; after that History restores what's needed.
func UndoSave(ctx context.Context, in *UndoInput) (*Promoted, error) {
	if err := unsavedAccess(ctx, in.Doer, in.Repo, true); err != nil {
		return nil, err
	}
	if !fullCommitID.MatchString(in.Commit) {
		return nil, &ProposalFieldError{Field: "commit", Message: "say which save to undo"}
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, in.Repo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	if head, err := gitRepo.GetBranchCommitID(ctx, in.Repo.DefaultBranch); err != nil {
		return nil, err
	} else if head != in.Commit {
		return nil, &ProposalStale{Message: "production changed since that save: put back what you need from History"}
	}
	commit, err := gitRepo.GetCommit(ctx, in.Commit)
	if err != nil {
		return nil, err
	}
	if commit.ParentCount() == 0 {
		return nil, &ProposalRefused{Message: "that is production's first version: there is nothing before it"}
	}
	previous, err := commit.ParentID(0)
	if err != nil {
		return nil, err
	}
	return Restore(ctx, &RestoreInput{
		Doer: in.Doer, Perm: in.Perm, Repo: in.Repo, Version: previous.String(), Production: in.Commit,
		Note: in.Note, Reviewers: in.Reviewers, Teams: in.Teams,
	})
}

// commitChangeset writes files onto base as one commit in the git repository at dir, with an index of its own, and is
// that commit; nothing points at it yet.
func commitChangeset(ctx context.Context, doer *user_model.User, gitRepo *git.Repository, dir, index, base string, files []ProposalFile, message string) (string, error) {
	baseCommit, err := gitRepo.GetCommit(ctx, base)
	if err != nil {
		return "", err
	}
	sig := doer.NewGitSig()
	now := time.Now().Format(time.RFC3339)
	env := append(os.Environ(),
		"GIT_AUTHOR_NAME="+sig.Name, "GIT_AUTHOR_EMAIL="+sig.Email, "GIT_AUTHOR_DATE="+now,
		"GIT_COMMITTER_NAME="+sig.Name, "GIT_COMMITTER_EMAIL="+sig.Email, "GIT_COMMITTER_DATE="+now,
		"GIT_INDEX_FILE="+index,
	)
	run := func(cmd *gitcmd.Command) (string, error) {
		out, _, err := cmd.WithDir(dir).WithEnv(env).RunStdString(ctx)
		return strings.TrimSpace(out), err
	}
	if _, err := run(gitcmd.NewCommand("read-tree").AddDynamicArguments(base)); err != nil {
		return "", fmt.Errorf("read-tree: %w", err)
	}
	objFmt, err := gitRepo.GetObjectFormat(ctx)
	if err != nil {
		return "", err
	}
	for _, f := range files {
		if f.Op == "delete" || f.Op == "rename" { // --force-remove needs a work tree; mode 0 removes the path in a bare repository
			remove := fmt.Sprintf("0 %s\t%s\x00", objFmt.EmptyObjectID(), f.at())
			if _, err := run(gitcmd.NewCommand("update-index", "--remove", "-z", "--index-info").WithStdinBytes([]byte(remove))); err != nil {
				return "", fmt.Errorf("update-index: %w", err)
			}
		}
		if f.Op == "delete" {
			continue
		}
		mode := git.EntryModeBlob
		if f.Op == "update" { // keeps an executable bit
			entry, err := baseCommit.GetTreeEntryByPath(ctx, gitRepo, f.Path)
			if err != nil {
				return "", err
			}
			mode = entry.Mode()
		}
		hash, err := run(gitcmd.NewCommand("hash-object", "-w", "--stdin").WithStdinBytes(f.Content))
		if err != nil {
			return "", fmt.Errorf("hash-object: %w", err)
		}
		if _, err := run(gitcmd.NewCommand("update-index", "--add", "--cacheinfo").AddDynamicArguments(mode.String() + "," + hash + "," + f.Path)); err != nil {
			return "", fmt.Errorf("update-index: %w", err)
		}
	}
	tree, err := run(gitcmd.NewCommand("write-tree"))
	if err != nil {
		return "", fmt.Errorf("write-tree: %w", err)
	}
	commit, err := run(gitcmd.NewCommand("commit-tree", "--no-gpg-sign").AddOptionValues("-p", base).AddOptionValues("-m", message).AddDynamicArguments(tree))
	if err != nil {
		return "", fmt.Errorf("commit-tree: %w", err)
	}
	return commit, nil
}
