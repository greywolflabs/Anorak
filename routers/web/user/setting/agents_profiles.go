// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"net/http"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	api "gitea.dev/modules/structs"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// The Your agents card of Settings → Agents, which writes
// through these routes in the REST routes' shapes.

// agentProfilesTexts are the card's texts, each under agents.profiles.<name>.
var agentProfilesTexts = []string{
	"badge_default", "badge_coding", "badge_reviewer", "badge_none", "badge_new", "badge_no_reviews", "details", "details_help", "no_agents",
	"name", "engine", "model", "model_sign_in", "model_yours", "model_admin", "model_no_answer", "model_checked", "effort", "effort_none", "effort_none_help", "engines_own", "engines_list", "instructions", "instructions_placeholder", "count", "duplicate", "delete",
	"new_name", "copy_name", "name_needed", "name_too_long", "name_taken", "coding", "coding_help", "reviewers",
	"reviewers_help", "add", "add_to_coding", "add_to_reviewers", "add_agents", "add_models", "at_limit", "move_up",
	"move_down", "remove_coding", "remove_reviewers", "used_in", "used_coding", "used_reviewers", "summary_new_one",
	"summary_new_other", "summary_edited_one", "summary_edited_other", "summary_coding", "summary_reviewers",
	"saved", "not_saved", "no_engines", "model_filter", "model_none", "effort_filter", "delete_header", "delete_used_in",
	"delete_not_used", "delete_coding", "delete_reviewers", "delete_becomes_default", "delete_next_agent",
	"delete_next_reviewer", "delete_leaves", "delete_empty", "delete_empty_reviewers", "delete_messages",
	"delete_last", "delete_tasks_one", "delete_tasks_other", "ordinal_one", "ordinal_two", "ordinal_few", "ordinal_other",
	"delete_repo_coding", "delete_repo_reviewers_one", "delete_repo_reviewers_other", "delete_repo_reviewers_empty",
	"delete_repo_pull_reviews",
}

// agentProfilesCard is the card's state: the doer's agents, oldest first, and their lists.
type agentProfilesCard struct {
	Agents []*api.AgentProfile `json:"agents"`
	Lists  api.AgentLists      `json:"lists"`
}

// agentProfilesState reads the card's state after giving starter agents to someone who has none.
func agentProfilesState(ctx *context.Context) (*agentProfilesCard, error) {
	profiles, err := anorak_service.ListAgentProfiles(ctx, ctx.Doer)
	if err != nil {
		return nil, err
	}
	lists, err := anorak_service.GetAgentLists(ctx, ctx.Doer.ID)
	if err != nil {
		return nil, err
	}
	card := &agentProfilesCard{Agents: make([]*api.AgentProfile, 0, len(profiles)), Lists: api.AgentLists{Coding: lists.Coding, Reviewers: lists.Reviewers}}
	for _, p := range profiles {
		card.Agents = append(card.Agents, common.ToAPIAgentProfile(p))
	}
	return card, nil
}

func writeAgentProfilesState(ctx *context.Context) {
	card, err := agentProfilesState(ctx)
	if err != nil {
		ctx.ServerError("agentProfilesState", err)
		return
	}
	ctx.JSON(http.StatusOK, card)
}

// agentCardForm is what the card saves: the agents it changed or added (new ones with negative IDs) and the lists it changed.
type agentCardForm struct {
	Agents []struct {
		ID           int64  `json:"id"`
		Name         string `json:"name"`
		Engine       string `json:"engine"`
		Model        string `json:"model"`
		Effort       string `json:"effort"`
		ModelServer  string `json:"model_server"`
		ServerSource string `json:"model_server_source"`
		Instructions string `json:"instructions"`
	} `json:"agents"`
	Lists struct {
		Coding    *[]int64 `json:"coding"`
		Reviewers *[]int64 `json:"reviewers"`
	} `json:"lists"` // a list the card didn't change is left out
}

// AgentProfilesPost saves the card at once and answers its new state.
func AgentProfilesPost(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	form, ok := common.DecodeAgentBodyOf[agentCardForm](ctx.Base, anorak_service.MaxAgentCardBytes)
	if !ok {
		return
	}
	card := &anorak_service.AgentCard{Coding: form.Lists.Coding, Reviewers: form.Lists.Reviewers}
	for _, a := range form.Agents {
		card.Agents = append(card.Agents, &anorak_model.AgentProfile{
			ID: a.ID, Name: a.Name, Engine: a.Engine, Model: a.Model, Effort: a.Effort, ModelServer: a.ModelServer, ModelServerSource: a.ServerSource, Instructions: a.Instructions,
		})
	}
	if err := anorak_service.SaveAgentCard(ctx, ctx.Doer.ID, card); err != nil {
		if !common.AgentRefusal(ctx.Base, err) {
			ctx.ServerError("SaveAgentCard", err)
		}
		return
	}
	writeAgentProfilesState(ctx)
}

// AgentProfileUses says where one of the doer's agents is used, with the card's current state, from which the delete
// dialog tells what happens in each list.
func AgentProfileUses(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	id := ctx.PathParamInt64("id")
	uses, err := anorak_service.GetAgentProfileUses(ctx, ctx.Doer.ID, id)
	if err != nil {
		if !common.AgentRefusal(ctx.Base, err) {
			ctx.ServerError("GetAgentProfileUses", err)
		}
		return
	}
	card, err := agentProfilesState(ctx)
	if err != nil {
		ctx.ServerError("agentProfilesState", err)
		return
	}
	uses.Coding, uses.Reviewers = slices.Index(card.Lists.Coding, id)+1, slices.Index(card.Lists.Reviewers, id)+1 // the places from the same read as the state
	answerUses(ctx, uses, card)
}

// agentUses is where an agent is used as the delete dialog shows it: the REST shape, with the repositories named.
type agentUses struct {
	*api.AgentProfileUses
	Repos []agentRepoUse `json:"repos"`
}

type agentRepoUse struct {
	Repository    string  `json:"repository"`
	Coding        bool    `json:"coding"`
	Reviewer      bool    `json:"reviewer"`
	ReviewersLeft []int64 `json:"reviewers_left"`
	PullReviews   bool    `json:"pull_reviews,omitzero"`
}

func answerUses(ctx *context.Context, uses *anorak_service.AgentProfileUses, card *agentProfilesCard) {
	named, repos, err := anorak_service.NamedRepoUses(ctx, ctx.Doer, uses.Repos)
	if err != nil {
		ctx.ServerError("NamedRepoUses", err)
		return
	}
	out := &agentUses{AgentProfileUses: common.ToAPIAgentProfileUses(uses), Repos: make([]agentRepoUse, 0, len(named))}
	for _, u := range named {
		out.Repos = append(out.Repos, agentRepoUse{Repository: repos[u.RepoID].FullName(), Coding: u.Coding, Reviewer: u.Reviewer, ReviewersLeft: u.ReviewersLeft, PullReviews: u.PullReviews})
	}
	ctx.JSON(http.StatusOK, map[string]any{"uses": out, "state": card})
}

func writeUsesAndState(ctx *context.Context, uses *anorak_service.AgentProfileUses) {
	card, err := agentProfilesState(ctx)
	if err != nil {
		ctx.ServerError("agentProfilesState", err)
		return
	}
	answerUses(ctx, uses, card)
}

// AgentProfileDeletePost deletes one of the doer's agents and answers where it was used and the card's new state.
func AgentProfileDeletePost(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	uses, err := anorak_service.DeleteAgentProfile(ctx, ctx.Doer.ID, ctx.PathParamInt64("id"))
	if err != nil {
		if !common.AgentRefusal(ctx.Base, err) {
			ctx.ServerError("DeleteAgentProfile", err)
		}
		return
	}
	writeUsesAndState(ctx, uses)
}
