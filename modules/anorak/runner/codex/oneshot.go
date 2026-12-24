// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package codex

import (
	"context"
	"errors"
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/conversation"
)

var (
	// errOneShotTool is a one-shot session whose model asked for a tool or an approval, which spoils it.
	errOneShotTool = errors.New("the one-shot session's model asked for a tool or an approval")
	// errOneShotStart is a one-shot session that couldn't start, said without the app-server's own words.
	errOneShotStart = errors.New("the one-shot session couldn't start")
)

// OneShot makes a one-shot call in a session of its own app-server, locked down as a memory review: an ephemeral thread
// in a read-only sandbox that approves nothing, with the account's MCP servers, plugins, connectors and web search off,
// no tools, and the call's message as its one message. Only the model's final answers count.
func (e *Engine) OneShot(ctx context.Context, ws runner.Workspace, call *runner.OneShot) (string, error) {
	started, err := e.open(ctx, runner.OneShotTurn(ws, call), &conversation.History{}, state{}, false, []UserInput{{Type: "text", Text: call.Text}})
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errOneShotStart
	}
	s, ok := started.(*session)
	if !ok {
		_ = started.Stop()
		return "", errOneShotStart
	}
	defer func() {
		_ = s.Stop()
		for range s.Output() { // the loop ends with the server
		}
	}()
	for out := range s.Output() {
		if out.Event == nil {
			continue
		}
		switch out.Event.Kind {
		case agent.KindTurnCompleted:
			return s.oneShotAnswerNow()
		case agent.KindTurnFailed:
			return "", errors.New("the one-shot session failed") // never with what the model said
		case agent.KindToolCall, agent.KindApprovalRequested:
			return "", errOneShotTool
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return "", errors.New("the one-shot session ended before it finished")
}

// keepOneShotAnswer adds a final answer of a one-shot call's model; past its limit, none counts.
func (s *session) keepOneShotAnswer(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.oneShotLong || s.oneShotAnswer.Len()+len(text) > s.oneShot {
		s.oneShotLong = true
		s.oneShotAnswer.Reset()
		return
	}
	s.oneShotAnswer.WriteString(text + "\n")
}

// spoilOneShot marks a one-shot call whose model asked for a tool or an approval, which the session declines all the
// same.
func (s *session) spoilOneShot() {
	s.mu.Lock()
	s.oneShotSpoilt = true
	s.mu.Unlock()
}

// oneShotAnswerNow is a one-shot call's answer once its turn completed.
func (s *session) oneShotAnswerNow() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.oneShotSpoilt:
		return "", errOneShotTool
	case s.oneShotLong:
		return "", runner.ErrAnswerLong
	}
	return strings.TrimSpace(s.oneShotAnswer.String()), nil
}
