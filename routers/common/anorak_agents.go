// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package common

import (
	stdCtx "context"
	"errors"
	"io"
	"net/http"
	"time"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/container"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// The agent task operations' wire format, shared by the API and the web routes the chat page writes through, so both
// answer alike (docs/anorak/agents.md, "Operations"). Responses never repeat request content.

// DecodeAgentBody reads a body of at most agent.MaxEventBytes that holds one JSON value, answering with fixed errors
// that never echo it.
func DecodeAgentBody[T any](ctx *context.Base) (*T, bool) {
	return DecodeAgentBodyOf[T](ctx, agent.MaxEventBytes)
}

// DecodeAgentBodyOf is DecodeAgentBody for a body of at most limit bytes.
func DecodeAgentBodyOf[T any](ctx *context.Base, limit int64) (*T, bool) {
	b, err := io.ReadAll(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, limit))
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		ctx.JSON(http.StatusRequestEntityTooLarge, api.AgentError{Error: "too_large", Message: "the request body is too large"})
		return nil, false
	}
	var v T
	if err != nil || json.Unmarshal(b, &v) != nil {
		ctx.JSON(http.StatusUnprocessableEntity, api.AgentError{Error: "invalid", Message: "the request body is not valid JSON for this operation"})
		return nil, false
	}
	return &v, true
}

// AgentRefusal answers a refused operation as its error code says; it reports false for an error that is no refusal,
// which the caller answers as an internal error.
func AgentRefusal(ctx *context.Base, err error) bool {
	ae, ok := errors.AsType[*anorak_service.AgentError](err)
	if ok {
		ctx.JSON(ae.Status, api.AgentError{Error: ae.Code, Message: ae.Msg, Current: ae.Current, ConnectURL: ae.ConnectURL})
	}
	return ok
}

// AgentCommandResult answers an operation that went through: 201 for a task created now, 200 otherwise.
func AgentCommandResult(ctx *context.Base, op string, r *anorak_service.AgentCommandResult) {
	status := http.StatusOK
	if op == anorak_service.OpCreate && !r.Replayed {
		status = http.StatusCreated
	}
	out := api.AgentCommandResult{Index: r.Index, Seq: r.Seq, Status: string(r.Status), Replayed: r.Replayed, PRIndex: r.PRIndex, Title: r.Title, Reason: r.Reason, Repos: repoPullsOf(r.Repos), Run: r.Run}
	if r.Add != nil {
		out.Commit, out.Files = r.Add.Commit, new(anorak_service.ToAPIProjectFiles(r.Add.Files))
	}
	ctx.JSON(status, out)
}

func repoPullsOf(pulls []anorak_service.TaskRepoPull) []*api.AgentCommandRepoPull {
	if len(pulls) == 0 {
		return nil
	}
	return anorak_service.ToAPIRepoPulls(pulls)
}

// ToAPIAgentTask is a task as the API and the chat page show it, with its saves still on their way to the server: which
// ones and why only for its driver or a repo admin, whose work they are, only that they exist for anyone else. live
// are the agents that still exist (anorak_service.LiveAgents), so a deleted one's copy shows as deleted.
func ToAPIAgentTask(t *anorak_model.AgentTask, pending map[int64][]*anorak_model.AgentSave, doer *user_model.User, perm access_model.Permission, live container.Set[int64]) *api.AgentTask {
	reveal := doer != nil && (doer.ID == t.DriverID || perm.IsAdmin())
	saves := make([]*api.AgentPendingSave, 0, len(pending[t.Index]))
	for _, s := range pending[t.Index] {
		save := &api.AgentPendingSave{}
		if reveal {
			save.Operation, save.Reason = s.Operation, string(s.Reason)
		}
		saves = append(saves, save)
	}
	reviewers := make([]*api.AgentTaskAgent, 0, len(t.Reviewers))
	for _, r := range t.Reviewers {
		reviewers = append(reviewers, ToAPITaskAgent(r, live))
	}
	return &api.AgentTask{
		Index: t.Index, Title: t.Title, BaseBranch: t.BaseBranch, Branch: t.Branch, Phase: string(t.Phase),
		Status: string(t.Status), Archived: t.Archived, CreatorID: t.CreatorID, DriverID: t.DriverID, Engine: t.Engine, Model: t.Model, Effort: t.Effort,
		Agent: ToAPITaskAgent(t.Agent, live), LatestRevision: t.LatestRevision, ApprovedRevision: t.ApprovedRevision, HeadSeq: t.HeadSeq,
		PendingApproval: t.PendingApproval, PRIndex: t.PRIndex, Damaged: t.Damaged, WorkspaceMode: string(t.WorkspaceMode.OrDefault()), Saved: toAPITaskSaved(t.Saved),
		Created: t.CreatedUnix.AsTime(), Updated: t.UpdatedUnix.AsTime(), PendingSaves: saves,
		Reviewers: reviewers, Reviews: t.Reviews, ReviewStalled: t.ReviewStalled, MCPAllowed: t.MCPAllowed, NoIssue: t.NoIssue, SubAgentsRunning: t.SubAgentsRunning,
		App: toAPITaskApp(t, doer),
	}
}

// FromAPIAddToProject is the Add a request asks for.
func FromAPIAddToProject(ctx *context.Base, o *api.AgentAddToProjectOption) anorak_service.ProjectAdd {
	return anorak_service.ProjectAdd{Head: o.Head, OnClash: agent.ClashSide(o.OnClash), Base: o.Base, IdempotencyKey: ctx.Req.Header.Get("Idempotency-Key")}
}

// AgentTaskProject is what a task says of the project it is in, zero for a code repo's.
type AgentTaskProject struct {
	name, seenBy string
}

// AgentTaskProjectOf is the repo's part of its tasks' answers to the doer.
func AgentTaskProjectOf(ctx stdCtx.Context, doer *user_model.User, repo *repo_model.Repository) (p AgentTaskProject, err error) {
	project, err := anorak_model.ProjectOf(ctx, repo.ID)
	if err != nil || project == nil {
		return p, err
	}
	seen, err := anorak_model.ReposSeenBy(ctx, doer, repo)
	return AgentTaskProject{name: project.Name, seenBy: seen[repo.ID]}, err
}

// Fill puts it on a task's answer.
func (p AgentTaskProject) Fill(t *api.AgentTask) {
	t.Project, t.ProjectName, t.SeenBy = p.name != "", p.name, p.seenBy
}

func toAPITaskApp(t *anorak_model.AgentTask, doer *user_model.User) *api.AgentTaskApp {
	a := t.App
	if a == nil {
		return nil
	}
	app := &api.AgentTaskApp{
		Run: a.Run, State: string(a.State), Ports: a.Ports, Path: a.Path, Source: string(a.Source), Reason: string(a.Reason), Status: a.Status,
		Mine: doer != nil && doer.ID == t.DriverID,
	}
	if a.Ended > 0 {
		app.Ended = new(time.Unix(a.Ended, 0))
	}
	return app
}

// ToAPITaskAgent is an agent's copy without its instructions, deleted when it isn't among live.
func ToAPITaskAgent(c agent.Copy, live container.Set[int64]) *api.AgentTaskAgent {
	return &api.AgentTaskAgent{
		ID: c.ID, Name: c.Name, Engine: c.Engine, Model: c.Model, Effort: c.Effort, ModelServer: c.Server, ModelServerSource: c.ServerSource, Deleted: c.ID != 0 && !live.Contains(c.ID),
	}
}

// FromAPIReviewerIDs are reviewers from an API option: a left-out list is nil, which keeps what was there, and [] none.
func FromAPIReviewerIDs(ids []int64) *[]int64 {
	if ids == nil {
		return nil
	}
	return &ids
}

// FromAPIIssueLinks are a create's issues, each closing on merge unless it says not to.
func FromAPIIssueLinks(opts []api.AgentLinkIssueOption) []agent.IssueLink {
	var links []agent.IssueLink // nil without any, so a create's request digests as before
	for _, o := range opts {
		links = append(links, agent.IssueLink{IssueID: o.IssueID, Closes: o.Closes == nil || *o.Closes})
	}
	return links
}

// FromAPITaskRepos is the repos a create or add names, nil without any, so a create's request digests as before.
func FromAPITaskRepos(opts []api.AgentTaskRepoOption) []anorak_service.TaskRepoPick {
	var picks []anorak_service.TaskRepoPick
	for _, o := range opts {
		picks = append(picks, anorak_service.TaskRepoPick{Repo: o.Repo, Name: o.Name, Expect: o.Expect})
	}
	return picks
}

// FromAPIMergePicks are a Merge all click's pull requests by repo ID.
func FromAPIMergePicks(opts map[int64]api.AgentMergePick) map[int64]anorak_service.MergePick {
	prs := make(map[int64]anorak_service.MergePick, len(opts))
	for id, p := range opts {
		prs[id] = anorak_service.MergePick{PRID: p.PRID, Head: p.Head}
	}
	return prs
}

// ToAPIAgentProfile is one of a person's agents as the API and Settings → Agents show it.
func ToAPIAgentProfile(p *anorak_model.AgentProfile) *api.AgentProfile {
	return &api.AgentProfile{
		ID: p.ID, Name: p.Name, Engine: p.Engine, Model: p.Model, Effort: p.Effort, ModelServer: p.ModelServer, ModelServerSource: p.ModelServerSource, Instructions: p.Instructions,
		Created: p.CreatedUnix.AsTime(), Updated: p.UpdatedUnix.AsTime(),
	}
}

// ToAPIAgentProfileUses is where an agent is used, as the API and the delete dialog show it.
func ToAPIAgentProfileUses(u *anorak_service.AgentProfileUses) *api.AgentProfileUses {
	return &api.AgentProfileUses{CodingPlace: u.Coding, ReviewerPlace: u.Reviewers, OpenTasks: u.Tasks}
}

func toAPITaskSaved(s *agent.TaskSaved) *api.AgentTaskSaved {
	if s == nil {
		return nil
	}
	f := s.Files
	return &api.AgentTaskSaved{Commit: s.Commit, Parent: s.Parent, Time: s.Time, Files: api.AgentProjectFiles{Added: f.Added, Changed: f.Changed, Deleted: f.Deleted}, Skipped: s.Skipped}
}
