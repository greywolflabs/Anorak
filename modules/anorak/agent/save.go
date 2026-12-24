// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

// A host uploads a save to RunnerAPIPrefix + "/saves/{operation}" with its credentials and the operation's token in
// SaveTokenHeader. The bundle's SHA-256 and size are in SaveChecksumHeader and SaveSizeHeader, and the body is
// multipart/form-data: the manifest JSON in part SavePartManifest, then the bundle in part SavePartBundle.
const (
	SaveTokenHeader    = "X-Anorak-Save-Token"
	SaveChecksumHeader = "X-Anorak-Save-Checksum"
	SaveSizeHeader     = "X-Anorak-Save-Size"
	SavePartManifest   = "manifest"
	SavePartBundle     = "bundle"
	// SavePartMetadata is the first part of a fetched save, see SavedWorkMetadata.
	SavePartMetadata = "metadata"
	// MaxSaveManifestBytes bounds a manifest, which lists a mirror's refs.
	MaxSaveManifestBytes = 1024 * 1024
	// MaxSaveRefs and MaxSaveTasks bound what a manifest lists.
	MaxSaveRefs  = 4096
	MaxSaveTasks = 4096
	// MaxClearedSaveRefs, MaxClearedSaveTasks and MaxClearedManifestBytes bound a save the host's admin asked for by
	// clearing what was blocked, such as a mirror used by more tasks than other saves name.
	MaxClearedSaveRefs      = 65536
	MaxClearedSaveTasks     = 65536
	MaxClearedManifestBytes = 16 * 1024 * 1024
)

// SaveBounds are how many refs and tasks a save of a reason may name.
func SaveBounds(reason SaveReason) (refs, tasks int) {
	if reason == SaveCleared {
		return MaxClearedSaveRefs, MaxClearedSaveTasks
	}
	return MaxSaveRefs, MaxSaveTasks
}

var operationRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]{0,63}$`)

// ValidOperation checks a save's operation, which names a directory in the host's spool: one safe path component.
// The server's are UUIDv7.
func ValidOperation(op string) bool { return operationRe.MatchString(op) }

// SaveReason is why a workspace's work is saved on the server.
type SaveReason string

const (
	SaveRemoved     SaveReason = "removed"     // the person lost Code write on the repo, or the host no longer maps them
	SaveMoved       SaveReason = "moved"       // the repo moved to another host
	SaveTransferred SaveReason = "transferred" // a transfer left this host not serving the repo
	SaveRemapped    SaveReason = "remapped"    // the record's OS user is no longer the person's mapping
	SaveRetired     SaveReason = "retired"     // the host is retiring
	SaveCleared     SaveReason = "cleared"     // the host's admin cleared what was blocked, saving it first
)

func (r SaveReason) Valid() bool {
	return slices.Contains([]SaveReason{SaveRemoved, SaveMoved, SaveTransferred, SaveRemapped, SaveRetired, SaveCleared}, r)
}

// SavePhase is where a bound save stands, which the host reports as its inventory entry's state. It is kept apart
// from the record's state, which a save never rewrites, so an interrupted change keeps what it needs to be settled.
type SavePhase string

const (
	// SavePhaseDraining is a bound save waiting for the folder's programs, and for a mirror its workspaces, to be gone,
	// and then for its export.
	SavePhaseDraining SavePhase = "draining"
	// SavePhaseArtifactReady is a save whose bundle is published in the spool, synced, with its manifest on the record:
	// a retry uploads exactly it, never a new snapshot.
	SavePhaseArtifactReady SavePhase = "artifact_ready"
	// SavePhaseEmptyPending is a save whose export found nothing to save, to be resolved empty on the server.
	SavePhaseEmptyPending SavePhase = "empty_pending"
	// SavePhaseReceiptDurable is an uploaded save whose receipt the record keeps; it waits for the server's word to
	// remove what it saved, its bundle kept meanwhile.
	SavePhaseReceiptDurable SavePhase = "receipt_durable"
	// SavePhaseEmptyDurable is a save the server resolved empty, which waits the same way.
	SavePhaseEmptyDurable SavePhase = "empty_durable"
)

// BlockerCode is why a host's workspace, mirror or quarantine needs its admin before its work can be saved or it can
// go. It is kept apart from where the record stands.
type BlockerCode string

const (
	BlockerQuarantined      BlockerCode = "quarantined"       // a damaged folder the admin inspects and removes
	BlockerRecoveryRequired BlockerCode = "recovery_required" // a folder the host can't safely recover
	BlockerTooMany          BlockerCode = "too_many"          // used by more tasks, or holding more refs, than a save names
	BlockerAccountCollision BlockerCode = "account_collision" // the OS user's folders for the repo belong to someone else
	BlockerUnattributed     BlockerCode = "unattributed"      // a mirror whose records don't agree on whose it is
	BlockerSpoolFull        BlockerCode = "spool_full"        // no room in the host's spool for another export, retried
	BlockerOversized        BlockerCode = "oversized"         // larger than the server takes, as a bundle or an object
	BlockerExportFailed     BlockerCode = "export_failed"     // the export wrote a bundle that doesn't match its manifest
	BlockerArtifactMissing  BlockerCode = "artifact_missing"  // a published bundle is gone or changed: never exported again
	// BlockerUploadFailed is an upload or task list the server refused for good; its detail is the server's answer.
	BlockerUploadFailed       BlockerCode = "upload_failed"
	BlockerAccountUnavailable BlockerCode = "account_unavailable" // the OS user the record names is gone or another's, retried
)

// MaxBlockerDetail bounds a blocker's detail, in bytes.
const MaxBlockerDetail = 256

// SaveLimits are the server's limits on a saved bundle, which the host checks before it uploads anything.
type SaveLimits struct {
	MaxSize       int64 `json:"max_size"`
	MaxObjectSize int64 `json:"max_object_size"`
}

// Blocker is a blocker and when it began.
type Blocker struct {
	Code   BlockerCode `json:"code"`
	Detail string      `json:"detail,omitempty"`
	Since  int64       `json:"since"` // unix seconds
}

// ValidSaveSubject checks a workspace or mirror the server is asked to save: a mirror and a project folder have no
// task, a task's folders have one.
func ValidSaveSubject(r WorkspaceReport) bool {
	noTask := r.Kind == WorkspaceProjectFolder || r.Kind == WorkspaceMirror
	return r.Person > 0 && r.Repo > 0 && r.Gen > 0 && ValidOSUser(r.OSUser) && r.OSUID >= 0 &&
		(noTask || r.Kind == WorkspaceBuild || r.Kind == WorkspacePlan) && noTask == (r.Task == 0) && r.Task >= 0
}

// ValidClearedSubject checks a workspace, mirror or quarantined folder its host's admin cleared: as ValidSaveSubject,
// except that a mirror whose records don't agree on whose it is has no person, and maybe no UID (-1).
func ValidClearedSubject(r WorkspaceReport) bool {
	if r.Person == 0 && r.Kind == WorkspaceMirror && r.OSUID >= -1 {
		r.Person, r.OSUID = 1, max(r.OSUID, 0)
	}
	return ValidSaveSubject(r)
}

// SaveManifestVersion is the manifest format this build writes and reads.
const SaveManifestVersion = 1

// SnapshotRole is what one parent of a snapshot commit holds, in the order of its parents.
type SnapshotRole string

const (
	SnapshotHead      SnapshotRole = "head"      // the commit the folder was at
	SnapshotStaged    SnapshotRole = "staged"    // the index
	SnapshotUntracked SnapshotRole = "untracked" // untracked files git doesn't ignore
	// SnapshotFiles, first of a quarantined folder's roles, is a snapshot whose own tree holds every file of the folder
	// under files/ and its kept git metadata under admin/; the roles after it name its parents.
	SnapshotFiles SnapshotRole = "files"
)

// SaveManifest describes a saved bundle: what was saved and how to read it back.
type SaveManifest struct {
	Version int           `json:"version"`
	Kind    WorkspaceKind `json:"kind"`
	Head    string        `json:"head,omitzero"`   // the folder's HEAD commit when it was saved
	Branch  string        `json:"branch,omitzero"` // its branch, empty when detached or for a mirror
	// Snapshot is a folder's unsaved work, a commit of the working tree whose parents hold what Roles name.
	Snapshot *SaveSnapshot `json:"snapshot,omitzero"`
	// Refs are exactly the bundle's refs, under their original names.
	Refs  []SavedRef `json:"refs"`
	Tasks []int64    `json:"tasks,omitzero"` // the tasks the host knows used what was saved
}

type SaveSnapshot struct {
	Commit string         `json:"commit"`
	Roles  []SnapshotRole `json:"roles"`
	// Missing are the parents a quarantined folder's snapshot couldn't have: a HEAD or index whose objects aren't on
	// the host.
	Missing []SnapshotRole `json:"missing,omitzero"`
}

type SavedRef struct {
	Name string `json:"name"`
	SHA  string `json:"sha"`
}

// SaveReceipt is the server's answer to a complete upload, and to a replay of it.
type SaveReceipt struct {
	Operation string `json:"operation"`
	SavedID   int64  `json:"saved_id,omitzero"`
	Checksum  string `json:"checksum,omitzero"`
	Empty     bool   `json:"empty,omitzero"` // resolved with nothing to save, no bundle
}

// SavedWork is a save an attempt may read back, listed by RunnerAPIPrefix + "/leases/{attempt}/saved?gen=": the
// repo's saves the attempt's credential owner may see, newest first, older than ?before= an ID when given, at most
// ?limit= (50 and the default).
type SavedWork struct {
	ID       int64         `json:"id"`
	Person   int64         `json:"person_id"`
	Kind     WorkspaceKind `json:"kind"`
	Reason   SaveReason    `json:"reason"`
	Tasks    []int64       `json:"tasks"`
	Branch   string        `json:"branch,omitzero"`
	Head     string        `json:"head,omitzero"`
	Size     int64         `json:"size"`
	Checksum string        `json:"checksum"`
	Saved    int64         `json:"saved"` // Unix seconds
}

// SavedWorkPage is a page of SavedWork; Next is the ?before= of the page after, 0 at the end.
type SavedWorkPage struct {
	Saves []SavedWork `json:"saves"`
	Next  int64       `json:"next"`
}

// SavedWorkMetadata is the first part, SavePartMetadata, of a save fetched from RunnerAPIPrefix +
// "/leases/{attempt}/saved/{id}?gen=": a multipart/form-data answer whose second part, SavePartBundle, is the bundle,
// whose size and SHA-256 are also in SaveSizeHeader and SaveChecksumHeader. A body without its closing boundary was
// cut, also when the attempt lost the save before the bundle's end, and is never the save.
type SavedWorkMetadata struct {
	SavedWork
	Manifest *SaveManifest `json:"manifest"`
}

// MaxSavedWorkMetadataBytes bounds a fetched save's metadata part, a manifest and its summary.
const MaxSavedWorkMetadataBytes = MaxClearedManifestBytes + 1024*1024

// SaveTasks is the body of a save's tasks call: the tasks the host knows used what it saves, frozen before it exports.
type SaveTasks struct {
	Tasks []int64 `json:"tasks"`
}

// ValidObjectID reports whether s is a full lowercase SHA-1 or SHA-256 object ID.
func ValidObjectID(s string) bool { return validObjectID(s) }

func validObjectID(s string) bool {
	return (len(s) == 40 || len(s) == 64) && !strings.ContainsFunc(s, func(r rune) bool { return !('0' <= r && r <= '9' || 'a' <= r && r <= 'f') })
}

// validSavedRefName follows git check-ref-format, without importing modules/git into the runner.
func validSavedRefName(name string) bool {
	if !strings.HasPrefix(name, "refs/") || len(name) > 1024 || strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") ||
		strings.Contains(name, "..") || strings.Contains(name, "@{") ||
		strings.ContainsFunc(name, func(r rune) bool { return r <= ' ' || r == 0x7f || strings.ContainsRune("~^:?*[\\", r) }) {
		return false
	}
	for c := range strings.SplitSeq(name, "/") {
		if c == "" || strings.HasPrefix(c, ".") || strings.HasSuffix(c, ".lock") {
			return false
		}
	}
	return true
}

// Validate checks a manifest for a save of the given kind.
func (m *SaveManifest) Validate(kind WorkspaceKind) error {
	return m.ValidateFor(kind, SaveRemoved)
}

// ValidateFor checks a manifest for a save of the given kind and reason, within that reason's bounds.
func (m *SaveManifest) ValidateFor(kind WorkspaceKind, reason SaveReason) error {
	maxRefs, maxTasks := SaveBounds(reason)
	if m.Version != SaveManifestVersion {
		return fmt.Errorf("manifest version %d, want %d", m.Version, SaveManifestVersion)
	}
	if m.Kind != kind {
		return fmt.Errorf("a manifest of a %s, but the save is of a %s", m.Kind, kind)
	}
	if m.Head != "" && !validObjectID(m.Head) || m.Branch != "" && !validSavedRefName("refs/heads/"+m.Branch) {
		return errors.New("an invalid head or branch")
	}
	if len(m.Refs) == 0 || len(m.Refs) > maxRefs {
		return fmt.Errorf("1 to %d refs", maxRefs)
	}
	names := map[string]bool{}
	shas := map[string]bool{}
	for _, r := range m.Refs {
		if !validSavedRefName(r.Name) || !validObjectID(r.SHA) || names[r.Name] {
			return fmt.Errorf("an invalid or repeated ref %q", r.Name)
		}
		names[r.Name], shas[r.SHA] = true, true
	}
	if s := m.Snapshot; s != nil {
		files := len(s.Roles) > 0 && s.Roles[0] == SnapshotFiles
		if kind == WorkspaceMirror || !shas[s.Commit] || len(s.Roles) == 0 || len(s.Roles) > 3 || s.Roles[0] != SnapshotHead && !files {
			return errors.New("a snapshot is a folder's, one of the refs, and its first parent is its head, or its first role files")
		}
		for i, role := range s.Roles {
			known := role == SnapshotHead || role == SnapshotStaged || role == SnapshotUntracked && !files || role == SnapshotFiles && i == 0
			if !known || slices.Index(s.Roles, role) != i {
				return fmt.Errorf("an invalid snapshot role %q", role)
			}
		}
		for i, role := range s.Missing {
			if !files || role != SnapshotHead && role != SnapshotStaged || slices.Contains(s.Roles, role) || slices.Index(s.Missing, role) != i {
				return fmt.Errorf("an invalid missing snapshot role %q", role)
			}
		}
	}
	if len(m.Tasks) > maxTasks {
		return fmt.Errorf("at most %d tasks", maxTasks)
	}
	seen := make(map[int64]bool, len(m.Tasks))
	for _, t := range m.Tasks {
		if t <= 0 || seen[t] {
			return fmt.Errorf("an invalid or repeated task %d", t)
		}
		seen[t] = true
	}
	return nil
}

// MaxBundleHeaderBytes bounds a bundle's header, which lists at most MaxClearedSaveRefs refs.
const MaxBundleHeaderBytes = 16 * 1024 * 1024

// ReadBundleHeader reads a git bundle's header from r, up to the blank line before its pack, never more than
// MaxBundleHeaderBytes, and returns the refs it lists, its object format and the header's length, where the pack
// starts. A bundle with prerequisites isn't self-contained, and is refused.
func ReadBundleHeader(r io.Reader) (refs []SavedRef, objectFormat string, length int64, err error) {
	refs, prereqs, objectFormat, length, err := ReadBundleHeaderOn(r)
	if err == nil && len(prereqs) > 0 {
		return nil, "", 0, errors.New("the bundle has prerequisites, so it isn't self-contained")
	}
	return refs, objectFormat, length, err
}

// ReadBundleHeaderOn is ReadBundleHeader for a bundle that may build on commits the receiver has: it also returns those
// prerequisites.
func ReadBundleHeaderOn(r io.Reader) (refs []SavedRef, prereqs []string, objectFormat string, length int64, err error) {
	br := bufio.NewReader(io.LimitReader(r, MaxBundleHeaderBytes))
	line := func() (string, error) {
		s, err := br.ReadString('\n')
		length += int64(len(s))
		if err == io.EOF {
			return "", errors.New("the bundle ends inside its header, or its header is too long")
		}
		return strings.TrimSuffix(s, "\n"), err
	}
	sig, err := line()
	if err != nil {
		return nil, nil, "", 0, err
	}
	v3 := sig == "# v3 git bundle"
	if !v3 && sig != "# v2 git bundle" {
		return nil, nil, "", 0, errors.New("not a v2 or v3 git bundle")
	}
	objectFormat = "sha1"
	for {
		l, err := line()
		switch {
		case err != nil:
			return nil, nil, "", 0, err
		case l == "":
			idLen := map[string]int{"sha1": 40, "sha256": 64}[objectFormat]
			for _, ref := range refs {
				if len(ref.SHA) != idLen {
					return nil, nil, "", 0, fmt.Errorf("the ref %s isn't a %s object ID", ref.Name, objectFormat)
				}
			}
			for _, sha := range prereqs {
				if len(sha) != idLen || !validObjectID(sha) {
					return nil, nil, "", 0, fmt.Errorf("the prerequisite %s isn't a %s object ID", sha, objectFormat)
				}
			}
			return refs, prereqs, objectFormat, length, nil
		case v3 && strings.HasPrefix(l, "@"):
			format, ok := strings.CutPrefix(l, "@object-format=")
			if !ok || format != "sha1" && format != "sha256" {
				return nil, nil, "", 0, fmt.Errorf("an unknown bundle capability %q", l)
			}
			objectFormat = format
		case strings.HasPrefix(l, "-"):
			sha, _, _ := strings.Cut(l[1:], " ") // a comment may follow
			prereqs = append(prereqs, sha)
		default:
			sha, name, ok := strings.Cut(l, " ")
			if !ok || !validObjectID(sha) || !validSavedRefName(name) {
				return nil, nil, "", 0, fmt.Errorf("an invalid bundle ref line %q", l)
			}
			refs = append(refs, SavedRef{Name: name, SHA: sha})
		}
	}
}

// SameRefs reports whether a bundle lists exactly the manifest's refs, in any order.
func SameRefs(bundle, manifest []SavedRef) bool {
	if len(bundle) != len(manifest) {
		return false
	}
	want := map[string]string{}
	for _, r := range manifest {
		want[r.Name] = r.SHA
	}
	for _, r := range bundle {
		if sha, ok := want[r.Name]; !ok || sha != r.SHA {
			return false
		}
		delete(want, r.Name)
	}
	return true
}
