// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	api "gitea.dev/modules/structs"
)

// Same files: a project's chat that works on the project's own files and is saved when a Work turn completes
// (docs/anorak/agents.md, "Where a chat works").

// HostTooOldForSameFiles is what a person reads when their agent host can't run a same-files chat.
const HostTooOldForSameFiles = "This agent host is too old for Same files. Update it, or start the chat on its own branch."

var (
	errSameFilesReviews = agentErr(http.StatusUnprocessableEntity, "invalid", "a same-files chat has no reviewers: its work is in the project when a turn ends")
	errSameFilesNoPush  = agentErr(http.StatusForbidden, "push_refused", "this chat's work is saved to the project when its turn ends: don't push")
)

// sameFilesRefusal is why the doer can't start a same-files chat as cmd asks, nil when they can.
func sameFilesRefusal(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, cmd AgentCommand) error {
	project, err := anorak_model.IsProject(ctx, repo.ID)
	switch {
	case err != nil:
		return err
	case !project:
		return agentErr(http.StatusConflict, "not_a_project", "only a project's chats work on the same files")
	case cmd.Node != nil || cmd.Autopilot:
		return agentErr(http.StatusUnprocessableEntity, "invalid", "only a person's chat works on the same files")
	case cmd.BaseBranch != repo.DefaultBranch:
		return agentErr(http.StatusUnprocessableEntity, "invalid", "a same-files chat works on the project's main branch, %s", repo.DefaultBranch)
	case len(cmd.Repos) > 0:
		return agentErr(http.StatusUnprocessableEntity, "invalid", "a same-files chat changes only its project")
	case cmd.Reviewers != nil && len(*cmd.Reviewers) > 0 || cmd.Reviews != nil && *cmd.Reviews:
		return errSameFilesReviews
	}
	host, err := hostFor(ctx, repo, doer.ID)
	if err != nil {
		return err
	}
	if host != nil && !hostRunsSameFiles(host) { // no host at all waits for one, as any task does
		return agentErr(http.StatusConflict, "host_too_old", "%s", HostTooOldForSameFiles)
	}
	return nil
}

// sameFilesWorkRefusal refuses a Work turn of a same-files chat whose repository has code pages now (Add code); its
// Plan turns save nothing and go on.
func sameFilesWorkRefusal(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, mode agent.Phase) error {
	if task.WorkspaceMode != agent.WorkspaceSameFiles || mode != agent.PhaseBuild {
		return nil
	}
	if project, err := anorak_model.IsProject(ctx, repo.ID); err != nil || project {
		return err
	}
	return agentErr(http.StatusConflict, "not_a_project", "%s", SameFilesNoWork)
}

func hostRunsSameFiles(host *anorak_model.AgentRunner) bool {
	return slices.Contains(host.Capabilities.Extensions, agent.ExtensionSameFiles)
}

// maxListedSaves bounds the saves a chat's git answer lists.
const maxListedSaves = 30

// sameFilesGit is a same-files chat's git answer: no branch, no pull request and no Add, the project as saved in Files,
// and what the chat saved.
func sameFilesGit(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, out *api.AgentTaskGit) (*api.AgentTaskGit, error) {
	out.Blocker = "same_files"
	var err error
	if out.Files, err = startFiles(ctx, repo, task); err != nil && !errors.Is(err, errNoFiles) {
		log.Error("AgentTaskGit: project of same-files task %d in repo %d: %v", task.Index, repo.ID, err)
	}
	projectLinks(repo, task, out)
	ops, err := anorak_model.TaskSaves(ctx, task.ID, maxListedSaves)
	if err != nil {
		return nil, err
	}
	out.SameFiles = &api.AgentGitSameFiles{Saves: make([]*api.AgentTaskSaved, 0, len(ops)), HistoryURL: ProjectStateLink(repo, "history", &ProjectState{})}
	builds, err := buildTurnNumbers(ctx, task)
	if err != nil {
		return nil, err
	}
	for _, op := range ops {
		var d projectSaveData
		if err := json.Unmarshal([]byte(op.Data), &d); err != nil {
			return nil, err
		}
		f := d.Saved.Files
		out.SameFiles.Saves = append(out.SameFiles.Saves, &api.AgentTaskSaved{
			Commit: op.Commit, Parent: op.Parent, Time: time.UnixMilli(op.UpdatedAt), Skipped: d.Saved.Skipped, Build: builds[d.Saved.Turn],
			Files: api.AgentProjectFiles{Added: f.Added, Changed: f.Changed, Deleted: f.Deleted},
		})
	}
	if u := task.Unsaved; u != nil {
		out.SameFiles.Unsaved = &api.AgentTaskUnsaved{Reason: u.Reason, Paths: u.Paths, Message: u.Message, Time: u.Time}
	}
	return out, nil
}

// buildTurnNumbers numbers the task's Work turns from 1, by turn ID, as its commits' build turns are counted.
func buildTurnNumbers(ctx context.Context, task *anorak_model.AgentTask) (map[string]int, error) {
	turns := make([]*anorak_model.AgentTurn, 0, 8)
	if err := db.GetEngine(ctx).Where("task_id = ? AND mode = ?", task.ID, agent.PhaseBuild).OrderBy("seq").Cols("turn_id").Find(&turns); err != nil {
		return nil, err
	}
	out := make(map[string]int, len(turns))
	for i, t := range turns {
		out[t.TurnID] = i + 1
	}
	return out, nil
}
