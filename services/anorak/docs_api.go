// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/setting"
)

// DriveAPIWriter is who writes through the Drive API: the
// signed-in person, or with an agent's push token (attemptID set) that attempt's task as its driver, so its revisions
// record the task. A person's own Drive takes an agent only where its turn reads that Drive too (leaseDriveMine).
func DriveAPIWriter(ctx context.Context, d Drive, w DocWriter, attemptID string) (DocWriter, error) {
	if attemptID == "" {
		return w, nil
	}
	attempt, has, err := anorak_model.GetAgentAttempt(ctx, attemptID)
	if err != nil {
		return w, err
	} else if !has {
		return w, ErrDocPermission
	}
	task, has, err := db.GetByID[anorak_model.AgentTask](ctx, attempt.TaskID)
	if err != nil {
		return w, err
	} else if !has {
		return w, ErrDocPermission
	}
	if d.Person != nil {
		turn, has, err := anorak_model.GetAgentTurn(ctx, attempt.TurnID)
		if err != nil {
			return w, err
		} else if !has || w.Doer == nil || !leaseDriveMine(task, turn, w.Doer) {
			return w, ErrDocPermission
		}
	}
	w.Task = task
	return w, nil
}

// CopyArtifact writes a revision of a task's artifact, the latest for 0, into the repo's Drive as a new file at to,
// under the Drive's own type rules; a path that has a file is refused (ErrDocExists).
func CopyArtifact(ctx context.Context, repo *repo_model.Repository, w DocWriter, artifact *anorak_model.Doc, revisionID int64, to string) (*anorak_model.Doc, error) {
	rev, obj, err := OpenDocRevision(ctx, artifact, cmp.Or(revisionID, artifact.LatestRevisionID))
	if err != nil {
		return nil, err
	}
	defer obj.Close()
	if !docs.Allowed(docs.KindDoc, rev.MediaType, setting.AnorakDocs.AllowedTypes) {
		return nil, docs.ErrType
	}
	doc, _, err := PutDoc(ctx, RepoDrive(repo), w, PutDocOptions{Path: to, Content: obj, Size: rev.Size, CreateOnly: true})
	return doc, err
}
