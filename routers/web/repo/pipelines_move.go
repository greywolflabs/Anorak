// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"slices"
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const shownMoveFiles = 5

// moveCard is the offer to move a code repo's workflow files to pipelines, as the Pipelines page shows it.
type moveCard struct {
	Dir    string
	Count  int
	Files  []string // the first few, by their path inside Dir
	More   int
	Task   *anorak_model.AgentTask // the open move task
	CanRun bool                    // the viewer may run the repo's agents
	Start  string                  // why no task can start for the viewer, as the start state's code; "" when one can
	Link   string                  // where they fix that
	Back   string                  // this page without ?move=1, where the card's buttons come back to
}

// setMoveCard fills MoveCard for repo admins of a code repo with workflow files, unless the offer was dismissed and
// the page wasn't opened from + Add node's link (?move=1).
func setMoveCard(ctx *context.Context) bool {
	repo := ctx.Repo.Repository
	if !ctx.IsSigned || !anorak_service.CanEditTriggers(ctx.Repo.Permission, repo) {
		return true
	}
	offer, ok, err := anorak_service.WorkflowMoveOfferOf(ctx, repo)
	if err != nil {
		ctx.ServerError("WorkflowMoveOfferOf", err)
		return false
	}
	if !ok || offer.Move.Dismissed && ctx.FormString("move") != "1" {
		return true
	}
	card := &moveCard{Dir: offer.Dir, Count: len(offer.Files), Files: offer.Files[:min(len(offer.Files), shownMoveFiles)], Task: offer.Task}
	card.More = card.Count - len(card.Files)
	back := *ctx.Req.URL
	q := back.Query()
	q.Del("move")
	back.RawQuery = q.Encode()
	card.Back = back.RequestURI()
	ctx.Data["MoveCard"], ctx.Data["MoveCardOpen"] = card, ctx.FormString("move") == "1"
	if card.Task != nil {
		return true
	}
	if card.CanRun, err = anorak_service.CanRunAgents(ctx, ctx.Doer, ctx.Repo.Permission, repo); err != nil || !card.CanRun {
		if err != nil {
			ctx.ServerError("CanRunAgents", err)
		}
		return err == nil
	}
	state, err := anorak_service.RepoStartState(ctx, repo, ctx.Doer)
	if err != nil {
		ctx.ServerError("RepoStartState", err)
		return false
	}
	switch card.Start = state.Code; card.Start {
	case anorak_service.StartNoHost:
		card.Link = repo.Link() + "/settings/agents"
	case anorak_service.StartNoOwnHost, anorak_service.StartNotConnected:
		card.Link = setting.AppSubURL + "/user/settings/agents"
	}
	return true
}

// PipelinesMoveWorkflows starts an agent task that moves the repo's workflow files into its own pipeline store, made
// first when it has none, and opens the task.
func PipelinesMoveWorkflows(ctx *context.Context) {
	repo := ctx.Repo.Repository
	back := repo.Link() + "/pipelines"
	fail := func(msg string) {
		ctx.Flash.Error(msg)
		ctx.RedirectToCurrentSite(ctx.FormString("redirect_to"), back)
	}
	offer, ok, err := anorak_service.WorkflowMoveOfferOf(ctx, repo)
	if err != nil {
		ctx.ServerError("WorkflowMoveOfferOf", err)
		return
	}
	if !ok {
		fail(ctx.Locale.TrString("repo.pipelines_move_none"))
		return
	}
	if offer.Task != nil {
		ctx.Redirect(repo.Link() + "/agents/" + strconv.FormatInt(offer.Task.Index, 10))
		return
	}
	if can, err := anorak_service.CanRunAgents(ctx, ctx.Doer, ctx.Repo.Permission, repo); err != nil {
		ctx.ServerError("CanRunAgents", err)
		return
	} else if !can {
		ctx.NotFound(nil)
		return
	}
	cmd, ok := moveTaskAgent(ctx)
	if !ok {
		return
	}
	var refusal string // why the store can't be used, for the flash
	errRefused := errors.New("refused")
	ci := func() (*repo_model.Repository, error) {
		store, _, err := anorak_service.EnsureOwnStore(ctx, ctx.Doer, repo)
		if err == nil {
			return store, nil
		}
		if errors.Is(err, util.ErrPermissionDenied) || errors.Is(err, util.ErrInvalidArgument) {
			refusal = err.Error()
			return nil, errRefused
		}
		log.Error("EnsureOwnStore(%s): %v", repo.FullName(), err)
		refusal = ctx.Locale.TrString("repo.pipelines_store_failed")
		return nil, errRefused
	}
	cmd.Title = ctx.Locale.TrString("repo.pipelines_move_task_title")
	index, err := anorak_service.StartWorkflowMove(ctx, ctx.Doer, ctx.Repo.Permission, repo, ci, cmd)
	var busy anorak_service.ErrWorkflowMoveBusy
	var refused *anorak_service.AgentError
	switch {
	case errors.Is(err, errRefused):
		fail(refusal)
	case errors.As(err, &busy) && busy.Task != nil:
		ctx.Redirect(repo.Link() + "/agents/" + strconv.FormatInt(busy.Task.Index, 10))
	case errors.As(err, &busy):
		fail(ctx.Locale.TrString("repo.pipelines_move_starting"))
	case errors.As(err, &refused):
		fail(refused.Msg)
	case err != nil:
		ctx.ServerError("StartWorkflowMove", err)
	default:
		ctx.Redirect(repo.Link() + "/agents/" + strconv.FormatInt(index, 10))
	}
}

// moveTaskAgent is the agent the move task runs as: the one the composer starts with, the doer's default for the repo
// when its engine is signed in, else the first that is, else a signed-in engine's default model.
func moveTaskAgent(ctx *context.Context) (anorak_service.AgentCommand, bool) {
	repo := ctx.Repo.Repository
	state, err := anorak_service.RepoStartState(ctx, repo, ctx.Doer)
	if err != nil {
		ctx.ServerError("RepoStartState", err)
		return anorak_service.AgentCommand{}, false
	}
	if state.Code != "" {
		ctx.Flash.Error(ctx.Locale.TrString("repo.pipelines_move_no_agent"))
		ctx.RedirectToCurrentSite(ctx.FormString("redirect_to"), repo.Link()+"/pipelines")
		return anorak_service.AgentCommand{}, false
	}
	agents, defaultAgent, err := shared_anorak.RepoStartAgents(ctx, ctx.Doer, repo)
	if err != nil {
		ctx.ServerError("RepoStartAgents", err)
		return anorak_service.AgentCommand{}, false
	}
	connected := func(engine string) bool {
		return slices.ContainsFunc(state.Engines, func(e anorak_service.RepoEngine) bool { return e.Name == engine && e.Connected })
	}
	pick := slices.IndexFunc(agents, func(a *api.AgentTaskAgent) bool { return a.ID == defaultAgent && connected(a.Engine) })
	if pick < 0 {
		pick = slices.IndexFunc(agents, func(a *api.AgentTaskAgent) bool { return connected(a.Engine) })
	}
	if pick >= 0 {
		return anorak_service.AgentCommand{Agent: agents[pick].ID}, true
	}
	i := slices.IndexFunc(state.Engines, func(e anorak_service.RepoEngine) bool { return e.Connected })
	return anorak_service.AgentCommand{Engine: state.Engines[i].Name}, true // RepoStartState has one when its code is ""
}

// PipelinesMoveWorkflowsDismiss hides the repo's move offer; + Add node's link still shows it.
func PipelinesMoveWorkflowsDismiss(ctx *context.Context) {
	if err := anorak_model.SetWorkflowMoveDismissed(ctx, ctx.Repo.Repository.OwnerID, ctx.Repo.Repository.ID, true); err != nil {
		ctx.ServerError("SetWorkflowMoveDismissed", err)
		return
	}
	ctx.RedirectToCurrentSite(ctx.FormString("redirect_to"), ctx.Repo.Repository.Link()+"/pipelines")
}

// workflowMoveLink is where + Add node in one of repo's workflow files sends who may move them: the Pipelines page's card.
func workflowMoveLink(ctx *context.Context, repo *repo_model.Repository) string {
	if repo.ID != ctx.Repo.Repository.ID || !ctx.IsSigned || !anorak_service.CanEditTriggers(ctx.Repo.Permission, repo) {
		return ""
	}
	if isCI, err := anorak_model.IsPipelineRepo(ctx, repo.ID); err != nil || isCI {
		return ""
	}
	return repo.Link() + "/pipelines?move=1#move-workflows"
}

// prepareMigrateMoveOffer fills the migrate form's "Offer to move workflows to pipelines", on unless it was posted off.
func prepareMigrateMoveOffer(ctx *context.Context) {
	ctx.Data["MigrateMoveOffer"] = true
	ctx.Data["move_offer"] = ctx.FormString("move_offer_shown") == "" || ctx.FormString("move_offer") == "on"
}

// finishMigrateMoveOffer dismisses a just migrated repo's move offer when the box was unticked.
func finishMigrateMoveOffer(ctx *context.Context, repo *repo_model.Repository) {
	if ctx.FormString("move_offer_shown") == "" || ctx.FormString("move_offer") == "on" {
		return
	}
	if err := anorak_model.SetWorkflowMoveDismissed(ctx, repo.OwnerID, repo.ID, true); err != nil {
		log.Error("SetWorkflowMoveDismissed(%s): %v", repo.FullName(), err)
	}
}
