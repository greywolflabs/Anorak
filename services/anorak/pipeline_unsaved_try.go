// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

// TriesRef holds the commits Try first runs, one per run, out of the branches; refs/anorak/ takes no pushes. It is
// also those runs' DraftBranch, so a person's tries of one pipeline replace each other.
const TriesRef = "refs/anorak/tries/"

// TriesKept is how long a try's commit stays after its run ends.
const TriesKept = 30 * 24 * time.Hour

// TryUnsavedInput is Try first: some of the person's unsaved changes, on production's head, run once.
type TryUnsavedInput struct {
	Doer   *user_model.User
	Repo   *repo_model.Repository // the pipeline repository
	Rows   []UnsavedPick
	File   string      // the pipeline to run, as the changes leave it
	RepoID int64       // the code repo it runs in; may be left out when there's one
	Ref    git.RefName // the code ref it runs on; its default branch when empty
	Params map[string]any
}

// TryUnsaved runs a pipeline once as production's head with the picked unsaved changes on it, as Try draft runs a
// draft: the commit is kept at TriesRef + the run's ID, never on a branch, and the changes stay unsaved.
func TryUnsaved(ctx context.Context, in *TryUnsavedInput) (*anorak_model.Run, error) {
	if err := unsavedAccess(ctx, in.Doer, in.Repo, true); err != nil {
		return nil, err
	}
	release, err := unsavedLock(ctx, in.Repo.ID, in.Doer.ID)
	if err != nil {
		return nil, err
	}
	defer release()
	commit, _, err := triedCommit(ctx, in.Doer, in.Repo, in.Rows)
	if err != nil {
		return nil, err
	}
	repos, err := TryRepos(ctx, in.Doer, in.Repo)
	if err != nil {
		return nil, err
	}
	repo, err := tryRepoOf(repos, in.RepoID)
	if err != nil {
		return nil, err
	}
	ref := in.Ref
	if ref == "" {
		ref = git.RefNameFromBranch(repo.DefaultBranch)
	}
	content, pl, err := readTryFile(ctx, in.Repo, commit, in.File)
	if err != nil {
		return nil, err
	}
	params, err := tryParams(in.File, pl, in.Params)
	if err != nil {
		return nil, err
	}
	req := &RunRequest{
		TriggerName: StartRuleOf(in.File, content).Name, Repo: repo, Doer: in.Doer, CIRepo: in.Repo, CICommitSHA: commit,
		Stages: [][]string{{in.File}}, Params: params, Debug: true, NoStatus: true, Draft: true, DraftBranch: TriesRef,
	}
	if err := setTryRef(ctx, in.Doer, repo, ref, req); err != nil {
		return nil, err
	}
	// one try at a time per person and pipeline, so the newest always finds and replaces the others
	releaseTry, err := globallock.Lock(ctx, fmt.Sprintf("anorak_try:%d:%d:unsaved:%s", in.Repo.ID, in.Doer.ID, in.File))
	if err != nil {
		return nil, err
	}
	run, err := insertRun(ctx, req)
	if err != nil {
		releaseTry()
		return nil, fmt.Errorf("%w: %w", ErrRunNotRecorded, err)
	}
	if err := keepTry(ctx, in.Repo, run.ID, commit); err != nil {
		releaseTry()
		finishRun(ctx, run.ID, anorak_model.RunFailure, "the tried changes couldn't be kept")
		return nil, err
	}
	cancelOlderDraftRuns(ctx, run)
	releaseTry()
	beginRun(ctx, req, run)
	return run, nil
}

// TryUnsavedCheck is what Try first's dialog offers for the picked unsaved changes: the pipelines they make or change
// (the page's file first when it is one), the repos, the picked repo's refs and the picked file's inputs. Head is the
// tried commit, written but kept by nothing until a try runs it.
func TryUnsavedCheck(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, rows []UnsavedPick, opts TryOptions) (*TryCheck, error) {
	if err := unsavedAccess(ctx, doer, repo, true); err != nil {
		return nil, err
	}
	release, err := unsavedLock(ctx, repo.ID, doer.ID)
	if err != nil {
		return nil, err
	}
	defer release()
	commit, p, err := triedCommit(ctx, doer, repo, rows)
	if err != nil {
		return nil, err
	}
	changes := make([]DraftChange, 0, len(p.files))
	for _, f := range p.files {
		changes = append(changes, DraftChange{Path: f.Path, Op: f.Op})
	}
	files, err := tryFiles(ctx, repo, commit, changes, opts.Page)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, &TryError{Message: "these changes have no pipeline to try"}
	}
	return tryCheckAt(ctx, doer, repo, commit, files, opts)
}

// triedCommit writes the picked unsaved changes onto production's head as one commit, under the unsaved lock.
func triedCommit(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, rows []UnsavedPick) (string, *proposal, error) {
	picked, err := pickUnsaved(ctx, doer, repo, rows)
	if err != nil {
		return "", nil, err
	}
	p, err := prepareProposal(ctx, &ProposalInput{Doer: doer, CIRepo: repo, Branch: repo.DefaultBranch, Files: picked.files, unsaved: true})
	if err != nil { // changes production already has stay too: only a save or discard drops them
		return "", nil, err
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return "", nil, err
	}
	defer closer.Close()
	scratch, _, cancel, err := repo_module.CreateTemporaryGitRepo("anorak-try") // for the index only
	if err != nil {
		return "", nil, err
	}
	defer cancel()
	title, _ := changesetSuggestion(p.files, p.old)
	commit, err := commitChangeset(ctx, doer, gitRepo, gitrepo.RepoLocalPath(repo), filepath.Join(scratch, "index"), p.ref.Commit, p.files, "Try first: "+title)
	return commit, p, err
}

// tryRepoOf is the code repo picked from repos, the only one when id is 0.
func tryRepoOf(repos []*repo_model.Repository, id int64) (*repo_model.Repository, error) {
	if id == 0 && len(repos) == 1 {
		return repos[0], nil
	}
	if i := slices.IndexFunc(repos, func(r *repo_model.Repository) bool { return r.ID == id }); i >= 0 {
		return repos[i], nil
	}
	if len(repos) == 0 {
		return nil, &TryError{Message: "trying changes takes changing a repository's code and running its Actions", Forbidden: true}
	}
	names := make([]string, 0, len(repos))
	for _, r := range repos {
		names = append(names, fmt.Sprintf("%s (%d)", r.FullName(), r.ID))
	}
	if id == 0 {
		return nil, &TryError{Message: "say which repository to try them in: " + strings.Join(names, ", ")}
	}
	return nil, &TryError{Message: "you can't try these changes in that repository; you can in " + strings.Join(names, ", "), Forbidden: true}
}

// TryUnsavedStarted is TryUnsaved answered as run_pipeline answers a run.
func TryUnsavedStarted(ctx context.Context, in *TryUnsavedInput) (*agent.PipelineRunStarted, error) {
	run, err := TryUnsaved(ctx, in)
	if err != nil {
		return nil, err
	}
	repo, err := repo_model.GetRepositoryByID(ctx, run.RepoID)
	if err != nil {
		return nil, err
	}
	return pipelineRunStarted(ctx, repo, run), nil
}

func keepTry(ctx context.Context, repo *repo_model.Repository, runID int64, commit string) error {
	_, _, err := gitcmd.NewCommand("update-ref").AddDynamicArguments(TriesRef+strconv.FormatInt(runID, 10), commit, "").WithRepo(repo).RunStdString(ctx)
	return err
}

// sweepTries removes the try commits whose run is gone or ended over TriesKept ago, in every pipeline repository and
// every repository a try ran from, as one no longer a pipeline repository.
func sweepTries(ctx context.Context) error {
	ids, err := anorak_model.PipelineRepoIDs(ctx)
	if err != nil {
		return err
	}
	tried, err := anorak_model.DraftRunCIRepoIDs(ctx, TriesRef)
	if err != nil {
		return err
	}
	ids.AddMultiple(tried...)
	for id := range ids {
		repo, err := repo_model.GetRepositoryByID(ctx, id)
		if repo_model.IsErrRepoNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		if err := sweepTriesIn(ctx, repo, time.Now().Add(-TriesKept)); err != nil {
			log.Error("%s sweeping tries in %s: %v", logPrefix, repo.FullName(), err)
		}
	}
	return nil
}

// sweepTriesIn removes repo's try commits whose run is gone or ended before ended.
func sweepTriesIn(ctx context.Context, repo *repo_model.Repository, ended time.Time) error {
	out, _, runErr := gitcmd.NewCommand("for-each-ref", "--format=%(objectname) %(refname)").AddDynamicArguments(TriesRef).WithRepo(repo).RunStdString(ctx)
	if runErr != nil {
		return runErr
	}
	before := timeutil.TimeStamp(ended.Unix())
	for line := range strings.Lines(out) {
		sha, ref, _ := strings.Cut(strings.TrimSpace(line), " ")
		id, err := strconv.ParseInt(strings.TrimPrefix(ref, TriesRef), 10, 64)
		if err != nil {
			continue
		}
		run, err := anorak_model.GetRun(ctx, id)
		if err != nil && !errors.Is(err, util.ErrNotExist) {
			return err
		}
		if err == nil && run.CIRepoID == repo.ID && (!run.Status.IsDone() || run.UpdatedUnix > before) {
			continue
		}
		if _, _, err := gitcmd.NewCommand("update-ref", "-d").AddDynamicArguments(ref, sha).WithRepo(repo).RunStdString(ctx); err != nil {
			log.Error("%s removing %s in %s: %v", logPrefix, ref, repo.FullName(), err)
		}
	}
	return nil
}
