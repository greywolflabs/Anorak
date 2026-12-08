// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"cmp"
	"errors"
	"slices"
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// ciBranchTools let a code repository's task change the pipeline files of its pipeline store, or of a pipeline repository
// it links: in its own draft there (its branch), made ready for the person to promote, or promoted as the driver when
// their settings let it.
func ciBranchTools(lease *agent.Lease, c cardCalls) []Tool {
	if !lease.CIBranches || lease.Mode != agent.PhaseBuild {
		return nil
	}
	start := Tool{
		Name:        "start_pipeline_change",
		Description: "Makes this task's draft in this repository's own pipeline store (" + lease.Repo.CIStore + ", made the first time this is called)" + otherLinks(lease.Repo) + ": its own branch there, from production (the default branch), or answers the one it made before; after the draft was promoted or discarded it makes it again from production. Clone the pipeline repository from clone_url, check out branch, change the pipeline files (in any folder but .gitea/workflows, .github/workflows and nodes/), commit and push to that branch, which is the only one your git token updates there, then call propose_pipeline_change. The person may edit the draft on the Pipelines tab too: fetch and rebase onto it before you change it again. Leave repo out for the pipeline store.",
		InputSchema: json.Value(`{"type":"object","properties":{"repo":{"type":"string","description":"the pipeline repository's full name"}},"additionalProperties":false}`),
		Card:        c.card("start_pipeline_change", nil),
		Call:        sendCard[agent.CIBranch](c, ciAnswer),
	}
	propose := Tool{
		Name:        "propose_pipeline_change",
		Description: "Makes this task's draft in a pipeline repository, which start_pipeline_change made and you pushed to, ready to promote: it runs the checks Promote runs (the files validate, each on: block can start the pipeline) and refuses with what to fix, then puts the draft's card in the chat, where the person opens, tries and promotes it. title is a short note for the version it becomes. When their settings ask, the task's driver approves it first on a card naming the commits and files. It answers the draft: its branch, head, files and url (the Pipelines tab on it). Nothing goes live: the person promotes it, or you do with merge_pipeline_change when they ask you to. Call it again after pushing more. repo may be left out when the task has a draft in only one pipeline repository.",
		InputSchema: json.Value(`{"type":"object","properties":{"repo":{"type":"string","description":"the pipeline repository's full name"},"title":{"type":"string","description":"a short note for the version"}},"additionalProperties":false}`),
		Asks:        true,
		Card:        c.card("propose_pipeline_change", nil),
		Call:        sendCard[agent.CIDraft](c, ciAnswer), // the CI repository its card read, even when the call named none
	}
	merge := Tool{
		Name:        "merge_pipeline_change",
		Description: "Promotes this task's draft in a pipeline repository to production, as the task's driver, exactly as Promote to production on its card does; when their settings ask, the driver approves it first on a card naming the commits and files. Call it only when the person asks you to promote: otherwise they promote from the card. It refuses with the reason when the driver can't promote there, production asks for a review first (the person promotes from the card, which asks for it), production changed since the draft started (merge the default branch into your branch and push), the files don't validate, or the repository's rules keep it from merging. It answers the pull request it merged, with its version: in this repository's own pipeline store each pipeline's on: block is then what starts it, in another pipeline repository add this repository's use of it with create_pipeline. repo may be left out when the task has a draft in only one pipeline repository.",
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

// otherLinks names the pipeline repositories a repository links besides its own store, for the tool's description.
func otherLinks(repo agent.LeaseRepo) string {
	others := slices.DeleteFunc(slices.Clone(repo.CILinks), func(n string) bool { return n == repo.CIStore })
	if len(others) == 0 {
		return ""
	}
	return " or in another pipeline repository it links (" + strings.Join(others, ", ") + ")"
}
