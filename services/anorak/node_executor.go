// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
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
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/timeutil"
	actions_service "gitea.dev/services/actions"
	"gitea.dev/services/anorak/builtin"
	"gitea.dev/services/pubsub"
)

// NodePollInterval is how often a waiting agent node reads its task when no live update comes. Tests shorten it.
var NodePollInterval = 5 * time.Second

// nodeExecutor runs a pipeline's agent nodes and prompt nodes
// as node tasks in the run's code repo. Each Actions task first
// reserves its node task: the person it runs as and its deadline are fixed then, so a retry, a restart or a changed
// Run as never starts a second one.
type nodeExecutor struct {
	readCIFile ciFileReader // nil reads the run's CI repo
}

// promptExecutor runs prompt nodes; nodeExecutor resumes and sweeps their node tasks, which share its table.
type promptExecutor struct{}

func (promptExecutor) Run(stop context.Context, job *builtin.Job) (builtin.Result, error) {
	return nodeExecutor{}.Run(stop, job)
}

// PromptNodeTimeout is how long a prompt node may take by default, from its reservation to its answer.
const PromptNodeTimeout = 5 * time.Minute

// agentNode is an agent or prompt node's with:, read.
type agentNode struct {
	model    agent.AIModel
	prompt   string
	turn     agent.NodeTurn
	timeout  time.Duration
	failIf   string
	explain  bool
	summary  bool // no outputs listed, so it returns summary
	unlisted bool // a prompt node's task, which only its run links to unless chat: true
}

func readNode(kind pipeline.Kind, in map[string]string) (*agentNode, error) {
	n := &agentNode{model: agent.AIModel{Engine: in["engine"], Model: in["model"], Effort: in["effort"]}, prompt: in["prompt"], failIf: strings.TrimSpace(in["fail-if"])}
	if n.model.Engine == "" || strings.TrimSpace(n.prompt) == "" {
		return nil, fmt.Errorf("a %s node needs an engine and a prompt", kind)
	}
	if server := strings.TrimSpace(in["model-server"]); server != "" {
		n.model.Server, n.model.ServerSource = server, cmp.Or(strings.TrimSpace(in["model-server-source"]), agent.ServerOwn)
		if !n.model.Valid() {
			return nil, errors.New("model-server names a model server and a model of it, own or admin by model-server-source, with no effort")
		}
	}
	if kind == pipeline.KindPrompt {
		for _, name := range []string{"tools", "max-turns", "secrets"} { // the agent node's, which a prompt node never gets
			if strings.TrimSpace(in[name]) != "" {
				return nil, fmt.Errorf("%s isn't an input of anorak/prompt@v1: a prompt node has no tools, turns or secrets", name)
			}
		}
		n.turn = agent.NodeTurn{NoWorkspace: true, MaxTurns: 1}
		n.timeout = PromptNodeTimeout
		chat, err := readBool(in, "chat")
		if err != nil {
			return nil, err
		}
		n.unlisted = !chat
		if s := strings.TrimSpace(in["timeout"]); s != "" {
			v, err := time.ParseDuration(s)
			if err != nil || v <= 0 || v > pipeline.MaxPromptTimeout {
				return nil, errors.New("timeout must be a duration like 5m, at most 15m")
			}
			n.timeout = v
		}
	} else if err := readAgentBudget(n, in); err != nil {
		return nil, err
	}
	lines, bad := pipeline.OutputLines(in["outputs"])
	if len(bad) > 0 {
		return nil, fmt.Errorf("outputs: %q isn't name: type", bad[0])
	}
	n.summary = len(lines) == 0
	var err error
	if n.explain, err = readBool(in, "explain"); err != nil {
		return nil, err
	}
	if n.explain {
		if i := slices.IndexFunc(lines, func(l [2]string) bool { return l[0] == pipeline.ExplainOutput }); i >= 0 && lines[i][1] != "text" {
			return nil, errors.New("explain returns reason as text: make your reason output text, or rename it")
		}
	}
	for _, l := range pipeline.Returned(lines, in["explain"]) {
		n.turn.Outputs = append(n.turn.Outputs, agent.NodeOutput{Name: l[0], Type: agent.NodeOutputType(l[1])})
	}
	return n, nil
}

// readBool reads a written-out true or false input; empty is false.
func readBool(in map[string]string, name string) (bool, error) {
	switch strings.TrimSpace(in[name]) {
	case "", "false":
		return false, nil
	case "true":
		return true, nil
	}
	return false, fmt.Errorf("%s must be true or false", name)
}

func readAgentBudget(n *agentNode, in map[string]string) error {
	if strings.TrimSpace(in["secrets"]) != "" {
		return errors.New("secrets: agent nodes can't read secrets yet")
	}
	n.turn.Tools = pipeline.ListItems(in["tools"])
	n.turn.MaxTurns = 30
	if s := strings.TrimSpace(in["max-turns"]); s != "" {
		v, err := strconv.Atoi(s)
		if err != nil || v < 1 || v > agent.MaxNodeTurns {
			return fmt.Errorf("max-turns must be a whole number from 1 to %d", agent.MaxNodeTurns)
		}
		n.turn.MaxTurns = v
	}
	n.timeout = 20 * time.Minute
	if s := strings.TrimSpace(in["timeout"]); s != "" {
		v, err := time.ParseDuration(s)
		if err != nil || v <= 0 {
			return errors.New("timeout must be a duration like 20m")
		}
		n.timeout = v
	}
	return nil
}

// nodeFile is the pipeline file the job is in: the file its caller job calls, else the run's own.
func nodeFile(ctx context.Context, job *actions_model.ActionRunJob) (string, error) {
	if job.ParentJobID == 0 {
		return job.Run.WorkflowID, nil
	}
	parent, err := actions_model.GetRunJobByRunAndID(ctx, job.RunID, job.ParentJobID)
	if err != nil {
		return "", err
	}
	ref, err := actions_service.ResolveUses(ctx, parent.CallUses)
	if err != nil {
		return "", err
	}
	return ref.Path, nil
}

func nodeFailed(job *builtin.Job, format string, args ...any) (builtin.Result, error) {
	job.Log(format, args...)
	return builtin.Result{Status: actions_model.StatusFailure}, nil
}

// runAsFailure turns a NodeRunAsError or an agent command's refusal into the node's failure; other errors stay errors.
func runAsFailure(job *builtin.Job, err error) (builtin.Result, error) {
	var runAs *NodeRunAsError
	var refused *AgentError
	switch {
	case errors.As(err, &runAs):
		return nodeFailed(job, "%s", runAs.Message)
	case errors.As(err, &refused) && refused.Status < http.StatusInternalServerError:
		return nodeFailed(job, "The node's task couldn't start: %s", refused.Msg)
	}
	return builtin.Result{}, err
}

func (e nodeExecutor) Run(stop context.Context, job *builtin.Job) (builtin.Result, error) {
	ctx := context.WithoutCancel(stop)
	n, err := readNode(job.Kind, job.Inputs)
	if err != nil {
		return nodeFailed(job, "%v", err)
	}
	if len(n.turn.Outputs) > agent.MaxNodeOutputs {
		return nodeFailed(job, "%s", pipeline.ReturnsLimit(n.explain))
	}
	run := job.Run
	if run.Repo == nil {
		if run.Repo, err = repo_model.GetRepositoryByID(ctx, run.RepoID); err != nil {
			return builtin.Result{}, err
		}
	}
	n.turn.Commit = run.CommitSHA
	if agent.ValidPullRef(run.Ref) {
		n.turn.PullRef = run.Ref
	}
	if err := n.turn.Check(); err != nil {
		return nodeFailed(job, "%v", err)
	}
	file, err := nodeFile(ctx, job.Task.Job)
	if err != nil {
		return builtin.Result{}, err
	}

	res, err := anorak_model.GetNodeTask(ctx, job.Task.ID)
	if err != nil {
		return builtin.Result{}, err
	}
	if res == nil {
		actor, err := NodeActor(ctx, run, file, job.Task.Job.JobID)
		if err == nil {
			err = CheckNodeActor(ctx, actor, run.Repo, n.model)
		}
		if err == nil {
			err = checkNodeHost(ctx, run.Repo, actor.ID, &n.turn)
		}
		if err != nil {
			return runAsFailure(job, err)
		}
		snapshot, failure, err := snapshotMCPTools(ctx, e.readCIFile, run, job.Task, n.turn, actor, &mcpPrograms{stop: stop, job: job, actor: actor})
		if errors.Is(err, errMCPWaitCancelled) {
			return builtin.Result{Status: actions_model.StatusCancelled}, nil
		} else if err != nil {
			return builtin.Result{}, err
		}
		if failure != "" {
			return nodeFailed(job, "%s", failure)
		}
		runContext, err := nodeRunContext(ctx, job.Task.Job, run, actor, file, agent.MaxFieldBytes-len(nodePrompt(n, ""))-len(runSeparator))
		if err != nil {
			return builtin.Result{}, err
		}
		res, err = anorak_model.ReserveNodeTask(ctx, &anorak_model.NodeTask{
			ActionsTaskID: job.Task.ID, RepoID: run.Repo.ID, ActorID: actor.ID, DeadlineUnix: ceilUnix(time.Now().Add(n.timeout)), MCPTools: snapshot, RunContext: runContext,
		})
		if err != nil {
			return builtin.Result{}, err
		}
	}
	n.turn.MCPTools = res.MCPTools // as described when the node first started, also after a restart
	deadline := res.DeadlineUnix.AsTime()

	if res.AgentTaskIndex == 0 {
		if slices.ContainsFunc(n.turn.Tools, func(t string) bool {
			return pipeline.IsMCPToolName(t) && nodeMCPTool(&n.turn, agent.NodeMCPEngineName(t)) == nil
		}) {
			return nodeFailed(job, "The node's MCP tools weren't described when it started: run it again")
		}
		index, err := createdNodeTask(ctx, run.Repo, res)
		if err != nil {
			return builtin.Result{}, err
		}
		if index == 0 {
			r, started, err := startReservedTask(stop, job, run, res, n, file, deadline)
			if started == nil { // the reservation stays open: the sweep stops a task an earlier attempt still creates
				return r, err
			}
			index = started.Index
		}
		if err := anorak_model.SetNodeTaskIndex(ctx, res.ID, index); err != nil {
			return builtin.Result{}, err
		}
		res.AgentTaskIndex = index
		job.Log("Runs in task %s", builtin.Plain(fmt.Sprintf("%s/agents/%d", run.Repo.HTMLURL(), index)))
	}
	return waitNodeTask(stop, job, run.Repo, res, n, deadline)
}

// startReservedTask creates the reserved node task, as the person the reservation names. Without a task, the result
// is the node's.
func startReservedTask(stop context.Context, job *builtin.Job, run *actions_model.ActionRun, res *anorak_model.NodeTask, n *agentNode, file string, deadline time.Time) (builtin.Result, *AgentCommandResult, error) {
	actor, err := user_model.GetUserByID(context.WithoutCancel(stop), res.ActorID)
	if user_model.IsErrUserNotExist(err) {
		r, err := nodeFailed(job, "The person this node runs as is gone")
		return r, nil, err
	} else if err != nil {
		return builtin.Result{}, nil, err
	}
	job.Log("Runs as %s", builtin.Plain(actor.Name))
	prompt := nodePrompt(n, res.RunContext)
	start := NodeStart{Turn: n.turn, Origin: agent.NodeOrigin{RunID: run.ID, JobID: job.Task.JobID, Unlisted: n.unlisted}}
	title := fmt.Sprintf("%s · %s", job.Task.Job.Name, file)
	for {
		if stop.Err() != nil {
			return builtin.Result{}, nil, stop.Err()
		}
		if !time.Now().Before(deadline) {
			r, err := nodeFailed(job, "The node ran out of time before its task started")
			return r, nil, err
		}
		started, err := StartNodeTask(context.WithoutCancel(stop), actor, run.Repo, title, prompt, n.model, start, nodeTaskKey(res))
		if err == nil {
			return builtin.Result{}, started, nil
		}
		if !errors.Is(err, errInProgress) {
			r, err := runAsFailure(job, err)
			return r, nil, err
		}
		select { // an earlier attempt's claim on the key is still held
		case <-stop.Done():
		case <-time.After(min(NodePollInterval, time.Until(deadline))):
		}
	}
}

// ceilUnix is t in the whole seconds a deadline is stored in, rounded up so a node never gets less than its timeout.
func ceilUnix(t time.Time) timeutil.TimeStamp {
	if t.Nanosecond() > 0 {
		return timeutil.TimeStamp(t.Unix() + 1)
	}
	return timeutil.TimeStamp(t.Unix())
}

func nodeTaskKey(res *anorak_model.NodeTask) string {
	return fmt.Sprintf("node:%d", res.ActionsTaskID)
}

// createdNodeTask is the task an earlier attempt created for the reservation without storing it, as its receipt
// records it, else 0.
func createdNodeTask(ctx context.Context, repo *repo_model.Repository, res *anorak_model.NodeTask) (int64, error) {
	key := commandKey(&user_model.User{ID: res.ActorID}, repo, "create", AgentCommand{Op: OpCreate, IdempotencyKey: nodeTaskKey(res)})
	receipt := &anorak_model.AgentReceipt{}
	if has, err := db.GetEngine(ctx).Where("client_key = ?", key).Get(receipt); err != nil || !has || receipt.TaskIndex == 0 {
		return 0, err
	}
	if _, has, err := anorak_model.GetAgentTask(ctx, repo.ID, receipt.TaskIndex); err != nil || !has {
		return 0, err
	}
	return receipt.TaskIndex, nil
}

// checkNodeHost fails a node whose actor's agent host in the code repo doesn't run node turns, or for a prompt node,
// turns with no workspace, or doesn't offer the node's MCP tools.
func checkNodeHost(ctx context.Context, repo *repo_model.Repository, actorID int64, turn *agent.NodeTurn) error {
	host, err := hostFor(ctx, repo, actorID)
	if err != nil || host == nil {
		return err // CheckNodeActor has told a repo without one
	}
	if !slices.Contains(host.Capabilities.Extensions, agent.ExtensionNodeTurns) {
		return runAsErr("%s's agent host can't run agent nodes: update the agent host", repo.FullName())
	}
	if turn.NoWorkspace && !slices.Contains(host.Capabilities.Extensions, agent.ExtensionPromptNodes) {
		return runAsErr("%s's agent host can't run prompt nodes: update the agent host", repo.FullName())
	}
	if slices.ContainsFunc(turn.Tools, pipeline.IsMCPToolName) && !slices.Contains(host.Capabilities.Extensions, agent.ExtensionNodeMCPTools) {
		return runAsErr("%s's agent host can't offer MCP tools to agent nodes: update the agent host", repo.FullName())
	}
	if nodeNeedsToolSet(turn) && !slices.Contains(host.Capabilities.Extensions, agent.ExtensionNodeToolSet) {
		return runAsErr("%s's agent host can't offer the node's tools: update the agent host", repo.FullName())
	}
	return nil
}

// nodeNeedsToolSet reports whether the node lists a tool of the set that a host without ExtensionNodeToolSet doesn't
// know, and so wouldn't offer.
func nodeNeedsToolSet(turn *agent.NodeTurn) bool {
	return turn != nil && slices.ContainsFunc(turn.Tools, func(name string) bool {
		return slices.Contains(agent.NodeTools, name) && !slices.Contains(agent.PipelineNodeTools, name) && !slices.Contains(agent.NodeToolsBeforeToolSet, name)
	})
}

const runSeparator = "\n\n---\n"

// nodePrompt is the node's prompt, then the run it's part of, then how to answer.
func nodePrompt(n *agentNode, runContext string) string {
	var b strings.Builder
	b.WriteString(strings.TrimRight(n.prompt, "\n"))
	if runContext != "" {
		b.WriteString(runSeparator)
		b.WriteString(runContext)
	}
	if n.turn.NoWorkspace {
		b.WriteString("\n\n---\nYou're a node of a pipeline run, with no one to answer questions, no files and no tool but submit_outputs. Answer by calling submit_outputs once with ")
	} else {
		b.WriteString("\n\n---\nYou're a node of a pipeline run, with no one to answer questions. When you're done, call submit_outputs once with ")
	}
	for i, o := range n.turn.Outputs {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%s (%s)", o.Name, o.Type)
	}
	b.WriteString(". That call is your answer: the pipeline reads nothing else.")
	if n.summary {
		b.WriteString(" summary is a few sentences on what you did.")
	}
	if n.explain {
		b.WriteString(" reason is a sentence or two on why you answered as you did.")
	}
	return b.String()
}

// waitNodeTask waits for the node's task to end, or stops it when the node is cancelled or runs out of time. When
// Anorak shuts down it leaves the task running, for the next start to resume.
func waitNodeTask(stop context.Context, job *builtin.Job, repo *repo_model.Repository, res *anorak_model.NodeTask, n *agentNode, deadline time.Time) (builtin.Result, error) {
	ctx := context.WithoutCancel(stop)
	updates, unsubscribe := pubsub.DefaultBroker.Subscribe(AgentTaskTopic(repo.ID, res.AgentTaskIndex))
	defer unsubscribe()
	poll := time.NewTicker(NodePollInterval)
	defer poll.Stop()
	timeout := time.NewTimer(time.Until(deadline))
	defer timeout.Stop()
	ended := func(r builtin.Result, err error) (builtin.Result, error) {
		if err == nil {
			err = anorak_model.SetNodeTaskDone(ctx, res.ID)
		}
		return r, err
	}
	for {
		if r, done, err := nodeTaskResult(ctx, job, repo, res, n, deadline); err != nil || done {
			return ended(r, err)
		}
		select {
		case <-stop.Done():
			if !builtin.Cancelled(stop) {
				return builtin.Result{}, stop.Err()
			}
			return ended(builtin.Result{Status: actions_model.StatusCancelled}, stopNodeTask(ctx, repo, res.AgentTaskIndex))
		case <-timeout.C:
			if err := stopNodeTask(ctx, repo, res.AgentTaskIndex); err != nil {
				return builtin.Result{}, err
			}
			return ended(nodeFailed(job, "The node ran out of time and was stopped"))
		case <-poll.C:
		case <-updates:
		}
	}
}

// nodeTaskResult reads the node's task, done once it ended: with its outputs, checked and put through fail-if, when it
// ended by the deadline.
func nodeTaskResult(ctx context.Context, job *builtin.Job, repo *repo_model.Repository, res *anorak_model.NodeTask, n *agentNode, deadline time.Time) (builtin.Result, bool, error) {
	task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, res.AgentTaskIndex)
	if err != nil {
		return builtin.Result{}, false, err
	}
	if !has {
		r, err := nodeFailed(job, "The node's task is gone")
		return r, true, err
	}
	if task.Status == agent.StatusFailed || task.Status == agent.StatusIdle || task.Status == agent.StatusDone {
		if msg, err := nodeConnFailed(ctx, res, task); err != nil {
			return builtin.Result{}, false, err
		} else if msg != "" {
			r, err := nodeFailed(job, "%s", msg)
			return r, true, err
		}
	}
	switch task.Status {
	case agent.StatusFailed:
		r, err := nodeFailed(job, "The node's agent failed: %s", nodeFailReason(task.FailReason, n))
		return r, true, err
	case agent.StatusStopped:
		r, err := nodeFailed(job, "The node's task was stopped")
		return r, true, err
	case agent.StatusIdle, agent.StatusDone:
		if task.StatusSince.AsTime().After(deadline) { // as after a restart past the deadline
			r, err := nodeFailed(job, "The node ran out of time before its agent answered")
			return r, true, err
		}
	default:
		return builtin.Result{}, false, nil
	}
	turn, has, err := anorak_model.GetAgentTurn(ctx, task.TurnID)
	if err != nil {
		return builtin.Result{}, false, err
	}
	if !has || turn.Outputs == nil {
		r, err := nodeFailed(job, "The node's agent returned no outputs")
		return r, true, err
	}
	r, err := nodeOutputs(job, n, turn.Outputs)
	return r, true, err
}

// nodeConnFailed is why the node fails for its person's MCP connection, as a lease call of the attempt that ended the
// turn recorded it; "" when none did, as when a retry took over from the attempt that did.
func nodeConnFailed(ctx context.Context, res *anorak_model.NodeTask, task *anorak_model.AgentTask) (string, error) {
	cur, err := anorak_model.GetNodeTask(ctx, res.ActionsTaskID)
	if err != nil || cur == nil || cur.ConnFailed == "" {
		return "", err
	}
	lease, has, err := anorak_model.GetAgentLease(ctx, task.ID)
	if err != nil || !has || lease.AttemptID != cur.ConnAttempt || lease.Gen != cur.ConnGen {
		return "", err
	}
	return cur.ConnFailed, nil
}

func nodeFailReason(reason string, n *agentNode) string {
	switch reason {
	case "node_unsupported":
		return "its agent host can't run this node safely: update the agent host"
	case "turns_spent":
		return fmt.Sprintf("it used up its %d turns (max-turns)", n.turn.MaxTurns)
	case "effort_unsupported":
		return "its agent host doesn't offer the effort " + n.model.Effort
	case agent.FailFreeModelsRefused:
		return "the engine's free models don't run pipeline nodes: give the node a model of a provider its person signed in to, or a model-server"
	}
	return reason
}

// nodeOutputs passes the outputs on as Actions outputs, after checking them against the node's outputs and its fail-if.
func nodeOutputs(job *builtin.Job, n *agentNode, raw map[string]json.Value) (builtin.Result, error) {
	if err := n.turn.CheckOutputs(raw); err != nil {
		r, failErr := nodeFailed(job, "The node's agent returned outputs that don't match its outputs: %v", err)
		var reason string
		if n.explain && json.Unmarshal(raw[pipeline.ExplainOutput], &reason) == nil {
			logReason(job, reason)
		}
		return r, failErr
	}
	typed := make(map[string]any, len(raw))
	outputs := make(map[string]string, len(raw))
	for k, v := range raw {
		var val any
		if err := json.Unmarshal(v, &val); err != nil {
			return builtin.Result{}, err
		}
		typed[k] = val
		if s, ok := val.(string); ok {
			outputs[k] = s
		} else {
			outputs[k] = string(v)
		}
	}
	result := builtin.Result{Status: actions_model.StatusSuccess, Outputs: outputs}
	if n.failIf == "" {
		return result, nil
	}
	failed, err := job.Condition(n.failIf, typed)
	if err != nil {
		job.Log("fail-if: %v", err)
		result.Status = actions_model.StatusFailure
	} else if failed {
		job.Log("fail-if is true: %s", n.failIf)
		result.Status = actions_model.StatusFailure
	}
	if reason, ok := typed[pipeline.ExplainOutput].(string); ok && n.explain && result.Status == actions_model.StatusFailure {
		logReason(job, reason)
	}
	return result, nil
}

// logReason prints the reason explain: true asked for, under the line saying why the node failed.
func logReason(job *builtin.Job, reason string) {
	if reason = strings.TrimSpace(reason); reason != "" {
		job.Log("Why: %s", reason)
	}
}

// stopNodeTask stops the node's task, if it still runs, for its pipeline run: the run's cancel or the node's timeout.
// It's the system's stop, so it works also when the person it runs as has lost access since.
func stopNodeTask(ctx context.Context, repo *repo_model.Repository, index int64) error {
	_, err := appendAgentTask(ctx, repo, index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil || !task.Status.IsActive() {
			return &writePlan{done: true}, nil
		}
		return &writePlan{events: stopEvents(task, "pipeline")}, nil
	})
	return err
}

// Resumes reports whether the Actions task has a node task to wait on again.
func (nodeExecutor) Resumes(ctx context.Context, task *actions_model.ActionTask) (bool, error) {
	res, err := anorak_model.GetNodeTask(ctx, task.ID)
	return res != nil, err
}

// Sweep stops the node tasks whose Actions task ended while no one waited on them, as when a cleaner ended it while
// Anorak was down. It leaves those the runner owns, whose executor stops its own task.
func (nodeExecutor) Sweep(ctx context.Context, owned func(actionsTaskID int64) bool) {
	left, err := anorak_model.NodeTasksLeftRunning(ctx)
	if err != nil {
		log.Error("Anorak agent nodes: sweep: %v", err)
		return
	}
	for _, res := range left {
		if owned(res.ActionsTaskID) {
			continue
		}
		if err := sweepNodeTask(ctx, res); err != nil {
			log.Error("Anorak agent nodes: stop the task of Actions task %d: %v", res.ActionsTaskID, err)
		}
	}
}

func sweepNodeTask(ctx context.Context, res *anorak_model.NodeTask) error {
	repo, err := repo_model.GetRepositoryByID(ctx, res.RepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return anorak_model.SetNodeTaskDone(ctx, res.ID)
	} else if err != nil {
		return err
	}
	index := res.AgentTaskIndex
	if index == 0 {
		if index, err = createdNodeTask(ctx, repo, res); err != nil {
			return err
		}
	}
	if index != 0 {
		if err := stopNodeTask(ctx, repo, index); err != nil {
			return err
		}
	}
	return anorak_model.SetNodeTaskDone(ctx, res.ID)
}
