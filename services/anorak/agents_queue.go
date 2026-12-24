// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/json"

	"xorm.io/builder"
)

// The driver's message that waits for the agent's turn to end (docs/anorak/agents.md, "The waiting message"). It is
// kept on the task's row and never in the journal until it is sent, and only its driver ever gets it.

// Why a waiting message is held: the task's turn ended, or paused, with something its driver decides first.
const (
	HeldApproval     = "approval"
	HeldPlan         = "plan"
	HeldQuestion     = "question"
	HeldReview       = "review"
	HeldFailed       = "failed"
	HeldStopped      = "stopped" // by the driver
	HeldStoppedOther = "stopped_other"
	HeldDone         = "done"
	HeldUnsent       = "unsent" // the turn ended well, but the message couldn't be sent
)

// QueuedHeld says why the task's waiting message is held, empty while a turn's end still sends it or none waits.
func QueuedHeld(task *anorak_model.AgentTask) string {
	if task.QueuedID == "" {
		return ""
	}
	switch task.Status {
	case agent.StatusNeedsYou:
		return HeldApproval
	case agent.StatusPlanReady:
		return HeldPlan
	case agent.StatusFailed:
		return HeldFailed
	case agent.StatusStopped:
		if task.FailReason == "driver" {
			return HeldStopped
		}
		return HeldStoppedOther
	case agent.StatusDone:
		return HeldDone
	case agent.StatusIdle:
		switch {
		case endedWell(task):
			return HeldUnsent
		case task.ReviewStalled != "":
			return HeldReview
		}
		return HeldQuestion
	}
	return ""
}

// endedWell reports whether the task's turn ended with nothing its driver decides first, which is when a waiting
// message is sent.
func endedWell(task *anorak_model.AgentTask) bool {
	return task.Status == agent.StatusIdle && task.ReviewStalled == "" && !(task.RepliesLive && len(task.Replies) > 0)
}

func errQueueMoved(task *anorak_model.AgentTask) error {
	e := agentErr(http.StatusConflict, "queue_moved", "the waiting message changed or was sent meanwhile")
	e.Current = map[string]any{"queued": task.QueuedID}
	return e
}

// withQueued is text and files added to the waiting message, if any.
func withQueued(q *agent.QueuedMessage, text string, files []string) (string, []string) {
	if q == nil {
		return text, files
	}
	all := make([]string, 0, len(q.Attachments)+len(files))
	for _, a := range q.Attachments {
		all = append(all, a.ID)
	}
	if text != "" && q.Text != "" {
		text = q.Text + "\n\n" + text
	}
	return cmp.Or(text, q.Text), append(all, files...)
}

// planQueue carries out a queue command that only changes the waiting message, storing its receipt in the same
// transaction so a retry never adds the text twice. It reports false for a message that needs no waiting, which the
// caller sends. It runs under the repo's agent lock, on the task caught up with its journal.
func planQueue(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask, cmd AgentCommand, receipt *anorak_model.AgentReceipt, result *AgentCommandResult) (bool, error) {
	switch {
	case task == nil:
		return false, errAgentsNotFound
	case task.NodeRunID != 0:
		return false, pipelineTaskRefusal(task)
	case task.DriverID != doer.ID:
		return false, agentErr(http.StatusForbidden, "forbidden", "not allowed on this task")
	}
	next := *task
	var drop *agent.QueuedMessage
	if cmd.Op == OpUnqueue {
		if task.QueuedID == "" || cmd.Queued != task.QueuedID {
			return false, errQueueMoved(task)
		}
		if !cmd.KeepFiles {
			drop = task.Queued
		}
		next.QueuedID, next.Queued = "", nil
	} else {
		if ok, err := CanRunAgents(ctx, doer, perm, repo); err != nil || !ok {
			return false, cmp.Or[error](err, agentErr(http.StatusForbidden, "forbidden", "not allowed on this task"))
		}
		if !task.Status.IsActive() && (cmd.AfterSeq == task.HeadSeq || task.QueuedID == "" && cmd.Turn == task.TurnID && endedWell(task)) {
			return false, nil
		}
		if !cmd.Mode.Valid() {
			return false, agentErr(http.StatusUnprocessableEntity, "invalid", "mode must be plan or build")
		}
		if err := sameFilesWorkRefusal(ctx, repo, task, cmd.Mode); err != nil {
			return false, err
		}
		sanitizer, err := newTaskSanitizer(ctx, task)
		if err != nil {
			return false, err
		}
		text, files := withQueued(task.Queued, sanitizer.String(cmd.Text), cmd.Attachments)
		if text == "" && len(files) == 0 {
			return false, agentErr(http.StatusUnprocessableEntity, "invalid", "the message is empty")
		}
		if err := agent.CheckUserText(text); err != nil {
			return false, agentErr(http.StatusRequestEntityTooLarge, "too_large", "the waiting message would be over %d bytes", agent.MaxFieldBytes)
		}
		refs, err := messageAttachments(ctx, repo, doer, files, task.QueuedID)
		if err != nil {
			return false, err
		}
		next.QueuedID, next.Queued = newAgentID(), &agent.QueuedMessage{Text: text, Mode: cmd.Mode, Attachments: refs}
	}
	result.Seq, result.Status = task.HeadSeq, task.Status
	err := db.WithTx(ctx, func(ctx context.Context) error {
		if err := anorak_model.SetQueuedMessage(ctx, &next); err != nil {
			return err
		}
		stored, err := storeReceipt(ctx, receipt, result)
		if err == nil && !stored {
			return errInProgress // another claimant runs the command
		}
		return err
	})
	if err != nil {
		return false, err
	}
	removeQueuedFiles(ctx, repo, task, drop)
	return true, nil
}

// removeQueuedFiles deletes the files of a waiting message that is gone without being sent. A failure leaves them, as
// any upload never sent.
func removeQueuedFiles(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, q *agent.QueuedMessage) {
	if q == nil {
		return
	}
	for _, ref := range q.Attachments {
		if _, err := removeUnsent(ctx, repo, task.DriverID, ref.ID); err != nil {
			logAgentError("waiting message's file", repo, task.Index, err)
		}
	}
}

// queuedElsewhere reports whether a waiting message of the driver's in the repo, other than the one named except,
// holds the upload.
func queuedElsewhere(ctx context.Context, repoID, driverID int64, uuid, except string) (bool, error) {
	var tasks []*anorak_model.AgentTask
	err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID, "driver_id": driverID}.And(builder.Neq{"queued_id": ""}, builder.Neq{"queued_id": except})).
		Cols("id", "queued").Find(&tasks)
	return slices.ContainsFunc(tasks, func(t *anorak_model.AgentTask) bool {
		return t.Queued != nil && slices.ContainsFunc(t.Queued.Attachments, func(a agent.AttachmentRef) bool { return a.ID == uuid })
	}), err
}

func sendQueuedCommand(task *anorak_model.AgentTask) AgentCommand {
	return AgentCommand{Op: OpMessage, Now: true, Queued: task.QueuedID, Turn: task.TurnID, Mode: task.Queued.Mode, IdempotencyKey: "queued-" + task.QueuedID}
}

// queuedAfterTurn are the events that send the task's waiting message as its driver, for the write that ends the turn
// with events: none when it is held, or when it needs a write of its own (sendQueued): a first Work turn names branches
// under other locks than a runner's write holds. An error holds it too, as the turn's end must not fail on it.
func queuedAfterTurn(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, events []agent.Envelope) []agent.Envelope {
	if task.QueuedID == "" || task.Queued == nil {
		return nil
	}
	after, err := planQueuedAfterTurn(ctx, repo, task, events)
	if err != nil {
		logAgentError("send the waiting message", repo, task.Index, err)
		return nil
	}
	if !fitsJournal(slices.Concat(events, after)) {
		return nil
	}
	return after
}

// fitsJournal reports whether one write can hold the events, with room for the fields the write fills in.
func fitsJournal(events []agent.Envelope) bool {
	size := 512 * len(events)
	for _, e := range events {
		b, err := json.Marshal(e)
		if err != nil {
			return false
		}
		size += len(b)
	}
	return len(events) <= journal.MaxBatchEvents && size <= journal.MaxBatchBytes
}

func planQueuedAfterTurn(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, events []agent.Envelope) ([]agent.Envelope, error) {
	next := *task
	apply := func(events []agent.Envelope) error {
		for _, e := range events {
			e.V, e.Task, e.Seq, e.Time = agent.EnvelopeVersion, task.Index, next.HeadSeq+1, agentNow()
			if err := applyEventState(&next, &e); err != nil {
				return err
			}
		}
		return nil
	}
	if err := apply(events); err != nil {
		return nil, err
	}
	if !endedWell(&next) || next.Branch == "" && next.WorkspaceMode != agent.WorkspaceSameFiles && next.Queued.Mode == agent.PhaseBuild {
		return nil, nil
	}
	driver, perm, err := queuedSender(ctx, repo, &next)
	if err != nil {
		return nil, err
	}
	after, err := planCommand(ctx, driver, perm, repo, &next, next.Index, sendQueuedCommand(&next))
	if err != nil {
		return nil, err
	}
	sanitizer, err := newTaskSanitizer(ctx, task)
	if err != nil {
		return nil, err
	}
	for i := range after {
		if after[i].Data, _, err = sanitizer.SanitizeData(after[i].Data, false); err != nil {
			return nil, err
		}
	}
	return after, apply(after) // checked as the write will, which would fail with the runner's events
}

func queuedSender(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask) (*user_model.User, access_model.Permission, error) {
	driver, err := user_model.GetUserByID(ctx, task.DriverID)
	if err != nil {
		return nil, access_model.Permission{}, fmt.Errorf("driver: %w", err)
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, driver)
	return driver, perm, err
}

// sendQueued sends the waiting message of a task whose turn ended well without it (queuedAfterTurn), as its driver
// would. A failure leaves it held for them.
func sendQueued(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask) error {
	if task.QueuedID == "" || task.Queued == nil || !endedWell(task) {
		return nil
	}
	driver, perm, err := queuedSender(ctx, repo, task)
	if err != nil {
		return err
	}
	_, err = RunAgentCommand(ctx, driver, perm, repo, task.Index, sendQueuedCommand(task))
	if refused, ok := errors.AsType[*AgentError](err); ok && (refused.Code == "queue_moved" || refused.Code == "stale") {
		return nil // edited, sent or overtaken by its driver meanwhile
	}
	return err
}
