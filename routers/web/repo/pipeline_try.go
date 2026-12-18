// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// PipelineTryPost is Try draft: with check, what its dialog offers; else it runs the doer's saved draft of one pipeline
// once on a code ref, as them, and answers the page that draws the run.
func PipelineTryPost(ctx *context.Context) {
	var req struct {
		Check  bool           `json:"check"`
		File   string         `json:"file"`
		Page   string         `json:"page"`
		RepoID int64          `json:"repo_id"`
		Ref    string         `json:"ref"`
		Params map[string]any `json:"params"`
		Head   string         `json:"head"`
		Branch string         `json:"branch"` // the draft; "" for the doer's own
	}
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, 64*1024)).Decode(&req); err != nil {
		ctx.JSONError("the request isn't JSON")
		return
	}
	site := pipelineSiteOf(ctx)
	opts := anorak_service.TryOptions{File: req.File, Page: req.Page, RepoID: req.RepoID, Ref: git.RefName(req.Ref), Params: req.Params, Head: req.Head, Branch: req.Branch}
	var out any
	var err error
	if req.Check {
		out, err = anorak_service.TryDraftCheck(ctx, ctx.Doer, site.Repo, opts)
	} else {
		var run *anorak_model.Run
		if run, err = anorak_service.StartDraftRun(ctx, ctx.Doer, site.Repo, opts); err == nil {
			var link string
			if link, err = tryRunPage(ctx, site, run, req.Branch); err == nil {
				out = map[string]any{"run_id": run.ID, "link": link, "status": run.Status, "message": run.Message}
			}
		}
	}
	answerTry(ctx, out, err)
}

// tryRunPage is the builder page that draws a draft run: the Pipelines tab of the code repo it was tried from (code=,
// linking it), else the pipeline repository's own, on the draft at branch, or with no ref on the
// doer's own draft.
func tryRunPage(ctx *context.Context, site *pipelineSite, run *anorak_model.Run, branch string) (string, error) {
	base := site.Repo.Link()
	q := url.Values{"file": {run.PipelinePath}, "run": {strconv.FormatInt(run.ID, 10)}}
	code, err := linkingCodeRepo(ctx, ctx.FormString("code"))
	if err != nil {
		return "", err
	} else if code != nil {
		base = code.Link()
		q.Set("ci", site.Repo.FullName())
	}
	if branch != "" {
		q.Set("ref_type", "branch")
		q.Set("ref", branch)
	}
	return base + "/pipelines?" + q.Encode(), nil
}

func answerTry(ctx *context.Context, out any, err error) {
	var refused *anorak_service.TryError
	switch {
	case err == nil:
		ctx.JSON(http.StatusOK, out)
	case errors.Is(err, util.ErrNotExist):
		ctx.JSONErrorNotFound()
	case errors.As(err, &refused) && refused.Moved:
		ctx.JSON(http.StatusConflict, map[string]any{"moved": true, "errorMessage": refused.Message})
	case errors.As(err, &refused) && refused.Forbidden:
		ctx.JSON(http.StatusForbidden, map[string]any{"errorMessage": refused.Message})
	case errors.As(err, &refused):
		ctx.JSONError(refused.Message)
	default:
		if errs, ok := errors.AsType[pipeline.FieldErrors](err); ok {
			fields := make(map[string]string, len(errs))
			for _, e := range errs {
				fields[e.Field] = e.Message
			}
			ctx.JSON(http.StatusUnprocessableEntity, map[string]any{"fields": fields, "errorMessage": errs.Error()})
			return
		}
		if errors.Is(err, anorak_service.ErrRunNotRecorded) {
			log.Error("StartDraftRun: %v", err)
			ctx.JSONError(ctx.Tr("repo.pipelines_run_failed"))
			return
		}
		ctx.ServerError("Try draft", err)
	}
}
