// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"errors"
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplAgentsNewProject templates.TplName = "user/agents_new_project"

// newProjectRefusal is why the New project popup can't make a project of what it holds.
type newProjectRefusal struct {
	Refused string `json:"refused"`
}

// refuseProject answers a refusal in the popup's words; one of a name still being typed is no failed request.
func refuseProject(ctx *context.Context, err error, name string, typing bool) {
	refused, ok := errors.AsType[*anorak_service.AgentError](err)
	if !ok {
		ctx.ServerError("project", err)
		return
	}
	var text string
	switch refused.Code {
	case "name_taken":
		text = ctx.Locale.TrString("agents.project.err_name_taken", name)
	case "invalid", "address_taken", "repo_limit":
		text = ctx.Locale.TrString("agents.project.err_" + refused.Code)
	default: // switched off or not allowed since the page showed the way in
		text = ctx.Locale.TrString("agents.project.err_off")
	}
	status := refused.Status
	if typing {
		status = http.StatusOK
	}
	ctx.JSON(status, newProjectRefusal{Refused: text})
}

// canMakeProjects answers 404 to whom no page offers to make a project.
func canMakeProjects(ctx *context.Context) bool {
	can, err := anorak_service.CanMakeProjects(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("CanMakeProjects", err)
	} else if !can {
		ctx.NotFound(nil)
	}
	return can && err == nil
}

// AgentsNewProject is the New project popup's form.
func AgentsNewProject(ctx *context.Context) {
	if !canMakeProjects(ctx) {
		return
	}
	ctx.Data["Mark"] = anorak_model.AgentRepoMark{Project: true}
	ctx.Data["Colors"], ctx.Data["Icons"] = anorak_model.AgentRepoColors, anorak_model.AgentRepoIcons
	ctx.Data["Migrations"] = !setting.Repository.DisableMigrations
	ctx.HTML(http.StatusOK, tplAgentsNewProject)
}

// AgentsProjectAddress says what address a project of the name typed so far gets, or why it can't have that name.
func AgentsProjectAddress(ctx *context.Context) {
	if !canMakeProjects(ctx) {
		return
	}
	name := ctx.FormTrim("name")
	address, taken, err := anorak_service.ProjectAddress(ctx, ctx.Doer, name)
	if err != nil {
		refuseProject(ctx, err, name, true)
		return
	}
	line := ctx.Locale.TrString("agents.project.address", ctx.Doer.Name+"/"+address)
	if taken != "" {
		line = ctx.Locale.TrString("agents.project.address_taken", ctx.Doer.Name+"/"+taken, ctx.Doer.Name+"/"+address)
	}
	ctx.JSON(http.StatusOK, map[string]string{"line": line})
}

// AgentsNewProjectPost makes a project, opens it in the doer's task list and answers it as Home's prompt box lists it.
func AgentsNewProjectPost(ctx *context.Context) {
	name := ctx.FormTrim("name")
	made, err := anorak_service.MakeProject(ctx, ctx.Doer, anorak_service.NewProject{Name: name, Color: ctx.FormString("color"), Icon: ctx.FormString("icon")})
	if err != nil {
		refuseProject(ctx, err, name, false)
		return
	}
	if err := shared_anorak.SetSidebarOpen(ctx, made.ID, true); err != nil {
		ctx.ServerError("SetSidebarOpen", err)
		return
	}
	answer := struct {
		Link string         `json:"link"` // Home with it picked
		Repo *homeStartRepo `json:"repo"`
	}{Link: anorak_service.HomeRepoLink(made)}
	home, err := anorak_service.HomeRepoNamed(ctx, ctx.Doer, made.FullName())
	if err != nil {
		ctx.ServerError("HomeRepoNamed", err)
		return
	}
	if home != nil {
		setups, err := anorak_model.AgentRepoSetupsOf(ctx, ctx.Doer.ID, []int64{made.ID})
		if err != nil {
			ctx.ServerError("AgentRepoSetupsOf", err)
			return
		}
		repos, _, err := homeStartRepos(ctx, []*anorak_service.HomeRepo{home}, setups)
		if err != nil {
			ctx.ServerError("homeStartRepos", err)
			return
		}
		if len(repos) == 1 {
			answer.Repo = &repos[0]
		}
	}
	ctx.JSON(http.StatusCreated, answer)
}
