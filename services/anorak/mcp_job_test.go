// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	secret_model "gitea.dev/models/secret"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	webhook_module "gitea.dev/modules/webhook"
	"gitea.dev/services/anorak/builtin"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const progSecret = `pr0g"secret`

// TestToolNodeMCPProgram runs tool nodes whose tool is a program server's through a fake agent host: the host claims
// the job, fetches the env for its claim only, says what the tool is, and calls it only on go; a write is reserved
// before go and never repeated, a lapsed claim goes back in the queue only before a write's go, and a late result is
// refused. A node fails at once when no host could ever start the program, and waits for an offline host.
func TestToolNodeMCPProgram(t *testing.T) {
	f := newAgentsFixture(t)
	ctx := f.ctx
	t.Cleanup(test.MockVariableValue(&mcpJobPoll, 10*time.Millisecond))
	t.Cleanup(test.MockVariableValue(&mcpWaitingAfter, 50*time.Millisecond))
	host := fixtureRunner(t, f)
	setExt := func(ext ...string) {
		host.Capabilities.Extensions = ext
		_, err := db.GetEngine(ctx).ID(host.ID).Cols("capabilities").Update(host)
		require.NoError(t, err)
	}
	setExt(agent.ExtensionMCPPrograms)
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.MCPJob), new(anorak_model.MCPAllowance)))
	_, err := secret_model.InsertEncryptedSecret(ctx, 0, f.repo.ID, "PROG_TOKEN", progSecret, "")
	require.NoError(t, err)

	file := "command: prog-mcp\nargs: [\"--stdio\"]\nenv:\n  TOKEN: ${{ secrets.PROG_TOKEN }}\n  MODE: plain\n"
	server, err := pipeline.ParseMCPServer("mcp/prog.yaml", []byte(file))
	require.NoError(t, err)
	program, err := json.Marshal(server.Program())
	require.NoError(t, err)
	allow := func() {
		require.NoError(t, anorak_model.AllowMCPProgram(ctx, 2, f.repo.ID, "prog", server.ProgramDigest(), string(program)))
	}
	allow()
	exec := toolExecutor{readCIFile: func(_ context.Context, _ *actions_model.ActionRun, p string) ([]byte, error) {
		if p == "mcp/prog.yaml" {
			return []byte(file), nil
		}
		return nil, fmt.Errorf("%s isn't at this commit", p)
	}}

	var seq int64
	newTask := func() *actions_model.ActionTask {
		seq++
		r := &actions_model.ActionRun{
			RepoID: f.repo.ID, OwnerID: f.repo.OwnerID, Index: 9300 + seq, TriggerUserID: 2, WorkflowID: "pipelines/x.yaml", WorkflowRepoID: f.repo.ID,
			WorkflowCommitSHA: "abc", Event: webhook_module.HookEventPush, EventPayload: "{}", Status: actions_model.StatusRunning,
		}
		require.NoError(t, db.Insert(ctx, r))
		j := &actions_model.ActionRunJob{RunID: r.ID, RepoID: f.repo.ID, OwnerID: f.repo.OwnerID, JobID: "a", Name: "a", Status: actions_model.StatusRunning}
		require.NoError(t, db.Insert(ctx, j))
		tk := &actions_model.ActionTask{JobID: j.ID, RepoID: f.repo.ID, OwnerID: f.repo.OwnerID, Status: actions_model.StatusRunning, TokenHash: fmt.Sprintf("mcp-test-%d", seq), Started: timeutil.TimeStampNow()}
		require.NoError(t, db.Insert(ctx, tk))
		tk, err := loadedTask(ctx, tk.ID)
		require.NoError(t, err)
		return tk
	}
	type outcome struct {
		res builtin.Result
		log string
	}
	start := func(task *actions_model.ActionTask, with map[string]string) <-chan outcome {
		done := make(chan outcome, 1)
		go func() {
			var mu sync.Mutex
			var log strings.Builder
			job := &builtin.Job{
				Kind: pipeline.KindTool, Inputs: with, Run: task.Job.Run, Task: task,
				Log: func(format string, args ...any) {
					mu.Lock()
					defer mu.Unlock()
					fmt.Fprintf(&log, format+"\n", args...)
				},
			}
			res, err := exec.Run(context.Background(), job)
			assert.NoError(t, err)
			mu.Lock()
			defer mu.Unlock()
			done <- outcome{res, log.String()}
		}()
		return done
	}
	wait := func(done <-chan outcome) outcome {
		select {
		case o := <-done:
			return o
		case <-time.After(10 * time.Second):
			require.Fail(t, "the node didn't end")
			return outcome{}
		}
	}
	take := func() *agent.MCPJob {
		var job *agent.MCPJob
		require.Eventually(t, func() bool {
			var err error
			job, err = offerMCPJob(ctx, host)
			require.NoError(t, err)
			return job != nil
		}, 5*time.Second, 10*time.Millisecond, "a job to claim")
		return job
	}
	claim := func(job *agent.MCPJob) *agent.MCPClaimRequest { return &agent.MCPClaimRequest{ClaimGen: job.ClaimGen} }
	lapse := func(job *agent.MCPJob) {
		_, err := db.Exec(ctx, "UPDATE `anorak_mcp_job` SET claimed_until = 1 WHERE id = ?", job.ID)
		require.NoError(t, err)
	}
	readSchema := json.Value(`{"type":"object","properties":{"q":{"type":"string"},"n":{"type":"integer"}}}`)

	t.Run("Read", func(t *testing.T) {
		done := start(newTask(), map[string]string{"tool": "prog.lookup", "q": "otter", "n": "7"})
		job := take()
		assert.Equal(t, "prog-mcp", job.Command)
		assert.Equal(t, []string{"--stdio"}, job.Args)
		assert.Equal(t, []string{"MODE", "TOKEN"}, job.EnvNames, "names only: no secret in the job")
		assert.EqualValues(t, 2, job.Person)
		_, err := MCPJobEnv(ctx, host, job.ID, &agent.MCPClaimRequest{ClaimGen: job.ClaimGen + 1})
		assert.ErrorIs(t, err, errMCPJobFenced, "only for the claim the host holds")
		env, err := MCPJobEnv(ctx, host, job.ID, claim(job))
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"TOKEN": progSecret, "MODE": "plain"}, env.Env)
		assert.Equal(t, []string{progSecret}, env.Secrets)
		g, err := MCPJobReady(ctx, host, job.ID, &agent.MCPReady{ClaimGen: job.ClaimGen, Tool: &agent.MCPToolInfo{InputSchema: readSchema, ReadOnly: true}})
		require.NoError(t, err)
		require.True(t, g.Go)
		assert.JSONEq(t, `{"q":"otter","n":7}`, string(g.Arguments))
		result := json.Value(`{"content":[{"type":"text","text":"found otter with ` + strings.ReplaceAll(progSecret, `"`, `\"`) + `"}],"structuredContent":{"count":7}}`)
		require.NoError(t, MCPJobResult(ctx, host, job.ID, &agent.MCPResult{ClaimGen: job.ClaimGen, Result: result}))
		o := wait(done)
		require.Equal(t, actions_model.StatusSuccess, o.res.Status, o.log)
		assert.Equal(t, map[string]string{"count": "7", "text": "found otter with ***"}, o.res.Outputs, "masked again by the server")
		assert.Contains(t, o.log, "Starts mcp/prog.yaml on agent host")
		assert.ErrorIs(t, MCPJobResult(ctx, host, job.ID, &agent.MCPResult{ClaimGen: job.ClaimGen, Result: result}), errMCPJobFenced, "a late result is refused")
	})

	t.Run("WriteOnce", func(t *testing.T) {
		task := newTask()
		with := map[string]string{"tool": "prog.post", "q": "hi"}
		done := start(task, with)
		job := take()
		_, err := MCPJobEnv(ctx, host, job.ID, claim(job))
		require.NoError(t, err)
		g, err := MCPJobReady(ctx, host, job.ID, &agent.MCPReady{ClaimGen: job.ClaimGen, Tool: &agent.MCPToolInfo{InputSchema: readSchema}})
		require.NoError(t, err)
		require.True(t, g.Go)
		call, err := anorak_model.GetNodeToolCall(ctx, task.ID)
		require.NoError(t, err)
		require.NotNil(t, call, "reserved before go")
		assert.False(t, call.Done)
		require.NoError(t, MCPJobResult(ctx, host, job.ID, &agent.MCPResult{ClaimGen: job.ClaimGen, Result: json.Value(`{"content":[{"type":"text","text":"posted"}]}`)}))
		o := wait(done)
		require.Equal(t, actions_model.StatusSuccess, o.res.Status, o.log)
		again := wait(start(task, with))
		assert.Equal(t, o.res.Outputs, again.res.Outputs, "a done write answers what it stored")
		next, err := offerMCPJob(ctx, host)
		require.NoError(t, err)
		assert.Nil(t, next, "and starts nothing")
	})

	t.Run("WriteLapsedNotRepeated", func(t *testing.T) {
		task := newTask()
		done := start(task, map[string]string{"tool": "prog.post", "q": "hi"})
		job := take()
		_, err := MCPJobEnv(ctx, host, job.ID, claim(job))
		require.NoError(t, err)
		g, err := MCPJobReady(ctx, host, job.ID, &agent.MCPReady{ClaimGen: job.ClaimGen, Tool: &agent.MCPToolInfo{InputSchema: readSchema}})
		require.NoError(t, err)
		require.True(t, g.Go)
		lapse(job)
		o := wait(done)
		assert.Equal(t, actions_model.StatusFailure, o.res.Status)
		assert.Contains(t, o.log, "prog.post may already have run before agent host")
		next, err := offerMCPJob(ctx, host)
		require.NoError(t, err)
		assert.Nil(t, next, "never queued again")
		call, err := anorak_model.GetNodeToolCall(ctx, task.ID)
		require.NoError(t, err)
		assert.True(t, call.Done && call.Failed)
		_, err = db.Exec(ctx, "UPDATE `anorak_mcp_job` SET claimed_until = ? WHERE id = ?", time.Now().Add(time.Minute).UnixMilli(), job.ID)
		require.NoError(t, err)
		assert.ErrorIs(t, MCPJobResult(ctx, host, job.ID, &agent.MCPResult{ClaimGen: job.ClaimGen, Result: json.Value(`{"content":[]}`)}), errMCPJobFenced, "the stale host's result")
	})

	t.Run("ClaimLapsesDuringResult", func(t *testing.T) {
		done := start(newTask(), map[string]string{"tool": "prog.lookup", "q": "x"})
		job := take()
		_, err := MCPJobEnv(ctx, host, job.ID, claim(job))
		require.NoError(t, err)
		g, err := MCPJobReady(ctx, host, job.ID, &agent.MCPReady{ClaimGen: job.ClaimGen, Tool: &agent.MCPToolInfo{InputSchema: readSchema, ReadOnly: true}})
		require.NoError(t, err)
		require.True(t, g.Go)
		defer test.MockVariableValue(&beforeMCPResultWrite, func() { lapse(job) })()
		err = MCPJobResult(ctx, host, job.ID, &agent.MCPResult{ClaimGen: job.ClaimGen, Result: json.Value(`{"content":[{"type":"text","text":"late"}]}`)})
		assert.ErrorIs(t, err, errMCPJobFenced, "a claim that lapses before the write")
		beforeMCPResultWrite = nil
		again := take()
		assert.Equal(t, job.ClaimGen+1, again.ClaimGen, "the read goes back in the queue")
		require.NoError(t, MCPJobResult(ctx, host, again.ID, &agent.MCPResult{ClaimGen: again.ClaimGen, Error: "gone"}))
		o := wait(done)
		assert.Equal(t, actions_model.StatusFailure, o.res.Status)
		assert.NotContains(t, o.log, "late")
	})

	t.Run("LapsedBeforeGoRequeued", func(t *testing.T) {
		done := start(newTask(), map[string]string{"tool": "prog.lookup", "q": "x"})
		first := take()
		lapse(first)
		second := take()
		assert.Equal(t, first.ID, second.ID)
		assert.Equal(t, first.ClaimGen+1, second.ClaimGen)
		_, err := MCPJobEnv(ctx, host, first.ID, claim(first))
		assert.ErrorIs(t, err, errMCPJobFenced, "the old claim's env is refused")
		require.NoError(t, MCPJobResult(ctx, host, second.ID, &agent.MCPResult{ClaimGen: second.ClaimGen, Error: "exit status 1", Stderr: "boom " + progSecret}))
		o := wait(done)
		assert.Equal(t, actions_model.StatusFailure, o.res.Status)
		assert.Contains(t, o.log, "stopped answering: the job goes back in the queue")
		assert.Contains(t, o.log, "prog.lookup: the program on agent host")
		assert.Contains(t, o.log, "boom ***")
		assert.NotContains(t, o.log, progSecret)
	})

	t.Run("AllowanceRevokedBeforeStart", func(t *testing.T) {
		done := start(newTask(), map[string]string{"tool": "prog.lookup"})
		job := take()
		require.NoError(t, anorak_model.RemoveMCPAllowance(ctx, 2, f.repo.ID, "prog"))
		defer allow()
		_, err := MCPJobEnv(ctx, host, job.ID, claim(job))
		assert.ErrorIs(t, err, errMCPJobFenced)
		o := wait(done)
		assert.Equal(t, actions_model.StatusFailure, o.res.Status)
		assert.Contains(t, o.log, "that user2 hasn't allowed")
	})

	for name, c := range map[string]struct {
		setup func() func()
		msg   string
	}{
		"NotAllowed": {func() func() {
			require.NoError(t, anorak_model.RemoveMCPAllowance(ctx, 2, f.repo.ID, "prog"))
			return allow
		}, "mcp/prog.yaml starts a program on the agent host that user2 hasn't allowed: open mcp/prog.yaml (" + f.repo.HTMLURL() + "/pipelines/mcp/prog.yaml?ref_type=commit&ref=abc) to allow it"},
		"OldHost": {func() func() {
			setExt()
			return func() { setExt(agent.ExtensionMCPPrograms) }
		}, "can't: update the agent host"},
		"Unmapped": {func() func() {
			require.NoError(t, anorak_model.SetAgentHostUsers(ctx, host, hostUsers(5), agent.ReportFormat2))
			return func() {
				require.NoError(t, anorak_model.SetAgentHostUsers(ctx, host, hostUsers(2), agent.ReportFormat2))
			}
		}, "has no account for user2"},
	} {
		t.Run(name, func(t *testing.T) {
			defer c.setup()()
			o := wait(start(newTask(), map[string]string{"tool": "prog.lookup"}))
			assert.Equal(t, actions_model.StatusFailure, o.res.Status)
			assert.Contains(t, o.log, c.msg)
			next, err := offerMCPJob(ctx, host)
			require.NoError(t, err)
			assert.Nil(t, next, "fails at once, queueing nothing")
		})
	}

	t.Run("OfflineHostWaits", func(t *testing.T) {
		defer test.MockVariableValue(&mcpPickupTimeout, 300*time.Millisecond)()
		_, err := db.Exec(ctx, "UPDATE `anorak_agent_runner` SET users_unix = 1 WHERE id = ?", host.ID)
		require.NoError(t, err)
		defer func() {
			require.NoError(t, anorak_model.SetAgentHostUsers(ctx, host, hostUsers(2), agent.ReportFormat2))
		}()
		o := wait(start(newTask(), map[string]string{"tool": "prog.lookup"}))
		assert.Equal(t, actions_model.StatusFailure, o.res.Status)
		assert.Contains(t, o.log, "Waiting for agent host")
		assert.Contains(t, o.log, "didn't pick up prog.lookup")
	})

	t.Run("AgentNodeSnapshot", func(t *testing.T) { // an agent node's snapshot of a program's tools comes from a list job
		setExt(agent.ExtensionMCPPrograms, agent.ExtensionNodeMCPPrograms)
		defer setExt(agent.ExtensionMCPPrograms)
		task := newTask()
		turn := agent.NodeTurn{Tools: []string{"prog.lookup", "prog.post"}, Outputs: []agent.NodeOutput{{Name: "v", Type: agent.OutputText}}, MaxTurns: 1, Commit: strings.Repeat("a", 40)}
		actor := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		type snap struct {
			tools   []agent.NodeMCPTool
			failure string
			err     error
		}
		snapshot := func() <-chan snap {
			out := make(chan snap, 1)
			go func() {
				job := &builtin.Job{Kind: pipeline.KindAgent, Run: task.Job.Run, Task: task, Log: func(string, ...any) {}}
				tools, failure, err := snapshotMCPTools(ctx, exec.readCIFile, task.Job.Run, task, turn, actor, &mcpPrograms{stop: ctx, job: job, actor: actor})
				out <- snap{tools, failure, err}
			}()
			return out
		}
		done := snapshot()
		job := take()
		assert.Equal(t, agent.MCPOpList, job.Op)
		assert.Equal(t, []string{"lookup", "post"}, job.Tools, "only the tools the node lists")
		env, err := MCPJobEnv(ctx, host, job.ID, claim(job))
		require.NoError(t, err)
		assert.Equal(t, progSecret, env.Env["TOKEN"])
		listed := json.Value(`[{"name":"lookup","description":"Uses ` + strings.ReplaceAll(progSecret, `"`, `\"`) + `","inputSchema":{"type":"object","properties":{"q":{"type":"string"}}},"annotations":{"readOnlyHint":true}},` +
			`{"name":"post","inputSchema":{"type":"object"}}]`)
		g, err := MCPJobReady(ctx, host, job.ID, &agent.MCPReady{ClaimGen: job.ClaimGen, Tools: listed})
		require.NoError(t, err)
		assert.False(t, g.Go, "a list job ends with its list")
		var got snap
		select {
		case got = <-done:
		case <-time.After(10 * time.Second):
			require.Fail(t, "no snapshot")
		}
		require.NoError(t, got.err)
		require.Empty(t, got.failure)
		require.Len(t, got.tools, 2)
		assert.Equal(t, []any{"prog.lookup", false, "prog.post", true}, []any{got.tools[0].Name, got.tools[0].Write, got.tools[1].Name, got.tools[1].Write})
		assert.Equal(t, "Uses ***", got.tools[0].Description, "masked by the server too")
		assert.Equal(t, &agent.NodeMCPProgram{Command: "prog-mcp", Args: []string{"--stdio"}, EnvNames: []string{"MODE", "TOKEN"}, Digest: server.ProgramDigest()}, got.tools[0].Program)

		done = snapshot()
		job = take()
		_, err = MCPJobEnv(ctx, host, job.ID, claim(job))
		require.NoError(t, err)
		_, err = MCPJobReady(ctx, host, job.ID, &agent.MCPReady{ClaimGen: job.ClaimGen, Tools: json.Value(`[{"name":"lookup","inputSchema":{"type":"object"}}]`)})
		require.NoError(t, err)
		got = <-done
		assert.Equal(t, "prog has no tool post", got.failure)
	})

	t.Run("OldHostGetsNoListJobs", func(t *testing.T) { // a host that knows only calls isn't starved by list jobs ahead
		require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.MCPJob)))
		for range mcpJobScan + 2 {
			row, err := newMCPListJob(host, f.repo, &user_model.User{ID: 2}, f.repo.ID, server, nil, time.Minute)
			require.NoError(t, err)
			require.NoError(t, db.Insert(ctx, row))
		}
		call, err := newMCPJob(host, f.repo, &user_model.User{ID: 2}, f.repo.ID, server, time.Minute)
		require.NoError(t, err)
		call.Tool = "prog.lookup"
		require.NoError(t, db.Insert(ctx, call))
		job, err := offerMCPJob(ctx, host)
		require.NoError(t, err)
		require.NotNil(t, job)
		assert.Equal(t, call.ID, job.ID)
		require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.MCPJob)))
	})

	t.Run("Editor", func(t *testing.T) { // Test connection and the Tool picker start the program as the viewer
		setExt(agent.ExtensionMCPPrograms, agent.ExtensionNodeMCPPrograms)
		defer setExt(agent.ExtensionMCPPrograms)
		require.NoError(t, anorak_model.SetAgentHostUsers(ctx, host, hostUsers(2), agent.ReportFormat2)) // online
		viewer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		check := func(content string) <-chan *MCPCheck {
			out := make(chan *MCPCheck, 1)
			go func() {
				c, err := CheckMCPConnection(ctx, viewer, f.repo, f.repo, "mcp/prog.yaml", []byte(content))
				assert.NoError(t, err)
				out <- c
			}()
			return out
		}
		answer := func(job *agent.MCPJob) {
			env, err := MCPJobEnv(ctx, host, job.ID, claim(job))
			require.NoError(t, err)
			assert.Equal(t, progSecret, env.Env["TOKEN"], "the code repo's secret")
			_, err = MCPJobReady(ctx, host, job.ID, &agent.MCPReady{ClaimGen: job.ClaimGen, Tools: json.Value(`[{"name":"lookup","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true}},{"name":"post","inputSchema":{"type":"object"}}]`)})
			require.NoError(t, err)
		}
		done := check(file)
		job := take()
		assert.Equal(t, agent.MCPOpList, job.Op)
		assert.Empty(t, job.Tools, "all of them")
		answer(job)
		c := <-done
		assert.Empty(t, c.Error)
		assert.Equal(t, 2, c.Total)
		assert.Equal(t, []MCPCheckTool{{Name: "prog.lookup"}, {Name: "prog.post", Write: true}}, c.Tools)
		assert.Equal(t, "prog-mcp on agent host "+host.Name, c.Host)
		assert.Zero(t, unittest.GetCount(t, &anorak_model.MCPJob{Editor: true}), "the request deletes its job")

		c = <-check(strings.Replace(file, "--stdio", "--other", 1))
		assert.Contains(t, c.Error, "that you haven't allowed as it reads here", "a draft whose program changed needs its own allowance")
		next, err := offerMCPJob(ctx, host)
		require.NoError(t, err)
		assert.Nil(t, next, "refused before any job")

		lists := func() <-chan *MCPToolList {
			out := make(chan *MCPToolList, 1)
			go func() {
				l, err := ListMCPTools(ctx, viewer, f.repo, f.repo, func(string) ([]byte, error) { return []byte(file), nil }, "prog")
				assert.NoError(t, err)
				out <- l
			}()
			return out
		}
		pending := lists()
		answer(take())
		l := <-pending
		assert.Empty(t, l.Error)
		assert.Len(t, l.Tools, 2)
		l = <-lists()
		assert.Len(t, l.Tools, 2, "cached")
		require.NoError(t, anorak_model.RemoveMCPAllowance(ctx, 2, f.repo.ID, "prog"))
		l = <-lists()
		assert.Contains(t, l.Error, "haven't allowed", "revoking is checked before a cached list")
		allow()

		pending = lists() // cached: no job
		<-pending
		done = check(file)
		job = take()
		require.NoError(t, anorak_model.RemoveMCPAllowance(ctx, 2, f.repo.ID, "prog"))
		_, err = MCPJobEnv(ctx, host, job.ID, claim(job))
		assert.ErrorIs(t, err, errMCPJobFenced, "the viewer's allowance is checked again when the program starts")
		allow()
		assert.Contains(t, (<-done).Error, "no longer allows mcp/prog.yaml")

		_, err = db.Exec(ctx, "UPDATE `anorak_agent_runner` SET users_unix = 1 WHERE id = ?", host.ID)
		require.NoError(t, err)
		c = <-check(file)
		assert.Contains(t, c.Error, "is offline", "an offline host fails at once")
		require.NoError(t, anorak_model.SetAgentHostUsers(ctx, host, hostUsers(2), agent.ReportFormat2))

		c = <-check(strings.Replace(file, "secrets.PROG_TOKEN", "secrets.NOPE", 1))
		assert.Contains(t, c.Error, "haven't allowed")
	})
}
