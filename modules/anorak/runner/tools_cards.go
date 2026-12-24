// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// The server makes the card of every runner tool that asks (docs/anorak/agents.md, "Runner tools"): its words and the
// exact lease request the call sends, which the call sends as it is.

var errOlderServer = errors.New("not available: this Anorak server is older than the agent host: update the server to use this tool")

// cardCalls ask the server for a tool's card and send the request a card pinned, with the attempt and its generation
// already given.
type cardCalls struct {
	ask  func(ctx context.Context, ask agent.ToolCardAsk) (*agent.ToolCard, error) // nil when the server makes no cards
	send func(ctx context.Context, req agent.LeaseRequest, size int64, body io.Reader, out any) error
}

// card is the Card of the tool name. content, when set, adds to the ask the host's file a call of input sends.
func (c cardCalls) card(name string, content func(ctx context.Context, input json.Value, ask *agent.ToolCardAsk) error) func(context.Context, json.Value) (Asked, string, error) {
	return func(ctx context.Context, input json.Value) (Asked, string, error) {
		if c.ask == nil {
			return Asked{}, "", errOlderServer
		}
		ask := agent.ToolCardAsk{Tool: name, Input: input}
		if content != nil {
			if err := content(ctx, input, &ask); err != nil {
				return Asked{}, "", err
			}
		}
		card, err := c.ask(ctx, ask)
		if err != nil {
			return Asked{}, "", cardError(err)
		}
		from, err := json.Marshal(card.Request)
		return Asked{Summary: card.Summary, Pin: card.Pin, Seal: card.Seal, Edit: card.Edit, Granted: card.Granted && agent.ServerGranted[name]}, string(from), err
	}
}

// cardRequest is the request the card of the approval a call runs under pinned.
func cardRequest(ctx context.Context) (agent.LeaseRequest, error) {
	var req agent.LeaseRequest
	from, ok := approvedFrom(ctx)
	if !ok || json.Unmarshal([]byte(from), &req) != nil || req.Method == "" || req.Path == "" {
		return req, errNotApproved
	}
	return req, nil
}

// sendCard is the Call of a tool whose call sends what its card pinned with a JSON body: its answer, a T, as answer says.
func sendCard[T any](c cardCalls, answer func(v any, err error) (string, error)) func(context.Context, json.Value) (string, error) {
	return func(ctx context.Context, _ json.Value) (string, error) {
		req, err := cardRequest(ctx)
		if err != nil {
			return "", err
		}
		var out T
		err = c.send(ctx, req, 0, nil, &out)
		return answer(&out, err)
	}
}

// cardError is why a tool's card wasn't made: the server's reason, or why it couldn't ask.
func cardError(err error) error {
	e, refused := errors.AsType[*APIError](err)
	switch {
	case IsFenced(err):
		return errors.New("the turn's lease has ended")
	case refused && e.Status == http.StatusNotFound && e.Code == "http":
		return errOlderServer
	case refused && e.Status < http.StatusInternalServerError:
		return errors.New(cmp.Or(e.Message, "the server refused it"))
	}
	return errors.New("it can't be reached now; try again later")
}
