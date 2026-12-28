// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/renderhelper"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/markup/markdown"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	"gitea.dev/routers/common"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/preview"
	"gitea.dev/services/context"
	"gitea.dev/services/gitdiff"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// The chat page's reads and writes. The API takes no session, so
// the page goes through these, which answer as the API does; reads follow Code read as the API's, writes need a
// signed-in doer, and every web write already passes the cross-origin check.

// AgentsJSONReadable answers 404 as the API does unless agents are on and the doer can read the code.
func AgentsJSONReadable(ctx *context.Context) {
	if !anorak_service.CanReadAgents(ctx, ctx.Repo.Permission) {
		ctx.JSON(http.StatusNotFound, api.AgentError{Error: "not_found", Message: "no such task"})
	}
}

// AgentTaskVisible answers a task the doer may not see, a node task without Actions read, as one that doesn't exist.
func AgentTaskVisible(ctx *context.Context) {
	hidden, err := anorak_service.AgentTaskHidden(ctx, ctx.Repo.Permission, ctx.Repo.Repository.ID, ctx.PathParamInt64("index"))
	switch {
	case err != nil:
		ctx.ServerError("AgentTaskHidden", err)
	case hidden && strings.HasSuffix(ctx.Req.URL.Path, "/"+ctx.PathParam("index")): // the task's page
		ctx.NotFound(nil)
	case hidden:
		ctx.JSON(http.StatusNotFound, api.AgentError{Error: "not_found", Message: "no such task"})
	}
}

// agentUser is how the page shows a person, as an issue comment shows its poster.
type agentUser struct {
	Name     string `json:"name"`
	FullName string `json:"full_name"`
	Avatar   string `json:"avatar"`
	URL      string `json:"url"`
}

// agentMay is what the doer may do with the task, for the page to offer; the server checks every operation anyway.
type agentMay struct {
	Drive          bool `json:"drive"`           // send instructions, edit and approve the plan, answer approvals, resume
	Comment        bool `json:"comment"`         // add commentary the agent never sees
	TakeOver       bool `json:"take_over"`       // become the driver
	Manage         bool `json:"manage"`          // stop and close
	Delete         bool `json:"delete"`          // now, while nothing runs it
	Reopen         bool `json:"reopen"`          // a completed task, in a repo that still runs agents
	Rename         bool `json:"rename"`          // change the title
	DeleteSoon     bool `json:"delete_soon"`     // once the host lets go of a damaged task
	LinkIssues     bool `json:"link_issues"`     // link and unlink issues, change whether they close on merge
	Terminal       bool `json:"terminal"`        // open a terminal in the task's folder, which is the driver's alone
	TerminalTheirs bool `json:"terminal_theirs"` // may run the repo's agents but the task's folder is its driver's: the button shows greyed
}

func agentInternalError(ctx *context.Context, err error) {
	log.Error("agent task: %v", err)
	ctx.JSON(http.StatusInternalServerError, api.AgentError{Error: "internal", Message: "internal server error"})
}

// agentWebIndex is the task the path names, answering 404 as the API does for one no task can have.
func agentWebIndex(ctx *context.Context) (int64, bool) {
	index := ctx.PathParamInt64("index")
	if index <= 0 {
		ctx.JSON(http.StatusNotFound, api.AgentError{Error: "not_found", Message: "no such task"})
		return 0, false
	}
	return index, true
}

func agentWebFailed(ctx *context.Context, err error) {
	if !common.AgentRefusal(ctx.Base, err) {
		agentInternalError(ctx, err)
	}
}

func agentUsers(ctx *context.Context, ids []int64) (map[int64]agentUser, error) {
	ids = slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(ids))), func(id int64) bool { return id <= 0 })
	found, err := user_model.GetUsersMapByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	users := make(map[int64]agentUser, len(ids))
	for _, id := range ids {
		if u := found[id]; u != nil {
			users[id] = agentUser{Name: u.Name, FullName: u.FullName, Avatar: u.AvatarLinkWithSize(ctx, 48), URL: u.HomeLink()}
		} else {
			ghost := user_model.NewGhostUser()
			users[id] = agentUser{Name: ghost.Name, Avatar: ghost.AvatarLinkWithSize(ctx, 48)}
		}
	}
	return users, nil
}

// agentTaskState is a task as its page shows it: the task, what the doer may do, and its creator and driver.
func agentTaskState(ctx *context.Context, task *anorak_model.AgentTask) (map[string]any, error) {
	pending, err := anorak_service.PendingAgentSaves(ctx, ctx.Repo.Repository)
	if err != nil {
		return nil, err
	}
	var may agentMay
	if ctx.IsSigned {
		canRun, err := anorak_service.CanRunAgents(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository)
		if err != nil {
			return nil, err
		}
		deletable, err := anorak_service.AgentTasksDeletable(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, []*anorak_model.AgentTask{task})
		if err != nil {
			return nil, err
		}
		drives, person := task.DriverID == ctx.Doer.ID, !anorak_service.ServerDriven(task) // only its run drives a node task, only the server a pull request's
		may = agentMay{
			Drive: drives && canRun && person, Rename: drives && canRun && person, Comment: anorak_service.AgentsEligible(ctx, ctx.Repo.Repository) && person,
			TakeOver: canRun && !drives && person, Manage: (drives || ctx.Repo.Permission.IsAdmin()) && person, Delete: deletable[task.Index],
			Terminal: drives && canRun && person, TerminalTheirs: !drives && canRun && person,
		}
		may.Reopen = may.Manage && task.Status == agent.StatusDone && anorak_service.AgentsEligible(ctx, ctx.Repo.Repository)
		may.LinkIssues = canRun && person && anorak_service.AgentsEligible(ctx, ctx.Repo.Repository)
		if !may.Delete {
			if may.DeleteSoon, err = anorak_service.AgentTaskDeleteSoon(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, task); err != nil {
				return nil, err
			}
		}
	}
	users, err := agentUsers(ctx, []int64{task.CreatorID, task.DriverID})
	if err != nil {
		return nil, err
	}
	live, err := anorak_service.LiveAgents(ctx, task)
	if err != nil {
		return nil, err
	}
	shown := common.ToAPIAgentTask(task, pending, ctx.Doer, ctx.Repo.Permission, live)
	project, err := common.AgentTaskProjectOf(ctx, ctx.Doer, ctx.Repo.Repository)
	if err != nil {
		return nil, err
	}
	project.Fill(shown)
	if ctx.IsSigned {
		pinned, err := anorak_model.AgentTasksPinned(ctx, ctx.Doer.ID, []*anorak_model.AgentTask{task})
		if err != nil {
			return nil, err
		}
		shown.Pinned = pinned[task.ID]
	}
	state := map[string]any{"task": shown, "may": may, "users": users}
	if task.NodeRunID != 0 {
		ended, err := anorak_service.NodeTaskEnded(ctx, task)
		if err != nil {
			return nil, err
		}
		state["node"] = map[string]bool{"ended": ended}
	}
	if blocked, has, err := anorak_service.TaskBlockedHost(ctx, ctx.Doer, task); err != nil {
		return nil, err
	} else if has {
		state["blocked_host"] = blocked
	}
	if p, err := preview.PageState(ctx, ctx.Doer, ctx.Repo.Repository, task); err != nil {
		return nil, err
	} else if p != nil {
		state["preview"] = p
	}
	issues, err := agentTaskIssues(ctx, task)
	if err != nil {
		return nil, err
	}
	state["issues"] = issues
	if task.PullLinesFailed { // says nothing of the links the viewer doesn't see
		state["issue_lines_stale"] = true
	}
	if epic, err := agentTaskEpicCard(ctx, task); err != nil {
		return nil, err
	} else if epic != nil {
		state["epic"] = epic
	}
	runs, err := agentTaskPipelineRuns(ctx, task)
	if err != nil {
		return nil, err // the page keeps the runs it has and its retry reads again, where an answer without them would end the polling
	}
	if len(runs.Runs) > 0 {
		state["pipeline_runs"] = runs
	}
	used, err := anorak_service.TaskAgentsUsed(ctx, task, 1, anorak_service.SubAgentsFirstPage, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	state["agents"] = common.ToAPIAgentsUsed(used)
	artifacts, err := agentTaskArtifacts(ctx, task)
	if err != nil {
		return nil, err
	}
	if len(artifacts) > 0 {
		state["artifacts"] = artifacts
	}
	if e, _ := agent.EngineByName(task.Engine); e.RepoFiles.MCP != "" && task.Status != agent.StatusDone {
		if mcp, err := anorak_service.TaskRepoMCP(ctx, ctx.Repo.Repository, task); err != nil {
			log.Error("agent task repo MCP servers: %v", err) // the page shows the task without them
		} else if len(mcp.Servers) > 0 || mcp.Invalid {
			state["repo_mcp"] = map[string]any{"servers": mcp.Servers, "digest": mcp.Digest, "invalid": mcp.Invalid}
		}
	}
	if ctx.IsSigned && task.DriverID == ctx.Doer.ID && task.Queued != nil { // nobody else's to see, a repo admin's neither
		state["queued"] = map[string]any{"id": task.QueuedID, "text": task.Queued.Text, "mode": task.Queued.Mode, "attachments": task.Queued.Attachments, "held": anorak_service.QueuedHeld(task)}
	}
	if may.Drive { // the driver's own picks for the next turns, and the turn a message of theirs waits for or stops
		state["turn"] = task.TurnID
		if engines, err := anorak_service.RepoAgentEngines(ctx, ctx.Repo.Repository, ctx.Doer); err != nil {
			log.Error("agent task engines: %v", err) // the page still shows the task, without the picks
		} else {
			picks := make([]agentEngine, len(engines))
			for i, e := range engines {
				picks[i] = agentEngine{EngineChoices: e.EngineChoices, Connected: e.Connected, SignedIn: e.SignedIn}
			}
			state["engines"] = picks
		}
		if coding, reviewers, err := anorak_service.ListedAgents(ctx, ctx.Doer.ID); err != nil {
			log.Error("agent task agent lists: %v", err)
		} else {
			state["coding_agents"], state["reviewer_agents"] = shared_anorak.TaskAgents(coding), shared_anorak.TaskAgents(reviewers)
		}
	}
	return state, nil
}

// agentTaskIssue is a link of the task to an issue the viewer reads, as its card shows it.
type agentTaskIssue struct {
	IssueID     int64  `json:"issue_id"`
	Ref         string `json:"ref"`
	Title       string `json:"title"`
	State       string `json:"state"`
	URL         string `json:"url"`
	Closes      bool   `json:"closes"`
	AgentHidden bool   `json:"agent_hidden"` // the driver can't read it, so the agent doesn't get it
	PullNote    string `json:"pull_note"`    // why its line in the pull request is missing or can't close, empty when it's there as linked
}

// issueRef names an issue as Gitea's references do: #N in the task's repo, owner/repo#N in another.
func issueRef(repoID int64, issue *issues_model.Issue) string {
	if issue.RepoID == repoID {
		return fmt.Sprintf("#%d", issue.Index)
	}
	return fmt.Sprintf("%s#%d", issue.Repo.FullName(), issue.Index)
}

// agentTaskIssues are the task's links that the viewer sees, each saying whether the agent gets the issue, which it reads
// with the driver's access.
func agentTaskIssues(ctx *context.Context, task *anorak_model.AgentTask) ([]agentTaskIssue, error) {
	links, err := anorak_service.VisibleTaskIssueLinks(ctx, ctx.Doer, false, task)
	if err != nil || len(links) == 0 {
		return []agentTaskIssue{}, err
	}
	driver, err := user_model.GetUserByID(ctx, task.DriverID)
	if user_model.IsErrUserNotExist(err) {
		driver = nil // reads as an anonymous visitor
	} else if err != nil {
		return nil, err
	}
	issues := make([]*issues_model.Issue, len(links))
	for i, l := range links {
		issues[i] = l.Issue
	}
	reads, err := anorak_service.IssuesReadBy(ctx, driver, issues)
	if err != nil {
		return nil, err
	}
	notes, err := anorak_service.PullNotes(ctx, ctx.Repo.Repository, task, links)
	if err != nil {
		return nil, err
	}
	out := make([]agentTaskIssue, len(links))
	for i, l := range links {
		out[i] = agentTaskIssue{
			IssueID: l.Issue.ID, Ref: issueRef(task.RepoID, l.Issue), Title: l.Issue.Title, State: string(l.Issue.State()), URL: l.Issue.Link(),
			Closes: l.Closes, AgentHidden: !reads[l.Issue.ID], PullNote: notes[l.Issue.ID],
		}
	}
	return out, nil
}

const agentTaskRunsShown = 10

type agentPipelineRun struct {
	ID          int64  `json:"id"`
	Pipeline    string `json:"pipeline"`
	Status      string `json:"status"`
	StatusLabel string `json:"status_label"`
	RefLabel    string `json:"ref_label"`
	Created     string `json:"created"`
	URL         string `json:"url"`
}

type agentPipelineRuns struct {
	Runs   []agentPipelineRun `json:"runs"`
	AllURL string             `json:"all_url,omitempty"` // the runs list filtered by the task's branch
}

// agentTaskPipelineRuns are the newest runs on the task's branch or pull request, or that the task started by hand.
func agentTaskPipelineRuns(ctx *context.Context, task *anorak_model.AgentTask) (*agentPipelineRuns, error) {
	var refs []string
	if task.Branch != "" {
		refs = append(refs, git.RefNameFromBranch(task.Branch).String())
	}
	if task.PRIndex != 0 {
		refs = append(refs, git.RefNameFromPullIndex(task.PRIndex).String())
	}
	runs, err := anorak_model.TaskRuns(ctx, ctx.Repo.Repository.ID, task.Index, refs, agentTaskRunsShown)
	if err != nil {
		return nil, err
	}
	list := &agentPipelineRuns{Runs: make([]agentPipelineRun, len(runs))}
	for i, r := range runs {
		list.Runs[i] = agentPipelineRun{
			ID: r.ID, Pipeline: r.TriggerName, Status: string(r.Status), StatusLabel: ctx.Locale.TrString("actions.status." + string(r.Status)), RefLabel: pipelineRefLabel(git.RefName(r.Ref)),
			Created: r.CreatedUnix.AsTime().UTC().Format(time.RFC3339), URL: fmt.Sprintf("%s/triggers/runs/%d", ctx.Repo.RepoLink, r.ID),
		}
	}
	if task.Branch != "" {
		list.AllURL = ctx.Repo.RepoLink + "/pipelines/runs?ref=" + url.QueryEscape(task.Branch)
	}
	return list, nil
}

// agentTaskArtifact is one of the task's artifacts as its side panel lists it.
type agentTaskArtifact struct {
	DocID     int64  `json:"doc_id"`
	Path      string `json:"path"`
	Title     string `json:"title"`
	MediaType string `json:"media_type"`
	Size      int64  `json:"size"`
	Revisions int    `json:"revisions"`
	Updated   string `json:"updated"`
	URL       string `json:"url"`
}

// agentTaskArtifacts are the task's artifacts, the latest published first.
func agentTaskArtifacts(ctx *context.Context, task *anorak_model.AgentTask) ([]agentTaskArtifact, error) {
	list, err := anorak_service.ListDocs(ctx, anorak_service.RepoDrive(ctx.Repo.Repository), anorak_model.ListDocsOptions{Kind: docs.KindArtifact, TaskID: task.ID})
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(list, func(a, b *anorak_model.Doc) int { return cmp.Compare(b.LatestRevisionID, a.LatestRevisionID) })
	out := make([]agentTaskArtifact, len(list))
	for i, d := range list {
		p := d.Path().String()
		out[i] = agentTaskArtifact{
			DocID: d.ID, Path: p, Title: d.Title, MediaType: d.MediaType, Size: d.Size, Revisions: d.Revisions,
			Updated: d.UpdatedUnix.AsTime().UTC().Format(time.RFC3339), URL: fmt.Sprintf("%s/drive/-/artifacts/%d/%s", ctx.Repo.RepoLink, task.Index, util.PathEscapeSegments(p)),
		}
	}
	return out, nil
}

// agentEngine is an engine of the repo's agent host the driver may pick, with their sign-in to it, its models and the
// reasoning efforts it takes.
type agentEngine struct {
	anorak_service.EngineChoices
	Connected bool `json:"connected"` // signed in, or through a model server that answers
	SignedIn  bool `json:"signed_in"`
}

// AgentTaskState is a task's state, which its page asks for again as the task moves on.
func AgentTaskState(ctx *context.Context) {
	index, ok := agentWebIndex(ctx)
	if !ok {
		return
	}
	task, err := anorak_service.GetAgentTask(ctx, ctx.Repo.Repository, index)
	if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	state, err := agentTaskState(ctx, task)
	if err != nil {
		agentInternalError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, state)
}

// AgentStart answers only people who may run the repo's agents, so a reader learns nothing about its host.
func AgentStart(ctx *context.Context) {
	repo := ctx.Repo.Repository
	if can, err := anorak_service.CanRunAgents(ctx, ctx.Doer, ctx.Repo.Permission, repo); err != nil {
		agentInternalError(ctx, err)
		return
	} else if !can {
		ctx.JSON(http.StatusNotFound, api.AgentError{Error: "not_found", Message: "no such repository"})
		return
	}
	start, err := shared_anorak.StartAnswerOf(ctx, repo, ctx.Repo.Permission, ctx.FormTrim("branch")) // Home's box asks again with its pick
	if err != nil {
		agentInternalError(ctx, err)
		return
	}
	ctx.Resp.Header().Set("Cache-Control", "no-store")
	ctx.JSON(http.StatusOK, start)
}

// AgentDefaultPost is the agent chip's "Default for" tick: it makes the agent the doer's coding agent for the repo, or
// with agent 0 takes the repo back to their default, and answers which agent that is now.
func AgentDefaultPost(ctx *context.Context) {
	repo := ctx.Repo.Repository
	if can, err := anorak_service.MayStartTasks(ctx, ctx.Doer, repo); err != nil {
		agentInternalError(ctx, err)
		return
	} else if !can {
		ctx.JSON(http.StatusNotFound, api.AgentError{Error: "not_found", Message: "no such repository"})
		return
	}
	body, ok := common.DecodeAgentBody[struct {
		Agent int64 `json:"agent"`
	}](ctx.Base)
	if !ok {
		return
	}
	if err := anorak_service.SetRepoDefaultAgent(ctx, ctx.Doer, repo, body.Agent); err != nil {
		if !common.AgentRefusal(ctx.Base, err) {
			agentInternalError(ctx, err)
		}
		return
	}
	id, err := anorak_service.RepoDefaultAgent(ctx, ctx.Doer.ID, repo.ID)
	if err != nil {
		agentInternalError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]int64{"default_agent": id})
}

// AgentTaskGit is the task's git as the API answers it, from the task's rows as they are: the page's other reads
// catch the task up, and this one is asked every few seconds.
func AgentTaskGit(ctx *context.Context) {
	index, ok := agentWebIndex(ctx)
	if !ok {
		return
	}
	task, has, err := anorak_model.GetAgentTask(ctx, ctx.Repo.Repository.ID, index)
	if err != nil {
		agentInternalError(ctx, err)
		return
	} else if !has {
		ctx.JSON(http.StatusNotFound, api.AgentError{Error: "not_found", Message: "no such task"})
		return
	}
	gitState, err := anorak_service.AgentTaskGit(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, task)
	if err != nil {
		agentInternalError(ctx, err)
		return
	}
	for _, b := range gitState.CIBranches {
		for _, p := range b.Draft.GetPipelines() {
			p.StartsOn = draftEventsSummary(ctx, p.Events)
		}
	}
	ctx.JSON(http.StatusOK, gitState)
}

// draftEventsSummary names what starts a pipeline of a task's draft, as its Starts on card does.
func draftEventsSummary(ctx *context.Context, events []api.AgentGitDraftEvent) string {
	parts := make([]string, 0, len(events))
	for _, ev := range events {
		if ev.Type == "workflow_dispatch" {
			continue // as eventsSummary
		}
		label := eventLabel(ctx, ev.Type)
		if len(ev.Detail) > 0 {
			label += ": " + strings.Join(ev.Detail, ", ")
		}
		parts = append(parts, label)
	}
	if len(parts) == 0 {
		return ctx.Locale.TrString("repo.pipelines_files_starts_on_manual") // every pipeline file has a row
	}
	return strings.Join(parts, " · ")
}

// AgentTaskDiff is the files the task's branch changed since it left its base, at the head the page read.
func AgentTaskDiff(ctx *context.Context) {
	task, ok := agentWebTask(ctx)
	if !ok {
		return
	}
	diff, err := anorak_service.AgentTaskDiff(ctx, ctx.Repo.Permission, ctx.Repo.Repository, task, ctx.FormString("sha"), ctx.FormString("whitespace") == "ignore")
	if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, diff)
}

// AgentTaskDiffRows is one changed file as the task page shows it, at the head the page read.
func AgentTaskDiffRows(ctx *context.Context) {
	task, ok := agentWebTask(ctx)
	if !ok {
		return
	}
	file, err := anorak_service.AgentTaskDiffFileRows(ctx, ctx.Repo.Permission, ctx.Repo.Repository, task, ctx.FormString("sha"), ctx.FormString("path"),
		ctx.FormString("whitespace") == "ignore", ctx.Locale)
	if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, file)
}

// AgentTaskDiffChanged is the lines of one changed file the task added, which an open file of Files marks.
func AgentTaskDiffChanged(ctx *context.Context) {
	task, ok := agentWebTask(ctx)
	if !ok {
		return
	}
	lines, err := anorak_service.AgentTaskDiffChanged(ctx, ctx.Repo.Permission, ctx.Repo.Repository, task, ctx.FormString("sha"), ctx.FormString("path"),
		ctx.FormString("whitespace") == "ignore")
	if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, lines)
}

// AgentTaskDiffLines unfolds unchanged lines of a changed file, from a gap one of its rows gave.
func AgentTaskDiffLines(ctx *context.Context) {
	task, ok := agentWebTask(ctx)
	if !ok {
		return
	}
	gap := gitdiff.BlobExcerptOptions{
		LastLeft: ctx.FormInt("last_left"), LastRight: ctx.FormInt("last_right"), LeftIndex: ctx.FormInt("left"), RightIndex: ctx.FormInt("right"),
		LeftHunkSize: ctx.FormInt("left_size"), RightHunkSize: ctx.FormInt("right_size"), Direction: ctx.FormString("direction"),
	}
	rows, err := anorak_service.AgentTaskDiffLines(ctx, ctx.Repo.Permission, ctx.Repo.Repository, task, ctx.FormString("sha"), ctx.FormString("path"), gap, ctx.Locale)
	if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, rows)
}

// AgentTaskFiles is a folder of the commit the task's Files tab shows, as the page read it.
func AgentTaskFiles(ctx *context.Context) {
	task, ok := agentWebTask(ctx)
	if !ok {
		return
	}
	folder, err := anorak_service.AgentTaskFiles(ctx, ctx.Repo.Permission, ctx.Repo.Repository, task, ctx.FormString("sha"), ctx.FormString("path"),
		ctx.FormInt("skip"), ctx.Req.URL.Query()["open"])
	if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, folder)
}

// AgentTaskFileRows is one file of the commit the task's Files tab shows, as the page opens it.
func AgentTaskFileRows(ctx *context.Context) {
	task, ok := agentWebTask(ctx)
	if !ok {
		return
	}
	file, err := anorak_service.AgentTaskFileRows(ctx, ctx.Repo.Permission, ctx.Repo.Repository, task, ctx.FormString("sha"), ctx.FormString("path"), ctx.Locale)
	if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, file)
}

// AgentTaskFileList is every file path of the commit the task's Files tab shows, for its filter.
func AgentTaskFileList(ctx *context.Context) {
	task, ok := agentWebTask(ctx)
	if !ok {
		return
	}
	list, err := anorak_service.AgentTaskFileNames(ctx, ctx.Repo.Permission, ctx.Repo.Repository, task, ctx.FormString("sha"), ctx.FormInt("skip"))
	if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, list)
}

// agentWebTask is the path's task, or false once it answered.
func agentWebTask(ctx *context.Context) (*anorak_model.AgentTask, bool) {
	index, ok := agentWebIndex(ctx)
	if !ok {
		return nil, false
	}
	task, has, err := anorak_model.GetAgentTask(ctx, ctx.Repo.Repository.ID, index)
	if err != nil {
		agentInternalError(ctx, err)
		return nil, false
	} else if !has {
		ctx.JSON(http.StatusNotFound, api.AgentError{Error: "not_found", Message: "no such task"})
		return nil, false
	}
	return task, true
}

// AgentTaskUpstream is what sending the task's work upstream would do: the commits, where they'd go, the pull request.
func AgentTaskUpstream(ctx *context.Context) {
	index, ok := agentWebIndex(ctx)
	if !ok {
		return
	}
	task, has, err := anorak_model.GetAgentTask(ctx, ctx.Repo.Repository.ID, index)
	if err != nil {
		agentInternalError(ctx, err)
		return
	} else if !has {
		ctx.JSON(http.StatusNotFound, api.AgentError{Error: "not_found", Message: "no such task"})
		return
	}
	preview, err := anorak_service.PreviewUpstreamSend(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, task)
	if ae, ok := errors.AsType[*anorak_service.AgentError](err); ok && ae.Code == "no_upstream" {
		ctx.JSON(http.StatusOK, nil) // every task page asks: most repos have no upstream
		return
	}
	if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, preview)
}

// AgentTaskSendUpstream sends the task's previewed head upstream and opens or updates its pull request there.
func AgentTaskSendUpstream(ctx *context.Context) {
	index, ok := agentWebIndex(ctx)
	if !ok {
		return
	}
	var body struct {
		HeadSHA string `json:"head_sha"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, 4096)).Decode(&body); err != nil {
		ctx.JSON(http.StatusUnprocessableEntity, api.AgentError{Error: "invalid", Message: "the body is {head_sha}"})
		return
	}
	result, err := anorak_service.SendUpstream(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, index, body.HeadSHA)
	if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, result)
}

// AgentTaskFetchUpstream fetches the upstream's branches with the sign-in of someone who may send the task, and answers
// its preview again.
func AgentTaskFetchUpstream(ctx *context.Context) {
	index, ok := agentWebIndex(ctx)
	if !ok {
		return
	}
	result, err := anorak_service.FetchTaskUpstream(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, index)
	if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, result)
}

// agentMarkdownKinds are the events whose text is markdown, which the page shows rendered: what the agent wrote, and a
// plan, also one the driver edited. Tool input and output show as plain text.
var agentMarkdownKinds = []agent.Kind{agent.KindMessageAgent, agent.KindPlanRevised}

// agentPersonKinds are a person's own messages, whose code and links the page shows drawn and the rest as typed.
var agentPersonKinds = []agent.Kind{agent.KindTaskCreated, agent.KindMessageUser, agent.KindComment}

// The most text one event, and one page, has rendered, the agent's and people's each on their own count; the page shows
// the rest as plain text. Events never change, but a render depends on who reads it (mentions follow their visibility),
// so the bound is these, not a shared cache.
const (
	agentRenderEventMax = 64 * 1024
	agentRenderPageMax  = 512 * 1024
)

// AgentTaskEvents lists a task's durable events after a seq as the API does, with the rendered markdown of those whose
// text is markdown, by event ID, and the people they name.
func AgentTaskEvents(ctx *context.Context) {
	index, ok := agentWebIndex(ctx)
	if !ok {
		return
	}
	events, next, err := anorak_service.ListAgentEvents(ctx, ctx.Repo.Repository, index, ctx.FormInt64("after"), ctx.FormInt("limit"))
	if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	hider, err := anorak_service.NewReaderHider(ctx, ctx.Repo.Repository.ID, ctx.Doer)
	if err == nil {
		err = hider.Events(ctx, events)
	}
	var issues map[int64]agentEventIssue
	if err == nil {
		issues, err = agentEventIssues(ctx, events)
	}
	if err == nil {
		err = markGoneArtifacts(ctx, events)
	}
	var repos map[int64]agentEventRepo
	if err == nil {
		repos, err = agentEventRepos(ctx, index, events)
	}
	if err != nil {
		agentInternalError(ctx, err)
		return
	}
	page := struct {
		Events []json.Value              `json:"events"`
		Next   int64                     `json:"next"`
		HTML   map[string]string         `json:"html"`
		Users  map[int64]agentUser       `json:"users"`
		Issues map[int64]agentEventIssue `json:"issues"`
		Repos  map[int64]agentEventRepo  `json:"repos"`
	}{Events: make([]json.Value, 0, len(events)), Next: next, Issues: issues, Repos: repos}
	var people []int64
	for _, e := range events {
		b, err := json.Marshal(e)
		if err != nil {
			agentInternalError(ctx, err)
			return
		}
		page.Events = append(page.Events, b)
		if e.Actor.Type == agent.ActorUser {
			people = append(people, e.Actor.UserID)
		}
		switch e.Kind {
		case agent.KindTaskCreated:
			var d agent.TaskCreated
			if json.Unmarshal(e.Data, &d) == nil {
				people = append(people, d.DriverID)
			}
		case agent.KindTaskTakeover:
			var d agent.TaskTakeover
			if json.Unmarshal(e.Data, &d) == nil {
				people = append(people, d.FromUserID, d.ToUserID)
			}
		}
	}
	page.HTML = agentEventHTML(ctx, events)
	if page.Users, err = agentUsers(ctx, people); err != nil {
		agentInternalError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, page)
}

// agentEventHTML draws the page's agent text and people's text, by event ID, each within its own bounds.
func agentEventHTML(ctx *context.Context, events []agent.Envelope) map[string]string {
	out := map[string]string{}
	agentRendered, personRendered := 0, 0
	for _, e := range events {
		counted, render := &agentRendered, renderAgentText
		switch {
		case slices.Contains(agentPersonKinds, e.Kind):
			counted, render = &personRendered, renderPersonText
		case !slices.Contains(agentMarkdownKinds, e.Kind):
			continue
		}
		var d struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(e.Data, &d) != nil || d.Text == "" || len(d.Text) > agentRenderEventMax || *counted+len(d.Text) > agentRenderPageMax {
			continue
		}
		*counted += len(d.Text)
		if h, ok := render(ctx, e.Seq, d.Text); ok {
			out[e.ID] = h
		}
	}
	return out
}

// agentEventIssue is an issue a link event or a context item of the page names, which the viewer reads.
type agentEventIssue struct {
	Ref   string `json:"ref"`
	Title string `json:"title"`
	URL   string `json:"url"`
}

// agentEventIssues describes the issues the page's link events and context items name that the viewer reads, and leaves
// the others out of this page's events, so the chat and the Context used card never name them; the API's events still
// carry their IDs to every code reader.
func agentEventIssues(ctx *context.Context, events []agent.Envelope) (map[int64]agentEventIssue, error) {
	var ids []int64
	for _, e := range events {
		switch e.Kind {
		case agent.KindIssueLinked, agent.KindIssueUnlinked, agent.KindIssueCreated:
			var d agent.IssueUnlinked
			if json.Unmarshal(e.Data, &d) == nil {
				ids = append(ids, d.IssueID)
			}
		case agent.KindTaskCreated:
			var d agent.TaskCreated
			if json.Unmarshal(e.Data, &d) == nil {
				for _, l := range d.Issues {
					ids = append(ids, l.IssueID)
				}
			}
		case agent.KindEpicCreated, agent.KindEpicUnmade, agent.KindAutopilotStopped:
			var d agent.EpicUnmade // each names the epic as epic
			if json.Unmarshal(e.Data, &d) == nil {
				ids = append(ids, d.Epic)
			}
		case agent.KindContextLoaded:
			var d agent.ContextLoaded
			if json.Unmarshal(e.Data, &d) == nil {
				for _, item := range d.Items {
					if item.Kind == agent.ContextIssue {
						ids = append(ids, item.Issue)
					}
				}
			}
		}
	}
	out := map[int64]agentEventIssue{}
	if len(ids) == 0 {
		return out, nil
	}
	readable, err := anorak_service.ReadableIssues(ctx, ctx.Doer, false, ids)
	if err != nil {
		return nil, err
	}
	for i, e := range events {
		switch e.Kind {
		case agent.KindIssueLinked, agent.KindIssueUnlinked, agent.KindIssueCreated:
			var d agent.IssueUnlinked
			_ = json.Unmarshal(e.Data, &d)
			issue, ok := readable[d.IssueID]
			if !ok {
				events[i].Data = json.Value(`{}`)
				continue
			}
			out[issue.ID] = agentEventIssue{Ref: issueRef(ctx.Repo.Repository.ID, issue), Title: issue.Title, URL: issue.Link()}
		case agent.KindEpicCreated, agent.KindEpicUnmade, agent.KindAutopilotStopped:
			var d agent.EpicUnmade
			_ = json.Unmarshal(e.Data, &d)
			issue, ok := readable[d.Epic]
			if !ok {
				events[i].Data = json.Value(`{}`)
				continue
			}
			out[issue.ID] = agentEventIssue{Ref: issueRef(ctx.Repo.Repository.ID, issue), Title: issue.Title, URL: issue.Link()}
		case agent.KindTaskCreated:
			var d map[string]json.Value
			var links []agent.IssueLink
			if json.Unmarshal(e.Data, &d) != nil || d["issues"] == nil || json.Unmarshal(d["issues"], &links) != nil {
				continue
			}
			kept := slices.DeleteFunc(links, func(l agent.IssueLink) bool { return readable[l.IssueID] == nil })
			if len(kept) == len(links) {
				continue
			}
			if d["issues"], err = json.Marshal(kept); err != nil {
				return nil, err
			}
			if events[i].Data, err = json.Marshal(d); err != nil {
				return nil, err
			}
		case agent.KindContextLoaded:
			var d map[string]json.Value
			var items []json.Value // as stored, so the page keeps every field
			if json.Unmarshal(e.Data, &d) != nil || d["items"] == nil || json.Unmarshal(d["items"], &items) != nil {
				continue
			}
			kept := slices.DeleteFunc(slices.Clone(items), func(raw json.Value) bool {
				var it agent.ContextItem
				if json.Unmarshal(raw, &it) != nil || it.Kind != agent.ContextIssue {
					return false
				}
				issue, ok := readable[it.Issue]
				if ok {
					out[issue.ID] = agentEventIssue{Ref: issueRef(ctx.Repo.Repository.ID, issue), Title: issue.Title, URL: issue.Link()}
				}
				return !ok
			})
			if len(kept) == len(items) {
				continue
			}
			if d["items"], err = json.Marshal(kept); err != nil {
				return nil, err
			}
			if events[i].Data, err = json.Marshal(d); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// markGoneArtifacts marks the page's artifact.published events whose artifact was deleted since with gone, so their
// cards say so, also when the artifact.deleted event is missing.
func markGoneArtifacts(ctx *context.Context, events []agent.Envelope) error {
	var ids []int64
	for _, e := range events {
		var d agent.ArtifactPublished
		if e.Kind == agent.KindArtifactPublished && json.Unmarshal(e.Data, &d) == nil {
			ids = append(ids, d.DocID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	kept, err := anorak_model.GetDocsByIDs(ctx, anorak_model.RepoDocScope(ctx.Repo.Repository.ID), ids)
	if err != nil {
		return err
	}
	for i, e := range events {
		var d map[string]json.Value
		var p agent.ArtifactPublished
		if e.Kind != agent.KindArtifactPublished || json.Unmarshal(e.Data, &d) != nil || json.Unmarshal(e.Data, &p) != nil || kept[p.DocID] != nil {
			continue
		}
		d["gone"] = json.Value(`true`)
		if events[i].Data, err = json.Marshal(d); err != nil {
			return err
		}
	}
	return nil
}

// renderAgentText renders an event's markdown as a comment's, sanitized as one, then keeps only what loads from this
// site, which removes and adds nothing else; it reports false when it can't, and the page shows the text as it is.
func renderAgentText(ctx *context.Context, seq int64, text string) (string, bool) {
	rctx := renderhelper.NewRenderContextRepoComment(ctx, ctx.Repo.Repository, renderhelper.RepoCommentOptions{FootnoteContextID: "agent-" + strconv.FormatInt(seq, 10)})
	h, err := markdown.RenderString(rctx, text)
	if err != nil {
		return "", false
	}
	return keepImagesHome(string(h))
}

// keepImagesHome drops from rendered markdown every element that would load something from anywhere but this site by
// itself, keeping an image's alt text: an agent's text may come from a prompt injection, and loading what it names
// would send whatever the URL carries there. It reports false for markup it can't read.
func keepImagesHome(rendered string) (string, bool) {
	root := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	nodes, err := html.ParseFragment(strings.NewReader(rendered), root)
	if err != nil {
		return "", false
	}
	for _, n := range nodes {
		root.AppendChild(n)
	}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		for c := n.FirstChild; c != nil; {
			next := c.NextSibling
			if c.Type == html.ElementNode && loadsFromElsewhere(c) {
				if alt := htmlAttr(c, "alt"); alt != "" {
					n.InsertBefore(&html.Node{Type: html.TextNode, Data: alt}, c)
				}
				n.RemoveChild(c)
			} else {
				walk(c)
			}
			c = next
		}
	}
	walk(root)
	var out strings.Builder
	for c := root.FirstChild; c != nil; c = c.NextSibling {
		if err := html.Render(&out, c); err != nil {
			return "", false
		}
	}
	return out.String(), true
}

func htmlAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// loadsFromElsewhere reports whether an element would make the browser load something from another site by itself.
func loadsFromElsewhere(n *html.Node) bool {
	for _, a := range n.Attr {
		switch a.Key {
		case "src", "poster", "data", "href":
			if (a.Key != "href" || n.DataAtom == atom.Link) && !onThisSite(a.Val) {
				return true
			}
		case "srcset":
			for candidate := range strings.SplitSeq(a.Val, ",") {
				if f := strings.Fields(candidate); len(f) > 0 && !onThisSite(f[0]) {
					return true
				}
			}
		}
	}
	return false
}

// onThisSite reports whether a URL would load from this site, read as a browser reads it: tabs and line breaks are
// dropped, a backslash is a slash, and two slashes start another host. It errs on the side of another site: a URL
// naming this site's host with a port or without a scheme counts as elsewhere.
func onThisSite(ref string) bool {
	ref = strings.Map(func(r rune) rune {
		switch r {
		case '\t', '\n', '\r':
			return -1
		case '\\':
			return '/'
		}
		return r
	}, strings.TrimFunc(ref, func(r rune) bool { return r <= ' ' }))
	if strings.HasPrefix(ref, "//") {
		return false
	}
	u, err := url.Parse(ref)
	if err != nil {
		return false
	}
	if u.Scheme == "" && u.Host == "" {
		return true
	}
	home, err := url.Parse(setting.AppURL)
	return err == nil && strings.EqualFold(u.Scheme, home.Scheme) && strings.EqualFold(u.Host, home.Host)
}

// runAgentWebCommand runs an operation as the signed-in doer, under the request's Idempotency-Key, and answers as the
// API does.
func runAgentWebCommand(ctx *context.Context, cmd anorak_service.AgentCommand) {
	cmd.IdempotencyKey = ctx.Req.Header.Get("Idempotency-Key")
	var index int64
	if cmd.Op != anorak_service.OpCreate {
		var ok bool
		if index, ok = agentWebIndex(ctx); !ok {
			return
		}
	}
	result, err := anorak_service.RunAgentCommand(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, index, cmd)
	if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	common.AgentCommandResult(ctx.Base, cmd.Op, result)
}

// agentWebOp is an operation whose request body is a T, as the API's.
func agentWebOp[T any](command func(*context.Context, *T) anorak_service.AgentCommand) func(*context.Context) {
	return func(ctx *context.Context) {
		if opt, ok := common.DecodeAgentBody[T](ctx.Base); ok {
			runAgentWebCommand(ctx, command(ctx, opt))
		}
	}
}

// agentWebMessage is the API's message, and when the page wants it sent: "queue" once the turn it shows ends, "now"
// stopping that turn first and taking the waiting message it shows along, else as the API sends it.
type agentWebMessage struct {
	api.AgentMessageOption
	When   string `json:"when"`
	Turn   string `json:"turn"`
	Queued string `json:"queued"`
}

type agentWebUnqueue struct {
	Queued    string `json:"queued"`
	KeepFiles bool   `json:"keep_files"`
}

// The chat page's operations, each as the API's of the same name but where noted.
var (
	AgentTaskSettings = agentWebOp(func(_ *context.Context, o *api.AgentSettingsOption) anorak_service.AgentCommand {
		return anorak_service.AgentCommand{Op: anorak_service.OpSettings, Agent: o.Agent, Engine: o.Engine, Model: o.Model, Reviewers: common.FromAPIReviewerIDs(o.Reviewers), Reviews: o.Reviews, MCPAllowed: o.MCPAllowed}
	})
	AgentTaskRename = agentWebOp(func(_ *context.Context, o *api.AgentTitleOption) anorak_service.AgentCommand {
		return anorak_service.AgentCommand{Op: anorak_service.OpRename, Title: o.Title}
	})
	AgentTaskMessage = agentWebOp(func(_ *context.Context, o *agentWebMessage) anorak_service.AgentCommand {
		cmd := anorak_service.AgentCommand{Op: anorak_service.OpMessage, Text: o.Text, Mode: agent.Phase(o.Mode), AfterSeq: o.AfterSeq, Attachments: o.Attachments}
		switch o.When {
		case "queue":
			cmd.Op, cmd.Turn = anorak_service.OpQueue, o.Turn
		case "now":
			cmd.Now, cmd.Turn, cmd.Queued = true, o.Turn, o.Queued
		}
		return cmd
	})
	AgentTaskUnqueue = agentWebOp(func(_ *context.Context, o *agentWebUnqueue) anorak_service.AgentCommand {
		return anorak_service.AgentCommand{Op: anorak_service.OpUnqueue, Queued: o.Queued, KeepFiles: o.KeepFiles}
	})
	AgentTaskComment = agentWebOp(func(_ *context.Context, o *api.AgentCommentOption) anorak_service.AgentCommand {
		return anorak_service.AgentCommand{Op: anorak_service.OpComment, Text: o.Text}
	})
	AgentTaskEditPlan = agentWebOp(func(_ *context.Context, o *api.AgentPlanOption) anorak_service.AgentCommand {
		return anorak_service.AgentCommand{Op: anorak_service.OpEditPlan, RevisionID: o.RevisionID, Text: o.Text, Steps: anorak_service.PlanSteps(o.Steps)}
	})
	AgentTaskApprovePlan = agentWebOp(func(_ *context.Context, o *api.AgentApprovePlanOption) anorak_service.AgentCommand {
		return anorak_service.AgentCommand{Op: anorak_service.OpApprovePlan, RevisionID: o.RevisionID}
	})
	AgentTaskAnswer = agentWebOp(func(ctx *context.Context, o *api.AgentAnswerOption) anorak_service.AgentCommand {
		return anorak_service.AgentCommand{Op: anorak_service.OpAnswer, RequestID: ctx.PathParam("request_id"), Decision: agent.ApprovalDecision(o.Decision)}
	})
	AgentTaskResume = agentWebOp(func(_ *context.Context, o *api.AgentResumeOption) anorak_service.AgentCommand {
		return anorak_service.AgentCommand{Op: anorak_service.OpResume, AfterSeq: o.AfterSeq}
	})
	AgentTaskLinkIssue = agentWebOp(func(_ *context.Context, o *api.AgentLinkIssueOption) anorak_service.AgentCommand {
		return anorak_service.AgentCommand{Op: anorak_service.OpLinkIssue, IssueID: o.IssueID, Closes: o.Closes == nil || *o.Closes}
	})
	AgentTaskTakeOver = agentWebOp(func(_ *context.Context, o *api.AgentTakeoverOption) anorak_service.AgentCommand {
		return anorak_service.AgentCommand{Op: anorak_service.OpTakeover, DriverID: o.DriverID}
	})
	AgentTaskAddRepo = agentWebOp(func(_ *context.Context, o *api.AgentTaskRepoOption) anorak_service.AgentCommand {
		return anorak_service.AgentCommand{Op: anorak_service.OpAddRepo, Repos: common.FromAPITaskRepos([]api.AgentTaskRepoOption{*o})}
	})
	AgentTaskRemoveRepo = agentWebOp(func(_ *context.Context, o *api.AgentTaskRepoNameOption) anorak_service.AgentCommand {
		return anorak_service.AgentCommand{Op: anorak_service.OpRemoveRepo, Repo: o.Repo}
	})
	AgentTaskMergeOrder = agentWebOp(func(_ *context.Context, o *api.AgentMergeOrderOption) anorak_service.AgentCommand {
		return anorak_service.AgentCommand{Op: anorak_service.OpMergeOrder, MergeOrder: o.Order}
	})
	AgentTaskMergeAll = agentWebOp(func(_ *context.Context, o *api.AgentMergeAllOption) anorak_service.AgentCommand {
		return anorak_service.AgentCommand{Op: anorak_service.OpMergeAll, MergeOrder: o.Order, MergePRs: common.FromAPIMergePicks(o.PRs)}
	})
)

// AgentTaskCreate starts a task as the API's create does. The composers ask no title: the instruction names the task,
// or the one issue it links when every reader of the task reads that issue.
func AgentTaskCreate(ctx *context.Context) {
	o, ok := common.DecodeAgentBody[api.CreateAgentTaskOption](ctx.Base)
	if !ok {
		return
	}
	cmd := anorak_service.AgentCommand{
		Op: anorak_service.OpCreate, Title: strings.TrimSpace(o.Title), BaseBranch: o.BaseBranch, Agent: o.Agent, Engine: o.Engine, Model: o.Model, Text: o.Text,
		Mode: agent.Phase(o.Mode), Attachments: o.Attachments, Reviewers: common.FromAPIReviewerIDs(o.Reviewers), Issues: common.FromAPIIssueLinks(o.Issues),
		Repos: common.FromAPITaskRepos(o.Repos),
	}
	if ctx.Repo.Project != nil { // a code repo's form has no such field
		cmd.WorkspaceMode, cmd.Pick = util.Iif(o.WorkspaceMode == anorak_service.PickOwnBranch, "", agent.WorkspaceMode(o.WorkspaceMode)), o.WorkspaceMode
	}
	if cmd.Title == "" {
		cmd.Title, cmd.AutoTitle, cmd.TitleFromIssue = agent.TitleFromText(o.Text, ctx.Locale.TrString("agents.new.untitled")), true, true
	}
	cmd.IdempotencyKey = ctx.Req.Header.Get("Idempotency-Key")
	result, err := anorak_service.RunAgentCommand(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, 0, cmd)
	if errors.Is(err, anorak_service.ErrIssueNotLinkable) { // so the composer can say it's an issue's
		ctx.JSON(http.StatusUnprocessableEntity, api.AgentError{Error: "invalid_issue", Message: "issues must be issues you can read"})
		return
	} else if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	common.AgentCommandResult(ctx.Base, cmd.Op, result)
}

// AgentTaskRestoreRepo recreates a deleted added repo's branch at its last checkpoint.
func AgentTaskRestoreRepo(ctx *context.Context) {
	o, ok := common.DecodeAgentBody[api.AgentTaskRepoNameOption](ctx.Base)
	if !ok {
		return
	}
	index, ok := agentWebIndex(ctx)
	if !ok {
		return
	}
	if err := anorak_service.RestoreTaskRepo(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, index, o.Repo); err != nil {
		agentWebFailed(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// AgentTaskUnlinkIssue removes an issue's link from the task.
func AgentTaskUnlinkIssue(ctx *context.Context) {
	runAgentWebCommand(ctx, anorak_service.AgentCommand{Op: anorak_service.OpUnlinkIssue, IssueID: ctx.PathParamInt64("issue_id")})
}

// AgentTaskStop stops the task's queued or running turn.
func AgentTaskStop(ctx *context.Context) {
	runAgentWebCommand(ctx, anorak_service.AgentCommand{Op: anorak_service.OpStop})
}

// AgentTaskOpenPull opens the task's pull request, or records the one that stands, as the API's without pr_index.
func AgentTaskOpenPull(ctx *context.Context) {
	index, ok := agentWebIndex(ctx)
	if !ok {
		return
	}
	result, err := anorak_service.OpenTaskPull(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, index, ctx.Req.Header.Get("Idempotency-Key"))
	if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	common.AgentCommandResult(ctx.Base, anorak_service.OpOpenPR, result)
}

// AgentTaskAddToProject adds the task's branch to its project, as the API's.
func AgentTaskAddToProject(ctx *context.Context) {
	index, ok := agentWebIndex(ctx)
	if !ok {
		return
	}
	opt, ok := common.DecodeAgentBody[api.AgentAddToProjectOption](ctx.Base)
	if !ok {
		return
	}
	result, err := anorak_service.AddToProject(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, index, common.FromAPIAddToProject(ctx.Base, opt))
	if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	common.AgentCommandResult(ctx.Base, anorak_service.OpAddToProject, result)
}

// AgentTaskClose completes the task, until it is reopened.
func AgentTaskClose(ctx *context.Context) {
	runAgentWebCommand(ctx, anorak_service.AgentCommand{Op: anorak_service.OpClose})
}

// AgentTaskArchive puts the task away without completing it, also once completed, until it is reopened.
func AgentTaskArchive(ctx *context.Context) {
	runAgentWebCommand(ctx, anorak_service.AgentCommand{Op: anorak_service.OpArchive})
}

// AgentTaskPin pins the task to the top of the doer's sidebar; AgentTaskUnpin takes it off.
func AgentTaskPin(ctx *context.Context) { agentTaskSetPinned(ctx, true) }

func AgentTaskUnpin(ctx *context.Context) { agentTaskSetPinned(ctx, false) }

// agentTaskSetPinned needs only that the doer may read the task, which AgentTaskVisible checked: a pin is their own.
func agentTaskSetPinned(ctx *context.Context, pin bool) {
	index, ok := agentWebIndex(ctx)
	if !ok {
		return
	}
	repo := ctx.Repo.Repository
	if _, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index); err != nil {
		agentInternalError(ctx, err)
		return
	} else if !has {
		ctx.JSON(http.StatusNotFound, api.AgentError{Error: "not_found", Message: "no such task"})
		return
	}
	set := anorak_model.UnpinAgentTask
	if pin {
		set = anorak_model.PinAgentTask
	}
	if err := set(ctx, ctx.Doer.ID, repo.ID, index); err != nil {
		agentInternalError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]bool{"pinned": pin})
}

// AgentTaskSeen records how far the doer has seen the task (seq), from its open page as events arrive.
func AgentTaskSeen(ctx *context.Context) {
	index, ok := agentWebIndex(ctx)
	if !ok {
		return
	}
	task, has, err := anorak_model.GetAgentTask(ctx, ctx.Repo.Repository.ID, index)
	if err != nil {
		agentInternalError(ctx, err)
		return
	} else if !has {
		ctx.JSON(http.StatusNotFound, api.AgentError{Error: "not_found", Message: "no such task"})
		return
	}
	if err := anorak_service.SeeAgentTask(ctx, ctx.Doer.ID, task, ctx.FormInt64("seq")); err != nil {
		agentInternalError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// AgentTaskReopen reopens a completed or archived task.
func AgentTaskReopen(ctx *context.Context) {
	runAgentWebCommand(ctx, anorak_service.AgentCommand{Op: anorak_service.OpReopen})
}

// AgentTaskDelete deletes a task that runs nothing, as the API's.
func AgentTaskDelete(ctx *context.Context) {
	index, ok := agentWebIndex(ctx)
	if !ok {
		return
	}
	if err := anorak_service.DeleteAgentTask(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, index, ctx.FormBool("branch")); err != nil {
		agentWebFailed(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}
