// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/translation"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
)

// fleetTrialsView is the Status tab's Trials box
type fleetTrialsView struct {
	Off    bool // runner containers are off here: no trials
	NoRepo bool
	Rows   []fleetTrialRow
}

type fleetTrialRow struct {
	ID                     int64
	Template, Branch       string
	Commit                 fleetCommit
	JobName, JobLink       string
	Where                  string
	Active                 bool
	Icon, State, StateFull string // Icon: spin, run, wait, ok, fail, mute, warn
	Time                   string
	By                     *user_model.User
	Refused                []string
	Hints                  []fleetHint
	Log                    []fleetLogLine
}

// fleetHint is a hint's text around what it names, which the page sets in mono
type fleetHint struct {
	Before string `json:"before"`
	Code   string `json:"code"`
	After  string `json:"after"`
}

var trialHintCodeRE = regexp.MustCompile(`secrets\.[A-Za-z_][A-Za-z0-9_]*|[a-z-]+: write(?:, [a-z-]+: write)*`)

func splitHint(h string) fleetHint {
	loc := trialHintCodeRE.FindStringIndex(h)
	if loc == nil {
		return fleetHint{Before: h}
	}
	return fleetHint{Before: h[:loc[0]], Code: h[loc[0]:loc[1]], After: h[loc[1]:]}
}

// pastHint is a hint of a trial that ended, which its job may have needed
func pastHint(h string) string {
	h = strings.Replace(h, "may need ", "may have needed ", 1)
	return strings.Replace(h, "so it reads as empty", "so it read as empty", 1)
}

// trialsShown reports whether the Status tab has a Trials box: with a fleet repository, or trials to list
func trialsShown(s *anorak_service.FleetStatus, trials []*anorak_model.FleetTrial) bool {
	return s.Repo != nil && !s.RepoGone || len(trials) > 0
}

func newFleetTrialsView(ctx context.Context, l translation.Locale, s *anorak_service.FleetStatus, trials []*anorak_model.FleetTrial) (*fleetTrialsView, error) {
	v := &fleetTrialsView{Off: !s.ContainersOn, NoRepo: s.Repo == nil || s.RepoGone}
	repos := map[int64]*repo_model.Repository{}
	repoOf := func(id int64) (*repo_model.Repository, error) {
		if r, ok := repos[id]; ok {
			return r, nil
		}
		r, err := repo_model.GetRepositoryByID(ctx, id)
		if repo_model.IsErrRepoNotExist(err) {
			r, err = nil, nil
		}
		repos[id] = r
		return r, err
	}
	for _, t := range trials {
		row := fleetTrialRow{ID: t.ID, Template: t.Template, Branch: t.Branch, JobName: t.JobName, Active: t.Active(), Refused: t.Refused}
		fleetRepo, err := repoOf(t.RepoID)
		if err != nil {
			return nil, err
		}
		row.Commit = commitOf(fleetRepo, t.CommitSHA)
		jobRepo, err := repoOf(t.JobRepoID)
		if err != nil {
			return nil, err
		}
		if jobRepo != nil {
			run, err := actions_model.GetRunByRepoAndID(ctx, jobRepo.ID, t.RunID)
			if err == nil {
				run.Repo = jobRepo
				row.JobLink, row.Where = run.Link(), fmt.Sprintf("%s #%d", jobRepo.FullName(), run.Index)
			} else if !errors.Is(err, util.ErrNotExist) {
				return nil, err
			}
		}
		if _, row.By, err = user_model.GetPossibleUserByID(ctx, t.DoerID); err != nil {
			return nil, err
		}
		for _, h := range t.Hints {
			if !row.Active {
				h = pastHint(h)
			}
			row.Hints = append(row.Hints, splitHint(h))
		}
		trialState(l, t, &row)
		v.Rows = append(v.Rows, row)
	}
	return v, nil
}

func trialState(l translation.Locale, t *anorak_model.FleetTrial, row *fleetTrialRow) {
	if t.Active() {
		row.Time = l.TrString("actions.fleet.trial_left", max(int64(1), int64(time.Until(t.Deadline.AsTime()).Minutes()+0.999)))
		switch t.Phase {
		case anorak_model.FleetTrialBuilding:
			row.Icon, row.State = "spin", l.TrString("actions.fleet.trial_building")
		case anorak_model.FleetTrialCreating, anorak_model.FleetTrialLoading:
			row.Icon, row.State = "wait", l.TrString("actions.fleet.trial_starting")
		case anorak_model.FleetTrialReady:
			row.Icon, row.State = "wait", l.TrString("actions.fleet.trial_waiting")
		case anorak_model.FleetTrialRunning:
			row.Icon, row.State = "run", l.TrString("actions.fleet.trial_running")
		default:
			row.Icon, row.State = "spin", l.TrString("actions.fleet.trial_ending")
		}
		return
	}
	row.Time = l.TrString("actions.fleet.trial_ended", shortSince(l, time.Since(t.PhaseUnix.AsTime())))
	reason, log, _ := strings.Cut(t.Message, "\n")
	row.StateFull = reason
	switch t.Outcome {
	case actions_model.StatusSuccess.String():
		row.Icon, row.State = "ok", l.TrString("actions.fleet.trial_success")
	case actions_model.StatusFailure.String():
		row.Icon, row.State = "fail", l.TrString("actions.fleet.trial_failure")
	case anorak_model.FleetTrialTimedOut:
		row.Icon, row.State = "warn", l.TrString("actions.fleet.trial_timedout")
	case anorak_model.FleetTrialFailed:
		short := reason
		if strings.HasPrefix(reason, anorak_service.TrialBuildFailed) {
			short = l.TrString("actions.fleet.trial_build_failed")
			for line := range strings.SplitSeq(strings.TrimRight(log, "\n"), "\n") {
				if line != "" || len(row.Log) > 0 {
					row.Log = append(row.Log, fleetLogLine{Text: line, Err: strings.HasPrefix(line, "E:") || strings.HasPrefix(line, "Error")})
				}
			}
		}
		row.Icon, row.State = "fail", l.TrString("actions.fleet.trial_failed", short)
	case anorak_model.FleetTrialStopped:
		row.Icon, row.State = "mute", l.TrString("actions.fleet.trial_stopped")
	case anorak_model.FleetTrialCanceled:
		row.Icon, row.State = "mute", l.TrString("actions.fleet.trial_cancelled")
	default: // skipped, or an outcome this page doesn't know
		row.Icon, row.State = "mute", t.Outcome
	}
}

// activeTrials sums what the active trials may take, outside the fleet
func activeTrials(trials []*anorak_model.FleetTrial) (n int, cpu float64, memory int64) {
	for _, t := range trials {
		if t.Active() {
			n, cpu, memory = n+1, cpu+t.CPU, memory+t.Memory
		}
	}
	return n, cpu, memory
}
