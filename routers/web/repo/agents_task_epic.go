// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"
	"time"

	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	api "gitea.dev/modules/structs"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// agentTaskEpic is the task page's epic card (docs/anorak/agents.md, "Pages, API and permissions").
type agentTaskEpic struct {
	Issue       agentEpicIssue   `json:"issue"`
	Step        int              `json:"step"` // the task's step, 0 for the epic's maker when it has none
	Steps       []agentEpicIssue `json:"steps"`
	Done        int              `json:"done"`
	Missing     []int            `json:"missing"`
	Project     *agentEpicLink   `json:"project"` // nil without one or when the viewer can't see it
	ProjectNote string           `json:"project_note"`
	Pilot       *agentUser       `json:"pilot"`   // while auto pilot is on
	Stopped     *agentEpicStop   `json:"stopped"` // its last stop, while it is off
	May         agentEpicMay     `json:"may"`
}

type agentEpicIssue struct {
	Number int    `json:"number,omitempty"` // a step's
	Ref    string `json:"ref"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	State  string `json:"state"` // open or closed for the epic, a step's StepState
}

type agentEpicLink struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

type agentEpicStop struct {
	Reason string `json:"reason"`
	Step   int    `json:"step"`
	At     string `json:"at"`
}

type agentEpicMay struct {
	PilotOn  bool `json:"pilot_on"`
	PilotOff bool `json:"pilot_off"`
	Single   bool `json:"single"`
}

// agentTaskEpicCard is the task's epic card for the doer, nil when it shows none.
func agentTaskEpicCard(ctx *context.Context, task *anorak_model.AgentTask) (*agentTaskEpic, error) {
	v, err := anorak_service.TaskEpic(ctx, ctx.Doer, task)
	if err != nil || v == nil {
		return nil, err
	}
	state := "open"
	if v.Issue.IsClosed {
		state = "closed"
	}
	card := &agentTaskEpic{
		Issue: agentEpicIssue{Ref: issueRef(task.RepoID, v.Issue), Title: v.Issue.Title, URL: v.Issue.Link(), State: state},
		Step:  v.Step, Steps: make([]agentEpicIssue, len(v.Steps)), Done: v.Done, Missing: v.Missing, ProjectNote: v.ProjectNote,
		May: agentEpicMay{PilotOn: v.MayPilotOn, PilotOff: v.MayPilotOff, Single: v.MaySingle},
	}
	for i, s := range v.Steps {
		card.Steps[i] = agentEpicIssue{Number: s.Number, Ref: issueRef(task.RepoID, s.Issue), Title: s.Issue.Title, URL: s.Issue.Link(), State: s.State}
	}
	if v.Project != nil {
		card.Project = &agentEpicLink{Title: v.Project.Title, URL: v.Project.Link(ctx)}
	}
	if p := v.Pilot; p != nil {
		card.Pilot = &agentUser{Name: p.Name, FullName: p.FullName, Avatar: p.AvatarLinkWithSize(ctx, 48), URL: p.HomeLink()}
	} else if e := v.Epic; e.StoppedReason != "" {
		card.Stopped = &agentEpicStop{Reason: e.StoppedReason, Step: e.StoppedStep, At: e.StoppedUnix.AsTime().UTC().Format(time.RFC3339)}
	}
	return card, nil
}

// agentTaskEpicAct runs a button of the task's epic card on the epic's issue, as the Epic section's, with the doer's
// permission in the epic's repo.
func agentTaskEpicAct(ctx *context.Context, act func(issue *issues_model.Issue, perm access_model.Permission, key string) error) {
	index, ok := agentWebIndex(ctx)
	if !ok {
		return
	}
	task, err := anorak_service.GetAgentTask(ctx, ctx.Repo.Repository, index)
	if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	issue, perm, err := anorak_service.TaskEpicIssue(ctx, ctx.Doer, task)
	if err != nil {
		agentInternalError(ctx, err)
		return
	}
	if issue == nil {
		ctx.JSON(http.StatusNotFound, api.AgentError{Error: "not_found", Message: "the task has no epic"})
		return
	}
	if err := act(issue, perm, ctx.Req.Header.Get("Idempotency-Key")); err != nil {
		agentWebFailed(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{})
}

type agentEpicAutopilotOption struct {
	On bool `json:"on"`
}

// AgentTaskEpicAutopilot is the epic card's auto pilot switch.
func AgentTaskEpicAutopilot(ctx *context.Context) {
	opt, ok := common.DecodeAgentBody[agentEpicAutopilotOption](ctx.Base)
	if !ok {
		return
	}
	agentTaskEpicAct(ctx, func(issue *issues_model.Issue, perm access_model.Permission, key string) error {
		return anorak_service.SetEpicAutopilot(ctx, ctx.Doer, perm, issue.Repo, issue, opt.On, key)
	})
}

// AgentTaskEpicSingle is the epic card's Make it single.
func AgentTaskEpicSingle(ctx *context.Context) {
	agentTaskEpicAct(ctx, func(issue *issues_model.Issue, perm access_model.Permission, key string) error {
		return anorak_service.MakeEpicSingle(ctx, ctx.Doer, perm, issue.Repo, issue, key)
	})
}
