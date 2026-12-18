// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"cmp"
	"context"
	"errors"
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// ciBranchTools let a code repository's task change the pipeline files of a pipeline repository it links, or one it
// uses a pipeline of: in its own branch there, made ready for the person to apply, or applied as the driver when they
// ask. reach sends the turn's push token to the repository start_pipeline_change answers, which may have been linked
// after the turn began.
func ciBranchTools(lease *agent.Lease, c cardCalls, reach func(ctx context.Context, repo string) error) []Tool {
	if !lease.CIBranches || lease.Mode != agent.PhaseBuild {
		return nil
	}
	start := Tool{
		Name:        "start_pipeline_change",
		Description: "Makes this task's own branch for a pipeline change in a pipeline repository" + ciRepoNames(lease.Repo) + ", from production (its default branch), or answers the one it made before; after the change was applied or discarded it makes it again from production. Leave repo out for the one linked pipeline repository the task's driver can change; when there are several, or none, it says so instead: with none, ask the person to make a pipeline repository (a new repository of type Pipeline) and link it in this repository's Settings › Pipelines, or offer to link one with link_pipeline_repo. Clone the pipeline repository from clone_url, check out branch, change the pipeline files (in any folder but .gitea/workflows, .github/workflows and nodes/), commit and push to that branch, which is the only one your git token updates there, then call propose_pipeline_change.",
		InputSchema: json.Value(`{"type":"object","properties":{"repo":{"type":"string","description":"the pipeline repository's full name"}},"additionalProperties":false}`),
		Card:        c.card("start_pipeline_change", nil),
		Call: func(ctx context.Context, _ json.Value) (string, error) {
			req, err := cardRequest(ctx)
			if err != nil {
				return "", err
			}
			var out agent.CIBranch
			err = c.send(ctx, req, 0, nil, &out)
			answer, aerr := ciAnswer(&out, err)
			if aerr != nil || reach == nil || out.Repo == "" {
				return answer, aerr
			}
			if err := reach(ctx, out.Repo); err != nil {
				return answer + "\nYour git token can't push to " + out.Repo + " in this turn: push there in your next turn.", nil
			}
			return answer, nil
		},
	}
	propose := Tool{
		Name:        "propose_pipeline_change",
		Description: "Makes this task's change in a pipeline repository, which start_pipeline_change made and you pushed to, ready to apply: it runs the checks Apply runs (the files validate, each on: block can start the pipeline) and refuses with what to fix, then puts the change's card in the chat, where the person opens it, tries it and applies it with Apply, which merges it, or asks for a review when the pipeline repository's settings ask for one or the driver can't apply there. title is a short note for the version it becomes. When their settings ask, the task's driver approves it first on a card naming the commits and files. It answers the change: its branch, head, files and url (the pipeline's page on it). Nothing goes live: the person applies it, or you do with merge_pipeline_change when they ask you to. Call it again after pushing more. repo may be left out when the task has a change in only one pipeline repository.",
		InputSchema: json.Value(`{"type":"object","properties":{"repo":{"type":"string","description":"the pipeline repository's full name"},"title":{"type":"string","description":"a short note for the version"}},"additionalProperties":false}`),
		Asks:        true,
		Card:        c.card("propose_pipeline_change", nil),
		Call:        sendCard[agent.CIDraft](c, ciAnswer), // the CI repository its card read, even when the call named none
	}
	merge := Tool{
		Name:        "merge_pipeline_change",
		Description: "Applies this task's change in a pipeline repository, as the task's driver, exactly as Apply on its card does; when their settings ask, the driver approves it first on a card naming the commits and files. Call it only when the person asks you to apply it: otherwise they apply it from the card. It refuses with the reason when the driver can't apply there or the pipeline repository asks for a review first (the person uses Apply on the card, which asks for it), production changed since the change started (merge the default branch into your branch and push), the files don't validate, or the repository's rules keep it from merging. It answers the pull request it merged, with its version: in a pipeline repository this repository links, each pipeline's on: block is then what starts it here and in every other repository linked to it; in one it only uses a pipeline of, add or change this repository's use with create_pipeline. repo may be left out when the task has a change in only one pipeline repository.",
		InputSchema: json.Value(`{"type":"object","properties":{"repo":{"type":"string","description":"the pipeline repository's full name"}},"additionalProperties":false}`),
		Asks:        true,
		Card:        c.card("merge_pipeline_change", nil),
		Call:        sendCard[agent.CIPull](c, ciAnswer),
	}
	return []Tool{start, propose, merge}
}

// ciAnswer is what a CI branch tool answers: the server's answer, or why it refused, or that it couldn't be reached.
func ciAnswer(v any, err error) (string, error) {
	e, refused := errors.AsType[*APIError](err)
	switch {
	case IsFenced(err):
		return "", errors.New("the turn's lease has ended")
	case refused && e.Status < 500:
		return "", errors.New(cmp.Or(e.Message, "the server refused the call"))
	case err != nil:
		return "", errors.New("it can't be reached now, and it may or may not have happened: call it again, which answers what exists")
	}
	b, err := json.Marshal(v)
	return string(b), err
}

// ciRepoNames names the pipeline repositories a repository links or uses a pipeline of, those the turn's account
// reads, for the tool's description.
func ciRepoNames(repo agent.LeaseRepo) string {
	if len(repo.CILinks) == 0 {
		return " this repository links"
	}
	return " this repository links or uses a pipeline of (" + strings.Join(repo.CILinks, ", ") + ")"
}
