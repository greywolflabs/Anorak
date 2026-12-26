// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"errors"
	"slices"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/organization"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/setting"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// pullReviewsPerson is one person the Reviews run as picker offers, with their own approval option and reviewers.
type pullReviewsPerson struct {
	User       *user_model.User
	Role       string
	Mine       bool // the person looking, who alone can tick them
	Approves   bool
	Reviewers  []pullReviewer
	CantReview string // the engines of their reviewers that can't review pull requests yet
}

type pullReviewer struct {
	ID          int64
	Name        string
	Engine      agent.Engine
	OnServer    bool
	Label       string
	Ticked      bool
	EngineClass string
}

// pullReviewsData is the settings section of Settings → Agents → Host, drawn only while the switch is on.
func pullReviewsData(ctx *context.Context) error {
	if !setting.AnorakAgents.PullReviews || ctx.Data["AgentsEnabled"] != true {
		return nil
	}
	if err := ctx.Repo.Repository.LoadOwner(ctx); err != nil {
		return err
	}
	s, err := anorak_service.GetRepoPullReviews(ctx, ctx.Repo.Repository)
	if err != nil {
		return err
	}
	var people []*pullReviewsPerson
	for _, u := range []*user_model.User{s.RunAs, ctx.Doer} {
		if u == nil || slices.ContainsFunc(people, func(p *pullReviewsPerson) bool { return p.User.ID == u.ID }) {
			continue
		}
		p, err := pullReviewsPersonOf(ctx, u, s)
		if err != nil {
			return err
		}
		people = append(people, p)
	}
	selected := int64(0)
	switch {
	case s.RunAs != nil:
		selected = s.RunAs.ID
	case ctx.Repo.Repository.Owner.IsOrganization() || ctx.Repo.Repository.OwnerID == ctx.Doer.ID:
		selected = ctx.Doer.ID
	}
	ctx.Data["RepoPullReviews"] = map[string]any{"Settings": s, "People": people, "Selected": selected}
	return nil
}

func pullReviewsPersonOf(ctx *context.Context, u *user_model.User, s *anorak_service.PullReviewSettings) (*pullReviewsPerson, error) {
	repo := ctx.Repo.Repository
	owner := repo.OwnerID == u.ID
	if !owner && repo.Owner.IsOrganization() {
		var err error
		if owner, err = organization.IsOrganizationOwner(ctx, repo.OwnerID, u.ID); err != nil {
			return nil, err
		}
	}
	p := &pullReviewsPerson{User: u, Role: ctx.Locale.TrString("repo.settings.collaboration.admin"), Mine: u.ID == ctx.Doer.ID}
	if owner {
		p.Role = ctx.Locale.TrString("repo.issues.role.owner")
	}
	saved := s.RunAs != nil && s.RunAs.ID == u.ID
	p.Approves = saved && s.CountApproval
	profiles, err := anorak_model.ListAgentProfiles(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	lists, err := anorak_service.GetAgentLists(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	choices, err := anorak_service.UserModelChoices(ctx, u)
	if err != nil {
		return nil, err
	}
	shown := lists.Reviewers
	if !p.Mine { // what the REST read gives any repo admin: the ticked ones, never the rest of the person's list
		shown = nil
		if saved {
			for _, r := range s.Reviewers {
				shown = append(shown, r.ID)
			}
		}
	}
	var cant []string
	for _, id := range shown {
		i := slices.IndexFunc(profiles, func(a *anorak_model.AgentProfile) bool { return a.ID == id })
		if i < 0 {
			continue
		}
		a := profiles[i]
		if !agent.ReviewsPulls(a.Engine) { // fail closed: not offered, named under the boxes
			if name := agent.EngineDisplay(a.Engine); !slices.Contains(cant, name) {
				cant = append(cant, name)
			}
			continue
		}
		e, _ := agent.EngineByName(a.Engine)
		p.Reviewers = append(p.Reviewers, pullReviewer{
			ID: a.ID, Name: a.Name, Engine: e, OnServer: a.ModelServer != "", EngineClass: "agent-eng-" + a.Engine,
			Label:  agent.EngineDisplay(a.Engine) + " · " + reviewerModel(ctx, a, choices),
			Ticked: saved && slices.ContainsFunc(s.Reviewers, func(r *anorak_model.AgentProfile) bool { return r.ID == a.ID }),
		})
	}
	p.CantReview = strings.Join(cant, ", ")
	return p, nil
}

// reviewerModel is the agent's model as the pickers name it: the listed name, else its ID, else the engine's default.
func reviewerModel(ctx *context.Context, a *anorak_model.AgentProfile, choices []anorak_service.EngineChoices) string {
	c := anorak_service.ChoicesFor(choices, a.Engine)
	models := c.Models
	if a.ModelServer != "" {
		models = nil
		for _, g := range c.Groups {
			if strings.EqualFold(g.Server, a.ModelServer) && g.Source == a.ModelServerSource {
				models = g.Models
			}
		}
	}
	i := slices.IndexFunc(models, func(m anorak_service.ModelChoice) bool {
		return a.Model != "" && m.ID == a.Model || a.Model == "" && m.Default
	})
	if i >= 0 {
		return models[i].Name
	}
	return cmp.Or(a.Model, ctx.Locale.TrString("agents.models.pick_default"))
}

// RepoAgentPullReviewsPost saves the section. The reviewers and the approval option are read only from the person
// who is, or with this save becomes, the person reviews run as: the page disables them for anyone else.
func RepoAgentPullReviewsPost(ctx *context.Context) {
	if !setting.AnorakAgents.PullReviews {
		ctx.NotFound(nil)
		return
	}
	link := ctx.Repo.RepoLink + "/settings/agents"
	s, err := anorak_service.GetRepoPullReviews(ctx, ctx.Repo.Repository)
	if err != nil {
		ctx.ServerError("GetRepoPullReviews", err)
		return
	}
	on, skip, commits := ctx.FormBool("enabled"), ctx.FormBool("skip_drafts"), ctx.FormBool("review_new_commits")
	change := &anorak_service.PullReviewChange{Enabled: &on, SkipDrafts: &skip, ReviewNewCommits: &commits}
	runAs, was := ctx.FormInt64("run_as"), ctx.FormInt64("run_as_was")
	change.Was = &was // a takeover since the page loaded refuses the save as stale
	switch {
	case runAs == ctx.Doer.ID && was != runAs:
		change.RunAs = ctx.Doer
	case runAs != 0 && runAs != was: // only the person looking may be picked: the service refuses anyone else by name
		u, err := user_model.GetUserByID(ctx, runAs)
		if user_model.IsErrUserNotExist(err) {
			u, err = user_model.NewGhostUser(), nil
		}
		if err != nil {
			ctx.ServerError("GetUserByID", err)
			return
		}
		change.RunAs = u
	}
	if change.RunAs == ctx.Doer || change.RunAs == nil && was == ctx.Doer.ID {
		approves := ctx.FormBool("count_approval")
		change.CountApproval = &approves
		var ids []int64
		for _, v := range ctx.FormStrings("reviewers") {
			id, _ := strconv.ParseInt(v, 10, 64) // 0 is refused as no reviewer of theirs
			ids = append(ids, id)
		}
		same, err := sameReviewers(ctx, ids, s.Reviewers)
		if err != nil {
			ctx.ServerError("sameReviewers", err)
			return
		}
		if change.RunAs != nil || !same { // the same ticks keep any the person has since taken out of their list
			change.Reviewers = &ids
		}
	}
	err = anorak_service.SetRepoPullReviews(ctx, ctx.Doer, ctx.Repo.Repository, change)
	if agentErr, ok := errors.AsType[*anorak_service.AgentError](err); ok {
		ctx.Flash.Error(agentErr.Msg)
		ctx.JSONRedirect(link)
		return
	}
	if err != nil {
		ctx.ServerError("SetRepoPullReviews", err)
		return
	}
	ctx.Flash.Success(ctx.Tr("repo.settings.update_settings_success"))
	ctx.JSONRedirect(link)
}

// sameReviewers reports whether the ticks are the saved reviewers the page offered the person: those still in their
// Reviewers list, on an engine that reviews pull requests.
func sameReviewers(ctx *context.Context, ids []int64, saved []*anorak_model.AgentProfile) (bool, error) {
	lists, err := anorak_service.GetAgentLists(ctx, ctx.Doer.ID)
	if err != nil {
		return false, err
	}
	offered := slices.DeleteFunc(slices.Clone(saved), func(p *anorak_model.AgentProfile) bool {
		return !slices.Contains(lists.Reviewers, p.ID) || !agent.ReviewsPulls(p.Engine)
	})
	return len(ids) == len(offered) && !slices.ContainsFunc(offered, func(p *anorak_model.AgentProfile) bool { return !slices.Contains(ids, p.ID) }), nil
}
