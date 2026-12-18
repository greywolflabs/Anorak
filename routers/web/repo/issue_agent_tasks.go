// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"

	"github.com/google/uuid"
)

// The issue page's Agent tasks section.

const issueTasksPage = 10

type issueTaskRow struct {
	ID          int64     `json:"id"`
	Repo        string    `json:"repo"` // empty in the issue's repo
	Title       string    `json:"title"`
	URL         string    `json:"url"`
	StatusLabel string    `json:"status_label"`
	StatusColor string    `json:"status_color"`
	Driver      agentUser `json:"driver"`
}

type issueTaskPage struct {
	Tasks []issueTaskRow `json:"tasks"`
	Next  int64          `json:"next,omitempty"`
}

func issueTaskRows(ctx *context.Context, found []anorak_service.IssueTask) ([]issueTaskRow, error) {
	tasks := make([]*anorak_model.AgentTask, len(found))
	for i, t := range found {
		tasks[i] = t.Task
	}
	rows, err := shared_anorak.TaskRows(ctx, tasks)
	if err != nil {
		return nil, err
	}
	out := make([]issueTaskRow, len(rows))
	for i, r := range rows {
		repo := found[i].Repo
		out[i] = issueTaskRow{
			ID: r.ID, Title: r.Title, URL: repo.Link() + "/agents/" + strconv.FormatInt(r.Index, 10),
			StatusLabel: r.StatusLabel, StatusColor: r.StatusColor,
			Driver: agentUser{Name: r.Driver.Name, FullName: r.Driver.FullName, Avatar: r.Driver.AvatarLinkWithSize(ctx, 48), URL: r.Driver.HomeLink()},
		}
		if repo.ID != ctx.Repo.Repository.ID {
			out[i].Repo = repo.FullName()
		}
	}
	return out, nil
}

func readIssueTasks(ctx *context.Context, issue *issues_model.Issue, before int64, limit int) (*issueTaskPage, error) {
	found, next, err := anorak_service.VisibleIssueTasks(ctx, ctx.Doer, false, issue.ID, before, limit)
	if err != nil {
		return nil, err
	}
	rows, err := issueTaskRows(ctx, found)
	if err != nil {
		return nil, err
	}
	return &issueTaskPage{Tasks: rows, Next: next}, nil
}

// issueTasksShown reports whether the issue's page has the section: an issue, not a pull request, the viewer reads as
// one, while agents are on.
func issueTasksShown(ctx *context.Context, issue *issues_model.Issue) bool {
	return !issue.IsPull && ctx.Repo.Permission.CanRead(unit.TypeIssues) && anorak_service.AgentsOn(ctx)
}

// prepareIssueViewAgentPullSet shows the "Part of a change" box on a pull request a task with added repos opened.
func prepareIssueViewAgentPullSet(ctx *context.Context, issue *issues_model.Issue) {
	if !anorak_service.AgentsOn(ctx) {
		return
	}
	if err := issue.LoadPullRequest(ctx); err != nil {
		ctx.ServerError("LoadPullRequest", err)
		return
	}
	set, err := anorak_service.TaskPullSet(ctx, ctx.Doer, issue.PullRequest)
	if err != nil {
		ctx.ServerError("TaskPullSet", err)
		return
	}
	ctx.Data["AgentPullSet"] = set
}

type agentMadeIssue struct{ TaskURL string } // empty when the viewer can't read the task, or it is gone

// prepareIssueViewAgentMarker shows the Made by agent badge of an issue Anorak made, linking to its task for a viewer
// who reads the task.
func prepareIssueViewAgentMarker(ctx *context.Context, issue *issues_model.Issue) {
	if issue.IsPull {
		return
	}
	made, task, repo, err := anorak_service.MadeIssueTask(ctx, ctx.Doer, issue)
	if err != nil {
		ctx.ServerError("MadeIssueTask", err)
		return
	}
	if !made {
		return
	}
	marker := &agentMadeIssue{}
	if task != nil {
		marker.TaskURL = repo.Link() + "/agents/" + strconv.FormatInt(task.Index, 10)
	}
	ctx.Data["AgentMadeIssue"] = marker
}

// issueTasksIssue is the issue of an issue route, or false once it has answered 404.
func issueTasksIssue(ctx *context.Context) (*issues_model.Issue, bool) {
	issue, err := issues_model.GetIssueByIndex(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("index"))
	if issues_model.IsErrIssueNotExist(err) {
		ctx.NotFound(nil)
		return nil, false
	} else if err != nil {
		ctx.ServerError("GetIssueByIndex", err)
		return nil, false
	}
	if !issueTasksShown(ctx, issue) {
		ctx.NotFound(nil)
		return nil, false
	}
	return issue, true
}

// startTaskLink is where Start a task opens Home's prompt box with the issue attached, which picks its repo when the
// doer may run agents there.
func startTaskLink(repo *repo_model.Repository, issue *issues_model.Issue) string {
	return setting.AppSubURL + "/?issue=" + repo.FullName() + "%23" + strconv.FormatInt(issue.Index, 10)
}

func prepareIssueViewSidebarAgentTasks(ctx *context.Context, issue *issues_model.Issue) {
	if !issueTasksShown(ctx, issue) {
		return
	}
	canLink, err := anorak_service.CanConnectAgents(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("CanConnectAgents", err)
		return
	}
	page, err := readIssueTasks(ctx, issue, 0, issueTasksPage)
	if err != nil {
		ctx.ServerError("readIssueTasks", err)
		return
	}
	if !canLink && len(page.Tasks) == 0 {
		return
	}
	listURL := ctx.Repo.RepoLink + "/issues/" + strconv.FormatInt(issue.Index, 10) + "/agent-tasks"
	props := map[string]any{
		"tasks": page.Tasks, "next": page.Next, "issueId": issue.ID, "signedIn": ctx.IsSigned, "canLink": canLink,
		"listUrl": listURL,
		"texts":   issueTasksTexts(ctx),
	}
	if canLink {
		props["linkableUrl"] = listURL + "/linkable"
		props["startUrl"] = startTaskLink(ctx.Repo.Repository, issue)
	}
	data, err := json.Marshal(props)
	if err != nil {
		ctx.ServerError("Marshal", err)
		return
	}
	ctx.Data["IssueAgentTasks"] = string(data)
}

// prepareIssueViewSidebarEpic shows an epic's Epic section, or the step a step issue is.
func prepareIssueViewSidebarEpic(ctx *context.Context, issue *issues_model.Issue) {
	if !issueTasksShown(ctx, issue) {
		return
	}
	epic, err := anorak_service.IssueEpic(ctx, ctx.Doer, issue)
	if err != nil {
		ctx.ServerError("IssueEpic", err)
		return
	}
	if epic != nil {
		ctx.Data["IssueEpic"] = epic
		single, err := anorak_service.MayMakeEpicSingle(ctx, ctx.Doer, ctx.Repo.Permission, epic.Epic)
		if err != nil {
			ctx.ServerError("MayMakeEpicSingle", err)
			return
		}
		board, err := anorak_service.MayMoveEpicBoard(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, epic.Epic)
		if err != nil {
			ctx.ServerError("MayMoveEpicBoard", err)
			return
		}
		pilotOn, err := anorak_service.MayPilotOn(ctx, ctx.Doer, ctx.Repo.Repository, epic)
		if err != nil {
			ctx.ServerError("MayPilotOn", err)
			return
		}
		pilotOff, err := anorak_service.MayPilotOff(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, epic.Epic)
		if err != nil {
			ctx.ServerError("MayPilotOff", err)
			return
		}
		ctx.Data["EpicMayPilotOn"], ctx.Data["EpicMayPilotOff"] = pilotOn, pilotOff
		ctx.Data["EpicMayMakeSingle"], ctx.Data["EpicMayMoveBoard"], ctx.Data["EpicKey"] = single, board, uuid.NewString()
		ctx.Data["EpicLink"] = ctx.Repo.RepoLink + "/issues/" + strconv.FormatInt(issue.Index, 10) + "/epic"
		return
	}
	number, of, err := anorak_service.IssueEpicStep(ctx, issue)
	if err != nil {
		ctx.ServerError("IssueEpicStep", err)
		return
	}
	if of != nil {
		ctx.Data["IssueEpicStep"] = map[string]any{"Number": number, "Epic": of}
	}
}

// epicAction runs an Epic section button and goes back to the issue, saying why when it was refused.
func epicAction(ctx *context.Context, act func(*issues_model.Issue) error) {
	issue, ok := issueTasksIssue(ctx)
	if !ok {
		return
	}
	issue.Repo = ctx.Repo.Repository // for the way back to it
	if err := act(issue); err != nil {
		var refused *anorak_service.AgentError
		if !errors.As(err, &refused) || refused.Status >= http.StatusInternalServerError {
			ctx.ServerError("epic", err)
			return
		}
		ctx.Flash.Error(refused.Msg)
	}
	ctx.Redirect(issue.Link())
}

// IssueEpicSingle is the Epic section's Make it single.
func IssueEpicSingle(ctx *context.Context) {
	epicAction(ctx, func(issue *issues_model.Issue) error {
		return anorak_service.MakeEpicSingle(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, issue, ctx.FormString("idempotency_key"))
	})
}

// IssueEpicBoard is the Epic section's Move the board to the owner.
func IssueEpicBoard(ctx *context.Context) {
	epicAction(ctx, func(issue *issues_model.Issue) error {
		return anorak_service.MoveEpicBoard(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, issue)
	})
}

// IssueEpicAutopilot is the Epic section's auto pilot switch.
func IssueEpicAutopilot(ctx *context.Context) {
	epicAction(ctx, func(issue *issues_model.Issue) error {
		return anorak_service.SetEpicAutopilot(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, issue, ctx.FormBool("on"), ctx.FormString("idempotency_key"))
	})
}

func issueTasksTexts(ctx *context.Context) map[string]string {
	texts := map[string]string{}
	for _, name := range []string{"title", "none", "start", "link", "search", "no_results", "more", "driver", "err_full", "err_gone", "err_failed"} {
		texts[name] = ctx.Locale.TrString("repo.issues.agent_tasks." + name)
	}
	return texts
}

// IssueAgentTasks is a page of the tasks linked to the issue that the viewer reads, newest first, as the section shows
// them.
func IssueAgentTasks(ctx *context.Context) {
	issue, ok := issueTasksIssue(ctx)
	if !ok {
		return
	}
	limit := ctx.FormInt("limit")
	if limit <= 0 {
		limit = issueTasksPage
	}
	page, err := readIssueTasks(ctx, issue, ctx.FormInt64("before"), limit)
	if err != nil {
		ctx.ServerError("readIssueTasks", err)
		return
	}
	ctx.JSON(http.StatusOK, page)
}

// IssueLinkableAgentTasks are the open tasks Link a task offers: those the doer may link to the issue.
func IssueLinkableAgentTasks(ctx *context.Context) {
	issue, ok := issueTasksIssue(ctx)
	if !ok {
		return
	}
	if can, err := anorak_service.CanConnectAgents(ctx, ctx.Doer); err != nil {
		ctx.ServerError("CanConnectAgents", err)
		return
	} else if !can {
		ctx.NotFound(nil)
		return
	}
	found, err := anorak_service.LinkableIssueTasks(ctx, ctx.Doer, issue, ctx.FormTrim("q"))
	if err != nil {
		ctx.ServerError("LinkableIssueTasks", err)
		return
	}
	rows, err := issueTaskRows(ctx, found)
	if err != nil {
		ctx.ServerError("issueTaskRows", err)
		return
	}
	ctx.JSON(http.StatusOK, issueTaskPage{Tasks: rows})
}
