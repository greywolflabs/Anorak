// Copyright 2026 The Gitea Authors. All rights reserved.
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
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/anorak/memory"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// errProjectedElsewhere rolls back a projection another process already made.
var errProjectedElsewhere = errors.New("projected elsewhere")

// applyEventState moves a task's projected state by one event. It is pure, so the write path can compute task.json
// before it writes, and projection and rebuild give the same state.
func applyEventState(task *anorak_model.AgentTask, e *agent.Envelope) error {
	decode := func(v any) error {
		if err := json.Unmarshal(e.Data, v); err != nil {
			return fmt.Errorf("%w: %s: %w", agent.ErrDamaged, e.Kind, err)
		}
		return nil
	}
	switch e.Kind {
	case agent.KindPROpened, agent.KindIssueLinked, agent.KindIssueUnlinked, agent.KindIssueCreated, agent.KindTaskTakeover:
		task.PullLinesSeq = e.Seq // the pull request's lines follow its links and its driver
	}
	if err := checkPullEvent(task, e); err != nil {
		return err
	}
	switch e.Kind {
	case agent.KindTaskCreated:
		var d agent.TaskCreated
		if err := decode(&d); err != nil {
			return err
		}
		task.Title, task.BaseBranch = d.Title, d.BaseBranch
		task.DriverID, task.CreatorID, task.Phase = d.DriverID, e.Actor.UserID, agent.PhasePlan
		task.WorkspaceMode = d.WorkspaceMode.OrDefault()
		task.Permissions = d.Permissions.Resolve(d.AllowAll)
		setTaskAgent(task, d.Agent, agent.AIModel{Engine: d.Engine, Model: d.Model, Effort: d.Effort})
		task.Reviewers, task.Reviews, task.AutoTitle, task.Autopilot = legacyCopies(d.Reviewers), d.Reviews, d.AutoTitle, d.Autopilot
		if d.Origin != nil {
			task.NodeRunID, task.Unlisted = d.Origin.RunID, d.Origin.Unlisted
		}
		if d.Origin != nil && d.Origin.Pull != nil { // a pull request's reviews are reached from the pull request only
			task.PullID, task.Unlisted = d.Origin.Pull.ID, true
		}
		if d.Origin != nil && d.Origin.Fix != nil {
			task.FixCommentID = d.Origin.Fix.CommentID
		}
		if d.Origin != nil && d.Origin.Publish != nil {
			task.PublishAttempt = d.Origin.Publish.Attempt
		}
		if d.WorkspaceMode == agent.WorkspaceSameFiles && (d.Branch != "" || d.BranchSHA != "" || len(d.Reviewers) > 0 || d.Reviews) {
			return fmt.Errorf("%w: %s of a same-files chat names no branch and no reviewers", agent.ErrDamaged, e.Kind)
		}
		if d.Mode == agent.PhaseBuild {
			task.Phase, task.Branch, task.BranchSHA = agent.PhaseBuild, d.Branch, d.BranchSHA
		}
		if !validIssueLinks(d.Issues) {
			return fmt.Errorf("%w: %s links at most %d issues, each once", agent.ErrDamaged, e.Kind, agent.MaxIssueLinks)
		}
	case agent.KindIssueLinked:
		var d agent.IssueLink
		if err := decode(&d); err != nil {
			return err
		}
		if e.Actor.Type != agent.ActorUser && (e.Actor.Type != agent.ActorSystem || e.Turn != "") || d.IssueID <= 0 {
			return fmt.Errorf("%w: %s from a person, or from the system for an epic, names an issue", agent.ErrDamaged, e.Kind)
		}
	case agent.KindIssueCreated:
		var d agent.IssueCreated
		if err := decode(&d); err != nil {
			return err
		}
		if e.Actor.Type != agent.ActorSystem || e.Turn != "" || d.IssueID <= 0 || !agent.ValidMadeIssueKind(d.Kind) {
			return fmt.Errorf("%w: %s from the system names an issue and the kind Anorak made it as", agent.ErrDamaged, e.Kind)
		}
	case agent.KindAutopilotStopped:
		var d agent.AutopilotStopped
		if err := decode(&d); err != nil {
			return err
		}
		if e.Actor.Type != agent.ActorSystem || e.Turn != "" || d.Reason == "" || d.Epic <= 0 {
			return fmt.Errorf("%w: %s from the system names a reason and an epic", agent.ErrDamaged, e.Kind)
		}
	case agent.KindEpicCreated:
		var d agent.EpicCreated
		if err := decode(&d); err != nil {
			return err
		}
		if e.Actor.Type != agent.ActorSystem || e.Turn != "" || !validEpicCreated(&d) {
			return fmt.Errorf("%w: %s from the system names an epic and its steps", agent.ErrDamaged, e.Kind)
		}
	case agent.KindEpicUnmade:
		var d agent.EpicUnmade
		if err := decode(&d); err != nil {
			return err
		}
		if e.Actor.Type != agent.ActorUser || d.Epic <= 0 {
			return fmt.Errorf("%w: %s from a person names an epic", agent.ErrDamaged, e.Kind)
		}
	case agent.KindIssueUnlinked:
		var d agent.IssueUnlinked
		if err := decode(&d); err != nil {
			return err
		}
		byUser := e.Actor.Type == agent.ActorUser && d.Reason == ""
		bySystem := e.Actor.Type == agent.ActorSystem && e.Turn == "" && d.Reason == agent.IssueUnlinkTransferred
		if d.IssueID <= 0 || !byUser && !bySystem {
			return fmt.Errorf("%w: %s from a person, or from the system for a transfer, names an issue", agent.ErrDamaged, e.Kind)
		}
	case agent.KindTaskSettings:
		var d agent.TaskSettings
		if err := decode(&d); err != nil {
			return err
		}
		setTaskAgent(task, d.Agent, agent.AIModel{Engine: d.Engine, Model: d.Model, Effort: d.Effort})
		if d.Reviewers != nil {
			task.Reviewers = legacyCopies(*d.Reviewers)
		}
		if d.Reviews != nil {
			task.Reviews = *d.Reviews
		}
		if d.MCPAllowed != nil {
			task.MCPAllowed = *d.MCPAllowed
		}
	case agent.KindMessageUser:
		var d agent.MessageUser
		if err := decode(&d); err != nil {
			return err
		}
		if err := sameFilesNoBranch(task, e, d.Branch, d.BranchSHA); err != nil {
			return err
		}
		if err := checkRepoBranches(e, d.Mode == agent.PhaseBuild && d.Branch != "" && task.Branch == "", d.RepoBranches); err != nil {
			return err
		}
		if d.Mode == agent.PhaseBuild {
			task.Phase = agent.PhaseBuild
			if d.Branch != "" && task.Branch == "" {
				task.Branch, task.BranchSHA = d.Branch, d.BranchSHA
			}
		}
	case agent.KindTurnStarted:
		var d agent.TurnStarted
		if err := decode(&d); err != nil {
			return err
		}
		task.TurnID = e.Turn
		task.TurnSaves = d.Mode == agent.PhaseBuild && task.WorkspaceMode == agent.WorkspaceSameFiles
		if d.Mode == agent.PhaseNode && (e.Actor.Type != agent.ActorSystem || d.Node == nil) {
			return fmt.Errorf("%w: %s of a node turn from the system names its node", agent.ErrDamaged, e.Kind)
		}
		if d.Mode != agent.PhaseReview && d.Mode != agent.PhaseNode && d.Fix == nil { // a turn of the person's ends the loop's stop
			task.ReviewStalled = ""
		}
		if c := d.Identity.Agent; c != nil { // the task keeps the copy each of its agents last gave
			switch {
			case d.Mode == agent.PhaseNode || !c.Valid():
				return fmt.Errorf("%w: %s copies an agent of its form, never in a node turn", agent.ErrDamaged, e.Kind)
			case d.Mode != agent.PhaseReview:
				setTaskAgent(task, c, c.AIModel)
			case d.Review != nil && c.ID != 0 && d.Review.Index >= 0 && d.Review.Index < len(task.Reviewers) && task.Reviewers[d.Review.Index].ID == c.ID:
				task.Reviewers = slices.Clone(task.Reviewers)
				task.Reviewers[d.Review.Index] = *c
			}
		}
	case agent.KindTurnCompleted:
		var d agent.TurnCompleted
		if err := decode(&d); err != nil {
			return err
		}
		if title := agent.ShortTitle(d.Title); title != "" && task.AutoTitle && !task.TurnReview {
			task.Title, task.AutoTitle = title, false
		}
		if task.TurnSaves && task.Unsaved != nil && task.Unsaved.Turn != e.Turn { // this turn left nothing unsaved
			task.Unsaved = nil
		}
	case agent.KindTaskRenamed:
		var d agent.TaskRenamed
		if err := decode(&d); err != nil {
			return err
		}
		if e.Actor.Type != agent.ActorUser && (e.Actor.Type != agent.ActorSystem || e.Turn != "") || agent.CleanLine(d.Title) == "" {
			return fmt.Errorf("%w: %s from a person or the system names a title", agent.ErrDamaged, e.Kind)
		}
		task.Title, task.AutoTitle = d.Title, false
		task.TitleLocked = task.TitleLocked || e.Actor.Type == agent.ActorUser
	case agent.KindReviewFixes:
		var d agent.ReviewFixes
		if err := decode(&d); err != nil {
			return err
		}
		if e.Actor.Type != agent.ActorSystem || d.Round < 1 || d.Round > agent.MaxReviewRounds ||
			slices.ContainsFunc(d.Findings, func(f agent.FixFinding) bool { return f.Reviewer < 0 || f.Reviewer >= len(d.Reviews) }) {
			return fmt.Errorf("%w: %s from the system names its round and its findings' reviews", agent.ErrDamaged, e.Kind)
		}
	case agent.KindUpstreamSent:
		var d agent.UpstreamSent
		if err := decode(&d); err != nil {
			return err
		}
		if e.Actor.Type != agent.ActorUser || d.Number <= 0 || !shaRe.MatchString(d.SHA) {
			return fmt.Errorf("%w: %s from a person names a pull request and a commit", agent.ErrDamaged, e.Kind)
		}
	case agent.KindCIPullMerged:
		var d agent.CIPullMerged
		if err := decode(&d); err != nil {
			return err
		}
		if e.Actor.Type != agent.ActorUser || d.Repo == "" || d.Index <= 0 {
			return fmt.Errorf("%w: %s from a person names a pipeline repo and a pull request", agent.ErrDamaged, e.Kind)
		}
	case agent.KindReviewStalled:
		var d agent.ReviewStalled
		if err := decode(&d); err != nil {
			return err
		}
		if e.Actor.Type != agent.ActorSystem || d.Reason == "" {
			return fmt.Errorf("%w: %s from the system names a reason", agent.ErrDamaged, e.Kind)
		}
		task.ReviewStalled = d.Reason
	case agent.KindReviewRequested:
		var d agent.ReviewRequested
		if err := decode(&d); err != nil {
			return err
		}
		if e.Actor.Type != agent.ActorSystem || !shaRe.MatchString(d.BaseSHA) || !shaRe.MatchString(d.HeadSHA) || !d.Reviewer.Valid() || d.Reviewer.Instructions != "" {
			return fmt.Errorf("%w: %s from the system names a reviewer and a change", agent.ErrDamaged, e.Kind)
		}
		task.ReviewHead = d.HeadSHA
	case agent.KindReviewCompleted:
		if task.ReviewHead == "" {
			return fmt.Errorf("%w: %s answers no review", agent.ErrDamaged, e.Kind)
		}
		task.ReviewedHead = task.ReviewHead
	case agent.KindReviewSkipped:
		var d agent.ReviewSkipped
		if err := decode(&d); err != nil {
			return err
		}
		if e.Actor.Type != agent.ActorSystem || d.Reason == "" {
			return fmt.Errorf("%w: %s from the system names a reason", agent.ErrDamaged, e.Kind)
		}
	case agent.KindAttemptStarted:
		var d agent.AttemptStarted
		if err := decode(&d); err != nil {
			return err
		}
		task.Generation = max(task.Generation, d.Gen)
	case agent.KindApprovalRequested:
		var d agent.ApprovalRequested
		if err := decode(&d); err != nil {
			return err
		}
		task.PendingApproval, task.PendingOptions = d.RequestID, joinDecisions(d.Options)
	case agent.KindApprovalVoided:
		var d agent.ApprovalVoided
		if err := decode(&d); err != nil {
			return err
		}
		if (d.Reason == agent.VoidGivenUp) != (e.Actor.Type == agent.ActorRunner) {
			return fmt.Errorf("%w: %s %s comes from a runner, and only that one", agent.ErrDamaged, e.Kind, agent.VoidGivenUp)
		}
		task.PendingApproval, task.PendingOptions = "", ""
	case agent.KindApprovalAnswered:
		task.PendingApproval, task.PendingOptions = "", ""
	case agent.KindPlanRevised:
		var d agent.PlanRevised
		if err := decode(&d); err != nil {
			return err
		}
		task.LatestRevision = d.Number
	case agent.KindPlanApproved:
		var d agent.PlanApproved
		if err := decode(&d); err != nil {
			return err
		}
		if err := sameFilesNoBranch(task, e, d.Branch, d.BranchSHA); err != nil {
			return err
		}
		if err := checkRepoBranches(e, d.Branch != "", d.RepoBranches); err != nil {
			return err
		}
		task.ApprovedRevision, task.Phase = d.Number, agent.PhaseBuild
		if d.Branch != "" {
			task.Branch, task.BranchSHA = d.Branch, d.BranchSHA
		}
	case agent.KindCheckpoint:
		var d agent.Checkpoint
		if err := decode(&d); err != nil {
			return err
		}
		for id, c := range d.Repos {
			if id <= 0 || !shaRe.MatchString(c.SHA) {
				return fmt.Errorf("%w: %s names added repos' heads by repo and commit", agent.ErrDamaged, e.Kind)
			}
		}
		task.LastCheckpoint = d.SHA
	case agent.KindTaskTakeover:
		var d agent.TaskTakeover
		if err := decode(&d); err != nil {
			return err
		}
		task.DriverID, task.ReviewStalled, task.MCPAllowed = d.ToUserID, "", "" // the repo's MCP servers would run as the new driver
		task.App = nil                                                          // the app ran as the old driver: it is stopped
		task.Permissions = d.Permissions.Resolve(d.AllowAll)
	case agent.KindTaskClosed:
		var d agent.TaskClosed
		if err := decode(&d); err != nil {
			return err
		}
		if task.Archived {
			return fmt.Errorf("%w: seq %d: an archived task takes no %s", agent.ErrDamaged, e.Seq, e.Kind)
		}
		task.Archived = d.Reason == agent.CloseArchived
	case agent.KindTaskReopened:
		task.Archived = false
	case agent.KindPROpened:
		var d agent.PROpened
		if err := decode(&d); err != nil {
			return err
		}
		task.PRIndex = d.Index
	case agent.KindWorkspaceSaved:
		var d agent.WorkspaceSaved
		if err := decode(&d); err != nil {
			return err
		}
		if e.Actor.Type != agent.ActorSystem || e.Turn != "" || e.Attempt != "" || e.Gen != 0 || d.SavedID <= 0 || !d.Reason.Valid() {
			return fmt.Errorf("%w: %s from the system names a save and its reason, and no turn", agent.ErrDamaged, e.Kind)
		}
	case agent.KindArtifactPublished:
		var d agent.ArtifactPublished
		if err := decode(&d); err != nil {
			return err
		}
		if e.Actor.Type != agent.ActorSystem || e.Turn != "" || e.Attempt != "" || e.Gen != 0 || d.DocID <= 0 || d.RevisionID <= 0 || d.Number < 1 || d.Path == "" {
			return fmt.Errorf("%w: %s from the system names an artifact's revision, and no turn", agent.ErrDamaged, e.Kind)
		}
	case agent.KindPreviewStarted, agent.KindPreviewPorts, agent.KindPreviewStopped, agent.KindPreviewCrashed:
		applyPreviewEvent(task, e)
	case agent.KindProjectAdded:
		var d agent.ProjectAdded
		if json.Unmarshal(e.Data, &d) == nil && d.Head != "" && d.Commit != "" { // an extension kind never damages a task
			task.Added = &agent.TaskAdded{Head: d.Head, Commit: d.Commit, Files: d.Files, OnClash: d.OnClash, Time: e.Time}
		}
	case agent.KindProjectSaved:
		var d agent.ProjectSaved
		if json.Unmarshal(e.Data, &d) == nil && d.Commit != "" { // an extension kind never damages a task
			task.Saved = &agent.TaskSaved{Turn: d.Turn, Commit: d.Commit, Parent: d.Parent, Files: d.Files, Skipped: d.Skipped, Time: e.Time}
			task.Unsaved = nil
		}
	case agent.KindProjectUnsaved:
		var d agent.ProjectUnsaved
		if json.Unmarshal(e.Data, &d) == nil && d.Reason != "" {
			task.Unsaved = &agent.TaskUnsaved{Turn: e.Turn, Reason: d.Reason, Paths: d.Paths, Message: d.Message, Time: e.Time}
		}
	case agent.KindArtifactDeleted:
		var d agent.ArtifactDeleted
		if err := decode(&d); err != nil {
			return err
		}
		if e.Actor.Type != agent.ActorUser || e.Actor.UserID <= 0 || e.Turn != "" || e.Attempt != "" || e.Gen != 0 || d.DocID <= 0 || d.Path == "" {
			return fmt.Errorf("%w: %s from a person names an artifact, and no turn", agent.ErrDamaged, e.Kind)
		}
	case agent.KindMemoryReviewed:
		var d agent.MemoryReviewed
		if err := decode(&d); err != nil {
			return err
		}
		if e.Actor.Type != agent.ActorSystem || e.Turn != "" || e.Attempt != "" || e.Gen != 0 || !memory.Note(d.Note).Valid() || !slices.Contains([]string{"add", "replace", "remove"}, d.Action) {
			return fmt.Errorf("%w: %s from the system names a note and a change, and no turn", agent.ErrDamaged, e.Kind)
		}
	}
	if slices.Contains(repoKinds, e.Kind) {
		if err := checkRepoEvent(task, e); err != nil {
			return err
		}
		if err := applyMergeRun(task, e); err != nil {
			return err
		}
	}
	trigger, changes, err := agent.TriggerOf(e)
	if err != nil {
		return err
	}
	applyInboxEvent(task, e)
	before := task.Status
	if changes {
		was := task.Status
		if task.Status, err = agent.Next(task.Status, trigger); err != nil {
			return fmt.Errorf("%w: seq %d: %w", agent.ErrDamaged, e.Seq, err)
		}
		if task.Status != was {
			task.StatusSince = timeutil.TimeStamp(e.Time.Unix())
			switch {
			case was == agent.StatusFailed || was == agent.StatusStopped:
				task.FailReason = ""
			case task.Status == agent.StatusFailed && e.Kind == agent.KindLeaseLost:
				task.FailReason = "lease_lost" // the host stopped answering, with no turn.failed
			}
		}
		if trigger.VoidsApproval() && was.IsActive() && task.TurnSaves && (task.Unsaved == nil || task.Unsaved.Turn != task.TurnID) &&
			(task.Saved == nil || task.Saved.Turn != task.TurnID) { // the turn ended without its save
			task.Unsaved = &agent.TaskUnsaved{Turn: task.TurnID, Reason: agent.UnsavedInterrupted, Time: e.Time}
		}
		if trigger.EndsLease() {
			task.PendingApproval, task.PendingOptions = "", ""
			clearActivity(task)
		}
	}
	if e.Kind == agent.KindTaskStopped {
		var d agent.TaskStopped
		_ = json.Unmarshal(e.Data, &d)
		task.PendingStop, task.FailReason = "", oneLine(d.Reason, failReasonRunes)
	}
	if task.PullID != 0 {
		applyPullRound(task, e, before)
	}
	task.HeadSeq = e.Seq
	return nil
}

// validIssueLinks reports whether task.created links at most MaxIssueLinks issues, each named once.
func validIssueLinks(links []agent.IssueLink) bool {
	seen := make(map[int64]bool, len(links))
	for _, l := range links {
		if l.IssueID <= 0 || seen[l.IssueID] {
			return false
		}
		seen[l.IssueID] = true
	}
	return len(links) <= agent.MaxIssueLinks
}

// linkIssue projects a link, skipping an issue that no longer exists, as a message's attachments are. It locks the
// issue's row where the database has row locks, so the issue's deletion either waits for the link, which its
// notification or its repo's deletion then removes, or comes first and leaves nothing to link.
func linkIssue(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, e *agent.Envelope, l agent.IssueLink) error {
	issue, has, err := lockedIssue(ctx, l.IssueID)
	if err != nil || !has {
		return err
	}
	return anorak_model.SetAgentIssueLink(ctx, &anorak_model.AgentIssueLink{
		OwnerID: repo.OwnerID, RepoID: repo.ID, TaskID: task.ID, IssueID: issue.ID, IssueRepoID: issue.RepoID, Closes: l.Closes, Seq: e.Seq,
	})
}

// lockedIssue reads an issue, its row locked where the database has row locks, as linkIssue says why.
func lockedIssue(ctx context.Context, id int64) (*issues_model.Issue, bool, error) {
	sess := db.GetEngine(ctx).ID(id)
	if setting.Database.Type.IsMySQL() || setting.Database.Type.IsPostgreSQL() {
		sess = sess.ForUpdate()
	}
	issue := new(issues_model.Issue)
	has, err := sess.NoAutoCondition().Get(issue)
	return issue, has, err
}

// projectIssueCreated links the issue Anorak made as issue.linked would, and notes its marker, adding one on a rebuild
// from refs. An issue that is gone is skipped.
func projectIssueCreated(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, e *agent.Envelope, d agent.IssueCreated) error {
	issue, has, err := lockedIssue(ctx, d.IssueID)
	if err != nil || !has {
		return err
	}
	if err := anorak_model.SetAgentIssueLink(ctx, &anorak_model.AgentIssueLink{
		OwnerID: repo.OwnerID, RepoID: repo.ID, TaskID: task.ID, IssueID: issue.ID, IssueRepoID: issue.RepoID, Closes: d.Closes, Seq: e.Seq,
	}); err != nil {
		return err
	}
	return anorak_model.NoteAgentMadeIssue(ctx, &anorak_model.AgentMadeIssue{
		IssueID: issue.ID, IssueRepoID: issue.RepoID, TaskID: task.ID, TaskRepoID: repo.ID, TaskIndex: task.Index, Kind: d.Kind,
	})
}

// joinDecisions are an approval request's answers as the task's row keeps them, each once.
func joinDecisions(ds []agent.ApprovalDecision) string {
	s := make([]string, 0, len(ds))
	for _, d := range ds {
		if !slices.Contains(s, string(d)) {
			s = append(s, string(d))
		}
	}
	return strings.Join(s, ",")
}

// metaOf is the task.json a journal commit carries for the task's state.
func metaOf(task *anorak_model.AgentTask) journal.Meta {
	return journal.Meta{
		Index: task.Index, Title: task.Title, BaseBranch: task.BaseBranch, Branch: task.Branch, Phase: task.Phase,
		Status: task.Status, DriverID: task.DriverID, ApprovedRevision: task.ApprovedRevision, HeadSeq: task.HeadSeq,
	}
}

// projectCommit applies one journal commit in one transaction, conditioned on the projection being at the commit's
// parent, so the projection only moves forward along the journal. A commit someone else projected is left alone.
// A refs-only rebuild passes restoreLeases false: leases are operational state and never come back from the journal.
func projectCommit(ctx context.Context, repo *repo_model.Repository, parent string, c *journal.Commit, restoreLeases bool) error {
	var epics, pilots []int64 // whose cards the commit moves, and whose auto pilot it concerns
	err := db.WithTx(ctx, func(ctx context.Context) error {
		task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, c.Meta.Index)
		if err != nil {
			return err
		}
		if !has {
			if parent != "" {
				return fmt.Errorf("%w: task %d has no projection to continue", agent.ErrDamaged, c.Meta.Index)
			}
			task = &anorak_model.AgentTask{OwnerID: repo.OwnerID, RepoID: repo.ID, Index: c.Meta.Index}
			if err := db.Insert(ctx, task); err != nil {
				return errProjectedElsewhere // another process inserted it first
			}
		} else if task.HeadCommit != parent {
			return errProjectedElsewhere
		} else if _, err := db.Exec(ctx, "UPDATE `anorak_agent_task` SET head_seq = head_seq WHERE id = ?", task.ID); err != nil {
			// the task's row before its leases', turns' and events', as a repo's deletion and a host's retirement take
			// them, so this never waits on them the other way round
			return err
		}
		charges := map[string]int{}
		wasWorking, linksMoved, unlinked := stepWorking(task.Status), false, []int64(nil)
		before := pilotFacts(task)
		for i := range c.Events {
			e := &c.Events[i]
			switch e.Kind {
			case agent.KindTaskCreated, agent.KindIssueLinked, agent.KindIssueCreated:
				linksMoved = true
			case agent.KindIssueUnlinked:
				var d agent.IssueUnlinked
				_ = json.Unmarshal(e.Data, &d)
				linksMoved, unlinked = true, append(unlinked, d.IssueID)
			}
			wasAuto := task.AutoTitle
			if err := applyEventState(task, e); err != nil {
				return err
			}
			if err := projectEventRows(ctx, repo, task, e, c.ID, restoreLeases, charges); err != nil {
				return err
			}
			if err := projectTaskIssue(ctx, task, e, wasAuto, restoreLeases); err != nil {
				return err
			}
		}
		for turnID, n := range charges { // after the batch, since a turn's starting event can come before its turn.started
			if _, err := db.GetEngine(ctx).Table(new(anorak_model.AgentTurn)).Where("turn_id = ?", turnID).Incr("content_bytes", n).Update(map[string]any{}); err != nil {
				return err
			}
		}
		if restoreLeases && (linksMoved || stepWorking(task.Status) != wasWorking) {
			if epics, err = anorak_model.TaskStepEpics(ctx, task.ID, unlinked...); err != nil {
				return err
			}
			if err := anorak_model.BumpEpicCards(ctx, epics, false); err != nil {
				return err
			}
		}
		if restoreLeases && (linksMoved || pilotFacts(task) != before) {
			if pilots, err = notePilotTask(ctx, task, c.Events); err != nil {
				return err
			}
		}
		task.HeadCommit = c.ID
		// only the columns the journal owns: a concurrent pending stop or publication must survive
		update := db.GetEngine(ctx).ID(task.ID).Where("head_commit = ?", parent).Cols(projectedTaskCols...)
		if !slices.ContainsFunc(c.Events, func(e agent.Envelope) bool { return e.Kind != agent.KindTaskRenamed }) {
			update = update.NoAutoTime() // a rename alone keeps the task's place in the lists ordered by activity
		}
		n, err := update.Update(task)
		if err == nil && n == 0 {
			return errProjectedElsewhere
		}
		return err
	})
	if errors.Is(err, errProjectedElsewhere) {
		return nil
	}
	if err == nil {
		pushEpicCards(epics...)
		pushEpicPilot(pilots...)
	}
	return err
}

var projectedTaskCols = append([]string{
	"title", "base_branch", "branch", "branch_sha", "phase", "status", "creator_id", "driver_id", "engine", "model", "effort", "agent", "workspace_mode",
	"latest_revision", "approved_revision", "head_seq", "head_commit", "generation", "turn_id", "pending_approval", "pending_options",
	"last_checkpoint", "pr_index", "archived", "reviewers", "reviews", "review_head", "reviewed_head", "review_stalled", "mcp_allowed",
	"auto_title", "title_locked", "node_run_id", "pull_id", "pull_round", "fix_comment_id", "publish_attempt", "unlisted", "pull_lines_seq", "permissions", "file_changed", "turn_edits", "sub_agents_running", "autopilot", "app", "added", "saved", "unsaved", "turn_saves",
	"merge_run", "merge_state", "merge_by", "merge_order", "merge_pins", "merge_stopped_at", "merge_reason", "merge_home_sha",
}, inboxCols...)

// projectEventRows writes the rows an event adds besides the task's own: the event index, plan revisions, turns,
// attempts, the lease and the added repos. A task.stopped clears the pending stop it was written for, and only that one.
func projectEventRows(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, e *agent.Envelope, commit string, restoreLeases bool, charges map[string]int) error {
	row := &anorak_model.AgentEvent{
		OwnerID: repo.OwnerID, RepoID: repo.ID, TaskID: task.ID, Seq: e.Seq, TaskEvent: taskEventKey(task.ID, e.ID),
		Kind: string(e.Kind), TurnID: e.Turn, Received: e.Received, Commit: commit,
	}
	if e.Client != nil {
		row.ClientKey, row.ClientRequest = e.Client.Key, e.Client.Request
	}
	if err := db.Insert(ctx, row); err != nil {
		return err
	}
	if task.PullID != 0 {
		if err := projectPullRows(ctx, task, e); err != nil {
			return err
		}
	}
	if task.FixCommentID != 0 {
		if err := projectFixRow(ctx, task, e); err != nil {
			return err
		}
	}
	switch e.Kind {
	case agent.KindTaskCreated:
		var d agent.TaskCreated
		_ = json.Unmarshal(e.Data, &d)
		if err := linkMessageAttachments(ctx, repo, task, e, d.Attachments); err != nil {
			return err
		}
		for _, l := range d.Issues {
			if err := linkIssue(ctx, repo, task, e, l); err != nil {
				return err
			}
		}
	case agent.KindIssueLinked:
		var d agent.IssueLink
		_ = json.Unmarshal(e.Data, &d)
		if err := linkIssue(ctx, repo, task, e, d); err != nil {
			return err
		}
	case agent.KindIssueCreated:
		var d agent.IssueCreated
		_ = json.Unmarshal(e.Data, &d)
		if err := projectIssueCreated(ctx, repo, task, e, d); err != nil {
			return err
		}
	case agent.KindIssueUnlinked:
		var d agent.IssueUnlinked
		_ = json.Unmarshal(e.Data, &d)
		if err := anorak_model.DeleteAgentIssueLink(ctx, task.ID, d.IssueID); err != nil {
			return err
		}
	case agent.KindMessageUser:
		var d agent.MessageUser
		_ = json.Unmarshal(e.Data, &d)
		if err := linkMessageAttachments(ctx, repo, task, e, d.Attachments); err != nil {
			return err
		}
		if d.Queued != "" {
			return anorak_model.ClearQueuedMessage(ctx, task.ID, d.Queued)
		}
	case agent.KindTurnStarted:
		var d agent.TurnStarted
		_ = json.Unmarshal(e.Data, &d)
		if err := anorak_model.EndAgentTurn(ctx, task.ID, e.Time.Unix()); err != nil { // one left open by an event this projection doesn't know
			return err
		}
		if err := db.Insert(ctx, &anorak_model.AgentTurn{OwnerID: repo.OwnerID, RepoID: repo.ID, TaskID: task.ID, TurnID: e.Turn, Mode: d.Mode, Identity: d.Identity, Review: d.Review, Fix: d.Fix, Node: d.Node, Seq: e.Seq, StartedUnix: e.Time.Unix()}); err != nil {
			return err
		}
	case agent.KindApprovalRequested:
		if err := anorak_model.WaitAgentTurn(ctx, task.ID, e.Time.Unix()); err != nil {
			return err
		}
	case agent.KindApprovalAnswered, agent.KindApprovalVoided:
		if err := anorak_model.AnsweredAgentTurn(ctx, task.ID, e.Time.Unix()); err != nil {
			return err
		}
	case agent.KindCheckpoint:
		var d agent.Checkpoint
		_ = json.Unmarshal(e.Data, &d)
		if _, err := db.GetEngine(ctx).Table(new(anorak_model.AgentTurn)).Where("task_id = ? AND turn_id = ?", task.ID, e.Turn).Update(map[string]any{"checkpoint": d.SHA}); err != nil {
			return err
		}
	case agent.KindReviewCompleted:
		var d agent.ReviewCompleted
		_ = json.Unmarshal(e.Data, &d)
		if _, err := db.GetEngine(ctx).Where("task_id = ? AND turn_id = ?", task.ID, e.Turn).Cols("answer").Update(&anorak_model.AgentTurn{Answer: &d}); err != nil {
			return err
		}
	case agent.KindNodeCompleted:
		var d agent.NodeCompleted
		_ = json.Unmarshal(e.Data, &d)
		if _, err := db.GetEngine(ctx).Where("task_id = ? AND turn_id = ?", task.ID, e.Turn).Cols("outputs").Update(&anorak_model.AgentTurn{Outputs: d.Outputs}); err != nil {
			return err
		}
	case agent.KindTaskRenamed:
		if err := finishTitleJob(ctx, task.ID); err != nil {
			return err
		}
	case agent.KindTurnCompleted:
		var d agent.TurnCompleted
		_ = json.Unmarshal(e.Data, &d)
		if err := recordTurnUsage(ctx, task, e.Turn, e.Time, &d); err != nil {
			return err
		}
		if d.Publish != nil && task.PublishAttempt != "" { // only a Before each push task's answer counts
			if _, err := db.GetEngine(ctx).Where("task_id = ? AND turn_id = ?", task.ID, e.Turn).Cols("publish").Update(&anorak_model.AgentTurn{Publish: d.Publish}); err != nil {
				return err
			}
		}
		if d.HeldTitle != "" {
			if err := keepHeldTitle(ctx, task.ID, d.HeldTitle); err != nil {
				return err
			}
		}
		if d.PlanRevision != "" && len(d.Steps) > 0 { // set_steps came after the revision went out
			if _, err := db.GetEngine(ctx).Where("task_id = ? AND revision_id = ?", task.ID, d.PlanRevision).Cols("steps").
				Update(&anorak_model.AgentPlanRevision{Steps: d.Steps}); err != nil {
				return err
			}
		}
		if d.PlanRevision == "" && len(d.Steps) > 0 && restoreLeases { // a build turn's steps make the epic as it ends
			turn, has, err := anorak_model.GetAgentTurn(ctx, e.Turn)
			if err != nil {
				return err
			}
			if has && turn.Mode == agent.PhaseBuild && turn.Fix == nil {
				if err := reserveEpic(ctx, repo, task, agent.EpicFromTurn, "", d.Steps); err != nil {
					return err
				}
			}
		}
	case agent.KindPlanApproved:
		var d agent.PlanApproved
		_ = json.Unmarshal(e.Data, &d)
		if restoreLeases { // approving is the go-ahead for the approved revision's epic
			rev, has, err := db.Get[anorak_model.AgentPlanRevision](ctx, builder.Eq{"task_id": task.ID, "revision_id": d.RevisionID})
			if err != nil {
				return err
			}
			if has {
				if err := reserveEpic(ctx, repo, task, agent.EpicFromPlan, d.RevisionID, rev.Steps); err != nil {
					return err
				}
			}
		}
	case agent.KindEpicCreated:
		var d agent.EpicCreated
		_ = json.Unmarshal(e.Data, &d)
		if err := projectEpicCreated(ctx, repo, task, d); err != nil {
			return err
		}
	case agent.KindEpicUnmade:
		var d agent.EpicUnmade
		_ = json.Unmarshal(e.Data, &d)
		if err := projectEpicUnmade(ctx, task, d); err != nil {
			return err
		}
	case agent.KindReviewDisputed:
		if _, err := db.GetEngine(ctx).Table(new(anorak_model.AgentTurn)).Where("task_id = ? AND turn_id = ?", task.ID, e.Turn).Incr("disputes").Update(map[string]any{}); err != nil {
			return err
		}
	case agent.KindPlanRevised:
		var d agent.PlanRevised
		_ = json.Unmarshal(e.Data, &d)
		if err := db.Insert(ctx, &anorak_model.AgentPlanRevision{
			OwnerID: repo.OwnerID, RepoID: repo.ID, TaskID: task.ID, Number: d.Number, RevisionID: d.RevisionID,
			BasedOn: d.BasedOn, AuthorID: e.Actor.UserID, Text: d.Text, Steps: d.Steps, Seq: e.Seq,
		}); err != nil {
			return err
		}
	case agent.KindAttemptStarted:
		var d agent.AttemptStarted
		_ = json.Unmarshal(e.Data, &d)
		if err := db.Insert(ctx, &anorak_model.AgentAttempt{
			OwnerID: repo.OwnerID, RepoID: repo.ID, TaskID: task.ID, TurnID: e.Turn, AttemptID: e.Attempt,
			RunnerID: d.RunnerID, ConnectionID: d.ConnectionID, Gen: d.Gen, BaseSHA: d.BaseSHA, Seq: e.Seq, Repos: d.Repos,
		}); err != nil {
			return err
		}
		state := anorak_model.LeaseActive
		if !restoreLeases {
			state = anorak_model.LeaseEnded
		}
		lease := &anorak_model.AgentLease{
			OwnerID: repo.OwnerID, RepoID: repo.ID, TaskID: task.ID, AttemptID: e.Attempt, Gen: d.Gen, RunnerID: d.RunnerID,
			State: state, ExpiresAt: d.ExpiresAt.UnixMilli(),
		}
		n, err := db.GetEngine(ctx).Where("task_id = ?", task.ID).AllCols().Update(lease)
		if err != nil {
			return err
		}
		if n == 0 {
			if err := db.Insert(ctx, lease); err != nil {
				return err
			}
		}
	}
	if err := projectRepoRows(ctx, task, e); err != nil {
		return err
	}
	if err := projectSubAgents(ctx, repo, task, e); err != nil {
		return err
	}
	if err := projectAppRows(ctx, task, e, restoreLeases); err != nil {
		return err
	}
	if trigger, changes, _ := agent.TriggerOf(e); changes && trigger.EndsLease() {
		if _, err := db.GetEngine(ctx).Table(new(anorak_model.AgentLease)).Where("task_id = ?", task.ID).
			Update(map[string]any{"state": anorak_model.LeaseEnded}); err != nil {
			return err
		}
		if trigger != agent.TriggerLeaseLost { // a lease lost short of the last try queues the same turn again
			if err := anorak_model.EndAgentTurn(ctx, task.ID, e.Time.Unix()); err != nil {
				return err
			}
		}
	}
	if e.Kind == agent.KindTaskStopped {
		var d agent.TaskStopped
		_ = json.Unmarshal(e.Data, &d)
		if _, err := db.GetEngine(ctx).Table(new(anorak_model.AgentTask)).Where("id = ? AND pending_stop = ?", task.ID, d.Reason).
			Update(map[string]any{"pending_stop": ""}); err != nil {
			return err
		}
	}
	if e.Turn != "" && e.Kind != agent.KindTurnStarted {
		charges[e.Turn] += agent.ContentBytes(e.Data)
	}
	return nil
}

// taskEventKey makes an event ID unique per task.
func taskEventKey(taskID int64, eventID string) string {
	return strconv.FormatInt(taskID, 10) + "/" + eventID
}

// applyPreviewEvent moves the task's app by an x.preview.* event. As an extension kind, one it can't read changes
// nothing rather than damaging the task, and one from anyone but the server is ignored. A start names its driver, so a
// run that outlived a takeover never becomes the task's app again; the others move only the run the task shows.
func applyPreviewEvent(task *anorak_model.AgentTask, e *agent.Envelope) {
	if e.Actor.Type != agent.ActorSystem || e.Turn != "" || e.Attempt != "" {
		return
	}
	switch e.Kind {
	case agent.KindPreviewStarted:
		var d agent.PreviewStarted
		if json.Unmarshal(e.Data, &d) == nil && d.Valid() && d.Driver == task.DriverID {
			task.App = &agent.TaskApp{Run: d.Run, State: agent.AppRunning, Ports: d.Ports, Path: d.Path, Source: d.Source}
		}
	case agent.KindPreviewPorts:
		var d agent.PreviewPorts
		if json.Unmarshal(e.Data, &d) == nil && d.Valid() && task.App != nil && task.App.Run == d.Run && task.App.State == agent.AppRunning {
			app := *task.App
			app.Ports = d.Ports
			task.App = &app
		}
	case agent.KindPreviewStopped:
		var d agent.PreviewStopped
		if json.Unmarshal(e.Data, &d) == nil && d.Valid() && task.App != nil && task.App.Run == d.Run {
			app := *task.App
			app.State, app.Reason, app.Ended = agent.AppStopped, d.Reason, e.Time.Unix()
			if d.Reason == agent.AppStopExited {
				app.State, app.Reason = agent.AppExited, ""
			}
			task.App = &app
		}
	case agent.KindPreviewCrashed:
		var d agent.PreviewCrashed
		if json.Unmarshal(e.Data, &d) == nil && d.Valid() && task.App != nil && task.App.Run == d.Run {
			app := *task.App
			app.State, app.Status, app.Ended = agent.AppCrashed, d.Status, e.Time.Unix()
			task.App = &app
		}
	}
}

// projectAppRows keeps what the task's events say of its apps outside the projection: start_app's cards, made grants
// once the driver answers Always for this task; and on a takeover (it ran as the old driver) and once the task closes the
// app stops and the grants go. live is a projection of new events, not a rebuild.
func projectAppRows(ctx context.Context, task *anorak_model.AgentTask, e *agent.Envelope, live bool) error {
	switch e.Kind {
	case agent.KindApprovalRequested:
		var d agent.ApprovalRequested
		// the write path checked the server's seal of the card's words and pin
		if json.Unmarshal(e.Data, &d) == nil && strings.TrimPrefix(d.Tool, "mcp__anorak__") == agent.ToolStartApp && d.Seal != "" && agent.ValidPermissionPin(d.Pin) && d.Permission == nil {
			return anorak_model.AddAgentAppCard(ctx, task.ID, d.RequestID, d.Pin)
		}
	case agent.KindApprovalAnswered:
		var d agent.ApprovalAnswered
		if json.Unmarshal(e.Data, &d) == nil && d.Decision == agent.AllowTask && e.Actor.Type == agent.ActorUser && e.Actor.UserID == task.DriverID {
			return anorak_model.GrantAgentAppCard(ctx, task.ID, d.RequestID, e.Actor.UserID)
		}
	case agent.KindTaskTakeover:
		if err := anorak_model.ClearQueuedMessage(ctx, task.ID, ""); err != nil { // it was the old driver's
			return err
		}
		if !live { // app runs are operational state: a rebuild from the journal leaves them as they are
			return anorak_model.DeleteAgentAppGrants(ctx, task.ID)
		}
		if err := anorak_model.StopAgentAppsOfTask(ctx, task.ID, agent.AppStopTakeover); err != nil {
			return err
		}
		return anorak_model.DeleteAgentAppGrants(ctx, task.ID)
	case agent.KindTaskClosed:
		if live {
			var d agent.TaskClosed
			reason := agent.AppStopCompleted
			if json.Unmarshal(e.Data, &d) == nil && d.Reason == agent.CloseArchived {
				reason = agent.AppStopArchived
			}
			if err := anorak_model.StopAgentAppsOfTask(ctx, task.ID, reason); err != nil {
				return err
			}
		}
		return anorak_model.DeleteAgentAppGrants(ctx, task.ID)
	}
	return nil
}

// sameFilesNoBranch damages an event that names a branch for a same-files chat, which never has one.
func sameFilesNoBranch(task *anorak_model.AgentTask, e *agent.Envelope, branch, sha string) error {
	if task.WorkspaceMode == agent.WorkspaceSameFiles && (branch != "" || sha != "") {
		return fmt.Errorf("%w: %s of a same-files chat names no branch", agent.ErrDamaged, e.Kind)
	}
	return nil
}
