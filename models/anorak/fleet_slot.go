// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"strings"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

// FleetApply states
const (
	FleetApplyPending  = "pending" // a site admin's merge, recorded before it is applied
	FleetApplyApplied  = "applied"
	FleetApplyWaiting  = "waiting" // a merge that needs a confirmation, which only Apply gives
	FleetApplyRefused  = "refused"
	FleetApplySkipped  = "skipped"  // a merge whose commit was no longer the head, or an approval a newer one replaced
	FleetApplyBuilding = "building" // approved, its images being built; applied once they are
	FleetApplyMerging  = "merging"  // a promote's pull request about to merge into BaseSHA, recorded before it merges
)

const (
	FleetHowMerge   = "merge"
	FleetHowApply   = "apply"
	FleetHowPromote = "promote" // a Promote or Restore on the Fleet page, which merges and applies in one
)

// What an apply needs confirmed
const (
	FleetNeedsLimits   = 1 // the machine can't enforce the runners' limits
	FleetNeedsCapacity = 2 // the fleet's peak is more than the machine has
)

// FleetApply is an apply of the instance's fleet, or a merge that didn't apply by itself. The latest applied one is the
// fleet the runners follow.
type FleetApply struct {
	ID          int64              `xorm:"pk autoincr"`
	OwnerID     int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	RepoID      int64              `xorm:"NOT NULL DEFAULT 0"`
	CommitSHA   string             `xorm:"VARCHAR(64) NOT NULL"`
	PullID      int64              `xorm:"INDEX NOT NULL DEFAULT 0"` // a promote's pull request
	BaseSHA     string             `xorm:"VARCHAR(64)"`              // the default branch's head a promote merges onto
	DoerID      int64              `xorm:"NOT NULL DEFAULT 0"`
	How         string             `xorm:"VARCHAR(8) NOT NULL"`
	State       string             `xorm:"VARCHAR(8) INDEX NOT NULL"`
	Message     string             `xorm:"TEXT"`
	Needs       int                `xorm:"NOT NULL DEFAULT 0"`
	Confirmed   int                `xorm:"NOT NULL DEFAULT 0"` // for this commit only
	SpecHash    string             `xorm:"VARCHAR(64)"`
	Spec        string             `xorm:"TEXT"`      // FleetSpec JSON, when applied
	Images      map[string]string  `xorm:"JSON TEXT"` // template → recipe hash its build found, while building
	CreatedUnix timeutil.TimeStamp `xorm:"created INDEX"`
}

func (*FleetApply) TableName() string { return "anorak_fleet_apply" }

// FleetSpec is an applied fleet as the runners need it, kept with its apply so a later change of the repo changes
// nothing until the next apply
type FleetSpec struct {
	Templates []FleetSpecTemplate `json:"templates"`
}

type FleetSpecTemplate struct {
	Name       string      `json:"name"`
	Labels     []string    `json:"labels"`
	From       string      `json:"from"`
	CPU        float64     `json:"cpu"`
	Memory     int64       `json:"memory"`
	PerJob     bool        `json:"per_job"`
	Count      int         `json:"count"`
	Policy     FleetPolicy `json:"policy"`
	PolicyHash string      `json:"policy_hash"` // of all that shapes its runners; a count change keeps it
	// A built image's: the hash of what it's built from (in SpecHash), the recipe hash, the bases' digests and the
	// image runners take, name@sha256:… (in PolicyHash)
	Source string            `json:"source,omitempty"`
	Recipe string            `json:"recipe,omitempty"`
	Bases  map[string]string `json:"bases,omitempty"`
	Image  string            `json:"image,omitempty"`
	Caches []FleetCache      `json:"caches,omitempty"`
}

// FleetCache is a path of a template's job containers kept in a host volume its runners share. Key hashes who may write
// to it, so a change of the template's repos, refs or events starts another volume.
type FleetCache struct {
	Path   string `json:"path"`
	Volume string `json:"volume"`
	Key    string `json:"key"` // sha256 hex; the volume's name ends with its first half
}

// FleetCacheVolume names a cache's volume, "" for a key that isn't a sha256 hex
func FleetCacheVolume(template, key string) string {
	if len(key) != 64 || strings.Trim(key, "0123456789abcdef") != "" {
		return ""
	}
	return "anorak-cache-" + template + "-" + key[:32]
}

func (a *FleetApply) LoadSpec() (*FleetSpec, error) {
	spec := &FleetSpec{}
	if a == nil || a.Spec == "" {
		return spec, nil
	}
	return spec, json.Unmarshal([]byte(a.Spec), spec)
}

// Slot phases. Each is idempotent: a pass cut short is finished by the next.
const (
	FleetSlotCreating = "creating"
	FleetSlotLoading  = "loading" // started with its runner disabled, until its built image is loaded into it
	FleetSlotReady    = "ready"
	FleetSlotRetiring = "retiring" // its runner is disabled; it goes once no job of it is left
	FleetSlotDeleting = "deleting"
)

// FleetSlot is a runner place of the applied fleet. The fleet owns slots, a slot its runner row and container. A
// replacement is a new slot for the same template and index; at most one of them is creating or ready.
type FleetSlot struct {
	ID          int64              `xorm:"pk autoincr"`
	OwnerID     int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	Template    string             `xorm:"VARCHAR(31) NOT NULL"`
	Idx         int                `xorm:"NOT NULL DEFAULT 0"`
	ApplyID     int64              `xorm:"NOT NULL DEFAULT 0"`
	PolicyHash  string             `xorm:"VARCHAR(64) NOT NULL"`
	Labels      []string           `xorm:"TEXT"` // the names its runner may declare, exactly
	From        string             `xorm:"VARCHAR(255) NOT NULL"`
	Image       string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"` // a built image, name@sha256:…, which it loads
	CPU         float64            `xorm:"NOT NULL DEFAULT 0"`
	Memory      int64              `xorm:"NOT NULL DEFAULT 0"`
	PerJob      bool               `xorm:"NOT NULL DEFAULT false"`
	Config      int                `xorm:"NOT NULL DEFAULT 0"` // the FleetRunnerConfig its runner's files were written for
	Policy      FleetPolicy        `xorm:"JSON TEXT"`          // as applied when the slot was made
	Caches      []FleetCache       `xorm:"JSON TEXT"`
	Key         string             `xorm:"VARCHAR(64) UNIQUE NOT NULL"` // container, unit and runner name
	Phase       string             `xorm:"VARCHAR(8) INDEX NOT NULL"`
	RunnerID    int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	PhaseUnix   timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"` // when it took its phase
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*FleetSlot) TableName() string { return "anorak_fleet_slot" }

// FleetRunnerConfig counts changes to what a fleet runner's files let its jobs reach. A long-lived slot made for an
// older one claims nothing and is replaced; 1 took Docker from a long-lived runner's jobs, 2 reaches the server on this
// machine rather than at ROOT_URL, 3 has IDs apart from people's containers.
const FleetRunnerConfig = 3

// OldConfig reports whether the slot's runner was made for an older FleetRunnerConfig
func (s *FleetSlot) OldConfig() bool { return s.Config < FleetRunnerConfig }

// Current reports whether the slot is its place's runner, rather than one on its way out
func (s *FleetSlot) Current() bool {
	return s.Phase == FleetSlotCreating || s.Phase == FleetSlotLoading || s.Phase == FleetSlotReady
}

// LeavesWith reports whether applying spec retires this slot, or it is on its way out already
func (s *FleetSlot) LeavesWith(spec *FleetSpec) bool {
	if !s.Current() {
		return true
	}
	for _, t := range spec.Templates {
		if t.Name == s.Template {
			return s.Idx >= t.Count || s.PolicyHash != t.PolicyHash
		}
	}
	return true
}

func init() {
	db.RegisterModel(new(FleetApply))
	db.RegisterModel(new(FleetSlot))
}

// FleetLockKey is held by an apply from its checks to its commit, and by every step of the fleet's runners that reads
// the applied fleet or writes slots. Lock order: the runner containers' lock, then this one, then FleetLabelsLockKey.
const FleetLockKey = "anorak_fleet"

func WithFleet(ctx context.Context, f func(context.Context) error) error {
	return globallock.LockAndDo(ctx, FleetLockKey, f)
}

// LatestFleetApply is the owner's newest apply in one of the states, nil for none
func LatestFleetApply(ctx context.Context, ownerID int64, states ...string) (*FleetApply, error) {
	a := &FleetApply{}
	has, err := db.GetEngine(ctx).Where("owner_id = ?", ownerID).In("state", states).Desc("id").Get(a)
	if err != nil || !has {
		return nil, err
	}
	return a, nil
}

func ListFleetApplies(ctx context.Context, ownerID int64, state string) ([]*FleetApply, error) {
	var as []*FleetApply
	err := db.GetEngine(ctx).Where("owner_id = ? AND state = ?", ownerID, state).Asc("id").Find(&as)
	return as, err
}

func GetFleetApply(ctx context.Context, id int64) (*FleetApply, error) {
	a := &FleetApply{}
	has, err := db.GetEngine(ctx).ID(id).Get(a)
	if err != nil || !has {
		return nil, err
	}
	return a, nil
}

// NewerFleetApplyExists reports an apply recorded after id, in any state but merging, which may still fail
func NewerFleetApplyExists(ctx context.Context, ownerID, id int64) (bool, error) {
	return db.GetEngine(ctx).Where("owner_id = ? AND id > ? AND state <> ?", ownerID, id, FleetApplyMerging).Exist(new(FleetApply))
}

// GetMergingFleetApply is the promote row waiting for pull request pullID to merge, nil for none
func GetMergingFleetApply(ctx context.Context, pullID int64) (*FleetApply, error) {
	a := &FleetApply{}
	has, err := db.GetEngine(ctx).Where("pull_id = ? AND state = ?", pullID, FleetApplyMerging).Get(a)
	if err != nil || !has {
		return nil, err
	}
	return a, nil
}

// MergedFleetApply records a promote's merge commit on its merging row, now pending; false when the row isn't merging
func MergedFleetApply(ctx context.Context, a *FleetApply, commit string) (bool, error) {
	a.CommitSHA, a.State = commit, FleetApplyPending
	n, err := db.GetEngine(ctx).ID(a.ID).Where("state = ?", FleetApplyMerging).Cols("commit_sha", "state").Update(a)
	return n > 0, err
}

// LatestFleetApplies are the owner's newest n applies in state
func LatestFleetApplies(ctx context.Context, ownerID int64, state string, n int) ([]*FleetApply, error) {
	var as []*FleetApply
	err := db.GetEngine(ctx).Where("owner_id = ? AND state = ?", ownerID, state).Desc("id").Limit(n).Find(&as)
	return as, err
}

// SkipFleetBuilds makes building applies stale: those before beforeID when it isn't 0, those of another commit than
// keepCommit when it isn't empty. Callers hold WithFleet.
func SkipFleetBuilds(ctx context.Context, ownerID, beforeID int64, keepCommit, why string) error {
	sess := db.GetEngine(ctx).Where("owner_id = ? AND state = ?", ownerID, FleetApplyBuilding)
	if beforeID != 0 {
		sess = sess.And("id < ?", beforeID)
	}
	if keepCommit != "" {
		sess = sess.And("commit_sha <> ?", keepCommit)
	}
	_, err := sess.Cols("state", "message").Update(&FleetApply{State: FleetApplySkipped, Message: why})
	return err
}

// SettleFleetApply records how a pending or building apply ended, unless something settled it first
func SettleFleetApply(ctx context.Context, a *FleetApply, cols ...string) error {
	_, err := db.GetEngine(ctx).ID(a.ID).In("state", FleetApplyPending, FleetApplyBuilding).Cols(cols...).Update(a)
	return err
}

func UpdateFleetApply(ctx context.Context, a *FleetApply, cols ...string) error {
	_, err := db.GetEngine(ctx).ID(a.ID).Cols(cols...).Update(a)
	return err
}

func ListFleetSlots(ctx context.Context, ownerID int64) ([]*FleetSlot, error) {
	var slots []*FleetSlot
	err := db.GetEngine(ctx).Where("owner_id = ?", ownerID).Asc("template", "idx", "id").Find(&slots)
	return slots, err
}

// FleetCacheVolumes names the cache volumes the applied fleet's templates or any slot use. Read under FleetLockKey, so
// no apply makes another one needed before its caller acts on it.
func FleetCacheVolumes(ctx context.Context, ownerID int64) (map[string]bool, error) {
	used := map[string]bool{}
	applied, err := LatestFleetApply(ctx, ownerID, FleetApplyApplied)
	if err != nil {
		return nil, err
	}
	spec, err := applied.LoadSpec()
	if err != nil {
		return nil, err
	}
	for _, t := range spec.Templates {
		for _, c := range t.Caches {
			used[c.Volume] = true
		}
	}
	slots, err := ListFleetSlots(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	for _, s := range slots {
		for _, c := range s.Caches {
			used[c.Volume] = true
		}
	}
	return used, nil
}

func GetFleetSlot(ctx context.Context, id int64) (*FleetSlot, error) {
	s := &FleetSlot{}
	if has, err := db.GetEngine(ctx).ID(id).Get(s); err != nil {
		return nil, err
	} else if !has {
		return nil, util.ErrNotExist
	}
	return s, nil
}

// SetFleetSlotPhase moves a slot on only from the phase its caller saw
func SetFleetSlotPhase(ctx context.Context, s *FleetSlot, to string) (bool, error) {
	now := timeutil.TimeStampNow()
	n, err := db.GetEngine(ctx).ID(s.ID).Where("phase = ?", s.Phase).Cols("phase", "phase_unix").Update(&FleetSlot{Phase: to, PhaseUnix: now})
	if err != nil || n == 0 {
		return false, err
	}
	s.Phase, s.PhaseUnix = to, now
	return true, nil
}

// SetFleetSlotLoading sends a ready slot back to loading with its runner disabled, in one transaction, before its
// stopped unit is started again; callers hold WithFleet
func SetFleetSlotLoading(ctx context.Context, s *FleetSlot) (bool, error) {
	return setSlotRunner(ctx, s, FleetSlotReady, FleetSlotLoading, true)
}

// RestartFleetSlotLoading starts a loading slot's wait over, as its unit is started again; callers hold WithFleet
func RestartFleetSlotLoading(ctx context.Context, s *FleetSlot) error {
	now := timeutil.TimeStampNow()
	_, err := db.GetEngine(ctx).ID(s.ID).Where("phase = ?", FleetSlotLoading).Cols("phase_unix").Update(&FleetSlot{PhaseUnix: now})
	s.PhaseUnix = now
	return err
}

// SetFleetSlotLoaded finishes a loading slot: its runner is enabled and it is ready, unless an apply retired it
// meanwhile; callers hold WithFleet
func SetFleetSlotLoaded(ctx context.Context, s *FleetSlot) (bool, error) {
	return setSlotRunner(ctx, s, FleetSlotLoading, FleetSlotReady, false)
}

func setSlotRunner(ctx context.Context, s *FleetSlot, from, to string, disabled bool) (ok bool, _ error) {
	return ok, db.WithTx(ctx, func(ctx context.Context) error {
		cur, err := GetFleetSlot(ctx, s.ID)
		if err != nil || cur.Phase != from {
			return err
		}
		r, err := actions_model.GetRunnerByID(ctx, cur.RunnerID)
		if errors.Is(err, util.ErrNotExist) {
			return nil // a gone runner: checkReady sends the slot to deleting
		} else if err != nil {
			return err
		}
		if err := actions_model.SetRunnerDisabled(ctx, r, disabled); err != nil {
			return err
		}
		if ok, err = SetFleetSlotPhase(ctx, cur, to); err == nil {
			s.Phase, s.PhaseUnix = cur.Phase, cur.PhaseUnix
		}
		return err
	})
}

func SetFleetSlotRunner(ctx context.Context, s *FleetSlot, runnerID int64) error {
	s.RunnerID = runnerID
	_, err := db.GetEngine(ctx).ID(s.ID).Cols("runner_id").Update(s)
	return err
}

func DeleteFleetSlot(ctx context.Context, id int64) error {
	_, err := db.DeleteByID[FleetSlot](ctx, id)
	return err
}

// FleetRunnerIDs are the runner rows fleet slots own
func FleetRunnerIDs(ctx context.Context) (map[int64]*FleetSlot, error) {
	var slots []*FleetSlot
	if err := db.GetEngine(ctx).Where("runner_id > 0").Find(&slots); err != nil {
		return nil, err
	}
	m := make(map[int64]*FleetSlot, len(slots))
	for _, s := range slots {
		m[s.RunnerID] = s
	}
	return m, nil
}

// CheckRunnerFleetLabels is CheckFleetLabels for a runner declaring its labels: a fleet slot's or trial's runner must
// declare exactly its labels, and any other runner none the fleet owns.
func CheckRunnerFleetLabels(ctx context.Context, runnerID int64, labels []string) error {
	slot := &FleetSlot{}
	has, err := db.GetEngine(ctx).Where("runner_id = ?", runnerID).Get(slot)
	if err != nil {
		return err
	}
	if !has {
		if handled, err := CheckTrialRunnerLabels(ctx, runnerID, labels); err != nil || handled {
			return err
		}
		return CheckFleetLabels(ctx, labels)
	}
	if !sameLabelNames(labels, slot.Labels) {
		return ErrFleetRunnerLabels
	}
	return nil
}

var ErrFleetRunnerLabels = util.NewInvalidArgumentErrorf("a fleet runner must declare its template's labels, no more and no fewer")

// ReplaceFleetLabels makes labels, label to template, the owner's fleet labels. Callers hold WithFleetLabels.
func ReplaceFleetLabels(ctx context.Context, ownerID int64, labels map[string]string) error {
	if _, err := db.GetEngine(ctx).Where("owner_id = ?", ownerID).Delete(new(FleetLabel)); err != nil {
		return err
	}
	rows := make([]*FleetLabel, 0, len(labels))
	for l, t := range labels {
		rows = append(rows, &FleetLabel{OwnerID: ownerID, Label: l, Template: t})
	}
	if len(rows) == 0 {
		return nil
	}
	return db.Insert(ctx, rows)
}

// RetireFleetRunner disables a retiring slot's runner and reports whether no job of it is left; a gone runner has none.
// A claim re-reads its runner in its transaction, so once the disable has committed no job is claimed after this check.
func RetireFleetRunner(ctx context.Context, runnerID int64) (bool, error) {
	if runnerID == 0 {
		return true, nil
	}
	r, err := actions_model.GetRunnerByID(ctx, runnerID)
	if errors.Is(err, util.ErrNotExist) {
		return true, nil
	} else if err != nil {
		return false, err
	}
	if err := actions_model.SetRunnerDisabled(ctx, r, true); err != nil {
		return false, err
	}
	busy, err := db.GetEngine(ctx).Where("runner_id = ?", runnerID).
		In("status", actions_model.StatusWaiting, actions_model.StatusRunning, actions_model.StatusBlocked, actions_model.StatusCancelling).
		Exist(new(actions_model.ActionTask))
	return !busy, err
}

// RetireFleetSlots retires the current slots the new fleet doesn't keep, disabling their runners in the apply's
// transaction, so none takes a new job once the labels have changed
func RetireFleetSlots(ctx context.Context, spec *FleetSpec) error {
	slots, err := ListFleetSlots(ctx, 0)
	if err != nil {
		return err
	}
	for _, s := range slots {
		if !s.Current() || !s.LeavesWith(spec) {
			continue
		}
		if _, err := SetFleetSlotPhase(ctx, s, FleetSlotRetiring); err != nil {
			return err
		}
		if s.RunnerID == 0 {
			continue
		}
		r, err := actions_model.GetRunnerByID(ctx, s.RunnerID)
		if errors.Is(err, util.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if err := actions_model.SetRunnerDisabled(ctx, r, true); err != nil {
			return err
		}
	}
	return nil
}
