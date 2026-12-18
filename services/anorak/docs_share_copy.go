// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/container"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/log"
	"gitea.dev/modules/queue"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/anorak/driveplace"
)

// Copying a Drive's files onto its share and back (issue 1183,
// docs/anorak/design.md "Docs and artifacts"). One job per Drive, run from a queue and resumed after a restart, copies
// file by file under the Drive's lock, recording each step in anorak_drive_copy; the Drive's rows stay as they are, and
// read from where they were, until every file is verified and the copy cuts over in one transaction. Nothing on the
// share is ever replaced or removed: a name the share has gets Anorak's copy as "name (from Anorak).ext".

const (
	driveCopyTries    = 3
	driveCopyNames    = 100 // "(from Anorak N)" names tried before the file fails
	driveCopySaveGap  = time.Second
	driveCopyNameNote = "from Anorak"
)

var (
	driveCopyQueue *queue.WorkerPoolQueue[int64]
	driveCopyWaits = []time.Duration{time.Second, 5 * time.Second} // between a file's tries; tests shorten them

	errDriveCopyBusy  = util.NewAlreadyExistErrorf("This Drive is being copied: cancel the copy first.")
	errDriveCopyNone  = util.NewAlreadyExistErrorf("No copy of this Drive is under way.")
	errDriveNoBackup  = util.NewNotExistErrorf("This Drive keeps no files from before the switch.")
	errDriveCopyEnded = errors.New("the copy was cancelled or finished meanwhile")
	// errDriveCopyMismatch is a file that didn't read back from the share as written.
	errDriveCopyMismatch = errors.New("the copy on the share didn't read back the same")

	// ErrDriveShareCopyingBack is ErrDriveShareCopying while the files come back from the share.
	ErrDriveShareCopyingBack = util.ErrorWrap(ErrDriveShareCopying, "This Drive is being copied back to this server.")
)

type copyWalkKey struct{}

// isCopyWalk reports whether ctx is a copy job's own walk of the share, which reconciles while the copy owns the Drive.
func isCopyWalk(ctx context.Context) bool { return ctx.Value(copyWalkKey{}) != nil }

func initDriveCopy(ctx context.Context) error {
	driveCopyQueue = queue.CreateUniqueQueue(ctx, "anorak_drive_copy", func(ids ...int64) []int64 {
		for _, id := range ids {
			if err := runDriveCopy(ctx, id); err != nil && ctx.Err() == nil {
				log.Warn("%s drive storage %d: copy: %v", logPrefix, id, err) // the share check's minute resumes it
			}
		}
		return nil
	})
	if driveCopyQueue == nil {
		return errors.New("unable to create the anorak_drive_copy queue")
	}
	go graceful.GetManager().RunWithCancel(driveCopyQueue)
	resumeDriveCopies(ctx)
	return nil
}

func pushDriveCopy(id int64) {
	if driveCopyQueue == nil {
		return
	}
	if err := driveCopyQueue.Push(id); err != nil && !errors.Is(err, queue.ErrAlreadyInQueue) {
		log.Warn("%s push the copy of drive storage %d: %v", logPrefix, id, err)
	}
}

// resumeDriveCopies queues every copy under way and every backup waiting to be deleted, at start and every minute.
func resumeDriveCopies(ctx context.Context) {
	rows, err := anorak_model.ListDriveStoragesToResume(ctx)
	if err != nil {
		log.Error("%s Drive copies to resume: %v", logPrefix, err)
		return
	}
	for _, row := range rows {
		pushDriveCopy(row.ID)
	}
}

// runDriveCopy does what the Drive's copy has left, unless another process runs it.
func runDriveCopy(ctx context.Context, id int64) error {
	ok, release, err := globallock.TryLock(ctx, fmt.Sprintf("anorak_drive_copy:%d", id))
	if err != nil || !ok {
		return nil //nolint:nilerr // taken: the one running it carries on
	}
	defer release()
	row, err := anorak_model.GetDriveStorageByID(ctx, id)
	if err != nil || row == nil {
		return err
	}
	d, err := shareDriveOf(ctx, row)
	if repo_model.IsErrRepoNotExist(err) || user_model.IsErrUserNotExist(err) {
		return nil // its rows go with them
	} else if err != nil {
		return err
	}
	switch {
	case row.State == anorak_model.DriveStorageCopyingTo || row.State == anorak_model.DriveStorageCopyingBack:
		j, err := newCopyJob(ctx, d, row)
		if err != nil && ctx.Err() == nil {
			return stopUnopened(ctx, d, row, err)
		} else if err != nil {
			return err
		}
		defer j.close()
		if row.State == anorak_model.DriveStorageCopyingTo {
			return j.toShare(ctx)
		}
		return j.back(ctx)
	case !row.KeepBackup && row.BackupRevID > 0 && !row.Copying():
		return removeDriveBackup(ctx, d, row.ID)
	}
	return nil
}

// stopUnopened stops a copy whose share can't be opened, so the Drive tab says why and offers Try again and Cancel.
func stopUnopened(ctx context.Context, d Drive, row *anorak_model.DriveStorage, cause error) error {
	reason := "Anorak couldn't open the share." // a folder's own error names a path readers may not see
	if driveplace.Kind(cause) != nil {
		reason = driveplace.Message(cause)
	}
	log.Warn("%s drive storage %d: open the share for its copy: %v", logPrefix, row.ID, cause)
	return globallock.LockAndDo(ctx, d.Scope().LockKey(), func(ctx context.Context) error {
		now, err := anorak_model.GetDriveStorageByID(ctx, row.ID)
		if err != nil || now == nil || now.Version != row.Version || now.State != row.State {
			return err
		}
		now.State, now.LastError = anorak_model.DriveStorageCopyStopped, reason
		_, err = anorak_model.UpdateDriveStorageCols(ctx, now, "state", "last_error")
		return err
	})
}

// copyJob is one run of a Drive's copy.
type copyJob struct {
	d       Drive
	row     *anorak_model.DriveStorage
	op      *shareOp
	place   driveplace.Place
	starter *user_model.User
	saved   time.Time

	shareNames map[string]container.Set[string] // a folder's lower names on the share, as listed once this run
	taken      container.Set[string]            // lower paths and folders of the Drive, and names this copy chose
}

func newCopyJob(ctx context.Context, d Drive, row *anorak_model.DriveStorage) (*copyJob, error) {
	p, err := openSharePlace(ctx, row)
	if err != nil {
		return nil, err
	}
	starter, err := user_model.GetUserByID(ctx, row.CopyStartedBy)
	if err != nil {
		starter = user_model.NewGhostUser() // who started it left; the copy goes on
	}
	s := &share{row: row, place: p}
	return &copyJob{d: d, row: row, place: p, starter: starter, op: &shareOp{d: d, w: DocWriter{Doer: starter}, s: s}}, nil
}

func (j *copyJob) close() { _ = j.place.Close() }

// locked runs fn under the Drive's lock while the copy still owns the Drive as this run found it: Cancel, a cutover
// and every reconcile take the same lock, so nothing lands after they ran.
func (j *copyJob) locked(ctx context.Context, fn func(ctx context.Context) error) error {
	return globallock.LockAndDo(ctx, j.d.Scope().LockKey(), func(ctx context.Context) error {
		row, err := anorak_model.GetDriveStorageByID(ctx, j.row.ID)
		if err != nil {
			return err
		} else if row == nil || row.Version != j.row.Version || row.State != j.row.State || row.CopyDirection != j.row.CopyDirection {
			return errDriveCopyEnded
		}
		row.CopyDone, row.CopyFailed = j.row.CopyDone, j.row.CopyFailed // the run's own counts
		j.row = row
		return fn(ctx)
	})
}

// progress saves how far the copy is, at most once a second unless now.
func (j *copyJob) progress(ctx context.Context, files []*anorak_model.DriveCopy, now bool) {
	var done, failed int64
	for _, c := range files {
		switch c.State {
		case anorak_model.DriveCopyVerified:
			done++
		case anorak_model.DriveCopyFailed:
			failed++
		}
	}
	j.row.CopyDone, j.row.CopyFailed, j.row.CopyTotal = done, failed, int64(len(files))
	if !now && time.Since(j.saved) < driveCopySaveGap {
		return
	}
	j.saved = time.Now()
	if _, err := anorak_model.UpdateDriveStorageCols(ctx, j.row, "copy_done", "copy_failed", "copy_total"); err != nil {
		log.Error("%s drive storage %d: copy progress: %v", logPrefix, j.row.ID, err)
	}
}

// stopsCopy reports whether a file's error is the share's own, so every other file would fail the same way.
func stopsCopy(err error) bool {
	switch driveplace.Kind(err) {
	case driveplace.ErrUnreachable, driveplace.ErrLoginRefused, driveplace.ErrNoSpace:
		return true
	}
	_, isFull := errors.AsType[*ShareFullError](err) // a ShareError wraps any place error: its kind says
	return isFull
}

// retriesCopy reports whether a file's error may pass on another try: not one about the file itself.
func retriesCopy(err error) bool {
	return !errors.Is(err, util.ErrInvalidArgument) && !errors.Is(err, util.ErrAlreadyExist) && !errors.Is(err, util.ErrNotExist)
}

// copyReason is a failed file's reason, as the Drive's readers may read it.
func copyReason(err error) string {
	_, isFull := errors.AsType[*ShareFullError](err)
	_, isShareErr := errors.AsType[*ShareError](err)
	switch {
	case isFull, isShareErr, errors.Is(err, ErrDocShareChanged):
		return err.Error()
	case errors.Is(err, ErrDocFolderClash):
		return "A file on the share has the name of its folder."
	case errors.Is(err, ErrDocNotExist):
		return "It went from the share while it was copied."
	case errors.Is(err, errDriveCopyMismatch):
		return "It didn't read back from the share as it was written."
	case driveplace.Kind(err) != nil:
		return driveplace.Message(err)
	case !retriesCopy(err):
		return err.Error() // the copy's own sentences
	}
	return "Anorak couldn't copy it."
}

// each runs one file of the copy, a few times, recording a file that keeps failing. It answers whether the copy has
// to stop now: the share failed, or the copy ended meanwhile.
func (j *copyJob) each(ctx context.Context, c *anorak_model.DriveCopy, fn func(ctx context.Context, c *anorak_model.DriveCopy) error) (stop bool, err error) {
	for try := 0; ; try++ {
		err = j.locked(ctx, func(ctx context.Context) error { return fn(ctx, c) })
		switch {
		case err == nil:
			return false, nil
		case errors.Is(err, errDriveCopyEnded), ctx.Err() != nil:
			return true, err
		}
		log.Warn("%s drive storage %d: copy %s: %v", logPrefix, j.row.ID, c.SourcePath, err)
		if stopsCopy(err) || !retriesCopy(err) || try+1 >= driveCopyTries {
			c.State, c.Tries, c.Error = anorak_model.DriveCopyFailed, try+1, copyReason(err)
			if _, uerr := anorak_model.UpdateDriveCopy(ctx, c, "state", "tries", "error"); uerr != nil {
				return true, uerr
			}
			return stopsCopy(err), nil
		}
		select {
		case <-ctx.Done():
			return true, ctx.Err()
		case <-time.After(driveCopyWaits[min(try, len(driveCopyWaits)-1)]):
		}
	}
}

// recopyFailed records a file the cutover's copy of it once more couldn't do, so the copy stops for Try again or
// Cancel instead of starting over for good; the copy ending meanwhile is its caller's answer.
func (j *copyJob) recopyFailed(ctx context.Context, c *anorak_model.DriveCopy, err error) error {
	if errors.Is(err, errDriveCopyEnded) || ctx.Err() != nil {
		return err
	}
	log.Warn("%s drive storage %d: copy %s again: %v", logPrefix, j.row.ID, c.SourcePath, err)
	c.State, c.Error = anorak_model.DriveCopyFailed, copyReason(err)
	return j.save(ctx, c, "state", "error")
}

// stopped puts the copy in copy_stopped: it waits for Try again or Cancel, the Drive still read-only.
func (j *copyJob) stopped(ctx context.Context, files []*anorak_model.DriveCopy) error {
	j.progress(ctx, files, true)
	return j.locked(ctx, func(ctx context.Context) error {
		j.row.State = anorak_model.DriveStorageCopyStopped
		_, err := anorak_model.UpdateDriveStorageCols(ctx, j.row, "state", "copy_done", "copy_failed", "copy_total")
		return err
	})
}

// run copies every file not verified yet with fn, then stops when one failed; it answers whether all are verified.
func (j *copyJob) run(ctx context.Context, files []*anorak_model.DriveCopy, fn func(ctx context.Context, c *anorak_model.DriveCopy) error) (bool, error) {
	for _, c := range files {
		if c.State == anorak_model.DriveCopyVerified || c.State == anorak_model.DriveCopyFailed {
			continue
		}
		stop, err := j.each(ctx, c, fn)
		j.progress(ctx, files, false)
		if errors.Is(err, errDriveCopyEnded) {
			return false, nil
		} else if err != nil {
			return false, err
		} else if stop {
			break
		}
	}
	for _, c := range files {
		if c.State != anorak_model.DriveCopyVerified {
			return false, j.stopped(ctx, files)
		}
	}
	j.progress(ctx, files, true)
	return true, nil
}

// ---- onto the share ----

// clashName is the name Anorak's copy takes when the share has the file's own: "budget (from Anorak).xlsx", then
// "budget (from Anorak 2).xlsx".
func clashName(name string, n int) string {
	note := driveCopyNameNote
	if n > 1 {
		note += fmt.Sprintf(" %d", n)
	}
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	if stem == "" { // a dotfile, such as .env
		return name + " (" + note + ")"
	}
	return stem + " (" + note + ")" + ext
}

// names lists a folder of the share once a run, by lower name; a folder not there yet has none.
func (j *copyJob) names(ctx context.Context, folder string) (container.Set[string], error) {
	lower := strings.ToLower(folder)
	if set, ok := j.shareNames[lower]; ok {
		return set, nil
	}
	set := container.Set[string]{}
	list, err := j.place.List(ctx, folder)
	if err != nil && driveplace.Kind(err) != driveplace.ErrNotFound {
		return nil, err
	}
	for _, e := range list {
		set.Add(strings.ToLower(e.Name))
	}
	if j.shareNames == nil {
		j.shareNames = map[string]container.Set[string]{}
	}
	j.shareNames[lower] = set
	return set, nil
}

// driveTaken is every lower path of the Drive's files and every folder they are in: a clash name taking none of
// them can never meet another file when the copy cuts over, whatever order the renames go in.
func driveTaken(list []*anorak_model.Doc) container.Set[string] {
	taken := container.Set[string]{}
	for _, d := range list {
		taken.Add(d.LowerPath)
		for i := range len(d.LowerPath) {
			if d.LowerPath[i] == '/' {
				taken.Add(d.LowerPath[:i])
			}
		}
	}
	return taken
}

// target picks the name Anorak's copy of doc takes in the share's folder: its own unless the share has it in any
// case, else the first free "(from Anorak N)" one that no other file or folder of the Drive has either.
func (j *copyJob) target(ctx context.Context, doc *anorak_model.Doc, folder string) (string, error) {
	onShare, err := j.names(ctx, folder)
	if err != nil {
		return "", err
	}
	for n := 0; n <= driveCopyNames; n++ {
		name := doc.Name
		if n > 0 {
			name = clashName(doc.Name, n)
		}
		p := docs.Path{Folder: folder, Name: name}
		lower := p.Lower()
		if onShare.Contains(strings.ToLower(name)) || (lower != doc.LowerPath && j.taken.Contains(lower)) {
			continue
		}
		if _, err := docs.NormalizePath(p.String()); err != nil {
			return "", util.NewInvalidArgumentErrorf("Its name is too long for the share with %q added.", " ("+driveCopyNameNote+")")
		}
		j.taken.Add(lower)
		return p.String(), nil
	}
	return "", util.NewAlreadyExistErrorf("The share has too many files of this name.")
}

// toShare copies every file of the Drive onto the share, then cuts over.
func (j *copyJob) toShare(ctx context.Context) error {
	files, err := anorak_model.ListDriveCopies(ctx, j.row.ID)
	if err != nil {
		return err
	}
	list, err := anorak_model.ListDocs(ctx, anorak_model.ListDocsOptions{Scope: j.d.Scope(), Kind: docs.KindDoc})
	if err != nil {
		return err
	}
	j.taken = driveTaken(list)
	for _, c := range files {
		if c.TargetPath != "" {
			j.taken.Add(strings.ToLower(c.TargetPath))
		}
	}
	done, err := j.run(ctx, files, j.copyFileToShare)
	if err != nil || !done {
		return err
	}
	return j.cutoverToShare(ctx)
}

// copyFileToShare writes one file onto the share under a name nobody has there and reads it back.
func (j *copyJob) copyFileToShare(ctx context.Context, c *anorak_model.DriveCopy) error {
	doc, err := anorak_model.GetDoc(ctx, j.d.Scope(), c.DocID)
	if err != nil {
		return err
	} else if doc == nil || doc.Kind != docs.KindDoc || doc.LatestRevisionID != c.RevisionID {
		return util.NewNotExistErrorf("The file changed or went since the copy started.")
	}
	rev, err := anorak_model.GetDocRevision(ctx, doc.ID, doc.LatestRevisionID)
	if err != nil {
		return err
	} else if rev == nil || !rev.Stored() {
		return util.NewNotExistErrorf("The file's content isn't on this server.")
	}
	for range driveCopyNames {
		if c.State == anorak_model.DriveCopyPending && c.TargetPath != "" {
			mine, err := j.mineAt(ctx, c, rev)
			if err != nil {
				return err
			} else if mine == nil { // nothing there yet: write it
				return j.writeToShare(ctx, c, rev)
			} else if !*mine { // someone else's file took the name: it stays, Anorak's copy takes another
				j.takeName(c.TargetPath)
				c.TargetPath = ""
			}
		}
		if c.State == anorak_model.DriveCopyCopied || (c.State == anorak_model.DriveCopyPending && c.TargetPath != "") {
			ok, err := j.verifyOnShare(ctx, c, rev)
			if err != nil || ok {
				return err
			}
			continue // didn't match: left as it is, another name
		}
		folder, err := j.op.folder(ctx, doc.Folder, true)
		if err != nil {
			return err
		}
		if c.TargetPath, err = j.target(ctx, doc, folder); err != nil {
			return err
		}
		c.State = anorak_model.DriveCopyPending
		if err := j.save(ctx, c, "target_path", "state"); err != nil { // before the write, so a crash knows the name
			return err
		}
		if err := j.writeToShare(ctx, c, rev); !errors.Is(err, driveplace.ErrExists) {
			return err
		}
		j.takeName(c.TargetPath) // made on the share meanwhile
		c.TargetPath = ""
	}
	return util.NewAlreadyExistErrorf("The share has too many files of this name.")
}

func (j *copyJob) takeName(p string) {
	folder, name := docsParent(p), path.Base(p)
	if set, ok := j.shareNames[strings.ToLower(folder)]; ok {
		set.Add(strings.ToLower(name))
	}
}

func (j *copyJob) save(ctx context.Context, c *anorak_model.DriveCopy, cols ...string) error {
	if ok, err := anorak_model.UpdateDriveCopy(ctx, c, cols...); err != nil {
		return err
	} else if !ok {
		return errDriveCopyEnded
	}
	return nil
}

// mineAt looks at the copy's chosen name on the share after a crash: nil when nothing is there, true when the file
// there holds exactly the source's bytes, which loses nothing whoever wrote it, false for anyone else's file.
func (j *copyJob) mineAt(ctx context.Context, c *anorak_model.DriveCopy, rev *anorak_model.DocRevision) (*bool, error) {
	e, err := j.place.Stat(ctx, c.TargetPath)
	if driveplace.Kind(err) == driveplace.ErrNotFound {
		return nil, nil //nolint:nilnil // nothing there
	} else if err != nil {
		return nil, j.op.placeErr(ctx, err)
	}
	mine := false
	if e.Kind == driveplace.KindFile && e.Size == rev.Size {
		sum, token, err := j.hashOnShare(ctx, c.TargetPath)
		if err != nil {
			return nil, err
		}
		mine = sum == rev.SHA256
		c.Token = shareTokenJSON(token)
	}
	if mine {
		c.State = anorak_model.DriveCopyCopied
	}
	return &mine, nil
}

// writeToShare writes the revision's blob as a new file at the copy's name and records it copied.
func (j *copyJob) writeToShare(ctx context.Context, c *anorak_model.DriveCopy, rev *anorak_model.DocRevision) error {
	f, err := storage.AnorakDocs.Open(rev.StoragePath)
	if err != nil {
		return err
	}
	hash := sha256.New()
	e, err := j.place.Write(ctx, c.TargetPath, io.TeeReader(f, hash), -1, driveplace.CreateOnly, nil)
	_ = f.Close()
	if driveplace.Kind(err) == driveplace.ErrExists {
		return driveplace.ErrExists
	} else if err != nil {
		return j.op.placeErr(ctx, err)
	}
	j.takeName(c.TargetPath)
	c.State, c.Token, c.SHA256 = anorak_model.DriveCopyCopied, shareTokenJSON(e.Token), hex.EncodeToString(hash.Sum(nil))
	if err := j.save(ctx, c, "state", "token", "sha256"); err != nil {
		return err
	}
	if ok, err := j.verifyOnShare(ctx, c, rev); err != nil {
		return err
	} else if !ok {
		return errDriveCopyMismatch // tried again under another name
	}
	return nil
}

// hashOnShare reads a share file whole and answers its SHA-256, if its version stayed the same while it was read.
func (j *copyJob) hashOnShare(ctx context.Context, p string) (string, driveplace.Token, error) {
	f, e, err := j.place.Open(ctx, p)
	if err != nil {
		return "", driveplace.Token{}, j.op.placeErr(ctx, err)
	}
	hash := sha256.New()
	_, err = io.Copy(hash, placeReader{f})
	_ = f.Close()
	if re, ok := errors.AsType[*placeReadError](err); ok {
		return "", driveplace.Token{}, j.op.placeErr(ctx, re.err)
	} else if err != nil {
		return "", driveplace.Token{}, err
	}
	after, err := j.place.Stat(ctx, p)
	if err != nil {
		return "", driveplace.Token{}, j.op.placeErr(ctx, err)
	} else if after.Token != e.Token {
		return "", driveplace.Token{}, ErrDocShareChanged
	}
	return hex.EncodeToString(hash.Sum(nil)), e.Token, nil
}

// verifyOnShare reads the copy back: the same bytes as the source make it verified; other bytes leave that file as
// it is and the copy pending under no name, answering false.
func (j *copyJob) verifyOnShare(ctx context.Context, c *anorak_model.DriveCopy, rev *anorak_model.DocRevision) (bool, error) {
	sum, token, err := j.hashOnShare(ctx, c.TargetPath)
	if driveplace.Kind(err) == driveplace.ErrNotFound || errors.Is(err, ErrDocNotExist) {
		sum = ""
	} else if err != nil {
		return false, err
	}
	if sum != "" && sum == rev.SHA256 && (c.SHA256 == "" || c.SHA256 == sum) {
		c.State, c.Token, c.SHA256 = anorak_model.DriveCopyVerified, shareTokenJSON(token), sum
		return true, j.save(ctx, c, "state", "token", "sha256")
	}
	j.takeName(c.TargetPath)
	c.State, c.TargetPath, c.Token, c.SHA256 = anorak_model.DriveCopyPending, "", "", ""
	return false, j.save(ctx, c, "state", "target_path", "token", "sha256")
}

// checkTargets compares every copied file with the share once more, under the lock: one that changed or went since
// is copied again under a new name, once; the changed one stays on the share as the share's own.
func (j *copyJob) checkTargets(ctx context.Context, files []*anorak_model.DriveCopy) error {
	for _, c := range files {
		if c.TargetPath == "" {
			continue // a Deleted file: it moves as a row
		}
		for again := 0; ; again++ {
			e, err := j.place.Stat(ctx, c.TargetPath)
			if err != nil && driveplace.Kind(err) != driveplace.ErrNotFound {
				return j.op.placeErr(ctx, err)
			}
			if err == nil && shareTokenJSON(e.Token) == c.Token {
				break
			}
			if again == 1 {
				c.State, c.Error = anorak_model.DriveCopyFailed, "It kept changing on the share while it was copied."
				return j.save(ctx, c, "state", "error")
			}
			if err == nil {
				j.takeName(c.TargetPath)
			}
			c.State, c.TargetPath, c.Token, c.SHA256 = anorak_model.DriveCopyPending, "", "", ""
			if err := j.save(ctx, c, "state", "target_path", "token", "sha256"); err != nil {
				return err
			}
			if err := j.copyFileToShare(ctx, c); err != nil {
				if err := j.recopyFailed(ctx, c, err); err != nil {
					return err
				}
				break
			}
		}
	}
	return nil
}

// finalPaths checks that the Drive's files, at the names the copy gave them, are each one path, none in another's
// folder, as the Drive's own rules want; it answers the first file that breaks it, else 0.
func finalPaths(list []*anorak_model.Doc, files []*anorak_model.DriveCopy) (map[int64]docs.Path, int64, error) {
	byDoc := map[int64]*anorak_model.DriveCopy{}
	for _, c := range files {
		byDoc[c.DocID] = c
	}
	out := map[int64]docs.Path{}
	var lowers []string
	for _, d := range list {
		p := d.Path()
		if c := byDoc[d.ID]; c != nil && c.TargetPath != "" {
			np, err := docs.NormalizePath(c.TargetPath)
			if err != nil {
				return nil, d.ID, err
			}
			p = np
		}
		out[d.ID] = p
		lowers = append(lowers, p.Lower())
	}
	seen := container.Set[string]{}
	for i, l := range lowers {
		if !seen.Add(l) {
			return nil, list[i].ID, ErrDocExists
		}
	}
	for n, l := range lowers {
		for i := range len(l) {
			if l[i] == '/' && seen.Contains(l[:i]) {
				return nil, list[n].ID, ErrDocFolderClash
			}
		}
	}
	return out, 0, nil
}

// cutoverToShare points every file at its copy on the share in one transaction, once all are checked again.
func (j *copyJob) cutoverToShare(ctx context.Context) error {
	var moved []*anorak_model.Doc
	var files []*anorak_model.DriveCopy
	cut := false
	err := j.locked(ctx, func(ctx context.Context) error {
		var err error
		if files, err = anorak_model.ListDriveCopies(ctx, j.row.ID); err != nil {
			return err
		}
		if err := j.checkTargets(ctx, files); err != nil {
			return err
		}
		for _, c := range files {
			if c.State != anorak_model.DriveCopyVerified {
				return nil // stopped below
			}
		}
		list, err := anorak_model.ListDocs(ctx, anorak_model.ListDocsOptions{Scope: j.d.Scope(), Kind: docs.KindDoc})
		if err != nil {
			return err
		}
		paths, clash, err := finalPaths(list, files)
		if err != nil {
			for _, c := range files {
				if c.DocID == clash {
					c.State, c.Error = anorak_model.DriveCopyFailed, "Another file of the Drive has its name on the share."
					return j.save(ctx, c, "state", "error")
				}
			}
			return err
		}
		byDoc := map[int64]*anorak_model.DriveCopy{}
		for _, c := range files {
			byDoc[c.DocID] = c
		}
		return db.WithTx(ctx, func(ctx context.Context) error {
			upTo, err := anorak_model.MaxDriveRevisionID(ctx, j.d.Scope())
			if err != nil {
				return err
			}
			for _, doc := range list {
				c := byDoc[doc.ID]
				if c == nil || c.TargetPath == "" || c.RevisionID != doc.LatestRevisionID {
					return util.NewNotExistErrorf("A file isn't in the copy as it is now.")
				}
				p := paths[doc.ID]
				doc.Folder, doc.Name, doc.LowerPath, doc.Outside = p.Folder, p.Name, p.Lower(), anorak_model.DocOutsideNone
				if _, err := db.GetEngine(ctx).ID(doc.ID).Cols("folder", "name", "lower_path", "outside").Update(doc); err != nil {
					return err
				}
				if err := j.addShareRevision(ctx, doc, c); err != nil {
					return err
				}
				moved = append(moved, doc)
			}
			now := timeutil.TimeStampNow()
			j.row.State, j.row.CopyDirection, j.row.BackupRevID = anorak_model.DriveStorageOK, "", upTo
			j.row.NextCheckUnix, j.row.LastOKUnix, j.row.LastCheckUnix = now, now, now
			j.row.WalkNext, j.row.WalkFiles, j.row.CheckFailures = "", 0, 0
			if _, err := anorak_model.UpdateDriveStorageCols(ctx, j.row, "state", "copy_direction", "backup_rev_id", "next_check_unix",
				"last_ok_unix", "last_check_unix", "walk_next", "walk_files", "check_failures", "copy_done"); err != nil {
				return err
			}
			if _, err := anorak_model.DeleteDriveCopies(ctx, j.row.ID); err != nil {
				return err
			}
			cut = true
			return nil
		})
	})
	switch {
	case errors.Is(err, errDriveCopyEnded):
		return nil
	case stopsCopy(err):
		return j.stopWith(ctx, err)
	case err != nil:
		return err
	case !cut:
		return j.stopped(ctx, files)
	}
	pushDocSearch(moved...)
	if !j.row.KeepBackup {
		if err := removeDriveBackup(ctx, j.d, j.row.ID); err != nil {
			return err // resumed with the copies
		}
	}
	j.walk(ctx)
	return nil
}

// addShareRevision records the copy on the share as the doc's new latest revision, keeping none of its bytes again:
// its revisions from before stay as its history.
func (j *copyJob) addShareRevision(ctx context.Context, doc *anorak_model.Doc, c *anorak_model.DriveCopy) error {
	rev := &anorak_model.DocRevision{
		OwnerID: doc.OwnerID, RepoID: doc.RepoID, DocID: doc.ID, Number: doc.Revisions + 1, Size: doc.Size, MediaType: doc.MediaType,
		DoerID: j.starter.ID, StoragePath: anorak_model.ShareRevisionPath(doc.ID, doc.Revisions+1), Content: anorak_model.DocContentOnShare,
	}
	if err := db.Insert(ctx, rev); err != nil {
		return err
	}
	doc.LatestRevisionID, doc.Revisions, doc.ShareToken = rev.ID, rev.Number, c.Token
	_, err := db.GetEngine(ctx).ID(doc.ID).Cols("latest_revision_id", "revisions", "share_token").Update(doc)
	return err
}

// walk reads the whole share once the copy is done, which brings in the files it already had.
func (j *copyJob) walk(ctx context.Context) {
	release, ok := claimShareWalk(ctx, j.row.ID)
	if !ok {
		return
	}
	defer release()
	row, err := anorak_model.GetDriveStorageByID(ctx, j.row.ID)
	if err == nil && row != nil {
		err = walkShare(ctx, row)
	}
	if err != nil && ctx.Err() == nil {
		log.Error("%s drive storage %d: check the share after the copy: %v", logPrefix, j.row.ID, err)
	}
}

// removeDriveBackup deletes what the Drive keeps here of its files from before it moved onto its share: their
// revisions stay in History without their bytes. Deleted files keep theirs, which Restore writes back.
func removeDriveBackup(ctx context.Context, d Drive, id int64) error {
	var blobs []string
	err := globallock.LockAndDo(ctx, d.Scope().LockKey(), func(ctx context.Context) error {
		return db.WithTx(ctx, func(ctx context.Context) error {
			row, err := anorak_model.GetDriveStorageByID(ctx, id)
			if err != nil || row == nil || row.BackupRevID == 0 {
				return err
			}
			revs, err := anorak_model.ListDriveBackupRevisions(ctx, d.Scope(), row.BackupRevID)
			if err != nil {
				return err
			}
			for _, rev := range revs {
				blobs = append(blobs, rev.StoragePath)
				rev.Content, rev.StoragePath, rev.SHA256 = anorak_model.DocContentOnShare, anorak_model.ShareRevisionPath(rev.DocID, rev.Number), ""
				if _, err := db.GetEngine(ctx).ID(rev.ID).Cols("content", "storage_path", "sha256").Update(rev); err != nil {
					return err
				}
			}
			row.BackupRevID = 0
			_, err = db.GetEngine(ctx).ID(row.ID).Cols("backup_rev_id").NoAutoTime().Update(row)
			return err
		})
	})
	if err == nil {
		removeDocBlobsWithNotice(ctx, blobs) // a crash before leaves blobs no revision records, which the doctor removes
	}
	return err
}

// ---- back to this server ----

// back copies every file of the share into this server, then cuts over.
func (j *copyJob) back(ctx context.Context) error {
	for range 2 { // a file the cutover finds missing from the copy has the rows synced once more
		if err := j.walkFirst(ctx); err != nil {
			if stopsCopy(err) {
				return j.stopWith(ctx, err)
			}
			return err
		}
		files, err := j.syncBack(ctx)
		if err != nil {
			return err
		}
		done, err := j.run(ctx, files, j.copyFileBack)
		if err != nil || !done {
			return err
		}
		again, err := j.cutoverBack(ctx, files)
		if err != nil || !again {
			return err
		}
	}
	return nil
}

// walkFirst reads the whole share before copying back, so the files added there since the last check come too.
func (j *copyJob) walkFirst(ctx context.Context) error {
	release, ok := claimShareWalk(ctx, j.row.ID)
	if !ok {
		return errors.New("a check of the share is under way") // the queue tries again
	}
	defer release()
	row, err := anorak_model.GetDriveStorageByID(ctx, j.row.ID)
	if err != nil || row == nil {
		return err
	}
	row.WalkNext, row.WalkFiles = "", 0
	return walkShare(context.WithValue(ctx, copyWalkKey{}, true), row)
}

// stopWith stops the copy on an error of the share itself.
func (j *copyJob) stopWith(ctx context.Context, cause error) error {
	return j.locked(ctx, func(ctx context.Context) error {
		j.row.LastError = copyReason(cause) // the banner's reason when no file failed on its own
		j.row.State = anorak_model.DriveStorageCopyStopped
		j.row.CopyFailed = max(j.row.CopyFailed, 1)
		_, err := anorak_model.UpdateDriveStorageCols(ctx, j.row, "state", "copy_failed", "last_error")
		return err
	})
}

// syncBack makes the copy's files the Drive's files on the share now: new ones added, gone ones dropped with what they
// staged; Deleted files are on this server already and count as copied.
func (j *copyJob) syncBack(ctx context.Context) ([]*anorak_model.DriveCopy, error) {
	var files []*anorak_model.DriveCopy
	var drop []string
	err := j.locked(ctx, func(ctx context.Context) error {
		return db.WithTx(ctx, func(ctx context.Context) error {
			have, err := anorak_model.ListDriveCopies(ctx, j.row.ID)
			if err != nil {
				return err
			}
			list, err := anorak_model.ListDocs(ctx, anorak_model.ListDocsOptions{Scope: j.d.Scope(), Kind: docs.KindDoc})
			if err != nil {
				return err
			}
			bin, err := anorak_model.ListBinDocs(ctx, j.d.Scope())
			if err != nil {
				return err
			}
			byDoc := map[int64]*anorak_model.DriveCopy{}
			for _, c := range have {
				byDoc[c.DocID] = c
			}
			keep := container.Set[int64]{}
			var add []*anorak_model.DriveCopy
			for _, doc := range append(list, bin...) {
				keep.Add(doc.ID)
				c := byDoc[doc.ID]
				if c != nil && c.RevisionID == doc.LatestRevisionID && c.SourcePath == doc.Path().String() {
					continue
				}
				if c != nil {
					if c.TargetPath != "" {
						drop = append(drop, c.TargetPath)
					}
					if _, err := db.GetEngine(ctx).ID(c.ID).Delete(new(anorak_model.DriveCopy)); err != nil {
						return err
					}
				}
				n := &anorak_model.DriveCopy{
					StorageID: j.row.ID, Direction: anorak_model.DriveCopyBack, DocID: doc.ID, RevisionID: doc.LatestRevisionID,
					SourcePath: doc.Path().String(), State: anorak_model.DriveCopyPending,
				}
				if doc.Kind == docs.KindBin || !doc.OnShare() {
					n.State = anorak_model.DriveCopyVerified
				}
				add = append(add, n)
			}
			for _, c := range have {
				if !keep.Contains(c.DocID) {
					if c.TargetPath != "" {
						drop = append(drop, c.TargetPath)
					}
					if _, err := db.GetEngine(ctx).ID(c.ID).Delete(new(anorak_model.DriveCopy)); err != nil {
						return err
					}
				}
			}
			if err := anorak_model.InsertDriveCopies(ctx, add); err != nil {
				return err
			}
			files, err = anorak_model.ListDriveCopies(ctx, j.row.ID) // a batch insert leaves the new rows' IDs unset
			return err
		})
	})
	if err == nil {
		removeDocBlobsWithNotice(ctx, drop)
	}
	return files, err
}

// copyFileBack reads one share file into a blob on this server: the blob's name is saved first, so a crash or a
// Cancel can always find it, and the doctor leaves it be while the copy has it.
func (j *copyJob) copyFileBack(ctx context.Context, c *anorak_model.DriveCopy) error {
	doc, err := anorak_model.GetDoc(ctx, j.d.Scope(), c.DocID)
	if err != nil {
		return err
	} else if doc == nil || doc.Kind != docs.KindDoc || doc.LatestRevisionID != c.RevisionID {
		return util.NewNotExistErrorf("The file changed or went since the copy started.")
	}
	latest, err := anorak_model.GetDocRevision(ctx, doc.ID, doc.LatestRevisionID)
	if err != nil {
		return err
	}
	e, err := j.place.Stat(ctx, c.SourcePath)
	if err != nil {
		return j.op.placeErr(ctx, err)
	}
	if latest != nil && latest.Stored() && shareTokenJSON(e.Token) == doc.ShareToken { // its bytes are kept here already
		c.State, c.Token, c.SHA256 = anorak_model.DriveCopyVerified, doc.ShareToken, latest.SHA256
		return j.save(ctx, c, "state", "token", "sha256")
	}
	if c.TargetPath == "" {
		c.TargetPath = anorak_model.NewDocBlobPath(j.d.Scope())
		if err := j.save(ctx, c, "target_path"); err != nil {
			return err
		}
	}
	f, opened, err := j.place.Open(ctx, c.SourcePath)
	if err != nil {
		return j.op.placeErr(ctx, err)
	}
	hash := sha256.New()
	_, err = storage.AnorakDocs.Save(c.TargetPath, io.TeeReader(placeReader{f}, hash), opened.Size)
	_ = f.Close()
	if err == nil {
		err = storage.Sync(storage.AnorakDocs, c.TargetPath)
	}
	if re, ok := errors.AsType[*placeReadError](err); ok {
		return j.op.placeErr(ctx, re.err)
	} else if err != nil {
		return err
	}
	after, err := j.place.Stat(ctx, c.SourcePath)
	if err != nil {
		return j.op.placeErr(ctx, err)
	} else if after.Token != opened.Token {
		return ErrDocShareChanged
	}
	c.State, c.Token, c.SHA256 = anorak_model.DriveCopyVerified, shareTokenJSON(opened.Token), hex.EncodeToString(hash.Sum(nil))
	return j.save(ctx, c, "state", "token", "sha256")
}

// cutoverBack checks every file on the share once more and then, in one transaction, gives each its bytes on this
// server and puts the Drive back here. It answers true when a file of the Drive isn't in the copy, to sync again.
func (j *copyJob) cutoverBack(ctx context.Context, files []*anorak_model.DriveCopy) (again bool, err error) {
	var docsDone []*anorak_model.Doc
	stopped := false
	err = j.locked(ctx, func(ctx context.Context) error {
		for _, c := range files {
			if c.Token == "" || c.State != anorak_model.DriveCopyVerified {
				continue // a Deleted file, already here
			}
			for recopy := 0; ; recopy++ {
				e, err := j.place.Stat(ctx, c.SourcePath)
				if err != nil && driveplace.Kind(err) != driveplace.ErrNotFound {
					return j.op.placeErr(ctx, err)
				}
				if err == nil && shareTokenJSON(e.Token) == c.Token {
					break
				}
				if recopy == 1 || err != nil {
					c.State, c.Error = anorak_model.DriveCopyFailed, util.Iif(err != nil, "It went from the share while it was copied.", "It kept changing on the share while it was copied.")
					if err := j.save(ctx, c, "state", "error"); err != nil {
						return err
					}
					stopped = true
					break
				}
				if err := j.copyFileBack(ctx, c); err != nil {
					if err := j.recopyFailed(ctx, c, err); err != nil {
						return err
					}
					stopped = true
					break
				}
			}
		}
		if stopped {
			return nil
		}
		return db.WithTx(ctx, func(ctx context.Context) error {
			list, err := anorak_model.ListDocs(ctx, anorak_model.ListDocsOptions{Scope: j.d.Scope(), Kind: docs.KindDoc})
			if err != nil {
				return err
			}
			byDoc := map[int64]*anorak_model.DriveCopy{}
			for _, c := range files {
				byDoc[c.DocID] = c
			}
			for _, doc := range list {
				c := byDoc[doc.ID]
				if c == nil || c.RevisionID != doc.LatestRevisionID {
					again = true
					return errDriveCopyAgain
				}
				if err := j.storeBack(ctx, doc, c); err != nil {
					return err
				}
				docsDone = append(docsDone, doc)
			}
			if _, err := anorak_model.DeleteDriveCopies(ctx, j.row.ID); err != nil { // the blobs are revisions now
				return err
			}
			return anorak_model.DeleteDriveStorage(ctx, j.row.ID)
		})
	})
	switch {
	case errors.Is(err, errDriveCopyAgain):
		return true, nil
	case errors.Is(err, errDriveCopyEnded):
		return false, nil
	case stopsCopy(err):
		return false, j.stopWith(ctx, err)
	case err != nil:
		return false, err
	case stopped:
		return false, j.stopped(ctx, files)
	}
	driveplace.Forget(j.row.ID)
	shareDown.Delete(j.row.ID)
	pushDocSearch(docsDone...)
	pushDocsSearchBehind(ctx)
	return false, nil
}

var errDriveCopyAgain = errors.New("a file isn't in the copy")

// storeBack gives a doc its bytes on this server: its latest revision keeps them when it is the version read (no
// second History entry), else a new revision does; the doc is no longer the share's.
func (j *copyJob) storeBack(ctx context.Context, doc *anorak_model.Doc, c *anorak_model.DriveCopy) error {
	if c.TargetPath != "" {
		latest, err := anorak_model.GetDocRevision(ctx, doc.ID, doc.LatestRevisionID)
		if err != nil {
			return err
		}
		info, err := storage.AnorakDocs.Stat(c.TargetPath)
		if err != nil {
			return err
		}
		if latest != nil && !latest.Stored() && c.Token == doc.ShareToken {
			latest.Content, latest.StoragePath, latest.SHA256, latest.Size = anorak_model.DocContentStored, c.TargetPath, c.SHA256, info.Size()
			if _, err := db.GetEngine(ctx).ID(latest.ID).Cols("content", "storage_path", "sha256", "size").Update(latest); err != nil {
				return err
			}
		} else {
			rev := &anorak_model.DocRevision{
				OwnerID: doc.OwnerID, RepoID: doc.RepoID, DocID: doc.ID, Number: doc.Revisions + 1, Size: info.Size(), MediaType: doc.MediaType,
				DoerID: j.starter.ID, SHA256: c.SHA256, StoragePath: c.TargetPath, Content: anorak_model.DocContentStored,
			}
			if err := db.Insert(ctx, rev); err != nil {
				return err
			}
			doc.LatestRevisionID, doc.Revisions = rev.ID, rev.Number
		}
		doc.Size = info.Size()
	}
	doc.ShareToken, doc.Outside = "", anorak_model.DocOutsideNone
	_, err := db.GetEngine(ctx).ID(doc.ID).Cols("share_token", "outside", "size", "latest_revision_id", "revisions").Update(doc)
	return err
}
