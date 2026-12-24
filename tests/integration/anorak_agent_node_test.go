// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/runnertest"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakNodeTurn runs a pipeline's agent node as a task on a host: its lease carries the node and the run's commit,
// no read token and no other tasks, its engine gets only the node's tools, its token has no API access, and its
// outputs land on its turn; starting it again with the same key answers the same task.
func TestAnorakNodeTurn(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		defer test.MockVariableValue(&runner.PollEvery, 50*time.Millisecond)()
		defer test.MockVariableValue(&runner.RenewEvery, 200*time.Millisecond)()
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		const commit = "65f1bf27bc3bf70f64657658635e66094edbcb4d" // user2/repo1's master

		var lease *agent.Lease
		var tools []string
		var apiStatus int
		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
			lease = s.Turn.Lease
			for _, tool := range s.Turn.Tools {
				tools = append(tools, tool.Name)
			}
			apiStatus = MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1").AddTokenAuth(anorak_model.AgentPushToken(lease.Attempt)), NoExpectedStatus).Code
			for _, tool := range s.Turn.Tools {
				if tool.Name == "submit_outputs" {
					_, _ = tool.Call(t.Context(), json.Value(`{"verdict":"pass"}`))
				}
			}
			s.Event(agent.KindTurnCompleted, agent.TurnCompleted{Title: "renamed", Headline: "done"})
		}}
		_, regToken, err := anorak_service.CreateRunnerRegistrationToken(ctx, anorak_model.HostScope{Level: anorak_model.HostLevelInstance})
		require.NoError(t, err)
		people := mappingSandbox{{ID: user2.ID, OSUser: "anorak-user2", UID: 1002}}
		cfg, err := runner.RegisterRunner(ctx, u.String(), regToken, "laptop", 1, []runner.Engine{engine}, people)
		require.NoError(t, err)
		cfg.SpoolDir = filepath.Join(t.TempDir(), "spool")
		require.NoError(t, anorak_service.SetRepoAgentHost(ctx, repo, cfg.ID))
		require.NoError(t, db.Insert(ctx, &anorak_model.AgentConnection{OwnerID: user2.ID, RunnerID: cfg.ID, Engine: "claude", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
		runCtx, stopRunner := context.WithCancel(ctx)
		stopped := make(chan error, 1)
		go func() {
			stopped <- runner.New(cfg, []runner.Engine{engine}, &syncBuffer{}).WithSandbox(people).Run(runCtx)
		}()
		defer func() {
			stopRunner()
			require.NoError(t, <-stopped)
		}()

		start := anorak_service.NodeStart{
			Turn:   agent.NodeTurn{Tools: []string{"read_pipeline"}, Outputs: []agent.NodeOutput{{Name: "verdict", Type: agent.OutputText}}, MaxTurns: 5, Commit: commit},
			Origin: agent.NodeOrigin{RunID: 7, JobID: 9},
		}
		started, err := anorak_service.StartNodeTask(ctx, user2, repo, "Review", "Review the change", agent.AIModel{Engine: "claude"}, start, "node:9")
		require.NoError(t, err)
		var turn *anorak_model.AgentTurn
		require.Eventually(t, func() bool {
			task, _, err := anorak_model.GetAgentTask(ctx, repo.ID, started.Index)
			require.NoError(t, err)
			turn, _, err = anorak_model.GetAgentTurn(ctx, task.TurnID)
			require.NoError(t, err)
			return task.Status == agent.StatusIdle && turn.Outputs != nil
		}, 10*time.Second, 20*time.Millisecond)

		assert.Equal(t, map[string]json.Value{"verdict": json.Value(`"pass"`)}, turn.Outputs)
		assert.Equal(t, agent.PhaseNode, turn.Mode)
		require.NotNil(t, lease.Node)
		assert.Equal(t, start.Turn, *lease.Node)
		assert.Equal(t, commit, lease.BaseSHA)
		assert.Empty(t, lease.ReadToken)
		assert.Nil(t, lease.Tasks)
		assert.Equal(t, []string{"read_file", "list_files", "search_files", "read_pipeline", "submit_outputs"}, tools)
		assert.Equal(t, http.StatusForbidden, apiStatus, "a node turn's token has no API access")
		require.NoError(t, anorak_service.CheckNodeActor(ctx, user2, repo, agent.AIModel{Engine: "claude"}), "the node's person may run its engine there")
		assert.ErrorContains(t, anorak_service.CheckNodeActor(ctx, user2, repo, agent.AIModel{Engine: "codex"}), "Connect your agents: user2 isn't signed in to codex")
		assert.ErrorContains(t, anorak_service.CheckNodeActor(ctx, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}), repo, agent.AIModel{Engine: "claude"}), "user4 can't run agents in user2/repo1")

		task, _, err := anorak_model.GetAgentTask(ctx, repo.ID, started.Index)
		require.NoError(t, err)
		assert.Equal(t, "Review", task.Title, "a node turn renames nothing")
		events, _, err := anorak_service.ListAgentEvents(ctx, repo, started.Index, 0, 0)
		require.NoError(t, err)
		var created agent.TaskCreated
		require.NoError(t, json.Unmarshal(events[0].Data, &created))
		assert.Equal(t, &start.Origin, created.Origin)
		assert.False(t, created.AllowAll)
		assert.True(t, slices.ContainsFunc(events, func(e agent.Envelope) bool { return e.Kind == agent.KindNodeCompleted }))

		// only the pipeline run drives it: a person's command, a REST command and, while its node runs, a delete are refused
		actionsTask := &actions_model.ActionTask{Status: actions_model.StatusRunning, RepoID: repo.ID, TokenHash: "node-turn-test"}
		require.NoError(t, db.Insert(ctx, actionsTask))
		require.NoError(t, db.Insert(ctx, &anorak_model.NodeTask{ActionsTaskID: actionsTask.ID, RepoID: repo.ID, ActorID: user2.ID, AgentTaskIndex: started.Index}))
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, user2)
		require.NoError(t, err)
		_, err = anorak_service.RunAgentCommand(ctx, user2, perm, repo, started.Index, anorak_service.AgentCommand{Op: anorak_service.OpStop, IdempotencyKey: "person-stop"})
		require.ErrorContains(t, err, "pipeline run #7")
		token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)
		taskURL := fmt.Sprintf("/api/v1/repos/user2/repo1/agents/tasks/%d", started.Index)
		MakeRequest(t, NewRequest(t, "POST", taskURL+"/stop").AddTokenAuth(token).SetHeader("Idempotency-Key", "rest-stop"), http.StatusConflict)
		MakeRequest(t, NewRequest(t, "DELETE", taskURL).AddTokenAuth(token), http.StatusConflict)
		_, err = anorak_service.RunAgentCommand(ctx, user2, perm, repo, started.Index, anorak_service.AgentCommand{Op: anorak_service.OpStop, IdempotencyKey: "pipeline-stop", Pipeline: true})
		require.NoError(t, err, "the run's own stop")

		// a node task shows only to those who read the repo's Actions, as its run does
		sess := loginUser(t, "user2")
		pageURL := fmt.Sprintf("/user2/repo1/agents/%d", started.Index)
		listed := func() bool {
			var list []*api.AgentTask
			DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/agents/tasks").AddTokenAuth(token), http.StatusOK), &list)
			return slices.ContainsFunc(list, func(task *api.AgentTask) bool { return task.Index == started.Index })
		}
		page := func() string { return sess.MakeRequest(t, NewRequest(t, "GET", pageURL), http.StatusOK).Body.String() }
		assert.Contains(t, page(), "a pipeline run that no longer exists")
		nodeRun := &actions_model.ActionRun{Title: "pipeline", RepoID: repo.ID, OwnerID: repo.OwnerID, WorkflowID: "pipelines/review.yaml", Index: 42, TriggerUserID: user2.ID, Ref: "refs/heads/master", CommitSHA: commit, Event: "push", Status: actions_model.StatusRunning}
		require.NoError(t, db.Insert(ctx, nodeRun))
		unrecorded, err := anorak_service.NodeTaskEnded(ctx, &anorak_model.AgentTask{RepoID: repo.ID, Index: 999, NodeRunID: nodeRun.ID})
		require.NoError(t, err)
		assert.False(t, unrecorded, "a task no reservation names yet waits for its run")
		_, err = db.GetEngine(ctx).Table("anorak_agent_task").Where("repo_id = ? AND `index` = ?", repo.ID, started.Index).Update(map[string]any{"node_run_id": nodeRun.ID})
		require.NoError(t, err)
		assert.Contains(t, page(), fmt.Sprintf("/user2/repo1/actions/runs/%d", nodeRun.ID))
		assert.Contains(t, page(), "pipeline run #42", "the run's number, as Actions shows it")
		list := sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/all"), http.StatusOK).Body.String()
		assert.Contains(t, list, `href="`+pageURL+`"`, "listed with the repo's other tasks")
		assert.Contains(t, list, ">pipeline</span>")
		assert.NotContains(t, list, fmt.Sprintf(`/agents/%d/title`, started.Index), "no rename offer")
		var state struct {
			May  map[string]bool `json:"may"`
			Node struct {
				Ended bool `json:"ended"`
			} `json:"node"`
		}
		DecodeJSON(t, sess.MakeRequest(t, NewRequest(t, "GET", pageURL+"/state"), http.StatusOK), &state)
		for _, may := range []string{"drive", "rename", "take_over", "manage", "comment", "delete", "terminal", "terminal_theirs"} {
			assert.False(t, state.May[may], "a node task offers its driver no %s", may)
		}
		assert.False(t, state.Node.Ended)
		assert.True(t, listed())
		require.NoError(t, repo_service.UpdateRepositoryUnits(ctx, repo, nil, []unit_model.Type{unit_model.TypeActions}))
		sess.MakeRequest(t, NewRequest(t, "GET", pageURL), http.StatusNotFound)
		sess.MakeRequest(t, NewRequest(t, "GET", pageURL+"/state"), http.StatusNotFound)
		sess.MakeRequest(t, NewRequest(t, "GET", pageURL+"/events"), http.StatusNotFound)
		MakeRequest(t, NewRequest(t, "GET", taskURL).AddTokenAuth(token), http.StatusNotFound)
		MakeRequest(t, NewRequest(t, "GET", taskURL+"/events").AddTokenAuth(token), http.StatusNotFound)
		assert.False(t, listed())
		require.NoError(t, repo_service.UpdateRepositoryUnits(ctx, repo, []repo_model.RepoUnit{{RepoID: repo.ID, Type: unit_model.TypeActions, Config: &repo_model.ActionsConfig{}}}, nil))
		MakeRequest(t, NewRequest(t, "GET", taskURL).AddTokenAuth(token), http.StatusOK)

		again, err := anorak_service.StartNodeTask(ctx, user2, repo, "Review", "Review the change", agent.AIModel{Engine: "claude"}, start, "node:9")
		require.NoError(t, err)
		assert.Equal(t, started.Index, again.Index, "the same key answers the same task")
		assert.Len(t, engine.Sessions(), 1)

		// once Actions saved its node's result, its driver may delete it
		actionsTask.Status = actions_model.StatusSuccess
		_, err = db.GetEngine(ctx).ID(actionsTask.ID).Cols("status").Update(actionsTask)
		require.NoError(t, err)
		DecodeJSON(t, sess.MakeRequest(t, NewRequest(t, "GET", pageURL+"/state"), http.StatusOK), &state)
		assert.True(t, state.Node.Ended)
		assert.True(t, state.May["delete"])
		MakeRequest(t, NewRequest(t, "DELETE", taskURL).AddTokenAuth(token), http.StatusNoContent)
	})
}
