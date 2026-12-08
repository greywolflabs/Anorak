// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// permissionCalls are what ask_permission asks the server.
type permissionCalls struct {
	check func(ctx context.Context, in agent.PermissionAskInput) (*agent.PermissionCheck, error)
	call  func(ctx context.Context, call agent.PermissionCall) (*agent.PermissionResult, error)
}

// askPatience is how long the approved call keeps asking for its answer while the request runs or the server can't be
// reached: past the server's 5-minute limit on the request.
var (
	askPatience = 6 * time.Minute
	askRetry    = 3 * time.Second
)

var errAskMayHaveHappened = errors.New("the request may or may not have happened: check before asking again")

// askPermissionTool asks the driver on a card for an API request their settings answer with Ask me, and makes it once
// allowed (docs/anorak/agents.md, "The `ask_permission` card"). Build turns only.
func askPermissionTool(lease *agent.Lease, c permissionCalls) []Tool {
	if !lease.AskPermission || lease.Mode != agent.PhaseBuild {
		return nil
	}
	decode := func(raw json.Value) (agent.PermissionAskInput, error) {
		var in agent.PermissionAskInput
		if json.Unmarshal(raw, &in) != nil || in.Method == "" || in.Path == "" {
			return in, errors.New("give method, path and body as the refused request had them, and reason")
		}
		return in, nil
	}
	return []Tool{{
		Name:        agent.ToolAskPermission,
		Description: "Asks the task's driver on a card to allow one Anorak API request that was refused with needs_approval (\"needs your OK: ... Send the same request with ask_permission: METHOD PATH\"). Send the same method, the path the refusal names (with its query) and the same JSON body, and reason: why you want it, in your own words, which the driver reads. The driver sees what the request does and what it touches and allows it once or denies it; once allowed, Anorak makes that one request as the driver and answers its status and body, Gitea's own refusal included. Anything not answered needs_approval is refused with the reason, and a file upload can't go through a card.",
		InputSchema: json.Value(`{"type":"object","properties":{"method":{"type":"string","enum":["POST","PUT","PATCH","DELETE"]},"path":{"type":"string","description":"the API path as the refusal names it, such as /api/v1/repos/owner/name"},"body":{"description":"the request's JSON body, as it was sent"},"reason":{"type":"string","minLength":1,"maxLength":500}},"required":["method","path","reason"],"additionalProperties":false}`),
		Asks:        true,
		MaskInput: func(raw json.Value) json.Value {
			var in map[string]json.Value
			if json.Unmarshal(raw, &in) != nil {
				return raw
			}
			var path string
			_ = json.Unmarshal(in["path"], &path)
			if body, ok := in["body"]; ok {
				in["body"] = agent.MaskRequestBody(path, body)
			}
			if masked := agent.MaskRequestPath(path); masked != path {
				in["path"], _ = json.Marshal(masked)
			}
			b, err := json.Marshal(in)
			if err != nil {
				return raw
			}
			return b
		},
		Card: func(ctx context.Context, raw json.Value) (Asked, string, error) {
			in, err := decode(raw)
			if err != nil {
				return Asked{}, "", err
			}
			check, err := c.check(ctx, in)
			if err != nil {
				return Asked{}, "", askError(err)
			}
			return Asked{Summary: check.Card.Sentence, Permission: &check.Card, PermissionPin: check.Pin, Seal: check.Seal}, check.Expect, nil
		},
		Call: func(ctx context.Context, raw json.Value) (string, error) {
			expect, ok := approvedFrom(ctx)
			request := approvedRequest(ctx)
			in, err := decode(raw)
			if err != nil || !ok || expect == "" || request == "" {
				return "", errNotApproved
			}
			call := agent.PermissionCall{PermissionAskInput: in, RequestID: request, Expect: expect}
			deadline := time.Now().Add(askPatience)
			for {
				res, err := c.call(ctx, call) // the card's approval claims the request, so asking again never repeats it
				e, refused := errors.AsType[*APIError](err)
				switch {
				case err == nil:
					b, err := json.Marshal(res)
					return string(b), err
				case IsFenced(err):
					return "", errors.New("the turn's lease has ended: " + errAskMayHaveHappened.Error())
				case refused && e.Code == "in_progress":
				case refused && e.Status < http.StatusInternalServerError:
					return "", errors.New(cmp.Or(e.Message, "the server refused the request"))
				}
				if time.Now().After(deadline) {
					return "", errAskMayHaveHappened
				}
				select {
				case <-ctx.Done():
					return "", errAskMayHaveHappened
				case <-time.After(askRetry):
				}
			}
		},
	}}
}

// askError is what the card's check answers when it gives no card: the server's reason, or why it couldn't ask.
func askError(err error) error {
	e, refused := errors.AsType[*APIError](err)
	switch {
	case IsFenced(err):
		return errors.New("the turn's lease has ended")
	case refused && e.Status == http.StatusNotFound && e.Code == "http":
		return errors.New("not available: this Anorak server has no ask_permission")
	case refused && e.Status < http.StatusInternalServerError:
		return errors.New(cmp.Or(e.Message, "the server refused it"))
	}
	return errors.New("it can't be reached now; try again later")
}
