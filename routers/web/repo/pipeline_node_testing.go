// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplPipelineNodeSide templates.TplName = "repo/pipelines/node_side"

type nodeTestRequest struct {
	RefType string                              `json:"ref_type"`
	Ref     string                              `json:"ref"`
	Commit  string                              `json:"commit"` // the commit the page showed
	File    string                              `json:"file"`
	Node    string                              `json:"node"`
	Run     int64                               `json:"run"`  // the run whose needs and inputs are pinned
	Kind    string                              `json:"kind"` // node or upto
	Step    int                                 `json:"step"` // upto: the last step it runs, 0-based
	Drafts  map[string]anorak_service.FileDraft `json:"drafts"`
}

// PipelineNodeTestPost starts a test of one node and answers its id and the node page that shows it, or why it can't
// start. The service checks the run's code repo access, the right to start debug runs and who may test unsaved changes.
func PipelineNodeTestPost(ctx *context.Context) {
	var req nodeTestRequest
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, anorak_service.MaxChangesetBody)).Decode(&req); err != nil {
		ctx.JSONError("the request is too large or isn't JSON")
		return
	}
	workflow := anorak_service.IsWorkflowFilePath(req.File) // a job of this repo's own workflow, pinned from one of its runs
	if isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); !isCI && !workflow {
		ctx.JSONErrorNotFound()
		return
	}
	if workflow {
		ctx.Data["PipelineSite"] = workflowSiteOf(ctx)
	}
	ciRepo := pipelineSiteOf(ctx).Repo
	test, err := anorak_service.StartNodeTest(ctx, ctx.Doer, ciRepo, anorak_service.NodeTestOptions{
		File: req.File, NodeID: req.Node, RefType: req.RefType, Ref: req.Ref, Commit: req.Commit, SourceRunID: req.Run,
		Kind: req.Kind, Step: req.Step, Drafts: req.Drafts,
	})
	var testErr *anorak_service.NodeTestError
	var changeset *anorak_service.ChangesetError
	switch {
	case err == nil:
		site, ok := testSite(ctx, ciRepo)
		if !ok {
			return
		}
		link := testNodeLink(site, req.RefType, req.Ref, req.File, req.Node, req.Run)
		ctx.JSON(http.StatusOK, map[string]any{"test_id": test.ID, "url": withQueryParam(link, "test", strconv.FormatInt(test.ID, 10))})
	case errors.Is(err, util.ErrNotExist):
		ctx.JSONErrorNotFound()
	case errors.As(err, &changeset):
		ctx.JSONError(changeset.Message)
	case errors.As(err, &testErr) && testErr.Forbidden:
		ctx.JSON(http.StatusForbidden, map[string]any{"errorMessage": testErr.Message, "renderFormat": "text"})
	case errors.As(err, &testErr):
		ctx.JSON(http.StatusUnprocessableEntity, map[string]any{"errorMessage": testErr.Message, "renderFormat": "text"})
	default:
		ctx.ServerError("StartNodeTest", err)
	}
}

// setNodeTest fills whether the viewer may test the node with the Last run panel's run, and with ?test= the viewer's
// own test of it, checked again on every request.
func setNodeTest(ctx *context.Context, ref anorak_service.PipelineRef, file string, node *pipeline.Node) bool {
	site := pipelineSiteOf(ctx)
	var check anorak_service.NodeTestCheck
	var source int64
	var err error
	if site.Workflows {
		run, _ := ctx.Data["NodeWorkflowRun"].(*actions_model.ActionRun)
		check, err = anorak_service.CanTestWorkflowNode(ctx, ctx.Doer, site.Repo, node, run)
		if run != nil {
			source = run.ID
		}
	} else {
		run, _ := ctx.Data["NodeRunRun"].(*anorak_model.Run)
		check, err = anorak_service.CanTestNode(ctx, ctx.Doer, node, run)
		if run != nil {
			source = run.ID
		}
	}
	if err != nil {
		ctx.ServerError("CanTestNode", err)
		return false
	}
	if nodeRun, _ := ctx.Data["NodeRun"].(*anorak_service.NodeRun); check.Off == "" && ctx.Data["NodeRunElsewhere"] == nil && nodeRun == nil {
		check.Off = "not_ran"
	}
	ctx.Data["NodeTestable"] = check.Off == ""
	if check.Off != "" {
		var args []any // only the reasons that name something take an argument, else Sprintf appends it
		if check.Name != "" {
			args = append(args, check.Name)
		}
		key := "repo.pipelines_node_test_off_" + check.Off
		if site.Workflows && check.Off == anorak_service.NodeTestOffNoRun {
			key += "_workflow"
		}
		ctx.Data["NodeTestOff"] = ctx.Locale.TrString(key, args...)
	} else {
		ctx.Data["NodeTestLink"] = site.Post("node/test") + fromCodeRepo(ctx)
		ctx.Data["NodeTestSourceRun"] = source
	}
	if id := ctx.FormInt64("test"); id != 0 {
		return setNodeTestView(ctx, ref, file, node.ID, id)
	}
	return true
}

// setNodeTestView fills the panel's test: the viewer's own, checked again on every request.
func setNodeTestView(ctx *context.Context, ref anorak_service.PipelineRef, file, nodeID string, id int64) bool {
	ciRepo := pipelineSiteOf(ctx).Repo
	v, err := anorak_service.GetNodeTestView(ctx, ctx.Doer, ciRepo, id, file, nodeID)
	var refused *anorak_service.NodeTestError
	if errors.Is(err, util.ErrNotExist) || errors.As(err, &refused) {
		ctx.NotFound(nil)
		return false
	} else if err != nil {
		ctx.ServerError("GetNodeTestView", err)
		return false
	}
	run := ctx.FormInt64(util.Iif(pipelineSiteOf(ctx).Workflows, workflowRunParam, "run"))
	ctx.Data["NodeTest"], ctx.Data["NodeTestRun"], ctx.Data["NodeTestNodeRun"], ctx.Data["NodeTestPinned"] = v.Test, v.ActionRun, v.NodeRun, v.Pinned
	ctx.Data["NodeTestRepo"] = v.Repo
	if v.Test.Kind == anorak_model.NodeTestUpTo {
		ctx.Data["NodeTestUpToStep"] = v.Test.Step + 1
	}
	ctx.Data["NodeTestDone"] = v.ActionRun == nil || v.ActionRun.Status.IsDone()
	if v.ActionRun != nil {
		ctx.Data["NodeTestActionLink"] = fmt.Sprintf("%s/actions/runs/%d", v.Repo.Link(), v.ActionRun.ID)
	}
	ctx.Data["NodeTestSourceNumber"], ctx.Data["NodeTestSourceLink"] = v.Test.SourceRunID, fmt.Sprintf("%s/triggers/runs/%d", v.Repo.Link(), v.Test.SourceRunID)
	if v.Test.SourceActionRunID != 0 {
		ctx.Data["NodeTestSourceNumber"], ctx.Data["NodeTestSourceLink"] = v.Test.SourceActionRunID, fmt.Sprintf("%s/actions/runs/%d", v.Repo.Link(), v.Test.SourceActionRunID)
		if src, err := actions_model.GetRunByRepoAndID(ctx, v.Repo.ID, v.Test.SourceActionRunID); err == nil {
			ctx.Data["NodeTestSourceNumber"] = src.Index
		}
	}
	site, ok := testSite(ctx, ciRepo)
	if !ok {
		return false
	}
	ctx.Data["NodeTestBackLink"] = testNodeLink(site, ref.Type, ref.Name, file, nodeID, run)
	q := site.RefValues(ref.Type, ref.Name)
	q.Set("file", file)
	q.Set("node", nodeID)
	if run != 0 {
		q.Set(util.Iif(site.Workflows, workflowRunParam, "run"), strconv.FormatInt(run, 10))
	}
	if site.Code != nil {
		q.Set("from", strconv.FormatInt(site.Code.ID, 10))
	}
	ctx.Data["NodeTestFragmentLink"] = site.Post(fmt.Sprintf("node/test/%d", id)) + "?" + q.Encode()
	return true
}

// PipelineNodeTestPanel answers the node page's panel for the viewer's test, which the page refreshes until it's done.
func PipelineNodeTestPanel(ctx *context.Context) {
	workflow := anorak_service.IsWorkflowFilePath(ctx.FormString("file"))
	if isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); !isCI && !workflow {
		ctx.NotFound(nil)
		return
	}
	if workflow {
		ctx.Data["PipelineSite"] = workflowSiteOf(ctx)
	}
	ref, ok := pipelineRef(ctx)
	if !ok {
		return
	}
	file, ok := pipelineFileParam(ctx, ctx.FormString("file"))
	if !ok {
		return
	}
	if setNodeTestView(ctx, ref, file, ctx.FormString("node"), ctx.PathParamInt64("id")) {
		ctx.HTML(http.StatusOK, tplPipelineNodeSide)
	}
}

// testSite is where a test's links go: a workflow's own repo, or for a pipeline file the code repo page it came from.
func testSite(ctx *context.Context, ciRepo *repo_model.Repository) (*pipelineSite, bool) {
	if site := pipelineSiteOf(ctx); site.Workflows {
		return site, true
	}
	return returnSite(ctx, ciRepo)
}

// testNodeLink is the node page showing a test's source run: run= for a pipeline run, wf_run= for a workflow's.
func testNodeLink(site *pipelineSite, refType, ref, file, node string, run int64) string {
	if !site.Workflows {
		return site.NodeLink(refType, ref, file, node, run)
	}
	link := site.NodeLink(refType, ref, file, node, 0)
	if run != 0 {
		link = withQueryParam(link, workflowRunParam, strconv.FormatInt(run, 10))
	}
	return link
}

// fromCodeRepo is the query that brings a post to the CI repo back to the code repo's page it was sent from.
func fromCodeRepo(ctx *context.Context) string {
	if code := pipelineSiteOf(ctx).Code; code != nil {
		return "?from=" + strconv.FormatInt(code.ID, 10)
	}
	return ""
}

func withQueryParam(link, key, value string) string {
	sep := "?"
	if strings.Contains(link, "?") {
		sep = "&"
	}
	return link + sep + url.QueryEscape(key) + "=" + url.QueryEscape(value)
}
