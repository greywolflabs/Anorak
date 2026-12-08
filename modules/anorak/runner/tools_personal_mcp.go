// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// A chat task's tools of its driver's own MCP connections: the
// server calls each as the driver, so the host never holds their token.

// personalMCPCaller sends a call of a personal MCP tool to the server, with the attempt and its generation already given.
type personalMCPCaller func(ctx context.Context, name string, call agent.PersonalMCPCall) (*agent.NodeToolAnswer, error)

// personalMCPTools are the listing's tools. A write is in the driver's connected services group, sends what its card
// pinned, and its call has a key, the same on every retry, so the server writes it once; every answer is marked as the
// person's own, which the server keeps from anyone else reading the task.
func personalMCPTools(listing *agent.PersonalMCPListing, cards cardCalls, call personalMCPCaller) []Tool {
	if listing == nil {
		return nil
	}
	open := &openCalls{keys: map[string][]string{}}
	tools := make([]Tool, 0, len(listing.Tools))
	for _, t := range listing.Tools {
		tool := Tool{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: t.InputSchema,
			Call: func(ctx context.Context, input json.Value) (string, error) {
				var fields map[string]any
				if json.Unmarshal(input, &fields) != nil {
					return "", errors.New("give the fields as a JSON object")
				}
				if !t.Write {
					return personalMCPAnswer(retryNodeTool(ctx, func(ctx context.Context) (*agent.NodeToolAnswer, error) {
						return call(ctx, t.Name, agent.PersonalMCPCall{Input: input, Connection: t.Connection, Tool: t.Tool})
					}))
				}
				req, err := cardRequest(ctx)
				var pinned agent.PersonalMCPCall
				if err != nil || json.Unmarshal(req.Body, &pinned) != nil {
					return "", errNotApproved
				}
				canonical, _ := json.MarshalDeterministic(fields) // sorted, so the same fields are the same call
				id := t.Name + "\x00" + string(canonical)
				pinned.Key = open.take(id) // the card's pin leaves the key out
				if req.Body, err = json.Marshal(pinned); err != nil {
					return "", err
				}
				answer, err := retryNodeTool(ctx, func(ctx context.Context) (*agent.NodeToolAnswer, error) {
					var answer agent.NodeToolAnswer
					err := cards.send(ctx, req, 0, nil, &answer)
					return &answer, err
				})
				if err != nil {
					open.unanswered(id, pinned.Key)
					return "", nodeToolError(err, true)
				}
				return personalMCPAnswer(answer, nil)
			},
		}
		if t.Write {
			tool.Group = agent.GroupConnections
			tool.Card = cards.card(t.Name, nil)
		}
		tools = append(tools, tool)
	}
	return tools
}

// personalMCPAnswer is what a connected service's tool answers, marked as the person's own, or why a lookup failed.
func personalMCPAnswer(answer *agent.NodeToolAnswer, err error) (string, error) {
	if err != nil {
		return "", nodeToolError(err, false)
	}
	if answer.Refused != "" {
		return "", errors.New(answer.Refused)
	}
	b, err := json.Marshal(answer.Outputs)
	if err != nil {
		return "", err
	}
	return agent.PersonalMCPReference + string(b), nil
}

// personalMCP is the driver's connected services' tools as the attempt starts, nil when the server can't list them:
// the turn goes without.
func (a *attempt) personalMCP() *agent.PersonalMCPListing {
	listing, err := a.r.client.PersonalMCP(a.ctx, a.lease.Attempt, a.lease.Gen)
	if err != nil && a.ctx.Err() == nil {
		listing, err = a.r.client.PersonalMCP(a.ctx, a.lease.Attempt, a.lease.Gen) // once more, so a resumed session keeps its tools
	}
	if err != nil {
		a.log.Warn("list the driver's connected services; the turn goes without them", "err", err)
		return nil
	}
	return listing
}
