// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	project_model "gitea.dev/models/project"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/log"
	"gitea.dev/modules/queue"
	issue_service "gitea.dev/services/issue"

	"xorm.io/builder"
)

// epicCardsQueue runs the card moves outside every lock, as closing an epic sends Gitea's notices, whose handlers may
// take a repo's agent lock.
var epicCardsQueue *queue.WorkerPoolQueue[int64]

const epicAllDone = "All steps done"

func initEpicCards(ctx context.Context) error {
	epicCardsQueue = queue.CreateUniqueQueue(ctx, "anorak_epic_cards", func(ids ...int64) []int64 {
		for _, id := range ids {
			if err := syncEpicCards(ctx, id); err != nil {
				log.Warn("%s cards of epic %d: %v", logPrefix, id, err) // reconciliation retries it
			}
		}
		return nil
	})
	if epicCardsQueue == nil {
		return errors.New("unable to create the anorak_epic_cards queue")
	}
	go graceful.GetManager().RunWithCancel(epicCardsQueue)
	return nil
}

// pushEpicCards asks the worker to move the epics' cards. Only a hint: their bumped cards_seq brings reconciliation.
func pushEpicCards(ids ...int64) {
	if epicCardsQueue == nil {
		return
	}
	for _, id := range ids {
		if err := epicCardsQueue.Push(id); err != nil && !errors.Is(err, queue.ErrAlreadyInQueue) {
			log.Warn("%s push cards of epic %d: %v", logPrefix, id, err)
		}
	}
}

// bumpEpicCards marks the epics' cards (and with checklist their checklists) due and pushes them; notices only do this.
func bumpEpicCards(ctx context.Context, ids []int64, checklist bool) error {
	if err := anorak_model.BumpEpicCards(ctx, ids, checklist); err != nil {
		return err
	}
	pushEpicCards(ids...)
	return nil
}

// noteStepStatus follows a step issue closed or reopened: its card and its checklist line.
func noteStepStatus(ctx context.Context, issue *issues_model.Issue) error {
	if epic, has, err := anorak_model.GetIssueEpic(ctx, issue.ID); err != nil {
		return err
	} else if has && epic.PilotID > 0 { // the epic closed by hand
		pushEpicPilot(epic.ID)
	}
	step, has, err := anorak_model.GetIssueEpicStep(ctx, issue.ID)
	if err != nil || !has {
		return err
	}
	pushEpicPilot(step.EpicID)
	return bumpEpicCards(ctx, []int64{step.EpicID}, true)
}

// stepWorking reports whether a task in this status works on its step.
func stepWorking(s agent.Status) bool { return slices.Contains(stepWorkingStatuses, s) }

// stepCardColumn maps a step's state to the epic's column for it.
func stepCardColumn(epic *anorak_model.AgentEpic, state string) int64 {
	switch state {
	case StepDone:
		return epic.ColDone
	case StepDoing:
		return epic.ColDoing
	}
	return epic.ColTodo
}

// placeCard puts an issue on the epic's project into a column, appended as Gitea's own move does but without its
// timeline comment, as the system moves it. A card a person took off the board stays off.
func placeCard(ctx context.Context, projectID, columnID, issueID int64) error {
	if columnID == 0 {
		return nil
	}
	var pi project_model.ProjectIssue
	if has, err := db.GetEngine(ctx).Where(builder.Eq{"project_id": projectID, "issue_id": issueID}).Get(&pi); err != nil || !has {
		return err
	}
	column, err := project_model.GetColumn(ctx, columnID)
	if project_model.IsErrProjectColumnNotExist(err) || err == nil && column.ProjectID != projectID {
		return nil
	} else if err != nil {
		return err
	}
	if pi.ProjectColumnID == columnID || pi.ProjectColumnID == 0 && column.Default {
		return nil
	}
	sorting, err := project_model.GetColumnIssueNextSorting(ctx, column)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, "UPDATE `project_issue` SET project_board_id = ?, sorting = ? WHERE issue_id = ? AND project_id = ?", columnID, sorting, issueID, projectID)
	return err
}

// syncEpicCards moves each step's card to the column its state gives, when the state changed since it was last placed,
// closes the epic and its project once every step is closed, and writes the checklist when due.
func syncEpicCards(ctx context.Context, epicID int64) error {
	return globallock.LockAndDo(ctx, fmt.Sprintf("anorak_epic_cards_%d", epicID), func(ctx context.Context) error {
		epic, has, err := anorak_model.GetAgentEpic(ctx, epicID)
		if err != nil || !has || !epicShown(epic) {
			return err
		}
		seq := epic.CardsSeq
		if epic.ProjectID > 0 {
			if err := forgetDeletedBoard(ctx, epic); err != nil {
				return err
			}
		}
		steps, err := anorak_model.EpicSteps(ctx, epic.ID)
		if err != nil {
			return err
		}
		made, closed, moved := 0, 0, false
		for _, s := range steps {
			if s.IssueID == 0 {
				continue
			}
			issue, err := issues_model.GetIssueByID(ctx, s.IssueID)
			if issues_model.IsErrIssueNotExist(err) {
				continue
			} else if err != nil {
				return err
			}
			state, err := StepState(ctx, issue)
			if err != nil {
				return err
			}
			made++
			if state == StepDone {
				closed++
			}
			if state == s.CardState {
				continue // where it is, or where a person put it
			}
			if epic.ProjectID > 0 {
				if err := placeCard(ctx, epic.ProjectID, stepCardColumn(epic, state), issue.ID); err != nil {
					return err
				}
			}
			s.CardState, moved = state, true
			if _, err := db.GetEngine(ctx).ID(s.ID).Cols("card_state").Update(s); err != nil {
				return err
			}
		}
		allDone, closedBefore := made > 0 && closed == made && epic.State == anorak_model.EpicReady, epic.StepsClosed
		if allDone && !epic.StepsClosed {
			if err := closeDoneEpic(ctx, epic); err != nil {
				return err
			}
		}
		if allDone != epic.StepsClosed {
			epic.StepsClosed = allDone
			if err := anorak_model.UpdateAgentEpicCols(ctx, epic, "steps_closed"); err != nil {
				return err
			}
		}
		if err := syncEpicChecklist(ctx, epic.ID); err != nil {
			log.Warn("%s checklist of epic %d: %v", logPrefix, epic.ID, err) // StepsFailed keeps it due
		}
		if _, err = db.GetEngine(ctx).ID(epic.ID).Where("cards_done = ?", epic.CardsDone).Cols("cards_done").NoAutoTime().
			Update(&anorak_model.AgentEpic{CardsDone: seq}); err != nil {
			return err
		}
		if moved || seq != epic.CardsDone || allDone != closedBefore { // a notice came, or a pass mended something
			publishEpicHints(ctx, epic)
		}
		return nil
	})
}

// closeDoneEpic closes the epic as its editor with "All steps done", its project with it, and moves its own card to
// Done. Each piece is skipped once done, so a retry carries on; an editor who can no longer edit the epic, or open
// dependencies, leave the epic and its board open.
func closeDoneEpic(ctx context.Context, epic *anorak_model.AgentEpic) error {
	issue, err := issues_model.GetIssueByID(ctx, epic.IssueID)
	if err != nil {
		return err
	}
	if err := issue.LoadRepo(ctx); err != nil {
		return err
	}
	if !issue.IsClosed { // an epic left open keeps its board open too
		editor, err := epicEditor(ctx, epic, issue)
		if err != nil {
			log.Info("%s epic %s#%d stays open: %v", logPrefix, issue.Repo.FullName(), issue.Index, err)
			return nil
		}
		if said, err := saidAllDone(ctx, issue.ID, editor.ID); err != nil {
			return err
		} else if !said { // a retry after a failed close says it once
			if _, err := issue_service.CreateIssueComment(ctx, editor, issue.Repo, issue, epicAllDone, nil); err != nil {
				return err
			}
		}
		if err := issue_service.CloseIssue(ctx, issue, editor, ""); issues_model.IsErrDependenciesLeft(err) {
			log.Info("%s epic %s#%d stays open: it has open dependencies", logPrefix, issue.Repo.FullName(), issue.Index)
			return nil
		} else if err != nil {
			return err
		}
	}
	if epic.ProjectID == 0 {
		return nil
	}
	p, err := project_model.GetProjectByID(ctx, epic.ProjectID)
	if project_model.IsErrProjectNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	if !p.IsClosed {
		if err := project_model.ChangeProjectStatus(ctx, p, true); err != nil {
			return err
		}
	}
	return placeCard(ctx, epic.ProjectID, epic.ColDone, epic.IssueID)
}

// saidAllDone reports whether the editor said "All steps done" on the epic since it was last reopened.
func saidAllDone(ctx context.Context, issueID, editorID int64) (bool, error) {
	var reopened issues_model.Comment
	if _, err := db.GetEngine(ctx).Where(builder.Eq{"issue_id": issueID, "type": issues_model.CommentTypeReopen}).OrderBy("id DESC").Get(&reopened); err != nil {
		return false, err
	}
	return db.Exist[issues_model.Comment](ctx, builder.Eq{"issue_id": issueID, "type": issues_model.CommentTypeComment, "poster_id": editorID, "content": epicAllDone}.
		And(builder.Gt{"id": reopened.ID}))
}

// epicEditor is the epic's editor while they may still edit its issue: active, allowed to sign in, its poster or with
// Issues write, in a repo that isn't archived.
func epicEditor(ctx context.Context, epic *anorak_model.AgentEpic, issue *issues_model.Issue) (*user_model.User, error) {
	editor, err := user_model.GetUserByID(ctx, epic.EditorID)
	if err != nil {
		return nil, err
	}
	if issue.Repo.IsArchived {
		return nil, fmt.Errorf("%s is archived", issue.Repo.FullName())
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, issue.Repo, editor)
	if err != nil {
		return nil, err
	}
	if !editor.IsActive || editor.ProhibitLogin || issue.PosterID != editor.ID && !perm.CanWriteIssuesOrPulls(false) {
		return nil, fmt.Errorf("%s can't edit epic %s#%d", editor.Name, issue.Repo.FullName(), issue.Index)
	}
	return editor, nil
}

// syncDueEpicCards catches up every epic whose cards may be behind, for a lost push or a missed notice.
func syncDueEpicCards(ctx context.Context) {
	epics, err := anorak_model.EpicsWithCardsDue(ctx)
	if err != nil {
		log.Error("%s epics with cards due: %v", logPrefix, err)
		return
	}
	for _, e := range epics {
		if err := syncEpicCards(ctx, e.ID); err != nil {
			log.Warn("%s cards of epic %d: %v", logPrefix, e.ID, err)
		}
	}
}
