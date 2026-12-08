// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"errors"
	"fmt"
)

// A retiring host sends its whole inventory for its retirement to RunnerAPIPrefix + "/retirement", a page at a time
// as it learns of its records, and says each one is gone at RunnerAPIPrefix + "/retirement/removed". The empty page
// with Complete comes last, once a final look finds nothing new and every record is gone, and the server deletes the
// host once every record it registered is resolved.

// ExtensionRetirementInventory is a host that sends its retirement inventory.
const ExtensionRetirementInventory = ExtensionCapabilityPrefix + "retirement-inventory"

// RetirementPage is one page of a retiring host's inventory. Pages count from 0 without gaps; one is never changed once
// sent. The last is empty, with Complete.
type RetirementPage struct {
	Retirement string           `json:"retirement"`
	Page       int              `json:"page"`
	Records    []InventoryEntry `json:"records"`
	Complete   bool             `json:"complete,omitzero"`
}

// RemovalBasis is why a retiring host's record may count as gone.
type RemovalBasis string

const (
	BasisSaved           RemovalBasis = "saved"            // removed on the server's word naming its save's receipt
	BasisRepoDeleted     RemovalBasis = "repo_deleted"     // removed for its deleted repo, without a save
	BasisConfirmedAbsent RemovalBasis = "confirmed_absent" // found gone on disk, with no save of it under way
)

// RetirementRemoval is a retiring host's word that a record is gone for good, nothing of it running any more.
type RetirementRemoval struct {
	Subject      InventoryIdentity `json:"subject"`
	Basis        RemovalBasis      `json:"basis"`
	Disposition  *SaveReceipt      `json:"disposition,omitzero"`
	ProgramsGone bool              `json:"programs_gone"`
	RelaysGone   bool              `json:"relays_gone"`
}

// RetirementRemovals is a batch of RetirementRemoval, taken whole or not at all.
type RetirementRemovals struct {
	Retirement string              `json:"retirement"`
	Removals   []RetirementRemoval `json:"removals"`
}

// RetirementProgress answers both calls: where the retirement stands, and for removals, the subjects taken.
type RetirementProgress struct {
	Retirement string              `json:"retirement"`
	NextPage   int                 `json:"next_page"`
	Complete   bool                `json:"complete"`
	Records    int                 `json:"records"`
	Resolved   int                 `json:"resolved"`
	Finalized  bool                `json:"finalized"`
	Accepted   []InventoryIdentity `json:"accepted,omitzero"`
}

// Validate checks a page's shape: a data page holds 1 to MaxWorkspaces valid records within MaxInventoryBytes, each
// once; the last page holds none.
func (p *RetirementPage) Validate() error {
	switch {
	case !ValidID(p.Retirement) || p.Page < 0:
		return errors.New("a retirement page needs its retirement and a page number")
	case p.Complete && len(p.Records) > 0:
		return errors.New("the last page holds no records")
	case !p.Complete && len(p.Records) == 0:
		return errors.New("a page holds at least one record")
	case InventorySize(p.Records) > MaxInventoryBytes:
		return fmt.Errorf("a page over %d bytes", MaxInventoryBytes)
	}
	return ValidateInventory(p.Records)
}

// Validate checks a batch's shape: 1 to MaxWorkspaces removals, each once, with a known basis, a receipt only for a
// saved one, and its programs and relays gone.
func (r *RetirementRemovals) Validate() error {
	if !ValidID(r.Retirement) || len(r.Removals) == 0 || len(r.Removals) > MaxWorkspaces {
		return fmt.Errorf("a batch names its retirement and 1 to %d removals", MaxWorkspaces)
	}
	seen := map[InventoryIdentity]bool{}
	for _, rm := range r.Removals {
		saved := rm.Basis == BasisSaved
		if !saved && rm.Basis != BasisRepoDeleted && rm.Basis != BasisConfirmedAbsent || saved != (rm.Disposition != nil) || seen[rm.Subject] {
			return fmt.Errorf("an invalid removal of %+v", rm.Subject)
		}
		if !rm.ProgramsGone || !rm.RelaysGone {
			return fmt.Errorf("%+v is gone only once nothing of it runs", rm.Subject)
		}
		seen[rm.Subject] = true
	}
	return nil
}
