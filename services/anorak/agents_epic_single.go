// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	project_model "gitea.dev/models/project"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	issue_service "gitea.dev/services/issue"

	"xorm.io/builder"
)

// Make it single and Move the board (docs/anorak/agents.md, "Make it single", "Epics"), and the cleanup of epics whose
// pieces are deleted by hand ("Cleanup").

// OpMakeSingle writes the epic.unmade of an epic its maker made, once Make it single took its pieces away.
const OpMakeSingle = "make_single"

var errStepsStarted = agentErr(http.StatusConflict, "steps_started", "a step other than the first has a task, or a step is closed: the epic can't be made single now")

// mayMakeSingle reports whether doer may make an epic single: the maker's driver with Code write, or a repo admin.
func mayMakeSingle(doer *user_model.User, perm access_model.Permission, maker *anorak_model.AgentTask) bool {
	return perm.IsAdmin() || maker != nil && maker.DriverID == doer.ID && perm.CanWrite(unit_model.TypeCode)
}

// epicMaker is the task that made the epic, nil once deleted.
func epicMaker(ctx context.Context, epic *anorak_model.AgentEpic) (*anorak_model.AgentTask, error) {
	task, has, err := anorak_model.GetAgentTask(ctx, epic.RepoID, epic.MakerIndex)
	if err != nil || !has || epic.MakerTaskID == 0 || task.ID != epic.MakerTaskID {
		task = nil
	}
	return task, err
}

// stepsStarted reports whether an epic's steps moved on: a step's issue is closed, or a step other than the first has a
// task linked.
func stepsStarted(ctx context.Context, steps []*anorak_model.AgentEpicStep) (bool, error) {
	for _, s := range steps {
		issue, err := issues_model.GetIssueByID(ctx, s.IssueID)
		if issues_model.IsErrIssueNotExist(err) {
			continue
		} else if err != nil {
			return false, err
		}
		if issue.IsClosed {
			return true, nil
		}
		if s.Number > 1 {
			if linked, err := db.Exist[anorak_model.AgentIssueLink](ctx, builder.Eq{"issue_id": s.IssueID, "pending_unlink": false}); err != nil || linked {
				return linked, err
			}
		}
	}
	return false, nil
}

// MayMakeEpicSingle reports whether the Epic section offers Make it single to doer.
func MayMakeEpicSingle(ctx context.Context, doer *user_model.User, perm access_model.Permission, epic *anorak_model.AgentEpic) (bool, error) {
	if doer == nil {
		return false, nil
	}
	maker, err := epicMaker(ctx, epic)
	if err != nil || !mayMakeSingle(doer, perm, maker) {
		return false, err
	}
	if epic.State == anorak_model.EpicUnmaking { // carries on what an earlier click began
		return true, nil
	}
	steps, err := anorak_model.EpicSteps(ctx, epic.ID)
	if err != nil {
		return false, err
	}
	started, err := stepsStarted(ctx, steps)
	return !started, err
}

// MakeEpicSingle turns an epic back into a single issue: its untouched step issues are deleted and the others closed,
// its project goes or gives back its cards, its checklist is removed, and the maker's journal records it. A retry with
// the same Idempotency-Key answers the same, also once it is done.
func MakeEpicSingle(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, issue *issues_model.Issue, key string) error {
	if doer == nil {
		return agentErr(http.StatusForbidden, "forbidden", "sign in first")
	}
	if key == "" {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "an Idempotency-Key is required")
	}
	epic, has, err := anorak_model.GetIssueEpic(ctx, issue.ID)
	if err != nil {
		return err
	}
	if !has || epic.State == anorak_model.EpicMaking {
		if epic, has, err = anorak_model.GetIssueSingleEpic(ctx, issue.ID); err != nil || !has {
			return cmpErr(err, errAgentsNotFound)
		}
	}
	if epic.RepoID != repo.ID {
		return errAgentsNotFound
	}
	var maker *anorak_model.AgentTask
	err = globallock.LockAndDo(ctx, madeIssuesLockKey(repo.ID, epic.MakerIndex), func(ctx context.Context) error {
		fresh, has, err := anorak_model.GetAgentEpic(ctx, epic.ID)
		if err != nil || !has {
			return cmpErr(err, errAgentsNotFound)
		}
		if maker, err = epicMaker(ctx, fresh); err != nil {
			return err
		}
		if fresh.State != anorak_model.EpicSingle && !mayMakeSingle(doer, perm, maker) { // also carrying on a half-done one
			return agentErr(http.StatusForbidden, "forbidden", "only the task's driver or a repository admin makes the epic single")
		}
		if fresh.State == anorak_model.EpicReady || fresh.State == anorak_model.EpicIncomplete {
			steps, err := anorak_model.EpicSteps(ctx, fresh.ID)
			if err != nil {
				return err
			}
			if started, err := stepsStarted(ctx, steps); err != nil {
				return err
			} else if started {
				return errStepsStarted
			}
			fresh.State = anorak_model.EpicUnmaking
			if err := anorak_model.UpdateAgentEpicCols(ctx, fresh, "state"); err != nil {
				return err
			}
		}
		if fresh.State != anorak_model.EpicUnmaking {
			return nil
		}
		if err := unmakeEpic(ctx, repo, fresh, doer); err != nil {
			return err
		}
		if maker == nil { // no journal to record it in: the row ends it alone
			return endSingle(ctx, fresh)
		}
		return nil
	})
	if err != nil || maker == nil {
		return err
	}
	_, err = RunAgentCommand(ctx, doer, perm, repo, epic.MakerIndex, AgentCommand{Op: OpMakeSingle, IdempotencyKey: key, IssueID: issue.ID})
	return err
}

// stepUntouched reports whether nobody but Anorak touched a step issue: no comment but Anorak's own project and checklist
// ones, no reaction, no edit, no task linked but the maker, and still open. The caller holds the issue's row.
func stepUntouched(ctx context.Context, issue *issues_model.Issue, epic *anorak_model.AgentEpic) (bool, error) {
	if issue.IsClosed || issue.ContentVersion > 0 {
		return false, nil
	}
	anorak := builder.In("type", issues_model.CommentTypeProject, issues_model.CommentTypeProjectColumn).And(builder.Eq{"poster_id": epic.EditorID}).
		Or(builder.Eq{"type": issues_model.CommentTypeIssueRef, "poster_id": epic.EditorID, "ref_issue_id": epic.IssueID}) // the checklist's mention
	others, err := db.GetEngine(ctx).Where(builder.Eq{"issue_id": issue.ID}.And(builder.Not{anorak})).Count(new(issues_model.Comment))
	if err != nil || others > 0 {
		return false, err
	}
	if reacted, err := db.Exist[issues_model.Reaction](ctx, builder.Eq{"issue_id": issue.ID}); err != nil || reacted {
		return false, err
	}
	linked, err := db.Exist[anorak_model.AgentIssueLink](ctx, builder.Eq{"issue_id": issue.ID}.And(builder.Neq{"task_id": epic.MakerTaskID}))
	return !linked, err
}

// unmakeEpic takes an epic's pieces away, recording each on its row as it goes, so a retry carries on.
func unmakeEpic(ctx context.Context, repo *repo_model.Repository, epic *anorak_model.AgentEpic, doer *user_model.User) error {
	epicIssue, err := issues_model.GetIssueByID(ctx, epic.IssueID)
	if err != nil {
		return err
	}
	steps, err := anorak_model.EpicSteps(ctx, epic.ID)
	if err != nil {
		return err
	}
	for _, s := range steps {
		if s.IssueID == 0 || slices.Contains(epic.UnmadeDeleted, s.IssueID) || slices.Contains(epic.UnmadeClosed, s.IssueID) {
			continue
		}
		issue, err := issues_model.GetIssueByID(ctx, s.IssueID)
		if issues_model.IsErrIssueNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		deleted, err := issue_service.DeleteIssueIf(ctx, doer, issue, func(ctx context.Context) (bool, error) {
			locked, has, err := lockedIssue(ctx, issue.ID)
			if err != nil || !has {
				return false, err
			}
			return stepUntouched(ctx, locked, epic)
		})
		if err != nil {
			return err
		}
		if deleted {
			epic.UnmadeDeleted = append(epic.UnmadeDeleted, s.IssueID)
		} else {
			if !issue.IsClosed {
				if _, err := issue_service.CreateIssueComment(ctx, doer, repo, issue, fmt.Sprintf("Not needed: #%d is a single issue again", epicIssue.Index), nil); err != nil {
					return err
				}
				if err := issue_service.CloseIssue(ctx, issue, doer, ""); err != nil {
					return err
				}
			}
			epic.UnmadeClosed = append(epic.UnmadeClosed, s.IssueID)
		}
		if err := anorak_model.UpdateAgentEpicCols(ctx, epic, "unmade_deleted", "unmade_closed"); err != nil {
			return err
		}
	}
	if epic.ProjectID > 0 && !epic.UnmadeProject {
		gone, err := releaseEpicBoard(ctx, epic, epic.ProjectID, append([]int64{epic.IssueID}, epic.UnmadeClosed...), doer)
		if err != nil {
			return err
		}
		epic.UnmadeProject = gone
		if err := anorak_model.UpdateAgentEpicCols(ctx, epic, "unmade_project"); err != nil {
			return err
		}
	}
	for range 3 {
		body, changed := epicMarkers.remove(epicIssue.Content)
		if !changed {
			return nil
		}
		if err := issue_service.ChangeContent(ctx, epicIssue, doer, body, epicIssue.ContentVersion); err == nil {
			return nil
		} else if !errors.Is(err, issues_model.ErrIssueAlreadyChanged) {
			return err
		}
		if epicIssue, err = issues_model.GetIssueByID(ctx, epic.IssueID); err != nil {
			return err
		}
	}
	return issues_model.ErrIssueAlreadyChanged
}

// releaseEpicBoard lets go of an epic's project: deleted when it holds nothing but the epic's issues, else the issues
// still standing come off it. It reports whether it was deleted.
func releaseEpicBoard(ctx context.Context, epic *anorak_model.AgentEpic, projectID int64, standing []int64, doer *user_model.User) (bool, error) {
	if _, err := project_model.GetProjectByID(ctx, projectID); project_model.IsErrProjectNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	steps, err := anorak_model.EpicSteps(ctx, epic.ID)
	if err != nil {
		return false, err
	}
	own := append(append([]int64{epic.IssueID}, epic.UnmadeDeleted...), epic.UnmadeClosed...)
	for _, s := range steps {
		own = append(own, s.IssueID)
	}
	others, err := db.GetEngine(ctx).Where(builder.Eq{"project_id": projectID}.And(builder.NotIn("issue_id", own))).Count(new(project_model.ProjectIssue))
	if err != nil {
		return false, err
	}
	if others == 0 {
		return true, project_model.DeleteProjectByID(ctx, projectID)
	}
	for _, id := range standing {
		issue, err := issues_model.GetIssueByID(ctx, id)
		if issues_model.IsErrIssueNotExist(err) {
			continue
		} else if err != nil {
			return false, err
		}
		ids, err := issue.ProjectIDs(ctx)
		if err != nil {
			return false, err
		}
		if slices.Contains(ids, projectID) {
			if err := issues_model.IssueAssignOrRemoveProject(ctx, issue, doer, slices.DeleteFunc(ids, func(p int64) bool { return p == projectID })); err != nil {
				return false, err
			}
		}
	}
	return false, nil
}

// endSingle marks an epic made single on its row, freeing its maker's key, and drops its steps.
func endSingle(ctx context.Context, epic *anorak_model.AgentEpic) error {
	if _, err := db.GetEngine(ctx).Where("epic_id = ?", epic.ID).Delete(new(anorak_model.AgentEpicStep)); err != nil {
		return err
	}
	epic.State, epic.MakerKey = anorak_model.EpicSingle, fmt.Sprintf("single:%d", epic.ID)
	epic.ProjectID, epic.ColTodo, epic.ColDoing, epic.ColDone = 0, 0, 0, 0
	return anorak_model.UpdateAgentEpicCols(ctx, epic, "state", "maker_key", "project_id", "col_todo", "col_doing", "col_done")
}

// projectEpicUnmade ends the maker's epic as single.
func projectEpicUnmade(ctx context.Context, task *anorak_model.AgentTask, d agent.EpicUnmade) error {
	epic, has, err := anorak_model.GetTaskEpic(ctx, task.ID)
	if err != nil || !has || epic.IssueID != d.Epic {
		return err
	}
	return endSingle(ctx, epic)
}

// planMakeSingle is the maker's events for Make it single, once its pieces are taken away: step 1 unlinked, the epic
// linked with closes on again, then epic.unmade.
func planMakeSingle(ctx context.Context, doer *user_model.User, perm access_model.Permission, task *anorak_model.AgentTask, issueID int64, ev func(agent.Kind, any) agent.Envelope, noop func() []agent.Envelope) ([]agent.Envelope, error) {
	epic, has, err := anorak_model.GetTaskEpic(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	if !has || epic.IssueID != issueID || epic.State != anorak_model.EpicUnmaking {
		return noop(), nil
	}
	if !mayMakeSingle(doer, perm, task) {
		return nil, agentErr(http.StatusForbidden, "forbidden", "only the task's driver or a repository admin makes the epic single")
	}
	steps, err := anorak_model.EpicSteps(ctx, epic.ID)
	if err != nil {
		return nil, err
	}
	var events []agent.Envelope
	for _, s := range steps {
		if s.Number == 1 && s.IssueID != 0 { // also when its deletion's notice took the link row: the journal still has it
			events = append(events, ev(agent.KindIssueUnlinked, agent.IssueUnlinked{IssueID: s.IssueID}))
		}
	}
	events = append(events, ev(agent.KindIssueLinked, agent.IssueLink{IssueID: epic.IssueID, Closes: true}))
	return append(events, ev(agent.KindEpicUnmade, agent.EpicUnmade{
		Epic: epic.IssueID, Deleted: nonNilIDs(epic.UnmadeDeleted), Closed: nonNilIDs(epic.UnmadeClosed), ProjectDeleted: epic.UnmadeProject,
	})), nil
}

func nonNilIDs(ids []int64) []int64 {
	if ids == nil {
		return []int64{}
	}
	return ids
}

// MayMoveEpicBoard reports whether doer may move an epic's board to the repo's owner: it isn't the owner's yet, and they
// may make a project there and read the epic's issues.
func MayMoveEpicBoard(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, epic *anorak_model.AgentEpic) (bool, error) {
	if doer == nil || epic.ProjectNote != anorak_model.EpicBoardRepo && epic.ProjectNote != anorak_model.EpicBoardNone || !perm.CanRead(unit_model.TypeIssues) {
		return false, nil
	}
	if err := repo.LoadOwner(ctx); err != nil {
		return false, err
	}
	return mayMakeOwnerProject(ctx, repo.Owner, doer)
}

// MoveEpicBoard makes the epic's board the owner's, as doer: a project of the owner with the same columns and cards,
// recorded on the epic's row; the repo's board goes when it holds nothing else. Moving a board that is the owner's
// already changes nothing.
func MoveEpicBoard(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, issue *issues_model.Issue) error {
	epic, has, err := anorak_model.GetIssueEpic(ctx, issue.ID)
	if err != nil {
		return err
	}
	if !has || !epicShown(epic) || epic.RepoID != repo.ID {
		return errAgentsNotFound
	}
	err = globallock.LockAndDo(ctx, madeIssuesLockKey(repo.ID, epic.MakerIndex), func(ctx context.Context) error {
		epic, has, err := anorak_model.GetAgentEpic(ctx, epic.ID)
		if err != nil || !has {
			return cmpErr(err, errAgentsNotFound)
		}
		if epic.ProjectNote == "" && epic.ProjectID > 0 {
			return nil
		}
		if ok, err := MayMoveEpicBoard(ctx, doer, perm, repo, epic); err != nil {
			return err
		} else if !ok {
			return agentErr(http.StatusForbidden, "forbidden", "you can't make projects for %s", repo.OwnerName)
		}
		cards, err := epicCards(ctx, epic)
		if err != nil {
			return err
		}
		oldProject := epic.ProjectID
		if err := repo.LoadOwner(ctx); err != nil {
			return err
		}
		p, err := epicProject(ctx, issue, doer)
		if err != nil {
			return err
		}
		p.OwnerID, p.Type = repo.OwnerID, project_model.TypeIndividual
		if repo.Owner.IsOrganization() {
			p.Type = project_model.TypeOrganization
		}
		epic.ProjectNote = ""
		if err := createEpicBoard(ctx, epic, p, doer, cards); err != nil {
			return err
		}
		if oldProject > 0 {
			_, err := releaseEpicBoard(ctx, epic, oldProject, cardIssues(cards), doer)
			return err
		}
		return nil
	})
	if err == nil {
		publishEpicHints(ctx, epic)
	}
	return err
}

// epicCard is an issue of an epic and the column it goes in: 0 To do, 1 In progress, 2 Done.
type epicCard struct {
	issue  *issues_model.Issue
	column int
}

func cardIssues(cards []epicCard) []int64 {
	ids := make([]int64, len(cards))
	for i, c := range cards {
		ids[i] = c.issue.ID
	}
	return ids
}

// epicCards are the epic's issues with their columns: as its board has them, else as each step's state says.
func epicCards(ctx context.Context, epic *anorak_model.AgentEpic) ([]epicCard, error) {
	epicIssue, err := issues_model.GetIssueByID(ctx, epic.IssueID)
	if err != nil {
		return nil, err
	}
	steps, err := anorak_model.EpicSteps(ctx, epic.ID)
	if err != nil {
		return nil, err
	}
	issues := []*issues_model.Issue{epicIssue}
	for _, s := range steps {
		issue, err := issues_model.GetIssueByID(ctx, s.IssueID)
		if issues_model.IsErrIssueNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		issues = append(issues, issue)
	}
	cols := map[int64]int{epic.ColTodo: 0, epic.ColDoing: 1, epic.ColDone: 2}
	cards := make([]epicCard, 0, len(issues))
	for i, issue := range issues {
		column := 1 // the epic, as when made
		if i > 0 {
			state, err := StepState(ctx, issue)
			if err != nil {
				return nil, err
			}
			column = map[string]int{StepTodo: 0, StepDoing: 1, StepDone: 2}[state]
		}
		if epic.ProjectID > 0 {
			var pi project_model.ProjectIssue
			if has, err := db.GetEngine(ctx).Where(builder.Eq{"project_id": epic.ProjectID, "issue_id": issue.ID}).Get(&pi); err != nil {
				return nil, err
			} else if c, ok := cols[pi.ProjectColumnID]; has && ok && pi.ProjectColumnID != 0 {
				column = c
			}
		}
		cards = append(cards, epicCard{issue, column})
	}
	return cards, nil
}

// syncEpicBoards forgets projects and columns deleted by hand, for every epic, so the epic carries on with its
// checklist and its section says the board was deleted.
func syncEpicBoards(ctx context.Context) {
	epics, err := anorak_model.EpicsWithProject(ctx)
	if err != nil {
		log.Error("%s epics with a board: %v", logPrefix, err)
		return
	}
	for _, e := range epics {
		if err := forgetDeletedBoard(ctx, e); err != nil {
			log.Error("%s board of epic %d: %v", logPrefix, e.ID, err)
		}
	}
}

func forgetDeletedBoard(ctx context.Context, e *anorak_model.AgentEpic) error {
	if _, err := project_model.GetProjectByID(ctx, e.ProjectID); project_model.IsErrProjectNotExist(err) {
		e.ProjectID, e.ColTodo, e.ColDoing, e.ColDone, e.ProjectNote = 0, 0, 0, 0, anorak_model.EpicBoardDeleted
		if err := anorak_model.UpdateAgentEpicCols(ctx, e, "project_id", "col_todo", "col_doing", "col_done", "project_note"); err != nil {
			return err
		}
		publishEpicHints(ctx, e)
		return nil
	} else if err != nil {
		return err
	}
	changed := false
	for _, col := range []*int64{&e.ColTodo, &e.ColDoing, &e.ColDone} {
		if *col == 0 {
			continue
		}
		if has, err := db.Exist[project_model.Column](ctx, builder.Eq{"id": *col, "project_id": e.ProjectID}); err != nil {
			return err
		} else if !has {
			*col, changed = 0, true
		}
	}
	if !changed {
		return nil
	}
	return anorak_model.UpdateAgentEpicCols(ctx, e, "col_todo", "col_doing", "col_done")
}

// forgetDeletedEpicIssue drops what an issue deleted by hand was to an epic: an epic's rows, or a step's row, after
// which the checklist is written without it.
func forgetDeletedEpicIssue(ctx context.Context, issueID int64) error {
	if epic, has, err := anorak_model.GetIssueEpic(ctx, issueID); err != nil {
		return err
	} else if has && epic.State != anorak_model.EpicUnmaking {
		return anorak_model.DeleteAgentEpic(ctx, epic.ID)
	}
	step, has, err := anorak_model.GetIssueEpicStep(ctx, issueID)
	if err != nil || !has {
		return err
	}
	if epic, has, err := anorak_model.GetAgentEpic(ctx, step.EpicID); err != nil || has && epic.State == anorak_model.EpicUnmaking {
		return err // its epic.unmade names the step, and its projection drops the rows
	}
	if _, err := db.GetEngine(ctx).ID(step.ID).Delete(new(anorak_model.AgentEpicStep)); err != nil {
		return err
	}
	return bumpEpicCards(ctx, []int64{step.EpicID}, true) // the worker writes the checklist, and closes the epic if it was the last open step
}
