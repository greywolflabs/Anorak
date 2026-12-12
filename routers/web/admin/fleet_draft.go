// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/htmlutil"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// answerFleetDraft answers a draft or promote call, its refusals as the Edit tab shows them
func answerFleetDraft(ctx *context.Context, out any, err error) {
	if exists, ok := errors.AsType[*anorak_service.DraftExists](err); ok {
		ctx.JSON(http.StatusConflict, map[string]any{"draft_exists": true, "errorMessage": exists.Error()})
		return
	}
	if conflicts, ok := errors.AsType[*anorak_service.DraftConflicts](err); ok {
		ctx.JSON(http.StatusConflict, map[string]any{"conflicts": conflicts.Files, "errorMessage": conflicts.Error()})
		return
	}
	if needs, ok := errors.AsType[anorak_service.ErrFleetNeedsConfirm](err); ok {
		ctx.JSON(http.StatusUnprocessableEntity, map[string]any{"needs": anorak_service.FleetNeedsNames(needs.Needs), "errorMessage": needs.Error()})
		return
	}
	if refused, ok := errors.AsType[anorak_service.FleetRefused](err); ok {
		ctx.JSON(http.StatusUnprocessableEntity, map[string]any{"problems": refused.Problems, "errorMessage": refused.Error()})
		return
	}
	shared_anorak.AnswerProposal(ctx, out, err)
}

type fleetDraftRequest struct {
	Branch  string                      `json:"branch"` // "" for the doer's own draft
	Head    string                      `json:"head"`   // "" for files read from production
	Files   []shared_anorak.ProposeFile `json:"files"`
	Choices map[string]string           `json:"choices"`
}

func readFleetDraftRequest(ctx *context.Context, limit int64) (*fleetDraftRequest, bool) {
	var req fleetDraftRequest
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, limit)).Decode(&req); err != nil {
		ctx.JSONError("the request is too large or isn't JSON")
		return nil, false
	}
	return &req, true
}

// FleetDraftSavePost saves the Edit tab's unsaved changes into a draft of the doer's, one commit, and answers its head
func FleetDraftSavePost(ctx *context.Context) {
	req, ok := readFleetDraftRequest(ctx, anorak_service.MaxChangesetBody)
	if !ok {
		return
	}
	head, err := anorak_service.SaveFleetDraft(ctx, &anorak_service.FleetDraftSave{Doer: ctx.Doer, Branch: req.Branch, Head: req.Head, Files: shared_anorak.ProposalFiles(req.Files)})
	answerFleetDraft(ctx, map[string]string{"head": head}, err)
}

// FleetDraftDiscardPost deletes a draft of the doer's, as long as its head is the one their page read
func FleetDraftDiscardPost(ctx *context.Context) {
	req, ok := readFleetDraftRequest(ctx, 4096)
	if !ok {
		return
	}
	if req.Head == "" {
		ctx.JSONError("say which draft to discard")
		return
	}
	answerFleetDraft(ctx, map[string]bool{"ok": true}, anorak_service.DiscardFleetDraft(ctx, ctx.Doer, req.Branch, req.Head))
}

// FleetDraftUpdatePost brings production's changes into a draft of the doer's; a file both changed that doesn't combine
// answers 409 with the files to pick a version of, until choices names one for each
func FleetDraftUpdatePost(ctx *context.Context) {
	req, ok := readFleetDraftRequest(ctx, 64*1024)
	if !ok {
		return
	}
	if req.Head == "" {
		ctx.JSONError("say which draft to update")
		return
	}
	head, err := anorak_service.UpdateFleetDraft(ctx, ctx.Doer, req.Branch, req.Head, req.Choices)
	answerFleetDraft(ctx, map[string]string{"head": head}, err)
}

// FleetPromoteCheck answers what the Promote dialog shows for a draft
func FleetPromoteCheck(ctx *context.Context) {
	c, err := anorak_service.CheckFleetPromote(ctx, ctx.Doer, ctx.FormString("branch"))
	answerFleetDraft(ctx, c, err)
}

type fleetPromoteRequest struct {
	Branch    string   `json:"branch"`
	Head      string   `json:"head"`
	Base      string   `json:"base"`
	Note      string   `json:"note"`
	Confirm   []string `json:"confirm"` // limits, capacity
	Reviewers []int64  `json:"reviewers"`
	Teams     []int64  `json:"teams"`
	Card      bool     `json:"card"` // from a task's card in the chat, which stays put and shows the outcome
}

// FleetPromotePost makes a draft production and applies it, as its dialog or a task's card showed it; the outcome
// shows on the page it sends the browser to, or in the card
func FleetPromotePost(ctx *context.Context) {
	var req fleetPromoteRequest
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, 64*1024)).Decode(&req); err != nil || req.Head == "" || req.Base == "" {
		ctx.JSONError("say which draft to promote")
		return
	}
	out, err := anorak_service.PromoteFleet(ctx, &anorak_service.FleetPromoteInput{
		Doer: ctx.Doer, Branch: req.Branch, Head: req.Head, Base: req.Base, Note: req.Note, Confirmed: fleetConfirmedOf(req.Confirm), Reviewers: req.Reviewers, Teams: req.Teams,
	})
	if err != nil {
		answerFleetDraft(ctx, nil, err)
		return
	}
	if req.Card {
		ok, key, args := promoteOutcome(out, fmt.Sprintf("#%d", out.Number))
		ctx.JSON(http.StatusOK, map[string]any{"ok": ok, "message": ctx.Locale.TrString(key, args...)})
		return
	}
	ok, msg := promoteFlash(ctx, out)
	if ok {
		ctx.Flash.Success(msg)
	} else {
		ctx.Flash.Warning(msg)
	}
	ctx.JSONRedirect(promoteLanding(out, req.Branch))
}

// fleetConfirmedOf turns the dialog's confirmations (limits, capacity) into what Apply takes
func fleetConfirmedOf(names []string) int {
	confirmed := 0
	for _, c := range names {
		switch c {
		case "limits":
			confirmed |= anorak_model.FleetNeedsLimits
		case "capacity":
			confirmed |= anorak_model.FleetNeedsCapacity
		}
	}
	return confirmed
}

// promoteLanding is where a promote's outcome shows: the Status tab once it is production, the draft while it waits
// for a review
func promoteLanding(out *anorak_service.FleetPromoted, branch string) string {
	switch {
	case !out.Waiting:
		return setting.AppSubURL + "/-/admin/actions/fleet"
	case branch != "":
		return fleetTaskDraftLink(branch)
	}
	return setting.AppSubURL + fleetEditLink
}

// promoteFlash words a promote's outcome; ok when it went as asked
func promoteFlash(ctx *context.Context, out *anorak_service.FleetPromoted) (bool, template.HTML) {
	ok, key, args := promoteOutcome(out, htmlutil.HTMLFormat(`<a href="%s">#%d</a>`, out.URL, out.Number))
	return ok, ctx.Locale.Tr(key, args...)
}

// promoteOutcome is a promote's outcome as a locale key and its arguments, pull the waiting pull request as shown
func promoteOutcome(out *anorak_service.FleetPromoted, pull any) (bool, string, []any) {
	switch {
	case out.Waiting:
		return true, "actions.fleet.promoted_waiting_review", []any{pull}
	case !out.RunsHere:
		return true, "actions.fleet.promoted_not_here", []any{out.Version, out.NotHere}
	case out.Apply == nil:
		return true, "actions.fleet.promoted_done", []any{out.Version}
	}
	switch out.Apply.State {
	case anorak_model.FleetApplyApplied:
		return true, "actions.fleet.promoted_applied", []any{out.Version}
	case anorak_model.FleetApplyBuilding:
		return true, "actions.fleet.promoted_building", []any{out.Version}
	case anorak_model.FleetApplyWaiting:
		return false, "actions.fleet.promoted_waits", []any{out.Version, out.Apply.Message}
	default:
		return false, "actions.fleet.promoted_not_applied", []any{out.Version, out.Apply.Message}
	}
}
