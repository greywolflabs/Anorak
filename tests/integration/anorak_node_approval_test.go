// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	runnerv1 "gitea.dev/actionslib/runner/v1"
	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	org_model "gitea.dev/models/organization"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/optional"
	api_structs "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	actions_service "gitea.dev/services/actions"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/builtin"
	"gitea.dev/services/mailer"
	sender_service "gitea.dev/services/mailer/sender"
	repo_service "gitea.dev/services/repository"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// approvalPipeline is the mockup's approve node before a deploy, plus a report that always runs and reads its outputs.
func approvalPipeline(with string) string {
	return "on: workflow_call\njobs:\n  approve:\n    runs-on: anorak\n    steps:\n      - uses: anorak/approval@v1\n        with:\n" + with +
		"          message: Deploy ${{ github.sha }} to production?\n" +
		"  deploy:\n    needs: approve\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo deploy\n" +
		"  report:\n    needs: approve\n    if: always()\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo report\n"
}

// TestAnorakNodeApproval runs approval nodes through the built-in runner, deciding them on the run page's card.
func TestAnorakNodeApproval(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		defer test.MockVariableValue(&builtin.PollInterval, 50*time.Millisecond)()
		defer test.MockVariableValue(&builtin.ReconcileInterval, 200*time.Millisecond)()
		defer test.MockVariableValue(&anorak_service.NodePollInterval, 100*time.Millisecond)()
		defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(true))() // Home, where approvers are told
		var mailMu sync.Mutex
		var mails []*sender_service.Message
		defer test.MockVariableValue(&mailer.SendQueued, func(msg *sender_service.Message) error {
			mailMu.Lock()
			defer mailMu.Unlock()
			mails = append(mails, msg)
			return nil
		})()
		// mailedAbout is the approval's mails, once its node has mailed them
		mailedAbout := func(a *anorak_model.NodeApproval, n int) []*sender_service.Message {
			var got []*sender_service.Message
			require.Eventually(t, func() bool {
				mailMu.Lock()
				defer mailMu.Unlock()
				got = nil
				for _, m := range mails {
					if strings.Contains(m.Headers["Message-ID"][0], fmt.Sprintf("/approval/%d@", a.ID)) {
						got = append(got, m)
					}
				}
				return len(got) >= n
			}, 20*time.Second, 50*time.Millisecond, "the approvers are mailed")
			return got
		}

		files := map[string]string{
			"pipelines/deploy.yaml":  approvalPipeline("          approvers: user2\n          timeout: 24h\n"),
			"pipelines/fail.yaml":    approvalPipeline("          approvers: user2\n          timeout: 1s\n"),
			"pipelines/skip.yaml":    approvalPipeline("          approvers: user2\n          timeout: 1s\n          then: skip\n"),
			"pipelines/two.yaml":     approvalPipeline("          approvers: user2, user5\n"),
			"pipelines/others.yaml":  approvalPipeline("          approvers: user2, user5\n          starter-may-approve: false\n"),
			"pipelines/team.yaml":    approvalPipeline("          approvers: org3/owners\n"),
			"pipelines/nobody.yaml":  approvalPipeline("          approvers: nosuchuser\n"),
			"pipelines/restart.yaml": approvalPipeline("          approvers: user2\n"),
			"pipelines/cancel.yaml":  "on: workflow_call\njobs:\n  approve:\n    runs-on: anorak\n    steps:\n      - uses: anorak/approval@v1\n        with:\n          approvers: user2\n",
		}
		rig := newBuiltinRig(t, "approval", files)
		user2, user4, user5 := rig.user, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}), unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
		sessions := map[string]*TestSession{"user2": loginUser(t, "user2"), "user4": loginUser(t, "user4"), "user5": loginUser(t, "user5")}

		approvalOf := func(run *actions_model.ActionRun) *anorak_model.NodeApproval {
			task := builtinTaskOf(t, run, "approve")
			var a *anorak_model.NodeApproval
			require.Eventually(t, func() bool {
				var err error
				a, err = anorak_model.GetNodeApproval(ctx, task.ID)
				require.NoError(t, err)
				return a != nil
			}, 20*time.Second, 50*time.Millisecond, "the approval node reserves its approval")
			return a
		}
		link := func(a *anorak_model.NodeApproval) string {
			return fmt.Sprintf("/%s/%s/actions/runs/%d/jobs/%d/approval", rig.codeRepo.OwnerName, rig.codeRepo.Name, a.RunID, a.JobID)
		}
		decide := func(who string, a *anorak_model.NodeApproval, decision, comment string, status int) string {
			req := NewRequestWithValues(t, "POST", link(a), map[string]string{"decision": decision, "comment": comment})
			resp := sessions[who].MakeRequest(t, req, status)
			return resp.Body.String()
		}
		// onHome reports whether who's Home lists the approval, linking to its job's page with the message
		onHome := func(who string, a *anorak_model.NodeApproval) bool {
			body := sessions[who].MakeRequest(t, NewRequest(t, "GET", "/user/agents/home"), http.StatusOK).Body.String()
			page := fmt.Sprintf(`href="/%s/%s/actions/runs/%d/jobs/%d"`, rig.codeRepo.OwnerName, rig.codeRepo.Name, a.RunID, a.JobID)
			listed := strings.Contains(body, page)
			assert.Equal(t, listed, strings.Contains(body, a.Message), "the message shows only with its item")
			return listed
		}
		status := func(a *anorak_model.NodeApproval) anorak_model.ApprovalStatus {
			return unittest.AssertExistsAndLoadBean(t, &anorak_model.NodeApproval{ID: a.ID}).Status
		}
		// finish runs the jobs the mock runner gets, by job ID, and returns what each was handed
		finish := func(n int) map[string]*runnerv1.Task {
			got := map[string]*runnerv1.Task{}
			for range n {
				task := rig.runner.fetchTask(t, builtinWaitTimeout)
				_, job, _ := getTaskAndJobAndRunByTaskID(t, task.Id)
				got[job.JobID] = task
				rig.runner.execTask(t, task, &mockTaskOutcome{result: runnerv1.Result_RESULT_SUCCESS})
			}
			return got
		}

		t.Run("ApproveRunsDeploy", func(t *testing.T) {
			run := rig.start(t, "pipelines/deploy.yaml", files["pipelines/deploy.yaml"], true)
			a := approvalOf(run)
			assert.Equal(t, anorak_model.ApprovalWaiting, a.Status)
			assert.Equal(t, "Deploy "+rig.codeSHA+" to production?", a.Message)
			mail := mailedAbout(a, 1)
			require.Len(t, mail, 1)
			assert.Equal(t, user2.Email, mail[0].To)
			assert.Contains(t, mail[0].Body, fmt.Sprintf("%s/actions/runs/%d/jobs/%d", rig.codeRepo.HTMLURL(ctx), run.ID, a.JobID))

			nodes, err := anorak_service.RunNodeStatuses(ctx, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: run.ID}))
			require.NoError(t, err)
			assert.Equal(t, "wait", nodes["approve"].Status, "the trace shows the waiting node amber")

			view := fmt.Sprintf("/%s/%s/actions/runs/%d/jobs/%d", rig.codeRepo.OwnerName, rig.codeRepo.Name, run.ID, a.JobID)
			resp := sessions["user2"].MakeRequest(t, NewRequestWithJSON(t, "POST", view, map[string]any{"logCursors": []any{}}), http.StatusOK)
			card := DecodeJSON(t, resp, &struct {
				State struct {
					CurrentJob struct {
						Approval struct {
							Status    string   `json:"status"`
							Approvers []string `json:"approvers"`
							CanDecide bool     `json:"canDecide"`
						} `json:"approval"`
					} `json:"currentJob"`
				} `json:"state"`
			}{}).State.CurrentJob.Approval
			assert.Equal(t, "waiting", card.Status)
			assert.Equal(t, []string{"user2"}, card.Approvers)
			assert.True(t, card.CanDecide)

			sessions["user4"].MakeRequest(t, NewRequestWithValues(t, "POST", link(a), map[string]string{"decision": "approve"}), http.StatusNotFound) // reads, can't write
			token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)
			tokened := MakeRequest(t, NewRequestWithValues(t, "POST", link(a), map[string]string{"decision": "approve"}).AddTokenAuth(token), NoExpectedStatus)
			assert.NotEqual(t, http.StatusOK, tokened.Code, "a token isn't a person")
			assert.Equal(t, anorak_model.ApprovalWaiting, status(a))

			decide("user2", a, "approve", "ship it", http.StatusOK)
			got := finish(2)
			outputs := got["report"].Needs["approve"].GetOutputs()
			assert.Equal(t, "approved", outputs["decision"])
			assert.Equal(t, "user2", outputs["approved_by"])
			assert.Equal(t, "ship it", outputs["comment"])
			assert.Contains(t, got, "deploy")
			waitRun(t, run, actions_model.StatusSuccess)
			assert.Contains(t, decide("user2", a, "approve", "", http.StatusBadRequest), "user2 approved this already")
		})

		t.Run("API", func(t *testing.T) {
			api := func(a *anorak_model.NodeApproval) string {
				return fmt.Sprintf("/api/v1/repos/%s/%s/actions/runs/%d/jobs/%d/approval", rig.codeRepo.OwnerName, rig.codeRepo.Name, a.RunID, a.JobID)
			}
			token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)
			run := rig.start(t, "pipelines/deploy.yaml", files["pipelines/deploy.yaml"], true)
			a := approvalOf(run)
			read := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", api(a)).AddTokenAuth(token), http.StatusOK), &api_structs.ActionApproval{})
			assert.Equal(t, []any{a.ID, "approve", "waiting", true, []string{"user2"}}, []any{read.ID, read.Node, read.Status, read.CanDecide, read.Approvers})
			MakeRequest(t, NewRequestWithJSON(t, "POST", api(a), map[string]any{"decision": "maybe"}).AddTokenAuth(token), http.StatusUnprocessableEntity)
			MakeRequest(t, NewRequestWithJSON(t, "POST", api(a), map[string]any{"decision": "approve", "approval_id": a.ID + 1000}).AddTokenAuth(token), http.StatusConflict)
			require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, rig.codeRepo, user4, perm.AccessModeWrite))
			other := getUserToken(t, "user4", auth_model.AccessTokenScopeWriteRepository)
			MakeRequest(t, NewRequestWithJSON(t, "POST", api(a), map[string]any{"decision": "approve"}).AddTokenAuth(other), http.StatusForbidden) // not an approver
			require.NoError(t, repo_service.DeleteCollaboration(ctx, rig.codeRepo, user4))

			// an agent of user2: Ask me by default, never its own task's run, and with Do it like the person
			enableAnorakAgents(t, rig.codeRepo.ID)
			conn := connectAnorakEngine(t, rig.codeRepo.ID, user2.ID)
			repoPerm, err := access_model.GetDoerRepoPermission(ctx, rig.codeRepo, user2)
			require.NoError(t, err)
			created, err := anorak_service.RunAgentCommand(ctx, user2, repoPerm, rig.codeRepo, 0, anorak_service.AgentCommand{
				Op: anorak_service.OpCreate, Title: "Approvals", BaseBranch: "main", Engine: "claude", Text: "look", IdempotencyKey: uuid.NewString(),
			})
			require.NoError(t, err)
			attempt, _, _, err := anorak_service.GrantLease(ctx, rig.codeRepo, created.Index, conn.RunnerID, conn.ID)
			require.NoError(t, err)
			agentToken := anorak_model.AgentPushToken(attempt)
			type refusal struct{ Message, Error, Group string }
			resp := MakeRequest(t, NewRequestWithJSON(t, "POST", api(a), map[string]any{"decision": "approve"}).AddTokenAuth(agentToken), http.StatusForbidden)
			r := DecodeJSON(t, resp, &refusal{})
			assert.Equal(t, []string{"needs_approval", "pipelines"}, []string{r.Error, r.Group}, "Pipelines and Actions starts at Ask me")

			task := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentTask{RepoID: rig.codeRepo.ID, Index: created.Index})
			task.Permissions[agent.GroupPipelines], task.Branch = agent.PermissionDo, "task/approvals"
			_, err = db.GetEngine(ctx).ID(task.ID).Cols("permissions", "branch").Update(task)
			require.NoError(t, err)
			own := &actions_model.ActionRun{
				Title: "own", RepoID: rig.codeRepo.ID, OwnerID: rig.codeRepo.OwnerID, WorkflowID: "pipelines/deploy.yaml", TriggerUserID: user2.ID,
				Ref: "refs/heads/task/approvals", CommitSHA: rig.codeSHA, Event: "push", TriggerEvent: "push", EventPayload: "{}", Status: actions_model.StatusWaiting,
				IsScopedRun: true, WorkflowRepoID: rig.ciRepo.ID, WorkflowCommitSHA: rig.ciSHA,
			}
			require.NoError(t, actions_service.PrepareRunAndInsert(ctx, []byte(files["pipelines/deploy.yaml"]), own, nil))
			ownApproval := approvalOf(own)
			resp = MakeRequest(t, NewRequestWithJSON(t, "POST", api(ownApproval), map[string]any{"decision": "approve"}).AddTokenAuth(agentToken), http.StatusForbidden)
			r = DecodeJSON(t, resp, &refusal{})
			assert.Equal(t, "refused", r.Error)
			assert.Contains(t, r.Message, "own task's run")
			assert.Equal(t, anorak_model.ApprovalWaiting, status(ownApproval))

			decided := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", api(a), map[string]any{"decision": "approve", "comment": "by the agent"}).AddTokenAuth(agentToken), http.StatusOK), &api_structs.ActionApproval{})
			assert.Equal(t, []string{"approved", "user2", "by the agent"}, []string{decided.Status, decided.DecidedBy, decided.Comment})
			assert.Contains(t, DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", api(a), map[string]any{"decision": "reject"}).AddTokenAuth(token), http.StatusConflict), &refusal{}).Message, "user2 approved this already")
			finish(2)
			waitRun(t, run, actions_model.StatusSuccess)
			decide("user2", ownApproval, "reject", "", http.StatusOK) // a person still decides it
			finish(1)
			waitRun(t, own, actions_model.StatusFailure)
		})

		t.Run("RejectFails", func(t *testing.T) {
			run := rig.start(t, "pipelines/deploy.yaml", files["pipelines/deploy.yaml"], true)
			a := approvalOf(run)
			assert.True(t, onHome("user2", a), "Waiting for your approval")
			decide("user2", a, "reject", "not today", http.StatusOK)
			assert.False(t, onHome("user2", a), "a decided approval drops off")
			got := finish(1)
			outputs := got["report"].Needs["approve"].GetOutputs()
			assert.Equal(t, "rejected", outputs["decision"])
			assert.Equal(t, "user2", outputs["approved_by"])
			assert.Equal(t, "not today", outputs["comment"])
			waitRun(t, run, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "approve").ID), "Rejected by user2: not today")
		})

		t.Run("TimeoutFails", func(t *testing.T) {
			run := rig.start(t, "pipelines/fail.yaml", files["pipelines/fail.yaml"], true)
			got := finish(1)
			assert.Equal(t, "timeout", got["report"].Needs["approve"].GetOutputs()["decision"])
			waitRun(t, run, actions_model.StatusFailure)
			a := approvalOf(run)
			assert.Equal(t, anorak_model.ApprovalTimedOut, status(a))
			assert.False(t, onHome("user2", a), "a timed-out approval drops off")
			assert.Contains(t, decide("user2", a, "approve", "", http.StatusBadRequest), "ran out of time", "a decision after the deadline loses")
		})

		t.Run("TimeoutSkips", func(t *testing.T) {
			run := rig.start(t, "pipelines/skip.yaml", files["pipelines/skip.yaml"], true)
			got := finish(1)
			assert.Equal(t, runnerv1.Result_RESULT_SKIPPED, got["report"].Needs["approve"].GetResult(), "a skipped node passes its result, no outputs")
			waitRun(t, run, actions_model.StatusSuccess)
			jobs, err := actions_model.GetLatestAttemptJobsByRun(ctx, run)
			require.NoError(t, err)
			for _, j := range jobs {
				switch j.JobID {
				case "approve", "deploy":
					assert.Equal(t, actions_model.StatusSkipped, j.Status, j.JobID)
				}
			}
		})

		t.Run("AccessCheckedWhenDeciding", func(t *testing.T) {
			require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, rig.codeRepo, user5, perm.AccessModeWrite))
			require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, rig.codeRepo, user4, perm.AccessModeWrite))
			run := rig.start(t, "pipelines/two.yaml", files["pipelines/two.yaml"], true)
			a := approvalOf(run)
			assert.True(t, onHome("user2", a))
			assert.True(t, onHome("user5", a))
			assert.False(t, onHome("user4", a), "a writer who isn't listed")
			assert.Contains(t, decide("user4", a, "approve", "", http.StatusBadRequest), "You aren't one of this node's approvers", "a writer who isn't listed")
			require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, rig.codeRepo, user5, perm.AccessModeRead))
			assert.False(t, onHome("user5", a), "an approver who lost write")
			sessions["user5"].MakeRequest(t, NewRequestWithValues(t, "POST", link(a), map[string]string{"decision": "approve"}), http.StatusNotFound)
			require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, rig.codeRepo, user5, perm.AccessModeWrite))
			require.NoError(t, repo_service.DeleteCollaboration(ctx, rig.codeRepo, user4))
			decide("user5", a, "approve", "", http.StatusOK)
			finish(2)
			waitRun(t, run, actions_model.StatusSuccess)
		})

		t.Run("SomeoneElseMustApprove", func(t *testing.T) { // an outsider's run, which user2 let run first
			run := &actions_model.ActionRun{
				Title: "others", RepoID: rig.codeRepo.ID, OwnerID: rig.codeRepo.OwnerID, WorkflowID: "pipelines/others.yaml", TriggerUserID: user4.ID,
				Ref: "refs/heads/main", CommitSHA: rig.codeSHA, Event: "push", TriggerEvent: "push", EventPayload: "{}", Status: actions_model.StatusWaiting,
				IsScopedRun: true, WorkflowRepoID: rig.ciRepo.ID, WorkflowCommitSHA: rig.ciSHA, NeedApproval: true,
			}
			require.NoError(t, actions_service.PrepareRunAndInsert(ctx, []byte(files["pipelines/others.yaml"]), run, nil))
			_, err := actions_service.ApproveRuns(ctx, rig.codeRepo, user2, []int64{run.ID})
			require.NoError(t, err)
			a := approvalOf(run)
			assert.ElementsMatch(t, []int64{user4.ID, user2.ID}, a.ExcludedIDs, "who started it and who let it run")
			assert.Contains(t, decide("user2", a, "approve", "", http.StatusBadRequest), "started the run, and someone else must approve")
			decide("user5", a, "approve", "", http.StatusOK)
			assert.Equal(t, "user5", finish(2)["report"].Needs["approve"].GetOutputs()["approved_by"])
			waitRun(t, run, actions_model.StatusSuccess)
		})

		t.Run("TeamMemberApproves", func(t *testing.T) {
			run := rig.start(t, "pipelines/team.yaml", files["pipelines/team.yaml"], true)
			a := approvalOf(run)
			approvers, err := anorak_model.NodeApproversOf(ctx, a.ID)
			require.NoError(t, err)
			require.Len(t, approvers, 1)
			assert.Equal(t, user2.ID, approvers[0].UserID)
			assert.EqualValues(t, 1, approvers[0].TeamID)
			assert.True(t, onHome("user2", a), "named through the team")
			_, err = db.DeleteByBean(ctx, &org_model.TeamUser{TeamID: 1, UID: user2.ID})
			require.NoError(t, err)
			assert.False(t, onHome("user2", a), "left the team that named them")
			require.NoError(t, db.Insert(ctx, &org_model.TeamUser{OrgID: 3, TeamID: 1, UID: user2.ID}))
			decide("user2", a, "approve", "", http.StatusOK)
			finish(2)
			waitRun(t, run, actions_model.StatusSuccess)
		})

		t.Run("NoOneCanApprove", func(t *testing.T) {
			run := rig.start(t, "pipelines/nobody.yaml", files["pipelines/nobody.yaml"], true)
			finish(1)
			waitRun(t, run, actions_model.StatusFailure)
			assert.Equal(t, anorak_model.ApprovalUnapprovable, approvalOf(run).Status)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "approve").ID), "no one can approve this node: no user nosuchuser")
		})

		t.Run("CancelClosesTheApproval", func(t *testing.T) {
			run := rig.start(t, "pipelines/cancel.yaml", files["pipelines/cancel.yaml"], true)
			a := approvalOf(run)
			jobs, err := actions_model.GetLatestAttemptJobsByRun(ctx, run)
			require.NoError(t, err)
			_, err = actions_service.CancelRun(ctx, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: run.ID}), jobs)
			require.NoError(t, err)
			waitRun(t, run, actions_model.StatusCancelled)
			require.Eventually(t, func() bool { return status(a) == anorak_model.ApprovalCancelled }, 20*time.Second, 50*time.Millisecond)
		})

		// a node lost by a restart while it waited: claimed outside the runner, its approval stored as the first attempt
		// left it, then reconciled
		lost := func(decided bool) *actions_model.ActionRun {
			restoreReconcile := test.MockVariableValue(&builtin.ReconcileInterval, time.Hour)
			restoreLive := test.MockVariableValue(&builtin.MaxLive, 0)
			time.Sleep(300 * time.Millisecond) // a reconcile already under way finishes first
			run := rig.start(t, "pipelines/restart.yaml", files["pipelines/restart.yaml"], true)
			row, err := actions_model.GetRunnerByUUID(ctx, actions_model.BuiltinRunnerUUID)
			require.NoError(t, err)
			var picked *runnerv1.Task
			require.Eventually(t, func() bool {
				p, ok, _, err := actions_service.TryPickTask(ctx, row)
				picked = p
				return err == nil && ok
			}, 20*time.Second, 50*time.Millisecond)
			task, err := actions_model.GetTaskByID(ctx, picked.GetId())
			require.NoError(t, err)
			a, err := anorak_model.ReserveNodeApproval(ctx, &anorak_model.NodeApproval{
				ActionsTaskID: task.ID, RunID: run.ID, JobID: task.JobID, RepoID: rig.codeRepo.ID, Approvers: "user2",
				DeadlineUnix: timeutil.TimeStamp(time.Now().Add(time.Hour).Unix()), Status: anorak_model.ApprovalWaiting,
			}, []*anorak_model.NodeApprover{{UserID: user2.ID}})
			require.NoError(t, err)
			if decided {
				ok, err := anorak_model.DecideNodeApproval(ctx, a.ID, task.ID, anorak_model.ApprovalApproved, user2.ID, user2.Name, "while down")
				require.NoError(t, err)
				require.True(t, ok)
			}
			restoreLive()
			restoreReconcile()
			return run
		}

		t.Run("RestartResumesTheWait", func(t *testing.T) {
			run := lost(false)
			a := approvalOf(run)
			assert.Len(t, mailedAbout(a, 1), 1, "reserved while down, mailed once the node resumes")
			decide("user2", a, "approve", "", http.StatusOK)
			finish(2)
			waitRun(t, run, actions_model.StatusSuccess) // a node the reconcile failed as lost would fail the run
			assert.Equal(t, 1, unittest.GetCount(t, &anorak_model.NodeApproval{RunID: run.ID}), "the same approval, not a second one")
		})

		t.Run("DecisionWhileDownIsKept", func(t *testing.T) {
			run := lost(true)
			got := finish(2)
			assert.Equal(t, "while down", got["report"].Needs["approve"].GetOutputs()["comment"])
			waitRun(t, run, actions_model.StatusSuccess)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "approve").ID), "Approved by user2: while down")
		})
	})
}
