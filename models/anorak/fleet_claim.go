// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
)

// FleetPolicy is which jobs a template's runners take and which secrets their jobs get
type FleetPolicy struct {
	Repos     []int64  `json:"repos,omitempty"`      // none: an open template
	RepoNames []string `json:"repo_names,omitempty"` // as at apply, for the Fleet page only
	Refs      []string `json:"refs,omitempty"`       // none: any
	Events    []string `json:"events,omitempty"`     // none: any
	Secrets   []string `json:"secrets,omitempty"`    // uppercased; a restricted template's jobs get these only
}

func (p *FleetPolicy) Restricted() bool { return len(p.Repos) > 0 }

// FleetRefusal is why a restricted template doesn't take a job
type FleetRefusal int

const (
	FleetTakes FleetRefusal = iota
	FleetRefusesProvenance
	FleetRefusesRepo
	FleetRefusesFork
	FleetRefusesRefOrEvent
	FleetRefusesOptions // a long-lived runner container and the job's container or service options
)

// Refusal judges a job by its run, which a reusable workflow's callee shares with its caller
func (p *FleetPolicy) Refusal(job *actions_model.ActionRunJob) FleetRefusal {
	if !p.Restricted() {
		return FleetTakes
	}
	run := job.Run
	switch {
	case run == nil || run.RepoID == 0 || run.RepoID != job.RepoID || run.Ref == "" || run.TriggerEvent == "":
		return FleetRefusesProvenance
	case !slices.Contains(p.Repos, run.RepoID):
		return FleetRefusesRepo
	case run.IsForkPullRequest || job.IsForkPullRequest:
		return FleetRefusesFork
	case len(p.Events) > 0 && !slices.Contains(p.Events, run.TriggerEvent), // the on: event; a schedule's Event is the push that set it
		len(p.Refs) > 0 && !slices.Contains(p.Refs, run.Ref):
		return FleetRefusesRefOrEvent
	}
	return FleetTakes
}

// TaskPolicy is the fleet policy a task was claimed under. Its payload follows it whatever the fleet does later.
type TaskPolicy struct {
	TaskID      int64              `xorm:"pk"`
	SlotID      int64              `xorm:"NOT NULL DEFAULT 0"`
	TrialID     int64              `xorm:"NOT NULL DEFAULT 0"`
	Template    string             `xorm:"VARCHAR(31) NOT NULL"`
	PolicyHash  string             `xorm:"VARCHAR(64) NOT NULL"`
	Restricted  bool               `xorm:"NOT NULL DEFAULT false"`
	Secrets     []string           `xorm:"TEXT"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*TaskPolicy) TableName() string { return "anorak_task_policy" }

func init() {
	db.RegisterModel(new(TaskPolicy))
	actions_model.ClaimRule = fleetClaimRule
}

// GetTaskPolicy is nil for a task no fleet runner claimed
func GetTaskPolicy(ctx context.Context, taskID int64) (*TaskPolicy, error) {
	p := &TaskPolicy{}
	has, err := db.GetEngine(ctx).ID(taskID).Get(p)
	if err != nil || !has {
		return nil, err
	}
	return p, nil
}

// TaskPolicyOf is the policy a task was claimed under, nil for a task no fleet runner claimed. A fleet or trial
// runner's task without one fails, rather than getting every secret.
func TaskPolicyOf(ctx context.Context, task *actions_model.ActionTask) (*TaskPolicy, error) {
	p, err := GetTaskPolicy(ctx, task.ID)
	if err != nil || p != nil {
		return p, err
	}
	fleet, err := db.GetEngine(ctx).Where("runner_id = ?", task.RunnerID).Exist(new(FleetSlot))
	if err == nil && !fleet {
		var trial *FleetTrial
		trial, err = fleetTrialOfRunner(ctx, task.RunnerID)
		fleet = trial != nil
	}
	if err == nil && fleet {
		err = fmt.Errorf("task %d of a fleet runner has no policy", task.ID)
	}
	return nil, err
}

// AllowsSecret reports whether a task's job gets the store secret name; nil allows all
func (p *TaskPolicy) AllowsSecret(name string) bool {
	return p == nil || !p.Restricted || slices.Contains(p.Secrets, strings.ToUpper(name))
}

// DeleteOrphanTaskPolicies drops the policies of deleted tasks
func DeleteOrphanTaskPolicies(ctx context.Context) error {
	_, err := db.GetEngine(ctx).Exec("DELETE FROM anorak_task_policy WHERE task_id NOT IN (SELECT id FROM action_task)")
	return err
}

// fleetClaimRule runs in the claim's transaction, after the runner's row is re-read there, so the slot and the applied
// fleet it reads are those the claim commits with
func fleetClaimRule(ctx context.Context, runner *actions_model.ActionRunner, job *actions_model.ActionRunJob) (func(context.Context, *actions_model.ActionTask) error, bool, error) {
	if trial, err := fleetTrialOfRunner(ctx, runner.ID); err != nil {
		return nil, false, err
	} else if trial != nil {
		return trialClaim(ctx, trial, job)
	}
	if reserved, err := ActiveFleetTrialFor(ctx, job); err != nil || reserved != nil {
		return nil, false, err
	}
	keep, ok, err := slotClaimRule(ctx, runner, job)
	if err != nil || !ok {
		return nil, ok, err
	}
	return guardReservation(job, keep), true, nil
}

// slotClaimRule is the claim rule of a runner that isn't a trial's: a fleet slot's policy, or a long-lived runner
// container's job options
func slotClaimRule(ctx context.Context, runner *actions_model.ActionRunner, job *actions_model.ActionRunJob) (func(context.Context, *actions_model.ActionTask) error, bool, error) {
	slot := &FleetSlot{}
	has, err := db.GetEngine(ctx).Where("runner_id = ?", runner.ID).Get(slot)
	if err != nil {
		return nil, false, err
	}
	if !has {
		if IsRunnerContainer(runner) && JobOptionsRefusal(job) != "" {
			return nil, false, nil
		}
		return deleteTaskPolicy, true, nil // an id SQLite reuses after a released claim may still have a row
	}
	if ok, err := slotIsApplied(ctx, slot); err != nil || !ok {
		return nil, false, err
	}
	if slot.Policy.Refusal(job) != FleetTakes || len(slot.Caches) > 0 && !slot.Policy.Restricted() { // a cache is its repos' only
		return nil, false, nil
	}
	if !slot.PerJob && (slot.OldConfig() || JobOptionsRefusal(job) != "") { // a per-job runner's token and Docker end with its one job
		return nil, false, nil
	}
	return func(ctx context.Context, task *actions_model.ActionTask) error {
		if err := deleteTaskPolicy(ctx, task); err != nil {
			return err
		}
		return db.Insert(ctx, &TaskPolicy{
			TaskID: task.ID, SlotID: slot.ID, Template: slot.Template, PolicyHash: slot.PolicyHash,
			Restricted: slot.Policy.Restricted(), Secrets: slot.Policy.Secrets,
		})
	}, true, nil
}

func deleteTaskPolicy(ctx context.Context, task *actions_model.ActionTask) error {
	_, err := db.GetEngine(ctx).ID(task.ID).Delete(new(TaskPolicy))
	return err
}

// slotIsApplied reports whether the slot is its place's runner under the applied fleet. Apply already disables the
// runner of a slot it retires; this also holds back a slot made from an older apply.
func slotIsApplied(ctx context.Context, slot *FleetSlot) (bool, error) {
	if !slot.Current() {
		return false, nil
	}
	applied, err := LatestFleetApply(ctx, slot.OwnerID, FleetApplyApplied)
	if err != nil || applied == nil {
		return false, err
	}
	spec, err := applied.LoadSpec()
	if err != nil {
		return false, err
	}
	for _, t := range spec.Templates {
		if t.Name == slot.Template {
			return t.PolicyHash == slot.PolicyHash && slot.Idx < t.Count, nil
		}
	}
	return false, nil
}

// FleetRefusalFor says why no runner of runners may take a waiting job whose run is loaded: ok when every one that
// matches its labels is an enabled fleet runner whose template refuses it or a long-lived runner container that refuses
// its options. slots are FleetRunnerIDs'; template is the first refusing template by name ("" for an Add runner
// container); options is what JobOptionsRefusal names when the refusal is FleetRefusesOptions.
func FleetRefusalFor(job *actions_model.ActionRunJob, runners []*actions_model.ActionRunner, slots map[int64]*FleetSlot) (template string, policy *FleetPolicy, refusal FleetRefusal, options string, ok bool) {
	optionsRefusal := sync.OnceValue(func() string { return JobOptionsRefusal(job) })
	for _, r := range runners {
		if r.IsDisabled || !r.CanMatchLabels(job.RunsOn) {
			continue
		}
		slot := slots[r.ID]
		var name string
		var p *FleetPolicy
		why := FleetTakes
		switch {
		case slot != nil:
			name, p, why = slot.Template, &slot.Policy, slot.Policy.Refusal(job)
			if why == FleetTakes && !slot.PerJob && optionsRefusal() != "" {
				why = FleetRefusesOptions
			}
		case IsRunnerContainer(r) && optionsRefusal() != "":
			why = FleetRefusesOptions
		}
		if why == FleetTakes {
			return "", nil, FleetTakes, "", false
		}
		if !ok || name < template {
			template, policy, refusal, ok = name, p, why, true
		}
	}
	if refusal == FleetRefusesOptions {
		options = optionsRefusal()
	}
	return template, policy, refusal, options, ok
}
