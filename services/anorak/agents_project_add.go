// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/util"
)

// Add to the project: a chat's branch merged into its project's main branch (docs/anorak/agents.md, "Own branch and Add
// to the project").

const (
	maxAddPushes   = 3
	addPushTimeout = 15 * time.Second
	maxClashPaths  = 20
)

// ProjectAdd is an Add as the person asked for it.
type ProjectAdd struct {
	Head           string // the branch's head they saw
	OnClash        agent.ClashSide
	Base           string // the project's head OnClash was picked for, empty for whatever it is now
	IdempotencyKey string
}

// projectClash is where a merge onto the project's head Base clashed.
type projectClash struct {
	base  string
	paths []string
}

// ProjectAddResult is how an Add ended: its merge commit, or why nothing was added.
type ProjectAddResult struct {
	Commit  string             `json:"commit,omitzero"`
	Files   agent.ProjectFiles `json:"files,omitzero"`
	Reason  string             `json:"reason,omitzero"`
	Paths   []string           `json:"paths,omitempty"`
	Base    string             `json:"base,omitzero"` // the project's head the clash is with
	Message string             `json:"message,omitzero"`
}

// projectOpStep lets a test act at each step of an Add.
var projectOpStep = func(step string) {}

// AddToProject merges the task branch's head, as the person saw it, into the project's main branch as them, the task's
// driver, once per Idempotency-Key.
func AddToProject(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, index int64, add ProjectAdd) (*AgentCommandResult, error) {
	switch {
	case doer == nil:
		return nil, agentErr(http.StatusForbidden, "forbidden", "sign in first")
	case !CanReadAgents(ctx, perm):
		return nil, errAgentsNotFound
	case add.IdempotencyKey == "":
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "an Idempotency-Key is required")
	case add.Head == "":
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "head is the branch head to add")
	case !add.OnClash.Valid():
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "on_clash is chat or project")
	}
	cmd := AgentCommand{Op: OpAddToProject, IdempotencyKey: add.IdempotencyKey, Head: add.Head, OnClash: add.OnClash, ClashBase: add.Base}
	canonical, err := json.MarshalDeterministic(cmd)
	if err != nil {
		return nil, err
	}
	a := &projectAdder{
		doer: doer, perm: perm, repo: repo, index: index, ProjectAdd: add,
		client: agent.ClientRef{Key: commandKey(doer, repo, strconv.FormatInt(index, 10), cmd), Request: serverDigest(string(canonical))},
	}
	receipt, replay, err := reserveReceipt(ctx, repo, a.client.Key, a.client.Request, index)
	if err != nil {
		return nil, err
	}
	if replay != nil {
		if _, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index); err != nil {
			return nil, err
		} else if !has { // deleted since
			return nil, errAgentsNotFound
		}
		return addAnswer(replay)
	}
	var result *AgentCommandResult
	err = globallock.LockAndDo(ctx, anorak_model.AgentRepoLockKey(repo.ID), func(ctx context.Context) error {
		result, err = a.run(ctx)
		return err
	})
	if err != nil {
		if refused, ok := errors.AsType[*AgentError](err); ok && !a.begun && (refused.Status < http.StatusInternalServerError || refused == errAgentsBusy) {
			if relErr := releaseReceipt(ctx, receipt, false); relErr != nil {
				return nil, relErr
			}
		}
		return nil, err
	}
	if result, err = finishReceipt(context.WithoutCancel(ctx), receipt, result); err != nil {
		return nil, err
	}
	return addAnswer(result)
}

// addAnswer is a finished Add's answer: the result, or the refusal it ended with.
func addAnswer(result *AgentCommandResult) (*AgentCommandResult, error) {
	r := result.Add
	if r == nil {
		return nil, errKeyReused
	}
	refuse := func(status int, msg string) (*AgentCommandResult, error) {
		return nil, agentErr(status, r.Reason, "%s", msg)
	}
	switch r.Reason {
	case "":
		return result, nil
	case anorak_model.ProjectOpProtected:
		return refuse(http.StatusForbidden, cmp.Or(r.Message, "the project's main branch refused it"))
	case anorak_model.ProjectOpClash:
		return nil, errAddClash(&projectClash{base: r.Base, paths: r.Paths})
	case anorak_model.ProjectOpBusy:
		return refuse(http.StatusConflict, "the project kept changing while this was added, try again")
	case anorak_model.ProjectOpNothingToAdd:
		return nil, errNothingToAdd
	}
	return refuse(http.StatusConflict, "the chat changed or the server stopped while this was added: nothing was added")
}

func errAddClash(c *projectClash) error {
	e := agentErr(http.StatusConflict, anorak_model.ProjectOpClash, "this chat and the project changed the same lines: say which to keep")
	e.Current = map[string]any{"paths": c.paths, "base": c.base}
	return e
}

var errNothingToAdd = agentErr(http.StatusConflict, anorak_model.ProjectOpNothingToAdd, "the project has all of this chat's work already")

// projectAdder is one Add under way.
type projectAdder struct {
	ProjectAdd
	doer   *user_model.User
	perm   access_model.Permission
	repo   *repo_model.Repository
	index  int64
	client agent.ClientRef
	begun  bool // its x.project.adding is written, so its row answers it
}

// run is the Add under the repo's agent lock, which only orders it: its row and the journal decide.
func (a *projectAdder) run(ctx context.Context) (*AgentCommandResult, error) {
	var began string
	written, err := appendAgentTaskLocked(ctx, a.repo, a.index, func(task *anorak_model.AgentTask) (_ *writePlan, err error) {
		if began, err = a.beganAs(ctx, task); err != nil || began != "" {
			return &writePlan{done: true}, err
		}
		return &writePlan{done: true}, a.check(ctx, task)
	})
	if err != nil {
		return nil, err
	}
	if began != "" {
		return a.answer(ctx, began)
	}
	task := written.task
	base, head, err := a.heads(ctx, task)
	if err != nil {
		return nil, err
	}
	if isAncestor(ctx, a.repo, head, base) {
		return nil, errNothingToAdd
	}
	projectOpStep("checked")
	m, err := mergeForProject(ctx, a.repo, a.doer, task.Title, a.index, base, head, a.side(base))
	if err != nil {
		return nil, err
	}
	defer func() { m.close() }()
	if m.nothing {
		return nil, errNothingToAdd
	}
	if len(m.clash) > 0 {
		return nil, errAddClash(m.clashOn(base))
	}

	op := &anorak_model.ProjectOp{
		OpID: newAgentID(), Kind: anorak_model.ProjectOpAdd, OwnerID: a.repo.OwnerID, RepoID: a.repo.ID, TaskID: task.ID, TaskIndex: a.index,
		DriverID: a.doer.ID, Ref: git.BranchPrefix + a.repo.DefaultBranch, Commit: m.commit, Parent: base,
	}
	if op.Data, err = a.added(task, m, base); err != nil {
		return nil, err
	}
	if err := anorak_model.ReserveProjectOp(ctx, op); errors.Is(err, anorak_model.ErrProjectOpLive) {
		return nil, errAgentsBusy // another process is adding, so the lock was lost
	} else if err != nil {
		return nil, err
	}
	projectOpStep("reserved")
	ctx = context.WithoutCancel(ctx) // from here it ends by itself, also when the person leaves the page
	if began, err = a.begin(ctx, op); err != nil || began != "" {
		if _, dropErr := dropProjectOp(ctx, op, anorak_model.ProjectOpInterrupted, nil, ""); dropErr != nil {
			return nil, dropErr
		}
		if err != nil {
			return nil, err
		}
		return a.answer(ctx, began)
	}
	a.begun = true
	projectOpStep("begun")

	for pushes := 1; ; pushes++ {
		out := pushProjectOp(ctx, m.tmp, a.repo, a.doer, op)
		projectOpStep("pushed")
		opID := op.OpID
		if op, err = anorak_model.GetProjectOp(ctx, opID); err != nil {
			return nil, err
		}
		if op == nil {
			return nil, errAgentsNotFound // the task went, and its rows with it
		}
		open := op.State == anorak_model.ProjectOpReserved || op.State == anorak_model.ProjectOpLanding
		moved := out.moved && open
		switch {
		case moved && pushes < maxAddPushes:
			again, err := a.mergeAgain(ctx, task, op, head)
			if err != nil {
				return nil, err
			}
			if again == nil {
				return a.answer(ctx, opID)
			}
			m.close()
			m = again
			continue
		case moved:
			_, err = dropProjectOp(ctx, op, anorak_model.ProjectOpBusy, nil, "")
		case out.refused && open:
			_, err = dropProjectOp(ctx, op, util.Iif(out.words == "", anorak_model.ProjectOpInterrupted, anorak_model.ProjectOpProtected), nil, out.words)
		}
		if err != nil {
			return nil, err
		}
		return a.answer(ctx, opID)
	}
}

// beganAs is the row of this very command's start in the journal, written by an earlier try, or empty.
func (a *projectAdder) beganAs(ctx context.Context, task *anorak_model.AgentTask) (string, error) {
	if task == nil {
		return "", errAgentsNotFound
	}
	e, has, err := anorak_model.FindAgentEventByClientKey(ctx, a.repo.ID, task.ID, a.client.Key)
	if err != nil || !has {
		return "", err
	}
	if e.ClientRequest != a.client.Request {
		return "", errKeyReused
	}
	a.begun = true
	return projectOpOf(ctx, a.repo, task, e)
}

// projectOpOf is the row an x.project.adding names, empty for any other event.
func projectOpOf(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, e *anorak_model.AgentEvent) (string, error) {
	if agent.Kind(e.Kind) != agent.KindProjectAdding {
		return "", nil
	}
	j, err := resolveAgentJournal(ctx, repo)
	if err != nil {
		return "", err
	}
	events, _, err := listAgentEventsUntil(ctx, j, task, e.Seq-1, e.Seq, 1)
	if err != nil {
		return "", err
	}
	var d agent.ProjectAdding
	if len(events) != 1 || json.Unmarshal(events[0].Data, &d) != nil || d.Op == "" {
		return "", errAgentsDamaged
	}
	return d.Op, nil
}

// check is who may add, and when, against the task as the journal has it.
func (a *projectAdder) check(ctx context.Context, task *anorak_model.AgentTask) error {
	if project, err := anorak_model.IsProject(ctx, a.repo.ID); err != nil {
		return err
	} else if !project {
		return agentErr(http.StatusConflict, "not_a_project", "only a chat in a project is added to it")
	}
	if ServerDriven(task) {
		return serverTaskRefusal(ctx, task)
	}
	if task.WorkspaceMode == agent.WorkspaceSameFiles {
		return agentErr(http.StatusConflict, "same_files", "this chat's work is saved to the project when each turn ends")
	}
	blocker, err := addBlocker(ctx, a.doer, a.perm, a.repo, task)
	if err != nil {
		return err
	}
	switch blocker {
	case "driver_only":
		return agentErr(http.StatusForbidden, "forbidden", "only the chat's driver adds its work: take it over first")
	case "no_permission":
		return agentErr(http.StatusForbidden, "forbidden", "you can't run agents in this project")
	case "done":
		return agentErr(http.StatusConflict, "done", "the chat is closed: reopen it first")
	case "no_branch":
		return errAddNoBranch
	case "turn_running":
		return agentErr(http.StatusConflict, "turn_running", "the agent is still working in this chat")
	}
	return nil
}

var errAddNoBranch = agentErr(http.StatusConflict, "no_branch", "the chat has no branch yet")

// addBlocker is what keeps the doer from adding the task's branch now, whatever it holds, or empty.
func addBlocker(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask) (string, error) {
	if doer == nil || task.DriverID != doer.ID {
		return "driver_only", nil
	}
	if ok, err := CanRunAgents(ctx, doer, perm, repo); err != nil {
		return "", err
	} else if !ok {
		return "no_permission", nil
	}
	switch {
	case task.Status == agent.StatusDone:
		return "done", nil
	case task.Branch == "":
		return "no_branch", nil
	case task.Status.IsActive():
		return "turn_running", nil
	}
	return "", nil
}

// heads are the main branch's head and the task branch's, which is still the one the person saw.
func (a *projectAdder) heads(ctx context.Context, task *anorak_model.AgentTask) (base, head string, err error) {
	if head, err = taskBranchHead(ctx, a.repo, task.Branch); err != nil {
		return "", "", err
	} else if head == "" {
		return "", "", errAddNoBranch
	}
	if head != a.Head {
		e := agentErr(http.StatusConflict, "stale", "the chat's branch moved")
		e.Current = map[string]any{"head": head}
		return "", "", e
	}
	if base, err = taskBranchHead(ctx, a.repo, a.repo.DefaultBranch); err == nil && base == "" {
		err = agentErr(http.StatusConflict, "no_main_branch", "the project has no main branch")
	}
	return base, head, err
}

// side is whose lines a merge onto the project's head keeps: a pick for another head is not one for this.
func (a *projectAdder) side(base string) agent.ClashSide {
	if a.Base != "" && a.Base != base {
		return ""
	}
	return a.OnClash
}

func (m *projectMerge) clashOn(base string) *projectClash {
	return &projectClash{base: base, paths: m.clash[:min(len(m.clash), maxClashPaths)]}
}

// added is the data of the x.project.added the row writes once its push landed.
func (a *projectAdder) added(task *anorak_model.AgentTask, m *projectMerge, base string) (string, error) {
	b, err := json.Marshal(agent.ProjectAdded{Branch: task.Branch, Head: a.Head, Commit: m.commit, Parent: base, Files: m.files, OnClash: a.side(base)})
	return string(b), err
}

// begin writes x.project.adding, the command's start, once the task as the journal has it then still lets the doer add.
// began is the row of another try of this very command that came first.
func (a *projectAdder) begin(ctx context.Context, op *anorak_model.ProjectOp) (began string, err error) {
	_, err = appendAgentTaskAs(ctx, a.repo, a.index, op.OpID, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if began, err = a.beganAs(ctx, task); err != nil || began != "" {
			return &writePlan{done: true}, err
		}
		if err := a.check(ctx, task); err != nil {
			return nil, err
		}
		if now, err := anorak_model.GetProjectOp(ctx, op.OpID); err != nil {
			return nil, err
		} else if now == nil || now.State != anorak_model.ProjectOpReserved {
			return nil, errAgentsBusy // another write came first, and changed nothing the checks see
		}
		data, err := json.Marshal(agent.ProjectAdding{Op: op.OpID, Branch: task.Branch, Head: a.Head, OnClash: a.OnClash})
		if err != nil {
			return nil, err
		}
		return &writePlan{events: []agent.Envelope{{Kind: agent.KindProjectAdding, Actor: agent.Actor{Type: agent.ActorUser, UserID: a.doer.ID}, Client: &a.client, Data: data}}}, nil
	})
	return began, err
}

// mergeAgain merges the branch onto the main branch's new head and takes the row back to reserved with it; nil once the
// row ended instead, by another write or because the new merge can't be added.
func (a *projectAdder) mergeAgain(ctx context.Context, task *anorak_model.AgentTask, op *anorak_model.ProjectOp, head string) (*projectMerge, error) {
	base, err := revParseCommit(ctx, a.repo, op.Ref)
	if err != nil {
		return nil, err
	}
	if base == "" {
		_, err = dropProjectOp(ctx, op, anorak_model.ProjectOpInterrupted, nil, "")
		return nil, err
	}
	m, err := mergeForProject(ctx, a.repo, a.doer, task.Title, a.index, base, head, a.side(base))
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			m.close()
		}
	}()
	switch {
	case m.nothing || isAncestor(ctx, a.repo, head, base):
		_, err = dropProjectOp(ctx, op, anorak_model.ProjectOpNothingToAdd, nil, "")
		return nil, err
	case len(m.clash) > 0:
		_, err = dropProjectOp(ctx, op, anorak_model.ProjectOpClash, m.clashOn(base), "")
		return nil, err
	}
	data, err := a.added(task, m, base)
	if err != nil {
		return nil, err
	}
	if keep, err = op.Move(ctx, anorak_model.ProjectOpReserved, map[string]any{"commit": m.commit, "parent": base, "data": data}); err != nil || !keep {
		return nil, err
	}
	op.Commit, op.Parent, op.Data, op.State = m.commit, base, data, anorak_model.ProjectOpReserved
	return m, nil
}

// answer settles the row and answers from it: the Add's start says only that it began.
func (a *projectAdder) answer(ctx context.Context, opID string) (*AgentCommandResult, error) {
	task, err := settleOnly(ctx, a.repo, a.index)
	if err != nil {
		return nil, err
	}
	return projectOpResult(ctx, task, opID)
}

// projectOpResult is the command result a settled row gives.
func projectOpResult(ctx context.Context, task *anorak_model.AgentTask, opID string) (*AgentCommandResult, error) {
	if task == nil {
		return nil, errAgentsNotFound
	}
	op, err := anorak_model.GetProjectOp(ctx, opID)
	if err != nil {
		return nil, err
	}
	result := &AgentCommandResult{Index: task.Index, Seq: task.HeadSeq, Status: task.Status}
	switch {
	case op == nil:
		result.Add = &ProjectAddResult{Reason: anorak_model.ProjectOpInterrupted}
	case op.State == anorak_model.ProjectOpDropped:
		result.Add = &ProjectAddResult{Reason: op.Reason, Paths: op.Paths, Base: op.Parent, Message: op.Message}
	case op.State == anorak_model.ProjectOpDone:
		var d agent.ProjectAdded
		if err := json.Unmarshal([]byte(op.Data), &d); err != nil {
			return nil, err
		}
		result.Add = &ProjectAddResult{Commit: op.Commit, Files: d.Files}
	default:
		return nil, errAgentsBusy
	}
	return result, nil
}

// projectPush is what git said of a push, which the row's state goes before.
type projectPush struct {
	moved   bool   // git itself said the main branch was elsewhere, so it updated nothing
	refused bool   // a pre-receive hook declined it, so it updated nothing either
	words   string // what the hook told the person, empty when it only failed
}

// pushProjectOp pushes the row's commit to the project's main branch as its driver, on condition that the branch is still
// at the row's parent. A push git says nothing of, cut off or failed, answers neither.
var pushProjectOp = func(ctx context.Context, tmp git.RepositoryFacade, repo *repo_model.Repository, driver *user_model.User, op *anorak_model.ProjectOp) projectPush {
	stdout, stderr, err := gitcmd.NewCommand("push", "--porcelain").AddOptionFormat("--force-with-lease=%s", op.Ref+":"+op.Parent).
		AddDashesAndList(gitrepo.RepoLocalPath(repo), op.Commit+":"+op.Ref).
		WithEnv(append(repo_module.PushingEnvironment(driver, repo), agent.ProjectOpEnv+"="+op.OpID)).
		WithTimeout(addPushTimeout).WithRepo(tmp).RunStdString(ctx)
	if err == nil {
		return projectPush{}
	}
	out := readProjectPush(stdout, stderr)
	if !out.moved && out.words == "" {
		logAgentError("add to the project", repo, op.TaskIndex, err)
	}
	return out
}

// readProjectPush reads git push --porcelain of one ref that failed.
func readProjectPush(stdout, stderr string) projectPush {
	for line := range strings.SplitSeq(stdout, "\n") {
		if !strings.HasPrefix(line, "!\t") {
			continue
		}
		switch {
		case strings.Contains(line, "\t[remote rejected] (pre-receive hook declined)"):
			return projectPush{refused: true, words: hookWords(stderr)}
		case strings.Contains(line, "\t[remote rejected]"), strings.Contains(line, "\t[rejected] (stale info)"):
			return projectPush{moved: true}
		}
	}
	return projectPush{}
}

// hookWords is what the pre-receive hook told the person, empty when it only failed.
func hookWords(stderr string) string {
	var said, all []string
	for line := range strings.SplitSeq(stderr, "\n") {
		line, ok := strings.CutPrefix(line, "remote:")
		if line = strings.TrimSpace(line); !ok || line == "" || line == "error:" {
			continue
		}
		all = append(all, line)
		if words, ok := strings.CutPrefix(line, "error: "); ok {
			said = append(said, words)
		}
	}
	if len(said) == 0 { // a hook of the instance's own
		said = all
	}
	words := strings.Join(said, "\n")
	if strings.HasPrefix(words, "Internal Server ") {
		return ""
	}
	return cmp.Or(words, "the project's main branch refused it")
}
