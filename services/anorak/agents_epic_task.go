// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"

	"xorm.io/builder"
)

// taskStepEpic is the epic of a step task's step: that of its first link with closes on to a step of a made epic whose
// issue exists, with the step's number; nil when the task has none.
func taskStepEpic(ctx context.Context, task *anorak_model.AgentTask) (*anorak_model.AgentEpic, *issues_model.Issue, int, error) {
	links, err := taskIssueLinks(ctx, task)
	if err != nil {
		return nil, nil, 0, err
	}
	for _, l := range links {
		if !l.Closes {
			continue
		}
		step, has, err := anorak_model.GetIssueEpicStep(ctx, l.Issue.ID)
		if err != nil {
			return nil, nil, 0, err
		} else if !has {
			continue
		}
		epic, has, err := anorak_model.GetAgentEpic(ctx, step.EpicID)
		if err != nil {
			return nil, nil, 0, err
		} else if !has || !epicShown(epic) {
			continue
		}
		epicIssue, err := issues_model.GetIssueByID(ctx, epic.IssueID)
		if issues_model.IsErrIssueNotExist(err) {
			continue
		} else if err != nil {
			return nil, nil, 0, err
		}
		epicIssue.Repo = l.Issue.Repo // the steps' repo
		return epic, epicIssue, step.Number, nil
	}
	return nil, nil, 0, nil
}

// taskCardEpic is the epic the task page's card shows: the step task's, else the one the task made, also while step 1
// is missing or Make it single is half done, at step 0.
func taskCardEpic(ctx context.Context, task *anorak_model.AgentTask) (*anorak_model.AgentEpic, *issues_model.Issue, int, error) {
	epic, epicIssue, step, err := taskStepEpic(ctx, task)
	if err != nil || epic != nil {
		return epic, epicIssue, step, err
	}
	epic, has, err := anorak_model.GetTaskEpic(ctx, task.ID)
	if err != nil || !has || !epicShown(epic) && epic.State != anorak_model.EpicUnmaking {
		return nil, nil, 0, err
	}
	epicIssue, err = issues_model.GetIssueByID(ctx, epic.IssueID)
	if issues_model.IsErrIssueNotExist(err) {
		return nil, nil, 0, nil
	} else if err != nil {
		return nil, nil, 0, err
	}
	return epic, epicIssue, 0, epicIssue.LoadRepo(ctx)
}

// TaskEpicView is the task page's epic card: the epic as the Epic section shows it, the task's step (0 for the epic's
// maker when it has none) and what the viewer may do there.
type TaskEpicView struct {
	*EpicView
	Step                               int
	MayPilotOn, MayPilotOff, MaySingle bool
}

// TaskEpic is the task's epic card for viewer, nil when the task has none or the viewer doesn't read the epic's issue
// (Who sees a link: reading the task is the page's own check).
func TaskEpic(ctx context.Context, viewer *user_model.User, task *anorak_model.AgentTask) (*TaskEpicView, error) {
	epicIssue, perm, step, err := taskEpicIssue(ctx, viewer, task)
	if err != nil || epicIssue == nil {
		return nil, err
	}
	v, err := IssueEpic(ctx, viewer, epicIssue)
	if err != nil || v == nil {
		return nil, err
	}
	out := &TaskEpicView{EpicView: v, Step: step}
	if viewer == nil {
		return out, nil
	}
	if out.MayPilotOn, err = MayPilotOn(ctx, viewer, epicIssue.Repo, v); err != nil {
		return nil, err
	}
	if out.MayPilotOff, err = MayPilotOff(ctx, viewer, perm, epicIssue.Repo, v.Epic); err != nil {
		return nil, err
	}
	out.MaySingle, err = MayMakeEpicSingle(ctx, viewer, perm, v.Epic)
	return out, err
}

// taskEpicIssue is the issue of the task's card epic with viewer's permission on its repo, nil when there is none or
// viewer doesn't read it.
func taskEpicIssue(ctx context.Context, viewer *user_model.User, task *anorak_model.AgentTask) (*issues_model.Issue, access_model.Permission, int, error) {
	var perm access_model.Permission
	epic, epicIssue, step, err := taskCardEpic(ctx, task)
	if err != nil || epic == nil {
		return nil, perm, 0, err
	}
	if perm, err = access_model.GetDoerRepoPermission(ctx, epicIssue.Repo, viewer); err != nil || !perm.CanRead(unit_model.TypeIssues) {
		return nil, perm, 0, err
	}
	return epicIssue, perm, step, nil
}

// TaskEpicIssue is the epic issue the task's card acts on for doer, with doer's permission on its repo; nil when the
// card shows none to them.
func TaskEpicIssue(ctx context.Context, doer *user_model.User, task *anorak_model.AgentTask) (*issues_model.Issue, access_model.Permission, error) {
	issue, perm, _, err := taskEpicIssue(ctx, doer, task)
	return issue, perm, err
}

// epicCardTasks are the tasks whose page shows the epic's card: its maker and those linked to its issue or a step's.
func epicCardTasks(ctx context.Context, epic *anorak_model.AgentEpic) ([]*anorak_model.AgentTask, error) {
	steps, err := anorak_model.EpicSteps(ctx, epic.ID)
	if err != nil {
		return nil, err
	}
	issueIDs := []int64{epic.IssueID}
	for _, s := range steps {
		if s.IssueID > 0 {
			issueIDs = append(issueIDs, s.IssueID)
		}
	}
	cond := builder.In("id", builder.Select("task_id").From("anorak_agent_issue_link").Where(builder.In("issue_id", issueIDs).And(builder.Eq{"pending_unlink": false})))
	if epic.MakerTaskID > 0 {
		cond = builder.Or(cond, builder.Eq{"id": epic.MakerTaskID})
	}
	tasks := make([]*anorak_model.AgentTask, 0, len(issueIDs))
	return tasks, db.GetEngine(ctx).Where(cond).Cols("id", "repo_id", "`index`").Find(&tasks)
}

// publishEpicHints tells the pages showing the epic's card to read their state again, after a change of the epic that
// writes no event in their journals. A failure only leaves those pages to their next read.
func publishEpicHints(ctx context.Context, epic *anorak_model.AgentEpic) {
	tasks, err := epicCardTasks(ctx, epic)
	if err != nil {
		log.Warn("%s pages of epic %d: %v", logPrefix, epic.ID, err)
		return
	}
	for _, t := range tasks {
		publishStateHint(t.RepoID, t.Index)
	}
}
