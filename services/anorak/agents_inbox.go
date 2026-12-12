// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/cache"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/services/gitdiff"

	"xorm.io/builder"
)

// The inbox of Home: the open tasks of the Home's repos by what
// each needs from the doer.

type InboxGroup int

const (
	InboxNeedsYou InboxGroup = iota
	InboxReview
	InboxRunning
	InboxQuiet
)

const inboxQuietRows = 20

// InboxPull is what a review row shows of the task's open pull request.
type InboxPull struct {
	Index                int64
	Link                 string
	Checks               string // the head commit's combined status, empty when it has none
	Failing              string // the first failing check's name
	HasDiff              bool
	Additions, Deletions int // its merge base...head diff, as the pull request page counts it
}

// InboxRow is one task of the inbox.
type InboxRow struct {
	Task       *anorak_model.AgentTask
	Repo       *repo_model.Repository
	Group      InboxGroup
	Driving    bool // the doer drives it, so replies, plan approval and fixes are theirs
	Manages    bool // the doer may stop or complete it: its driver or a repo admin
	Deletable  bool // the doer may delete it now, from its menu
	Pull       *InboxPull
	RevisionID string // the latest plan revision, for Approve plan
}

// AgentInbox is the inbox in group order, the actionable groups whole and Quiet capped.
type AgentInbox struct {
	Groups    [4][]*InboxRow
	QuietMore bool
}

// inboxGroup sorts a task into its group, Needs you as anorak_model.NeedsDriverCond selects it; pull is its open pull
// request the doer may read, if any.
func inboxGroup(task *anorak_model.AgentTask, doerID int64, pull bool, now time.Time) InboxGroup {
	driving := task.DriverID == doerID
	switch task.Status {
	case agent.StatusQueued, agent.StatusRunning:
		return InboxRunning
	case agent.StatusNeedsYou:
		if driving {
			return InboxNeedsYou
		}
		return InboxRunning // its driver's approval, mid-turn
	case agent.StatusPlanReady:
		if driving {
			return InboxNeedsYou
		}
	case agent.StatusIdle:
		switch {
		case !driving:
		case task.RepliesLive && len(task.Replies) > 0, task.ReviewStalled != "":
			return InboxNeedsYou
		case pull:
			return InboxReview
		}
	case agent.StatusFailed:
		if driving && int64(task.StatusSince) >= now.Add(-anorak_model.FailedWaitsFor).Unix() {
			return InboxNeedsYou
		}
	}
	return InboxQuiet
}

// actionableCond selects the tasks that can sort into a group other than Quiet, which the inbox reads whole.
func actionableCond(doerID int64, now time.Time) builder.Cond {
	return builder.In("status", agent.StatusQueued, agent.StatusRunning, agent.StatusNeedsYou).
		Or(anorak_model.NeedsDriverCond(doerID, now)).
		Or(builder.Eq{"driver_id": doerID, "status": agent.StatusIdle}.And(builder.Neq{"pr_index": 0}))
}

// readAgentInbox reads the inbox of the given repos for the doer. pullRepos are the repos whose pull requests the
// doer may read, admins those they administer.
func readAgentInbox(ctx context.Context, doer *user_model.User, repos map[int64]*repo_model.Repository, pullRepos, admins map[int64]bool, now time.Time) (*AgentInbox, error) {
	inbox := &AgentInbox{}
	if len(repos) == 0 {
		return inbox, nil
	}
	ids := make([]int64, 0, len(repos))
	for id := range repos {
		ids = append(ids, id)
	}
	open := builder.In("repo_id", ids).And(builder.Neq{"status": agent.StatusDone}, builder.Eq{"node_run_id": 0, "unlisted": false}) // node tasks are their runs', not the doer's work
	actionable := actionableCond(doer.ID, now)
	var tasks, quiet []*anorak_model.AgentTask
	if err := db.GetEngine(ctx).Where(open.And(actionable)).OrderBy("updated_unix DESC, id DESC").Find(&tasks); err != nil {
		return nil, err
	}
	if err := db.GetEngine(ctx).Where(open.And(builder.Not{actionable})).OrderBy("status_since DESC, id DESC").Limit(inboxQuietRows + 1).Find(&quiet); err != nil {
		return nil, err
	}
	pulls := inboxPulls(ctx, tasks, doer.ID, repos, pullRepos, false)
	revisions, err := inboxRevisions(ctx, tasks, doer.ID)
	if err != nil {
		return nil, err
	}
	for _, task := range append(tasks, quiet...) {
		row := &InboxRow{
			Task: task, Repo: repos[task.RepoID], Driving: task.DriverID == doer.ID, Pull: pulls[task.ID], RevisionID: revisions[task.ID],
		}
		row.Manages = row.Driving || admins[task.RepoID]
		row.Group = inboxGroup(task, doer.ID, row.Pull != nil, now)
		inbox.Groups[row.Group] = append(inbox.Groups[row.Group], row)
	}
	// an actionable read can still sort as Quiet (a closed pull request, one the doer can't read), so Quiet is ordered
	// and capped as a whole
	q := inbox.Groups[InboxQuiet]
	slices.SortStableFunc(q, func(a, b *InboxRow) int {
		return cmp.Or(cmp.Compare(b.Task.StatusSince, a.Task.StatusSince), cmp.Compare(b.Task.ID, a.Task.ID))
	})
	if len(q) > inboxQuietRows {
		q, inbox.QuietMore = q[:inboxQuietRows], true
	}
	inbox.Groups[InboxQuiet] = q
	return inbox, nil
}

// TaskPulls are the open pull requests of the doer's idle tasks, by task ID, in the repos whose pull requests the doer
// may read (pullRepos), as Home's inbox reads them.
func TaskPulls(ctx context.Context, tasks []*anorak_model.AgentTask, doerID int64, repos map[int64]*repo_model.Repository, pullRepos map[int64]bool) map[int64]*InboxPull {
	return inboxPulls(ctx, tasks, doerID, repos, pullRepos, false)
}

// ReadyToReview is whether Home's inbox lists the task as Ready to review, given whether it has an open pull request
// the doer may read.
func ReadyToReview(task *anorak_model.AgentTask, doerID int64, pull bool, now time.Time) bool {
	return inboxGroup(task, doerID, pull, now) == InboxReview
}

// markInboxDeletable marks the rows the doer may delete now, by each repo's permission.
func markInboxDeletable(ctx context.Context, doer *user_model.User, inbox *AgentInbox, repos map[int64]*repo_model.Repository, perms map[int64]access_model.Permission) error {
	byRepo := map[int64][]*InboxRow{}
	for _, rows := range inbox.Groups {
		for _, row := range rows {
			byRepo[row.Task.RepoID] = append(byRepo[row.Task.RepoID], row)
		}
	}
	for repoID, rows := range byRepo {
		tasks := make([]*anorak_model.AgentTask, len(rows))
		for i, row := range rows {
			tasks[i] = row.Task
		}
		deletable, err := AgentTasksDeletable(ctx, doer, perms[repoID], repos[repoID], tasks)
		if err != nil {
			return err
		}
		for _, row := range rows {
			row.Deletable = deletable[row.Task.Index]
		}
	}
	return nil
}

// inboxPulls are the open pull requests of the doer's idle tasks, by task ID, where the doer may read them, read a
// few queries per repo whatever their number; any opens them for the doer's tasks of every status, without their
// +/- counts, for Home's side column. A part it can't read is logged and left out, never failing the inbox.
func inboxPulls(ctx context.Context, tasks []*anorak_model.AgentTask, doerID int64, repos map[int64]*repo_model.Repository, pullRepos map[int64]bool, anyStatus bool) map[int64]*InboxPull {
	byRepo := map[int64]map[int64]*anorak_model.AgentTask{} // repo ID to pull request index to its task
	for _, task := range tasks {
		if (anyStatus || task.Status == agent.StatusIdle) && task.DriverID == doerID && task.PRIndex != 0 && pullRepos[task.RepoID] {
			if byRepo[task.RepoID] == nil {
				byRepo[task.RepoID] = map[int64]*anorak_model.AgentTask{}
			}
			if _, taken := byRepo[task.RepoID][task.PRIndex]; !taken { // tasks sharing one keep it on the first, Home's newest
				byRepo[task.RepoID][task.PRIndex] = task
			}
		}
	}
	pulls := map[int64]*InboxPull{}
	misses := 0
	for repoID, byIndex := range byRepo {
		var prs issues_model.PullRequestList
		if err := db.GetEngine(ctx).Where(builder.Eq{"base_repo_id": repoID}.And(builder.In("`index`", slices.Collect(maps.Keys(byIndex))))).Find(&prs); err != nil {
			log.Error("%s agents inbox: pull requests of repo %d: %v", logPrefix, repoID, err)
			continue
		}
		if _, err := prs.LoadIssues(ctx); err != nil {
			log.Error("%s agents inbox: pull requests of repo %d: %v", logPrefix, repoID, err)
			continue
		}
		open := map[string][]*issues_model.PullRequest{} // by head branch, in this repo
		for _, pr := range prs {
			if pr.HasMerged || pr.Issue == nil || pr.Issue.IsClosed {
				continue
			}
			pr.Issue.Repo = repos[repoID] // its link needs it, and it is this repo's
			pulls[byIndex[pr.Index].ID] = &InboxPull{Index: pr.Index, Link: pr.Issue.Link()}
			if pr.HeadRepoID == repoID {
				open[pr.HeadBranch] = append(open[pr.HeadBranch], pr)
			}
		}
		if len(open) == 0 {
			continue
		}
		branches, err := git_model.GetBranches(ctx, repoID, slices.Collect(maps.Keys(open)), false)
		if err != nil {
			log.Error("%s agents inbox: branches of repo %d: %v", logPrefix, repoID, err)
			continue
		}
		heads := map[string][]*issues_model.PullRequest{}
		for _, branch := range branches {
			heads[branch.CommitID] = append(heads[branch.CommitID], open[branch.Name]...)
		}
		for chunk := range slices.Chunk(slices.Collect(maps.Keys(heads)), maxInboxHeads) {
			statuses, err := git_model.GetLatestCommitStatusForRepoCommitIDs(ctx, repoID, chunk)
			if err != nil {
				log.Error("%s agents inbox: checks of repo %d: %v", logPrefix, repoID, err)
				break
			}
			for _, sha := range chunk {
				if combined := git_model.CalcCommitStatus(statuses[sha]); combined != nil {
					failing := ""
					for _, st := range statuses[sha] {
						if st.State.IsFailure() || st.State.IsError() {
							failing = st.Context
							break
						}
					}
					for _, pr := range heads[sha] {
						pulls[byIndex[pr.Index].ID].Checks, pulls[byIndex[pr.Index].ID].Failing = string(combined.State), failing
					}
				}
			}
		}
		if !anyStatus {
			inboxDiffs(ctx, repos[repoID], heads, func(pr *issues_model.PullRequest) *InboxPull { return pulls[byIndex[pr.Index].ID] }, &misses)
		}
	}
	return pulls
}

const (
	maxInboxHeads  = 500 // GetLatestCommitStatusForRepoCommitIDs reads at most this many at once
	maxInboxDiffs  = 5   // diffs one Home read computes; the rest show on a later refresh
	inboxDiffTTL   = 3600
	inboxDiffFails = 60
)

// inboxDiffs puts each open pull request's +/- counts on its row, from the cache, computing at most the misses left.
// A diff that fails is cached as such for a minute, so a broken ref isn't retried on every refresh.
// inboxDiffCache is where the +/- counts are kept: the instance's cache, or a small one of this process's when that
// is off, so counts still build up across refreshes.
type inboxDiffCache interface {
	Get(key string) (string, bool)
	Put(key, value string, ttl int64) error
	Delete(key string) error
}

const inboxLocalDiffs = 1024

var inboxLocalCache = &localDiffCache{entries: map[string]localDiff{}}

type localDiff struct {
	value   string
	expires time.Time
}

type localDiffCache struct {
	sync.Mutex
	entries map[string]localDiff
}

func (c *localDiffCache) Get(key string) (string, bool) {
	c.Lock()
	defer c.Unlock()
	e, has := c.entries[key]
	if !has || time.Now().After(e.expires) {
		return "", false
	}
	return e.value, true
}

func (c *localDiffCache) Delete(key string) error {
	c.Lock()
	defer c.Unlock()
	delete(c.entries, key)
	return nil
}

func (c *localDiffCache) Put(key, value string, ttl int64) error {
	c.Lock()
	defer c.Unlock()
	if len(c.entries) >= inboxLocalDiffs {
		now := time.Now()
		for k, e := range c.entries {
			if now.After(e.expires) {
				delete(c.entries, k)
			}
		}
		for k := range c.entries { // still full of live ones: any goes
			if len(c.entries) < inboxLocalDiffs {
				break
			}
			delete(c.entries, k)
		}
	}
	c.entries[key] = localDiff{value: value, expires: time.Now().Add(time.Duration(ttl) * time.Second)}
	return nil
}

func diffCache() inboxDiffCache {
	if c := cache.GetCache(); c != nil && setting.CacheService.TTL != 0 {
		return c
	}
	return inboxLocalCache
}

func inboxDiffs(ctx context.Context, repo *repo_model.Repository, heads map[string][]*issues_model.PullRequest, row func(*issues_model.PullRequest) *InboxPull, misses *int) {
	c := diffCache()
	var gitRepo *git.Repository
	defer func() {
		if gitRepo != nil {
			gitRepo.Close()
		}
	}()
	for sha, prs := range heads {
		for _, pr := range prs {
			if pr.MergeBase == "" {
				continue
			}
			key := fmt.Sprintf("anorak_inbox_diff:%d:%d:%s:%s", repo.ID, pr.Index, sha, pr.MergeBase)
			value, has := c.Get(key)
			if !has {
				if *misses >= maxInboxDiffs {
					continue
				}
				*misses++
				value, ttl := "-", int64(inboxDiffFails)
				if gitRepo == nil {
					var err error
					if gitRepo, err = git.OpenRepository(ctx, repo); err != nil {
						log.Error("%s agents inbox: open %s: %v", logPrefix, repo.FullName(), err)
						return
					}
				}
				if stat, err := gitdiff.GetDiffShortStat(ctx, gitRepo, &gitdiff.DiffCommonOptions{BeforeCommitID: pr.MergeBase, AfterCommitID: sha}); err == nil {
					value, ttl = fmt.Sprintf("%d,%d", stat.TotalAddition, stat.TotalDeletion), inboxDiffTTL
				}
				_ = c.Put(key, value, ttl)
				setInboxDiff(row(pr), value)
				continue
			}
			setInboxDiff(row(pr), value)
		}
	}
}

func setInboxDiff(p *InboxPull, value string) {
	add, del, ok := strings.Cut(value, ",")
	if !ok {
		return
	}
	p.Additions, _ = strconv.Atoi(add)
	p.Deletions, _ = strconv.Atoi(del)
	p.HasDiff = true
}

// inboxRevisions are the latest plan revision IDs of the doer's plan_ready tasks, by task ID.
func inboxRevisions(ctx context.Context, tasks []*anorak_model.AgentTask, doerID int64) (map[int64]string, error) {
	cond := builder.NewCond()
	for _, task := range tasks {
		if task.Status == agent.StatusPlanReady && task.DriverID == doerID {
			cond = cond.Or(builder.Eq{"task_id": task.ID, "number": task.LatestRevision})
		}
	}
	revisions := map[int64]string{}
	if !cond.IsValid() {
		return revisions, nil
	}
	var rows []*anorak_model.AgentPlanRevision
	if err := db.GetEngine(ctx).Where(cond).Find(&rows); err != nil {
		return nil, err
	}
	for _, r := range rows {
		revisions[r.TaskID] = r.RevisionID
	}
	return revisions, nil
}
