// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	secret_model "gitea.dev/models/secret"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	secret_module "gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	"gitea.dev/services/anorak/builtin"
	"gitea.dev/services/pubsub"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"xorm.io/builder"
)

// MCP jobs (docs/anorak/agents.md "MCP jobs"): the code repo's agent host starts a program MCP server as a person, for
// a tool node's call, or to list its tools for an agent node or the editor.

// Tests shorten these.
var (
	mcpPickupTimeout = 5 * time.Minute
	mcpEditorPickup  = 30 * time.Second
	mcpJobPoll       = time.Second
	mcpWaitingAfter  = 5 * time.Second
)

const (
	mcpJobClaim    = agent.MCPStartTimeout + agent.MCPListTimeout + agent.MCPCallTimeout + 30*time.Second
	mcpMaxRequeues = 2
	mcpJobScan     = 4
)

var errMCPJobFenced = agentErr(http.StatusConflict, "fenced", "the MCP job isn't this host's claim any more")

func mcpJobTopic(id int64) string { return "anorak-mcp-job-" + strconv.FormatInt(id, 10) }

// mcpJobOutcome is a done job's result, as its node or the editor reads it: the call's outputs or the tools listed
// (MCP Tool objects, masked), or why it failed, with what to log.
type mcpJobOutcome struct {
	toolCallResult
	Tools     json.Value `json:"tools,omitempty"`
	Logs      []string   `json:"logs,omitempty"`
	Stderr    string     `json:"stderr,omitempty"`
	Cancelled bool       `json:"cancelled,omitempty"`
}

// mcpJobSubject is what a job's messages name: the tool it calls, or the server file whose tools it lists.
func mcpJobSubject(j *anorak_model.MCPJob) string {
	if agent.MCPJobOp(j.Op) == agent.MCPOpList {
		return pipeline.MCPServerPath(j.Server)
	}
	return j.Tool
}

// mcpProgramHost is the code repo's agent host for actor that starts the server file's program, or why none could
// ever: list asks for one that also lists tools and runs them in node turns.
func mcpProgramHost(ctx context.Context, repo *repo_model.Repository, actor *user_model.User, file string, list bool) (*anorak_model.AgentRunner, string, error) {
	host, err := hostFor(ctx, repo, actor.ID)
	if err != nil {
		return nil, "", err
	}
	switch {
	case host == nil:
		if personal, err := RepoRunsPersonal(ctx, repo); err != nil || personal {
			return nil, fmt.Sprintf("%s starts a program on an agent host, and %s runs agents on each person's own, which %s doesn't have yet", file, repo.FullName(), actor.Name), err
		}
		return nil, fmt.Sprintf("%s starts a program on an agent host, and %s has none: connect one in its agent settings", file, repo.FullName()), nil
	case !slices.Contains(host.Capabilities.Extensions, agent.ExtensionMCPPrograms) || list && !slices.Contains(host.Capabilities.Extensions, agent.ExtensionNodeMCPPrograms):
		return nil, fmt.Sprintf("%s starts a program on the agent host, and %s's agent host %s can't: update the agent host", file, repo.FullName(), host.Name), nil
	}
	if listed, err := hostLists(ctx, host, actor.ID); err != nil {
		return nil, "", err
	} else if !listed {
		return nil, fmt.Sprintf("%s's agent host %s has no account for %s, which %s needs to start its program", repo.FullName(), host.Name, actor.Name, file), nil
	}
	return host, "", nil
}

// mcpProgram is a job's program as its file reads at the run's CI commit: env values as written, secret names and
// not their values.
type mcpProgram struct {
	Command string               `json:"command"`
	Args    []string             `json:"args,omitempty"`
	Env     []pipeline.MCPHeader `json:"env,omitempty"`
}

// runMCPProgram has the code repo's agent host start the program server as actor and call the tool once. It fails at
// once when no host could ever do it, and waits for an offline or busy host until the job's pickup ends.
func (e toolExecutor) runMCPProgram(stop context.Context, job *builtin.Job, name string, actor *user_model.User, server *pipeline.MCPServer) (builtin.Result, error) {
	ctx := context.WithoutCancel(stop)
	run := job.Run
	repo := run.Repo
	if repo == nil {
		var err error
		if repo, err = repo_model.GetRepositoryByID(ctx, run.RepoID); err != nil {
			return builtin.Result{}, err
		}
	}
	host, failure, err := nodeMCPProgramHost(ctx, job, repo, actor, server, false)
	if err != nil || failure != "" {
		if err != nil {
			return builtin.Result{}, err
		}
		return nodeFailed(job, "%s", failure)
	}
	inputs, err := json.Marshal(job.Inputs)
	if err != nil {
		return builtin.Result{}, err
	}
	sealed, err := secret_module.EncryptSecret(setting.SecretKey, string(inputs))
	if err != nil {
		return builtin.Result{}, err
	}
	row, err := newMCPJob(host, repo, actor, run.WorkflowRepoID, server, mcpPickupTimeout)
	if err != nil {
		return builtin.Result{}, err
	}
	row.ActionsTaskID, row.Tool, row.Inputs = job.Task.ID, name, sealed
	if err := db.Insert(ctx, row); err != nil {
		return builtin.Result{}, err
	}
	job.Log("Starts %s on agent host %s", pipeline.MCPServerPath(server.Name), builtin.Plain(host.Name))
	out, err := awaitMCPJob(stop, row, host, mcpWait{log: job.Log, cancels: builtin.Cancelled})
	switch {
	case errors.Is(err, errMCPWaitCancelled):
		return builtin.Result{Status: actions_model.StatusCancelled}, nil
	case err != nil:
		return builtin.Result{}, err
	}
	return mcpJobResult(job, row, out)
}

// nodeMCPProgramHost is the agent host that starts a node's program server for actor, after the checks that can fail
// at once: the host, actor's allowance of the program at the run's CI commit, and the secrets its env uses.
func nodeMCPProgramHost(ctx context.Context, job *builtin.Job, repo *repo_model.Repository, actor *user_model.User, server *pipeline.MCPServer, list bool) (*anorak_model.AgentRunner, string, error) {
	run := job.Run
	file := pipeline.MCPServerPath(server.Name)
	host, failure, err := mcpProgramHost(ctx, repo, actor, file, list)
	if err != nil || failure != "" {
		return nil, failure, err
	}
	if failure, err := checkMCPAllowance(ctx, run.WorkflowRepoID, run.WorkflowCommitSHA, actor, server.Name, server.ProgramDigest()); err != nil || failure != "" {
		return nil, failure, err
	}
	if _, _, missing, err := fillMCPValues(server.Env, func() (map[string]string, error) { return secret_model.GetSecretsOfTask(ctx, job.Task, nil) }); err != nil {
		return nil, "", err
	} else if missing != "" {
		return nil, fmt.Sprintf("%s uses secrets.%s, which this run doesn't have: add it to the code repo's or org's Actions secrets", file, missing), nil
	}
	return host, "", nil
}

// newMCPJob is a job for host to start the program server as actor, queued until pickup from now.
func newMCPJob(host *anorak_model.AgentRunner, repo *repo_model.Repository, actor *user_model.User, ciRepoID int64, server *pipeline.MCPServer, pickup time.Duration) (*anorak_model.MCPJob, error) {
	program, err := json.Marshal(mcpProgram{Command: server.Command, Args: server.Args, Env: server.Env})
	if err != nil {
		return nil, err
	}
	return &anorak_model.MCPJob{
		RunnerID: host.ID, RepoID: repo.ID, ActorID: actor.ID, CIRepoID: ciRepoID, Server: server.Name, Digest: server.ProgramDigest(),
		Program: string(program), Tool: server.Name, QueuedUntil: time.Now().Add(pickup).UnixMilli(),
	}, nil
}

// newMCPListJob is a job listing the program server's tools, the named ones or all.
func newMCPListJob(host *anorak_model.AgentRunner, repo *repo_model.Repository, actor *user_model.User, ciRepoID int64, server *pipeline.MCPServer, names []string, pickup time.Duration) (*anorak_model.MCPJob, error) {
	row, err := newMCPJob(host, repo, actor, ciRepoID, server, pickup)
	if err != nil {
		return nil, err
	}
	tools, err := json.Marshal(names)
	if err != nil {
		return nil, err
	}
	row.Op, row.Tools = string(agent.MCPOpList), string(tools)
	return row, nil
}

// checkMCPAllowance is why actor may not start the CI repo's program server: they haven't allowed its definition as
// it reads at the commit.
func checkMCPAllowance(ctx context.Context, ciRepoID int64, commit string, actor *user_model.User, server, digest string) (string, error) {
	allowed, err := anorak_model.MCPProgramAllowed(ctx, actor.ID, ciRepoID, server, digest)
	if err != nil || allowed {
		return "", err
	}
	file := pipeline.MCPServerPath(server)
	ciRepo, err := repo_model.GetRepositoryByID(ctx, ciRepoID)
	if err != nil {
		return "", err
	}
	page := fmt.Sprintf("%s/pipelines/%s?ref_type=commit&ref=%s", ciRepo.HTMLURL(), file, commit)
	return fmt.Sprintf("%s starts a program on the agent host that %s hasn't allowed: open %s (%s) to allow it", file, actor.Name, file, page), nil
}

var errMCPWaitCancelled = errors.New("the MCP job was cancelled")

// mcpWait is who waits on a job: where its progress is logged, and whether a stop cancels the job (errMCPWaitCancelled)
// rather than leaving it, as Anorak shutting down does to a node's.
type mcpWait struct {
	log     func(format string, args ...any)
	cancels func(stop context.Context) bool
}

// awaitMCPJob waits for the job's end: its result, a pickup that never came, or a claim that lapsed, which puts a job
// back in the queue unless its write may already have run. A cancelled wait ends its job; one left leaves it, as a
// lost node, which the job's next call finds ended.
func awaitMCPJob(stop context.Context, row *anorak_model.MCPJob, host *anorak_model.AgentRunner, w mcpWait) (*mcpJobOutcome, error) {
	ctx := context.WithoutCancel(stop)
	updates, unsubscribe := pubsub.DefaultBroker.Subscribe(mcpJobTopic(row.ID))
	defer unsubscribe()
	tick := time.NewTicker(mcpJobPoll)
	defer tick.Stop()
	start, waiting := time.Now(), false
	for {
		cur, has, err := db.GetByID[anorak_model.MCPJob](ctx, row.ID)
		if err != nil {
			return nil, err
		}
		if !has {
			return &mcpJobOutcome{toolCallResult: toolCallResult{Refused: "Anorak lost the job of " + mcpJobSubject(row)}}, nil
		}
		now := time.Now().UnixMilli()
		switch {
		case cur.State == anorak_model.MCPJobDone:
			var out mcpJobOutcome
			return &out, json.Unmarshal([]byte(cur.Result), &out)
		case cur.State == anorak_model.MCPJobQueued && now > cur.QueuedUntil:
			pickup := mcpPickupTimeout
			if cur.Editor {
				pickup = mcpEditorPickup
			}
			err = endMCPJob(ctx, cur, mcpJobOutcome{toolCallResult: toolCallResult{Refused: fmt.Sprintf("Agent host %s didn't pick up %s within %s", host.Name, mcpJobSubject(cur), minutes(pickup))}})
		case cur.State == anorak_model.MCPJobQueued && !waiting && (time.Since(start) > mcpWaitingAfter || !AgentHostOnline(host)):
			waiting = true
			w.log("Waiting for agent host %s", builtin.Plain(host.Name))
		case cur.State != anorak_model.MCPJobQueued && now > cur.ClaimedUntil:
			err = expireMCPJob(ctx, w.log, cur, host)
		}
		if err != nil && !errors.Is(err, errMCPJobFenced) {
			return nil, err
		}
		select {
		case <-stop.Done():
			if !w.cancels(stop) {
				return nil, stop.Err()
			}
			if err := cancelMCPJob(ctx, row.ID); err != nil {
				return nil, err
			}
			return nil, errMCPWaitCancelled
		case <-tick.C:
		case <-updates:
		}
	}
}

// cancelMCPJob ends the job of a cancelled node, whatever state it moved to meanwhile.
func cancelMCPJob(ctx context.Context, id int64) error {
	for {
		cur, has, err := db.GetByID[anorak_model.MCPJob](ctx, id)
		if err != nil || !has || cur.State == anorak_model.MCPJobDone {
			return err
		}
		if err := endMCPJob(ctx, cur, mcpJobOutcome{Cancelled: true}); !errors.Is(err, errMCPJobFenced) {
			return err
		}
	}
}

// expireMCPJob deals with a claim that lapsed: before go nothing ran and a read is safe to run again, so it goes back
// in the queue, at most mcpMaxRequeues times; a write told to go may already have run, and isn't repeated.
func expireMCPJob(ctx context.Context, log func(string, ...any), cur *anorak_model.MCPJob, host *anorak_model.AgentRunner) error {
	if cur.State == anorak_model.MCPJobGo && cur.IsWrite {
		return endMCPJob(ctx, cur, mcpJobOutcome{toolCallResult: toolCallResult{Refused: fmt.Sprintf("%s may already have run before agent host %s stopped answering, so it isn't repeated", cur.Tool, host.Name)}})
	}
	if cur.Requeued >= mcpMaxRequeues {
		return endMCPJob(ctx, cur, mcpJobOutcome{toolCallResult: toolCallResult{Refused: fmt.Sprintf("Agent host %s stopped answering while it ran %s", host.Name, mcpJobSubject(cur))}})
	}
	took, err := affected(db.Exec(ctx, "UPDATE `anorak_mcp_job` SET state = ?, claimed_until = 0, requeued = requeued + 1, queued_until = ? WHERE id = ? AND claim_gen = ? AND state = ?",
		anorak_model.MCPJobQueued, time.Now().Add(mcpPickupTimeout).UnixMilli(), cur.ID, cur.ClaimGen, cur.State))
	if err == nil && took {
		log("Agent host %s stopped answering: the job goes back in the queue", builtin.Plain(host.Name))
	}
	return err
}

// endMCPJob ends a job that isn't done with the outcome, while it is as the caller read it, and closes the write it
// reserved; errMCPJobFenced when it changed meanwhile.
func endMCPJob(ctx context.Context, cur *anorak_model.MCPJob, out mcpJobOutcome) error {
	return endMCPJobWhere(ctx, cur, out, "")
}

// endMCPJobFor is endMCPJob for a host's call, only while its claim still holds as the job is written.
func endMCPJobFor(ctx context.Context, runner *anorak_model.AgentRunner, cur *anorak_model.MCPJob, out mcpJobOutcome) error {
	return endMCPJobWhere(ctx, cur, out, " AND runner_id = ? AND claimed_until >= ?", runner.ID, time.Now().UnixMilli())
}

func endMCPJobWhere(ctx context.Context, cur *anorak_model.MCPJob, out mcpJobOutcome, fence string, fenceArgs ...any) error {
	b, err := json.Marshal(out)
	if err != nil {
		return err
	}
	err = db.WithTx(ctx, func(ctx context.Context) error {
		took, err := affected(db.Exec(ctx, append([]any{
			"UPDATE `anorak_mcp_job` SET state = ?, result = ?, inputs = '' WHERE id = ? AND claim_gen = ? AND state = ?" + fence,
			anorak_model.MCPJobDone, string(b), cur.ID, cur.ClaimGen, cur.State,
		}, fenceArgs...)...))
		if err != nil {
			return err
		}
		if !took {
			return errMCPJobFenced
		}
		if !cur.IsWrite || cur.State != anorak_model.MCPJobGo {
			return nil
		}
		res, err := anorak_model.GetNodeToolCall(ctx, cur.ActionsTaskID)
		if err != nil || res == nil || res.Done {
			return err
		}
		stored, err := json.Marshal(out.toolCallResult)
		if err != nil {
			return err
		}
		return anorak_model.FinishNodeToolCall(ctx, res.ID, string(stored), out.Refused != "" || out.Cancelled)
	})
	if err == nil {
		pubsub.DefaultBroker.Publish(mcpJobTopic(cur.ID), nil)
	}
	return err
}

// mcpJobResult is the tool node's result from its done job.
func mcpJobResult(job *builtin.Job, cur *anorak_model.MCPJob, out *mcpJobOutcome) (builtin.Result, error) {
	for _, l := range out.Logs {
		job.Log("%s", l)
	}
	switch {
	case out.Cancelled:
		return builtin.Result{Status: actions_model.StatusCancelled}, nil
	case out.Refused != "":
		if out.Stderr != "" {
			job.Log("The program's error output ended with:\n%s", out.Stderr)
		}
		return nodeFailed(job, "%s", out.Refused)
	}
	job.Log("%s: done", cur.Tool)
	return builtin.Result{Status: actions_model.StatusSuccess, Outputs: out.Outputs}, nil
}

// offerMCPJob claims the oldest queued job of the host's, while the host runs none, for a host that runs MCP jobs.
func offerMCPJob(ctx context.Context, runner *anorak_model.AgentRunner) (*agent.MCPJob, error) {
	if !runner.Active() || !slices.Contains(runner.Capabilities.Extensions, agent.ExtensionMCPPrograms) {
		return nil, nil //nolint:nilnil // no job for this host
	}
	now := time.Now().UnixMilli()
	if busy, err := db.Exist[anorak_model.MCPJob](ctx, builder.And(builder.Eq{"runner_id": runner.ID}, builder.In("state", anorak_model.MCPJobClaimed, anorak_model.MCPJobGo), builder.Gte{"claimed_until": now})); err != nil || busy {
		return nil, err
	}
	cond := builder.Eq{"runner_id": runner.ID, "state": anorak_model.MCPJobQueued}.And(builder.Gte{"queued_until": now})
	if !slices.Contains(runner.Capabilities.Extensions, agent.ExtensionNodeMCPPrograms) { // an older host knows calls only
		cond = cond.And(builder.Eq{"op": string(agent.MCPOpCall)})
	}
	var jobs []*anorak_model.MCPJob
	if err := db.GetEngine(ctx).Where(cond).OrderBy("id").Limit(mcpJobScan).Find(&jobs); err != nil {
		return nil, err
	}
	for _, j := range jobs {
		var program mcpProgram
		if err := json.Unmarshal([]byte(j.Program), &program); err != nil {
			return nil, err
		}
		until := time.Now().Add(mcpJobClaim)
		took, err := affected(db.Exec(ctx, "UPDATE `anorak_mcp_job` SET state = ?, claim_gen = ?, claimed_until = ? WHERE id = ? AND claim_gen = ? AND state = ?",
			anorak_model.MCPJobClaimed, j.ClaimGen+1, until.UnixMilli(), j.ID, j.ClaimGen, anorak_model.MCPJobQueued))
		if err != nil {
			return nil, err
		}
		if !took {
			continue
		}
		pubsub.DefaultBroker.Publish(mcpJobTopic(j.ID), nil)
		offer := &agent.MCPJob{
			ID: j.ID, ClaimGen: j.ClaimGen + 1, Repo: j.RepoID, Person: j.ActorID, Server: j.Server, Command: program.Command, Args: program.Args,
			Tool: j.Tool, Op: agent.MCPJobOp(j.Op), ExpiresAt: until,
		}
		if j.Tools != "" {
			if err := json.Unmarshal([]byte(j.Tools), &offer.Tools); err != nil {
				return nil, err
			}
		}
		for _, v := range program.Env {
			offer.EnvNames = append(offer.EnvNames, v.Name)
		}
		return offer, nil
	}
	return nil, nil //nolint:nilnil // none to claim
}

// heartbeatMCPJobs is at most one MCP job for a heartbeat that reported room for one.
func heartbeatMCPJobs(ctx context.Context, runner *anorak_model.AgentRunner) []agent.MCPJob {
	job, err := offerMCPJob(ctx, runner)
	if err != nil {
		log.Error("%s MCP jobs for host %d: %v", logPrefix, runner.ID, err)
	}
	if job == nil {
		return nil
	}
	return []agent.MCPJob{*job}
}

// claimedMCPJob is the job while the host's claim of that generation holds, in one of the states.
func claimedMCPJob(ctx context.Context, runner *anorak_model.AgentRunner, id, gen int64, states ...anorak_model.MCPJobState) (*anorak_model.MCPJob, error) {
	j, has, err := db.GetByID[anorak_model.MCPJob](ctx, id)
	if err != nil {
		return nil, err
	}
	if !has || j.RunnerID != runner.ID || j.ClaimGen != gen || !slices.Contains(states, j.State) || j.ClaimedUntil < time.Now().UnixMilli() {
		return nil, errMCPJobFenced
	}
	return j, nil
}

// mcpJobStart is what a job's program needs when it starts: its node's task still runs, its person may still act and
// still allows the program, and the host still runs the repo's agents for them. failure is why it may not. task is nil
// for the editor's job.
func mcpJobStart(ctx context.Context, runner *anorak_model.AgentRunner, j *anorak_model.MCPJob) (task *actions_model.ActionTask, failure string, err error) {
	if j.Editor {
		failure, err := mcpEditorJobStart(ctx, runner, j)
		return nil, failure, err
	}
	if task, err = loadedTask(ctx, j.ActionsTaskID); err != nil {
		return nil, "", err
	}
	if task.Status.IsDone() {
		return nil, "the node ended", nil
	}
	actor, err := user_model.GetUserByID(ctx, j.ActorID)
	if user_model.IsErrUserNotExist(err) {
		return nil, "The person this node runs as is gone", nil
	} else if err != nil {
		return nil, "", err
	}
	if err := CheckToolActor(actor); err != nil {
		return nil, err.Error(), nil
	}
	if failure, err := checkMCPAllowance(ctx, j.CIRepoID, task.Job.Run.WorkflowCommitSHA, actor, j.Server, j.Digest); err != nil || failure != "" {
		return nil, failure, err
	}
	repo, err := repo_model.GetRepositoryByID(ctx, j.RepoID)
	if err != nil {
		return nil, "", err
	}
	if ok, err := hostServes(ctx, runner, repo, actor.ID, actor.ID); err != nil {
		return nil, "", err
	} else if !ok {
		return nil, fmt.Sprintf("Agent host %s no longer runs %s's agents for %s", runner.Name, repo.FullName(), actor.Name), nil
	}
	return task, "", nil
}

// MCPJobEnv answers a host about to start its job's program with the program's environment, the node job's secrets
// filled in, only while its claim holds and the program may start; else the job ends and the host's claim with it.
func MCPJobEnv(ctx context.Context, runner *anorak_model.AgentRunner, id int64, req *agent.MCPClaimRequest) (*agent.MCPEnvResponse, error) {
	j, err := claimedMCPJob(ctx, runner, id, req.ClaimGen, anorak_model.MCPJobClaimed)
	if err != nil {
		return nil, err
	}
	task, failure, err := mcpJobStart(ctx, runner, j)
	if err != nil {
		return nil, err
	}
	var program mcpProgram
	if err := json.Unmarshal([]byte(j.Program), &program); err != nil {
		return nil, err
	}
	var env []pipeline.MCPHeader
	var used []string
	if failure == "" {
		var missing string
		if env, used, missing, err = fillMCPValues(program.Env, func() (map[string]string, error) { return mcpJobSecrets(ctx, j, task) }); err != nil {
			return nil, err
		}
		if missing != "" {
			failure = fmt.Sprintf("%s uses secrets.%s, which this run doesn't have: add it to the code repo's or org's Actions secrets", pipeline.MCPServerPath(j.Server), missing)
		}
	}
	if failure != "" {
		if err := endMCPJobFor(ctx, runner, j, mcpJobOutcome{toolCallResult: toolCallResult{Refused: failure}}); err != nil && !errors.Is(err, errMCPJobFenced) {
			return nil, err
		}
		return nil, errMCPJobFenced
	}
	resp := &agent.MCPEnvResponse{Env: map[string]string{}, Secrets: used}
	for _, v := range env {
		resp.Env[v.Name] = v.Value
	}
	return resp, nil
}

// MCPJobReady takes the host's word that the program started and what it says of the job's tool: the arguments are
// the node's with: checked against the tool's input schema, a write is reserved before the host may call it, and the
// answer says go. Anything else ends the job.
func MCPJobReady(ctx context.Context, runner *anorak_model.AgentRunner, id int64, req *agent.MCPReady) (*agent.MCPGo, error) {
	j, err := claimedMCPJob(ctx, runner, id, req.ClaimGen, anorak_model.MCPJobClaimed)
	if err != nil {
		return nil, err
	}
	refuse := func(format string, args ...any) (*agent.MCPGo, error) {
		if err := endMCPJobFor(ctx, runner, j, mcpJobOutcome{toolCallResult: toolCallResult{Refused: fmt.Sprintf(format, args...)}}); err != nil {
			return nil, err
		}
		return &agent.MCPGo{}, nil
	}
	task, failure, err := mcpJobStart(ctx, runner, j)
	if err != nil {
		return nil, err
	}
	if failure != "" {
		return refuse("%s", failure)
	}
	if agent.MCPJobOp(j.Op) == agent.MCPOpList {
		return mcpJobListed(ctx, runner, j, task, req.Tools)
	}
	serverName, toolName, _ := pipeline.SplitMCPToolName(j.Tool)
	if req.Tool == nil {
		return refuse("%s has no tool %s", serverName, toolName)
	}
	inputs, err := openMCPInputs(j)
	if err != nil {
		return nil, err
	}
	var schema any
	if err := json.Unmarshal(req.Tool.InputSchema, &schema); err != nil {
		return refuse("%s: its input schema can't be read: %v", j.Tool, err)
	}
	args, err := mcpArguments(j.Tool, schema, inputs)
	if err != nil {
		mask, err2 := mcpJobMask(ctx, j, task)
		if err2 != nil {
			return nil, err2
		}
		return refuse("%s", mask(err.Error()))
	}
	write := !req.Tool.ReadOnly
	err = db.WithTx(ctx, func(ctx context.Context) error {
		took, err := affected(db.Exec(ctx, "UPDATE `anorak_mcp_job` SET state = ?, is_write = ? WHERE id = ? AND claim_gen = ? AND state = ? AND claimed_until >= ?",
			anorak_model.MCPJobGo, write, j.ID, j.ClaimGen, anorak_model.MCPJobClaimed, time.Now().UnixMilli()))
		if err != nil {
			return err
		}
		if !took {
			return errMCPJobFenced
		}
		if !write {
			return nil
		}
		runID, err := anorakRunOf(ctx, task.Job.RunID)
		if err != nil {
			return err
		}
		c := &anorak_model.NodeToolCall{ActionsTaskID: j.ActionsTaskID, RepoID: j.RepoID, ActorID: j.ActorID, Tool: j.Tool, RunID: runID}
		res, err := anorak_model.ReserveNodeToolCall(ctx, c)
		if err != nil {
			return err
		}
		if res != c { // an earlier attempt's: what it did can't be told
			return errMCPWriteTaken
		}
		return nil
	})
	if errors.Is(err, errMCPWriteTaken) {
		return refuse("%s may already have run before Anorak stopped, so it isn't repeated", j.Tool)
	}
	if err != nil {
		return nil, err
	}
	pubsub.DefaultBroker.Publish(mcpJobTopic(j.ID), nil)
	return &agent.MCPGo{Go: true, Arguments: args}, nil
}

var errMCPWriteTaken = errors.New("the write is reserved already")

// MCPJobAlive tells a host whether the job it runs is still its own: a node that was cancelled, or a claim that
// lapsed, answers fenced, and the host stops the program.
func MCPJobAlive(ctx context.Context, runner *anorak_model.AgentRunner, id int64, req *agent.MCPClaimRequest) error {
	_, err := claimedMCPJob(ctx, runner, id, req.ClaimGen, anorak_model.MCPJobClaimed, anorak_model.MCPJobGo)
	return err
}

// MCPJobResult ends a job with its host's result, only while the host's claim holds: the call's answer becomes the
// node's outputs as for a server Anorak calls itself, masked again with the node job's secrets; an error before go
// says the program couldn't start or list its tools. Busy gives the job back to the queue.
func MCPJobResult(ctx context.Context, runner *anorak_model.AgentRunner, id int64, res *agent.MCPResult) error {
	j, err := claimedMCPJob(ctx, runner, id, res.ClaimGen, anorak_model.MCPJobClaimed, anorak_model.MCPJobGo)
	if err != nil {
		return err
	}
	if res.Busy {
		if j.State != anorak_model.MCPJobClaimed {
			return agentErr(http.StatusUnprocessableEntity, "invalid", "a job told to go isn't given back")
		}
		took, err := affected(db.Exec(ctx, "UPDATE `anorak_mcp_job` SET state = ?, claimed_until = 0 WHERE id = ? AND claim_gen = ? AND state = ? AND runner_id = ? AND claimed_until >= ?",
			anorak_model.MCPJobQueued, j.ID, j.ClaimGen, j.State, runner.ID, time.Now().UnixMilli()))
		if err == nil && !took {
			err = errMCPJobFenced
		}
		return err
	}
	if (len(res.Result) > 0) == (res.Error != "") || len(res.Result) > 0 && j.State != anorak_model.MCPJobGo {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "a result has the call's answer after go, or an error")
	}
	var task *actions_model.ActionTask
	if !j.Editor {
		if task, err = loadedTask(ctx, j.ActionsTaskID); err != nil {
			return err
		}
	}
	mask, err := mcpJobMask(ctx, j, task)
	if err != nil {
		return err
	}
	out := mcpJobOutcome{Stderr: mask(cutUTF8(res.Stderr, agent.MCPStderrTail))}
	switch {
	case res.Error != "" && j.State == anorak_model.MCPJobClaimed:
		out.Refused = mask(fmt.Sprintf("%s: the program on agent host %s failed: %s", mcpJobSubject(j), runner.Name, res.Error))
	case res.Error != "":
		out.Refused = mask(fmt.Sprintf("%s: the call failed: %s", j.Tool, res.Error))
	default:
		var result mcp.CallToolResult
		if err := json.Unmarshal(res.Result, &result); err != nil {
			out.Refused = mask(fmt.Sprintf("%s: the program's answer can't be read: %v", j.Tool, err))
			break
		}
		out.toolCallResult = mcpCallOutputs(func(format string, args ...any) { out.Logs = append(out.Logs, fmt.Sprintf(format, args...)) }, j.Tool, &result, mask)
		out.Stderr = ""
	}
	if beforeMCPResultWrite != nil {
		beforeMCPResultWrite()
	}
	return endMCPJobFor(ctx, runner, j, out)
}

// beforeMCPResultWrite lets a test act between a result's checks and its write.
var beforeMCPResultWrite func()

// mcpJobSecrets are the secrets a job's program env may use: its node job's, or for the editor's the code repo's.
func mcpJobSecrets(ctx context.Context, j *anorak_model.MCPJob, task *actions_model.ActionTask) (map[string]string, error) {
	if j.Editor {
		repo, err := repo_model.GetRepositoryByID(ctx, j.RepoID)
		if err != nil {
			return nil, err
		}
		return codeRepoSecrets(ctx, repo)
	}
	return secret_model.GetSecretsOfTask(ctx, task, nil)
}

// mcpJobMask hides the secrets the job's program may hold, which its environment holds the ones it uses of.
func mcpJobMask(ctx context.Context, j *anorak_model.MCPJob, task *actions_model.ActionTask) (func(string) string, error) {
	secrets, err := mcpJobSecrets(ctx, j, task)
	if err != nil {
		return nil, err
	}
	values := make([]string, 0, len(secrets))
	for _, v := range secrets { // literal env values are the file's, which anyone reading it sees
		values = append(values, v)
	}
	return builtin.Mask(values...), nil
}

func openMCPInputs(j *anorak_model.MCPJob) (map[string]string, error) {
	plain, err := secret_module.DecryptSecret(setting.SecretKey, j.Inputs)
	if err != nil {
		return nil, err
	}
	inputs := map[string]string{}
	return inputs, json.Unmarshal([]byte(plain), &inputs)
}

// loadedTask is the Actions task with its job, run and repo, as its secrets are read.
func loadedTask(ctx context.Context, id int64) (*actions_model.ActionTask, error) {
	task, err := actions_model.GetTaskByID(ctx, id)
	if err != nil {
		return nil, err
	}
	return task, task.LoadAttributes(ctx)
}

// minutes words a whole number of minutes as people write them.
func minutes(d time.Duration) string {
	if d%time.Minute != 0 {
		return d.String()
	}
	return fmt.Sprintf("%d minutes", d/time.Minute)
}

// mcpJobListed ends a list job with the tools its host listed, masked again; the host gets no go.
func mcpJobListed(ctx context.Context, runner *anorak_model.AgentRunner, j *anorak_model.MCPJob, task *actions_model.ActionTask, tools json.Value) (*agent.MCPGo, error) {
	mask, err := mcpJobMask(ctx, j, task)
	if err != nil {
		return nil, err
	}
	out := mcpJobOutcome{}
	var listed []json.Value
	switch {
	case len(tools) == 0 || string(tools) == "null":
		out.Tools = json.Value("[]")
	case json.Unmarshal(tools, &listed) != nil:
		out.Refused = fmt.Sprintf("%s: agent host %s sent a tool list that can't be read", mcpJobSubject(j), runner.Name)
	case len(listed) > agent.MCPMaxTools:
		out.Refused = fmt.Sprintf("%s lists over %d tools", j.Server, agent.MCPMaxTools)
	default:
		var decoded any
		if err := json.Unmarshal(tools, &decoded); err != nil {
			return nil, err
		}
		if out.Tools, err = json.Marshal(maskValue(decoded, mask)); err != nil {
			return nil, err
		}
	}
	if err := endMCPJobFor(ctx, runner, j, out); err != nil {
		return nil, err
	}
	return &agent.MCPGo{}, nil
}

// mcpEditorJobStart is why the editor's job may not start its program now: the viewer can no longer change the code
// repo's code and Actions, no longer allows exactly this program, or the host no longer runs the repo's agents for them.
func mcpEditorJobStart(ctx context.Context, runner *anorak_model.AgentRunner, j *anorak_model.MCPJob) (string, error) {
	actor, err := user_model.GetUserByID(ctx, j.ActorID)
	if user_model.IsErrUserNotExist(err) {
		return "The person who asked is gone", nil
	} else if err != nil {
		return "", err
	}
	if err := CheckToolActor(actor); err != nil {
		return err.Error(), nil
	}
	repo, err := repo_model.GetRepositoryByID(ctx, j.RepoID)
	if err != nil {
		return "", err
	}
	if ok, err := mcpEditorMayStart(ctx, actor, repo); err != nil || !ok {
		return fmt.Sprintf("%s can no longer change %s's code and Actions", actor.Name, repo.FullName()), err
	}
	if allowed, err := anorak_model.MCPProgramAllowed(ctx, actor.ID, j.CIRepoID, j.Server, j.Digest); err != nil || !allowed {
		return fmt.Sprintf("%s no longer allows %s on the agent host", actor.Name, pipeline.MCPServerPath(j.Server)), err
	}
	if ok, err := hostServes(ctx, runner, repo, actor.ID, actor.ID); err != nil || !ok {
		return fmt.Sprintf("Agent host %s no longer runs %s's agents for %s", runner.Name, repo.FullName(), actor.Name), err
	}
	return "", nil
}

// mcpEditorMayStart reports whether doer may have the editor start a program server with the code repo's secrets:
// people who can change its code and its Actions, as Test connection asks of HTTP servers.
func mcpEditorMayStart(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) (bool, error) {
	if repo.IsArchived {
		return false, nil
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return false, err
	}
	return perm.CanWrite(unit.TypeCode) && perm.CanWrite(unit.TypeActions), nil
}

// listMCPProgram has the code repo's agent host start the program server as the editor's viewer and list its tools,
// waiting in the request, by their bare names, sorted and masked; failure is why it couldn't. The viewer's permissions
// and allowance of exactly this program are checked first, also before a cached list is answered.
func listMCPProgram(ctx context.Context, doer *user_model.User, codeRepo, ciRepo *repo_model.Repository, server *pipeline.MCPServer, cached bool) ([]MCPToolView, string, error) {
	tools, _, failure, err := listMCPProgramOn(ctx, doer, codeRepo, ciRepo, server, cached)
	return tools, failure, err
}

// listMCPProgramOn is listMCPProgram, also naming the agent host it asked.
func listMCPProgramOn(ctx context.Context, doer *user_model.User, codeRepo, ciRepo *repo_model.Repository, server *pipeline.MCPServer, cached bool) (tools []MCPToolView, hostName, failure string, err error) {
	file := pipeline.MCPServerPath(server.Name)
	if doer == nil {
		return nil, "", fmt.Sprintf("Only people who can change %s's code and Actions can list a program's tools", codeRepo.FullName()), nil
	}
	if ok, err := mcpEditorMayStart(ctx, doer, codeRepo); err != nil || !ok {
		return nil, "", fmt.Sprintf("Only people who can change %s's code and Actions can list a program's tools", codeRepo.FullName()), err
	}
	if allowed, err := anorak_model.MCPProgramAllowed(ctx, doer.ID, ciRepo.ID, server.Name, server.ProgramDigest()); err != nil || !allowed {
		return nil, "", file + " starts a program on the agent host that you haven't allowed as it reads here: allow it on its page, after saving any change to it", err
	}
	host, failure, err := mcpProgramHost(ctx, codeRepo, doer, file, true)
	if err != nil || failure != "" {
		return nil, "", failure, err
	}
	env, values, missing, err := fillMCPValues(server.Env, func() (map[string]string, error) { return codeRepoSecrets(ctx, codeRepo) })
	if err != nil {
		return nil, "", "", err
	} else if missing != "" {
		return nil, "", missingMCPSecret(file, missing, codeRepo), nil
	}
	mask := builtin.Mask(values...)
	filled := map[string][]string{}
	for _, v := range env {
		filled[v.Name] = []string{v.Value}
	}
	key := mcpCacheKey(codeRepo.ID, fmt.Sprintf("program\x00%d\x00%s", doer.ID, server.ProgramDigest()), filled)
	if cached {
		if tools, ok := mcpToolCache.Get(key); ok {
			return tools, host.Name, "", nil
		}
	}
	if !AgentHostOnline(host) {
		return nil, "", fmt.Sprintf("%s's agent host %s is offline: its tools can be listed once it's back", codeRepo.FullName(), host.Name), nil
	}
	row, err := newMCPListJob(host, codeRepo, doer, ciRepo.ID, server, nil, mcpEditorPickup)
	if err != nil {
		return nil, "", "", err
	}
	row.Editor = true
	if err := db.Insert(ctx, row); err != nil {
		return nil, "", "", err
	}
	defer func() {
		if _, err := db.DeleteByID[anorak_model.MCPJob](context.WithoutCancel(ctx), row.ID); err != nil {
			log.Error("%s delete the editor's MCP job %d: %v", logPrefix, row.ID, err)
		}
	}()
	out, err := awaitMCPJob(ctx, row, host, mcpWait{log: func(string, ...any) {}, cancels: func(context.Context) bool { return true }})
	if errors.Is(err, errMCPWaitCancelled) {
		return nil, "", "The request ended before the agent host answered", nil
	} else if err != nil {
		return nil, "", "", err
	}
	if out.Refused != "" {
		if out.Stderr != "" {
			return nil, "", mask(out.Refused + "\n" + out.Stderr), nil
		}
		return nil, "", mask(out.Refused), nil
	}
	var listed []*mcp.Tool
	if err := json.Unmarshal(out.Tools, &listed); err != nil {
		return nil, "", fmt.Sprintf("%s: the tools agent host %s listed can't be read: %v", file, host.Name, err), nil
	}
	for _, t := range listed {
		if v, ok := mcpToolView(t, mask); ok {
			tools = append(tools, v)
		}
	}
	slices.SortFunc(tools, func(a, b MCPToolView) int { return strings.Compare(a.Name, b.Name) })
	if cached {
		mcpToolCache.Add(key, tools)
	}
	return tools, host.Name, "", nil
}
