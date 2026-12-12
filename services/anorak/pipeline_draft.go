// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/anorak/ownstore"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/gitdiff"
	repo_service "gitea.dev/services/repository"
	files_service "gitea.dev/services/repository/files"
)

// maxDraftChanges bounds the files a draft's state lists; a draft past it still saves, Propose refuses it by the limits.
const maxDraftChanges = 500

// Draft is a person's draft in a pipeline repository, against production, its default branch.
type Draft struct {
	Branch     string
	Head       string // "" while the person has none
	Production string // production's head
	Base       string // where the draft left production: their merge base, production's head without a draft
	SavedUnix  timeutil.TimeStamp
	Changes    []DraftChange // the pipeline, node and server files the draft changes since Base
}

// DraftChange is one file a draft changes.
type DraftChange struct {
	Path    string `json:"path"`
	From    string `json:"from,omitempty"` // a rename's old path
	Op      string `json:"op"`             // create, update, delete or rename
	Changes int    `json:"changes"`        // as the bar counts them: a changed pipeline file's marked and removed nodes, else 1
}

// Count is the changes the draft makes, as the bar says them.
func (d *Draft) Count() int {
	n := 0
	for _, c := range d.Changes {
		n += c.Changes
	}
	return n
}

// DraftMarks is how a pipeline file differs from where the draft left production: changed and new nodes, and the
// nodes it removes. Where a card sits is a comment, so moving one marks nothing.
type DraftMarks struct {
	Nodes   map[string]string `json:"nodes"` // changed or new
	Removed []string          `json:"removed"`
}

// NodeMarks compares a pipeline file's content with its version in production, node by node.
func NodeMarks(file string, base, cur []byte) *DraftMarks {
	m := &DraftMarks{Nodes: map[string]string{}, Removed: []string{}}
	for _, n := range changedNodes(file, base, cur).Nodes {
		switch {
		case n.Added:
			m.Nodes[n.ID] = "new"
		case n.Removed:
			m.Removed = append(m.Removed, n.ID)
		default:
			m.Nodes[n.ID] = "changed"
		}
	}
	return m
}

// RunNodeChanges is how cur differs, node by node, from file as a run ran it at runCommit: "changed" for a node edited
// since, "new" for one added since. Not ok when either version can't be read or parsed, so nothing can be told.
func RunNodeChanges(ctx context.Context, ciRepo *repo_model.Repository, runCommit, file string, cur []byte) (map[string]string, bool, error) {
	if !fullCommitID.MatchString(runCommit) {
		return nil, false, nil
	}
	ran, err := ReadPipelineSource(ctx, ciRepo, runCommit, file)
	if errors.Is(err, util.ErrNotExist) || errors.Is(err, ErrPipelineFileTooLarge) || git.IsErrNotExist(err) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	parses := func(b []byte) bool {
		_, err := pipeline.ParseGraph(file, b)
		return err == nil
	}
	if !parses(ran) || !parses(cur) {
		return nil, false, nil
	}
	return NodeMarks(file, ran, cur).Nodes, true, nil
}

// countChange counts what a changed pipeline file changes inside, at least 1.
func countChange(ctx context.Context, repo *repo_model.Repository, base, head string, c *DraftChange) {
	c.Changes = 1
	if c.Op != "update" || fileKind(c.Path) != kindPipeline {
		return
	}
	old, err := ReadPipelineSource(ctx, repo, base, c.Path)
	if err != nil {
		return
	}
	cur, err := ReadPipelineSource(ctx, repo, head, c.Path)
	if err != nil {
		return
	}
	m := NodeMarks(c.Path, old, cur)
	c.Changes = max(1, len(m.Nodes)+len(m.Removed))
}

func (d *Draft) Exists() bool { return d.Head != "" }

// ProductionMoved reports whether production took changes since the draft left it.
func (d *Draft) ProductionMoved() bool { return d.Head != "" && d.Base != d.Production }

func draftLock(ctx context.Context, repoID int64, branch string) (globallock.ReleaseFunc, error) {
	return globallock.Lock(ctx, fmt.Sprintf("anorak_draft:%d:%s", repoID, branch))
}

// DraftRef is whose draft a branch of a pipeline repository is: a person's own, or an agent task's pipeline branch,
// which the task's driver owns.
type DraftRef struct {
	Branch  string
	OwnerID int64
	Task    *anorak_model.AgentTask // a task's draft
}

// staleMessage says the draft changed since the person's page read it.
func (r DraftRef) staleMessage() string {
	if r.Task != nil {
		return "the draft changed since this page read it: the agent pushed to it, or you saved it in another tab"
	}
	return "your draft changed since this page read it, in another tab or on another device"
}

// OwnDraft is a person's own draft.
func OwnDraft(userID int64) DraftRef {
	return DraftRef{Branch: ownstore.DraftBranch(userID), OwnerID: userID}
}

// ResolveDraft answers whose draft branch is in repo; false when it is nobody's.
func ResolveDraft(ctx context.Context, repo *repo_model.Repository, branch string) (DraftRef, bool, error) {
	if id := ownstore.DraftOwnerID(branch); id != 0 {
		return OwnDraft(id), true, nil
	}
	row, has, err := anorak_model.GetReadyAgentCIBranchByName(ctx, repo.ID, branch)
	if err != nil || !has {
		return DraftRef{}, false, err
	}
	task, has, err := db.GetByID[anorak_model.AgentTask](ctx, row.TaskID)
	if err != nil || !has {
		return DraftRef{}, false, err
	}
	return DraftRef{Branch: branch, OwnerID: task.DriverID, Task: task}, true, nil
}

// doerDraft is the draft at branch when doer owns it, their own for "", else util.ErrNotExist.
func doerDraft(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, branch string) (DraftRef, error) {
	if branch == "" {
		return OwnDraft(doer.ID), nil
	}
	ref, ok, err := ResolveDraft(ctx, repo, branch)
	if err != nil {
		return ref, err
	}
	if !ok || ref.OwnerID != doer.ID {
		return ref, util.ErrNotExist
	}
	return ref, nil
}

// TaskDrafts are the drafts in repo of the agent tasks userID drives (every driver's for 0), newest first.
func TaskDrafts(ctx context.Context, repo *repo_model.Repository, userID int64) ([]DraftRef, error) {
	rows, err := anorak_model.ListDriverCIBranches(ctx, repo.ID, userID)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	out := make([]DraftRef, 0, len(rows))
	for _, row := range rows {
		task, has, err := db.GetByID[anorak_model.AgentTask](ctx, row.TaskID)
		if err != nil {
			return nil, err
		}
		if has {
			out = append(out, DraftRef{Branch: row.Branch, OwnerID: task.DriverID, Task: task})
		}
	}
	return out, nil
}

// draftPageLink is the Pipelines page on a draft branch of pipeline repository ci: its code repository's for its own
// store, else its own.
func draftPageLink(ctx context.Context, ci *repo_model.Repository, branch string) string {
	return pipelinesPageOf(ctx, ci) + "?" + url.Values{"ref_type": {"branch"}, "ref": {branch}}.Encode()
}

// pipelinesPageOf is the Pipelines page of pipeline repository ci: its code repository's for its own store.
func pipelinesPageOf(ctx context.Context, ci *repo_model.Repository) string {
	if code, err := anorak_model.StoreCodeRepo(ctx, ci.ID); err == nil && code != nil {
		return code.Link() + "/pipelines"
	}
	return ci.Link() + "/pipelines"
}

// ReadDraft reads the draft at branch in repo.
func ReadDraft(ctx context.Context, repo *repo_model.Repository, branch string) (*Draft, error) {
	return readDraft(ctx, repo, branch, pipelineFile, true)
}

// pipelineFile is a pipeline repository's own file: a pipeline, node or server file, not a workflow.
func pipelineFile(p string) bool { k := fileKind(p); return k != "" && k != kindWorkflow }

// readDraft reads the draft at branch in repo, listing the files ours takes, with the nodes a pipeline file changes
// counted when countNodes.
func readDraft(ctx context.Context, repo *repo_model.Repository, branch string, ours func(string) bool, countNodes bool) (*Draft, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	d := &Draft{Branch: branch}
	if d.Production, err = gitRepo.GetBranchCommitID(ctx, repo.DefaultBranch); err != nil {
		return nil, err
	}
	d.Base = d.Production
	head, err := gitRepo.GetBranchCommit(ctx, d.Branch)
	if git.IsErrNotExist(err) || errors.Is(err, util.ErrNotExist) {
		return d, nil
	} else if err != nil {
		return nil, err
	}
	d.Head, d.SavedUnix = head.ID.String(), timeutil.TimeStamp(head.Committer.When.Unix())
	if base, err := git.MergeBase(ctx, gitRepo, d.Production, d.Head); err == nil {
		d.Base = base
	} else if !errors.Is(err, util.ErrNotExist) { // unrelated histories compare against production as it is
		return nil, err
	}
	if d.Changes, err = draftChanges(ctx, gitRepo, d.Base, d.Head, ours); err != nil {
		return nil, err
	}
	for i := range d.Changes {
		if d.Changes[i].Changes = 1; countNodes {
			countChange(ctx, repo, d.Base, d.Head, &d.Changes[i])
		}
	}
	return d, nil
}

// draftChanges are the files ours takes that head changes since base: a rename between a file ours takes and one it
// doesn't is a delete or a create.
func draftChanges(ctx context.Context, gitRepo *git.Repository, base, head string, ours func(string) bool) ([]DraftChange, error) {
	if base == head {
		return nil, nil
	}
	tree, err := gitdiff.GetDiffTree(ctx, gitRepo, false, base, head)
	if err != nil {
		return nil, err
	}
	var out []DraftChange
	for _, f := range tree.Files {
		switch {
		case f.Status == "renamed" && ours(f.BasePath) && ours(f.HeadPath):
			out = append(out, DraftChange{Path: f.HeadPath, From: f.BasePath, Op: "rename"})
			continue
		case f.Status == "modified" || f.Status == "typechanged":
			if ours(f.HeadPath) {
				out = append(out, DraftChange{Path: f.HeadPath, Op: "update"})
			}
			continue
		}
		if f.Status != "added" && ours(f.BasePath) { // deleted, or renamed to a path that isn't ours
			out = append(out, DraftChange{Path: f.BasePath, Op: "delete"})
		}
		if f.Status != "deleted" && ours(f.HeadPath) {
			out = append(out, DraftChange{Path: f.HeadPath, Op: "create"})
		}
		if len(out) >= maxDraftChanges {
			break
		}
	}
	return out, nil
}

// SaveDraftInput is a page's unsaved changes going into a draft of the person's.
type SaveDraftInput struct {
	Doer   *user_model.User
	Repo   *repo_model.Repository
	Branch string // the page's: production while the person has no draft, else their draft or their agent task's
	Files  []ProposalFile
}

// DraftExists refuses a save from production by someone who has a draft already, made since their page read it.
type DraftExists struct{ Branch string }

func (e *DraftExists) Error() string {
	return "you have a draft already, " + e.Branch + ": your changes go there"
}

// SaveDraft writes the changes as one commit by the person on their draft, or their agent task's: on the head the
// draft's page read, or for their first save on production's head as their new draft branch. Files that don't validate
// save as they are; nothing starts.
func SaveDraft(ctx context.Context, in *SaveDraftInput) (string, error) {
	fromProduction := in.Branch == in.Repo.DefaultBranch
	ref, err := doerDraft(ctx, in.Repo, in.Doer, util.Iif(fromProduction, "", in.Branch))
	if err != nil {
		return "", err
	}
	draft := ref.Branch
	if len(in.Files) == 0 {
		return "", &ProposalFieldError{Field: "content", Message: "there is nothing to save"}
	}
	release, err := draftLock(ctx, in.Repo.ID, draft)
	if err != nil {
		return "", err
	}
	defer release()
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, in.Repo)
	if err != nil {
		return "", err
	}
	defer closer.Close()
	if fromProduction {
		if gitRepo.IsBranchExist(ctx, draft) {
			return "", &DraftExists{Branch: draft}
		}
	}
	p, err := prepareChangeset(ctx, in.Repo, in.Branch, in.Files, true)
	if err != nil {
		return "", err
	}
	if len(p.files) == 0 {
		return "", &ProposalFieldError{Field: "content", Message: "there is nothing to save: the changes are the files as they are"}
	}
	moved := &ProposalStale{Message: ref.staleMessage()}
	if fromProduction {
		moved = &ProposalStale{Message: "you saved a draft in another tab or on another device meanwhile"}
	}
	head, err := commitOnto(ctx, in.Doer, in.Repo, in.Branch, draft, draftMessage(p.files), p.ref.Commit, p.files, func(context.Context) error { return nil }, moved)
	if refused, ok := errors.AsType[*ProposalFieldError](err); ok && refused.Field == "pull" {
		return "", &ProposalRefused{Message: "the repository's branch rules keep you from saving to " + draft}
	} else if err != nil {
		return "", err
	}
	return head, nil
}

// draftMessage is a save's commit message, naming its files.
func draftMessage(files []ProposalFile) string {
	names := make([]string, 0, 3)
	for _, f := range files {
		if len(names) == 3 {
			return fmt.Sprintf("Save draft: %s and %d more", strings.Join(names, ", "), len(files)-3)
		}
		names = append(names, f.Path)
	}
	return "Save draft: " + strings.Join(names, ", ")
}

// DiscardDraft deletes a draft branch of the person's ("" for their own), which closes its open pull request, as long
// as its head is the one their page read.
func DiscardDraft(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, branch, head string) error {
	ref, err := doerDraft(ctx, repo, doer, branch)
	if err != nil {
		return err
	}
	release, err := draftLock(ctx, repo.ID, ref.Branch)
	if err != nil {
		return err
	}
	defer release()
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return err
	}
	defer closer.Close()
	draft := ref.Branch
	at, err := gitRepo.GetBranchCommitID(ctx, draft)
	if git.IsErrNotExist(err) || errors.Is(err, util.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if at != head {
		return &ProposalStale{Message: ref.staleMessage()}
	}
	if err := repo_service.DeleteBranch(ctx, doer, repo, gitRepo, draft); err != nil && !git.IsErrBranchNotExist(err) {
		return err
	}
	return nil
}

// DraftPull is the open pull request from the draft at branch into production, if there is one.
func DraftPull(ctx context.Context, repo *repo_model.Repository, branch string) (*issues_model.PullRequest, bool, error) {
	pr, err := issues_model.GetUnmergedPullRequest(ctx, repo.ID, repo.ID, branch, repo.DefaultBranch, issues_model.PullRequestFlowGithub)
	if issues_model.IsErrPullRequestNotExist(err) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	return pr, true, pr.LoadIssue(ctx)
}

// prepareDraftProposal is a saved draft of the person's (in.Branch) as a changeset against where it left production:
// each file read at the draft's head, starting from its blob there, validated as a proposal is. in.Files becomes those
// files.
func prepareDraftProposal(ctx context.Context, in *ProposalInput) (*proposal, error) {
	if _, err := doerDraft(ctx, in.CIRepo, in.Doer, in.Branch); err != nil {
		return nil, err
	}
	d, err := ReadDraft(ctx, in.CIRepo, in.Branch)
	if err != nil {
		return nil, err
	}
	if !d.Exists() {
		return nil, util.ErrNotExist
	}
	if len(d.Changes) == 0 {
		return nil, &ProposalFieldError{Field: "content", Message: "your draft has nothing that isn't in production"}
	}
	p := &proposal{ref: PipelineRef{Type: "branch", Name: in.CIRepo.DefaultBranch, Commit: d.Base}, old: map[string][]byte{}, draft: d}
	drafts := make(map[string]FileDraft, len(d.Changes))
	for _, c := range d.Changes {
		f := ProposalFile{Path: c.Path, From: c.From, Op: c.Op}
		if c.Op != "create" {
			if p.old[c.Path], err = readDraftFile(ctx, in.CIRepo, d.Base, f.at()); err != nil {
				return nil, err
			}
			if f.Blob, err = PipelineFileBlobID(ctx, in.CIRepo, d.Base, f.at()); err != nil {
				return nil, err
			}
		}
		if c.Op != "delete" {
			if f.Content, err = readDraftFile(ctx, in.CIRepo, d.Head, c.Path); err != nil {
				return nil, err
			}
		}
		p.files = append(p.files, f)
		drafts[f.Path] = FileDraft{Op: f.Op, From: f.From, Content: string(f.Content)}
	}
	if err := CheckChangeset(drafts); err != nil {
		return nil, err
	}
	slices.SortStableFunc(p.files, func(a, b ProposalFile) int { return opOrder[a.Op] - opOrder[b.Op] })
	if err := validateChangeset(ctx, in.CIRepo, d.Base, p.files); err != nil {
		return nil, err
	}
	startsOn, findings, err := draftStartRules(ctx, in.Doer, in.CIRepo, d)
	if err != nil {
		return nil, err
	} else if len(findings) > 0 {
		return nil, &ProposalInvalid{Findings: findings}
	}
	p.startsOn = startsOn
	in.Files = p.files
	return p, nil
}

func readDraftFile(ctx context.Context, repo *repo_model.Repository, commit, p string) ([]byte, error) {
	content, err := ReadPipelineSource(ctx, repo, commit, p)
	if errors.Is(err, ErrPipelineFileTooLarge) {
		return nil, &ProposalFieldError{Field: "content", Message: p + ": " + err.Error()}
	}
	return content, err
}

// openDraftPull opens the pull request from the person's draft into production.
func openDraftPull(ctx context.Context, in *ProposalInput, title string, p *proposal) (*issues_model.PullRequest, error) {
	pr, err := openPull(ctx, in.Doer, in.CIRepo, in.CIRepo, in.Branch, in.CIRepo.DefaultBranch, p.ref.Commit, title, proposalBody(p.files, p.old))
	if errors.Is(err, user_model.ErrBlockedUser) || errors.Is(err, issues_model.ErrMustCollaborator) {
		return nil, &ProposalRefused{Message: "the repository doesn't take a pull request from you"}
	} else if err != nil {
		return nil, err
	}
	return pr, nil
}

// DraftConflicts asks which version to keep of each file that both the draft and production changed in ways that don't
// combine.
type DraftConflicts struct{ Files []string }

func (e *DraftConflicts) Error() string {
	return "pick your version or production's of " + strings.Join(e.Files, ", ")
}

// UpdateDraft brings production's changes since the draft left it into a draft of the person's ("" for their own), as
// one merge commit by them on the head their page read. A file both changed that doesn't combine takes the version
// choices names for it, "mine" or "production"; without a choice for each it answers DraftConflicts and changes nothing.
func UpdateDraft(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, branch, head string, choices map[string]string) (string, error) {
	if !git.DefaultFeatures().SupportGitMergeTree {
		return "", &ProposalRefused{Message: "updating a draft needs git 2.40 or newer on the server"}
	}
	ref, err := doerDraft(ctx, repo, doer, branch)
	if err != nil {
		return "", err
	}
	release, err := draftLock(ctx, repo.ID, ref.Branch)
	if err != nil {
		return "", err
	}
	defer release()
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return "", err
	}
	defer closer.Close()
	draft := ref.Branch
	stale := &ProposalStale{Message: ref.staleMessage()}
	if at, err := gitRepo.GetBranchCommitID(ctx, draft); err != nil || at != head {
		return "", stale
	}
	prod, err := gitRepo.GetBranchCommitID(ctx, repo.DefaultBranch)
	if err != nil {
		return "", err
	}
	base, err := git.MergeBase(ctx, gitRepo, prod, head)
	if err != nil {
		return "", err
	}
	if base == prod {
		return head, nil // production has nothing the draft lacks
	}
	tree, conflicted, files, err := mergeTree(ctx, gitRepo, head, prod, base)
	if err != nil {
		return "", err
	}
	mineCommit, err := gitRepo.GetCommit(ctx, head)
	if err != nil {
		return "", err
	}
	prodCommit, err := gitRepo.GetCommit(ctx, prod)
	if err != nil {
		return "", err
	}
	entryOf := func(c *git.Commit, p string) (*git.TreeEntry, bool, error) {
		e, err := c.GetTreeEntryByPath(ctx, gitRepo, p)
		if git.IsErrNotExist(err) {
			return nil, false, nil
		}
		return e, err == nil, err
	}
	var unmapped, missing []string
	for _, p := range files {
		_, inMine, err := entryOf(mineCommit, p)
		if err != nil {
			return "", err
		}
		_, inProd, err := entryOf(prodCommit, p)
		if err != nil {
			return "", err
		}
		if !inMine && !inProd {
			unmapped = append(unmapped, p)
		} else if c := choices[p]; c != "mine" && c != "production" {
			missing = append(missing, p)
		}
	}
	if conflicted && len(files) == 0 || len(unmapped) > 0 {
		names := strings.Join(unmapped, ", ")
		if names == "" {
			names = "files git couldn't name"
		}
		return "", &ProposalRefused{Message: "these changes can't be combined here: " + names + ". Copy what you need, discard your draft and start again from production."}
	}
	if len(missing) > 0 {
		return "", &DraftConflicts{Files: missing}
	}

	t, err := files_service.NewTemporaryUploadRepository(repo)
	if err != nil {
		return "", err
	}
	defer t.Close()
	if err := t.Clone(ctx, draft, true); err != nil {
		return "", err
	}
	if len(files) > 0 {
		if err := t.SetIndexToTree(ctx, tree); err != nil {
			return "", err
		}
		for _, p := range files {
			from := mineCommit
			if choices[p] == "production" {
				from = prodCommit
			}
			e, ok, err := entryOf(from, p)
			if err != nil {
				return "", err
			}
			if !ok {
				if err := t.RemoveFilesFromIndex(ctx, p); err != nil {
					return "", err
				}
			} else if err := t.AddObjectToIndex(ctx, e.Mode().String(), e.ID.String(), p); err != nil {
				return "", err
			}
		}
		if tree, err = t.WriteTree(ctx); err != nil {
			return "", err
		}
	}
	commit, err := t.CommitTree(ctx, &files_service.CommitTreeUserOptions{
		ParentCommitID: head, MergeParentID: prod, TreeHash: tree, DoerUser: doer,
		CommitMessage: "Update draft from " + repo.DefaultBranch,
	})
	if err != nil {
		return "", err
	}
	if err := t.Push(ctx, doer, commit, draft, false); err != nil {
		return "", addPushError(err, stale)
	}
	return commit, nil
}

// mergeTree merges head and other at base in the object store only, answering the merged tree and every conflicted
// path once, which git.MergeTree caps.
func mergeTree(ctx context.Context, gitRepo *git.Repository, head, other, base string) (tree string, conflicted bool, files []string, err error) {
	out, _, runErr := gitcmd.NewCommand("merge-tree", "--write-tree", "-z", "--name-only", "--no-messages").
		AddOptionFormat("--merge-base=%s", base).AddDynamicArguments(head, other).WithRepo(gitRepo).RunStdString(ctx)
	conflicted = gitcmd.IsErrorExitCode(runErr, 1)
	if runErr != nil && !conflicted {
		return "", false, nil, fmt.Errorf("merge-tree: %w", runErr)
	}
	parts := strings.Split(strings.TrimRight(out, "\x00"), "\x00")
	tree = parts[0]
	for _, p := range parts[1:] {
		if p != "" && !slices.Contains(files, p) {
			files = append(files, p)
		}
	}
	return tree, conflicted, files, nil
}
