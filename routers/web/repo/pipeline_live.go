// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/url"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/anorak/putlive"
	"gitea.dev/models/unit"
	"gitea.dev/modules/log"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// liveBar is what the save bar of a page on production shows a person whose Save puts changes live: production's
// version, their unsaved changes kept on the server, and their requests for review still open.
type liveBar struct {
	Repo         string `json:"repo"`         // the pipeline repository, as the editors' changeset names it
	Branch       string `json:"branch"`       // its default branch
	UnsavedLink  string `json:"unsaved_link"` // the unsaved-changes routes' base
	UndoLink     string `json:"undo_link"`
	HistoryLink  string `json:"history_link"`
	SettingsLink string `json:"settings_link"` // Settings › Pipelines, where Needs a review is turned on
	Head         string `json:"head"`          // production's commit the page shows
	Version      int    `json:"version,omitempty"`
	SavedUnix    int64  `json:"saved_unix,omitempty"`
	SavedBy      string `json:"saved_by,omitempty"`
	SavedByYou   bool   `json:"saved_by_you,omitempty"`
	CanSave      bool   `json:"can_save"`           // else Save and ask
	Why          string `json:"why,omitempty"`      // why Save can't put changes live
	CanAsk       bool   `json:"can_ask"`            // pull requests are on
	Linked       int    `json:"linked"`             // the repositories a save puts this live in
	TryLink      string `json:"try_link,omitempty"` // Try first, when the person may run it in some code repo
	FilesLink    string `json:"files_link"`         // POST: a new file's draft, which checks its path is free
	DraftBranch  string `json:"draft_branch"`       // their old draft's branch, whose browser-kept edits the page moves here
	*anorak_service.UnsavedPage
	OldDrafts []*anorak_service.OldDraft   `json:"old_drafts"` // branches to take in: their old draft, then taken-back asks
	Asks      []*anorak_service.AskWaiting `json:"asks"`
}

// liveOn is the page's live bar, read once per request and handed to the page as PipelineLive; nil when it can't be read.
func (s *pipelineSite) liveOn(ctx *context.Context, ref anorak_service.PipelineRef, file string) *liveBar {
	if !s.liveDone {
		s.liveDone = true
		var err error
		if s.live, err = s.liveBarFor(ctx, ref, file); err != nil {
			log.Error("live bar of %s in %s: %v", ctx.Doer.Name, s.Repo.FullName(), err)
			s.live = nil
		}
		if s.live != nil {
			ctx.Data["PipelineLive"] = s.live
		}
	}
	return s.live
}

// liveBarFor fills the save bar of a page on production for a person who saves their own changes here.
func (s *pipelineSite) liveBarFor(ctx *context.Context, ref anorak_service.PipelineRef, file string) (*liveBar, error) {
	b := &liveBar{
		Repo: s.Repo.FullName(), Branch: s.Repo.DefaultBranch,
		UnsavedLink: s.Post("unsaved"), UndoLink: s.Post("undo"), FilesLink: s.Post("files"), HistoryLink: s.Link + "/history", SettingsLink: s.Repo.Link() + "/settings/pipelines",
		Head: ref.Commit, CanAsk: s.Repo.UnitEnabled(ctx, unit.TypePullRequests), DraftBranch: putlive.DraftBranch(ctx.Doer.ID),
	}
	var err error
	if b.Why, err = anorak_service.SaveBlockedByRule(ctx, s.Perm, s.Repo); err != nil {
		return nil, err
	}
	b.CanSave = b.Why == ""
	users, err := anorak_model.ListCILinkUsers(ctx, s.Repo.ID)
	if err != nil {
		return nil, err
	}
	b.Linked = len(users)
	if repos, err := anorak_service.TryRepos(ctx, ctx.Doer, s.Repo); err != nil {
		return nil, err
	} else if len(repos) > 0 {
		b.TryLink = s.Post("unsaved/try")
		if s.Code != nil { // its run opens back on this tab
			b.TryLink += "?code=" + url.QueryEscape(s.Code.FullName())
		}
	}
	if b.UnsavedPage, err = anorak_service.LoadUnsavedPage(ctx, ctx.Doer, s.Repo, file); err != nil {
		return nil, err
	}
	list, err := anorak_service.ListUnsaved(ctx, ctx.Doer, s.Repo)
	if err != nil {
		return nil, err
	}
	b.OldDrafts = []*anorak_service.OldDraft{}
	if list.OldDraft != nil {
		b.OldDrafts = append(b.OldDrafts, list.OldDraft)
	}
	b.OldDrafts = append(b.OldDrafts, list.TakenBack...)
	if b.Asks, err = anorak_service.OpenAsks(ctx, ctx.Doer, s.Repo); err != nil {
		return nil, err
	}
	if b.Asks == nil {
		b.Asks = []*anorak_service.AskWaiting{}
	}
	v, err := anorak_service.ProductionVersion(ctx, s.Repo)
	if err != nil || v == nil {
		return b, err
	}
	b.Version, b.SavedUnix, b.SavedBy = v.Number, v.When.Unix(), v.ByName
	if v.Agent != "" {
		b.SavedBy = ctx.Locale.TrString("repo.pipelines_versions_agent_for", v.Agent, v.ByName)
	}
	b.SavedByYou = v.Agent == "" && v.By != nil && v.By.ID == ctx.Doer.ID
	return b, nil
}
