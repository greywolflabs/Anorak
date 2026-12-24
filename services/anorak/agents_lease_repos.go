// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// The agent's add_repo (docs/anorak/agents.md, "Adding a repo by the agent"): a card the server makes, always Allow once
// or Deny, and on Allow the driver's add of the repo, which the running turn then works in.

// maxAddRepoWhy bounds the agent's reason on the card.
const maxAddRepoWhy = 300

// AgentAdd is an add the agent asked for on a card the driver allowed: the lease it runs under, checked in the add's
// own write, and what the card showed, which the write must find again.
type AgentAdd struct {
	RunnerID int64             `json:"runner_id"`
	Attempt  string            `json:"attempt"`
	Gen      int64             `json:"gen"`
	Call     agent.AddRepoCall `json:"call"`
}

var errAddCardChanged = agentErr(http.StatusConflict, "conflict", "what the card showed has changed since you allowed it: ask again")

// planAgentAdd is the agent's add of repoName to the task as the driver would add it now: what its card shows and pins,
// and the add's events. A more open repo without a name takes the task's title, which the card shows.
func planAgentAdd(ctx context.Context, driver *user_model.User, home *repo_model.Repository, task *anorak_model.AgentTask, repoName, name string) (*agent.AddRepoCall, []agent.Envelope, error) {
	added, err := pickedRepo(ctx, driver, home, repoName) // a repo the driver can't read answers as one that doesn't exist, first
	if err != nil {
		return nil, nil, err
	}
	morePrivate, moreOpen := comparePrivacy(ctx, home, added)
	call := &agent.AddRepoCall{Repo: added.FullName(), RepoID: added.ID, Warn: morePrivate != SureNo, Public: moreOpen != SureNo}
	if call.Public {
		call.Name = strings.TrimSpace(name)
		if call.Name == "" {
			call.Name = task.Title
		}
	}
	links, err := anorak_model.AgentIssueLinks(ctx, task.ID)
	if err != nil {
		return nil, nil, err
	}
	issueIDs := make([]int64, 0, len(links))
	for _, l := range links {
		issueIDs = append(issueIDs, l.IssueID)
	}
	events, err := planAddedRepos(ctx, driver, home, task, task.Title, issueIDs, []TaskRepoPick{{Repo: call.Repo, Name: call.Name}})
	if err != nil {
		return nil, nil, err
	}
	var d agent.RepoAdded
	if err := json.Unmarshal(events[0].Data, &d); err != nil {
		return nil, nil, err
	}
	call.Base, call.Branch = d.BaseBranch, d.Branch
	d.AddedBy = agent.AddedByAgent
	if events[0].Data, err = json.Marshal(d); err != nil {
		return nil, nil, err
	}
	events[0].Actor = agent.Actor{Type: agent.ActorSystem}
	return call, events, nil
}

// planAgentAddCommand is the add of an allowed add_repo card, in the add's own write: the lease still the turn's, and the
// repo, its privacy and its branch as the card showed them.
func planAgentAddCommand(ctx context.Context, driver *user_model.User, home *repo_model.Repository, task *anorak_model.AgentTask, a *AgentAdd) ([]agent.Envelope, error) {
	if err := checkLease(ctx, task, a.RunnerID, a.Attempt, a.Gen); err != nil {
		return nil, err
	}
	call, events, err := planAgentAdd(ctx, driver, home, task, a.Call.Repo, a.Call.Name)
	if err != nil {
		return nil, err
	}
	if *call != a.Call {
		return nil, errAddCardChanged
	}
	return events, nil
}

func addRepoCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	var in struct {
		Repo string `json:"repo"`
		Why  string `json:"why"`
		Name string `json:"name"`
	}
	if json.Unmarshal(input, &in) != nil || strings.TrimSpace(in.Repo) == "" {
		return "", agent.LeaseRequest{}, cardInvalid("give repo as owner/name and why you need to change it")
	}
	in.Why = strings.TrimSpace(in.Why)
	if in.Why == "" || utf8.RuneCountInString(in.Why) > maxAddRepoWhy {
		return "", agent.LeaseRequest{}, cardInvalid("give why in 1 to %d characters: the driver reads it on the card", maxAddRepoWhy)
	}
	if c.d.turn.Mode != agent.PhaseBuild {
		return "", agent.LeaseRequest{}, cardInvalid("add_repo works in a build turn")
	}
	call, _, err := planAgentAdd(ctx, c.d.driver, c.d.repo, c.d.task, in.Repo, in.Name)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	var words strings.Builder
	fmt.Fprintf(&words, "Add %s to this task so the agent can change it there", call.Repo)
	if call.Branch != "" && !call.Public {
		fmt.Fprintf(&words, ", on the branch %s", call.Branch)
	}
	fmt.Fprintf(&words, ", starting from %s. Its pull request opens with this task's.\nThe agent says: %q", call.Base, in.Why)
	if call.Warn {
		fmt.Fprintf(&words, "\nPeople who can see %s but not %s will see %s's name and what the agent reads and writes about it in this task.", c.d.repo.FullName(), call.Repo, call.Repo)
	}
	edit := ""
	if call.Public {
		edit = strings.TrimPrefix(call.Branch, "task/")
		fmt.Fprintf(&words, "\nIn %s, the branch will be called %s and the pull request %s", call.Repo, call.Branch, edit)
		if strings.TrimSpace(in.Name) == "" {
			words.WriteString(", from the task's title")
		}
		words.WriteString(".")
	}
	body, err := json.Marshal(call)
	c.edit = edit
	return words.String(), agent.LeaseRequest{Method: http.MethodPost, Path: "/repos", Body: body}, err
}

// AgentLeaseAddRepo makes the add an allowed add_repo card pinned, as the driver, and answers the repo as the running
// turn's lease names it. Any number of calls under the card do the add once: it runs with the card's request_id as its
// Idempotency-Key, so a retry after a lost answer finds it done.
func AgentLeaseAddRepo(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, call agent.AddRepoCall) (*agent.LeaseAddedRepo, error) {
	d, err := leaseTurnDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	if !addedReposOn() {
		return nil, errAddedReposOff
	}
	if d.turn.Mode != agent.PhaseBuild {
		return nil, agentErr(http.StatusForbidden, "refused", "add_repo works in a build turn")
	}
	requestID, err := allowedAddCard(ctx, d, attemptID)
	if err != nil {
		return nil, err
	}
	result, err := RunAgentCommand(ctx, d.driver, d.perm, d.repo, d.task.Index, AgentCommand{
		Op: OpAddRepo, IdempotencyKey: requestID, Repos: []TaskRepoPick{{Repo: call.Repo, Name: call.Name}},
		ByAgent: &AgentAdd{RunnerID: runner.ID, Attempt: attemptID, Gen: gen, Call: call},
	})
	if err != nil {
		return nil, err
	}
	return takeAddedRepo(ctx, d, runner.ID, attemptID, gen, call.RepoID, result.Seq)
}

// allowedAddCard is the request_id of the add_repo card this call runs under: the one it names, made and sealed by the
// server for this attempt, allowed by the driver and not voided, and pinning this very request. The card's first call
// claims it; a later one, a retry, passes too, since the add runs once under the card's request_id.
func allowedAddCard(ctx context.Context, d *leaseDriver, attemptID string) (string, error) {
	named, _ := ctx.Value(leaseApprovalKey{}).(string)
	pin := leaseRequestPin(ctx, agent.ToolAddRepo)
	if named == "" || pin == "" {
		return "", errToolNotAllowed
	}
	var card *agent.ApprovalRequested
	allowed, err := allowedCards(ctx, d, attemptID, func(r *agent.ApprovalRequested) bool {
		if r.RequestID != named || r.Permission != nil || strings.TrimPrefix(r.Tool, "mcp__anorak__") != agent.ToolAddRepo {
			return false
		}
		card = r
		return true
	})
	switch {
	case err != nil:
		return "", err
	case len(allowed) == 0:
		return "", errToolNotAllowed
	case card.Seal == "":
		return "", errOlderHost
	case card.Pin != pin:
		return "", errCardMismatch
	}
	claim, claimed, err := anorak_model.ClaimAgentPermissionAsk(ctx, &anorak_model.AgentPermissionAsk{RequestID: named, TaskID: d.task.ID, Attempt: attemptID})
	if err != nil {
		return "", err
	}
	if claimed {
		claim.State = anorak_model.PermissionAskDone
		if err := anorak_model.FinishAgentPermissionAsk(ctx, claim); err != nil {
			return "", err
		}
	}
	return named, nil
}

// takeAddedRepo makes a repo the agent added part of its running attempt, as if its lease had named it: repo.used with
// the attempt, written once, under home's lock with the lease still live, and only for the add this call made (a
// removal or another add since refuses). It answers the repo's lease entry.
func takeAddedRepo(ctx context.Context, d *leaseDriver, runnerID int64, attemptID string, gen, repoID, addSeq int64) (*agent.LeaseAddedRepo, error) {
	var entry *agent.AttemptRepo
	_, err := appendAgentTask(ctx, d.repo, d.task.Index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil {
			return nil, errFenced
		}
		if err := checkLease(ctx, task, runnerID, attemptID, gen); err != nil {
			return nil, err
		}
		row, has, err := anorak_model.GetAgentTaskRepo(ctx, task.ID, repoID)
		if err != nil {
			return nil, err
		}
		if !has || row.Removed || row.AddedSeq > addSeq {
			return nil, agentErr(http.StatusConflict, "removed", "the repository was removed from the task since it was added")
		}
		attempt, has, err := anorak_model.GetAgentAttempt(ctx, attemptID)
		if err != nil || !has {
			return nil, cmp.Or[error](err, errFenced)
		}
		for i := range attempt.Repos {
			if attempt.Repos[i].RepoID == repoID && attempt.Repos[i].AddedSeq == row.AddedSeq {
				entry = &attempt.Repos[i]
				return &writePlan{done: true}, nil
			}
		}
		if row.State != anorak_model.TaskRepoReady || row.Used {
			return nil, agentErr(http.StatusConflict, "added_repo_pending", "%s is added to the task, but its branch isn't made yet: it is in your next turn", row.FullNameAtAdd)
		}
		added, err := repo_model.GetRepositoryByID(ctx, repoID)
		if err != nil {
			return nil, err
		}
		head, err := taskBranchHead(ctx, added, row.Branch)
		if err != nil {
			return nil, err
		}
		if head == "" {
			return nil, agentErr(http.StatusConflict, "added_repo_missing", "%s's task branch was deleted", row.FullNameAtAdd)
		}
		entry = &agent.AttemptRepo{RepoID: repoID, Folder: row.Folder, BaseBranch: row.BaseBranch, Branch: row.Branch, BaseSHA: head, AddedSeq: row.AddedSeq}
		data, err := json.Marshal(agent.RepoUsed{RepoID: repoID, BaseSHA: head, Attempt: attemptID})
		if err != nil {
			return nil, err
		}
		return &writePlan{events: []agent.Envelope{{Kind: agent.KindRepoUsed, Actor: agent.Actor{Type: agent.ActorSystem}, Data: data}}}, nil
	})
	if err != nil {
		return nil, err
	}
	out, err := leaseRepos(ctx, []agent.AttemptRepo{*entry})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, agentErr(http.StatusConflict, "added_repo_gone", "the repository was deleted")
	}
	return &out[0], nil
}

// leaseAddRepo says whether a turn offers add_repo: with the switch on, in a build turn of a task in its own folder and
// not a pipeline's, on a host that works in added repos.
func leaseAddRepo(ctx context.Context, task *anorak_model.AgentTask, turn *anorak_model.AgentTurn, runnerID int64) (bool, error) {
	if !addedReposOn() || turn.Mode != agent.PhaseBuild || task.NodeRunID != 0 || task.WorkspaceMode.OrDefault() != agent.WorkspaceWorktree {
		return false, nil
	}
	host, has, err := db.GetByID[anorak_model.AgentRunner](ctx, runnerID)
	if err != nil || !has {
		return false, err
	}
	return slices.Contains(host.Capabilities.Extensions, agent.ExtensionAddedRepos), nil
}

// AgentLeaseRepos answers an attempt's added repos as its lease names them now, with those the agent added in its
// turn and without those removed since, so a host that resumes the attempt prepares what the server holds rather than
// what it last wrote down.
func AgentLeaseRepos(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64) ([]agent.LeaseAddedRepo, error) {
	d, err := leaseTurnDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	attempt, has, err := anorak_model.GetAgentAttempt(ctx, attemptID)
	if err != nil || !has {
		return nil, cmp.Or[error](err, errFenced)
	}
	rows, err := loadTaskRepos(ctx, d.task.ID)
	if err != nil {
		return nil, err
	}
	return leaseRepos(ctx, slices.DeleteFunc(slices.Clone(attempt.Repos), func(r agent.AttemptRepo) bool { // removed since, or added again
		row := rows[r.RepoID]
		return row == nil || row.Removed || row.AddedSeq != r.AddedSeq
	}))
}
