// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"net/url"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/log"
	api "gitea.dev/modules/structs"
)

// maxDraftCardNodes bounds the steps a draft card names per pipeline.
const maxDraftCardNodes = 5

// taskDraftCard is the task's draft, its branch b in ci at head ("" once gone), as its card in the chat shows it to
// doer.
func taskDraftCard(ctx context.Context, doer *user_model.User, task *anorak_model.AgentTask, ci *repo_model.Repository, b *anorak_model.AgentCIBranch, head string) *api.AgentGitCIDraft {
	open := draftPageLink(ctx, ci, b.Branch)
	card := &api.AgentGitCIDraft{State: "none", OpenURL: open, Mine: doer != nil && doer.ID == task.DriverID, Pipelines: []*api.AgentGitDraftPipeline{}}
	if head == "" { // promoted or discarded: production is what there is to open
		card.OpenURL = pipelinesPageOf(ctx, ci)
		if b.PullID == 0 {
			return card
		}
		if pr, err := issues_model.GetPullRequestByID(ctx, b.PullID); err == nil && pr.HasMerged {
			card.State = "promoted"
			if v, err := VersionAt(ctx, ci, pr.MergedCommitID); err == nil {
				card.Version = v.Number
			}
		}
		return card
	}
	d, err := ReadDraft(ctx, ci, b.Branch)
	if err != nil {
		log.Error("draft card of %s in %s: %v", b.Branch, ci.FullName(), err)
		return card
	}
	card.Head, card.Count = d.Head, d.Count()
	if card.Count > 0 {
		card.State = "draft"
	}
	if open, has, err := DraftPull(ctx, ci, b.Branch); err != nil {
		log.Error("draft card pull of %s in %s: %v", b.Branch, ci.FullName(), err)
	} else if has {
		if review, err := ReadDraftReview(ctx, ci, open); err == nil && review != nil && review.State == "waiting" {
			card.State, card.Waiting = "waiting", review.Names
		}
	}
	for _, c := range d.Changes {
		if c.Op == "delete" || fileKind(c.Path) != kindPipeline {
			continue
		}
		content, err := ReadPipelineSource(ctx, ci, d.Head, c.Path)
		if err != nil {
			continue
		}
		card.Pipelines = append(card.Pipelines, draftCardPipeline(c, content))
	}
	if card.Mine && card.State == "draft" {
		card.PromoteURL = ci.Link() + "/pipelines/promote"
		if len(card.Pipelines) > 0 {
			card.TryURL = open + "&try=1&file=" + url.QueryEscape(card.Pipelines[0].File)
		}
	}
	return card
}

// draftCardPipeline is one changed pipeline file of a draft as its card names it.
func draftCardPipeline(c DraftChange, content []byte) *api.AgentGitDraftPipeline {
	rule := StartRuleOf(c.Path, content)
	p := &api.AgentGitDraftPipeline{File: c.Path, Name: rule.Name, Tag: "draft", Nodes: []string{}}
	if c.Op == "create" {
		p.Tag = "newdraft"
	}
	for _, ev := range rule.Events {
		p.Events = append(p.Events, api.AgentGitDraftEvent{Type: ev.Type, Detail: slices.Concat(ev.Branches, ev.Cron)})
	}
	g, err := pipeline.ParseGraph(c.Path, content)
	if err != nil {
		return p
	}
	p.NodeCount = len(g.Nodes)
	starter := false
	for _, n := range g.Nodes {
		if len(p.Nodes) < maxDraftCardNodes {
			p.Nodes = append(p.Nodes, cmp.Or(n.Name, n.ID))
		}
		if !pipeline.TakesRunAs(n.Kind) && !pipeline.TakesRunAs(n.Base) {
			continue
		}
		starter = true
		for _, e := range n.With {
			if e.Key == "when-no-starter" && e.Value.Scalar != "" && !slices.Contains(p.RunsAs, e.Value.Scalar) {
				p.RunsAs = append(p.RunsAs, e.Value.Scalar)
			}
		}
	}
	if starter {
		p.RunsAs = append([]string{"starter"}, p.RunsAs...)
	}
	return p
}
