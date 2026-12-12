// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"gitea.dev/modules/json"
)

// InventoryEntry is one thing a host keeps for a person in a repo: a workspace, the person's mirror of the repo (Kind
// mirror), or a quarantined folder (Quarantine set, with the key and generation of the workspace it was). State is the
// record's, or where its bound save stands; refused is a mirror kept only to say why it wasn't made, and a quarantined
// folder has none but its save's.
type InventoryEntry struct {
	WorkspaceReport
	State      string   `json:"state,omitzero"`
	Operation  string   `json:"operation,omitzero"`
	Quarantine string   `json:"quarantine,omitzero"`
	Blocker    *Blocker `json:"blocker,omitzero"`
	// Clear is set only on a heartbeat's clears.
	Clear *ClearRequest `json:"clear,omitzero"`
}

// ClearRequest is the host's admin asking for an entry to be saved and then removed. Attempt rises each time the
// host needs a new save of it, such as after an export that failed: the server makes a new save only for an attempt
// higher than the last one's.
type ClearRequest struct {
	Attempt int64 `json:"attempt"`
}

// NeedsAdmin reports whether the host's admin has to act before this entry can be saved or go.
func (e InventoryEntry) NeedsAdmin() bool {
	return e.Blocker != nil || e.Quarantine != "" || e.Blocked
}

// InventoryIdentity names an entry across reports and answers: its key, its generation and its quarantine, nothing
// that changes while it lasts.
type InventoryIdentity struct {
	Person     int64         `json:"person"`
	OSUser     string        `json:"os_user"`
	OSUID      int           `json:"os_uid"`
	Repo       int64         `json:"repo"`
	Kind       WorkspaceKind `json:"kind"`
	Task       int64         `json:"task"`
	Gen        int64         `json:"gen"`
	Quarantine string        `json:"quarantine,omitzero"`
}

// Key names an identity in a file or a table: the SHA-256 of its JSON, lowercase hex.
func (id InventoryIdentity) Key() string {
	b, _ := json.Marshal(id)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// EntryID is how the host's admin names an entry to `agent-runner clear`, as the host page shows it: the start of its
// key.
func (id InventoryIdentity) EntryID() string { return id.Key()[:EntryIDLength] }

// EntryIDLength is an entry ID's length; `agent-runner clear` takes a unique start of one, at least EntryIDMin long.
const (
	EntryIDLength = 12
	EntryIDMin    = 8
)

func (e InventoryEntry) Identity() InventoryIdentity {
	return InventoryIdentity{Person: e.Person, OSUser: e.OSUser, OSUID: e.OSUID, Repo: e.Repo, Kind: e.Kind, Task: e.Task, Gen: e.Gen, Quarantine: e.Quarantine}
}

var (
	inventoryStates = []string{
		"creating", "ready", "changing", "recovery_required", "removing", "refused",
		string(SavePhaseDraining), string(SavePhaseArtifactReady), string(SavePhaseEmptyPending), string(SavePhaseReceiptDurable), string(SavePhaseEmptyDurable),
	}
	blockerCodes = []BlockerCode{
		BlockerQuarantined, BlockerRecoveryRequired, BlockerTooMany, BlockerAccountCollision, BlockerUnattributed, BlockerSpoolFull,
		BlockerOversized, BlockerExportFailed, BlockerArtifactMissing, BlockerUploadFailed, BlockerAccountUnavailable,
	}
	quarantineID = regexp.MustCompile(`^[1-9][0-9]*-[0-9a-z-]+-[0-9]+$`)
)

// Valid reports whether the code is one this build knows.
func (c BlockerCode) Valid() bool { return slices.Contains(blockerCodes, c) }

// ValidateInventory checks a format-3 inventory before the server answers for any of it: at most MaxWorkspaces entries,
// each named once, with a known kind, state and blocker. Only an unattributed mirror has no person, and only it may
// have no UID (-1).
func ValidateInventory(entries []InventoryEntry) error {
	if len(entries) > MaxWorkspaces {
		return fmt.Errorf("at most %d inventory entries", MaxWorkspaces)
	}
	seen := map[InventoryIdentity]bool{}
	for _, e := range entries {
		mirror, project := e.Kind == WorkspaceMirror, e.Kind == WorkspaceProjectFolder
		unattributed := mirror && e.Person == 0 && e.Blocker != nil && e.Blocker.Code == BlockerUnattributed
		bad := e.Person < 0 || e.Person == 0 && !unattributed || e.Repo <= 0 || e.Gen <= 0 || !ValidOSUser(e.OSUser) ||
			e.OSUID < -1 || e.OSUID == -1 && !unattributed ||
			!mirror && !project && e.Kind != WorkspaceBuild && e.Kind != WorkspacePlan || (mirror || project) != (e.Task == 0) || e.Task < 0 ||
			e.Quarantine != "" && (mirror || len(e.Quarantine) > 255 || !quarantineID.MatchString(e.Quarantine) || !strings.HasPrefix(e.Quarantine, strconv.FormatInt(e.Repo, 10)+"-")) ||
			e.State == "" && e.Quarantine == "" || e.State != "" && !slices.Contains(inventoryStates, e.State) ||
			len(e.Operation) > 64 ||
			e.Blocker != nil && (!e.Blocker.Code.Valid() || len(e.Blocker.Detail) > MaxBlockerDetail || !utf8.ValidString(e.Blocker.Detail))
		if bad {
			return fmt.Errorf("an invalid inventory entry: %+v", e.Identity())
		}
		if seen[e.Identity()] {
			return fmt.Errorf("the inventory entry %+v twice", e.Identity())
		}
		seen[e.Identity()] = true
	}
	return nil
}
