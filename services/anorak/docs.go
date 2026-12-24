// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/container"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/setting/config"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/typesniffer"
	"gitea.dev/modules/util"

	"golang.org/x/text/unicode/norm"
)

// The docs and artifacts store of docs/anorak/design.md ("Docs and artifacts"): files kept outside git, with
// revisions, in a repo's Drive or a person's own. Every write checks its writer itself, and again under the Drive's
// lock, where it commits.

var (
	ErrDocNotExist     = util.NewNotExistErrorf("no such doc")
	ErrDocExists       = util.NewAlreadyExistErrorf("a doc already has that path")
	ErrDocFolderClash  = util.NewAlreadyExistErrorf("a folder and a doc can't have the same path")
	ErrDocConflict     = util.NewAlreadyExistErrorf("the doc changed since the revision given")
	ErrDocTooLarge     = util.ErrorWrap(util.ErrContentTooLarge, "the file is larger than the Drive's limit per file")
	ErrDocQuota        = util.ErrorWrap(util.ErrContentTooLarge, "the Drive has no room left for this file")
	ErrDocPermission   = util.NewPermissionDeniedErrorf("not allowed to change this doc")
	ErrDocRepoArchived = util.NewPermissionDeniedErrorf("the repository is archived")
	ErrDocBlobGone     = errors.New("the uploaded file was removed before it was recorded")
)

// Drive is the Drive a call works on: a repo's, or with Person set a person's own
//. Callers build it from authenticated state only: a person's
// own Drive is always the signed-in person's, or the turn's credential owner's.
type Drive struct {
	Repo   *repo_model.Repository
	Person *user_model.User
}

// RepoDrive is the repo's Drive.
func RepoDrive(repo *repo_model.Repository) Drive { return Drive{Repo: repo} }

// PersonalDrive is the person's own Drive.
func PersonalDrive(u *user_model.User) Drive { return Drive{Person: u} }

// Scope is the Drive's rows.
func (d Drive) Scope() anorak_model.DocScope {
	if d.Person != nil {
		return anorak_model.PersonDocScope(d.Person.ID)
	}
	return anorak_model.RepoDocScope(d.Repo.ID)
}

func (d Drive) ownerID() int64 {
	if d.Person != nil {
		return d.Person.ID
	}
	return d.Repo.OwnerID
}

func (d Drive) repoID() int64 {
	if d.Person != nil {
		return 0
	}
	return d.Repo.ID
}

// PersonalDriveOn reports whether u may have a Drive of their own: a person, not an organization, who can sign in,
// while [anorak.docs] MAX_PERSONAL_SIZE isn't 0.
func PersonalDriveOn(u *user_model.User) bool {
	return u != nil && u.IsIndividual() && u.IsActive && !u.ProhibitLogin && setting.AnorakDocs.MaxPersonalSize != 0
}

// DocWriter is who writes: a signed-in person, or an agent task through its lease with the task's credential owner as
// Doer. Callers build it from authenticated state only. The store reloads Task by its ID before it commits, and takes
// no repo or task ID from input.
type DocWriter struct {
	Doer *user_model.User
	Task *anorak_model.AgentTask
}

func (w DocWriter) taskID() int64 {
	if w.Task == nil {
		return 0
	}
	return w.Task.ID
}

// pathTask is the task whose paths a write of this kind is among: its own for an artifact, none for a Drive file.
func (w DocWriter) pathTask(kind docs.Kind) int64 {
	if kind != docs.KindArtifact {
		return 0
	}
	return w.taskID()
}

// CanReadDocs reports whether perm allows listing and reading the repo's docs and artifacts.
func CanReadDocs(perm access_model.Permission) bool {
	return perm.CanRead(unit.TypeCode)
}

// CanWriteDocs reports whether perm allows creating, changing, moving and deleting the repo's docs, and deleting its
// artifacts: for a person, and for an agent task as its credential owner.
func CanWriteDocs(perm access_model.Permission, repo *repo_model.Repository) bool {
	return perm.CanWrite(unit.TypeCode) && !repo.IsArchived
}

// CanWriteArtifact reports whether a task may write, move or delete an artifact, nil for a new one: only its own, in its
// repo. Whether its lease is live is the caller's check.
func CanWriteArtifact(repo *repo_model.Repository, task *anorak_model.AgentTask, doc *anorak_model.Doc) bool {
	return task != nil && task.RepoID == repo.ID && !repo.IsArchived && (doc == nil || doc.TaskID == task.ID)
}

// checkDocWriter is the check every write makes, up front and again under the lock with the Drive and task reloaded.
// An agent task writes as its credential owner: docs and other
// tasks' artifacts as that person may, its own artifacts always. Nobody but its task writes an artifact's content. A
// person's own Drive is written by that person alone, or by their own task on their account.
func checkDocWriter(ctx context.Context, d Drive, w DocWriter, kind docs.Kind, doc *anorak_model.Doc, deleting bool) error {
	if d.Person != nil {
		if w.Doer == nil || kind != docs.KindDoc || w.Doer.ID != d.Person.ID || !PersonalDriveOn(d.Person) ||
			w.Task != nil && (w.Task.NodeRunID != 0 || w.Task.DriverID != d.Person.ID) {
			return ErrDocPermission
		}
		return nil
	}
	repo := d.Repo
	switch {
	case repo.IsArchived:
		return ErrDocRepoArchived
	case w.Doer == nil:
		return ErrDocPermission
	case kind == docs.KindArtifact && CanWriteArtifact(repo, w.Task, doc):
		return nil
	case kind == docs.KindArtifact && !deleting:
		return ErrDocPermission
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, w.Doer)
	if err != nil {
		return err
	}
	if !CanWriteDocs(perm, repo) {
		return ErrDocPermission
	}
	return nil
}

// reloadDocWriter reads the repo or person and the writer's task again, in the transaction that commits a write.
func reloadDocWriter(ctx context.Context, d Drive, w DocWriter) (Drive, DocWriter, error) {
	if w.Task != nil {
		task, has, err := db.GetByID[anorak_model.AgentTask](ctx, w.Task.ID)
		if err != nil {
			return d, w, err
		} else if !has {
			return d, w, ErrDocPermission
		}
		w.Task = task
	}
	if d.Person != nil {
		person, err := user_model.GetUserByID(ctx, d.Person.ID)
		if user_model.IsErrUserNotExist(err) {
			return d, w, ErrDocPermission
		} else if err != nil {
			return d, w, err
		}
		return PersonalDrive(person), w, nil
	}
	repo, err := repo_model.GetRepositoryByID(ctx, d.Repo.ID)
	if err != nil {
		return d, w, err
	}
	return RepoDrive(repo), w, nil
}

// PutDocOptions is one write of a doc's content.
type PutDocOptions struct {
	Path           string
	Content        io.Reader
	Size           int64 // -1 when unknown
	BaseRevisionID int64 // when set, refuse the write (ErrDocConflict) unless this is still the doc's latest revision
	CreateOnly     bool  // refuse the write (ErrDocExists) when the path has a doc

	DocID int64 // write this doc, wherever it is when the write commits, or refuse (ErrDocNotExist) once it's gone
	// DropPlaceholder, when it is still the doc's latest revision, is deleted once this write adds a new one: the empty
	// first save a WebDAV client makes before the content
	DropPlaceholder int64
	// ExpectSeen, on a Drive on a share, refuses the write (ErrDocShareConflict, the share's bytes kept first) while the
	// file's latest version was found on the share and nobody opened it since: a writer naming no version overwrites
	// only what it could have seen
	ExpectSeen bool

	Title string // an artifact's new title, kept when empty; docs have none
	// Before, when set, runs under the Drive's lock ahead of the committing transaction: an error refuses the write
	Before func(ctx context.Context) error
	// Recheck, when set, runs in the transaction that commits, under the Drive's lock: an error refuses the write
	Recheck func(ctx context.Context) error
	// Then, when set, runs once the write committed, still under the lock, with the doc, its latest revision and
	// whether the content was that revision's already
	Then func(ctx context.Context, doc *anorak_model.Doc, rev *anorak_model.DocRevision, unchanged bool)

	restoring int64 // on a share, the revision being restored: still the latest after the share was looked at, nothing is written
}

// PutDoc writes a doc's content as its new revision, creating the doc at a new path, for a person who may write the
// repo's code, or into their own Drive. Writing the latest revision's content again adds nothing. It answers the doc
// and its latest revision.
func PutDoc(ctx context.Context, d Drive, w DocWriter, opts PutDocOptions) (*anorak_model.Doc, *anorak_model.DocRevision, error) {
	return putDoc(ctx, d, w, docs.KindDoc, opts)
}

// PutArtifact writes one of a task's artifacts, as PutDoc a doc. w.Task must be set: each task has its own paths.
func PutArtifact(ctx context.Context, repo *repo_model.Repository, w DocWriter, opts PutDocOptions) (*anorak_model.Doc, *anorak_model.DocRevision, error) {
	return putDoc(ctx, RepoDrive(repo), w, docs.KindArtifact, opts)
}

func putDoc(ctx context.Context, d Drive, w DocWriter, kind docs.Kind, opts PutDocOptions) (*anorak_model.Doc, *anorak_model.DocRevision, error) {
	p, err := docs.NormalizePath(opts.Path)
	if err != nil {
		return nil, nil, err
	}
	if err := checkDocWriter(ctx, d, w, kind, nil, false); err != nil {
		return nil, nil, err
	}
	var s *share
	if kind == docs.KindDoc {
		opts.Title = ""
		if s, err = driveWriteTarget(ctx, d); err != nil {
			return nil, nil, err
		} else if s != nil {
			defer s.Close()
		}
	}
	site := siteDriveLimits(ctx, d, kind)
	limits, err := driveOverride(ctx, d, kind, site)
	if err != nil {
		return nil, nil, err
	}
	if s != nil && opts.Size >= 0 {
		if free, err := s.place.Free(ctx); err == nil && free >= 0 && opts.Size > free {
			return nil, nil, &ShareFullError{Free: free}
		}
	}
	blob, err := stageDocBlob(d.Scope(), kind, p.Name, opts.Content, opts.Size, limits.File)
	if err != nil {
		return nil, nil, err
	}
	if s != nil {
		return putShareDoc(ctx, d, w, s, p, opts, blob, limits)
	}
	return commitDocRevision(ctx, d, w, kind, p, opts, blob, site)
}

type docBlob struct {
	path      string
	size      int64
	sha256    string
	mediaType string
}

// stageDocBlob checks a file's type from its content and streams it into a new blob, hashing it on the way. It
// holds no lock: commitDocRevision records the blob or removes it.
func stageDocBlob(scope anorak_model.DocScope, kind docs.Kind, name string, r io.Reader, size, limit int64) (*docBlob, error) {
	if size > limit {
		return nil, &DriveLimitError{ErrDocTooLarge, limit}
	}
	head := make([]byte, typesniffer.SniffContentSize)
	n, err := io.ReadFull(r, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	head = head[:n]
	detector, err := docs.NewDetector(kind, name, head, setting.AnorakDocs.AllowedTypes)
	if err != nil {
		return nil, err
	}
	hash := sha256.New()
	body := &io.LimitedReader{R: io.MultiReader(bytes.NewReader(head), r), N: limit + 1}
	blob := &docBlob{path: anorak_model.NewDocBlobPath(scope)}
	blob.size, err = storage.AnorakDocs.Save(blob.path, io.TeeReader(body, io.MultiWriter(hash, detector)), size)
	if err == nil && blob.size > limit {
		err = &DriveLimitError{ErrDocTooLarge, limit}
	}
	if err == nil {
		err = storage.Sync(storage.AnorakDocs, blob.path)
	}
	if err == nil {
		blob.mediaType, err = detector.Result()
	}
	if err != nil {
		removeDocBlob(blob.path)
		return nil, err
	}
	blob.sha256 = hex.EncodeToString(hash.Sum(nil))
	return blob, nil
}

func removeDocBlob(path string) {
	if err := storage.AnorakDocs.Delete(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Warn("anorak: remove the doc blob %s: %v", path, err) // the doctor's storages check finds it
	}
}

// commitDocRevision records a staged blob as the doc's new revision, under the Drive's lock. First it checks again that
// the blob is there, as the doctor removes blobs no revision records, and then, in the transaction, that the repo or
// person is there (a repo not archived) and that the writer may still write. A blob it doesn't record, it removes.
// site is the Drive's limits as siteDriveLimits read them before; an override is read again in the transaction.
func commitDocRevision(ctx context.Context, d Drive, w DocWriter, kind docs.Kind, p docs.Path, opts PutDocOptions, blob *docBlob, site DriveLimits) (doc *anorak_model.Doc, rev *anorak_model.DocRevision, err error) {
	var pruned []string
	same, signaled := false, false
	scope := d.Scope()
	err = globallock.LockAndDo(ctx, scope.LockKey(), func(ctx context.Context) error {
		if _, err := storage.AnorakDocs.Stat(blob.path); errors.Is(err, fs.ErrNotExist) {
			return ErrDocBlobGone
		} else if err != nil {
			return err
		}
		if opts.Before != nil {
			if err := opts.Before(ctx); err != nil {
				return err
			}
		}
		err := db.WithTx(ctx, func(ctx context.Context) error {
			d, w, err := reloadDocWriter(ctx, d, w)
			if err != nil {
				return err
			}
			if opts.Recheck != nil {
				if err := opts.Recheck(ctx); err != nil {
					return err
				}
			}
			if kind == docs.KindDoc {
				if err := checkDriveOnServer(ctx, scope); err != nil {
					return err
				}
			}
			if opts.DocID != 0 {
				if doc, err = anorak_model.GetDoc(ctx, scope, opts.DocID); err != nil {
					return err
				} else if doc == nil || doc.Kind != kind {
					return ErrDocNotExist
				}
			} else if doc, err = anorak_model.GetDocByPath(ctx, scope, kind, w.pathTask(kind), p.Lower()); err != nil {
				return err
			}
			if err := checkDocWriter(ctx, d, w, kind, doc, false); err != nil {
				return err
			}
			switch {
			case opts.BaseRevisionID != 0 && (doc == nil || doc.LatestRevisionID != opts.BaseRevisionID):
				return ErrDocConflict
			case opts.CreateOnly && doc != nil:
				return ErrDocExists
			}
			var placeholder *anorak_model.DocRevision
			if doc != nil {
				if rev, err = anorak_model.GetDocRevision(ctx, doc.ID, doc.LatestRevisionID); err != nil {
					return err
				}
				if rev != nil && opts.DropPlaceholder != 0 && rev.ID == opts.DropPlaceholder && rev.Size == 0 {
					placeholder = rev
				}
			}
			if rev != nil && rev.SHA256 == blob.sha256 {
				same = true
				if opts.Title != "" && opts.Title != doc.Title {
					doc.Title = opts.Title
					if _, err := db.GetEngine(ctx).ID(doc.ID).Cols("title").Update(doc); err != nil {
						return err
					}
				}
				pruned, err = pruneDocRevisions(ctx, doc)
				return err
			}
			activity := "changed"
			if doc == nil {
				activity = "uploaded"
				if err := checkDocPaths(ctx, scope, kind, w.pathTask(kind), p.Lower(), []string{p.Lower()}, nil); err != nil {
					return err
				}
				doc = &anorak_model.Doc{
					OwnerID: d.ownerID(), RepoID: d.repoID(), Kind: kind, TaskID: w.pathTask(kind),
					Folder: p.Folder, Name: p.Name, Title: opts.Title, LowerPath: p.Lower(), MediaType: blob.mediaType, CreatorID: w.Doer.ID,
				}
				if err := db.Insert(ctx, doc); err != nil {
					return err
				}
			}
			rev = &anorak_model.DocRevision{
				OwnerID: d.ownerID(), RepoID: d.repoID(), DocID: doc.ID, Number: doc.Revisions + 1, DoerID: w.Doer.ID, TaskID: w.taskID(),
				Size: blob.size, SHA256: blob.sha256, MediaType: blob.mediaType, StoragePath: blob.path,
			}
			if err := db.Insert(ctx, rev); err != nil {
				return err
			}
			doc.MediaType, doc.Size, doc.LatestRevisionID, doc.Revisions = rev.MediaType, rev.Size, rev.ID, rev.Number
			doc.Title = cmp.Or(opts.Title, doc.Title)
			if _, err := db.GetEngine(ctx).ID(doc.ID).Cols("media_type", "size", "latest_revision_id", "revisions", "title").Update(doc); err != nil {
				return err
			}
			if err := bumpDocSearch(ctx, doc); err != nil {
				return err
			}
			if pruned, err = pruneDocRevisions(ctx, doc); err != nil {
				return err
			}
			if placeholder != nil && !slices.Contains(pruned, placeholder.StoragePath) {
				gone, err := anorak_model.DeleteDocRevisions(ctx, []*anorak_model.DocRevision{placeholder})
				if err != nil {
					return err
				}
				pruned = append(pruned, gone...)
			}
			if signaled, err = recordDriveChanges(ctx, d, w, driveChange(doc, activity)); err != nil {
				return err
			}
			// after pruning, so a write that replaces enough old revisions fits
			limits, err := driveOverride(ctx, d, kind, site)
			if err != nil {
				return err
			}
			if blob.size > limits.File {
				return &DriveLimitError{ErrDocTooLarge, limits.File}
			}
			limit := limits.Space
			if limit < 0 {
				return nil
			}
			used, err := anorak_model.SumDocRevisionSizes(ctx, scope, kind)
			if err != nil {
				return err
			}
			if used > limit {
				return &DriveLimitError{ErrDocQuota, limit}
			}
			return nil
		})
		if err == nil && opts.Then != nil {
			opts.Then(ctx, doc, rev, same)
		}
		return err
	})
	if err != nil || same {
		removeDocBlob(blob.path)
	}
	if err != nil {
		return nil, nil, err
	}
	removeDocBlobsWithNotice(ctx, pruned)
	if !same {
		pushDocSearch(doc)
	}
	if signaled {
		noteDriveChange(d.Repo.ID)
	}
	return doc, rev, nil
}

// DriveLimitError is ErrDocTooLarge or ErrDocQuota with the limit the write met.
type DriveLimitError struct {
	Err   error
	Limit int64
}

func (e *DriveLimitError) Error() string {
	if e.Err == ErrDocTooLarge {
		return "the file is larger than " + util.FormatByteSize(e.Limit) + ", the Drive's limit per file"
	}
	return "the Drive has no room left for this file: it holds " + util.FormatByteSize(e.Limit)
}

func (e *DriveLimitError) Unwrap() error { return e.Err }

// DriveLimits is what a Drive takes of one kind: its largest file, and the space its kept revisions may use (-1 for no
// limit). A site admin's override of the Drive wins, then Site Administration's, then [anorak.docs]. A repo's
// override of the largest file covers its artifacts too; their space is always MAX_ARTIFACTS_SIZE.
type DriveLimits struct {
	File, Space int64
	Share       bool  // the Drive is on a share: no Drive limit, the share's own space is
	Free        int64 // on a share, its free space, -1 when it doesn't say or can't be reached
}

// GetDriveLimits answers the Drive's limits for one kind. It reads the site's values, so never call it in a
// transaction: the config cache would keep what the transaction sees.
func GetDriveLimits(ctx context.Context, d Drive, kind docs.Kind) (DriveLimits, error) {
	site := siteDriveLimits(ctx, d, kind)
	limits, err := driveOverride(ctx, d, kind, site)
	if err != nil || kind != docs.KindDoc {
		return limits, err
	}
	row, err := anorak_model.GetDriveStorage(ctx, d.Scope())
	if err != nil || !row.FilesOnShare() {
		return limits, err
	}
	limits.Share, limits.Space, limits.Free = true, -1, -1
	if row.State != anorak_model.DriveStorageOK {
		return limits, nil
	}
	if s, err := openDriveShare(ctx, d.Scope()); err == nil && s != nil {
		defer s.Close()
		if free, err := s.place.Free(ctx); err == nil {
			limits.Free = free
		}
	}
	return limits, nil
}

func siteDriveLimits(ctx context.Context, d Drive, kind docs.Kind) DriveLimits {
	cfg := setting.Config().AnorakDrive
	site := DriveLimits{File: siteDriveLimit(ctx, cfg.MaxFileSize, setting.AnorakDocs.MaxFileSize)}
	switch {
	case d.Person != nil:
		site.Space = siteDriveLimit(ctx, cfg.MaxPersonalSize, setting.AnorakDocs.MaxPersonalSize)
	case kind == docs.KindArtifact:
		site.Space = setting.AnorakDocs.MaxArtifactsSize
	default:
		site.Space = siteDriveLimit(ctx, cfg.MaxDocsSize, setting.AnorakDocs.MaxDocsSize)
	}
	return site
}

// siteDriveLimit is the value saved in Site Administration, else [anorak.docs]'s as loaded (what tests change).
func siteDriveLimit(ctx context.Context, opt *config.Option[int64], loaded int64) int64 {
	if v, _, has := opt.ValueRevision(ctx); has {
		return v
	}
	return loaded
}

// driveOverride applies the Drive's override, if any, to the site's limits.
func driveOverride(ctx context.Context, d Drive, kind docs.Kind, site DriveLimits) (DriveLimits, error) {
	repoID, userID := driveLimitIDs(d)
	o, err := anorak_model.GetDriveLimit(ctx, repoID, userID)
	if err != nil {
		return DriveLimits{}, err
	}
	if o.MaxFileSize > 0 {
		site.File = o.MaxFileSize
	}
	if o.MaxDriveSize != 0 && (d.Person != nil || kind == docs.KindDoc) {
		site.Space = o.MaxDriveSize
	}
	return site, nil
}

// pruneDocRevisions deletes the doc's older revisions that aren't kept, never the latest, answering their blobs to
// remove once the transaction commits. It runs on every write, so a store moved to local storage drops that history on
// each doc's next write.
func pruneDocRevisions(ctx context.Context, doc *anorak_model.Doc) ([]string, error) {
	revisions, err := anorak_model.ListDocRevisions(ctx, doc.ID)
	if err != nil {
		return nil, err
	}
	limit := setting.AnorakDocs.MaxRevisions
	var drop []*anorak_model.DocRevision
	for i := 1; i < len(revisions); i++ {
		if (limit > 0 && i >= limit) || !DocKeepsHistory(doc.Kind, revisions[i].MediaType) {
			drop = append(drop, revisions[i])
		}
	}
	return anorak_model.DeleteDocRevisions(ctx, drop)
}

// DocKeepsHistory reports whether older revisions of this kind and media type are kept, up to MAX_REVISIONS: on
// object storage every file's are, on local storage only Markdown and text ones', and an artifact's HTML pages.
func DocKeepsHistory(kind docs.Kind, mediaType string) bool {
	return setting.AnorakDocs.Storage.Type != setting.LocalStorageType ||
		mediaType == "text/markdown" || mediaType == "text/plain" || kind == docs.KindArtifact && mediaType == "text/html"
}

// checkDocPaths refuses new lowercase paths another doc has (ErrDocExists), or that are a folder of another doc or lie
// in a folder that is a doc (ErrDocFolderClash), so a path is a doc, a folder or nothing. Every new path is at or under
// root. Docs in moving don't count: their paths are being replaced.
func checkDocPaths(ctx context.Context, scope anorak_model.DocScope, kind docs.Kind, taskID int64, root string, newPaths []string, moving container.Set[int64]) error {
	around, err := anorak_model.ListDocsAround(ctx, scope, kind, taskID, root)
	if err != nil {
		return err
	}
	others, added := container.Set[string]{}, container.Set[string]{}
	for _, d := range around {
		if !moving.Contains(d.ID) {
			others.Add(d.LowerPath)
		}
	}
	for _, p := range newPaths {
		if others.Contains(p) || !added.Add(p) {
			return ErrDocExists
		}
	}
	inFolder := func(p string, folders container.Set[string]) bool {
		for i := range len(p) {
			if p[i] == '/' && folders.Contains(p[:i]) {
				return true
			}
		}
		return false
	}
	for _, p := range newPaths {
		if inFolder(p, others) || inFolder(p, added) {
			return ErrDocFolderClash
		}
	}
	for p := range others {
		if inFolder(p, added) {
			return ErrDocFolderClash
		}
	}
	return nil
}

func removeDocBlobsWithNotice(ctx context.Context, paths []string) {
	for _, path := range paths {
		system_model.RemoveStorageWithNotice(ctx, storage.AnorakDocs, "Delete doc or artifact file", path)
	}
}

// MoveDoc moves or renames a doc or artifact to another path in its Drive, or task's paths. A doc at that path,
// whatever its case, refuses it (ErrDocExists). Its revisions and blobs stay as they are.
func MoveDoc(ctx context.Context, d Drive, w DocWriter, docID int64, newPath string) (*anorak_model.Doc, error) {
	return moveDoc(ctx, d, w, docID, func(*anorak_model.Doc) string { return newPath }, nil)
}

// MoveDocAt moves a doc as MoveDoc, only while revisionID is still its latest revision, or refuses (ErrDocConflict).
func MoveDocAt(ctx context.Context, d Drive, w DocWriter, docID, revisionID int64, newPath string) (*anorak_model.Doc, error) {
	return moveDoc(ctx, d, w, docID, func(*anorak_model.Doc) string { return newPath }, latestRevisionIs(revisionID))
}

// latestRevisionIs refuses a doc whose latest revision is no longer revisionID.
func latestRevisionIs(revisionID int64) func(*anorak_model.Doc) error {
	return func(doc *anorak_model.Doc) error {
		if doc.LatestRevisionID != revisionID {
			return ErrDocConflict
		}
		return nil
	}
}

// RenameDoc gives a doc or artifact another name in its folder, as MoveDoc.
func RenameDoc(ctx context.Context, d Drive, w DocWriter, docID int64, newName string) (*anorak_model.Doc, error) {
	if strings.Contains(newName, "/") {
		return nil, fmt.Errorf("%w: a name with a slash", docs.ErrPath)
	}
	return moveDoc(ctx, d, w, docID, func(doc *anorak_model.Doc) string {
		return docs.Path{Folder: doc.Folder, Name: newName}.String()
	}, nil)
}

func moveDoc(ctx context.Context, d Drive, w DocWriter, docID int64, newPath func(*anorak_model.Doc) string, check func(*anorak_model.Doc) error) (doc *anorak_model.Doc, err error) {
	if s, err := driveFileTarget(ctx, d, docID); err != nil {
		return nil, err
	} else if s != nil {
		defer s.Close()
		return moveShareDoc(ctx, d, w, s, docID, newPath, check)
	}
	scope, signaled := d.Scope(), false
	err = globallock.LockAndDo(ctx, scope.LockKey(), func(ctx context.Context) error {
		return db.WithTx(ctx, func(ctx context.Context) error {
			d, w, err := reloadDocWriter(ctx, d, w)
			if err != nil {
				return err
			}
			if doc, err = anorak_model.GetDoc(ctx, scope, docID); err != nil {
				return err
			} else if doc == nil || doc.Kind == docs.KindBin {
				return ErrDocNotExist
			}
			if err := checkDocWriter(ctx, d, w, doc.Kind, doc, false); err != nil {
				return err
			}
			if doc.Kind == docs.KindDoc {
				if err := checkDriveOnServer(ctx, scope); err != nil {
					return err
				}
			}
			if check != nil {
				if err := check(doc); err != nil {
					return err
				}
			}
			p, err := docs.NormalizePath(newPath(doc))
			if err != nil {
				return err
			}
			if err := checkDocPaths(ctx, scope, doc.Kind, doc.TaskID, p.Lower(), []string{p.Lower()}, container.SetOf(doc.ID)); err != nil {
				return err
			}
			oldPath := doc.Path().String()
			doc.Folder, doc.Name, doc.LowerPath = p.Folder, p.Name, p.Lower()
			if _, err = db.GetEngine(ctx).ID(doc.ID).Cols("folder", "name", "lower_path").Update(doc); err != nil {
				return err
			}
			if oldPath != p.String() {
				change := driveChange(doc, "moved")
				change.OldPath = oldPath
				if signaled, err = recordDriveChanges(ctx, d, w, change); err != nil {
					return err
				}
			}
			return bumpDocSearch(ctx, doc)
		})
	})
	if err != nil {
		return nil, err
	}
	pushDocSearch(doc)
	if signaled {
		noteDriveChange(d.Repo.ID)
	}
	return doc, nil
}

// MoveFolder moves or renames a folder of the Drive's docs with everything under it, answering how many docs moved. Any
// target path a doc outside the folder has, or that clashes with one as a folder, refuses the whole move.
func MoveFolder(ctx context.Context, d Drive, w DocWriter, from, to string) (int, error) {
	return MoveFolderAt(ctx, d, w, from, to, "")
}

// MoveFolderAt moves a folder as MoveFolder, only while folderPrintWas, when set, is still DocFolderPrint of its docs, or refuses
// (ErrDocConflict).
func MoveFolderAt(ctx context.Context, d Drive, w DocWriter, from, to, folderPrintWas string) (int, error) {
	src, err := docs.NormalizePath(from)
	if err != nil {
		return 0, err
	}
	dst, err := docs.NormalizePath(to)
	if err != nil {
		return 0, err
	}
	switch {
	case src.String() == dst.String():
		return 0, nil
	case strings.HasPrefix(dst.Lower(), src.Lower()+"/"):
		return 0, fmt.Errorf("%w: a folder can't move into itself", docs.ErrPath)
	}
	if s, err := driveWriteTarget(ctx, d); err != nil {
		return 0, err
	} else if s != nil {
		defer s.Close()
		moved, err := moveShareFolder(ctx, d, w, s, src, dst, folderPrintWas)
		return len(moved), err
	}
	var moved []*anorak_model.Doc
	scope, signaled := d.Scope(), false
	err = globallock.LockAndDo(ctx, scope.LockKey(), func(ctx context.Context) error {
		return db.WithTx(ctx, func(ctx context.Context) error {
			saved, w, err := reloadDocWriter(ctx, d, w)
			if err != nil {
				return err
			}
			if err := checkDocWriter(ctx, saved, w, docs.KindDoc, nil, false); err != nil {
				return err
			}
			if err := checkDriveOnServer(ctx, scope); err != nil {
				return err
			}
			around, err := anorak_model.ListDocsAround(ctx, scope, docs.KindDoc, 0, src.Lower())
			if err != nil {
				return err
			}
			under := docsUnder(around, src.Lower())
			before := DocFolderPrint(under) // folderMoveRows gives the docs their new paths
			var targets []string
			var moving container.Set[int64]
			var changes []*anorak_model.DriveChange
			if moved, targets, moving, changes, err = folderMoveRows(under, src, dst.String()); err != nil {
				return err
			}
			if len(moved) == 0 {
				return ErrDocNotExist
			} else if folderPrintWas != "" && folderPrintWas != before {
				return ErrDocConflict
			}
			if err := checkDocPaths(ctx, scope, docs.KindDoc, 0, dst.Lower(), targets, moving); err != nil {
				return err
			}
			if err := saveFolderMove(ctx, moved); err != nil {
				return err
			}
			if signaled, err = recordDriveChanges(ctx, saved, w, changes...); err != nil {
				return err
			}
			return bumpDocSearch(ctx, moved...)
		})
	})
	if err != nil {
		return 0, err
	}
	pushDocSearch(moved...)
	if signaled {
		noteDriveChange(d.Repo.ID)
	}
	return len(moved), nil
}

// folderMoveRows gives the docs under the folder src their paths under dst (on a share, as the share spells it),
// answering them, their new lowercase paths, their IDs and the moves' Drive events.
func folderMoveRows(under []*anorak_model.Doc, src docs.Path, dst string) ([]*anorak_model.Doc, []string, container.Set[int64], []*anorak_model.DriveChange, error) {
	depth := strings.Count(src.String(), "/") + 1
	moving, targets := container.Set[int64]{}, []string{}
	var moved []*anorak_model.Doc
	var changes []*anorak_model.DriveChange
	for _, d := range under {
		// by segments, as lowercasing can change a path's length in bytes
		rest := strings.Split(d.Path().String(), "/")[depth:]
		p, err := docs.NormalizePath(dst + "/" + strings.Join(rest, "/"))
		if err != nil {
			return nil, nil, nil, nil, err
		}
		oldPath, oldShare := d.Path().String(), d.SharePath()
		d.Folder, d.Name, d.LowerPath, d.ShareSpelled = p.Folder, p.Name, p.Lower(), ""
		// on a share, its own spelling below the folder, segment by segment
		if spelled := dst + "/" + strings.Join(strings.Split(oldShare, "/")[depth:], "/"); norm.NFC.String(spelled) == p.String() {
			d.ShareSpelled = spelledCol(p, spelled)
		}
		moved, targets = append(moved, d), append(targets, p.Lower())
		moving.Add(d.ID)
		if oldPath != p.String() {
			change := driveChange(d, "moved")
			change.OldPath = oldPath
			changes = append(changes, change)
		}
	}
	return moved, targets, moving, changes, nil
}

// saveFolderMove writes moved docs' new paths, with any more columns, in two passes, so the unique index never sees
// one moved doc on another's old path; NormalizePath never leaves a leading slash, so the first pass's paths are free.
func saveFolderMove(ctx context.Context, moved []*anorak_model.Doc, cols ...string) error {
	for _, d := range moved {
		if _, err := db.GetEngine(ctx).ID(d.ID).Cols("lower_path").Update(&anorak_model.Doc{LowerPath: "/" + strconv.FormatInt(d.ID, 10)}); err != nil {
			return err
		}
	}
	for _, d := range moved {
		if _, err := db.GetEngine(ctx).ID(d.ID).Cols(append([]string{"folder", "name", "lower_path", "share_spelled"}, cols...)...).Update(d); err != nil {
			return err
		}
	}
	return nil
}

// DeleteFolder moves a folder of the Drive's docs with everything under it to Deleted files as one delete, answering the
// docs that went.
func DeleteFolder(ctx context.Context, d Drive, w DocWriter, folder string) ([]*anorak_model.Doc, error) {
	return DeleteFolderAt(ctx, d, w, folder, "")
}

// DeleteFolderAt moves a folder to Deleted files as DeleteFolder, only while folderPrintWas, when set, is still DocFolderPrint of
// its docs, or refuses (ErrDocConflict).
func DeleteFolderAt(ctx context.Context, d Drive, w DocWriter, folder, folderPrintWas string) ([]*anorak_model.Doc, error) {
	deleted, _, err := deleteFolder(ctx, d, w, folder, folderPrintWas, nil)
	return deleted, err
}

// DeleteDriveFolder moves a folder to Deleted files as DeleteFolder. On a share, kept says files were added there
// meanwhile, and stayed with their folders.
func DeleteDriveFolder(ctx context.Context, d Drive, w DocWriter, folder string) (deleted []*anorak_model.Doc, kept bool, err error) {
	return deleteFolder(ctx, d, w, folder, "", nil)
}

// DeleteDriveFolderAt deletes a folder as DeleteDriveFolder, only while folderPrintWas, when set, is still the
// DocFolderPrint ReadDriveFolder answered, or refuses (ErrDocConflict). On a share, seen, unless nil, is the folders
// under it ReadDriveFolder read: only those go with it, and any other stays (kept).
func DeleteDriveFolderAt(ctx context.Context, d Drive, w DocWriter, folder, folderPrintWas string, seen []string) (deleted []*anorak_model.Doc, kept bool, err error) {
	return deleteFolder(ctx, d, w, folder, folderPrintWas, seen)
}

// DeleteEmptyDriveFolder deletes a folder holding no file, with the empty folders under it in seen (relative to it), or
// refuses (ErrDocConflict): a folder whose files were moved away keeps any file or folder added meanwhile. kept is true
// when the share still has some there.
func DeleteEmptyDriveFolder(ctx context.Context, d Drive, w DocWriter, folder string, seen []string) (kept bool, err error) {
	if seen == nil {
		seen = []string{} // nil would let it remove folders it didn't see
	}
	_, kept, err = deleteFolder(ctx, d, w, folder, DocFolderPrint(nil), seen)
	return kept, err
}

func deleteFolder(ctx context.Context, d Drive, w DocWriter, folder, folderPrintWas string, seen []string) ([]*anorak_model.Doc, bool, error) {
	f, err := docs.NormalizePath(folder)
	if err != nil {
		return nil, false, err
	}
	if s, err := driveWriteTarget(ctx, d); err != nil {
		return nil, false, err
	} else if s != nil {
		defer s.Close()
		return deleteShareFolder(ctx, d, w, s, f, folderPrintWas, seen)
	}
	var deleted []*anorak_model.Doc
	scope, signaled := d.Scope(), false
	err = globallock.LockAndDo(ctx, scope.LockKey(), func(ctx context.Context) error {
		return db.WithTx(ctx, func(ctx context.Context) error {
			saved, w, err := reloadDocWriter(ctx, d, w)
			if err != nil {
				return err
			}
			if err := checkDocWriter(ctx, saved, w, docs.KindDoc, nil, true); err != nil {
				return err
			}
			if err := checkDriveOnServer(ctx, scope); err != nil {
				return err
			}
			around, err := anorak_model.ListDocsAround(ctx, scope, docs.KindDoc, 0, f.Lower())
			if err != nil {
				return err
			}
			for _, d := range around {
				if strings.HasPrefix(d.LowerPath, f.Lower()+"/") {
					deleted = append(deleted, d)
				}
			}
			if len(deleted) == 0 {
				return ErrDocNotExist
			} else if folderPrintWas != "" && folderPrintWas != DocFolderPrint(deleted) {
				return ErrDocConflict
			}
			changes := make([]*anorak_model.DriveChange, 0, len(deleted))
			for _, d := range deleted {
				changes = append(changes, driveChange(d, "deleted"))
			}
			if signaled, err = recordDriveChanges(ctx, saved, w, changes...); err != nil {
				return err
			}
			// the folder as its docs spell it, by segments, as lowercasing can change a path's length in bytes
			named := strings.Split(deleted[0].Path().String(), "/")[:strings.Count(f.String(), "/")+1]
			return binDocs(ctx, w, strings.Join(named, "/"), deleted)
		})
	})
	if err != nil {
		return nil, false, err
	}
	pushDocSearch(deleted...)
	if signaled {
		noteDriveChange(d.Repo.ID)
	}
	return deleted, false, nil
}

// RestoreDocRevision writes a kept revision's content as the doc's new revision, wherever the doc is when that commits.
// baseRevisionID, when set, must still be its latest revision. Restoring the latest revision's content adds nothing.
func RestoreDocRevision(ctx context.Context, d Drive, w DocWriter, docID, revisionID, baseRevisionID int64) (*anorak_model.Doc, *anorak_model.DocRevision, error) {
	doc, err := GetDoc(ctx, d, docID)
	if err != nil {
		return nil, nil, err
	} else if doc.Kind != docs.KindDoc {
		return nil, nil, ErrDocNotExist
	}
	if err := checkDocWriter(ctx, d, w, docs.KindDoc, nil, false); err != nil {
		return nil, nil, err
	}
	s, err := driveWriteTarget(ctx, d)
	if err != nil {
		return nil, nil, err
	} else if s != nil {
		defer s.Close()
	}
	rev, f, err := OpenDocRevision(ctx, doc, revisionID)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	site := siteDriveLimits(ctx, d, docs.KindDoc)
	limits, err := driveOverride(ctx, d, docs.KindDoc, site)
	if err != nil {
		return nil, nil, err
	}
	blob, err := stageDocBlob(d.Scope(), docs.KindDoc, doc.Name, f, rev.Size, limits.File)
	if err != nil {
		return nil, nil, err
	}
	opts := PutDocOptions{BaseRevisionID: baseRevisionID, DocID: doc.ID}
	if s != nil {
		opts.restoring = revisionID
		return putShareDoc(ctx, d, w, s, doc.Path(), opts, blob, limits)
	}
	return commitDocRevision(ctx, d, w, docs.KindDoc, doc.Path(), opts, blob, site)
}

// DeleteDoc moves a Drive doc to Deleted files, or deletes an artifact with its revisions. Their blobs go once that
// commits, with an admin notice for any that won't.
func DeleteDoc(ctx context.Context, d Drive, w DocWriter, docID int64) error {
	return deleteDoc(ctx, d, w, docID, false, nil)
}

// DeleteDocExpecting deletes a doc as DeleteDoc, only while revisionID is still its latest revision, or refuses
// (ErrDocConflict).
func DeleteDocExpecting(ctx context.Context, d Drive, w DocWriter, docID, revisionID int64) error {
	return deleteDoc(ctx, d, w, docID, false, latestRevisionIs(revisionID))
}

// DocFolderPrint fingerprints a folder's docs, each by ID, latest revision and path, so a change to any of them, or a
// doc added or gone, changes it.
func DocFolderPrint(list []*anorak_model.Doc) string {
	keys := make([]string, len(list))
	for i, d := range list {
		keys[i] = fmt.Sprintf("%d:%d:%s", d.ID, d.LatestRevisionID, d.LowerPath)
	}
	slices.Sort(keys)
	sum := sha256.Sum256([]byte(strings.Join(keys, "\n")))
	return hex.EncodeToString(sum[:])
}

// DeleteDocAt deletes a doc for good, only while it is still at lowerPath with revisionID as its latest revision, or
// refuses (ErrDocConflict): a move to another Drive that copied that revision there deletes nothing newer, and keeps no
// second copy in Deleted files.
func DeleteDocAt(ctx context.Context, d Drive, w DocWriter, docID, revisionID int64, lowerPath string) error {
	return deleteDoc(ctx, d, w, docID, true, func(doc *anorak_model.Doc) error {
		if doc.LatestRevisionID != revisionID || doc.LowerPath != lowerPath {
			return ErrDocConflict
		}
		return nil
	})
}

func deleteDoc(ctx context.Context, d Drive, w DocWriter, docID int64, forGood bool, check func(*anorak_model.Doc) error) error {
	if s, err := driveFileTarget(ctx, d, docID); err != nil {
		return err
	} else if s != nil {
		defer s.Close()
		return deleteShareDoc(ctx, d, w, s, docID, forGood, check)
	}
	var paths []string
	var doc *anorak_model.Doc
	scope, signaled := d.Scope(), false
	err := globallock.LockAndDo(ctx, scope.LockKey(), func(ctx context.Context) error {
		if d.Repo != nil { // the revisions' events first, as a delete takes what they'd be written from
			if a, err := anorak_model.GetDoc(ctx, scope, docID); err == nil && a != nil && a.Kind == docs.KindArtifact && !ownArtifact(w, a) {
				owedArtifactEventsLocked(context.WithoutCancel(ctx), d.Repo, a.TaskID)
			}
		}
		err := db.WithTx(ctx, func(ctx context.Context) error {
			saved, w, err := reloadDocWriter(ctx, d, w)
			if err != nil {
				return err
			}
			if doc, err = anorak_model.GetDoc(ctx, scope, docID); err != nil {
				return err
			} else if doc == nil || doc.Kind == docs.KindBin {
				return ErrDocNotExist
			}
			if err := checkDocWriter(ctx, saved, w, doc.Kind, doc, true); err != nil {
				return err
			}
			if doc.Kind == docs.KindDoc {
				if err := checkDriveOnServer(ctx, scope); err != nil {
					return err
				}
			}
			if check != nil {
				if err := check(doc); err != nil {
					return err
				}
			}
			if signaled, err = recordDriveChanges(ctx, saved, w, driveChange(doc, "deleted")); err != nil {
				return err
			}
			if doc.Kind == docs.KindDoc && !forGood {
				return binDocs(ctx, w, "", []*anorak_model.Doc{doc})
			}
			paths, err = anorak_model.DeleteDocRows(ctx, doc)
			return err
		})
		if err == nil && doc.Kind == docs.KindArtifact && !ownArtifact(w, doc) {
			noteArtifactDeletedLocked(context.WithoutCancel(ctx), d.Repo, doc, w.Doer)
		}
		return err
	})
	if err != nil {
		return err
	}
	removeDocBlobsWithNotice(ctx, paths)
	pushDocSearch(doc)
	if signaled {
		noteDriveChange(d.Repo.ID)
	}
	return nil
}

// driveFileTarget is driveWriteTarget for a write to one doc: artifacts always stay on this server.
func driveFileTarget(ctx context.Context, d Drive, docID int64) (*share, error) {
	doc, err := anorak_model.GetDoc(ctx, d.Scope(), docID)
	if err != nil || doc == nil || doc.Kind != docs.KindDoc {
		return nil, err
	}
	return driveWriteTarget(ctx, d)
}

// ownArtifact reports whether the writer is the artifact's own task, which notes its artifacts itself.
func ownArtifact(w DocWriter, doc *anorak_model.Doc) bool {
	return w.Task != nil && w.Task.ID == doc.TaskID
}

// GetDoc returns the Drive's doc or artifact, or ErrDocNotExist. Callers check CanReadDocs for a repo's.
func GetDoc(ctx context.Context, d Drive, id int64) (*anorak_model.Doc, error) {
	doc, err := anorak_model.GetDoc(ctx, d.Scope(), id)
	if err == nil && doc == nil {
		err = ErrDocNotExist
	}
	return doc, err
}

// GetDocByPath returns the Drive's doc, or a task's artifact, at a path, or ErrDocNotExist.
func GetDocByPath(ctx context.Context, d Drive, kind docs.Kind, taskID int64, path string) (*anorak_model.Doc, error) {
	p, err := docs.NormalizePath(path)
	if err != nil {
		return nil, err
	}
	doc, err := anorak_model.GetDocByPath(ctx, d.Scope(), kind, taskID, p.Lower())
	if err == nil && doc == nil {
		err = ErrDocNotExist
	}
	return doc, err
}

// ListDocs lists the Drive's docs, or a repo's artifacts, by path.
func ListDocs(ctx context.Context, d Drive, opts anorak_model.ListDocsOptions) ([]*anorak_model.Doc, error) {
	opts.Scope = d.Scope()
	return anorak_model.ListDocs(ctx, opts)
}

// ListDocsUnder lists the Drive's docs under a folder, given as a lowercase path, at any depth: all of them for "".
func ListDocsUnder(ctx context.Context, d Drive, lowerFolder string) ([]*anorak_model.Doc, error) {
	if lowerFolder == "" {
		return anorak_model.ListDocs(ctx, anorak_model.ListDocsOptions{Scope: d.Scope(), Kind: docs.KindDoc})
	}
	around, err := anorak_model.ListDocsAround(ctx, d.Scope(), docs.KindDoc, 0, lowerFolder)
	if err != nil {
		return nil, err
	}
	under := around[:0]
	for _, d := range around {
		if strings.HasPrefix(d.LowerPath, lowerFolder+"/") {
			under = append(under, d)
		}
	}
	return under, nil
}

// ListDocRevisions lists a doc's kept revisions, newest first.
func ListDocRevisions(ctx context.Context, doc *anorak_model.Doc) ([]*anorak_model.DocRevision, error) {
	return anorak_model.ListDocRevisions(ctx, doc.ID)
}

// OpenDocRevision opens one of a doc's kept revisions for a reader, or answers ErrDocNotExist; a share file's earlier
// versions have no bytes (ErrDocNoContent). Opening a share file's latest revision drops its added or changed mark.
func OpenDocRevision(ctx context.Context, doc *anorak_model.Doc, revisionID int64) (*anorak_model.DocRevision, storage.Object, error) {
	rev, err := anorak_model.GetDocRevision(ctx, doc.ID, revisionID)
	if err != nil {
		return nil, nil, err
	} else if rev == nil {
		return nil, nil, ErrDocNotExist
	}
	f, err := openRevisionContent(ctx, doc, rev)
	if err != nil {
		return nil, nil, err
	}
	clearDocOutside(ctx, doc, rev)
	return rev, f, nil
}
