// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	gocontext "context"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	unit_model "gitea.dev/models/unit"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

var (
	shippedLinks = []string{"code", "issues", "pulls", "pipelines", "drive", "memory", "saved", "shell"} // what a repo shows until its "+" changes it
	addableLinks = []string{"projects", "releases", "packages", "activity", "wiki", "settings"}
	allLinks     = slices.Concat(shippedLinks, addableLinks)
	projectLinks = []string{"code", "drive", "memory", "saved", "shell", "settings"} // "code" is its Files
)

// linkChoice is the links the person picked for the repo: its own choice, else their starting set, else the shipped
// links. It may name parts the repo lacks or the person may not open, which chosenLinks leaves out. The starting set is
// made for repos, so a project keeps its Files whatever it says.
func linkChoice(setups map[int64]*anorak_model.AgentRepoSetup, repoID int64) []string {
	repo := setups[repoID]
	if repo != nil && repo.LinksSet {
		return repo.Links
	}
	if r := setups[0]; r != nil && r.LinksSet {
		if repo.ProjectName() != "" && !slices.Contains(r.Links, "code") {
			return append([]string{"code"}, r.Links...)
		}
		return r.Links
	}
	return shippedLinks
}

// chosenLinks are the parts the choice ticks, in the choice's order. It reuses parts.
func chosenLinks(parts []SidebarLink, choice []string) []SidebarLink {
	chosen := slices.DeleteFunc(parts, func(l SidebarLink) bool { return !slices.Contains(choice, l.Key) })
	slices.SortFunc(chosen, func(a, b SidebarLink) int {
		return cmp.Compare(slices.Index(choice, a.Key), slices.Index(choice, b.Key))
	})
	return chosen
}

// SidebarSetupLink is a part of the repo in its "+" popup, ticked when the sidebar shows it.
type SidebarSetupLink struct {
	SidebarLink
	On bool
}

// SidebarSetup is the page's repo's "+" popup: its colour and icon, the doer's pick marked, and the parts the doer
// may open, each with its tick.
type SidebarSetup struct {
	Name          string
	Mark          anorak_model.AgentRepoMark
	Colors, Icons []string
	Links         []SidebarSetupLink
}

// sidebarRuns reports whether the doer may run the repo's agents, which its terminal needs.
func sidebarRuns(ctx *context.Context) (bool, error) {
	if !ctx.Repo.Repository.UnitEnabled(ctx, unit_model.TypeAgents) {
		return false, nil
	}
	return anorak_service.CanRunAgents(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository)
}

// SidebarSetupOf reads the page's repo's "+" popup for the doer.
func SidebarSetupOf(ctx *context.Context) (*SidebarSetup, error) {
	repo := ctx.Repo.Repository
	runs, err := sidebarRuns(ctx)
	if err != nil {
		return nil, err
	}
	setups, err := anorak_model.AgentRepoSetupsOf(ctx, ctx.Doer.ID, []int64{repo.ID})
	if err != nil {
		return nil, err
	}
	project := setups[repo.ID].ProjectName()
	parts, err := sidebarParts(ctx, repo, project != "", ctx.Repo.Permission, "", runs)
	if err != nil {
		return nil, err
	}
	choice := linkChoice(setups, repo.ID)
	setup := &SidebarSetup{
		Name: cmp.Or(project, repo.Name), Mark: setups[repo.ID].Mark(), Colors: anorak_model.AgentRepoColors, Icons: anorak_model.AgentRepoIcons,
		Links: make([]SidebarSetupLink, 0, len(parts)),
	}
	for _, l := range parts {
		setup.Links = append(setup.Links, SidebarSetupLink{SidebarLink: l, On: slices.Contains(choice, l.Key)})
	}
	return setup, nil
}

// KnownSidebarLink reports whether key names a part the sidebar can link to.
func KnownSidebarLink(key string) bool {
	return slices.Contains(allLinks, key)
}

// changeSidebarLinks gives change the links the page's repo has for the doer, known keys alone, in their order. The
// doer's changes to their layout run one at a time, so none is lost in another.
func changeSidebarLinks(ctx *context.Context, change func(ctx gocontext.Context, links []string) error) error {
	repoID := ctx.Repo.Repository.ID
	return anorak_service.LockAgentLayout(ctx, ctx.Doer.ID, func(lockCtx gocontext.Context) error {
		setups, err := anorak_model.AgentRepoSetupsOf(lockCtx, ctx.Doer.ID, []int64{repoID})
		if err != nil {
			return err
		}
		return change(lockCtx, anorak_service.KnownLayoutNames(allLinks, linkChoice(setups, repoID)))
	})
}

// ToggleSidebarLink ticks (on) the part key for the page's repo, at the end, or unticks it. The others keep their order,
// the parts the repo doesn't show now too.
func ToggleSidebarLink(ctx *context.Context, key string, on bool) error {
	return changeSidebarLinks(ctx, func(lockCtx gocontext.Context, links []string) error {
		if !on {
			links = slices.DeleteFunc(links, func(k string) bool { return k == key })
		} else if !slices.Contains(links, key) {
			links = append(links, key)
		}
		return anorak_model.SaveAgentRepoLinks(lockCtx, ctx.Doer.ID, ctx.Repo.Repository.ID, links)
	})
}

// MoveSidebarLinks puts the links a page showed in the order it sent, by the layout's move rule. It ticks nothing: a key
// that isn't ticked any more is left out.
func MoveSidebarLinks(ctx *context.Context, shown []string) error {
	return changeSidebarLinks(ctx, func(lockCtx gocontext.Context, links []string) error {
		links = anorak_service.MoveLayoutOrder(links, anorak_service.KnownLayoutNames(links, shown))
		return anorak_model.SaveAgentRepoLinks(lockCtx, ctx.Doer.ID, ctx.Repo.Repository.ID, links)
	})
}

// CopySidebarLinksToAll makes the page's repo's links, in their order, the doer's starting set, for every repo.
func CopySidebarLinksToAll(ctx *context.Context) error {
	return changeSidebarLinks(ctx, func(lockCtx gocontext.Context, links []string) error {
		return anorak_model.CopyAgentRepoLinksToAll(lockCtx, ctx.Doer.ID, links)
	})
}

// ResetSidebarSetup gives the page's repo the links Anorak ships with, whatever the doer's starting set, and takes
// its colour and icon back to grey and the plain repo icon.
func ResetSidebarSetup(ctx *context.Context) error {
	return anorak_service.LockAgentLayout(ctx, ctx.Doer.ID, func(lockCtx gocontext.Context) error {
		return anorak_model.ResetAgentRepoSetup(lockCtx, ctx.Doer.ID, ctx.Repo.Repository.ID, shippedLinks)
	})
}

// MarkSidebarRepo gives the page's repo the colour or icon named, false when neither names one Anorak has.
func MarkSidebarRepo(ctx *context.Context, color, icon string) (bool, error) {
	switch {
	case color != "" && icon == "" && slices.Contains(anorak_model.AgentRepoColors, color):
		return true, anorak_model.SaveAgentRepoColor(ctx, ctx.Doer.ID, ctx.Repo.Repository.ID, color)
	case icon != "" && color == "" && slices.Contains(anorak_model.AgentRepoIcons, icon):
		return true, anorak_model.SaveAgentRepoIcon(ctx, ctx.Doer.ID, ctx.Repo.Repository.ID, icon)
	}
	return false, nil
}
