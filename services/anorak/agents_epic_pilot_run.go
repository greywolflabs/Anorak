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

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	pull_model "gitea.dev/models/pull"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/queue"
	"gitea.dev/services/automerge"
	pull_service "gitea.dev/services/pull"

	"xorm.io/builder"
)

// epicPilotQueue runs auto pilot passes outside every lock but the epic's own, as they start tasks, open pull requests
// and comment, whose notices take a repo's agent lock.
var epicPilotQueue *queue.WorkerPoolQueue[int64]

func initEpicPilot(ctx context.Context) error {
	epicPilotQueue = queue.CreateUniqueQueue(ctx, "anorak_epic_pilot", func(ids ...int64) []int64 {
		for _, id := range ids {
			if err := syncEpicPilot(ctx, id); err != nil {
				log.Warn("%s auto pilot of epic %d: %v", logPrefix, id, err) // reconciliation retries it
			}
		}
		return nil
	})
	if epicPilotQueue == nil {
		return errors.New("unable to create the anorak_epic_pilot queue")
	}
	go graceful.GetManager().RunWithCancel(epicPilotQueue)
	return nil
}

// pushEpicPilot asks the worker for a pass over the epics' auto pilot. Only a hint: reconciliation passes over every
// epic with auto pilot on.
func pushEpicPilot(ids ...int64) {
	if epicPilotQueue == nil {
		return
	}
	for _, id := range ids {
		if err := epicPilotQueue.Push(id); err != nil && !errors.Is(err, queue.ErrAlreadyInQueue) {
			log.Warn("%s push auto pilot of epic %d: %v", logPrefix, id, err)
		}
	}
}

// pilotFactsOf is what auto pilot follows of a task: a change of any of it brings a pass.
type pilotFactsOf struct {
	status  agent.Status
	pr      int64
	stalled string
	merge   string
}

func pilotFacts(task *anorak_model.AgentTask) pilotFactsOf {
	return pilotFactsOf{task.Status, task.PRIndex, task.ReviewStalled, task.MergeState}
}

// notePilotTask runs in a commit's projection: a task auto pilot started becomes its epic's pilot_task in the create's
// own transaction, and the epics whose auto pilot the task concerns are returned for a pass.
func notePilotTask(ctx context.Context, task *anorak_model.AgentTask, events []agent.Envelope) ([]int64, error) {
	for _, e := range events {
		if e.Kind != agent.KindTaskCreated {
			continue
		}
		var d agent.TaskCreated
		if json.Unmarshal(e.Data, &d) != nil || !d.Autopilot {
			continue
		}
		var steps []int64
		for _, l := range d.Issues {
			if l.Closes {
				steps = append(steps, l.IssueID)
			}
		}
		if len(steps) == 0 {
			continue
		}
		if _, err := db.GetEngine(ctx).Table(new(anorak_model.AgentEpic)).Where(builder.Eq{"pilot_id": task.DriverID}.
			And(builder.In("id", builder.Select("epic_id").From("anorak_agent_epic_step").Where(builder.In("issue_id", steps))))).
			NoAutoTime().Update(map[string]any{"pilot_task": task.ID}); err != nil {
			return nil, err
		}
	}
	epics, err := anorak_model.TaskPilotEpics(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, len(epics))
	for i, e := range epics {
		ids[i] = e.ID
	}
	return ids, nil
}

// syncPilotEpics passes over every epic with auto pilot on, for a lost push or a missed notice.
func syncPilotEpics(ctx context.Context) {
	epics, err := anorak_model.PilotEpics(ctx)
	if err != nil {
		log.Error("%s epics with auto pilot on: %v", logPrefix, err)
		return
	}
	for _, e := range epics {
		if err := syncEpicPilot(ctx, e.ID); err != nil {
			log.Warn("%s auto pilot of epic %d: %v", logPrefix, e.ID, err)
		}
	}
}

// syncEpicPilot is one auto pilot pass over the epic, under its own lock with its row read afresh: it carries out a stop
// decided elsewhere, checks the pilot may still do what switching on needed, finds the current step and the task working
// on it, starts one when none does, opens the pull request of a task it started, schedules the merge and watches it.
func syncEpicPilot(ctx context.Context, epicID int64) error {
	return globallock.LockAndDo(ctx, pilotLockKey(epicID), func(ctx context.Context) error {
		epic, has, err := anorak_model.GetAgentEpic(ctx, epicID)
		if err != nil || !has || epic.PilotID == 0 {
			return err
		}
		issue, err := issues_model.GetIssueByID(ctx, epic.IssueID)
		if issues_model.IsErrIssueNotExist(err) {
			return nil // its rows go with it
		} else if err != nil {
			return err
		}
		if err := issue.LoadRepo(ctx); err != nil {
			return err
		}
		p := &pilotPass{epic: epic, issue: issue, repo: issue.Repo}
		if err := p.run(ctx); !errors.Is(err, errPilotWait) {
			return err
		}
		return nil
	})
}

// errPilotWait ends a pass that has nothing to do until a later one.
var errPilotWait = errors.New("auto pilot waits for a later pass")

type pilotPass struct {
	epic  *anorak_model.AgentEpic
	issue *issues_model.Issue
	repo  *repo_model.Repository
	pilot *user_model.User
	perm  access_model.Permission
}

func (p *pilotPass) stop(ctx context.Context, reason, detail string) error {
	return stopPilot(ctx, p.epic, p.issue, reason, detail, nil)
}

func (p *pilotPass) run(ctx context.Context) error {
	if p.epic.PilotStop != "" {
		return p.stop(ctx, p.epic.PilotStop, "")
	}
	if !epicShown(p.epic) {
		return nil // being made single: that ends it
	}
	var err error
	if p.pilot, err = pilotUser(ctx, p.epic.PilotID); err != nil {
		return err
	}
	if why, err := pilotRefusal(ctx, p.pilot, p.repo); err != nil {
		return err
	} else if why != "" {
		return p.stop(ctx, anorak_model.PilotAccessLost, why)
	}
	if p.perm, err = access_model.GetDoerRepoPermission(ctx, p.repo, p.pilot); err != nil { // read afresh on every pass
		return err
	}
	if held, err := p.heldByMerge(ctx); err != nil || held {
		return err
	}
	step, stepIssue, err := currentPilotStep(ctx, p.epic)
	if err != nil {
		return err
	}
	if step == 0 {
		return p.stop(ctx, anorak_model.PilotDone, "")
	}
	if p.issue.IsClosed {
		return p.stop(ctx, anorak_model.PilotOff, "the epic was closed")
	}
	stepIssue.Repo = p.repo
	task, err := p.followed(ctx, stepIssue)
	if err != nil || task == nil {
		return err
	}
	return p.drive(ctx, task)
}

// followed is the task auto pilot follows on the current step, after recording it as pilot_task: the one it follows
// already while it still works on the step, else the step's newest task linked with closes on that isn't completed, else
// one it starts. nil when there is none to follow yet, or auto pilot stopped.
func (p *pilotPass) followed(ctx context.Context, stepIssue *issues_model.Issue) (*anorak_model.AgentTask, error) {
	var tasks []*anorak_model.AgentTask
	if err := db.GetEngine(ctx).Where(builder.In("id", builder.Select("task_id").From("anorak_agent_issue_link").
		Where(builder.Eq{"issue_id": stepIssue.ID, "closes": true, "pending_unlink": false}))).OrderBy("id DESC").Find(&tasks); err != nil {
		return nil, err
	}
	var task *anorak_model.AgentTask
	for _, t := range tasks {
		if t.ID == p.epic.PilotTask {
			task = t
			break
		}
		if task == nil && t.Status != agent.StatusDone {
			task = t
		}
	}
	if task != nil && task.Status == agent.StatusDone && task.ID == p.epic.PilotTask && task.Autopilot {
		return nil, p.stop(ctx, anorak_model.PilotStepFailed, "its task was closed with the step still open")
	}
	if task != nil && task.Status == agent.StatusDone {
		task = nil
		for _, t := range tasks {
			if t.Status != agent.StatusDone {
				task = t
				break
			}
		}
	}
	if task == nil {
		var err error
		if task, err = p.start(ctx, stepIssue); err != nil || task == nil {
			return nil, err
		}
	}
	if task.ID != p.epic.PilotTask {
		if err := unschedulePilotPull(ctx, p.epic, p.pilot); err != nil { // an earlier step's, moved past
			return nil, err
		}
		p.epic.PilotTask, p.epic.PilotPull = task.ID, 0
		if err := anorak_model.UpdateAgentEpicCols(ctx, p.epic, "pilot_task", "pilot_pull"); err != nil {
			return nil, err
		}
	}
	return task, nil
}

// start starts the step's task as the pilot, as Start a task would with their first Coding agent and their Reviewers, in
// Work, linked to the step with closes on, its instruction the step's title and text. Its key names the epic, the step
// and when auto pilot was switched on, so a retry after a crash replays the same create.
func (p *pilotPass) start(ctx context.Context, stepIssue *issues_model.Issue) (*anorak_model.AgentTask, error) {
	number, err := stepNumber(ctx, stepIssue.ID)
	if err != nil {
		return nil, err
	}
	text := stepIssue.Title
	if body := strings.TrimSpace(stepIssue.Content); body != "" {
		text += "\n\n" + body
	}
	res, err := RunAgentCommand(ctx, p.pilot, p.perm, p.repo, 0, AgentCommand{
		Op: OpCreate, IdempotencyKey: fmt.Sprintf("autopilot:%d:%d:%d", p.epic.ID, number, p.epic.PilotSince),
		Title: agent.TitleFromText(stepIssue.Title, fmt.Sprintf("Step %d", number)), Text: agent.CutText(text, agent.MaxFieldBytes),
		BaseBranch: p.repo.DefaultBranch, Mode: agent.PhaseBuild, Issues: []agent.IssueLink{{IssueID: stepIssue.ID, Closes: true}}, Autopilot: true,
	})
	if errors.Is(err, errAgentsNotFound) {
		return nil, errPilotWait // replayed before its projection: the next pass finds it
	}
	if refused, ok := errors.AsType[*AgentError](err); ok && refused.Status < http.StatusInternalServerError && refused.Code != "in_progress" {
		if refused.Status == http.StatusForbidden {
			return nil, p.stop(ctx, anorak_model.PilotAccessLost, refused.Msg)
		}
		return nil, p.stop(ctx, anorak_model.PilotStepFailed, "its task couldn't start: "+refused.Msg)
	} else if err != nil {
		return nil, err
	}
	task, has, err := anorak_model.GetAgentTask(ctx, p.repo.ID, res.Index)
	if err != nil || !has {
		return nil, err
	}
	return task, nil
}

func stepNumber(ctx context.Context, issueID int64) (int, error) {
	step, has, err := anorak_model.GetIssueEpicStep(ctx, issueID)
	if err != nil || !has {
		return 0, err
	}
	return step.Number, nil
}

// drive moves the followed task's step on: a failed or stalled task, or one auto pilot started waiting on a person,
// stops it; an idle task auto pilot started gets its pull request; an open pull request of an idle task gets the merge
// scheduled as the pilot and watched. A new turn takes the schedule off until the task is idle again.
func (p *pilotPass) drive(ctx context.Context, task *anorak_model.AgentTask) error {
	own := task.Autopilot
	switch {
	case task.Status == agent.StatusFailed:
		return p.stop(ctx, anorak_model.PilotStepFailed, task.FailReason)
	case task.ReviewStalled != "":
		return p.stop(ctx, anorak_model.PilotStepFailed, "its reviews stalled")
	case own && task.Status == agent.StatusNeedsYou:
		return p.stop(ctx, anorak_model.PilotNeedsYou, "")
	case own && task.Status == agent.StatusPlanReady:
		return p.stop(ctx, anorak_model.PilotPlanReady, "")
	case own && task.Status == agent.StatusStopped:
		return p.stop(ctx, anorak_model.PilotStepFailed, "its task was stopped")
	case task.Status != agent.StatusIdle || task.QueuedID != "": // a message its driver has waiting is more work for it
		return unschedulePilotPull(ctx, p.epic, p.pilot)
	case task.RepoID != p.repo.ID:
		return nil // its pull request merges elsewhere: auto pilot waits for the step to close
	}
	if rows, err := taskRowsOf(ctx, task); err != nil {
		return err
	} else if len(rows) > 0 {
		return p.driveAcross(ctx, task, own)
	}
	pr, has, err := taskPull(ctx, p.repo, task)
	if err != nil {
		return err
	}
	if has {
		if err := pr.LoadIssue(ctx); err != nil {
			return err
		}
	}
	if !has || !pullStands(pr) {
		if !own {
			return nil // a person's task: theirs to open
		}
		if has { // closed unmerged: never reopened behind a person's back
			return p.stop(ctx, anorak_model.PilotMergeBlocked, "its pull request was closed")
		}
		if pr, err = p.openPull(ctx, task); err != nil || pr == nil {
			return err
		}
	}
	if pr.HasMerged {
		return nil // its Closes line closes the step, which brings the next pass
	}
	return p.merge(ctx, pr)
}

// openPull opens the pull request of a task auto pilot started, as its driver, as Open pull request does. A task with
// nothing to merge ended with a question.
func (p *pilotPass) openPull(ctx context.Context, task *anorak_model.AgentTask) (*issues_model.PullRequest, error) {
	driver, err := pilotUser(ctx, task.DriverID)
	if err != nil {
		return nil, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, p.repo, driver)
	if err != nil {
		return nil, err
	}
	_, err = OpenTaskPull(ctx, driver, perm, p.repo, task.Index, fmt.Sprintf("autopilot-pr:%d:%d:%d", p.epic.ID, task.ID, p.epic.PilotSince))
	if refused, ok := errors.AsType[*AgentError](err); ok && refused.Status < http.StatusInternalServerError {
		switch refused.Code {
		case "in_progress":
			return nil, errPilotWait
		case "nothing_ahead", "no_branch", "not_ready", "no_checkpoint":
			return nil, p.stop(ctx, anorak_model.PilotQuestion, "")
		case "forbidden":
			return nil, p.stop(ctx, anorak_model.PilotAccessLost, refused.Msg)
		}
		return nil, p.stop(ctx, anorak_model.PilotMergeBlocked, refused.Msg)
	} else if err != nil {
		return nil, err
	}
	fresh, has, err := anorak_model.GetAgentTask(ctx, p.repo.ID, task.Index)
	if err != nil || !has {
		return nil, err
	}
	pr, has, err := taskPull(ctx, p.repo, fresh)
	if err != nil || !has {
		return nil, err
	}
	return pr, pr.LoadIssue(ctx)
}

// merge schedules Gitea's merge when checks succeed as the pilot, with the repo's default merge style and message and
// its delete-branch setting, then watches what Gitea's worker leaves in place: red checks the merge needs stop auto pilot,
// and so does a merge check refusing the pilot once they are green.
func (p *pilotPass) merge(ctx context.Context, pr *issues_model.PullRequest) error {
	prUnit, err := p.repo.GetUnit(ctx, unit_model.TypePullRequests)
	if err != nil {
		return err
	}
	config := prUnit.PullRequestsConfig()
	style := pilotMergeStyle(config)
	if style == "" {
		return p.stop(ctx, anorak_model.PilotMergeBlocked, "the repository allows no merge style")
	}
	scheduled, _, err := pull_model.GetScheduledMergeByPullID(ctx, pr.ID)
	if err != nil {
		return err
	}
	if !scheduled {
		gitRepo, err := git.OpenRepository(ctx, p.repo)
		if err != nil {
			return err
		}
		title, body, err := pull_service.GetDefaultMergeMessage(ctx, gitRepo, pr, style)
		gitRepo.Close()
		if err != nil {
			return err
		}
		if body != "" {
			title += "\n\n" + body
		}
		if p.epic.PilotPull != pr.ID {
			p.epic.PilotPull = pr.ID // recorded first, so a crash after scheduling still unschedules it on a stop
			if err := anorak_model.UpdateAgentEpicCols(ctx, p.epic, "pilot_pull"); err != nil {
				return err
			}
		}
		if _, err := automerge.ScheduleAutoMerge(ctx, p.pilot, pr, style, title, config.DefaultDeleteBranchAfterMerge); err != nil {
			return err
		}
	}
	pass, err := pull_service.IsPullCommitStatusPass(ctx, pr)
	if err != nil {
		return err
	}
	if !pass {
		state, err := pull_service.GetPullRequestCommitStatusState(ctx, pr)
		if err != nil {
			return err
		}
		if state.IsFailure() || state.IsError() {
			return p.stop(ctx, anorak_model.PilotChecksFailed, "")
		}
		return nil // pending
	}
	err = pull_service.CheckPullMergeable(ctx, p.pilot, &p.perm, pr, pull_service.MergeCheckTypeGeneral, style, false)
	if err == nil || errors.Is(err, pull_service.ErrIsChecking) || errors.Is(err, pull_service.ErrHasMerged) {
		return nil // Gitea's worker merges it, or the merge is under way
	}
	return p.stop(ctx, anorak_model.PilotMergeBlocked, err.Error())
}

// pilotMergeStyle is the merge style the pull request page selects: the repo's default when allowed, else the first allowed.
func pilotMergeStyle(cfg *repo_model.PullRequestsConfig) repo_model.MergeStyle {
	if cfg.IsMergeStyleAllowed(cfg.DefaultMergeStyle) {
		return cfg.DefaultMergeStyle
	}
	for _, style := range []repo_model.MergeStyle{
		repo_model.MergeStyleMerge, repo_model.MergeStyleRebase, repo_model.MergeStyleRebaseMerge,
		repo_model.MergeStyleSquash, repo_model.MergeStyleFastForwardOnly,
	} {
		if cfg.IsMergeStyleAllowed(style) {
			return style
		}
	}
	return ""
}

// notePilotStopped writes autopilot.stopped to the journal of the task auto pilot followed, once per switch-on.
func notePilotStopped(ctx context.Context, epic *anorak_model.AgentEpic, reason string, step int) error {
	task, has, err := anorak_model.GetAgentTaskByID(ctx, epic.PilotTask)
	if err != nil || !has || task.Damaged {
		return err
	}
	repo, err := repo_model.GetRepositoryByID(ctx, task.RepoID)
	if err != nil {
		return err
	}
	id := epicEventID(fmt.Sprintf("autopilot.stopped\x00%d", epic.PilotSince), epic.ID)
	data, err := json.Marshal(agent.AutopilotStopped{Reason: reason, Epic: epic.IssueID, Step: step})
	if err != nil {
		return err
	}
	_, err = appendAgentTask(ctx, repo, task.Index, func(t *anorak_model.AgentTask) (*writePlan, error) {
		if t == nil {
			return &writePlan{done: true}, nil
		}
		if held, err := anorak_model.AgentEventIDsHeld(ctx, t.ID, []string{id}); err != nil || held.Contains(id) {
			return &writePlan{done: true}, err
		}
		return &writePlan{events: []agent.Envelope{{ID: id, Kind: agent.KindAutopilotStopped, Actor: agent.Actor{Type: agent.ActorSystem}, Data: data}}}, nil
	})
	if errors.Is(err, errAgentsDamaged) {
		return nil
	}
	return err
}

// heldByMerge keeps auto pilot on the task it follows while that task's change across repos is merged only in part, as
// home's merge alone closes the step: a Merge all run under way is waited for, anything else stops auto pilot.
func (p *pilotPass) heldByMerge(ctx context.Context) (bool, error) {
	if p.epic.PilotTask == 0 || !addedReposOn() {
		return false, nil
	}
	task, has, err := anorak_model.GetAgentTaskByID(ctx, p.epic.PilotTask)
	if err != nil || !has || task.RepoID != p.repo.ID {
		return false, err
	}
	rows, err := taskRowsOf(ctx, task)
	if err != nil || len(rows) == 0 {
		return false, err
	}
	if task.MergeState == agent.MergeRunning {
		return true, nil
	}
	if home, err := homeMember(ctx, p.repo, task); err != nil || home == nil || !home.HasMerged {
		return false, err
	}
	for _, row := range rows {
		if merged, err := rowMerged(ctx, row); err != nil {
			return false, err
		} else if !merged {
			why := "its pull requests in other repositories aren't all merged"
			if task.MergeState == agent.MergeStopped {
				why = "Merge all stopped: " + task.MergeReason
			}
			return true, p.stop(ctx, anorak_model.PilotMergeBlocked, why)
		}
	}
	return false, nil
}

// stoppedOnSame reports whether the task's last Merge all run, the pilot's, stopped with the open pull requests still as
// it pinned them, merged ones aside, so another run would stop as it did.
func stoppedOnSame(task *anorak_model.AgentTask, pilotID int64, open map[int64]agent.MergePR) bool {
	if task.MergeState != agent.MergeStopped || task.MergeBy != pilotID {
		return false
	}
	for id, pr := range open {
		if pin, ok := task.MergePins[id]; !ok || pin.PRID != pr.PRID || pin.Head != pr.Head {
			return false
		}
	}
	return true
}

// driveAcross moves on an idle task that changes several repos: its pull requests are opened (auto pilot's own task)
// and merged in order through a Merge all run as the pilot, once every open one's checks pass and the pilot may merge
// each; otherwise it waits, as for steps in other repos. A run of the pilot's that stopped on the same pull requests
// stops auto pilot.
func (p *pilotPass) driveAcross(ctx context.Context, task *anorak_model.AgentTask, own bool) error {
	if task.MergeState == agent.MergeRunning {
		return nil
	}
	set, err := mergeSet(ctx, p.repo, task)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(set, func(m *mergeMember) bool { return leftOut(ctx, task, m) }) {
		if !own {
			return nil // a person's task: theirs to open
		}
		if _, err := p.openPull(ctx, task); err != nil {
			return err
		}
		if task, err = GetAgentTask(ctx, p.repo, task.Index); err != nil {
			return err
		}
		if set, err = mergeSet(ctx, p.repo, task); err != nil {
			return err
		}
		if i := slices.IndexFunc(set, func(m *mergeMember) bool { return leftOut(ctx, task, m) }); i >= 0 {
			return p.stop(ctx, anorak_model.PilotMergeBlocked, set[i].repo.FullName()+" has work without a pull request")
		}
	}
	order, prs, err := mergeNext(ctx, set)
	if err != nil || len(order) == 0 {
		return err // all merged: the step closes
	}
	if stoppedOnSame(task, p.pilot.ID, prs) {
		return p.stop(ctx, anorak_model.PilotMergeBlocked, "Merge all stopped: "+task.MergeReason)
	}
	for _, m := range set {
		if !m.open() {
			continue
		}
		perm, err := access_model.GetDoerRepoPermission(ctx, m.repo, p.pilot)
		if err != nil {
			return err
		}
		if allowed, err := pull_service.IsUserAllowedToMerge(ctx, m.pr, perm, p.pilot); err != nil || !allowed {
			return err
		}
		if pass, err := pull_service.IsPullCommitStatusPass(ctx, m.pr); err != nil {
			return err
		} else if !pass {
			state, err := pull_service.GetPullRequestCommitStatusState(ctx, m.pr)
			if err != nil {
				return err
			}
			if state.IsFailure() || state.IsError() {
				return p.stop(ctx, anorak_model.PilotChecksFailed, "")
			}
			return nil // pending
		}
	}
	parts := make([]string, 0, 2*len(order))
	picks := make(map[int64]MergePick, len(order))
	for _, id := range order {
		parts = append(parts, strconv.FormatInt(prs[id].PRID, 10), prs[id].Head)
		picks[id] = MergePick{PRID: prs[id].PRID, Head: prs[id].Head}
	}
	_, err = RunAgentCommand(ctx, p.pilot, p.perm, p.repo, task.Index, AgentCommand{
		Op: OpMergeAll, IdempotencyKey: fmt.Sprintf("autopilot-merge:%d:%d:%s", p.epic.ID, task.ID, serverDigest(parts...)), MergeOrder: order, MergePRs: picks,
	})
	if refused, ok := errors.AsType[*AgentError](err); ok && refused.Status < http.StatusInternalServerError {
		switch refused.Code {
		case "in_progress", "merge_running", "moved":
			return errPilotWait
		}
		return p.stop(ctx, anorak_model.PilotMergeBlocked, refused.Msg)
	}
	return err
}
