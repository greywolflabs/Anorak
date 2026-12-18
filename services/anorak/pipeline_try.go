// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/repository"
	"gitea.dev/modules/util"
)

// maxTryPulls bounds the open pull requests Try draft offers, newest first.
const maxTryPulls = 50

// TryError refuses a draft run for a reason the person can see. Forbidden says it's about what they may do, Moved that
// their draft changed since the dialog read it.
type TryError struct {
	Message   string
	Forbidden bool
	Moved     bool
}

func (e *TryError) Error() string { return e.Message }

// TryOptions are Try draft's dialog: the pipeline, the code repo it runs in, the code ref (refs/heads/x, refs/tags/x or
// refs/pull/N/head), the pipeline's inputs, and the draft head the dialog read.
type TryOptions struct {
	File   string
	RepoID int64
	Ref    git.RefName
	Params map[string]any
	Head   string
	Page   string // the page's file, offered first when it is a pipeline in the draft
	Branch string // the draft: the person's own when empty, else theirs, such as their agent task's
}

// TryRepo is a code repo a draft can run in.
type TryRepo struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	DefaultBranch string `json:"default_branch"`
}

// TryPull is an open pull request a draft can run on.
type TryPull struct {
	Index  int64  `json:"index"`
	Title  string `json:"title"`
	Branch string `json:"branch"`
	Ref    string `json:"ref"`
}

// TryCheck is what Try draft's dialog offers: the pipelines, the repos, the picked repo's refs and the picked file's
// inputs, all at the draft's head.
type TryCheck struct {
	Head     string           `json:"head"`
	Files    []string         `json:"files"`
	File     string           `json:"file"`
	Repos    []TryRepo        `json:"repos"`
	RepoID   int64            `json:"repo_id"`
	Branches []string         `json:"branches"`
	Tags     []string         `json:"tags"`
	Pulls    []TryPull        `json:"pulls"`
	Params   []pipeline.Param `json:"params"`
	Problem  string           `json:"problem,omitempty"` // why the picked file can't run, as Try would refuse it
}

// tryAccess checks doer may run a draft in codeRepo: code read, else util.ErrNotExist; code write, Actions write and
// Actions on, which is what pushing a workflow and running it with the repo's secrets takes.
func tryAccess(ctx context.Context, doer *user_model.User, codeRepo *repo_model.Repository) error {
	perm, err := access_model.GetDoerRepoPermission(ctx, codeRepo, doer)
	if err != nil {
		return err
	}
	switch {
	case !perm.CanRead(unit_model.TypeCode):
		return util.ErrNotExist
	case !perm.CanWrite(unit_model.TypeCode) || !perm.CanWrite(unit_model.TypeActions) || codeRepo.IsArchived:
		return &TryError{Message: "trying a draft takes changing " + codeRepo.FullName() + "'s code and running its Actions", Forbidden: true}
	case unit_model.TypeActions.UnitGlobalDisabled() || !codeRepo.UnitEnabled(ctx, unit_model.TypeActions):
		return &TryError{Message: "Actions is disabled for " + codeRepo.FullName(), Forbidden: true}
	}
	return nil
}

// TryRepos are the code repos doer may run ciRepo's drafts in, by name: the repos that use the pipeline repo.
func TryRepos(ctx context.Context, doer *user_model.User, ciRepo *repo_model.Repository) ([]*repo_model.Repository, error) {
	uses, err := TriggersUsingCIRepo(ctx, doer, ciRepo)
	if err != nil {
		return nil, err
	}
	var candidates []*repo_model.Repository
	for _, u := range uses {
		if !slices.ContainsFunc(candidates, func(r *repo_model.Repository) bool { return r.ID == u.Repo.ID }) {
			candidates = append(candidates, u.Repo)
		}
	}
	repos := candidates[:0]
	for _, r := range candidates {
		if ok, _, err := CanUsePipelineRepo(ctx, r, ciRepo); err != nil {
			return nil, err
		} else if !ok { // as a member's own repo that lost access
			continue
		}
		if err := tryAccess(ctx, doer, r); err == nil {
			repos = append(repos, r)
		} else if !errors.Is(err, util.ErrNotExist) && !errors.As(err, new(*TryError)) {
			return nil, err
		}
	}
	return repos, nil
}

// tryDraft reads a draft of doer's in ciRepo (branch, their own when empty) for a try: it must exist, may be saved by
// doer, and when head is given must still be there.
func tryDraft(ctx context.Context, doer *user_model.User, ciRepo *repo_model.Repository, branch, head string) (*Draft, error) {
	perm, err := access_model.GetDoerRepoPermission(ctx, ciRepo, doer)
	if err != nil {
		return nil, err
	}
	if !perm.CanRead(unit_model.TypeCode) {
		return nil, util.ErrNotExist
	}
	ref, err := doerDraft(ctx, ciRepo, doer, branch)
	if err != nil {
		return nil, err
	}
	if may, err := perm.CanWriteRef(ctx, ciRepo.ID, doer, git.RefNameFromBranch(ref.Branch)); err != nil {
		return nil, err
	} else if !may || ciRepo.IsArchived {
		return nil, &TryError{Message: "you can't save drafts in " + ciRepo.FullName(), Forbidden: true}
	}
	d, err := ReadDraft(ctx, ciRepo, ref.Branch)
	if err != nil {
		return nil, err
	}
	if !d.Exists() {
		return nil, &TryError{Message: "save your draft first: Try draft runs what your draft has saved"}
	}
	if head != "" && head != d.Head {
		return nil, &TryError{Message: "your draft changed since the dialog opened: try again", Moved: true}
	}
	return d, nil
}

// tryFiles are the pipelines a try can run at head: the page's file when it is a pipeline there, then the pipelines the
// changes make or change.
func tryFiles(ctx context.Context, ciRepo *repo_model.Repository, head string, changes []DraftChange, page string) ([]string, error) {
	var files []string
	if CanonicalPipelinePath(page) {
		if _, err := ReadPipelineSource(ctx, ciRepo, head, page); err == nil {
			files = append(files, page)
		} else if !errors.Is(err, util.ErrNotExist) && !errors.Is(err, ErrPipelineFileTooLarge) {
			return nil, err
		}
	}
	for _, c := range changes {
		if c.Op != "delete" && fileKind(c.Path) == kindPipeline && !slices.Contains(files, c.Path) {
			files = append(files, c.Path)
		}
	}
	return files, nil
}

// readTryFile reads and parses a pipeline of the draft, a TryError when it can't run.
func readTryFile(ctx context.Context, ciRepo *repo_model.Repository, head, file string) ([]byte, *pipeline.Pipeline, error) {
	if !CanonicalPipelinePath(file) {
		return nil, nil, &TryError{Message: "pick a pipeline to try"}
	}
	content, err := ReadPipelineSource(ctx, ciRepo, head, file)
	if errors.Is(err, util.ErrNotExist) {
		return nil, nil, &TryError{Message: file + " isn't there to try"}
	} else if errors.Is(err, ErrPipelineFileTooLarge) {
		return nil, nil, &TryError{Message: fmt.Sprintf("%s: %v", file, err)}
	} else if err != nil {
		return nil, nil, err
	}
	p, err := pipeline.ParseFile(file, content)
	if err != nil {
		return nil, nil, &TryError{Message: fmt.Sprintf("%s: %v", file, err)}
	}
	return content, p, nil
}

// TryDraftCheck answers Try draft's dialog for doer's draft in ciRepo.
func TryDraftCheck(ctx context.Context, doer *user_model.User, ciRepo *repo_model.Repository, opts TryOptions) (*TryCheck, error) {
	d, err := tryDraft(ctx, doer, ciRepo, opts.Branch, "")
	if err != nil {
		return nil, err
	}
	files, err := tryFiles(ctx, ciRepo, d.Head, d.Changes, opts.Page)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, &TryError{Message: "your draft has no pipeline to try"}
	}
	return tryCheckAt(ctx, doer, ciRepo, d.Head, files, opts)
}

// tryCheckAt is what a try's dialog offers at head of ciRepo, for files.
func tryCheckAt(ctx context.Context, doer *user_model.User, ciRepo *repo_model.Repository, head string, files []string, opts TryOptions) (*TryCheck, error) {
	c := &TryCheck{Head: head, Files: files, Branches: []string{}, Tags: []string{}, Pulls: []TryPull{}, Params: []pipeline.Param{}}
	var err error
	c.File = c.Files[0]
	if slices.Contains(c.Files, opts.File) {
		c.File = opts.File
	}
	repos, err := TryRepos(ctx, doer, ciRepo)
	if err != nil {
		return nil, err
	}
	if len(repos) == 0 {
		return nil, &TryError{Message: "trying a draft takes changing a repository's code and running its Actions", Forbidden: true}
	}
	repo := repos[0]
	for _, r := range repos {
		c.Repos = append(c.Repos, TryRepo{ID: r.ID, Name: r.FullName(), DefaultBranch: r.DefaultBranch})
		if r.ID == opts.RepoID {
			repo = r
		}
	}
	c.RepoID = repo.ID
	if c.Branches, c.Tags, c.Pulls, err = tryRefs(ctx, repo); err != nil {
		return nil, err
	}
	if _, p, err := readTryFile(ctx, ciRepo, head, c.File); err != nil {
		var refused *TryError
		if !errors.As(err, &refused) {
			return nil, err
		}
		c.Problem = refused.Message
	} else if p.Params != nil {
		c.Params = p.Params
	}
	return c, nil
}

// tryRefs are what a draft can run on in repo: its branches, the default first, its tags, and its open pull requests
// between its own branches, newest first.
func tryRefs(ctx context.Context, repo *repo_model.Repository) (branches, tags []string, pulls []TryPull, _ error) {
	branches, err := branchNamesOf(ctx, repo)
	if err != nil {
		return nil, nil, nil, err
	}
	if tags, err = repo_model.GetTagNamesByRepoID(ctx, repo.ID); err != nil {
		return nil, nil, nil, err
	}
	prs, _, err := issues_model.PullRequests(ctx, repo.ID, &issues_model.PullRequestsOptions{
		ListOptions: db.ListOptions{PageSize: maxTryPulls}, State: "open", SortType: "newest",
	})
	if err != nil {
		return nil, nil, nil, err
	}
	pulls = []TryPull{}
	for _, pr := range prs {
		if isForkPullRequest(pr) {
			continue
		}
		if err := pr.LoadIssue(ctx); err != nil {
			return nil, nil, nil, err
		}
		pulls = append(pulls, TryPull{Index: pr.Index, Title: pr.Issue.Title, Branch: pr.HeadBranch, Ref: pr.GetGitHeadRefName()})
	}
	return branches, tags, pulls, nil
}

func branchNamesOf(ctx context.Context, repo *repo_model.Repository) ([]string, error) {
	names, err := git_model.FindBranchNames(ctx, git_model.FindBranchOptions{RepoID: repo.ID, IsDeletedBranch: optional.Some(false), ListOptions: db.ListOptionsAll})
	if err != nil {
		return nil, err
	}
	if i := slices.Index(names, repo.DefaultBranch); i > 0 {
		names = slices.Insert(slices.Delete(names, i, i+1), 0, repo.DefaultBranch)
	}
	return names, nil
}

// tryPull is the open pull request of repo a draft runs on for ref refs/pull/N/head; a fork's is refused.
func tryPull(ctx context.Context, repo *repo_model.Repository, ref git.RefName) (*issues_model.PullRequest, error) {
	num, ok := strings.CutSuffix(strings.TrimPrefix(ref.String(), git.PullPrefix), "/head")
	index, err := strconv.ParseInt(num, 10, 64)
	if !ok || err != nil || !strings.HasPrefix(ref.String(), git.PullPrefix) {
		return nil, pipeline.FieldErrors{{Field: "ref", Message: "pick a branch, tag or pull request of " + repo.FullName()}}
	}
	pr, err := issues_model.GetPullRequestByIndex(ctx, repo.ID, index)
	if issues_model.IsErrPullRequestNotExist(err) {
		return nil, pipeline.FieldErrors{{Field: "ref", Message: fmt.Sprintf("#%d isn't a pull request of %s", index, repo.FullName())}}
	} else if err != nil {
		return nil, err
	}
	if err := pr.LoadIssue(ctx); err != nil {
		return nil, err
	}
	switch {
	case pr.HasMerged || pr.Issue.IsClosed:
		return nil, pipeline.FieldErrors{{Field: "ref", Message: fmt.Sprintf("#%d is closed", index)}}
	case isForkPullRequest(pr):
		return nil, pipeline.FieldErrors{{Field: "ref", Message: "a pull request from a fork can't be picked"}}
	}
	pr.BaseRepo = repo
	return pr, nil
}

// StartDraftRun runs the pipeline as doer's saved draft in ciRepo has it, once, on a ref of a code repo, as doer: a run
// with no trigger that posts no status, isn't a pipeline's last run, starts no chained runs and is never cancelled by
// real runs, nor cancels them. It replaces doer's running draft runs of the same pipeline. Errors are util.ErrNotExist,
// a TryError, or pipeline.FieldErrors on ref and params.*.
func StartDraftRun(ctx context.Context, doer *user_model.User, ciRepo *repo_model.Repository, opts TryOptions) (*anorak_model.Run, error) {
	d, err := tryDraft(ctx, doer, ciRepo, opts.Branch, opts.Head)
	if err != nil {
		return nil, err
	}
	repos, err := TryRepos(ctx, doer, ciRepo)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(repos, func(r *repo_model.Repository) bool { return r.ID == opts.RepoID })
	if i < 0 {
		return nil, &TryError{Message: "you can't try this draft in that repository", Forbidden: true}
	}
	repo := repos[i]
	content, p, err := readTryFile(ctx, ciRepo, d.Head, opts.File)
	if err != nil {
		return nil, err
	}
	params, err := tryParams(opts.File, p, opts.Params)
	if err != nil {
		return nil, err
	}

	req := &RunRequest{
		TriggerName: StartRuleOf(opts.File, content).Name, Repo: repo, Doer: doer, CIRepo: ciRepo, CICommitSHA: d.Head,
		Stages: [][]string{{opts.File}}, Params: params, Debug: true, NoStatus: true, Draft: true, DraftBranch: d.Branch,
	}
	if err := setTryRef(ctx, doer, repo, opts.Ref, req); err != nil {
		return nil, err
	}
	// one try at a time per person, draft and pipeline, so the newest always finds and replaces the others
	release, err := globallock.Lock(ctx, fmt.Sprintf("anorak_try:%d:%d:%s:%s", ciRepo.ID, doer.ID, d.Branch, opts.File))
	if err != nil {
		return nil, err
	}
	run, err := insertRun(ctx, req)
	if err != nil {
		release()
		return nil, fmt.Errorf("%w: %w", ErrRunNotRecorded, err)
	}
	cancelOlderDraftRuns(ctx, run)
	release()
	beginRun(ctx, req, run)
	return run, nil
}

// tryParams are the pipeline's inputs a try was given, checked, as pipeline.FieldErrors on params.* or a TryError.
func tryParams(file string, p *pipeline.Pipeline, given map[string]any) (map[string]any, error) {
	params := map[string]any{}
	for _, param := range p.Params {
		if v, ok := given[param.Name]; ok {
			params[param.Name] = v
		}
	}
	if err := p.Validate(params); err != nil {
		errs, ok := errors.AsType[pipeline.FieldErrors](err)
		if !ok {
			return nil, &TryError{Message: fmt.Sprintf("%s: %v", file, err)}
		}
		for i := range errs {
			errs[i].Field = "params." + errs[i].Field
		}
		return nil, errs
	}
	return params, nil
}

// setTryRef sets what a try runs on: a branch or tag as a run by hand (dispatched when the file declares
// workflow_dispatch), or an open pull request as its synchronize, with its payload. Errors are pipeline.FieldErrors on
// ref.
func setTryRef(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, ref git.RefName, req *RunRequest) error {
	if ref.IsBranch() || ref.IsTag() {
		commit, err := codeCommit(ctx, repo, ref)
		if errors.Is(err, util.ErrNotExist) {
			return pipeline.FieldErrors{{Field: "ref", Message: ref.ShortName() + " isn't in " + repo.FullName()}}
		} else if err != nil {
			return err
		}
		commits := repository.NewPushCommits()
		commits.HeadCommit = repository.CommitToPushCommit(commit)
		commits.Commits, commits.Len = []*repository.PushCommit{commits.HeadCommit}, 1
		pushOpts := &repository.PushUpdateOptions{RefFullName: ref, NewCommitID: commit.ID.String()}
		req.Ref, req.CommitSHA, req.Manual = ref, commit.ID.String(), true
		req.Payload = pushPayloadFunc(ctx, doer, repo, pushOpts, commits)
		return nil
	}
	pr, err := tryPull(ctx, repo, ref)
	if err != nil {
		return err
	}
	head, err := pullHeadSHA(ctx, pr)
	if err != nil {
		return err
	}
	req.Ref, req.CommitSHA, req.PullRequest = git.RefName(pr.GetGitHeadRefName()), head, pr
	req.Payload = pullRequestPayloadFunc(ctx, doer, pr, &pullActivity{name: "synchronize", head: head})
	return nil
}

// cancelOlderDraftRuns cancels the person's running draft runs of run's pipeline started before it, so racing tries
// leave the newest.
func cancelOlderDraftRuns(ctx context.Context, run *anorak_model.Run) {
	older, err := anorak_model.OlderDraftRunsOf(ctx, run)
	if err != nil {
		log.Error("%s older draft runs of run %d: %v", logPrefix, run.ID, err)
		return
	}
	for _, o := range older {
		if err := cancelRun(ctx, o.ID, fmt.Sprintf("replaced by draft run #%d", run.ID), false, false); err != nil {
			log.Error("%s cancel draft run %d for run %d: %v", logPrefix, o.ID, run.ID, err)
		}
	}
}
