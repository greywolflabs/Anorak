// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/url"
	"strings"

	actions_module "gitea.dev/modules/actions"
	"gitea.dev/modules/log"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// setPipelineEditorLink gives the code view of a workflow file its Open in pipeline editor link, for the files the
// Pipelines tab lists: those Actions runs, on a pipeline repo only its self- ones.
func setPipelineEditorLink(ctx *context.Context) {
	p := ctx.Repo.TreePath
	if !anorak_service.IsWorkflowFilePath(p) || !workflowsShown(ctx) || ctx.Repo.Commit == nil {
		return
	}
	dir, _, err := actions_module.ListWorkflows(ctx, ctx.Repo.GitRepo, ctx.Repo.Commit)
	if err != nil {
		log.Error("ListWorkflows: %v", err)
		return
	}
	entry, ok := strings.CutPrefix(p, dir+"/")
	if dir == "" || !ok {
		return
	}
	isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool)
	if isCI && !actions_module.IsSelfWorkflow(entry) {
		return
	}
	refType, ref := "commit", ctx.Repo.CommitID
	switch {
	case ctx.Repo.RefFullName.IsBranch():
		refType, ref = "branch", ctx.Repo.RefFullName.ShortName()
	case ctx.Repo.RefFullName.IsTag():
		refType, ref = "tag", ctx.Repo.RefFullName.ShortName()
	}
	q := url.Values{"workflow": {entry}}
	prefix := "wf_" // a code repo's workflows keep their own ref
	if isCI {
		prefix = ""
	}
	if isCI || refType != "branch" || ref != ctx.Repo.Repository.DefaultBranch {
		q.Set(prefix+"ref_type", refType)
		q.Set(prefix+"ref", ref)
	}
	ctx.Data["PipelineEditorLink"] = ctx.Repo.RepoLink + "/pipelines?" + q.Encode()
}
