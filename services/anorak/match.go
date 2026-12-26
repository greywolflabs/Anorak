// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	packages_model "gitea.dev/models/packages"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/actions/workflowpattern"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	container_module "gitea.dev/modules/packages/container"
	"gitea.dev/modules/repository"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
)

// RunRequest is a matched trigger, ready to run its stages at the CI repo's commit.
type RunRequest struct {
	TriggerID       int64
	TriggerName     string
	Repo            *repo_model.Repository
	Doer            *user_model.User
	Event           string
	Ref             git.RefName
	CommitSHA       string
	PullRequest     *issues_model.PullRequest // set for pull request events
	CIRepo          *repo_model.Repository
	CICommitSHA     string
	Stages          [][]string
	Params          map[string]any
	Payload         payloadFunc
	Manual          bool // started from the Run form
	Debug           bool // a manual run of a trigger without the Manual Trigger event
	ForkPullRequest bool
	NeedApproval    bool                         // a fork pull request that nobody vouched for yet
	CancelOlder     bool                         // the trigger cancels its older running runs of the same ref
	Err             error                        // why the run cannot start, reported as a failed run
	History         *anorak_model.TriggerHistory // saved with the run, for a run started by hand or without a status
	TriggerVersion  *int64                       // the trigger's version the run is saved only at, for a pinned manual run
	Cause           *anorak_model.Run            // the run whose tool node's write caused the event
	LoopGuard       string                       // why the loop guard doesn't start it, recorded with no commit status
	NoStatus        bool                         // its event has no commit of its own: no commit status, a History row instead
	Draft           bool                         // Try draft: also Debug and NoStatus, with no trigger and no History row
	DraftBranch     string                       // the draft a Try draft runs
	UpdateTry       bool                         // Try it first: also Debug and NoStatus, on a use's offered version
}

var executeRun func(ctx context.Context, req *RunRequest)

func init() { executeRun = func(ctx context.Context, req *RunRequest) { startRun(ctx, req) } } // set here, as a run's end starts the runs chained to it

// matchEvent is one event. ref is what its filters match, such as the pushed ref or the pull request's target branch, and
// sha the commit it runs on.
type matchEvent struct {
	typ          string
	activity     string
	reviewState  string // the verdict of a pull_request_review event's review
	ref          git.RefName
	sha          string
	labels       []string                          // the names a labeled or unlabeled event added or removed
	command      string                            // an issue_comment event's first line, which its commands filter matches
	changedFiles func() ([]string, bool)           // false when they could not be computed
	skip         func() bool                       // a skip string asks for nothing to run
	cause        func() (int64, error)             // the run whose tool node's write caused it, 0 for none
	noStatus     bool                              // no commit of its own: its runs post no status and filtered triggers no skipped
	pkg          *packageEvent                     // a registry_package event's package version
	history      []anorak_model.TriggerFieldChange // more of an event without a commit of its own, for its History row
	needApproval bool                              // its starter can't write the code repo, so its runs wait for approval
	fork         bool                              // it came from a fork pull request's code, so its runs get no secrets
	chain        *chainEvent                       // a workflow_run event's finished run
	allowTrigger func(*anorak_model.Trigger) bool  // nil allows every trigger; one it refuses neither runs nor counts as filtered
	// noCancelOlder keeps its runs from cancelling the trigger's older ones, which were about other things, such as another issue
	noCancelOlder bool
}

// packageEvent is the package version a registry_package event's filters match.
type packageEvent struct {
	typ, name, version string
}

// matchTriggers produces at most one run request per trigger, however many of its event configs match. filtered are the triggers
// with a config for e's event whose branch, tag or path filters left e out; one whose condition is false is in neither.
func matchTriggers(ctx context.Context, repo *repo_model.Repository, e *matchEvent, newRequest func() *RunRequest) (requests []*RunRequest, filtered []*anorak_model.Trigger, _ error) {
	triggers, err := anorak_model.ListTriggers(ctx, repo.ID)
	if err != nil || len(triggers) == 0 {
		return nil, nil, err
	}
	isPipelineRepo, err := anorak_model.IsPipelineRepo(ctx, repo.ID)
	if err != nil {
		return nil, nil, err
	}
	if isPipelineRepo {
		if draft, err := draftRefEvent(ctx, repo, e); err != nil || draft {
			return nil, nil, err
		}
	}
	ciRepos, err := ListVisiblePipelineRepos(ctx, repo)
	if err != nil {
		return nil, nil, err
	}
	for _, t := range triggers {
		if !t.Enabled || !runnableIn(t, repo, isPipelineRepo) {
			continue
		}
		matched := matchingEvents(t.Events, func(ev *anorak_model.EventConfig) bool { return matchEventConfig(ev, e) })
		if len(matched) == 0 {
			if slices.ContainsFunc(t.Events, func(ev *anorak_model.EventConfig) bool { return matchEventType(ev, e) }) {
				filtered = append(filtered, t)
			}
			continue
		}
		if e.allowTrigger != nil && !e.allowTrigger(t) {
			continue
		}
		req := newRequest()
		start := startOf(ctx, repo, req, e.typ, matched)
		if start == nil || fillRequest(ctx, req, repo, t, e.typ, ciRepos) {
			continue
		}
		start.apply(req)
		requests = append(requests, req)
	}
	return requests, filtered, nil
}

// runnableIn reports whether t may run in repo: in a pipeline repo only the start rule of one of its own runs-here
// files, while the triggers it had before it became one stay as they were, never running.
func runnableIn(t *anorak_model.Trigger, repo *repo_model.Repository, isPipelineRepo bool) bool {
	return !isPipelineRepo || t.IsFileOwned() && t.CIRepoID == repo.ID
}

// OwnRunIn reports whether run, one of repo's, is a run of one of its runs-here pipelines when repo is a pipeline repo:
// of its own file, by a start rule of a file or one that is gone since, as when runs-here was turned off.
func OwnRunIn(ctx context.Context, repo *repo_model.Repository, run *anorak_model.Run, isPipelineRepo bool) (bool, error) {
	if !isPipelineRepo {
		return true, nil
	} else if run.CIRepoID != repo.ID {
		return false, nil
	}
	t, err := anorak_model.GetTrigger(ctx, repo.ID, run.TriggerID)
	if errors.Is(err, util.ErrNotExist) {
		return true, nil
	}
	return err == nil && t.IsFileOwned(), err
}

// draftRefEvent reports whether e pushes, makes or deletes a draft branch of a pipeline repo, which starts nothing:
// Save draft and an agent's draft run only through Try draft.
func draftRefEvent(ctx context.Context, repo *repo_model.Repository, e *matchEvent) (bool, error) {
	if e.typ != "push" && e.typ != "create" && e.typ != "delete" || !e.ref.IsBranch() {
		return false, nil
	}
	_, ok, err := ResolveDraft(ctx, repo, e.ref.BranchName())
	return ok, err
}

// draftPull reports whether pr is a draft's pull request in a pipeline repo, Promote's own, which starts nothing either;
// when that can't be read, too.
func draftPull(ctx context.Context, pr *issues_model.PullRequest) bool {
	if pr.HeadRepoID != pr.BaseRepoID {
		return false
	}
	isCI, err := anorak_model.IsPipelineRepo(ctx, pr.BaseRepoID)
	if err == nil && isCI {
		_, isCI, err = ResolveDraft(ctx, pr.BaseRepo, pr.HeadBranch)
	}
	if err != nil {
		log.Error("%s is %s#%d a draft's: %v", logPrefix, pr.BaseRepo.FullName(), pr.Index, err)
		return true
	}
	return isCI
}

// startRuleLinked reports whether t, when it is a pipeline file's row, still has the link that made it: a row left by
// an unlink or transfer that wasn't cleaned up yet never starts.
func startRuleLinked(ctx context.Context, repo *repo_model.Repository, t *anorak_model.Trigger) (bool, error) {
	if !t.IsFileOwned() || t.CIRepoID == repo.ID {
		return true, nil
	}
	return anorak_model.HasCILink(ctx, repo.ID, t.CIRepoID)
}

// fillRequest sets what a run of t takes from it, and why it can't start when its CI repo or ref is gone.
func fillRequest(ctx context.Context, req *RunRequest, repo *repo_model.Repository, t *anorak_model.Trigger, event string, ciRepos []*repo_model.Repository) (off bool) {
	req.TriggerID, req.TriggerName, req.Repo, req.Event, req.Stages, req.Params = t.ID, t.Name, repo, event, t.Stages, t.Params
	req.CancelOlder = t.CancelOlder
	if i := slices.IndexFunc(ciRepos, func(r *repo_model.Repository) bool { return r.ID == t.CIRepoID }); i < 0 {
		req.Err = errors.New("the pipeline repo is gone")
		if reason := turnOffLostMemberUseOf(ctx, repo, t); reason != "" {
			req.Err, off = &UseOffError{Reason: reason}, true
		}
	} else if linked, err := startRuleLinked(ctx, repo, t); err != nil || !linked {
		req.Err = cmp.Or(err, fmt.Errorf("%s is no longer linked to %s", repo.FullName(), ciRepos[i].FullName()))
	} else {
		req.CIRepo = ciRepos[i]
		if sha, err := ResolveCIRef(ctx, req.CIRepo, t.CIRefType, t.CIRef); err != nil {
			req.Err = err
		} else {
			req.CICommitSHA = sha
		}
	}
	return off
}

// matchEventType reports whether ev is for e's event, activity type, labels, review state, command and finished run,
// leaving its branch, tag and path filters aside. A label, comment or run outside the filter isn't the event at all, so
// it posts no skipped status over a real result.
func matchEventType(ev *anorak_model.EventConfig, e *matchEvent) bool {
	if ev.Type != e.typ || e.activity != "" && !slices.Contains(ev.ActivityTypes, e.activity) ||
		len(ev.ReviewStates) > 0 && !slices.Contains(ev.ReviewStates, e.reviewState) || !MatchCommand(ev.Commands, e.command) ||
		e.chain != nil && !matchChain(ev, e.chain) {
		return false
	}
	if len(ev.Labels) == 0 || !IsLabelActivityType(e.activity) {
		return true
	}
	return slices.ContainsFunc(e.labels, func(name string) bool {
		return slices.ContainsFunc(ev.Labels, func(want string) bool { return strings.EqualFold(want, name) })
	})
}

func matchEventConfig(ev *anorak_model.EventConfig, e *matchEvent) bool {
	if !matchEventType(ev, e) {
		return false
	}
	switch e.typ {
	case "push":
		if !matchRefFilters(ev, e.ref) {
			return false
		} else if e.ref.IsTag() {
			return true // as Actions: paths do not filter tag pushes
		}
	case "create", "delete":
		return matchRefFilters(ev, e.ref)
	case "pull_request", "pull_request_review":
		if !matchPatterns(ev.Branches, e.ref.BranchName()) {
			return false
		}
	case "release":
		return true // as Actions: a release has only activity types
	case "issues", "issue_comment", "workflow_run":
		return true // labels, commands, triggers and results filters are matchEventType's
	case "registry_package":
		return (len(ev.PackageTypes) == 0 || slices.Contains(ev.PackageTypes, e.pkg.typ)) &&
			matchPatterns(ev.PackageNames, e.pkg.name) && matchPatterns(ev.PackageVersions, e.pkg.version)
	default:
		return false
	}
	if len(ev.Paths) == 0 {
		return true
	}
	files, ok := e.changedFiles()
	return !ok || matchPatterns(ev.Paths, files...)
}

// matchRefFilters is push's branch and tag filtering, as Actions: with only one of branches and tags set, the other ref
// type never matches.
func matchRefFilters(ev *anorak_model.EventConfig, ref git.RefName) bool {
	switch {
	case ref.IsBranch():
		return (len(ev.Tags) == 0 || len(ev.Branches) > 0) && matchPatterns(ev.Branches, ref.BranchName())
	case ref.IsTag():
		return (len(ev.Branches) == 0 || len(ev.Tags) > 0) && matchPatterns(ev.Tags, ref.TagName())
	}
	return false
}

// matchPatterns uses Actions' rules: empty matches all, a later "!pattern" excludes, and any one input matching is enough.
func matchPatterns(patterns []string, inputs ...string) bool {
	if len(patterns) == 0 {
		return true
	}
	compiled, err := workflowpattern.CompilePatterns(patterns...)
	if err != nil {
		return false // validated on save, so only a pattern saved before a syntax change gets here
	}
	return !workflowpattern.Skip(compiled, inputs)
}

// changedFilesFunc computes the files changed between base and head once, on first use.
func changedFilesFunc(ctx context.Context, repo *repo_model.Repository, base, head string) func() ([]string, bool) {
	return sync.OnceValues(func() ([]string, bool) {
		if !isRealCommitID(base) {
			log.Info("%s %s@%s has no base commit, so path filters match", logPrefix, repo.FullName(), head)
			return nil, false
		}
		gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
		if err != nil {
			log.Warn("%s open %s for changed files, so path filters match: %v", logPrefix, repo.FullName(), err)
			return nil, false
		}
		defer closer.Close()
		files, err := gitRepo.GetFilesChangedBetween(ctx, base, head)
		if err != nil {
			log.Warn("%s changed files %s..%s in %s, so path filters match: %v", logPrefix, base, head, repo.FullName(), err)
			return nil, false
		}
		return files, true
	})
}

func matchAndRun(ctx context.Context, repo *repo_model.Repository, e *matchEvent, newRequest func() *RunRequest) {
	requests, filtered, err := matchTriggers(ctx, repo, e, newRequest)
	if err != nil {
		log.Error("%s match %s event in %s: %v", logPrefix, e.typ, repo.FullName(), err)
		return
	}
	if len(requests)+len(filtered) > 0 && e.skip != nil && e.skip() { // only read the commit when a trigger cares
		return
	}
	guardLoops(ctx, repo, e, requests)
	for _, req := range requests {
		req.CancelOlder = req.CancelOlder && !e.noCancelOlder
		if e.noStatus {
			req.NoStatus = true
			req.History = eventHistory(req, e)
		}
		executeRun(ctx, req)
	}
	if !e.noStatus {
		postSkippedStatuses(ctx, repo, e.sha, filtered)
	}
}

// eventHistory is the History row of a run that no commit status points to, so its trigger's History lists it.
func eventHistory(req *RunRequest, e *matchEvent) *anorak_model.TriggerHistory {
	h := &anorak_model.TriggerHistory{
		OwnerID: req.Repo.OwnerID, RepoID: req.Repo.ID, TriggerID: req.TriggerID, Action: anorak_model.TriggerHistoryEvent,
		Changes: []anorak_model.TriggerFieldChange{{Field: "event", After: e.typ}},
	}
	if req.Doer != nil {
		h.DoerID = req.Doer.ID
	}
	if e.ref != "" {
		h.Changes = append(h.Changes, anorak_model.TriggerFieldChange{Field: "ref", After: e.ref.String()})
	}
	h.Changes = append(h.Changes, e.history...)
	h.Changes = append(h.Changes, anorak_model.TriggerFieldChange{Field: "commit", After: req.CommitSHA})
	return h
}

// matchDefaultBranchEvent runs an event without a commit of its own on the default branch's head, posting no commit
// status (TJ, issue 748 1a). e.ref stays what its filters match.
func matchDefaultBranchEvent(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, e *matchEvent, payload payloadFunc) {
	sha, ok := defaultBranchHead(ctx, repo, e.typ)
	if !ok {
		return
	}
	e.sha, e.noStatus = sha, true
	ref := git.RefNameFromBranch(repo.DefaultBranch)
	matchAndRun(ctx, repo, e, func() *RunRequest {
		return &RunRequest{Doer: doer, Ref: ref, CommitSHA: sha, Payload: payload, NeedApproval: e.needApproval, ForkPullRequest: e.fork}
	})
}

// defaultBranchHead is the default branch's head an event without a commit of its own runs on, false for none.
func defaultBranchHead(ctx context.Context, repo *repo_model.Repository, event string) (string, bool) {
	if repo.IsEmpty || repo.DefaultBranch == "" {
		return "", false
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		log.Error("%s open %s for its default branch: %v", logPrefix, repo.FullName(), err)
		return "", false
	}
	sha, err := gitRepo.GetBranchCommitID(ctx, repo.DefaultBranch)
	closer.Close()
	if err != nil || !isRealCommitID(sha) {
		log.Warn("%s %s event in %s: no default branch head to run on: %v", logPrefix, event, repo.FullName(), err)
		return "", false
	}
	return sha, true
}

// commitMessage is a commit's raw message, read from repo.
var commitMessage = func(ctx context.Context, repo *repo_model.Repository, sha string) (string, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return "", err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, sha)
	if err != nil {
		return "", err
	}
	return commit.MessageRaw, nil
}

// skipCI reports whether the commit's message, or the pull request's title, holds one of Actions' skip strings
// ([actions] SKIP_WORKFLOW_STRINGS), which skips a push or pull request event as Actions does: no run, no status.
func skipCI(ctx context.Context, repo *repo_model.Repository, sha, title string) bool {
	message, err := commitMessage(ctx, repo, sha)
	if err != nil {
		log.Warn("%s cannot read the commit message of %s@%s, so only a title can skip it: %v", logPrefix, repo.FullName(), sha, err)
	}
	for _, s := range setting.Actions.SkipWorkflowStrings {
		if strings.Contains(title, s) || strings.Contains(message, s) {
			log.Info("%s %s@%s skips its triggers: %q", logPrefix, repo.FullName(), sha, s)
			return true
		}
	}
	return false
}

// matchPush matches a push to a repo. A new ref also sends CreateRef, which runs only create triggers.
func matchPush(ctx context.Context, pusher *user_model.User, repo *repo_model.Repository, opts *repository.PushUpdateOptions, commits *repository.PushCommits) {
	if isActionsBot(pusher) {
		return
	}
	ref, payload := opts.RefFullName, pushPayloadFunc(ctx, pusher, repo, opts, commits)
	matchAndRun(ctx, repo, &matchEvent{
		typ: "push", ref: ref, sha: opts.NewCommitID, changedFiles: changedFilesFunc(ctx, repo, opts.OldCommitID, opts.NewCommitID),
		skip:  func() bool { return skipCI(ctx, repo, opts.NewCommitID, "") },
		cause: pushCause(ctx, repo, pusher, ref, opts.OldCommitID, opts.NewCommitID),
	},
		func() *RunRequest {
			return &RunRequest{Doer: pusher, Ref: ref, CommitSHA: opts.NewCommitID, Payload: payload}
		})
}

// pullActivity is one pull request event: its Actions activity type and what its payload and filters take.
type pullActivity struct {
	name     string
	before   string                // synchronize: the head it moved from
	head     string                // synchronize: the new head, read from the base repo when empty
	oldBase  string                // edited: the target branch it had before
	added    []*issues_model.Label // labeled, unlabeled: the whole change, which both events' payloads carry
	removed  []*issues_model.Label
	cleared  bool             // unlabeled: every label was removed at once
	reviewer *user_model.User // review_requested, review_request_removed
	commitID string           // closed: the commit whose message closed it
}

// matchPullRequest matches a pull request event. On a closed pull request only closed itself runs.
func matchPullRequest(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest, act *pullActivity) {
	if err := pr.LoadIssue(ctx); err != nil {
		log.Error("%s pr.LoadIssue: %v", logPrefix, err)
		return
	}
	if pr.Issue.IsClosed && act.name != "closed" {
		return
	}
	matchPullEvent(ctx, doer, pr, act.head, func(repo *repo_model.Repository, headSHA string) (*matchEvent, payloadFunc) {
		e := &matchEvent{
			typ:          "pull_request",
			activity:     act.name,
			ref:          git.RefNameFromBranch(pr.BaseBranch),
			sha:          headSHA,
			changedFiles: changedFilesFunc(ctx, repo, pr.MergeBase, headSHA),
			skip:         func() bool { return skipCI(ctx, repo, headSHA, pr.Issue.Title) },
		}
		for _, l := range util.Iif(act.name == "labeled", act.added, act.removed) {
			e.labels = append(e.labels, l.Name)
		}
		switch {
		case act.name == "opened":
			e.cause = openedCause(ctx, repo, doer, "open_pull_request", pr.IssueID)
		case act.name == "synchronize" && pr.HeadRepoID == pr.BaseRepoID: // a tool node pushes only to the code repo
			e.cause = pushCause(ctx, repo, doer, git.RefNameFromBranch(pr.HeadBranch), act.before, headSHA)
		case act.name == "labeled":
			e.cause = firstCause(runningCallCause(ctx, repo, doer, "open_pull_request", pr.IssueID), runningCallCause(ctx, repo, doer, "add_label", pr.IssueID))
		case act.name == "unlabeled": // an exclusive label add_label sets takes its sibling's place
			e.cause = runningCallCause(ctx, repo, doer, "add_label", pr.IssueID)
		case act.name == "assigned" || act.name == "milestoned" || act.name == "review_requested": // as the opening sets them, such as code owners
			e.cause = runningCallCause(ctx, repo, doer, "open_pull_request", pr.IssueID)
		case act.name == "closed" && pr.HasMerged:
			e.cause = runningCallCause(ctx, repo, doer, "merge_pull_request", pr.IssueID)
		}
		return e, pullRequestPayloadFunc(ctx, doer, pr, act)
	})
}

// reviewState is the review_states name of a review's verdict, "" for a pending review or a review request.
func reviewState(t issues_model.ReviewType) string {
	switch t {
	case issues_model.ReviewTypeApprove:
		return "approved"
	case issues_model.ReviewTypeReject:
		return "changes_requested"
	case issues_model.ReviewTypeComment:
		return "commented"
	}
	return ""
}

// matchPullRequestReview matches a review submitted, edited or dismissed by doer, also on a closed pull request, as
// Actions. A push that dismissed it moved the head from before to headSHA; otherwise both are empty.
func matchPullRequestReview(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest, review *issues_model.Review, activity, before, headSHA string, commentID int64) {
	state := reviewState(review.Type)
	if state == "" {
		return
	}
	matchPullEvent(ctx, doer, pr, headSHA, func(repo *repo_model.Repository, headSHA string) (*matchEvent, payloadFunc) {
		e := &matchEvent{
			typ:          "pull_request_review",
			activity:     activity,
			reviewState:  state,
			ref:          git.RefNameFromBranch(pr.BaseBranch),
			sha:          headSHA,
			changedFiles: changedFilesFunc(ctx, repo, pr.MergeBase, headSHA),
		}
		switch {
		case before != "" && pr.HeadRepoID == pr.BaseRepoID: // a tool node pushes only to the code repo
			e.cause = pushCause(ctx, repo, doer, git.RefNameFromBranch(pr.HeadBranch), before, headSHA)
		case commentID != 0:
			e.cause = runningCallCause(ctx, repo, doer, "post_pull_review", commentID)
		}
		return e, pullRequestReviewPayloadFunc(ctx, doer, pr, review, activity)
	})
}

// matchPullEvent runs a pull request event's matching triggers on its head, headSHA or else the head ref the base repo
// keeps for it, with Actions' rules for fork pull requests.
func matchPullEvent(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest, headSHA string, event func(repo *repo_model.Repository, headSHA string) (*matchEvent, payloadFunc)) {
	if isActionsBot(doer) {
		return
	}
	if err := pr.LoadBaseRepo(ctx); err != nil {
		log.Error("%s pr.LoadBaseRepo: %v", logPrefix, err)
		return
	}
	repo := pr.BaseRepo
	if draftPull(ctx, pr) {
		return
	}
	var err error
	if headSHA == "" { // HeadCommitID is not stored, so read the head ref the base repo keeps for the PR
		if headSHA, err = pullHeadSHA(ctx, pr); err != nil {
			log.Error("%s head of %s#%d: %v", logPrefix, repo.FullName(), pr.Index, err)
			return
		}
	}
	if err := pr.LoadIssue(ctx); err != nil {
		log.Error("%s pr.LoadIssue: %v", logPrefix, err)
		return
	}
	fork, needApproval := isForkPullRequest(pr), false
	if fork {
		if needApproval, err = pullNeedsApproval(ctx, doer, pr); err != nil {
			log.Error("%s approval of %s#%d: %v", logPrefix, repo.FullName(), pr.Index, err)
			return
		}
	}
	e, payload := event(repo, headSHA)
	matchAndRun(ctx, repo, e, func() *RunRequest {
		return &RunRequest{
			Doer: doer, Ref: git.RefName(pr.GetGitHeadRefName()), CommitSHA: headSHA, PullRequest: pr, Payload: payload,
			ForkPullRequest: fork, NeedApproval: needApproval,
		}
	})
}

// matchRelease matches a release activity. Drafts never get here. Its runs are on the tag's commit, as Actions, and a
// deleted release whose tag is gone runs as an event without a commit of its own. A nil doer is its publisher.
func matchRelease(ctx context.Context, doer *user_model.User, rel *repo_model.Release, activity string) {
	if err := rel.LoadAttributes(ctx); err != nil {
		log.Error("%s release %d: %v", logPrefix, rel.ID, err)
		return
	}
	if doer == nil {
		doer = rel.Publisher
	}
	if isActionsBot(doer) {
		return
	}
	repo := rel.Repo
	ref, payload, sha := git.RefNameFromTag(rel.TagName), releasePayloadFunc(ctx, doer, rel, activity), rel.Sha1
	e := &matchEvent{typ: "release", activity: activity, ref: ref, changedFiles: func() ([]string, bool) { return nil, false }}
	if activity == "deleted" {
		var err error
		if sha, err = tagCommitID(ctx, repo, rel.TagName); git.IsErrNotExist(err) {
			matchDefaultBranchEvent(ctx, repo, doer, e, payload)
			return
		} else if err != nil {
			log.Error("%s tag %s of a deleted release in %s: %v", logPrefix, rel.TagName, repo.FullName(), err)
			return
		}
	} else if !isRealCommitID(sha) {
		return // a release whose tag isn't there yet has no commit to post a status on
	}
	e.sha = sha
	matchAndRun(ctx, repo, e, func() *RunRequest {
		return &RunRequest{Doer: doer, Ref: ref, CommitSHA: sha, Payload: payload}
	})
}

// tagCommitID is the commit a tag points to, peeled; a git.ErrNotExist when the tag is gone.
func tagCommitID(ctx context.Context, repo *repo_model.Repository, tag string) (string, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return "", err
	}
	defer closer.Close()
	commit, err := gitRepo.GetTagCommit(ctx, tag) // GetTagCommitID leaves an annotated tag unpeeled
	if err != nil {
		return "", err
	}
	return commit.ID.String(), nil
}

// refEventRepo reports whether a ref event by doer may start triggers: not the Actions bot's, and only a branch or tag.
func refEventRepo(doer *user_model.User, ref git.RefName) bool {
	return !isActionsBot(doer) && (ref.IsBranch() || ref.IsTag())
}

// matchCreateRef runs create triggers on a new branch's or tag's commit. A push making it also runs push triggers,
// separately, as in Actions.
func matchCreateRef(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, ref git.RefName, sha string) {
	if !isRealCommitID(sha) || !refEventRepo(doer, ref) {
		return
	}
	if ref.IsTag() { // an annotated tag's ID isn't a commit to post a status on
		gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
		if err != nil {
			log.Error("%s open %s: %v", logPrefix, repo.FullName(), err)
			return
		}
		commit, err := gitRepo.GetCommit(ctx, sha)
		closer.Close()
		if err != nil {
			log.Warn("%s commit of new tag %s in %s: %v", logPrefix, ref, repo.FullName(), err)
			return
		}
		sha = commit.ID.String()
	}
	payload := createPayloadFunc(ctx, doer, repo, ref, sha)
	matchAndRun(ctx, repo, &matchEvent{
		typ: "create", ref: ref, sha: sha, cause: pushCause(ctx, repo, doer, ref, "", sha),
	}, func() *RunRequest {
		return &RunRequest{Doer: doer, Ref: ref, CommitSHA: sha, Payload: payload}
	})
}

// matchDeleteRef runs delete triggers for a deleted branch or tag, which has no commit left, on the default branch.
func matchDeleteRef(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, ref git.RefName) {
	if !refEventRepo(doer, ref) {
		return
	}
	matchDefaultBranchEvent(ctx, repo, doer, &matchEvent{typ: "delete", ref: ref}, deletePayloadFunc(ctx, doer, repo, ref))
}

// matchPackage runs the registry_package triggers of the code repo a package is linked to, for one of its versions
// published or deleted. A package has no commit, so it is an event without a commit of its own.
func matchPackage(ctx context.Context, doer *user_model.User, pd *packages_model.PackageDescriptor, activity string) {
	repo := pd.Repository
	if repo == nil || pd.Package.Type == packages_model.TypeContainer && (pd.Package.LowerName == anorak_model.FleetImagePackage || !containerTagged(pd)) {
		return
	}
	person, causeID, err := eventStarter(ctx, doer)
	if err != nil {
		if !errors.Is(err, util.ErrNotExist) {
			log.Error("%s who published %s %s in %s: %v", logPrefix, pd.Package.Name, pd.Version.Version, repo.FullName(), err)
		}
		return
	}
	pkg := &packageEvent{typ: string(pd.Package.Type), name: pd.Package.Name, version: pd.Version.Version}
	e := &matchEvent{
		typ: "registry_package", activity: activity, pkg: pkg,
		history: []anorak_model.TriggerFieldChange{{Field: "package", After: pkg.typ + " " + pkg.name}, {Field: "version", After: pkg.version}},
	}
	if causeID != 0 {
		e.cause = func() (int64, error) { return causeID, nil }
	}
	if person != nil {
		if e.needApproval, err = writeNeedsApproval(ctx, repo, person); err != nil {
			log.Error("%s can %s write %s: %v", logPrefix, person.Name, repo.FullName(), err)
			return
		}
	}
	matchDefaultBranchEvent(ctx, repo, person, e, packagePayloadFunc(ctx, doer, pd, activity))
}

// containerTagged reports whether a container version is a tag, not one platform's untagged manifest of a multi-platform
// image, which a push sends alongside its tag.
func containerTagged(pd *packages_model.PackageDescriptor) bool {
	m, ok := pd.Metadata.(*container_module.Metadata)
	return !ok || m.IsTagged
}

// eventStarter is who the runs of an event without a commit of its own start as. A run's Actions token acts as the
// Actions bot: then it is the person who started that run (nil for a schedule), and an Anorak run is the event's cause
// for the loop guard. A util.ErrNotExist means nobody can be found, so nothing runs.
func eventStarter(ctx context.Context, doer *user_model.User) (person *user_model.User, causeID int64, _ error) {
	if doer == nil {
		return nil, 0, util.ErrNotExist
	} else if !isActionsBot(doer) {
		return doer, 0, nil
	}
	taskID, ok := user_model.GetActionsUserTaskID(doer)
	if !ok {
		return nil, 0, util.ErrNotExist
	}
	task, err := actions_model.GetTaskByID(ctx, taskID)
	if err != nil {
		return nil, 0, err
	}
	if err := task.LoadJob(ctx); err != nil {
		return nil, 0, err
	}
	actionRun, err := actions_model.GetRunByRepoAndID(ctx, task.Job.RepoID, task.Job.RunID)
	if err != nil {
		return nil, 0, err
	}
	userID := actionRun.TriggerUserID
	if f, err := anorak_model.GetRunFileByActionRun(ctx, actionRun.ID); err == nil {
		run, err := anorak_model.GetRun(ctx, f.RunID)
		if err != nil {
			return nil, 0, err
		}
		userID, causeID = run.TriggerUserID, run.ID
	} else if !errors.Is(err, util.ErrNotExist) {
		return nil, 0, err
	}
	if userID <= 0 { // a schedule, or a system user
		return nil, causeID, nil
	}
	person, err = user_model.GetUserByID(ctx, userID)
	return person, causeID, err
}

// issueActivity is one issues event: its Actions activity type and what its payload and filters take.
type issueActivity struct {
	name     string
	added    []*issues_model.Label // labeled, unlabeled: the whole change, which both events' payloads carry
	removed  []*issues_model.Label
	cleared  bool    // unlabeled: every label was removed at once
	commitID string  // closed: the commit whose message closed it
	oldTitle *string // edited: what changed, as Gitea's webhooks send it
	oldBody  *string
}

// matchIssue runs the issues triggers of an issue's repo, never for a pull request, which sends pull_request instead. An
// issue has no commit, so it is an event without a commit of its own; people who can't write the code wait for approval.
func matchIssue(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, act *issueActivity) {
	if issue.IsPull {
		return
	}
	if err := issue.LoadRepo(ctx); err != nil {
		log.Error("%s issue %d: LoadRepo: %v", logPrefix, issue.ID, err)
		return
	}
	repo := issue.Repo
	if has, err := anorak_model.HasEventTrigger(ctx, repo.ID, "issues"); err != nil || !has { // issues change often: skip the default head's lookup
		if err != nil {
			log.Error("%s issues triggers of %s: %v", logPrefix, repo.FullName(), err)
		}
		return
	}
	person, causeID, err := eventStarter(ctx, doer)
	if err != nil {
		if !errors.Is(err, util.ErrNotExist) {
			log.Error("%s who changed %s#%d: %v", logPrefix, repo.FullName(), issue.Index, err)
		}
		return
	}
	e := &matchEvent{
		typ: "issues", activity: act.name, noCancelOlder: true,
		history: []anorak_model.TriggerFieldChange{{Field: "issue", After: fmt.Sprintf("#%d %s", issue.Index, issue.Title)}},
	}
	for _, l := range util.Iif(act.name == "labeled", act.added, act.removed) {
		e.labels = append(e.labels, l.Name)
	}
	switch {
	case causeID != 0:
		e.cause = func() (int64, error) { return causeID, nil }
	case act.name == "opened":
		e.cause = openedCause(ctx, repo, person, "open_issue", issue.ID)
	case act.name == "labeled":
		e.cause = firstCause(runningCallCause(ctx, repo, person, "open_issue", issue.ID), runningCallCause(ctx, repo, person, "add_label", issue.ID))
	case act.name == "unlabeled": // an exclusive label add_label sets takes its sibling's place
		e.cause = runningCallCause(ctx, repo, person, "add_label", issue.ID)
	}
	if person != nil {
		if e.needApproval, err = writeNeedsApproval(ctx, repo, person); err != nil {
			log.Error("%s can %s write %s: %v", logPrefix, person.Name, repo.FullName(), err)
			return
		}
	}
	matchDefaultBranchEvent(ctx, repo, person, e, issuesPayloadFunc(ctx, doer, issue, act))
}

// commentActivity is one issue_comment event: its Actions activity type and, when edited, the comment's old body.
type commentActivity struct {
	name    string
	oldBody *string
}

// matchComment runs the issue_comment triggers of the repo a plain comment is on, as GitHub never for a code or review
// comment. One on an issue has no commit of its own; one on a pull request runs on its head and posts its status there.
// People who can't write the code wait for approval, and a fork pull request's runs also as its own runs do.
func matchComment(ctx context.Context, doer *user_model.User, c *issues_model.Comment, act *commentActivity) {
	if c.Type != issues_model.CommentTypeComment {
		return
	}
	if err := c.LoadIssue(ctx); err != nil {
		log.Error("%s comment %d: LoadIssue: %v", logPrefix, c.ID, err)
		return
	}
	issue := c.Issue
	if err := issue.LoadRepo(ctx); err != nil {
		log.Error("%s issue %d: LoadRepo: %v", logPrefix, issue.ID, err)
		return
	}
	repo := issue.Repo
	if has, err := anorak_model.HasEventTrigger(ctx, repo.ID, "issue_comment"); err != nil || !has { // comments are frequent: skip the head's lookup
		if err != nil {
			log.Error("%s issue_comment triggers of %s: %v", logPrefix, repo.FullName(), err)
		}
		return
	}
	person, causeID, err := eventStarter(ctx, doer)
	if err != nil {
		if !errors.Is(err, util.ErrNotExist) {
			log.Error("%s who commented on %s#%d: %v", logPrefix, repo.FullName(), issue.Index, err)
		}
		return
	}
	line := commentCommand(c.Content)
	e := &matchEvent{
		typ: "issue_comment", activity: act.name, command: line,
		history: []anorak_model.TriggerFieldChange{
			{Field: "issue", After: fmt.Sprintf("#%d %s", issue.Index, issue.Title)}, {Field: "comment", After: util.EllipsisDisplayString(line, 80)},
		},
	}
	switch {
	case causeID != 0:
		e.cause = func() (int64, error) { return causeID, nil }
	case act.name == "created":
		e.cause = runningCallCause(ctx, repo, person, util.Iif(issue.IsPull, "comment_on_pull_request", "comment_on_issue"), c.ID)
	}
	if person != nil {
		if e.needApproval, err = writeNeedsApproval(ctx, repo, person); err != nil {
			log.Error("%s can %s write %s: %v", logPrefix, person.Name, repo.FullName(), err)
			return
		}
	}
	payload := issueCommentPayloadFunc(ctx, doer, c, act)
	if !issue.IsPull {
		e.noCancelOlder = true // comments on other issues aren't older runs of the same thing
		matchDefaultBranchEvent(ctx, repo, person, e, payload)
		return
	}
	matchPullComment(ctx, person, issue, e, payload)
}

// matchPullComment runs a pull request comment's triggers on the pull request's head, as its pull_request runs.
func matchPullComment(ctx context.Context, person *user_model.User, issue *issues_model.Issue, e *matchEvent, payload payloadFunc) {
	if err := issue.LoadPullRequest(ctx); err != nil {
		log.Error("%s issue %d: LoadPullRequest: %v", logPrefix, issue.ID, err)
		return
	}
	pr := issue.PullRequest
	pr.Issue, pr.BaseRepo = issue, issue.Repo
	if draftPull(ctx, pr) {
		return
	}
	headSHA, err := pullHeadSHA(ctx, pr)
	if err != nil {
		log.Error("%s head of %s#%d: %v", logPrefix, issue.Repo.FullName(), pr.Index, err)
		return
	}
	fork := isForkPullRequest(pr)
	if fork && !e.needApproval {
		if err := issue.LoadPoster(ctx); err != nil {
			log.Error("%s issue %d: LoadPoster: %v", logPrefix, issue.ID, err)
			return
		}
		users := []*user_model.User{issue.Poster}
		if person != nil && person.ID != issue.PosterID {
			users = append(users, person)
		}
		if e.needApproval, err = needsApproval(ctx, issue.Repo, users...); err != nil {
			log.Error("%s approval of %s#%d: %v", logPrefix, issue.Repo.FullName(), pr.Index, err)
			return
		}
	}
	e.ref, e.sha = git.RefNameFromBranch(pr.BaseBranch), headSHA
	matchAndRun(ctx, issue.Repo, e, func() *RunRequest {
		return &RunRequest{
			Doer: person, Ref: git.RefName(pr.GetGitHeadRefName()), CommitSHA: headSHA, PullRequest: pr, Payload: payload,
			ForkPullRequest: fork, NeedApproval: e.needApproval,
		}
	})
}

func pullHeadSHA(ctx context.Context, pr *issues_model.PullRequest) (string, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, pr.BaseRepo)
	if err != nil {
		return "", err
	}
	defer closer.Close()
	return gitRepo.GetRefCommitID(ctx, pr.GetGitHeadRefName())
}
