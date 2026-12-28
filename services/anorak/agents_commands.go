// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// The user operations of docs/anorak/agents.md ("Operations").
const (
	OpCreate      = "create"
	OpQueue       = "queue"   // a message that waits for the turn to end
	OpUnqueue     = "unqueue" // takes the waiting message back
	OpMessage     = "message"
	OpComment     = "comment"
	OpEditPlan    = "edit_plan"
	OpApprovePlan = "approve_plan"
	OpAnswer      = "answer"
	OpStop        = "stop"
	OpResume      = "resume"
	OpTakeover    = "takeover"
	OpOpenPR      = "open_pr"
	OpClose       = "close"
	OpArchive     = "archive"
	OpReopen      = "reopen"
	OpSettings    = "settings"
	OpRename      = "rename"
	OpLinkIssue   = "link_issue"
	OpUnlinkIssue = "unlink_issue"
	OpAddRepo     = "add_repo"
	OpRemoveRepo  = "remove_repo"
	OpMergeOrder  = "merge_order"
	OpMergeAll    = "merge_all"

	OpAddToProject = "add_to_project" // AddToProject runs it, not RunAgentCommand
)

// AgentCommand is one user operation and the values it acted on.
type AgentCommand struct {
	Op             string                 `json:"op"`
	IdempotencyKey string                 `json:"-"`
	AfterSeq       int64                  `json:"after_seq,omitzero"`
	RevisionID     string                 `json:"revision_id,omitzero"`
	RequestID      string                 `json:"request_id,omitzero"`
	Decision       agent.ApprovalDecision `json:"decision,omitzero"`
	DriverID       int64                  `json:"driver_id,omitzero"`
	Text           string                 `json:"text,omitzero"`
	Steps          *[]agent.Step          `json:"steps,omitzero"` // edit plan: the revision's steps when set, [] for none
	Mode           agent.Phase            `json:"mode,omitzero"`
	Title          string                 `json:"title,omitzero"`
	AutoTitle      bool                   `json:"auto_title,omitzero"` // the title came from the instruction
	BaseBranch     string                 `json:"base_branch,omitzero"`
	Agent          int64                  `json:"agent,omitzero"`  // create and settings: the doer's agent the task runs as
	Engine         string                 `json:"engine,omitzero"` // or a one-off pick of the engine and model
	Model          string                 `json:"model,omitzero"`
	Effort         string                 `json:"effort,omitzero"` // a node task's, from its pipeline: a person's one-off pick takes the engine's
	ModelServer    string                 `json:"-"`               // a node task's model server and its source, from its pipeline
	ServerSource   string                 `json:"-"`
	PRIndex        int64                  `json:"pr_index,omitzero"`
	Open           bool                   `json:"open,omitzero"`             // OpOpenPR records the task's standing pull request, which OpenTaskPull opened or found
	Attachments    []string               `json:"attachments,omitzero"`      // UUIDs of the doer's uploads, sent with a create or message
	Reviewers      *[]int64               `json:"reviewers,omitzero"`        // create and settings: the task's reviewers as agent IDs, when set
	Reviews        *bool                  `json:"reviews,omitzero"`          // settings: whether they review each build turn, when set
	MCPAllowed     *string                `json:"mcp_allowed,omitzero"`      // settings: the digest of the repo's MCP servers allowed, when set
	Node           *NodeStart             `json:"node,omitzero"`             // create: a pipeline's agent node, never from a person's request
	Pull           *PullStart             `json:"pull,omitzero"`             // create: a pull request's reviews, never from a person's request
	Fix            *FixStart              `json:"fix,omitzero"`              // create: Fix with an agent's task, from FixSuggestion only
	Publish        *PublishStart          `json:"publish,omitzero"`          // create: Before each push's task, from the publish gate only
	Pipeline       bool                   `json:"pipeline,omitzero"`         // the built-in runner drives a node task, never a person's request
	IssueID        int64                  `json:"issue_id,omitzero"`         // link and unlink
	Closes         bool                   `json:"closes,omitzero"`           // link: the pull request closes the issue on merge
	Issues         []agent.IssueLink      `json:"issues,omitzero"`           // create: the issues the task starts linked to
	TitleFromIssue bool                   `json:"title_from_issue,omitzero"` // create: the one issue linked names the task when every task reader reads it
	Autopilot      bool                   `json:"autopilot,omitzero"`        // create: an epic's auto pilot starts it, never a person's request
	PublicOnly     bool                   `json:"-"`                         // a public-only token's request, which reaches no private issue
	Repos          []TaskRepoPick         `json:"repos,omitzero"`            // create and add: the repos the task changes besides its own
	Repo           string                 `json:"repo,omitzero"`             // remove: the added repo's full name
	MergeOrder     []int64                `json:"merge_order,omitzero"`      // merge order: every repo by ID, home included; Merge all: the open pull requests' repos seen
	MergePRs       map[int64]MergePick    `json:"merge_prs,omitzero"`        // Merge all: each of those pull requests as seen
	Queued         string                 `json:"queued,omitzero"`           // message and unqueue: the waiting message it sends or takes back, as seen
	Now            bool                   `json:"now,omitzero"`              // message: stop the turn it runs in, sending at once
	Turn           string                 `json:"turn,omitzero"`             // message and queue: the turn the sender sees
	KeepFiles      bool                   `json:"keep_files,omitzero"`       // unqueue: its files go back to the sender, so they stay
	WorkspaceMode  agent.WorkspaceMode    `json:"workspace_mode,omitzero"`   // create: same_files in a project, else empty for the repo's mode
	Pick           string                 `json:"-"`                         // create: same_files or own_branch as the request named it, kept as the doer's pick
	Head           string                 `json:"head,omitzero"`             // add to the project: the branch head seen
	OnClash        agent.ClashSide        `json:"on_clash,omitzero"`         // and whose lines to keep
	ClashBase      string                 `json:"clash_base,omitzero"`       // picked for this head of the project
	ByAgent        *AgentAdd              `json:"by_agent,omitzero"`         // add: the agent's add_repo the driver allowed, never a person's request
}

// pipelineTaskRefusal refuses a person's command on a node task, which only its pipeline run drives.
func pipelineTaskRefusal(task *anorak_model.AgentTask) error {
	return agentErr(http.StatusConflict, "pipeline_task", "this task belongs to pipeline run #%d: cancel the run instead", task.NodeRunID)
}

// NodeStart is a node task's first turn and the pipeline run and job it runs for.
type NodeStart struct {
	Turn   agent.NodeTurn   `json:"turn"`
	Origin agent.NodeOrigin `json:"origin"`
}

// AgentCommandResult is what a command answers, and what its receipt stores for a retry.
type AgentCommandResult struct {
	Index    int64        `json:"index"`
	Seq      int64        `json:"seq"`
	Status   agent.Status `json:"status"`
	Replayed bool         `json:"replayed,omitzero"`
	PRIndex  int64        `json:"pr_index,omitzero"` // the pull request Open pull request opened or recorded
	Title    string       `json:"title,omitzero"`    // the title a rename left, as the journal keeps it
	Run      string       `json:"run,omitzero"`      // the Merge all run a click started

	Add *ProjectAddResult `json:"add,omitempty"` // how an Add to the project ended
	// Open pull request across repos, built per caller each time and never stored: why home got none, and each repo's
	Reason string         `json:"-"`
	Repos  []TaskRepoPull `json:"-"`
}

// receiptClaim is how long a running receipt belongs to its claimant before a retry may take it over.
const receiptClaim = 60 * time.Second

var (
	errInProgress = agentErr(http.StatusConflict, "in_progress", "the first request with this key is still running")
	errKeyReused  = agentErr(http.StatusConflict, "idempotency_key_reused", "the key was used for a different request")
	errRelock     = errors.New("the command needs more added repos' locks")
)

// RunAgentCommand runs a user operation once per Idempotency-Key, through a command receipt and the write path.
// index is 0 for a create.
func RunAgentCommand(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, index int64, cmd AgentCommand) (*AgentCommandResult, error) {
	if doer == nil {
		return nil, agentErr(http.StatusForbidden, "forbidden", "sign in first")
	}
	if !CanReadAgents(ctx, perm) {
		return nil, errAgentsNotFound // checked before any receipt, so a lost access cannot replay a stored answer
	}
	if cmd.IdempotencyKey == "" {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "an Idempotency-Key is required")
	}
	if (cmd.Op == OpCreate) != (index == 0) {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "create needs no task, the rest need one")
	}
	scope := "create"
	if index != 0 {
		scope = strconv.FormatInt(index, 10)
	}
	canonical, err := json.MarshalDeterministic(cmd)
	if err != nil {
		return nil, err
	}
	key := commandKey(doer, repo, scope, cmd)
	request := serverDigest(string(canonical))

	receipt, replay, err := reserveReceipt(ctx, repo, key, request, index)
	if err != nil {
		return nil, err
	}
	if replay != nil {
		if _, has, err := anorak_model.GetAgentTask(ctx, repo.ID, replay.Index); err != nil {
			return nil, err
		} else if !has { // deleted since
			return nil, errAgentsNotFound
		}
		return replay, nil
	}
	if replay, err := lookupCommand(ctx, repo, receipt.TaskIndex, cmd.Op == OpCreate, key, request); err != nil || replay != nil {
		if err != nil {
			return nil, err
		}
		if cmd.Op == OpOpenPR || cmd.Op == OpRename {
			if task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, receipt.TaskIndex); err != nil {
				return nil, err
			} else if has && cmd.Op == OpOpenPR {
				replay.PRIndex = task.PRIndex
			} else if has {
				if replay.Title, err = renamedTitle(ctx, repo, task, replay.Seq, cmd.Title); err != nil {
					return nil, err
				}
			}
		}
		return finishReceipt(ctx, receipt, replay)
	}

	if startsBranch(ctx, repo, receipt.TaskIndex, cmd) {
		if ok, err := CanRunAgents(ctx, doer, perm, repo); err == nil && ok {
			fetchUpstreamIfStale(ctx, repo) // outside the repo's lock, before the branch is cut
		}
	}
	result := &AgentCommandResult{Index: receipt.TaskIndex}
	client := &agent.ClientRef{Key: key, Request: request}
	hadBranch, startedRun, queued := false, "", false
	var leftBy int64
	var left *agent.QueuedMessage // the old driver's waiting message, which a takeover drops
	planWrite := func(task *anorak_model.AgentTask) (*writePlan, error) {
		hadBranch = task != nil && task.Branch != ""
		if task != nil {
			replay, err := commandInJournal(ctx, repo, nil, task, key, request)
			if err != nil {
				return nil, err
			}
			if replay != nil {
				*result = *replay
				return &writePlan{done: true}, nil
			}
		}
		if task != nil && task.PullID != 0 && cmd.Op != OpStop {
			return nil, pullTaskRefusal(ctx, task)
		}
		run := cmd
		if cmd.Op == OpQueue || cmd.Op == OpUnqueue {
			if queued, err = planQueue(ctx, doer, perm, repo, task, cmd, receipt, result); err != nil || queued {
				return &writePlan{done: true}, err
			}
			run.Op, run.AfterSeq = OpMessage, task.HeadSeq
		}
		if cmd.Op == OpTakeover && task != nil {
			left, leftBy = task.Queued, task.DriverID
		}
		events, err := planCommand(ctx, doer, perm, repo, task, receipt.TaskIndex, run)
		if err != nil {
			return nil, err
		}
		sanitizer, err := newTaskSanitizer(ctx, task)
		if err != nil {
			return nil, err
		}
		for i := range events {
			if events[i].Data, _, err = sanitizer.SanitizeData(events[i].Data, false); err != nil {
				return nil, agentErr(http.StatusRequestEntityTooLarge, "too_large", "%v", err)
			}
		}
		events[0].Client = client
		if cmd.Op == OpMergeAll {
			var d agent.MergeAllStarted
			_ = json.Unmarshal(events[0].Data, &d)
			startedRun = d.Run
		}
		return &writePlan{events: events}, nil
	}
	var written *writeResult
	for try := 1; ; try++ {
		var lockKeys []string
		if lockKeys, err = commandRepoLocks(ctx, repo, receipt.TaskIndex, cmd); err != nil {
			return nil, err
		}
		var release func()
		if release, err = lockAll(ctx, lockKeys); err != nil { // added repos' locks, taken before home's
			return nil, err
		}
		written, err = appendAgentTask(ctx, repo, receipt.TaskIndex, func(task *anorak_model.AgentTask) (*writePlan, error) {
			need, err := commandRepoLocks(ctx, repo, receipt.TaskIndex, cmd)
			if err != nil {
				return nil, err
			}
			if slices.ContainsFunc(need, func(k string) bool { return !slices.Contains(lockKeys, k) }) {
				return nil, errRelock // a repo added since needs its naming lock too
			}
			return planWrite(task)
		})
		release()
		if !errors.Is(err, errRelock) {
			break
		} else if try == 3 {
			err = errAgentsBusy
			break
		}
	}
	if err != nil {
		var refused *AgentError
		if errors.As(err, &refused) && (refused.Status < http.StatusInternalServerError || refused == errAgentsBusy) {
			if relErr := releaseReceipt(ctx, receipt, cmd.Op == OpCreate); relErr != nil {
				return nil, relErr
			}
		}
		return nil, err
	}
	if queued {
		publishStateHint(repo.ID, receipt.TaskIndex)
		publishAgentTasks(doer.ID)
		return result, nil
	}
	if left != nil && written.task != nil && written.task.QueuedID == "" {
		for _, ref := range left.Attachments { // the old driver may have put one in another message since
			_, err := RemoveUnsentAttachment(ctx, repo, &user_model.User{ID: leftBy}, ref.ID)
			logAgentError("waiting message's file", repo, receipt.TaskIndex, err)
		}
	}
	if cmd.Op == OpOpenPR && written.task != nil {
		result.PRIndex = written.task.PRIndex
	}
	if cmd.Op == OpMergeAll && written.task != nil {
		if !result.Replayed {
			result.Run = startedRun
		}
		pushMergeAll(written.task.ID) // also on a replay, which reconciliation would otherwise wait for
	}
	if cmd.Op == OpRename && result.Replayed && written.task != nil { // found under the lock, written by a claimant since
		if result.Title, err = renamedTitle(ctx, repo, written.task, result.Seq, cmd.Title); err != nil {
			return nil, err
		}
	}
	if !result.Replayed {
		if written.committed == nil {
			return nil, errAgentsBusy
		}
		// what this command's own commit left, not a later writer's
		result.Seq, result.Status = written.committed.HeadSeq, written.committed.Status
		if cmd.Op == OpRename {
			result.Title = written.committed.Title
		}
		if cmd.Op == OpCreate && written.task != nil {
			createTitleJob(ctx, written.task, written.committed.Title, cmd.AutoTitle, cmd.Text)
			logAgentError("pick", repo, written.task.Index, RememberCreatedPick(ctx, doer, repo, cmd.Pick))
		}
		if !hadBranch && written.task != nil && written.task.Branch != "" { // this command assigned it
			logAgentError("task branch", repo, written.task.Index, ensureTaskBranch(ctx, repo, written.task.Index))
		}
		if addedReposOn() && written.task != nil && written.task.Branch != "" && (len(cmd.Repos) > 0 || !hadBranch) { // after home's lock is let go
			logAgentError("added repo branches", repo, written.task.Index, ensureTaskRepoBranches(ctx, repo, written.task.Index))
		}
	}
	if written.task != nil && needsPullLines(written.task) {
		logAgentError("pull request lines", repo, written.task.Index, syncTaskPullLines(ctx, repo, written.task.Index))
	}
	if cmd.Op == OpApprovePlan && written.task != nil { // the approved revision's epic, before the build turn changes a file
		syncEpicIfMaking(ctx, repo, written.task.Index)
	}
	return finishReceipt(ctx, receipt, result)
}

// commandKey is the doer's command's receipt key: its Idempotency-Key, scoped to the doer, the repo, the task (or
// "create") and the operation.
func commandKey(doer *user_model.User, repo *repo_model.Repository, scope string, cmd AgentCommand) string {
	return serverDigest(strconv.FormatInt(doer.ID, 10), strconv.FormatInt(repo.ID, 10), scope, cmd.Op, cmd.IdempotencyKey)
}

// commandReceipted reports whether the doer's command on the task has a receipt, so it replays rather than acts again.
func commandReceipted(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, index int64, cmd AgentCommand) (bool, error) {
	return db.GetEngine(ctx).Where("client_key = ?", commandKey(doer, repo, strconv.FormatInt(index, 10), cmd)).Exist(new(anorak_model.AgentReceipt))
}

// releaseReceipt frees the key of a command refused before anything was written, unless another claimant took the
// receipt over. A create's receipt stays, with its claim given up, because an earlier claimant may still write its
// index, so a retry must take it over and target the same ref.
func releaseReceipt(ctx context.Context, receipt *anorak_model.AgentReceipt, create bool) error {
	sess := db.GetEngine(ctx).Table(receipt).Where("id = ? AND claim_token = ?", receipt.ID, receipt.ClaimToken)
	var err error
	if create {
		_, err = sess.Update(map[string]any{"claimed_at": 0})
	} else if _, err = sess.Delete(new(anorak_model.AgentReceipt)); err == nil {
		publishStateHint(receipt.RepoID, receipt.TaskIndex)
	}
	return err
}

func newClaimToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// reserveReceipt reserves the command's key, takes over a receipt a crashed or stalled claimant left, or returns the
// stored response of a finished one.
func reserveReceipt(ctx context.Context, repo *repo_model.Repository, key, request string, index int64) (*anorak_model.AgentReceipt, *AgentCommandResult, error) {
	if existing, has, err := db.Get[anorak_model.AgentReceipt](ctx, builder.Eq{"client_key": key}); err != nil || has {
		if err != nil {
			return nil, nil, err
		}
		return claimExisting(ctx, existing, request)
	}
	if index == 0 {
		var err error
		if index, err = anorak_model.NextAgentTaskIndex(ctx, repo.ID); err != nil {
			return nil, nil, err
		}
	}
	receipt := &anorak_model.AgentReceipt{
		OwnerID: repo.OwnerID, RepoID: repo.ID, ClientKey: key, Request: request, State: anorak_model.ReceiptRunning,
		ClaimToken: newClaimToken(), ClaimedAt: time.Now().UnixMilli(), TaskIndex: index,
	}
	if err := db.Insert(ctx, receipt); err != nil {
		existing, has, getErr := db.Get[anorak_model.AgentReceipt](ctx, builder.Eq{"client_key": key})
		if getErr != nil || !has {
			return nil, nil, err
		}
		return claimExisting(ctx, existing, request)
	}
	return receipt, nil, nil
}

func claimExisting(ctx context.Context, receipt *anorak_model.AgentReceipt, request string) (*anorak_model.AgentReceipt, *AgentCommandResult, error) {
	if receipt.Request != request {
		return nil, nil, errKeyReused
	}
	if receipt.State == anorak_model.ReceiptDone {
		var stored AgentCommandResult
		if err := json.Unmarshal([]byte(receipt.Response), &stored); err != nil {
			return nil, nil, err
		}
		stored.Replayed = true
		return nil, &stored, nil
	}
	if time.Since(time.UnixMilli(receipt.ClaimedAt)) < receiptClaim {
		return nil, nil, errInProgress
	}
	token, now := newClaimToken(), time.Now().UnixMilli()
	n, err := db.GetEngine(ctx).Table(receipt).Where("id = ? AND claim_token = ?", receipt.ID, receipt.ClaimToken).
		Update(map[string]any{"claim_token": token, "claimed_at": now})
	if err != nil {
		return nil, nil, err
	}
	if n == 0 {
		return nil, nil, errInProgress // another retry took it over first
	}
	receipt.ClaimToken, receipt.ClaimedAt = token, now
	return receipt, nil, nil
}

// lookupCommand finds a command the journal already holds: in its task, or for a create in any task of the repo,
// after projecting every task ref the projection lacks. It runs for every reservation, so a written command is
// recognized also after its receipt is gone.
func lookupCommand(ctx context.Context, repo *repo_model.Repository, index int64, create bool, key, request string) (*AgentCommandResult, error) {
	j, err := resolveAgentJournal(ctx, repo)
	if err != nil {
		return nil, err
	}
	agentJournalStep("resolved")
	if create {
		if err := catchUpAgentTasksIn(ctx, repo, j); err != nil {
			return nil, err
		}
		return commandInJournal(ctx, repo, j, nil, key, request)
	}
	task, _, err := catchUpTask(ctx, repo, j, index)
	if err != nil || task == nil {
		return nil, err
	}
	return commandInJournal(ctx, repo, j, task, key, request)
}

func commandInJournal(ctx context.Context, repo *repo_model.Repository, j *agentJournal, task *anorak_model.AgentTask, key, request string) (*AgentCommandResult, error) {
	var taskID int64
	if task != nil {
		taskID = task.ID
	}
	e, has, err := anorak_model.FindAgentEventByClientKey(ctx, repo.ID, taskID, key)
	if err != nil || !has {
		return nil, err
	}
	if e.ClientRequest != request {
		return nil, errKeyReused
	}
	if task == nil {
		t, has, err := db.GetByID[anorak_model.AgentTask](ctx, e.TaskID)
		if err != nil || !has {
			return nil, err
		}
		task = t
	}
	if j == nil { // the write path's, under its agent lock, so it resolves where that write goes
		if j, err = resolveAgentJournal(ctx, repo); err != nil {
			return nil, err
		}
	}
	return resultFromCommit(ctx, j, task.Index, e.Commit)
}

// renamedTitle is the title a committed rename at seq left, not what a later rename made of it.
func renamedTitle(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, seq int64, asked string) (string, error) {
	j, err := resolveAgentJournal(ctx, repo)
	if err != nil {
		return "", err
	}
	events, _, err := listAgentEventsUntil(ctx, j, task, seq-1, seq, 1)
	if err != nil {
		return "", err
	}
	var d agent.TaskRenamed
	if len(events) == 1 && events[0].Kind == agent.KindTaskRenamed && json.Unmarshal(events[0].Data, &d) == nil {
		return d.Title, nil
	}
	return agent.CleanLine(asked), nil // a no-op: the title already was the one asked for
}

// resultFromCommit rebuilds a written command's first answer from the journal commit that holds it: the commit's last
// seq and the status it left, which is what the command answered when it ran.
func resultFromCommit(ctx context.Context, j *agentJournal, index int64, commit string) (*AgentCommandResult, error) {
	repo, err := j.facade(ctx)
	if err != nil {
		return nil, err
	}
	content, _, err := gitcmd.NewCommand("cat-file", "blob").AddDynamicArguments(commit + ":task.json").WithRepo(repo).RunStdBytes(ctx)
	if err != nil {
		return nil, err
	}
	var meta journal.Meta
	if err := json.Unmarshal(content, &meta); err != nil {
		return nil, err
	}
	return &AgentCommandResult{Index: index, Seq: meta.HeadSeq, Status: meta.Status, Replayed: true}, nil
}

// storeReceipt stores the response, reporting whether this process still held the claim.
func storeReceipt(ctx context.Context, receipt *anorak_model.AgentReceipt, result *AgentCommandResult) (bool, error) {
	stored := *result
	stored.Replayed = false
	b, err := json.Marshal(stored)
	if err != nil {
		return false, err
	}
	n, err := db.GetEngine(ctx).Table(receipt).Where("id = ? AND claim_token = ?", receipt.ID, receipt.ClaimToken).
		Update(map[string]any{"state": anorak_model.ReceiptDone, "response": string(b), "done_unix": time.Now().Unix()})
	return n == 1, err
}

// finishReceipt stores the response, conditioned on still holding the claim. A process that lost its claim answers
// with the winner's stored response, or in_progress while the winner is still running.
func finishReceipt(ctx context.Context, receipt *anorak_model.AgentReceipt, result *AgentCommandResult) (*AgentCommandResult, error) {
	stored, err := storeReceipt(ctx, receipt, result)
	if err != nil {
		return nil, err
	}
	if stored {
		publishStateHint(receipt.RepoID, receipt.TaskIndex) // a running receipt hides the task's delete
		return result, nil
	}
	current, has, err := db.GetByID[anorak_model.AgentReceipt](ctx, receipt.ID)
	if err != nil {
		return nil, err
	}
	if !has || current.State != anorak_model.ReceiptDone {
		return nil, errInProgress
	}
	var theirs AgentCommandResult
	if err := json.Unmarshal([]byte(current.Response), &theirs); err != nil {
		return nil, err
	}
	theirs.Replayed = true
	return &theirs, nil
}

// planCommand validates a command against the task's current state and gives the events it writes. A command that
// would change nothing writes command.noop, so every finished command is in the journal.
func planCommand(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask, index int64, cmd AgentCommand) ([]agent.Envelope, error) {
	user := agent.Actor{Type: agent.ActorUser, UserID: doer.ID}
	system := agent.Actor{Type: agent.ActorSystem}
	ev := func(kind agent.Kind, actor agent.Actor, data any) agent.Envelope {
		b, _ := json.Marshal(data)
		return agent.Envelope{Kind: kind, Actor: actor, Data: b}
	}
	refuse := func(code, msg string) error { return agentErr(http.StatusConflict, code, "%s", msg) }
	stale := func(msg, field string, current any) error {
		e := agentErr(http.StatusConflict, "stale", "%s", msg)
		e.Current = map[string]any{field: current}
		return e
	}
	forbidden := agentErr(http.StatusForbidden, "forbidden", "not allowed on this task")
	canRun := func() error {
		ok, err := CanRunAgents(ctx, doer, perm, repo)
		if err != nil {
			return err
		}
		if !ok {
			return forbidden
		}
		return nil
	}
	isDriver := func() error {
		if task.DriverID != doer.ID {
			return forbidden
		}
		return canRun()
	}
	allowed := func(trigger agent.Trigger) error {
		if _, err := agent.Next(task.Status, trigger); err != nil {
			return refuse("invalid_transition", err.Error())
		}
		return nil
	}
	checkText := func() error {
		if err := agent.CheckUserText(cmd.Text); err != nil {
			return agentErr(http.StatusRequestEntityTooLarge, "too_large", "the text is over %d bytes", agent.MaxFieldBytes)
		}
		return nil
	}
	// the turn a command queues runs as the task's agent as it is now (a create picks it below), on its engine's login;
	// a turn's driver is the doer for a create or takeover, else the task's driver
	var coding agent.Copy
	var fallback *agent.TurnFallback // the turn moved to the driver's next agent as it queued
	logins := map[int64]agent.Login{}
	takeLogins := func(m agent.AIModel) error {
		for _, id := range []int64{doer.ID, cmp.Or(driverOf(task), doer.ID)} {
			if _, done := logins[id]; !done {
				login, err := driverLogin(ctx, repo, id, m)
				if err != nil {
					return err
				}
				logins[id] = login
			}
		}
		return nil
	}
	if task != nil {
		var err error
		if coding, err = currentCopy(ctx, task.DriverID, task.Agent); err != nil {
			return nil, err
		}
		if err := takeLogins(coding.AIModel); err != nil {
			return nil, err
		}
	}
	// skipServer moves the turn the driver queues to their next agent when the one it would run as is on a model server
	// that isn't set up on the host or didn't answer its last check
	skipServer := func(driverID int64) error {
		if fallback != nil {
			return nil
		}
		next, skipped, err := queueSkip(ctx, repo, driverID, coding)
		if err != nil || skipped == nil {
			return err
		}
		coding, fallback = next, skipped
		clear(logins)
		return takeLogins(coding.AIModel)
	}
	turnStart := func(mode agent.Phase, driverID int64) agent.Envelope {
		id := turnIdentity(repo, coding, doer.ID, driverID, logins[driverID])
		id.Fallback = fallback
		e := ev(agent.KindTurnStarted, system, agent.TurnStarted{Mode: mode, Identity: id})
		e.Turn = newAgentID()
		return e
	}
	// queueTurn is start and the turn it queues, recording first, when it moved, that the task runs as the next agent now
	queueTurn := func(start agent.Envelope, mode agent.Phase, driverID int64) ([]agent.Envelope, error) {
		if err := skipServer(driverID); err != nil {
			return nil, err
		}
		batch := startsTurn(start, turnStart(mode, driverID))
		if fallback != nil {
			moved := coding
			batch = slices.Insert(batch, 1, ev(agent.KindTaskSettings, system, agent.TaskSettings{Engine: moved.Engine, Model: moved.Model, Effort: moved.Effort, Agent: &moved}))
		}
		return batch, nil
	}
	voidApproval := func(reason string) []agent.Envelope {
		if task.PendingApproval == "" {
			return nil
		}
		return []agent.Envelope{ev(agent.KindApprovalVoided, system, agent.ApprovalVoided{RequestID: task.PendingApproval, Reason: reason})}
	}
	noop := func() []agent.Envelope {
		return []agent.Envelope{ev(agent.KindCommandNoop, user, agent.CommandNoop{Operation: cmd.Op})}
	}

	if cmd.Op == OpCreate {
		if task != nil {
			return nil, refuse("exists", "the task already exists")
		}
		if err := canRun(); err != nil {
			return nil, err
		}
		if err := checkText(); err != nil {
			return nil, err
		}
		if cmd.Title == "" || cmd.BaseBranch == "" || cmd.Node != nil && cmd.Engine == "" {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "a task needs a title, a base branch and an agent or engine")
		}
		first := cmp.Or(cmd.Mode, agent.PhasePlan)
		if cmd.Fix != nil && (cmd.Node != nil || cmd.Pull != nil || cmd.Mode != agent.PhaseBuild || len(cmd.Attachments) > 0 || len(cmd.Issues) > 0 || len(cmd.Repos) > 0 ||
			cmd.WorkspaceMode != "" || cmd.Autopilot || cmd.Fix.Origin.PullID <= 0 || cmd.Fix.Origin.CommentID <= 0 || cmd.Fix.Start == "") {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "a fix task builds from the pull request's head, with nothing else")
		}
		if cmd.Publish != nil && (cmd.Fix != nil || cmd.Node != nil || cmd.Pull != nil || cmd.Mode != agent.PhaseBuild || len(cmd.Attachments) > 0 || len(cmd.Issues) > 0 ||
			len(cmd.Repos) > 0 || cmd.WorkspaceMode != "" || cmd.Autopilot || (&agent.NodeOrigin{Publish: &cmd.Publish.Origin}).Check() != nil || cmd.Publish.Start == "") {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "a publish task builds from the commit about to go out, with nothing else")
		}
		if cmd.Pull != nil && (cmd.Node != nil || cmd.Mode != "" || len(cmd.Attachments) > 0 || len(cmd.Issues) > 0 || len(cmd.Repos) > 0 || cmd.WorkspaceMode != "" ||
			cmd.Pull.Origin.ID <= 0 || cmd.Pull.Origin.Index <= 0 || len(cmd.Pull.Reviewers) == 0) {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "a pull request's task needs the pull request, its reviewers and nothing a person sends")
		}
		if cmd.Node != nil {
			if err := cmd.Node.Turn.Check(); err != nil || len(cmd.Attachments) > 0 || cmd.Mode != "" {
				return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "a node task needs a valid node and nothing a person sends: %v", err)
			}
			first = agent.PhaseNode
		} else if !first.Valid() {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "mode must be plan or build")
		}
		var err error
		var pullReviewers []agent.Copy
		if cmd.Pull != nil { // no coding turn runs: the task runs as its first reviewer
			if pullReviewers, err = reviewerCopies(ctx, doer.ID, cmd.Pull.Reviewers, nil); err != nil {
				return nil, err
			}
			coding = pullReviewers[0]
		} else if cmd.Node != nil { // a pipeline's node runs its YAML's engine, model and effort, with no person's instructions
			coding, err = oneOffCopy(ctx, doer, agent.AIModel{Engine: cmd.Engine, Model: cmd.Model, Server: cmd.ModelServer, ServerSource: cmd.ServerSource})
			coding.Effort = cmd.Effort
		} else if cmd.Publish != nil { // Before each push's engine, model and effort, as the admin saved them
			coding, err = oneOffCopy(ctx, doer, agent.AIModel{Engine: cmd.Engine, Model: cmd.Model})
			coding.Effort = cmd.Effort
		} else if picked, ok, pickErr := pickedCopy(ctx, doer, cmd); pickErr != nil || ok {
			coding, err = picked, pickErr
		} else {
			coding, err = defaultCodingCopy(ctx, doer, repo)
		}
		if err != nil {
			return nil, err
		}
		picked := coding
		if cmd.Node == nil && cmd.Pull == nil {
			if err := skipServer(doer.ID); err != nil {
				return nil, err
			}
		}
		if cmd.Pull == nil {
			if err := checkSettings(ctx, repo, doer.ID, coding.AIModel, true); err != nil {
				return nil, err
			}
		}
		if err := takeLogins(coding.AIModel); err != nil {
			return nil, err
		}
		if len(cmd.Issues) > agent.MaxIssueLinks {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "a task links at most %d issues", agent.MaxIssueLinks)
		}
		title, autoTitle := cmd.Title, cmd.AutoTitle
		for i, l := range cmd.Issues {
			if slices.ContainsFunc(cmd.Issues[:i], func(o agent.IssueLink) bool { return o.IssueID == l.IssueID }) {
				return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "each issue is linked once")
			}
			issue, err := LinkableIssue(ctx, doer, perm, repo, l.IssueID, cmd.PublicOnly)
			if err != nil {
				return nil, err
			}
			if cmd.TitleFromIssue && len(cmd.Issues) == 1 {
				if open, err := OpenToTaskReaders(ctx, repo, issue); err != nil {
					return nil, err
				} else if open {
					title, autoTitle = agent.TitleFromText(issue.Title, title), false
				}
			}
		}
		attachments, err := createAttachments(ctx, repo, doer, cmd.Attachments)
		if err != nil {
			return nil, err
		}
		repoSetting, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID)
		if err != nil {
			return nil, err
		}
		mode := repoSetting.WorkspaceMode.OrDefault()
		if cmd.Pull != nil || cmd.Fix != nil || cmd.Publish != nil { // a fix or a publish task lands its own branch's commits
			mode = agent.WorkspaceWorktree
		}
		if cmd.WorkspaceMode == agent.WorkspaceSameFiles {
			if err := sameFilesRefusal(ctx, repo, doer, cmd); err != nil {
				return nil, err
			}
			mode = agent.WorkspaceSameFiles
		} else if cmd.WorkspaceMode != "" {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "workspace_mode is same_files or own_branch")
		}
		perms, err := AgentPermissionsOf(ctx, doer)
		if err != nil {
			return nil, err
		}
		var reviewers []agent.Copy
		switch {
		case cmd.Node != nil: // no review loop, and nothing runs unasked but the node's own tools
			perms[agent.GroupCommands] = agent.PermissionAsk
		case cmd.Pull != nil:
			perms[agent.GroupCommands] = agent.PermissionAsk
			reviewers = pullReviewers
		case mode == agent.WorkspaceSameFiles: // its work is in the project before a review could hold it back
		case cmd.Publish != nil: // the agent is the check, and the push waits on it
		case cmd.Reviewers != nil:
			reviewers, err = reviewerCopies(ctx, doer.ID, *cmd.Reviewers, nil)
		default:
			reviewers, err = defaultReviewerCopies(ctx, doer.ID, repo.ID)
		}
		if err != nil {
			return nil, err
		}
		task = &anorak_model.AgentTask{
			Index: index, Title: title, BaseBranch: cmd.BaseBranch, DriverID: doer.ID, Engine: picked.Engine, Model: picked.Model,
			Effort: picked.Effort, Agent: picked, WorkspaceMode: mode,
		}
		created := agent.TaskCreated{
			Title: title, BaseBranch: cmd.BaseBranch, Engine: picked.Engine, Model: picked.Model, DriverID: doer.ID, Text: cmd.Text,
			WorkspaceMode: mode, AllowAll: perms[agent.GroupCommands] == agent.PermissionDo, Permissions: perms, Effort: picked.Effort, Agent: &picked, Reviewers: reviewers, Reviews: len(reviewers) > 0,
			Attachments: attachments, AutoTitle: autoTitle, Issues: cmd.Issues, Autopilot: cmd.Autopilot,
		}
		if first == agent.PhaseBuild && mode == agent.WorkspaceSameFiles {
			created.Mode = first
		} else if first == agent.PhaseBuild {
			sanitizer, err := newTaskSanitizer(ctx, nil)
			if err != nil {
				return nil, err
			}
			named := *task
			named.Title = sanitizer.String(cmd.Title) // the branch is named from the title the journal keeps, never a secret it held
			created.Mode = first
			if created.Branch, created.BranchSHA, err = newTaskBranch(ctx, repo, &named); err != nil {
				return nil, err
			}
			if cmd.Fix != nil { // the pull request's head as the request read it, never the upstream's
				created.BranchSHA = cmd.Fix.Start
			}
			if cmd.Publish != nil { // the commit the attempt checks, never the branch's head now
				created.BranchSHA = cmd.Publish.Start
			}
		}
		issueIDs := make([]int64, 0, len(cmd.Issues))
		for _, l := range cmd.Issues {
			issueIDs = append(issueIDs, l.IssueID)
		}
		named := *task
		named.Branch = created.Branch
		sanitizer, err := newTaskSanitizer(ctx, nil)
		if err != nil {
			return nil, err
		}
		if (cmd.Node != nil || cmd.Autopilot) && len(cmd.Repos) > 0 {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "only a person's task changes other repositories")
		}
		repoEvents, err := planAddedRepos(ctx, doer, repo, &named, sanitizer.String(cmd.Title), issueIDs, cmd.Repos)
		if err != nil {
			return nil, err
		}
		if cmd.Pull != nil { // idle until a round's own events queue it
			created.Origin = &agent.NodeOrigin{Pull: &cmd.Pull.Origin}
			return []agent.Envelope{ev(agent.KindTaskCreated, user, created)}, nil
		}
		if cmd.Fix != nil {
			created.Origin = &agent.NodeOrigin{Fix: &cmd.Fix.Origin}
		}
		if cmd.Publish != nil {
			created.Origin = &agent.NodeOrigin{Publish: &cmd.Publish.Origin}
		}
		if cmd.Node != nil {
			started := turnStart(first, doer.ID)
			created.Origin = &cmd.Node.Origin
			node := cmd.Node.Turn
			d := agent.TurnStarted{Mode: first, Identity: turnIdentity(repo, coding, doer.ID, doer.ID, logins[doer.ID]), Node: &node}
			d.Identity.Agent = nil
			started.Data, _ = json.Marshal(d)
			return startsTurn(ev(agent.KindTaskCreated, user, created), started), nil
		}
		batch, err := queueTurn(ev(agent.KindTaskCreated, user, created), first, doer.ID)
		if err != nil {
			return nil, err
		}
		return slices.Insert(batch, 1, repoEvents...), nil // after task.created, before the turn's events
	}
	if task == nil {
		return nil, errAgentsNotFound
	}
	if task.NodeRunID != 0 && !cmd.Pipeline {
		return nil, pipelineTaskRefusal(task)
	}
	if cmd.Op != OpStop && cmd.Op != OpClose && cmd.Op != OpArchive && !AgentsEligible(ctx, repo) {
		return nil, agentErr(http.StatusForbidden, "not_eligible", "agents cannot run in this repository")
	}

	switch cmd.Op {
	case OpComment:
		if !CanReadAgents(ctx, perm) {
			return nil, forbidden
		}
		if err := checkText(); err != nil {
			return nil, err
		}
		return []agent.Envelope{ev(agent.KindComment, user, agent.Comment{Text: cmd.Text})}, nil

	case OpMessage:
		if err := isDriver(); err != nil {
			return nil, err
		}
		if err := checkText(); err != nil {
			return nil, err
		}
		if !cmd.Mode.Valid() {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "mode must be plan or build")
		}
		text, files := cmd.Text, cmd.Attachments
		var stop []agent.Envelope
		if cmd.Now { // what the sender saw is the turn it ends and the waiting message it takes along, not the head
			if cmd.Queued != task.QueuedID {
				return nil, errQueueMoved(task)
			}
			if cmd.Turn != task.TurnID {
				return nil, stale("another turn started since", "turn", task.TurnID)
			}
			text, files = withQueued(task.Queued, text, files)
			if err := agent.CheckUserText(text); err != nil {
				return nil, agentErr(http.StatusRequestEntityTooLarge, "too_large", "the text is over %d bytes", agent.MaxFieldBytes)
			}
			if task.Status.IsActive() {
				stop = append(voidApproval("stopped"), ev(agent.KindTaskStopped, user, agent.TaskStopped{Reason: "driver"}))
			}
		} else if cmd.AfterSeq != task.HeadSeq {
			return nil, stale("the task moved on since after_seq", "after_seq", task.HeadSeq)
		}
		attachments, err := messageAttachments(ctx, repo, doer, files, cmd.Queued)
		if err != nil {
			return nil, err
		}
		reopens := task.Status == agent.StatusDone // a message to a completed task reopens it, as Reopen does, then runs
		if reopens {
			if _, err := agent.Next(agent.StatusIdle, agent.TriggerMessage); err != nil {
				return nil, refuse("invalid_transition", err.Error())
			}
		} else if len(stop) == 0 {
			if err := allowed(agent.TriggerMessage); err != nil {
				return nil, err
			}
		}
		if err := sameFilesWorkRefusal(ctx, repo, task, cmd.Mode); err != nil {
			return nil, err
		}
		message := agent.MessageUser{Text: text, Mode: cmd.Mode, Attachments: attachments}
		if cmd.Now {
			message.Queued = cmd.Queued
		}
		if cmd.Mode == agent.PhaseBuild && task.Branch == "" && task.WorkspaceMode != agent.WorkspaceSameFiles {
			if message.Branch, message.BranchSHA, err = newTaskBranch(ctx, repo, task); err != nil {
				return nil, err
			}
			if message.RepoBranches, err = planRepoBranches(ctx, repo, task); err != nil {
				return nil, err
			}
		}
		batch, err := queueTurn(ev(agent.KindMessageUser, user, message), cmd.Mode, task.DriverID)
		if err != nil {
			return nil, err
		}
		if reopens {
			batch = append([]agent.Envelope{ev(agent.KindTaskReopened, user, struct{}{})}, batch...)
		}
		return append(stop, batch...), nil

	case OpEditPlan, OpApprovePlan:
		if err := isDriver(); err != nil {
			return nil, err
		}
		latest, has, err := anorak_model.GetAgentPlanRevision(ctx, task.ID, task.LatestRevision)
		if err != nil {
			return nil, err
		}
		if !has {
			return nil, refuse("no_plan", "the task has no plan yet")
		}
		if latest.RevisionID != cmd.RevisionID {
			return nil, stale("revision_id is not the latest plan revision", "revision_id", latest.RevisionID)
		}
		if cmd.Op == OpEditPlan {
			if err := checkText(); err != nil {
				return nil, err
			}
			if err := allowed(agent.TriggerPlanEdited); err != nil {
				return nil, err
			}
			steps := latest.Steps
			if cmd.Steps != nil {
				if steps = agent.CleanSteps(*cmd.Steps); len(steps) > 0 {
					if err := agent.ValidSteps(steps); err != nil {
						return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "steps: %v", err)
					}
				}
			}
			return []agent.Envelope{ev(agent.KindPlanRevised, user, agent.PlanRevised{RevisionID: newAgentID(), Number: latest.Number + 1, Text: cmd.Text, BasedOn: latest.RevisionID, Steps: steps})}, nil
		}
		if err := allowed(agent.TriggerPlanApproved); err != nil {
			return nil, err
		}
		if task.ApprovedRevision >= latest.Number {
			return nil, refuse("already_approved", "the latest plan is approved already")
		}
		if err := sameFilesWorkRefusal(ctx, repo, task, agent.PhaseBuild); err != nil {
			return nil, err
		}
		approved := agent.PlanApproved{RevisionID: latest.RevisionID, Number: latest.Number}
		if task.Branch == "" && task.WorkspaceMode != agent.WorkspaceSameFiles {
			if approved.Branch, approved.BranchSHA, err = newTaskBranch(ctx, repo, task); err != nil {
				return nil, err
			}
			if approved.RepoBranches, err = planRepoBranches(ctx, repo, task); err != nil {
				return nil, err
			}
		}
		return queueTurn(ev(agent.KindPlanApproved, user, approved), agent.PhaseBuild, task.DriverID)

	case OpAnswer:
		if err := isDriver(); err != nil {
			return nil, err
		}
		if task.PendingApproval == "" || cmd.RequestID != task.PendingApproval {
			return nil, stale("request_id is not pending", "request_id", task.PendingApproval)
		}
		// a row projected before the answers were kept has none, and takes any
		if !cmd.Decision.Valid() || task.PendingOptions != "" && !slices.Contains(strings.Split(task.PendingOptions, ","), string(cmd.Decision)) {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "the request doesn't offer that decision")
		}
		if err := allowed(agent.TriggerApprovalAnswered); err != nil {
			return nil, err
		}
		return []agent.Envelope{ev(agent.KindApprovalAnswered, user, agent.ApprovalAnswered{RequestID: cmd.RequestID, Decision: cmd.Decision})}, nil

	case OpStop, OpClose:
		if task.DriverID != doer.ID && !perm.IsAdmin() {
			return nil, forbidden
		}
		if cmd.Op == OpStop {
			if !task.Status.IsActive() {
				return noop(), nil
			}
			reason := "driver"
			if task.DriverID != doer.ID {
				reason = "admin"
			}
			return append(voidApproval("stopped"), ev(agent.KindTaskStopped, user, agent.TaskStopped{Reason: reason})), nil
		}
		if task.Status == agent.StatusDone {
			return noop(), nil
		}
		return append(voidApproval("closed"), ev(agent.KindTaskClosed, user, agent.TaskClosed{Reason: "closed"})), nil

	case OpArchive:
		if task.DriverID != doer.ID && !perm.IsAdmin() {
			return nil, forbidden
		}
		if task.Archived {
			return noop(), nil
		}
		return append(voidApproval("closed"), ev(agent.KindTaskClosed, user, agent.TaskClosed{Reason: agent.CloseArchived})), nil

	case OpReopen:
		if task.DriverID != doer.ID && !perm.IsAdmin() {
			return nil, forbidden
		}
		if task.Status != agent.StatusDone {
			return noop(), nil
		}
		return []agent.Envelope{ev(agent.KindTaskReopened, user, struct{}{})}, nil

	case OpResume:
		if err := isDriver(); err != nil {
			return nil, err
		}
		if cmd.AfterSeq != task.HeadSeq {
			return nil, stale("the task moved on since after_seq", "after_seq", task.HeadSeq)
		}
		if err := allowed(agent.TriggerResumed); err != nil {
			return nil, err
		}
		turn, has, err := anorak_model.GetAgentTurn(ctx, task.TurnID)
		if err != nil {
			return nil, err
		}
		if has && (turn.Mode == agent.PhaseReview || turn.Fix != nil) {
			resume := resumeReview
			if turn.Fix != nil {
				resume = resumeFix
			}
			started, err := resume(ctx, repo, task, turn, doer.ID)
			if err != nil {
				return nil, err
			}
			return startsTurn(ev(agent.KindTaskResumed, user, struct{}{}), started), nil
		}
		mode := agent.PhasePlan // the turn it resumes runs again as it was asked for
		if has && turn.Mode == agent.PhaseBuild {
			mode = agent.PhaseBuild
		}
		if err := sameFilesWorkRefusal(ctx, repo, task, mode); err != nil {
			return nil, err
		}
		return queueTurn(ev(agent.KindTaskResumed, user, struct{}{}), mode, task.DriverID)

	case OpTakeover:
		if task.DriverID == doer.ID {
			return nil, refuse("already_driver", "you are driving this task")
		}
		if err := canRun(); err != nil {
			return nil, err
		}
		if cmd.DriverID != task.DriverID {
			return nil, stale("driver_id is not the current driver", "driver_id", task.DriverID)
		}
		if err := allowed(agent.TriggerTakeover); err != nil {
			return nil, err
		}
		settings, err := takeoverSettings(ctx, repo, doer, task)
		if err != nil {
			return nil, err
		}
		if task.Status.IsActive() {
			// the 30-second checkpoint wait needs the runner channel, so it arrives with issue 71
			return nil, refuse("takeover_running", "a running task can be taken over once its runner can checkpoint first; stop it, then take over")
		}
		perms, err := AgentPermissionsOf(ctx, doer)
		if err != nil {
			return nil, err
		}
		takeover := agent.TaskTakeover{
			FromUserID: task.DriverID, ToUserID: doer.ID, Checkpoint: agent.CheckpointNotNeeded,
			AllowAll: perms[agent.GroupCommands] == agent.PermissionDo, Permissions: perms,
		}
		return []agent.Envelope{
			ev(agent.KindTaskTakeover, user, takeover),
			ev(agent.KindTaskSettings, user, *settings),
		}, nil

	case OpSettings:
		if err := isDriver(); err != nil {
			return nil, err
		}
		if task.Status == agent.StatusDone {
			return nil, refuse("invalid_transition", "the task is closed")
		}
		picked, pickedNew, err := pickedCopy(ctx, doer, cmd)
		if err != nil {
			return nil, err
		}
		if !pickedNew || picked.ID != 0 && picked.ID == task.Agent.ID || picked.ID == 0 && task.Agent.ID == 0 && picked.AIModel == task.Agent.AIModel {
			picked, pickedNew = task.Agent, false // the next turn takes the agent as it is then anyway
		}
		settings := agent.TaskSettings{Engine: picked.Engine, Model: picked.Model, Effort: picked.Effort, Agent: &picked}
		same := !pickedNew
		if cmd.MCPAllowed != nil && *cmd.MCPAllowed != task.MCPAllowed {
			if *cmd.MCPAllowed != "" {
				current, err := taskRepoMCP(ctx, repo, task)
				if err != nil {
					return nil, err
				}
				if current.Digest != *cmd.MCPAllowed {
					return nil, refuse("stale", "the repo's MCP servers changed: look at them again")
				}
			}
			settings.MCPAllowed, same = cmd.MCPAllowed, false
		}
		if task.WorkspaceMode == agent.WorkspaceSameFiles && (cmd.Reviewers != nil && len(*cmd.Reviewers) > 0 || cmd.Reviews != nil && *cmd.Reviews) {
			return nil, errSameFilesReviews
		}
		if cmd.Reviewers != nil {
			list, err := reviewerCopies(ctx, doer.ID, *cmd.Reviewers, task.Reviewers)
			if err != nil {
				return nil, err
			}
			if !slices.EqualFunc(list, task.Reviewers, func(a, b agent.Copy) bool { return a.ID == b.ID && a.ID != 0 }) {
				settings.Reviewers, same = &list, false
			}
		}
		reviewers, reviews := task.Reviewers, task.Reviews
		if settings.Reviewers != nil {
			reviewers = *settings.Reviewers
		}
		if cmd.Reviews != nil {
			if *cmd.Reviews && len(reviewers) == 0 {
				return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "reviews need a reviewer")
			}
			reviews = *cmd.Reviews
		}
		reviews = reviews && len(reviewers) > 0 // no reviewers left, no reviews
		if reviews != task.Reviews {
			settings.Reviews, same = &reviews, false
		}
		if same {
			return noop(), nil
		}
		if pickedNew {
			if err := checkSettings(ctx, repo, doer.ID, picked.AIModel, picked.Engine != task.Engine); err != nil {
				return nil, err
			}
		}
		return []agent.Envelope{ev(agent.KindTaskSettings, user, settings)}, nil

	case OpRename:
		if err := isDriver(); err != nil {
			return nil, err
		}
		title := agent.CleanLine(cmd.Title)
		if title == "" || utf8.RuneCountInString(title) > agent.MaxTaskTitle {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "a title is 1 to %d characters", agent.MaxTaskTitle)
		}
		if title == task.Title && task.TitleLocked && !task.AutoTitle { // the same text still records a first hand rename
			return noop(), nil
		}
		return []agent.Envelope{ev(agent.KindTaskRenamed, user, agent.TaskRenamed{Title: title})}, nil

	case OpOpenPR:
		if openPullForbidden(task, doer, perm) != "" {
			return nil, forbidden
		}
		if err := canRun(); err != nil {
			return nil, err
		}
		if openPullNotReady(task) != "" {
			return nil, refuse("not_ready", "a pull request needs a checkpoint in the build phase")
		}
		index := cmd.PRIndex
		if cmd.Open {
			standing, has, err := homeTaskPull(ctx, repo, task)
			if err != nil || !has || !pullStands(standing) {
				if added, aerr := addedPullStands(ctx, task); aerr != nil {
					return nil, aerr
				} else if added { // the change has a pull request in an added repo, recorded there
					if err != nil {
						log.Error("open pull request of task %d in repo %d: %v", task.Index, repo.ID, err)
					}
					return noop(), nil
				}
				return nil, cmp.Or(err, error(errNoPullToRecord))
			}
			index = standing.Index
		}
		pr, err := issues_model.GetPullRequestByIndex(ctx, repo.ID, index)
		if err != nil && !issues_model.IsErrPullRequestNotExist(err) {
			return nil, err
		}
		if err != nil || pr.HeadRepoID != repo.ID || pr.HeadBranch != task.Branch || pr.BaseRepoID != repo.ID || pr.BaseBranch != task.BaseBranch || pr.Flow != issues_model.PullRequestFlowGithub {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "pr_index must be a pull request from the task branch to its base")
		}
		if err := pr.LoadIssue(ctx); err != nil {
			return nil, err
		}
		if !pullStands(pr) {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "the pull request was closed unmerged")
		}
		if task.PRIndex == pr.Index {
			return noop(), nil
		}
		if task.PRIndex != 0 {
			if keeps, err := recordedKeeps(ctx, repo.ID, task.PRIndex, pr.Index); err != nil {
				return nil, err
			} else if keeps {
				return nil, refuse("pull_exists", "the task has a pull request already")
			}
		}
		return []agent.Envelope{ev(agent.KindPROpened, user, agent.PROpened{Index: pr.Index})}, nil

	case OpAddRepo, OpRemoveRepo:
		if err := isDriver(); err != nil {
			return nil, err
		}
		if cmd.Op == OpRemoveRepo {
			if task.MergeState == agent.MergeRunning {
				return nil, errMergeRunning
			}
			e, err := planRemoveRepo(ctx, task, cmd.Repo)
			if err != nil {
				return nil, err
			}
			e.Actor = user
			return []agent.Envelope{*e}, nil
		}
		if len(cmd.Repos) != 1 {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "add one repository at a time")
		}
		if cmd.ByAgent != nil {
			return planAgentAddCommand(ctx, doer, repo, task, cmd.ByAgent)
		}
		links, err := anorak_model.AgentIssueLinks(ctx, task.ID)
		if err != nil {
			return nil, err
		}
		issueIDs := make([]int64, 0, len(links))
		for _, l := range links {
			issueIDs = append(issueIDs, l.IssueID)
		}
		return planAddedRepos(ctx, doer, repo, task, task.Title, issueIDs, cmd.Repos)

	case OpMergeOrder:
		if err := isDriver(); err != nil {
			return nil, err
		}
		d, err := planMergeOrder(ctx, task, cmd.MergeOrder)
		if err != nil || d == nil {
			return util.Iif(err == nil, noop(), nil), err
		}
		return []agent.Envelope{ev(agent.KindMergeOrdered, user, d)}, nil

	case OpMergeAll:
		if err := canRun(); err != nil {
			return nil, err
		}
		picks := make(map[int64]agent.MergePR, len(cmd.MergePRs))
		for id, p := range cmd.MergePRs {
			picks[id] = agent.MergePR{PRID: p.PRID, Head: p.Head}
		}
		d, err := planMergeAll(ctx, doer, repo, task, cmd.MergeOrder, picks)
		if err != nil {
			return nil, err
		}
		return []agent.Envelope{ev(agent.KindMergeAllStarted, user, d)}, nil

	case OpMakeSingle:
		return planMakeSingle(ctx, doer, perm, task, cmd.IssueID, func(kind agent.Kind, data any) agent.Envelope { return ev(kind, user, data) }, noop)

	case OpLinkIssue, OpUnlinkIssue:
		if err := canRun(); err != nil {
			return nil, err
		}
		if _, err := LinkableIssue(ctx, doer, perm, repo, cmd.IssueID, cmd.PublicOnly); err != nil {
			return nil, err
		}
		links, err := anorak_model.AgentIssueLinks(ctx, task.ID)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(links, func(l *anorak_model.AgentIssueLink) bool { return l.IssueID == cmd.IssueID })
		if cmd.Op == OpUnlinkIssue {
			if i < 0 {
				return noop(), nil
			}
			return []agent.Envelope{ev(agent.KindIssueUnlinked, user, agent.IssueUnlinked{IssueID: cmd.IssueID})}, nil
		}
		if i >= 0 && links[i].Closes == cmd.Closes {
			return noop(), nil
		}
		if i < 0 && len(links) >= agent.MaxIssueLinks {
			return nil, agentErr(http.StatusConflict, "too_many", "a task links at most %d issues", agent.MaxIssueLinks)
		}
		return []agent.Envelope{ev(agent.KindIssueLinked, user, agent.IssueLink{IssueID: cmd.IssueID, Closes: cmd.Closes})}, nil
	}
	return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "unknown operation")
}

// ErrIssueNotLinkable refuses an issue LinkableIssue doesn't give, the same for every reason.
var ErrIssueNotLinkable = agentErr(http.StatusUnprocessableEntity, "invalid", "issue_id must be an issue you can read")

// LinkableIssue is the issue a person links or unlinks: one that exists, isn't a pull request, and whose repo's issues
// the doer reads, and with a public-only token in a public repo of a public owner; perm is the doer's on repo, the
// task's. The refusals read the same, so a private issue can't be told from a missing one.
func LinkableIssue(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, issueID int64, publicOnly bool) (*issues_model.Issue, error) {
	refused := ErrIssueNotLinkable
	issue, err := issues_model.GetIssueByID(ctx, issueID)
	if issues_model.IsErrIssueNotExist(err) {
		return nil, refused
	} else if err != nil {
		return nil, err
	}
	if issue.IsPull {
		return nil, refused
	}
	if issue.RepoID != repo.ID || publicOnly {
		if err := issue.LoadRepo(ctx); errors.Is(err, util.ErrNotExist) {
			return nil, refused
		} else if err != nil {
			return nil, err
		}
		if perm, err = newViewerPerms(doer, publicOnly).of(ctx, issue.Repo); err != nil {
			return nil, err
		}
	}
	if !perm.CanRead(unit_model.TypeIssues) {
		return nil, refused
	}
	return issue, nil
}

// startsTurn puts a turn's starting event and its turn.started in one batch, with the starting event charged to the turn.
func startsTurn(start, turnStarted agent.Envelope) []agent.Envelope {
	start.Turn = turnStarted.Turn
	return []agent.Envelope{start, turnStarted}
}

// eligibleLogins lists the logins a user has engine connected with on the host of their tasks in the repo, where it
// supports them: the placement rule, which dispatch applies too.
func eligibleLogins(ctx context.Context, repo *repo_model.Repository, userID int64, engine string) ([]agent.Login, error) {
	host, err := hostFor(ctx, repo, userID)
	if err != nil || host == nil {
		return nil, err
	}
	var conns []*anorak_model.AgentConnection
	if err := db.GetEngine(ctx).Where(builder.Eq{"owner_id": userID, "runner_id": host.ID, "engine": engine, "status": anorak_model.ConnectionConnected, "model_server_id": 0}).Find(&conns); err != nil {
		return nil, err
	}
	var logins []agent.Login
	for _, conn := range conns {
		if host.Capabilities.Supports(engine, conn.Login) {
			logins = append(logins, conn.Login)
		}
	}
	return logins, nil
}

// checkRepoAgent refuses a task or takeover the repo's host can't run m on for the person: the repo has no host, the
// host doesn't list them in its latest report, they haven't connected the engine on it, or m's model server isn't set
// up there for it. A host that is offline still lists them, so their task waits for it, as a server that doesn't
// answer does.
func checkRepoAgent(ctx context.Context, repo *repo_model.Repository, userID int64, m agent.AIModel) error {
	code, err := repoStartCode(ctx, repo, userID)
	if err != nil {
		return err
	}
	switch code {
	case StartNoHost:
		return agentErr(http.StatusConflict, StartNoHost, "this repository has no agent host; a repository admin picks one in its Agents settings")
	case StartNoOwnHost:
		e := agentErr(http.StatusConflict, StartNoOwnHost, "this repository runs agents in each person's own container, and yours isn't set up yet: sign in to %s in Settings → AI → Agents", engineDisplays("or"))
		e.ConnectURL = setting.AppURL + "user/settings/agents"
		return e
	case StartNotMapped:
		return agentErr(http.StatusConflict, StartNotMapped, "the agent host's admin needs to add you")
	}
	if m.Server != "" {
		host, err := hostFor(ctx, repo, userID)
		if err != nil {
			return err
		}
		if s, err := resolveServer(ctx, host, userID, m); err != nil || s != nil {
			return err
		}
		e := agentErr(http.StatusConflict, "no_server", "%s isn't set up for %s on this repository's agent host", m.Server, agent.EngineDisplay(m.Engine))
		e.ConnectURL = setting.AppURL + "user/settings/agents"
		return e
	}
	logins, err := eligibleLogins(ctx, repo, userID, m.Engine)
	if err != nil {
		return err
	}
	if len(logins) == 0 {
		e := agentErr(http.StatusConflict, "not_connected", "connect the engine on this repository's agent host first")
		e.ConnectURL = setting.AppURL + "user/settings/agents"
		return e
	}
	return nil
}

// checkSettings checks the requested effort against the host's model or engine capabilities, and a model server's
// model's server on the host.
func checkSettings(ctx context.Context, repo *repo_model.Repository, userID int64, m agent.AIModel, newEngine bool) error {
	engine, model, effort := m.Engine, m.Model, m.Effort
	if !m.Valid() {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "the model or the effort is not one")
	}
	if newEngine || m.Server != "" {
		if err := checkRepoAgent(ctx, repo, userID, m); err != nil {
			return err
		}
	}
	if effort == "" {
		return nil
	}
	host, err := hostFor(ctx, repo, userID)
	if err != nil {
		return err
	} else if host == nil {
		if err := checkRepoAgent(ctx, repo, userID, m); err != nil { // says why there is none
			return err
		}
		return agentErr(http.StatusConflict, StartNoHost, "this repository has no agent host; a repository admin picks one in its Agents settings")
	}
	for _, e := range host.Capabilities.Engines {
		if e.Name != engine {
			continue
		}
		efforts := e.Efforts
		if i := slices.IndexFunc(e.Models, func(m agent.ModelInfo) bool {
			return m.ID == model || model == "" && m.Default
		}); i >= 0 {
			efforts = e.Models[i].Efforts
		}
		if slices.Contains(efforts, effort) {
			return nil
		}
		break
	}
	return agentErr(http.StatusUnprocessableEntity, "effort_unsupported", "effort %q is unavailable for the selected %s model on this agent host", effort, engine)
}

// takeoverSettings are the settings a takeover moves the task to, since the old driver's agents are theirs: a one-off
// pick of the task's model while the new driver can run it (on a model server of theirs of its name), else of the
// first engine of the repo's host they're signed in to, with its default model, else the first model of the first
// model server of theirs there that answers; and the new driver's first Reviewers, reviewing only when the task did and
// there are any.
func takeoverSettings(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, task *anorak_model.AgentTask) (*agent.TaskSettings, error) {
	m := agent.AIModel{Engine: task.Engine, Model: task.Model, Server: task.Agent.Server, ServerSource: task.Agent.ServerSource}
	err := checkRepoAgent(ctx, repo, doer.ID, m)
	if ae, ok := errors.AsType[*AgentError](err); ok && (ae.Code == "not_connected" || ae.Code == "no_server") {
		engines, listErr := RepoAgentEngines(ctx, repo, doer)
		if listErr != nil {
			return nil, listErr
		}
		if i := slices.IndexFunc(engines, func(e RepoEngine) bool { return e.SignedIn }); i >= 0 {
			m, err = agent.AIModel{Engine: engines[i].Name}, nil
		} else {
			for _, e := range engines {
				if i := slices.IndexFunc(e.Groups, func(g ModelGroup) bool { return g.Answers && len(g.Models) > 0 }); i >= 0 && err != nil {
					g := e.Groups[i]
					m, err = agent.AIModel{Engine: e.Name, Model: g.Models[0].ID, Server: g.Server, ServerSource: g.Source}, nil
				}
			}
		}
	}
	if err != nil {
		return nil, err
	}
	coding, err := oneOffCopy(ctx, doer, m)
	if err != nil {
		return nil, err
	}
	reviewers, err := firstReviewerCopies(ctx, doer.ID)
	if err != nil {
		return nil, err
	}
	reviews := task.Reviews && len(reviewers) > 0
	return &agent.TaskSettings{Engine: coding.Engine, Model: coding.Model, Agent: &coding, Reviewers: &reviewers, Reviews: &reviews}, nil
}

// driverLogin is the login a user's turns on m record: its model server's, else their subscription when they have it
// connected on the repo's host, else an API key they have connected there. Without either the turn waits for one.
func driverLogin(ctx context.Context, repo *repo_model.Repository, userID int64, m agent.AIModel) (agent.Login, error) {
	if m.Server != "" {
		return agent.LoginModelServer, nil
	}
	logins, err := eligibleLogins(ctx, repo, userID, m.Engine)
	if err != nil || len(logins) == 0 || slices.Contains(logins, agent.LoginSubscription) {
		return agent.LoginSubscription, err
	}
	return logins[0], nil
}

func driverOf(task *anorak_model.AgentTask) int64 {
	if task == nil {
		return 0
	}
	return task.DriverID
}

// turnIdentity is the identity a turn records, worked out from server state when it starts.
func turnIdentity(repo *repo_model.Repository, c agent.Copy, requesterID, driverID int64, login agent.Login) agent.TurnIdentity {
	m := c.AIModel
	snapshot := map[string]any{"engine": m.Engine, "model": m.Model}
	if m.Effort != "" {
		snapshot["effort"] = m.Effort
	}
	if m.Server != "" {
		snapshot["model_server"], snapshot["model_server_source"] = m.Server, m.ServerSource
	}
	b, _ := json.MarshalDeterministic(snapshot)
	sum := sha256.Sum256(b)
	id := agent.TurnIdentity{
		RequesterID: requesterID, DriverID: driverID, CredentialOwnerID: driverID,
		Payer: agent.Payer{Type: agent.PayerUser, ID: driverID}, OwnerID: repo.OwnerID,
		Engine: m.Engine, Login: login, ModelRequested: m.Model, EffortRequested: m.Effort,
		Policy: agent.Policy{Hash: "sha256:" + hex.EncodeToString(sum[:]), Snapshot: snapshot}, Agent: &c,
	}
	if login == agent.LoginModelServer {
		id.ModelServer, id.ModelServerSource = m.Server, m.ServerSource
	}
	if repo.Owner != nil && repo.Owner.IsOrganization() {
		id.OrgID = repo.OwnerID
	}
	return id
}

// startsBranch reports whether the command may start the task's branch: a build-mode create, or a build message or a
// plan approval while the task has none.
func startsBranch(ctx context.Context, repo *repo_model.Repository, index int64, cmd AgentCommand) bool {
	switch {
	case cmd.Op == OpCreate:
		return cmd.Mode == agent.PhaseBuild
	case cmd.Op == OpApprovePlan || (cmd.Op == OpMessage || cmd.Op == OpQueue) && cmd.Mode == agent.PhaseBuild:
		task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
		return err == nil && has && task.Branch == "" && !ServerDriven(task) && task.WorkspaceMode != agent.WorkspaceSameFiles && (cmd.Op != OpQueue || !task.Status.IsActive()) // a node task refuses it, so fetches nothing
	}
	return false
}

// newTaskBranch picks the first free task/<index>-<slug> name and the base branch's head, for the first build turn, or
// the upstream's when the repo's is behind it.
func newTaskBranch(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask) (string, string, error) {
	gitRepo, err := git.OpenRepository(ctx, repo)
	if err != nil {
		return "", "", err
	}
	defer gitRepo.Close()
	sha, _, ok := taskStartCommit(ctx, repo, gitRepo, task.BaseBranch)
	if !ok {
		return "", "", agentErr(http.StatusConflict, "no_base", "the base branch does not exist")
	}
	name := agent.TaskBranch(task.Index, task.Title)
	for i := 2; gitRepo.IsBranchExist(ctx, name); i++ {
		name = agent.TaskBranch(task.Index, task.Title) + "-" + strconv.Itoa(i)
	}
	return name, sha, nil
}

// taskStartCommit is the commit a task's first build turn starts from as the refs stand: the base branch's head, or
// the upstream's copy of it (upstream) when the repo's is behind it; false when the base branch doesn't exist.
func taskStartCommit(ctx context.Context, repo *repo_model.Repository, gitRepo *git.Repository, base string) (sha string, upstream, ok bool) {
	if !git.IsValidRefPattern(base) {
		return "", false, false
	}
	sha, err := gitRepo.GetBranchCommitID(ctx, base)
	if err != nil {
		return "", false, false
	}
	if up, err := gitRepo.GetRefCommitID(ctx, agent.UpstreamRefPrefix+"heads/"+base); err == nil && up != sha && isAncestor(ctx, repo, sha, up) {
		return up, true, true
	}
	return sha, false, true
}

// engineDisplays are the engines' display names, the last two joined by word, like "Claude or Codex".
func engineDisplays(word string) string {
	var names []string
	for _, e := range agent.Engines() {
		names = append(names, e.Display)
	}
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " " + word + " " + names[len(names)-1]
}
