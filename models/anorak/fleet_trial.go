// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

// Trial phases. Every move is from the phase its caller saw.
const (
	FleetTrialBuilding = "building"
	FleetTrialCreating = "creating"
	FleetTrialLoading  = "loading"
	FleetTrialReady    = "ready"
	FleetTrialRunning  = "running"
	FleetTrialDeleting = "deleting"
	FleetTrialEnded    = "ended"
)

// Trial outcomes; a finished job's own status otherwise
const (
	FleetTrialTimedOut = "timedout"
	FleetTrialStopped  = "stopped"
	FleetTrialFailed   = "failed"
	FleetTrialCanceled = "cancelled"
)

const (
	MaxActiveFleetTrials = 4
	keptFleetTrials      = 10 // ended ones
	maxTrialRefusals     = 10
)

// FleetTrial is one job of a runner template on a branch of the fleet repository, on a runner of its own that takes that
// job only, with no secrets and read-only access to the job's repository
//
type FleetTrial struct {
	ID        int64    `xorm:"pk autoincr"`
	RepoID    int64    `xorm:"NOT NULL DEFAULT 0"` // the fleet repository
	Branch    string   `xorm:"VARCHAR(255) NOT NULL"`
	CommitSHA string   `xorm:"VARCHAR(64) NOT NULL"`
	Template  string   `xorm:"VARCHAR(31) NOT NULL"`
	Labels    []string `xorm:"TEXT"`
	Image     string   `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"` // fleet.anorak.invalid/trial-<id>@sha256:…, once built
	CPU       float64  `xorm:"NOT NULL DEFAULT 0"`
	Memory    int64    `xorm:"NOT NULL DEFAULT 0"`
	DoerID    int64    `xorm:"NOT NULL DEFAULT 0"`
	JobRepoID int64    `xorm:"NOT NULL DEFAULT 0"`
	// The reservation: the job of this run, key and name goes to no other runner while the trial is active
	RunID     int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	JobKey    string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	JobName   string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	AttemptID int64              `xorm:"NOT NULL DEFAULT 0"` // a re-run's attempt, whose job of that key and name it takes
	Bases     map[string]string  `xorm:"JSON TEXT"`          // base image → digest, resolved at Start; the build uses only these
	JobID     int64              `xorm:"NOT NULL DEFAULT 0"` // 0 until the re-run's job is claimed
	TaskID    int64              `xorm:"NOT NULL DEFAULT 0"`
	Key       string             `xorm:"VARCHAR(64) UNIQUE NOT NULL"` // unit, container and runner name
	RunnerID  int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	Phase     string             `xorm:"VARCHAR(8) INDEX NOT NULL"`
	Outcome   string             `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"`
	Message   string             `xorm:"TEXT"`
	Hints     []string           `xorm:"JSON TEXT"` // what the job may need that a trial doesn't give
	Refused   []string           `xorm:"JSON TEXT"` // requests its credentials were refused, "METHOD path", the last few
	Deadline  timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	PhaseUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	Created   timeutil.TimeStamp `xorm:"created"`
}

func (*FleetTrial) TableName() string { return "anorak_fleet_trial" }

func init() {
	db.RegisterModel(new(FleetTrial))
	actions_model.IsTrialTask = isTrialTask
	actions_model.TrialRequestAllowed = trialRequestAllowed
}

func (t *FleetTrial) Active() bool { return t.Phase != FleetTrialEnded }

func (t *FleetTrial) Expired() bool { return timeutil.TimeStampNow() >= t.Deadline }

// Dir holds what its build leaves: its image's archive
func (t *FleetTrial) Dir() string { return FleetTrialDir(t.ID) }

func FleetTrialDir(id int64) string {
	return filepath.Join(FleetTrialsDir(), strconv.FormatInt(id, 10))
}

func FleetTrialsDir() string { return filepath.Join(setting.AppDataPath, "tmp", "anorak-fleet-trials") }

// FleetTrialLockKey is held by Start and Stop from their checks to their writes
const FleetTrialLockKey = "anorak_fleet_trial"

func WithFleetTrials(ctx context.Context, f func(context.Context) error) error {
	return globallock.LockAndDo(ctx, FleetTrialLockKey, f)
}

func GetFleetTrial(ctx context.Context, id int64) (*FleetTrial, error) {
	t := &FleetTrial{}
	if has, err := db.GetEngine(ctx).ID(id).Get(t); err != nil {
		return nil, err
	} else if !has {
		return nil, util.ErrNotExist
	}
	return t, nil
}

// ListFleetTrials gives the active trials, then the last ended ones, newest first
func ListFleetTrials(ctx context.Context) ([]*FleetTrial, error) {
	active, err := ActiveFleetTrials(ctx)
	if err != nil {
		return nil, err
	}
	slices.Reverse(active)
	var ended []*FleetTrial
	if err := db.GetEngine(ctx).Where("phase = ?", FleetTrialEnded).Desc("id").Limit(keptFleetTrials).Find(&ended); err != nil {
		return nil, err
	}
	return append(active, ended...), nil
}

// ActiveFleetTrials are those not ended, oldest first
func ActiveFleetTrials(ctx context.Context) ([]*FleetTrial, error) {
	var ts []*FleetTrial
	err := db.GetEngine(ctx).Where("phase <> ?", FleetTrialEnded).Asc("id").Find(&ts)
	return ts, err
}

// ActiveFleetTrialFor is the active trial reserving the job, nil for none
func ActiveFleetTrialFor(ctx context.Context, job *actions_model.ActionRunJob) (*FleetTrial, error) {
	t := &FleetTrial{}
	has, err := db.GetEngine(ctx).Where("run_id = ? AND job_key = ? AND job_name = ? AND phase <> ?", job.RunID, job.JobID, job.Name, FleetTrialEnded).Get(t)
	if err != nil || !has {
		return nil, err
	}
	return t, nil
}

// fleetTrialOfRunner is the active trial whose runner it is; an ended one's runner is gone, and its ID may be reused
// guardReservation wraps the keep func of a runner that isn't a trial's: with the job's row locked, a locking read of
// the reservations sees a trial Start that committed after the rule's check, and the claim is refused. Start writes
// its reservation and touches the job's row in one transaction, so one of the two waits for the other.
func guardReservation(job *actions_model.ActionRunJob, keep func(context.Context, *actions_model.ActionTask) error) func(context.Context, *actions_model.ActionTask) error {
	return func(ctx context.Context, task *actions_model.ActionTask) error {
		if err := actions_model.LockJobForClaim(ctx, job.ID); err != nil {
			return err
		}
		sess := db.GetEngine(ctx).Where("run_id = ? AND job_key = ? AND job_name = ? AND phase <> ?", job.RunID, job.JobID, job.Name, FleetTrialEnded)
		if setting.Database.Type.IsMySQL() || setting.Database.Type.IsPostgreSQL() {
			sess = sess.ForUpdate() // a plain read in MySQL's REPEATABLE READ keeps the transaction's older snapshot
		}
		if reserved, err := sess.Get(&FleetTrial{}); err != nil {
			return err
		} else if reserved {
			return actions_model.ErrClaimRefused
		}
		return keep(ctx, task)
	}
}

func fleetTrialOfRunner(ctx context.Context, runnerID int64) (*FleetTrial, error) {
	t := &FleetTrial{}
	has, err := db.GetEngine(ctx).Where("runner_id = ? AND phase <> ?", runnerID, FleetTrialEnded).Get(t)
	if err != nil || !has {
		return nil, err
	}
	return t, nil
}

func InsertFleetTrial(ctx context.Context, t *FleetTrial) error {
	t.PhaseUnix = timeutil.TimeStampNow()
	return db.Insert(ctx, t)
}

// MoveFleetTrial applies change to a copy of the trial and writes cols, and the phase when change moved it, only while
// the trial is still in the phase its caller read; t takes the change only when it was written
func MoveFleetTrial(ctx context.Context, t *FleetTrial, change func(*FleetTrial), cols ...string) (bool, error) {
	next := *t
	change(&next)
	if next.Phase != t.Phase {
		next.PhaseUnix = timeutil.TimeStampNow()
		cols = append(cols, "phase", "phase_unix")
	}
	n, err := db.GetEngine(ctx).ID(t.ID).Where("phase = ?", t.Phase).Cols(cols...).Update(&next)
	if err != nil || n != 1 {
		return false, err
	}
	*t = next
	return true, nil
}

// EndFleetTrial sends an active trial to deleting with its outcome, unless something moved it on first or it is
// deleting or ended already; false leaves t as it was
func EndFleetTrial(ctx context.Context, t *FleetTrial, outcome, message string) (bool, error) {
	if t.Phase == FleetTrialDeleting || t.Phase == FleetTrialEnded {
		return false, nil
	}
	return MoveFleetTrial(ctx, t, func(n *FleetTrial) { n.Phase, n.Outcome, n.Message = FleetTrialDeleting, outcome, message }, "outcome", "message")
}

// PruneFleetTrials drops ended trials beyond the last few
func PruneFleetTrials(ctx context.Context) error {
	var keep []int64
	if err := db.GetEngine(ctx).Table(new(FleetTrial)).Where("phase = ?", FleetTrialEnded).Desc("id").Limit(keptFleetTrials).Cols("id").Find(&keep); err != nil {
		return err
	}
	sess := db.GetEngine(ctx).Where("phase = ?", FleetTrialEnded)
	if len(keep) > 0 {
		sess = sess.NotIn("id", keep)
	}
	_, err := sess.Delete(new(FleetTrial))
	return err
}

// SetFleetTrialRunner gives a creating trial its runner, both in the caller's transaction
func SetFleetTrialRunner(ctx context.Context, t *FleetTrial, runnerID int64) (bool, error) {
	if t.Phase != FleetTrialCreating {
		return false, nil
	}
	return MoveFleetTrial(ctx, t, func(n *FleetTrial) { n.RunnerID = runnerID }, "runner_id")
}

// SetFleetTrialLoaded enables a loading trial's runner and makes it ready, in one transaction
func SetFleetTrialLoaded(ctx context.Context, t *FleetTrial) (ok bool, _ error) {
	return ok, db.WithTx(ctx, func(ctx context.Context) error {
		cur, err := GetFleetTrial(ctx, t.ID)
		if err != nil || cur.Phase != FleetTrialLoading {
			return err
		}
		r, err := actions_model.GetRunnerByID(ctx, cur.RunnerID)
		if errors.Is(err, util.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		if err := actions_model.SetRunnerDisabled(ctx, r, false); err != nil {
			return err
		}
		if ok, err = MoveFleetTrial(ctx, cur, func(n *FleetTrial) { n.Phase = FleetTrialReady }); ok {
			*t = *cur
		}
		return err
	})
}

// TrialDoerAllowed reports whether the trial's starter is still an active site admin
func TrialDoerAllowed(ctx context.Context, t *FleetTrial) (bool, error) {
	u, err := user_model.GetUserByID(ctx, t.DoerID)
	if user_model.IsErrUserNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return u.IsAdmin && u.IsActive && !u.ProhibitLogin, nil
}

// TrialTakes reports whether the trial's runner may take job: its bound job, or before that the job of its key and
// name in the re-run's attempt
func (t *FleetTrial) TrialTakes(job *actions_model.ActionRunJob) bool {
	if t.JobID != 0 {
		return job.ID == t.JobID
	}
	return t.AttemptID != 0 && job.RunID == t.RunID && job.RunAttemptID == t.AttemptID && job.JobID == t.JobKey && job.Name == t.JobName
}

// trialClaim is the claim rule for a trial's runner: its job only, while it is ready, in time and its starter an admin
func trialClaim(ctx context.Context, t *FleetTrial, job *actions_model.ActionRunJob) (func(context.Context, *actions_model.ActionTask) error, bool, error) {
	if t.Phase != FleetTrialReady || t.Expired() || !t.TrialTakes(job) {
		return nil, false, nil
	}
	if ok, err := TrialDoerAllowed(ctx, t); err != nil || !ok {
		return nil, false, err
	}
	return func(ctx context.Context, task *actions_model.ActionTask) error {
		if err := deleteTaskPolicy(ctx, task); err != nil {
			return err
		}
		if err := db.Insert(ctx, &TaskPolicy{TaskID: task.ID, TrialID: t.ID, Template: t.Template, PolicyHash: "trial", Restricted: true}); err != nil {
			return err
		}
		n, err := db.GetEngine(ctx).ID(t.ID).Where("phase = ? AND (job_id = 0 OR job_id = ?)", FleetTrialReady, job.ID).
			Cols("phase", "phase_unix", "job_id", "task_id").
			Update(&FleetTrial{Phase: FleetTrialRunning, PhaseUnix: timeutil.TimeStampNow(), JobID: job.ID, TaskID: task.ID})
		if err == nil && n != 1 {
			err = fmt.Errorf("trial %d ended while its runner claimed job %d", t.ID, job.ID)
		}
		return err
	}, true, nil
}

func isTrialTask(ctx context.Context, taskID int64) (bool, error) {
	return db.GetEngine(ctx).Where("task_id = ? AND trial_id > 0", taskID).Exist(new(TaskPolicy))
}

// trialRequestAllowed lets a trial task's token and runtime token through only for reads of its job's repository: git
// fetches, LFS downloads and GET/HEAD of /api/v1/repos/{owner}/{repo}/. Anything else is recorded on the trial and goes
// on without a user. Any error refuses.
func trialRequestAllowed(ctx context.Context, taskID int64, req *http.Request) bool {
	p, err := GetTaskPolicy(ctx, taskID)
	if err != nil {
		log.Error("trial check of task %d: %v", taskID, err)
		return false
	} else if p == nil || p.TrialID == 0 {
		return true
	}
	repo, err := trialTaskRepo(ctx, taskID)
	if err != nil {
		log.Error("trial check of task %d: %v", taskID, err)
		return false
	}
	path := strings.TrimPrefix(req.URL.Path, setting.AppSubURL)
	if TrialRequestReads(req.Method, path, req.URL.Query().Get("service"), repo.OwnerName, repo.Name) {
		return true
	}
	if err := recordTrialRefusal(ctx, p.TrialID, req.Method+" "+path); err != nil {
		log.Error("trial %d: recording a refusal: %v", p.TrialID, err)
	}
	return false
}

func trialTaskRepo(ctx context.Context, taskID int64) (*repo_model.Repository, error) {
	task, err := actions_model.GetTaskByID(ctx, taskID)
	if err != nil {
		return nil, err
	}
	return repo_model.GetRepositoryByID(ctx, task.RepoID)
}

// TrialRequestReads reports whether a request is one a trial's credentials may make on owner/repo
func TrialRequestReads(method, path, service, owner, repo string) bool {
	if p := strings.TrimSuffix(path, "/"); p == "" || pathpkg.Clean(p) != p { // no dot segments or empty ones
		return false
	}
	read := method == http.MethodGet || method == http.MethodHead
	if _, ok := cutRepoPath(path, "/api/v1/repos/", owner, repo, false); ok {
		return read
	}
	rest, ok := cutRepoPath(path, "/", owner, repo, true)
	if !ok {
		return false
	}
	switch {
	case rest == "/info/refs":
		return read && service == "git-upload-pack"
	case rest == "/git-upload-pack", rest == "/info/lfs/objects/batch":
		return method == http.MethodPost // an LFS upload needs write, which the trial's read-only access refuses
	case strings.HasPrefix(rest, "/info/lfs/objects/"):
		return read
	}
	return false
}

// cutRepoPath cuts prefix + owner/repo, any case, off path, and with git a .git after repo
func cutRepoPath(path, prefix, owner, repo string, git bool) (string, bool) {
	rest, ok := strings.CutPrefix(path, prefix)
	if !ok {
		return "", false
	}
	o, rest, ok := strings.Cut(rest, "/")
	if !ok || !strings.EqualFold(o, owner) {
		return "", false
	}
	r, rest, more := strings.Cut(rest, "/")
	if git {
		r = strings.TrimSuffix(r, ".git")
	}
	if !strings.EqualFold(r, repo) {
		return "", false
	}
	if more {
		rest = "/" + rest
	}
	return rest, true
}

func recordTrialRefusal(ctx context.Context, trialID int64, what string) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		t, err := GetFleetTrial(ctx, trialID)
		if err != nil || slices.Contains(t.Refused, what) {
			return err
		}
		t.Refused = append(t.Refused, what)
		if len(t.Refused) > maxTrialRefusals {
			t.Refused = t.Refused[len(t.Refused)-maxTrialRefusals:]
		}
		_, err = db.GetEngine(ctx).ID(t.ID).Cols("refused").Update(t)
		return err
	})
}

// CheckTrialRunnerLabels is CheckRunnerFleetLabels for a trial's runner: exactly its trial's labels, which may be the
// fleet's own. handled is false for a runner that isn't a trial's.
func CheckTrialRunnerLabels(ctx context.Context, runnerID int64, labels []string) (handled bool, _ error) {
	t, err := fleetTrialOfRunner(ctx, runnerID)
	if err != nil || t == nil {
		return false, err
	}
	if !sameLabelNames(labels, t.Labels) {
		return true, ErrFleetRunnerLabels
	}
	return true, nil
}

func sameLabelNames(labels, want []string) bool {
	names := make([]string, 0, len(labels))
	for _, l := range labels {
		name, _, _ := strings.Cut(l, ":")
		names = append(names, strings.ToLower(strings.TrimSpace(name)))
	}
	slices.Sort(names)
	want = slices.Clone(want)
	slices.Sort(want)
	return slices.Equal(slices.Compact(names), want)
}
