// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	"gitea.dev/services/anorak/runners"
	repo_service "gitea.dev/services/repository"
	files_service "gitea.dev/services/repository/files"
)

// FleetDeployPreset is a kind of runner the Add runners form starts from
type FleetDeployPreset struct {
	ID     string                        `json:"id"`
	Name   string                        `json:"name"` // the template it writes, "" to take it from the first label
	Fields pipeline.RunnerTemplateFields `json:"fields"`
}

// FleetDeployPresets start like the Add runner (container) runners they replace: Gitea's runner images, 2 CPUs, 3 GB,
// long-lived
var FleetDeployPresets = []FleetDeployPreset{
	{ID: "ubuntu", Name: "ubuntu", Fields: pipeline.RunnerTemplateFields{
		Labels: []string{"ubuntu-latest", "ubuntu-24.04"}, From: "docker.gitea.com/runner-images:ubuntu-24.04",
		CPU: "2", Memory: "3G", Lifetime: string(runnerfleet.LongLived),
	}},
	{ID: "ubuntu-22-04", Name: "ubuntu-22-04", Fields: pipeline.RunnerTemplateFields{
		Labels: []string{"ubuntu-22.04"}, From: "docker.gitea.com/runner-images:ubuntu-22.04",
		CPU: "2", Memory: "3G", Lifetime: string(runnerfleet.LongLived),
	}},
	{ID: "custom", Fields: pipeline.RunnerTemplateFields{CPU: "2", Memory: "3G", Lifetime: string(runnerfleet.LongLived)}},
}

const fleetRepoName = "fleet"

// FleetDeployInput is the Add runners form: one template, new or one the fleet has, and its count
type FleetDeployInput struct {
	Doer      *user_model.User
	RepoID    int64  // the fleet repository the form read, 0 when there was none
	Head      string // its default branch's head then, "" for none or an empty repository
	Template  string // the template to change, "" for a new one
	Name      string // a new template's name, "" to take it from its first label
	Fields    pipeline.RunnerTemplateFields
	Count     int
	Remove    []int64 // runner containers outside the fleet that carry its labels, removed to make way
	Confirmed int     // anorak_model.FleetNeeds* the admin confirmed
	Check     bool    // check only: nothing is written
}

// FleetDeployInputOf is the deploy the form or the API asks for
func FleetDeployInputOf(doer *user_model.User, o *api.FleetDeployOption) *FleetDeployInput {
	in := &FleetDeployInput{
		Doer: doer, RepoID: o.RepoID, Head: o.Head, Template: o.Template, Name: o.Name, Count: o.Count, Remove: o.Remove, Check: o.Check,
		Fields: pipeline.RunnerTemplateFields{Labels: o.Labels, From: o.From, CPU: o.CPU, Memory: o.Memory, Lifetime: o.Lifetime},
	}
	if o.ConfirmLimits {
		in.Confirmed |= anorak_model.FleetNeedsLimits
	}
	if o.ConfirmCapacity {
		in.Confirmed |= anorak_model.FleetNeedsCapacity
	}
	return in
}

// FleetDeployClash is a runner outside the fleet that carries one of the template's labels
type FleetDeployClash struct {
	ID        int64    `json:"id"`
	Name      string   `json:"name"`
	Label     string   `json:"label"`
	Labels    []string `json:"labels"`
	Busy      bool     `json:"busy"`
	Removable bool     `json:"removable"` // a runner container, which the deploy can remove
	Problem   string   `json:"problem"`
}

// FleetDeployCapacity is this machine against the fleet's peak after the deploy
type FleetDeployCapacity struct {
	CPUs       float64 `json:"cpus"`
	Memory     int64   `json:"memory"`
	PeakCPUs   float64 `json:"peak_cpus"`
	PeakMemory int64   `json:"peak_memory"`
	Limits     bool    `json:"limits"`
}

// FleetDeployResult is what a check found, or what a deploy did
type FleetDeployResult struct {
	Repo      string `json:"repo"` // the fleet repository, or the one the deploy makes
	RepoLink  string `json:"repo_link,omitempty"`
	NewRepo   bool   `json:"new_repo,omitempty"` // made by this deploy, or made by it when it runs
	Template  string `json:"template"`
	Count     int    `json:"count"`
	WasCount  int    `json:"was_count"`
	Protected bool   `json:"protected,omitempty"` // the default branch takes no direct commit, so a deploy opens a pull request

	Problems []ProposalFinding    `json:"problems"`
	Refusals []string             `json:"refusals"` // what stops the deploy that isn't a field's: runners in the way, pending changes, gates
	Clashes  []FleetDeployClash   `json:"clashes"`
	Needs    []string             `json:"needs"` // limits, capacity: what the deploy needs confirmed
	Capacity *FleetDeployCapacity `json:"capacity,omitempty"`

	Commit       string        `json:"commit,omitempty"`
	CommitLink   string        `json:"commit_link,omitempty"`
	Pull         *ProposalPull `json:"pull,omitempty"`
	Applied      string        `json:"applied,omitempty"` // applied, or building when its images are built first
	ApplyError   string        `json:"apply_error,omitempty"`
	Removed      []string      `json:"removed"`
	RemoveErrors []string      `json:"remove_errors"`
}

// Ready reports whether a deploy may run: no problems, nothing refused, every confirmation given
func (r *FleetDeployResult) Ready() bool {
	return len(r.Problems) == 0 && len(r.Refusals) == 0 && len(r.Needs) == 0
}

// ErrFleetDeployStale is a form that read another fleet repository or head than there is now
var ErrFleetDeployStale = util.NewInvalidArgumentErrorf("the fleet changed since the form opened: open it again")

// ErrFleetDeployRefused is a deploy its check doesn't allow; the result says why
var ErrFleetDeployRefused = util.NewInvalidArgumentErrorf("the deploy can't run as it is")

var notNameRE = regexp.MustCompile(`[^a-z0-9-]+`)

// templateNameFor turns a label into a template name: labels may hold dots and capitals, names may not
func templateNameFor(label string) string {
	name := strings.Trim(notNameRE.ReplaceAllString(strings.ToLower(label), "-"), "-")
	if len(name) > 31 {
		name = strings.TrimRight(name[:31], "-")
	}
	return name
}

// DeployFleet checks the form and, unless in.Check, deploys it for a site admin: it makes the fleet repository when
// there is none, writes the template and its count as one commit by the admin on the default branch and applies that
// commit, or opens a pull request when the branch takes no direct commit. The check, the repository it makes and the
// apply hold the fleet lock, so they take turns with applies, merges' applies and repository changes; the commit is
// written between them, as its push's hooks take the lock too. The runner containers it retires are disabled by the
// apply and removed after it.
func DeployFleet(ctx context.Context, in *FleetDeployInput) (*FleetDeployResult, error) {
	if in.Doer == nil || !in.Doer.IsAdmin {
		return nil, util.ErrPermissionDenied
	}
	if !runners.Enabled() {
		return nil, runners.ErrNotEnabled
	}
	if err := runners.CheckAddress(); err != nil {
		return nil, err
	}
	res := &FleetDeployResult{Problems: []ProposalFinding{}, Refusals: []string{}, Clashes: []FleetDeployClash{}, Needs: []string{}, Removed: []string{}, RemoveErrors: []string{}}
	var (
		row     *anorak_model.FleetApply
		repo    *repo_model.Repository
		retired []*actions_model.ActionRunner
	)
	var d *fleetDeploy
	err := anorak_model.WithFleet(ctx, func(ctx context.Context) (err error) {
		if d, err = readFleetDeploy(ctx, in, res); err != nil || !res.Ready() || in.Check || d.repo != nil {
			return err
		}
		d.repo, err = makeFleetRepo(ctx, in.Doer, res.Repo) // its own pushes come before it's the fleet repository
		if err == nil {
			res.RepoLink = d.repo.Link()
		}
		return err
	})
	if err != nil || !res.Ready() || in.Check {
		if err == nil && !in.Check {
			err = ErrFleetDeployRefused
		}
		return res, err
	}
	repo = d.repo
	message := fmt.Sprintf("Deploy %d %s runners", res.Count, res.Template)
	if d.existing {
		message = fmt.Sprintf("Set %s runners to %d", res.Template, res.Count)
	}
	// written without the lock, which the push's own hooks take; the fast-forward refuses a branch that moved since
	commit, err := writeFleetDeploy(ctx, in.Doer, d, message)
	if pushed, ok := errors.AsType[*ProposalFieldError](err); ok && pushed.Field == "pull" { // the default branch takes no direct commit
		res.Pull, err = proposeFleetDeploy(ctx, in.Doer, d, message)
		if _, stale := errors.AsType[*ProposalStale](err); stale {
			err = ErrFleetDeployStale
		}
		return res, err
	} else if _, moved := errors.AsType[*ProposalRefused](err); moved {
		return res, ErrFleetDeployStale
	} else if err != nil {
		return res, err
	}
	res.Commit, res.CommitLink = commit, repo.CommitLink(commit)
	row = &anorak_model.FleetApply{RepoID: repo.ID, CommitSHA: commit, DoerID: in.Doer.ID, How: anorak_model.FleetHowApply, Confirmed: in.Confirmed}
	retire := map[int64]bool{}
	for _, c := range res.Clashes {
		retire[c.ID] = true
	}
	if err := anorak_model.WithFleet(ctx, func(ctx context.Context) error { // checks again that the head is this commit
		if _, err := applyFleetLocked(ctx, row, nil, retire); err != nil {
			res.ApplyError, row = err.Error(), nil // the commit stays, as a pending change the Fleet page offers to apply
			return nil
		}
		res.Applied = util.Iif(row.State == anorak_model.FleetApplyBuilding, "building", "applied")
		for _, c := range res.Clashes {
			if r, err := actions_model.GetRunnerByID(ctx, c.ID); err == nil && r.IsDisabled {
				retired = append(retired, r)
			}
		}
		return nil
	}); err != nil {
		return res, err
	}
	if row != nil {
		fleetApplied(ctx, in.Doer, row, repo, false)
	}
	for _, r := range retired { // after the lock, as Delete takes the runner containers' lock first
		if err := runners.Delete(ctx, r); err != nil {
			log.Error("%s fleet deploy: removing runner container %s: %v", logPrefix, r.Name, err)
			res.RemoveErrors = append(res.RemoveErrors, fmt.Sprintf("%s: %v", r.Name, err))
			continue
		}
		res.Removed = append(res.Removed, r.Name)
	}
	return res, nil
}

// fleetDeploy is a checked form: where it writes and what
type fleetDeploy struct {
	repo     *repo_model.Repository // nil when the deploy makes it
	head     string
	files    []ProposalFile
	existing bool
}

// readFleetDeploy checks the form against the fleet as it is and fills res; it writes nothing
func readFleetDeploy(ctx context.Context, in *FleetDeployInput, res *FleetDeployResult) (*fleetDeploy, error) {
	repo, gone, err := FleetRepo(ctx)
	if err != nil {
		return nil, err
	}
	if gone {
		repo = nil
	}
	d := &fleetDeploy{repo: repo}
	var (
		entries []runnerfleet.Entry
		gitRepo *git.Repository
		commit  *git.Commit
	)
	switch {
	case repo == nil && in.RepoID != 0, repo != nil && in.RepoID != repo.ID:
		return nil, ErrFleetDeployStale
	case repo == nil:
		name, err := freeFleetRepoName(ctx, in.Doer)
		if err != nil {
			return nil, err
		}
		res.Repo, res.NewRepo = in.Doer.Name+"/"+name, true
	default:
		res.Repo, res.RepoLink = repo.FullName(), repo.Link()
		if !repo.IsEmpty {
			var closer io.Closer
			if gitRepo, closer, err = git.RepositoryFromContextOrOpen(ctx, repo); err != nil {
				return nil, err
			}
			defer closer.Close()
			if commit, err = gitRepo.GetBranchCommit(ctx, repo.DefaultBranch); err != nil {
				return nil, err
			}
			d.head = commit.ID.String()
			entries, err = fleetEntries(ctx, gitRepo, commit)
			if problems, ok := errors.AsType[runnerfleet.Errors](err); ok {
				res.Refusals = append(res.Refusals, "runners/ in "+repo.FullName()+" has problems: fix them on the Fleet page first: "+problems.Error())
				return d, nil
			} else if err != nil {
				return nil, err
			}
		}
	}
	if in.Head != d.head {
		return nil, ErrFleetDeployStale
	}
	if repo != nil && repo.IsArchived {
		res.Refusals = append(res.Refusals, "the fleet repository is archived")
		return d, nil
	}

	headFleet, problems := runnerfleet.Load(entries)
	if problems != nil {
		res.Problems = fleetFindings(problems)
		return d, nil
	}
	if pending, err := fleetPending(ctx, headFleet); err != nil {
		return nil, err
	} else if pending && repo == nil {
		res.Refusals = append(res.Refusals, "the runners still follow a fleet whose repository is no longer the fleet repository: pick a fleet repository on the Fleet page first")
		return d, nil
	} else if pending {
		res.Refusals = append(res.Refusals, "runners/ in "+res.Repo+" has changes that aren't applied yet: apply or undo them on the Fleet page first")
		return d, nil
	}
	if d.files, err = deployFiles(ctx, gitRepo, commit, headFleet, in, res); err != nil || len(res.Problems) > 0 {
		return d, err
	}
	d.existing = in.Template != ""
	fleet, problems := runnerfleet.Load(overlayFleetEntries(entries, d.files))
	if problems != nil {
		res.Problems = fleetFindings(problems)
		return d, nil
	}
	spec, _, missing, err := FleetSpec(ctx, fleet, nil)
	if err != nil {
		return nil, err
	}
	if repo != nil {
		gates, err := FleetGates(ctx, fleet, repo)
		if err != nil {
			return nil, err
		}
		res.Refusals = append(res.Refusals, gates...)
	}
	res.Refusals = append(res.Refusals, missing...)

	clashes, err := fleetClashes(ctx, spec)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(clashes))
	for _, c := range clashes {
		ids = append(ids, c.Runner.ID)
	}
	running, err := anorak_model.RunningTasksOfRunners(ctx, ids)
	if err != nil {
		return nil, err
	}
	leaving := map[int64]bool{}
	for _, c := range clashes {
		dc := FleetDeployClash{ID: c.Runner.ID, Name: c.Runner.Name, Label: c.Label, Labels: c.Runner.AgentLabels, Removable: c.Removable, Problem: c.Problem()}
		_, dc.Busy = running[c.Runner.ID]
		res.Clashes = append(res.Clashes, dc)
		if !c.Removable || !slices.Contains(in.Remove, c.Runner.ID) {
			res.Refusals = append(res.Refusals, dc.Problem)
		} else {
			leaving[c.Runner.ID] = true
		}
	}
	if fleetHasRecipes(fleet) && len(leaving) > 0 { // its images build first, and the built apply has nothing to retire
		res.Refusals = append(res.Refusals, "the fleet builds images first, so delete the runners in the way on the Runners page before deploying")
	}
	capacity, err := runners.FleetCapacity(ctx, spec, leaving)
	if err != nil {
		return nil, err
	}
	res.Capacity = &FleetDeployCapacity{CPUs: capacity.CPUs, Memory: capacity.Memory, PeakCPUs: capacity.PeakCPUs, PeakMemory: capacity.PeakMemory, Limits: capacity.Limits}
	if left := capacity.Needs() &^ in.Confirmed; left&anorak_model.FleetNeedsLimits != 0 {
		res.Needs = append(res.Needs, "limits")
	}
	if left := capacity.Needs() &^ in.Confirmed; left&anorak_model.FleetNeedsCapacity != 0 {
		res.Needs = append(res.Needs, "capacity")
	}
	if gitRepo != nil {
		if err := files_service.VerifyBranchProtection(ctx, repo, gitRepo, in.Doer, repo.DefaultBranch, touchedPaths(d.files)); err != nil {
			refusal, ok := errors.AsType[*ProposalFieldError](pushRefusal(err, repo.DefaultBranch))
			if !ok || refusal.Field != "pull" {
				return nil, err
			}
			res.Protected = true
		}
	}
	return d, nil
}

// fleetPending reports whether the head's runners/ isn't what the runners follow: a deploy on top would apply changes
// no site admin looked at
func fleetPending(ctx context.Context, headFleet *runnerfleet.Fleet) (bool, error) {
	applied, err := anorak_model.LatestFleetApply(ctx, 0, anorak_model.FleetApplyApplied)
	if err != nil {
		return false, err
	}
	if applied == nil {
		return len(headFleet.Templates) > 0, nil
	}
	_, specHash, _, err := FleetSpec(ctx, headFleet, nil)
	if err != nil {
		return false, err
	}
	return specHash != applied.SpecHash, nil
}

// deployFiles turns the form into fleet.yaml's and the template's new contents, keeping their comments and order. A
// template the form can't show takes only a count.
func deployFiles(ctx context.Context, gitRepo *git.Repository, commit *git.Commit, headFleet *runnerfleet.Fleet, in *FleetDeployInput, res *FleetDeployResult) ([]ProposalFile, error) {
	field := func(f, msg string) { res.Problems = append(res.Problems, ProposalFinding{Field: f, Message: msg}) }
	name := in.Template
	if name == "" {
		name = in.Name
		if name == "" && len(in.Fields.Labels) > 0 {
			name = templateNameFor(in.Fields.Labels[0])
		}
		switch {
		case name == "":
			field("labels", "give the runners a label, the name runs-on uses")
		case !fleetNameRE.MatchString(name):
			field("name", "a name is a lowercase letter, then lowercase letters, digits or dashes, up to 31 characters")
		case slices.ContainsFunc(headFleet.Templates, func(t *runnerfleet.Template) bool { return t.Name == name }):
			field("name", "the fleet already has "+name+": pick it to change it")
		}
	} else if !slices.ContainsFunc(headFleet.Templates, func(t *runnerfleet.Template) bool { return t.Name == name }) {
		return nil, ErrFleetDeployStale
	}
	if in.Count < 0 || in.Count > runnerfleet.MaxPerTemplate {
		field("count", fmt.Sprintf("from 0 to %d runners", runnerfleet.MaxPerTemplate))
	}
	if len(res.Problems) > 0 {
		return nil, nil
	}
	res.Template, res.Count, res.WasCount = name, in.Count, headFleet.Counts[name]

	read := func(p string) ([]byte, string, error) {
		if commit == nil {
			return nil, "", nil
		}
		te, err := commit.GetTreeEntryByPath(ctx, gitRepo, p)
		if git.IsErrNotExist(err) {
			return nil, "", nil
		} else if err != nil {
			return nil, "", err
		}
		data, err := te.Blob(gitRepo).GetBlobBytes(ctx, runnerfleet.MaxFileSize+1)
		return data, te.ID.String(), err
	}
	var files []ProposalFile
	add := func(p string, old []byte, blob string, ops []FleetEditOp) {
		edited, err := ApplyFleetEdits(p, old, ops)
		if err != nil {
			field(util.Iif(p == runnerfleet.FleetFile, "count", "fields"), err.Error())
			return
		}
		if res.Problems = append(res.Problems, edited.Problems...); !bytes.Equal([]byte(edited.Content), old) {
			files = append(files, ProposalFile{Path: p, Op: util.Iif(blob == "", "create", "update"), Content: []byte(edited.Content), Blob: blob})
		}
	}

	tplPath := runnerfleet.TemplatesDir + "/" + name + ".yaml"
	tplOld, tplBlob, err := read(tplPath)
	if err != nil {
		return nil, err
	}
	if in.Template == "" {
		fields := in.Fields
		add(tplPath, nil, "", []FleetEditOp{{Op: "new_template", Fields: &fields}})
	} else if ops, editable := templateEdits(tplOld, in.Fields); !editable {
		field("fields", "the form can't show "+name+" whole, so only its count changes here: edit the rest on the Fleet page")
	} else if len(ops) > 0 {
		add(tplPath, tplOld, tplBlob, ops)
	}
	fleetOld, fleetBlob, err := read(runnerfleet.FleetFile)
	if err != nil {
		return nil, err
	}
	add(runnerfleet.FleetFile, fleetOld, fleetBlob, []FleetEditOp{{Op: "set_count", Template: name, Count: in.Count}})
	if len(files) == 0 && len(res.Problems) == 0 {
		field("count", "that's what "+name+" has already: change something to deploy")
	}
	return files, nil
}

// formEditable reports whether the Add runners form shows the whole template: no recipe, job rules, secrets or caches
func formEditable(f *FleetTemplateForm) bool {
	return f != nil && len(f.Packages) == 0 && len(f.Run) == 0 && f.Containerfile == "" && len(f.Repos) == 0 &&
		len(f.Refs) == 0 && len(f.Events) == 0 && len(f.Secrets) == 0 && len(f.Cache) == 0
}

// templateEdits are the ops that change a template's form fields to f, none when f is empty or matches. A template
// the form doesn't show whole isn't editable, unless f changes nothing.
func templateEdits(content []byte, f pipeline.RunnerTemplateFields) ([]FleetEditOp, bool) {
	cur := templateForm(content)
	unchanged := len(f.Labels) == 0 && f.From == "" && f.CPU == "" && f.Memory == "" && f.Lifetime == ""
	if unchanged {
		return nil, true
	}
	if !formEditable(cur) {
		return nil, false
	}
	var ops []FleetEditOp
	if !slices.Equal(cur.Labels, f.Labels) {
		ops = append(ops, FleetEditOp{Op: "set_list", Field: "labels", Values: f.Labels})
	}
	for _, s := range []struct{ field, cur, want string }{
		{"image.from", cur.From, f.From},
		{"resources.cpu", cur.CPU, f.CPU},
		{"resources.memory", cur.Memory, f.Memory},
		{"lifetime", cur.Lifetime, f.Lifetime},
	} {
		if s.cur != s.want {
			ops = append(ops, FleetEditOp{Op: "set_field", Field: s.field, Value: s.want})
		}
	}
	return ops, true
}

// freeFleetRepoName is the first of fleet, fleet-2 … fleet-9 the admin can create
func freeFleetRepoName(ctx context.Context, doer *user_model.User) (string, error) {
	for i := 1; i <= 9; i++ {
		name := util.Iif(i == 1, fleetRepoName, fmt.Sprintf("%s-%d", fleetRepoName, i))
		err := repo_service.CheckCreateRepository(ctx, doer, doer, name, false)
		if repo_model.IsErrRepoAlreadyExist(err) || repo_model.IsErrRepoFilesAlreadyExist(err) {
			continue
		}
		return name, err
	}
	return "", util.NewInvalidArgumentErrorf("%s/%s to %s-9 are all taken: pick a pipeline repository on the Fleet page", doer.Name, fleetRepoName, fleetRepoName)
}

// makeFleetRepo makes the admin's private fleet repository named full, a pipeline repository with a README, and makes
// it the fleet repository. A step that fails once it exists leaves it, and the next deploy picks a free name again.
func makeFleetRepo(ctx context.Context, doer *user_model.User, full string) (*repo_model.Repository, error) {
	_, name, _ := strings.Cut(full, "/")
	repo, err := repo_service.CreateRepository(ctx, doer, doer, repo_service.CreateRepoOptions{
		Name:        name,
		Description: "The runner fleet Anorak keeps for this instance",
		Readme:      "Default",
		AutoInit:    true,
		IsPrivate:   true,
		TrustModel:  repo_model.DefaultTrustModel,
	})
	if err != nil {
		return nil, err
	}
	if _, err := files_service.ChangeRepoFiles(ctx, repo, doer, &files_service.ChangeRepoFilesOptions{
		OldBranch: repo.DefaultBranch,
		Message:   "Explain the fleet repository",
		Files:     []*files_service.ChangeRepoFile{{Operation: "update", TreePath: "README.md", ContentReader: strings.NewReader(fleetRepoReadme(repo.Name))}},
	}); err != nil {
		return nil, fmt.Errorf("write the README of %s: %w", repo.FullName(), err)
	}
	if err := setPipelineRepo(ctx, repo, true, 0); err != nil {
		return nil, fmt.Errorf("mark %s as a pipeline repository: %w", repo.FullName(), err)
	}
	if err := setFleetRepoLocked(ctx, doer, repo.ID); err != nil {
		return nil, err
	}
	return repo_model.GetRepositoryByID(ctx, repo.ID) // with the commits it has now
}

func fleetRepoReadme(name string) string {
	return "# " + name + "\n\n" +
		"Anorak keeps this instance's runner fleet here: `runners/templates/` holds a template per kind of runner and " +
		"`runners/fleet.yaml` how many of each. **Add runners** on Site Administration › Actions › Runners writes them, " +
		"and the Fleet page shows and edits them. Every change is a commit, so you can see and undo it.\n"
}

// writeFleetDeploy commits the files on the default branch at the head the check read, by the admin: a fast-forward
// that a branch that moved refuses, or the first commit of an empty repository
func writeFleetDeploy(ctx context.Context, doer *user_model.User, d *fleetDeploy, message string) (string, error) {
	target := func(ctx context.Context) error { return checkFleetTarget(ctx, d.repo.ID, d.repo.DefaultBranch) }
	if d.head != "" {
		return commitOnBranch(ctx, doer, d.repo, d.repo.DefaultBranch, message, d.head, d.files, target)
	}
	changes := make([]*files_service.ChangeRepoFile, 0, len(d.files))
	for _, f := range d.files {
		changes = append(changes, &files_service.ChangeRepoFile{Operation: "create", TreePath: f.Path, ContentReader: bytes.NewReader(f.Content)})
	}
	if d.repo.IsEmpty {
		res, err := files_service.ChangeRepoFiles(ctx, d.repo, doer, &files_service.ChangeRepoFilesOptions{OldBranch: d.repo.DefaultBranch, Message: message, Files: changes})
		if err != nil {
			return "", proposalWriteError(err)
		}
		return res.Commit.SHA, nil
	}
	head, err := openHead(ctx, d.repo) // a repository this deploy just made
	if err != nil {
		return "", err
	}
	return commitOnBranch(ctx, doer, d.repo, d.repo.DefaultBranch, message, head, d.files, target)
}

// proposeFleetDeploy opens the deploy as a pull request, for a default branch that takes no direct commit
func proposeFleetDeploy(ctx context.Context, doer *user_model.User, d *fleetDeploy, title string) (*ProposalPull, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, d.repo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	_, slugName := fleetSuggestion(d.files, map[string][]byte{})
	branch, err := freeBranch(ctx, d.repo, gitRepo, "fleet/"+slugName)
	if err != nil {
		return nil, err
	}
	return ProposeFleet(ctx, &FleetProposalInput{
		Doer: doer, RepoID: d.repo.ID, Branch: d.repo.DefaultBranch, Files: d.files, NewBranch: branch, Title: title, Commit: d.head,
	})
}

func openHead(ctx context.Context, repo *repo_model.Repository) (string, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return "", err
	}
	defer closer.Close()
	commit, err := gitRepo.GetBranchCommit(ctx, repo.DefaultBranch)
	if err != nil {
		return "", err
	}
	return commit.ID.String(), nil
}

// FleetDeployForm is what the Add runners form opens with
type FleetDeployForm struct {
	Repo     string              `json:"repo"` // the fleet repository, or the one the first deploy makes
	RepoID   int64               `json:"repo_id"`
	RepoLink string              `json:"repo_link"`
	NewRepo  bool                `json:"new_repo"`
	Head     string              `json:"head"`
	Presets  []FleetDeployPreset `json:"presets"`
	Kinds    []FleetDeployKind   `json:"kinds"`   // the fleet's templates, by name
	Refused  string              `json:"refused"` // why the fleet can't take a deploy now, "" when it can
}

// FleetDeployKind is a template of the fleet as the form shows it
type FleetDeployKind struct {
	Name     string             `json:"name"`
	Count    int                `json:"count"`
	Form     *FleetTemplateForm `json:"form"`
	Editable bool               `json:"editable"` // false: only its count changes in the form
}

// ReadFleetDeployForm reads the fleet the form opens on, for a site admin
func ReadFleetDeployForm(ctx context.Context, doer *user_model.User) (*FleetDeployForm, error) {
	f := &FleetDeployForm{Presets: FleetDeployPresets, Kinds: []FleetDeployKind{}}
	repo, gone, err := FleetRepo(ctx)
	if err != nil {
		return nil, err
	}
	if repo == nil || gone {
		name, err := freeFleetRepoName(ctx, doer)
		if err != nil {
			f.Refused = err.Error()
			return f, nil //nolint:nilerr // shown in the form
		}
		f.Repo, f.NewRepo = doer.Name+"/"+name, true
		return f, nil
	}
	f.Repo, f.RepoID, f.RepoLink = repo.FullName(), repo.ID, repo.Link()
	if repo.IsEmpty {
		return f, nil
	}
	ed, err := ReadFleetEditor(ctx)
	if err != nil {
		return nil, err
	}
	if ed.RepoID != repo.ID {
		return nil, ErrFleetDeployStale
	}
	f.Head = ed.Commit
	if ed.Refused != "" && len(ed.Files) == 0 { // runners/ has problems
		f.Refused = ed.Refused
		return f, nil
	}
	counts := map[string]int{}
	for _, file := range ed.Files {
		if file.Path == runnerfleet.FleetFile {
			counts = file.Counts
		}
	}
	for _, file := range ed.Files {
		if name, _ := fleetFilePath(file.Path); name != "" {
			f.Kinds = append(f.Kinds, FleetDeployKind{Name: name, Count: counts[name], Form: file.Form, Editable: formEditable(file.Form)})
		}
	}
	return f, nil
}

// FleetDeployStatus is how far a template's runners are, for the form after a deploy
type FleetDeployStatus struct {
	Wanted   int `json:"wanted"`
	Ready    int `json:"ready"`
	Starting int `json:"starting"`
}

// DeployStatus counts the applied template's runners by how far they are
func DeployStatus(ctx context.Context, template string) (*FleetDeployStatus, error) {
	applied, err := anorak_model.LatestFleetApply(ctx, 0, anorak_model.FleetApplyApplied)
	if err != nil || applied == nil {
		return &FleetDeployStatus{}, err
	}
	spec, err := applied.LoadSpec()
	if err != nil {
		return nil, err
	}
	s := &FleetDeployStatus{}
	for _, t := range spec.Templates {
		if t.Name == template {
			s.Wanted = t.Count
		}
	}
	counts, err := FleetSlotCounts(ctx)
	if err != nil {
		return nil, err
	}
	for phase, n := range counts[template] {
		switch phase {
		case anorak_model.FleetSlotReady:
			s.Ready += n
		case anorak_model.FleetSlotCreating, anorak_model.FleetSlotLoading:
			s.Starting += n
		}
	}
	return s, nil
}
