// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// answerPushTool offers answer_push in a build turn of a Before each push task: the agent's yes or no, kept for the
// turn's end; a later call replaces an earlier one.
func answerPushTool(lease *agent.Lease, set func(agent.PublishAnswer)) []Tool {
	if !lease.PublishAnswer || lease.Mode != agent.PhaseBuild || lease.Fix != nil {
		return nil
	}
	return []Tool{{
		Name:        "answer_push",
		Description: fmt.Sprintf("Answers whether the push this task checks may go: ok true lets it go, with the commits you pushed to this task's branch landing on the branch first; ok false holds it. reason says why, in a sentence or two (at most %d characters); the repository's admins read it. Call it once, when you're done, before your turn ends: a turn that ends without it holds the push. A later call replaces an earlier one.", agent.MaxPublishReason),
		InputSchema: json.Value(fmt.Sprintf(`{"type":"object","properties":{"ok":{"type":"boolean"},"reason":{"type":"string","minLength":1,"maxLength":%d}},"required":["ok","reason"],"additionalProperties":false}`, agent.MaxPublishReason)),
		Call: func(_ context.Context, input json.Value) (string, error) {
			var in struct {
				OK     *bool  `json:"ok"`
				Reason string `json:"reason"`
			}
			if json.Unmarshal(input, &in) != nil || in.OK == nil || strings.TrimSpace(in.Reason) == "" {
				return "", errors.New("give ok, true or false, and reason")
			}
			reason := strings.TrimSpace(in.Reason)
			if utf8.RuneCountInString(reason) > agent.MaxPublishReason {
				return "", fmt.Errorf("reason is at most %d characters", agent.MaxPublishReason)
			}
			set(agent.PublishAnswer{OK: *in.OK, Reason: reason})
			if *in.OK {
				return "Kept: the push goes, with your commits, when your turn ends. Push your commits to this task's branch before then.", nil
			}
			return "Kept: the push is held with your reason when your turn ends.", nil
		},
	}}
}
