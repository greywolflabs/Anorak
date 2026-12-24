// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/queue"
	api "gitea.dev/modules/structs"
	pull_service "gitea.dev/services/pull"
)

// mergeAllQueue runs Merge all runs, keyed by task, outside every lock but the run's own.
var mergeAllQueue *queue.WorkerPoolQueue[int64]

// MergeAllHook, nil but in tests, runs right before each merge and right after it, before its event; an error ends
// the run's pass there as a crash would.
var MergeAllHook func(ctx context.Context, repoID int64, merged bool) error

// mergeCheckingWait is how long a run waits for a pull request's conflict check before calling it not mergeable.
var mergeCheckingWait = 30 * time.Second

var errMergeRunning = agentErr(http.StatusConflict, "merge_running", "a Merge all run is under way: wait for it to end")

func initMergeAll(ctx context.Context) error {
	mergeAllQueue = queue.CreateUniqueQueue(ctx, "anorak_merge_all", func(ids ...int64) []int64 {
		for _, id := range ids {
			if err := runMergeAll(ctx, id); err != nil {
				log.Warn("%s Merge all of task %d: %v", logPrefix, id, err) // reconciliation resumes it
			}
		}
		return nil
	})
	if mergeAllQueue == nil {
		return errors.New("unable to create the anorak_merge_all queue")
	}
	go graceful.GetManager().RunWithCancel(mergeAllQueue)
	resumeMergeRuns(ctx)
	return nil
}

func pushMergeAll(taskID int64) {
	if mergeAllQueue == nil {
		return
	}
	if err := mergeAllQueue.Push(taskID); err != nil && !errors.Is(err, queue.ErrAlreadyInQueue) {
		log.Warn("%s push Merge all of task %d: %v", logPrefix, taskID, err)
	}
}

// resumeMergeRuns queues every run that hasn't stopped or finished, at start and from reconciliation.
func resumeMergeRuns(ctx context.Context) {
	if !addedReposOn() {
		return
	}
	ids, err := anorak_model.AgentTaskIDsMergeRunning(ctx)
	if err != nil {
		log.Error("%s unfinished Merge all runs: %v", logPrefix, err)
		return
	}
	for _, id := range ids {
		pushMergeAll(id)
	}
}

func mergeRunLockKey(repoID, index int64) string {
	return fmt.Sprintf("anorak_task_merge_%d_%d", repoID, index)
}

// mergeMember is one repo of a task's change: home (row nil) or an added repo, with its member pull request, if any.
type mergeMember struct {
	repo *repo_model.Repository
	row  *anorak_model.AgentTaskRepo
	pr   *issues_model.PullRequest
}

func (m *mergeMember) open() bool { return m.pr != nil && !m.pr.HasMerged && !m.pr.Issue.IsClosed }

// mergeSet is the task's current repos in merge order, home at 0 among them, each with its member pull request; a
// deleted added repo is left out.
func mergeSet(ctx context.Context, home *repo_model.Repository, task *anorak_model.AgentTask) ([]*mergeMember, error) {
	rows, err := taskRowsOf(ctx, task)
	if err != nil {
		return nil, err
	}
	var out []*mergeMember
	add := func(repo *repo_model.Repository, row *anorak_model.AgentTaskRepo, pr *issues_model.PullRequest) error {
		if pr != nil {
			if err := pr.LoadIssue(ctx); err != nil {
				return err
			}
			pr.BaseRepo, pr.HeadRepo, pr.Issue.Repo = repo, repo, repo
		}
		out = append(out, &mergeMember{repo: repo, row: row, pr: pr})
		return nil
	}
	homeDone := false
	addHome := func() error {
		homeDone = true
		pr, err := homeMember(ctx, home, task)
		if err != nil {
			return err
		}
		return add(home, nil, pr)
	}
	for _, row := range rows {
		if row.Position > 0 && !homeDone {
			if err := addHome(); err != nil {
				return nil, err
			}
		}
		added, err := repo_model.GetRepositoryByID(ctx, row.AddedRepoID)
		if repo_model.IsErrRepoNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		pr, err := addedMember(ctx, added, row)
		if err != nil {
			return nil, err
		}
		if err := add(added, row, pr); err != nil {
			return nil, err
		}
	}
	if !homeDone {
		if err := addHome(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// mergeHead is the head branch's commit of an open member, which Merge's expected head is compared with.
func mergeHead(ctx context.Context, m *mergeMember) (string, error) {
	return taskBranchHead(ctx, m.repo, m.pr.HeadBranch)
}

// mergeNext is the click Merge all takes now: the open members' repos in merge order, each with its pull request and head.
func mergeNext(ctx context.Context, set []*mergeMember) ([]int64, map[int64]agent.MergePR, error) {
	order, prs := []int64{}, map[int64]agent.MergePR{}
	for _, m := range set {
		if !m.open() {
			continue
		}
		head, err := mergeHead(ctx, m)
		if err != nil {
			return nil, nil, err
		}
		order = append(order, m.repo.ID)
		prs[m.repo.ID] = agent.MergePR{PRID: m.pr.ID, Index: m.pr.Index, Head: head, Base: m.pr.BaseBranch}
	}
	return order, prs, nil
}

// readsAllOf reports whether doer reads the code and pull requests of every repo of the set.
func readsAllOf(ctx context.Context, doer *user_model.User, set []*mergeMember) (bool, error) {
	for _, m := range set {
		perm, err := access_model.GetDoerRepoPermission(ctx, m.repo, doer)
		if err != nil {
			return false, err
		}
		if !perm.CanRead(unit_model.TypeCode) || !perm.CanRead(unit_model.TypePullRequests) {
			return false, nil
		}
	}
	return true, nil
}

// leftOut reports whether a member without an open or merged pull request holds work a run would leave behind: a row
// whose branch isn't ready or can't be read, or a branch ahead of its base; unknown counts as ahead.
func leftOut(ctx context.Context, task *anorak_model.AgentTask, m *mergeMember) bool {
	if m.pr != nil && (m.open() || m.pr.HasMerged) {
		return false
	}
	branch, base := task.Branch, task.BaseBranch
	if m.row != nil {
		if m.row.State != anorak_model.TaskRepoReady {
			return true
		}
		branch, base = m.row.Branch, m.row.BaseBranch
	} else if branch == "" {
		return false
	}
	head, err := taskBranchHead(ctx, m.repo, branch)
	if err != nil || head == "" {
		return true
	}
	if base, err = currentBase(ctx, m.repo, base); err != nil {
		return true
	}
	baseHead, err := taskBranchHead(ctx, m.repo, base)
	if err != nil || baseHead == "" {
		return true
	}
	facts := loadGitFacts(ctx, m.repo, baseHead, head, false)
	return facts.err != nil || facts.ahead > 0
}

// planMergeAll is merge_all.started for doer's click of Merge all, which names the open pull requests it saw in their
// order, or why not. Whoever asks reads every repo of the change, so no refusal names a repo they can't see.
func planMergeAll(ctx context.Context, doer *user_model.User, home *repo_model.Repository, task *anorak_model.AgentTask, order []int64, picks map[int64]agent.MergePR) (*agent.MergeAllStarted, error) {
	if !addedReposOn() {
		return nil, errAddedReposOff
	}
	if task.MergeState == agent.MergeRunning {
		return nil, errMergeRunning
	}
	set, err := mergeSet(ctx, home, task)
	if err != nil {
		return nil, err
	}
	if len(set) < 2 {
		return nil, agentErr(http.StatusConflict, "no_added_repos", "the task changes no other repository: merge its pull request on its page")
	}
	if all, err := readsAllOf(ctx, doer, set); err != nil {
		return nil, err
	} else if !all {
		return nil, agentErr(http.StatusForbidden, "no_permission", "you can't see every repository this task changes")
	}
	for _, m := range set {
		if leftOut(ctx, task, m) {
			e := agentErr(http.StatusConflict, "incomplete", "%s has work without a pull request: open it, or remove the repository", m.repo.FullName())
			e.Current = map[string]any{"repo": m.repo.FullName()}
			return nil, e
		}
	}
	wantOrder, want, err := mergeNext(ctx, set)
	if err != nil {
		return nil, err
	}
	if len(wantOrder) == 0 {
		return nil, agentErr(http.StatusConflict, "nothing_to_merge", "no pull request of the task is open")
	}
	moved := !slices.Equal(order, wantOrder) || len(picks) != len(want)
	for id, w := range want {
		if p, ok := picks[id]; !ok || p.PRID != w.PRID || p.Head != w.Head {
			moved = true
		}
	}
	if moved {
		e := agentErr(http.StatusConflict, "moved", "the pull requests changed since you looked: check them and try again")
		e.Current = map[string]any{"order": wantOrder, "prs": mergePicks(want)}
		return nil, e
	}
	return &agent.MergeAllStarted{Run: newAgentID(), Order: wantOrder, PRs: want, By: doer.ID}, nil
}

// MergePick is one pull request of a Merge all click.
type MergePick struct {
	PRID int64  `json:"pr_id"`
	Head string `json:"head"`
}

func mergePicks(prs map[int64]agent.MergePR) map[int64]MergePick {
	out := make(map[int64]MergePick, len(prs))
	for id, p := range prs {
		out[id] = MergePick{PRID: p.PRID, Head: p.Head}
	}
	return out
}

// planMergeOrder is merge.ordered for an order of every current repo of the task, home included, or nil when it is
// the order already.
func planMergeOrder(ctx context.Context, task *anorak_model.AgentTask, order []int64) (*agent.MergeOrdered, error) {
	if !addedReposOn() {
		return nil, errAddedReposOff
	}
	if task.MergeState == agent.MergeRunning {
		return nil, errMergeRunning
	}
	rows, err := taskRowsOf(ctx, task)
	if err != nil {
		return nil, err
	}
	current := currentMergeOrder(task.RepoID, rows)
	if len(rows) == 0 || len(order) != len(current) || !distinctRepos(order) || slices.ContainsFunc(order, func(id int64) bool { return !slices.Contains(current, id) }) {
		e := agentErr(http.StatusUnprocessableEntity, "invalid", "give every repository of the task once, its own included")
		e.Current = map[string]any{"order": current}
		return nil, e
	}
	if slices.Equal(order, current) {
		return nil, nil //nolint:nilnil // nil is "no change"
	}
	return &agent.MergeOrdered{Repos: order}, nil
}

// runMergeAll moves the task's running Merge all run on, under the run's lock, which a duplicate delivery waits for
// and then finds nothing to do.
func runMergeAll(ctx context.Context, taskID int64) error {
	task, has, err := db.GetByID[anorak_model.AgentTask](ctx, taskID)
	if err != nil || !has || task.Damaged || task.MergeState != agent.MergeRunning || !addedReposOn() {
		return err
	}
	home, err := repo_model.GetRepositoryByID(ctx, task.RepoID)
	if err != nil {
		return err
	}
	return globallock.LockAndDo(ctx, mergeRunLockKey(home.ID, task.Index), func(ctx context.Context) error {
		task, has, err := anorak_model.GetAgentTask(ctx, home.ID, task.Index)
		if err != nil || !has || task.Damaged || task.MergeState != agent.MergeRunning {
			return err
		}
		r := &mergeRun{home: home, task: task}
		return r.do(ctx)
	})
}

type mergeRun struct {
	home *repo_model.Repository
	task *anorak_model.AgentTask
	by   *user_model.User
}

// mergeStep is one repo of a run, as the run pinned it.
type mergeStep struct {
	id   int64
	pin  agent.MergePR
	repo *repo_model.Repository // nil once deleted
	row  *anorak_model.AgentTaskRepo
	pr   *issues_model.PullRequest // as read last, nil once deleted
	done bool
}

func (r *mergeRun) do(ctx context.Context) error {
	steps := make([]*mergeStep, 0, len(r.task.MergeOrder))
	for _, id := range r.task.MergeOrder {
		steps = append(steps, &mergeStep{id: id, pin: r.task.MergePins[id]})
	}
	for _, s := range steps { // merges done before a crash, or by someone else, are recorded before anything can stop
		if err := r.read(ctx, s); err != nil {
			return err
		}
		if s.pr != nil && s.pr.HasMerged {
			if err := r.recordMerged(ctx, s); err != nil {
				return err
			}
		}
	}
	by, err := user_model.GetUserByID(ctx, r.task.MergeBy)
	if err != nil && !user_model.IsErrUserNotExist(err) {
		return err
	}
	if err != nil || !by.IsActive || by.ProhibitLogin {
		return r.stop(ctx, steps[0], agent.MergeStopNoPermission)
	}
	r.by = by
	for _, s := range steps { // nothing merges while any pull request fails
		if reason, err := r.check(ctx, s); err != nil || reason != "" {
			return r.stopOn(ctx, s, reason, err)
		}
	}
	for _, s := range steps {
		if s.done {
			continue
		}
		if err := r.read(ctx, s); err != nil {
			return err
		}
		if reason, err := r.check(ctx, s); err != nil || reason != "" {
			return r.stopOn(ctx, s, reason, err)
		} else if s.done {
			continue
		}
		if reason, err := r.merge(ctx, s); err != nil || reason != "" {
			return r.stopOn(ctx, s, reason, err)
		}
	}
	return r.end(ctx, agent.KindMergeAllFinished, agent.MergeAllFinished{Run: r.task.MergeRun})
}

// stopOn is err, or the run's stop at s when there is none.
func (r *mergeRun) stopOn(ctx context.Context, s *mergeStep, reason string, err error) error {
	if err != nil {
		return err
	}
	return r.stop(ctx, s, reason)
}

// read reads the step's repo, row and pull request afresh.
func (r *mergeRun) read(ctx context.Context, s *mergeStep) error {
	s.repo, s.row, s.pr = nil, nil, nil
	repo, err := repo_model.GetRepositoryByID(ctx, s.id)
	if repo_model.IsErrRepoNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	if s.id != r.home.ID {
		row, has, err := anorak_model.GetAgentTaskRepo(ctx, r.task.ID, s.id)
		if err != nil {
			return err
		}
		if has && !row.Removed {
			s.row = row
		}
	}
	pr, err := issues_model.GetPullRequestByID(ctx, s.pin.PRID)
	if issues_model.IsErrPullRequestNotExist(err) {
		s.repo = repo
		return nil
	} else if err != nil {
		return err
	}
	if err := pr.LoadIssue(ctx); err != nil {
		return err
	}
	pr.BaseRepo, pr.HeadRepo, pr.Issue.Repo = repo, repo, repo
	s.repo, s.pr = repo, pr
	return nil
}

// isMember reports whether the step's pull request is still the one its repo's change goes through, as pinned.
func (r *mergeRun) isMember(ctx context.Context, s *mergeStep) (bool, error) {
	if s.repo == nil || s.pr == nil || s.pr.BaseRepoID != s.id || s.pr.Index != s.pin.Index {
		return false, nil
	}
	branch, base := r.task.Branch, r.task.BaseBranch
	if s.id != r.home.ID {
		if s.row == nil {
			return false, nil
		}
		branch, base = s.row.Branch, s.row.BaseBranch
	}
	return isBranchPull(ctx, s.repo, branch, base, s.pr)
}

// mergedHead is the head a merged pull request merged at, which stays when its branch is deleted.
func mergedHead(ctx context.Context, s *mergeStep) (string, error) {
	return revParseCommit(ctx, s.repo, s.pr.GetGitHeadRefName())
}

// check is why the step can't merge now as its run pinned it, empty when it can or is merged at the pinned head; it
// rereads the step while the pull request's conflict check runs, for a while.
func (r *mergeRun) check(ctx context.Context, s *mergeStep) (string, error) {
	deadline := time.Now().Add(mergeCheckingWait)
	for {
		reason, err := r.checkOnce(ctx, s)
		if err != nil || reason != mergeChecking {
			return reason, err
		}
		if time.Now().After(deadline) {
			return agent.MergeStopNotMergeable, nil
		}
		time.Sleep(time.Second)
		if err := r.read(ctx, s); err != nil {
			return "", err
		}
	}
}

func (r *mergeRun) checkOnce(ctx context.Context, s *mergeStep) (string, error) {
	if s.pr != nil && s.pr.HasMerged {
		head, err := mergedHead(ctx, s)
		if err != nil {
			return "", err
		}
		if s.done = head == s.pin.Head && s.pr.BaseBranch == s.pin.Base; !s.done {
			return agent.MergeStopPRChanged, nil
		}
		return "", r.recordMerged(ctx, s) // once, whoever merged it
	}
	if ok, err := r.isMember(ctx, s); err != nil || !ok || s.pr.Issue.IsClosed || s.pr.BaseBranch != s.pin.Base {
		return agent.MergeStopPRChanged, err
	}
	if head, err := mergeHead(ctx, &mergeMember{repo: s.repo, pr: s.pr}); err != nil || head != s.pin.Head {
		return agent.MergeStopPRChanged, err
	}
	return r.ready(ctx, s.pr)
}

// mergeChecking is ready's answer while the pull request's conflict check runs.
const mergeChecking = "checking"

// ready is why the run's person can't merge pr now by its repo's rules, empty when they can.
func (r *mergeRun) ready(ctx context.Context, pr *issues_model.PullRequest) (string, error) {
	perm, err := access_model.GetDoerRepoPermission(ctx, pr.BaseRepo, r.by)
	if err != nil {
		return "", err
	}
	if allowed, err := pull_service.IsUserAllowedToMerge(ctx, pr, perm, r.by); err != nil || !allowed {
		return agent.MergeStopNoPermission, err
	}
	if pr.MergedCommitID != "" { // a merge cut short: Merge finishes it, whatever its checks say now
		return "", nil
	}
	style, err := mergeStyleOf(ctx, pr.BaseRepo)
	if err != nil || style == "" {
		return agent.MergeStopNotMergeable, err
	}
	if pass, err := pull_service.IsPullCommitStatusPass(ctx, pr); err != nil || !pass {
		return agent.MergeStopChecks, err
	}
	err = pull_service.CheckPullMergeable(ctx, r.by, &perm, pr, pull_service.MergeCheckTypeGeneral, style, false)
	switch {
	case err == nil:
		return "", nil
	case errors.Is(err, pull_service.ErrIsChecking):
		return mergeChecking, nil
	case errors.Is(err, pull_service.ErrNoPermissionToMerge):
		return agent.MergeStopNoPermission, nil
	case errors.Is(err, pull_service.ErrHasMerged), errors.Is(err, pull_service.ErrIsClosed):
		return agent.MergeStopPRChanged, nil
	case errors.Is(err, pull_service.ErrNotMergeableState), errors.Is(err, pull_service.ErrIsWorkInProgress), errors.Is(err, pull_service.ErrNotReadyToMerge),
		errors.Is(err, pull_service.ErrDependenciesLeft), errors.Is(err, pull_service.ErrHeadCommitsNotAllVerified):
		return agent.MergeStopNotMergeable, nil
	}
	return "", err
}

// mergeStop is a run's stop reason out of its check under the merge's lock.
type mergeStop string

func (m mergeStop) Error() string { return "Merge all stops: " + string(m) }

var errMergedMeanwhile = errors.New("merged meanwhile")

// lockedCheck checks the step's pull request again under the merge's own lock, so nothing the run checked changes
// between its check and its merge.
func (r *mergeRun) lockedCheck(s *mergeStep) func(context.Context, *issues_model.PullRequest) error {
	return func(ctx context.Context, pr *issues_model.PullRequest) error {
		switch {
		case pr.HasMerged:
			return errMergedMeanwhile
		case pr.Issue.IsClosed || pr.BaseBranch != s.pin.Base:
			return mergeStop(agent.MergeStopPRChanged)
		}
		reason, err := r.ready(ctx, pr)
		if reason == mergeChecking {
			reason = agent.MergeStopNotMergeable
		}
		if err == nil && reason != "" {
			err = mergeStop(reason)
		}
		return err
	}
}

// mergeStyleOf is the style the repo's pull request page selects, empty when it allows none.
func mergeStyleOf(ctx context.Context, repo *repo_model.Repository) (repo_model.MergeStyle, error) {
	prUnit, err := repo.GetUnit(ctx, unit_model.TypePullRequests)
	if err != nil {
		return "", err
	}
	return pilotMergeStyle(prUnit.PullRequestsConfig()), nil
}

// merge merges the step's pull request as the run's person, at the pinned head into the pinned base, and records it.
func (r *mergeRun) merge(ctx context.Context, s *mergeStep) (string, error) {
	style, err := mergeStyleOf(ctx, s.repo)
	if err != nil {
		return "", err
	}
	gitRepo, err := git.OpenRepository(ctx, s.repo)
	if err != nil {
		return "", err
	}
	title, body, err := pull_service.GetDefaultMergeMessage(ctx, gitRepo, s.pr, style)
	gitRepo.Close()
	if err != nil {
		return "", err
	}
	if body != "" {
		title += "\n\n" + body
	}
	if MergeAllHook != nil {
		if err := MergeAllHook(ctx, s.id, false); err != nil {
			return "", err
		}
	}
	err = pull_service.MergeChecked(ctx, s.pr.ID, r.by, style, s.pin.Head, title, false, r.lockedCheck(s))
	if stop, ok := errors.AsType[mergeStop](err); ok {
		return string(stop), nil
	}
	switch {
	case errors.Is(err, errMergedMeanwhile):
	case pull_service.IsErrSHADoesNotMatch(err):
		return agent.MergeStopPRChanged, nil
	case err != nil:
		log.Error("%s Merge all of task %d in repo %d: merging pull request %d: %v", logPrefix, r.task.Index, r.home.ID, s.pr.ID, err)
		return agent.MergeStopFailed, nil
	}
	if MergeAllHook != nil {
		if err := MergeAllHook(ctx, s.id, true); err != nil {
			return "", err
		}
	}
	if err := r.read(ctx, s); err != nil {
		return "", err
	}
	if s.pr == nil || !s.pr.HasMerged {
		return agent.MergeStopFailed, nil
	}
	return r.check(ctx, s) // one merged meanwhile by another counts at the pinned head and base only
}

// recordMerged writes repo_pr.merged for the step's merged pull request unless it is there.
func (r *mergeRun) recordMerged(ctx context.Context, s *mergeStep) error {
	if s.id == r.home.ID {
		return r.recordHomeMerged(ctx, s)
	}
	if s.row == nil {
		return nil
	}
	return writeAddedPullMerged(ctx, r.home, r.task.Index, s.row, s.pr, s.pr.MergerID)
}

// recordHomeMerged records home's merge while the run still runs; only a run records it, so the chat tells its merges whole.
func (r *mergeRun) recordHomeMerged(ctx context.Context, s *mergeStep) error {
	if ok, err := r.isMember(ctx, s); err != nil || !ok || s.pr.MergedCommitID == "" {
		return err
	}
	_, err := appendAgentTask(ctx, r.home, r.task.Index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil || task.MergeState != agent.MergeRunning || task.MergeRun != r.task.MergeRun || task.MergeHomeSHA != "" {
			return &writePlan{done: true}, nil
		}
		actorID := s.pr.MergerID
		if actorID <= 0 {
			actorID = task.DriverID // a merger since deleted
		}
		data, err := json.Marshal(agent.RepoPRMerged{RepoID: r.home.ID, Index: s.pr.Index, SHA: s.pr.MergedCommitID, Run: mergeRunTag(task, r.home.ID, s.pr, actorID)})
		if err != nil {
			return nil, err
		}
		return &writePlan{events: []agent.Envelope{{Kind: agent.KindRepoPRMerged, Actor: agent.Actor{Type: agent.ActorUser, UserID: actorID}, Data: data}}}, nil
	})
	return err
}

func (r *mergeRun) stop(ctx context.Context, s *mergeStep, reason string) error {
	return r.end(ctx, agent.KindMergeAllStopped, agent.MergeAllStopped{Run: r.task.MergeRun, RepoID: s.id, Reason: reason})
}

// end writes the run's stop or finish while it is still the running one.
func (r *mergeRun) end(ctx context.Context, kind agent.Kind, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = appendAgentTask(ctx, r.home, r.task.Index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil || task.MergeState != agent.MergeRunning || task.MergeRun != r.task.MergeRun {
			return &writePlan{done: true}, nil
		}
		return &writePlan{events: []agent.Envelope{{Kind: kind, Actor: agent.Actor{Type: agent.ActorSystem}, Data: b}}}, nil
	})
	return err
}

// mergeRunTag is the run a merged pull request of repoID belongs to: the task's running run when it pinned that pull
// request and its person merged it, else none.
func mergeRunTag(task *anorak_model.AgentTask, repoID int64, pr *issues_model.PullRequest, actorID int64) string {
	pin, ok := task.MergePins[repoID]
	if task.MergeState != agent.MergeRunning || !ok || pin.PRID != pr.ID || pin.Index != pr.Index || actorID != task.MergeBy {
		return ""
	}
	return task.MergeRun
}

// taskMergeAllGit is Merge all of a task with added repos as doer may see it: a repo's name, why the run stopped there
// and its pull request only for a reader of its code and pull requests, and the click only for a reader of all of them.
func taskMergeAllGit(ctx context.Context, doer *user_model.User, home *repo_model.Repository, task *anorak_model.AgentTask) *api.AgentGitMergeAll {
	if rows, err := taskRowsOf(ctx, task); err != nil || len(rows) == 0 {
		return nil // a task without added repos merges on its pull request's page; an error shows in taskReposGit's log
	}
	set, err := mergeSet(ctx, home, task)
	if err != nil {
		log.Error("AgentTaskGit: Merge all of task %d in repo %d: %v", task.Index, home.ID, err)
		return nil
	}
	if len(set) < 2 {
		return nil
	}
	reads := map[int64]bool{} // code and pull requests
	readsCode := func(repo *repo_model.Repository) bool {
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
		if err != nil {
			log.Error("AgentTaskGit: permission in repo %d: %v", repo.ID, err)
			return false
		}
		reads[repo.ID] = perm.CanRead(unit_model.TypeCode) && perm.CanRead(unit_model.TypePullRequests)
		return perm.CanRead(unit_model.TypeCode)
	}
	out := &api.AgentGitMergeAll{Order: []int64{}, Run: task.MergeRun, State: task.MergeState}
	all := true
	for _, m := range set {
		if readsCode(m.repo) {
			out.Order = append(out.Order, m.repo.ID)
		}
		all = all && reads[m.repo.ID]
	}
	for _, id := range task.MergeOrder {
		repo, err := repo_model.GetRepositoryByID(ctx, id)
		if err != nil {
			continue
		}
		if _, known := reads[id]; !known {
			readsCode(repo)
		}
		if !reads[id] {
			continue
		}
		if id == task.MergeStoppedAt {
			out.StoppedAt, out.Reason = repo.FullName(), task.MergeReason
		}
		if pr, err := issues_model.GetPullRequestByID(ctx, task.MergePins[id].PRID); err == nil && pr.HasMerged && pr.BaseRepoID == id {
			out.Merged = append(out.Merged, repo.FullName())
		}
	}
	out.Complete = all
	out.MayReorder = all && doer != nil && doer.ID == task.DriverID && task.MergeState != agent.MergeRunning
	if all && doer != nil && task.MergeState != agent.MergeRunning {
		order, prs, err := mergeNext(ctx, set)
		if err != nil {
			log.Error("AgentTaskGit: Merge all of task %d in repo %d: %v", task.Index, home.ID, err)
		} else if len(order) > 0 {
			out.Next = &api.AgentMergeAllOption{Order: order, PRs: make(map[int64]api.AgentMergePick, len(prs))}
			for id, p := range prs {
				out.Next.PRs[id] = api.AgentMergePick{PRID: p.PRID, Head: p.Head}
			}
		}
	}
	return out
}

// AgentLeaseSetMergeOrder sets the task's merge order from the agent's set_merge_order, while its turn's lease is
// live, outside a review: every repo by its name now or as added, home included. It answers the order as it stands.
func AgentLeaseSetMergeOrder(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, in agent.MergeOrderSet) (*agent.MergeOrderSet, error) {
	d, err := leaseTurnDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	if d.turn.Review != nil {
		return nil, agentErr(http.StatusForbidden, "refused", "a review turn doesn't change the merge order")
	}
	var answer *agent.MergeOrderSet
	_, err = appendAgentTask(ctx, d.repo, d.task.Index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil {
			return nil, errFenced
		}
		if err := checkLease(ctx, task, runner.ID, attemptID, gen); err != nil {
			return nil, err
		}
		names, ids, current, err := mergeOrderNames(ctx, d.repo, task)
		if err != nil {
			return nil, err
		}
		order := make([]int64, 0, len(in.Repos))
		for _, name := range in.Repos {
			id, ok := ids[strings.ToLower(name)]
			if !ok {
				id = -1 // refused below with the names to use
			}
			order = append(order, id)
		}
		e, err := planMergeOrder(ctx, task, order)
		if refused, ok := errors.AsType[*AgentError](err); ok && refused.Code == "invalid" {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "give every repository of the task once, in the order to merge: %s", strings.Join(namesOf(names, current), ", "))
		} else if err != nil {
			return nil, err
		}
		if e == nil {
			answer = &agent.MergeOrderSet{Repos: namesOf(names, current)}
			return &writePlan{done: true}, nil
		}
		answer = &agent.MergeOrderSet{Repos: namesOf(names, e.Repos)}
		data, err := json.Marshal(e)
		if err != nil {
			return nil, err
		}
		return &writePlan{events: []agent.Envelope{{Kind: agent.KindMergeOrdered, Actor: agent.Actor{Type: agent.ActorSystem}, Data: data}}}, nil
	})
	return answer, err
}

// mergeOrderNames are the task's repos by ID with their names now (as added once deleted), the IDs by every name the
// agent may use for them, and the current merge order.
func mergeOrderNames(ctx context.Context, home *repo_model.Repository, task *anorak_model.AgentTask) (map[int64]string, map[string]int64, []int64, error) {
	rows, err := taskRowsOf(ctx, task)
	if err != nil {
		return nil, nil, nil, err
	}
	names, ids := map[int64]string{home.ID: home.FullName()}, map[string]int64{strings.ToLower(home.FullName()): home.ID}
	for _, row := range rows {
		names[row.AddedRepoID] = row.FullNameAtAdd
		ids[strings.ToLower(row.FullNameAtAdd)] = row.AddedRepoID
		if added, err := repo_model.GetRepositoryByID(ctx, row.AddedRepoID); err == nil {
			names[row.AddedRepoID] = added.FullName()
			ids[strings.ToLower(added.FullName())] = row.AddedRepoID
		} else if !repo_model.IsErrRepoNotExist(err) {
			return nil, nil, nil, err
		}
	}
	return names, ids, currentMergeOrder(home.ID, rows), nil
}

// currentMergeOrder is every repo of the task in merge order: the current rows by position, home at 0 among them.
func currentMergeOrder(homeID int64, rows []*anorak_model.AgentTaskRepo) []int64 {
	order := make([]int64, 0, len(rows)+1)
	homeDone := false
	for _, row := range rows {
		if row.Position > 0 && !homeDone {
			order, homeDone = append(order, homeID), true
		}
		order = append(order, row.AddedRepoID)
	}
	if !homeDone {
		order = append(order, homeID)
	}
	return order
}

func namesOf(names map[int64]string, ids []int64) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, names[id])
	}
	return out
}
