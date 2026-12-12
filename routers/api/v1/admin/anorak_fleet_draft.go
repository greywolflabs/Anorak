// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"errors"
	"net/http"
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	"gitea.dev/modules/web"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
)

// GetFleetDraft reads a draft of the instance runner fleet
func GetFleetDraft(ctx *context.APIContext) {
	// swagger:operation GET /admin/actions/fleet/draft admin adminGetFleetDraft
	// ---
	// summary: Get your draft of the instance runner fleet, or an agent task's
	// description: The draft's head against production with the files in runners/ it changes, the Fleet page's files
	//   at its head (production's while you have no draft) with the blob each save starts from, its pull request when
	//   one waits for approvals, and the agent tasks' drafts.
	// produces:
	// - application/json
	// parameters:
	// - name: branch
	//   in: query
	//   description: an agent task's draft branch; yours when left out
	//   type: string
	// responses:
	//   "200":
	//     "$ref": "#/responses/FleetDraft"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	d, err := anorak_service.ReadFleetDraft(ctx, ctx.Doer, ctx.FormString("branch"))
	if fleetDraftError(ctx, err) {
		return
	}
	out := &api.FleetDraft{
		Branch: d.Draft.Branch, Head: d.Draft.Head, Production: d.Draft.Production, Base: d.Draft.Base, ProductionMoved: d.Draft.ProductionMoved(),
		Changes: []*api.FleetDraftChange{}, Files: []*api.FleetDraftFile{}, Problems: d.Editor.Refused, TaskDrafts: []*api.FleetTaskDraft{},
	}
	if d.Repo != nil {
		out.Repository = d.Repo.FullName()
	}
	if d.Draft.Exists() {
		at := d.Draft.SavedUnix.AsTime()
		out.SavedAt = &at
	}
	for _, c := range d.Draft.Changes {
		out.Changes = append(out.Changes, &api.FleetDraftChange{Path: c.Path, From: c.From, Op: c.Op})
	}
	for _, f := range d.Editor.Files {
		out.Files = append(out.Files, &api.FleetDraftFile{Path: f.Path, Blob: f.Blob, Content: f.Content})
	}
	if d.Task != nil {
		out.Task = apiFleetTaskDraft(ctx, anorak_service.DraftRef{Branch: d.Draft.Branch, OwnerID: d.Task.DriverID, Task: d.Task})
	}
	if d.Pull != nil {
		out.Pull = &api.FleetDraftPull{Number: d.Pull.Index, URL: d.Repo.HTMLURL() + "/pulls/" + strconv.FormatInt(d.Pull.Index, 10)}
		if d.Review != nil {
			out.Pull.State, out.Pull.Auto = d.Review.State, d.Review.Auto
		}
	}
	for _, t := range d.TaskDrafts {
		out.TaskDrafts = append(out.TaskDrafts, apiFleetTaskDraft(ctx, t))
	}
	ctx.JSON(http.StatusOK, out)
}

func apiFleetTaskDraft(ctx *context.APIContext, t anorak_service.DraftRef) *api.FleetTaskDraft {
	out := &api.FleetTaskDraft{Branch: t.Branch, TaskID: t.Task.ID, Title: t.Task.Title, Agent: anorak_service.TaskAgentName(t.Task)}
	if _, driver, err := user_model.GetPossibleUserByID(ctx, t.OwnerID); err == nil {
		out.Driver = convert.ToUser(ctx, driver, ctx.Doer)
	}
	return out
}

// SaveFleetDraft saves changes into a draft of the fleet
func SaveFleetDraft(ctx *context.APIContext) {
	// swagger:operation PUT /admin/actions/fleet/draft admin adminSaveFleetDraft
	// ---
	// summary: Save changes into your draft of the instance runner fleet, or an agent task's you drive
	// description: One commit by you on the draft, on the head you read, or for files read from production as your new
	//   draft; the fleet's first save makes its hidden repository. Files that don't validate save as they are, and
	//   nothing applies until you promote.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/SaveFleetDraftOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/FleetDraftHead"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/FleetDraftError"
	//   "422":
	//     "$ref": "#/responses/FleetDraftError"
	form := web.GetForm[*api.SaveFleetDraftOption](ctx)
	files := make([]anorak_service.ProposalFile, 0, len(form.Files))
	for _, f := range form.Files {
		files = append(files, anorak_service.ProposalFile{Path: f.Path, Op: f.Op, Content: []byte(f.Content), Blob: f.Blob})
	}
	head, err := anorak_service.SaveFleetDraft(ctx, &anorak_service.FleetDraftSave{Doer: ctx.Doer, Branch: form.Branch, Head: form.Head, Files: files})
	if fleetDraftError(ctx, err) {
		return
	}
	ctx.JSON(http.StatusOK, &api.FleetDraftHead{Head: head})
}

// DiscardFleetDraft deletes a draft of the fleet
func DiscardFleetDraft(ctx *context.APIContext) {
	// swagger:operation DELETE /admin/actions/fleet/draft admin adminDiscardFleetDraft
	// ---
	// summary: Discard your draft of the instance runner fleet, or an agent task's you drive
	// description: Its branch is deleted, which closes its open pull request, as long as its head is the one you read.
	// produces:
	// - application/json
	// parameters:
	// - name: branch
	//   in: query
	//   description: an agent task's draft branch; yours when left out
	//   type: string
	// - name: head
	//   in: query
	//   description: the draft's head you read
	//   type: string
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/FleetDraftError"
	err := anorak_service.DiscardFleetDraft(ctx, ctx.Doer, ctx.FormString("branch"), ctx.FormString("head"))
	if fleetDraftError(ctx, err) {
		return
	}
	ctx.Status(http.StatusNoContent)
}

// UpdateFleetDraft brings production's changes into a draft of the fleet
func UpdateFleetDraft(ctx *context.APIContext) {
	// swagger:operation POST /admin/actions/fleet/draft/update admin adminUpdateFleetDraft
	// ---
	// summary: Bring production's changes into your draft of the instance runner fleet, or an agent task's you drive
	// description: One merge commit by you on the head you read. A file both changed in ways that don't combine takes
	//   the version choices names for it; without a choice for each, the answer lists them and nothing changes.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/UpdateFleetDraftOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/FleetDraftHead"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/FleetDraftError"
	//   "422":
	//     "$ref": "#/responses/FleetDraftError"
	form := web.GetForm[*api.UpdateFleetDraftOption](ctx)
	head, err := anorak_service.UpdateFleetDraft(ctx, ctx.Doer, form.Branch, form.Head, form.Choices)
	if fleetDraftError(ctx, err) {
		return
	}
	ctx.JSON(http.StatusOK, &api.FleetDraftHead{Head: head})
}

// CheckFleetPromote answers what a promote of a draft would do
func CheckFleetPromote(ctx *context.APIContext) {
	// swagger:operation GET /admin/actions/fleet/promote admin adminCheckFleetPromote
	// ---
	// summary: What promoting a draft of the instance runner fleet would do
	// description: What the Promote dialog shows, the files it changes with their text before and after, what applying
	//   it on this machine needs confirmed, the version production becomes, whether runner containers start here, and
	//   who can be asked when production asks for approvals first. Nothing is written. A draft with problems in its
	//   files, or that Apply would refuse, answers why.
	// produces:
	// - application/json
	// parameters:
	// - name: branch
	//   in: query
	//   description: an agent task's draft branch; yours when left out
	//   type: string
	// responses:
	//   "200":
	//     "$ref": "#/responses/FleetPromoteCheck"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/FleetDraftError"
	//   "422":
	//     "$ref": "#/responses/FleetDraftError"
	c, err := anorak_service.CheckFleetPromote(ctx, ctx.Doer, ctx.FormString("branch"))
	if fleetDraftError(ctx, err) {
		return
	}
	ctx.JSON(http.StatusOK, apiFleetPromoteCheck(c))
}

// PromoteFleet makes a draft of the fleet production and applies it
func PromoteFleet(ctx *context.APIContext) {
	// swagger:operation POST /admin/actions/fleet/promote admin adminPromoteFleet
	// ---
	// summary: Promote a draft of the instance runner fleet to production, which applies it
	// description: Only while the draft and production are still what GET /admin/actions/fleet/promote answered, and
	//   with what applying needs confirmed. Its pull request is merged as you (one new version) and the merge applied;
	//   on a machine without runner containers it's merged and the apply waits. When production asks for approvals
	//   first, the people picked are asked and it merges by itself once approved.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/PromoteFleetOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/FleetPromoteResult"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/FleetDraftError"
	//   "422":
	//     "$ref": "#/responses/FleetDraftError"
	form := web.GetForm[*api.PromoteFleetOption](ctx)
	out, err := anorak_service.PromoteFleet(ctx, &anorak_service.FleetPromoteInput{
		Doer: ctx.Doer, Branch: form.Branch, Head: form.Head, Base: form.Base, Note: form.Note,
		Confirmed: fleetConfirmed(form.ConfirmLimits, form.ConfirmCapacity), Reviewers: form.Reviewers, Teams: form.Teams,
	})
	if fleetDraftError(ctx, err) {
		return
	}
	ctx.JSON(http.StatusOK, apiFleetPromoted(out))
}

// ListFleetVersions lists the fleet's versions
func ListFleetVersions(ctx *context.APIContext) {
	// swagger:operation GET /admin/actions/fleet/versions admin adminListFleetVersions
	// ---
	// summary: List the instance runner fleet's versions
	// description: Every first-parent commit on the fleet repository's default branch, newest first, numbered from the
	//   oldest (promotes, merges and pushes), with who made each, its note, who approved it and the agent it came from.
	//   30 a page.
	// produces:
	// - application/json
	// parameters:
	// - name: page
	//   in: query
	//   type: integer
	// - name: file
	//   in: query
	//   description: only the versions changing this file
	//   type: string
	// responses:
	//   "200":
	//     "$ref": "#/responses/FleetVersionList"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	repo, _, err := anorak_service.FleetRepo(ctx)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	out := &api.FleetVersionList{Versions: []*api.FleetVersion{}}
	if repo == nil || repo.IsEmpty {
		ctx.JSON(http.StatusOK, out)
		return
	}
	versions, total, err := anorak_service.ListVersions(ctx, repo, ctx.FormString("file"), ctx.FormInt("page"))
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	out.Total = total
	for _, v := range versions {
		av := &api.FleetVersion{Number: v.Number, Commit: v.Commit, Note: v.Note, Files: v.Files, When: v.When, ByName: v.ByName, Agent: v.Agent, ReviewedBy: v.ReviewedBy, Pull: v.Pull}
		if av.Files == nil {
			av.Files = []string{}
		}
		if av.ReviewedBy == nil {
			av.ReviewedBy = []string{}
		}
		if v.By != nil {
			av.By = convert.ToUser(ctx, v.By, ctx.Doer)
		}
		out.Versions = append(out.Versions, av)
	}
	pr, has, err := anorak_service.RestorePull(ctx, repo, ctx.Doer.ID)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	} else if has {
		out.WaitingRestore = &api.FleetDraftPull{Number: pr.Index, URL: repo.HTMLURL() + "/pulls/" + strconv.FormatInt(pr.Index, 10)}
	}
	ctx.JSON(http.StatusOK, out)
}

// CheckFleetRestore answers what a Restore of one of the fleet's versions would do
func CheckFleetRestore(ctx *context.APIContext) {
	// swagger:operation GET /admin/actions/fleet/restore admin adminCheckFleetRestore
	// ---
	// summary: What restoring one of the instance runner fleet's versions would do
	// description: As GET /admin/actions/fleet/promote answers for a draft, for runners/ put back as it was in the
	//   version. Nothing is written.
	// produces:
	// - application/json
	// parameters:
	// - name: commit
	//   in: query
	//   description: the version's commit
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/FleetPromoteCheck"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/FleetDraftError"
	//   "422":
	//     "$ref": "#/responses/FleetDraftError"
	c, err := anorak_service.CheckFleetRestore(ctx, ctx.Doer, ctx.FormString("commit"))
	if fleetDraftError(ctx, err) {
		return
	}
	ctx.JSON(http.StatusOK, apiFleetPromoteCheck(c))
}

// RestoreFleet puts runners/ back as it was in one of the fleet's versions
func RestoreFleet(ctx *context.APIContext) {
	// swagger:operation POST /admin/actions/fleet/restore admin adminRestoreFleet
	// ---
	// summary: Restore one of the instance runner fleet's versions, as a promote
	// description: One commit by you from production's head with runners/ as it was in the version (the rest of the
	//   repository left as it is), then what a promote does. Only while production is still what GET
	//   /admin/actions/fleet/restore answered. Nothing is lost, as the restore is a new version.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/RestoreFleetOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/FleetPromoteResult"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/FleetDraftError"
	//   "422":
	//     "$ref": "#/responses/FleetDraftError"
	form := web.GetForm[*api.RestoreFleetOption](ctx)
	out, err := anorak_service.RestoreFleet(ctx, &anorak_service.FleetRestoreInput{
		Doer: ctx.Doer, Commit: form.Commit, Base: form.Base, Note: form.Note,
		Confirmed: fleetConfirmed(form.ConfirmLimits, form.ConfirmCapacity), Reviewers: form.Reviewers, Teams: form.Teams,
	})
	if fleetDraftError(ctx, err) {
		return
	}
	ctx.JSON(http.StatusOK, apiFleetPromoted(out))
}

func fleetConfirmed(limits, capacity bool) int {
	confirmed := 0
	if limits {
		confirmed |= anorak_model.FleetNeedsLimits
	}
	if capacity {
		confirmed |= anorak_model.FleetNeedsCapacity
	}
	return confirmed
}

func apiFleetPromoteCheck(c *anorak_service.FleetPromoteCheck) *api.FleetPromoteCheck {
	out := &api.FleetPromoteCheck{
		Head: c.Head, Base: c.Base, Note: c.Note, Files: []*api.FleetPromoteFile{}, Confirms: []*api.FleetConfirm{},
		Notes: c.Notes, Version: c.Version, RunsHere: c.RunsHere, NotHere: c.NotHere,
	}
	for _, f := range c.Files {
		out.Files = append(out.Files, &api.FleetPromoteFile{Path: f.Path, From: f.From, Op: f.Op, Old: f.Old, New: f.New, Binary: f.Binary})
	}
	for _, n := range c.Confirms {
		out.Confirms = append(out.Confirms, &api.FleetConfirm{Need: n.Need, Text: n.Text})
	}
	if c.Review != nil {
		out.Review = &api.FleetPromoteReview{Approvals: c.Review.Approvals, Candidates: []*api.FleetReviewCandidate{}}
		for _, r := range c.Review.Candidates {
			out.Review.Candidates = append(out.Review.Candidates, &api.FleetReviewCandidate{ID: r.ID, Name: r.Name, Team: r.Team})
		}
	}
	return out
}

func apiFleetPromoted(p *anorak_service.FleetPromoted) *api.FleetPromoteResult {
	out := &api.FleetPromoteResult{
		Number: p.Number, URL: p.URL, Waiting: p.Waiting, Why: p.Why, Commit: p.Commit, Version: p.Version, RunsHere: p.RunsHere, NotHere: p.NotHere,
	}
	if p.Apply != nil {
		out.Apply = &api.FleetPromoteApply{State: p.Apply.State, Message: p.Apply.Message, Needs: p.Apply.Needs}
	}
	return out
}

// fleetDraftError answers a refused draft, promote or Restore, false for none
func fleetDraftError(ctx *context.APIContext, err error) bool {
	if err == nil {
		return false
	}
	res := &api.FleetDraftError{Message: err.Error()}
	status := http.StatusUnprocessableEntity
	pull := func(p *anorak_service.Promoted) *api.FleetDraftPull {
		if p == nil {
			return nil
		}
		return &api.FleetDraftPull{Number: p.Number, URL: p.URL}
	}
	var (
		stale     *anorak_service.ProposalStale
		exists    *anorak_service.DraftExists
		behind    *anorak_service.DraftBehind
		conflicts *anorak_service.DraftConflicts
		blocked   *anorak_service.PromoteBlocked
		waiting   *anorak_service.RestoreWaiting
		invalid   *anorak_service.ProposalInvalid
		field     *anorak_service.ProposalFieldError
	)
	needs, isNeeds := errors.AsType[anorak_service.ErrFleetNeedsConfirm](err)
	refused, isRefused := errors.AsType[anorak_service.FleetRefused](err)
	switch {
	case errors.Is(err, util.ErrNotExist):
		ctx.APIErrorNotFound(err.Error())
		return true
	case errors.Is(err, util.ErrPermissionDenied):
		ctx.APIError(http.StatusForbidden, err.Error())
		return true
	case errors.As(err, &stale):
		status, res.Stale, res.File, res.Message = http.StatusConflict, true, stale.File, stale.Message
	case errors.As(err, &exists):
		status, res.DraftExists = http.StatusConflict, true
	case errors.As(err, &behind):
		status, res.Behind = http.StatusConflict, true
	case errors.As(err, &conflicts):
		status, res.Conflicts = http.StatusConflict, conflicts.Files
	case errors.As(err, &blocked):
		status, res.Pull = http.StatusConflict, pull(blocked.Pull)
	case errors.As(err, &waiting):
		status, res.Pull = http.StatusConflict, pull(waiting.Pull)
	case isNeeds:
		res.Needs = anorak_service.FleetNeedsNames(needs.Needs)
	case isRefused:
		res.Problems = refused.Problems
	case errors.As(err, &invalid):
		for _, f := range invalid.Findings {
			res.Findings = append(res.Findings, &api.FleetFinding{File: f.File, Line: f.Line, Template: f.Node, Field: f.Field, Message: f.Message})
		}
	case errors.As(err, &field):
		res.Field = field.Field
	case errors.Is(err, util.ErrInvalidArgument),
		errors.As(err, new(*anorak_service.ChangesetError)),
		errors.As(err, new(*anorak_service.ProposalRefused)):
	default:
		ctx.APIErrorInternal(err)
		return true
	}
	ctx.JSON(status, res)
	return true
}
