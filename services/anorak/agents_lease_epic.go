// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
)

// buildLeaseEpic is the epic of a step task's step as an attempt of it starts: the step of its first link with closes on
// that is a made epic's, read with the driver's access. None when the driver can't read the epic, and only its ID when
// some reader of the task can't, as for the linked issues.
func buildLeaseEpic(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask) (*agent.LeaseEpic, error) {
	epic, epicIssue, number, err := taskStepEpic(ctx, task)
	if err != nil || epic == nil {
		return nil, err
	}
	return leaseEpicOf(ctx, repo, task, epic, epicIssue, number)
}

func leaseEpicOf(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, epic *anorak_model.AgentEpic, epicIssue *issues_model.Issue, number int) (*agent.LeaseEpic, error) {
	driver, err := taskDriver(ctx, task)
	if err != nil {
		return nil, err
	}
	reads, err := IssuesReadBy(ctx, driver, []*issues_model.Issue{epicIssue})
	if err != nil || !reads[epicIssue.ID] {
		return nil, err
	}
	if open, err := OpenToTaskReaders(ctx, repo, epicIssue); err != nil || !open {
		return &agent.LeaseEpic{Issue: epicIssue.ID, Private: true}, err
	}
	body, _ := epicMarkers.remove(epicIssue.Content)
	out := &agent.LeaseEpic{Issue: epicIssue.ID, Repo: epicIssue.Repo.FullName(), Number: epicIssue.Index, Title: epicIssue.Title, Body: body, Step: number}
	steps, err := anorak_model.EpicSteps(ctx, epic.ID)
	if err != nil {
		return nil, err
	}
	for _, s := range steps {
		issue, err := issues_model.GetIssueByID(ctx, s.IssueID)
		if issues_model.IsErrIssueNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		state, err := StepState(ctx, issue)
		if err != nil {
			return nil, err
		}
		out.Steps = append(out.Steps, agent.EpicStep{Number: s.Number, Issue: issue.Index, Title: issue.Title, State: state})
	}
	agent.TrimLeaseEpic(out)
	return out, nil
}
