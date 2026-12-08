// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/util"
)

// StartNodeTestAPI starts doer's test of a node of a file of repo, a pipeline repository's pipeline file or repo's own
// workflow file, as the node page's Test does, without unsaved changes: a caller of the API tests what a ref holds.
func StartNodeTestAPI(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, req agent.NodeTestRequest) (*agent.NodeTest, error) {
	if !IsWorkflowFilePath(req.File) {
		isCI, err := anorak_model.IsPipelineRepo(ctx, repo.ID)
		if err != nil {
			return nil, err
		} else if !isCI {
			return nil, util.ErrNotExist // as the page, which a code repository doesn't have
		}
	}
	kind, step := cmp.Or(req.Kind, anorak_model.NodeTestNode), 0
	if kind == anorak_model.NodeTestUpTo {
		if req.Step < 1 {
			return nil, testErr("pick the step to run up to: step 1 is the first")
		}
		step = req.Step - 1
	}
	test, err := StartNodeTest(ctx, doer, repo, NodeTestOptions{
		File: req.File, NodeID: req.Node, RefType: req.RefType, Ref: req.Ref, Commit: req.Commit, SourceRunID: req.Run, Kind: kind, Step: step,
	})
	if err != nil {
		return nil, err
	}
	return NodeTestAnswer(ctx, doer, repo, test.ID)
}

// NodeTestAnswer reads doer's own test of a node of repo's files, checking again that doer may test there: anyone
// else's is util.ErrNotExist. The failed jobs' log excerpts need read access to the code repository's Actions.
func NodeTestAnswer(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, id int64) (*agent.NodeTest, error) {
	t, err := anorak_model.GetNodeTest(ctx, id)
	if err != nil {
		return nil, err
	}
	if doer == nil || t.DoerID != doer.ID || t.CIRepoID != repo.ID {
		return nil, util.ErrNotExist
	}
	v, err := GetNodeTestView(ctx, doer, repo, id, t.File, t.NodeID)
	if _, refused := errors.AsType[*NodeTestError](err); refused {
		return nil, util.ErrNotExist
	} else if err != nil {
		return nil, err
	}
	out := &agent.NodeTest{
		ID: t.ID, Node: t.NodeID, File: t.File, Kind: t.Kind, CIRepo: repo.FullName(), CISHA: t.CICommitSHA, Repo: v.Repo.FullName(),
		SourceRun: t.SourceRunID, SourceActionRun: t.SourceActionRunID, Status: "gone", Jobs: []agent.PipelineRunJob{},
	}
	if t.Kind == anorak_model.NodeTestUpTo {
		out.Step = t.Step + 1
	}
	if v.ActionRun == nil {
		return out, nil
	}
	out.Status, out.ActionRunID = v.ActionRun.Status.String(), v.ActionRun.ID
	out.URL = fmt.Sprintf("%s/actions/runs/%d", v.Repo.HTMLURL(ctx), v.ActionRun.ID)
	jobs, err := actions_model.GetLatestAttemptJobsByRun(ctx, v.ActionRun)
	if err != nil {
		return nil, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, v.Repo, doer)
	if err != nil {
		return nil, err
	}
	excerpts := 0
	for _, job := range jobs {
		j := agent.PipelineRunJob{File: t.File, Name: job.Name, Status: job.Status.String(), StartedAt: agentTime(job.Started), FinishedAt: agentTime(job.Stopped)}
		switch {
		case !job.Status.IsFailure():
		case !perm.CanRead(unit_model.TypeActions):
			j.LogHidden = jobLogHidden
		case excerpts >= jobLogExcerpts:
			j.LogNote = "left out: read it on the run's Actions page"
		default:
			excerpts++
			if j.LogExcerpt, j.LogNote, err = jobLogExcerpt(ctx, job.EffectiveTaskID()); err != nil {
				return nil, err
			}
			if j.LogExcerpt != "" {
				j.RunsOn, j.MissingCommands = job.RunsOn, runnerfleet.MissingCommands(j.LogExcerpt)
			}
		}
		out.Jobs = append(out.Jobs, j)
	}
	return out, nil
}

// NodeTestAPIError words a node test's refusal as the API answers it: what doesn't exist 404, what the caller may not
// do 403, anything else about the test 422.
func NodeTestAPIError(err error) error {
	testErr, isTest := errors.AsType[*NodeTestError](err)
	changeset, isChangeset := errors.AsType[*ChangesetError](err)
	switch {
	case errors.Is(err, util.ErrNotExist):
		return agentErr(http.StatusNotFound, "not_found", "no such node, run or test")
	case isChangeset:
		return agentErr(http.StatusUnprocessableEntity, "invalid", "%s", changeset.Message)
	case isTest && testErr.Forbidden:
		return agentErr(http.StatusForbidden, "refused", "%s", testErr.Message)
	case isTest:
		return agentErr(http.StatusUnprocessableEntity, "invalid", "%s", testErr.Message)
	}
	return err
}
