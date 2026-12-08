// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"
	"gitea.dev/services/convert"
)

func runURL(ctx context.Context, repo *repo_model.Repository, runID int64) string {
	if repo == nil {
		return ""
	}
	return fmt.Sprintf("%s/actions/runs/%d", repo.HTMLURL(ctx), runID)
}

// ToAPIFleetTrial is a trial as the admin API answers it
func ToAPIFleetTrial(ctx context.Context, t *anorak_model.FleetTrial, doer *user_model.User) (*api.FleetTrial, error) {
	out := &api.FleetTrial{
		ID: t.ID, Template: t.Template, Branch: t.Branch, Commit: t.CommitSHA, Labels: nonNil(t.Labels), Phase: t.Phase,
		Outcome: t.Outcome, Message: t.Message, Hints: nonNil(t.Hints), Refused: nonNil(t.Refused), JobID: t.JobID,
		JobName: t.JobName, RunID: t.RunID, Created: t.Created.AsTime(), Deadline: t.Deadline.AsTime(),
	}
	repo, err := repo_model.GetRepositoryByID(ctx, t.JobRepoID)
	if err != nil && !repo_model.IsErrRepoNotExist(err) {
		return nil, err
	} else if err == nil {
		out.Repository, out.RunURL = repo.FullName(), runURL(ctx, repo, t.RunID)
	}
	_, by, err := user_model.GetPossibleUserByID(ctx, t.DoerID)
	if err != nil {
		return nil, err
	}
	out.StartedBy = convert.ToUser(ctx, by, doer)
	return out, nil
}

func toAPIFleetTrialJob(ctx context.Context, j *FleetTrialJob) api.FleetTrialJob {
	job := j.Job
	out := api.FleetTrialJob{
		ID: job.ID, Name: job.Name, Status: job.Status.String(), RunID: job.RunID, Rerun: j.Rerun, Hints: nonNil(j.Hints),
		Updated: job.Updated.AsTime(),
	}
	if job.Run != nil && job.Run.Repo != nil {
		out.Repository, out.RunURL = job.Run.Repo.FullName(), runURL(ctx, job.Run.Repo, job.RunID)
	}
	return out
}

// ToAPIFleetTrialJobs are a template's candidate jobs as the admin API answers them
func ToAPIFleetTrialJobs(ctx context.Context, branch, commit, template string, labels []string, jobs []*FleetTrialJob) *api.FleetTrialJobs {
	out := &api.FleetTrialJobs{Branch: branch, Commit: commit, Template: template, Labels: nonNil(labels), Jobs: []api.FleetTrialJob{}}
	for _, j := range jobs {
		out.Jobs = append(out.Jobs, toAPIFleetTrialJob(ctx, j))
	}
	return out
}
