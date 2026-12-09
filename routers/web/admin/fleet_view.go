// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"fmt"
	"html/template"
	"slices"
	"strconv"
	"strings"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/htmlutil"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/translation"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/runners"
)

const gib = 1024 * 1024 * 1024

// fleetView is the Status tab's fragment, which the page polls: each card's text worked out from the fleet's status
type fleetView struct {
	Head     *fleetHeadView
	Last     *fleetLastView // the newest apply that isn't applied, when it isn't of the head
	Images   *fleetImagesView
	Runners  *fleetRunnersView
	Trials   *fleetTrialsView
	Capacity *fleetCapacityView
}

type fleetCommit struct {
	Short, Link string
}

func (c fleetCommit) HTML() template.HTML {
	if c.Link == "" {
		return htmlutil.HTMLFormat(`<span class="fl-sha fl-lnk">%s</span>`, c.Short)
	}
	return htmlutil.HTMLFormat(`<a class="fl-sha" href="%s">%s</a>`, c.Link, c.Short)
}

type fleetHeadView struct {
	Branch      string
	Commit      fleetCommit
	ReadFailed  bool
	Problems    string
	Applied     bool // the head is the applied fleet
	SameCommit  bool
	AppliedAt   fleetCommit
	AppliedHow  string
	AppliedBy   *user_model.User
	AppliedWhen timeutil.TimeStamp
	NoneApplied bool
	Empty       bool // runners/ has no templates
	Ahead       int
	AheadKnown  bool
	CompareLink string
	Changes     []fleetChangeView
	Line        *fleetLineView // the newest apply's state, when it's of the head
	Gates       string
	Off         bool // runner containers are off here
	Unsupported bool // and this machine can't run them
	Unknown     bool // the machine couldn't be read
	Apply       *fleetApplyView
}

type fleetChangeView struct {
	Mark, Class, Name, Text string
}

// fleetLineView is an apply's state line: "The merge of … by … wasn't applied: …"
type fleetLineView struct {
	Icon    string // spin, fail, warn
	Key     string // its locale key
	Commit  fleetCommit
	By      *user_model.User
	Message string
}

type fleetApplyView struct {
	RepoID                     int64
	Commit, Short              string
	NeedsLimits, NeedsCapacity bool
	Peak                       string // "" when nothing needs confirming
	Note                       string
	ImageMissing               bool
}

type fleetLastView struct {
	Title string // its locale key
	Line  fleetLineView
}

type fleetImagesView struct {
	Commit string
	Bad    bool
	Rows   []fleetImageRow
}

type fleetImageRow struct {
	Template, State, Detail, Digest string
	Log                             []fleetLogLine
}

type fleetLogLine struct {
	Text string
	Err  bool
}

type fleetRunnersView struct {
	Hint      string
	Templates []fleetTemplateView
}

type fleetTemplateView struct {
	Name                           string
	Labels                         []string
	Removed                        bool
	Want, Ready, Starting, Leaving int
	Image, Digest, Resources       string
	Lifetime                       string
	Policy                         string // "" for an open template
	Runners                        []fleetRunnerView
}

type fleetRunnerView struct {
	Idx                     int
	Name, State, Dot        string
	JobName, JobLink, Where string
	Idle                    bool // ready without a job
	Version                 string
	Commit                  fleetCommit
	Old                     bool // from an earlier apply
	Since                   string
}

type fleetCapacityView struct {
	Absent      string // why there is no capacity, its locale key; "" when there is
	ForHead     string // the head's short commit while it waits for Apply
	Limits      bool
	CPU, Memory fleetBarView
	Outside     string // what it counts outside the fleet
}

type fleetBarView struct {
	Fleet, Outside, OverAt string // percentages of the bar
	Over                   bool
	Peak, Of               string
}

// shortSHA is a commit as the Fleet page shows it, 7 characters as in its narrow columns
func shortSHA(sha string) string {
	return sha[:min(len(sha), 7)]
}

func pct(part, whole float64) string {
	if whole <= 0 {
		return "0%"
	}
	return strconv.FormatFloat(part/whole*100, 'f', 2, 64) + "%"
}

func num(f float64) string {
	return strconv.FormatFloat(f, 'g', 4, 64)
}

func fleetBar(peak, machine, outside float64) fleetBarView {
	whole := max(peak, machine)
	b := fleetBarView{Fleet: pct(peak-outside, whole), Outside: pct(outside, whole), Peak: num(peak), Of: num(machine), Over: peak > machine}
	if b.Over {
		b.OverAt = pct(machine, whole)
	}
	return b
}

// shortSince is a duration as the page's columns show it: 20 s, 6 min, 2 h, 3 d
func shortSince(l translation.Locale, since time.Duration) string {
	switch s := int64(since.Seconds()); {
	case s < 60:
		return l.TrString("actions.fleet.since_s", max(s, 0))
	case s < 3600:
		return l.TrString("actions.fleet.since_min", s/60)
	case s < 48*3600:
		return l.TrString("actions.fleet.since_h", s/3600)
	default:
		return l.TrString("actions.fleet.since_d", s/86400)
	}
}

// plural picks key_one for one, else key
func plural(l translation.Locale, n int, key string, args ...any) string {
	if n == 1 {
		key += "_one"
	}
	return l.TrString(key, args...)
}

func andList(l translation.Locale, items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return l.TrString("actions.fleet.and", strings.Join(items[:len(items)-1], ", "), items[len(items)-1])
}

func commitOf(repo *repo_model.Repository, sha string) fleetCommit {
	c := fleetCommit{Short: shortSHA(sha)}
	if repo != nil && sha != "" {
		c.Link = repo.CommitLink(sha)
	}
	return c
}

func resourcesText(l translation.Locale, cpu float64, memory int64) string {
	cpus := l.TrString("actions.fleet.cpus", num(cpu))
	if cpu == 1 {
		cpus = l.TrString("actions.fleet.cpu_one")
	}
	if memory%gib == 0 {
		return cpus + " · " + l.TrString("actions.fleet.gib", memory/gib)
	}
	return cpus + " · " + l.TrString("actions.fleet.mib", memory/(1024*1024))
}

// imageText is a template's image as written: its base and packages, or its Containerfile
func imageText(l translation.Locale, img *runnerfleet.Image) string {
	switch {
	case img.Containerfile != "":
		return img.Containerfile
	case len(img.Packages) > 0:
		return img.From + " + " + strings.Join(img.Packages, ", ")
	case len(img.Run) > 0:
		return img.From + " + " + l.TrString("actions.fleet.run_lines", len(img.Run))
	}
	return img.From
}

func shortDigest(digest string) string {
	if _, d, ok := strings.Cut(digest, "@"); ok {
		digest = d
	}
	if len(digest) > len("sha256:")+8 {
		return digest[:len("sha256:")+8]
	}
	return digest
}

func newFleetView(l translation.Locale, s *anorak_service.FleetStatus, trials []*anorak_model.FleetTrial) *fleetView {
	v := &fleetView{}
	headTemplates := map[string]*runnerfleet.Template{}
	headSources := map[string]string{}
	var headCommit string
	if h := s.Head; h != nil {
		headCommit = h.Commit
		if h.Fleet != nil {
			for _, t := range h.Fleet.Templates {
				headTemplates[t.Name] = t
			}
		}
		if h.Spec != nil {
			for _, t := range h.Spec.Templates {
				headSources[t.Name] = t.Source
			}
		}
		v.Head = newFleetHeadView(l, s)
	}
	if last := s.Last; last != nil && (v.Head == nil || v.Head.Line == nil) {
		title := "actions.fleet.last_merge"
		if last.Apply.How != "merge" {
			title = "actions.fleet.last_apply"
		}
		v.Last = &fleetLastView{Title: title, Line: lineOf(s.Repo, last)}
	}
	if last := s.Last; last != nil && len(last.Images) > 0 {
		img := &fleetImagesView{Commit: shortSHA(last.Apply.CommitSHA)}
		for _, i := range last.Images {
			r := fleetImageRow{Template: i.Template, State: i.State}
			desc := ""
			if t := headTemplates[i.Template]; t != nil && last.Apply.CommitSHA == headCommit {
				desc = imageText(l, &t.Image)
			}
			switch i.State {
			case anorak_model.FleetImageReady:
				r.Digest = shortDigest(i.Digest)
				if i.Size > 0 {
					r.Detail = util.FormatByteSize(i.Size)
				}
			case anorak_model.FleetImageBuilding:
				r.Detail = joinDot(desc, l.TrString("actions.fleet.started", shortSince(l, time.Since(i.Created.AsTime()))))
			default:
				img.Bad = true
				r.Detail = joinDot(desc, shortSince(l, i.Updated.AsTime().Sub(i.Created.AsTime())))
				for line := range strings.SplitSeq(strings.TrimRight(i.Log, "\n"), "\n") {
					if line != "" || len(r.Log) > 0 {
						r.Log = append(r.Log, fleetLogLine{Text: line, Err: strings.HasPrefix(line, "E:") || strings.HasPrefix(line, "Error")})
					}
				}
			}
			img.Rows = append(img.Rows, r)
		}
		v.Images = img
	}
	if s.Applied != nil {
		v.Runners = newFleetRunnersView(l, s, headTemplates, headSources)
	}
	v.Capacity = newFleetCapacityView(l, s, trials)
	return v
}

func joinDot(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(p string) bool { return p == "" }), " · ")
}

func lineOf(repo *repo_model.Repository, last *anorak_service.FleetLastStatus) fleetLineView {
	a := last.Apply
	ln := fleetLineView{Key: "actions.fleet." + a.How + "_" + a.State, Commit: commitOf(repo, a.CommitSHA), By: last.By, Message: a.Message, Icon: "warn"}
	if repo != nil && a.RepoID != repo.ID {
		ln.Commit.Link = ""
	}
	switch a.State {
	case anorak_model.FleetApplyBuilding:
		ln.Icon = "spin"
	case anorak_model.FleetApplyRefused:
		for _, img := range last.Images {
			if img.State == anorak_model.FleetImageFailed {
				ln.Icon = "fail"
			}
		}
	}
	return ln
}

func newFleetHeadView(l translation.Locale, s *anorak_service.FleetStatus) *fleetHeadView {
	h := s.Head
	v := &fleetHeadView{Branch: s.Repo.DefaultBranch, Commit: commitOf(s.Repo, h.Commit), ReadFailed: h.ReadFailed, SameCommit: h.SameCommit, Ahead: h.Ahead, AheadKnown: h.AheadKnown}
	if h.Problems != nil {
		v.Problems = h.Problems.Error()
	}
	if a := s.Applied; a != nil {
		v.AppliedAt, v.AppliedHow, v.AppliedBy, v.AppliedWhen = commitOf(s.Repo, a.Apply.CommitSHA), a.Apply.How, a.By, a.Apply.CreatedUnix
		if !a.SameRepo {
			v.AppliedAt.Link = ""
		} else if h.Commit != "" && !h.SameCommit {
			v.CompareLink = s.Repo.Link() + "/compare/" + a.Apply.CommitSHA + "..." + h.Commit
		}
	} else {
		v.NoneApplied = true
	}
	if h.Check == nil || h.Fleet == nil {
		return v
	}
	v.Applied = h.Check.Applied
	v.Empty = len(h.Fleet.Templates) == 0
	if v.Applied {
		return v
	}
	for _, c := range h.Changes {
		v.Changes = append(v.Changes, changeView(l, c))
	}
	if last := s.Last; last != nil && last.Apply.CommitSHA == h.Commit && last.Apply.RepoID == s.Repo.ID {
		ln := lineOf(s.Repo, last)
		v.Line = &ln
		if last.Apply.State == anorak_model.FleetApplyBuilding {
			return v
		}
	}
	switch {
	case len(h.Check.Gates) > 0:
		v.Gates = strings.Join(h.Check.Gates, "\n")
	case !s.ContainersOn:
		v.Off, v.Unsupported = true, s.Unsupported
	case h.Check.Err != nil:
		v.Unknown = true
	default:
		v.Apply = newFleetApplyView(l, s, v.Line)
	}
	return v
}

func changeView(l translation.Locale, c anorak_service.FleetChange) fleetChangeView {
	switch c.Kind {
	case anorak_service.FleetChangeAdded:
		return fleetChangeView{Mark: "+", Class: "fl-m-a", Name: c.Template, Text: plural(l, c.To, "actions.fleet.change_added", c.To)}
	case anorak_service.FleetChangeRemoved:
		text := l.TrString("actions.fleet.change_removed")
		if c.From > 0 {
			text = plural(l, c.From, "actions.fleet.change_removed_runners", c.From)
		}
		return fleetChangeView{Mark: "−", Class: "fl-m-r", Name: c.Template, Text: text}
	}
	var parts []string
	if c.From != c.To {
		parts = append(parts, l.TrString("actions.fleet.change_count", c.From, c.To))
	}
	if len(c.Fields) > 0 {
		words := make([]string, len(c.Fields))
		for i, f := range c.Fields {
			words[i] = l.TrString("actions.fleet.field_" + f)
		}
		text := plural(l, len(words), "actions.fleet.change_fields", andList(l, words))
		if c.MayReplace {
			text = l.TrString("actions.fleet.change_may_replace", text)
		}
		parts = append(parts, text)
	}
	return fleetChangeView{Mark: "~", Class: "fl-m-c", Name: c.Template, Text: strings.Join(parts, "; ")}
}

func newFleetApplyView(l translation.Locale, s *anorak_service.FleetStatus, line *fleetLineView) *fleetApplyView {
	h := s.Head
	a := &fleetApplyView{
		RepoID: s.Repo.ID, Commit: h.Commit, Short: shortSHA(h.Commit), ImageMissing: h.Check.ImageMissing,
		NeedsLimits:   h.Check.Needs&anorak_model.FleetNeedsLimits != 0,
		NeedsCapacity: h.Check.Needs&anorak_model.FleetNeedsCapacity != 0,
	}
	if h.Check.Needs != 0 {
		c := h.Check.Capacity
		a.Peak = l.TrString("actions.fleet.peak", num(c.PeakCPUs), num(float64(c.PeakMemory)/gib), num(c.CPUs), num(float64(c.Memory)/gib))
	}
	switch {
	case line != nil && line.Icon == "fail":
		a.Note = l.TrString("actions.fleet.apply_rebuild")
	case a.NeedsLimits && a.NeedsCapacity:
		a.Note = l.TrString("actions.fleet.apply_boxes", a.Short, s.Repo.DefaultBranch)
	case a.NeedsLimits || a.NeedsCapacity:
		a.Note = l.TrString("actions.fleet.apply_box", a.Short, s.Repo.DefaultBranch)
	}
	return a
}

func newFleetRunnersView(l translation.Locale, s *anorak_service.FleetStatus, headTemplates map[string]*runnerfleet.Template, headSources map[string]string) *fleetRunnersView {
	a := s.Applied
	repo := s.Repo
	if !a.SameRepo {
		repo = nil
	}
	v := &fleetRunnersView{}
	var want, leaving, templates int
	for _, t := range a.Templates {
		if !t.Removed {
			templates++
			want += t.Count
		}
		leaving += t.Leaving
		tv := fleetTemplateView{Name: t.Name, Labels: t.Labels, Removed: t.Removed, Want: t.Count, Ready: t.Ready, Starting: t.Starting, Leaving: t.Leaving}
		if !t.Removed {
			tv.Image = t.From
			if ht := headTemplates[t.Name]; ht != nil && (t.Source == "" && !ht.Image.HasRecipe() || t.Source != "" && headSources[t.Name] == t.Source) {
				tv.Image = imageText(l, &ht.Image)
			}
			tv.Digest = shortDigest(t.Image)
			tv.Resources = resourcesText(l, t.CPU, t.Memory)
			tv.Lifetime = string(util.Iif(t.PerJob, runnerfleet.PerJob, runnerfleet.LongLived))
			tv.Policy = policyText(l, t.Policy)
		}
		for _, r := range t.Runners {
			tv.Runners = append(tv.Runners, runnerView(l, repo, a.Apply.CommitSHA, r))
		}
		v.Templates = append(v.Templates, tv)
	}
	v.Hint = l.TrString("actions.fleet.runners_hint", shortSHA(a.Apply.CommitSHA), plural(l, templates, "actions.fleet.n_templates", templates), plural(l, want, "actions.fleet.n_runners", want))
	if leaving > 0 {
		v.Hint = l.TrString("actions.fleet.runners_hint_leaving", v.Hint, leaving)
	}
	return v
}

func policyText(l translation.Locale, p anorak_model.FleetPolicy) string {
	if len(p.RepoNames) == 0 && len(p.Repos) == 0 {
		return ""
	}
	parts := []string{strings.Join(p.RepoNames, ", ")}
	if len(p.Refs) > 0 {
		parts = append(parts, strings.Join(p.Refs, ", "))
	}
	if len(p.Events) > 0 {
		parts = append(parts, strings.Join(p.Events, ", "))
	}
	if len(p.Secrets) > 0 {
		parts = append(parts, plural(l, len(p.Secrets), "actions.fleet.secrets", strings.Join(p.Secrets, ", ")))
	}
	return strings.Join(parts, " · ")
}

func runnerView(l translation.Locale, repo *repo_model.Repository, applied string, r anorak_service.FleetRunnerStatus) fleetRunnerView {
	s := r.Slot
	v := fleetRunnerView{Idx: s.Idx, Name: s.Key, Commit: commitOf(repo, r.Commit), Old: r.Commit != "" && r.Commit != applied, Version: "—"}
	if r.Runner != nil && r.Runner.Version != "" {
		v.Version = r.Runner.Version
	}
	if s.PhaseUnix > 0 {
		v.Since = shortSince(l, time.Since(s.PhaseUnix.AsTime()))
	}
	switch s.Phase {
	case anorak_model.FleetSlotCreating:
		v.State, v.Dot = l.TrString("actions.fleet.state_starting"), "fl-d-wait"
	case anorak_model.FleetSlotLoading:
		v.State, v.Dot = l.TrString("actions.fleet.state_loading"), "fl-d-wait"
	case anorak_model.FleetSlotReady:
		switch {
		case r.Task != nil:
			v.State, v.Dot = l.TrString("actions.fleet.state_busy"), "fl-d-run"
		case r.Runner == nil || !r.Runner.IsOnline():
			v.State, v.Dot = l.TrString("actions.fleet.state_offline"), "fl-d-fail"
		default:
			v.State, v.Dot, v.Idle = l.TrString("actions.fleet.state_ready"), "fl-d-ok", true
		}
	default:
		v.State, v.Dot = l.TrString("actions.fleet.state_leaving"), "fl-d-none"
	}
	if t := r.Task; t != nil && t.Job != nil {
		v.JobName = t.Job.Name
		v.Where = jobWhere(t.Job)
		if t.Job.Run != nil {
			v.JobLink = t.Job.Run.Link()
		}
	}
	return v
}

func jobWhere(j *actions_model.ActionRunJob) string {
	if j.Run == nil || j.Run.Repo == nil {
		return ""
	}
	return fmt.Sprintf("%s #%d", j.Run.Repo.FullName(), j.Run.Index)
}

func newFleetCapacityView(l translation.Locale, s *anorak_service.FleetStatus, trials []*anorak_model.FleetTrial) *fleetCapacityView {
	v := &fleetCapacityView{}
	c := s.Capacity
	switch {
	case c == nil && s.CapacityAbsent == anorak_service.CapacityNone:
		return nil
	case c == nil:
		v.Absent = "actions.fleet.capacity_" + s.CapacityAbsent
		return v
	}
	if s.HeadWaits() {
		v.ForHead = shortSHA(s.Head.Commit)
	}
	v.Limits = c.Limits
	n, trialCPU, trialMemory := activeTrials(trials) // counted here only: they don't hold up an apply
	v.CPU = fleetBar(c.PeakCPUs+trialCPU, c.CPUs, float64(s.OneOff)*runners.OneOffCPU+trialCPU)
	v.Memory = fleetBar(float64(c.PeakMemory+trialMemory)/gib, float64(c.Memory)/gib, float64(int64(s.OneOff)*runners.OneOffMemory+trialMemory)/gib)
	var parts []string
	switch s.OneOff {
	case 0:
	case 1:
		parts = append(parts, l.TrString("actions.fleet.outside_one", num(runners.OneOffCPU), num(runners.OneOffMemory/gib)))
	default:
		parts = append(parts, l.TrString("actions.fleet.outside_many", s.OneOff, num(runners.OneOffCPU), num(runners.OneOffMemory/gib)))
	}
	if n > 0 {
		parts = append(parts, plural(l, n, "actions.fleet.outside_trials", n, num(trialCPU), num(float64(trialMemory)/gib)))
	}
	switch len(parts) {
	case 0:
		v.Outside = l.TrString("actions.fleet.outside_none")
	case 1:
		v.Outside = l.TrString("actions.fleet.outside", parts[0])
	default:
		v.Outside = l.TrString("actions.fleet.outside", l.TrString("actions.fleet.outside_and", parts[0], parts[1]))
	}
	return v
}
