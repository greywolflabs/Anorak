// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/container"
	"gitea.dev/modules/json"
)

// An agent sees the repo's other tasks as reference: a snapshot
// as its attempt is granted, which the attempt keeps, and lookups while its lease holds. Nothing in them is an
// instruction to it, and another task's conversation never shows a person's memory to a turn of anyone else.

// What a snapshot holds at most: tasks, finished ones among them, its JSON, and a title's and a plan's text.
const (
	snapshotMaxTasks    = 64
	snapshotMaxFinished = 20
	snapshotMaxBytes    = 32 * 1024
	snapshotTitleMax    = 256
	snapshotPlanMax     = 2 * 1024
	lookupMaxTasks      = 64
	lookupMaxBytes      = 1024 * 1024 // a conversation page's events
)

// buildTaskSnapshot is the repo's tasks but self as an attempt of self starts: the unfinished ones by their last
// activity, then the most recently finished, within its limits, and how many it leaves out. A task's row update time
// stands in for its last activity, which bookkeeping such as a host's retirement also moves.
func buildTaskSnapshot(ctx context.Context, repo *repo_model.Repository, self *anorak_model.AgentTask) (*agent.TaskSnapshot, error) {
	if err := catchUpRepoTasks(ctx, repo); err != nil {
		return nil, err
	}
	var open, done []*anorak_model.AgentTask
	if err := db.GetEngine(ctx).Where("repo_id = ? AND `index` <> ? AND status <> ? AND node_run_id = 0 AND pull_id = 0", repo.ID, self.Index, agent.StatusDone).
		OrderBy("updated_unix DESC, `index` DESC").Limit(snapshotMaxTasks).Find(&open); err != nil {
		return nil, err
	}
	if err := db.GetEngine(ctx).Where("repo_id = ? AND `index` <> ? AND status = ? AND node_run_id = 0 AND pull_id = 0", repo.ID, self.Index, agent.StatusDone).
		OrderBy("updated_unix DESC, `index` DESC").Limit(snapshotMaxFinished).Find(&done); err != nil {
		return nil, err
	}
	total, err := db.GetEngine(ctx).Where("repo_id = ? AND `index` <> ? AND node_run_id = 0 AND pull_id = 0", repo.ID, self.Index).Count(new(anorak_model.AgentTask))
	if err != nil {
		return nil, err
	}
	s := &agent.TaskSnapshot{Tasks: []agent.TaskSummary{}}
	names := map[int64]string{}
	size := 0
	for _, t := range append(open, done...) {
		if len(s.Tasks) == snapshotMaxTasks {
			break
		}
		sum, err := taskSummary(ctx, t, names)
		if err != nil {
			return nil, err
		}
		b, _ := json.Marshal(sum)
		if size+len(b) > snapshotMaxBytes {
			break
		}
		size += len(b)
		s.Tasks = append(s.Tasks, sum)
	}
	s.LeftOut = int(total) - len(s.Tasks)
	return s, nil
}

// taskSummary is a task as a snapshot or a lookup gives it; names caches drivers' names.
func taskSummary(ctx context.Context, t *anorak_model.AgentTask, names map[int64]string) (agent.TaskSummary, error) {
	sum := agent.TaskSummary{Index: t.Index, Title: cut(t.Title, snapshotTitleMax), Status: t.Status, Archived: t.Archived, Branch: t.Branch, Checkpoint: t.LastCheckpoint}
	if name, ok := names[t.DriverID]; ok {
		sum.Driver = name
	} else if u, err := user_model.GetUserByID(ctx, t.DriverID); err == nil {
		sum.Driver, names[t.DriverID] = u.Name, u.Name
	} else if !user_model.IsErrUserNotExist(err) {
		return sum, err
	}
	if t.LatestRevision > 0 {
		rev, has, err := anorak_model.GetAgentPlanRevision(ctx, t.ID, t.LatestRevision)
		if err != nil {
			return sum, err
		}
		if has {
			sum.Plan = &agent.SummaryPlan{Number: rev.Number, Approved: t.ApprovedRevision == rev.Number, Text: cut(rev.Text, snapshotPlanMax)}
		}
	}
	return sum, nil
}

// cut shortens s to at most n bytes on a character's boundary, marked as cut.
func cut(s string, n int) string { return agent.CutText(s, n) }

// catchUpRepoTasks catches up the repo's tasks whose journal moved past their projection.
func catchUpRepoTasks(ctx context.Context, repo *repo_model.Repository) error {
	j, err := resolveAgentJournal(ctx, repo)
	if err != nil {
		return err
	}
	return j.stably(ctx, func() error { return catchUpChangedTasksIn(ctx, repo, j) })
}

// keepAttemptContext stores the repo's other tasks, the linked issues, the pull request block and the epic of a granted
// attempt's task with it, so its lease, a resumed attempt and its engine get the same; a failure only leaves the attempt
// without that part, which its lease then doesn't carry.
func keepAttemptContext(ctx context.Context, repo *repo_model.Repository, attemptID string) {
	attempt, has, err := anorak_model.GetAgentAttempt(ctx, attemptID)
	if err != nil || !has {
		return
	}
	task, has, err := db.GetByID[anorak_model.AgentTask](ctx, attempt.TaskID)
	if err != nil || !has {
		return
	}
	var err1, err2, err3, err4 error
	attempt.Tasks, err1 = buildTaskSnapshot(ctx, repo, task)
	attempt.Issues, err2 = buildLinkedIssues(ctx, repo, task)
	attempt.PullLines, err3 = buildPullLines(ctx, repo, task)
	attempt.Epic, err4 = buildLeaseEpic(ctx, repo, task)
	for _, err := range []error{err1, err2, err3, err4} {
		if err != nil {
			logAgentError("attempt context", repo, task.Index, err)
		}
	}
	if _, err := db.GetEngine(ctx).ID(attempt.ID).Cols("tasks", "issues", "pull_lines", "epic").Update(attempt); err != nil {
		logAgentError("attempt context", repo, task.Index, err)
	}
}

// AgentLeaseTasks pages through the repo's other tasks for an attempt that holds its lease, newest first from before
// after (0 for the first page), as they are now.
func AgentLeaseTasks(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen, after int64, limit int) (*agent.TaskPage, error) {
	repo, _, task, err := leaseTaskChecked(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > lookupMaxTasks {
		limit = lookupMaxTasks
	}
	if err := catchUpRepoTasks(ctx, repo); err != nil {
		return nil, err
	}
	q := db.GetEngine(ctx).Where("repo_id = ? AND `index` <> ? AND node_run_id = 0 AND pull_id = 0", repo.ID, task.Index) // a pipeline's tasks aren't the repo's work
	if after > 0 {
		q = q.And("`index` < ?", after)
	}
	var tasks []*anorak_model.AgentTask
	if err := q.OrderBy("`index` DESC").Limit(limit + 1).Find(&tasks); err != nil {
		return nil, err
	}
	page := &agent.TaskPage{Tasks: []agent.TaskSummary{}}
	if len(tasks) > limit {
		tasks, page.Next = tasks[:limit], tasks[limit-1].Index
	}
	names := map[int64]string{}
	for _, t := range tasks {
		sum, err := taskSummary(ctx, t, names)
		if err != nil {
			return nil, err
		}
		page.Tasks = append(page.Tasks, sum)
	}
	return page, nil
}

// AgentLeaseTaskConversation pages through a task's conversation of the attempt's repo, its own too, as of head (0 for
// the first page, which answers the task's head), comments left out and memory hidden from a turn of anyone but the
// owner.
func AgentLeaseTaskConversation(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen, index, head, after int64, limit int) (*agent.TaskConversationPage, error) {
	repo, attempt, _, err := leaseTaskChecked(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	j, err := resolveAgentJournal(ctx, repo)
	if err != nil {
		return nil, err
	}
	other, _, err := catchUpTask(ctx, repo, j, index)
	if err != nil {
		return nil, err
	}
	if other == nil || ServerDriven(other) {
		return nil, errAgentsNotFound
	}
	if head <= 0 || head > other.HeadSeq {
		head = other.HeadSeq
	}
	events, next, err := listAgentEventsUntil(ctx, j, other, after, head, limit)
	if err != nil {
		return nil, err
	}
	page := &agent.TaskConversationPage{Head: head, Events: make([]agent.Envelope, 0, len(events)), Next: next}
	size := 0
	for i, e := range events {
		if e.Kind == agent.KindComment {
			continue
		}
		size += len(e.Data) + 512 // the envelope around it, roughly
		if size > lookupMaxBytes && len(page.Events) > 0 {
			page.Next = events[i-1].Seq
			break
		}
		page.Events = append(page.Events, e)
	}
	if page.Events, err = withoutSteps(ctx, j, other, page.Events); err != nil {
		return nil, err
	}
	hider, err := turnMemoryHider(ctx, repo.ID, attempt.TurnID)
	if err != nil {
		return nil, err
	}
	return page, hider.Events(ctx, page.Events)
}

// stepPriming is how many events before a page withoutSteps reads again. A step whose result or approval answer lands
// further than that after its call shows as the main agent's; text, never access, so a bound beats rereading long turns.
var stepPriming int64 = 512

// withoutSteps leaves a sub-agent's steps out of a page of a task's events: the main agent never saw them, only its own
// call and the answer. The sub-agents started before the page come from the list of sub-agents, and the last
// stepPriming events before it are read again for the steps, requests and calls still open.
func withoutSteps(ctx context.Context, j *agentJournal, task *anorak_model.AgentTask, events []agent.Envelope) ([]agent.Envelope, error) {
	if len(events) == 0 {
		return events, nil
	}
	first := events[0].Seq
	from := max(first-1-stepPriming, 0)
	var prior []agent.Envelope
	for cur := from; cur < first-1; {
		more, _, err := listAgentEventsUntil(ctx, j, task, cur, first-1, maxAgentEventPage)
		if err != nil {
			return nil, err
		}
		if len(more) == 0 {
			break
		}
		prior = append(prior, more...)
		cur = more[len(more)-1].Seq
	}
	var steps agent.StepFilter
	turns := container.Set[string]{}
	for _, e := range slices.Concat(prior, events) {
		if e.Turn != "" {
			turns.Add(e.Turn)
		}
	}
	if from > 0 && len(turns) > 0 {
		var rows []*anorak_model.AgentSubAgent
		err := db.GetEngine(ctx).Where("task_id = ? AND seq <= ?", task.ID, from).In("turn_id", turns.Values()).
			OrderBy("seq").Cols("turn_id", "call_id").Find(&rows)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			steps.Started(row.TurnID, row.CallID)
		}
	}
	for i := range prior {
		steps.Step(&prior[i])
	}
	kept := make([]agent.Envelope, 0, len(events))
	for i := range events {
		if !steps.Step(&events[i]) {
			kept = append(kept, events[i])
		}
	}
	return kept, nil
}

// leaseTaskChecked is the repo, attempt and task of one of the runner's attempts that holds its lease at gen.
func leaseTaskChecked(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64) (*repo_model.Repository, *anorak_model.AgentAttempt, *anorak_model.AgentTask, error) {
	repo, attempt, index, err := leaseTask(ctx, runner, attemptID)
	if err != nil {
		return nil, nil, nil, err
	}
	j, err := resolveAgentJournal(ctx, repo)
	if err != nil {
		return nil, nil, nil, err
	}
	task, _, err := catchUpTask(ctx, repo, j, index)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := checkLease(ctx, task, runner.ID, attemptID, gen); err != nil {
		return nil, nil, nil, err
	}
	return repo, attempt, task, nil
}
