// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	webpush_service "gitea.dev/services/webpush"
)

// pushRank orders the pushes one write may ask for; a write sends only its strongest.
var pushRank = map[webpush_service.Event]int{
	webpush_service.EventFinished:  1,
	webpush_service.EventPlanReady: 2,
	webpush_service.EventFailed:    3,
	webpush_service.EventNeedsYou:  4,
}

// taskPush is the push one durable write of a task asks for, from its events and the status it ends in, and false
// for none: an event counts only when the task ends in the status it leads to, so a turn that finished and queued
// its review in the same write pushes nothing. Only agents' and the system's events push; what the driver did
// themselves never does.
func taskPush(events []agent.Envelope, final agent.Status, driverID int64) (webpush_service.Event, bool) {
	var best webpush_service.Event
	for i := range events {
		e := &events[i]
		if e.Actor.Type == agent.ActorUser && e.Actor.UserID == driverID {
			continue
		}
		var event webpush_service.Event
		var leadsTo agent.Status
		if e.Kind == agent.KindTaskClosed {
			var d agent.TaskClosed
			if json.Unmarshal(e.Data, &d) != nil || d.Reason != "agent" { // a person's close, a merge or an archive
				continue
			}
			event, leadsTo = webpush_service.EventFinished, agent.StatusDone
		} else {
			trigger, changes, err := agent.TriggerOf(e)
			if err != nil || !changes {
				continue
			}
			switch trigger {
			case agent.TriggerApprovalRequested:
				event, leadsTo = webpush_service.EventNeedsYou, agent.StatusNeedsYou
			case agent.TriggerTurnPlanReady:
				event, leadsTo = webpush_service.EventPlanReady, agent.StatusPlanReady
			case agent.TriggerTurnFailed, agent.TriggerLeaseLostFinal:
				event, leadsTo = webpush_service.EventFailed, agent.StatusFailed
			case agent.TriggerTurnIdle:
				event, leadsTo = webpush_service.EventFinished, agent.StatusIdle
			default:
				continue
			}
		}
		if leadsTo == final && pushRank[event] > pushRank[best] {
			best = event
		}
	}
	return best, best != ""
}

// pushTaskWrite queues the push a committed write asks for, for the task's driver.
func pushTaskWrite(repo *repo_model.Repository, task *anorak_model.AgentTask, events []agent.Envelope) {
	event, ok := taskPush(events, task.Status, task.DriverID)
	if !ok || event == webpush_service.EventFinished && task.QueuedID != "" && endedWell(task) { // its waiting message is sent next
		return
	}
	tag := webpush_service.TaskTag(repo.ID, task.Index)
	subject := task.Title
	if subject == "" {
		subject = "Task #" + strconv.FormatInt(task.Index, 10)
	}
	webpush_service.Enqueue(&webpush_service.Item{
		UserID:   task.DriverID,
		Event:    event,
		RepoID:   repo.ID,
		Unit:     unit.TypeCode, // who can read the code can read its tasks (CanReadAgents)
		Subject:  subject,
		Repo:     repo.FullName(),
		URL:      repo.Link() + "/agents/" + strconv.FormatInt(task.Index, 10),
		Tag:      tag,
		Renotify: event == webpush_service.EventNeedsYou || event == webpush_service.EventPlanReady,
		Urgent:   event == webpush_service.EventNeedsYou,
	})
}
