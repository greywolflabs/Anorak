// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"

	"xorm.io/builder"
)

var (
	errFenced     = agentErr(http.StatusConflict, "fenced", "the attempt no longer holds the task's lease")
	errAccessLost = agentErr(http.StatusConflict, "fenced", "the task's driver may no longer run agents on this repository")
)

type (
	RunnerEvent = agent.RunnerEvent
	RunnerAck   = agent.RunnerAck
)

// engineOutput are the runner kinds that carry the engine's own output, so their actor is the agent.
var engineOutput = map[agent.Kind]bool{
	agent.KindMessageAgent: true, agent.KindAgentThinking: true, agent.KindToolCall: true, agent.KindToolResult: true,
	agent.KindApprovalRequested: true, agent.KindPlanRevised: true, agent.KindReviewCompleted: true, agent.KindReviewDisputed: true,
	agent.KindPullReplied: true,
}

// receivedDigest is over the deterministic JSON of the event as received, so whitespace or key order in a retry does
// not make it conflict.
func receivedDigest(e *RunnerEvent) string {
	data, err := agent.CanonicalJSON(e.Data)
	if err != nil {
		data = e.Data
	}
	return serverDigest(string(e.Kind), e.Turn, string(data))
}

// IngestRunnerBatch writes a runner's batch of durable events through the write path. Events already stored are
// recognized first, before any lease check, so a retried batch whose turn.completed ended the lease is still
// acknowledged. The new events need the attempt to hold the lease, are sanitized, and count against the turn's budget.
func IngestRunnerBatch(ctx context.Context, repo *repo_model.Repository, index, runnerID int64, attemptID string, gen int64, batch []RunnerEvent) ([]RunnerAck, error) {
	if len(batch) == 0 || len(batch) > 256 {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "a batch holds 1 to 256 events")
	}
	seen := map[string]string{}
	unique := batch[:0:0]
	for i := range batch {
		digest := receivedDigest(&batch[i])
		if prev, ok := seen[batch[i].ID]; ok {
			if prev != digest {
				return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "event %s appears twice with different content", batch[i].ID)
			}
			continue // an identical repeat is merged
		}
		seen[batch[i].ID] = digest
		unique = append(unique, batch[i])
	}
	batch = unique
	var acks []RunnerAck
	unreachable := false // the turn failed on its model server
	_, err := appendAgentTask(ctx, repo, index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil {
			return nil, errAgentsNotFound
		}
		acks, unreachable = acks[:0], false
		stored := 0
		for i := range batch {
			row, has, err := anorak_model.GetAgentEventByKey(ctx, task.ID, batch[i].ID)
			if err != nil {
				return nil, err
			}
			if !has {
				break
			}
			if row.Received != receivedDigest(&batch[i]) && row.Kind == string(agent.KindHistorySummarized) {
				return nil, agentErr(http.StatusConflict, "exists", "the task has a summary through this event already: read it instead")
			}
			if row.Received != receivedDigest(&batch[i]) {
				return nil, agentErr(http.StatusConflict, "conflicting_event", "event %s was stored with different content", batch[i].ID)
			}
			acks = append(acks, RunnerAck{ID: batch[i].ID, Seq: row.Seq})
			stored++
		}
		for _, e := range batch[stored:] {
			if _, has, err := anorak_model.GetAgentEventByKey(ctx, task.ID, e.ID); err != nil || has {
				if has {
					return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "stored events must come first in a batch")
				}
				return nil, err
			}
		}
		if stored == len(batch) {
			return &writePlan{done: true}, nil
		}
		if err := checkLease(ctx, task, runnerID, attemptID, gen); err != nil {
			return nil, err
		}
		events, private, err := planRunnerEvents(ctx, repo, task, runnerID, attemptID, gen, batch[stored:])
		if err != nil {
			return nil, err
		}
		unreachable = slices.ContainsFunc(events, failedOnServer)
		return &writePlan{events: events, private: private}, nil
	})
	if err != nil {
		return acks, err
	}
	if unreachable {
		logAgentError("model server check", repo, index, checkAttemptServer(ctx, attemptID))
	}
	task, _, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
	if err != nil {
		return nil, err
	}
	if task.IssueDue || task.IssueRetitle { // after the write, outside the repo's agent lock
		logAgentError("task issue", repo, index, syncTaskIssue(ctx, repo, index))
	}
	syncEpicIfMaking(ctx, repo, index) // after the task's issue, which becomes the epic
	logAgentError("send the waiting message", repo, index, sendQueued(ctx, repo, task))
	acks = acks[:0]
	for i := range batch {
		row, has, err := anorak_model.GetAgentEventByKey(ctx, task.ID, batch[i].ID)
		if err != nil || !has {
			return acks, err
		}
		acks = append(acks, RunnerAck{ID: batch[i].ID, Seq: row.Seq})
	}
	return acks, nil
}

// checkLease is the lease check of every host call and of push tokens: the authenticated host, attempt and generation
// hold the task's active, unexpired lease, no stop is pending, the host is still registered, also when a lease granted
// while it was unregistered was projected afterwards, it is still the repo's host and freshly maps the turn's
// credential owner, and the driver may still run agents on the repo. Attempt IDs are readable in the journal, so they
// are no credential.
func checkLease(ctx context.Context, task *anorak_model.AgentTask, runnerID int64, attemptID string, gen int64) error {
	lease, has, err := anorak_model.GetAgentLease(ctx, task.ID)
	if err != nil {
		return err
	}
	if !has || lease.RunnerID != runnerID || lease.AttemptID != attemptID || lease.Gen != gen || lease.State != anorak_model.LeaseActive ||
		lease.ExpiresAt <= time.Now().UnixMilli() || task.PendingStop != "" || task.Damaged {
		return errFenced
	}
	host, registered, err := db.GetByID[anorak_model.AgentRunner](ctx, runnerID)
	if err != nil || !registered {
		return cmp.Or[error](err, errFenced)
	}
	if err := hostStillServes(ctx, task, host); err != nil {
		return err
	}
	return driverMayRun(ctx, task)
}

// hostStillServes fences an attempt whose repo moved to another host, or whose credential owner the host no longer
// maps or reported long ago.
func hostStillServes(ctx context.Context, task *anorak_model.AgentTask, host *anorak_model.AgentRunner) error {
	repo, err := repo_model.GetRepositoryByID(ctx, task.RepoID)
	if err != nil {
		return err
	}
	turn, has, err := anorak_model.GetAgentTurn(ctx, task.TurnID)
	if err != nil || !has {
		return cmp.Or[error](err, errFenced)
	}
	if serves, err := hostServes(ctx, host, repo, task.DriverID, turn.Identity.CredentialOwnerID); err != nil || !serves {
		return cmp.Or[error](err, errFenced)
	}
	return nil
}

// driverMayRun is the current-access check of host calls: the task's driver can still write to the eligible repo.
// Losing it fences the attempt like a lost lease.
func driverMayRun(ctx context.Context, task *anorak_model.AgentTask) error {
	repo, err := repo_model.GetRepositoryByID(ctx, task.RepoID)
	if err != nil {
		return err
	}
	driver, err := user_model.GetUserByID(ctx, task.DriverID)
	if user_model.IsErrUserNotExist(err) {
		return errAccessLost
	}
	if err != nil {
		return err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, driver)
	if err != nil {
		return err
	}
	if ok, err := CanRunAgents(ctx, driver, perm, repo); err != nil || !ok {
		return cmp.Or[error](err, errAccessLost)
	}
	return nil
}

func planRunnerEvents(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, runnerID int64, attemptID string, gen int64, batch []RunnerEvent) ([]agent.Envelope, []*anorak_model.AgentPrivateEvent, error) {
	sanitizer, err := newTaskSanitizer(ctx, task)
	if err != nil {
		return nil, nil, err
	}
	split := &memorySplit{taskID: task.ID, attemptID: attemptID}
	turn, has, err := anorak_model.GetAgentTurn(ctx, task.TurnID)
	if err != nil {
		return nil, nil, err
	}
	if !has {
		return nil, nil, errFenced
	}
	split.account = turn.Identity.CredentialOwnerID
	used := int(turn.ContentBytes)
	state := &runnerBatchState{repo: repo, runnerID: runnerID, task: task, turn: turn, status: task.Status, latestRevision: task.LatestRevision, revisions: map[string]bool{}, attemptID: attemptID, pending: task.PendingApproval, asked: map[string]bool{}}
	state.out = turnOutcome{answer: turn.Answer, disputed: turn.Disputes > 0, outputs: turn.Outputs != nil}
	if latest, has, err := anorak_model.GetAgentPlanRevision(ctx, task.ID, task.LatestRevision); err != nil {
		return nil, nil, err
	} else if has {
		state.latestRevisionID = latest.RevisionID
	}
	var events []agent.Envelope
	follow := func(after []agent.Envelope) error { // what the server adds after the runner's events, in the same write
		for _, e := range after {
			if trigger, changes, _ := agent.TriggerOf(&e); changes {
				var err error
				if state.status, err = agent.Next(state.status, trigger); err != nil {
					return agentErr(http.StatusConflict, "invalid_transition", "%v", err)
				}
			}
		}
		events = append(events, after...)
		return nil
	}
	ended := false // without a close
	for i := range batch {
		in := &batch[i]
		if !in.Kind.FromRunner() || in.Kind.IsLive() || !agent.ValidID(in.ID) || in.Turn != task.TurnID {
			return nil, nil, agentErr(http.StatusUnprocessableEntity, "invalid", "event %s: a runner cannot send %s for this turn", in.ID, in.Kind)
		}
		typed, err := state.validate(ctx, in)
		if err != nil {
			return nil, nil, agentErr(http.StatusUnprocessableEntity, "invalid", "event %s: %v", in.ID, err)
		}
		data, _, err := sanitizer.SanitizeData(typed, true)
		if err != nil {
			return nil, nil, agentErr(http.StatusUnprocessableEntity, "invalid", "event %s: %v", in.ID, err)
		}
		if data, err = split.event(ctx, in.ID, in.Kind, data); err != nil {
			return nil, nil, err
		}
		// the turn is charged exactly what the journal stores, also for omitted output, so the projection rebuilds the
		// same count whatever the batches were
		n := agent.ContentBytes(data)
		if used+n > agent.MaxTurnBytes {
			data = agent.OmitContent(data)
			n = agent.ContentBytes(data)
		}
		used += n
		if in.Kind == agent.KindReviewCompleted { // the fix turn gets the answer as the journal keeps it, redacted
			var answer agent.ReviewCompleted
			if err := json.Unmarshal(data, &answer); err != nil {
				return nil, nil, err
			}
			state.out.answer = &answer
		}
		actor := agent.Actor{Type: agent.ActorRunner, RunnerID: runnerID}
		if engineOutput[in.Kind] {
			actor = agent.Actor{Type: agent.ActorAgent}
		}
		e := agent.Envelope{ID: in.ID, Kind: in.Kind, Turn: in.Turn, Attempt: attemptID, Gen: gen, Actor: actor, Received: receivedDigest(in), Data: data}
		if trigger, changes, err := agent.TriggerOf(&e); err != nil {
			return nil, nil, agentErr(http.StatusUnprocessableEntity, "invalid", "event %s: %v", in.ID, err)
		} else if changes {
			if state.status, err = agent.Next(state.status, trigger); err != nil {
				return nil, nil, agentErr(http.StatusConflict, "invalid_transition", "event %s: %v", in.ID, err)
			}
		}
		events = append(events, e)
		var completed agent.TurnCompleted
		if in.Kind == agent.KindTurnCompleted && json.Unmarshal(data, &completed) == nil && completed.Close && task.QueuedID == "" { // a waiting message keeps the task open
			closed, _ := json.Marshal(agent.TaskClosed{Reason: "agent"})
			if state.status, err = agent.Next(state.status, agent.TriggerClosed); err != nil {
				return nil, nil, agentErr(http.StatusConflict, "invalid_transition", "event %s: %v", in.ID, err)
			}
			events = append(events, agent.Envelope{Kind: agent.KindTaskClosed, Actor: agent.Actor{Type: agent.ActorSystem}, Data: closed})
		} else if in.Kind == agent.KindTurnCompleted {
			ended = true
		}
	}
	if ended && state.status == agent.StatusIdle { // after the whole batch, which may answer a review after the turn's end
		after, err := eventsAfterTurn(ctx, repo, task, turn, state.out)
		if err != nil {
			return nil, nil, err
		}
		if err := follow(after); err != nil {
			return nil, nil, err
		}
		if state.status == agent.StatusIdle {
			if err := follow(queuedAfterTurn(ctx, repo, task, events)); err != nil {
				return nil, nil, err
			}
		}
	}
	if state.status == agent.StatusFailed && slices.ContainsFunc(events, failedOnServer) {
		after, err := eventsAfterFailure(ctx, repo, task, turn, state.pending)
		if err != nil {
			return nil, nil, err
		}
		if err := follow(after); err != nil {
			return nil, nil, err
		}
	}
	return events, split.rows, nil
}

// GrantLease starts a new attempt of the task's queued turn on a runner, as a durable attempt.started with the
// task's next generation. The lease is handed to the runner only after it is projected. It holds the runner's lock, as
// dispatch does, so a retirement either stops the lease or the grant sees the host retiring.
func GrantLease(ctx context.Context, repo *repo_model.Repository, index, runnerID, connectionID int64) (attemptID string, gen int64, expires time.Time, err error) {
	err = globallock.LockAndDo(ctx, runnerLockKey(runnerID), func(ctx context.Context) (err error) {
		attemptID, gen, expires, err = grantLease(ctx, repo, index, runnerID, connectionID, nil)
		return err
	})
	return attemptID, gen, expires, err
}

// grantLease grants the task's queued turn after check, if any, accepts the task as the write path has it.
func grantLease(ctx context.Context, repo *repo_model.Repository, index, runnerID, connectionID int64, check func(*anorak_model.AgentTask) error) (attemptID string, gen int64, expires time.Time, err error) {
	if err := drainSavedEvents(ctx, repo, index); err != nil { // so the rest fits in the grant's batch
		return "", 0, time.Time{}, err
	}
	var failed error
	_, err = appendAgentTask(ctx, repo, index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil {
			return nil, errAgentsNotFound
		}
		if task.Status != agent.StatusQueued || task.PendingStop != "" || !AgentsEligible(ctx, repo) {
			return nil, agentErr(http.StatusConflict, "not_queued", "the task has no turn to dispatch")
		}
		// re-read under the repo's lock, which a retirement takes before marking the host: it sees this grant or refuses it
		host, has, err := db.Get[anorak_model.AgentRunner](ctx, builder.Eq{"id": runnerID}.And(builder.Neq{"state": anorak_model.HostRetiring}))
		if err != nil || !has {
			return nil, cmp.Or[error](err, errFenced)
		}
		if draining, err := personHostDraining(ctx, host); err != nil || draining { // the drain's barrier, as the retiring check's
			return nil, cmp.Or[error](err, errFenced)
		}
		if check != nil {
			if err := check(task); err != nil {
				return nil, err
			}
		}
		if err := taskReposGrant(ctx, repo, task, runnerID); err != nil {
			return nil, err
		}
		baseSHA, failure, err := checkTaskBranch(ctx, repo, task)
		if err != nil {
			return nil, err
		}
		turn, has, err := anorak_model.GetAgentTurn(ctx, task.TurnID)
		if err != nil {
			return nil, err
		} else if has && turn.Mode == agent.PhaseReview && turn.Review != nil {
			baseSHA, failure = turn.Review.HeadSHA, "" // what it reviews, whatever the branch did since
		} else if has && turn.Mode == agent.PhaseNode && turn.Node != nil {
			baseSHA, failure = turn.Node.Commit, "" // the pipeline run's
		}
		system := agent.Actor{Type: agent.ActorSystem}
		if failure != "" {
			failed = agentErr(http.StatusConflict, failure, "the turn has no branch to start from (%s)", failure)
			data, _ := json.Marshal(agent.TurnFailed{Reason: failure})
			return &writePlan{events: []agent.Envelope{{Kind: agent.KindTurnFailed, Turn: task.TurnID, Actor: system, Data: data}}}, nil
		}
		// the work saved and the artifacts published before the turn first, in the same write, so its conversation holds them
		events, err := eventsOwed(ctx, task)
		if err != nil {
			return nil, err
		}
		var repos []agent.AttemptRepo
		var used []agent.Envelope
		if has {
			if repos, used, err = grantRepos(ctx, task, turn); err != nil {
				return nil, err
			}
			for _, r := range repos { // the host makes the person's mirror of each, which that repo's rules save and remove
				if err := anorak_model.RecordAgentHostWorkspace(ctx, runnerID, r.RepoID, turn.Identity.CredentialOwnerID); err != nil {
					return nil, err
				}
			}
		}
		if len(events)+len(used) >= journal.MaxBatchEvents { // a batch's worth completed since the drain: the next try writes them first
			return nil, errAgentsBusy
		}
		attemptID, gen, expires = newAgentID(), task.Generation+1, agentNow().Add(agent.LeaseTTL)
		data, _ := json.Marshal(agent.AttemptStarted{RunnerID: runnerID, ConnectionID: connectionID, Gen: gen, ExpiresAt: expires, BaseSHA: baseSHA, Repos: repos})
		events = append(events, agent.Envelope{Kind: agent.KindAttemptStarted, Turn: task.TurnID, Attempt: attemptID, Gen: gen, Actor: system, Data: data})
		return &writePlan{events: append(events, used...)}, nil
	})
	if err == nil && failed != nil {
		return "", 0, time.Time{}, failed
	}
	return attemptID, gen, expires, err
}

// checkTaskBranch applies the contract's branch rules before a build turn is dispatched. Before the first build
// attempt the branch must be at branch_sha, which a missing branch is first created at; from then on any head is
// adopted, and a missing branch fails the turn. A planning turn starts from the task branch once it exists, else from
// the base branch. A same-files chat's turns start from the project's main branch. It returns the head to start from,
// or the failure reason.
func checkTaskBranch(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask) (string, string, error) {
	turn, has, err := anorak_model.GetAgentTurn(ctx, task.TurnID)
	if err != nil || !has {
		return "", "", err
	}
	if task.WorkspaceMode == agent.WorkspaceSameFiles { // a Work turn as a Plan turn: from the project as last saved
		head, err := taskBranchHead(ctx, repo, repo.DefaultBranch)
		if err != nil || head != "" {
			return head, "", err
		}
		return "", "base_missing", nil
	}
	if turn.Mode != agent.PhaseBuild {
		for _, branch := range []string{task.Branch, task.BaseBranch} {
			if branch == "" {
				continue
			}
			if head, err := taskBranchHead(ctx, repo, branch); err != nil || head != "" {
				return head, "", err
			}
		}
		return "", "base_missing", nil
	}
	builds, err := anorak_model.CountAgentBuildAttempts(ctx, task.ID)
	if err != nil {
		return "", "", err
	}
	if builds == 0 {
		if err := ensureTaskBranchLocked(ctx, repo, task); err != nil {
			return "", "", err
		}
	}
	head, err := taskBranchHead(ctx, repo, task.Branch)
	switch {
	case err != nil:
		return "", "", err
	case head == "" && builds == 0:
		return "", "", agentErr(http.StatusConflict, "branch_pending", "the task branch is not created yet")
	case head == "":
		return "", "branch_missing", nil
	case builds == 0 && head != task.BranchSHA:
		return "", "branch_conflict", nil
	}
	return head, "", nil
}

// beforeRenewUpdate lets a test change the host between a renewal's checks and its update.
var beforeRenewUpdate func()

// RenewLease extends an active lease, in one conditional update that requires the matching attempt and generation,
// an active and unexpired lease, no pending stop, and a registered host that isn't retiring, once the host is found still serving the
// turn and the driver still allowed. Renewal and expiry change the same row under opposite conditions on expires_at,
// so only one of them can win.
func RenewLease(ctx context.Context, repo *repo_model.Repository, index, runnerID int64, attemptID string, gen int64) (time.Time, error) {
	task, err := catchUpTaskOf(ctx, repo, index)
	if err != nil {
		return time.Time{}, err
	}
	if task == nil {
		return time.Time{}, errAgentsNotFound
	}
	if task.Damaged { // nothing can stop it, so its lease runs out and it can be deleted
		return time.Time{}, errFenced
	}
	host, has, err := db.GetByID[anorak_model.AgentRunner](ctx, runnerID)
	if err != nil || !has {
		return time.Time{}, cmp.Or[error](err, errFenced)
	}
	if err := hostStillServes(ctx, task, host); err != nil {
		return time.Time{}, err
	}
	if err := driverMayRun(ctx, task); err != nil {
		return time.Time{}, err
	}
	if beforeRenewUpdate != nil {
		beforeRenewUpdate()
	}
	expires := time.Now().Add(agent.LeaseTTL).Truncate(time.Millisecond)
	n, err := renewLeaseRow(ctx, task.ID, runnerID, attemptID, gen, expires)
	if err != nil {
		return time.Time{}, err
	}
	if n == 0 {
		return time.Time{}, errFenced
	}
	return expires, nil
}

// renewLeaseRow is a renewal's conditional update, which the expiry's opposite one excludes: the attempt and generation
// hold an active, unexpired lease, with no stop pending, on a host that isn't retiring. It reports the rows it renewed.
func renewLeaseRow(ctx context.Context, taskID, runnerID int64, attemptID string, gen int64, expires time.Time) (int64, error) {
	return db.GetEngine(ctx).Table(new(anorak_model.AgentLease)).
		Where("task_id = ? AND runner_id = ? AND attempt_id = ? AND gen = ? AND state = ? AND expires_at > ?", taskID, runnerID, attemptID, gen, anorak_model.LeaseActive, time.Now().UnixMilli()).
		And("NOT EXISTS (SELECT 1 FROM anorak_agent_task WHERE id = ? AND (pending_stop <> '' OR damaged = ?))", taskID, true).
		And("EXISTS (SELECT 1 FROM anorak_agent_runner WHERE id = ? AND state <> ?)", runnerID, anorak_model.HostRetiring).
		Update(map[string]any{"expires_at": expires.UnixMilli()})
}

// ExpireLease ends a lease the server sees past its expiry. It first moves the row from active to expiring, which
// stops every later renewal, then writes lease.lost for that attempt and generation, or the stop its turn is due
// instead. Superseded work does nothing.
func ExpireLease(ctx context.Context, repo *repo_model.Repository, lease *anorak_model.AgentLease) error {
	if lease.State == anorak_model.LeaseActive {
		n, err := db.GetEngine(ctx).Table(lease).Where("id = ? AND attempt_id = ? AND state = ? AND expires_at <= ?", lease.ID, lease.AttemptID, anorak_model.LeaseActive, time.Now().UnixMilli()).
			Update(map[string]any{"state": anorak_model.LeaseExpiring})
		if err != nil || n == 0 {
			return err
		}
	}
	task, has, err := db.GetByID[anorak_model.AgentTask](ctx, lease.TaskID)
	if err != nil || !has {
		return err
	}
	if task.Damaged { // its journal takes no lease.lost, so the lease just ends
		_, err := db.GetEngine(ctx).Table(lease).Where("id = ? AND attempt_id = ? AND state = ?", lease.ID, lease.AttemptID, anorak_model.LeaseExpiring).
			Update(map[string]any{"state": anorak_model.LeaseEnded})
		return err
	}
	_, err = appendAgentTask(ctx, repo, task.Index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil {
			return &writePlan{done: true}, nil
		}
		current, has, err := anorak_model.GetAgentLease(ctx, task.ID)
		if err != nil {
			return nil, err
		}
		if !has || current.AttemptID != lease.AttemptID || current.Gen != lease.Gen || current.State != anorak_model.LeaseExpiring || !task.Status.IsActive() {
			return &writePlan{done: true}, nil
		}
		if due, err := pendingStopDue(ctx, task); err != nil {
			return nil, err
		} else if due {
			return &writePlan{events: stopEvents(task, task.PendingStop)}, nil // the stop it is due, such as a retirement's or a transfer's, not a lost lease
		}
		losses, err := anorak_model.CountAgentEvents(ctx, task.ID, task.TurnID, string(agent.KindLeaseLost))
		if err != nil {
			return nil, err
		}
		system := agent.Actor{Type: agent.ActorSystem}
		var events []agent.Envelope
		if task.PendingApproval != "" {
			data, _ := json.Marshal(agent.ApprovalVoided{RequestID: task.PendingApproval, Reason: "lease_lost"})
			events = append(events, agent.Envelope{Kind: agent.KindApprovalVoided, Actor: system, Data: data})
		}
		data, _ := json.Marshal(agent.LeaseLost{Attempt: lease.AttemptID, Gen: lease.Gen, Losses: int(losses) + 1})
		events = append(events, agent.Envelope{Kind: agent.KindLeaseLost, Turn: task.TurnID, Actor: system, Data: data})
		return &writePlan{events: events}, nil
	})
	return err
}

var (
	callIDRe = regexp.MustCompile(`^[A-Za-z0-9_.:\-]{1,128}$`)
	toolRe   = regexp.MustCompile(`^[A-Za-z0-9_.:\-]{1,128}$`)
	shaRe    = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
)

// runnerBatchState checks a runner's events against the task as the batch moves it, before anything is durable.
type runnerBatchState struct {
	repo           *repo_model.Repository
	runnerID       int64
	task           *anorak_model.AgentTask
	turn           *anorak_model.AgentTurn
	status         agent.Status
	latestRevision int
	// the latest revision's ID as the batch moves it, which a new revision's based_on must name
	latestRevisionID string
	revisions        map[string]bool // plan revisions added in this batch
	out              turnOutcome     // what the turn said about the review loop, in the journal or the batch
	attemptID        string
	leaseIssues      map[int64]bool // the attempt's linked issues, once an issue item needed them
	pending          string         // the task's pending approval as the batch moves it
	asked            map[string]bool
}

// askedInAttempt reports whether the attempt asked the approval request, in this batch or in the journal since its
// attempt.started.
func (st *runnerBatchState) askedInAttempt(ctx context.Context, requestID string) (bool, error) {
	if st.asked[requestID] {
		return true, nil
	}
	attempt, has, err := anorak_model.GetAgentAttempt(ctx, st.attemptID)
	if err != nil || !has {
		return false, err
	}
	j, err := resolveAgentJournal(ctx, st.repo)
	if err != nil {
		return false, err
	}
	for after := attempt.Seq; ; {
		events, next, err := listAgentEventsUntil(ctx, j, st.task, after, st.task.HeadSeq, maxAgentEventPage)
		if err != nil {
			return false, err
		}
		for _, e := range events {
			var r agent.ApprovalRequested
			if e.Kind == agent.KindApprovalRequested && e.Attempt == st.attemptID && json.Unmarshal(e.Data, &r) == nil && r.RequestID == requestID {
				return true, nil
			}
		}
		if next == 0 || len(events) == 0 {
			return false, nil
		}
		after = next
	}
}

// inLease reports whether the issue is one of the attempt's linked issues, which its context.loaded may name.
func (st *runnerBatchState) inLease(ctx context.Context, issueID int64) (bool, error) {
	if st.leaseIssues == nil {
		attempt, has, err := anorak_model.GetAgentAttempt(ctx, st.attemptID)
		if err != nil || !has {
			return false, err
		}
		st.leaseIssues = map[int64]bool{}
		for _, issue := range attempt.Issues {
			st.leaseIssues[issue.IssueID] = true
		}
	}
	return st.leaseIssues[issueID], nil
}

// validate decodes an event's data into its typed form, checks every field the contract gives a format, and returns
// the data re-encoded from the typed form, so unknown fields never reach the journal.
func (st *runnerBatchState) validate(ctx context.Context, in *RunnerEvent) (json.Value, error) {
	decode := func(v any) error {
		if err := json.Unmarshal(in.Data, v); err != nil {
			return fmt.Errorf("data: %w", err)
		}
		return nil
	}
	var typed any
	switch in.Kind {
	case agent.KindMessageAgent:
		var d agent.MessageAgent
		typed = &d
		if err := decode(&d); err != nil {
			return nil, err
		}
	case agent.KindAgentThinking:
		var d agent.Thinking
		typed = &d
		if err := decode(&d); err != nil {
			return nil, err
		}
	case agent.KindToolCall:
		var d agent.ToolCall
		typed = &d
		if err := decode(&d); err != nil {
			return nil, err
		}
		if !callIDRe.MatchString(d.CallID) || !toolRe.MatchString(d.Tool) || d.Parent != "" && !callIDRe.MatchString(d.Parent) {
			return nil, errors.New("call_id, tool and parent must be short names")
		}
		if err := d.SubAgent.Check(); err != nil {
			return nil, err
		}
	case agent.KindToolResult:
		var d agent.ToolResult
		typed = &d
		if err := decode(&d); err != nil {
			return nil, err
		}
		if !callIDRe.MatchString(d.CallID) || d.Status != agent.ToolOK && d.Status != agent.ToolError && d.Status != agent.ToolDenied || d.OmittedBytes < 0 {
			return nil, errors.New("call_id, status or omitted_bytes is invalid")
		}
		if err := d.SubAgent.Check(); err != nil {
			return nil, err
		}
	case agent.KindApprovalRequested:
		var d agent.ApprovalRequested
		typed = &d
		if err := decode(&d); err != nil {
			return nil, err
		}
		if !agent.ValidID(d.RequestID) || !callIDRe.MatchString(d.CallID) || !toolRe.MatchString(d.Tool) || len(d.Options) == 0 || d.Parent != "" && !callIDRe.MatchString(d.Parent) {
			return nil, errors.New("request_id, call_id, tool, options or parent is invalid")
		}
		if st.turn.Mode == agent.PhaseNode {
			return nil, errors.New("a node turn has no one to ask")
		}
		if d.Permission != nil && (!agent.ValidPermissionPin(d.PermissionPin) || st.turn.Mode != agent.PhaseBuild || !slices.Equal(d.Options, []agent.ApprovalDecision{agent.AllowOnce, agent.Deny})) || d.Permission == nil && d.PermissionPin != "" {
			return nil, errors.New("an ask_permission card has its pin, allow_once and deny only, in a build turn")
		}
		if d.Pin != "" && (d.Seal == "" || d.Permission != nil || !agent.ValidPermissionPin(d.Pin)) || d.Seal != "" && (!agent.ValidPermissionPin(d.Seal) || !checkCardSeal(st.attemptID, &d)) ||
			d.Edit != "" && (d.Seal == "" || strings.TrimPrefix(d.Tool, "mcp__anorak__") != agent.ToolAddRepo) {
			return nil, errors.New("a card the server made carries its words, pin and seal as the server gave them")
		}
		for i, o := range d.Options {
			if !o.Valid() || slices.Contains(d.Options[:i], o) {
				return nil, fmt.Errorf("unknown or repeated option %q", o)
			}
		}
		st.pending, st.asked[d.RequestID] = d.RequestID, true
	case agent.KindApprovalVoided:
		var d agent.ApprovalVoided
		typed = &d
		if err := decode(&d); err != nil {
			return nil, err
		}
		if !agent.ValidID(d.RequestID) || d.Reason != agent.VoidGivenUp {
			return nil, errors.New("a runner withdraws a card by its request_id, with the reason " + agent.VoidGivenUp)
		}
		// a pending approval is the attempt's own, since every change that ends a lease voids it; with none pending, the
		// driver's answer came first
		if d.RequestID != st.pending {
			ok := false
			if st.pending == "" {
				var err error
				if ok, err = st.askedInAttempt(ctx, d.RequestID); err != nil {
					return nil, err
				}
			}
			if !ok {
				return nil, errors.New("a runner withdraws only a card this attempt asked, while it is the pending one or after its answer")
			}
		}
		st.pending = ""
	case agent.KindPlanRevised:
		var d agent.PlanRevised
		typed = &d
		if err := decode(&d); err != nil {
			return nil, err
		}
		if st.turn.Mode == agent.PhaseReview || st.turn.Mode == agent.PhaseNode {
			return nil, errors.New("a review or node turn changes no plan")
		}
		if !agent.ValidID(d.RevisionID) || st.revisions[d.RevisionID] || d.Number != st.latestRevision+1 {
			return nil, fmt.Errorf("a new revision needs a fresh UUIDv7 and number %d", st.latestRevision+1)
		}
		if exists, err := db.Exist[anorak_model.AgentPlanRevision](ctx, builder.Eq{"revision_id": d.RevisionID}); err != nil || exists {
			return nil, cmp.Or(err, errors.New("revision_id is taken"))
		}
		if d.BasedOn != "" && d.BasedOn != st.latestRevisionID {
			return nil, errors.New("based_on is not the latest revision")
		}
		if !stepsAllowed(st.turn, d.Steps) {
			d.Steps = nil
		}
		st.revisions[d.RevisionID], st.latestRevision, st.latestRevisionID = true, d.Number, d.RevisionID
	case agent.KindProjectUnsaved:
		var d agent.ProjectUnsaved
		typed = &d
		if err := decode(&d); err != nil {
			return nil, err
		}
		if !d.Valid() || st.task.WorkspaceMode != agent.WorkspaceSameFiles || st.turn.Mode != agent.PhaseBuild {
			return nil, errors.New("a same-files Work turn says why its work wasn't saved, with at most 20 clashing paths")
		}
	case agent.KindCheckpoint:
		var d agent.Checkpoint
		typed = &d
		if err := decode(&d); err != nil {
			return nil, err
		}
		if !shaRe.MatchString(d.SHA) || d.Branch != st.task.Branch || st.task.Branch == "" {
			return nil, errors.New("a checkpoint needs a commit ID on the task's branch")
		}
		if st.turn.Mode == agent.PhaseReview || st.turn.Mode == agent.PhaseNode {
			return nil, errors.New("a review or node turn changes no code")
		}
		var attempt *anorak_model.AgentAttempt
		if len(d.Repos) > 0 {
			var err error
			if attempt, _, err = anorak_model.GetAgentAttempt(ctx, st.attemptID); err != nil {
				return nil, err
			}
		}
		for id, c := range d.Repos {
			row, has, err := anorak_model.GetAgentTaskRepo(ctx, st.task.ID, id)
			if err != nil {
				return nil, err
			}
			if !has || !shaRe.MatchString(c.SHA) {
				return nil, errors.New("a checkpoint's repos are commit IDs on the task's branches in its added repos")
			}
			ours := attempt != nil && slices.ContainsFunc(attempt.Repos, func(r agent.AttemptRepo) bool { return r.RepoID == id && r.AddedSeq == row.AddedSeq })
			if row.Removed || c.AddedSeq != row.AddedSeq || !ours { // taken before a removal or another add, which the host hadn't seen yet: it moves nothing
				delete(d.Repos, id)
				continue
			}
			if row.State != anorak_model.TaskRepoReady {
				return nil, errors.New("a checkpoint's repos are commit IDs on the task's ready branches in its added repos")
			}
		}
	case agent.KindReviewCompleted:
		var d agent.ReviewCompleted
		typed = &d
		if err := decode(&d); err != nil {
			return nil, err
		}
		if st.turn.Mode != agent.PhaseReview || st.out.answer != nil {
			return nil, errors.New("a review turn answers once, and only a review turn does")
		}
		pull := st.turn.Review != nil && st.turn.Review.Pull != nil
		d.RecoverFindings(pull) // from a host whose runner predates the repair
		if !pull {
			d.WithoutPullFields() // never offered outside a pull request's review, so a task's reviews read as before
		}
		if err := d.Check(); err != nil {
			return nil, err
		}
		if pull {
			if err := d.CheckOpen(st.turn.Review.Pull.Open); err != nil {
				return nil, err
			}
		}
		st.out.answer = &d
	case agent.KindPullReplied:
		var d agent.PullReplied
		typed = &d
		if err := decode(&d); err != nil {
			return nil, err
		}
		if st.turn.Review == nil || st.turn.Review.Pull == nil || st.turn.Review.Pull.Reply == nil || st.out.replied || st.turn.ReplyText != "" {
			return nil, errors.New("a reply turn answers once, and only a reply turn does")
		}
		if err := d.Check(); err != nil {
			return nil, err
		}
		st.out.replied = true
	case agent.KindNodeCompleted:
		var d agent.NodeCompleted
		typed = &d
		if err := decode(&d); err != nil {
			return nil, err
		}
		if st.turn.Mode != agent.PhaseNode || st.turn.Node == nil || st.out.outputs {
			return nil, errors.New("a node turn answers once, and only a node turn does")
		}
		if err := st.turn.Node.CheckOutputs(d.Outputs); err != nil {
			return nil, err
		}
		st.out.outputs = true
	case agent.KindReviewDisputed:
		var d agent.ReviewDisputed
		typed = &d
		if err := decode(&d); err != nil {
			return nil, err
		}
		if st.turn.Fix == nil || d.Finding < 1 || d.Finding > st.turn.Fix.Findings || strings.TrimSpace(d.Reason) == "" || len(d.Reason) > 4*1024 {
			return nil, errors.New("only a fix turn disputes, one of its findings, with a reason of at most 4 KiB")
		}
		st.out.disputed = true
	case agent.KindContextLoaded:
		var d agent.ContextLoaded
		typed = &d
		if err := decode(&d); err != nil {
			return nil, err
		}
		if len(d.Items) > agent.MaxContextItems {
			return nil, fmt.Errorf("a context.loaded holds at most %d items", agent.MaxContextItems)
		}
		for i := range d.Items {
			item := &d.Items[i]
			if item.Kind == agent.ContextSession {
				item.Why = agent.KnownSessionReasons(item.Why) // a later host's codes are dropped, never refusing the batch
			}
			if !item.Valid() {
				return nil, errors.New("a context item is a file with its path and an optional commit ID, a skill, MCP server or plugin by name, a count of either, or one of the task and issue kinds with only its own fields")
			}
			if item.Kind == agent.ContextIssue {
				if ok, err := st.inLease(ctx, item.Issue); err != nil || !ok {
					return nil, cmp.Or(err, errors.New("an issue item names one of the attempt's linked issues"))
				}
			}
		}
	case agent.KindHistorySummarized:
		var d agent.HistorySummarized
		typed = &d
		if err := decode(&d); err != nil {
			return nil, err
		}
		if st.turn.Mode != agent.PhasePlan && st.turn.Mode != agent.PhaseBuild {
			return nil, errors.New("only a main or fix turn summarizes the earlier turns")
		}
		host, has, err := db.GetByID[anorak_model.AgentRunner](ctx, st.runnerID)
		if err != nil || !has || !slices.Contains(host.Capabilities.Extensions, agent.ExtensionHistorySummary) {
			return nil, cmp.Or(err, errors.New("the host doesn't list "+agent.ExtensionHistorySummary))
		}
		if d.FromSeq <= 0 || d.FromSeq > d.ToSeq || d.ToSeq >= st.turn.Seq || d.FromTurn < 0 || d.FromTurn > d.ToTurn {
			return nil, errors.New("a summary covers events before its turn's start: 0 < from_seq <= to_seq, and from_turn <= to_turn")
		}
		if in.ID != agent.HistorySummaryID(st.task.Index, d.ToSeq) {
			return nil, errors.New("a summary's event ID is the one of its to_seq")
		}
		if strings.TrimSpace(d.Text) == "" || len(d.Text) > agent.MaxHistorySummary || !toolRe.MatchString(d.Engine) || !toolRe.MatchString(d.Model) {
			return nil, fmt.Errorf("a summary has a text of at most %d bytes, its engine and its model", agent.MaxHistorySummary)
		}
	case agent.KindTurnCompleted:
		var d agent.TurnCompleted
		typed = &d
		if err := decode(&d); err != nil {
			return nil, err
		}
		if d.PlanRevision != "" && !st.revisions[d.PlanRevision] {
			rev, has, err := db.Get[anorak_model.AgentPlanRevision](ctx, builder.Eq{"task_id": st.task.ID, "revision_id": d.PlanRevision})
			if err != nil || !has || rev.Seq < st.turn.Seq || rev.AuthorID != 0 {
				return nil, cmp.Or(err, errors.New("plan_revision must be a revision the agent added in this turn"))
			}
		}
		if d.Close && (st.turn.Mode == agent.PhaseReview || st.turn.Mode == agent.PhaseNode) {
			return nil, errors.New("a review or node turn doesn't close the task")
		}
		if d.Title = agent.ShortTitle(d.Title); st.turn.Mode == agent.PhaseReview || st.turn.Mode == agent.PhaseNode || st.turn.Fix != nil {
			d.Title = "" // only the task's own turns rename it, never refusing the turn over it
		}
		d.HeldTitle = "" // the server's own field
		if d.Publish != nil {
			offered, err := leasePublishAnswer(ctx, st.repo, st.task, st.turn) // as its lease offered answer_push
			if err != nil {
				return nil, err
			}
			if !offered || d.Publish.Check() != nil {
				d.Publish = nil // only a Before each push task's Work turn answers, never refusing the turn over it
			}
		}
		if d.Title != "" {
			hold, err := mayHoldAgentTitle(ctx, st.runnerID, st.task)
			if err != nil {
				return nil, err
			}
			if hold { // the title job's title comes first; the agent's waits on the job once the turn is written
				d.HeldTitle, d.Title = d.Title, ""
			}
		}
		if d.Headline = agent.ShortHeadline(d.Headline); st.turn.Mode == agent.PhaseReview || st.turn.Mode == agent.PhaseNode {
			d.Headline = ""
		}
		if !stepsAllowed(st.turn, d.Steps) || st.turn.Mode == agent.PhasePlan && d.PlanRevision == "" {
			d.Steps = nil // they ride on a plan revision or make the epic of a build turn, never refusing the turn over them
		}
		if d.Claims != nil && (d.Claims.ContextWindow != nil && !d.Claims.ContextWindow.Valid() || !agent.ValidEffort(d.Claims.EffortReported)) {
			return nil, errors.New("claims hold a context window or an effort out of range")
		}
	case agent.KindTurnFailed:
		var d agent.TurnFailed
		typed = &d
		if err := decode(&d); err != nil {
			return nil, err
		}
		if d.ContextWindow != nil && !d.ContextWindow.Valid() {
			return nil, errors.New("context_window is out of range")
		}
		if d.Reason != agent.FailWorkspaceBlocked || !d.Blocker.Valid() {
			d.Blocker = "" // dropped rather than refusing the turn over it
		}
		if d.Reason != "engine_failed" || !agent.ValidNote(d.Detail) {
			d.Detail = ""
		}
	default:
		return nil, fmt.Errorf("a runner cannot send %s", in.Kind)
	}
	return json.Marshal(typed)
}
