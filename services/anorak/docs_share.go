// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	secret_module "gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/typesniffer"
	"gitea.dev/modules/util"
	"gitea.dev/services/anorak/driveplace"

	"golang.org/x/sync/singleflight"
	"golang.org/x/text/unicode/norm"
)

// A Drive on a share (issue 1179, docs/anorak/design.md "Docs and
// artifacts"): its rows mirror the share. Each listing reads the share's folder first, outside the Drive's lock, then
// compares it with the rows under the lock in one transaction; a file whose version (token) differs gets a revision
// with no kept bytes (on_share). Only a complete listing, with each missing file checked once more, removes a row.

const (
	shareFlightTimeout = 2 * time.Minute
	shareSkippedMax    = 1000
	shareReadCheck     = 16 * 1024 * 1024 // a long read checks the file's version this often
)

var (
	ErrDocNoContent    = util.NewNotExistErrorf("This version isn't kept: it was the share's, which has changed since.")
	ErrDocShareChanged = util.NewAlreadyExistErrorf("This file is being changed on the share; try again.")

	openSharePlace = func(ctx context.Context, row *anorak_model.DriveStorage) (driveplace.Place, error) {
		cfg := driveplace.Config{Kind: row.Kind, Folder: row.Address, Protected: driveProtectedPaths()}
		if row.Kind == anorak_model.DriveStorageSMB {
			a, err := driveplace.ParseSMBAddress(row.Address, row.SubFolder)
			if err != nil {
				return nil, err
			}
			password := ""
			if row.PasswordEncrypted != "" {
				if password, err = secret_module.DecryptSecret(setting.SecretKey, row.PasswordEncrypted); err != nil {
					return nil, err
				}
			}
			cfg.SMB = driveplace.SMBConfig{Address: a, User: row.UserName, Password: password}
		}
		return driveplace.Open(ctx, driveplace.Key{ID: row.ID, Version: row.Version}, cfg)
	}

	shareFlight singleflight.Group
)

// ShareError is a Drive's share that couldn't be read: it didn't answer, it refused the login, or it answered with
// an error. Its text is what any reader may see; the detail is on the storage row for its managers.
type ShareError struct {
	Err error // the place's sorted error
}

func (e *ShareError) Error() string { return driveplace.Message(e.Err) }

func (e *ShareError) Unwrap() error { return e.Err }

// Reason is why the share can't be read, in a few words for an agent.
func (e *ShareError) Reason() string {
	switch driveplace.Kind(e.Err) {
	case driveplace.ErrLoginRefused:
		return "the share refused the login"
	case driveplace.ErrOther:
		return "the share answered with an error"
	}
	return "it doesn't answer"
}

// AgentMessage is what an agent reading the Drive is told.
func (e *ShareError) AgentMessage() string {
	return "This Drive's share can't be reached (" + e.Reason() + "). Its files show again once it answers."
}

// ShareSkip is a name on the share the Drive doesn't show, and why.
type ShareSkip struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// DriveShareSkipped is the names the Drive's share has that it doesn't show, as the last listings found them.
func DriveShareSkipped(row *anorak_model.DriveStorage) []ShareSkip {
	var list []ShareSkip
	if row != nil && row.Skipped != "" {
		if err := json.Unmarshal([]byte(row.Skipped), &list); err != nil {
			log.Warn("%s drive storage %d: skipped list: %v", logPrefix, row.ID, err)
		}
	}
	return list
}

// share is a Drive's share as one call reads it.
type share struct {
	row   *anorak_model.DriveStorage
	place driveplace.Place
}

func (s *share) Close() { _ = s.place.Close() }

// openDriveShare opens the Drive's share, nil when the Drive is on this server. A share it can't open sets the
// storage row's state and answers a *ShareError.
func openDriveShare(ctx context.Context, scope anorak_model.DocScope) (*share, error) {
	row, err := anorak_model.GetDriveStorage(ctx, scope)
	if err != nil || !row.FilesOnShare() { // while its files are copied onto the share, they are still here
		return nil, err
	}
	if v, ok := shareDown.Load(row.ID); ok {
		if failed, ok := v.(shareFailure); ok && time.Now().Before(failed.until) {
			return nil, &ShareError{Err: failed.err} // answered at once rather than waiting on it again
		}
	}
	p, err := openSharePlace(ctx, row)
	if err != nil {
		return nil, noteShareError(ctx, row, err)
	}
	return &share{row: row, place: p}, nil
}

// shareDown keeps, by storage row, a share that just didn't answer or refused the login, so the pages that read it
// meanwhile answer at once; a check (Check now, the background walk) asks it again.
var shareDown sync.Map

type shareFailure struct {
	err   error
	until time.Time
}

const shareDownFor = 30 * time.Second

// noteShareError records why the share couldn't be read, when it didn't answer or refused the login, and answers
// the error readers get. A caller that gave up says nothing about the share.
func noteShareError(ctx context.Context, row *anorak_model.DriveStorage, err error) error {
	kind := driveplace.Kind(err)
	switch kind {
	case driveplace.ErrNotFound:
		return ErrDocNotExist
	case driveplace.ErrChanged:
		return ErrDocShareChanged
	case driveplace.ErrUnreachable, driveplace.ErrLoginRefused:
		state := util.Iif(kind == driveplace.ErrUnreachable, anorak_model.DriveStorageUnreachable, anorak_model.DriveStorageLoginRefused)
		if ctx.Err() == nil {
			shareDown.Store(row.ID, shareFailure{err: err, until: time.Now().Add(shareDownFor)})
		}
		if ctx.Err() == nil && shareStateKept(row) && (row.State != state || row.LastError != err.Error()) {
			row.State, row.LastError = state, err.Error()
			if _, err := anorak_model.UpdateDriveStorageCols(context.WithoutCancel(ctx), row, "state", "last_error"); err != nil {
				log.Error("%s drive storage %d: note its state: %v", logPrefix, row.ID, err)
			}
		}
	}
	return &ShareError{Err: err}
}

// noteShareOK records that the share answered again.
func noteShareOK(ctx context.Context, row *anorak_model.DriveStorage) {
	shareDown.Delete(row.ID)
	if row.State == anorak_model.DriveStorageOK || !shareStateKept(row) {
		return
	}
	row.State, row.LastError, row.LastOKUnix = anorak_model.DriveStorageOK, "", timeutil.TimeStampNow()
	if _, err := anorak_model.UpdateDriveStorageCols(context.WithoutCancel(ctx), row, "state", "last_error", "last_ok_unix"); err != nil {
		log.Error("%s drive storage %d: note its state: %v", logPrefix, row.ID, err)
	}
}

// shareStateKept reports whether reads set the row's state: not while a copy to or from the share owns it.
func shareStateKept(row *anorak_model.DriveStorage) bool {
	return row.State == anorak_model.DriveStorageOK || row.State == anorak_model.DriveStorageUnreachable || row.State == anorak_model.DriveStorageLoginRefused
}

func shareTokenJSON(t driveplace.Token) string {
	b, _ := json.Marshal(t)
	return string(b)
}

// shareEntry is a file or folder on the share the Drive shows: path is the Drive's, in NFC with the share's case, and
// spelled the share's own.
type shareEntry struct {
	driveplace.Entry
	path    docs.Path
	spelled string
}

// newShareEntry is the share's entry at the path spelled.
func newShareEntry(e driveplace.Entry, spelled string) (shareEntry, error) {
	p, err := docs.NormalizePath(spelled)
	e.Name = path.Base(spelled)
	return shareEntry{Entry: e, path: p, spelled: spelled}, err
}

// shareKey is how the Drive tells a name or path of the share from another: NFC and lowercase, as its lower paths.
func shareKey(s string) string { return strings.ToLower(norm.NFC.String(s)) }

// spelledCol is what share_spelled keeps for the Drive's path p spelled so on the share: "" when it is p itself.
func spelledCol(p docs.Path, spelled string) string {
	return util.Iif(spelled == p.String(), "", spelled)
}

// setDocSharePath points a doc at the share's file at spelled, its Drive path being that in NFC. Its columns are
// docSharePathCols.
func setDocSharePath(doc *anorak_model.Doc, spelled string) error {
	p, err := docs.NormalizePath(spelled)
	if err != nil {
		return err
	}
	doc.Folder, doc.Name, doc.LowerPath, doc.ShareSpelled = p.Folder, p.Name, p.Lower(), spelledCol(p, spelled)
	return nil
}

var docSharePathCols = []string{"folder", "name", "lower_path", "share_spelled"}

// spelledFolder is the folder of a Drive path (as many segments) as the share's path spelled spells it.
func spelledFolder(spelled, folder string) string {
	return strings.Join(strings.Split(spelled, "/")[:strings.Count(folder, "/")+1], "/")
}

// twinBy says how two names the Drive takes as one differ.
func twinBy(a, b string) string {
	switch {
	case norm.NFC.String(a) == norm.NFC.String(b):
		return "its Unicode form" // é as one character or as e and an accent, which macOS writes
	case strings.EqualFold(a, b):
		return "case"
	}
	return "case and Unicode form"
}

// classifyShareFolder sorts a folder's names, folder as the share spells it, by bytes into the files and folders the
// Drive shows and the ones it skips; client clutter and Anorak's own temp files are left out without a word. Of two
// names that differ only by case or Unicode form, the later one is skipped.
func classifyShareFolder(folder string, list []driveplace.Entry) (files, dirs []shareEntry, skipped []ShareSkip) {
	slices.SortFunc(list, func(a, b driveplace.Entry) int { return strings.Compare(a.Name, b.Name) })
	seen := map[string]string{}
	for _, e := range list {
		if docs.IsJunkName(e.Name) || strings.HasPrefix(e.Name, ".anorak-") {
			continue
		}
		full := path.Join(folder, e.Name)
		var p docs.Path
		reason := ""
		switch {
		case e.Kind == driveplace.KindLink:
			reason = "it's a link"
		case e.Kind == driveplace.KindSpecial:
			reason = "it isn't a file or a folder"
		case !utf8.ValidString(e.Name):
			reason = "its name isn't valid UTF-8"
		default:
			var err error
			if p, err = docs.NormalizePath(full); err != nil {
				reason = "the Drive can't take its name: " + strings.TrimPrefix(err.Error(), docs.ErrPath.Error()+": ")
			} else if other, ok := seen[shareKey(e.Name)]; ok {
				reason = "its name differs from " + other + " only by " + twinBy(other, e.Name)
			}
		}
		if reason != "" {
			skipped = append(skipped, ShareSkip{Path: strings.ToValidUTF8(full, "�"), Reason: reason})
			continue
		}
		seen[shareKey(e.Name)] = e.Name
		if e.Kind == driveplace.KindDir {
			dirs = append(dirs, shareEntry{Entry: e, path: p, spelled: full})
		} else {
			files = append(files, shareEntry{Entry: e, path: p, spelled: full})
		}
	}
	return files, dirs, skipped
}

// shareListing is one folder of a share as a reconcile read it.
type shareListing struct {
	folder   string   // as the share spells it, which in NFC is the Drive's
	folders  []string // the folders right in it, as the share spells them, empty ones too
	files    int      // the files it showed
	skipped  []ShareSkip
	complete bool // every file was compared: not capped
}

// reconcileShareFolder reads one folder of the Drive's share, "" for its top, and brings its rows in line with it,
// answering what it found; nil for a Drive on this server. limit caps the files it compares (-1 for all): a capped
// listing removes nothing. Calls for the same folder at once share one run, which goes on when a caller gives up.
func reconcileShareFolder(ctx context.Context, d Drive, folder string, limit int) (*shareListing, error) {
	return reconcileShareFolderAt(ctx, d, folder, false, limit)
}

// reconcileShareFolderAt is reconcileShareFolder for a folder as the Drive names it, or with spelled as a listing of
// its parent spelled it.
func reconcileShareFolderAt(ctx context.Context, d Drive, folder string, spelled bool, limit int) (*shareListing, error) {
	lower, err := lowerFolder(folder)
	if err != nil {
		return nil, err
	}
	row, err := anorak_model.GetDriveStorage(ctx, d.Scope())
	if err != nil || !row.FilesOnShare() || row.Copying() && !isCopyWalk(ctx) { // a copy leaves the rows as they are
		return nil, err
	}
	key := fmt.Sprintf("%d:%d:%t:%s", row.ID, limit, spelled, lower)
	ch := shareFlight.DoChan(key, func() (any, error) {
		runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shareFlightTimeout)
		defer cancel()
		s, err := openDriveShare(runCtx, d.Scope())
		if err != nil {
			return nil, err
		} else if s == nil {
			return nil, ErrDocNotExist // switched back meanwhile
		}
		defer s.Close()
		return reconcileShareFolderNow(runCtx, d, s, folder, spelled, limit)
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		listing, _ := res.Val.(*shareListing)
		return listing, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func lowerFolder(folder string) (string, error) {
	if strings.Trim(folder, "/") == "" {
		return "", nil
	}
	p, err := docs.NormalizePath(folder)
	return p.Lower(), err
}

// spellShareFolder is a Drive folder as the share spells it: each segment the folder a listing of its parent shows
// for it, so never a twin the listings skip. Segments the share doesn't have keep the Drive's spelling (NFC), and missing
// counts them; a file in the way is ErrDocFolderClash.
func spellShareFolder(ctx context.Context, place driveplace.Place, folder string) (spelled string, missing int, err error) {
	segs := strings.Split(folder, "/")
	for i, seg := range segs {
		entries, err := place.List(ctx, spelled)
		if err != nil && (i == 0 || driveplace.Kind(err) != driveplace.ErrNotFound) { // not found: removed since its parent was read
			return "", 0, err
		}
		files, dirs, _ := classifyShareFolder(spelled, entries)
		same := func(e shareEntry) bool { return shareKey(e.Name) == shareKey(seg) }
		if k := slices.IndexFunc(dirs, same); k >= 0 {
			spelled = dirs[k].spelled
			continue
		} else if slices.ContainsFunc(files, same) {
			return "", 0, ErrDocFolderClash
		}
		return path.Join(spelled, norm.NFC.String(strings.Join(segs[i:], "/"))), len(segs) - i, nil
	}
	return spelled, 0, nil
}

// resolveShareFolder lists a folder of the share, answering the share's spelling of it. spelled says the folder is
// already that, from a listing of its parent; a Drive path is found segment by segment (spellShareFolder).
func resolveShareFolder(ctx context.Context, s *share, folder string, spelled bool) (string, []driveplace.Entry, error) {
	dir := strings.Trim(folder, "/")
	if dir != "" {
		p, err := docs.NormalizePath(dir)
		if err != nil {
			return "", nil, err
		}
		if !spelled {
			var missing int
			if dir, missing, err = spellShareFolder(ctx, s.place, p.String()); errors.Is(err, ErrDocFolderClash) || missing > 0 {
				return "", nil, driveplace.NewError(driveplace.ErrNotFound, "no folder "+p.String())
			} else if err != nil {
				return "", nil, err
			}
		}
	}
	list, err := s.place.List(ctx, dir)
	return dir, list, err
}

// shareGone is a row a listing didn't have, checked once more on the share: path is the file, or the folder the
// listing no longer has with the row under it.
type shareGone struct {
	doc  *anorak_model.Doc
	path string
}

func reconcileShareFolderNow(ctx context.Context, d Drive, s *share, folder string, spelled bool, limit int) (*shareListing, error) {
	scope := d.Scope()
	// Anorak's changes from here on name paths this listing may have read halfway, which it leaves to the next one; the
	// run's deadline (shareFlightTimeout, lock wait included) keeps it within the journal's 10 minutes
	last, pendingThen, err := anorak_model.DriveShareChangeMark(ctx, s.row.ID)
	if err != nil {
		return nil, err
	}
	lower, err := lowerFolder(folder)
	if err != nil {
		return nil, err
	}
	before, err := anorak_model.ListDocsInFolder(ctx, scope, docs.KindDoc, 0, lower)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]int64, len(before)) // each row's latest revision before the listing
	for _, doc := range before {
		seen[doc.LowerPath] = doc.LatestRevisionID
	}
	dir, list, err := resolveShareFolder(ctx, s, folder, spelled)
	if err != nil {
		return nil, noteShareError(ctx, s.row, err)
	}
	noteShareOK(ctx, s.row)
	files, dirs, skipped := classifyShareFolder(dir, list)
	listing := &shareListing{folder: dir, skipped: skipped, complete: limit < 0 || len(files) <= limit}
	if !listing.complete {
		files = files[:limit]
	}
	listing.files = len(files)
	for _, e := range dirs {
		listing.folders = append(listing.folders, e.Name)
	}

	var gone []shareGone
	if listing.complete { // what the listing lacks is checked on the share before anything goes, outside the lock
		if gone, err = shareGoneRows(ctx, s, scope, lower, dir, files, dirs); err != nil {
			return nil, err
		}
	}
	var changed []*anorak_model.Doc
	var blobs []string
	signaled := false
	op := &shareOp{d: d, s: s}
	err = globallock.LockAndDo(ctx, scope.LockKey(), func(ctx context.Context) error {
		never, err := op.settle(ctx)
		if err != nil {
			return err
		}
		pendingThen = slices.DeleteFunc(pendingThen, func(id int64) bool { return never.Contains(id) }) // never made: what this listing read there stands
		return db.WithTx(ctx, func(ctx context.Context) error {
			row, err := anorak_model.GetDriveStorage(ctx, scope)
			if err != nil {
				return err
			} else if row == nil || row.ID != s.row.ID || row.Copying() && !isCopyWalk(ctx) {
				return ErrDocNotExist // switched back meanwhile, or a copy began
			}
			d, err := reloadShareDrive(ctx, d)
			if err != nil {
				return err
			}
			since, err := anorak_model.ListDriveShareChangesSince(ctx, row.ID, last, pendingThen)
			if err != nil {
				return err
			}
			touched := newShareTouched(since)
			var changes []*anorak_model.DriveChange
			for _, g := range gone {
				if touched.has(g.doc.LowerPath) {
					continue
				}
				doc, change, paths, err := removeShareDoc(ctx, scope, g.doc)
				if err != nil {
					return err
				} else if doc != nil {
					changed, changes, blobs = append(changed, doc), append(changes, change), append(blobs, paths...)
				}
			}
			here, err := anorak_model.ListDocsInFolder(ctx, scope, docs.KindDoc, 0, lower)
			if err != nil {
				return err
			}
			byLower := make(map[string]*anorak_model.Doc, len(here))
			for _, doc := range here {
				byLower[doc.LowerPath] = doc
			}
			for _, f := range files {
				was := byLower[f.path.Lower()]
				if latestRevisionID(was) != seen[f.path.Lower()] || touched.has(f.path.Lower()) {
					continue // recorded meanwhile from a later look at the share, or changed by Anorak, which this listing may predate
				}
				doc, change, pruned, err := applyShareFile(ctx, d, was, f)
				if errors.Is(err, ErrDocExists) || errors.Is(err, ErrDocFolderClash) {
					listing.skipped = append(listing.skipped, ShareSkip{Path: f.spelled, Reason: "a file or folder in the Drive has the same path"})
					continue
				} else if err != nil {
					return err
				}
				if doc != nil {
					changed = append(changed, doc)
				}
				if change != nil {
					changes = append(changes, change)
				}
				blobs = append(blobs, pruned...)
			}
			if signaled, err = recordShareChanges(ctx, d, row, changes...); err != nil {
				return err
			}
			return saveShareSkipped(ctx, row, lower, dirs, listing.skipped)
		})
	})
	op.finish(ctx)
	if err != nil {
		return nil, err
	}
	removeDocBlobsWithNotice(ctx, blobs)
	pushDocSearch(changed...)
	if signaled {
		noteDriveChange(d.Repo.ID)
	}
	return listing, nil
}

func latestRevisionID(doc *anorak_model.Doc) int64 {
	if doc == nil {
		return 0
	}
	return doc.LatestRevisionID
}

// shareGoneRows finds the rows right in a folder (dir, as the share spells it) that its complete listing doesn't have,
// and the rows under its subfolders that the listing no longer has, each checked once more with a Stat, as a listing
// can drop names without an error: only a path the share says isn't there, or is no longer a file (a folder), counts
// as gone. A row the share spells under another folder than dir is gone without one when that folder is a twin of
// dir the listings skip, not dir itself by another spelling (sameShareFolder).
func shareGoneRows(ctx context.Context, s *share, scope anorak_model.DocScope, lower, dir string, files, dirs []shareEntry) ([]shareGone, error) {
	have, folders := map[string]bool{}, map[string]bool{}
	for _, f := range files {
		have[f.path.Lower()] = true
	}
	for _, d := range dirs {
		folders[d.path.Lower()] = true
	}
	var under []*anorak_model.Doc
	var err error
	if lower == "" {
		under, err = anorak_model.ListDocs(ctx, anorak_model.ListDocsOptions{Scope: scope, Kind: docs.KindDoc})
	} else {
		under, err = anorak_model.ListDocsAround(ctx, scope, docs.KindDoc, 0, lower)
	}
	if err != nil {
		return nil, err
	}
	prefix := util.Iif(lower == "", "", lower+"/")
	var gone []shareGone
	checked := map[string]bool{} // a missing folder's answer, by its lowercase path
	twins := map[string]bool{}   // by a row's spelling of dir: another folder the listings skip
	for _, doc := range under {
		rest, ok := strings.CutPrefix(doc.LowerPath, prefix)
		if !ok || rest == "" {
			continue
		}
		if dir != "" && !strings.HasPrefix(doc.SharePath(), dir+"/") {
			at := spelledFolder(doc.SharePath(), dir)
			if _, ok := twins[at]; !ok {
				same, err := sameShareFolder(ctx, s, dir, at)
				twins[at] = err == nil && !same // unsure: the Stat below decides
			}
			if twins[at] {
				gone = append(gone, shareGone{doc: doc, path: doc.SharePath()})
				continue
			}
		}
		top, _, inFolder := strings.Cut(rest, "/")
		if !inFolder {
			if have[doc.LowerPath] {
				continue
			}
			if goneOnShare(ctx, s, doc.SharePath(), false) {
				gone = append(gone, shareGone{doc: doc, path: doc.SharePath()})
			}
			continue
		}
		sub := prefix + top
		if folders[sub] {
			continue
		}
		if _, ok := checked[sub]; !ok {
			checked[sub] = goneOnShare(ctx, s, spelledFolder(doc.SharePath(), sub), true)
		}
		if checked[sub] {
			gone = append(gone, shareGone{doc: doc, path: sub})
		}
	}
	return gone, nil
}

// errShareFolderUnsure is two spellings of a folder the share can't tell apart from twins: it gives no file IDs.
var errShareFolderUnsure = errors.New("the share gives no file IDs to tell the folders apart")

// sameShareFolder reports whether the share's paths a and b are one folder, as on a share ignoring case, by their
// file IDs. Two folders, or b not one, are false; an error, or a share without file IDs, says nothing.
func sameShareFolder(ctx context.Context, s *share, a, b string) (bool, error) {
	ea, err := s.place.Stat(ctx, a)
	if err != nil {
		return false, err
	}
	eb, err := s.place.Stat(ctx, b)
	if err != nil {
		return false, err
	} else if !ea.Dir || !eb.Dir {
		return false, nil
	} else if ea.Token.FileID == "" || eb.Token.FileID == "" {
		return false, errShareFolderUnsure
	}
	return ea.Token.FileID == eb.Token.FileID, nil
}

// goneOnShare reports whether the share says a file (or with dir a folder) isn't at p: an error other than not found
// says nothing, so nothing goes.
func goneOnShare(ctx context.Context, s *share, p string, dir bool) bool {
	e, err := s.place.Stat(ctx, p)
	if err != nil {
		return driveplace.Kind(err) == driveplace.ErrNotFound
	}
	return e.Dir != dir || !dir && e.Kind != driveplace.KindFile
}

// reloadShareDrive reads the Drive's repo or person again in the transaction.
func reloadShareDrive(ctx context.Context, d Drive) (Drive, error) {
	if d.Person != nil {
		u, err := user_model.GetUserByID(ctx, d.Person.ID)
		if err != nil {
			return d, err
		}
		return PersonalDrive(u), nil
	}
	repo, err := repo_model.GetRepositoryByID(ctx, d.Repo.ID)
	if err != nil {
		return d, err
	}
	return RepoDrive(repo), nil
}

// removeShareDoc takes a file gone from the share out of the Drive, in the caller's transaction under its lock: to
// Deleted files when Anorak keeps a version of it (deleted on the share, by nobody), else for good. A row that
// changed since the listing was checked stays, for the next listing. It answers the doc and change when it went.
func removeShareDoc(ctx context.Context, scope anorak_model.DocScope, was *anorak_model.Doc) (*anorak_model.Doc, *anorak_model.DriveChange, []string, error) {
	doc, err := anorak_model.GetDoc(ctx, scope, was.ID)
	if err != nil || doc == nil || doc.Kind != docs.KindDoc || doc.LowerPath != was.LowerPath || doc.LatestRevisionID != was.LatestRevisionID {
		return nil, nil, nil, err
	}
	change := driveChange(doc, "deleted")
	revisions, err := anorak_model.ListDocRevisions(ctx, doc.ID)
	if err != nil {
		return nil, nil, nil, err
	}
	kept := slices.IndexFunc(revisions, func(r *anorak_model.DocRevision) bool { return r.Stored() })
	if kept < 0 {
		paths, err := anorak_model.DeleteDocRows(ctx, doc)
		return doc, change, paths, err
	}
	// what Deleted files shows and restores is the latest kept version: the share's later ones are gone with it
	paths, err := anorak_model.DeleteDocRevisions(ctx, revisions[:kept])
	if err != nil {
		return nil, nil, nil, err
	}
	latest := revisions[kept]
	doc.LatestRevisionID, doc.Revisions, doc.Size, doc.MediaType = latest.ID, latest.Number, latest.Size, latest.MediaType
	doc.Kind, doc.LowerPath, doc.DeletedUnix, doc.DeleterID, doc.DeleterTaskID = docs.KindBin, doc.BinPath(), timeutil.TimeStampNow(), 0, 0
	doc.DeleteGroup, doc.DeletedFolder, doc.DeletedOnShare, doc.ShareToken, doc.Outside = doc.ID, "", true, "", anorak_model.DocOutsideNone
	doc.ShareSpelled = ""
	if _, err := db.GetEngine(ctx).ID(doc.ID).NoAutoTime().Cols("latest_revision_id", "revisions", "size", "media_type", "kind", "lower_path",
		"deleted_unix", "deleter_id", "deleter_task_id", "delete_group", "deleted_folder", "deleted_on_share", "share_token", "outside", "share_spelled").Update(doc); err != nil {
		return nil, nil, nil, err
	}
	return doc, change, paths, anorak_model.MarkDocSearchDeleted(ctx, doc.ID)
}

// applyShareFile brings one file's row in line with the share, in the caller's transaction under the Drive's lock: a
// new row, a revision for a new version, or the share's spelling of its name. It answers the doc when its search
// entry needs a refresh, and the change triggers see.
func applyShareFile(ctx context.Context, d Drive, doc *anorak_model.Doc, f shareEntry) (*anorak_model.Doc, *anorak_model.DriveChange, []string, error) {
	token := shareTokenJSON(f.Token)
	if doc == nil {
		lower := f.path.Lower()
		if err := checkDocPaths(ctx, d.Scope(), docs.KindDoc, 0, lower, []string{lower}, nil); err != nil {
			return nil, nil, nil, err
		}
		doc = &anorak_model.Doc{
			OwnerID: d.ownerID(), RepoID: d.repoID(), Kind: docs.KindDoc, Folder: f.path.Folder, Name: f.path.Name, LowerPath: lower,
			MediaType: docs.TypeFromName(f.Name), Outside: anorak_model.DocOutsideAdded, ShareSpelled: spelledCol(f.path, f.spelled),
		}
		if err := db.Insert(ctx, doc); err != nil {
			return nil, nil, nil, err
		}
		if err := addShareRevision(ctx, doc, f, token); err != nil {
			return nil, nil, nil, err
		}
		return doc, driveChange(doc, "uploaded"), nil, nil
	}
	var change *anorak_model.DriveChange
	if doc.SharePath() != f.spelled { // renamed on the share by case, or written in another Unicode form
		if doc.Path() != f.path {
			change = driveChange(doc, "moved")
			change.OldPath = doc.Path().String()
			change.Path = f.path.String()
		}
		doc.Folder, doc.Name, doc.ShareSpelled = f.path.Folder, f.path.Name, spelledCol(f.path, f.spelled)
		if _, err := db.GetEngine(ctx).ID(doc.ID).Cols("folder", "name", "share_spelled").Update(doc); err != nil {
			return nil, nil, nil, err
		}
	}
	if doc.ShareToken == token {
		if change != nil {
			return doc, change, nil, bumpDocSearch(ctx, doc)
		}
		return nil, nil, nil, nil
	}
	doc.Outside = anorak_model.DocOutsideChanged
	if err := addShareRevision(ctx, doc, f, token); err != nil {
		return nil, nil, nil, err
	}
	pruned, err := pruneDocRevisions(ctx, doc)
	if err != nil {
		return nil, nil, nil, err
	}
	if change == nil {
		change = driveChange(doc, "changed")
	}
	return doc, change, pruned, nil
}

// addShareRevision records the share's version of a file as the doc's latest revision, with no bytes kept, and bumps
// its search entry, which also reads its type from its content.
func addShareRevision(ctx context.Context, doc *anorak_model.Doc, f shareEntry, token string) error {
	rev := &anorak_model.DocRevision{
		OwnerID: doc.OwnerID, RepoID: doc.RepoID, DocID: doc.ID, Number: doc.Revisions + 1, Size: f.Size, MediaType: doc.MediaType,
		StoragePath: anorak_model.ShareRevisionPath(doc.ID, doc.Revisions+1), Content: anorak_model.DocContentOnShare,
	}
	if err := db.Insert(ctx, rev); err != nil {
		return err
	}
	doc.Size, doc.LatestRevisionID, doc.Revisions, doc.ShareToken = rev.Size, rev.ID, rev.Number, token
	if _, err := db.GetEngine(ctx).ID(doc.ID).Cols("size", "latest_revision_id", "revisions", "share_token", "outside").Update(doc); err != nil {
		return err
	}
	return bumpDocSearch(ctx, doc)
}

// recordShareChanges records changes found on the share as Drive events, in the reconcile's transaction, by the
// person who connected the share; the flush checks they may still write when it sends a run. Comparing versions
// under the lock is what keeps a change found twice (a page load and the background check) from firing twice.
func recordShareChanges(ctx context.Context, d Drive, row *anorak_model.DriveStorage, changes ...*anorak_model.DriveChange) (bool, error) {
	if len(changes) == 0 || d.Person != nil || !driveSignalsOn.Load() {
		return false, nil
	}
	if has, err := anorak_model.HasEventTrigger(ctx, d.Repo.ID, driveEvent); err != nil || !has {
		return false, err
	}
	for _, c := range changes {
		c.RepoID, c.DoerID, c.OnShare = d.Repo.ID, row.ConnectedByID, true
	}
	return true, db.Insert(ctx, changes)
}

// saveShareSkipped keeps the storage row's list of skipped names current for one folder: its own entries are
// replaced, and those under folders it no longer has go.
func saveShareSkipped(ctx context.Context, row *anorak_model.DriveStorage, lower string, dirs []shareEntry, found []ShareSkip) error {
	folders := map[string]bool{}
	for _, d := range dirs {
		folders[d.path.Lower()] = true
	}
	was := DriveShareSkipped(row)
	list := make([]ShareSkip, 0, len(was)+len(found))
	for _, s := range was {
		parent := skippedParent(s)
		switch {
		case parent == lower:
			continue
		case lower == "" || strings.HasPrefix(parent, lower+"/"):
			rest := strings.TrimPrefix(parent, util.Iif(lower == "", "", lower+"/"))
			top, _, _ := strings.Cut(rest, "/")
			if !folders[path.Join(lower, top)] {
				continue // under a folder that's gone
			}
		}
		list = append(list, s)
	}
	list = append(list, found...)
	slices.SortFunc(list, func(a, b ShareSkip) int { return strings.Compare(a.Path, b.Path) })
	list = slices.CompactFunc(list, func(a, b ShareSkip) bool { return a.Path == b.Path })
	list = list[:min(len(list), shareSkippedMax)]
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		b = nil
	}
	if string(b) == row.Skipped {
		return nil
	}
	row.Skipped = string(b)
	_, err = anorak_model.UpdateDriveStorageCols(ctx, row, "skipped")
	return err
}

// skippedParent is the lowercase Drive path of the folder a skipped name is in, a folder the listing showed.
func skippedParent(s ShareSkip) string {
	if parent := path.Dir(s.Path); parent != "." {
		return lowerSharePath(parent)
	}
	return ""
}

// DriveFolderList is one folder of a Drive as a listing shows it.
type DriveFolderList struct {
	Docs    []*anorak_model.Doc // the Drive's files under the folder, at any depth
	Share   bool                // the Drive is on a share
	Listed  bool                // the share has the folder, and it was read now
	Folders []string            // on a share, the folders right in it, empty ones too
	Skipped []ShareSkip         // on a share, the names right in it the Drive doesn't show
}

// ListDriveFolder lists a folder of the Drive, "" for its top, reading the share first for a Drive on one. A share
// that can't be read answers the rows as they last were, with a *ShareError.
func ListDriveFolder(ctx context.Context, d Drive, folder string) (*DriveFolderList, error) {
	lower, err := lowerFolder(folder)
	if err != nil {
		return nil, err
	}
	listing, err := reconcileShareFolder(ctx, d, folder, -1)
	shareErr, isShareErr := errors.AsType[*ShareError](err)
	if err != nil && !isShareErr && !errors.Is(err, ErrDocNotExist) {
		return nil, err
	}
	out := &DriveFolderList{Share: listing != nil || isShareErr, Listed: listing != nil}
	if listing != nil {
		here := lowerSharePath(listing.folder)
		for _, name := range listing.folders {
			out.Folders = append(out.Folders, norm.NFC.String(path.Join(listing.folder, name)))
		}
		for _, s := range listing.skipped {
			if skippedParent(s) == here {
				out.Skipped = append(out.Skipped, s)
			}
		}
	} else if !isShareErr {
		row, err := anorak_model.GetDriveStorage(ctx, d.Scope())
		if err != nil {
			return nil, err
		}
		out.Share = row.FilesOnShare()
	}
	if out.Docs, err = ListDocsUnder(ctx, d, lower); err != nil {
		return nil, err
	}
	if isShareErr {
		return out, shareErr
	}
	return out, nil
}

// ReadDriveFolder is what deleting a folder takes now: its files, those in the folders under it too, as a count and
// their DocFolderPrint. On a share it reads the folder and every folder under it first, so files nobody opened yet
// count too; capped says it stopped at SHARE_MAX_FILES, and the files past it stay on the share. seen is the folders
// under it that were read, relative to it, for DeleteDriveFolderAt.
func ReadDriveFolder(ctx context.Context, d Drive, folder string) (files int, folderPrint string, seen []string, capped bool, err error) {
	f, err := docs.NormalizePath(folder)
	if err != nil {
		return 0, "", nil, false, err
	}
	left := setting.AnorakDocs.ShareMaxFiles
	seen = []string{}
	err = readShareTree(ctx, d, f.String(), false, "", &left, &seen)
	if capped = errors.Is(err, errWalkCapped); err != nil && !capped {
		return 0, "", nil, false, err
	}
	around, err := anorak_model.ListDocsAround(ctx, d.Scope(), docs.KindDoc, 0, f.Lower())
	if err != nil {
		return 0, "", nil, false, err
	}
	under := docsUnder(around, f.Lower())
	return len(under), DocFolderPrint(under), seen, capped, nil
}

// readShareTree reads a folder of the Drive's share and the folders under it as listings do, comparing at most *left
// files, and adds each folder below the first it read to *seen as rel. A Drive on this server has nothing to read.
func readShareTree(ctx context.Context, d Drive, folder string, spelled bool, rel string, left *int, seen *[]string) error {
	listing, err := reconcileShareFolderAt(ctx, d, folder, spelled, *left)
	if errors.Is(err, ErrDocNotExist) || err == nil && listing == nil {
		return nil
	} else if err != nil {
		return err
	}
	if rel != "" {
		*seen = append(*seen, rel)
	}
	*left -= listing.files
	if !listing.complete {
		return errWalkCapped
	}
	for _, name := range listing.folders {
		if err := readShareTree(ctx, d, path.Join(listing.folder, name), true, path.Join(rel, name), left, seen); err != nil {
			return err
		}
	}
	return nil
}

// GetDriveFile is the Drive's file at a path, as GetDocByPath, after asking the share about it on a Drive on one: a
// new version there gets its revision first, a new or missing name has its folder read again. A share that can't be
// read answers the row as it last was (nil when it had none) with a *ShareError.
func GetDriveFile(ctx context.Context, d Drive, filePath string) (*anorak_model.Doc, error) {
	p, err := docs.NormalizePath(filePath)
	if err != nil {
		return nil, err
	}
	doc, err := anorak_model.GetDocByPath(ctx, d.Scope(), docs.KindDoc, 0, p.Lower())
	if err != nil {
		return nil, err
	}
	s, err := openDriveShare(ctx, d.Scope())
	if err != nil {
		return doc, err
	} else if s == nil {
		return docOrNotExist(doc)
	}
	defer s.Close()
	if s.row.Copying() { // copied back meanwhile: the rows stay as they are
		return docOrNotExist(doc)
	}
	sharePath := p.String()
	if doc != nil {
		sharePath = doc.SharePath()
	}
	e, err := s.place.Stat(ctx, sharePath)
	switch {
	case err == nil && e.Kind == driveplace.KindFile && doc != nil:
		noteShareOK(ctx, s.row)
		if doc.ShareToken == shareTokenJSON(e.Token) {
			return doc, nil
		}
		return reconcileShareDoc(ctx, d, s, doc, e)
	case err == nil && e.Kind == driveplace.KindDir && doc == nil:
		noteShareOK(ctx, s.row)
		return nil, ErrDocNotExist // a folder: the caller lists it
	case err != nil && driveplace.Kind(err) != driveplace.ErrNotFound:
		return doc, noteShareError(ctx, s.row, err)
	}
	// a new name, one gone or no longer a file, or another spelling: the folder's listing decides, or when the folder
	// itself isn't there, the listing of the nearest folder that is
	for folder := p.Folder; ; folder = docsParent(folder) {
		_, err := reconcileShareFolder(ctx, d, folder, -1)
		if _, ok := errors.AsType[*ShareError](err); ok {
			return doc, err
		} else if err != nil && !errors.Is(err, ErrDocNotExist) {
			return nil, err
		} else if err == nil || folder == "" {
			break
		}
	}
	doc, err = anorak_model.GetDocByPath(ctx, d.Scope(), docs.KindDoc, 0, p.Lower())
	if err != nil {
		return nil, err
	}
	return docOrNotExist(doc)
}

// docsParent is a folder's parent, "" at the top.
func docsParent(folder string) string {
	if parent, _, ok := strings.CutLast(folder, "/"); ok {
		return parent
	}
	return ""
}

func docOrNotExist(doc *anorak_model.Doc) (*anorak_model.Doc, error) {
	if doc == nil {
		return nil, ErrDocNotExist
	}
	return doc, nil
}

// reconcileShareDoc records a new version of one file found on the share, under the Drive's lock.
func reconcileShareDoc(ctx context.Context, d Drive, s *share, was *anorak_model.Doc, e driveplace.Entry) (*anorak_model.Doc, error) {
	var doc *anorak_model.Doc
	var pruned []string
	signaled := false
	scope := d.Scope()
	err := globallock.LockAndDo(ctx, scope.LockKey(), func(ctx context.Context) error {
		return db.WithTx(ctx, func(ctx context.Context) error {
			row, err := anorak_model.GetDriveStorage(ctx, scope)
			if err != nil {
				return err
			} else if row == nil || row.ID != s.row.ID || row.Copying() {
				return ErrDocNotExist // a copy began meanwhile: the rows stay as they are
			}
			if doc, err = anorak_model.GetDoc(ctx, scope, was.ID); err != nil {
				return err
			} else if doc == nil || doc.Kind != docs.KindDoc || doc.LowerPath != was.LowerPath {
				doc = nil
				return ErrDocNotExist
			} else if doc.LatestRevisionID != was.LatestRevisionID {
				return nil // recorded meanwhile from a later look at the share
			}
			d, err := reloadShareDrive(ctx, d)
			if err != nil {
				return err
			}
			f, err := newShareEntry(e, doc.SharePath())
			if err != nil {
				return err
			}
			changed, change, gone, err := applyShareFile(ctx, d, doc, f)
			if err != nil || change == nil {
				return err
			}
			pruned = gone
			doc = changed
			signaled, err = recordShareChanges(ctx, d, row, change)
			return err
		})
	})
	if err != nil {
		return nil, err
	}
	removeDocBlobsWithNotice(ctx, pruned)
	pushDocSearch(doc)
	if signaled {
		noteDriveChange(d.Repo.ID)
	}
	return doc, nil
}

// openRevisionContent opens a revision's bytes, the one helper every read of them goes through: a stored revision from
// storage.AnorakDocs, a share file's latest on_share revision from the share; an older on_share revision has none
// (ErrDocNoContent).
func openRevisionContent(ctx context.Context, doc *anorak_model.Doc, rev *anorak_model.DocRevision) (storage.Object, error) {
	switch {
	case rev.Stored():
		return storage.AnorakDocs.Open(rev.StoragePath)
	case doc.OnShare() && rev.ID == doc.LatestRevisionID:
		return openShareContent(ctx, doc)
	}
	return nil, ErrDocNoContent
}

// openShareContent opens a share file's latest bytes. A version other than the row's is recorded first, so what is
// served is the file's latest revision.
func openShareContent(ctx context.Context, doc *anorak_model.Doc) (*shareObject, error) {
	s, err := openDriveShare(ctx, doc.Scope())
	if err != nil {
		return nil, err
	} else if s == nil {
		return nil, ErrDocNoContent
	}
	f, e, err := s.place.Open(ctx, doc.SharePath())
	if err != nil {
		s.Close()
		return nil, noteShareError(ctx, s.row, err)
	}
	noteShareOK(ctx, s.row)
	o := &shareObject{ctx: ctx, f: f, entry: e, s: s, path: doc.SharePath(), revID: doc.LatestRevisionID}
	if token := shareTokenJSON(e.Token); token != doc.ShareToken && s.row.Copying() {
		o.revID = -1 // a copy back owns the rows: served as it is, recorded by nobody
	} else if token != doc.ShareToken {
		d, err := shareDriveOf(ctx, s.row)
		var now *anorak_model.Doc
		if err == nil {
			now, err = reconcileShareDoc(ctx, d, s, doc, e)
		}
		if err != nil {
			_ = o.Close()
			return nil, err
		}
		o.revID = -1 // a version other than the row's: the read stays, its text waits for the row's own
		if now.ShareToken == token {
			o.revID = now.LatestRevisionID
		}
	}
	return o, nil
}

// shareDriveOf is the Drive a storage row belongs to.
func shareDriveOf(ctx context.Context, row *anorak_model.DriveStorage) (Drive, error) {
	if row.RepoID == 0 {
		u, err := user_model.GetUserByID(ctx, row.OwnerID)
		if err != nil {
			return Drive{}, err
		}
		return PersonalDrive(u), nil
	}
	repo, err := repo_model.GetRepositoryByID(ctx, row.RepoID)
	if err != nil {
		return Drive{}, err
	}
	return RepoDrive(repo), nil
}

// shareObject is a share file open for reading: the version it opened is checked again at its end and every
// shareReadCheck bytes, and a read that finds the file changed ends with ErrDocShareChanged, which cuts a download
// short rather than mixing two versions.
type shareObject struct {
	ctx   context.Context
	f     driveplace.File
	entry driveplace.Entry
	s     *share
	path  string
	revID int64 // the revision these bytes are: a version found on opening it is recorded first
	pos   int64
	since int64
}

// contentOf reports whether obj holds the bytes of the revision rev, not of a newer version found on the share.
func contentOf(obj storage.Object, rev *anorak_model.DocRevision) bool {
	o, ok := obj.(*shareObject)
	return !ok || o.revID == rev.ID
}

var _ storage.Object = (*shareObject)(nil)

func (o *shareObject) Read(p []byte) (int, error) {
	n, err := o.f.Read(p)
	o.pos, o.since = o.pos+int64(n), o.since+int64(n)
	if n > 0 && (o.pos >= o.entry.Size || o.since >= shareReadCheck) || errors.Is(err, io.EOF) {
		o.since = 0
		if cerr := o.verify(); cerr != nil {
			return 0, cerr // these bytes never go out, so a changed file's download always ends short
		}
	}
	return n, err
}

func (o *shareObject) Seek(offset int64, whence int) (int64, error) {
	pos, err := o.f.Seek(offset, whence)
	if err == nil {
		o.pos = pos
	}
	return pos, err
}

// verify reports ErrDocShareChanged when the file is no longer the version it opened.
func (o *shareObject) verify() error {
	e, err := o.s.place.Stat(o.ctx, o.path)
	if err != nil || e.Token != o.entry.Token {
		return ErrDocShareChanged
	}
	return nil
}

func (o *shareObject) Stat() (fs.FileInfo, error) { return shareFileInfo{o.entry}, nil }

func (o *shareObject) Close() error {
	err := o.f.Close()
	o.s.Close()
	return err
}

type shareFileInfo struct{ e driveplace.Entry }

func (i shareFileInfo) Name() string       { return path.Base(i.e.Name) }
func (i shareFileInfo) Size() int64        { return i.e.Size }
func (i shareFileInfo) Mode() fs.FileMode  { return 0o444 }
func (i shareFileInfo) ModTime() time.Time { return i.e.ModTime }
func (i shareFileInfo) IsDir() bool        { return false }
func (i shareFileInfo) Sys() any           { return nil }

// readRevisionStable reads a revision's bytes with read, and when they are a share file's that changed while read
// ran, once more: the share's version then, which contentOf tells from the revision asked for. A second change is
// ErrDocShareChanged.
func readRevisionStable(ctx context.Context, doc *anorak_model.Doc, rev *anorak_model.DocRevision, read func(obj storage.Object) error) error {
	for try := 0; ; try++ {
		obj, err := openRevisionContent(ctx, doc, rev)
		if err != nil {
			return err
		}
		err = read(obj)
		if o, ok := obj.(*shareObject); ok && err == nil {
			err = o.verify()
		}
		_ = obj.Close()
		if !errors.Is(err, ErrDocShareChanged) || try == 1 {
			return err
		}
	}
}

// ReadDocRevision reads up to limit bytes of a revision, as OpenDocRevision opens it, a share file's as one version.
func ReadDocRevision(ctx context.Context, doc *anorak_model.Doc, revisionID, limit int64) ([]byte, error) {
	rev, err := anorak_model.GetDocRevision(ctx, doc.ID, revisionID)
	if err != nil {
		return nil, err
	} else if rev == nil {
		return nil, ErrDocNotExist
	}
	var b []byte
	err = readRevisionStable(ctx, doc, rev, func(obj storage.Object) (err error) {
		b, err = io.ReadAll(io.LimitReader(obj, limit))
		return err
	})
	if err == nil {
		clearDocOutside(ctx, doc, rev)
	}
	return b, err
}

// clearDocOutside drops a share file's added or changed mark once someone opens its latest revision.
func clearDocOutside(ctx context.Context, doc *anorak_model.Doc, rev *anorak_model.DocRevision) {
	if doc.Outside == anorak_model.DocOutsideNone || rev.ID != doc.LatestRevisionID {
		return
	}
	if _, err := db.GetEngine(ctx).ID(doc.ID).Where("latest_revision_id = ?", rev.ID).Cols("outside").NoAutoTime().
		Update(&anorak_model.Doc{Outside: anorak_model.DocOutsideNone}); err != nil {
		log.Warn("%s doc %d: clear its share mark: %v", logPrefix, doc.ID, err)
	}
}

// detectShareType reads a share file's type from its content, for its latest revision, which listings named from its
// name alone: the first bytes, all of it only for text and zips. Files on a share take any type ([anorak.docs]
// ALLOWED_TYPES is for uploads). It answers the doc as it is now.
func detectShareType(ctx context.Context, doc *anorak_model.Doc) (*anorak_model.Doc, error) {
	rev, err := anorak_model.GetDocRevision(ctx, doc.ID, doc.LatestRevisionID)
	if err != nil || rev == nil || rev.Stored() {
		return doc, err
	}
	if t, err := anorak_model.GetDocText(ctx, rev.ID); err != nil || t != nil {
		return doc, err // read already
	}
	var mediaType string
	var token driveplace.Token
	err = readRevisionStable(ctx, doc, rev, func(obj storage.Object) error {
		head := make([]byte, typesniffer.SniffContentSize)
		n, err := io.ReadFull(obj, head)
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return err
		}
		det, err := docs.NewDetector(docs.KindDoc, doc.Name, head[:n], nil)
		if err != nil {
			return err
		}
		if det.NeedsAll() {
			_, _ = det.Write(head[:n])
			if _, err := io.Copy(det, obj); err != nil {
				return err
			}
		}
		if mediaType, err = det.Result(); err != nil {
			return err
		}
		if o, ok := obj.(*shareObject); ok {
			token = o.entry.Token
		}
		return nil
	})
	if err != nil {
		return doc, err
	}
	err = globallock.LockAndDo(ctx, doc.Scope().LockKey(), func(ctx context.Context) error {
		return db.WithTx(ctx, func(ctx context.Context) error {
			now, err := anorak_model.GetDoc(ctx, doc.Scope(), doc.ID)
			if err != nil || now == nil {
				return err
			}
			doc = now
			if now.LatestRevisionID != rev.ID || now.ShareToken != shareTokenJSON(token) || now.MediaType == mediaType {
				return nil // changed again meanwhile: its new revision bumped its search, which reads it again
			}
			now.MediaType = mediaType
			if _, err := db.GetEngine(ctx).ID(now.ID).Cols("media_type").NoAutoTime().Update(now); err != nil {
				return err
			}
			_, err = db.GetEngine(ctx).ID(rev.ID).Cols("media_type").Update(&anorak_model.DocRevision{MediaType: mediaType})
			return err
		})
	})
	return doc, err
}
