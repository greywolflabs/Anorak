// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runners

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"

	"github.com/google/uuid"
)

// A trial's runner is a per-job fleet runner under a key prefix of its own, owned by its trial while that is active
const trialKeyPrefix = "anorak-trial-"

var trialKeyRE = regexp.MustCompile(`^anorak-trial-[0-9a-f]{12}$`)

var (
	// ExportTrialImage writes a trial's built image as an OCI archive named as its Image; the server sets it
	ExportTrialImage func(ctx context.Context, t *anorak_model.FleetTrial, w io.Writer) error
	// CancelJob cancels a job a trial leaves behind, notifying as a cancel from its run page does; the server sets it
	CancelJob func(ctx context.Context, jobID int64) error
)

func NewTrialKey() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return trialKeyPrefix + hex.EncodeToString(b), nil
}

// runTrials takes each trial past its build as far as it can go now. Every phase checks the deadline and the starter.
func (p *fleetPass) runTrials(trials []*anorak_model.FleetTrial) []error {
	var keys []string
	for _, t := range trials {
		if t.Phase != anorak_model.FleetTrialBuilding {
			keys = append(keys, t.Key)
		}
	}
	states, err := p.unitStates(keys)
	if err != nil {
		return []error{err}
	}
	var errs []error
	for _, t := range trials {
		if err := p.runTrial(t, states[t.Key]); err != nil {
			errs = append(errs, fmt.Errorf("trial %s: %w", t.Key, err))
		}
	}
	return errs
}

func (p *fleetPass) runTrial(t *anorak_model.FleetTrial, state string) error {
	if err := p.checkTrialLimits(t); errors.Is(err, errTrialMovedOn) {
		return nil // something else moved it since this pass read it: the next pass sees where it is
	} else if err != nil {
		return err
	}
	var err error
	switch t.Phase {
	case anorak_model.FleetTrialCreating:
		err = p.createTrial(t)
	case anorak_model.FleetTrialLoading:
		err = p.loadTrial(t, state)
	case anorak_model.FleetTrialReady:
		err = p.checkReadyTrial(t, state)
	case anorak_model.FleetTrialRunning:
		err = p.checkRunningTrial(t, state)
	}
	if errors.Is(err, errTrialMovedOn) {
		return nil
	} else if err != nil {
		return err
	}
	if t.Phase == anorak_model.FleetTrialDeleting {
		return p.removeTrial(t)
	}
	return nil
}

// errTrialMovedOn is a trial whose phase changed since the pass read it, as when its runner claimed its job: the pass
// leaves it alone, and t is as it was read
var errTrialMovedOn = errors.New("the trial moved on")

// endTrial sends the trial to deleting; only a trial that went there is taken apart
func (p *fleetPass) endTrial(t *anorak_model.FleetTrial, outcome, message string) error {
	ok, err := anorak_model.EndFleetTrial(p.ctx, t, outcome, message)
	if err == nil && !ok {
		err = errTrialMovedOn
	}
	return err
}

func (p *fleetPass) checkTrialLimits(t *anorak_model.FleetTrial) error {
	if t.Phase == anorak_model.FleetTrialDeleting {
		return nil
	}
	if t.Expired() {
		return p.endTrial(t, anorak_model.FleetTrialTimedOut, "the trial ran out of time")
	}
	if ok, err := anorak_model.TrialDoerAllowed(p.ctx, t); err != nil || ok {
		return err
	}
	return p.endTrial(t, anorak_model.FleetTrialStopped, "the site admin who started it no longer is one")
}

// createTrial gives a creating trial its runner row, disabled until its image is loaded, its files and its unit. A
// trial found here with a runner already is a pass cut short: its unit is stopped first, as its token is replaced.
func (p *fleetPass) createTrial(t *anorak_model.FleetTrial) error {
	if t.RunnerID != 0 {
		if err := p.stop(t.Key); err != nil {
			return err
		}
	}
	var runner *actions_model.ActionRunner
	gone := false
	if err := db.WithTx(p.ctx, func(ctx context.Context) error {
		cur, err := anorak_model.GetFleetTrial(ctx, t.ID)
		if err != nil || cur.Phase != anorak_model.FleetTrialCreating {
			return err
		}
		if cur.RunnerID == 0 {
			runner = &actions_model.ActionRunner{
				UUID: uuid.New().String(), Name: t.Key, AgentLabels: t.Labels, Ephemeral: true,
				Description: "Trial: " + t.Template + " @ " + t.Branch, IsDisabled: true,
			}
			runner.GenerateAndFillToken()
			if err := actions_model.CreateRunner(ctx, runner); err != nil {
				return err
			}
			if ok, err := anorak_model.SetFleetTrialRunner(ctx, cur, runner.ID); err != nil {
				return err
			} else if !ok {
				return errTrialMovedOn // rolls the runner row back
			}
			return nil
		}
		r, err := actions_model.GetRunnerByID(ctx, cur.RunnerID)
		if errors.Is(err, util.ErrNotExist) {
			gone = true
			return nil
		} else if err != nil {
			return err
		}
		r.GenerateAndFillToken()
		r.IsDisabled = true
		runner = r
		return actions_model.UpdateRunner(ctx, r, "token_hash", "token_salt", "is_disabled")
	}); errors.Is(err, errTrialMovedOn) {
		return nil
	} else if err != nil {
		return err
	}
	if gone {
		return p.endTrial(t, anorak_model.FleetTrialFailed, "its runner was removed")
	}
	if runner == nil {
		return nil // moved on meanwhile
	}
	t.RunnerID = runner.ID
	labels := make([]string, 0, len(t.Labels))
	for _, l := range t.Labels {
		labels = append(labels, l+":docker://"+t.Image)
	}
	spec := runnerSpec{Key: t.Key, Description: t.Template + " trial", CPU: t.CPU, Memory: t.Memory, PerJob: true}
	if err := p.writeFiles(runner, labels, spec); err != nil {
		return err
	}
	p.start = append(p.start, t.Key+".service")
	p.startingTrials = append(p.startingTrials, t)
	return nil
}

// loadTrial loads a trial's image into its runner's own Docker from its archive, then enables the runner
func (p *fleetPass) loadTrial(t *anorak_model.FleetTrial, state string) error {
	if exists, err := runnerExists(p.ctx, t.RunnerID); err != nil {
		return err
	} else if !exists {
		return p.endTrial(t, anorak_model.FleetTrialFailed, "its runner was removed")
	}
	since := time.Since(t.PhaseUnix.AsTime())
	active := state == "active"
	if !active || !DockerUp(p.ctx, t.Key) {
		switch {
		case since >= LoadTimeout:
			return p.endTrial(t, anorak_model.FleetTrialFailed, fmt.Sprintf("its runner's Docker didn't answer in %s", LoadTimeout))
		case !active && state != "activating" && since > startGrace:
			p.start = append(p.start, t.Key+".service") // a stop cut its start short
		}
		return nil
	}
	if err := LoadImage(p.ctx, t.Key, t.Image, func(w io.Writer) error { return ExportTrialImage(p.ctx, t, w) }); err != nil {
		return p.endTrial(t, anorak_model.FleetTrialFailed, "loading its image: "+err.Error())
	}
	_, err := anorak_model.SetFleetTrialLoaded(p.ctx, t)
	return err
}

// trialJob is the job a trial waits for: its bound job, or the re-run attempt's job of its key and name; nil when
// there is none (yet)
func trialJob(ctx context.Context, t *anorak_model.FleetTrial) (*actions_model.ActionRunJob, error) {
	job := &actions_model.ActionRunJob{}
	sess := db.GetEngine(ctx)
	if t.JobID != 0 {
		sess = sess.ID(t.JobID)
	} else {
		sess = sess.Where("run_id = ? AND run_attempt_id = ? AND job_id = ? AND name = ?", t.RunID, t.AttemptID, t.JobKey, t.JobName)
	}
	has, err := sess.Get(job)
	if err != nil || !has {
		return nil, err
	}
	return job, nil
}

// checkReadyTrial ends a ready trial whose runner went, or whose job another runner took first, was cancelled or went
func (p *fleetPass) checkReadyTrial(t *anorak_model.FleetTrial, state string) error {
	if exists, err := runnerExists(p.ctx, t.RunnerID); err != nil {
		return err
	} else if !exists {
		return p.endTrial(t, anorak_model.FleetTrialFailed, "its runner was removed")
	}
	if state != "active" && state != "activating" && state != "reloading" && time.Since(t.PhaseUnix.AsTime()) > startGrace {
		return p.endTrial(t, anorak_model.FleetTrialFailed, "its runner stopped ("+state+")")
	}
	job, err := trialJob(p.ctx, t)
	switch {
	case err != nil:
		return err
	case job == nil && t.JobID != 0:
		return p.endTrial(t, anorak_model.FleetTrialCanceled, "its job is gone")
	case job == nil:
		return nil
	case job.TaskID != 0:
		return p.endTrial(t, anorak_model.FleetTrialFailed, "another runner took the job first")
	case job.Status.IsDone():
		return p.endTrial(t, anorak_model.FleetTrialCanceled, "its job was cancelled before the trial took it")
	}
	return nil
}

// checkRunningTrial ends a running trial once its job is done, which deletes its one-job runner, or its runner stopped
func (p *fleetPass) checkRunningTrial(t *anorak_model.FleetTrial, state string) error {
	task, err := actions_model.GetTaskByID(p.ctx, t.TaskID)
	if errors.Is(err, util.ErrNotExist) {
		return p.endTrial(t, anorak_model.FleetTrialCanceled, "its job is gone")
	} else if err != nil {
		return err
	}
	if task.Status.IsDone() {
		return p.endTrial(t, task.Status.String(), "")
	}
	if exists, err := runnerExists(p.ctx, t.RunnerID); err != nil {
		return err
	} else if !exists {
		return p.endTrial(t, anorak_model.FleetTrialFailed, "its runner was removed during the job")
	}
	if state != "active" && state != "reloading" && time.Since(t.PhaseUnix.AsTime()) > startGrace {
		return p.endTrial(t, anorak_model.FleetTrialFailed, "its runner stopped during the job ("+state+")")
	}
	return nil
}

// removeTrial takes a deleting trial apart: its job stopped when it still runs, or cancelled when the trial re-ran it
// and never took it, then its runner, files and archive; it is ended last
func (p *fleetPass) removeTrial(t *anorak_model.FleetTrial) error {
	if err := p.cancelTrialJob(t); err != nil {
		return err
	}
	if err := p.remove(t.Key, t.RunnerID); err != nil {
		return err
	}
	if err := os.RemoveAll(t.Dir()); err != nil {
		return err
	}
	if ok, err := anorak_model.MoveFleetTrial(p.ctx, t, func(n *anorak_model.FleetTrial) { n.Phase = anorak_model.FleetTrialEnded }); err != nil || !ok {
		return err
	}
	log.Info("runner fleet: trial %d of %s ended: %s %s", t.ID, t.Template, t.Outcome, t.Message)
	return anorak_model.PruneFleetTrials(p.ctx)
}

func (p *fleetPass) cancelTrialJob(t *anorak_model.FleetTrial) error {
	if t.TaskID == 0 && t.AttemptID == 0 {
		return nil // a waiting job taken as it was goes back to its usual runners
	}
	job, err := trialJob(p.ctx, t)
	if err != nil || job == nil || job.Status.IsDone() {
		return err
	}
	if t.TaskID == 0 && job.TaskID != 0 {
		return nil // another runner's now
	}
	return CancelJob(p.ctx, job.ID)
}
