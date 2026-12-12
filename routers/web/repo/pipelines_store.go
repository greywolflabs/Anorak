// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"net/url"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/unit"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// pipelinesWelcome is the first-pipeline page of a code repo with no pipeline files: what the viewer may start there.
type pipelinesWelcome struct {
	CanNew    bool   // New pipeline: they can change the code
	AgentLink string // Ask an agent to write one, for who may run the repo's agents
}

// setPipelinesWelcome shows the first-pipeline page on a code repo's Files.
func setPipelinesWelcome(ctx *context.Context) (*pipelinesWelcome, bool) {
	code := ctx.Repo.Repository
	w := &pipelinesWelcome{CanNew: ctx.Doer != nil && ctx.Repo.Permission.CanWrite(unit.TypeCode) && !code.IsArchived}
	if w.CanNew {
		can, err := anorak_service.CanRunAgents(ctx, ctx.Doer, ctx.Repo.Permission, code)
		if err != nil {
			ctx.ServerError("CanRunAgents", err)
			return nil, false
		}
		if can {
			w.AgentLink = anorak_service.HomeRepoLink(code) + "&pipeline=1"
		}
	}
	ctx.Data["PipelinesWelcome"] = w
	return w, true
}

// setStoreFilesEditor gives a code repo with no store the New pipeline dialog, whose files link makes the store first.
func setStoreFilesEditor(ctx *context.Context) bool {
	code := ctx.Repo.Repository
	branch := url.Values{"ref_type": {"branch"}, "ref": {code.DefaultBranch}}
	data := filesEditorData{
		Branch: code.DefaultBranch, FilesLink: code.Link() + "/pipelines/store/files",
		FileLink: code.Link() + "/pipelines?" + branch.Encode() + "&file=",
		NodeLink: code.Link() + "/pipelines/{path}?" + branch.Encode(),
		Files:    []string{}, Texts: map[string]string{}, NewStore: true,
	}
	data.StartsOn = newStartsOnAsk(code.DefaultBranch)
	for _, k := range filesTexts {
		data.Texts[k] = ctx.Locale.TrString("repo.pipelines_files_" + k)
	}
	b, err := json.Marshal(data)
	if err != nil {
		ctx.ServerError("Marshal", err)
		return false
	}
	ctx.Data["StoreFilesEditor"] = string(b)
	return true
}

// PipelineStoreFilesPost confirms the New pipeline dialog of a code repo with no store: it makes the store, then answers
// the new file's draft on the store's default branch with the store's repo, branch and links, which the builder opens.
func PipelineStoreFilesPost(ctx *context.Context) {
	code := ctx.Repo.Repository
	var req filesRequest
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, anorak_service.MaxChangesetBody)).Decode(&req); err != nil {
		ctx.JSONError("the request is too large or isn't JSON")
		return
	}
	if req.Op != "create" || req.MCP != nil {
		ctx.JSONError("unknown file operation")
		return
	}
	in := anorak_service.NewFileInput{Path: req.Path, Kind: pipeline.Kind(req.Kind)}
	if req.Kind == "" {
		in.StartsOn, in.CodeBranch = req.StartsOn, code.DefaultBranch
	}
	if refused, ok := errors.AsType[*anorak_service.ChangesetError](anorak_service.CheckNewFilePath(in)); ok {
		ctx.JSONError(refused.Message) // before the store is made for a name that can't be one
		return
	}
	store, _, err := anorak_service.EnsureOwnStore(ctx, ctx.Doer, code)
	if errors.Is(err, util.ErrPermissionDenied) || errors.Is(err, util.ErrInvalidArgument) {
		ctx.JSONError(err.Error())
		return
	} else if err != nil {
		log.Error("EnsureOwnStore(%s): %v", code.FullName(), err)
		ctx.JSONError(ctx.Tr("repo.pipelines_store_failed"))
		return
	}
	ref, err := anorak_service.ResolvePipelineRef(ctx, store, "branch", store.DefaultBranch)
	if err != nil {
		ctx.ServerError("ResolvePipelineRef", err)
		return
	}
	in.CIRepo, in.Commit = store, ref.Commit
	d, err := anorak_service.NewPipelineFile(ctx, in)
	if refused, ok := errors.AsType[*anorak_service.ChangesetError](err); ok {
		ctx.JSONError(refused.Message)
		return
	} else if err != nil {
		ctx.ServerError("NewPipelineFile", err)
		return
	}
	branch := url.Values{"ref_type": {"branch"}, "ref": {store.DefaultBranch}}
	ctx.JSON(http.StatusOK, map[string]any{
		"entries":   map[string]anorak_service.FileDraft{req.Path: d},
		"repo":      store.FullName(),
		"branch":    store.DefaultBranch,
		"file_link": code.Link() + "/pipelines?" + branch.Encode() + "&file=",
		"node_link": code.Link() + "/pipelines/{path}?" + branch.Encode(),
	})
}

// setStoreFoot fills the foot of a code repo's list once its own store holds the pipelines: Stored in git · Clone · Export.
func setStoreFoot(ctx *context.Context, site *pipelineSite) bool {
	if site.Code == nil {
		return true
	}
	store, err := anorak_model.OwnStoreOf(ctx, site.Code.ID)
	if err != nil {
		ctx.ServerError("OwnStoreOf", err)
		return false
	}
	if store != nil && store.ID == site.Repo.ID {
		ctx.Data["StoreFoot"] = storeCloneOf(ctx, store)
	}
	return true
}
