// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/secretscan"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/lfs"
	"gitea.dev/modules/log"
	"gitea.dev/modules/process"
	"gitea.dev/modules/queue"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// The background pusher of published repositories (rule 8): a change in Anorak marks the repository and queues it once;
// a push claims it in the database, so one runs at a time per repository across server processes; a sweep every
// minute retries after the host was down and takes back pushes a stopped server left.

var publishQueue *queue.WorkerPoolQueue[int64]

// publishLFSURL is where a GitHub repository's LFS objects go; tests point it at a fake.
var publishLFSURL = func(owner, name string) string { return "https://github.com/" + owner + "/" + name + ".git/info/lfs" }

// publishRefspecsPerPush keeps a push's command line short when a repository has many tags.
const publishRefspecsPerPush = 500

// publishSweepPaused keeps the minute's sweep off while a test drives the pushes and fakes the agent's runs itself.
var publishSweepPaused atomic.Bool

func initPublish(ctx context.Context) error {
	publishQueue = queue.CreateUniqueQueue(ctx, "anorak_publish", func(repoIDs ...int64) []int64 {
		for _, id := range repoIDs {
			if err := runPublish(ctx, id); err != nil {
				log.Error("%s publish repo %d: %v", logPrefix, id, err)
			}
		}
		return nil
	})
	if publishQueue == nil {
		return errors.New("unable to create the anorak_publish queue")
	}
	go graceful.GetManager().RunWithCancel(publishQueue)
	go func() {
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			if !publishSweepPaused.Load() {
				if err := sweepPublish(ctx); err != nil {
					log.Error("%s publish sweep: %v", logPrefix, err)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return nil
}

func enqueuePublish(repoID int64) {
	if publishQueue == nil {
		return
	}
	if err := publishQueue.Push(repoID); err != nil && !errors.Is(err, queue.ErrAlreadyInQueue) {
		log.Error("%s queue publish of repo %d: %v", logPrefix, repoID, err)
	}
}

// queuePublishRef marks a published repository for a push after a change to a ref it sends; deletions never go (rule 7).
func queuePublishRef(ctx context.Context, repo *repo_model.Repository, ref git.RefName, newID string) {
	if !isRealCommitID(newID) {
		return
	}
	row, has, err := anorak_model.GetPublish(ctx, repo.ID)
	if err != nil {
		log.Error("%s GetPublish(%s): %v", logPrefix, repo.FullName(), err)
		return
	}
	if !has || row.Sync == PublishSyncManual {
		return
	}
	if !ref.IsTag() && !(ref.IsBranch() && (row.Sync == PublishSyncAll || ref.BranchName() == repo.DefaultBranch)) {
		return
	}
	if ref.IsBranch() && ref.BranchName() != repo.DefaultBranch {
		if task, err := anorak_model.IsPublishTaskBranch(ctx, repo.ID, ref.BranchName()); err != nil {
			log.Error("%s publish task branch of %s: %v", logPrefix, repo.FullName(), err)
			return
		} else if task { // Before each push's own work goes out only once it lands on the branch it checked
			return
		}
	}
	if _, err := db.GetEngine(ctx).ID(row.ID).Cols("push_wanted").Update(&anorak_model.Publish{PushWanted: true}); err != nil {
		log.Error("%s mark %s for publishing: %v", logPrefix, repo.FullName(), err)
		return
	}
	enqueuePublish(repo.ID)
}

// publishPushLimit is the longest one push runs, public check and all; a claim older than that and ten minutes is a
// push a stopped server left.
func publishPushLimit() time.Duration {
	return publishScanOptions.MaxDuration + time.Duration(setting.Git.Timeout.Mirror)*time.Second + 5*time.Minute
}

// runningPublishes is this process's running pushes and Bring them in by publish row, which Stop publishing cancels.
var runningPublishes sync.Map

// publishRun is one registration in runningPublishes: a claimant removes only its own, never the next one's.
type publishRun struct{ cancel context.CancelFunc }

// registerPublishRun makes Stop publishing cancel the claim's work; the undo leaves a later claimant's registration.
func registerPublishRun(rowID int64, cancel context.CancelFunc) func() {
	run := &publishRun{cancel: cancel}
	runningPublishes.Store(rowID, run)
	return func() { runningPublishes.CompareAndDelete(rowID, run) }
}

func cancelRunningPublish(rowID int64) {
	if v, ok := runningPublishes.Load(rowID); ok {
		if run, ok := v.(*publishRun); ok {
			run.cancel()
		}
	}
}

// publishClaimHeld reports whether the push that claimed row still holds it: Stop publishing, or the sweep after a
// stopped server, ends a claim.
func publishClaimHeld(ctx context.Context, row *anorak_model.Publish) bool {
	held, err := db.GetEngine(ctx).ID(row.ID).Where("state = ? AND claimed_unix = ?", publishPushing, row.ClaimedUnix).Exist(new(anorak_model.Publish))
	return err == nil && held
}

// endStoppedPublish removes a row Stop publishing left for its push to end, with its findings marked not a secret.
func endStoppedPublish(ctx context.Context, row *anorak_model.Publish) error {
	_, err := anorak_model.DeletePublishRow(ctx, row, builder.Eq{"state": publishStopping})
	return err
}

// sweepPublish takes back pushes a stopped server left (older than any push can run) and queues what is due.
func sweepPublish(ctx context.Context) error {
	stale := timeutil.TimeStampNow() - timeutil.TimeStamp((publishPushLimit() + 10*time.Minute).Seconds())
	if _, err := db.GetEngine(ctx).Where("state = ? AND claimed_unix < ?", publishPushing, stale).Cols("state", "push_wanted").
		Update(&anorak_model.Publish{State: publishQueued, PushWanted: true}); err != nil {
		return err
	}
	var stopped []*anorak_model.Publish
	if err := db.GetEngine(ctx).Where("state = ? AND claimed_unix < ?", publishStopping, stale).Find(&stopped); err != nil {
		return err
	}
	for _, row := range stopped {
		if err := endStoppedPublish(ctx, row); err != nil {
			return err
		}
	}
	if err := sweepAttempts(ctx); err != nil {
		return err
	}
	var due []int64
	if err := db.GetEngine(ctx).Table(new(anorak_model.Publish)).Where("push_wanted = ? AND next_try_unix <= ? AND state NOT IN (?, ?) AND (state <> ? OR reason = ?)",
		true, timeutil.TimeStampNow(), publishPushing, publishStopping, publishPaused, publishDiverged).Cols("repo_id").Find(&due); err != nil {
		return err
	}
	for _, id := range due {
		enqueuePublish(id)
	}
	return nil
}

// runPublish pushes the repository when a change waits and nothing holds it; a branch that differed is checked again.
func runPublish(ctx context.Context, repoID int64) error {
	row, has, err := anorak_model.GetPublish(ctx, repoID)
	if err != nil || !has {
		return err
	}
	if !row.PushWanted || row.State == publishPushing || row.State == publishStopping || row.State == publishPaused && row.Reason != publishDiverged || row.NextTryUnix > timeutil.TimeStampNow() {
		return nil
	}
	now := timeutil.TimeStampNow()
	claimed, err := db.GetEngine(ctx).ID(row.ID).Where("state NOT IN (?, ?) AND push_wanted = ? AND (state <> ? OR reason = ?) AND next_try_unix <= ?",
		publishPushing, publishStopping, true, publishPaused, publishDiverged, now).Cols("state", "push_wanted", "claimed_unix").
		Update(&anorak_model.Publish{State: publishPushing, ClaimedUnix: now})
	if err != nil || claimed == 0 {
		return err
	}
	pushCtx, cancel := context.WithTimeout(ctx, publishPushLimit())
	defer cancel()
	defer registerPublishRun(row.ID, cancel)() // before the claim is read back, so Stop publishing either sees it or comes first
	claim := &anorak_model.Publish{}
	if has, err := db.GetEngine(ctx).ID(row.ID).Get(claim); err != nil || !has {
		return err
	}
	if claim.State != publishPushing || claim.ClaimedUnix != now { // stopped before it began
		return endStoppedPublish(ctx, claim)
	}
	row = claim // as claimed: a change of sync before it counts
	pushCtx, _, finished := process.GetManager().AddContext(pushCtx, fmt.Sprintf("Publishing repo %d to %s/%s on %s", repoID, row.Owner, row.Name, row.Host))
	defer finished()
	out := pushPublished(pushCtx, row)
	if err := saveOutcome(ctx, row, out); err != nil {
		return err
	}
	if row.ApprovedOnly { // used up, unless a wake meanwhile asked for another such push
		if _, err := db.GetEngine(ctx).ID(row.ID).Where("push_wanted = ?", false).Cols("approved_only").Update(&anorak_model.Publish{}); err != nil {
			return err
		}
	}
	if err := endStoppedPublish(ctx, row); err != nil { // Stop publishing came while it pushed
		return err
	}
	if out.state == publishPublished {
		if again, has, err := anorak_model.GetPublish(ctx, repoID); err == nil && has && again.PushWanted {
			enqueuePublish(repoID) // a change came in while it pushed
		}
	}
	return nil
}

// publishOutcome is how a push ended.
type publishOutcome struct {
	state, reason string
	detail        publishDetail
	pushed        bool // something went to the host
	retryIn       time.Duration
	host          *hostRepo // the host's answer about the repository, when asked
	signer        *upstreamSigner
	skipUsed      bool
}

func saveOutcome(ctx context.Context, row *anorak_model.Publish, out *publishOutcome) error {
	next := &anorak_model.Publish{State: out.state, Reason: out.reason, Detail: out.detail.String()}
	cols := []string{"state", "reason", "detail", "claimed_unix"}
	if out.host != nil {
		next.Owner, next.Name, next.Private = out.host.Owner, out.host.Name, out.host.Private
		cols = append(cols, "owner", "name", "private")
	}
	if out.signer != nil {
		next.SignInUserID, next.SignInLogin = out.signer.userID, out.signer.login
		cols = append(cols, "sign_in_user_id", "sign_in_login")
	}
	if out.state == publishPublished && out.retryIn == 0 {
		cols = append(cols, "attempts", "next_try_unix")
		if out.pushed {
			next.LastPushUnix = timeutil.TimeStampNow()
			cols = append(cols, "last_push_unix")
		}
	}
	if out.retryIn > 0 {
		next.PushWanted, next.Attempts, next.NextTryUnix = true, row.Attempts+1, timeutil.TimeStamp(time.Now().Add(out.retryIn).Unix())
		cols = append(cols, "push_wanted", "attempts", "next_try_unix")
	}
	if out.skipUsed {
		cols = append(cols, "skip_check_pending")
	}
	// only while this push still holds the claim: a row Stop publishing removed stays gone, one the sweep took back isn't overwritten
	_, err := db.GetEngine(ctx).ID(row.ID).Where("state = ? AND claimed_unix = ?", publishPushing, row.ClaimedUnix).Cols(cols...).Update(next)
	return err
}

// retryBackoff is 1, 2, 4 … minutes after each failed try, at most an hour.
func retryBackoff(attempts int) time.Duration {
	d := time.Minute
	for range min(attempts, 6) {
		d *= 2
	}
	return min(d, time.Hour)
}

// localRef is one of the repository's refs: the object it points at and the commit that peels to, empty for none.
type localRef struct{ object, commit string }

// remoteRef is a ref on the host: its object and, for an annotated tag, what it peels to.
type remoteRef struct{ object, peeled string }

// pushPublished is one push (rules 2, 5-9): who pushes and where checked afresh, then one snapshot of the refs is
// compared with the host's, checked and pushed exactly as captured, never forcing and never deleting.
func pushPublished(ctx context.Context, row *anorak_model.Publish) *publishOutcome {
	out := &publishOutcome{state: publishPublished}
	pause := func(reason, format string, args ...any) *publishOutcome {
		out.state, out.reason, out.detail.Message = publishPaused, reason, fmt.Sprintf(format, args...)
		return out
	}
	retry := func(err error) *publishOutcome {
		out.state, out.reason, out.detail.Message, out.retryIn = publishRetrying, publishUnreachable, err.Error(), retryBackoff(row.Attempts)
		return out
	}
	hostName := hostWord(row.Host)
	hostErr := func(err error) *publishOutcome {
		ae, ok := errors.AsType[*AgentError](err)
		switch {
		case errors.Is(err, errHostRepoNotFound):
			return pause(publishHostGone, "%s can't find %s/%s: it was deleted, or the sign-in lost access to it", hostName, row.Owner, row.Name)
		case ok && ae.Code == "token_refused":
			return pause(publishTokenRefused, "%s", ae.Msg)
		}
		return retry(err)
	}

	repo, err := repo_model.GetRepositoryByID(ctx, row.RepoID)
	if err != nil {
		return retry(err)
	}
	if repo.IsArchived { // nothing can change; the change waits for it to be unarchived
		out.state, out.retryIn = row.State, 10*time.Minute
		return out
	}
	if repo.IsMirror {
		return pause(publishNotPublishable, "a pull mirror can't be published: its code lives elsewhere")
	}
	publisher, err := publishPublisher(ctx, repo, row.PublisherID)
	if err != nil && !errors.Is(err, errPublisherGone) {
		return retry(err)
	}
	if err != nil {
		return pause(publishNoAdmin, "the person who published it can no longer sign in to Anorak or isn't an admin of this repository: another admin takes it over with Use my sign-in")
	}
	signer, err := publishSigner(ctx, repo, publisher, row.Host, row.BaseURL)
	if err != nil {
		return retry(err)
	}
	if !signer.signedIn() {
		return pause(publishNoSignIn, "%s isn't signed in to %s any more: they sign in again under Settings → AI → Git hosts and press Use my sign-in, or another admin does", publisher.Name, hostName)
	}
	out.signer = signer
	token, err := signer.Token(ctx)
	if err != nil {
		return hostErr(err)
	}
	h, err := newPublishHost(row.Host, row.BaseURL, token, publisher)
	if err != nil {
		return retry(err)
	}
	if err := h.allowed(); err != nil {
		return pause(publishNotAllowed, "this server doesn't allow reaching %s", h.label())
	}
	gr, err := h.repoByKey(ctx, publishRepoKey(row))
	if err != nil {
		return hostErr(err)
	}
	if err := h.sameHost(gr); err != nil {
		ae, _ := errors.AsType[*AgentError](err)
		return pause(publishNotAllowed, "%s", ae.Msg)
	}
	out.host = gr // a rename on the host moves the address with it

	ours, err := localPublishRefs(ctx, repo, row.Sync)
	if err != nil {
		return retry(err)
	}
	theirs, err := lsRemotePublish(ctx, repo, h, gr.Owner, gr.Name)
	if err != nil {
		return retry(err)
	}
	theirObjects := make([]string, 0, len(theirs))
	for _, r := range theirs {
		theirObjects = append(theirObjects, r.peeled)
	}
	theirCommits, err := peelCommits(ctx, repo, theirObjects)
	if err != nil {
		return retry(err)
	}
	var exclude []string
	for _, c := range theirCommits {
		if c != "" {
			exclude = append(exclude, c)
		}
	}
	var refspecs, tips []string
	for _, ref := range slices.Sorted(maps.Keys(ours)) {
		mine, theirsRef := ours[ref], theirs[ref]
		switch {
		case mine.commit == "":
			out.detail.NotSent = append(out.detail.NotSent, ref)
			continue
		case theirsRef.object == mine.object:
			continue
		case strings.HasPrefix(ref, "refs/tags/") && theirsRef.object != "":
			out.detail.Tags = append(out.detail.Tags, strings.TrimPrefix(ref, "refs/tags/"))
			continue
		case strings.HasPrefix(ref, "refs/heads/") && theirsRef.object != "":
			theirCommit := theirCommits[theirsRef.peeled]
			ahead := false
			if theirCommit != "" {
				if ahead, err = isAncestorCommit(ctx, repo, theirCommit, mine.commit); err != nil {
					return retry(err)
				}
			}
			if !ahead {
				out.detail.Branches = append(out.detail.Branches, api.PublishBranch{Name: strings.TrimPrefix(ref, "refs/heads/"), Ours: mine.commit, Theirs: theirsRef.peeled})
				continue
			}
		}
		refspecs = append(refspecs, mine.object+":"+ref)
		tips = append(tips, mine.commit)
	}
	if len(out.detail.Branches) > 0 {
		describeHostCommits(ctx, repo, h, gr.Owner, gr.Name, &out.detail)
		return pause(publishDiverged, "%s has commits Anorak doesn't on %d branch(es); pushing is paused so they aren't lost", hostName, len(out.detail.Branches))
	}
	var gate *beforeGate
	if row.BeforeKind != BeforeNothing && len(refspecs) > 0 { // rule 18: after the pause, before the public check
		if gate, err = newBeforeGate(ctx, row, repo, ours, theirs, theirCommits, gr.Owner+"/"+gr.Name); err != nil {
			return retry(err)
		}
		if refspecs, err = gate.filter(ctx, refspecs); err != nil {
			return retry(err)
		}
		if tips, err = refspecTips(ctx, repo, refspecs); err != nil {
			return retry(err)
		}
	}
	if len(refspecs) == 0 {
		return out
	}

	if !gr.Private {
		if row.SkipCheckPending {
			out.skipUsed = true
		} else {
			exceptions, err := anorak_model.ListPublishExceptions(ctx, repo.ID)
			if err != nil {
				return retry(err)
			}
			allowed := map[string]bool{}
			for _, e := range exceptions {
				allowed[secretscan.Finding{Rule: e.Rule, Path: e.Path, Line: e.Line, Commit: e.CommitSHA}.Key()] = true
			}
			opts := publishScanOptions
			opts.Allowed = func(f secretscan.Finding) bool { return allowed[f.Key()] }
			res, err := secretscan.Scan(ctx, repo, tips, exclude, opts)
			if err != nil {
				return pause(publishCheckFailed, "the public check couldn't run: %v", err)
			}
			out.detail.Skipped = res.Skipped
			if len(res.Findings) > 0 {
				out.detail.Findings, out.detail.More = res.Findings, res.More
				return pause(publishSecrets, "the public check found what looks like a secret: nothing was pushed")
			}
		}
	}

	if !publishClaimHeld(ctx, row) { // stopped meanwhile, maybe from another server process: nothing goes
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(setting.Git.Timeout.Mirror)*time.Second)
	defer cancel()
	if setting.LFS.StartServer { // pointers are looked for even when Anorak has no LFS files for the repository: then they are missing
		missing, err := pushPublishLFS(ctx, repo, h, gr, tips, exclude)
		switch {
		case missing != "":
			return pause(publishLFSMissing, "Anorak doesn't have the Git LFS file content of %s: push it to Anorak first", missing)
		case err != nil && h.kind() != GitHostGitHub:
			return pause(publishLFSRefused, "%s didn't take the Git LFS files, or named a place for them this server may not reach", h.name())
		case err != nil:
			return pause(publishLFSRefused, "GitHub didn't take the Git LFS files: %s", h.redact(util.SanitizeCredentialURLs(err.Error())))
		}
	}

	for i := 0; i < len(refspecs); i += publishRefspecsPerPush {
		if !publishClaimHeld(ctx, row) { // also after LFS, which can take a while
			return out
		}
		res := pushPublishRefs(ctx, repo, h, gr.Owner, gr.Name, refspecs[i:min(i+publishRefspecsPerPush, len(refspecs))])
		out.pushed = out.pushed || res.ok > 0
		out.detail.Tags = append(out.detail.Tags, res.tags...)
		switch {
		case len(res.branches) > 0:
			for _, b := range res.branches {
				out.detail.Branches = append(out.detail.Branches, api.PublishBranch{Name: b, Ours: ours["refs/heads/"+b].commit, Theirs: theirs["refs/heads/"+b].peeled})
			}
			describeHostCommits(ctx, repo, h, gr.Owner, gr.Name, &out.detail)
			return pause(publishDiverged, "%s took commits Anorak doesn't have on %d branch(es) meanwhile; pushing is paused so they aren't lost", hostName, len(res.branches))
		case strings.HasSuffix(res.refused, ": "+bitbucketBranchRestricted) && h.kind() == GitHostBitbucket:
			return pause(publishPushRefused, "a branch restriction on Bitbucket doesn't let %s push there: on Bitbucket, allow it in the repository's Repository settings → Branch restrictions, then press Push now", signer.login)
		case res.refused != "" && h.kind() == GitHostGitLab && strings.Contains(strings.ToLower(res.refused), "protected branch"):
			return pause(publishPushRefused, "GitLab's protection of a branch doesn't let %s push there (%s): on GitLab, allow them to push in the project's Settings → Repository → Protected branches, then press Push now", signer.login, res.refused)
		case res.refused != "":
			return pause(publishPushRefused, "%s refused the push: %s", hostName, res.refused)
		case res.err != nil:
			return retry(res.err)
		}
	}
	if gate != nil {
		sent := slices.DeleteFunc(slices.Clone(refspecs), func(rs string) bool {
			_, ref, _ := strings.Cut(rs, ":")
			return slices.Contains(out.detail.Tags, strings.TrimPrefix(ref, "refs/tags/"))
		})
		if err := gate.sentApproved(ctx, sent); err != nil {
			log.Error("%s record what %s sent: %v", logPrefix, repo.FullName(), err)
		}
		if gate.more { // runPublish pushes again once this push is saved
			if _, err := db.GetEngine(ctx).ID(row.ID).Cols("push_wanted").Update(&anorak_model.Publish{PushWanted: true}); err != nil {
				log.Error("%s queue the next check of %s: %v", logPrefix, repo.FullName(), err)
			}
		}
	}
	if row.LastPushUnix == 0 && gr.DefaultBranch != repo.DefaultBranch && ours["refs/heads/"+repo.DefaultBranch].commit != "" {
		if err := h.setDefaultBranch(ctx, gr, repo.DefaultBranch); err != nil {
			log.Warn("%s set %s/%s's default branch on %s: %v", logPrefix, gr.Owner, gr.Name, hostName, err)
		}
	}
	return out
}

// refspecTips is the commits the object:ref refspecs bring, for the public check and LFS.
func refspecTips(ctx context.Context, repo *repo_model.Repository, refspecs []string) ([]string, error) {
	objects := make([]string, 0, len(refspecs))
	for _, rs := range refspecs {
		object, _, _ := strings.Cut(rs, ":")
		objects = append(objects, object)
	}
	commits, err := peelCommits(ctx, repo, objects)
	if err != nil {
		return nil, err
	}
	tips := make([]string, 0, len(objects))
	for _, o := range objects {
		if c := commits[o]; c != "" {
			tips = append(tips, c)
		}
	}
	return tips, nil
}

// newBeforeGate reads the repository's attempts for the before-push step of one push.
func newBeforeGate(ctx context.Context, row *anorak_model.Publish, repo *repo_model.Repository, ours map[string]localRef, theirs map[string]remoteRef, theirCommits map[string]string, host string) (*beforeGate, error) {
	list, err := anorak_model.ListPublishAttempts(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	attempts := make(map[string]*anorak_model.PublishAttempt, len(list))
	for _, a := range list {
		attempts[a.Ref] = a
	}
	return &beforeGate{row: row, repo: repo, ours: ours, theirs: theirs, theirCommits: theirCommits, attempts: attempts, host: host}, nil
}

// publishScanOptions are the public check's limits; tests make them small.
var publishScanOptions = secretscan.DefaultOptions

// localPublishRefs is the snapshot of the refs a publish sends (rule 6): the default branch or every branch, and the
// tags; never pull request refs, Anorak's own refs or notes.
func localPublishRefs(ctx context.Context, repo *repo_model.Repository, sync string) (map[string]localRef, error) {
	heads := "refs/heads/" + repo.DefaultBranch
	if sync == PublishSyncAll {
		heads = "refs/heads/"
	}
	out, _, runErr := gitcmd.NewCommand("for-each-ref", "--format=%(objectname) %(refname)").AddDynamicArguments(heads, "refs/tags/").
		WithRepo(repo).RunStdString(ctx)
	if runErr != nil {
		return nil, runErr
	}
	skip := map[string]bool{}
	if sync == PublishSyncAll {
		var err error
		if skip, err = anorak_model.PublishTaskBranches(ctx, repo.ID); err != nil {
			return nil, err
		}
	}
	refs := map[string]localRef{}
	var objects []string
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		if object, ref, ok := strings.Cut(line, " "); ok && !(strings.HasPrefix(ref, git.BranchPrefix) && skip[strings.TrimPrefix(ref, git.BranchPrefix)]) {
			refs[ref] = localRef{object: object}
			objects = append(objects, object)
		}
	}
	commits, err := peelCommits(ctx, repo, objects)
	if err != nil {
		return nil, err
	}
	for ref, r := range refs {
		r.commit = commits[r.object]
		refs[ref] = r
	}
	return refs, nil
}

// peelCommits peels each object fully (a tag of a tag too) to the commit it ends at: empty when it isn't here or ends
// at a tree or blob.
func peelCommits(ctx context.Context, repo *repo_model.Repository, objects []string) (map[string]string, error) {
	commits := map[string]string{}
	if len(objects) == 0 {
		return commits, nil
	}
	var in bytes.Buffer
	for _, o := range objects {
		in.WriteString(o + "^{}\n")
	}
	out, _, err := gitcmd.NewCommand("cat-file", "--batch-check=%(objectname) %(objecttype)").WithStdinBytes(in.Bytes()).WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return nil, err
	}
	next, stop := iter.Pull(strings.SplitSeq(strings.TrimSuffix(out, "\n"), "\n"))
	defer stop()
	for _, o := range objects {
		line, ok := next()
		if !ok {
			return nil, fmt.Errorf("cat-file answered fewer lines than %d objects", len(objects))
		}
		commits[o] = ""
		if object, kind, _ := strings.Cut(line, " "); kind == "commit" {
			commits[o] = object
		}
	}
	if _, more := next(); more {
		return nil, fmt.Errorf("cat-file answered more lines than %d objects", len(objects))
	}
	return commits, nil
}

// isAncestorCommit reports whether ancestor is in commit's history.
func isAncestorCommit(ctx context.Context, repo git.RepositoryFacade, ancestor, commit string) (bool, error) {
	_, _, err := gitcmd.NewCommand("merge-base", "--is-ancestor").AddDynamicArguments(ancestor, commit).WithRepo(repo).RunStdString(ctx)
	if gitcmd.IsErrorExitCode(err, 1) {
		return false, nil
	}
	return err == nil, err
}

// localCommitContains reports whether sha is a commit here in ref's history.
func localCommitContains(ctx context.Context, repo *repo_model.Repository, ref, sha string) (bool, error) {
	commits, err := peelCommits(ctx, repo, []string{sha})
	if err != nil || commits[sha] == "" {
		return false, err
	}
	head, _, err := gitcmd.NewCommand("rev-parse", "--verify", "--quiet").AddDynamicArguments(ref + "^{commit}").WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return false, nil // no such branch here: an empty repository contains nothing
	}
	return isAncestorCommit(ctx, repo, commits[sha], strings.TrimSpace(head))
}

// lsRemotePublish is the host's branches and tags (or only those named), signed in with the token as a header.
func lsRemotePublish(ctx context.Context, repo *repo_model.Repository, h publishHost, owner, name string, refs ...string) (map[string]remoteRef, error) {
	cmd := gitcmd.NewCommand("ls-remote", "--heads", "--tags").AddDynamicArguments(h.gitURL(owner, name))
	if len(refs) > 0 {
		cmd.AddDynamicArguments(refs...)
	}
	out, stderr, err := cmd.WithRepo(repo).WithEnv(h.gitEnv()).WithTimeout(2 * time.Minute).RunStdString(ctx)
	if err != nil {
		return nil, agentErr(http.StatusBadGateway, "upstream_unreachable", "reading %s's branches failed: %s", h.name(), cutUTF8(h.gitText(stderr), 500))
	}
	found := map[string]remoteRef{}
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		object, ref, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		if base, isPeeled := strings.CutSuffix(ref, "^{}"); isPeeled {
			r := found[base]
			r.peeled = object
			found[base] = r
			continue
		}
		r := found[ref]
		r.object = object
		if r.peeled == "" {
			r.peeled = object
		}
		found[ref] = r
	}
	return found, nil
}

// publishPushResult is how one `git push --porcelain` went, ref by ref.
type publishPushResult struct {
	ok       int
	branches []string // refused as not a fast-forward: the host has commits Anorak doesn't
	tags     []string // the host has them already, at another commit
	refused  string   // the host's own refusal (branch protection, a token without the workflow scope)
	err      error    // the host out of reach, or an answer that doesn't add up
}

// pushPublishRefs pushes exactly the given object:ref refspecs: no force, no prune, no deletes (rule 7).
func pushPublishRefs(ctx context.Context, repo *repo_model.Repository, h publishHost, owner, name string, refspecs []string) *publishPushResult {
	stdout, stderr, err := gitcmd.NewCommand("push", "--porcelain", "--no-verify").AddDynamicArguments(h.gitURL(owner, name)).AddDynamicArguments(refspecs...).
		WithRepo(repo).WithEnv(h.gitEnv()).RunStdString(ctx)
	res := &publishPushResult{}
	seen := 0
	for line := range strings.SplitSeq(stdout, "\n") {
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) != 3 || len(fields[0]) != 1 {
			continue
		}
		seen++
		_, ref, _ := strings.Cut(fields[1], ":")
		switch fields[0] {
		case " ", "*", "=":
			res.ok++
		case "!":
			summary := fields[2]
			switch {
			case strings.HasPrefix(summary, "[rejected]") && strings.HasPrefix(ref, "refs/heads/"):
				res.branches = append(res.branches, strings.TrimPrefix(ref, "refs/heads/"))
			case strings.HasPrefix(summary, "[rejected]") && strings.HasPrefix(ref, "refs/tags/"):
				res.tags = append(res.tags, strings.TrimPrefix(ref, "refs/tags/"))
			case strings.HasPrefix(summary, "[remote rejected]"):
				said := summary
				if h.kind() == GitHostBitbucket { // Bitbucket says why only in what it prints; gitText keeps a known reason
					said += "\n" + stderr
				}
				res.refused = ref + ": " + cutUTF8(h.gitText(said), 300)
			default:
				res.err = fmt.Errorf("pushing %s failed: %s", ref, cutUTF8(h.gitText(summary), 300))
			}
		default:
			res.err = fmt.Errorf("pushing %s: unexpected answer %q", ref, fields[0])
		}
	}
	if err != nil && seen < len(refspecs) && res.err == nil && res.refused == "" && len(res.branches) == 0 {
		res.err = fmt.Errorf("pushing to %s failed: %s", h.name(), cutUTF8(h.gitText(stderr), 500))
	}
	return res
}

// pushPublishLFS uploads the Git LFS objects the pushed commits point at and the host hasn't got yet, the token only on
// the batch request to the host; it names a file whose object Anorak doesn't have, and then uploads nothing.
func pushPublishLFS(ctx context.Context, repo *repo_model.Repository, h publishHost, gr *hostRepo, tips, exclude []string) (string, error) {
	pointers, missing, err := lfsPointersIn(ctx, repo, tips, exclude)
	if err != nil || missing != "" || len(pointers) == 0 {
		return missing, err
	}
	endpoint, err := url.Parse(h.lfsURL(gr.Owner, gr.Name))
	if err != nil {
		return "", err
	}
	client := lfs.NewHTTPClientWithHeaders(endpoint, h.lfsTransport(), map[string]string{"Authorization": h.authHeader()})
	store := lfs.NewContentStore()
	return "", client.Upload(ctx, pointers, func(p lfs.Pointer, objectError error) (io.ReadCloser, error) {
		if objectError != nil {
			return nil, objectError
		}
		return store.Get(p)
	})
}

// lfsPointersIn is the Git LFS pointers among the blobs the commits bring, and the first file whose object isn't here.
func lfsPointersIn(ctx context.Context, repo *repo_model.Repository, tips, exclude []string) ([]lfs.Pointer, string, error) {
	var revs bytes.Buffer
	for _, t := range tips {
		revs.WriteString(t + "\n")
	}
	for _, e := range exclude {
		revs.WriteString("^" + e + "\n")
	}
	out, _, err := gitcmd.NewCommand("rev-list", "--objects", "--stdin").WithStdinBytes(revs.Bytes()).WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return nil, "", err
	}
	paths := map[string]string{}
	var in bytes.Buffer
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		object, path, ok := strings.Cut(line, " ")
		if ok && paths[object] == "" {
			paths[object] = path
			in.WriteString(object + "\n")
		}
	}
	if in.Len() == 0 {
		return nil, "", nil
	}
	checked, _, err := gitcmd.NewCommand("cat-file", "--batch-check=%(objectname) %(objecttype) %(objectsize)").WithStdinBytes(in.Bytes()).WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return nil, "", err
	}
	var small bytes.Buffer
	for line := range strings.SplitSeq(strings.TrimSpace(checked), "\n") {
		parts := strings.Fields(line)
		if len(parts) == 3 && parts[1] == "blob" {
			if size, _ := strconv.Atoi(parts[2]); size > 0 && size < lfs.MetaFileMaxSize {
				small.WriteString(parts[0] + "\n")
			}
		}
	}
	if small.Len() == 0 {
		return nil, "", nil
	}
	cmd := gitcmd.NewCommand("cat-file", "--batch")
	stdout, closer := cmd.MakeStdoutPipe()
	defer closer()
	var pointers []lfs.Pointer
	missing := ""
	store := lfs.NewContentStore()
	err = cmd.WithStdinBytes(small.Bytes()).WithRepo(repo).WithPipelineFunc(func(gitcmd.Context) error {
		br := bufio.NewReader(stdout)
		for {
			header, err := br.ReadString('\n')
			if errors.Is(err, io.EOF) {
				return nil
			} else if err != nil {
				return err
			}
			parts := strings.Fields(header)
			if len(parts) != 3 {
				return fmt.Errorf("cat-file answered %q", header)
			}
			size, _ := strconv.Atoi(parts[2])
			content := make([]byte, size+1) // and its newline
			if _, err := io.ReadFull(br, content); err != nil {
				return err
			}
			p, err := lfs.ReadPointerFromBuffer(content[:size])
			if err != nil || !p.IsValid() {
				continue
			}
			if exists, err := store.Exists(p); err != nil {
				return err
			} else if !exists && missing == "" {
				missing = paths[parts[0]]
			}
			pointers = append(pointers, p)
		}
	}).RunWithStderr(ctx)
	if err != nil {
		return nil, "", err
	}
	return pointers, missing, nil
}
