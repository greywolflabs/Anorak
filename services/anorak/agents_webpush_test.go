// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	webpush_service "gitea.dev/services/webpush"

	"github.com/stretchr/testify/assert"
)

func TestTaskPush(t *testing.T) {
	const driver = 7
	ev := func(kind agent.Kind, actor agent.Actor, data any) agent.Envelope {
		b, _ := json.Marshal(data)
		return agent.Envelope{Kind: kind, Actor: actor, Data: b}
	}
	runner := agent.Actor{Type: agent.ActorRunner, RunnerID: 1}
	system := agent.Actor{Type: agent.ActorSystem}
	person := agent.Actor{Type: agent.ActorUser, UserID: driver}
	other := agent.Actor{Type: agent.ActorUser, UserID: 8}
	idle := ev(agent.KindTurnCompleted, runner, agent.TurnCompleted{})
	for name, c := range map[string]struct {
		events []agent.Envelope
		final  agent.Status
		want   webpush_service.Event
	}{
		"approval":            {[]agent.Envelope{ev(agent.KindApprovalRequested, runner, map[string]any{})}, agent.StatusNeedsYou, webpush_service.EventNeedsYou},
		"plan":                {[]agent.Envelope{ev(agent.KindTurnCompleted, runner, agent.TurnCompleted{PlanRevision: "r2"})}, agent.StatusPlanReady, webpush_service.EventPlanReady},
		"idle":                {[]agent.Envelope{idle}, agent.StatusIdle, webpush_service.EventFinished},
		"failed":              {[]agent.Envelope{ev(agent.KindTurnFailed, runner, map[string]any{})}, agent.StatusFailed, webpush_service.EventFailed},
		"last lease lost":     {[]agent.Envelope{ev(agent.KindLeaseLost, system, agent.LeaseLost{Losses: agent.MaxLeaseLosses})}, agent.StatusFailed, webpush_service.EventFailed},
		"lease lost, retried": {[]agent.Envelope{ev(agent.KindLeaseLost, system, agent.LeaseLost{Losses: 1})}, agent.StatusQueued, ""},
		"review queued":       {[]agent.Envelope{idle, ev(agent.KindReviewRequested, system, map[string]any{})}, agent.StatusQueued, ""},
		"agent closes":        {[]agent.Envelope{ev(agent.KindTurnCompleted, runner, agent.TurnCompleted{Close: true}), ev(agent.KindTaskClosed, system, agent.TaskClosed{Reason: "agent"})}, agent.StatusDone, webpush_service.EventFinished},
		"another closes":      {[]agent.Envelope{ev(agent.KindTaskClosed, other, agent.TaskClosed{Reason: "closed"})}, agent.StatusDone, ""},
		"merged":              {[]agent.Envelope{ev(agent.KindTaskClosed, system, agent.TaskClosed{Reason: "merged"})}, agent.StatusDone, ""},
		"archived":            {[]agent.Envelope{ev(agent.KindTaskClosed, person, agent.TaskClosed{Reason: agent.CloseArchived})}, agent.StatusDone, ""},
		"plan edited":         {[]agent.Envelope{ev(agent.KindPlanRevised, person, map[string]any{})}, agent.StatusPlanReady, ""},
		"stopped":             {[]agent.Envelope{ev(agent.KindTaskStopped, person, map[string]any{})}, agent.StatusStopped, ""},
		"driver's own":        {[]agent.Envelope{ev(agent.KindTurnFailed, person, map[string]any{})}, agent.StatusFailed, ""},
		"strongest wins":      {[]agent.Envelope{idle, ev(agent.KindApprovalRequested, runner, map[string]any{})}, agent.StatusNeedsYou, webpush_service.EventNeedsYou},
		"approval answered":   {[]agent.Envelope{ev(agent.KindApprovalRequested, runner, map[string]any{}), ev(agent.KindApprovalAnswered, person, map[string]any{})}, agent.StatusRunning, ""},
	} {
		got, ok := taskPush(c.events, c.final, driver)
		assert.Equal(t, c.want, got, name)
		assert.Equal(t, c.want != "", ok, name)
	}
}
