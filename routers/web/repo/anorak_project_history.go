// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/unit"
	"gitea.dev/modules/git"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const (
	tplProjectHistory     templates.TplName = "repo/project/history"
	tplProjectHistoryRows templates.TplName = "repo/project/history_rows"
	tplProjectCompare     templates.TplName = "repo/project/compare"
)

// projectHistoryRow is a History entry with the addresses of the files it left.
type projectHistoryRow struct {
	*api.ProjectChange
	Link  string
	Paths []projectHistoryPath
	Count int // the files it changed
	More  int // of them, past the named ones
}

type projectHistoryPath struct{ Name, Link string }

// ProjectHistoryPage is a project's History: the changes that led to the state the address names, of one file with
// path, 30 a page, the first page live.
func ProjectHistoryPage(ctx *context.Context) {
	s := projectPageState(ctx)
	if s == nil {
		return
	}
	p, page := ctx.FormString("path"), max(ctx.FormInt("page"), 1)
	history, err := anorak_service.ProjectHistory(ctx, ctx.Repo.Permission, ctx.Repo.Repository, s, p, page, 0)
	if projectPageFailed(ctx, err) {
		return
	}
	repo := ctx.Repo.Repository
	rows := make([]projectHistoryRow, 0, len(history.Changes))
	for _, c := range history.Changes {
		then := &anorak_service.ProjectState{Chat: s.Chat, At: c.Commit}
		row := projectHistoryRow{ProjectChange: c, Link: anorak_service.ProjectStateLink(repo, "files", then)}
		var commit *git.Commit // to tell the files the change deleted, which have no page then
		if c.Files.Deleted > 0 {
			if commit, err = ctx.Repo.GitRepo.GetCommit(ctx, c.Commit); err != nil {
				ctx.ServerError("GetCommit", err)
				return
			}
		}
		for _, name := range c.Paths {
			link := anorak_service.ProjectStateLink(repo, "files/"+util.PathEscapeSegments(name), then)
			if commit != nil {
				if entry, err := commit.GetTreeEntryByPath(ctx, ctx.Repo.GitRepo, name); err != nil || entry.IsDir() { // no file there then
					link = ""
				}
			}
			row.Paths = append(row.Paths, projectHistoryPath{name, link})
		}
		row.Count = c.Files.Added + c.Files.Changed + c.Files.Deleted
		row.More = row.Count - len(c.Paths)
		rows = append(rows, row)
	}
	query := func(page int, path string) string {
		q := s.Query()
		if path != "" {
			q.Set("path", path)
		}
		if page > 1 {
			q.Set("page", strconv.Itoa(page))
		}
		return withQuery(repo.Link()+"/history", q)
	}
	ctx.Data["PageIsProjectFiles"] = true
	ctx.Data["ProjectHistory"] = rows
	ctx.Data["ProjectHistoryPath"] = p
	ctx.Data["ProjectHistoryAll"] = query(1, "")
	ctx.Data["ProjectHistoryBack"] = anorak_service.ProjectStateLink(repo, "files", s)
	if p != "" {
		ctx.Data["ProjectHistoryBack"] = anorak_service.ProjectStateLink(repo, "files/"+util.PathEscapeSegments(p), s)
	}
	if history.More {
		ctx.Data["ProjectHistoryOlder"] = query(page+1, p)
	}
	if s.Chat != nil {
		ctx.Data["ProjectHistoryChat"] = s.Chat.Title
	}
	if ctx.FormBool("fragment") {
		ctx.HTML(http.StatusOK, tplProjectHistoryRows)
		return
	}
	if page == 1 && s.Live() { // the first page follows new changes
		ctx.Data["ProjectHistoryLive"] = withQuery(query(1, p), url.Values{"fragment": {"true"}})
	}
	ctx.HTML(http.StatusOK, tplProjectHistory)
}

func withQuery(link string, q url.Values) string {
	if len(q) == 0 {
		return link
	} else if strings.Contains(link, "?") {
		return link + "&" + q.Encode()
	}
	return link + "?" + q.Encode()
}

// ProjectComparePage is an own-branch chat's changes beside the project's lines, in a project only, for whoever may read
// that chat's state.
func ProjectComparePage(ctx *context.Context) {
	if ctx.Repo.Project == nil || !ctx.Repo.Permission.CanRead(unit.TypeCode) {
		ctx.NotFound(nil)
		return
	}
	s, err := anorak_service.ProjectStateOf(ctx, ctx.Repo.Permission, ctx.Repo.Repository, ctx.PathParamInt64("index"), "")
	if projectPageFailed(ctx, err) {
		return
	} else if s.Chat == nil {
		ctx.NotFound(nil)
		return
	}
	task := s.Chat
	texts := map[string]string{}
	for _, name := range agentChatTexts {
		if strings.HasPrefix(name, "git_") {
			texts[name] = ctx.Locale.TrString("agents.chat." + name)
		}
	}
	for _, name := range []string{"compare_title", "compare_files", "compare_files_one", "compare_nothing", "compare_last", "back_to_chat", "files_loading", "files_read_failed"} {
		texts[name] = ctx.Locale.TrString("agents.project." + name)
	}
	ctx.Data["Title"] = task.Title
	ctx.Data["PageIsProjectFiles"] = true
	ctx.Data["ProjectCompare"] = map[string]any{
		"taskUrl": ctx.Repo.RepoLink + "/agents/" + strconv.FormatInt(task.Index, 10), "title": task.Title, "texts": texts,
	}
	ctx.HTML(http.StatusOK, tplProjectCompare)
}

// ProjectCommitsRedirect sends a project's commits page, its ref and path resolved, to History of the same state and
// file.
func ProjectCommitsRedirect(ctx *context.Context) {
	if ctx.Repo.Project == nil {
		return
	}
	s, err := anorak_service.ProjectRefState(ctx, ctx.Repo.Permission, ctx.Repo.Repository, ctx.Repo.RefFullName, ctx.Repo.CommitID)
	if projectPageFailed(ctx, err) {
		return
	}
	if _, err := anorak_service.ProjectPathKind(ctx, ctx.Repo.Repository, s, ctx.Repo.TreePath); projectPageFailed(ctx, err) {
		return
	}
	q := s.Query()
	if ctx.Repo.TreePath != "" {
		q.Set("path", ctx.Repo.TreePath)
	}
	ctx.Redirect(withQuery(ctx.Repo.Repository.Link()+"/history", q))
}

// ProjectCommitRedirect sends a project's commit page to History from that commit.
func ProjectCommitRedirect(ctx *context.Context) {
	if ctx.Repo.Project == nil {
		return
	}
	s, err := anorak_service.ProjectStateOf(ctx, ctx.Repo.Permission, ctx.Repo.Repository, 0, ctx.PathParam("sha"))
	if projectPageFailed(ctx, err) {
		return
	}
	ctx.Redirect(anorak_service.ProjectStateLink(ctx.Repo.Repository, "history", s))
}

// ProjectCompareRedirect sends a project's comparison to the chat's Compare when it compares a chat's branch with the
// main branch, and to History from its head otherwise.
func ProjectCompareRedirect(ctx *context.Context) {
	if ctx.Repo.Project == nil {
		return
	}
	spec := ctx.PathParam("*")
	repo := ctx.Repo.Repository
	base, head, found := strings.Cut(spec, "...")
	if !found {
		base, head, found = strings.Cut(spec, "..")
	}
	if !found {
		base, head = repo.DefaultBranch, spec
	}
	if head == "" || strings.Contains(head, ":") { // a fork's head: no project has one
		ctx.NotFound(nil)
		return
	}
	if base == "" {
		base = repo.DefaultBranch
	}
	if tasks, err := anorak_model.AgentTasksOnBranches(ctx, repo.ID, []string{head}); err != nil {
		ctx.ServerError("AgentTasksOnBranches", err)
		return
	} else if len(tasks) > 0 && base == repo.DefaultBranch {
		if _, err := anorak_service.ProjectStateOf(ctx, ctx.Repo.Permission, repo, tasks[0].Index, ""); projectPageFailed(ctx, err) {
			return
		}
		ctx.Redirect(anorak_service.ProjectCompareLink(repo, tasks[0].Index))
		return
	}
	// both sides as commits the reader may read, as the comparison would need; History shows the head as it was then
	var s *anorak_service.ProjectState
	for _, ref := range []string{base, head} {
		commit, err := ctx.Repo.GitRepo.GetCommit(ctx, ref)
		if git.IsErrNotExist(err) {
			ctx.NotFound(nil)
			return
		} else if err != nil {
			ctx.ServerError("GetCommit", err)
			return
		}
		if s, err = anorak_service.ProjectStateOf(ctx, ctx.Repo.Permission, repo, 0, commit.ID.String()); projectPageFailed(ctx, err) {
			return
		}
	}
	ctx.Redirect(anorak_service.ProjectStateLink(repo, "history", s))
}
