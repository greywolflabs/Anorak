// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// MaxRunsPageRows bounds how deep the Runs list pages (page × size), so a deep page stays cheap: each table is read up
// to it before the merge.
const MaxRunsPageRows = 5000

// RunsPageStatuses are the Runs list's status filter, each matching both kinds of row (RunsPageStatus).
var RunsPageStatuses = []string{"running", "waiting", "success", "failure", "cancelled", "skipped"}

// RunsPageTooDeep reports whether page lies past MaxRunsPageRows, checked without multiplying so no page overflows.
func RunsPageTooDeep(page, pageSize int) bool {
	return page > MaxRunsPageRows/pageSize
}

// RunsPageOptions picks the rows of a repo's Pipelines › Runs list: its workflow runs not started by a trigger, and the
// trigger runs of its triggers (a code repo) or of its files from TriggerRepoIDs (a pipeline repo).
type RunsPageOptions struct {
	RepoID         int64
	PipelineRepo   bool
	Workflows      bool    // the viewer reads Actions here, so workflow rows show
	TriggerRepoIDs []int64 // a pipeline repo's code repos whose trigger runs the viewer may see
	File           string  // a workflow's entry name; on a pipeline repo also a pipeline file's path
	TriggerID      int64
	FromRepoID     int64
	Status         string
	Ref            string // a branch or tag name, or a full ref
	Query          string // title, commit SHA prefix, or the starter's login or name
	ActorID        int64
	Page, PageSize int
}

// RunsPageRow is one row of the Runs list: an Actions run or a trigger run.
type RunsPageRow struct {
	ActionRun *actions_model.ActionRun
	Run       *anorak_model.Run
}

func (r *RunsPageRow) created() timeutil.TimeStamp {
	if r.Run != nil {
		return r.Run.CreatedUnix
	}
	return r.ActionRun.Created
}

func (r *RunsPageRow) id() int64 {
	if r.Run != nil {
		return r.Run.ID
	}
	return r.ActionRun.ID
}

// compareRunsPageRows orders newest first, a trigger run before an Actions run made in the same second, then by ID, so
// rows tied across a page boundary never repeat or go missing.
func compareRunsPageRows(a, b *RunsPageRow) int {
	if c := cmp.Compare(b.created(), a.created()); c != 0 {
		return c
	}
	if (a.Run != nil) != (b.Run != nil) {
		if a.Run != nil {
			return -1
		}
		return 1
	}
	return cmp.Compare(b.id(), a.id())
}

// runsPageRefCond matches a branch or tag name to its full ref, or a full ref to itself.
func runsPageRefCond(col, ref string) builder.Cond {
	if strings.HasPrefix(ref, "refs/") {
		return builder.Eq{col: ref}
	}
	return builder.In(col, "refs/heads/"+ref, "refs/tags/"+ref)
}

func runsPageStarters(q string) *builder.Builder {
	return builder.Select("id").From("`user`").Where(db.BuildCaseInsensitiveLike("lower_name", q).Or(db.BuildCaseInsensitiveLike("full_name", q)))
}

// workflowRunsCond is the workflow rows' condition, nil when none can match.
func (opts *RunsPageOptions) workflowRunsCond() builder.Cond {
	if !opts.Workflows || opts.TriggerID > 0 || opts.FromRepoID > 0 {
		return nil
	}
	cond := builder.Eq{"repo_id": opts.RepoID}.And(builder.NotIn("id", builder.Select("action_run_id").From("branci_run_file")))
	if opts.File != "" {
		cond = cond.And(builder.Eq{"workflow_id": opts.File})
	}
	switch opts.Status {
	case "":
	case "waiting":
		cond = cond.And(builder.In("status", actions_model.StatusWaiting, actions_model.StatusBlocked, actions_model.StatusUnknown, actions_model.StatusPending))
	case "running":
		cond = cond.And(builder.In("status", actions_model.StatusRunning, actions_model.StatusCancelling))
	case "success":
		cond = cond.And(builder.Eq{"status": actions_model.StatusSuccess})
	case "failure":
		cond = cond.And(builder.Eq{"status": actions_model.StatusFailure})
	case "cancelled":
		cond = cond.And(builder.Eq{"status": actions_model.StatusCancelled})
	case "skipped":
		cond = cond.And(builder.Eq{"status": actions_model.StatusSkipped})
	}
	if opts.Ref != "" {
		cond = cond.And(runsPageRefCond("ref", opts.Ref))
	}
	if opts.ActorID > 0 {
		cond = cond.And(builder.Eq{"trigger_user_id": opts.ActorID})
	}
	if opts.Query != "" {
		cond = cond.And(db.BuildCaseInsensitiveLike("title", opts.Query).
			Or(builder.Like{"commit_sha", strings.ToLower(opts.Query) + "%"}).
			Or(builder.In("trigger_user_id", runsPageStarters(opts.Query))))
	}
	return cond
}

// runsAwaitingApprovalQuery selects the trigger runs whose first Actions run still waits for approval, as
// runsAwaitingApproval decides it for a row.
func runsAwaitingApprovalQuery() *builder.Builder {
	return builder.Select("branci_run_file.run_id").From("branci_run_file").
		Join("INNER", "action_run", "action_run.id = branci_run_file.action_run_id").
		Where(builder.Eq{"branci_run_file.stage": 0, "action_run.need_approval": true}.
			And(builder.NotIn("action_run.status", actions_model.StatusSuccess, actions_model.StatusFailure, actions_model.StatusCancelled, actions_model.StatusSkipped)))
}

// triggerRunsCond is the trigger rows' condition, nil when none can match.
func (opts *RunsPageOptions) triggerRunsCond() builder.Cond {
	var cond builder.Cond
	if opts.PipelineRepo {
		repoIDs := opts.TriggerRepoIDs
		if opts.FromRepoID > 0 {
			repoIDs = slices.DeleteFunc(slices.Clone(repoIDs), func(id int64) bool { return id != opts.FromRepoID })
		}
		if len(repoIDs) == 0 {
			return nil
		}
		cond = builder.Eq{"ci_repo_id": opts.RepoID}.And(builder.In("repo_id", repoIDs))
		if opts.File != "" {
			cond = cond.And(builder.Eq{"pipeline_path": opts.File})
		}
	} else {
		if opts.File != "" || opts.FromRepoID > 0 {
			return nil
		}
		cond = builder.Eq{"repo_id": opts.RepoID}
		if opts.TriggerID > 0 {
			cond = cond.And(builder.Eq{"trigger_id": opts.TriggerID})
		}
	}
	switch opts.Status {
	case "":
	case "waiting":
		cond = cond.And(builder.Eq{"status": anorak_model.RunRunning, "need_approval": true}.And(builder.In("id", runsAwaitingApprovalQuery())))
	case "running":
		cond = cond.And(builder.Eq{"status": anorak_model.RunRunning}.And(builder.NotIn("id", runsAwaitingApprovalQuery())))
	case "success", "failure", "cancelled":
		cond = cond.And(builder.Eq{"status": opts.Status})
	default: // a trigger run is never skipped
		return nil
	}
	if opts.Ref != "" {
		cond = cond.And(runsPageRefCond("ref", opts.Ref))
	}
	if opts.ActorID > 0 {
		cond = cond.And(builder.Eq{"trigger_user_id": opts.ActorID})
	}
	if opts.Query != "" {
		cond = cond.And(db.BuildCaseInsensitiveLike("title", opts.Query).
			Or(db.BuildCaseInsensitiveLike("trigger_name", opts.Query)).
			Or(builder.Like{"commit_sha", strings.ToLower(opts.Query) + "%"}).
			Or(builder.In("trigger_user_id", runsPageStarters(opts.Query))))
	}
	return cond
}

// ListRunsPage returns one page of the Runs list, newest first, and how many rows all pages hold. Each table is read for
// its first page × size keys under the same order, merged here, and only the page's rows are loaded in full; pages past
// MaxRunsPageRows come back empty.
func ListRunsPage(ctx context.Context, opts RunsPageOptions) ([]*RunsPageRow, int64, error) {
	tooDeep := RunsPageTooDeep(opts.Page, opts.PageSize)
	limit := opts.Page * opts.PageSize
	var keys []*RunsPageRow
	var total int64
	if cond := opts.workflowRunsCond(); cond != nil {
		n, err := db.GetEngine(ctx).Where(cond).Count(&actions_model.ActionRun{})
		if err != nil {
			return nil, 0, err
		}
		total += n
		if !tooDeep && n > 0 {
			runs := make([]*actions_model.ActionRun, 0, min(limit, int(n)))
			if err := db.GetEngine(ctx).Where(cond).Cols("id", "created").Desc("created", "id").Limit(limit).Find(&runs); err != nil {
				return nil, 0, err
			}
			for _, r := range runs {
				keys = append(keys, &RunsPageRow{ActionRun: r})
			}
		}
	}
	if cond := opts.triggerRunsCond(); cond != nil {
		n, err := db.GetEngine(ctx).Where(cond).Count(&anorak_model.Run{})
		if err != nil {
			return nil, 0, err
		}
		total += n
		if !tooDeep && n > 0 {
			runs := make([]*anorak_model.Run, 0, min(limit, int(n)))
			if err := db.GetEngine(ctx).Where(cond).Cols("id", "created_unix").Desc("created_unix", "id").Limit(limit).Find(&runs); err != nil {
				return nil, 0, err
			}
			for _, r := range runs {
				keys = append(keys, &RunsPageRow{Run: r})
			}
		}
	}
	if tooDeep {
		return []*RunsPageRow{}, total, nil
	}
	slices.SortFunc(keys, compareRunsPageRows)
	start := (opts.Page - 1) * opts.PageSize
	if start >= len(keys) {
		return []*RunsPageRow{}, total, nil
	}
	keys = keys[start:min(len(keys), start+opts.PageSize)]
	if err := loadRunsPageRows(ctx, keys); err != nil {
		return nil, 0, err
	}
	return keys, total, nil
}

// loadRunsPageRows replaces the rows' keys with the full runs.
func loadRunsPageRows(ctx context.Context, rows []*RunsPageRow) error {
	var actionRunIDs, runIDs []int64
	for _, r := range rows {
		if r.Run != nil {
			runIDs = append(runIDs, r.Run.ID)
		} else {
			actionRunIDs = append(actionRunIDs, r.ActionRun.ID)
		}
	}
	actionRuns, err := actions_model.GetRunsByIDs(ctx, actionRunIDs)
	if err != nil {
		return err
	}
	runs := make(map[int64]*anorak_model.Run, len(runIDs))
	if len(runIDs) > 0 {
		if err := db.GetEngine(ctx).In("id", runIDs).Find(&runs); err != nil {
			return err
		}
	}
	byID := make(map[int64]*actions_model.ActionRun, len(actionRuns))
	for _, ar := range actionRuns {
		byID[ar.ID] = ar
	}
	for _, r := range rows {
		if r.Run != nil {
			r.Run = cmp.Or(runs[r.Run.ID], r.Run)
		} else {
			r.ActionRun = cmp.Or(byID[r.ActionRun.ID], r.ActionRun)
		}
	}
	return nil
}

// RefreshRunsPage reloads a Runs page's rows by kind and ID, keeping their order and dropping any no longer in the list's
// scope (deleted, another repo's, or one the viewer can't see). The filters aren't applied again, so a row that just
// finished stays to show how it ended.
func RefreshRunsPage(ctx context.Context, opts RunsPageOptions, actionRunIDs, runIDs []int64) ([]*RunsPageRow, error) {
	opts.File, opts.TriggerID, opts.FromRepoID, opts.Status, opts.Ref, opts.Query, opts.ActorID = "", 0, 0, "", "", "", 0
	var rows []*RunsPageRow
	if cond := opts.workflowRunsCond(); cond != nil && len(actionRunIDs) > 0 {
		runs := make([]*actions_model.ActionRun, 0, len(actionRunIDs))
		if err := db.GetEngine(ctx).Where(cond.And(builder.In("id", actionRunIDs))).Find(&runs); err != nil {
			return nil, err
		}
		for _, r := range runs {
			rows = append(rows, &RunsPageRow{ActionRun: r})
		}
	}
	if cond := opts.triggerRunsCond(); cond != nil && len(runIDs) > 0 {
		runs := make([]*anorak_model.Run, 0, len(runIDs))
		if err := db.GetEngine(ctx).Where(cond.And(builder.In("id", runIDs))).Find(&runs); err != nil {
			return nil, err
		}
		for _, r := range runs {
			rows = append(rows, &RunsPageRow{Run: r})
		}
	}
	slices.SortFunc(rows, compareRunsPageRows)
	return rows, nil
}

// RunsPageRefs lists the branch and tag names the Runs list's rows ran on, for its filter: at most limit, by name.
func RunsPageRefs(ctx context.Context, opts RunsPageOptions, limit int) ([]string, error) {
	opts.Ref, opts.Status, opts.Query, opts.ActorID, opts.File, opts.TriggerID, opts.FromRepoID = "", "", "", 0, "", 0, 0
	isBranchOrTag := builder.Like{"ref", "refs/heads/%"}.Or(builder.Like{"ref", "refs/tags/%"})
	names := map[string]bool{}
	add := func(refs []string) {
		for _, r := range refs {
			names[strings.TrimPrefix(strings.TrimPrefix(r, "refs/heads/"), "refs/tags/")] = true
		}
	}
	if cond := opts.workflowRunsCond(); cond != nil {
		var refs []string
		if err := db.GetEngine(ctx).Table("action_run").Where(cond.And(isBranchOrTag)).Distinct("ref").Asc("ref").Limit(limit).Find(&refs); err != nil {
			return nil, err
		}
		add(refs)
	}
	if cond := opts.triggerRunsCond(); cond != nil {
		var refs []string
		if err := db.GetEngine(ctx).Table("branci_run").Where(cond.And(isBranchOrTag)).Distinct("ref").Asc("ref").Limit(limit).Find(&refs); err != nil {
			return nil, err
		}
		add(refs)
	}
	out := slices.Sorted(func(yield func(string) bool) {
		for n := range names {
			if !yield(n) {
				return
			}
		}
	})
	return out[:min(len(out), limit)], nil
}

// RunsPageFiles lists what the file filter offers: the workflows with workflow rows, and on a pipeline repo the pipeline
// files its visible trigger runs ran, each sorted.
func RunsPageFiles(ctx context.Context, opts RunsPageOptions) (workflows, pipelines []string, err error) {
	opts.File, opts.TriggerID, opts.FromRepoID, opts.Status, opts.Ref, opts.Query, opts.ActorID = "", 0, 0, "", "", "", 0
	if cond := opts.workflowRunsCond(); cond != nil {
		if err := db.GetEngine(ctx).Table("action_run").Where(cond.And(builder.Neq{"workflow_id": ""})).Distinct("workflow_id").Asc("workflow_id").Limit(200).Find(&workflows); err != nil {
			return nil, nil, err
		}
	}
	if cond := opts.triggerRunsCond(); cond != nil && opts.PipelineRepo {
		if err := db.GetEngine(ctx).Table("branci_run").Where(cond.And(builder.Neq{"pipeline_path": ""})).Distinct("pipeline_path").Asc("pipeline_path").Limit(200).Find(&pipelines); err != nil {
			return nil, nil, err
		}
	}
	return workflows, pipelines, nil
}

// RunsPageStatus is a row's status as the Runs list names it (one of RunsPageStatuses), waiting meaning a trigger run's
// Actions run waits for approval when waiting[run ID] says so.
func RunsPageStatus(row *RunsPageRow, waiting map[int64]bool) string {
	if row.Run != nil {
		if row.Run.Status == anorak_model.RunRunning && waiting[row.Run.ID] {
			return "waiting"
		}
		return string(row.Run.Status)
	}
	switch row.ActionRun.Status {
	case actions_model.StatusRunning, actions_model.StatusCancelling:
		return "running"
	case actions_model.StatusSuccess:
		return "success"
	case actions_model.StatusFailure:
		return "failure"
	case actions_model.StatusCancelled:
		return "cancelled"
	case actions_model.StatusSkipped:
		return "skipped"
	}
	return "waiting"
}

// RunsAwaitingApproval reports which of the running trigger runs that asked for approval still wait for it.
func RunsAwaitingApproval(ctx context.Context, rows []*RunsPageRow) (map[int64]bool, error) {
	var asked []*anorak_model.Run
	for _, r := range rows {
		if r.Run != nil && r.Run.Status == anorak_model.RunRunning && r.Run.NeedApproval {
			asked = append(asked, r.Run)
		}
	}
	return runsAwaitingApproval(ctx, asked)
}

// RunsPageCodeRepos are the code repos whose runs of ciRepo's files doer may see on its Runs list (readableCodeRepos).
func RunsPageCodeRepos(ctx context.Context, doer *user_model.User, ciRepo *repo_model.Repository) (map[int64]*repo_model.Repository, map[int64]access_model.Permission, []int64, error) {
	var ids []int64
	if err := db.GetEngine(ctx).Table("branci_run").Distinct("repo_id").Where(builder.Eq{"ci_repo_id": ciRepo.ID}).Find(&ids); err != nil {
		return nil, nil, nil, err
	}
	return readableCodeRepos(ctx, doer, ids)
}

// RunsStartedActions reports which of the trigger runs started an Actions run, deleted since or not.
func RunsStartedActions(ctx context.Context, runIDs []int64) (map[int64]bool, error) {
	started := map[int64]bool{}
	if len(runIDs) == 0 {
		return started, nil
	}
	var ids []int64
	if err := db.GetEngine(ctx).Table("branci_run_file").Distinct("run_id").In("run_id", runIDs).Find(&ids); err != nil {
		return nil, err
	}
	for _, id := range ids {
		started[id] = true
	}
	return started, nil
}

// PickedPipelineRun is the run that Show on graph opens on ciRepo's file: a non-debug or draft run of that file from
// codeRepo when the page is a code repo's, else from a code repo doer can read the code of. Anything else is
// util.ErrNotExist, the same for a missing and a hidden run, so its Triggers are left for the caller.
func PickedPipelineRun(ctx context.Context, doer *user_model.User, ciRepo, codeRepo *repo_model.Repository, file string, id int64) (*PipelineFileRuns, error) {
	run, err := anorak_model.GetRun(ctx, id)
	if err != nil {
		return nil, err
	}
	if run.CIRepoID != ciRepo.ID || run.PipelinePath != file || run.Debug && !run.Draft || codeRepo != nil && run.RepoID != codeRepo.ID {
		return nil, util.ErrNotExist
	}
	return visibleRun(ctx, doer, run)
}

// PickedDraftRun is PickedPipelineRun for a page on one of doer's drafts: only their own tries of the file from that
// draft branch.
func PickedDraftRun(ctx context.Context, doer *user_model.User, ciRepo, codeRepo *repo_model.Repository, file, branch string, id int64) (*PipelineFileRuns, error) {
	fr, err := PickedPipelineRun(ctx, doer, ciRepo, codeRepo, file, id)
	if err != nil {
		return nil, err
	}
	if run := fr.LastRun; !run.Draft || run.TriggerUserID != doer.ID || run.DraftBranch != branch {
		return nil, util.ErrNotExist
	}
	return fr, nil
}

// DraftRunsShown is how many draft runs a draft's page lists: the one on the graph and five other tries.
const DraftRunsShown = 6

// ListDraftRuns is doer's newest tries of ciRepo's file from their draft at branch that they may still see, newest
// first, at most DraftRunsShown; codeRepo narrows them to its own on a code repo's page.
func ListDraftRuns(ctx context.Context, doer *user_model.User, ciRepo, codeRepo *repo_model.Repository, file, branch string) ([]*PipelineFileRuns, error) {
	const page, pages = 20, 5 // a run in a repo they can no longer read is skipped, so read past it, within bounds
	var codeRepoID int64
	if codeRepo != nil {
		codeRepoID = codeRepo.ID
	}
	shown := make([]*PipelineFileRuns, 0, DraftRunsShown)
	for p := range pages {
		runs, err := anorak_model.DraftRunsOf(ctx, doer.ID, ciRepo.ID, codeRepoID, file, branch, p*page, page)
		if err != nil {
			return nil, err
		}
		for _, run := range runs {
			fr, err := visibleRun(ctx, doer, run)
			if errors.Is(err, util.ErrNotExist) {
				continue
			} else if err != nil {
				return nil, err
			}
			if shown = append(shown, fr); len(shown) == DraftRunsShown {
				return shown, nil
			}
		}
		if len(runs) < page {
			break
		}
	}
	return shown, nil
}

// visibleRun is run as doer may see it, with its code repo and its dot; util.ErrNotExist when they can't read that
// repo's code.
func visibleRun(ctx context.Context, doer *user_model.User, run *anorak_model.Run) (*PipelineFileRuns, error) {
	repo, err := repo_model.GetRepositoryByID(ctx, run.RepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return nil, util.ErrNotExist
	} else if err != nil {
		return nil, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return nil, err
	}
	if !perm.CanRead(unit.TypeCode) {
		return nil, util.ErrNotExist
	}
	fr := &PipelineFileRuns{LastRun: run, LastRunRepo: repo, ReadActions: perm.CanRead(unit.TypeActions)}
	switch run.Status {
	case anorak_model.RunSuccess:
		fr.Dot = "ok"
	case anorak_model.RunFailure, anorak_model.RunCancelled:
		fr.Dot = "fail"
	default:
		fr.Dot = "run"
		if run.NeedApproval {
			waiting, err := runsAwaitingApproval(ctx, []*anorak_model.Run{run})
			if err != nil {
				return nil, err
			}
			if waiting[run.ID] {
				fr.Dot = "wait"
			}
		}
	}
	return fr, nil
}
