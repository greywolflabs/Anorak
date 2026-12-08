// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/organization"
	access_model "gitea.dev/models/perm/access"
	project_model "gitea.dev/models/project"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"

	"xorm.io/builder"
)

// A step's state, which its card's column and its checklist line follow (docs/anorak/agents.md, "Cards follow the
// task").
const (
	StepDone  = "done"
	StepDoing = "doing"
	StepTodo  = "todo"
)

// stepWorkingStatuses are the statuses of a task that works on its step.
var stepWorkingStatuses = []agent.Status{agent.StatusQueued, agent.StatusRunning, agent.StatusNeedsYou, agent.StatusPlanReady, agent.StatusIdle, agent.StatusStopped, agent.StatusFailed}

// StepState is a step issue's state: done once closed, doing while a task linked to it with closes on works on it,
// else to do.
func StepState(ctx context.Context, issue *issues_model.Issue) (string, error) {
	if issue.IsClosed {
		return StepDone, nil
	}
	working, err := db.Exist[anorak_model.AgentTask](ctx, builder.In("status", stepWorkingStatuses).And(builder.In("id",
		builder.Select("task_id").From("anorak_agent_issue_link").Where(builder.Eq{"issue_id": issue.ID, "closes": true, "pending_unlink": false}))))
	if err != nil || !working {
		return StepTodo, err
	}
	return StepDoing, nil
}

// EpicStepView is one step as the Epic section shows it.
type EpicStepView struct {
	Number int
	Issue  *issues_model.Issue
	State  string
}

// EpicView is an epic as the issue page's Epic section and the API show it to a viewer who reads its issue.
type EpicView struct {
	Epic           *anorak_model.AgentEpic
	Issue          *issues_model.Issue
	Steps          []EpicStepView
	Done           int
	Missing        []int                  // an incomplete epic's steps that weren't made
	Project        *project_model.Project // nil without one, or when the viewer can't see it
	ProjectNote    string                 // anorak_model.EpicBoard*
	ChecklistStale bool                   // its last checklist edit failed
	Pilot          *user_model.User       // auto pilot's pilot while it is on
	PilotTaskIndex int64                  // the task auto pilot follows, 0 when none
}

// epicShown reports whether an epic is one to show: made, not being made or made single.
func epicShown(epic *anorak_model.AgentEpic) bool {
	return epic.State == anorak_model.EpicReady || epic.State == anorak_model.EpicIncomplete
}

// MissingList is the numbers of the missing steps, as the Epic section lists them.
func (v *EpicView) MissingList() string {
	s := make([]string, len(v.Missing))
	for i, n := range v.Missing {
		s[i] = "#" + strconv.Itoa(n)
	}
	return strings.Join(s, ", ")
}

// IssueEpic is the epic an issue is, nil when it is none or is still being made.
func IssueEpic(ctx context.Context, viewer *user_model.User, issue *issues_model.Issue) (*EpicView, error) {
	epic, has, err := anorak_model.GetIssueEpic(ctx, issue.ID)
	if err != nil || !has || !epicShown(epic) && epic.State != anorak_model.EpicUnmaking { // half made single: shown, so Make it single can finish it
		return nil, err
	}
	if err := issue.LoadRepo(ctx); err != nil {
		return nil, err
	}
	steps, err := anorak_model.EpicSteps(ctx, epic.ID)
	if err != nil {
		return nil, err
	}
	v := &EpicView{Epic: epic, Issue: issue, ProjectNote: epic.ProjectNote, ChecklistStale: epic.StepsFailed}
	if epic.State == anorak_model.EpicIncomplete {
		v.Missing = epicStepsLeft(epic, steps)
	}
	for _, s := range steps {
		step, err := issues_model.GetIssueByID(ctx, s.IssueID)
		if issues_model.IsErrIssueNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		step.Repo = issue.Repo // the page links each step
		state, err := StepState(ctx, step)
		if err != nil {
			return nil, err
		}
		if state == StepDone {
			v.Done++
		}
		v.Steps = append(v.Steps, EpicStepView{Number: s.Number, Issue: step, State: state})
	}
	if epic.PilotID > 0 {
		if v.Pilot, err = pilotUser(ctx, epic.PilotID); err != nil {
			return nil, err
		}
		if task, has, err := anorak_model.GetAgentTaskByID(ctx, epic.PilotTask); err != nil {
			return nil, err
		} else if has && task.RepoID == issue.RepoID { // a step task elsewhere is for that repo's readers
			v.PilotTaskIndex = task.Index
		}
	}
	if epic.ProjectID > 0 {
		p, err := project_model.GetProjectByID(ctx, epic.ProjectID)
		if project_model.IsErrProjectNotExist(err) {
			v.ProjectNote = anorak_model.EpicBoardDeleted
		} else if err != nil {
			return nil, err
		} else if seen, err := seesProject(ctx, viewer, p); err != nil {
			return nil, err
		} else if seen {
			v.Project = p
		}
	}
	return v, nil
}

// seesProject reports whether viewer sees a project, Gitea's rule: a repo's to those who read the repo's projects, an
// owner's to those who see the owner.
func seesProject(ctx context.Context, viewer *user_model.User, p *project_model.Project) (bool, error) {
	if p.RepoID > 0 {
		if err := p.LoadRepo(ctx); err != nil {
			return false, err
		}
		perm, err := access_model.GetDoerRepoPermission(ctx, p.Repo, viewer)
		return perm.CanRead(unit_model.TypeProjects), err
	}
	if err := p.LoadOwner(ctx); err != nil {
		return false, err
	}
	return organization.HasOrgOrUserVisible(ctx, p.Owner, viewer), nil
}

// IssueEpicStep says which step of which epic an issue is: its number and the epic's issue, none when it is no step.
func IssueEpicStep(ctx context.Context, issue *issues_model.Issue) (int, *issues_model.Issue, error) {
	step, has, err := anorak_model.GetIssueEpicStep(ctx, issue.ID)
	if err != nil || !has {
		return 0, nil, err
	}
	if err := issue.LoadRepo(ctx); err != nil {
		return 0, nil, err
	}
	epic, has, err := anorak_model.GetAgentEpic(ctx, step.EpicID)
	if err != nil || !has || !epicShown(epic) {
		return 0, nil, err
	}
	epicIssue, err := issues_model.GetIssueByID(ctx, epic.IssueID)
	if issues_model.IsErrIssueNotExist(err) {
		return 0, nil, nil
	} else if err != nil {
		return 0, nil, err
	}
	epicIssue.Repo = issue.Repo // the same repo, which the step line links
	return step.Number, epicIssue, nil
}
