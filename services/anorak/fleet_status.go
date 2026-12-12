// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/log"
	"gitea.dev/modules/timeutil"
	"gitea.dev/services/anorak/runners"
)

// Why a fleet status has no capacity
const (
	CapacityContainersOff = "containers_off" // runner containers are off on this machine
	CapacityUnknown       = "unknown"        // the machine couldn't be read
	CapacityGated         = "gated"          // the head can't be applied, and no fleet is applied
	CapacityNone          = "none"           // no fleet repository and no applied fleet
)

// What a pending change does to a template
const (
	FleetChangeAdded   = "added"
	FleetChangeRemoved = "removed"
	FleetChangeChanged = "changed"
)

// FleetStatus is the instance fleet as the Fleet page and the admin API show it: site admins only, as it names
// runners, the repositories of their jobs and the templates' policies
type FleetStatus struct {
	Repo           *repo_model.Repository
	RepoGone       bool
	ContainersOn   bool
	Unsupported    bool                // systemd doesn't run this machine, so runner containers never can
	Head           *FleetHeadStatus    // nil without a repo
	Applied        *FleetAppliedStatus // nil before the first apply
	Last           *FleetLastStatus    // the newest apply when it isn't applied: building, waiting, refused, skipped
	Capacity       *runners.Capacity   // the head's when it waits for Apply, else the applied fleet's
	CapacityAbsent string              // why Capacity is nil
	OneOff         int                 // Add runner containers, outside the fleet
	Busy           bool                // something moves: a build, a slot that isn't ready, a running job
}

// FleetHeadStatus is the fleet repository's default branch against the applied fleet
type FleetHeadStatus struct {
	Commit      string // "" for an empty repo
	ReadFailed  bool
	Problems    runnerfleet.Errors
	Fleet       *runnerfleet.Fleet      // nil when it couldn't be read
	Spec        *anorak_model.FleetSpec // without built images; nil when it couldn't be read
	Check       *FleetHead              // nil when it couldn't be read
	SameCommit  bool                    // the applied fleet came from this commit of this repo
	SpecDiffers bool                    // its runners/ isn't the applied fleet
	Ahead       int                     // commits after the applied one, when AheadKnown
	AheadKnown  bool                    // the applied commit is an ancestor of the head
	Changes     []FleetChange
}

// FleetChange is how applying the head changes one template
type FleetChange struct {
	Template   string
	Kind       string // added, removed, changed
	From, To   int    // runners
	Fields     []string
	MayReplace bool // its runners are replaced; a recipe's only once its image is built and differs
}

type FleetAppliedStatus struct {
	Apply     *anorak_model.FleetApply
	By        *user_model.User
	SameRepo  bool // applied from the current fleet repo
	Templates []FleetTemplateStatus
}

type FleetTemplateStatus struct {
	anorak_model.FleetSpecTemplate
	Removed                  bool // not in the applied fleet: its runners are on their way out
	Ready, Starting, Leaving int
	Runners                  []FleetRunnerStatus // current slots first, by index, then those leaving
}

type FleetRunnerStatus struct {
	Slot    *anorak_model.FleetSlot
	Runner  *actions_model.ActionRunner // nil before its row exists or once it's gone
	Commit  string                      // the applied commit its slot came from
	OldRepo bool                        // the commit is in a fleet repo the fleet has since moved out of
	Task    *actions_model.ActionTask   // its running job, with Job, Run and Repo; nil when idle
}

type FleetLastStatus struct {
	Apply  *anorak_model.FleetApply
	By     *user_model.User
	Images []FleetImageStatus
}

// FleetImageStatus is an image of an apply that isn't applied: built, building, or failed with its log
type FleetImageStatus struct {
	Template, State, Digest, Log string
	Size                         int64
	Created, Updated             timeutil.TimeStamp
}

// FleetStatusOf collects the fleet's status. It reads runners/ at the head once and runs a bounded set of queries.
func FleetStatusOf(ctx context.Context) (*FleetStatus, error) {
	off := runners.Check()
	s := &FleetStatus{ContainersOn: off == nil, Unsupported: errors.Is(off, runners.ErrUnsupported)}
	var err error
	if s.Repo, s.RepoGone, err = FleetRepo(ctx); err != nil {
		return nil, err
	}
	applied, err := anorak_model.LatestFleetApply(ctx, 0, anorak_model.FleetApplyApplied)
	if err != nil {
		return nil, err
	}
	var appliedSpec *anorak_model.FleetSpec
	if applied != nil {
		if appliedSpec, err = applied.LoadSpec(); err != nil {
			return nil, err
		}
	}
	if s.Repo != nil {
		if s.Head, err = fleetHeadStatus(ctx, s.Repo, applied, appliedSpec); err != nil {
			return nil, err
		}
	}
	if applied != nil {
		if s.Applied, err = fleetAppliedStatus(ctx, applied, appliedSpec, s.Repo); err != nil {
			return nil, err
		}
	}
	if s.Last, err = fleetLastStatus(ctx); err != nil {
		return nil, err
	}
	if s.OneOff, err = runners.OneOffCount(ctx); err != nil {
		return nil, err
	}
	s.fillCapacity(ctx, appliedSpec)
	s.Busy = s.Last != nil && s.Last.Apply.State == anorak_model.FleetApplyBuilding
	if s.Applied != nil {
		for _, t := range s.Applied.Templates {
			for _, r := range t.Runners {
				s.Busy = s.Busy || r.Slot.Phase != anorak_model.FleetSlotReady || r.Task != nil
			}
		}
	}
	return s, nil
}

func fleetHeadStatus(ctx context.Context, repo *repo_model.Repository, applied *anorak_model.FleetApply, appliedSpec *anorak_model.FleetSpec) (*FleetHeadStatus, error) {
	h := &FleetHeadStatus{}
	fleet, commit, err := ReadFleet(ctx, repo)
	h.Commit = commit
	switch {
	case errors.As(err, &h.Problems):
	case err != nil:
		log.Error("Reading the fleet in %s: %v", repo.FullName(), err)
		h.ReadFailed = true
	default:
		if err := h.compare(ctx, fleet, repo, applied, appliedSpec); err != nil {
			return nil, err
		}
	}
	if applied == nil || commit == "" || applied.RepoID != repo.ID {
		return h, nil
	}
	if h.SameCommit = applied.CommitSHA == commit; !h.SameCommit && isAncestor(ctx, repo, applied.CommitSHA, commit) {
		out, _, err := gitcmd.NewCommand("rev-list", "--count").AddDynamicArguments(applied.CommitSHA + ".." + commit).WithRepo(repo).RunStdString(ctx)
		if err != nil {
			log.Warn("Counting the fleet's commits after %s: %v", applied.CommitSHA, err)
		} else if n, err := strconv.Atoi(strings.TrimSpace(out)); err == nil {
			h.Ahead, h.AheadKnown = n, true
		}
	}
	return h, nil
}

// compare checks a readable head against the applied fleet: its spec, the images it would build again, and the changes
func (h *FleetHeadStatus) compare(ctx context.Context, fleet *runnerfleet.Fleet, repo *repo_model.Repository, applied *anorak_model.FleetApply, appliedSpec *anorak_model.FleetSpec) error {
	h.Fleet = fleet
	h.Check = CheckFleetHead(ctx, fleet, repo)
	if h.Check.Err != nil {
		log.Error("Checking the fleet's head against this machine: %v", h.Check.Err)
	}
	spec, specHash, _, err := FleetSpec(ctx, fleet, nil)
	if err != nil {
		return err
	}
	h.Spec = spec
	h.SpecDiffers = applied == nil || applied.SpecHash != specHash
	if h.SpecDiffers {
		h.Changes = fleetChanges(appliedSpec, spec)
	}
	return nil
}

// fleetChanges compares the head's spec with the applied one, template by template: added, removed, or changed in
// count or fields. A recipe template's image is its source, as the head's spec has no built image.
func fleetChanges(applied, head *anorak_model.FleetSpec) []FleetChange {
	old := map[string]*anorak_model.FleetSpecTemplate{}
	if applied != nil {
		for i := range applied.Templates {
			old[applied.Templates[i].Name] = &applied.Templates[i]
		}
	}
	var out []FleetChange
	for i := range head.Templates {
		t := &head.Templates[i]
		o := old[t.Name]
		delete(old, t.Name)
		if o == nil {
			out = append(out, FleetChange{Template: t.Name, Kind: FleetChangeAdded, To: t.Count})
			continue
		}
		fields := templateFieldChanges(o, t)
		if len(fields) == 0 && o.Count == t.Count {
			continue
		}
		out = append(out, FleetChange{
			Template: t.Name, Kind: FleetChangeChanged, From: o.Count, To: t.Count, Fields: fields,
			MayReplace: len(fields) > 0 && o.Count > 0 && t.Count > 0,
		})
	}
	for _, name := range slices.Sorted(maps.Keys(old)) {
		out = append(out, FleetChange{Template: name, Kind: FleetChangeRemoved, From: old[name].Count})
	}
	return out
}

func templateFieldChanges(o, t *anorak_model.FleetSpecTemplate) []string {
	var fields []string
	add := func(name string, changed bool) {
		if changed {
			fields = append(fields, name)
		}
	}
	add("labels", !slices.Equal(o.Labels, t.Labels))
	add("image", o.Source != t.Source || o.Source == "" && o.From != t.From)
	add("resources", o.CPU != t.CPU || o.Memory != t.Memory)
	add("lifetime", o.PerJob != t.PerJob)
	add("repos", !slices.Equal(o.Policy.Repos, t.Policy.Repos))
	add("refs", !slices.Equal(o.Policy.Refs, t.Policy.Refs))
	add("events", !slices.Equal(o.Policy.Events, t.Policy.Events))
	add("secrets", !slices.Equal(o.Policy.Secrets, t.Policy.Secrets))
	add("caches", !slices.Equal(o.Caches, t.Caches))
	return fields
}

// fleetAppliedStatus is each applied template with its runners, then the templates of runners still on their way out
func fleetAppliedStatus(ctx context.Context, applied *anorak_model.FleetApply, spec *anorak_model.FleetSpec, repo *repo_model.Repository) (*FleetAppliedStatus, error) {
	a := &FleetAppliedStatus{Apply: applied, SameRepo: repo != nil && repo.ID == applied.RepoID}
	var err error
	if _, a.By, err = user_model.GetPossibleUserByID(ctx, applied.DoerID); err != nil {
		return nil, err
	}
	slots, err := anorak_model.ListFleetSlots(ctx, 0)
	if err != nil {
		return nil, err
	}
	var runnerIDs, applyIDs []int64
	for _, s := range slots {
		if s.RunnerID != 0 {
			runnerIDs = append(runnerIDs, s.RunnerID)
		}
		applyIDs = append(applyIDs, s.ApplyID)
	}
	byID := map[int64]*actions_model.ActionRunner{}
	if len(runnerIDs) > 0 {
		rows, err := db.Find[actions_model.ActionRunner](ctx, actions_model.FindRunnerOptions{IDs: runnerIDs})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			byID[r.ID] = r
		}
	}
	tasks, err := anorak_model.RunningTasksOfRunners(ctx, runnerIDs)
	if err != nil {
		return nil, err
	}
	if err := loadTaskJobs(ctx, tasks); err != nil {
		return nil, err
	}
	commits, err := anorak_model.FleetApplyCommits(ctx, slices.Compact(slices.Sorted(slices.Values(applyIDs))))
	if err != nil {
		return nil, err
	}

	at := map[string]int{}
	for _, t := range spec.Templates {
		at[t.Name] = len(a.Templates)
		a.Templates = append(a.Templates, FleetTemplateStatus{FleetSpecTemplate: t})
	}
	var gone []string
	for _, s := range slots {
		if _, ok := at[s.Template]; !ok && !slices.Contains(gone, s.Template) {
			gone = append(gone, s.Template)
		}
	}
	slices.Sort(gone)
	for _, name := range gone {
		at[name] = len(a.Templates)
		a.Templates = append(a.Templates, FleetTemplateStatus{FleetSpecTemplate: anorak_model.FleetSpecTemplate{Name: name}, Removed: true})
	}
	for _, s := range slots {
		t := &a.Templates[at[s.Template]]
		switch s.Phase {
		case anorak_model.FleetSlotReady:
			t.Ready++
		case anorak_model.FleetSlotCreating, anorak_model.FleetSlotLoading:
			t.Starting++
		default:
			t.Leaving++
		}
		r := FleetRunnerStatus{Slot: s, Runner: byID[s.RunnerID], Task: tasks[s.RunnerID]}
		if c := commits[s.ApplyID]; c != nil {
			r.Commit, r.OldRepo = c.CommitSHA, repo == nil || c.RepoID != repo.ID
		}
		t.Runners = append(t.Runners, r)
	}
	for i := range a.Templates {
		slices.SortStableFunc(a.Templates[i].Runners, func(x, y FleetRunnerStatus) int {
			if x.Slot.Current() != y.Slot.Current() {
				if x.Slot.Current() {
					return -1
				}
				return 1
			}
			return x.Slot.Idx - y.Slot.Idx
		})
	}
	return a, nil
}

// loadTaskJobs loads the tasks' jobs with their runs and repositories, in a fixed number of queries
func loadTaskJobs(ctx context.Context, tasks map[int64]*actions_model.ActionTask) error {
	if len(tasks) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(tasks))
	for _, t := range tasks {
		ids = append(ids, t.JobID)
	}
	var jobs actions_model.ActionJobList
	if err := db.GetEngine(ctx).In("id", ids).Find(&jobs); err != nil {
		return err
	}
	if err := jobs.LoadAttributes(ctx, true); err != nil {
		return err
	}
	byID := make(map[int64]*actions_model.ActionRunJob, len(jobs))
	for _, j := range jobs {
		byID[j.ID] = j
	}
	for _, t := range tasks {
		t.Job = byID[t.JobID]
	}
	return nil
}

// fleetLastStatus is the newest apply when it isn't applied, with how its images stand
func fleetLastStatus(ctx context.Context) (*FleetLastStatus, error) {
	last, err := anorak_model.LatestFleetApply(ctx, 0, anorak_model.FleetApplyApplied, anorak_model.FleetApplyWaiting,
		anorak_model.FleetApplyRefused, anorak_model.FleetApplySkipped, anorak_model.FleetApplyBuilding)
	if err != nil || last == nil || last.State == anorak_model.FleetApplyApplied {
		return nil, err
	}
	l := &FleetLastStatus{Apply: last}
	if _, l.By, err = user_model.GetPossibleUserByID(ctx, last.DoerID); err != nil {
		return nil, err
	}
	if last.State != anorak_model.FleetApplyBuilding && last.State != anorak_model.FleetApplyRefused {
		return l, nil
	}
	imgs, err := anorak_model.ListFleetImages(ctx, 0)
	if err != nil {
		return nil, err
	}
	byHash := map[string]*anorak_model.FleetImage{}
	for _, img := range imgs {
		byHash[img.RecipeHash] = img
	}
	for _, name := range slices.Sorted(maps.Keys(last.Images)) {
		if img := byHash[last.Images[name]]; img != nil {
			l.Images = append(l.Images, FleetImageStatus{Template: name, State: img.State, Digest: img.Digest, Size: img.Size, Created: img.CreatedUnix, Updated: img.UpdatedUnix})
		}
	}
	for _, img := range imgs {
		building := last.State == anorak_model.FleetApplyBuilding && img.State == anorak_model.FleetImageBuilding
		failed := img.State == anorak_model.FleetImageFailed && img.CommitSHA == last.CommitSHA && img.UpdatedUnix >= last.CreatedUnix
		if building || failed {
			l.Images = append(l.Images, FleetImageStatus{Template: img.Template, State: img.State, Log: img.Log, Created: img.CreatedUnix, Updated: img.UpdatedUnix})
		}
	}
	return l, nil
}

// HeadWaits reports whether the head waits for Apply: readable, not applied, nothing gates it, and no approval of it
// is building
func (s *FleetStatus) HeadWaits() bool {
	building := s.Last != nil && s.Last.Apply.State == anorak_model.FleetApplyBuilding && s.Head != nil && s.Last.Apply.CommitSHA == s.Head.Commit
	return s.Head != nil && s.Head.Check != nil && !s.Head.Check.Applied && len(s.Head.Check.Gates) == 0 && !building
}

// fillCapacity is the head's capacity while it waits for Apply, else the applied fleet's as it stands
func (s *FleetStatus) fillCapacity(ctx context.Context, appliedSpec *anorak_model.FleetSpec) {
	waits := s.HeadWaits()
	switch {
	case !s.ContainersOn:
		s.CapacityAbsent = CapacityContainersOff
	case waits && s.Head.Check.Err != nil:
		s.CapacityAbsent = CapacityUnknown
	case waits:
		c := s.Head.Check.Capacity
		s.Capacity = &c
	case appliedSpec != nil:
		c, err := runners.FleetCapacity(ctx, appliedSpec, nil)
		if err != nil {
			log.Error("Reading the applied fleet's capacity: %v", err)
			s.CapacityAbsent = CapacityUnknown
			return
		}
		s.Capacity = &c
	case s.Head != nil:
		s.CapacityAbsent = CapacityGated
	default:
		s.CapacityAbsent = CapacityNone
	}
}
