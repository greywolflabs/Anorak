// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/url"
	"slices"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakTaskBranch checks that approving a plan, a build message on a task without one, or a create in build mode
// creates the task branch through the hooks, so branch lists see it, and that the create-only push never moves a branch
// that exists.
func TestAnorakTaskBranch(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(true))()
		disabled := unit_model.DisabledRepoUnitsGet()
		defer unit_model.DisabledRepoUnitsSet(disabled)
		unit_model.DisabledRepoUnitsSet(slices.DeleteFunc(slices.Clone(disabled), func(t unit_model.Type) bool { return t == unit_model.TypeAgents }))
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // user2/repo1
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: repo.ID, Type: unit_model.TypeAgents}))
		conn := connectAnorakEngine(t, repo.ID, 2)
		repo = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, user2)
		require.NoError(t, err)

		created, err := anorak_service.RunAgentCommand(ctx, user2, perm, repo, 0, anorak_service.AgentCommand{Op: anorak_service.OpCreate, IdempotencyKey: "c", Title: "Add dark mode", BaseBranch: "master", Engine: "claude"})
		require.NoError(t, err)
		attempt, gen, _, err := anorak_service.GrantLease(ctx, repo, created.Index, conn.RunnerID, conn.ID)
		require.NoError(t, err)
		task, _, err := anorak_model.GetAgentTask(ctx, repo.ID, created.Index)
		require.NoError(t, err)
		revision := uuid.Must(uuid.NewV7()).String()
		event := func(kind agent.Kind, data any) anorak_service.RunnerEvent {
			b, _ := json.Marshal(data)
			return anorak_service.RunnerEvent{ID: uuid.Must(uuid.NewV7()).String(), Kind: kind, Turn: task.TurnID, Data: b}
		}
		_, err = anorak_service.IngestRunnerBatch(ctx, repo, created.Index, conn.RunnerID, attempt, gen, []anorak_service.RunnerEvent{
			event(agent.KindPlanRevised, agent.PlanRevised{RevisionID: revision, Number: 1, Text: "plan"}),
			event(agent.KindTurnCompleted, agent.TurnCompleted{PlanRevision: revision}),
		})
		require.NoError(t, err)
		_, err = anorak_service.RunAgentCommand(ctx, user2, perm, repo, created.Index, anorak_service.AgentCommand{Op: anorak_service.OpApprovePlan, IdempotencyKey: "a", RevisionID: revision})
		require.NoError(t, err)

		task, _, err = anorak_model.GetAgentTask(ctx, repo.ID, created.Index)
		require.NoError(t, err)
		branch, err := git_model.GetBranchExisting(ctx, repo.ID, task.Branch)
		require.NoError(t, err, "the branch list sees the task branch")
		assert.Equal(t, task.BranchSHA, branch.CommitID)

		// a create-only push to a branch that exists is refused and moves nothing
		err = git.PushManaged(ctx, repo, repo, git.PushOptions{
			Branch:         "985f0301dba5e7b34be866819cd15ad3d8f508ee:" + git.BranchPrefix + task.Branch,
			ForceWithLease: git.BranchPrefix + task.Branch + ":",
			Env:            repo_module.PushingEnvironment(user2, repo),
		})
		assert.Error(t, err)
		gitRepo, err := git.OpenRepository(ctx, repo)
		require.NoError(t, err)
		defer gitRepo.Close()
		head, err := gitRepo.GetBranchCommitID(ctx, task.Branch)
		require.NoError(t, err)
		assert.Equal(t, task.BranchSHA, head)

		second, err := anorak_service.RunAgentCommand(ctx, user2, perm, repo, 0, anorak_service.AgentCommand{Op: anorak_service.OpCreate, IdempotencyKey: "c2", Title: "Add a theme", BaseBranch: "master", Engine: "claude"})
		require.NoError(t, err)
		attempt, gen, _, err = anorak_service.GrantLease(ctx, repo, second.Index, conn.RunnerID, conn.ID)
		require.NoError(t, err)
		task, _, err = anorak_model.GetAgentTask(ctx, repo.ID, second.Index)
		require.NoError(t, err)
		_, err = anorak_service.IngestRunnerBatch(ctx, repo, second.Index, conn.RunnerID, attempt, gen, []anorak_service.RunnerEvent{event(agent.KindTurnCompleted, agent.TurnCompleted{})})
		require.NoError(t, err)
		task, _, err = anorak_model.GetAgentTask(ctx, repo.ID, second.Index)
		require.NoError(t, err)
		_, err = anorak_service.RunAgentCommand(ctx, user2, perm, repo, second.Index, anorak_service.AgentCommand{Op: anorak_service.OpMessage, IdempotencyKey: "m", Text: "build it", Mode: agent.PhaseBuild, AfterSeq: task.HeadSeq})
		require.NoError(t, err)
		task, _, err = anorak_model.GetAgentTask(ctx, repo.ID, second.Index)
		require.NoError(t, err)
		branch, err = git_model.GetBranchExisting(ctx, repo.ID, task.Branch)
		require.NoError(t, err, "a build message without a plan creates the branch too")
		assert.Equal(t, task.BranchSHA, branch.CommitID)

		third, err := anorak_service.RunAgentCommand(ctx, user2, perm, repo, 0, anorak_service.AgentCommand{Op: anorak_service.OpCreate, IdempotencyKey: "c3", Title: "Add fonts", BaseBranch: "master", Engine: "claude", Text: "build it", Mode: agent.PhaseBuild})
		require.NoError(t, err)
		task, _, err = anorak_model.GetAgentTask(ctx, repo.ID, third.Index)
		require.NoError(t, err)
		branch, err = git_model.GetBranchExisting(ctx, repo.ID, task.Branch)
		require.NoError(t, err, "so does a create in build mode")
		assert.Equal(t, task.BranchSHA, branch.CommitID)
	})
}
