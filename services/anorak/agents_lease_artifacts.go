// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/json"
)

// Artifacts a turn publishes: files in the repo's Drive store
// under the task's own paths, written as the turn's credential owner while the driver may still act, each revision
// noted on the task by an artifact.published the server writes.

var errArtifactBody = agentErr(http.StatusUnprocessableEntity, "invalid", "the body isn't the size X-Anorak-Artifact-Size declares")

// leaseArtifactWriter is the attempt's turn's driver, as leaseTurnDriver, in a planning or build turn.
func leaseArtifactWriter(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64) (*leaseDriver, error) {
	d, err := leaseTurnDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	if d.turn.Mode != agent.PhasePlan && d.turn.Mode != agent.PhaseBuild {
		return nil, agentErr(http.StatusForbidden, "refused", "only planning and build turns publish artifacts")
	}
	return d, nil
}

// AgentArtifactPublish is one publish: the artifact's path in the task's set, a title or "" to keep it, and Size bytes
// of Body.
type AgentArtifactPublish struct {
	Name, Title string
	Size        int64
	Body        io.Reader
	SHA256      string // the body's, hex, when the call names it
}

// artifactTitle is a title as an artifact keeps it: one line, at most 255 characters.
func artifactTitle(s string) string {
	s, n := agent.CleanLine(s), 0
	for i := range s {
		if n == 255 {
			return s[:i]
		}
		n++
	}
	return s
}

// AgentLeasePublishArtifact writes one of the turn's task's artifacts and notes it on the task, answering it as it now
// is. The lease is checked again where the write commits, so a lease that ends meanwhile writes nothing.
func AgentLeasePublishArtifact(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, pub AgentArtifactPublish) (*agent.ArtifactAnswer, error) {
	d, err := leaseArtifactWriter(ctx, runner, attemptID, gen)
	if err == nil {
		err = checkLeaseTool(ctx, d, attemptID, "publish_artifact")
	}
	if err != nil {
		return nil, err
	}
	p, err := docs.NormalizePath(pub.Name)
	if err != nil {
		return nil, driveInvalid(err)
	}
	limits, err := GetDriveLimits(ctx, RepoDrive(d.repo), docs.KindArtifact)
	if err != nil {
		return nil, err
	}
	if pub.Size > limits.File {
		return nil, agentErr(http.StatusRequestEntityTooLarge, "too_large", "%s", (&DriveLimitError{ErrDocTooLarge, limits.File}).Error())
	}
	owner, err := user_model.GetUserByID(ctx, d.turn.Identity.CredentialOwnerID)
	if user_model.IsErrUserNotExist(err) {
		return nil, errFenced
	} else if err != nil {
		return nil, err
	}
	body := newExactBody(pub.Body, pub.Size, pub.SHA256)
	unchanged := false
	doc, _, err := PutArtifact(ctx, d.repo, DocWriter{Doer: owner, Task: d.task}, PutDocOptions{
		Path: p.String(), Content: body, Size: pub.Size, Title: artifactTitle(pub.Title),
		Before: func(ctx context.Context) error { // what an earlier write left out, before this one may prune its revisions
			return writeArtifactEventsLocked(context.WithoutCancel(ctx), d.repo, d.task.Index)
		},
		Recheck: func(ctx context.Context) error {
			_, err := leaseArtifactWriter(ctx, runner, attemptID, gen)
			return err
		},
		Then: func(ctx context.Context, _ *anorak_model.Doc, _ *anorak_model.DocRevision, same bool) {
			unchanged = same
			logAgentError("note artifacts", d.repo, d.task.Index, writeArtifactEventsLocked(context.WithoutCancel(ctx), d.repo, d.task.Index))
		},
	})
	switch {
	case body.changed:
		return nil, errCardContent
	case body.failed:
		return nil, errArtifactBody
	case errors.Is(err, ErrDocQuota):
		return nil, agentErr(http.StatusRequestEntityTooLarge, "quota", "%s", err.Error())
	case errors.Is(err, ErrDocTooLarge):
		return nil, agentErr(http.StatusRequestEntityTooLarge, "too_large", "%s", err.Error())
	case errors.Is(err, ErrDocPermission), errors.Is(err, ErrDocRepoArchived):
		return nil, agentErr(http.StatusForbidden, "refused", "%s", err.Error())
	case errors.Is(err, ErrDocExists), errors.Is(err, ErrDocFolderClash), errors.Is(err, docs.ErrPath):
		return nil, driveInvalid(err)
	case err != nil:
		return nil, err
	}
	return &agent.ArtifactAnswer{Path: doc.Path().String(), Title: doc.Title, MediaType: doc.MediaType, Size: doc.Size, Revision: doc.Revisions, Unchanged: unchanged}, nil
}

// exactBody reads exactly left bytes, and fails a body that ends sooner or goes on past them. It looks for the body's
// end as soon as the last byte is read, as a storage that knows the size reads no further, and the host's body ends only
// once its file is known whole.
type exactBody struct {
	r      io.Reader
	left   int64
	failed bool
	ended  bool
	// want is the SHA-256 (hex) the body must have, as a card pins it, and changed says it hadn't: the read fails at
	// its end, so the store never commits it
	want    string
	sum     hash.Hash
	changed bool
}

var errCardContent = agentErr(http.StatusConflict, "conflict", "the file isn't the one the card showed: ask again")

func newExactBody(r io.Reader, size int64, want string) *exactBody {
	return &exactBody{r: r, left: size, want: want, sum: sha256.New()}
}

func (b *exactBody) Read(p []byte) (int, error) {
	if b.ended {
		return 0, io.EOF
	}
	n := 0
	if b.left > 0 {
		var err error
		n, err = b.r.Read(p[:min(int64(len(p)), b.left)])
		b.left -= int64(n)
		b.sum.Write(p[:n])
		switch {
		case errors.Is(err, io.EOF) && b.left > 0:
			b.failed = true
			return n, errArtifactBody
		case err != nil && !errors.Is(err, io.EOF):
			return n, err
		case b.left > 0:
			return n, nil
		}
	}
	var one [1]byte
	m, err := io.ReadFull(b.r, one[:])
	switch {
	case m > 0:
		b.failed = true
		return n, errArtifactBody
	case !errors.Is(err, io.EOF):
		return n, err
	case b.want != "" && hex.EncodeToString(b.sum.Sum(nil)) != b.want:
		b.changed = true
		return n, errCardContent
	}
	b.ended = true
	return n, io.EOF
}

// artifactEventID is the ID of the artifact.published of a revision: the same on every try, so the task gets it once.
func artifactEventID(repoID, revisionID int64) string {
	return derivedEventID(fmt.Appendf(nil, "artifact.published\x00%d\x00%d", repoID, revisionID))
}

// artifactEventsOwed are the artifact.published events the task lacks for its artifacts' kept revisions, oldest first.
// Call it in the task's write plan, under the repo's lock.
func artifactEventsOwed(ctx context.Context, task *anorak_model.AgentTask) ([]agent.Envelope, error) {
	revisions, byID, err := anorak_model.ListTaskArtifactRevisions(ctx, task.RepoID, task.ID)
	if err != nil || len(revisions) == 0 {
		return nil, err
	}
	ids := make([]string, len(revisions))
	for i, rev := range revisions {
		ids[i] = artifactEventID(task.RepoID, rev.ID)
	}
	held, err := anorak_model.AgentEventIDsHeld(ctx, task.ID, ids)
	if err != nil {
		return nil, err
	}
	var events []agent.Envelope
	for i, rev := range revisions {
		doc := byID[rev.DocID]
		if held.Contains(ids[i]) || doc == nil {
			continue
		}
		data, err := json.Marshal(agent.ArtifactPublished{
			DocID: doc.ID, RevisionID: rev.ID, Number: rev.Number, Path: doc.Path().String(), Title: doc.Title, MediaType: rev.MediaType, Size: rev.Size,
		})
		if err != nil {
			return nil, err
		}
		events = append(events, agent.Envelope{ID: ids[i], Kind: agent.KindArtifactPublished, Actor: agent.Actor{Type: agent.ActorSystem}, Data: data})
	}
	return events, nil
}

// writeArtifactEventsLocked writes every artifact.published event the task lacks, a batch at a time, under the repo's
// lock its caller holds. A damaged task takes none, which isn't a failure: nothing can be written to it.
func writeArtifactEventsLocked(ctx context.Context, repo *repo_model.Repository, index int64) error {
	for range maxAppendTries {
		more := false
		r := *repo
		_, err := appendAgentTaskLocked(ctx, &r, index, func(task *anorak_model.AgentTask) (*writePlan, error) {
			if task == nil {
				return &writePlan{done: true}, nil
			}
			events, err := artifactEventsOwed(ctx, task)
			if err != nil || len(events) == 0 {
				return &writePlan{done: true}, err
			}
			more = len(events) > journal.MaxBatchEvents
			return &writePlan{events: events[:min(len(events), journal.MaxBatchEvents)]}, nil
		})
		if errors.Is(err, errAgentsDamaged) || err == nil && !more {
			return nil
		} else if err != nil {
			return err
		}
	}
	return errAgentsBusy
}

// owedArtifactEventsLocked is writeArtifactEventsLocked for the task with this ID, a failure logged.
func owedArtifactEventsLocked(ctx context.Context, repo *repo_model.Repository, taskID int64) {
	task, has, err := db.GetByID[anorak_model.AgentTask](ctx, taskID)
	if err != nil || !has {
		logAgentError("note artifacts", repo, 0, err)
		return
	}
	logAgentError("note artifacts", repo, task.Index, writeArtifactEventsLocked(ctx, repo, task.Index))
}

// noteArtifactDeletedLocked writes artifact.deleted to the deleted artifact's task, under the repo's lock its caller
// holds, once per artifact. A task that is gone or damaged gets nothing; a failure is logged.
func noteArtifactDeletedLocked(ctx context.Context, repo *repo_model.Repository, doc *anorak_model.Doc, doer *user_model.User) {
	task, has, err := db.GetByID[anorak_model.AgentTask](ctx, doc.TaskID)
	if err != nil || !has {
		logAgentError("note a deleted artifact", repo, 0, err)
		return
	}
	data, err := json.Marshal(agent.ArtifactDeleted{DocID: doc.ID, Path: doc.Path().String(), Title: doc.Title})
	if err != nil {
		logAgentError("note a deleted artifact", repo, task.Index, err)
		return
	}
	id := derivedEventID(fmt.Appendf(nil, "artifact.deleted\x00%d\x00%d", repo.ID, doc.ID))
	r := *repo
	_, err = appendAgentTaskLocked(ctx, &r, task.Index, func(t *anorak_model.AgentTask) (*writePlan, error) {
		if t == nil || t.ID != task.ID {
			return &writePlan{done: true}, nil
		}
		if _, held, err := anorak_model.GetAgentEventByKey(ctx, t.ID, id); err != nil || held {
			return &writePlan{done: true}, err
		}
		return &writePlan{events: []agent.Envelope{{ID: id, Kind: agent.KindArtifactDeleted, Actor: agent.Actor{Type: agent.ActorUser, UserID: doer.ID}, Data: data}}}, nil
	})
	logAgentError("note a deleted artifact", repo, task.Index, err)
}
