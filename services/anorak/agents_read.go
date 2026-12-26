// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// Reads catch the projection up to the journal first, so they never serve a state older than what was written.

const (
	maxAgentTaskPage  = 50
	maxAgentEventPage = 256
)

// GetAgentTask is a task caught up to its journal.
func GetAgentTask(ctx context.Context, repo *repo_model.Repository, index int64) (*anorak_model.AgentTask, error) {
	task, _, err := getAgentTask(ctx, repo, index)
	return task, err
}

// getAgentTask is GetAgentTask, with the journal it read.
func getAgentTask(ctx context.Context, repo *repo_model.Repository, index int64) (*anorak_model.AgentTask, *agentJournal, error) {
	j, err := resolveAgentJournal(ctx, repo)
	if err != nil {
		return nil, nil, err
	}
	task, _, err := catchUpTask(ctx, repo, j, index)
	if err != nil {
		return nil, nil, err
	}
	if task == nil {
		return nil, nil, errAgentsNotFound
	}
	return task, j, nil
}

// catchUpTaskOf is catchUpTask in the repo's journal, for an operation that reads nothing else of it.
func catchUpTaskOf(ctx context.Context, repo *repo_model.Repository, index int64) (*anorak_model.AgentTask, error) {
	j, err := resolveAgentJournal(ctx, repo)
	if err != nil {
		return nil, err
	}
	task, _, err := catchUpTask(ctx, repo, j, index)
	return task, err
}

// AgentTaskFilter pages a repo's tasks, newest first: Before is the index the previous page ended at.
type AgentTaskFilter struct {
	Before    int64
	Limit     int
	Status    agent.Status
	Statuses  []agent.Status        // any of them
	ByUpdated bool                  // most recently changed first, ignoring Before
	Keyword   string                // in the title, as typed: its % and _ match only themselves
	Done      optional.Option[bool] // only closed tasks, or only open ones
	Archived  optional.Option[bool] // of the closed ones, only the archived, or only the completed
	DriverID  int64
	NoCatchUp bool         // the rows as stored, for a glance on a page that doesn't read the journal
	Cond      builder.Cond // any other condition on the rows, nil for none
	// Perm leaves out the node tasks it may not see (TaskHidden); nil leaves out none
	Perm *access_model.Permission
	// WithUnlisted keeps the node tasks kept out of lists, as a person's pins do
	WithUnlisted bool
}

func ListAgentTasks(ctx context.Context, repo *repo_model.Repository, f AgentTaskFilter) ([]*anorak_model.AgentTask, error) {
	// the tasks whose journal moved past their projection, found with one read of every head, as a list is cheap to ask
	if !f.NoCatchUp {
		j, err := resolveAgentJournal(ctx, repo)
		if err != nil {
			return nil, err
		}
		if err := j.stably(ctx, func() error { return catchUpChangedTasksIn(ctx, repo, j) }); err != nil {
			return nil, err
		}
	}
	sess := db.GetEngine(ctx).Where("repo_id = ?", repo.ID)
	if f.Before > 0 {
		sess = sess.And("`index` < ?", f.Before)
	}
	if f.Status != "" {
		sess = sess.And("status = ?", f.Status)
	}
	if f.Keyword != "" {
		sess = sess.And(titleHolds(f.Keyword))
	}
	if len(f.Statuses) > 0 {
		sess = sess.And(builder.In("status", f.Statuses))
	}
	if f.DriverID != 0 {
		sess = sess.And("driver_id = ?", f.DriverID)
	}
	if f.Cond != nil {
		sess = sess.And(f.Cond)
	}
	if f.Perm != nil && !f.Perm.CanRead(unit_model.TypeActions) {
		sess = sess.And("node_run_id = 0")
	}
	if f.Perm != nil && !f.Perm.CanRead(unit_model.TypePullRequests) {
		sess = sess.And("pull_id = 0")
	}
	if !f.WithUnlisted {
		sess = sess.And("unlisted = ?", false)
	}
	if f.Done.Has() && f.Done.Value() {
		sess = sess.And("status = ?", agent.StatusDone)
	} else if f.Done.Has() {
		sess = sess.And("status <> ?", agent.StatusDone)
	}
	if f.Archived.Has() {
		sess = sess.And("archived = ?", f.Archived.Value())
	}
	limit := f.Limit
	if limit <= 0 || limit > maxAgentTaskPage {
		limit = maxAgentTaskPage
	}
	if f.ByUpdated {
		sess = sess.OrderBy("updated_unix DESC, `index` DESC")
	} else {
		sess = sess.OrderBy("`index` DESC")
	}
	tasks := make([]*anorak_model.AgentTask, 0, limit)
	return tasks, sess.Limit(limit).Find(&tasks)
}

// TitleHolds is titleHolds, for the sidebar's search.
func TitleHolds(keyword string) builder.Cond { return titleHolds(keyword) }

// titleHolds matches the titles holding keyword in any case, ASCII only on SQLite as db.BuildCaseInsensitiveLike does,
// with the LIKE wildcards in it escaped, which that one leaves as they are.
func titleHolds(keyword string) builder.Cond {
	lower := strings.ToLower(keyword)
	if setting.Database.Type.IsSQLite3() {
		lower = util.ToLowerASCII(keyword)
	}
	escaped := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_", "[", "![").Replace(lower) // "!", as backslash isn't an escape on every database; "[" opens a set on SQL Server
	return builder.Expr("LOWER(title) LIKE ? ESCAPE '!'", "%"+escaped+"%")
}

// ListAgentEvents gives a task's durable events after seq after, at most limit, read from the journal from the batch
// that holds after+1 up to the one that fills the page. next is the seq to continue from, 0 at the head. A damaged
// journal gives the events of its valid part.
func ListAgentEvents(ctx context.Context, repo *repo_model.Repository, index, after int64, limit int) ([]agent.Envelope, int64, error) {
	task, j, err := getAgentTask(ctx, repo, index)
	if err != nil {
		return nil, 0, err
	}
	return listAgentEventsUntil(ctx, j, task, after, task.HeadSeq, limit)
}

// listAgentEventsUntil pages through a task's durable events after seq after, through seq until.
func listAgentEventsUntil(ctx context.Context, j *agentJournal, task *anorak_model.AgentTask, after, until int64, limit int) ([]agent.Envelope, int64, error) {
	until = min(until, task.HeadSeq)
	if limit <= 0 || limit > maxAgentEventPage {
		limit = maxAgentEventPage
	}
	if after < 0 || after >= until {
		return []agent.Envelope{}, 0, nil
	}
	end := min(after+int64(limit), until)
	for range maxJournalResolves {
		events, next, err := listAgentEventsOnce(ctx, j, task, after, until, end)
		if !errors.Is(err, journal.ErrDamaged) {
			return events, next, err
		}
		if moved, movedErr := j.moved(ctx); movedErr != nil || !moved {
			return nil, 0, cmp.Or(movedErr, err)
		}
	}
	return nil, 0, errAgentsBusy
}

// listAgentEventsOnce reads one page from j; damage it finds is redone where the journals are if they moved.
func listAgentEventsOnce(ctx context.Context, j *agentJournal, task *anorak_model.AgentTask, after, until, end int64) ([]agent.Envelope, int64, error) {
	since, sinceSeq, err := unpublishedStart(ctx, j, task, after)
	if err != nil {
		return nil, 0, err
	}
	commits, err := j.readUntil(ctx, task.Index, since, sinceSeq, end)
	if err != nil && (!errors.Is(err, journal.ErrDamaged) || len(commits) == 0) {
		return nil, 0, err
	}
	events := make([]agent.Envelope, 0, end-after)
	for _, c := range commits {
		for _, e := range c.Events {
			if e.Seq > after && e.Seq <= end {
				events = append(events, e)
			}
		}
	}
	if err == nil && len(events) == 0 { // the task has them, so its journal is gone, also from the root
		return nil, 0, fmt.Errorf("%w: the journal holds none of the task's events after %d", journal.ErrDamaged, after)
	}
	if len(events) == 0 || end == until || events[len(events)-1].Seq != end {
		return events, 0, nil
	}
	return events, end, nil
}

// DriverBuildTurns is how many build turns a task's driver has had since they took it, leaving out those whose folder
// the agent host couldn't prepare: the task page's driverBuildTurns, for the Terminal page, which doesn't read the journal.
func DriverBuildTurns(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask) (int64, error) {
	since, err := anorak_model.LatestAgentEventSeq(ctx, task.ID, agent.KindTaskTakeover)
	if err != nil {
		return 0, err
	}
	builds, failed, err := anorak_model.AgentBuildTurnsSince(ctx, task.ID, since)
	if err != nil {
		return 0, err
	}
	for _, seq := range failed {
		events, _, err := ListAgentEvents(ctx, repo, task.Index, seq-1, 1)
		if err != nil {
			return 0, err
		}
		var d agent.TurnFailed
		if len(events) == 1 && json.Unmarshal(events[0].Data, &d) == nil && strings.HasPrefix(d.Reason, "workspace_") {
			builds--
		}
	}
	return builds, nil
}
