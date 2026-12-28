// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	webhook_module "gitea.dev/modules/webhook"
	actions_service "gitea.dev/services/actions"

	"go.yaml.in/yaml/v4"
	"xorm.io/builder"
)

// Before each push (issue 1674, epic rule 18): a repository admin picks an
// agent that reads each commit about to go out and answers yes or no. Each branch or tag gets one attempt at a time,
// pinned to its commit; the host gets only what an attempt approved.

// What runs before each push.
const (
	BeforeNothing = ""
	BeforeAgent   = "agent"

	BeforeModeCheck   = "check"   // the agent only answers yes or no
	BeforeModeCommits = "commits" // and, for a branch, may add commits that land on it first
)

// An attempt's state.
const (
	attemptStarting = anorak_model.PublishAttemptStateStarting
	attemptRunning  = anorak_model.PublishAttemptStateRunning
	attemptPassed   = "passed"
	attemptHeld     = anorak_model.PublishAttemptStateHeld
	attemptRetry    = anorak_model.PublishAttemptStateRetry
)

// Why an attempt is held.
const (
	heldSaidNo     = "said_no"
	heldRunFailed  = "run_failed"
	heldCantStart  = "cant_start"
	heldRunsAs     = "runs_as"
	heldActionsOff = "actions_off"
)

// What an admin let go.
const (
	decisionSkipped      = "skipped"
	decisionPushedAnyway = "pushed_anyway"
)

const (
	beforeTimeout     = 20 * time.Minute // the agent node's own default
	beforeStartSlack  = 10 * time.Minute // a job waits this long for the runner before the attempt holds
	maxBeforePrompt   = 8000
	maxBeforeReason   = 2000
	beforeLogCommits  = 50
	beforeLogPaths    = 200
	beforeJobID       = "check"
	beforeOKOutput    = "ok"
	beforeWorkflowRef = "Before publishing"

	beforeEvent webhook_module.HookEventType = "workflow_dispatch" // posts no commit status
)

var (
	errBeforeKind   = agentErr(http.StatusUnprocessableEntity, "invalid", "before each push is nothing, agent or pipeline")
	errBeforeMode   = agentErr(http.StatusUnprocessableEntity, "invalid", "the agent's mode is check or commits")
	errBeforePrompt = agentErr(http.StatusUnprocessableEntity, "invalid", "the agent's prompt is 1 to %d characters", maxBeforePrompt)
	errStaleAttempt = agentErr(http.StatusConflict, "stale", "this attempt changed meanwhile: the card shows it now")
	errNotRunning   = agentErr(http.StatusConflict, "not_running", "the agent isn't running on that commit any more")
	errNotHeld      = agentErr(http.StatusConflict, "not_held", "that push isn't held any more")
	errNotReserved  = errors.New("publishing moved on before the attempt started")
)

// checkBeforeRunsAs checks the person the agent runs as may run its model here; tests replace it.
var checkBeforeRunsAs = CheckNodeActor

// beforeEngines is the engines of the repository's agent host for a person; tests replace it.
var beforeEngines = RepoAgentEngines

// readBeforeAnswer is the agent's answer in a finished run; tests replace it.
var readBeforeAnswer = beforeAnswer

// startBeforeRun starts Anorak's own Actions run of the agent for an attempt, held for approval; tests replace it.
var startBeforeRun = insertBeforeRun

// beforeModel is the row's agent model.
func beforeModel(row *anorak_model.Publish) agent.AIModel {
	return agent.AIModel{Engine: row.BeforeEngine, Model: row.BeforeModel, Effort: row.BeforeEffort}
}

// actionsOn reports whether Actions runs in the repository, where the agent's run lives.
func actionsOn(ctx context.Context, repo *repo_model.Repository) bool {
	return !unit_model.TypeActions.UnitGlobalDisabled() && repo.UnitEnabled(ctx, unit_model.TypeActions)
}

// checkBeforePush reads a before-push choice as the doer would save it: the agent's model must run for them on the
// repository's agent host, and Actions must be on, since the agent runs as an Actions run.
func checkBeforePush(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, opt *api.PublishBeforePushOption) (*anorak_model.Publish, error) {
	c := &anorak_model.Publish{}
	if opt == nil {
		return c, nil
	}
	switch opt.Kind {
	case "", "nothing":
		return c, nil
	case BeforeAgent:
	case BeforePipeline:
		return checkBeforePipeline(ctx, doer, repo, opt)
	default:
		return nil, errBeforeKind
	}
	if opt.Mode != "" && opt.Mode != BeforeModeCheck && opt.Mode != BeforeModeCommits {
		return nil, errBeforeMode
	}
	prompt := strings.TrimSpace(opt.Prompt)
	if prompt == "" || utf8.RuneCountInString(prompt) > maxBeforePrompt {
		return nil, errBeforePrompt
	}
	engines, err := beforeEngines(ctx, repo, doer)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(engines, func(e RepoEngine) bool { return e.Name == opt.Engine })
	if i < 0 {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "the repository's agent host has no engine %q for you", opt.Engine)
	}
	e := engines[i]
	efforts := e.Efforts
	if opt.Model != "" {
		j := slices.IndexFunc(e.Models, func(m ModelChoice) bool { return m.ID == opt.Model })
		if j < 0 {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s has no model %q", e.Name, opt.Model)
		}
		efforts = e.Models[j].Efforts
	}
	if opt.Effort != "" && !slices.Contains(efforts, opt.Effort) {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "that model takes no effort %q", opt.Effort)
	}
	c.BeforeKind, c.BeforeEngine, c.BeforeModel, c.BeforeEffort, c.BeforePrompt, c.BeforeMode = BeforeAgent, opt.Engine, opt.Model, opt.Effort, prompt, util.IfZero(opt.Mode, BeforeModeCheck)
	if err := checkBeforeRunsAs(ctx, doer, repo, beforeModel(c)); err != nil {
		if runAs, ok := errors.AsType[*NodeRunAsError](err); ok {
			return nil, agentErr(http.StatusConflict, heldRunsAs, "%s", runAs.Message)
		}
		return nil, err
	}
	if !actionsOn(ctx, repo) {
		return nil, agentErr(http.StatusConflict, heldActionsOff, "the agent runs as an Actions run: turn on Actions for this repository first, under Settings → Repository")
	}
	return c, nil
}

// beforeOptionSame reports whether opt is the row's choice as it stands, read as checkBeforePush reads it.
func beforeOptionSame(row *anorak_model.Publish, opt *api.PublishBeforePushOption) bool {
	if opt.Kind == "" || opt.Kind == "nothing" {
		return row.BeforeKind == BeforeNothing
	}
	if opt.Kind == BeforePipeline {
		return row.BeforeKind == BeforePipeline && opt.Trigger == row.BeforeTriggerID
	}
	return opt.Kind == row.BeforeKind && opt.Engine == row.BeforeEngine && opt.Model == row.BeforeModel && opt.Effort == row.BeforeEffort &&
		strings.TrimSpace(opt.Prompt) == row.BeforePrompt && util.IfZero(opt.Mode, BeforeModeCheck) == row.BeforeMode
}

// BeforeEngine is an engine the agent before each push can run on, for the person saving it.
type BeforeEngine struct {
	Name     string        `json:"name"`
	SignedIn bool          `json:"signed_in"`
	Models   []ModelChoice `json:"models"`
	Efforts  []string      `json:"efforts"`
}

// BeforePushEngines is the engines of the repository's agent host for doer, as the Before each push field offers them.
func BeforePushEngines(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) ([]BeforeEngine, error) {
	if err := publishAdmin(ctx, doer, repo); err != nil {
		return nil, err
	}
	engines, err := beforeEngines(ctx, repo, doer)
	if err != nil {
		return nil, err
	}
	out := make([]BeforeEngine, 0, len(engines))
	for _, e := range engines {
		out = append(out, BeforeEngine{Name: e.Name, SignedIn: e.SignedIn, Models: e.Models, Efforts: e.Efforts})
	}
	return out, nil
}

// sameBeforePush reports whether two rows have the same choice.
func sameBeforePush(a, b *anorak_model.Publish) bool {
	return a.BeforeKind == b.BeforeKind && a.BeforeEngine == b.BeforeEngine && a.BeforeModel == b.BeforeModel &&
		a.BeforeEffort == b.BeforeEffort && a.BeforePrompt == b.BeforePrompt && a.BeforeMode == b.BeforeMode &&
		a.BeforeTriggerID == b.BeforeTriggerID && a.BeforePipelineRepoID == b.BeforePipelineRepoID
}

var beforeCols = []string{
	"before_kind", "before_engine", "before_model", "before_effort", "before_prompt", "before_mode", "before_run_as", "before_seq",
	"before_trigger_id", "before_pipeline_repo_id", "before_pipeline_file",
}

// saveBeforePush saves a checked choice on the row as the doer's, unless it is the one there and not a takeover: then
// nothing changes, so a Change of only the sync keeps who it runs as. A new one stops the running attempts and drops
// the held ones; what was approved still goes.
func saveBeforePush(ctx context.Context, doer *user_model.User, row, c *anorak_model.Publish, takeOver bool) error {
	if sameBeforePush(row, c) && (!takeOver || c.BeforeKind == BeforeNothing) {
		return nil
	}
	next := *c
	if next.BeforeKind == BeforeAgent { // a pipeline runs as nobody's sign-in
		next.BeforeRunAs = doer.ID
	}
	next.BeforeSeq = row.BeforeSeq + 1
	n, err := db.GetEngine(ctx).ID(row.ID).Where("before_seq = ? AND state <> ?", row.BeforeSeq, publishStopping).Cols(beforeCols...).Update(&next)
	if err != nil {
		return err
	} else if n == 0 {
		return agentErr(http.StatusConflict, "busy", "publishing changed meanwhile: look again")
	}
	return dropAttempts(ctx, row.RepoID, takeOver, next.BeforeSeq)
}

// dropAttempts stops the repository's starting and running attempts and drops the held ones, but not those of choice
// seq or a later one (0: none is kept); on a takeover the holds for who it runs as become a retry, so the new person's
// attempt starts even when only Push now pushes.
func dropAttempts(ctx context.Context, repoID int64, takeOver bool, seq int64) error {
	attempts, err := anorak_model.ListPublishAttempts(ctx, repoID)
	if err != nil {
		return err
	}
	for _, a := range attempts {
		next := ""
		switch {
		case seq > 0 && a.Seq >= seq: // the pusher started it under this choice, or a later one, already
			continue
		case a.State == attemptStarting || a.State == attemptRunning:
		case a.State == attemptHeld && takeOver && a.Reason == heldRunsAs:
			next = attemptRetry
		case a.State == attemptHeld:
		default:
			continue
		}
		if err := withAttemptLock(ctx, a, func() error { // after a landing in flight, which leaves it passed
			ok, err := setAttempt(ctx, a, []string{a.State}, &anorak_model.PublishAttempt{State: next}, "state", "reason", "message")
			if err == nil && ok && (a.State == attemptStarting || a.State == attemptRunning) {
				stopAttemptRun(ctx, repoID, a)
			}
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// setAttempt updates the attempt's cols while it is still that attempt in one of states.
func setAttempt(ctx context.Context, a *anorak_model.PublishAttempt, states []string, next *anorak_model.PublishAttempt, cols ...string) (bool, error) {
	n, err := db.GetEngine(ctx).ID(a.ID).Where(builder.Eq{"attempt_key": a.AttemptKey}.And(builder.In("state", states))).Cols(cols...).Update(next)
	return n == 1, err
}

// SetBeforePush sets what runs before each push of the published repository, as the doer's; the same choice again
// changes nothing (rule 18).
func SetBeforePush(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, opt api.PublishBeforePushOption) (*api.PublishState, error) {
	return setBeforePush(ctx, doer, repo, &opt, false)
}

// TakeOverBeforePush has the agent run as the doer from now on, with the choice as it is: Run it as me, for when the
// person it ran as can't any more (rule 18).
func TakeOverBeforePush(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) (*api.PublishState, error) {
	return setBeforePush(ctx, doer, repo, nil, true)
}

func setBeforePush(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, opt *api.PublishBeforePushOption, takeOver bool) (*api.PublishState, error) {
	if err := publishAdmin(ctx, doer, repo); err != nil {
		return nil, err
	}
	row, has, err := anorak_model.GetPublish(ctx, repo.ID)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, errNotPublished
	} else if row.State == publishStopping {
		return nil, errPublishStopping
	}
	if takeOver {
		if row.BeforeKind != BeforeAgent {
			return nil, agentErr(http.StatusConflict, "not_needed", "no agent runs before each push: nothing to take over")
		}
		opt = &api.PublishBeforePushOption{Kind: row.BeforeKind, Engine: row.BeforeEngine, Model: row.BeforeModel, Effort: row.BeforeEffort, Prompt: row.BeforePrompt, Mode: row.BeforeMode}
	} else if beforeOptionSame(row, opt) { // changes nothing, so it needs nothing of the doer's
		return GetPublishState(ctx, doer, repo)
	}
	c, err := checkBeforePush(ctx, doer, repo, opt)
	if err != nil {
		return nil, err
	}
	if err := saveBeforePush(ctx, doer, row, c, takeOver); err != nil {
		return nil, err
	}
	wakePublish(ctx, row)
	return GetPublishState(ctx, doer, repo)
}

// wakePublish has the pusher look again after an attempt moved; in "only when I press Push now" it sends only what was
// approved and starts only the retries asked for.
func wakePublish(ctx context.Context, row *anorak_model.Publish) {
	next := &anorak_model.Publish{PushWanted: true, ApprovedOnly: row.Sync == PublishSyncManual}
	cols := []string{"push_wanted"}
	if next.ApprovedOnly {
		cols = append(cols, "approved_only")
	}
	// a Push now meanwhile keeps its full push: approved_only only goes on when nothing waited yet
	var cond builder.Cond = builder.Neq{"state": publishStopping}
	if next.ApprovedOnly {
		cond = cond.And(builder.Eq{"push_wanted": false})
	}
	if n, err := db.GetEngine(ctx).ID(row.ID).Where(cond).Cols(cols...).Update(next); err != nil {
		log.Error("%s wake publish of repo %d: %v", logPrefix, row.RepoID, err)
		return
	} else if n == 0 && next.ApprovedOnly {
		if _, err := db.GetEngine(ctx).ID(row.ID).Where("state <> ?", publishStopping).Cols("push_wanted").Update(&anorak_model.Publish{PushWanted: true}); err != nil {
			log.Error("%s wake publish of repo %d: %v", logPrefix, row.RepoID, err)
			return
		}
	}
	enqueuePublish(row.RepoID)
}

// attemptAction finds the attempt an admin pressed a button on: the ref's, while it is still that attempt.
func attemptAction(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, opt api.PublishAttemptOption) (*anorak_model.Publish, *anorak_model.PublishAttempt, error) {
	if err := publishAdmin(ctx, doer, repo); err != nil {
		return nil, nil, err
	}
	row, has, err := anorak_model.GetPublish(ctx, repo.ID)
	if err != nil {
		return nil, nil, err
	} else if !has {
		return nil, nil, errNotPublished
	} else if row.State == publishStopping {
		return nil, nil, errPublishStopping
	}
	a, has, err := anorak_model.GetPublishAttempt(ctx, repo.ID, opt.Ref)
	if err != nil {
		return nil, nil, err
	} else if !has || a.AttemptKey != opt.Attempt || opt.Attempt == "" {
		return nil, nil, errStaleAttempt
	}
	return row, a, nil
}

// letThrough passes the attempt's commit, as the admin decided; nothing else of the ref's.
func letThrough(a *anorak_model.PublishAttempt, doer *user_model.User, decision string) *anorak_model.PublishAttempt {
	return &anorak_model.PublishAttempt{
		State: attemptPassed, Approved: a.Object, ApprovedTags: a.Covers, Decision: decision, DecidedBy: doer.ID, DecidedUnix: timeutil.TimeStampNow(),
	}
}

var letThroughCols = []string{"state", "approved", "approved_tags", "decision", "decided_by", "decided_unix"}

// SkipAttempt lets the commit an agent is checking go without its answer, for that attempt only.
func SkipAttempt(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, opt api.PublishAttemptOption) (*api.PublishState, error) {
	row, a, err := attemptAction(ctx, doer, repo, opt)
	if err != nil {
		return nil, err
	}
	if a.State != attemptStarting && a.State != attemptRunning {
		return nil, errNotRunning
	}
	ok, release, err := globallock.TryLock(ctx, anorak_model.PublishAttemptLockKey(a.ID))
	if err != nil {
		return nil, err
	} else if !ok { // never the checked commit alone while the agent's commits land on top of it
		return nil, agentErr(http.StatusConflict, "busy", "the agent's commits are landing right now: look again in a moment")
	}
	defer release()
	if has, err := db.GetEngine(ctx).ID(a.ID).Get(a); err != nil {
		return nil, err
	} else if !has || a.AttemptKey != opt.Attempt {
		return nil, errStaleAttempt
	} else if a.Landing != "" {
		return nil, errNotRunning
	}
	if ok, err := setAttempt(ctx, a, []string{attemptStarting, attemptRunning}, letThrough(a, doer, decisionSkipped), letThroughCols...); err != nil {
		return nil, err
	} else if !ok {
		return nil, errStaleAttempt
	}
	stopAttemptRun(ctx, repo.ID, a)
	wakePublish(ctx, row)
	return GetPublishState(ctx, doer, repo)
}

// PushAnyway lets a held commit go, for that attempt only: the next commit gets its own.
func PushAnyway(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, opt api.PublishAttemptOption) (*api.PublishState, error) {
	row, a, err := attemptAction(ctx, doer, repo, opt)
	if err != nil {
		return nil, err
	}
	if a.State != attemptHeld {
		return nil, errNotHeld
	}
	if ok, err := setAttempt(ctx, a, []string{attemptHeld}, letThrough(a, doer, decisionPushedAnyway), append(letThroughCols, "moved_streak")...); err != nil {
		return nil, err
	} else if !ok {
		return nil, errStaleAttempt
	}
	wakePublish(ctx, row)
	return GetPublishState(ctx, doer, repo)
}

// CheckAgain starts a new attempt on a held commit, also when only Push now pushes.
func CheckAgain(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, opt api.PublishAttemptOption) (*api.PublishState, error) {
	row, a, err := attemptAction(ctx, doer, repo, opt)
	if err != nil {
		return nil, err
	}
	if a.State != attemptHeld {
		return nil, errNotHeld
	}
	if ok, err := setAttempt(ctx, a, []string{attemptHeld}, &anorak_model.PublishAttempt{State: attemptRetry}, "state", "moved_streak"); err != nil {
		return nil, err
	} else if !ok {
		return nil, errStaleAttempt
	}
	wakePublish(ctx, row)
	return GetPublishState(ctx, doer, repo)
}

// beforeGate is the before-push step inside one push (rule 18's order: after the pause, before the public check).
type beforeGate struct {
	row          *anorak_model.Publish
	repo         *repo_model.Repository
	ours         map[string]localRef
	theirs       map[string]remoteRef
	theirCommits map[string]string
	attempts     map[string]*anorak_model.PublishAttempt
	host         string // owner/name on the host, for the agent's prompt
	more         bool   // a ref moved on past what this push sends for it: its next attempt starts on the next pass
}

// theirCommit is the commit the host's ref is at, empty when it has none or Anorak doesn't know it.
func (g *beforeGate) theirCommit(ref string) string {
	if r := g.theirs[ref]; r.object != "" {
		return g.theirCommits[r.peeled]
	}
	return ""
}

// onHost reports whether the host has object at ref already, or a later commit of the branch.
func (g *beforeGate) onHost(ctx context.Context, ref, object string) (bool, error) {
	r := g.theirs[ref]
	if r.object == "" {
		return false, nil
	} else if r.object == object || strings.HasPrefix(ref, "refs/tags/") {
		return r.object == object, nil
	}
	hc := g.theirCommit(ref)
	if hc == "" {
		return false, nil
	}
	return isAncestorCommit(ctx, g.repo, object, hc)
}

// sendable reports whether an approved object can still go to ref: a fast-forward of the host's branch still in
// Anorak's history, or a tag the host lacks that still points there.
func (g *beforeGate) sendable(ctx context.Context, ref, object string) (bool, error) {
	mine := g.ours[ref]
	if strings.HasPrefix(ref, "refs/tags/") {
		return mine.object == object && g.theirs[ref].object == "", nil
	}
	if in, err := isAncestorCommit(ctx, g.repo, object, mine.commit); err != nil || !in {
		return false, err
	}
	if hc := g.theirCommit(ref); hc != "" {
		return isAncestorCommit(ctx, g.repo, hc, object)
	}
	return g.theirs[ref].object == "", nil
}

// filter turns the refspecs a push would send without the step into what goes now: approved objects only, starting
// attempts on what changed. Refs it holds back don't hold back the others.
func (g *beforeGate) filter(ctx context.Context, refspecs []string) ([]string, error) {
	refs := make([]string, 0, len(refspecs))
	for _, rs := range refspecs {
		_, ref, _ := strings.Cut(rs, ":")
		refs = append(refs, ref)
	}
	// branches first: a tag a first push's attempt covers goes with its branch
	slices.SortStableFunc(refs, func(a, b string) int {
		return util.Iif(strings.HasPrefix(a, "refs/heads/"), 0, 1) - util.Iif(strings.HasPrefix(b, "refs/heads/"), 0, 1)
	})
	firstPush := !hasBranches(g.theirs)
	var out []string
	covered := map[string]bool{} // tags a running first-push attempt holds, or an approved one sends
	send := func(ref, object string) { out = append(out, object+":"+ref) }
	for _, ref := range refs {
		mine := g.ours[ref]
		a := g.attempts[ref]
		if a != nil && a.Seq != g.row.BeforeSeq && slices.Contains([]string{attemptStarting, attemptRunning, attemptHeld}, a.State) {
			if err := dropStaleAttempt(ctx, g.repo.ID, a); err != nil {
				return nil, err
			}
		}
		isTag := strings.HasPrefix(ref, "refs/tags/")
		if isTag && covered[ref] {
			continue
		}
		if isTag && a == nil {
			if object, ok := g.coveringApproval(ref); ok {
				if object == mine.object {
					send(ref, object)
				}
				if object == mine.object || g.coveringRunning(ref, mine.object) {
					continue
				}
			} else if g.coveringRunning(ref, mine.object) {
				continue
			}
		}
		if a != nil && a.Approved != "" {
			sent, err := g.onHost(ctx, ref, a.Approved)
			if err != nil {
				return nil, err
			}
			if sent && a.Sent != a.Approved {
				if err := markSent(ctx, a, a.Approved); err != nil {
					return nil, err
				}
			}
			if !sent {
				ok, err := g.sendable(ctx, ref, a.Approved)
				if err != nil {
					return nil, err
				}
				if ok {
					send(ref, a.Approved)
					for _, tag := range slices.Sorted(maps.Keys(a.ApprovedTags)) {
						if object := a.ApprovedTags[tag]; g.ours[tag].object == object && g.theirs[tag].object == "" && !g.ownAttempt(tag) {
							covered[tag] = true
							send(tag, object)
						}
					}
					g.more = g.more || mine.object != a.Approved && !(g.row.ApprovedOnly && g.row.Sync == PublishSyncManual)
					continue
				}
				if _, err := setAttempt(ctx, a, []string{a.State}, &anorak_model.PublishAttempt{}, "approved", "approved_tags"); err != nil {
					return nil, err
				}
				a.Approved = ""
			}
		}
		if a != nil {
			switch a.State {
			case attemptStarting, attemptRunning:
				continue
			case attemptHeld:
				if a.Object == mine.object {
					continue
				}
			case attemptRetry:
				in := a.Object == mine.object
				if !in && !isTag {
					var err error
					if in, err = isAncestorCommit(ctx, g.repo, a.Object, mine.commit); err != nil {
						return nil, err
					}
				}
				if in {
					commits, err := peelCommits(ctx, g.repo, []string{a.Object})
					if err != nil {
						return nil, err
					}
					if err := g.start(ctx, ref, a.Object, commits[a.Object], nil, a); err != nil {
						return nil, err
					}
					continue
				}
			case attemptPassed:
				if a.Object == mine.object || a.Landed != "" && a.Landed == mine.object { // the agent's own commits start none
					continue
				}
			}
		}
		if g.row.ApprovedOnly && g.row.Sync == PublishSyncManual {
			continue
		}
		var covers map[string]string
		if firstPush && ref == "refs/heads/"+g.repo.DefaultBranch {
			var err error
			if covers, err = g.tagsIn(ctx, mine.commit); err != nil {
				return nil, err
			}
		}
		if err := g.start(ctx, ref, mine.object, mine.commit, covers, a); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// markSent records that the host has the attempt's approved object, so the card stops saying it waits to go.
func markSent(ctx context.Context, a *anorak_model.PublishAttempt, object string) error {
	_, err := db.GetEngine(ctx).ID(a.ID).Where("approved = ?", object).Cols("sent").Update(&anorak_model.PublishAttempt{Sent: object})
	a.Sent = object
	return err
}

// sentApproved records, after a push, the approved objects it sent.
func (g *beforeGate) sentApproved(ctx context.Context, refspecs []string) error {
	for _, rs := range refspecs {
		object, ref, _ := strings.Cut(rs, ":")
		if a := g.attempts[ref]; a != nil && a.Approved == object {
			if err := markSent(ctx, a, object); err != nil {
				return err
			}
		}
	}
	return nil
}

// coveringApproval is the object a passed first-push attempt approved for the tag, if one did.
func (g *beforeGate) coveringApproval(tag string) (string, bool) {
	for _, a := range g.attempts {
		if object, ok := a.ApprovedTags[tag]; ok {
			return object, true
		}
	}
	return "", false
}

// coveringRunning reports whether a running first-push attempt covers the tag at object.
func (g *beforeGate) coveringRunning(tag, object string) bool {
	for _, a := range g.attempts {
		if (a.State == attemptStarting || a.State == attemptRunning) && a.Covers[tag] == object {
			return true
		}
	}
	return false
}

// tagsIn is the tags the publish sends whose commits are in commit's history: a first push's attempt covers them.
func (g *beforeGate) tagsIn(ctx context.Context, commit string) (map[string]string, error) {
	covers := map[string]string{}
	for ref, r := range g.ours {
		if !strings.HasPrefix(ref, "refs/tags/") || r.commit == "" || g.theirs[ref].object != "" || g.ownAttempt(ref) {
			continue
		}
		in, err := isAncestorCommit(ctx, g.repo, r.commit, commit)
		if err != nil {
			return nil, err
		}
		if in {
			covers[ref] = r.object
		}
	}
	return covers, nil
}

// ownAttempt reports whether the tag has an attempt of its own that isn't done: a branch's attempt never decides it.
func (g *beforeGate) ownAttempt(tag string) bool {
	a := g.attempts[tag]
	return a != nil && slices.Contains([]string{attemptStarting, attemptRunning, attemptHeld, attemptRetry}, a.State)
}

func hasBranches(theirs map[string]remoteRef) bool {
	for ref := range theirs {
		if strings.HasPrefix(ref, "refs/heads/") {
			return true
		}
	}
	return false
}

// dropStaleAttempt ends an attempt of an earlier choice that a racing save left behind.
func dropStaleAttempt(ctx context.Context, repoID int64, a *anorak_model.PublishAttempt) error {
	err := withAttemptLock(ctx, a, func() error {
		ok, err := setAttempt(ctx, a, []string{a.State}, &anorak_model.PublishAttempt{}, "state", "reason", "message")
		if err == nil && ok && a.State != attemptHeld {
			stopAttemptRun(ctx, repoID, a)
		}
		return err
	})
	a.State = ""
	return err
}

// start reserves an attempt on object at ref while the push still holds its claim and the choice is the one it read,
// then starts the agent's run, attaches it and approves it as the person it runs as. What stops it holds the attempt
// with the reason; a run that can't attach any more is cancelled before it is approved.
func (g *beforeGate) start(ctx context.Context, ref, object, commit string, covers map[string]string, prev *anorak_model.PublishAttempt) error {
	hc := g.theirCommit(ref)
	count, err := newCommitCount(ctx, g.repo, hc, commit)
	if err != nil {
		return err
	}
	now := timeutil.TimeStampNow()
	a := &anorak_model.PublishAttempt{
		RepoID: g.repo.ID, RefHash: anorak_model.PublishRefHash(ref), Ref: ref, AttemptKey: util.CryptoRandomString(32), Object: object, CommitSHA: commit,
		Covers: covers, State: attemptStarting, Seq: g.row.BeforeSeq, CommitCount: count, StartedUnix: now,
		Deadline: now + timeutil.TimeStamp(attemptTimeout(g.row, ref).Seconds()),
	}
	if prev != nil {
		a.ID, a.Approved, a.ApprovedTags = prev.ID, prev.Approved, prev.ApprovedTags
	}
	err = db.WithTx(ctx, func(ctx context.Context) error {
		held, err := db.GetEngine(ctx).ID(g.row.ID).Where("state = ? AND claimed_unix = ? AND before_seq = ?", publishPushing, g.row.ClaimedUnix, g.row.BeforeSeq).
			Exist(new(anorak_model.Publish))
		if err != nil {
			return err
		} else if !held {
			return errNotReserved
		}
		if prev == nil {
			return db.Insert(ctx, a)
		}
		// as read: an admin's Skip, Push anyway or Check again meanwhile wins, and the next pass looks again
		n, err := db.GetEngine(ctx).ID(prev.ID).Where("attempt_key = ? AND state = ? AND approved = ?", prev.AttemptKey, prev.State, prev.Approved).AllCols().Update(a)
		if err == nil && n == 0 {
			err = errNotReserved
		}
		return err
	})
	if errors.Is(err, errNotReserved) {
		return nil
	} else if err != nil {
		return err
	}
	g.attempts[ref] = a

	hold := func(reason, format string, args ...any) error {
		_, err := setAttempt(ctx, a, []string{attemptStarting}, &anorak_model.PublishAttempt{State: attemptHeld, Reason: reason, Message: fmt.Sprintf(format, args...)}, "state", "reason", "message")
		return err
	}
	if g.row.BeforeKind == BeforePipeline {
		return g.startPipeline(ctx, a, prev, hold)
	}
	runAs, err := publishPublisher(ctx, g.repo, g.row.BeforeRunAs)
	if errors.Is(err, errPublisherGone) {
		return hold(heldRunsAs, "The person the agent runs as can no longer sign in to Anorak or isn't an admin of this repository: another admin presses Run it as me")
	} else if err != nil {
		return err
	}
	if err := checkBeforeRunsAs(ctx, runAs, g.repo, beforeModel(g.row)); err != nil {
		if runAsErr, ok := errors.AsType[*NodeRunAsError](err); ok {
			return hold(heldRunsAs, "%s", runAsErr.Message)
		}
		return err
	}
	if taskMode(g.row, ref) {
		return g.startTask(ctx, a, runAs, hc, count, hold)
	}
	if !actionsOn(ctx, g.repo) {
		return hold(heldActionsOff, "The agent runs as an Actions run, and Actions is off for this repository")
	}
	prompt, err := g.prompt(ctx, ref, object, commit, hc, count)
	if err != nil {
		return err
	}
	workflow, err := beforeWorkflow(g.row, prompt)
	if err != nil {
		return err
	}
	name := refShortName(ref)
	runID, err := startBeforeRun(ctx, g.repo, runAs, ref, commit, fmt.Sprintf("%s %s to %s", beforeWorkflowRef, name, hostWord(g.row.Host)), workflow)
	if err != nil {
		return hold(heldCantStart, "The agent's run couldn't start: %s", cutUTF8(util.SanitizeCredentialURLs(err.Error()), maxBeforeReason))
	}
	attached, err := db.GetEngine(ctx).ID(a.ID).Where("attempt_key = ? AND state = ? AND seq = ?", a.AttemptKey, attemptStarting, g.row.BeforeSeq).
		Cols("state", "action_run_id").Update(&anorak_model.PublishAttempt{State: attemptRunning, ActionRunID: runID})
	if err != nil || attached == 0 {
		cancelActionRun(ctx, runID, g.repo.ID)
		return err
	}
	a.State, a.ActionRunID = attemptRunning, runID
	// a save or Stop publishing that came after the reservation: the run is cancelled before anyone could approve it
	still, err := db.GetEngine(ctx).ID(g.row.ID).Where("before_seq = ? AND state <> ?", g.row.BeforeSeq, publishStopping).Exist(new(anorak_model.Publish))
	if err != nil {
		return err
	}
	if !still {
		cancelActionRun(ctx, runID, g.repo.ID)
		_, err := setAttempt(ctx, a, []string{attemptRunning}, &anorak_model.PublishAttempt{}, "state")
		return err
	}
	if err := approveBeforeRun(ctx, g.repo, runAs, runID); err != nil {
		cancelActionRun(ctx, runID, g.repo.ID)
		_, err := setAttempt(ctx, a, []string{attemptRunning}, &anorak_model.PublishAttempt{
			State: attemptHeld, Reason: heldCantStart, Message: "The agent's run couldn't start: " + cutUTF8(util.SanitizeCredentialURLs(err.Error()), maxBeforeReason),
		}, "state", "reason", "message")
		return err
	}
	return nil
}

// approveBeforeRun lets the attached run go as the person it runs as, and checks that it was they who approved it.
var approveBeforeRun = func(ctx context.Context, repo *repo_model.Repository, runAs *user_model.User, runID int64) error {
	if _, err := actions_service.ApproveRuns(ctx, repo, runAs, []int64{runID}); err != nil {
		return err
	}
	run, err := actions_model.GetRunByRepoAndID(ctx, repo.ID, runID)
	if err != nil {
		return err
	}
	if run.NeedApproval || run.ApprovedBy != runAs.ID {
		return errors.New("it wasn't approved as the person it runs as")
	}
	return nil
}

// refShortName is the branch or tag name of a full ref.
func refShortName(ref string) string { return git.RefName(ref).ShortName() }

// newCommitCount is how many commits commit brings beyond the host's, at most what rev-list counts.
func newCommitCount(ctx context.Context, repo *repo_model.Repository, hostCommit, commit string) (int, error) {
	cmd := gitcmd.NewCommand("rev-list", "--count").AddDynamicArguments(commit)
	if hostCommit != "" {
		cmd.AddDynamicArguments("^" + hostCommit)
	}
	out, _, err := cmd.WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return 0, err
	}
	var n int
	if _, err := fmt.Sscan(strings.TrimSpace(out), &n); err != nil {
		return 0, err
	}
	return n, nil
}

// prompt is what the agent is told: where the commit goes, what it brings, and the admin's own prompt.
func (g *beforeGate) prompt(ctx context.Context, ref, object, commit, hostCommit string, count int) (string, error) {
	commits, paths, err := g.changes(ctx, commit, hostCommit)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	what := "branch " + refShortName(ref)
	if strings.HasPrefix(ref, "refs/tags/") {
		what = "tag " + refShortName(ref)
		if object != commit {
			what += " (annotated, object " + object + ")"
		}
	}
	fmt.Fprintf(&b, "Anorak is about to push %s of this repository to %s, %s, at commit %s.\n", what, hostWord(g.row.Host), g.host, commit)
	if hostCommit == "" {
		fmt.Fprintf(&b, "%s doesn't have it yet: this sends %d commit(s).\n", hostWord(g.row.Host), count)
	} else {
		fmt.Fprintf(&b, "%s has %s; this sends %d new commit(s).\n", hostWord(g.row.Host), hostCommit, count)
	}
	if commits != "" {
		fmt.Fprintf(&b, "\nThe newest of them:\n%s\n", commits)
	}
	if paths != "" {
		fmt.Fprintf(&b, "\nFiles they change:\n%s\n", paths)
	}
	b.WriteString("\nThe folder holds the code at that commit. Do what the repository admin asks below, then answer ok true to let the push go, or ok false to hold it back, with your reason.\n\n")
	b.WriteString(g.row.BeforePrompt)
	return b.String(), nil
}

// changes is the newest commits' subjects that commit brings beyond the host's, and the files they change, at most
// beforeLogCommits and beforeLogPaths lines.
func (g *beforeGate) changes(ctx context.Context, commit, hostCommit string) (commits, paths string, err error) {
	logCmd := gitcmd.NewCommand("log", "--no-decorate", "--format=%h %s").AddOptionFormat("--max-count=%d", beforeLogCommits).AddDynamicArguments(commit)
	if hostCommit != "" {
		logCmd.AddDynamicArguments("^" + hostCommit)
	}
	if commits, _, err = logCmd.WithRepo(g.repo).RunStdString(ctx); err != nil {
		return "", "", err
	}
	if hostCommit != "" {
		if paths, _, err = gitcmd.NewCommand("diff", "--name-status", "--no-renames").AddDynamicArguments(hostCommit, commit).WithRepo(g.repo).RunStdString(ctx); err != nil {
			return "", "", err
		}
		if lines := strings.Split(strings.TrimSpace(paths), "\n"); len(lines) > beforeLogPaths {
			paths = strings.Join(lines[:beforeLogPaths], "\n") + fmt.Sprintf("\n… and %d more", len(lines)-beforeLogPaths)
		}
	}
	return strings.TrimSpace(commits), strings.TrimSpace(paths), nil
}

// attemptTimeout is how long an attempt on ref may take: a pipeline's approvals, an agent's task or its check.
func attemptTimeout(row *anorak_model.Publish, ref string) time.Duration {
	switch {
	case row.BeforeKind == BeforePipeline:
		return beforePipelineTimeout
	case taskMode(row, ref):
		return beforeTaskTimeout
	}
	return beforeTimeout + beforeStartSlack
}

// noExpressions keeps text from being read as an Actions expression: ${{ becomes an expression whose value is ${{.
func noExpressions(s string) string {
	return strings.ReplaceAll(s, "${{", "${{ '${{' }}")
}

// beforeWorkflow is the one-job workflow of the agent's run: its model, the prompt, ok and a reason back, failing on no.
func beforeWorkflow(row *anorak_model.Publish, prompt string) ([]byte, error) {
	type step struct {
		Uses string            `yaml:"uses"`
		With map[string]string `yaml:"with"`
	}
	type job struct {
		Name   string `yaml:"name"`
		RunsOn string `yaml:"runs-on"`
		Steps  []step `yaml:"steps"`
	}
	with := map[string]string{
		"engine": noExpressions(row.BeforeEngine), "prompt": noExpressions(prompt), "outputs": beforeOKOutput + ": boolean",
		"explain": "true", "fail-if": "!outputs." + beforeOKOutput, "timeout": beforeTimeout.String(),
	}
	if row.BeforeModel != "" {
		with["model"] = noExpressions(row.BeforeModel)
	}
	if row.BeforeEffort != "" {
		with["effort"] = noExpressions(row.BeforeEffort)
	}
	return yaml.Marshal(struct {
		Name string         `yaml:"name"`
		On   map[string]any `yaml:"on"`
		Jobs map[string]job `yaml:"jobs"`
	}{
		Name: beforeWorkflowRef, On: map[string]any{"workflow_dispatch": map[string]any{}},
		Jobs: map[string]job{beforeJobID: {Name: beforeWorkflowRef, RunsOn: "anorak", Steps: []step{{Uses: "anorak/agent@v1", With: with}}}},
	})
}

// insertBeforeRun inserts Anorak's own Actions run of the agent in the repository, held for approval until its
// attempt names it (holdNodeTestApproval), as runAs, at ref and commit. It posts no commit status: a workflow_dispatch
// run has none.
func insertBeforeRun(ctx context.Context, repo *repo_model.Repository, runAs *user_model.User, ref, commit, title string, workflow []byte) (int64, error) {
	run := &actions_model.ActionRun{
		Title: title, RepoID: repo.ID, OwnerID: repo.OwnerID, WorkflowID: anorak_model.BeforePublishingWorkflow, TriggerUserID: runAs.ID,
		Ref: ref, CommitSHA: commit, Event: beforeEvent, TriggerEvent: string(beforeEvent),
		EventPayload: "{}", Status: actions_model.StatusWaiting, WorkflowRepoID: repo.ID, WorkflowCommitSHA: commit, IsScopedRun: true,
		NeedApproval: true,
	}
	if err := actions_service.PrepareRunAndInsert(ctx, workflow, run, nil); err != nil {
		return 0, err
	}
	return run.ID, nil
}

// beforeRunEnded decides the attempt a finished run of the agent was running: yes lets its commit go, anything else
// holds it, a missing answer too.
func beforeRunEnded(ctx context.Context, run *actions_model.ActionRun) {
	if run.WorkflowID != anorak_model.BeforePublishingWorkflow || !run.Status.IsDone() {
		return
	}
	a := &anorak_model.PublishAttempt{}
	has, err := db.GetEngine(ctx).Where("repo_id = ? AND action_run_id = ? AND state = ?", run.RepoID, run.ID, attemptRunning).Get(a)
	if err != nil || !has {
		if err != nil {
			log.Error("%s attempt of run %d: %v", logPrefix, run.ID, err)
		}
		return
	}
	if err := endAttempt(ctx, a, run); err != nil {
		log.Error("%s end attempt of run %d: %v", logPrefix, run.ID, err)
	}
}

// endAttempt saves how the attempt's run ended, nil for a run that is gone, and wakes the pusher.
func endAttempt(ctx context.Context, a *anorak_model.PublishAttempt, run *actions_model.ActionRun) error {
	next := &anorak_model.PublishAttempt{State: attemptHeld, Reason: heldRunFailed}
	ok, reason, err := readBeforeAnswer(ctx, run)
	if err != nil {
		return err
	}
	switch {
	case run == nil:
		next.Message = "The agent's run is gone: it was deleted"
	case run.Status == actions_model.StatusSuccess && ok == "true":
		next = &anorak_model.PublishAttempt{State: attemptPassed, Approved: a.Object, ApprovedTags: a.Covers}
	case ok == "false":
		next.Reason, next.Message = heldSaidNo, cutUTF8(util.SanitizeCredentialURLs(reason), maxBeforeReason)
	case run.Status == actions_model.StatusCancelled:
		next.Message = "The agent's run was cancelled"
	default:
		next.Message = "The agent's run failed without an answer"
	}
	saved, err := setAttempt(ctx, a, []string{attemptRunning}, next, "state", "reason", "message", "approved", "approved_tags")
	if err != nil || !saved {
		return err
	}
	row, has, err := anorak_model.GetPublish(ctx, a.RepoID)
	if err != nil || !has {
		return err
	}
	wakePublish(ctx, row)
	return nil
}

// beforeAnswer is the agent's ok and reason, as its job's task saved them; empty when it gave none.
func beforeAnswer(ctx context.Context, run *actions_model.ActionRun) (ok, reason string, err error) {
	if run == nil {
		return "", "", nil
	}
	jobs, err := actions_model.GetLatestAttemptJobsByRun(ctx, run)
	if err != nil {
		return "", "", err
	}
	i := slices.IndexFunc(jobs, func(j *actions_model.ActionRunJob) bool { return j.JobID == beforeJobID })
	if i < 0 || jobs[i].TaskID == 0 {
		return "", "", nil
	}
	outputs, err := actions_model.FindTaskOutputByTaskID(ctx, jobs[i].TaskID)
	if err != nil {
		return "", "", err
	}
	for _, o := range outputs {
		switch o.OutputKey {
		case beforeOKOutput:
			ok = strings.TrimSpace(o.OutputValue)
		case "reason":
			reason = strings.TrimSpace(o.OutputValue)
		}
	}
	if ok != "true" && ok != "false" {
		ok = ""
	}
	return ok, reason, nil
}

// sweepAttempts ends what a missed notification, a restart or a stuck run left: attempts whose run is done or gone,
// attempts past their deadline, and those of a repository no longer published.
func sweepAttempts(ctx context.Context) error {
	if err := dropOldPublishMoves(ctx); err != nil {
		return err
	}
	var open []*anorak_model.PublishAttempt
	if err := db.GetEngine(ctx).In("state", attemptStarting, attemptRunning).Find(&open); err != nil {
		return err
	}
	now := timeutil.TimeStampNow()
	for _, a := range open {
		row, has, err := anorak_model.GetPublish(ctx, a.RepoID)
		if err != nil {
			return err
		}
		if !has {
			if _, err := db.GetEngine(ctx).ID(a.ID).Where("attempt_key = ?", a.AttemptKey).Delete(new(anorak_model.PublishAttempt)); err != nil {
				return err
			}
			stopAttemptRun(ctx, a.RepoID, a)
			continue
		}
		if a.Seq != row.BeforeSeq {
			if err := dropStaleAttempt(ctx, a.RepoID, a); err != nil {
				return err
			}
			continue
		}
		if row.BeforeKind == BeforePipeline {
			if err := sweepPipelineAttempt(ctx, row, a, now); err != nil {
				return err
			}
			continue
		}
		if a.ActionRunID == 0 && taskMode(row, a.Ref) {
			if err := sweepTaskAttempt(ctx, row, a, now); err != nil {
				log.Error("%s sweep the before-push task of attempt %d: %v", logPrefix, a.ID, err) // the others go on
			}
			continue
		}
		var run *actions_model.ActionRun
		if a.ActionRunID != 0 {
			run, err = actions_model.GetRunByRepoAndID(ctx, a.RepoID, a.ActionRunID)
			if errors.Is(err, util.ErrNotExist) {
				run = nil
			} else if err != nil {
				return err
			}
		}
		switch {
		case a.State == attemptRunning && (run == nil || run.Status.IsDone()):
			if err := endAttempt(ctx, a, run); err != nil {
				return err
			}
		case a.Deadline < now:
			if run != nil {
				cancelActionRun(ctx, run.ID, a.RepoID)
			}
			ok, err := setAttempt(ctx, a, []string{a.State}, &anorak_model.PublishAttempt{State: attemptHeld, Reason: heldRunFailed, Message: "The agent didn't finish in time"}, "state", "reason", "message")
			if err != nil {
				return err
			} else if ok {
				wakePublish(ctx, row)
			}
		}
	}
	return nil
}

// beforePushState is the choice and the attempts as the publish state shows them.
func beforePushState(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, row *anorak_model.Publish, s *api.PublishState) error {
	s.BeforePush = &api.PublishBeforePush{Kind: util.Iif(row.BeforeKind == BeforeNothing, "nothing", row.BeforeKind)}
	if row.BeforeKind == BeforeNothing {
		return nil
	}
	var err error
	hidden := false // the pipeline lives in a repository doer can't read: what its runs said stays there
	if row.BeforeKind == BeforePipeline {
		if s.BeforePush.Pipeline, err = beforePipelineState(ctx, doer, repo, row); err != nil {
			return err
		}
		readable, err := canReadPipelineRepo(ctx, doer, repo, row.BeforePipelineRepoID)
		if err != nil {
			return err
		}
		hidden = !readable
	} else {
		s.BeforePush.Engine, s.BeforePush.Model, s.BeforePush.Effort, s.BeforePush.Prompt, s.BeforePush.Mode = row.BeforeEngine, row.BeforeModel, row.BeforeEffort, row.BeforePrompt, row.BeforeMode
	}
	name := func(id int64) (string, error) {
		_, u, err := user_model.GetPossibleUserByID(ctx, id)
		if err != nil {
			return "", err
		}
		return u.Name, nil
	}
	if row.BeforeKind == BeforeAgent {
		if s.BeforePush.RunsAs, err = name(row.BeforeRunAs); err != nil {
			return err
		}
	}
	if row.BeforeKind == BeforeAgent && row.BeforeMode == BeforeModeCommits {
		if runAs, err := user_model.GetUserByID(ctx, row.BeforeRunAs); err == nil {
			if s.BeforePush.Warning, err = BeforeCommitsWarning(ctx, runAs, repo, row.Sync); err != nil {
				return err
			}
		} else if !user_model.IsErrUserNotExist(err) {
			return err
		}
	}
	attempts, err := anorak_model.ListPublishAttempts(ctx, repo.ID)
	if err != nil {
		return err
	}
	for _, a := range attempts {
		if a.State == "" || a.Seq != row.BeforeSeq && a.State != attemptPassed {
			continue
		}
		out := api.PublishAttempt{
			Ref: a.Ref, Name: refShortName(a.Ref), Attempt: a.AttemptKey, Object: a.Object, Commit: a.CommitSHA, State: a.State,
			Reason: a.Reason, Message: a.Message, CommitCount: a.CommitCount, Decision: a.Decision,
			WaitingToSend: a.Approved != "" && a.Approved != a.Sent,
		}
		if a.TaskIndex != 0 {
			out.Task, out.Landed, out.RunURL = a.TaskIndex, a.Landed, fmt.Sprintf("%s/agents/%d", repo.Link(), a.TaskIndex)
			if task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, a.TaskIndex); err != nil {
				return err
			} else if has {
				out.Branch = task.Branch
			}
		} else if a.ActionRunID != 0 {
			out.RunURL = fmt.Sprintf("%s/actions/runs/%d", repo.Link(), a.ActionRunID)
		} else if a.PipelineRun != 0 && !hidden {
			out.RunURL = pipelineRunURL(repo, a)
		}
		if hidden && out.Message != "" {
			out.Message = "The pipeline's reason is in a pipeline repository you can't read"
		}
		if a.StartedUnix > 0 {
			t := a.StartedUnix.AsTime()
			out.StartedAt = &t
		}
		if a.DecidedBy != 0 {
			if out.DecidedBy, err = name(a.DecidedBy); err != nil {
				return err
			}
			t := a.DecidedUnix.AsTime()
			out.DecidedAt = &t
		}
		s.Attempts = append(s.Attempts, out)
	}
	return nil
}
