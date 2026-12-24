// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// repoKinds are the kinds of a task's added repos (docs/anorak/agents.md, "Added repos").
var repoKinds = []agent.Kind{
	agent.KindRepoAdded, agent.KindRepoRemoved, agent.KindRepoBranchCreating, agent.KindRepoBranchMade, agent.KindRepoUsed,
	agent.KindRepoPROpened, agent.KindRepoPRMerged, agent.KindMergeOrdered, agent.KindMergeAllStarted, agent.KindMergeAllStopped,
	agent.KindMergeAllFinished,
}

func damagedRepoEvent(e *agent.Envelope, what string) error {
	return fmt.Errorf("%w: seq %d: %s %s", agent.ErrDamaged, e.Seq, e.Kind, what)
}

// checkRepoEvent checks the form of an added repo's event against the task's state before it, as applyEventState does
// for every kind; projectRepoRows checks it against the task's rows.
func checkRepoEvent(task *anorak_model.AgentTask, e *agent.Envelope) error {
	decode := func(v any) error {
		if err := json.Unmarshal(e.Data, v); err != nil {
			return fmt.Errorf("%w: %s: %w", agent.ErrDamaged, e.Kind, err)
		}
		return nil
	}
	user, system := e.Actor.Type == agent.ActorUser, e.Actor.Type == agent.ActorSystem
	switch e.Kind {
	case agent.KindRepoAdded:
		var d agent.RepoAdded
		if err := decode(&d); err != nil {
			return err
		}
		byPerson, byAgent := user && d.AddedBy == agent.AddedByPerson, system && d.AddedBy == agent.AddedByAgent
		if d.RepoID <= 0 || d.RepoID == task.RepoID || d.FullName == "" || d.Folder != agent.AddedRepoFolder(d.FullName) ||
			d.BaseBranch == "" || !shaRe.MatchString(d.BaseSHA) || !byPerson && !byAgent {
			return damagedRepoEvent(e, "from a person, or the system for the agent, names another repo, its folder and base")
		}
		if (d.Branch == "") != (task.Branch == "") || d.Branch != "" && !shaRe.MatchString(d.BranchSHA) || d.Branch == "" && d.BranchSHA != "" {
			return damagedRepoEvent(e, "names its branch exactly when the task has one")
		}
	case agent.KindRepoRemoved:
		var d agent.RepoRemoved
		if err := decode(&d); err != nil {
			return err
		}
		if !user || d.RepoID <= 0 {
			return damagedRepoEvent(e, "from a person names a repo")
		}
	case agent.KindRepoBranchCreating:
		var d agent.RepoBranchCreating
		if err := decode(&d); err != nil {
			return err
		}
		if !system || d.RepoID <= 0 || d.Started.IsZero() {
			return damagedRepoEvent(e, "from the system names a repo and when the push started")
		}
	case agent.KindRepoBranchMade:
		var d agent.RepoBranchMade
		if err := decode(&d); err != nil {
			return err
		}
		if !system || d.RepoID <= 0 || !shaRe.MatchString(d.SHA) {
			return damagedRepoEvent(e, "from the system names a repo and a commit")
		}
	case agent.KindRepoUsed:
		var d agent.RepoUsed
		if err := decode(&d); err != nil {
			return err
		}
		if !system || d.RepoID <= 0 || !shaRe.MatchString(d.BaseSHA) || d.Attempt != "" && !agent.ValidID(d.Attempt) {
			return damagedRepoEvent(e, "from the system names a repo and a commit")
		}
	case agent.KindRepoPROpened:
		var d agent.RepoPROpened
		if err := decode(&d); err != nil {
			return err
		}
		if !user || d.RepoID <= 0 || d.Index <= 0 {
			return damagedRepoEvent(e, "from a person names a repo and a pull request")
		}
	case agent.KindRepoPRMerged:
		var d agent.RepoPRMerged
		if err := decode(&d); err != nil {
			return err
		}
		if !user || d.RepoID <= 0 || d.Index <= 0 || !shaRe.MatchString(d.SHA) || d.Run != "" && !agent.ValidID(d.Run) {
			return damagedRepoEvent(e, "from a person names a repo, a pull request and its merge commit")
		}
	case agent.KindMergeOrdered:
		var d agent.MergeOrdered
		if err := decode(&d); err != nil {
			return err
		}
		if !user && !system || !distinctRepos(d.Repos) || !slices.Contains(d.Repos, task.RepoID) {
			return damagedRepoEvent(e, "from a person or the system names home and each repo once")
		}
	case agent.KindMergeAllStarted:
		var d agent.MergeAllStarted
		if err := decode(&d); err != nil {
			return err
		}
		pinned := len(d.PRs) == len(d.Order) && !slices.ContainsFunc(d.Order, func(id int64) bool {
			pr, ok := d.PRs[id]
			return !ok || pr.PRID <= 0 || pr.Index <= 0 || !shaRe.MatchString(pr.Head) || pr.Base == ""
		})
		if !user || !agent.ValidID(d.Run) || !distinctRepos(d.Order) || !pinned || d.By != e.Actor.UserID {
			return damagedRepoEvent(e, "from a person names its run, order and each pull request it pinned")
		}
	case agent.KindMergeAllStopped:
		var d agent.MergeAllStopped
		if err := decode(&d); err != nil {
			return err
		}
		if !system || !agent.ValidID(d.Run) || d.RepoID <= 0 || d.Reason == "" {
			return damagedRepoEvent(e, "from the system names its run, the repo and a reason")
		}
	case agent.KindMergeAllFinished:
		var d agent.MergeAllFinished
		if err := decode(&d); err != nil {
			return err
		}
		if !system || !agent.ValidID(d.Run) {
			return damagedRepoEvent(e, "from the system names its run")
		}
	}
	return nil
}

// applyMergeRun follows the task's latest Merge all run: one at a time, ended only by its own stop or finish.
func applyMergeRun(task *anorak_model.AgentTask, e *agent.Envelope) error {
	running := func(run string) bool { return task.MergeState == agent.MergeRunning && run == task.MergeRun }
	switch e.Kind {
	case agent.KindMergeAllStarted:
		var d agent.MergeAllStarted
		_ = json.Unmarshal(e.Data, &d)
		if task.MergeState == agent.MergeRunning {
			return damagedRepoEvent(e, "starts a run while another runs")
		}
		task.MergeRun, task.MergeState, task.MergeBy, task.MergeOrder, task.MergePins = d.Run, agent.MergeRunning, d.By, d.Order, d.PRs
		task.MergeStoppedAt, task.MergeReason, task.MergeHomeSHA = 0, "", ""
	case agent.KindMergeAllStopped:
		var d agent.MergeAllStopped
		_ = json.Unmarshal(e.Data, &d)
		if !running(d.Run) || !slices.Contains(task.MergeOrder, d.RepoID) {
			return damagedRepoEvent(e, "stops a run that isn't running, or at a repo it doesn't merge")
		}
		task.MergeState, task.MergeStoppedAt, task.MergeReason = agent.MergeStopped, d.RepoID, d.Reason
	case agent.KindMergeAllFinished:
		var d agent.MergeAllFinished
		_ = json.Unmarshal(e.Data, &d)
		if !running(d.Run) {
			return damagedRepoEvent(e, "finishes a run that isn't running")
		}
		task.MergeState = agent.MergeFinished
	case agent.KindRepoPRMerged:
		var d agent.RepoPRMerged
		_ = json.Unmarshal(e.Data, &d)
		home := d.RepoID == task.RepoID // recorded only while a run merges it
		if (d.Run != "" || home) && (!running(cmp.Or(d.Run, task.MergeRun)) || task.MergePins[d.RepoID].Index != d.Index) {
			return damagedRepoEvent(e, "merges for a run that isn't running, or in a repo it doesn't merge")
		}
		if home {
			task.MergeHomeSHA = d.SHA
		}
	}
	return nil
}

func distinctRepos(ids []int64) bool {
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if id <= 0 || seen[id] {
			return false
		}
		seen[id] = true
	}
	return len(ids) > 0
}

// checkRepoBranches checks the added repos' branches an event that sets the home branch carries.
func checkRepoBranches(e *agent.Envelope, setsBranch bool, branches map[int64]agent.RepoBranch) error {
	if len(branches) == 0 {
		return nil
	}
	for id, b := range branches {
		if !setsBranch || id <= 0 || b.Branch == "" || !shaRe.MatchString(b.BranchSHA) {
			return damagedRepoEvent(e, "names added repos' branches only with the home branch")
		}
	}
	return nil
}

// taskRepos are a task's rows, removed ones included, by added repo.
type taskRepos map[int64]*anorak_model.AgentTaskRepo

func loadTaskRepos(ctx context.Context, taskID int64) (taskRepos, error) {
	rows, err := anorak_model.ListAgentTaskRepos(ctx, taskID)
	if err != nil {
		return nil, err
	}
	out := make(taskRepos, len(rows))
	for _, r := range rows {
		out[r.AddedRepoID] = r
	}
	return out, nil
}

// movesRepos reports whether an event may move the task's rows.
func movesRepos(e *agent.Envelope) bool {
	switch e.Kind {
	case agent.KindCheckpoint, agent.KindMessageUser, agent.KindPlanApproved:
		return true
	case agent.KindAttemptStarted: // only one that starts added repos
		var d agent.AttemptStarted
		return json.Unmarshal(e.Data, &d) == nil && len(d.Repos) > 0
	}
	return slices.Contains(repoKinds, e.Kind)
}

// projectRepoRows writes the rows of the task's added repos an event moves.
func projectRepoRows(ctx context.Context, task *anorak_model.AgentTask, e *agent.Envelope) error {
	if !movesRepos(e) {
		return nil
	}
	rows, err := loadTaskRepos(ctx, task.ID)
	if err != nil {
		return err
	}
	changed, err := applyRepoEvent(rows, task, e)
	if err != nil {
		return err
	}
	for _, row := range changed {
		if err := anorak_model.SaveAgentTaskRepo(ctx, row); err != nil {
			return err
		}
	}
	if e.Kind == agent.KindRepoUsed {
		var d agent.RepoUsed
		_ = json.Unmarshal(e.Data, &d)
		if d.Attempt != "" {
			return attemptTakesRepo(ctx, task, e, rows[d.RepoID], d)
		}
	}
	return nil
}

// attemptTakesRepo adds a repo the agent added in its turn to that attempt's repos, as if its lease had named it.
func attemptTakesRepo(ctx context.Context, task *anorak_model.AgentTask, e *agent.Envelope, row *anorak_model.AgentTaskRepo, d agent.RepoUsed) error {
	attempt, has, err := anorak_model.GetAgentAttempt(ctx, d.Attempt)
	if err != nil {
		return err
	}
	if !has || attempt.TaskID != task.ID || slices.ContainsFunc(attempt.Repos, func(r agent.AttemptRepo) bool { return r.RepoID == d.RepoID && r.AddedSeq == row.AddedSeq }) {
		return damagedRepoEvent(e, "takes a repo into an attempt of another task, or one that has it")
	}
	attempt.Repos = append(slices.DeleteFunc(attempt.Repos, func(r agent.AttemptRepo) bool { return r.RepoID == d.RepoID }), // an earlier add's, removed since
		agent.AttemptRepo{RepoID: d.RepoID, Folder: row.Folder, BaseBranch: row.BaseBranch, Branch: row.Branch, BaseSHA: d.BaseSHA, AddedSeq: row.AddedSeq})
	return anorak_model.SetAgentAttemptRepos(ctx, attempt)
}

// repoRowsCheck follows a write's events over a copy of the task's rows, so the write path refuses an event the rows
// can't follow before the journal holds it; projectRepoRows checks the same on replay.
type repoRowsCheck struct {
	rows taskRepos
}

func (c *repoRowsCheck) follow(ctx context.Context, task *anorak_model.AgentTask, e *agent.Envelope) error {
	if !movesRepos(e) {
		return nil
	}
	if c.rows == nil {
		c.rows = taskRepos{}
		if task.ID != 0 {
			rows, err := loadTaskRepos(ctx, task.ID)
			if err != nil {
				return err
			}
			c.rows = rows
		}
	}
	_, err := applyRepoEvent(c.rows, task, e)
	return err
}

// applyRepoEvent moves rows by one event, the task as it is after the event, and answers the rows it changed. A row an
// event needs and doesn't find is damage.
func applyRepoEvent(rows taskRepos, task *anorak_model.AgentTask, e *agent.Envelope) ([]*anorak_model.AgentTaskRepo, error) {
	current := func(id int64) (*anorak_model.AgentTaskRepo, error) {
		row := rows[id]
		if row == nil || row.Removed {
			return nil, damagedRepoEvent(e, fmt.Sprintf("names repo %d, which the task doesn't change", id))
		}
		return row, nil
	}
	one := func(id int64, change func(*anorak_model.AgentTaskRepo) error) ([]*anorak_model.AgentTaskRepo, error) {
		row, err := current(id)
		if err != nil {
			return nil, err
		}
		if err := change(row); err != nil {
			return nil, err
		}
		return []*anorak_model.AgentTaskRepo{row}, nil
	}
	switch e.Kind {
	case agent.KindRepoAdded:
		var d agent.RepoAdded
		_ = json.Unmarshal(e.Data, &d)
		position, count := 0, 0
		for _, r := range rows {
			if !r.Removed {
				position, count = max(position, r.Position), count+1
			}
		}
		row := rows[d.RepoID]
		if row != nil && !row.Removed || count >= agent.MaxAddedRepos {
			return nil, damagedRepoEvent(e, fmt.Sprintf("adds a repo the task changes already, or more than %d", agent.MaxAddedRepos))
		}
		if row == nil {
			row = &anorak_model.AgentTaskRepo{}
			rows[d.RepoID] = row
		}
		*row = anorak_model.AgentTaskRepo{
			ID: row.ID, OwnerID: task.OwnerID, RepoID: task.RepoID, TaskID: task.ID, AddedRepoID: d.RepoID, FullNameAtAdd: d.FullName,
			Folder: d.Folder, Position: position + 1, BaseBranch: d.BaseBranch, Branch: d.Branch, BranchSHA: d.BranchSHA,
			PublicName: d.PublicName, State: anorak_model.TaskRepoReserved, AddedSeq: e.Seq,
		}
		return []*anorak_model.AgentTaskRepo{row}, nil
	case agent.KindRepoRemoved:
		var d agent.RepoRemoved
		_ = json.Unmarshal(e.Data, &d)
		return one(d.RepoID, func(row *anorak_model.AgentTaskRepo) error {
			row.Removed = true
			return nil
		})
	case agent.KindRepoBranchCreating:
		var d agent.RepoBranchCreating
		_ = json.Unmarshal(e.Data, &d)
		return one(d.RepoID, func(row *anorak_model.AgentTaskRepo) error {
			if row.Branch == "" {
				return damagedRepoEvent(e, "makes a branch the task hasn't named")
			}
			row.State, row.CreateStartedUnix = anorak_model.TaskRepoCreating, d.Started.Unix()
			return nil
		})
	case agent.KindRepoBranchMade:
		var d agent.RepoBranchMade
		_ = json.Unmarshal(e.Data, &d)
		return one(d.RepoID, func(row *anorak_model.AgentTaskRepo) error {
			if row.State != anorak_model.TaskRepoCreating {
				return damagedRepoEvent(e, "follows no repo.branch_creating")
			}
			row.State = anorak_model.TaskRepoReady
			return nil
		})
	case agent.KindRepoUsed:
		var d agent.RepoUsed
		_ = json.Unmarshal(e.Data, &d)
		return one(d.RepoID, func(row *anorak_model.AgentTaskRepo) error {
			if d.Attempt != "" && (row.Used || row.State != anorak_model.TaskRepoReady) {
				return damagedRepoEvent(e, "takes a repo into an attempt that was used already or whose branch isn't made")
			}
			row.Used = true
			return nil
		})
	case agent.KindRepoPROpened:
		var d agent.RepoPROpened
		_ = json.Unmarshal(e.Data, &d)
		return one(d.RepoID, func(row *anorak_model.AgentTaskRepo) error {
			row.PRIndex, row.MergedSHA = d.Index, ""
			return nil
		})
	case agent.KindRepoPRMerged:
		var d agent.RepoPRMerged
		_ = json.Unmarshal(e.Data, &d)
		if d.RepoID == task.RepoID { // applyMergeRun keeps home's
			return nil, nil
		}
		return one(d.RepoID, func(row *anorak_model.AgentTaskRepo) error {
			if d.Index != row.PRIndex {
				return damagedRepoEvent(e, "merges a pull request the repo's row doesn't have")
			}
			row.MergedSHA = d.SHA
			return nil
		})
	case agent.KindMergeOrdered:
		var d agent.MergeOrdered
		_ = json.Unmarshal(e.Data, &d)
		return applyMergeOrder(rows, task, e, d.Repos)
	case agent.KindMergeAllStarted:
		var d agent.MergeAllStarted
		_ = json.Unmarshal(e.Data, &d)
		for _, id := range d.Order {
			if id == task.RepoID {
				continue
			}
			if _, err := current(id); err != nil {
				return nil, err
			}
		}
	case agent.KindMergeAllFinished:
		for _, id := range task.MergeOrder {
			if id == task.RepoID {
				continue
			}
			if row, err := current(id); err != nil {
				return nil, err
			} else if row.PRIndex != task.MergePins[id].Index || row.MergedSHA == "" {
				return nil, damagedRepoEvent(e, fmt.Sprintf("finishes a run before repo %d's merge", id))
			}
		}
	case agent.KindCheckpoint:
		var d agent.Checkpoint
		_ = json.Unmarshal(e.Data, &d)
		var changed []*anorak_model.AgentTaskRepo
		for _, id := range slices.Sorted(maps.Keys(d.Repos)) {
			row, err := current(id)
			if err != nil {
				return nil, err
			}
			if row.State == anorak_model.TaskRepoReserved || row.State == anorak_model.TaskRepoCreating {
				return nil, damagedRepoEvent(e, fmt.Sprintf("checkpoints repo %d before its branch was made", id))
			}
			row.CheckpointSHA = d.Repos[id].SHA
			changed = append(changed, row)
		}
		return changed, nil
	case agent.KindAttemptStarted:
		var d agent.AttemptStarted
		_ = json.Unmarshal(e.Data, &d)
		seen := map[int64]bool{}
		for _, r := range d.Repos {
			row, err := current(r.RepoID)
			if err != nil {
				return nil, err
			}
			if seen[r.RepoID] || r.Folder != row.Folder || !shaRe.MatchString(r.BaseSHA) {
				return nil, damagedRepoEvent(e, fmt.Sprintf("starts repo %d twice, in another folder, or from no commit", r.RepoID))
			}
			seen[r.RepoID] = true
		}
	case agent.KindMessageUser:
		var d agent.MessageUser
		_ = json.Unmarshal(e.Data, &d)
		if d.Mode == agent.PhaseBuild && d.Branch != "" {
			return applyRepoBranches(rows, e, d.RepoBranches)
		}
	case agent.KindPlanApproved:
		var d agent.PlanApproved
		_ = json.Unmarshal(e.Data, &d)
		if d.Branch != "" {
			return applyRepoBranches(rows, e, d.RepoBranches)
		}
	}
	return nil, nil
}

// applyMergeOrder numbers the rows by the order, home at 0, those before it below.
func applyMergeOrder(rows taskRepos, task *anorak_model.AgentTask, e *agent.Envelope, order []int64) ([]*anorak_model.AgentTaskRepo, error) {
	home := slices.Index(order, task.RepoID)
	var changed []*anorak_model.AgentTaskRepo
	for _, row := range rows {
		if row.Removed {
			continue
		}
		i := slices.Index(order, row.AddedRepoID)
		if i < 0 {
			return nil, damagedRepoEvent(e, fmt.Sprintf("leaves out repo %d", row.AddedRepoID))
		}
		row.Position = i - home
		changed = append(changed, row)
	}
	if len(changed)+1 != len(order) {
		return nil, damagedRepoEvent(e, "names a repo the task doesn't change")
	}
	return changed, nil
}

// applyRepoBranches names the branches of the added repos that had none, at the event that sets the home branch,
// after which every added repo has one.
func applyRepoBranches(rows taskRepos, e *agent.Envelope, branches map[int64]agent.RepoBranch) ([]*anorak_model.AgentTaskRepo, error) {
	for id := range branches {
		if row := rows[id]; row == nil || row.Removed || row.Branch != "" {
			return nil, damagedRepoEvent(e, fmt.Sprintf("names a branch for repo %d, which has one or isn't the task's", id))
		}
	}
	var changed []*anorak_model.AgentTaskRepo
	for id, row := range rows {
		b, ok := branches[id]
		switch {
		case ok:
			row.Branch, row.BranchSHA = b.Branch, b.BranchSHA
			changed = append(changed, row)
		case !row.Removed && row.Branch == "":
			return nil, damagedRepoEvent(e, fmt.Sprintf("leaves repo %d without a branch", id))
		}
	}
	return changed, nil
}
