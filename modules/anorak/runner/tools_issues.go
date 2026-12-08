// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/google/uuid"
)

type callIDKey struct{}

// WithCallID gives a runner tool's call the engine's ID for it, so a call the engine retries is the same call.
func WithCallID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, callIDKey{}, id)
}

// CallID is the engine's ID of the call ctx runs, "" when the engine gave none.
func CallID(ctx context.Context) string {
	id, _ := ctx.Value(callIDKey{}).(string)
	return id
}

// createIssueTool offers create_issue in a build turn whose lease says the server takes it.
func createIssueTool(lease *agent.Lease, create func(ctx context.Context, in *agent.IssueCreate) (*agent.IssueCreatedAnswer, error)) []Tool {
	if !lease.CreateIssue || lease.Mode != agent.PhaseBuild || lease.Fix != nil {
		return nil
	}
	repos := strings.Join(append([]string{lease.Repo.Owner + "/" + lease.Repo.Name}, lease.Repo.CILinks...), ", ")
	return []Tool{{
		Name:        "create_issue",
		Description: fmt.Sprintf("Creates an issue as the task's driver, marked as made by agent, and links it to this task. Use it when the person asks for an issue, or for a follow-up worth tracking that this task won't do (closes false), never to plan this task's own work. repo is this repository, the default, or a pipeline repository it links by full name (%s). closes, on by default, makes the task's pull request close the issue on merge. labels are names of the repository's or its owner's labels, set only when the driver may set labels there, else left out. A task creates at most %d issues and links at most %d. It answers the issue's number, repository and url.", repos, agent.MaxToolIssues, agent.MaxIssueLinks),
		InputSchema: json.Value(fmt.Sprintf(`{"type":"object","properties":{"title":{"type":"string","minLength":1,"maxLength":%d},"body":{"type":"string","description":"Markdown"},"labels":{"type":"array","items":{"type":"string"},"maxItems":%d},"repo":{"type":"string","description":"a repository's full name"},"closes":{"type":"boolean"}},"required":["title"],"additionalProperties":false}`, agent.MaxNewIssueTitle, agent.MaxIssueLabels)),
		Call: func(ctx context.Context, input json.Value) (string, error) {
			var in agent.IssueCreate
			if json.Unmarshal(input, &in) != nil || strings.TrimSpace(in.Title) == "" {
				return "", errors.New("give the issue's title, and its body, labels, repo and closes if you need them")
			}
			in.CallID = cmp.Or(CallID(ctx), uuid.NewString())
			answer, err := create(ctx, &in)
			if _, refused := errors.AsType[*APIError](err); err != nil && !refused && !IsFenced(err) && ctx.Err() == nil {
				answer, err = create(ctx, &in) // the same call_id: a lost answer gives the issue made, not another
			}
			e, refused := errors.AsType[*APIError](err)
			switch {
			case refused && e.Status == http.StatusNotFound && e.Code == "http":
				return "", errors.New("not available: this Anorak server can't create issues")
			case IsFenced(err), errors.Is(err, errNoSuchAttempt):
				return "", errors.New("the turn's lease has ended")
			case refused && e.Status < 500:
				return "", errors.New(cmp.Or(e.Message, "the server refused the issue"))
			case err != nil:
				return "", errors.New("it can't be reached now, and the issue may or may not have been created: check the repository's issues before calling it again")
			}
			what := fmt.Sprintf("Created #%d in %s: %s", answer.Number, answer.Repo, answer.URL)
			if !answer.Linked {
				what += ". It isn't linked to this task yet"
			}
			if len(answer.LabelsLeftOut) > 0 {
				what += ". Labels left out, as the driver can't set labels there: " + strings.Join(answer.LabelsLeftOut, ", ")
			}
			b, err := json.Marshal(answer)
			if err != nil {
				return "", err
			}
			return what + ".\n" + string(b), nil
		},
	}}
}
