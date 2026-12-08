// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
)

// savedEventID is the ID of the workspace.saved a save writes to one task: the same on every try, so the task gets it
// once, in the shape of the journal's IDs.
func savedEventID(operation string, repoID, index int64) string {
	return derivedEventID(fmt.Appendf(nil, "workspace.saved\x00%s\x00%d\x00%d", operation, repoID, index))
}

// derivedEventID is an event ID derived from what names the event, in the shape of the journal's IDs.
func derivedEventID(name []byte) string {
	sum := sha256.Sum256(name)
	b := sum[:16]
	b[6] = 0x70 | b[6]&0x0f
	b[8] = 0x80 | b[8]&0x3f
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// notifyAgentSave writes workspace.saved to each task a complete save's manifest names, through the write path, and
// marks the save notified once each has it. A task that already has it, by its ID, gets nothing more; a damaged one is
// left out, reported.
func notifyAgentSave(ctx context.Context, save *anorak_model.AgentSave) error {
	if save.State != anorak_model.SaveComplete || save.NotifiedUnix != 0 {
		return nil
	}
	repo, err := repo_model.GetRepositoryByID(ctx, save.RepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return nil // its saves go with it
	}
	if err != nil {
		return err
	}
	var tasks []int64
	if save.Manifest != nil {
		tasks = slices.Compact(slices.Sorted(slices.Values(save.Manifest.Tasks)))
	}
	for _, index := range tasks {
		_, err := appendAgentTask(ctx, repo, index, func(task *anorak_model.AgentTask) (*writePlan, error) {
			if task == nil {
				return &writePlan{done: true}, nil // a task the host named that the server never had
			}
			e, owed, err := savedEventOwed(ctx, save, task)
			if err != nil || !owed {
				return &writePlan{done: true}, err
			}
			return &writePlan{events: []agent.Envelope{e}}, nil
		})
		if errors.Is(err, errAgentsDamaged) {
			log.Error("%s agents note saved work %d on damaged task %d of repo %d", logPrefix, save.ID, index, save.RepoID)
			continue
		}
		if err != nil {
			return err
		}
	}
	return anorak_model.MarkAgentSaveNotified(ctx, save.ID)
}

// notifyAgentSaves writes the workspace.saved events still missing, after a crash between a save's receipt and its
// events or a failed write, of a repo or, for 0, of every repo, a bounded number of saves at a time.
func notifyAgentSaves(ctx context.Context, repoID int64) {
	saves, err := anorak_model.FindUnnotifiedAgentSaves(ctx, repoID, 100)
	if err != nil {
		log.Error("%s agents find saved work to note: %v", logPrefix, err)
		return
	}
	for _, s := range saves {
		if err := notifyAgentSave(ctx, s); err != nil {
			log.Error("%s agents note saved work %d: %v", logPrefix, s.ID, err)
		}
	}
}

// savedEventOwed is the workspace.saved a complete save owes the task, and whether the task doesn't have it yet. Call
// it in the task's write plan, under the repo's lock.
func savedEventOwed(ctx context.Context, save *anorak_model.AgentSave, task *anorak_model.AgentTask) (agent.Envelope, bool, error) {
	id := savedEventID(save.Operation, save.RepoID, task.Index)
	if _, has, err := anorak_model.GetAgentEventByKey(ctx, task.ID, id); err != nil || has {
		return agent.Envelope{}, false, err
	}
	data, err := json.Marshal(agent.WorkspaceSaved{SavedID: save.ID, Reason: save.Reason})
	if err != nil {
		return agent.Envelope{}, false, err
	}
	return agent.Envelope{ID: id, Kind: agent.KindWorkspaceSaved, Actor: agent.Actor{Type: agent.ActorSystem}, Data: data}, true, nil
}

// savedEventsOwed are the workspace.saved events every complete save owes the task, for a grant to write before its
// attempt.started, under the repo's lock, so the turn's conversation holds all work saved before it starts, whatever
// completes or fails to write meanwhile.
func savedEventsOwed(ctx context.Context, task *anorak_model.AgentTask) ([]agent.Envelope, error) {
	saves, err := anorak_model.FindUnnotifiedAgentSaves(ctx, task.RepoID, 0)
	if err != nil {
		return nil, err
	}
	var events []agent.Envelope
	for _, s := range saves {
		if s.Manifest == nil || !slices.Contains(s.Manifest.Tasks, task.Index) {
			continue
		}
		e, owed, err := savedEventOwed(ctx, s, task)
		if err != nil {
			return nil, err
		}
		if owed {
			events = append(events, e)
		}
	}
	return events, nil
}

// eventsOwed are the events a grant writes before its attempt.started: the workspace.saved events and the
// artifact.published events the task lacks.
func eventsOwed(ctx context.Context, task *anorak_model.AgentTask) ([]agent.Envelope, error) {
	saved, err := savedEventsOwed(ctx, task)
	if err != nil {
		return nil, err
	}
	artifacts, err := artifactEventsOwed(ctx, task)
	return append(saved, artifacts...), err
}

// drainSavedEvents writes the events the task is owed (eventsOwed) in full batches, each in its own commit, until
// fewer than a batch are left, which a grant then writes in its own batch ahead of its attempt.started. Saves still
// completing faster than it writes leave it busy after a few batches; each one written stays.
func drainSavedEvents(ctx context.Context, repo *repo_model.Repository, index int64) error {
	for range maxAppendTries {
		more := false
		if _, err := appendAgentTask(ctx, repo, index, func(task *anorak_model.AgentTask) (*writePlan, error) {
			if task == nil {
				return &writePlan{done: true}, nil
			}
			events, err := eventsOwed(ctx, task)
			if err != nil || len(events) < journal.MaxBatchEvents {
				return &writePlan{done: true}, err
			}
			more = true
			return &writePlan{events: events[:journal.MaxBatchEvents]}, nil
		}); err != nil || !more {
			return err
		}
	}
	return errAgentsBusy
}

// PendingAgentSaves maps each of the repo's tasks to its saves not uploaded yet.
func PendingAgentSaves(ctx context.Context, repo *repo_model.Repository) (map[int64][]*anorak_model.AgentSave, error) {
	return anorak_model.PendingAgentSavesOfTasks(ctx, repo.ID)
}
