// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	"gitea.dev/services/anorak/runners"
	"gitea.dev/services/audit"
)

var (
	ErrFleetNoRepo   = util.NewInvalidArgumentErrorf("the fleet repository changed: check the fleet again")
	ErrFleetMoved    = util.NewInvalidArgumentErrorf("the fleet repository's default branch moved on: check the new commit")
	ErrFleetUpToDate = util.NewInvalidArgumentErrorf("the runners already follow this commit's runners/ folder")
	errMergerNoAdmin = util.NewInvalidArgumentErrorf("the merger is no longer a site admin")
)

// ErrFleetNeedsConfirm is an apply that needs confirmations it wasn't given
type ErrFleetNeedsConfirm struct {
	Needs    int
	Capacity runners.Capacity
}

func (e ErrFleetNeedsConfirm) Error() string {
	var why []string
	if e.Needs&anorak_model.FleetNeedsLimits != 0 {
		why = append(why, "this machine doesn't enforce runner limits")
	}
	if e.Needs&anorak_model.FleetNeedsCapacity != 0 {
		why = append(why, fmt.Sprintf("the fleet needs %s CPUs and %s at its peak, more than this machine's %s CPUs and %s",
			fmtCPUs(e.Capacity.PeakCPUs), fmtGiB(e.Capacity.PeakMemory), fmtCPUs(e.Capacity.CPUs), fmtGiB(e.Capacity.Memory)))
	}
	return "needs a confirmation: " + strings.Join(why, "; ")
}

func (e ErrFleetNeedsConfirm) Unwrap() error { return util.ErrInvalidArgument }

func fmtCPUs(n float64) string { return fmt.Sprintf("%.4g", n) }

func fmtGiB(n int64) string { return fmt.Sprintf("%.4g GiB", float64(n)/(1024*1024*1024)) }

// FleetRefused lists why a fleet can't be applied
type FleetRefused struct{ Problems []string }

func (e FleetRefused) Error() string { return strings.Join(e.Problems, "\n") }

func (e FleetRefused) Unwrap() error { return util.ErrInvalidArgument }

// builtImage is a recipe template's image as its build found it
type builtImage struct {
	Recipe string
	Bases  map[string]string
	Digest string
}

// fleetImageHost names the fleet's built images in runners. .invalid never resolves, so a runner that lacks its image
// fails at once instead of pulling one from anywhere.
const fleetImageHost = "fleet.anorak.invalid"

func fleetImageRef(template, digest string) string {
	return fleetImageHost + "/" + template + "@" + digest
}

// FleetSpec turns a checked fleet into what its runners need, with a policy hash per template and the spec's hash.
// repos are resolved to IDs here, so a rename or transfer changes nothing and a re-created repo needs an apply;
// missing lists those that don't exist. built holds the recipe templates' images once they are built; the spec's hash
// is the same without them, as it covers what images are built from, not the base digests or images.
func FleetSpec(ctx context.Context, f *runnerfleet.Fleet, built map[string]*builtImage) (spec *anorak_model.FleetSpec, specHash string, missing []string, err error) {
	spec = &anorak_model.FleetSpec{}
	for _, t := range f.Templates {
		labels := slices.Clone(t.Labels)
		slices.Sort(labels)
		st := anorak_model.FleetSpecTemplate{
			Name: t.Name, Labels: labels, From: t.Image.From, CPU: t.CPU, Memory: t.Memory,
			PerJob: t.Lifetime == runnerfleet.PerJob, Count: f.Counts[t.Name],
		}
		for _, name := range t.Repos {
			owner, repoName, _ := strings.Cut(name, "/")
			repo, err := repo_model.GetRepositoryByOwnerAndName(ctx, owner, repoName)
			if repo_model.IsErrRepoNotExist(err) {
				missing = append(missing, fmt.Sprintf("%s/%s.yaml: repository %s doesn't exist", runnerfleet.TemplatesDir, t.Name, name))
				continue
			} else if err != nil {
				return nil, "", nil, err
			}
			st.Policy.Repos, st.Policy.RepoNames = append(st.Policy.Repos, repo.ID), append(st.Policy.RepoNames, name)
		}
		if t.JobsFrom != nil {
			st.Policy.Refs, st.Policy.Events = t.JobsFrom.Refs, t.JobsFrom.Events
		}
		for _, name := range t.Secrets {
			st.Policy.Secrets = append(st.Policy.Secrets, strings.ToUpper(name)) // the store keeps names uppercased
		}
		slices.Sort(st.Policy.Repos)
		for _, path := range t.Cache {
			key := hashJSON(struct {
				Template, Path string
				Repos          []int64
				Refs, Events   []string
			}{t.Name, path, st.Policy.Repos, st.Policy.Refs, st.Policy.Events})
			st.Caches = append(st.Caches, anorak_model.FleetCache{Path: path, Volume: anorak_model.FleetCacheVolume(t.Name, key), Key: key})
		}
		if t.Image.HasRecipe() {
			st.Source = hashJSON([]any{runnerfleet.GeneratorVersion, t.Image.From, t.Image.Packages, t.Image.Run, t.Image.Containerfile, t.Context})
			if b := built[t.Name]; b != nil {
				st.Recipe, st.Bases, st.Image = b.Recipe, b.Bases, fleetImageRef(t.Name, b.Digest)
			}
		}
		st.PolicyHash = hashJSON(struct {
			Labels  []string
			From    string
			CPU     float64
			Memory  int64
			PerJob  bool
			Repos   []int64
			Refs    []string
			Events  []string
			Secrets []string
			Image   string                    `json:",omitempty"`
			Caches  []anorak_model.FleetCache `json:",omitempty"` // a mount is fixed per runner container
		}{st.Labels, st.From, st.CPU, st.Memory, st.PerJob, st.Policy.Repos, st.Policy.Refs, st.Policy.Events, st.Policy.Secrets, st.Image, st.Caches})
		spec.Templates = append(spec.Templates, st)
	}
	return spec, specSourceHash(spec), missing, nil
}

// specSourceHash hashes the spec without what a build finds, so an approval and its applied fleet hash alike
func specSourceHash(spec *anorak_model.FleetSpec) string {
	src := anorak_model.FleetSpec{Templates: slices.Clone(spec.Templates)}
	for i := range src.Templates {
		if t := &src.Templates[i]; t.Source != "" {
			t.PolicyHash, t.Recipe, t.Bases, t.Image = "", "", nil, ""
		}
	}
	return hashJSON(src)
}

func fleetHasRecipes(f *runnerfleet.Fleet) bool {
	return slices.ContainsFunc(f.Templates, func(t *runnerfleet.Template) bool { return t.Image.HasRecipe() })
}

func hashJSON(v any) string {
	data, _ := json.Marshal(v)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// FleetGates lists what can't be applied: image recipes without the packages registry their images are kept in
func FleetGates(f *runnerfleet.Fleet) []string {
	var problems []string
	for _, t := range f.Templates {
		file := runnerfleet.TemplatesDir + "/" + t.Name + ".yaml"
		if t.Image.HasRecipe() && !setting.Packages.Enabled {
			problems = append(problems, file+": image recipes need packages turned on, as their images are kept there")
		}
	}
	return problems
}

// appliedImagesMissing reports whether an image the applied fleet's runners take is gone from the registry, as a
// cleanup rule can delete it; then the same commit can be applied again, which builds it again
func appliedImagesMissing(ctx context.Context, applied *anorak_model.FleetApply) (bool, error) {
	spec, err := applied.LoadSpec()
	if err != nil {
		return false, err
	}
	for _, t := range spec.Templates {
		_, d, ok := cutDigest(t.Image)
		if !ok {
			continue
		}
		img, err := anorak_model.GetReadyFleetImageByDigest(ctx, 0, d)
		if errors.Is(err, util.ErrNotExist) {
			return true, nil
		} else if err != nil {
			return false, err
		}
		if exists, err := fleetImageExists(ctx, img.PackageOwnerID, d); err != nil || !exists {
			return !exists, err
		}
	}
	return false, nil
}

// ApplyFleet applies the fleet in runners/ of the fleet repository at commit, which must be its default branch's head,
// for a site admin's Apply. confirmed is what the admin confirmed for this commit.
func ApplyFleet(ctx context.Context, doer *user_model.User, repoID int64, commit string, confirmed int) (*anorak_model.FleetApply, error) {
	row := &anorak_model.FleetApply{RepoID: repoID, CommitSHA: commit, DoerID: doer.ID, How: anorak_model.FleetHowApply, Confirmed: confirmed}
	return applyFleet(ctx, doer, row, nil)
}

// noteFleetMerge applies a site admin's merge into the fleet repository's default branch by itself. It's recorded
// first, so a restart before it's applied applies it at the next start. A promote's merge only records its commit on
// the promote's row: the promote applies it with its confirmations once the merge returns.
func noteFleetMerge(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest) {
	if pr.MergedCommitID == "" {
		return
	}
	if row, err := anorak_model.GetMergingFleetApply(ctx, pr.ID); err != nil {
		log.Error("%s fleet: the promote of #%d: %v", logPrefix, pr.Index, err)
		return
	} else if row != nil {
		if _, err := anorak_model.MergedFleetApply(ctx, row, pr.MergedCommitID); err != nil {
			log.Error("%s fleet: recording the promote of %s: %v", logPrefix, pr.MergedCommitID, err)
		}
		return
	}
	if doer == nil || !doer.IsAdmin {
		return
	}
	repoID, err := anorak_model.GetFleetRepoID(ctx, 0)
	if err != nil || repoID == 0 || repoID != pr.BaseRepoID {
		return
	}
	if err := pr.LoadBaseRepo(ctx); err != nil || pr.BaseBranch != pr.BaseRepo.DefaultBranch {
		return
	}
	row := &anorak_model.FleetApply{
		RepoID: repoID, CommitSHA: pr.MergedCommitID, DoerID: doer.ID, How: anorak_model.FleetHowMerge,
		State: anorak_model.FleetApplyPending,
	}
	if err := db.Insert(ctx, row); err != nil {
		log.Error("%s fleet: recording the merge of %s: %v", logPrefix, pr.MergedCommitID, err)
		return
	}
	applyFleetMerge(ctx, row)
}

// ApplyPendingFleetMerges applies the merges a restart cut short, oldest first; only the head's can still apply. A
// promote cut short between its merge and recording it takes its pull request's merge commit first; one whose pull
// request never merged is dropped.
func ApplyPendingFleetMerges(ctx context.Context) {
	settleMergingFleetApplies(ctx)
	rows, err := anorak_model.ListFleetApplies(ctx, 0, anorak_model.FleetApplyPending)
	if err != nil {
		log.Error("%s fleet: pending merges: %v", logPrefix, err)
		return
	}
	for _, row := range rows {
		applyFleetMerge(ctx, row)
	}
}

// promotesMerging holds the pull requests this process's promotes are merging; any other merging row was cut short
var promotesMerging sync.Map

func settleMergingFleetApplies(ctx context.Context) {
	rows, err := anorak_model.ListFleetApplies(ctx, 0, anorak_model.FleetApplyMerging)
	if err != nil {
		log.Error("%s fleet: promotes cut short: %v", logPrefix, err)
		return
	}
	for _, row := range rows {
		if _, ours := promotesMerging.Load(row.PullID); ours {
			continue
		}
		pr, err := issues_model.GetPullRequestByID(ctx, row.PullID)
		if err != nil && !issues_model.IsErrPullRequestNotExist(err) {
			log.Error("%s fleet: the promote of pull request %d: %v", logPrefix, row.PullID, err)
			continue
		}
		if err == nil && pr.HasMerged && pr.MergedCommitID != "" {
			if _, err := anorak_model.MergedFleetApply(ctx, row, pr.MergedCommitID); err != nil {
				log.Error("%s fleet: recording the promote of %s: %v", logPrefix, pr.MergedCommitID, err)
			}
			continue
		}
		if _, err := db.GetEngine(ctx).Where("id = ? AND state = ?", row.ID, anorak_model.FleetApplyMerging).Delete(new(anorak_model.FleetApply)); err != nil {
			log.Error("%s fleet: %v", logPrefix, err)
		}
	}
}

func applyFleetMerge(ctx context.Context, row *anorak_model.FleetApply) {
	doer, err := user_model.GetUserByID(ctx, row.DoerID)
	if err == nil && !doer.IsAdmin {
		err = errMergerNoAdmin
	}
	if err == nil {
		_, err = applyFleet(ctx, doer, row, nil)
	}
	settleFleetApply(ctx, row, err)
}

// settleFleetApply records how a merge's or a build's apply ended when it didn't apply: waiting for a confirmation,
// skipped for a newer commit, refused; an error of the machine leaves it for the next start
func settleFleetApply(ctx context.Context, row *anorak_model.FleetApply, err error) {
	_, waits := errors.AsType[ErrFleetNeedsConfirm](err)
	switch {
	case err == nil:
		return
	case errors.Is(err, ErrFleetUpToDate):
		if _, err := db.DeleteByID[anorak_model.FleetApply](ctx, row.ID); err != nil {
			log.Error("%s fleet: %v", logPrefix, err)
		}
		return
	case waits, errors.Is(err, runners.ErrNotEnabled): // no runner containers here: Apply takes it once there are
		row.State = anorak_model.FleetApplyWaiting
	case errors.Is(err, ErrFleetMoved), errors.Is(err, ErrFleetNoRepo), errors.Is(err, errFleetBuildStale):
		row.State = anorak_model.FleetApplySkipped
	case errors.Is(err, util.ErrInvalidArgument): // problems in the files, what can't be applied yet, conflicts
		row.State = anorak_model.FleetApplyRefused
	default:
		log.Error("%s fleet: applying %s, kept for the next start: %v", logPrefix, row.CommitSHA, err)
		return
	}
	row.Message = err.Error()
	if err := anorak_model.WithFleet(ctx, func(ctx context.Context) error {
		return anorak_model.SettleFleetApply(ctx, row, "state", "needs", "message")
	}); err != nil {
		log.Error("%s fleet: %v", logPrefix, err)
	}
}

var (
	ErrFleetBuilding   = util.NewInvalidArgumentErrorf("this commit's images are being built already")
	errFleetBuildStale = util.NewInvalidArgumentErrorf("a newer apply replaced this one")
)

// applyFleet checks and applies, all under the fleet lock, so applies take turns and every one that could supersede
// another waits for it. row is the apply: a pending merge's row, a new Apply's, or a building one's. A fleet with image
// recipes is approved first: its row goes to building, and the build worker applies it with built, its images.
func applyFleet(ctx context.Context, doer *user_model.User, row *anorak_model.FleetApply, built map[string]*builtImage) (*anorak_model.FleetApply, error) {
	var repo *repo_model.Repository
	err := anorak_model.WithFleet(ctx, func(ctx context.Context) (err error) {
		repo, err = applyFleetLocked(ctx, row, built, nil)
		return err
	})
	if err != nil {
		return nil, err
	}
	fleetApplied(ctx, doer, row, repo, built != nil)
	return row, nil
}

// applyFleetLocked is applyFleet's check and apply, for a caller that holds the fleet lock. retire are runner
// containers outside the fleet that make way for it: the conflict check skips them and the apply disables them, so they
// take no job once it applies; the caller deletes them after.
func applyFleetLocked(ctx context.Context, row *anorak_model.FleetApply, built map[string]*builtImage, retire map[int64]bool) (*repo_model.Repository, error) {
	repo, gone, err := FleetRepo(ctx)
	if err != nil {
		return nil, err
	} else if gone || repo == nil || repo.ID != row.RepoID {
		return nil, ErrFleetNoRepo
	}
	return repo, applyFleetTo(ctx, repo, row, built, retire)
}

func applyFleetTo(ctx context.Context, repo *repo_model.Repository, row *anorak_model.FleetApply, built map[string]*builtImage, retire map[int64]bool) error {
	if err := runners.Check(); err != nil {
		return err
	}
	if err := runners.CheckAddress(); err != nil {
		return err
	}
	if built != nil {
		if err := checkFleetBuildCurrent(ctx, row); err != nil {
			return err
		}
	}
	fleet, head, err := ReadFleet(ctx, repo)
	if problems, ok := errors.AsType[runnerfleet.Errors](err); ok {
		return FleetRefused{Problems: strings.Split(problems.Error(), "\n")}
	} else if err != nil {
		return err
	}
	if head != row.CommitSHA {
		return ErrFleetMoved
	}
	spec, specHash, missing, err := FleetSpec(ctx, fleet, built)
	if err != nil {
		return err
	}
	if gates := append(FleetGates(fleet), missing...); len(gates) > 0 {
		return FleetRefused{Problems: gates}
	}
	data, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	applied, err := anorak_model.LatestFleetApply(ctx, 0, anorak_model.FleetApplyApplied)
	if err != nil {
		return err
	}
	switch {
	case applied == nil:
	case built != nil && applied.Spec == string(data): // a rebuild of a missing image that came out the same
		return ErrFleetUpToDate
	case built == nil && applied.SpecHash == specHash:
		if missing, err := appliedImagesMissing(ctx, applied); err != nil {
			return err
		} else if !missing {
			return ErrFleetUpToDate
		}
	}
	capacity, err := runners.FleetCapacity(ctx, spec, retire)
	if err != nil {
		return err
	}
	row.Needs = capacity.Needs()
	if left := row.Needs &^ row.Confirmed; left != 0 {
		return ErrFleetNeedsConfirm{Needs: left, Capacity: capacity}
	}
	if built == nil && fleetHasRecipes(fleet) {
		return approveFleetBuild(ctx, row, specHash)
	}
	row.State, row.Message, row.SpecHash, row.Spec = anorak_model.FleetApplyApplied, "", specHash, string(data)
	return anorak_model.WithFleetLabels(ctx, func(ctx context.Context) error {
		return db.WithTx(ctx, func(ctx context.Context) error {
			if id, err := anorak_model.GetFleetRepoID(ctx, 0); err != nil {
				return err
			} else if id != row.RepoID {
				return ErrFleetNoRepo
			}
			if built != nil {
				if err := checkFleetBuildCurrent(ctx, row); err != nil {
					return err
				}
			}
			retired, err := checkFleetConflicts(ctx, spec, retire)
			if err != nil {
				return err
			}
			for _, r := range retired {
				if err := actions_model.SetRunnerDisabled(ctx, r, true); err != nil {
					return err
				}
			}
			labels := map[string]string{}
			for _, t := range spec.Templates {
				for _, l := range t.Labels {
					labels[l] = t.Name
				}
			}
			if err := anorak_model.ReplaceFleetLabels(ctx, 0, labels); err != nil {
				return err
			}
			if row.ID == 0 {
				if err := db.Insert(ctx, row); err != nil {
					return err
				}
			} else if err := anorak_model.UpdateFleetApply(ctx, row, "state", "message", "needs", "confirmed", "spec_hash", "spec"); err != nil {
				return err
			}
			if err := anorak_model.SkipFleetBuilds(ctx, 0, row.ID, "", "a newer commit was applied"); err != nil {
				return err
			}
			return anorak_model.RetireFleetSlots(ctx, spec)
		})
	})
}

// fleetApplied does what follows an apply once the fleet lock is released
func fleetApplied(ctx context.Context, doer *user_model.User, row *anorak_model.FleetApply, repo *repo_model.Repository, built bool) {
	cancelFleetBuildsBefore(row.ID, "")
	if !built { // a built apply's approval was recorded when it was approved
		audit.RecordAs(ctx, doer, audit_model.SystemAnorakFleetApply, nil, "fleet_repo", repo.FullName(), "commit", row.CommitSHA,
			"how", row.How, "confirmed", confirmedNames(row.Confirmed&row.Needs), "images", imagesNote(row))
	}
	if row.State == anorak_model.FleetApplyBuilding {
		KickFleetBuilds()
		return
	}
	runners.KickFleet()
}

func imagesNote(row *anorak_model.FleetApply) string {
	if row.State == anorak_model.FleetApplyBuilding {
		return "building"
	}
	return "none"
}

// approveFleetBuild records an approved fleet with image recipes as building; older approvals still building become
// stale. One build of a commit at a time: a second Apply of it is refused.
func approveFleetBuild(ctx context.Context, row *anorak_model.FleetApply, specHash string) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		if busy, err := anorak_model.LatestFleetApply(ctx, 0, anorak_model.FleetApplyBuilding); err != nil {
			return err
		} else if busy != nil && busy.ID != row.ID && busy.CommitSHA == row.CommitSHA {
			return ErrFleetBuilding
		}
		row.State, row.Message, row.SpecHash = anorak_model.FleetApplyBuilding, "", specHash
		if row.ID == 0 {
			if err := db.Insert(ctx, row); err != nil {
				return err
			}
		} else if err := anorak_model.UpdateFleetApply(ctx, row, "state", "message", "needs", "confirmed", "spec_hash"); err != nil {
			return err
		}
		return anorak_model.SkipFleetBuilds(ctx, 0, row.ID, "", "a newer commit was approved")
	})
}

// checkFleetBuildCurrent lets a building apply finish only while it is still building and no apply came after it
func checkFleetBuildCurrent(ctx context.Context, row *anorak_model.FleetApply) error {
	cur, err := anorak_model.GetFleetApply(ctx, row.ID)
	if err != nil {
		return err
	}
	if cur == nil || cur.State != anorak_model.FleetApplyBuilding {
		return errFleetBuildStale
	}
	if newer, err := anorak_model.NewerFleetApplyExists(ctx, 0, row.ID); err != nil {
		return err
	} else if newer {
		return errFleetBuildStale
	}
	return nil
}

// noteFleetPush makes the builds of every other commit stale when the fleet repo's default branch moves, by anyone
func noteFleetPush(ctx context.Context, repo *repo_model.Repository, ref git.RefName, newSHA string) {
	if !ref.IsBranch() || ref.BranchName() != repo.DefaultBranch {
		return
	}
	if id, err := anorak_model.GetFleetRepoID(ctx, 0); err != nil || id != repo.ID {
		return
	}
	short := newSHA
	if len(short) > 10 {
		short = short[:10]
	}
	if err := anorak_model.WithFleet(ctx, func(ctx context.Context) error {
		return anorak_model.SkipFleetBuilds(ctx, 0, 0, newSHA, "the default branch moved on to "+short)
	}); err != nil {
		log.Error("%s fleet: %v", logPrefix, err)
		return
	}
	cancelFleetBuildsBefore(0, newSHA)
}

func confirmedNames(c int) string {
	var names []string
	if c&anorak_model.FleetNeedsLimits != 0 {
		names = append(names, "no enforced limits")
	}
	if c&anorak_model.FleetNeedsCapacity != 0 {
		names = append(names, "over capacity")
	}
	if len(names) == 0 {
		return "nothing"
	}
	return strings.Join(names, ", ")
}

// checkFleetConflicts refuses the fleet while a runner no fleet slot owns carries one of its labels, other than the
// runner containers in retire, which make way for it: those it answers
func checkFleetConflicts(ctx context.Context, spec *anorak_model.FleetSpec, retire map[int64]bool) ([]*actions_model.ActionRunner, error) {
	clashes, err := fleetClashes(ctx, spec)
	if err != nil {
		return nil, err
	}
	var problems []string
	var retired []*actions_model.ActionRunner
	for _, c := range clashes {
		if retire[c.Runner.ID] && c.Removable {
			retired = append(retired, c.Runner)
		} else {
			problems = append(problems, c.Problem())
		}
	}
	if len(problems) > 0 {
		return nil, FleetRefused{Problems: problems}
	}
	return retired, nil
}

// fleetClash is a runner outside the fleet that carries a label of one of its templates
type fleetClash struct {
	Runner    *actions_model.ActionRunner
	Label     string // the first of its labels the fleet takes
	Template  string
	Removable bool // a runner container, which a deploy may remove to make way
}

func (c fleetClash) Problem() string {
	return fmt.Sprintf("%s carries the %q label, which the %s template takes: change or delete that runner first", runnerPlace(c.Runner), c.Label, c.Template)
}

// fleetClashes lists the runners no fleet slot owns that carry one of spec's labels
func fleetClashes(ctx context.Context, spec *anorak_model.FleetSpec) ([]fleetClash, error) {
	labels := map[string]string{}
	for _, t := range spec.Templates {
		for _, l := range t.Labels {
			labels[l] = t.Name
		}
	}
	all, err := db.Find[actions_model.ActionRunner](ctx, actions_model.FindRunnerOptions{})
	if err != nil {
		return nil, err
	}
	owned, err := anorak_model.FleetRunnerIDs(ctx)
	if err != nil {
		return nil, err
	}
	var clashes []fleetClash
	for _, r := range all {
		if owned[r.ID] != nil {
			continue
		}
		for _, l := range r.AgentLabels {
			name, _, _ := strings.Cut(l, ":")
			t, ok := labels[strings.ToLower(strings.TrimSpace(name))]
			if !ok {
				continue
			}
			if err := r.LoadAttributes(ctx); err != nil {
				return nil, err
			}
			clashes = append(clashes, fleetClash{Runner: r, Label: name, Template: t, Removable: runners.IsManaged(r)})
			break
		}
	}
	return clashes, nil
}

func runnerPlace(r *actions_model.ActionRunner) string {
	switch {
	case runners.IsManaged(r):
		return fmt.Sprintf("runner container %q", r.Name)
	case r.RepoID != 0 && r.Repo != nil:
		return fmt.Sprintf("runner %q of repository %s", r.Name, r.Repo.FullName())
	case r.OwnerID != 0 && r.Owner != nil:
		return fmt.Sprintf("runner %q of %s", r.Name, r.Owner.Name)
	}
	return fmt.Sprintf("instance runner %q", r.Name)
}

// FleetHead is how the fleet repository's head stands against the applied fleet, for the Fleet page
type FleetHead struct {
	Applied      bool // the runners already follow the head's runners/
	ImageMissing bool // they would, but an image of theirs is gone, so applying it again builds it again
	Gates        []string
	Needs        int
	Capacity     runners.Capacity
	Err          error // the machine couldn't be read
}

func CheckFleetHead(ctx context.Context, fleet *runnerfleet.Fleet, repo *repo_model.Repository) *FleetHead {
	h := &FleetHead{}
	spec, specHash, missing, err := FleetSpec(ctx, fleet, nil)
	if err != nil {
		h.Err = err
		return h
	}
	h.Gates = append(FleetGates(fleet), missing...)
	applied, err := anorak_model.LatestFleetApply(ctx, 0, anorak_model.FleetApplyApplied)
	if err != nil {
		h.Err = err
		return h
	}
	if h.Applied = applied != nil && applied.SpecHash == specHash; h.Applied {
		if h.ImageMissing, h.Err = appliedImagesMissing(ctx, applied); h.Err != nil {
			return h
		}
		h.Applied = !h.ImageMissing
	}
	if h.Applied || len(h.Gates) > 0 || !runners.Enabled() {
		return h
	}
	h.Capacity, h.Err = runners.FleetCapacity(ctx, spec, nil)
	h.Needs = h.Capacity.Needs()
	return h
}

// FleetSlotCounts counts the fleet's slots per template and phase, for the Fleet page
func FleetSlotCounts(ctx context.Context) (map[string]map[string]int, error) {
	slots, err := anorak_model.ListFleetSlots(ctx, 0)
	if err != nil {
		return nil, err
	}
	counts := map[string]map[string]int{}
	for _, s := range slots {
		if counts[s.Template] == nil {
			counts[s.Template] = map[string]int{}
		}
		counts[s.Template][s.Phase]++
	}
	return counts, nil
}
