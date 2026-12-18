// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
)

// lockUnit locks a task folder with its added repos' folders, one unit: the scopes of its repo and theirs, and of
// more, in repo order, then the task folder's key. The children are read again once locked, and the locks taken over
// if their repos changed meanwhile. Paths that lock one scope never take a second, so none waits on another in turn.
func (u *UnixUser) lockUnit(k Key, more ...int64) (func(), []*AddedRecord, error) {
	repos := func(kids []*AddedRecord) []int64 {
		all := append([]int64{k.Repo}, more...)
		for _, kid := range kids {
			all = append(all, kid.Added)
		}
		slices.Sort(all)
		return slices.Compact(all)
	}
	for {
		kids, err := u.records.childrenOf(k)
		if err != nil {
			return nil, nil, err
		}
		locked := repos(kids)
		unlocks := make([]func(), 0, len(locked)+1)
		for _, repo := range locked {
			unlocks = append(unlocks, u.lockOf(scope{OSUser: k.OSUser, Repo: repo}))
		}
		unlocks = append(unlocks, u.lockOf(k))
		release := func() {
			for _, unlock := range slices.Backward(unlocks) {
				unlock()
			}
		}
		again, err := u.records.childrenOf(k)
		if err != nil {
			release()
			return nil, nil, err
		}
		if slices.Equal(repos(again), locked) {
			return release, again, nil
		}
		release()
	}
}

// addedCall runs the launcher's added operation as the OS user and UID the record names.
func (u *UnixUser) addedCall(ctx context.Context, rec *Record, req *AddedRequest) (*AddedResponse, error) {
	if account, err := lookupUser(rec.OSUser); err != nil || account.Uid != strconv.Itoa(rec.UID) {
		return nil, fmt.Errorf("the OS user %s with uid %d is gone or another account's", rec.OSUser, rec.UID)
	}
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	out, err := run(u.historical(ctx, rec.OSUser, rec.UID, "added"), b)
	if err != nil {
		return nil, err
	}
	var resp AddedResponse
	return &resp, json.Unmarshal(out, &resp)
}

// keepFailed is a child whose work can't be kept, so it stays, and its task folder with it, for the host's admin.
type keepFailed struct {
	folder, why string
}

func (e *keepFailed) Error() string {
	return fmt.Sprintf("the added repo's folder %s can't be kept: %s", e.folder, e.why)
}

// evacuate keeps a child's unsaved work in its repo's mirror, noted on its task folder's record rec when there is one,
// then removes it and forgets it, each step recorded first, so a restart picks up where it stopped. A planning copy's
// child holds no work, and one still being made none of the person's: neither is kept. Call it with the unit locked.
func (u *UnixUser) evacuate(ctx context.Context, kid *AddedRecord, rec *Record) error {
	keep := kid.Kind == agent.WorkspaceBuild && kid.State != StateCreating
	if kid.State != StateKeeping {
		kid.State, kid.KeptDone = StateKeeping, !keep
		if err := u.records.saveAdded(kid); err != nil {
			return err
		}
	}
	req := AddedRequest{Repo: kid.Repo, Kind: kid.Kind, Task: kid.Task, Added: kid.Added, Folder: kid.Folder, Gen: kid.Gen}
	if !kid.KeptDone {
		req.Op = "keep"
		resp, err := u.addedCall(ctx, &kid.Record, &req)
		if err != nil {
			return err
		}
		if resp.Failed != "" {
			return &keepFailed{folder: kid.Folder, why: resp.Failed}
		}
		kid.Kept, kid.KeptDone = resp.Kept, true
		if err := u.records.saveAdded(kid); err != nil {
			return err
		}
	}
	if w := (runner.KeptWork{Repo: kid.Added, Folder: kid.Folder, Ref: kid.Kept}); rec != nil && kid.Kept != "" && !slices.Contains(rec.KeptAdded, w) {
		rec.KeptAdded = append(rec.KeptAdded, w)
		if err := u.records.save(rec); err != nil {
			return err
		}
	}
	req.Op = "remove"
	if _, err := u.addedCall(ctx, &kid.Record, &req); err != nil {
		return err
	}
	return u.records.dropAdded(kid)
}

// evacuateAll evacuates the children that go, all of them when goes is nil. One whose work can't be kept holds its
// task folder for the host's admin, recovery_required with a blocker naming it, when rec is the folder's record.
func (u *UnixUser) evacuateAll(ctx context.Context, rec *Record, kids []*AddedRecord, goes func(*AddedRecord) bool) error {
	for _, kid := range kids {
		if goes != nil && !goes(kid) {
			continue
		}
		err := u.evacuate(ctx, kid, rec)
		if failed, ok := errors.AsType[*keepFailed](err); ok {
			if rec != nil {
				rec.State = StateRecoveryRequired
				setBlocker(&rec.Blocker, agent.BlockerRecoveryRequired, failed.Error())
				if err := u.records.save(rec); err != nil {
					return err
				}
			}
			return &runner.BlockedError{Code: agent.BlockerRecoveryRequired, Detail: failed.Error()}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// evacuateUnit evacuates every child of a task folder before it goes, under the unit's lock.
func (u *UnixUser) evacuateUnit(ctx context.Context, k Key) error {
	unlock, kids, err := u.lockUnit(k)
	if err != nil {
		return err
	}
	defer unlock()
	if len(kids) == 0 {
		return nil
	}
	rec, has, err := u.records.load(k)
	if err != nil {
		return err
	}
	if !has {
		rec = nil
	}
	return u.evacuateAll(ctx, rec, kids, nil)
}

// validAddedRepos checks a lease's added repos: each another repo than the task's, once, at a valid folder.
func validAddedRepos(home int64, repos []agent.LeaseAddedRepo) error {
	seen := map[string]bool{}
	for i := range repos {
		r := &repos[i]
		if !r.Valid() || r.ID == home || seen[strconv.FormatInt(r.ID, 10)] || seen[r.Folder] {
			return fmt.Errorf("the lease's added repo %d at %q isn't one the host can make", r.ID, r.Folder)
		}
		seen[strconv.FormatInt(r.ID, 10)], seen[r.Folder] = true, true
	}
	return nil
}

// prepareChildren makes a task folder's added repos' folders ready for the lease, its own folder ready already: the
// children the lease no longer names go, their work kept; the task folder is checked to be the host's to use; then each
// added repo's folder is made or brought to its base, as its task folder is. Call it with the unit locked.
func (u *UnixUser) prepareChildren(ctx context.Context, lease *agent.Lease, rec *Record, osUser string, kids []*AddedRecord) ([]string, error) {
	want := map[int64]*agent.LeaseAddedRepo{}
	for i := range lease.Repos {
		want[lease.Repos[i].ID] = &lease.Repos[i]
	}
	if err := u.evacuateAll(ctx, rec, kids, func(kid *AddedRecord) bool {
		r := want[kid.Added]
		return r == nil || r.Folder != kid.Folder || kid.State == StateKeeping
	}); err != nil {
		return nil, err
	}
	kids = slices.DeleteFunc(kids, func(kid *AddedRecord) bool {
		r := want[kid.Added]
		return r == nil || r.Folder != kid.Folder || kid.State == StateKeeping
	})
	if len(lease.Repos) == 0 {
		return nil, nil
	}
	known := make([]string, 0, len(kids))
	for _, kid := range kids {
		known = append(known, kid.Folder)
	}
	resp, err := u.addedCall(ctx, rec, &AddedRequest{Op: "root", Repo: rec.Repo, Kind: rec.Kind, Task: rec.Task, Known: known})
	if err != nil {
		return nil, err
	}
	if resp.Taken != "" {
		return nil, &runner.RefusedError{Reason: agent.FailAddedFolderTaken, Detail: resp.Taken}
	}
	repos := slices.Clone(lease.Repos)
	slices.SortFunc(repos, func(a, b agent.LeaseAddedRepo) int { return cmp.Compare(a.ID, b.ID) })
	folders := make([]string, 0, len(repos))
	for i := range repos {
		r := &repos[i]
		var kid *AddedRecord
		if j := slices.IndexFunc(kids, func(k *AddedRecord) bool { return k.Added == r.ID }); j >= 0 {
			kid = kids[j]
		}
		if err := u.prepareChild(ctx, lease, rec, osUser, r, kid); err != nil {
			return nil, err
		}
		folders = append(folders, r.Folder)
	}
	return folders, nil
}

// prepareChild makes one added repo's folder ready, as Prepare does a task folder: inspect, then apply what it
// decided once the record says so. A folder that fails validation, or that no record knows, is kept and removed first.
func (u *UnixUser) prepareChild(ctx context.Context, lease *agent.Lease, rec *Record, osUser string, r *agent.LeaseAddedRepo, kid *AddedRecord) error {
	mirror, err := u.claimMirror(Key{Person: rec.Person, OSUser: rec.OSUser, UID: rec.UID, Repo: r.ID}, 0) // the home task's number is no history of this repo's
	if err != nil {
		return err
	}
	req := PrepareRequest{
		CloneURL: r.CloneURL, Repo: rec.Repo, Task: rec.Task, Kind: rec.Kind, Branch: r.Branch, BaseSHA: r.BaseSHA,
		Token: lease.ReadToken, Added: &AddedTarget{Repo: r.ID, Folder: r.Folder},
	}
	for range 2 {
		if kid != nil && kid.State == StateRecoveryRequired {
			return u.blockParent(rec, kid.Folder+" needs the host's admin")
		}
		if kid != nil {
			req.Record = &kid.Record
		} else {
			req.Record = nil
		}
		resp, err := u.prepareCall(ctx, osUser, lease.CredentialOwner, &req)
		if err != nil {
			return err
		}
		switch resp.Action {
		case ActionSetAside:
			if kid == nil {
				gen, err := u.records.nextGen()
				if err != nil {
					return err
				}
				kid = &AddedRecord{Record: Record{Key: rec.Key, Gen: gen}, Added: r.ID, Folder: r.Folder}
			}
			kid.State = StateRecoveryRequired // not creating: what is in it is kept
			if err := u.evacuateAll(ctx, rec, []*AddedRecord{kid}, nil); err != nil {
				return err
			}
			kid = nil
			continue
		case ActionBlocked:
			kid.State = StateRecoveryRequired
			if err := u.records.saveAdded(kid); err != nil {
				return err
			}
			return u.blockParent(rec, kid.Folder+" was left mid-change")
		case ActionCreate, ActionChange, ActionFinish:
			switch resp.Action {
			case ActionCreate:
				gen, err := u.records.nextGen()
				if err != nil {
					return err
				}
				kid = &AddedRecord{Record: Record{Key: rec.Key, Gen: gen, State: StateCreating, Target: resp.Target}, Added: r.ID, Folder: r.Folder}
			case ActionChange:
				kid.State, kid.Start, kid.Target = StateChanging, resp.Current, resp.Target
			}
			if err := u.records.saveAdded(kid); err != nil {
				return err
			}
			apply := req
			apply.Apply, apply.Finish, apply.Record = true, resp.Action == ActionFinish, &kid.Record
			if resp, err = u.prepareCall(ctx, osUser, lease.CredentialOwner, &apply); err != nil {
				return err
			}
			kid.Rewound = resp.Rewound
		case ActionKeep:
			kid.Rewound = resp.Rewound
		default:
			return fmt.Errorf("the launcher's prepare of an added repo's folder answered %q", resp.Action)
		}
		kid.State, kid.Start, kid.Target, kid.LastBase = StateReady, nil, nil, r.BaseSHA
		if mirror.State != StateReady {
			mirror.State = StateReady
			if err := u.records.saveMirror(mirror); err != nil {
				return err
			}
		}
		return u.records.saveAdded(kid)
	}
	return errors.New("an added repo's folder was set aside, and is there again")
}

// blockParent holds a task folder for the host's admin, its blocker saying which added repo's folder holds it.
func (u *UnixUser) blockParent(rec *Record, detail string) error {
	rec.State = StateRecoveryRequired
	setBlocker(&rec.Blocker, agent.BlockerRecoveryRequired, detail)
	return cmp.Or(u.records.save(rec), error(&runner.BlockedError{Code: agent.BlockerRecoveryRequired, Detail: detail}))
}

// reconcileAdded settles children a restart cut short, before their task folders are reconciled: one being kept or
// made, or one whose task folder has no record, goes, its work kept; one changing is settled by its next prepare.
func (u *UnixUser) reconcileAdded(ctx context.Context) error {
	all, err := u.records.listAdded()
	if err != nil {
		return err
	}
	var errs []error
	for _, kid := range all {
		unlock, kids, err := u.lockUnit(kid.Key)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		rec, has, err := u.records.load(kid.Key)
		if err == nil {
			if !has {
				rec = nil
			}
			err = u.evacuateAll(ctx, rec, kids, func(k *AddedRecord) bool {
				return k.Added == kid.Added && (!has || k.State == StateKeeping || k.State == StateCreating)
			})
		}
		unlock()
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
