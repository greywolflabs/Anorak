// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// The side column and banner of Home (docs/anorak/agents.md, "Home").
const (
	homePullsShown = 5
	homeFailingAge = 30 * 24 * time.Hour // a failure older than this stops showing, a deleted workflow's too
	homeFailingTTL = 60
	homeApprovals  = 10
)

var (
	homePullsRead = 20 // the doer's latest tasks with a pull request looked at, of which Home shows homePullsShown
	homeFailing   = 5
)

// PausedWaitingSignIn is Home's word for a turn that runs as someone else and waits on their account, whose state it
// doesn't show.
const PausedWaitingSignIn = "waiting_sign_in"

// HomePull is an open pull request of a task the doer drives.
type HomePull struct {
	Task *anorak_model.AgentTask
	Pull *InboxPull
}

// FailingRun is the newest failure, with no later success, of a workflow or pipeline trigger on a repo's default
// branch.
type FailingRun struct {
	Repo    string             `json:"repo"` // its name, without the owner
	Name    string             `json:"name"`
	Branch  string             `json:"branch"`
	Link    string             `json:"link"`
	Created timeutil.TimeStamp `json:"created"`
}

const homeApprovalsBatch = 100 // approvals checked per round of lookups

// HomeApproval is an approval node waiting for the doer, who can decide it now.
type HomeApproval struct {
	Repo     string // its full name
	Node     string
	Line     string // the message's first line, which the row shows
	Message  string
	Link     string // the approval job's page, with the card
	Deadline timeutil.TimeStamp
}

// HomeAlert is why some of the doer's queued tasks can't start: one per host, engine and reason.
type HomeAlert struct {
	Host   *anorak_model.AgentRunner // nil for no_host
	Engine string
	Reason string // a Paused* code
	Repo   string // the added repo an added_repo_* reason names
	Count  int
}

// homePulls are the open pull requests of the doer's latest tasks of any status but done, newest change first.
func homePulls(ctx context.Context, doer *user_model.User, repos map[int64]*repo_model.Repository, pullRepos map[int64]bool) ([]*HomePull, error) {
	ids := make([]int64, 0, len(pullRepos))
	for id := range pullRepos {
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	var tasks []*anorak_model.AgentTask
	if err := db.GetEngine(ctx).Where(builder.In("repo_id", ids).And(builder.Eq{"driver_id": doer.ID}).And(builder.Neq{"status": agent.StatusDone}).And(builder.Gt{"pr_index": 0})).
		OrderBy("status_since DESC, id DESC").Limit(homePullsRead).Find(&tasks); err != nil {
		return nil, err
	}
	pulls := inboxPulls(ctx, tasks, doer.ID, repos, pullRepos, true)
	var out []*HomePull
	for _, task := range tasks {
		if pull := pulls[task.ID]; pull != nil && len(out) < homePullsShown {
			out = append(out, &HomePull{Task: task, Pull: pull})
		}
	}
	return out, nil
}

// homePaused says, for each queued task the doer drives, why the repo's host can't start it, as dispatch decides, and
// sums those reasons into alerts. A task that only waits for the host's capacity isn't paused.
func homePaused(ctx context.Context, doer *user_model.User, repos map[int64]*repo_model.Repository) (map[int64]PausedReason, []*HomeAlert, error) {
	ids := make([]int64, 0, len(repos))
	for id := range repos {
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, nil, nil
	}
	var tasks []*anorak_model.AgentTask
	if err := db.GetEngine(ctx).Where(builder.In("repo_id", ids).And(builder.Eq{"driver_id": doer.ID, "status": agent.StatusQueued, "pending_stop": "", "damaged": false, "node_run_id": 0, "pull_id": 0})).
		OrderBy("id").Find(&tasks); err != nil { // all of them, as the inbox lists them; each turn identity is placed once
		return nil, nil, err
	}
	if len(tasks) == 0 {
		return nil, nil, nil
	}
	turnIDs := make([]string, 0, len(tasks))
	for _, task := range tasks {
		turnIDs = append(turnIDs, task.TurnID)
	}
	var turns []*anorak_model.AgentTurn
	if err := db.GetEngine(ctx).Where(builder.In("turn_id", turnIDs)).Find(&turns); err != nil {
		return nil, nil, err
	}
	byTurn := make(map[string]*anorak_model.AgentTurn, len(turns))
	for _, turn := range turns {
		byTurn[turn.TurnID] = turn
	}
	hosts := map[[2]int64]*anorak_model.AgentRunner{}
	placed := map[string]string{} // a reason by repo and turn identity, each placed once
	paused := map[int64]PausedReason{}
	alerts := map[string]*HomeAlert{}
	var order []string
	for _, task := range tasks {
		turn := byTurn[task.TurnID]
		if turn == nil {
			continue
		}
		repo := repos[task.RepoID]
		hostKey := [2]int64{repo.ID, task.DriverID}
		host, seen := hosts[hostKey]
		if !seen {
			var err error
			if host, err = hostFor(ctx, repo, task.DriverID); err != nil {
				log.Error("%s agents home: host of repo %d: %v", logPrefix, repo.ID, err)
				continue
			}
			hosts[hostKey] = host
		}
		reason, addedRepo := PausedNoHost, ""
		if host == nil {
			if personal, err := RepoRunsPersonal(ctx, repo); err != nil {
				log.Error("%s agents home: placement of repo %d: %v", logPrefix, repo.ID, err)
				continue
			} else if personal { // Home lists the doer's own tasks: theirs to set up
				reason = PausedNoOwnHost
			}
		}
		if b, err := taskReposBlocker(ctx, repo, task, turn, host); err != nil { // the task's own repos, never one placement's
			log.Error("%s agents home: added repos of task %d: %v", logPrefix, task.ID, err)
			continue
		} else if b != nil && (host != nil || b.Repo != "") {
			reason, addedRepo = b.Code, b.Repo
		} else if host != nil {
			id := turn.Identity
			key := fmt.Sprint(repo.ID, "/", id.DriverID, "/", id.CredentialOwnerID, "/", id.Engine, "/", id.Login, "/", id.ModelServer, "/", id.ModelServerSource, "/", turn.Mode, "/", turn.Fix != nil)
			var known bool
			if reason, known = placed[key]; !known || id.DriverID != task.DriverID {
				var err error
				if _, reason, err = placement(ctx, host, repo, task, turn); errors.Is(err, errNotForRunner) {
					continue // the turn changed hands meanwhile, as dispatch skips it
				} else if err != nil {
					log.Error("%s agents home: placement of task %d: %v", logPrefix, task.ID, err)
					continue
				}
				placed[key] = reason
			}
		}
		if reason == "" {
			continue
		}
		if reason == PausedOwnerNotMapped || reason == PausedNotSignedIn && turn.Identity.CredentialOwnerID != doer.ID {
			paused[task.ID] = PausedReason{Code: PausedWaitingSignIn} // someone else's account: the row says it waits, and no more
			continue
		}
		paused[task.ID] = PausedReason{Code: reason, Repo: addedRepo}
		key := fmt.Sprint(cmp.Or(host, &anorak_model.AgentRunner{}).ID, "/", turn.Identity.Engine, "/", reason, "/", addedRepo)
		if alerts[key] == nil {
			alerts[key], order = &HomeAlert{Host: host, Engine: turn.Identity.Engine, Reason: reason, Repo: addedRepo}, append(order, key)
		}
		alerts[key].Count++
	}
	out := make([]*HomeAlert, 0, len(order))
	for _, key := range order {
		out = append(out, alerts[key])
	}
	return paused, out, nil
}

// homeFailingRuns reads the repos' failing workflows and pipeline triggers, newest first, kept a minute per doer and
// repo set. Actions runs show where the doer reads Actions, pipeline runs where they read code outside CI repos.
func homeFailingRuns(ctx context.Context, doer *user_model.User, repos []*HomeRepo) []*FailingRun {
	actions := setting.Actions.Enabled && !unit_model.TypeActions.UnitGlobalDisabled()
	h := fnv.New64a()
	var actionRepos, pipelineRepos []*repo_model.Repository
	ci, err := anorak_model.PipelineRepoIDs(ctx)
	if err != nil {
		log.Error("%s agents home: pipeline repos: %v", logPrefix, err)
		return nil
	}
	for _, r := range repos {
		if r.Repo.IsEmpty || r.Repo.DefaultBranch == "" {
			continue
		}
		if actions && r.ReadsActions {
			actionRepos = append(actionRepos, r.Repo)
		}
		if r.ReadsCode && !ci.Contains(r.Repo.ID) {
			pipelineRepos = append(pipelineRepos, r.Repo)
		}
		_, _ = fmt.Fprint(h, r.Repo.ID, r.Repo.DefaultBranch, r.ReadsActions, r.ReadsCode, ";")
	}
	key := fmt.Sprintf("anorak-home-failing:%d:%t:%x", doer.ID, actions, h.Sum64())
	c := diffCache()
	if cached, ok := c.Get(key); ok {
		var runs []*FailingRun
		if json.Unmarshal([]byte(cached), &runs) == nil {
			return runs
		}
	}
	since := timeutil.TimeStamp(time.Now().Add(-homeFailingAge).Unix())
	runs, err := failingActions(ctx, actionRepos, since)
	if err == nil {
		var more []*FailingRun
		more, err = failingPipelines(ctx, pipelineRepos, since)
		runs = append(runs, more...)
	}
	if err != nil {
		log.Error("%s agents home: failing runs: %v", logPrefix, err)
		return nil
	}
	slices.SortStableFunc(runs, func(a, b *FailingRun) int { return cmp.Compare(b.Created, a.Created) })
	if len(runs) > homeFailing {
		runs = runs[:homeFailing]
	}
	if b, err := json.Marshal(runs); err == nil {
		_ = c.Put(key, string(b), homeFailingTTL)
	}
	return runs
}

// onDefaultBranch is each repo's own default branch, so one repo's runs never count on another's.
func onDefaultBranch(repos []*repo_model.Repository) builder.Cond {
	cond := builder.NewCond()
	for _, repo := range repos {
		cond = cond.Or(builder.Eq{"repo_id": repo.ID, "ref": git.RefNameFromBranch(repo.DefaultBranch).String()})
	}
	return cond
}

// failingKey is a workflow or trigger of a repo.
type failingKey struct {
	repo int64
	name string
}

// failingActions is the newest failure of each workflow with no later success, as the prompt box's suggestions read one.
func failingActions(ctx context.Context, repos []*repo_model.Repository, since timeutil.TimeStamp) ([]*FailingRun, error) {
	if len(repos) == 0 {
		return nil, nil
	}
	newest := func(status actions_model.Status) (map[failingKey]int64, error) {
		var rows []struct {
			RepoID     int64
			WorkflowID string
			Idx        int64
		}
		err := db.GetEngine(ctx).Table(new(actions_model.ActionRun)).Select("repo_id, workflow_id, MAX(`index`) AS idx").
			Where(onDefaultBranch(repos)).And(builder.Eq{"is_scoped_run": false, "status": status}).And(builder.Gte{"created": since}).
			GroupBy("repo_id, workflow_id").Find(&rows)
		out := make(map[failingKey]int64, len(rows))
		for _, r := range rows {
			out[failingKey{r.RepoID, r.WorkflowID}] = r.Idx
		}
		return out, err
	}
	failed, err := newest(actions_model.StatusFailure)
	if err != nil {
		return nil, err
	}
	passed, err := newest(actions_model.StatusSuccess)
	if err != nil {
		return nil, err
	}
	cond := builder.NewCond()
	for k, idx := range failed {
		if passed[k] < idx {
			cond = cond.Or(builder.Eq{"repo_id": k.repo, "`index`": idx})
		}
	}
	if !cond.IsValid() {
		return nil, nil
	}
	var runs []*actions_model.ActionRun
	if err := db.GetEngine(ctx).Where(cond).Find(&runs); err != nil {
		return nil, err
	}
	byID := map[int64]*repo_model.Repository{}
	for _, repo := range repos {
		byID[repo.ID] = repo
	}
	out := make([]*FailingRun, 0, len(runs))
	for _, run := range runs {
		run.Repo = byID[run.RepoID]                                                     // its link is built from it
		name := strings.TrimSuffix(strings.TrimSuffix(run.WorkflowID, ".yml"), ".yaml") // "lint on main", as drawn
		out = append(out, &FailingRun{Repo: run.Repo.Name, Name: name, Branch: run.Repo.DefaultBranch, Link: run.Link(), Created: run.Created})
	}
	return out, nil
}

// failingPipelines is the newest failure of each pipeline trigger with no later success, debug runs aside.
func failingPipelines(ctx context.Context, repos []*repo_model.Repository, since timeutil.TimeStamp) ([]*FailingRun, error) {
	if len(repos) == 0 {
		return nil, nil
	}
	newest := func(status anorak_model.RunStatus) (map[[2]int64]int64, error) {
		var rows []struct {
			RepoID    int64
			TriggerID int64
			Last      int64
		}
		err := db.GetEngine(ctx).Table(new(anorak_model.Run)).Select("repo_id, trigger_id, MAX(id) AS last").
			Where(onDefaultBranch(repos)).And(builder.Eq{"debug": false, "status": status}).And(builder.Gte{"created_unix": since}).
			GroupBy("repo_id, trigger_id").Find(&rows)
		out := make(map[[2]int64]int64, len(rows))
		for _, r := range rows {
			out[[2]int64{r.RepoID, r.TriggerID}] = r.Last
		}
		return out, err
	}
	failed, err := newest(anorak_model.RunFailure)
	if err != nil {
		return nil, err
	}
	passed, err := newest(anorak_model.RunSuccess)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for k, id := range failed {
		if passed[k] < id {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	var runs []*anorak_model.Run
	if err := db.GetEngine(ctx).In("id", ids).Find(&runs); err != nil {
		return nil, err
	}
	byID := map[int64]*repo_model.Repository{}
	for _, repo := range repos {
		byID[repo.ID] = repo
	}
	out := make([]*FailingRun, 0, len(runs))
	for _, run := range runs {
		repo := byID[run.RepoID]
		out = append(out, &FailingRun{Repo: repo.Name, Name: run.TriggerName, Branch: repo.DefaultBranch, Link: RunLink(repo, run.ID), Created: run.CreatedUnix})
	}
	return out, nil
}

// homeApprovalList is what waits for the doer's approval, newest first: approvals naming them that they can still
// decide on the card, which also keeps the message from anyone who can't read the job.
func homeApprovalList(ctx context.Context, doer *user_model.User) ([]*HomeApproval, error) {
	if !setting.Actions.Enabled || unit_model.TypeActions.UnitGlobalDisabled() {
		return nil, nil
	}
	approvals, err := anorak_model.WaitingApprovalsNaming(ctx, doer.ID, timeutil.TimeStampNow())
	if err != nil {
		return nil, err
	}
	var out []*HomeApproval
	for chunk := range slices.Chunk(approvals, homeApprovalsBatch) { // IN lists within every database's limits
		ids, repoIDs, jobIDs := make([]int64, len(chunk)), make([]int64, len(chunk)), make([]int64, len(chunk))
		for i, a := range chunk {
			ids[i], repoIDs[i], jobIDs[i] = a.ID, a.RepoID, a.JobID
		}
		entries, err := anorak_model.NodeApproverEntries(ctx, doer.ID, ids)
		if err != nil {
			return nil, err
		}
		repos, err := repo_model.GetRepositoriesMapByIDs(ctx, repoIDs)
		if err != nil {
			return nil, err
		}
		jobs := map[int64]*actions_model.ActionRunJob{}
		if err := db.GetEngine(ctx).In("id", jobIDs).Find(&jobs); err != nil {
			return nil, err
		}
		for _, a := range chunk {
			repo, job := repos[a.RepoID], jobs[a.JobID]
			if repo == nil || job == nil || !repo.UnitEnabled(ctx, unit_model.TypeActions) {
				continue
			}
			if why, err := decisionRefusal(ctx, doer, a, repo, entries[a.ID]); err != nil {
				return nil, err
			} else if why != "" {
				continue
			}
			out = append(out, &HomeApproval{
				Repo: repo.FullName(), Node: cmp.Or(job.Name, job.JobID), Line: firstLine(a.Message), Message: a.Message,
				Link: fmt.Sprintf("%s/actions/runs/%d/jobs/%d", repo.Link(), a.RunID, a.JobID), Deadline: a.DeadlineUnix,
			})
			if len(out) == homeApprovals {
				return out, nil
			}
		}
	}
	return out, nil
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(line)
}
