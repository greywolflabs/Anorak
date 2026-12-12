// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/runnerfleet"
	api "gitea.dev/modules/structs"
	"gitea.dev/services/convert"
)

// ToAPIFleetStatus is the fleet status as the admin API answers it. It lives here, not in services/convert, which this
// package imports.
func ToAPIFleetStatus(ctx context.Context, s *FleetStatus, doer *user_model.User) *api.FleetStatus {
	out := &api.FleetStatus{RepositoryGone: s.RepoGone, ContainersOn: s.ContainersOn, CapacityAbsent: s.CapacityAbsent, Busy: s.Busy}
	if s.Repo != nil {
		out.Repository = &api.FleetRepository{ID: s.Repo.ID, FullName: s.Repo.FullName(), HTMLURL: s.Repo.HTMLURL(ctx)}
		cl := s.Repo.CloneLink(ctx, doer)
		if cl.SupportHTTPS {
			out.Repository.CloneURL = cl.HTTPS
		}
		if cl.SupportSSH {
			out.Repository.SSHURL = cl.SSH
		}
	}
	if h := s.Head; h != nil {
		out.Head = &api.FleetHeadStatus{
			Commit: h.Commit, ReadFailed: h.ReadFailed, SameCommit: h.SameCommit, SpecDiffers: h.SpecDiffers,
			Problems: []api.FleetProblem{}, Gates: []string{}, Needs: []string{}, Changes: []api.FleetChange{},
		}
		for _, p := range h.Problems {
			out.Head.Problems = append(out.Head.Problems, api.FleetProblem{File: p.File, Line: p.Line, Field: p.Field, Message: p.Message})
		}
		if h.Fleet != nil {
			out.Head.Templates, out.Head.Runners = len(h.Fleet.Templates), h.Fleet.Total()
		}
		if h.AheadKnown {
			out.Head.Ahead = new(h.Ahead)
		}
		if c := h.Check; c != nil {
			out.Head.Applied, out.Head.ImageMissing = c.Applied, c.ImageMissing
			out.Head.Gates = append(out.Head.Gates, c.Gates...)
			out.Head.Needs = FleetNeedsNames(c.Needs)
		}
		for _, c := range h.Changes {
			out.Head.Changes = append(out.Head.Changes, api.FleetChange{
				Template: c.Template, Kind: c.Kind, From: c.From, To: c.To, Fields: nonNil(c.Fields), MayReplace: c.MayReplace,
			})
		}
	}
	if a := s.Applied; a != nil {
		out.Applied = &api.FleetAppliedStatus{
			ID: a.Apply.ID, Commit: a.Apply.CommitSHA, How: a.Apply.How, By: convert.ToUser(ctx, a.By, doer),
			AppliedAt: a.Apply.CreatedUnix.AsTime(), SameRepo: a.SameRepo, Templates: []api.FleetTemplateStatus{},
		}
		for _, t := range a.Templates {
			out.Applied.Templates = append(out.Applied.Templates, apiFleetTemplate(ctx, t))
		}
	}
	if l := s.Last; l != nil {
		out.Last = &api.FleetLastStatus{
			ID: l.Apply.ID, Commit: l.Apply.CommitSHA, How: l.Apply.How, State: l.Apply.State, Message: l.Apply.Message,
			By: convert.ToUser(ctx, l.By, doer), At: l.Apply.CreatedUnix.AsTime(), Images: []api.FleetImageStatus{},
		}
		for _, img := range l.Images {
			out.Last.Images = append(out.Last.Images, api.FleetImageStatus{Template: img.Template, State: img.State, Digest: img.Digest, Log: img.Log})
		}
	}
	if c := s.Capacity; c != nil {
		out.Capacity = &api.FleetCapacity{
			CPUs: c.CPUs, Memory: c.Memory, PeakCPUs: c.PeakCPUs, PeakMemory: c.PeakMemory, LimitsEnforced: c.Limits, OutsideFleet: s.OneOff,
		}
	}
	return out
}

func apiFleetTemplate(ctx context.Context, t FleetTemplateStatus) api.FleetTemplateStatus {
	out := api.FleetTemplateStatus{
		Name: t.Name, Removed: t.Removed, Labels: nonNil(t.Labels), Image: t.From, CPU: t.CPU, Memory: t.Memory, Count: t.Count,
		Policy: api.FleetPolicy{
			Repos: nonNil(t.Policy.RepoNames), Refs: nonNil(t.Policy.Refs), Events: nonNil(t.Policy.Events), Secrets: nonNil(t.Policy.Secrets),
		},
		Caches: []string{}, Ready: t.Ready, Starting: t.Starting, Leaving: t.Leaving, Runners: []api.FleetRunnerSlot{},
	}
	for _, c := range t.Caches {
		out.Caches = append(out.Caches, c.Path)
	}
	if t.Image != "" {
		out.Image = t.Image
	}
	if !t.Removed {
		out.Lifetime = string(runnerfleet.LongLived)
		if t.PerJob {
			out.Lifetime = string(runnerfleet.PerJob)
		}
	}
	for _, r := range t.Runners {
		rs := api.FleetRunnerSlot{Slot: api.FleetSlot{
			Idx: r.Slot.Idx, Phase: r.Slot.Phase, Since: r.Slot.PhaseUnix.AsTime(), Commit: r.Commit, Current: r.Slot.Current(),
		}}
		if row := r.Runner; row != nil {
			rs.Runner = &api.FleetRunner{
				ID: row.ID, Name: row.Name, Status: row.StatusName(), Version: row.Version, Busy: r.Task != nil,
				Disabled: row.IsDisabled, Labels: nonNil(row.AgentLabels),
			}
		}
		if task := r.Task; task != nil && task.Job != nil && task.Job.Run != nil && task.Job.Run.Repo != nil {
			rs.Job = &api.FleetJob{
				ID: task.Job.ID, Name: task.Job.Name, RunID: task.Job.RunID, RunURL: task.Job.Run.HTMLURL(ctx), Repository: task.Job.Run.Repo.FullName(),
			}
		}
		out.Runners = append(out.Runners, rs)
	}
	return out
}

// FleetNeedsNames names what an apply needs confirmed, as the admin API does
func FleetNeedsNames(needs int) []string {
	names := []string{}
	if needs&anorak_model.FleetNeedsLimits != 0 {
		names = append(names, "limits")
	}
	if needs&anorak_model.FleetNeedsCapacity != 0 {
		names = append(names, "capacity")
	}
	return names
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
