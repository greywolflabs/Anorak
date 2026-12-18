// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/url"
	"slices"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/organization"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/modules/setting"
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

// pipelinesEmpty is the Pipelines tab of a code repo that links no pipeline repo: where Anorak pipelines live, and for
// its admins the ways to get one.
type pipelinesEmpty struct {
	CanLink    bool   // repository admins link
	MakeLink   string // New repository with Pipeline picked, which comes back here to link it; "" when they can't make one it may link
	SharedLink string // Use a single shared pipeline
}

// setPipelinesEmpty fills the tab of a code repo that links no pipeline repo.
func setPipelinesEmpty(ctx *context.Context) bool {
	code := ctx.Repo.Repository
	e := &pipelinesEmpty{CanLink: ctx.IsSigned && anorak_service.CanEditTriggers(ctx.Repo.Permission, code)}
	if e.CanLink {
		e.SharedLink = code.Link() + "/pipelines/shared/new"
		var ok bool
		if e.MakeLink, ok = makeOneLink(ctx, code); !ok {
			return false
		}
		if !setLinkMenu(ctx) {
			return false
		}
	}
	ctx.Data["PipelinesEmpty"] = e
	return true
}

// makeOneLink is Make one: New repository with Pipeline picked, under the code repo's owner, named <name>-pipelines,
// private when the code is, and back here to link it. "" when the doer can't make a repository the code repo may link.
func makeOneLink(ctx *context.Context, code *repo_model.Repository) (string, bool) {
	if err := code.LoadOwner(ctx); err != nil {
		ctx.ServerError("LoadOwner", err)
		return "", false
	}
	q := url.Values{"repo_type": {"pipeline"}, "repo_name": {code.Name + "-pipelines"}, "auto_init": {"1"}, "link_to": {strconv.FormatInt(code.ID, 10)}}
	if code.IsPrivate {
		q.Set("private", "1")
	}
	owner := code.Owner
	switch {
	case owner.ID == ctx.Doer.ID:
	case owner.IsOrganization():
		can := ctx.Doer.IsAdmin
		if !can {
			var err error
			if can, err = organization.OrgFromUser(owner).CanCreateOrgRepo(ctx, ctx.Doer.ID); err != nil {
				ctx.ServerError("CanCreateOrgRepo", err)
				return "", false
			}
		}
		if !can {
			return "", true
		}
		q.Set("org", strconv.FormatInt(owner.ID, 10))
	default: // someone else's own repository: a repository made under the doer's name couldn't be linked to it
		return "", true
	}
	if !repo_model.CanCreateRepoIn(ctx, ctx.Doer, owner) {
		return "", true
	}
	return setting.AppSubURL + "/repo/create?" + q.Encode(), true
}

// linkChoice is a pipeline repo Link offers, Open when the page was opened to link it (?link=, Make one's way back).
type linkChoice struct {
	Repo *repo_model.Repository
	Open bool
}

// setLinkMenu fills Link one you have / Link another for the code repo's admins: the pipeline repos they may link that
// aren't linked yet, each linked through Settings › Pipelines' confirm, which comes back to this tab.
func setLinkMenu(ctx *context.Context) bool {
	code := ctx.Repo.Repository
	if code.IsArchived || !ctx.IsSigned || !anorak_service.CanEditTriggers(ctx.Repo.Permission, code) {
		return true
	}
	linkable, err := anorak_service.LinkableCIRepos(ctx, ctx.Doer, code)
	if err != nil {
		ctx.ServerError("LinkableCIRepos", err)
		return false
	}
	links, err := anorak_model.ListCILinks(ctx, code.ID)
	if err != nil {
		ctx.ServerError("ListCILinks", err)
		return false
	}
	want := ctx.FormString("link")
	choices := []linkChoice{}
	for _, r := range linkable {
		if !slices.ContainsFunc(links, func(l *repo_model.Repository) bool { return l.ID == r.ID }) {
			choices = append(choices, linkChoice{Repo: r, Open: want != "" && strings.EqualFold(r.FullName(), want)})
		}
	}
	ctx.Data["PipelineLinkMenu"] = map[string]any{"Choices": choices, "Post": code.Link() + "/settings/pipelines/link?from=pipelines&ci_repo_id="}
	return true
}
