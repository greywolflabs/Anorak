// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// AgentRepoSetup is how a person set up one repository in their sidebar, from its "+"
//: the links it shows, and its colour and icon
//. The row with RepoID 0 is the person's own starting set,
// which "Copy links to all" saves and every repository without a choice of its own shows.
type AgentRepoSetup struct {
	ID          int64              `xorm:"pk autoincr"`
	UserID      int64              `xorm:"UNIQUE(user_repo) NOT NULL"`
	RepoID      int64              `xorm:"UNIQUE(user_repo) INDEX NOT NULL"`
	LinksSet    bool               `xorm:"NOT NULL DEFAULT false"`          // false: the starting set applies
	Links       []string           `xorm:"TEXT JSON"`                       // the ticked parts' keys, in the person's order
	Color       string             `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"` // a name of AgentRepoColors, "" until picked
	Icon        string             `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"` // a name of AgentRepoIcons, "" until picked
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`

	Project *Project `xorm:"-"` // the repository's, nil for a code repository
}

// The colours and icons a person can give a repo, by the names stored: themes pick each colour's shade, and the icons
// are octicons. The first of each is what a repo shows until picked; a project shows projectIcon.
var (
	AgentRepoColors = []string{"grey", "blue", "teal", "green", "yellow", "orange", "pink", "purple"}
	AgentRepoIcons  = []string{"repo", "rocket", "package", "server", "globe", "device-mobile", "beaker", "book", "workflow", "zap", "star", "home", "comment"}
)

const projectIcon = "comment"

// AgentRepoMark is the colour and icon a person gave a repo; a name Anorak no longer has counts as not picked.
type AgentRepoMark struct {
	Color, Icon string
	Project     bool // a project, whose icon until picked is the speech bubble wherever it shows
}

// ColorName is the colour's name, grey until picked.
func (m AgentRepoMark) ColorName() string {
	if slices.Contains(AgentRepoColors, m.Color) {
		return m.Color
	}
	return AgentRepoColors[0]
}

// IconName is the icon's name, the plain repo or a project's speech bubble until picked.
func (m AgentRepoMark) IconName() string {
	switch {
	case slices.Contains(AgentRepoIcons, m.Icon):
		return m.Icon
	case m.Project:
		return projectIcon
	}
	return AgentRepoIcons[0]
}

// Octicon is the icon to draw: the picked one, else fallback, a place's own icon for the repo.
func (m AgentRepoMark) Octicon(fallback string) string {
	if m.Project || slices.Contains(AgentRepoIcons, m.Icon) {
		return "octicon-" + m.IconName()
	}
	return fallback
}

// Mark is the row's colour and icon; a repo without a row has none picked.
func (s *AgentRepoSetup) Mark() AgentRepoMark {
	if s == nil {
		return AgentRepoMark{}
	}
	return AgentRepoMark{Color: s.Color, Icon: s.Icon, Project: s.Project != nil}
}

// ProjectName is the name of the project the repo is, "" for a code repo.
func (s *AgentRepoSetup) ProjectName() string {
	if s == nil || s.Project == nil {
		return ""
	}
	return s.Project.Name
}

func (*AgentRepoSetup) TableName() string { return "anorak_repo_setup" }

func init() {
	db.RegisterModel(new(AgentRepoSetup))
}

// AgentRepoSetupsOf are the person's rows for the repos and their starting set's (RepoID 0), by repo ID. A project always
// has one, empty when the person never set it up.
func AgentRepoSetupsOf(ctx context.Context, userID int64, repoIDs []int64) (map[int64]*AgentRepoSetup, error) {
	var rows []*AgentRepoSetup
	if err := db.GetEngine(ctx).Where(builder.Eq{"user_id": userID}.And(builder.In("repo_id", append([]int64{0}, repoIDs...)))).Find(&rows); err != nil {
		return nil, err
	}
	byRepo := make(map[int64]*AgentRepoSetup, len(rows))
	for _, r := range rows {
		byRepo[r.RepoID] = r
	}
	projects, err := ProjectsOf(ctx, repoIDs)
	if err != nil {
		return nil, err
	}
	for id, p := range projects {
		if byRepo[id] == nil {
			byRepo[id] = &AgentRepoSetup{UserID: userID, RepoID: id}
		}
		byRepo[id].Project = p
	}
	return byRepo, nil
}

// saveAgentRepoSetup changes the person's row for the repo, made when missing, in the cols set touches.
func saveAgentRepoSetup(ctx context.Context, userID, repoID int64, set func(*AgentRepoSetup), cols ...string) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		r := &AgentRepoSetup{}
		has, err := db.GetEngine(ctx).Where(builder.Eq{"user_id": userID, "repo_id": repoID}).Get(r)
		if err != nil {
			return err
		}
		set(r)
		if !has {
			r.UserID, r.RepoID = userID, repoID
			return db.Insert(ctx, r)
		}
		_, err = db.GetEngine(ctx).ID(r.ID).Cols(cols...).Update(r)
		return err
	})
}

// SaveAgentRepoLinks stores the links the person picked for the repo (0: their starting set).
func SaveAgentRepoLinks(ctx context.Context, userID, repoID int64, links []string) error {
	return saveAgentRepoSetup(ctx, userID, repoID, func(r *AgentRepoSetup) { r.LinksSet, r.Links = true, links }, "links_set", "links")
}

// SaveAgentRepoColor stores the colour the person gave the repo, a name of AgentRepoColors.
func SaveAgentRepoColor(ctx context.Context, userID, repoID int64, color string) error {
	return saveAgentRepoSetup(ctx, userID, repoID, func(r *AgentRepoSetup) { r.Color = color }, "color")
}

// SaveAgentRepoIcon stores the icon the person gave the repo, a name of AgentRepoIcons.
func SaveAgentRepoIcon(ctx context.Context, userID, repoID int64, icon string) error {
	return saveAgentRepoSetup(ctx, userID, repoID, func(r *AgentRepoSetup) { r.Icon = icon }, "icon")
}

// ResetAgentRepoSetup gives the repo links and takes its colour and icon back to none picked.
func ResetAgentRepoSetup(ctx context.Context, userID, repoID int64, links []string) error {
	return saveAgentRepoSetup(ctx, userID, repoID, func(r *AgentRepoSetup) {
		r.LinksSet, r.Links, r.Color, r.Icon = true, links, "", ""
	}, "links_set", "links", "color", "icon")
}

// CopyAgentRepoLinksToAll makes links the person's starting set and drops every repo's own choice, so all of their
// repos, ones they get later too, show it.
func CopyAgentRepoLinksToAll(ctx context.Context, userID int64, links []string) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		if err := SaveAgentRepoLinks(ctx, userID, 0, links); err != nil {
			return err
		}
		_, err := db.GetEngine(ctx).Where(builder.Eq{"user_id": userID}.And(builder.Neq{"repo_id": 0})).
			Cols("links_set", "links").Update(&AgentRepoSetup{})
		return err
	})
}
