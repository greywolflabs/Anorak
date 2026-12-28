// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// dispatchScan is how many queued turns a poll reads at a time, oldest first.
var dispatchScan = 32

var (
	// ErrNoAgentWork is a poll's answer when no queued turn is for the runner.
	ErrNoAgentWork  = errors.New("no agent work")
	errNoCapacity   = errors.New("no capacity")
	errNotForRunner = errors.New("not for this runner")
)

// beforeDispatchGrant lets a test change a task between dispatch choosing it and granting it.
var beforeDispatchGrant func()

// DispatchAgentTurn leases the oldest queued turn a polling host may run, reading the queue page by page until one
// fits or it ends. A host runs the turns of the repos that use it, for the people its fresh report maps, each on the
// credential owner's own connection on it for the turn's engine and login.
func DispatchAgentTurn(ctx context.Context, runner *anorak_model.AgentRunner) (*agent.Lease, error) {
	fresh, has, err := db.GetByID[anorak_model.AgentRunner](ctx, runner.ID) // the caller's copy may predate a retirement
	if err != nil {
		return nil, err
	}
	if !has || !fresh.Active() || time.Since(runner.UsersUnix.AsTime()) >= hostUsersFresh {
		return nil, ErrNoAgentWork
	}
	work, err := hostWork(ctx, fresh)
	if err != nil {
		return nil, err
	}
	var lastUpdated, lastID int64
	for {
		var tasks []*anorak_model.AgentTask
		if err := db.GetEngine(ctx).Where("status = ? AND pending_stop = '' AND damaged = ?", agent.StatusQueued, false).
			And(work).
			And("updated_unix > ? OR (updated_unix = ? AND id > ?)", lastUpdated, lastUpdated, lastID).
			OrderBy("updated_unix, id").Limit(dispatchScan).Find(&tasks); err != nil {
			return nil, err
		}
		for _, task := range tasks {
			lease, err := dispatchTask(ctx, runner, task)
			if _, refused := errors.AsType[*AgentError](err); refused || errors.Is(err, errNoCapacity) || errors.Is(err, errNotForRunner) {
				continue // another process took it, or it can't run here yet; it stays queued
			}
			return lease, err
		}
		if len(tasks) < dispatchScan {
			return nil, ErrNoAgentWork
		}
		last := tasks[len(tasks)-1]
		lastUpdated, lastID = int64(last.UpdatedUnix), last.ID
	}
}

// hostWork selects the tasks a host runs, by their columns, as hostFor places them: those of the repos that use it,
// or for a person's host, of the repos whose agents run in each person's own, of the people it maps.
func hostWork(ctx context.Context, runner *anorak_model.AgentRunner) (builder.Cond, error) {
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil {
		return nil, err
	}
	repos := anorak_model.HostRepos(instance, runner.ID)
	if IsPersonHost(runner) {
		repos = anorak_model.PersonalRepos(instance)
	}
	people := builder.In("driver_id", builder.Select("user_id").From("anorak_agent_host_user").Where(builder.Eq{"host_id": runner.ID}))
	if only, ok := hostOnlyMaps(runner, instance); ok {
		people = builder.And(people, builder.Eq{"driver_id": only})
	}
	return builder.And(repos, people), nil
}

// Why a host can't run a queued task's turn, as dispatch and Home both read it.
const (
	PausedNoHost         = "no_host"
	PausedNoOwnHost      = "no_own_host" // the repo runs agents in each person's own host, and the driver has none yet
	PausedHostOffline    = "host_offline"
	PausedHostCantRun    = "host_cant_run"    // not the turn's engine and login, its program missing or too old, or not its review turns or fixes
	PausedNotMapped      = "not_mapped"       // its latest report doesn't list the driver
	PausedOwnerNotMapped = "owner_not_mapped" // nor the turn's credential owner, someone else
	PausedNotSignedIn    = "not_signed_in"    // the credential owner has no connected sign-in for the turn's engine and login
	PausedNoServer       = "no_server"        // nor the turn's model server of theirs, set up for its engine
	PausedServerKey      = "server_key"       // the key of the turn's model server can't be read
	PausedForbidden      = "forbidden"        // the driver may no longer run the repo's agents
	PausedUpgrading      = "upgrading"        // an upgrade waits for people's turns to end before it restarts their hosts
	PausedHostTooOld     = "host_too_old"     // a same-files chat, which the host doesn't run
)

// dispatchEligible finds the connection a host would run the task's turn on: the turn's credential owner's, on this
// host, for the turn's engine and login, with the host still the repo's, mapping the credential owner, and the driver
// still allowed to run agents on the repo.
func dispatchEligible(ctx context.Context, runner *anorak_model.AgentRunner, repo *repo_model.Repository, task *anorak_model.AgentTask) (*anorak_model.AgentConnection, error) {
	turn, has, err := anorak_model.GetAgentTurn(ctx, task.TurnID)
	if err != nil || !has {
		return nil, cmp.Or(err, errNotForRunner)
	}
	conn, reason, err := placement(ctx, runner, repo, task, turn)
	if err == nil && reason != "" {
		err = errNotForRunner
	}
	return conn, err
}

// placement is the connection the driver's host in the repo would run the task's turn on, or the reason it can't (a
// Paused* code); a turn that changed hands, or a host that isn't the driver's there, is errNotForRunner. Capacity is
// left to dispatch: a host that is only busy doesn't pause a task.
func placement(ctx context.Context, runner *anorak_model.AgentRunner, repo *repo_model.Repository, task *anorak_model.AgentTask, turn *anorak_model.AgentTurn) (*anorak_model.AgentConnection, string, error) {
	id := turn.Identity
	if id.DriverID != task.DriverID {
		return nil, "", errNotForRunner
	}
	host, err := hostFor(ctx, repo, task.DriverID) // read fresh, as the checks after it want
	if err != nil || host == nil || host.ID != runner.ID {
		return nil, "", cmp.Or(err, errNotForRunner)
	}
	if !host.Active() || !AgentHostOnline(host) { // before its capabilities, which a host that never reported lacks
		return nil, PausedHostOffline, nil
	}
	if draining, err := personHostDraining(ctx, host); err != nil {
		return nil, "", err
	} else if draining {
		return nil, PausedUpgrading, nil
	}
	onServer := id.Login == agent.LoginModelServer
	if !onServer && !host.Capabilities.Supports(id.Engine, id.Login) || onServer && !host.Capabilities.RunsModelServers(id.Engine) || host.Capabilities.Problem(id.Engine) != "" ||
		turn.Mode == agent.PhaseReview && !slices.Contains(host.Capabilities.Extensions, agent.ExtensionReviewTurns) ||
		pullTurn(turn) && !slices.Contains(host.Capabilities.Extensions, agent.ExtensionPullReviews) ||
		turn.Mode == agent.PhaseNode && !slices.Contains(host.Capabilities.Extensions, agent.ExtensionNodeTurns) ||
		turn.Mode == agent.PhaseNode && (turn.Node == nil || turn.Node.NoWorkspace && !slices.Contains(host.Capabilities.Extensions, agent.ExtensionPromptNodes)) || // an older host would clone for it
		turn.Mode == agent.PhaseNode && len(turn.Node.MCPTools) > 0 && !slices.Contains(host.Capabilities.Extensions, agent.ExtensionNodeMCPTools) ||
		turn.Mode == agent.PhaseNode && nodeNeedsToolSet(turn.Node) && !slices.Contains(host.Capabilities.Extensions, agent.ExtensionNodeToolSet) ||
		turn.Mode == agent.PhaseNode && slices.ContainsFunc(turn.Node.MCPTools, func(t agent.NodeMCPTool) bool { return t.Program != nil }) && !slices.Contains(host.Capabilities.Extensions, agent.ExtensionNodeMCPPrograms) ||
		turn.Fix != nil && !slices.Contains(host.Capabilities.Extensions, agent.ExtensionReviewFixes) ||
		task.PublishAttempt != "" && turn.Mode == agent.PhaseBuild && !slices.Contains(host.Capabilities.Extensions, agent.ExtensionPublishAnswer) || // an older host has no answer_push
		turnInstructions(turn) != "" && !slices.Contains(host.Capabilities.Extensions, agent.ExtensionAgentInstructions) {
		return nil, PausedHostCantRun, nil
	}
	if task.WorkspaceMode == agent.WorkspaceSameFiles && !hostRunsSameFiles(host) { // it would run the chat with no branch to push to
		return nil, PausedHostTooOld, nil
	}
	if b, err := taskReposBlocker(ctx, repo, task, turn, host); err != nil || b != nil {
		return nil, cmp.Or(b, &RepoBlocker{}).Code, err
	}
	if listed, err := hostLists(ctx, host, task.DriverID); err != nil || !listed { // as dispatch's scan asks
		return nil, PausedNotMapped, err
	}
	if id.CredentialOwnerID != task.DriverID {
		if IsPersonHost(host) { // its owner's turns only, on their own sign-ins
			return nil, PausedOwnerNotMapped, nil
		}
		if listed, err := hostLists(ctx, host, id.CredentialOwnerID); err != nil || !listed {
			return nil, PausedOwnerNotMapped, err
		}
	}
	var serverID int64
	if onServer {
		s, err := resolveServer(ctx, host, id.CredentialOwnerID, agent.AIModel{Engine: id.Engine, Model: id.ModelRequested, Server: id.ModelServer, ServerSource: id.ModelServerSource})
		if err != nil || s == nil {
			return nil, PausedNoServer, err
		}
		if _, err := decryptKey(s.KeyEnc); err != nil {
			return nil, PausedServerKey, nil
		}
		serverID = s.ID
	}
	conn, has, err := db.Get[anorak_model.AgentConnection](ctx, builder.Eq{
		"owner_id": id.CredentialOwnerID, "runner_id": host.ID, "engine": id.Engine, "login": id.Login, "status": anorak_model.ConnectionConnected, "model_server_id": serverID,
	})
	if err != nil || !has {
		return nil, util.Iif(onServer, PausedNoServer, PausedNotSignedIn), err
	}
	driver, err := user_model.GetUserByID(ctx, task.DriverID)
	if err != nil {
		return nil, "", err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, driver)
	if err != nil {
		return nil, "", err
	}
	if ok, err := CanRunAgents(ctx, driver, perm, repo); err != nil || !ok {
		return nil, PausedForbidden, err
	}
	return conn, "", nil
}

func dispatchTask(ctx context.Context, runner *anorak_model.AgentRunner, task *anorak_model.AgentTask) (*agent.Lease, error) {
	repo, err := repo_model.GetRepositoryByID(ctx, task.RepoID)
	if err != nil {
		return nil, err
	}
	conn, err := dispatchEligible(ctx, runner, repo, task)
	if err != nil {
		return nil, err
	}
	driver, err := user_model.GetUserByID(ctx, task.DriverID) // before the grant, which the turn's driver can't outlive
	if err != nil {
		return nil, err
	}
	author := gitAuthor(driver)
	if beforeDispatchGrant != nil {
		beforeDispatchGrant()
	}
	var lease *agent.Lease
	err = withCapacity(ctx, runner, conn, func() error {
		return withProjectFolder(ctx, repo, task, conn.OwnerID, func() (err error) {
			lease, err = grantDispatched(ctx, runner, repo, task, conn, author)
			return err
		})
	})
	return lease, err
}

// grantDispatched grants the turn dispatch chose, recording first, in the grant's own checks, that the host may hold
// the credential owner's workspaces in the repo. A record without a grant is harmless; a grant without one would keep
// its workspaces forever.
func grantDispatched(ctx context.Context, runner *anorak_model.AgentRunner, repo *repo_model.Repository, task *anorak_model.AgentTask, conn *anorak_model.AgentConnection, author *agent.LeaseAuthor) (*agent.Lease, error) {
	// the turn may have changed hands while dispatch waited: grant only the one it chose, if it still fits
	attemptID, gen, expires, err := grantLease(ctx, repo, task.Index, runner.ID, conn.ID, func(current *anorak_model.AgentTask) error {
		if current.TurnID != task.TurnID || current.DriverID != task.DriverID {
			return errNotForRunner
		}
		again, err := dispatchEligible(ctx, runner, repo, current)
		if err == nil && again.ID != conn.ID {
			err = errNotForRunner
		}
		if err != nil {
			return err
		}
		return anorak_model.RecordAgentHostWorkspace(ctx, runner.ID, repo.ID, conn.OwnerID)
	})
	if err != nil {
		return nil, err
	}
	keepAttemptContext(ctx, repo, attemptID)
	lease, err := leaseOf(ctx, repo, attemptID, gen, expires, author)
	if err == nil && lease.Mode != agent.PhaseNode && lease.ModelServer == nil && slices.Contains(runner.Capabilities.Extensions, agent.ExtensionHistorySummary) {
		lease.HistorySummary = agent.HistorySummaryModel(lease.Engine) // a model the server may not have
	}
	if err == nil {
		lease.KeepSessions = runner.KeepsSessions()
	}
	return lease, err
}

// withProjectFolder runs grant for a build turn of a project-folder task only while none of the credential owner's
// other project-folder tasks in the repo holds an active lease for a build turn, since they share one folder. The lock serializes
// that check and the grant across processes; it is taken after the runner lock (and a Codex account's) and before the repo's
// agent lock, never under it.
func withProjectFolder(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, owner int64, grant func() error) error {
	if task.WorkspaceMode.OrDefault() != agent.WorkspaceProject {
		return grant()
	}
	turn, has, err := anorak_model.GetAgentTurn(ctx, task.TurnID)
	if err != nil || !has {
		return cmp.Or(err, errNotForRunner)
	}
	if turn.Mode != agent.PhaseBuild {
		return grant() // planning reads the code in a copy of its own
	}
	return globallock.LockAndDo(ctx, fmt.Sprintf("anorak_agents_project_%d_%d", repo.ID, owner), func(ctx context.Context) error {
		busy, err := db.GetEngine(ctx).Table("anorak_agent_lease").
			Join("INNER", "anorak_agent_task", "anorak_agent_task.id = anorak_agent_lease.task_id").
			Join("INNER", "anorak_agent_attempt", "anorak_agent_attempt.attempt_id = anorak_agent_lease.attempt_id").
			Join("INNER", "anorak_agent_turn", "anorak_agent_turn.turn_id = anorak_agent_attempt.turn_id").
			Join("INNER", "anorak_agent_connection", "anorak_agent_connection.id = anorak_agent_attempt.connection_id").
			Where("anorak_agent_lease.state = ? AND anorak_agent_lease.repo_id = ? AND anorak_agent_lease.task_id <> ?", anorak_model.LeaseActive, repo.ID, task.ID).
			And("anorak_agent_task.workspace_mode = ? AND anorak_agent_turn.mode = ? AND anorak_agent_connection.owner_id = ?", agent.WorkspaceProject, agent.PhaseBuild, owner).
			Count()
		if err != nil {
			return err
		}
		if busy > 0 {
			return errNoCapacity
		}
		return grant()
	})
}

// withCapacity runs grant while the runner has a free slot and, for a sign-in of an engine without
// agent.Engine.SharedLogin, the connection's account runs no other turn. A model server has no sign-in to share, and
// queues requests itself. The locks serialize the counts and the grant across processes; they are taken before the
// repo's agent lock and never under it.
func withCapacity(ctx context.Context, runner *anorak_model.AgentRunner, conn *anorak_model.AgentConnection, grant func() error) error {
	return globallock.LockAndDo(ctx, runnerLockKey(runner.ID), func(ctx context.Context) error {
		// The shared-login check (.github/workflows/shared-login-check.yml) showed which engines' sessions side by side
		// survive a token refresh; any other runs one turn per account until it does.
		if e, _ := agent.EngineByName(conn.Engine); e.SharedLogin || conn.Login == agent.LoginModelServer {
			if err := runnerHasRoom(ctx, runner); err != nil {
				return err
			}
			return grant()
		}
		account := fmt.Sprintf("anorak_agents_account_%d_%s_%s", conn.OwnerID, conn.Engine, conn.Login)
		return globallock.LockAndDo(ctx, account, func(ctx context.Context) error {
			if err := runnerHasRoom(ctx, runner); err != nil {
				return err
			}
			busy, err := db.GetEngine(ctx).Table("anorak_agent_lease").
				Join("INNER", "anorak_agent_attempt", "anorak_agent_attempt.attempt_id = anorak_agent_lease.attempt_id").
				Join("INNER", "anorak_agent_connection", "anorak_agent_connection.id = anorak_agent_attempt.connection_id").
				Where("anorak_agent_lease.state = ?", anorak_model.LeaseActive).
				And("anorak_agent_connection.owner_id = ? AND anorak_agent_connection.engine = ? AND anorak_agent_connection.login = ?", conn.OwnerID, conn.Engine, conn.Login).
				Count()
			if err != nil {
				return err
			}
			if busy > 0 {
				return errNoCapacity
			}
			return grant()
		})
	})
}

// runnerHasRoom says errNoCapacity unless the runner runs fewer than max_parallel turns. Expired leases are first moved
// to expiring, which no renewal can undo, so a lease counts as long as anyone can renew it, whatever the clocks say.
// It runs under the runner's lock.
func runnerHasRoom(ctx context.Context, runner *anorak_model.AgentRunner) error {
	if _, err := db.GetEngine(ctx).Table(new(anorak_model.AgentLease)).Where("state = ? AND expires_at <= ?", anorak_model.LeaseActive, time.Now().UnixMilli()).
		Update(map[string]any{"state": anorak_model.LeaseExpiring}); err != nil {
		return err
	}
	running, err := db.GetEngine(ctx).Where("runner_id = ? AND state = ?", runner.ID, anorak_model.LeaseActive).Count(new(anorak_model.AgentLease))
	if err != nil {
		return err
	}
	if running >= int64(runner.Capabilities.MaxParallel) {
		return errNoCapacity
	}
	return nil
}

func leaseOf(ctx context.Context, repo *repo_model.Repository, attemptID string, gen int64, expires time.Time, author *agent.LeaseAuthor) (*agent.Lease, error) {
	attempt, has, err := anorak_model.GetAgentAttempt(ctx, attemptID)
	if err != nil || !has {
		return nil, cmp.Or[error](err, errFenced)
	}
	task, has, err := db.GetByID[anorak_model.AgentTask](ctx, attempt.TaskID)
	if err != nil || !has {
		return nil, cmp.Or[error](err, errFenced)
	}
	turn, has, err := anorak_model.GetAgentTurn(ctx, attempt.TurnID)
	if err != nil || !has {
		return nil, cmp.Or[error](err, errFenced)
	}
	ciRepo, err := anorak_model.IsPipelineRepo(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	project, err := anorak_model.IsProject(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	pipelines := true // in a pipeline repo, its runs-here files' start rules
	leaseRepo := agent.LeaseRepo{ID: repo.ID, Owner: repo.OwnerName, Name: repo.Name, CloneURL: repo_model.ComposeHTTPSCloneURL(ctx, repo.OwnerName, repo.Name), CIRepo: ciRepo, Project: project}
	if err := leaseCILinks(ctx, &leaseRepo, turn.Identity.CredentialOwnerID); err != nil {
		return nil, err
	}
	runnerTemplates, fleetDrafts, err := leaseFleetFlags(ctx, turn.Identity.DriverID, turn.Mode)
	if err != nil {
		return nil, err
	}
	docsMine, err := leaseDocsMine(ctx, task, turn)
	if err != nil {
		return nil, err
	}
	docsSources, docsSourceList, err := leaseDocsSources(ctx, repo, turn)
	if err != nil {
		return nil, err
	}
	artifactLimits, err := GetDriveLimits(ctx, RepoDrive(repo), docs.KindArtifact)
	if err != nil {
		return nil, err
	}
	personalMCP, err := leasePersonalMCP(ctx, task, turn)
	if err != nil {
		return nil, err
	}
	createIssue, err := leaseCreateIssue(ctx, repo, turn)
	if err != nil {
		return nil, err
	}
	setSteps, err := leaseSetSteps(ctx, repo, task, turn)
	if err != nil {
		return nil, err
	}
	publishAnswer, err := leasePublishAnswer(ctx, repo, task, turn)
	if err != nil {
		return nil, err
	}
	var server *agent.LeaseModelServer
	if turn.Identity.Login == agent.LoginModelServer {
		if server, err = leaseModelServer(ctx, attempt, turn); err != nil {
			return nil, err
		}
	}
	readToken, tasks, gitToken := anorak_model.AgentReadToken(attemptID), attempt.Tasks, anorak_model.AgentPushToken(attemptID)
	issues, pullLines, epic := attempt.Issues, attempt.PullLines, attempt.Epic
	repos, err := leaseRepos(ctx, attempt.Repos)
	if err != nil {
		return nil, err
	}
	addRepo, err := leaseAddRepo(ctx, task, turn, attempt.RunnerID)
	if err != nil {
		return nil, err
	}
	appTools, err := leaseAppTools(ctx, repo, task, turn, attempt.RunnerID)
	if err != nil {
		return nil, err
	}
	if turn.Mode == agent.PhaseNode || pullTurn(turn) { // it reads the run's repository alone, and no other task
		readToken, tasks, issues, pullLines, epic = "", nil, nil, "", nil
		if turn.Node != nil && turn.Node.NoWorkspace { // nothing to clone, and nothing to call
			gitToken, pipelines, leaseRepo.CILinks = "", false, nil
		}
	}
	if pullTurn(turn) { // the runner's own tools alone, on the pull request's code alone
		pipelines, repos, leaseRepo.CILinks = false, nil, nil
	}
	return &agent.Lease{
		Attempt: attemptID, Gen: gen, ExpiresAt: expires,
		Repo: leaseRepo,
		Task: task.Index, Turn: turn.TurnID, Mode: turn.Mode, Engine: turn.Identity.Engine, Login: turn.Identity.Login, Model: turn.Identity.ModelRequested,
		CredentialOwner: turn.Identity.CredentialOwnerID,
		BaseBranch:      task.BaseBranch, Branch: task.Branch, BaseSHA: attempt.BaseSHA, GitToken: gitToken, ReadToken: readToken, Author: author, Head: attempt.Seq, Decisions: agent.ApprovalOptions(),
		Effort: turn.Identity.EffortRequested, Instructions: turnInstructions(turn), ContextReports: true, TaskReferences: true, IssueReferences: true, ContextItems: true, KeptSessions: true, PipelineTools: pipelines, PipelineRuns: pipelines, PipelineCreate: pipelines && !ciRepo, PipelineActions: pipelines && !ciRepo && turn.Mode == agent.PhaseBuild, CIBranches: !ciRepo && task.WorkspaceMode != agent.WorkspaceSameFiles, DocsTools: turn.Mode == agent.PhasePlan || turn.Mode == agent.PhaseBuild, DocsFetch: turn.Mode == agent.PhasePlan || turn.Mode == agent.PhaseBuild, DocsArtifacts: turn.Mode == agent.PhasePlan || turn.Mode == agent.PhaseBuild, DocsWrite: turn.Mode == agent.PhaseBuild, DocsMine: docsMine, DocsSources: docsSources, DocsHistory: turn.Mode == agent.PhasePlan || turn.Mode == agent.PhaseBuild, DocsHistoryRepos: leaseHistoryRepos(task, turn), DocsSourceList: docsSourceList, ArtifactsTools: turn.Mode == agent.PhasePlan || turn.Mode == agent.PhaseBuild, ArtifactMaxSize: artifactLimits.File, RunnerTemplates: runnerTemplates, FleetDrafts: fleetDrafts, AskPermission: turn.Mode == agent.PhaseBuild, CreateIssue: createIssue, SetSteps: setSteps, PublishAnswer: publishAnswer, MCPAllowed: task.MCPAllowed, PersonalMCP: personalMCP, ToolCards: true, WithdrawApprovals: true, AddRepo: addRepo, AppTools: appTools, UnsavedChanges: leaseHistoryRepos(task, turn),
		WorkspaceMode: task.WorkspaceMode.OrDefault(), Review: turn.Review, Fix: turn.Fix, Node: turn.Node, NodeTools: nodeToolSpecs(turn.Node), Tasks: tasks,
		Issues: issues, PullLines: pullLines, FixesPull: task.FixCommentID != 0, Epic: epic, ModelServer: server, Repos: repos,
	}, nil
}

// leaseModelServer is the model server a turn on one runs on: the one its attempt's connection is for, with its key.
func leaseModelServer(ctx context.Context, attempt *anorak_model.AgentAttempt, turn *anorak_model.AgentTurn) (*agent.LeaseModelServer, error) {
	conn, has, err := db.GetByID[anorak_model.AgentConnection](ctx, attempt.ConnectionID)
	if err != nil || !has {
		return nil, cmp.Or[error](err, errFenced)
	}
	s, has, err := db.GetByID[anorak_model.ModelServer](ctx, conn.ModelServerID)
	if err != nil || !has {
		return nil, cmp.Or[error](err, errFenced)
	}
	key, err := decryptKey(s.KeyEnc)
	if err != nil {
		return nil, err
	}
	return &agent.LeaseModelServer{Name: s.Name, Source: serverSource(s), URL: s.URL, Key: key, Kind: agent.ModelServerKindOf(turn.Identity.Engine)}, nil
}

// pullTurn is whether the turn reviews or replies on a pull request, with a node turn's reach.
func pullTurn(turn *anorak_model.AgentTurn) bool {
	return turn.Review != nil && turn.Review.Pull != nil
}

// turnInstructions are the person's instructions of the agent the turn runs as, as it copied them when it was queued.
func turnInstructions(turn *anorak_model.AgentTurn) string {
	if c := turn.Identity.Agent; c != nil && turn.Mode != agent.PhaseNode {
		return c.Instructions
	}
	return ""
}

// gitAuthor is who a driver's agent commits name by default: their git name and their no-reply address, which the server
// links to them by ID, never GetEmail, which is their real address unless they keep it private. None when the instance's
// NO_REPLY_ADDRESS makes an address git can't take.
func gitAuthor(u *user_model.User) *agent.LeaseAuthor {
	a := &agent.LeaseAuthor{Name: agent.GitAuthorName(u.FullName, u.Name, u.ID), Email: u.GetPlaceholderEmail()}
	if !a.Usable() {
		log.Warn("Agents: user %d's no-reply address %q isn't one git takes, so their agent commits name nobody: check NO_REPLY_ADDRESS", u.ID, a.Email)
		return nil
	}
	return a
}

// leaseTask finds the repo and task of one of the runner's attempts. Another runner's attempt, or none, is fenced,
// so attempt IDs, which the journal shows, open nothing.
func leaseTask(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string) (*repo_model.Repository, *anorak_model.AgentAttempt, int64, error) {
	attempt, has, err := anorak_model.GetAgentAttempt(ctx, attemptID)
	if err != nil || !has || attempt.RunnerID != runner.ID {
		return nil, nil, 0, cmp.Or[error](err, errFenced)
	}
	task, has, err := db.GetByID[anorak_model.AgentTask](ctx, attempt.TaskID)
	if err != nil || !has {
		return nil, nil, 0, cmp.Or[error](err, errFenced)
	}
	repo, err := repo_model.GetRepositoryByID(ctx, attempt.RepoID)
	if err != nil {
		return nil, nil, 0, err
	}
	return repo, attempt, task.Index, nil
}

// RenewAgentLease extends a lease and returns the commands for the attempt: an answer for each approval the driver
// answered since the acknowledged cursor. A fenced renewal is the stop.
func RenewAgentLease(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, req *agent.RenewRequest) (*agent.RenewResponse, error) {
	repo, attempt, index, err := leaseTask(ctx, runner, attemptID)
	if err != nil {
		return nil, err
	}
	expires, err := RenewLease(ctx, repo, index, runner.ID, attemptID, req.Gen)
	if err != nil {
		return nil, err
	}
	task, j, err := getAgentTask(ctx, repo, index)
	if err != nil {
		return nil, err
	}
	cursor := max(req.Ack, attempt.Seq)
	events, _, err := listAgentEventsUntil(ctx, j, task, cursor, task.HeadSeq, maxAgentEventPage)
	if err != nil {
		return nil, err
	}
	resp := &agent.RenewResponse{ExpiresAt: expires, Commands: []agent.Command{}, Cursor: cursor}
	for _, e := range events {
		resp.Cursor = e.Seq
		if e.Kind == agent.KindRepoRemoved {
			var removed agent.RepoRemoved
			if err := json.Unmarshal(e.Data, &removed); err != nil {
				return nil, err
			}
			resp.Commands = append(resp.Commands, agent.Command{ID: e.ID, Seq: e.Seq, Op: agent.CommandRepoRemoved, RepoID: removed.RepoID})
			continue
		}
		if e.Kind != agent.KindApprovalAnswered {
			continue
		}
		var answer agent.ApprovalAnswered
		if err := json.Unmarshal(e.Data, &answer); err != nil {
			return nil, err
		}
		resp.Commands = append(resp.Commands, agent.Command{ID: e.ID, Seq: e.Seq, Op: agent.CommandAnswer, RequestID: answer.RequestID, Decision: answer.Decision})
	}
	return resp, nil
}

// AgentLeaseConversation pages through the durable events an attempt starts from, through its attempt.started.
// Comments stay out: they are for the people reading the task, and reach the engine only when the driver quotes them.
// public answers the events as the journal keeps them, for a summary anyone reading the task may see: nothing private
// put back for anyone.
func AgentLeaseConversation(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen, after int64, limit int, public bool) (*agent.ConversationPage, error) {
	repo, attempt, index, err := leaseTask(ctx, runner, attemptID)
	if err != nil {
		return nil, err
	}
	j, err := resolveAgentJournal(ctx, repo)
	if err != nil {
		return nil, err
	}
	task, _, err := catchUpTask(ctx, repo, j, index)
	if err != nil {
		return nil, err
	}
	if err := checkLease(ctx, task, runner.ID, attemptID, gen); err != nil {
		return nil, err
	}
	events, next, err := listAgentEventsUntil(ctx, j, task, after, attempt.Seq, limit)
	if err != nil {
		return nil, err
	}
	page := &agent.ConversationPage{Events: make([]agent.Envelope, 0, len(events)), Next: next}
	for _, e := range events {
		if e.Kind != agent.KindComment {
			page.Events = append(page.Events, e)
		}
	}
	if public {
		return page, MemoryHider{legacy: true}.Events(ctx, page.Events)
	}
	hider, err := turnMemoryHider(ctx, repo.ID, attempt.TurnID)
	if err != nil {
		return nil, err
	}
	return page, hider.Events(ctx, page.Events) // a turn never reads another person's memory from the conversation
}

// turnMemoryHider hides what the split kept for a person (their memory, their own Drive's calls, their account's
// context) from a turn's engine unless the turn runs on their account and they drive it: a turn whose account isn't its driver's gets everything private hidden, as its driver reads what the engine says.
func turnMemoryHider(ctx context.Context, repoID int64, turnID string) (MemoryHider, error) {
	turn, has, err := anorak_model.GetAgentTurn(ctx, turnID)
	if err != nil || !has || turn.Identity.CredentialOwnerID != turn.Identity.DriverID {
		return MemoryHider{legacy: true}, err
	}
	owner, err := user_model.GetUserByID(ctx, turn.Identity.CredentialOwnerID)
	if user_model.IsErrUserNotExist(err) {
		return MemoryHider{legacy: true}, nil
	} else if err != nil {
		return MemoryHider{}, err
	}
	return NewMemoryHider(ctx, repoID, owner)
}

// IngestAgentLease writes a batch of one of the runner's attempts.
func IngestAgentLease(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, batch *agent.EventBatch) ([]agent.RunnerAck, error) {
	repo, _, index, err := leaseTask(ctx, runner, attemptID)
	if err != nil {
		return nil, err
	}
	return IngestRunnerBatch(ctx, repo, index, runner.ID, attemptID, batch.Gen, batch.Events)
}

// PublishAgentLeaseDeltas publishes live-only events of one of the runner's attempts.
func PublishAgentLeaseDeltas(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, batch *agent.DeltaBatch) error {
	repo, _, index, err := leaseTask(ctx, runner, attemptID)
	if err != nil {
		return err
	}
	if batch.Context != nil {
		if err := publishAgentContext(ctx, repo, index, runner.ID, attemptID, batch.Gen, batch.Context); err != nil || len(batch.Deltas) == 0 {
			return err
		}
	}
	return PublishAgentDeltas(ctx, repo, index, runner.ID, attemptID, batch.Gen, batch.Deltas)
}
