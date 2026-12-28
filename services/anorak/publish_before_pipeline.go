// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	webhook_module "gitea.dev/modules/webhook"
	"gitea.dev/services/convert"
)

// A pipeline before each push (rule 18): a pipeline whose file starts on before_publishing decides each attempt, its
// nodes running as their when-no-starter person, as any run no person started.

// BeforePipeline is a pipeline before each push.
const BeforePipeline = "pipeline"

// Why a pipeline's attempt is held.
const (
	heldPipelineMissing   = "pipeline_missing"
	heldPipelineOff       = "pipeline_off"
	heldPipelineBroken    = "pipeline_broken"
	heldPipelineFailed    = "pipeline_failed"
	heldPipelineCancelled = "pipeline_cancelled"
	heldPipelineTimeout   = "pipeline_timeout"
	heldPipelineLoop      = "pipeline_loop"
)

const (
	beforePipelineTimeout = 24 * time.Hour // approvals can wait
	maxMovedStreak        = 3
	maxStreakMoves        = 20 // pushes one run may make between two checks
	publishMoveKeep       = 30 * 24 * time.Hour
)

// insertBeforePipelineRun records a pipeline's run and attaches it to its attempt in one transaction; tests replace it.
var insertBeforePipelineRun = insertRun

// beginBeforePipelineRun starts a recorded run's file, its Actions run held for approval; tests replace it.
var beginBeforePipelineRun = beginRun

// approveBeforePipelineRun lets a begun run's Actions run go, as the Actions user; tests replace it.
var approveBeforePipelineRun = func(ctx context.Context, repo *repo_model.Repository, run *anorak_model.Run) error {
	return ApproveRun(ctx, repo, user_model.NewActionsUser(), run)
}

// readBeforePipelineFile is a pipeline file at a commit of its repository; tests replace it.
var readBeforePipelineFile = ReadPipelineSource

// startsBeforePublishing reports whether the start rule has the before_publishing event.
func startsBeforePublishing(t *anorak_model.Trigger) bool {
	return slices.ContainsFunc(t.Events, func(e *anorak_model.EventConfig) bool { return e.Type == BeforePublishingEvent })
}

// pipelineProblem is why the start rule can't run before a push now, as a held reason and its message; none when it can.
func pipelineProblem(ctx context.Context, t *anorak_model.Trigger) (reason, message string, _ error) {
	if !startsBeforePublishing(t) {
		return heldPipelineMissing, fmt.Sprintf("The pipeline %s no longer starts Before publishing: pick one again in Change", t.File), nil
	}
	if !t.Enabled || t.OffReason != "" {
		return heldPipelineOff, fmt.Sprintf("The pipeline %s is switched off: switch it on in its Starts on page", t.File), nil
	}
	ciRepo, err := repo_model.GetRepositoryByID(ctx, t.CIRepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return heldPipelineMissing, fmt.Sprintf("The pipeline repository of %s is gone: pick a pipeline again in Change", t.File), nil
	} else if err != nil {
		return "", "", err
	}
	broken := func(why string) (string, string, error) {
		return heldPipelineBroken, cutUTF8(util.SanitizeCredentialURLs(fmt.Sprintf("The pipeline %s can't be read: %s", t.File, why)), maxBeforeReason), nil
	}
	sha, err := ResolveCIRef(ctx, ciRepo, t.CIRefType, t.CIRef)
	if err != nil {
		return broken(err.Error())
	}
	content, err := readBeforePipelineFile(ctx, ciRepo, sha, t.File)
	if err != nil {
		return broken(err.Error())
	}
	if r := StartRuleOf(t.File, content); len(r.Problems) > 0 {
		return broken(r.Problems[0])
	}
	return "", "", nil
}

// errBeforeTriggerGone is a picked pipeline whose start rule no longer exists.
var errBeforeTriggerGone = errors.New("the picked pipeline is gone")

// beforePipelineTrigger is the row's start rule, errBeforeTriggerGone when it is gone: a rule whose row was made again is found by its
// pipeline repository and file, and the row is brought up to date with what it finds while the choice is the same.
func beforePipelineTrigger(ctx context.Context, row *anorak_model.Publish) (*anorak_model.Trigger, error) {
	t, err := anorak_model.GetTrigger(ctx, row.RepoID, row.BeforeTriggerID)
	if err != nil && !errors.Is(err, util.ErrNotExist) {
		return nil, err
	}
	if err != nil || !t.IsFileOwned() || t.CIRepoID != row.BeforePipelineRepoID {
		list, err := anorak_model.ListTriggers(ctx, row.RepoID)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(list, func(t *anorak_model.Trigger) bool {
			return t.IsFileOwned() && t.CIRepoID == row.BeforePipelineRepoID && t.File == row.BeforePipelineFile
		})
		if i < 0 {
			return nil, errBeforeTriggerGone
		}
		t = list[i]
	}
	if t.ID != row.BeforeTriggerID || t.File != row.BeforePipelineFile {
		if _, err := db.GetEngine(ctx).ID(row.ID).Where("before_seq = ?", row.BeforeSeq).Cols("before_trigger_id", "before_pipeline_file").
			Update(&anorak_model.Publish{BeforeTriggerID: t.ID, BeforePipelineFile: t.File}); err != nil {
			return nil, err
		}
		row.BeforeTriggerID, row.BeforePipelineFile = t.ID, t.File
	}
	return t, nil
}

// checkBeforePipeline reads a pipeline choice as it would be saved: one of the repository's start rules that starts
// Before publishing and can run now.
func checkBeforePipeline(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, opt *api.PublishBeforePushOption) (*anorak_model.Publish, error) {
	t, err := anorak_model.GetTrigger(ctx, repo.ID, opt.Trigger)
	if err != nil && !errors.Is(err, util.ErrNotExist) {
		return nil, err
	}
	readable := false
	if err == nil && t.IsFileOwned() {
		if readable, err = canReadPipelineRepo(ctx, doer, repo, t.CIRepoID); err != nil {
			return nil, err
		}
	}
	if !readable { // a pipeline repository doer can't read is no choice of theirs, and isn't named to them
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "this repository has no pipeline %d", opt.Trigger)
	}
	reason, message, err := pipelineProblem(ctx, t)
	if err != nil {
		return nil, err
	} else if reason != "" {
		return nil, agentErr(http.StatusConflict, reason, "%s", message)
	}
	if !actionsOn(ctx, repo) {
		return nil, agentErr(http.StatusConflict, heldActionsOff, "the pipeline runs as Actions runs: turn on Actions for this repository first, under Settings → Repository")
	}
	return &anorak_model.Publish{BeforeKind: BeforePipeline, BeforeTriggerID: t.ID, BeforePipelineRepoID: t.CIRepoID, BeforePipelineFile: t.File}, nil
}

// BeforePushPipelines is the repository's pipelines that start Before publishing, as the Before each push field offers
// them: those that can't run now say why.
func BeforePushPipelines(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) ([]api.PublishBeforePipeline, error) {
	if err := publishAdmin(ctx, doer, repo); err != nil {
		return nil, err
	}
	list, err := anorak_model.ListTriggers(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	out := []api.PublishBeforePipeline{}
	for _, t := range list {
		if !t.IsFileOwned() || !startsBeforePublishing(t) {
			continue
		}
		if ok, err := canReadPipelineRepo(ctx, doer, repo, t.CIRepoID); err != nil {
			return nil, err
		} else if !ok {
			continue
		}
		p, err := beforePipelineInfo(ctx, repo, t)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// canReadPipelineRepo is whether doer can read the code of the pipeline repository ciRepoID that repo uses.
func canReadPipelineRepo(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, ciRepoID int64) (bool, error) {
	if ciRepoID == repo.ID {
		return true, nil
	}
	ci, err := repo_model.GetRepositoryByID(ctx, ciRepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, ci, doer)
	if err != nil {
		return false, err
	}
	return perm.CanRead(unit_model.TypeCode), nil
}

// beforePipelineInfo is a start rule as the publish state and the picker show it.
func beforePipelineInfo(ctx context.Context, repo *repo_model.Repository, t *anorak_model.Trigger) (api.PublishBeforePipeline, error) {
	p := api.PublishBeforePipeline{ID: t.ID, Name: t.Name, File: t.File}
	q := url.Values{"file": {t.File}}
	if ciRepo, err := repo_model.GetRepositoryByID(ctx, t.CIRepoID); err == nil {
		p.CIRepo = ciRepo.FullName()
		if ciRepo.ID != repo.ID {
			q.Set("ci", ciRepo.FullName())
		}
	} else if !repo_model.IsErrRepoNotExist(err) {
		return p, err
	}
	p.URL = repo.Link() + "/pipelines?" + q.Encode()
	_, message, err := pipelineProblem(ctx, t)
	p.Problem = message
	return p, err
}

// beforePublishingPayload is a before_publishing event: where the commit goes and the attempt it decides, with the tags
// a first push's attempt takes along.
func beforePublishingPayload(ctx context.Context, row *anorak_model.Publish, repo *repo_model.Repository, a *anorak_model.PublishAttempt) payloadFunc {
	return sync.OnceValues(func() (*EventPayload, error) {
		type tag struct {
			Name   string `json:"name"`
			Object string `json:"object"`
			Commit string `json:"commit"`
		}
		tags := []tag{}
		if len(a.Covers) > 0 {
			objects := make([]string, 0, len(a.Covers))
			for _, object := range a.Covers {
				objects = append(objects, object)
			}
			commits, err := peelCommits(ctx, repo, objects)
			if err != nil {
				return nil, err
			}
			for _, ref := range slices.Sorted(maps.Keys(a.Covers)) {
				tags = append(tags, tag{Name: refShortName(ref), Object: a.Covers[ref], Commit: commits[a.Covers[ref]]})
			}
		}
		payload, err := json.Marshal(map[string]any{
			"ref": a.Ref, "ref_name": refShortName(a.Ref), "commit": a.CommitSHA, "object": a.Object, "commit_count": a.CommitCount,
			"host": row.Host, "base_url": row.BaseURL, "owner": row.Owner, "name": row.Name, "attempt": a.AttemptKey, "tags": tags,
			"repository": convert.ToRepo(ctx, repo, access_model.Permission{AccessMode: perm_model.AccessModeNone}),
		})
		if err != nil {
			return nil, err
		}
		title := fmt.Sprintf("%s %s to %s", beforeWorkflowRef, refShortName(a.Ref), hostWord(row.Host))
		return &EventPayload{HookEvent: webhook_module.HookEventType(BeforePublishingEvent), TriggerEvent: BeforePublishingEvent, Title: title, JSON: string(payload)}, nil
	})
}

// carriedStreak is how many attempts in a row before this one moved the branch with their own pipeline run: every move
// since the last attempt's run started, in order, was that run's and led from its commit to this one. A person's push,
// another run's or a new choice starts over; no move at all is Check again on the same commit.
func (g *beforeGate) carriedStreak(ctx context.Context, ref, object string, prev *anorak_model.PublishAttempt) (streak int, run int64, _ error) {
	if prev == nil || prev.Seq != g.row.BeforeSeq || !strings.HasPrefix(ref, "refs/heads/") {
		return 0, 0, nil
	}
	moves, err := anorak_model.PublishMovesAfter(ctx, g.repo.ID, ref, prev.MoveMark, maxStreakMoves+1)
	if err != nil {
		return 0, 0, err
	}
	if len(moves) == 0 {
		return util.Iif(prev.Object == object, prev.MovedStreak, 0), prev.PipelineRun, nil
	}
	if prev.PipelineRun == 0 || len(moves) > maxStreakMoves {
		return 0, 0, nil
	}
	at := prev.CommitSHA
	for _, m := range moves {
		if m.OldSHA != at {
			return 0, 0, nil
		}
		if by, err := moveRun(ctx, m, ref); err != nil || by != prev.PipelineRun {
			return 0, 0, err
		}
		at = m.NewSHA
	}
	if at != object {
		return 0, 0, nil
	}
	return prev.MovedStreak + 1, prev.PipelineRun, nil
}

// moveRun is the Anorak run whose job made the move, known for sure: its token pushed, or its push or merge tool did.
func moveRun(ctx context.Context, m *anorak_model.PublishMove, ref string) (int64, error) {
	if m.Run != 0 {
		return m.Run, nil
	}
	c, err := anorak_model.FindDoneNodeToolCall(ctx, m.RepoID, m.PusherID, ref, m.OldSHA, m.NewSHA)
	if err != nil || c == nil {
		return 0, err
	}
	return c.RunID, nil
}

// startPipeline runs the picked pipeline on a reserved attempt: its run is recorded and attached in one transaction,
// begun held for approval, marked begun on the attempt, then let go. What stops it holds the attempt with the reason.
func (g *beforeGate) startPipeline(ctx context.Context, a, prev *anorak_model.PublishAttempt, hold func(reason, format string, args ...any) error) error {
	mark, err := anorak_model.LastPublishMoveID(ctx, g.repo.ID, a.Ref)
	if err != nil {
		return err
	}
	streak, lastRun, err := g.carriedStreak(ctx, a.Ref, a.Object, prev)
	if err != nil {
		return err
	}
	if _, err := db.GetEngine(ctx).ID(a.ID).Where("attempt_key = ?", a.AttemptKey).Cols("moved_streak", "move_mark").
		Update(&anorak_model.PublishAttempt{MovedStreak: streak, MoveMark: mark}); err != nil {
		return err
	}
	a.MovedStreak, a.MoveMark = streak, mark
	if streak >= maxMovedStreak {
		_, err := setAttempt(ctx, a, []string{attemptStarting}, &anorak_model.PublishAttempt{
			State: attemptHeld, Reason: heldPipelineLoop, PipelineRun: lastRun,
			Message: fmt.Sprintf("The pipeline moved %s in its last %d checks: look at what it pushed, then Check again or Push anyway", refShortName(a.Ref), maxMovedStreak),
		}, "state", "reason", "message", "pipeline_run")
		return err
	}
	t, err := beforePipelineTrigger(ctx, g.row)
	if errors.Is(err, errBeforeTriggerGone) {
		return hold(heldPipelineMissing, "The pipeline %s is gone: pick one again in Change", g.row.BeforePipelineFile)
	} else if err != nil {
		return err
	}
	reason, message, err := pipelineProblem(ctx, t)
	if err != nil {
		return err
	} else if reason != "" {
		return hold(reason, "%s", message)
	}
	if !actionsOn(ctx, g.repo) {
		return hold(heldActionsOff, "The pipeline runs as Actions runs, and Actions is off for this repository")
	}
	ciRepos, err := ListVisiblePipelineRepos(ctx, g.repo)
	if err != nil {
		return err
	}
	req := &RunRequest{Ref: git.RefName(a.Ref), CommitSHA: a.CommitSHA, NoStatus: true, NeedApproval: true, Payload: beforePublishingPayload(ctx, g.row, g.repo, a)}
	if fillRequest(ctx, req, g.repo, t, BeforePublishingEvent, ciRepos) {
		return hold(heldPipelineOff, "The pipeline %s is switched off: %s", t.File, req.Err.Error())
	}
	req.CancelOlder = false // each attempt waits for its own run
	req.History = eventHistory(req, &matchEvent{typ: BeforePublishingEvent, ref: req.Ref, sha: req.CommitSHA, noStatus: true})

	if _, err := req.Payload(); err != nil { // built once, before the transaction: it reads with its own connections
		return hold(heldCantStart, "The pipeline's run couldn't start: %s", cutUTF8(util.SanitizeCredentialURLs(err.Error()), maxBeforeReason))
	}
	var run *anorak_model.Run
	err = db.WithTx(ctx, func(ctx context.Context) error {
		var err error
		if run, err = insertBeforePipelineRun(ctx, req); err != nil {
			return err
		}
		n, err := db.GetEngine(ctx).ID(a.ID).Where("attempt_key = ? AND state = ? AND seq = ?", a.AttemptKey, attemptStarting, g.row.BeforeSeq).
			Cols("state", "pipeline_run").Update(&anorak_model.PublishAttempt{State: attemptRunning, PipelineRun: run.ID})
		if err == nil && n == 0 {
			err = errNotReserved
		}
		return err
	})
	if errors.Is(err, errNotReserved) {
		return nil
	} else if err != nil {
		return hold(heldCantStart, "The pipeline's run couldn't start: %s", cutUTF8(util.SanitizeCredentialURLs(err.Error()), maxBeforeReason))
	}
	a.State, a.PipelineRun = attemptRunning, run.ID
	// a save or Stop publishing that came after the reservation: the run is cancelled before it begins
	still, err := db.GetEngine(ctx).ID(g.row.ID).Where("before_seq = ? AND state <> ?", g.row.BeforeSeq, publishStopping).Exist(new(anorak_model.Publish))
	if err != nil {
		return err
	}
	if !still {
		if _, err := setAttempt(ctx, a, []string{attemptRunning}, &anorak_model.PublishAttempt{}, "state"); err != nil {
			return err
		}
		return cancelRun(ctx, run.ID, "publishing changed meanwhile", false, false)
	}
	beginBeforePipelineRun(ctx, req, run)
	// begun once: the sweep starts over only a run that never got here
	begun, err := db.GetEngine(ctx).ID(a.ID).Where("attempt_key = ? AND state = ? AND pipeline_run = ? AND begun = ?", a.AttemptKey, attemptRunning, run.ID, false).
		Cols("begun").Update(&anorak_model.PublishAttempt{Begun: true})
	if err != nil {
		return err
	} else if begun == 0 {
		return cancelRun(ctx, run.ID, "publishing moved on before it began", false, false)
	}
	current, err := anorak_model.GetRun(ctx, run.ID)
	if err != nil {
		return err
	}
	return approveBeforePipelineRun(ctx, g.repo, current)
}

// beforePipelineEnded decides the attempt a finished run of its pipeline was running: only the picked pipeline's run
// for the attempt, never a re-run or another run.
func beforePipelineEnded(ctx context.Context, run *anorak_model.Run) {
	if run.TriggerEvent != BeforePublishingEvent || !run.Status.IsDone() {
		return
	}
	a := &anorak_model.PublishAttempt{}
	has, err := db.GetEngine(ctx).Where("repo_id = ? AND pipeline_run = ? AND state = ?", run.RepoID, run.ID, attemptRunning).Get(a)
	if err != nil || !has {
		if err != nil {
			log.Error("%s attempt of pipeline run %d: %v", logPrefix, run.ID, err)
		}
		return
	}
	if err := endPipelineAttempt(ctx, a, run); err != nil {
		log.Error("%s end attempt of pipeline run %d: %v", logPrefix, run.ID, err)
	}
}

// endPipelineAttempt saves how the attempt's pipeline run ended, nil for a run that is gone, and wakes the pusher.
func endPipelineAttempt(ctx context.Context, a *anorak_model.PublishAttempt, run *anorak_model.Run) error {
	next := &anorak_model.PublishAttempt{State: attemptHeld, Reason: heldPipelineFailed}
	switch {
	case run == nil:
		next.Message = "The pipeline's run is gone: it was deleted"
	case run.Status == anorak_model.RunSuccess:
		next = &anorak_model.PublishAttempt{State: attemptPassed, Approved: a.Object, ApprovedTags: a.Covers}
	case run.Status == anorak_model.RunCancelled:
		next.Reason, next.Message = heldPipelineCancelled, "The pipeline's run was cancelled"
		if run.Message != "" {
			next.Message += ": " + cutUTF8(util.SanitizeCredentialURLs(run.Message), maxBeforeReason)
		}
	default:
		next.Message = "The pipeline's run failed"
		if run.Message != "" {
			next.Message += ": " + cutUTF8(util.SanitizeCredentialURLs(run.Message), maxBeforeReason)
		}
	}
	n, err := db.GetEngine(ctx).ID(a.ID).Where("attempt_key = ? AND state = ? AND pipeline_run = ?", a.AttemptKey, attemptRunning, a.PipelineRun).
		Cols("state", "reason", "message", "approved", "approved_tags").Update(next)
	if err != nil || n == 0 {
		return err
	}
	row, has, err := anorak_model.GetPublish(ctx, a.RepoID)
	if err != nil || !has {
		return err
	}
	wakePublish(ctx, row)
	return nil
}

// sweepPipelineAttempt ends what a missed notification, a restart or a stuck run left of a pipeline's attempt: a start
// that never began starts over, a begun run not let go is let go again, a run done or gone ends the attempt, and one
// past its 24 hours is held, then cancelled.
func sweepPipelineAttempt(ctx context.Context, row *anorak_model.Publish, a *anorak_model.PublishAttempt, now timeutil.TimeStamp) error {
	stalled := a.StartedUnix+timeutil.TimeStamp(beforeStartSlack.Seconds()) < now
	if a.State == attemptStarting || a.PipelineRun == 0 {
		if !stalled {
			return nil
		}
		ok, err := setAttempt(ctx, a, []string{attemptStarting}, &anorak_model.PublishAttempt{State: attemptRetry}, "state")
		if err == nil && ok {
			wakePublish(ctx, row)
		}
		return err
	}
	run, err := anorak_model.GetRun(ctx, a.PipelineRun)
	if errors.Is(err, util.ErrNotExist) {
		run = nil
	} else if err != nil {
		return err
	}
	switch {
	case run == nil || run.Status.IsDone():
		return endPipelineAttempt(ctx, a, run)
	case a.Deadline < now:
		n, err := db.GetEngine(ctx).ID(a.ID).Where("attempt_key = ? AND state = ? AND pipeline_run = ?", a.AttemptKey, attemptRunning, a.PipelineRun).
			Cols("state", "reason", "message").Update(&anorak_model.PublishAttempt{State: attemptHeld, Reason: heldPipelineTimeout, Message: "The pipeline didn't finish in 24 hours"})
		if err != nil || n == 0 {
			return err
		}
		wakePublish(ctx, row)
		return cancelRun(ctx, run.ID, "it didn't finish in 24 hours", false, false)
	case !a.Begun && stalled:
		n, err := db.GetEngine(ctx).ID(a.ID).Where("attempt_key = ? AND state = ? AND pipeline_run = ? AND begun = ?", a.AttemptKey, attemptRunning, a.PipelineRun, false).
			Cols("state", "pipeline_run").Update(&anorak_model.PublishAttempt{State: attemptRetry})
		if err != nil || n == 0 {
			return err
		}
		if err := cancelRun(ctx, run.ID, "it didn't begin: publishing starts it over", false, false); err != nil {
			return err
		}
		wakePublish(ctx, row)
	case a.Begun && stalled:
		repo, err := repo_model.GetRepositoryByID(ctx, a.RepoID)
		if err != nil {
			return err
		}
		return approveBeforePipelineRun(ctx, repo, run) // a restart between the begin mark and the approval
	}
	return nil
}

// stopAttemptRun cancels the run deciding an attempt that no longer waits for it.
func stopAttemptRun(ctx context.Context, repoID int64, a *anorak_model.PublishAttempt) {
	if a.ActionRunID != 0 {
		cancelActionRun(ctx, a.ActionRunID, repoID)
	}
	if a.PipelineRun != 0 {
		if err := cancelRun(ctx, a.PipelineRun, "publishing no longer waits for it", false, false); err != nil {
			log.Error("%s cancel pipeline run %d: %v", logPrefix, a.PipelineRun, err)
		}
	}
	if a.TaskIndex != 0 || a.ActionRunID == 0 && a.PipelineRun == 0 { // also a task made before a crash kept it from attaching
		stopAttemptTask(ctx, repoID, a)
	}
}

// RecordPublishMoves records, as a push lands, the updates of the branches of a repository published with a pipeline
// before each push, and the run whose job pushed them when its token did.
func RecordPublishMoves(ctx context.Context, repoID, pusherID int64, extDoerData string, refs []git.RefName, olds, news []string) {
	row, has, err := anorak_model.GetPublish(ctx, repoID)
	if err != nil {
		log.Error("%s record moves of repo %d: %v", logPrefix, repoID, err)
		return
	} else if !has || row.BeforeKind != BeforePipeline {
		return
	}
	var run int64
	if pusherID == user_model.ActionsUserID {
		doer, err := user_model.GetDoerPermissionUser(ctx, pusherID, extDoerData)
		if err == nil {
			_, run, err = eventStarter(ctx, doer)
		}
		if err != nil && !errors.Is(err, util.ErrNotExist) {
			log.Error("%s run of a push to repo %d: %v", logPrefix, repoID, err)
		}
	}
	for i, ref := range refs {
		if !ref.IsBranch() || i >= len(olds) || i >= len(news) || git.IsEmptyCommitID(olds[i]) || git.IsEmptyCommitID(news[i]) {
			continue
		}
		m := &anorak_model.PublishMove{RepoID: repoID, RefHash: anorak_model.PublishRefHash(ref.String()), OldSHA: olds[i], NewSHA: news[i], PusherID: pusherID, Run: run}
		if err := db.Insert(ctx, m); err != nil {
			log.Error("%s record move of %s in repo %d: %v", logPrefix, ref, repoID, err)
		}
	}
}

// pipelineRunURL is the page of the pipeline run deciding an attempt, empty for none.
func pipelineRunURL(repo *repo_model.Repository, a *anorak_model.PublishAttempt) string {
	if a.PipelineRun == 0 {
		return ""
	}
	return RunLink(repo, a.PipelineRun)
}

// beforePipelineState is the row's pipeline as the publish state shows it.
func beforePipelineState(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, row *anorak_model.Publish) (*api.PublishBeforePipeline, error) {
	t, err := beforePipelineTrigger(ctx, row)
	if errors.Is(err, errBeforeTriggerGone) {
		return &api.PublishBeforePipeline{
			ID: row.BeforeTriggerID, Name: fileStem(row.BeforePipelineFile), File: row.BeforePipelineFile,
			Problem: fmt.Sprintf("The pipeline %s is gone: pick one again in Change", row.BeforePipelineFile),
		}, nil
	} else if err != nil {
		return nil, err
	}
	if ok, err := canReadPipelineRepo(ctx, doer, repo, t.CIRepoID); err != nil {
		return nil, err
	} else if !ok { // another admin picked it from a pipeline repository doer can't read: no repository, link or details
		reason, _, err := pipelineProblem(ctx, t)
		return &api.PublishBeforePipeline{ID: t.ID, Name: t.Name, File: t.File, Problem: util.Iif(reason != "", "It can't run now", "")}, err
	}
	p, err := beforePipelineInfo(ctx, repo, t)
	return &p, err
}

// dropOldPublishMoves forgets moves no attempt looks back to.
func dropOldPublishMoves(ctx context.Context) error {
	return anorak_model.DropOldPublishMoves(ctx, timeutil.TimeStampNow()-timeutil.TimeStamp(publishMoveKeep.Seconds()))
}
