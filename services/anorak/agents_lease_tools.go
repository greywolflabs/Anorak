// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
)

// The runner tools' groups on their lease routes (docs/anorak/agents.md, "Runner tools"): the server follows the
// task's answer too, so a runner can't skip it.

type leaseApprovalKey struct{}

// WithLeaseApproval keeps the request_id of the card a runner's call says it runs under, from agent.ApprovalHeader.
func WithLeaseApproval(ctx context.Context, requestID string) context.Context {
	return context.WithValue(ctx, leaseApprovalKey{}, requestID)
}

var (
	errToolNotAllowed = agentErr(http.StatusForbidden, "refused", "the driver hasn't allowed this call on a card: ask again")
	errCardMismatch   = agentErr(http.StatusForbidden, "refused", "this call isn't the one the driver allowed on the card: ask again")
	errOlderHost      = agentErr(http.StatusForbidden, "refused", "this agent host is older than Anorak and can't ask on a card Anorak makes: update the agent host")
)

// checkLeaseTool lets a call of a runner tool through its group's answer: Do it passes, Never refuses, and Ask me
// passes only under a card of the tool in this attempt that the driver allowed and no call used yet, which this uses
// up. The card is the one the call names, made and sealed by the server, and passes only the request it pins; one that
// doesn't match stays unused. A card without a seal, an older host's, passes nothing.
func checkLeaseTool(ctx context.Context, d *leaseDriver, attemptID, tool string) error {
	return checkLeaseToolIn(ctx, d, attemptID, tool, agent.ToolGroups[tool])
}

// checkLeaseToolIn is checkLeaseTool for a tool of group, which a tool named by the turn has.
func checkLeaseToolIn(ctx context.Context, d *leaseDriver, attemptID, tool, group string) error {
	switch d.task.Permissions.Resolve(false)[group] {
	case agent.PermissionDo:
		if !agent.AlwaysAsks[tool] {
			return nil
		}
	case agent.PermissionNever:
		e := agentErr(http.StatusForbidden, "refused", "%s", agent.PermissionNeverMessage(group))
		e.Group = group
		return e
	}
	named, _ := ctx.Value(leaseApprovalKey{}).(string)
	pin, pinned, sealed := leaseRequestPin(ctx, tool), map[string]bool{}, map[string]bool{}
	if agent.ServerGranted[tool] && named == "" && pin != "" { // a call the driver's Always for this task covers names no card
		if granted, err := startAppGranted(ctx, d, pin); err != nil || granted {
			return err
		}
	}
	allowed, err := allowedCards(ctx, d, attemptID, func(r *agent.ApprovalRequested) bool {
		if r.Permission != nil || strings.TrimPrefix(r.Tool, pipeline.MCPEnginePrefix) != tool || named != "" && r.RequestID != named {
			return false
		}
		pinned[r.RequestID] = r.Seal != "" && pin != "" && r.Pin == pin
		sealed[r.RequestID] = r.Seal != ""
		return true
	})
	if err != nil {
		return err
	}
	mismatch := false
	for _, id := range slices.Backward(allowed) {
		if !pinned[id] {
			mismatch = true
			continue
		}
		claim, claimed, err := anorak_model.ClaimAgentPermissionAsk(ctx, &anorak_model.AgentPermissionAsk{RequestID: id, TaskID: d.task.ID, Attempt: attemptID})
		if err != nil {
			return err
		}
		if claimed {
			claim.State = anorak_model.PermissionAskDone
			return anorak_model.FinishAgentPermissionAsk(ctx, claim)
		}
	}
	switch {
	case len(allowed) > 0 && !slices.ContainsFunc(allowed, func(id string) bool { return sealed[id] }):
		return errOlderHost
	case mismatch:
		return errCardMismatch
	}
	return errToolNotAllowed
}

// allowedCards are the request_ids of the attempt's cards that match, which the driver allowed once (or, for a
// ServerGranted tool, for the task) and nothing voided since, oldest first.
func allowedCards(ctx context.Context, d *leaseDriver, attemptID string, match func(*agent.ApprovalRequested) bool) ([]string, error) {
	attempt, has, err := anorak_model.GetAgentAttempt(ctx, attemptID)
	if err != nil || !has {
		return nil, cmp.Or[error](err, errFenced)
	}
	j, err := resolveAgentJournal(ctx, d.repo)
	if err != nil {
		return nil, err
	}
	asked, allowed, taskWide := map[string]bool{}, map[string]bool{}, map[string]bool{}
	var order []string
	for after := attempt.Seq; ; {
		events, next, err := listAgentEventsUntil(ctx, j, d.task, after, d.task.HeadSeq, maxAgentEventPage)
		if err != nil {
			return nil, err
		}
		for _, e := range events {
			switch e.Kind {
			case agent.KindApprovalRequested:
				var r agent.ApprovalRequested
				if json.Unmarshal(e.Data, &r) == nil {
					asked[r.RequestID] = e.Attempt == attemptID && match(&r)
					taskWide[r.RequestID] = agent.ServerGranted[strings.TrimPrefix(r.Tool, pipeline.MCPEnginePrefix)]
				}
			case agent.KindApprovalAnswered:
				var a agent.ApprovalAnswered
				if json.Unmarshal(e.Data, &a) == nil {
					allows := a.Decision == agent.AllowOnce || a.Decision == agent.AllowTask && taskWide[a.RequestID] // the grant outlives this one call
					allowed[a.RequestID] = asked[a.RequestID] && allows && e.Actor.UserID == d.driver.ID
					if allowed[a.RequestID] && !slices.Contains(order, a.RequestID) {
						order = append(order, a.RequestID)
					}
				}
			case agent.KindApprovalVoided:
				var v agent.ApprovalVoided
				if json.Unmarshal(e.Data, &v) == nil {
					allowed[v.RequestID] = false
				}
			}
		}
		if next == 0 || len(events) == 0 {
			break
		}
		after = next
	}
	return slices.DeleteFunc(order, func(id string) bool { return !allowed[id] }), nil
}
