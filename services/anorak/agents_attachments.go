// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"net/http"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/setting"
)

// The attachments of docs/anorak/agents.md ("Attachments"): files the driver uploads as the repo's attachments, then
// sends with a message, which links them to the task for its readers to download.

var errAttachment = agentErr(http.StatusUnprocessableEntity, "invalid_attachment", "an attachment is not one of your uploads here, or was sent already")

// ErrNoTaskAttachment is an attachment no message of the task sent.
var ErrNoTaskAttachment = errors.New("no such attachment of the task")

// MayAttach reports whether the doer may upload attachments for a task's next message: they drive it, and may run the
// repo's agents.
func MayAttach(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, index int64) (bool, error) {
	task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
	if err != nil || !has || task.DriverID != doer.ID {
		return false, err
	}
	return CanRunAgents(ctx, doer, perm, repo)
}

// messageAttachments are a message's attachments, each one of the doer's uploads in the repo that nothing holds yet:
// no issue, release or comment, no task, and no waiting message but the one named queued.
func messageAttachments(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, uuids []string, queued string) ([]agent.AttachmentRef, error) {
	if len(uuids) == 0 {
		return nil, nil
	}
	if len(uuids) > setting.Attachment.MaxFiles {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid_attachment", "a message holds at most %d attachments", setting.Attachment.MaxFiles)
	}
	refs := make([]agent.AttachmentRef, 0, len(uuids))
	for i, uuid := range uuids {
		if slices.Contains(uuids[:i], uuid) {
			continue
		}
		a, err := repo_model.GetAttachmentByUUID(ctx, uuid)
		if repo_model.IsErrAttachmentNotExist(err) {
			return nil, errAttachment
		} else if err != nil {
			return nil, err
		}
		if a.RepoID != repo.ID || a.UploaderID != doer.ID || a.IssueID != 0 || a.ReleaseID != 0 || a.CommentID != 0 {
			return nil, errAttachment
		}
		if _, linked, err := anorak_model.GetAgentAttachment(ctx, a.ID); err != nil {
			return nil, err
		} else if linked {
			return nil, errAttachment
		}
		if waits, err := queuedElsewhere(ctx, repo.ID, doer.ID, uuid, queued); err != nil {
			return nil, err
		} else if waits {
			return nil, errAttachment
		}
		refs = append(refs, agent.AttachmentRef{ID: a.UUID, Name: a.Name, Size: a.Size})
	}
	return refs, nil
}

// createAttachments are a create's attachments, as a message's, when the host of the doer's tasks in the repo gives them
// to the first turn.
func createAttachments(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, uuids []string) ([]agent.AttachmentRef, error) {
	if len(uuids) == 0 {
		return nil, nil
	}
	host, err := hostFor(ctx, repo, doer.ID)
	if err != nil {
		return nil, err
	}
	if host == nil || !slices.Contains(host.Capabilities.Extensions, agent.ExtensionFirstTurnAttachments) {
		return nil, agentErr(http.StatusUnprocessableEntity, "host_too_old", "the repository's agent host can't take files with a task's first instruction; update it to attach files")
	}
	return messageAttachments(ctx, repo, doer, uuids, "")
}

// RemoveUnsentAttachment removes one of the doer's uploads to the repo that no message sent or waits with, reporting
// whether there was one. It holds the repo's agent lock, so it can't remove a file a create or message checked and is
// about to link.
func RemoveUnsentAttachment(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, uuid string) (removed bool, err error) {
	err = globallock.LockAndDo(ctx, anorak_model.AgentRepoLockKey(repo.ID), func(ctx context.Context) error {
		if waits, err := queuedElsewhere(ctx, repo.ID, doer.ID, uuid, ""); err != nil || waits {
			return err
		}
		removed, err = removeUnsent(ctx, repo, doer.ID, uuid)
		return err
	})
	return removed, err
}

// removeUnsent is RemoveUnsentAttachment for a caller that holds the lock and knows no waiting message has the file.
func removeUnsent(ctx context.Context, repo *repo_model.Repository, uploaderID int64, uuid string) (bool, error) {
	a, err := repo_model.GetAttachmentByUUID(ctx, uuid)
	if repo_model.IsErrAttachmentNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if a.RepoID != repo.ID || a.UploaderID != uploaderID || a.IssueID != 0 || a.ReleaseID != 0 || a.CommentID != 0 {
		return false, nil
	}
	if _, linked, err := anorak_model.GetAgentAttachment(ctx, a.ID); err != nil || linked {
		return false, err
	}
	return true, repo_model.DeleteAttachment(ctx, a, true)
}

// linkMessageAttachments links a message's attachments to its task, as its projection: one that isn't the sender's
// unheld upload in this repo, as a mirrored or rebuilt journal's can be, is left out.
func linkMessageAttachments(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, e *agent.Envelope, refs []agent.AttachmentRef) error {
	for _, ref := range refs {
		a, err := repo_model.GetAttachmentByUUID(ctx, ref.ID)
		if repo_model.IsErrAttachmentNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		if a.RepoID != repo.ID || a.UploaderID != e.Actor.UserID || a.IssueID != 0 || a.ReleaseID != 0 || a.CommentID != 0 {
			continue
		}
		if err := anorak_model.LinkAgentAttachment(ctx, &anorak_model.AgentAttachment{OwnerID: repo.OwnerID, AttachmentID: a.ID, RepoID: repo.ID, TaskID: task.ID, Seq: e.Seq}); err != nil {
			return err
		}
	}
	return nil
}

// TaskAttachment is an attachment a task's message sent, for the task's readers, or ErrNoTaskAttachment.
func TaskAttachment(ctx context.Context, repo *repo_model.Repository, index int64, uuid string) (*repo_model.Attachment, error) {
	task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, ErrNoTaskAttachment
	}
	a, err := repo_model.GetAttachmentByUUID(ctx, uuid)
	if repo_model.IsErrAttachmentNotExist(err) {
		return nil, ErrNoTaskAttachment
	} else if err != nil {
		return nil, err
	}
	link, linked, err := anorak_model.GetAgentAttachment(ctx, a.ID)
	if err != nil {
		return nil, err
	} else if !linked || link.TaskID != task.ID || a.RepoID != repo.ID {
		return nil, ErrNoTaskAttachment
	}
	return a, nil
}

// AgentLeaseAttachment is an attachment of the attempt's task, while its lease is live, for the engine.
func AgentLeaseAttachment(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, uuid string) (*repo_model.Attachment, error) {
	repo, _, _, err := leaseSaveViewer(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	_, _, index, err := leaseTask(ctx, runner, attemptID)
	if err != nil {
		return nil, err
	}
	a, err := TaskAttachment(ctx, repo, index, uuid)
	if errors.Is(err, ErrNoTaskAttachment) {
		return nil, agentErr(http.StatusNotFound, "not_found", "no such attachment of the task")
	}
	return a, err
}
