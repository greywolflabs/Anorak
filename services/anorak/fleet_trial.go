// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/db"
	"gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/imageref"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	actions_service "gitea.dev/services/actions"
	"gitea.dev/services/anorak/runners"
	"gitea.dev/services/audit"

	"github.com/opencontainers/image-spec/specs-go"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

// A trial runs one job on a runner made from a template on a branch of the fleet repository, before the template is
// merged. Its image is built from the commit the admin saw into
// a file of its own, never the registry, and loaded into its runner only.

const (
	trialLifetime   = time.Hour
	trialJobsWithin = 7 * 24 * time.Hour // how far back a finished job may be tried again
	maxTrialJobs    = 50
	trialJobBatch   = 500 // jobs read at a time for a template's candidates
	trialJobBatches = 20  // at most, so one dialog never reads the whole table
)

var (
	ErrTrialMoved        = util.NewInvalidArgumentErrorf("the branch moved: check it again")
	ErrTrialLimit        = util.NewInvalidArgumentErrorf("%d trials are running: stop one first", anorak_model.MaxActiveFleetTrials)
	ErrTrialNoTemplate   = util.NewInvalidArgumentErrorf("the branch has no such runner template")
	ErrTrialLabels       = util.NewInvalidArgumentErrorf("the job's runs-on labels aren't all the template's")
	ErrTrialReserved     = util.NewInvalidArgumentErrorf("a trial is running this job already")
	ErrTrialJobRunning   = util.NewInvalidArgumentErrorf("this job is running: wait for its run to finish")
	ErrTrialJobTaken     = util.NewInvalidArgumentErrorf("another runner took the job first")
	ErrTrialRunGoing     = util.NewInvalidArgumentErrorf("its run is still going: wait for it to finish")
	ErrTrialJobTooOld    = util.NewInvalidArgumentErrorf("only jobs that finished in the last 7 days can be tried again")
	ErrTrialJobKind      = util.NewInvalidArgumentErrorf("this job doesn't run on a runner")
	ErrTrialJobNotLast   = util.NewInvalidArgumentErrorf("a newer attempt of this run exists: try its job")
	ErrTrialJobAmbiguous = util.NewInvalidArgumentErrorf("another job of this attempt has the same name")
	errTrialNotAdmin     = util.NewPermissionDeniedErrorf("only site admins start or stop trials")
)

// FleetTrialStart is what a site admin starts: a template at the branch head they saw, and the job it takes
type FleetTrialStart struct {
	Branch, Commit, Template string
	JobID                    int64
}

// trialSource reads the fleet on a branch of the fleet repository at its head
func trialSource(ctx context.Context, branch string) (*repo_model.Repository, *runnerfleet.Fleet, string, error) {
	return trialSourceAt(ctx, branch, "")
}

// trialSourceAt reads the fleet on a branch of the fleet repository at commit, or at its head for ""
func trialSourceAt(ctx context.Context, branch, at string) (*repo_model.Repository, *runnerfleet.Fleet, string, error) {
	repo, gone, err := FleetRepo(ctx)
	if err != nil {
		return nil, nil, "", err
	} else if repo == nil || gone {
		return nil, nil, "", ErrFleetNoRepo
	}
	if repo.IsEmpty {
		return nil, nil, "", util.NewNotExistErrorf("the fleet repository has no branch %q", branch)
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return nil, nil, "", err
	}
	defer closer.Close()
	commit, err := gitRepo.GetBranchCommit(ctx, branch)
	if git.IsErrNotExist(err) {
		return nil, nil, "", util.NewNotExistErrorf("the fleet repository has no branch %q", branch)
	} else if err != nil {
		return nil, nil, "", err
	}
	if at != "" && at != commit.ID.String() {
		if commit, err = gitRepo.GetCommit(ctx, at); git.IsErrNotExist(err) {
			return nil, nil, "", util.NewNotExistErrorf("the fleet repository has no commit %q", at)
		} else if err != nil {
			return nil, nil, "", err
		}
	}
	fleet, sha, err := readFleetCommit(ctx, gitRepo, commit)
	if problems, ok := errors.AsType[runnerfleet.Errors](err); ok {
		return nil, nil, sha, FleetRefused{Problems: strings.Split(problems.Error(), "\n")}
	}
	return repo, fleet, sha, err
}

func trialTemplate(fleet *runnerfleet.Fleet, name string) *runnerfleet.Template {
	for _, t := range fleet.Templates {
		if t.Name == name {
			return t
		}
	}
	return nil
}

func canTakeLabels(labels, runsOn []string) bool {
	return (&actions_model.ActionRunner{AgentLabels: labels}).CanMatchLabels(runsOn)
}

// StartFleetTrial starts a trial of a template on the job: a waiting job is taken as it is, a job that finished in a
// finished run is re-run for it, as the admin
func StartFleetTrial(ctx context.Context, doer *user_model.User, opts FleetTrialStart) (*anorak_model.FleetTrial, error) {
	if doer == nil || !doer.IsAdmin {
		return nil, errTrialNotAdmin
	}
	if !runners.Enabled() {
		return nil, runners.ErrNotEnabled
	}
	repo, fleet, head, err := trialSource(ctx, opts.Branch)
	if err != nil {
		return nil, err
	} else if head != opts.Commit {
		return nil, ErrTrialMoved
	}
	t := trialTemplate(fleet, opts.Template)
	if t == nil {
		return nil, ErrTrialNoTemplate
	}
	labels := slices.Clone(t.Labels)
	slices.Sort(labels)
	bases, err := trialBases(ctx, repo, head, t)
	if err != nil {
		return nil, err
	}
	key, err := runners.NewTrialKey()
	if err != nil {
		return nil, err
	}
	trial := &anorak_model.FleetTrial{
		RepoID: repo.ID, Branch: opts.Branch, CommitSHA: head, Template: t.Name, Labels: labels, CPU: t.CPU, Memory: t.Memory,
		Bases: bases, DoerID: doer.ID, Key: key, Phase: anorak_model.FleetTrialBuilding, Deadline: timeutil.TimeStampNow().AddDuration(trialLifetime),
	}
	var job *actions_model.ActionRunJob
	if err := anorak_model.WithFleetTrials(ctx, func(ctx context.Context) error {
		job, err = startTrialLocked(ctx, doer, trial, opts.JobID)
		return err
	}); err != nil {
		return nil, err
	}
	audit.RecordAs(ctx, doer, audit_model.SystemAnorakFleetTrialStart, nil, "trial", trial.ID, "template", trial.Template,
		"branch", trial.Branch, "commit", trial.CommitSHA, "job", job.ID)
	KickFleetTrialBuilds()
	runners.KickFleet()
	return trial, nil
}

func startTrialLocked(ctx context.Context, doer *user_model.User, trial *anorak_model.FleetTrial, jobID int64) (*actions_model.ActionRunJob, error) {
	active, err := anorak_model.ActiveFleetTrials(ctx)
	if err != nil {
		return nil, err
	} else if len(active) >= anorak_model.MaxActiveFleetTrials {
		return nil, ErrTrialLimit
	}
	job, rerun, err := trialJobFor(ctx, jobID, trial.Labels)
	if err != nil {
		return nil, err
	}
	if reserved, err := anorak_model.ActiveFleetTrialFor(ctx, job); err != nil {
		return nil, err
	} else if reserved != nil {
		return nil, ErrTrialReserved
	}
	trial.JobRepoID, trial.RunID, trial.JobKey, trial.JobName = job.RepoID, job.RunID, job.JobID, job.Name
	trial.Hints = TrialHints(job)
	if !rerun {
		trial.JobID = job.ID
		return job, db.WithTx(ctx, func(ctx context.Context) error {
			// the job's row first, as a claim locks it before it reads the reservations: one of the two waits, and the
			// later one finds the job taken or the reservation there
			sess := db.GetEngine(ctx).ID(job.ID).Cols("task_id", "status")
			if setting.Database.Type.IsMySQL() || setting.Database.Type.IsPostgreSQL() {
				sess = sess.ForUpdate()
			}
			cur := &actions_model.ActionRunJob{}
			if has, err := sess.Get(cur); err != nil {
				return err
			} else if !has || cur.TaskID != 0 || cur.Status != actions_model.StatusWaiting {
				return ErrTrialJobTaken
			}
			return anorak_model.InsertFleetTrial(ctx, trial)
		})
	}
	if err := anorak_model.InsertFleetTrial(ctx, trial); err != nil {
		return nil, err
	}
	attempt, err := actions_service.RerunWorkflowRunJobs(ctx, job.Run.Repo, job.Run, doer, []*actions_model.ActionRunJob{job})
	if err != nil {
		if _, eerr := anorak_model.EndFleetTrial(ctx, trial, anorak_model.FleetTrialFailed, "re-running the job: "+err.Error()); eerr != nil {
			return nil, errors.Join(err, eerr)
		}
		runners.KickFleet()
		return nil, err
	}
	if ok, err := anorak_model.MoveFleetTrial(ctx, trial, func(n *anorak_model.FleetTrial) { n.AttemptID = attempt.ID }, "attempt_id"); err != nil || !ok {
		if _, eerr := anorak_model.EndFleetTrial(ctx, trial, anorak_model.FleetTrialFailed, msgTrialStartCut); eerr != nil {
			err = errors.Join(err, eerr)
		}
		runners.KickFleet()
		if err == nil {
			err = errors.New("the trial moved on before its re-run was saved")
		}
		return nil, err
	}
	return job, nil
}

// msgTrialStartCut ends a re-run trial whose attempt was never saved: nothing of any attempt is bound or cancelled
const msgTrialStartCut = "Anorak stopped while starting this trial: its re-run, if it started, runs on the job's usual runners"

// unsavedRerun is a re-run trial a Start left without its attempt; Start holds the trial lock throughout, so under that
// lock it is never one still starting
func unsavedRerun(t *anorak_model.FleetTrial) bool {
	return t.JobID == 0 && t.AttemptID == 0 && t.Phase != anorak_model.FleetTrialDeleting && t.Phase != anorak_model.FleetTrialEnded
}

// trialBases resolves the template's base images now, while the admin waits: the build uses only these digests
func trialBases(ctx context.Context, repo *repo_model.Repository, commitSHA string, t *runnerfleet.Template) (map[string]string, error) {
	var refs []imageref.Ref
	file := runnerfleet.TemplatesDir + "/" + t.Name + ".yaml"
	if t.Image.Containerfile != "" {
		file = runnerfleet.TemplatesDir + "/" + t.Name + "/" + t.Image.Containerfile
		gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
		if err != nil {
			return nil, err
		}
		defer closer.Close()
		commit, err := gitRepo.GetCommit(ctx, commitSHA)
		if err != nil {
			return nil, err
		}
		blob, err := commit.GetBlobByPath(ctx, gitRepo, file)
		if err != nil {
			return nil, err
		}
		data, err := blob.GetBlobBytes(ctx, runnerfleet.MaxFileSize+1)
		if err != nil {
			return nil, err
		}
		cf, errs := runnerfleet.CheckContainerfile(file, data)
		if errs != nil {
			return nil, FleetRefused{Problems: []string{errs.Error()}}
		}
		refs = cf.Bases()
	} else {
		from, err := imageref.Parse(t.Image.From)
		if err != nil {
			return nil, util.NewInvalidArgumentErrorf("%s: %v", file, err)
		}
		refs = []imageref.Ref{from}
	}
	bases := map[string]string{}
	for _, r := range refs {
		d, err := ResolveBase(ctx, r)
		if err != nil {
			return nil, util.NewInvalidArgumentErrorf("%s: %v", file, err)
		}
		bases[r.String()] = d
	}
	return bases, nil
}

// storedBases looks up the bases a trial resolved at Start, and never resolves one again
func storedBases(bases map[string]string) func(context.Context, imageref.Ref) (string, error) {
	return func(_ context.Context, r imageref.Ref) (string, error) {
		if d, ok := bases[r.String()]; ok {
			return d, nil
		}
		return "", fmt.Errorf("%s wasn't resolved when the trial started", r)
	}
}

// endUnsavedReruns ends the re-run trials a stop of Anorak left between the re-run and saving its attempt
func endUnsavedReruns(ctx context.Context) error {
	return anorak_model.WithFleetTrials(ctx, func(ctx context.Context) error {
		trials, err := anorak_model.ActiveFleetTrials(ctx)
		if err != nil {
			return err
		}
		for _, t := range trials {
			if !unsavedRerun(t) {
				continue
			}
			if _, err := anorak_model.EndFleetTrial(ctx, t, anorak_model.FleetTrialFailed, msgTrialStartCut); err != nil {
				return err
			}
			runners.KickFleet()
		}
		return nil
	})
}

// trialJobFor checks a job can be tried on a template's labels; rerun is a finished job that is re-run for it
func trialJobFor(ctx context.Context, jobID int64, labels []string) (job *actions_model.ActionRunJob, rerun bool, _ error) {
	job, has, err := db.GetByID[actions_model.ActionRunJob](ctx, jobID)
	if err != nil {
		return nil, false, err
	} else if !has {
		return nil, false, util.NewNotExistErrorf("no job %d", jobID)
	}
	if err := job.LoadAttributes(ctx); err != nil {
		return nil, false, err
	}
	if job.CallUses != "" || job.IsMatrixDeferred {
		return nil, false, ErrTrialJobKind
	}
	if !canTakeLabels(labels, job.RunsOn) {
		return nil, false, ErrTrialLabels
	}
	if job.Status == actions_model.StatusWaiting && job.TaskID == 0 {
		return job, false, nil
	}
	if !job.Status.IsDone() {
		return nil, false, ErrTrialJobRunning
	}
	if !job.Run.Status.IsDone() {
		return nil, false, ErrTrialRunGoing
	}
	if job.Run.LatestAttemptID != 0 && job.RunAttemptID != job.Run.LatestAttemptID {
		return nil, false, ErrTrialJobNotLast
	}
	if job.Updated.AsTime().Before(time.Now().Add(-trialJobsWithin)) {
		return nil, false, ErrTrialJobTooOld
	}
	if n, err := db.GetEngine(ctx).Where("run_id = ? AND run_attempt_id = ? AND job_id = ? AND name = ?", job.RunID, job.RunAttemptID, job.JobID, job.Name).
		Count(new(actions_model.ActionRunJob)); err != nil {
		return nil, false, err
	} else if n != 1 {
		return nil, false, ErrTrialJobAmbiguous
	}
	return job, true, nil
}

var secretRefRE = regexp.MustCompile(`secrets\.([A-Za-z_][A-Za-z0-9_]*)`)

// TrialHints names what the job's workflow may need that a trial doesn't give: secrets other than its token, and write
// permissions. They are hints: a secret may sit in a step that doesn't run.
func TrialHints(job *actions_model.ActionRunJob) []string {
	var hints []string
	seen := map[string]bool{}
	for _, m := range secretRefRE.FindAllStringSubmatch(string(job.WorkflowPayload), -1) {
		name := strings.ToUpper(m[1])
		if name == "GITHUB_TOKEN" || name == "GITEA_TOKEN" || seen[name] {
			continue
		}
		seen[name] = true
		hints = append(hints, fmt.Sprintf("may need secrets.%s: a trial gets no secrets, so it reads as empty", m[1]))
	}
	if p := job.TokenPermissions; p != nil {
		var writes []string
		for _, s := range trialScopes {
			if p.UnitAccessModes[s.typ] >= perm.AccessModeWrite && !(s.typ == unit.TypeReleases && p.UnitAccessModes[unit.TypeCode] >= perm.AccessModeWrite) {
				writes = append(writes, s.name+": write")
			}
		}
		if len(writes) > 0 {
			hints = append(hints, "may need "+strings.Join(writes, ", ")+": a trial can only read")
		}
	}
	return hints
}

// trialScopes are the workflow permissions a hint names, as the job's permissions: key spells them; contents covers
// releases
var trialScopes = []struct {
	name string
	typ  unit.Type
}{
	{"contents", unit.TypeCode},
	{"releases", unit.TypeReleases},
	{"issues", unit.TypeIssues},
	{"pull-requests", unit.TypePullRequests},
	{"packages", unit.TypePackages},
	{"actions", unit.TypeActions},
	{"wiki", unit.TypeWiki},
	{"projects", unit.TypeProjects},
}

// StopFleetTrial stops an active trial: its job is cancelled and its runner removed
func StopFleetTrial(ctx context.Context, doer *user_model.User, id int64) (*anorak_model.FleetTrial, error) {
	if doer == nil || !doer.IsAdmin {
		return nil, errTrialNotAdmin
	}
	var trial *anorak_model.FleetTrial
	if err := anorak_model.WithFleetTrials(ctx, func(ctx context.Context) error {
		for range 5 { // the build worker and the fleet pass move phases outside the lock: a move between the read and the end is read again
			t, err := anorak_model.GetFleetTrial(ctx, id)
			if err != nil {
				return err
			}
			if t.Phase == anorak_model.FleetTrialDeleting || t.Phase == anorak_model.FleetTrialEnded {
				return util.NewInvalidArgumentErrorf("the trial has ended already")
			}
			trial = t
			outcome, msg := anorak_model.FleetTrialStopped, "stopped by "+doer.Name
			if unsavedRerun(t) {
				outcome, msg = anorak_model.FleetTrialFailed, msgTrialStartCut
			}
			if ok, err := anorak_model.EndFleetTrial(ctx, t, outcome, msg); err != nil || ok {
				return err
			}
		}
		return util.NewInvalidArgumentErrorf("the trial keeps changing: stop it again")
	}); err != nil {
		return nil, err
	}
	audit.RecordAs(ctx, doer, audit_model.SystemAnorakFleetTrialStop, nil, "trial", trial.ID, "template", trial.Template)
	runners.KickFleet()
	return trial, nil
}

// FleetTrialJob is a job a template's trial could take
type FleetTrialJob struct {
	Job   *actions_model.ActionRunJob
	Rerun bool // finished: re-run for the trial
	Hints []string
}

// FleetTrialJobs are the jobs a template on a branch could try, newest first: waiting jobs, then jobs of the last 7
// days in finished runs, from every repository. head is the commit the template was read at: at, or the branch head
// for "".
func FleetTrialJobs(ctx context.Context, branch, at, template string) (head string, labels []string, jobs []*FleetTrialJob, _ error) {
	_, fleet, head, err := trialSourceAt(ctx, branch, at)
	if err != nil {
		return head, nil, nil, err
	}
	t := trialTemplate(fleet, template)
	if t == nil {
		return head, nil, nil, ErrTrialNoTemplate
	}
	labels = slices.Clone(t.Labels)
	slices.Sort(labels)
	jobs, err = trialCandidates(ctx, labels)
	return head, labels, jobs, err
}

// trialCandidates are the jobs the labels can take: every waiting one first, then finished ones up to maxTrialJobs in
// all, each read newest first a batch at a time, as on a busy instance the newest jobs may all be other labels'
func trialCandidates(ctx context.Context, labels []string) ([]*FleetTrialJob, error) {
	take := func(job *actions_model.ActionRunJob) (*FleetTrialJob, bool, error) {
		if !canTakeLabels(labels, job.RunsOn) {
			return nil, false, nil
		}
		if reserved, err := anorak_model.ActiveFleetTrialFor(ctx, job); err != nil || reserved != nil {
			return nil, false, err
		}
		c := &FleetTrialJob{Job: job}
		if job.Status != actions_model.StatusWaiting {
			if _, rerun, err := trialJobFor(ctx, job.ID, labels); err != nil && !errors.Is(err, util.ErrInvalidArgument) {
				return nil, false, err
			} else if err != nil || !rerun {
				return nil, false, nil
			}
			c.Rerun = true
		}
		if err := job.LoadAttributes(ctx); err != nil {
			return nil, false, err
		}
		c.Hints = TrialHints(job)
		return c, true, nil
	}
	waiting, err := scanTrialJobs(ctx, 0, take, "status = ? AND task_id = 0", actions_model.StatusWaiting)
	if err != nil || len(waiting) >= maxTrialJobs {
		return waiting[:min(len(waiting), maxTrialJobs)], err
	}
	done, err := scanTrialJobs(ctx, maxTrialJobs-len(waiting), take, "status IN (?, ?, ?)", actions_model.StatusSuccess, actions_model.StatusFailure, actions_model.StatusCancelled)
	return slices.Concat(waiting, done), err
}

// scanTrialJobs reads the jobs of the last 7 days that run on a runner and match cond, newest first, trialJobBatch at a
// time, and keeps those take gives back, until it has want (0: all), runs out, or has read trialJobBatches batches
func scanTrialJobs(ctx context.Context, want int, take func(*actions_model.ActionRunJob) (*FleetTrialJob, bool, error), cond string, args ...any) ([]*FleetTrialJob, error) {
	since := timeutil.TimeStampNow().AddDuration(-trialJobsWithin)
	var out []*FleetTrialJob
	var below int64 // the last batch's oldest job
	for range trialJobBatches {
		sess := db.GetEngine(ctx).Where("updated > ? AND call_uses = '' AND is_matrix_deferred = ?", since, false).And(cond, args...)
		if below > 0 {
			sess = sess.And("id < ?", below)
		}
		var rows []*actions_model.ActionRunJob
		if err := sess.Desc("id").Limit(trialJobBatch).Find(&rows); err != nil {
			return nil, err
		}
		for _, job := range rows {
			c, ok, err := take(job)
			if err != nil {
				return nil, err
			} else if ok {
				out = append(out, c)
			}
			if want > 0 && len(out) == want {
				return out, nil
			}
		}
		if len(rows) < trialJobBatch {
			break
		}
		below = rows[len(rows)-1].ID
	}
	return out, nil
}

// The trial build worker builds building trials' images one at a time, beside the fleet's builds

var (
	trialBuildKick = make(chan struct{}, 1)
	// FleetTrialBuildsEvery is how often building trials are looked for without a kick, and how often a running build
	// checks its trial is still building
	FleetTrialBuildsEvery = 10 * time.Second
	trialPassMu           = make(chan struct{}, 1)
)

func KickFleetTrialBuilds() {
	select {
	case trialBuildKick <- struct{}{}:
	default:
	}
}

// StartFleetTrials runs the trial build worker once StartFleetBuilds cleared the builders a stop left, after clearing
// the trial folders no longer needed
func StartFleetTrials(ctx context.Context) {
	go func() {
		select {
		case <-buildsCleared:
		case <-ctx.Done():
			return
		}
		if err := clearTrialDirs(ctx); err != nil {
			log.Error("%s fleet trials: %v", logPrefix, err)
		}
		t := time.NewTicker(FleetTrialBuildsEvery)
		defer t.Stop()
		for {
			if err := FleetTrialBuildPass(ctx); err != nil {
				log.Error("%s fleet trials: %v", logPrefix, err)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			case <-trialBuildKick:
			}
		}
	}()
}

// clearTrialDirs removes the build folders of trials past their build, or gone; a building one is built again
func clearTrialDirs(ctx context.Context) error {
	entries, err := os.ReadDir(anorak_model.FleetTrialsDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	for _, e := range entries {
		id, err := strconv.ParseInt(e.Name(), 10, 64)
		if err == nil {
			t, gerr := anorak_model.GetFleetTrial(ctx, id)
			if gerr == nil && t.Phase != anorak_model.FleetTrialEnded && t.Phase != anorak_model.FleetTrialDeleting {
				continue // its archive is still needed, or it's rebuilt over
			} else if gerr != nil && !errors.Is(gerr, util.ErrNotExist) {
				return gerr
			}
		}
		if err := os.RemoveAll(filepath.Join(anorak_model.FleetTrialsDir(), e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// FleetTrialBuildPass builds the oldest building trial's image, ending it when it fails, ran out of time or its starter
// is no longer a site admin
func FleetTrialBuildPass(ctx context.Context) error {
	select {
	case trialPassMu <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-trialPassMu }()
	if err := endUnsavedReruns(ctx); err != nil {
		return err
	}
	trials, err := anorak_model.ActiveFleetTrials(ctx)
	if err != nil {
		return err
	}
	for _, t := range trials {
		if t.Phase != anorak_model.FleetTrialBuilding || t.JobID == 0 && t.AttemptID == 0 { // unbound: a Start still re-running it
			continue
		}
		if t.Expired() {
			if _, err := anorak_model.EndFleetTrial(ctx, t, anorak_model.FleetTrialTimedOut, msgTrialBuildTimedOut); err != nil {
				return err
			}
			runners.KickFleet()
			continue
		}
		if ok, err := anorak_model.TrialDoerAllowed(ctx, t); err != nil {
			return err
		} else if !ok {
			if _, err := anorak_model.EndFleetTrial(ctx, t, anorak_model.FleetTrialStopped, "the site admin who started it no longer is one"); err != nil {
				return err
			}
			runners.KickFleet()
			continue
		}
		if err := buildTrial(ctx, t); err != nil {
			return err
		}
		KickFleetTrialBuilds() // the next one, if any
		return nil
	}
	return nil
}

const msgTrialBuildTimedOut = "the trial ran out of time while its image was built"

// TrialBuildFailed starts a trial's message when its image failed to build; the build log's end follows its first line
const TrialBuildFailed = "the image failed to build: "

func buildTrial(ctx context.Context, t *anorak_model.FleetTrial) error {
	bctx, cancel := context.WithDeadline(ctx, t.Deadline.AsTime())
	defer cancel()
	go func() { // a stop, a timeout or the fleet pass ends the trial: the build goes with it
		tick := time.NewTicker(FleetTrialBuildsEvery)
		defer tick.Stop()
		for {
			select {
			case <-bctx.Done():
				return
			case <-tick.C:
				if cur, err := anorak_model.GetFleetTrial(bctx, t.ID); err == nil && cur.Phase != anorak_model.FleetTrialBuilding {
					cancel()
					return
				}
			}
		}
	}()
	image, logText, err := buildTrialImage(bctx, t)
	if ctx.Err() != nil {
		return ctx.Err() // stopping: built again at the next start
	}
	if err == nil {
		if ok, uerr := anorak_model.MoveFleetTrial(ctx, t, func(n *anorak_model.FleetTrial) {
			n.Image, n.Phase = image, anorak_model.FleetTrialCreating
		}, "image"); uerr != nil || !ok { // stopped or timed out meanwhile: the image goes, the pass ends the rest
			if rerr := os.RemoveAll(t.Dir()); rerr != nil {
				log.Error("%s fleet trials: %v", logPrefix, rerr)
			}
			return uerr
		}
		runners.KickFleet()
		return nil
	}
	if os.RemoveAll(t.Dir()) != nil {
		log.Error("%s fleet trials: removing %s", logPrefix, t.Dir())
	}
	outcome, msg := anorak_model.FleetTrialFailed, TrialBuildFailed+err.Error()
	if t.Expired() {
		outcome, msg = anorak_model.FleetTrialTimedOut, msgTrialBuildTimedOut
	}
	if logText != "" {
		msg += "\n" + lastLines(logText, 30)
	}
	_, uerr := anorak_model.EndFleetTrial(ctx, t, outcome, msg)
	runners.KickFleet()
	return uerr
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

// trialImageName names a trial's image in its runner: under the fleet's never-resolving host, so pulls fail
func trialImageName(id int64) string { return fleetImageHost + "/trial-" + strconv.FormatInt(id, 10) }

// buildTrialImage builds the template at the trial's commit into its folder: a from-only template too, pinned to its
// base's digest now, so its runner never pulls
func buildTrialImage(ctx context.Context, t *anorak_model.FleetTrial) (image, logText string, _ error) {
	repo, err := repo_model.GetRepositoryByID(ctx, t.RepoID)
	if err != nil {
		return "", "", err
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return "", "", err
	}
	commit, err := gitRepo.GetCommit(ctx, t.CommitSHA)
	if err != nil {
		closer.Close()
		return "", "", err
	}
	fleet, _, err := readFleetCommit(ctx, gitRepo, commit)
	closer.Close()
	if problems, ok := errors.AsType[runnerfleet.Errors](err); ok {
		return "", "", FleetRefused{Problems: strings.Split(problems.Error(), "\n")}
	} else if err != nil {
		return "", "", err
	}
	tpl := trialTemplate(fleet, t.Template)
	if tpl == nil {
		return "", "", ErrTrialNoTemplate
	}
	dir := t.Dir()
	if err := os.RemoveAll(dir); err != nil {
		return "", "", err
	}
	contextDir, out := filepath.Join(dir, "context"), filepath.Join(dir, "out")
	for _, d := range []string{contextDir, out} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return "", "", err
		}
	}
	recipe, _, _, err := renderFleetRecipe(ctx, repo, t.CommitSHA, tpl, contextDir, storedBases(t.Bases))
	if err != nil {
		return "", "", err
	}
	containerfile := filepath.Join(dir, "Containerfile")
	if err := os.WriteFile(containerfile, []byte(recipe), 0o600); err != nil {
		return "", "", err
	}
	logText, err = runners.Build(ctx, contextDir, containerfile, out)
	if err != nil {
		return "", logText, err
	}
	if err := os.RemoveAll(contextDir); err != nil {
		return "", logText, err
	}
	img, err := ReadFleetArchive(trialArchive(t))
	if err != nil {
		return "", logText, err
	}
	return trialImageName(t.ID) + "@" + string(img.ManifestDesc.Digest), logText, nil
}

func trialArchive(t *anorak_model.FleetTrial) string {
	return filepath.Join(t.Dir(), "out", "image.tar")
}

// exportTrialImage streams a trial's archive with its one image named as the trial's, as its runner's Docker loads it
func exportTrialImage(_ context.Context, t *anorak_model.FleetTrial, w io.Writer) error {
	name, manifestDigest, ok := cutDigest(t.Image)
	if !ok || name != trialImageName(t.ID) {
		return fmt.Errorf("%q isn't trial %d's image", t.Image, t.ID)
	}
	file := trialArchive(t)
	img, err := ReadFleetArchive(file)
	if err != nil {
		return err
	} else if string(img.ManifestDesc.Digest) != manifestDigest {
		return fmt.Errorf("the trial's archive holds %s, not %s", img.ManifestDesc.Digest, manifestDigest)
	}
	desc := img.ManifestDesc
	desc.Annotations = map[string]string{"io.containerd.image.name": name + ":trial", oci.AnnotationRefName: "trial"}
	index, err := json.Marshal(oci.Index{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: oci.MediaTypeImageIndex, Manifests: []oci.Descriptor{desc}})
	if err != nil {
		return err
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	tr, tw := tar.NewReader(f), tar.NewWriter(w)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return err
		}
		name := path.Clean(strings.TrimPrefix(h.Name, "./"))
		if h.Typeflag != tar.TypeReg {
			continue
		}
		var r io.Reader = tr
		size := h.Size
		if name == "index.json" {
			r, size = bytes.NewReader(index), int64(len(index))
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: size, Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		if _, err := io.Copy(tw, r); err != nil {
			return err
		}
	}
	return tw.Close()
}

// cancelTrialJob cancels a job a trial leaves, as a cancel from its run page does, without waiting for its runner,
// which goes with the trial
func cancelTrialJob(ctx context.Context, jobID int64) error {
	job, has, err := db.GetByID[actions_model.ActionRunJob](ctx, jobID)
	if err != nil || !has {
		return err
	}
	if err := job.LoadRun(ctx); err != nil {
		return err
	}
	_, err = actions_service.ForceCancelRun(ctx, job.Run, []*actions_model.ActionRunJob{job})
	return err
}
