// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git/gitcmd"
	api "gitea.dev/modules/structs"
)

// A project's History (docs/anorak/agents.md, "The project's page"): the main branch's first parents, newest first, so
// an Add or a save is one entry, each with the chat Anorak made it for.

const (
	historyPage     = 30
	historyPageMax  = 50
	historyPathsMax = 5
)

// ProjectHistory is a page of the changes that led to the state's commit, of path only when given: limit (30 when 0, at
// most 50) from page (counted from 1).
func ProjectHistory(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, s *ProjectState, p string, page, limit int) (*api.ProjectHistory, error) {
	if limit <= 0 {
		limit = historyPage
	}
	limit = min(limit, historyPageMax)
	if p != "" && !cleanTreePath(p) {
		return nil, ErrNoProjectState
	}
	changes, err := projectLog(ctx, perm, repo, s.SHA, p, (max(page, 1)-1)*limit, limit+1)
	if err != nil {
		return nil, err
	}
	out := &api.ProjectHistory{Changes: changes, More: len(changes) > limit}
	if out.More {
		out.Changes = changes[:limit]
	}
	return out, nil
}

// ProjectLastChange is the latest change that led to the commit, of path only when given; nil when none did.
func ProjectLastChange(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, sha, p string) (*api.ProjectChange, error) {
	changes, err := projectLog(ctx, perm, repo, sha, p, 0, 1)
	if err != nil || len(changes) == 0 {
		return nil, err
	}
	return changes[0], nil
}

// projectLog reads n first-parent changes from skip, with the files each changed against its first parent, and who
// made each: the chat whose row says Anorak put it there (never a trailer, which anyone can write), else its author.
func projectLog(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, sha, p string, skip, n int) ([]*api.ProjectChange, error) {
	ctx, cancel := context.WithTimeout(ctx, gitContextTimeout)
	defer cancel()
	cmd := gitcmd.NewCommand("log", "--first-parent", "-m", "--no-renames", "--name-status", "-z", "--format=%x00%H %P%x00%ct%x00%an%x00%ae%x00%s%x00").
		AddOptionFormat("--skip=%d", skip).AddOptionFormat("--max-count=%d", n).AddDynamicArguments(sha)
	if p != "" {
		cmd.AddDashesAndList(":(literal)" + p) // a name like *.md is that file, not a pattern
	}
	stdout, _, err := cmd.WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return nil, err
	}
	changes, emails := parseProjectLog(stdout)
	if err := whoChanged(ctx, perm, repo, changes, emails); err != nil {
		return nil, err
	}
	return changes, nil
}

// parseProjectLog reads projectLog's output, NUL separated as neither a path nor a commit's header can hold one: each
// commit's ID and parents, time, author's name and email and subject, then its files' one-letter status and path. It gives
// the authors' emails in the changes' order.
func parseProjectLog(out string) ([]*api.ProjectChange, []string) {
	var changes []*api.ProjectChange
	var emails []string
	var c *api.ProjectChange
	tokens := strings.Split(out, "\x00")
	for i := 0; i < len(tokens); i++ {
		tok := strings.TrimPrefix(tokens[i], "\n") // git puts a line break before a commit's files
		switch {
		case tok == "":
		case len(tok) == 1 && c != nil && i+1 < len(tokens): // a file's status, then its path
			i++
			switch tok {
			case "A":
				c.Files.Added++
			case "D":
				c.Files.Deleted++
			default:
				c.Files.Changed++
			}
			if len(c.Paths) < historyPathsMax {
				c.Paths = append(c.Paths, tokens[i])
			}
		case i+4 < len(tokens) && strings.TrimSpace(tok) != "":
			ids := strings.Fields(tok)
			unix, _ := strconv.ParseInt(tokens[i+1], 10, 64)
			c = &api.ProjectChange{Commit: ids[0], Time: time.Unix(unix, 0), Message: tokens[i+4], Author: &api.ProjectChangeAuthor{Name: tokens[i+2]}}
			if len(ids) > 1 {
				c.Parent = ids[1]
			}
			changes = append(changes, c)
			emails = append(emails, tokens[i+3])
			i += 4
		}
	}
	return changes, emails
}

// whoChanged names the chat of every change Anorak made for one the reader can see, and the author of the others.
func whoChanged(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, changes []*api.ProjectChange, emails []string) error {
	commits := make([]string, len(changes))
	for i, c := range changes {
		commits[i] = c.Commit
	}
	ops, err := anorak_model.DoneProjectOpsOf(ctx, repo.ID, commits)
	if err != nil {
		return err
	}
	opOf := make(map[string]*anorak_model.ProjectOp, len(ops))
	taskIDs := make([]int64, 0, len(ops))
	for _, op := range ops {
		opOf[op.Commit] = op
		taskIDs = append(taskIDs, op.TaskID)
	}
	tasks, err := anorak_model.GetAgentTasksByIDs(ctx, repo.ID, taskIDs)
	if err != nil {
		return err
	}
	users, err := user_model.GetUsersByEmails(ctx, emails)
	if err != nil {
		return err
	}
	for i, c := range changes {
		if op := opOf[c.Commit]; op != nil {
			if task := tasks[op.TaskID]; task != nil && !NodeTaskHidden(perm, task) {
				how := "saved"
				if op.Kind == anorak_model.ProjectOpAdd {
					how = "added"
				}
				c.Chat = &api.ProjectChangeChat{Index: task.Index, Title: task.Title, How: how, URL: taskPath(repo, task.Index)}
				c.Author, c.Message = nil, ""
				continue
			}
		}
		if u := users.GetByEmail(emails[i]); u != nil {
			c.Author = &api.ProjectChangeAuthor{Name: u.GetDisplayName(), Login: u.Name, Avatar: u.AvatarLink(ctx), URL: u.HomeLink()}
		}
	}
	return nil
}
