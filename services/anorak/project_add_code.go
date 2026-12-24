// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"net/http"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/modules/anorak/agent"
	repo_service "gitea.dev/services/repository"

	"xorm.io/builder"
)

// Add code to this project: the project becomes a code repository (docs/anorak/agents.md, "After Add code to this
// project").

// SameFilesNoWork is what a same-files chat answers a Work turn once its repository has code pages.
const SameFilesNoWork = "This chat saved straight into the project. The project has code pages now, so new work goes on a branch: start a new task."

var errAddCodeWorking = agentErr(http.StatusConflict, "turn_running", "A Same files chat is working. Try again when its turn ends.")

// ProjectCodeState is what Add code would meet now, for the project's Settings.
type ProjectCodeState struct {
	Working   bool                      // a same-files chat has a Work turn queued or running, so Add code is refused
	SameFiles int                       // the open same-files chats, which take no more Work turns afterwards
	Unsaved   []*anorak_model.AgentTask // those whose last Work turn ended without saving its work
}

// ProjectCodeStateOf reads what Add code would meet in the project now.
func ProjectCodeStateOf(ctx context.Context, repo *repo_model.Repository) (*ProjectCodeState, error) {
	var tasks []*anorak_model.AgentTask
	if err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repo.ID, "workspace_mode": agent.WorkspaceSameFiles}.
		And(builder.Neq{"status": agent.StatusDone})).OrderBy("`index`").Find(&tasks); err != nil {
		return nil, err
	}
	s := &ProjectCodeState{SameFiles: len(tasks)}
	for _, t := range tasks {
		s.Working = s.Working || t.Status.IsActive() && t.TurnSaves || t.Queued != nil && t.Queued.Mode == agent.PhaseBuild
		if t.Unsaved != nil {
			s.Unsaved = append(s.Unsaved, t)
		}
	}
	return s, nil
}

// AddCode makes the project a code repository, which its admins may do: the parts a new repository has come on, its
// mark and everyone's remembered pick go, and the name it was given becomes its description when that is empty.
// Nothing is copied: files, chats, Drive and Memory are the repository's already.
func AddCode(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository) error {
	if !perm.IsAdmin() {
		return agentErr(http.StatusForbidden, "forbidden", "only the project's admins can add code to it")
	}
	release, err := anorak_model.LockAgentRepoForFence(ctx, repo.ID) // no task write, save or Add runs meanwhile
	if err != nil {
		return err
	}
	err = addCodeLocked(ctx, repo)
	release()
	if err != nil {
		return err
	}
	tellAddedCode(ctx, repo)
	return nil
}

func addCodeLocked(ctx context.Context, repo *repo_model.Repository) error {
	project, err := anorak_model.ProjectOf(ctx, repo.ID)
	if err != nil {
		return err
	} else if project == nil {
		return agentErr(http.StatusNotFound, "not_a_project", "the repository is not a project")
	}
	if state, err := ProjectCodeStateOf(ctx, repo); err != nil {
		return err
	} else if state.Working {
		return errAddCodeWorking
	}
	if err := repo.LoadUnits(ctx); err != nil {
		return err
	}
	var add []unit.Type
	for _, t := range append([]unit.Type{unit.TypeIssues, unit.TypePullRequests, unit.TypeActions}, unit.DefaultRepoUnits...) {
		if !t.UnitGlobalDisabled() && !slices.Contains(add, t) && !slices.ContainsFunc(repo.Units, func(u *repo_model.RepoUnit) bool { return u.Type == t }) {
			add = append(add, t)
		}
	}
	err = db.WithTx(ctx, func(ctx context.Context) error {
		if err := repo_service.UpdateRepositoryUnits(ctx, repo, repo_service.NewRepoUnits(repo.ID, add), nil); err != nil {
			return err
		}
		if err := anorak_model.UnmarkProject(ctx, repo.ID); err != nil {
			return err
		}
		if repo.Description != "" {
			return nil
		}
		repo.Description = project.Name
		return repo_model.UpdateRepositoryColsNoAutoTime(ctx, repo, "description")
	})
	repo.Units = nil // read again by whoever answers with the repository
	return err
}

// tellAddedCode tells the pages that showed a project: every chat's page reads its state and git again, and the Home
// of everyone who may list the repository reads its list.
func tellAddedCode(ctx context.Context, repo *repo_model.Repository) {
	var indexes []int64
	if err := db.GetEngine(ctx).Table(new(anorak_model.AgentTask)).Where(builder.Eq{"repo_id": repo.ID}).Cols("`index`").Find(&indexes); err != nil {
		logAgentError("add code", repo, 0, err)
	}
	publishStateHint(repo.ID, indexes...)
	publishGitHints(repo.ID, indexes...)
	users := []int64{repo.OwnerID}
	var access []int64
	if err := db.GetEngine(ctx).Table("access").Where(builder.Eq{"repo_id": repo.ID}).Cols("user_id").Find(&access); err != nil {
		logAgentError("add code", repo, 0, err)
	}
	publishAgentTasks(append(users, access...)...)
}
