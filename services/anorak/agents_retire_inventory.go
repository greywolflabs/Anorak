// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"reflect"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

var (
	errRetirementConflict   = agentErr(http.StatusConflict, "retirement_conflict", "the host isn't retiring under that retirement, or the page or removal conflicts with one it sent")
	errRetirementUnresolved = agentErr(http.StatusConflict, "retirement_unresolved", "the record can't count as gone: its save isn't done, or its removal isn't what the server knows")
)

func retirementKey(id agent.InventoryIdentity) string { return id.Key() }

// retirementSubjectKey is the key of what a record would be saved as: its identity without its quarantine.
func retirementSubjectKey(id agent.InventoryIdentity) string {
	id.Quarantine = ""
	return retirementKey(id)
}

func pageDigest(p *agent.RetirementPage) string {
	b, _ := json.Marshal(struct {
		Records  []agent.InventoryEntry
		Complete bool
	}{p.Records, p.Complete})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// lockedRetirement is the host's retirement under that ID, its fence written first so changes to it go one at a time.
func lockedRetirement(ctx context.Context, hostID int64, retirementID string) (*anorak_model.AgentHostRetirement, error) {
	host, has, err := db.GetByID[anorak_model.AgentRunner](ctx, hostID)
	if err != nil {
		return nil, err
	}
	if !has || host.Active() || host.RetirementID != retirementID {
		return nil, errRetirementConflict
	}
	if n, err := db.GetEngine(ctx).Where("host_id = ? AND retirement_id = ?", hostID, retirementID).Incr("fence").Update(new(anorak_model.AgentHostRetirement)); err != nil || n == 0 {
		if err == nil {
			err = errRetirementConflict
		}
		return nil, err
	}
	r, _, err := db.Get[anorak_model.AgentHostRetirement](ctx, builder.Eq{"host_id": hostID})
	return r, err
}

// RetireAgentHostProgress retires the host, as removing it does, and answers where its retirement stands.
func RetireAgentHostProgress(ctx context.Context, host *anorak_model.AgentRunner) (*agent.RetirementProgress, error) {
	id, err := RetireAgentHost(ctx, host)
	if err != nil {
		return nil, err
	}
	r, has, err := db.Get[anorak_model.AgentHostRetirement](ctx, builder.Eq{"host_id": host.ID, "retirement_id": id})
	if err != nil {
		return nil, err
	}
	if !has { // finished meanwhile
		return &agent.RetirementProgress{Retirement: id, Complete: true, Finalized: true}, nil
	}
	return progressOf(r), nil
}

func progressOf(r *anorak_model.AgentHostRetirement) *agent.RetirementProgress {
	return &agent.RetirementProgress{Retirement: r.RetirementID, NextPage: r.NextPage, Complete: r.Complete, Records: r.Records, Resolved: r.Resolved}
}

// ReceiveRetirementPage takes a page of a retiring host's inventory, which registers each record it names as one the
// host must account for: nothing more, no save and no removal. Pages come in order; one sent again with the same
// content is taken again, any other change is refused. The empty last page completes the inventory, and the host goes
// once every record is resolved.
func ReceiveRetirementPage(ctx context.Context, host *anorak_model.AgentRunner, page *agent.RetirementPage) (*agent.RetirementProgress, error) {
	if err := page.Validate(); err != nil {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%v", err)
	}
	return withRetirement(ctx, host, page.Retirement, func(ctx context.Context, r *anorak_model.AgentHostRetirement) error {
		digest := pageDigest(page)
		if page.Page < r.NextPage {
			sent, has, err := db.Get[anorak_model.AgentHostRetirementPage](ctx, builder.Eq{"retirement_id": r.RetirementID, "page": page.Page})
			if err != nil || !has || sent.Digest != digest {
				return cmpErr(err, errRetirementConflict)
			}
			return nil
		}
		if page.Page > r.NextPage || r.Complete {
			return errRetirementConflict
		}
		for _, e := range page.Records {
			key := retirementKey(e.Identity())
			if has, err := db.Exist[anorak_model.AgentHostRetirementRecord](ctx, builder.Eq{"retirement_id": r.RetirementID, "identity_key": key}); err != nil || has {
				return cmpErr(err, errRetirementConflict) // each record once in the whole inventory
			}
			record := &anorak_model.AgentHostRetirementRecord{RetirementID: r.RetirementID, IdentityKey: key, SubjectKey: retirementSubjectKey(e.Identity()), Page: page.Page, Entry: &e}
			if err := db.Insert(ctx, record); err != nil {
				return err
			}
		}
		if err := db.Insert(ctx, &anorak_model.AgentHostRetirementPage{RetirementID: r.RetirementID, Page: page.Page, Digest: digest, Terminal: page.Complete}); err != nil {
			return err
		}
		r.NextPage++
		r.Records += len(page.Records)
		r.Complete = page.Complete
		_, err := db.GetEngine(ctx).ID(r.ID).Cols("next_page", "records", "complete").Update(r)
		return err
	})
}

// AcknowledgeRetirementRemovals takes a retiring host's word that records it registered are gone, the whole batch or
// none of it. A saved record counts only with the receipt of its save that the server holds, a deleted repo's only
// once the server knows the repo deleted, and one found gone on disk only when no save of it is under way: work being
// saved is never given up because its folder went. The same word again is taken again; a different one is refused.
func AcknowledgeRetirementRemovals(ctx context.Context, host *anorak_model.AgentRunner, batch *agent.RetirementRemovals) (*agent.RetirementProgress, error) {
	if err := batch.Validate(); err != nil {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%v", err)
	}
	var accepted []agent.InventoryIdentity
	progress, err := withRetirement(ctx, host, batch.Retirement, func(ctx context.Context, r *anorak_model.AgentHostRetirement) error {
		for i := range batch.Removals {
			rm := &batch.Removals[i]
			rec, has, err := db.Get[anorak_model.AgentHostRetirementRecord](ctx, builder.Eq{"retirement_id": r.RetirementID, "identity_key": retirementKey(rm.Subject)})
			if err != nil || !has {
				return cmpErr(err, errRetirementConflict)
			}
			if rec.ResolvedUnix != 0 {
				if !reflect.DeepEqual(rec.Removal, rm) {
					return errRetirementConflict
				}
			} else {
				if err := checkRemovalBasis(ctx, host.ID, rm); err != nil {
					return err
				}
				rec.Removal, rec.ResolvedUnix = rm, timeutil.TimeStampNow()
				if _, err := db.GetEngine(ctx).ID(rec.ID).Cols("removal", "resolved_unix").Update(rec); err != nil {
					return err
				}
				r.Resolved++
			}
			accepted = append(accepted, rm.Subject)
		}
		_, err := db.GetEngine(ctx).ID(r.ID).Cols("resolved").Update(r)
		return err
	})
	if progress != nil {
		progress.Accepted = accepted
	}
	return progress, err
}

func checkRemovalBasis(ctx context.Context, hostID int64, rm *agent.RetirementRemoval) error {
	s := rm.Subject
	subject := agent.WorkspaceReport{Person: s.Person, OSUser: s.OSUser, OSUID: s.OSUID, Repo: s.Repo, Kind: s.Kind, Task: s.Task, Gen: s.Gen}
	// a quarantined folder's save, which only a clear makes, has its quarantine in its key
	key := anorak_model.AgentSaveEntryKey(hostID, agent.InventoryEntry{WorkspaceReport: subject, Quarantine: s.Quarantine})
	save, saved, err := anorak_model.GetAgentSaveBySubject(ctx, key)
	if err != nil {
		return err
	}
	switch rm.Basis {
	case agent.BasisSaved:
		if !saved {
			return errRetirementUnresolved
		}
		d := rm.Disposition
		switch save.State {
		case anorak_model.SaveComplete:
			if *d != *agentSaveReceipt(save) {
				return errRetirementUnresolved
			}
		case anorak_model.SaveEmpty:
			if *d != (agent.SaveReceipt{Operation: save.Operation, Empty: true}) {
				return errRetirementUnresolved
			}
		default:
			return errRetirementUnresolved
		}
	case agent.BasisRepoDeleted:
		gone := false
		if s.Person > 0 {
			evidence, has, err := anorak_model.GetAgentHostWorkspace(ctx, hostID, s.Repo, s.Person)
			if err != nil {
				return err
			}
			gone = has && evidence.RepoDeleted
		}
		if !gone {
			_, err := repo_model.GetRepositoryByID(ctx, s.Repo)
			if err != nil && !repo_model.IsErrRepoNotExist(err) {
				return err
			}
			gone = err != nil
		}
		if !gone {
			return errRetirementUnresolved
		}
	case agent.BasisConfirmedAbsent:
		// the evidence rows every save's creation fences first: a creation racing this waits for it, and then refuses
		// the record resolved here
		if _, err := anorak_model.FenceAgentSave(ctx, hostID, s.Repo, s.Person); err != nil {
			return err
		}
		// a quarantine holds the work of its workspace's save too, until a clear's save of its own supersedes that
		for _, k := range slices.Compact([]string{key, anorak_model.AgentSaveSubjectKey(hostID, subject)}) {
			if save, saved, err = anorak_model.GetAgentSaveBySubject(ctx, k); err != nil {
				return err
			}
			if saved && save.State == anorak_model.SavePending {
				return errRetirementUnresolved // its work was being saved: only forgetting the host gives it up
			}
		}
	}
	return nil
}

// withRetirement runs change on the host's retirement under the host's lock, in a transaction, and then deletes the
// host if the retirement is complete and every record resolved.
func withRetirement(ctx context.Context, host *anorak_model.AgentRunner, retirementID string, change func(ctx context.Context, r *anorak_model.AgentHostRetirement) error) (*agent.RetirementProgress, error) {
	var progress *agent.RetirementProgress
	err := globallock.LockAndDo(ctx, runnerLockKey(host.ID), func(ctx context.Context) error {
		if err := db.WithTx(ctx, func(ctx context.Context) error {
			r, err := lockedRetirement(ctx, host.ID, retirementID)
			if err != nil {
				return err
			}
			if err := change(ctx, r); err != nil {
				return err
			}
			progress = progressOf(r)
			return nil
		}); err != nil {
			return err
		}
		if !progress.Complete || progress.Resolved < progress.Records {
			return nil
		}
		finalized, err := finalizeRetirement(ctx, host.ID)
		progress.Finalized = finalized
		return err
	})
	return progress, err
}

// finalizeRetirement deletes a retiring host whose inventory is complete and resolved, once no lease of it is left,
// with its people, connections, evidence and retirement. Its saves, attempts and their events stay.
func finalizeRetirement(ctx context.Context, hostID int64) (bool, error) {
	leased, err := db.Exist[anorak_model.AgentLease](ctx, builder.Eq{"runner_id": hostID}.And(builder.In("state", anorak_model.LeaseActive, anorak_model.LeaseExpiring)))
	if err != nil || leased {
		return false, err
	}
	if err := anorak_model.DeleteAgentHosts(ctx, builder.Eq{"id": hostID}); err != nil {
		return false, err
	}
	KickPeople() // a person's host leaves its container behind
	return true, nil
}

func cmpErr(err, otherwise error) error {
	if err != nil {
		return err
	}
	return otherwise
}
