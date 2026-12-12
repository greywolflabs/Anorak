// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/services/cron"

	"xorm.io/builder"
)

// Title jobs of docs/anorak/agents.md ("Naming the task"): an agent host with agent.ExtensionTaskTitles names a task
// from its first instruction with a one-shot call of the task's own engine, as its driver, outside any turn.

// titleModels are what a title job runs on, per engine.
var titleModels = enginePicks(func(e agent.Engine) agent.ModelPick { return e.Title })

const (
	titleClaim       = 2 * time.Minute // two engine calls of 45 s and some slack
	titleRetryAfter  = time.Minute     // after a reported error
	titleBusyAfter   = 15 * time.Second
	titleApplyWithin = time.Minute     // a result's journal write
	titleHold        = 5 * time.Minute // how long the agent's own title may wait for the job's
	maxTitleTries    = 3
	titleScan        = 8 // pending jobs a heartbeat looks through for one this host may run
)

var (
	errTitleFenced = agentErr(http.StatusConflict, "fenced", "the title job isn't this host's claim any more")
	closingRequest = regexp.MustCompile(`(?i)</\s*request\s*>`)
)

// createTitleJob gives a new task its title job: pending when it is named after its instruction, else skipped. A
// failure is logged, as a missing job only means no title.
func createTitleJob(ctx context.Context, task *anorak_model.AgentTask, title string, auto bool, text string) {
	job := &anorak_model.AgentTitleJob{OwnerID: task.OwnerID, RepoID: task.RepoID, TaskID: task.ID, FromTitle: title, State: anorak_model.TitleJobSkipped}
	if auto && strings.TrimSpace(text) != "" {
		job.State, job.HoldUntil = anorak_model.TitleJobPending, time.Now().Add(titleHold).UnixMilli()
	}
	if err := db.Insert(ctx, job); err != nil {
		log.Error("%s agents title job of task %d: %v", logPrefix, task.ID, err)
	}
}

// PollAgentHost answers a host's poll: the turn it may run, with it a title job, an MCP job and model server checks
// when it has room for them, and with no turn the jobs alone, in a lease with no attempt.
func PollAgentHost(ctx context.Context, runner *anorak_model.AgentRunner, req *agent.PollRequest) (*agent.Lease, error) {
	lease, err := DispatchAgentTurn(ctx, runner)
	if err == nil || errors.Is(err, ErrNoAgentWork) {
		if checks := offerModelServerChecks(ctx, runner, req.ModelCheckRoom); len(checks) > 0 {
			if lease == nil {
				lease, err = &agent.Lease{}, nil
			}
			lease.ModelServerChecks = checks
		}
	}
	if req.MCPRoom == 1 && (err == nil || errors.Is(err, ErrNoAgentWork)) {
		job, mcpErr := offerMCPJob(ctx, runner)
		switch {
		case mcpErr != nil: // never fails the grant, which is committed
			log.Error("%s MCP jobs for host %d: %v", logPrefix, runner.ID, mcpErr)
		case job != nil && lease == nil:
			return &agent.Lease{MCPJob: job}, nil
		case job != nil:
			lease.MCPJob = job
		}
	}
	if err != nil || lease.Attempt == "" || req.TitleRoom != 1 || titleSlotTaken(runner) {
		return lease, err
	}
	task, has, err := anorak_model.GetAgentTask(ctx, lease.Repo.ID, lease.Task)
	if err == nil && has {
		var job *anorak_model.AgentTitleJob
		if job, has, err = db.Get[anorak_model.AgentTitleJob](ctx, builder.Eq{"task_id": task.ID, "state": anorak_model.TitleJobPending}); err == nil && has {
			var offer agent.TitleJob
			if offer, has, err = offerTitleJob(ctx, runner, job); has {
				lease.Title = &offer
			}
		}
	}
	if err != nil { // never fails the grant, which is committed
		log.Error("%s agents title job for task %d of repo %d: %v", logPrefix, lease.Task, lease.Repo.ID, err)
	}
	return lease, nil
}

// heartbeatTitleJobs is at most one title job for a heartbeat that reported room for one, the newest it may run.
func heartbeatTitleJobs(ctx context.Context, runner *anorak_model.AgentRunner) []agent.TitleJob {
	jobs, err := titleJobsFor(ctx, runner)
	for _, job := range jobs {
		offer, has, err2 := offerTitleJob(ctx, runner, job)
		if has {
			return []agent.TitleJob{offer}
		}
		if err = err2; err != nil {
			break
		}
	}
	if err != nil {
		log.Error("%s agents title jobs for host %d: %v", logPrefix, runner.ID, err)
	}
	return nil
}

// titleJobsFor are the newest claimable jobs of tasks the host runs, whose driver has a subscription sign-in there
// for the task's engine. offerTitleJob checks the rest.
func titleJobsFor(ctx context.Context, runner *anorak_model.AgentRunner) ([]*anorak_model.AgentTitleJob, error) {
	if !runner.Active() || !slices.Contains(runner.Capabilities.Extensions, agent.ExtensionTaskTitles) || titleSlotTaken(runner) {
		return nil, nil
	}
	work, err := hostWork(ctx, runner)
	if err != nil {
		return nil, err
	}
	signedIn := builder.Expr("EXISTS (SELECT 1 FROM anorak_agent_connection c WHERE c.owner_id = anorak_agent_task.driver_id AND c.engine = anorak_agent_task.engine AND c.runner_id = ? AND c.login = ? AND c.status = ?)",
		runner.ID, agent.LoginSubscription, anorak_model.ConnectionConnected)
	tasks := builder.Select("id").From("anorak_agent_task").Where(builder.And(work, builder.Eq{"damaged": false, "title_locked": false}, builder.In("engine", slices.Collect(maps.Keys(titleModels))), signedIn))
	var jobs []*anorak_model.AgentTitleJob
	now := time.Now().UnixMilli()
	return jobs, db.GetEngine(ctx).Where("state = ? AND runner_id = 0 AND claimed_until < ? AND tries < ? AND (agent_title = '' OR hold_until > ? AND tries = 0)", anorak_model.TitleJobPending, now, maxTitleTries, now).
		And(builder.In("task_id", tasks)).OrderBy("id DESC").Limit(titleScan).Find(&jobs)
}

// offerTitleJob claims the job for the host when the host may run it: the task is still named from its instruction,
// the host is the repo's and maps its driver, who has a subscription sign-in there for the task's engine and may run
// the repo's agents. The host's title slot is taken first, so it holds one job at a time whichever path asks. Not ok
// when it may not, or its slot or the job was taken.
func offerTitleJob(ctx context.Context, runner *anorak_model.AgentRunner, job *anorak_model.AgentTitleJob) (agent.TitleJob, bool, error) {
	if !runner.Active() || !slices.Contains(runner.Capabilities.Extensions, agent.ExtensionTaskTitles) || job.State != anorak_model.TitleJobPending {
		return agent.TitleJob{}, false, nil
	}
	task, has, err := db.GetByID[anorak_model.AgentTask](ctx, job.TaskID)
	if err != nil {
		return agent.TitleJob{}, false, err
	}
	if !has {
		return agent.TitleJob{}, false, skipTitleJob(ctx, job)
	}
	model, ok := titleModels[task.Engine]
	if !ok || !titleStillWanted(task, job) { // no host ever could, so it stops taking a place in the scan
		return agent.TitleJob{}, false, skipTitleJob(ctx, job)
	}
	repo, err := repo_model.GetRepositoryByID(ctx, task.RepoID)
	if err != nil {
		return agent.TitleJob{}, false, err
	}
	if ok, err := titleHostMayRun(ctx, runner, repo, task); err != nil || !ok {
		if err == nil { // out of the scan for a while, so it never holds a place among the newest; another host may run it
			_, err = db.GetEngine(ctx).Table(job).Where(builder.Eq{"id": job.ID, "claim_gen": job.ClaimGen, "state": anorak_model.TitleJobPending, "runner_id": 0}).
				And("claimed_until < ?", time.Now().UnixMilli()).Update(map[string]any{"claimed_until": time.Now().Add(titleRetryAfter).UnixMilli()})
		}
		return agent.TitleJob{}, false, err
	}
	text, err := titleJobText(ctx, repo, task)
	if err != nil {
		return agent.TitleJob{}, false, err
	}
	if text == "" {
		return agent.TitleJob{}, false, skipTitleJob(ctx, job)
	}
	now := time.Now().UnixMilli()
	until := now + titleClaim.Milliseconds()
	if took, err := affected(db.Exec(ctx, "UPDATE `anorak_agent_runner` SET title_claim_until = ? WHERE id = ? AND title_claim_until < ?", until, runner.ID, now)); err != nil || !took {
		return agent.TitleJob{}, false, err
	}
	// a job whose held title applies is the sweep's, never claimed again
	took, err := affected(db.Exec(ctx, "UPDATE `anorak_agent_title_job` SET runner_id = ?, claimed_until = ?, claim_gen = ? WHERE id = ? AND claim_gen = ? AND state = ? AND runner_id = 0 AND claimed_until < ? AND tries < ? AND (agent_title = '' OR hold_until > ? AND tries = 0)",
		runner.ID, until, job.ClaimGen+1, job.ID, job.ClaimGen, anorak_model.TitleJobPending, now, maxTitleTries, now))
	if err != nil || !took {
		releaseTitleSlot(ctx, runner.ID, until)
		return agent.TitleJob{}, false, err
	}
	return agent.TitleJob{
		ID: job.ID, Repo: repo.ID, Task: task.Index, Person: task.DriverID, Engine: task.Engine, Model: model.Model, Effort: model.Effort,
		Text: text, ExpiresAt: time.UnixMilli(until), ClaimGen: job.ClaimGen + 1,
	}, true, nil
}

// skipTitleJob ends an unclaimed job no host may run.
func skipTitleJob(ctx context.Context, job *anorak_model.AgentTitleJob) error {
	_, err := db.GetEngine(ctx).Table(job).Where(builder.Eq{"id": job.ID, "claim_gen": job.ClaimGen, "state": anorak_model.TitleJobPending, "runner_id": 0}).
		Update(map[string]any{"state": anorak_model.TitleJobSkipped})
	return err
}

// titleSlotTaken reports whether the host's title slot was taken when its row was read, which saves the checks; taking
// it is what decides.
func titleSlotTaken(runner *anorak_model.AgentRunner) bool {
	return runner.TitleClaimUntil >= time.Now().UnixMilli()
}

// titleStillWanted reports whether a title may still replace the task's: nobody renamed it since the job was made.
func titleStillWanted(task *anorak_model.AgentTask, job *anorak_model.AgentTitleJob) bool {
	return !task.Damaged && !task.TitleLocked && task.Title == job.FromTitle && (job.Legacy || task.AutoTitle)
}

func titleHostMayRun(ctx context.Context, runner *anorak_model.AgentRunner, repo *repo_model.Repository, task *anorak_model.AgentTask) (bool, error) {
	if ok, err := hostServes(ctx, runner, repo, task.DriverID, task.DriverID); err != nil || !ok {
		return false, err
	}
	signedIn, err := db.Exist[anorak_model.AgentConnection](ctx, builder.Eq{
		"owner_id": task.DriverID, "runner_id": runner.ID, "engine": task.Engine, "login": agent.LoginSubscription, "status": anorak_model.ConnectionConnected,
	})
	if err != nil || !signedIn {
		return false, err
	}
	driver, err := user_model.GetUserByID(ctx, task.DriverID)
	if err != nil {
		return false, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, driver)
	if err != nil {
		return false, err
	}
	return CanRunAgents(ctx, driver, perm, repo)
}

// titleJobText is the task's first instruction as a title job carries it: redacted with today's rules, the tags the
// host wraps it in escaped, cut to agent.MaxTitleInput.
func titleJobText(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask) (string, error) {
	text, err := firstInstruction(ctx, repo, task)
	if err != nil {
		return "", err
	}
	return cutUTF8(closingRequest.ReplaceAllString(text, `<\/request>`), agent.MaxTitleInput), nil
}

// firstInstruction is the task's first instruction as its journal holds it, without attachments, redacted with today's
// rules.
func firstInstruction(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask) (string, error) {
	j, err := resolveAgentJournal(ctx, repo)
	if err != nil {
		return "", err
	}
	events, _, err := listAgentEventsUntil(ctx, j, task, 0, 1, 1)
	if err != nil || len(events) == 0 || events[0].Kind != agent.KindTaskCreated {
		return "", err
	}
	var d agent.TaskCreated
	if err := json.Unmarshal(events[0].Data, &d); err != nil {
		return "", err
	}
	sanitizer, err := newTaskSanitizer(ctx, task)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(sanitizer.String(d.Text)), nil
}

func affected(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// releaseTitleSlot frees the host's title slot, if the claim that ends still holds it.
func releaseTitleSlot(ctx context.Context, runnerID, until int64) {
	if _, err := db.Exec(ctx, "UPDATE `anorak_agent_runner` SET title_claim_until = 0 WHERE id = ? AND title_claim_until = ?", runnerID, until); err != nil {
		log.Error("%s agents title slot of host %d: %v", logPrefix, runnerID, err)
	}
}

// AgentTitleResult takes a host's answer to its title job, which counts only while the host's unexpired claim of that
// generation is the job's: a title renames the task from the system while nobody renamed it since; busy gives the job
// back for a while without counting a try; any other error counts one, and the third gives the job up. The host's slot
// stays taken when the answer could not be dealt with, so the host retries it.
func AgentTitleResult(ctx context.Context, runner *anorak_model.AgentRunner, id int64, res *agent.TitleResult) (err error) {
	if (res.Title == "") == (res.Error == "") || res.Error != "" && !agent.ValidTitleError(res.Error) || len(res.Title) > agent.MaxTitleInput {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "a title result has a title or one of the error codes")
	}
	job, has, err := db.GetByID[anorak_model.AgentTitleJob](ctx, id)
	if err != nil {
		return err
	}
	if !has || job.RunnerID != runner.ID || job.ClaimGen != res.ClaimGen {
		return errTitleFenced
	}
	until := job.ClaimedUntil // the host's slot holds the same
	defer func() {
		if err == nil || errors.Is(err, errTitleFenced) {
			releaseTitleSlot(ctx, runner.ID, until)
		}
	}()
	if job.State != anorak_model.TitleJobPending || job.ClaimedUntil < time.Now().UnixMilli() {
		return errTitleFenced
	}
	if res.Title != "" {
		task, has, err := db.GetByID[anorak_model.AgentTask](ctx, job.TaskID)
		if err != nil {
			return err
		}
		if !has {
			return setTitleClaim(ctx, job, "state = ?", anorak_model.TitleJobSkipped)
		}
		repo, err := repo_model.GetRepositoryByID(ctx, task.RepoID)
		if err != nil {
			return err
		}
		request, err := titleJobText(ctx, repo, task)
		if err != nil {
			return err
		}
		if title := agent.CleanAutoTitle(res.Title, request); title != "" {
			// claim and slot held past the journal write, so neither the sweep nor another host takes the claim, nor
			// another job the slot, meanwhile
			held := time.Now().Add(titleApplyWithin).UnixMilli()
			if err := setTitleClaim(ctx, job, "claimed_until = ?", held); err != nil {
				return err
			}
			if _, err := db.Exec(ctx, "UPDATE `anorak_agent_runner` SET title_claim_until = ? WHERE id = ? AND title_claim_until = ?", held, runner.ID, until); err != nil {
				return err
			}
			until = held
			return applyTitleJob(ctx, repo, task.Index, job, title)
		}
	}
	if res.Error == agent.TitleErrorBusy {
		return setTitleClaim(ctx, job, "runner_id = 0, claimed_until = ?", time.Now().Add(titleBusyAfter).UnixMilli())
	}
	// state before tries: MySQL sets columns left to right
	if err := setTitleClaim(ctx, job, "state = CASE WHEN tries + 1 >= ? THEN ? ELSE state END, tries = tries + 1, runner_id = 0, claimed_until = ?",
		maxTitleTries, anorak_model.TitleJobGaveUp, time.Now().Add(titleRetryAfter).UnixMilli()); err != nil {
		return err
	}
	// the agent's title, held for the job, needn't wait for more tries; one held after this read waits for the sweep
	if current, has, err := db.GetByID[anorak_model.AgentTitleJob](ctx, job.ID); err != nil || !has || current.AgentTitle == "" {
		return err
	}
	return applyHeldTitle(ctx, job)
}

// setTitleClaim sets the job's columns while the claim it was read with is still live, fenced when it is not.
func setTitleClaim(ctx context.Context, job *anorak_model.AgentTitleJob, set string, args ...any) error {
	query := append([]any{"UPDATE `anorak_agent_title_job` SET " + set + " WHERE id = ? AND claim_gen = ? AND runner_id = ? AND state = ? AND claimed_until >= ?"}, args...)
	took, err := affected(db.Exec(ctx, append(query, job.ID, job.ClaimGen, job.RunnerID, anorak_model.TitleJobPending, time.Now().UnixMilli())...))
	if err == nil && !took {
		err = errTitleFenced
	}
	return err
}

// mayHoldAgentTitle reports whether the agent's title should wait on the task's pending title job instead of renaming
// the task, as a host that runs the job may still bring the job's own, which comes first: the turn's host lists the
// extension and makes titles for the task's engine, the driver has a subscription sign-in there, and the job's hold
// hasn't passed. It changes nothing: the turn's projection keeps the title on the job, once the turn is written.
func mayHoldAgentTitle(ctx context.Context, runnerID int64, task *anorak_model.AgentTask) (bool, error) {
	if _, ok := titleModels[task.Engine]; !ok || !task.AutoTitle || task.TitleLocked || task.Damaged {
		return false, nil
	}
	runner, has, err := db.GetByID[anorak_model.AgentRunner](ctx, runnerID)
	if err != nil || !has || !slices.Contains(runner.Capabilities.Extensions, agent.ExtensionTaskTitles) {
		return false, err
	}
	signedIn, err := db.Exist[anorak_model.AgentConnection](ctx, builder.Eq{
		"owner_id": task.DriverID, "runner_id": runnerID, "engine": task.Engine, "login": agent.LoginSubscription, "status": anorak_model.ConnectionConnected,
	})
	if err != nil || !signedIn {
		return false, err
	}
	return db.Exist[anorak_model.AgentTitleJob](ctx, builder.And(builder.Eq{"task_id": task.ID, "state": anorak_model.TitleJobPending}, builder.Gt{"hold_until": time.Now().UnixMilli()}))
}

// keepHeldTitle keeps the agent's held title on the task's title job, in the projection of its turn, the latest one
// winning; a job that ended without a title still takes it, for the sweep to apply.
func keepHeldTitle(ctx context.Context, taskID int64, title string) error {
	_, err := db.GetEngine(ctx).Table(new(anorak_model.AgentTitleJob)).Where(builder.Eq{"task_id": taskID}).And(builder.Neq{"state": anorak_model.TitleJobDone}).
		Update(map[string]any{"agent_title": title})
	return err
}

// heldReleasable reports whether the job's held title applies now: the job ended without a title, or it is unclaimed
// and either its hold passed or a claim of it lapsed or failed. Such a job is never claimed again.
func heldReleasable(job *anorak_model.AgentTitleJob, now int64) bool {
	if job.AgentTitle == "" {
		return false
	}
	return job.State == anorak_model.TitleJobGaveUp || job.State == anorak_model.TitleJobSkipped ||
		job.State == anorak_model.TitleJobPending && (job.RunnerID == 0 || job.ClaimedUntil < now) && (job.HoldUntil <= now || job.Tries > 0)
}

// applyHeldTitle renames the task with the agent's title its job held, as a system task.renamed, while the job's held
// title applies and the task is still named from its instruction, and ends the job: done when it renamed the task,
// skipped otherwise. Only the title it found is cleared, so one held meanwhile isn't lost.
func applyHeldTitle(ctx context.Context, job *anorak_model.AgentTitleJob) error {
	task, has, err := db.GetByID[anorak_model.AgentTask](ctx, job.TaskID)
	if err != nil {
		return err
	}
	end, found := anorak_model.TitleJobSkipped, ""
	if has {
		repo, err := repo_model.GetRepositoryByID(ctx, task.RepoID)
		if err != nil {
			return err
		}
		id := digestID("task.renamed.agent", strconv.FormatInt(job.ID, 10))
		_, err = appendAgentTask(ctx, repo, task.Index, func(task *anorak_model.AgentTask) (*writePlan, error) {
			current, has, err := db.GetByID[anorak_model.AgentTitleJob](ctx, job.ID)
			if err != nil || task == nil || !has || !heldReleasable(current, time.Now().UnixMilli()) {
				return &writePlan{done: true}, err
			}
			found = current.AgentTitle
			if _, has, err := anorak_model.GetAgentEventByKey(ctx, task.ID, id); err != nil || has {
				end = anorak_model.TitleJobDone
				return &writePlan{done: true}, err
			}
			if !titleStillWanted(task, current) {
				return &writePlan{done: true}, nil
			}
			end = anorak_model.TitleJobDone
			return systemRenamePlan(ctx, task, id, current.AgentTitle)
		})
		if errors.Is(err, errAgentsDamaged) {
			end, err = anorak_model.TitleJobSkipped, nil
		}
		if err != nil {
			return err
		}
		if end == anorak_model.TitleJobDone {
			syncTaskIssueIfDue(ctx, repo, task.Index)
		}
		if found == "" {
			return nil
		}
	}
	// projecting the rename may have ended it already
	query, args := "UPDATE `anorak_agent_title_job` SET agent_title = '', state = CASE WHEN state = ? THEN state ELSE ? END WHERE id = ?", []any{anorak_model.TitleJobDone, end, job.ID}
	if found != "" {
		query, args = query+" AND agent_title = ?", append(args, found)
	}
	_, err = db.Exec(ctx, append([]any{query}, args...)...)
	return err
}

// systemRenamePlan writes title as the task's system task.renamed under id, sanitized.
func systemRenamePlan(ctx context.Context, task *anorak_model.AgentTask, id, title string) (*writePlan, error) {
	sanitizer, err := newTaskSanitizer(ctx, task)
	if err != nil {
		return nil, err
	}
	data, _ := json.Marshal(agent.TaskRenamed{Title: title})
	if data, _, err = sanitizer.SanitizeData(data, true); err != nil {
		return nil, err
	}
	return &writePlan{events: []agent.Envelope{{ID: id, Kind: agent.KindTaskRenamed, Actor: agent.Actor{Type: agent.ActorSystem}, Data: data}}}, nil
}

// applyTitleJob writes the job's title as a system task.renamed, under the journal lock, only while the task is still
// named from its instruction; projecting it marks the job done. Otherwise the job ends without a title.
func applyTitleJob(ctx context.Context, repo *repo_model.Repository, index int64, job *anorak_model.AgentTitleJob, title string) error {
	id := digestID("task.renamed", strconv.FormatInt(job.ID, 10))
	end := anorak_model.TitleJobDone
	_, err := appendAgentTask(ctx, repo, index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		current, has, err := db.GetByID[anorak_model.AgentTitleJob](ctx, job.ID)
		if err != nil {
			return nil, err
		}
		if task == nil || !has || current.State != anorak_model.TitleJobPending || current.ClaimGen != job.ClaimGen || current.RunnerID != job.RunnerID ||
			current.ClaimedUntil < time.Now().UnixMilli() {
			return nil, errTitleFenced
		}
		if _, has, err := anorak_model.GetAgentEventByKey(ctx, task.ID, id); err != nil || has {
			return &writePlan{done: true}, err
		}
		if !titleStillWanted(task, current) {
			end = anorak_model.TitleJobSkipped
			return &writePlan{done: true}, nil
		}
		return systemRenamePlan(ctx, task, id, title)
	})
	if errors.Is(err, errAgentsDamaged) {
		end, err = anorak_model.TitleJobSkipped, nil
	}
	if err != nil {
		return err
	}
	if end == anorak_model.TitleJobDone {
		syncTaskIssueIfDue(ctx, repo, index)
	}
	// projecting the rename already did, unless its projection is left to catch-up
	_, err = db.GetEngine(ctx).Table(job).Where(builder.Eq{"id": job.ID, "claim_gen": job.ClaimGen, "state": anorak_model.TitleJobPending}).Update(map[string]any{"state": end})
	return err
}

// finishTitleJob ends the task's pending title job when it is renamed, by a person or by the job itself, in the
// projection of the rename.
func finishTitleJob(ctx context.Context, taskID int64) error {
	_, err := db.GetEngine(ctx).Table(new(anorak_model.AgentTitleJob)).Where(builder.Eq{"task_id": taskID, "state": anorak_model.TitleJobPending}).
		Update(map[string]any{"state": anorak_model.TitleJobDone})
	return err
}

var registerSweepAgentTitleJobsTask = func() error {
	return cron.RegisterTask("anorak_title_jobs_sweep", &cron.BaseConfig{Enabled: true, Schedule: "@every 1m"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error {
			return SweepAgentTitleJobs(ctx)
		})
}

// SweepAgentTitleJobs counts a try for each claim that lapsed with no result and gives it back, gives up jobs out of
// tries, and ends those whose task was renamed or damaged meanwhile. A lapsed host slot needs nothing: it is free once
// its time passed.
func SweepAgentTitleJobs(ctx context.Context) error {
	e := db.GetEngine(ctx)
	if _, err := e.Exec("UPDATE `anorak_agent_title_job` SET tries = tries + 1, runner_id = 0, claimed_until = 0 WHERE state = ? AND runner_id <> 0 AND claimed_until < ?",
		anorak_model.TitleJobPending, time.Now().UnixMilli()); err != nil {
		return err
	}
	if _, err := e.Exec("UPDATE `anorak_agent_title_job` SET state = ? WHERE state = ? AND tries >= ?", anorak_model.TitleJobGaveUp, anorak_model.TitleJobPending, maxTitleTries); err != nil {
		return err
	}
	// a held agent title applies once its job isn't worth waiting for: the hold passed or a claim lapsed with nothing
	// claimed now, or the job ended without a title
	var held []*anorak_model.AgentTitleJob
	now := time.Now().UnixMilli()
	if err := e.Where(builder.Neq{"agent_title": ""}).And(builder.Or(
		builder.In("state", anorak_model.TitleJobGaveUp, anorak_model.TitleJobSkipped),
		builder.And(builder.Eq{"state": anorak_model.TitleJobPending, "runner_id": 0}, builder.Or(builder.Lt{"hold_until": now}, builder.Gt{"tries": 0})),
	)).Find(&held); err != nil {
		return err
	}
	for _, job := range held {
		if err := applyHeldTitle(ctx, job); err != nil {
			log.Error("%s agents held title of task %d: %v", logPrefix, job.TaskID, err)
		}
	}
	if _, err := e.Exec("UPDATE `anorak_agent_title_job` SET state = ? WHERE state = ? AND runner_id = 0 AND EXISTS (SELECT 1 FROM `anorak_agent_task` t WHERE t.id = `anorak_agent_title_job`.task_id AND (t.title_locked = ? OR t.damaged = ? OR t.title <> `anorak_agent_title_job`.from_title))",
		anorak_model.TitleJobSkipped, anorak_model.TitleJobPending, true, true); err != nil {
		return err
	}
	// a task whose job a crash or a failed insert lost after its commit: every task since the first job has one, and one
	// created in the last minute may be mid-command
	var lost []*anorak_model.AgentTask
	if err := e.Where("auto_title = ? AND title_locked = ? AND damaged = ? AND created_unix < ?", true, false, false, time.Now().Add(-time.Minute).Unix()).
		And("id > (SELECT MIN(task_id) FROM `anorak_agent_title_job` WHERE legacy = ?)", false).
		And("NOT EXISTS (SELECT 1 FROM `anorak_agent_title_job` j WHERE j.task_id = `anorak_agent_task`.id)").Find(&lost); err != nil {
		return err
	}
	for _, task := range lost {
		createTitleJob(ctx, task, task.Title, true, task.Title)
	}
	return nil
}
