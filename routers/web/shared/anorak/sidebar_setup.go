// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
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
)

// linkChoice is the links the person picked for the repo: its own choice, else their starting set, else the shipped
// links. It may name parts the repo lacks or the person may not open, which chosenLinks leaves out.
func linkChoice(setups map[int64]*anorak_model.AgentRepoSetup, repoID int64) []string {
	if r := setups[repoID]; r != nil && r.LinksSet {
		return r.Links
	}
	if r := setups[0]; r != nil && r.LinksSet {
		return r.Links
	}
	return shippedLinks
}

// chosenLinks are the parts the choice ticks, in the parts' own order.
func chosenLinks(parts []SidebarLink, choice []string) []SidebarLink {
	return slices.DeleteFunc(parts, func(l SidebarLink) bool { return !slices.Contains(choice, l.Key) })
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

func pageSetups(ctx *context.Context) (map[int64]*anorak_model.AgentRepoSetup, error) {
	return anorak_model.AgentRepoSetupsOf(ctx, ctx.Doer.ID, []int64{ctx.Repo.Repository.ID})
}

func pageLinkChoice(ctx *context.Context) ([]string, error) {
	setups, err := pageSetups(ctx)
	if err != nil {
		return nil, err
	}
	return linkChoice(setups, ctx.Repo.Repository.ID), nil
}

// SidebarSetupOf reads the page's repo's "+" popup for the doer.
func SidebarSetupOf(ctx *context.Context) (*SidebarSetup, error) {
	repo := ctx.Repo.Repository
	runs, err := sidebarRuns(ctx)
	if err != nil {
		return nil, err
	}
	parts, err := sidebarParts(ctx, repo, ctx.Repo.Permission, "", runs)
	if err != nil {
		return nil, err
	}
	setups, err := pageSetups(ctx)
	if err != nil {
		return nil, err
	}
	choice := linkChoice(setups, repo.ID)
	setup := &SidebarSetup{
		Name: repo.Name, Mark: setups[repo.ID].Mark(), Colors: anorak_model.AgentRepoColors, Icons: anorak_model.AgentRepoIcons,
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

// ToggleSidebarLink ticks (on) or unticks the part key for the page's repo, keeping the ticks of the parts it doesn't
// show now.
func ToggleSidebarLink(ctx *context.Context, key string, on bool) error {
	choice, err := pageLinkChoice(ctx)
	if err != nil {
		return err
	}
	links := make([]string, 0, len(allLinks))
	for _, k := range allLinks { // known keys alone, in the sidebar's order
		if k == key && on || k != key && slices.Contains(choice, k) {
			links = append(links, k)
		}
	}
	return anorak_model.SaveAgentRepoLinks(ctx, ctx.Doer.ID, ctx.Repo.Repository.ID, links)
}

// CopySidebarLinksToAll makes the page's repo's links the doer's starting set, for every repo.
func CopySidebarLinksToAll(ctx *context.Context) error {
	choice, err := pageLinkChoice(ctx)
	if err != nil {
		return err
	}
	return anorak_model.CopyAgentRepoLinksToAll(ctx, ctx.Doer.ID, slices.DeleteFunc(slices.Clone(choice), func(k string) bool { return !KnownSidebarLink(k) }))
}

// ResetSidebarSetup gives the page's repo the links Anorak ships with, whatever the doer's starting set, and takes
// its colour and icon back to grey and the plain repo icon.
func ResetSidebarSetup(ctx *context.Context) error {
	return anorak_model.ResetAgentRepoSetup(ctx, ctx.Doer.ID, ctx.Repo.Repository.ID, shippedLinks)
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
