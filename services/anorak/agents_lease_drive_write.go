// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
)

// A build turn's Drive changes (issue 769, docs/anorak/agents.md "Drive
// tools"): as the turn's credential owner, who is its driver, with the task on every revision, through the store's own
// checks, each tool following the task's answer for its group at the write (checkLeaseTool). A card reads the target
// with AgentLeaseDriveState; the change names what it read and is refused (conflict) when the target changed since.

var (
	errDriveChanged      = agentErr(http.StatusConflict, "conflict", "it changed since you read it: read it again")
	errDriveShareChanged = agentErr(http.StatusConflict, "conflict", "This file changed on the share since you read it. Read it again, then write.")
	errDriveExpect       = agentErr(http.StatusUnprocessableEntity, "invalid", "give the revision or folder print the state read gave")
	errDriveOp           = agentErr(http.StatusUnprocessableEntity, "invalid", "give op move, delete, restore, restore_deleted, artifact_copy or artifact_delete")
)

// leaseDriveWriter is the attempt's turn's driver in a build turn, with the Drive scope names, as leaseDriveReader, and
// the turn's credential owner, who writes.
func leaseDriveWriter(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, scope string) (*leaseDriver, Drive, DocWriter, error) {
	d, drive, err := leaseDriveReader(ctx, runner, attemptID, gen, scope)
	if err != nil {
		return nil, Drive{}, DocWriter{}, err
	}
	if d.turn.Mode != agent.PhaseBuild {
		return nil, Drive{}, DocWriter{}, agentErr(http.StatusForbidden, "refused", "only build turns change the Drive")
	}
	owner, err := user_model.GetUserByID(ctx, d.turn.Identity.CredentialOwnerID)
	if user_model.IsErrUserNotExist(err) {
		return nil, Drive{}, DocWriter{}, errFenced
	} else if err != nil {
		return nil, Drive{}, DocWriter{}, err
	}
	return d, drive, DocWriter{Doer: owner, Task: d.task}, nil
}

// driveWriteErr says why the store refused a change, in words for the model.
func driveWriteErr(err error) error {
	if shareErr, ok := errors.AsType[*ShareError](err); ok {
		return agentErr(http.StatusServiceUnavailable, "share_unreachable", "This Drive's share can't be reached (%s). Try again later or tell the user.", shareErr.Reason())
	} else if full, ok := errors.AsType[*ShareFullError](err); ok {
		if full.Free < 0 {
			return agentErr(http.StatusInsufficientStorage, "share_full", "The share is full.")
		}
		return agentErr(http.StatusInsufficientStorage, "share_full", "The share is full (%s free).", util.FormatByteSize(full.Free))
	}
	switch {
	case errors.Is(err, ErrDocShareConflict), errors.Is(err, ErrDocShareChanged):
		return errDriveShareChanged
	case errors.Is(err, ErrDriveShareCopyingBack):
		return agentErr(http.StatusConflict, "share_copying", "This Drive is being copied back to this server. Writes wait until it finishes.")
	case errors.Is(err, ErrDriveShareCopying):
		return agentErr(http.StatusConflict, "share_copying", "This Drive is being copied to its share. Writes wait until it finishes.")
	case errors.Is(err, ErrDriveStorageChanged):
		return agentErr(http.StatusConflict, "conflict", "This Drive's storage changed: read it again, then write.")
	case errors.Is(err, ErrDocShareNameTaken):
		return agentErr(http.StatusConflict, "exists", "%s", err.Error())
	case errors.Is(err, ErrDocConflict):
		return errDriveChanged
	case errors.Is(err, ErrDocExists):
		return agentErr(http.StatusConflict, "exists", "a file already has that path")
	case errors.Is(err, ErrDocFolderClash):
		return agentErr(http.StatusConflict, "exists", "%s", ErrDocFolderClash.Error())
	case errors.Is(err, ErrDocNotExist):
		return errNoSuchDriveFile
	case errors.Is(err, docs.ErrPath):
		return driveInvalid(err)
	case errors.Is(err, docs.ErrType):
		return agentErr(http.StatusUnsupportedMediaType, "type", "%s", err.Error())
	case errors.Is(err, ErrDocQuota):
		return agentErr(http.StatusRequestEntityTooLarge, "quota", "%s", err.Error())
	case errors.Is(err, ErrDocTooLarge):
		return agentErr(http.StatusRequestEntityTooLarge, "too_large", "%s", err.Error())
	case errors.Is(err, ErrDocPermission), errors.Is(err, ErrDocRepoArchived):
		return agentErr(http.StatusForbidden, "refused", "%s", err.Error())
	}
	return agentShareErr(err)
}

// leaseDriveArtifact is a task's artifact the attempt's tools may act on, by the task's index and the artifact's path.
func leaseDriveArtifact(ctx context.Context, d *leaseDriver, drive Drive, task int64, filePath string) (*anorak_model.Doc, error) {
	if drive.Person != nil {
		return nil, errDriveMineTask
	}
	return leaseDriveDoc(ctx, d, drive, task, filePath)
}

// AgentLeaseDriveState reads what a path holds for a card: with task, that task's artifact; with deleted, a file in the
// Drive's Deleted files; else a Drive file, a folder, or nothing.
func AgentLeaseDriveState(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, scope string, task, deleted int64, filePath string) (*agent.DriveState, error) {
	d, drive, _, err := leaseDriveWriter(ctx, runner, attemptID, gen, scope)
	if err != nil {
		return nil, err
	}
	if deleted != 0 {
		doc, err := GetBinDoc(ctx, drive, deleted)
		if errors.Is(err, ErrDocNotExist) {
			return nil, agentErr(http.StatusNotFound, "not_found", "no such file in Deleted files: list them with docs_list deleted")
		} else if err != nil {
			return nil, err
		}
		group, err := anorak_model.ListBinGroup(ctx, drive.Scope(), doc.DeleteGroup)
		if err != nil {
			return nil, err
		}
		return &agent.DriveState{
			Kind: agent.DriveStateDeleted, Path: doc.Path().String(), Size: doc.Size, MediaType: doc.MediaType, Revision: doc.Revisions,
			Group: len(group), Expires: BinExpires(doc).UTC().Format(time.RFC3339),
		}, nil
	}
	var doc *anorak_model.Doc
	if task != 0 {
		doc, err = leaseDriveArtifact(ctx, d, drive, task, filePath)
	} else {
		doc, err = leaseDriveDoc(ctx, d, drive, 0, filePath)
	}
	if err == nil {
		state := &agent.DriveState{
			Kind: agent.DriveStateFile, Path: doc.Path().String(), Revision: doc.Revisions, RevisionID: doc.LatestRevisionID, Size: doc.Size, MediaType: doc.MediaType,
			OnShare: doc.OnShare(), Outside: docOutsideName(doc), ShareVersion: ShareVersion(doc),
		}
		revisions, err := ListDocRevisions(ctx, doc)
		if err != nil {
			return nil, err
		}
		for _, rev := range revisions {
			state.Kept = append(state.Kept, agent.DriveKeptRevision{Number: rev.Number, ID: rev.ID})
			if rev.ID == doc.LatestRevisionID {
				if u, err := user_model.GetUserByID(ctx, rev.DoerID); err == nil {
					state.Writer = u.Name
				}
			}
		}
		return state, nil
	} else if task != 0 || !errors.Is(err, errNoSuchDriveFile) && !errors.Is(err, errNoSuchMineFile) {
		return nil, err
	}
	p, err := docs.NormalizePath(filePath)
	if err != nil {
		return nil, driveInvalid(err)
	}
	under, err := ListDocsUnder(ctx, drive, p.Lower())
	if err != nil {
		return nil, err
	} else if len(under) == 0 {
		return &agent.DriveState{Kind: agent.DriveStateMissing, Path: p.String()}, nil
	}
	return &agent.DriveState{Kind: agent.DriveStateFolder, Path: p.String(), Files: len(under), Print: DocFolderPrint(under)}, nil
}

// AgentLeaseDriveDeleted lists the Drive's Deleted files, newest delete first, at most 200.
func AgentLeaseDriveDeleted(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, scope string) ([]agent.DriveDeletedFile, error) {
	_, drive, err := leaseDriveReader(ctx, runner, attemptID, gen, scope)
	if err != nil {
		return nil, err
	}
	list, err := ListBin(ctx, drive)
	if err != nil {
		return nil, err
	}
	out := make([]agent.DriveDeletedFile, 0, min(len(list), 200))
	for _, doc := range list[:min(len(list), 200)] {
		out = append(out, agent.DriveDeletedFile{
			ID: doc.ID, Path: doc.Path().String(), Size: doc.Size, Group: doc.DeleteGroup, DeletedFolder: doc.DeletedFolder,
			Deleted: doc.DeletedUnix.AsTime().UTC().Format(time.RFC3339), Expires: BinExpires(doc).UTC().Format(time.RFC3339),
		})
	}
	return out, nil
}

// AgentDriveWrite is one docs_write: Size bytes of Body as the file at Path's new revision, only while BaseRevision
// (an ID) is still its latest, or with CreateOnly only where no file is.
type AgentDriveWrite struct {
	Scope, Path  string
	BaseRevision int64
	CreateOnly   bool
	Size         int64
	Body         io.Reader
	SHA256       string // the body's, hex, when the call names it
}

// AgentLeaseDriveWrite writes a Drive file for the turn's docs_write. The lease is checked again where the write
// commits, so a lease that ends meanwhile writes nothing.
func AgentLeaseDriveWrite(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, wr AgentDriveWrite) (*agent.DriveChangeAnswer, error) {
	d, drive, w, err := leaseDriveWriter(ctx, runner, attemptID, gen, wr.Scope)
	if err != nil {
		return nil, err
	}
	if wr.BaseRevision == 0 && !wr.CreateOnly {
		return nil, errDriveExpect
	}
	p, err := docs.NormalizePath(wr.Path)
	if err != nil {
		return nil, driveInvalid(err)
	}
	limits, err := GetDriveLimits(ctx, drive, docs.KindDoc)
	if err != nil {
		return nil, err
	}
	if wr.Size > limits.File {
		return nil, driveWriteErr(&DriveLimitError{ErrDocTooLarge, limits.File})
	}
	if err := checkLeaseTool(ctx, d, attemptID, "docs_write"); err != nil {
		return nil, err
	}
	body := newExactBody(wr.Body, wr.Size, wr.SHA256)
	unchanged := false
	doc, _, err := PutDoc(ctx, drive, w, PutDocOptions{
		Path: p.String(), Content: body, Size: wr.Size, BaseRevisionID: wr.BaseRevision, CreateOnly: wr.CreateOnly,
		Recheck: func(ctx context.Context) error {
			_, _, _, err := leaseDriveWriter(ctx, runner, attemptID, gen, wr.Scope)
			return err
		},
		Then: func(_ context.Context, _ *anorak_model.Doc, _ *anorak_model.DocRevision, same bool) { unchanged = same },
	})
	if body.changed {
		return nil, errCardContent
	} else if body.failed {
		return nil, errArtifactBody
	} else if err != nil {
		return nil, driveWriteErr(err)
	}
	return &agent.DriveChangeAnswer{Paths: []string{doc.Path().String()}, Revision: doc.Revisions, Unchanged: unchanged}, nil
}

// driveOpTools name the tool each change is, for checkLeaseTool.
var driveOpTools = map[string]string{
	agent.DriveOpMove: "docs_move", agent.DriveOpDelete: "docs_delete", agent.DriveOpRestore: "docs_restore",
	agent.DriveOpRestoreDeleted: "docs_restore", agent.DriveOpArtifactCopy: "artifact_copy", agent.DriveOpArtifactDelete: "artifact_delete",
}

// AgentLeaseDriveChange makes one of the turn's Drive changes other than a write.
func AgentLeaseDriveChange(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, c agent.DriveChange) (*agent.DriveChangeAnswer, error) {
	tool, ok := driveOpTools[c.Op]
	if !ok {
		return nil, errDriveOp
	}
	d, drive, w, err := leaseDriveWriter(ctx, runner, attemptID, gen, c.Scope)
	if err != nil {
		return nil, err
	}
	paths := func(list []*anorak_model.Doc) []string {
		out := make([]string, len(list))
		for i, doc := range list {
			out[i] = doc.Path().String()
		}
		return out
	}
	switch c.Op {
	case agent.DriveOpRestoreDeleted:
		if err := checkLeaseTool(ctx, d, attemptID, tool); err != nil {
			return nil, err
		}
		back, err := RestoreFromBin(ctx, drive, w, c.Deleted, strings.Trim(c.To, "/"), c.Group)
		if err != nil {
			return nil, driveWriteErr(err)
		}
		return &agent.DriveChangeAnswer{Paths: paths(back)}, nil
	case agent.DriveOpArtifactCopy, agent.DriveOpArtifactDelete:
		artifact, err := leaseDriveArtifact(ctx, d, drive, c.Task, c.Path)
		if err != nil {
			return nil, err
		}
		if c.Op == agent.DriveOpArtifactCopy {
			if c.Revision == 0 {
				return nil, errDriveExpect
			} else if err := checkLeaseTool(ctx, d, attemptID, tool); err != nil {
				return nil, err
			}
			copied, err := CopyArtifact(ctx, d.repo, w, artifact, c.Revision, c.To)
			if err != nil {
				return nil, driveWriteErr(err)
			}
			return &agent.DriveChangeAnswer{Paths: []string{copied.Path().String()}, Revision: copied.Revisions}, nil
		}
		if c.ExpectRevision == 0 {
			return nil, errDriveExpect
		} else if err := checkLeaseTool(ctx, d, attemptID, tool); err != nil {
			return nil, err
		}
		if err := DeleteDocExpecting(ctx, drive, w, artifact.ID, c.ExpectRevision); err != nil {
			return nil, driveWriteErr(err)
		}
		return &agent.DriveChangeAnswer{Paths: []string{artifact.Path().String()}}, nil
	}
	if c.ExpectRevision == 0 && c.ExpectFolder == "" || c.Op == agent.DriveOpRestore && (c.ExpectRevision == 0 || c.Revision == 0) {
		return nil, errDriveExpect
	}
	var doc *anorak_model.Doc
	if c.ExpectRevision != 0 {
		if doc, err = leaseDriveDoc(ctx, d, drive, 0, c.Path); err != nil {
			return nil, err
		}
	}
	if err := checkLeaseTool(ctx, d, attemptID, tool); err != nil {
		return nil, err
	}
	binDays := setting.AnorakDocs.BinDays
	switch {
	case c.Op == agent.DriveOpRestore:
		doc, _, err = RestoreDocRevision(ctx, drive, w, doc.ID, c.Revision, c.ExpectRevision)
		if err != nil {
			return nil, driveWriteErr(err)
		}
		return &agent.DriveChangeAnswer{Paths: []string{doc.Path().String()}, Revision: doc.Revisions}, nil
	case c.Op == agent.DriveOpMove && doc != nil:
		if doc, err = MoveDocAt(ctx, drive, w, doc.ID, c.ExpectRevision, c.To); err != nil {
			return nil, driveWriteErr(err)
		}
		return &agent.DriveChangeAnswer{Paths: []string{doc.Path().String()}}, nil
	case c.Op == agent.DriveOpMove:
		if _, err := MoveFolderAt(ctx, drive, w, c.Path, c.To, c.ExpectFolder); err != nil {
			return nil, driveWriteErr(err)
		}
		to, _ := docs.NormalizePath(c.To)
		return &agent.DriveChangeAnswer{Paths: []string{to.String()}}, nil
	case doc != nil:
		if err := DeleteDocExpecting(ctx, drive, w, doc.ID, c.ExpectRevision); err != nil {
			return nil, driveWriteErr(err)
		}
		return &agent.DriveChangeAnswer{Paths: []string{doc.Path().String()}, BinDays: binDays}, nil
	}
	gone, err := DeleteFolderAt(ctx, drive, w, c.Path, c.ExpectFolder)
	if err != nil {
		return nil, driveWriteErr(err)
	}
	return &agent.DriveChangeAnswer{Paths: paths(gone), BinDays: binDays}, nil
}
