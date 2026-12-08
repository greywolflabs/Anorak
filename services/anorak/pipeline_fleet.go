// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"net/url"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
)

// PipelineFleet is what the Pipelines tab and node page show of the runner fleet: the applied template each runs-on
// label goes to, a link to its file for readers of the fleet repo, and for site admins where to add a missing one
type PipelineFleet struct {
	Templates    map[string]PipelineFleetTemplate `json:"templates"`               // by lowercased label
	TemplateLink string                           `json:"template_link,omitempty"` // with {name}, the template file at the applied commit
	Admin        bool                             `json:"admin"`
	CreateLink   string                           `json:"create_link,omitempty"` // the Fleet editor, which takes ?label= and &labels=
	FleetLink    string                           `json:"fleet_link,omitempty"`
	Pending      map[string]string                `json:"pending,omitempty"` // a label of a template in the fleet repo but not in the applied fleet → it
}

type PipelineFleetTemplate struct {
	Name       string   `json:"name"`
	Labels     []string `json:"labels"`
	Restricted bool     `json:"restricted"` // it takes only its listed repositories' jobs
}

// PipelineFleetFor is the fleet as doer, nil when signed out, may see it on a pipeline page, nil when there's nothing to
// show. A failure is logged and shows nothing, as the page works without it.
func PipelineFleetFor(ctx context.Context, doer *user_model.User) *PipelineFleet {
	repo, gone, err := FleetRepo(ctx)
	if err == nil && (repo == nil || gone) {
		return nil
	}
	var f *PipelineFleet
	if err == nil {
		f, err = pipelineFleetFor(ctx, doer, repo)
	}
	if err != nil {
		log.Error("Reading the runner fleet for a pipeline page: %v", err)
		return nil
	}
	return f
}

func pipelineFleetFor(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) (*PipelineFleet, error) {
	admin := doer != nil && doer.IsAdmin
	f := &PipelineFleet{Templates: map[string]PipelineFleetTemplate{}, Admin: admin}
	reads := admin
	if !reads {
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
		if err != nil {
			return nil, err
		}
		reads = perm.CanRead(unit_model.TypeCode)
	}
	applied, err := anorak_model.LatestFleetApply(ctx, 0, anorak_model.FleetApplyApplied)
	if err != nil {
		return nil, err
	}
	spec, err := applied.LoadSpec()
	if err != nil {
		return nil, err
	}
	for _, t := range spec.Templates {
		for _, l := range t.Labels {
			f.Templates[strings.ToLower(l)] = PipelineFleetTemplate{Name: t.Name, Labels: t.Labels, Restricted: t.Policy.Restricted()}
		}
	}
	if reads && applied != nil && applied.RepoID == repo.ID { // template names go to everyone (TJ), their files only to readers
		f.TemplateLink = repo.Link() + "/src/commit/" + url.PathEscape(applied.CommitSHA) + "/" + runnerfleet.TemplatesDir + "/{name}.yaml"
	}
	if !admin {
		return f, nil
	}
	f.FleetLink = setting.AppSubURL + "/-/admin/actions/fleet"
	head, _, err := ReadFleet(ctx, repo)
	if err != nil {
		if _, problems := errors.AsType[runnerfleet.Errors](err); !problems {
			log.Warn("Reading the fleet's head for a pipeline page: %v", err)
		}
		return f, nil // without a readable head, Create might add a label the head already has
	}
	f.CreateLink = setting.AppSubURL + "/-/admin/actions/fleet/edit"
	f.Pending = map[string]string{}
	for l, name := range head.Labels() {
		if _, ok := f.Templates[l]; !ok {
			f.Pending[l] = name
		}
	}
	return f, nil
}
