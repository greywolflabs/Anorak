// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
)

// A repo the agent adds in its turn (docs/anorak/agents.md, "Adding a repo by the agent") joins the running workspace:
// its folder is made inside the task folder, and the push token goes there.

var errFolderChanged = errors.New("the task's folder changed since the turn began")

// AddRepo makes the folder of a repo the agent added in its turn, inside the running task folder, and sends the push
// token there. The task folder's other children, which may hold the turn's commits, are left as they are. A stale child
// of the same repo is kept and removed first; one whose work can't be kept stays, and the call fails.
func (w *workspace) AddRepo(ctx context.Context, r agent.LeaseAddedRepo) error {
	if w.readOnly || w.node || w.key.Kind != agent.WorkspaceBuild {
		return errors.New("only a build turn's task folder takes an added repo")
	}
	if !r.Valid() || r.ID == w.key.Repo {
		return fmt.Errorf("the added repo %d at %q isn't one the host can make", r.ID, r.Folder)
	}
	u := w.u
	unlock, kids, err := u.lockUnit(w.key, r.ID)
	if err != nil {
		return err
	}
	defer unlock()
	rec, has, err := u.records.load(w.key)
	if err != nil {
		return err
	}
	if !has || rec.Gen != w.gen || rec.State != StateReady || rec.Save != nil {
		return errFolderChanged
	}
	var kid *AddedRecord
	for _, k := range kids {
		switch {
		case k.Added == r.ID:
			kid = k
		case k.Folder == r.Folder:
			return fmt.Errorf("%s is another repo's folder", r.Folder)
		}
	}
	if kid != nil && kid.State == StateRecoveryRequired {
		return fmt.Errorf("%s needs the host's admin", kid.Folder)
	}
	if kid != nil && (kid.Folder != r.Folder || kid.State == StateKeeping) {
		if err := u.evacuate(ctx, kid, rec); err != nil { // never removed without its work kept
			return err
		}
		kids = slices.DeleteFunc(kids, func(k *AddedRecord) bool { return k == kid })
		kid = nil
	}
	known := make([]string, 0, len(kids))
	for _, k := range kids {
		known = append(known, k.Folder)
	}
	resp, err := u.addedCall(ctx, rec, &AddedRequest{Op: "root", Repo: rec.Repo, Kind: rec.Kind, Task: rec.Task, Known: known})
	if err != nil {
		return err
	}
	if resp.Taken != "" {
		return &runner.RefusedError{Reason: agent.FailAddedFolderTaken, Detail: resp.Taken}
	}
	if err := u.prepareChild(ctx, &agent.Lease{CredentialOwner: w.person, ReadToken: w.readToken}, rec, w.osUser, &r, kid); err != nil {
		return err
	}
	name := r.Owner + "/" + r.Name
	w.mu.Lock()
	if !slices.Contains(w.added, r.Folder) {
		w.added = append(slices.Clone(w.added), r.Folder)
	}
	w.mu.Unlock()
	return w.AddPushRepo(ctx, name)
}

// AddPushRepo sends the push token to fullName too from now on: a pipeline repository linked while the turn runs.
func (w *workspace) AddPushRepo(ctx context.Context, fullName string) error {
	return w.editPushRepos(ctx, func(repos []string) []string {
		if slices.Contains(repos, fullName) {
			return repos
		}
		return append(repos, fullName)
	})
}

// DropPushRepo stops sending the push token to fullName, a repo that left the task; its folder stays until the next
// turn's workspace keeps its work and removes it.
func (w *workspace) DropPushRepo(ctx context.Context, fullName string) error {
	return w.editPushRepos(ctx, func(repos []string) []string {
		return slices.DeleteFunc(repos, func(n string) bool { return n == fullName })
	})
}
