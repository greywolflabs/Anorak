// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/log"
	"gitea.dev/modules/queue"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
)

// PullReviewAsk is one request for a review of a pull request (docs/anorak/agents.md, "What starts a review"): its ID,
// whether the whole pull request was asked for, and what asked.
type PullReviewAsk struct {
	ID   string
	Also string // the transition a yes stands for too, auto:<head>:<auto_seq>
	Full bool
	Why  anorak_model.PullReviewWhy
}

// StartPullReview is the one way a pull request's review round starts (docs/anorak/agents.md, "The round"): under the
// pull request's lock it merges the ask into the queued request, writes the row, and starts the round when none runs,
// or at once when the running one reads an older head. queued is whether the ask changed nothing: its ID was known, the
// request was full, or it asked for nothing the queued request doesn't.
func StartPullReview(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, ask PullReviewAsk) (queued bool, err error) {
	if !setting.AnorakAgents.PullReviews {
		return false, nil
	}
	if err := agent.CheckRequestIDs([]string{ask.ID}); err != nil {
		return false, err
	}
	err = withPullReviewLocked(ctx, pr.ID, func(ctx context.Context) error {
		row, _, err := anorak_model.GetPullReview(ctx, pr.ID)
		if err != nil {
			return err
		}
		head, err := pullHead(ctx, repo, pr)
		if err != nil {
			return err
		}
		queued, err = askPullReview(ctx, repo, pr, row, head, ask)
		return err
	})
	return queued, err
}

// pullHead is the pull request's head as git has it now.
func pullHead(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest) (string, error) {
	head, err := revParseCommit(ctx, repo, pr.GetGitHeadRefName())
	if err != nil || head == "" {
		return "", cmp.Or(err, fmt.Errorf("pull request %d has no head", pr.ID))
	}
	return head, nil
}

// askPullReview is StartPullReview's work under the pull request's lock, at the head git has now: the ask merged into
// the queued request and written with the row's cols, the queued request started, and the check of the head left and
// the one taken written.
func askPullReview(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, row *anorak_model.PullReview, head string, ask PullReviewAsk, cols ...string) (queued bool, err error) {
	row.RepoID, row.PullID = repo.ID, pr.ID
	left := row.WantedHead
	task, err := pullRowTask(ctx, repo, row)
	if err != nil {
		return false, err
	}
	var written []string
	if task != nil {
		if written, err = anorak_model.WrittenPullRequestIDs(ctx, task.ID, []string{ask.ID}); err != nil {
			return false, err
		}
	}
	queued = !mergePullAsk(row, ask, head, len(written) > 0, timeutil.TimeStampNow())
	row.WantedHead = head
	switch {
	case task != nil && pullRoundRuns(task):
		row.State, row.StateDetail = anorak_model.PullReviewRunning, nil
	case row.Request != nil:
		row.State, row.StateDetail = anorak_model.PullReviewDue, nil
	}
	if err := anorak_model.SavePullReview(ctx, row, append([]string{"repo_id", "pull_id", "request", "wanted_head", "state", "state_detail"}, cols...)...); err != nil {
		return false, err
	}
	if err := startQueuedPullReview(ctx, repo, pr, row); err != nil {
		return false, err
	}
	postReviewStatuses(ctx, repo, left, row.WantedHead)
	return queued, nil
}

// mergePullAsk merges an ask into the row's queued request (docs/anorak/agents.md, "The round"), at the head git has
// now, full when any ask was, standing for every ID up to 50, a person's why kept over an automatic one, and when it was
// first asked. It reports whether the ask changed anything; one whose ID is known changes nothing.
func mergePullAsk(row *anorak_model.PullReview, ask PullReviewAsk, head string, written bool, now timeutil.TimeStamp) bool {
	r := row.Request
	if written || r != nil && (slices.Contains(r.IDs, ask.ID) || len(r.IDs) >= agent.MaxRequestIDs) {
		return false
	}
	ids := []string{ask.ID}
	if ask.Also != "" {
		ids = append(ids, ask.Also)
	}
	if r == nil {
		row.Request = &anorak_model.PullReviewRequest{IDs: ids, Head: head, Full: ask.Full, Why: ask.Why, Unix: now}
		return true
	}
	changed := r.Head != head || ask.Full && !r.Full
	merged := *r
	merged.IDs = slices.Clone(r.IDs)
	for _, id := range ids {
		if !slices.Contains(merged.IDs, id) && len(merged.IDs) < agent.MaxRequestIDs {
			merged.IDs = append(merged.IDs, id)
		}
	}
	merged.Head, merged.Full = head, r.Full || ask.Full
	if !ask.Why.Automatic() || r.Why.Automatic() {
		merged.Why = ask.Why
	}
	row.Request = &merged
	return changed
}

// startQueuedPullReview starts the row's queued request under the pull request's lock: at once when no round runs, or
// when the running one reads another head or base; else it waits for the round's end. The gate decides first; a
// person's request it stops stays queued, an automatic one goes, as the pass asks for it again.
func startQueuedPullReview(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, row *anorak_model.PullReview) error {
	req := row.Request
	if req == nil {
		return nil
	}
	task, err := pullRowTask(ctx, repo, row)
	if err != nil {
		return err
	}
	if task != nil && pullRoundRuns(task) && task.PullRound.Head == req.Head && task.PullRound.BaseSeq == row.Base.Seq || replyRuns(task) {
		return nil
	}
	state, err := pullReviewGate(ctx, repo, pr, row, req.Why)
	if err != nil {
		return err
	}
	if state != anorak_model.PullReviewGo {
		if req.Why.Automatic() {
			row.Request = nil
		}
		if task == nil || !pullRoundRuns(task) {
			row.State, row.StateDetail = state, nil
			if state == anorak_model.PullReviewNoLogin { // the check names them as they were
				s, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID)
				if err != nil {
					return err
				}
				row.StateDetail = &anorak_model.PullReviewDetail{UserID: s.ReviewRunAs}
			}
		}
		return anorak_model.SavePullReview(ctx, row, "request", "state", "state_detail")
	}
	if task, err = pullReviewTask(ctx, repo, pr, row); err != nil {
		return err
	}
	if err := withdrawBeforeRound(ctx, repo, pr, task, req); err != nil {
		return err
	}
	if err := pr.LoadIssue(ctx); err != nil {
		return err
	}
	if err := pr.Issue.LoadPoster(ctx); err != nil {
		return err
	}
	mergeBase, err := pullMergeBase(ctx, repo, pr.BaseBranch, req.Head)
	if err != nil {
		return err
	}
	ticked, err := pullTicked(ctx, repo)
	if err != nil {
		return err
	}
	pull := pullFields(pr, row.Base.Seq, req.Full)
	waits := false
	written, err := appendAgentTask(ctx, repo, task.Index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil {
			return nil, errAgentsNotFound
		}
		// a round at this head, started by the turn that ended meanwhile, or a reply turn, runs on; the request starts after it
		if waits = pullRoundRuns(task) && task.PullRound.Head == req.Head && task.PullRound.BaseSeq == row.Base.Seq || replyRuns(task); waits {
			return &writePlan{done: true}, nil
		}
		done, err := anorak_model.WrittenPullRequestIDs(ctx, task.ID, req.IDs)
		if err != nil {
			return nil, err
		}
		ids := slices.DeleteFunc(slices.Clone(req.IDs), func(id string) bool { return slices.Contains(done, id) })
		if len(ids) == 0 { // the round was written, and the row missed it
			return &writePlan{done: true}, nil
		}
		l, err := newLoop(ctx, repo, task)
		if err != nil {
			return nil, err
		}
		if pullRoundRuns(task) {
			l.events = stopEvents(task, "superseded")
		}
		if ticked != nil && !sameReviewers(task.Reviewers, ticked) {
			l.add(agent.KindTaskSettings, agent.TaskSettings{Engine: ticked[0].Engine, Model: ticked[0].Model, Effort: ticked[0].Effort, Agent: &ticked[0], Reviewers: &ticked})
			copied := *task
			copied.Reviewers = ticked
			l.task = &copied
		}
		l.pull = &pullRound{pull: pull, ids: ids, head: req.Head, mergeBase: mergeBase, reviewers: row.Reviewers}
		if _, err := l.review(ctx, agent.ReviewRange{}); err != nil {
			return nil, err
		}
		return &writePlan{events: l.events}, nil
	})
	if err != nil {
		return err
	}
	if !waits {
		row.Request = nil
	} else if replyRuns(written.task) {
		row.State, row.StateDetail = anorak_model.PullReviewDue, nil
		return anorak_model.SavePullReview(ctx, row, "request", "state", "state_detail")
	}
	return settleRow(ctx, row, written.task)
}

// withdrawBeforeRound withdraws the reviewer's approvals before a round's journal write, so one that is skipped,
// stopped or fails leaves none behind; not when the request's every ID is written already.
func withdrawBeforeRound(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, task *anorak_model.AgentTask, req *anorak_model.PullReviewRequest) error {
	written, err := anorak_model.WrittenPullRequestIDs(ctx, task.ID, req.IDs)
	if err != nil || len(written) == len(req.IDs) {
		return err
	}
	person, err := user_model.GetUserByID(ctx, task.DriverID)
	if err != nil {
		return err
	}
	_, err = withdrawPullApprovals(ctx, repo, pr, person, "A new review started at "+shortSHA(req.Head), "")
	return err
}

// settleRow writes the row's state as its task left it: running while a round runs, else how the round ended.
func settleRow(ctx context.Context, row *anorak_model.PullReview, task *anorak_model.AgentTask) error {
	row.State, row.StateDetail = pullRoundEnd(task)
	return anorak_model.SavePullReview(ctx, row, "request", "state", "state_detail")
}

// pullRoundEnd is the state a pull request task's latest round gives the row: running while it runs; stopped by the
// person who stopped it; failed with the first reviewer that gave no answer, or the one a stop of the system's ended;
// else idle, every reviewer having answered.
func pullRoundEnd(task *anorak_model.AgentTask) (anorak_model.PullReviewState, *anorak_model.PullReviewDetail) {
	r := task.PullRound
	switch {
	case pullRoundRuns(task):
		return anorak_model.PullReviewRunning, nil
	case r == nil:
		return anorak_model.PullReviewIdle, nil
	case r.StoppedBy != 0:
		return anorak_model.PullReviewStopped, &anorak_model.PullReviewDetail{UserID: r.StoppedBy}
	case r.Miss != nil:
		return anorak_model.PullReviewFailed, r.Miss
	case task.Status == agent.StatusStopped:
		return anorak_model.PullReviewFailed, &anorak_model.PullReviewDetail{Reviewer: r.Reviewer, Reason: task.FailReason}
	}
	return anorak_model.PullReviewIdle, nil
}

// replyRuns is whether the task's turn is a reply turn, queued or running: a reply turn is never stopped for a round.
func replyRuns(task *anorak_model.AgentTask) bool {
	return task != nil && task.Status.IsActive() && !pullRoundRuns(task)
}

// pullRoundRuns is whether the task's turn is its latest round's review turn, queued or running.
func pullRoundRuns(task *anorak_model.AgentTask) bool {
	return task.Status.IsActive() && task.PullRound != nil && task.PullRound.Turn != "" && task.PullRound.Turn == task.TurnID
}

// pullRowTask is the row's task, nil while it has none.
func pullRowTask(ctx context.Context, repo *repo_model.Repository, row *anorak_model.PullReview) (*anorak_model.AgentTask, error) {
	if row.TaskIndex == 0 {
		return nil, nil //nolint:nilnil // no task yet
	}
	task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, row.TaskIndex)
	if err != nil || !has {
		return nil, err
	}
	return task, nil
}

// pullTicked are the ticked reviewers still the person's, as copies, nil when none is.
func pullTicked(ctx context.Context, repo *repo_model.Repository) ([]agent.Copy, error) {
	s, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	profiles, err := pullReviewersOf(ctx, s)
	if err != nil || len(profiles) == 0 {
		return nil, err
	}
	ids := make([]int64, 0, len(profiles))
	for _, p := range profiles {
		ids = append(ids, p.ID)
	}
	return reviewerCopies(ctx, s.ReviewRunAs, ids, nil)
}

func sameReviewers(a, b []agent.Copy) bool {
	return slices.EqualFunc(a, b, func(x, y agent.Copy) bool { return x.ID == y.ID })
}

// pullFields are the pull request as its review turns read it.
func pullFields(pr *issues_model.PullRequest, baseSeq int64, full bool) agent.PullReview {
	return agent.PullReview{
		Number: pr.Index, PullRef: pr.GetGitHeadRefName(), Title: cutUTF8(pr.Issue.Title, agent.MaxPullTitle),
		Body: cutUTF8(pr.Issue.Content, agent.MaxPullBody), Author: pr.Issue.Poster.Name, Base: pr.BaseBranch, BaseSeq: baseSeq, Full: full,
	}
}

// pullMergeBase is the merge base of the base branch and the head.
func pullMergeBase(ctx context.Context, repo *repo_model.Repository, base, head string) (string, error) {
	out, _, err := gitcmd.NewCommand("merge-base").AddDynamicArguments(git.BranchPrefix+base, head).WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return "", fmt.Errorf("merge base of %s and %s: %w", base, head, err)
	}
	return strings.TrimSpace(out), nil
}

// pullRound is what every review turn of a pull request's round shares: the pull request, the requests it stands for,
// the head it reads, its merge base, and the heads of each reviewer's posted answers.
type pullRound struct {
	pull      agent.PullReview
	ids       []string
	head      string
	mergeBase string
	reviewers []anorak_model.PullReviewer
}

// rangeOf is the reviewer's own range (docs/anorak/agents.md, "The round"): from the head of its last posted answer at
// this base when that is an ancestor of the head, with its findings still open; else the whole pull request, as for a
// full review, a first one, a force-push, or an answer that read this very head.
func (p *pullRound) rangeOf(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, reviewer int64, change agent.ReviewRange) (agent.ReviewRange, error) {
	pull := p.pull
	change.BaseSHA, change.HeadSHA, change.Round, change.Pull = p.mergeBase, p.head, 0, &pull
	i := slices.IndexFunc(p.reviewers, func(r anorak_model.PullReviewer) bool { return r.ID == reviewer })
	if pull.Full || i < 0 {
		return change, nil
	}
	last := p.reviewers[i]
	if last.BaseSeq != pull.BaseSeq || last.Head == p.head || !isAncestor(ctx, repo, last.Head, p.head) {
		return change, nil
	}
	open, err := openFindings(ctx, task, last.Turn)
	if err != nil {
		return change, err
	}
	change.BaseSHA, pull.Open = last.Head, open
	return change, nil
}

// openFindings are the findings a reviewer has open: those of its last posted answer and the earlier ones that answer
// named still open, the highest severity first, at most 30.
func openFindings(ctx context.Context, task *anorak_model.AgentTask, turnID string) ([]agent.OpenFinding, error) {
	answers := taskAnswers{task: task, byTurn: map[string]*agent.ReviewCompleted{}}
	last, err := answers.get(ctx, turnID)
	if err != nil || last == nil {
		return nil, err
	}
	var open []agent.OpenFinding
	for n, f := range last.Findings {
		open = append(open, agent.OpenFinding{Ref: fmt.Sprintf("%s#%d", turnID, n+1), Severity: f.Severity, File: f.File, Line: f.Line, Text: f.Text})
	}
	still, err := answers.refs(ctx, last.StillOpen)
	if err != nil {
		return nil, err
	}
	open = append(open, still...)
	rank := func(f agent.OpenFinding) int { return slices.Index([]string{"high", "medium", "low"}, f.Severity) }
	slices.SortStableFunc(open, func(a, b agent.OpenFinding) int { return cmp.Compare(rank(a), rank(b)) })
	return open[:min(len(open), agent.MaxReviewFindings)], nil
}

// taskAnswers reads a task's answers by their turns, each once.
type taskAnswers struct {
	task   *anorak_model.AgentTask
	byTurn map[string]*agent.ReviewCompleted
}

func (a *taskAnswers) get(ctx context.Context, turnID string) (*agent.ReviewCompleted, error) {
	if answer, ok := a.byTurn[turnID]; ok {
		return answer, nil
	}
	turn, has, err := anorak_model.GetAgentTurn(ctx, turnID)
	if err != nil || !has || turn.TaskID != a.task.ID {
		return nil, err
	}
	a.byTurn[turnID] = turn.Answer
	return turn.Answer, nil
}

// refs are the findings that refs (<turn ID>#<n>) name, those it can't find left out.
func (a *taskAnswers) refs(ctx context.Context, refs []string) ([]agent.OpenFinding, error) {
	var out []agent.OpenFinding
	for _, ref := range refs {
		turn, n, _ := strings.Cut(ref, "#")
		answer, err := a.get(ctx, turn)
		if err != nil {
			return nil, err
		}
		var i int
		if _, err := fmt.Sscanf(n, "%d", &i); err == nil && answer != nil && i >= 1 && i <= len(answer.Findings) {
			f := answer.Findings[i-1]
			out = append(out, agent.OpenFinding{Ref: ref, Severity: f.Severity, File: f.File, Line: f.Line, Text: f.Text})
		}
	}
	return out, nil
}

// pullRoundNext moves a pull request's round on after its review turn ended in this write, completed or failed (docs/
// anorak/agents.md, "The round"): a turn that completed without an answer is skipped as no_verdict, and the next
// reviewer that can run starts. before is the task before the write, after with its events; a stop ends the round.
func pullRoundNext(ctx context.Context, repo *repo_model.Repository, before, after *anorak_model.AgentTask, events []agent.Envelope) ([]agent.Envelope, error) {
	r := before.PullRound
	if r == nil || r.Turn == "" || r.Turn != before.TurnID || !before.Status.IsActive() || after.TurnID != before.TurnID ||
		after.Status != agent.StatusIdle && after.Status != agent.StatusFailed {
		return nil, nil
	}
	turn, has, err := anorak_model.GetAgentTurn(ctx, r.Turn)
	if err != nil || !has || turn.Review == nil || turn.Review.Pull == nil {
		return nil, err
	}
	row, _, err := anorak_model.GetPullReview(ctx, after.PullID)
	if err != nil {
		return nil, err
	}
	mergeBase, err := pullMergeBase(ctx, repo, turn.Review.Pull.Base, turn.Review.HeadSHA)
	if err != nil {
		return nil, err
	}
	l, err := newLoop(ctx, repo, after)
	if err != nil {
		return nil, err
	}
	pull := *turn.Review.Pull
	pull.Open = nil
	l.pull = &pullRound{pull: pull, ids: r.IDs, head: turn.Review.HeadSHA, mergeBase: mergeBase, reviewers: row.Reviewers}
	answered := turn.Answer != nil || slices.ContainsFunc(events, func(e agent.Envelope) bool { return e.Kind == agent.KindReviewCompleted && e.Turn == turn.TurnID })
	if after.Status == agent.StatusIdle && !answered {
		l.skip(reviewerOf(turn), agent.ReviewNoVerdict)
	}
	next := *turn.Review
	next.Index++
	_, err = l.review(ctx, next)
	return l.events, err
}

// pullWriteSettles is whether a write to a pull request's task leaves the queue work: an answer to post, a turn that
// ended, or a task that stopped running.
func pullWriteSettles(before, after *anorak_model.AgentTask, events []agent.Envelope) bool {
	return before.Status.IsActive() && !after.Status.IsActive() || before.TurnID != "" && after.TurnID != before.TurnID ||
		slices.ContainsFunc(events, func(e agent.Envelope) bool {
			return e.Kind == agent.KindReviewCompleted || e.Kind == agent.KindPullReplied
		})
}

var pullReviewQueue *queue.WorkerPoolQueue[int64]

// initPullReviews starts the queue that settles a pull request's round once its task stops running.
func initPullReviews(ctx context.Context) error {
	pullReviewQueue = queue.CreateUniqueQueue(ctx, "anorak_pull_review", func(ids ...int64) []int64 {
		for _, id := range ids {
			if err := settlePullReview(ctx, id); err != nil {
				log.Warn("%s the review round of pull request %d: %v", logPrefix, id, err) // the pass settles it
			}
		}
		return nil
	})
	if pullReviewQueue == nil {
		return errors.New("unable to create the anorak_pull_review queue")
	}
	go graceful.GetManager().RunWithCancel(pullReviewQueue)
	return nil
}

// pushPullReview asks for the pull request's round to be settled, after a write left its task not running. The queue
// frees a key when it takes it, so a push while it runs is taken again.
func pushPullReview(pullID int64) {
	if pullReviewQueue == nil {
		return
	}
	if err := pullReviewQueue.Push(pullID); err != nil && !errors.Is(err, queue.ErrAlreadyInQueue) {
		log.Warn("%s push the review round of pull request %d: %v", logPrefix, pullID, err)
	}
}

// settlePullReview posts the answers of a pull request's task that wait, then ends its round once the task no longer
// runs one: the row takes how it ended, then the queued request starts. An answer dropped while no round runs gives the
// row its state. It changes nothing more than that, so running it twice, or after StartPullReview moved on, does nothing.
func settlePullReview(ctx context.Context, pullID int64) error {
	return withPullReviewLocked(ctx, pullID, func(ctx context.Context) error {
		row, has, err := anorak_model.GetPullReview(ctx, pullID)
		if err != nil || !has {
			return err
		}
		repo, err := repo_model.GetRepositoryByID(ctx, row.RepoID)
		if err != nil {
			return err
		}
		pr, err := issues_model.GetPullRequestByID(ctx, pullID)
		if err != nil {
			return err
		}
		if err := settlePullRow(ctx, repo, pr, row); err != nil {
			return err
		}
		if row, _, err = anorak_model.GetPullReview(ctx, pullID); err != nil {
			return err
		}
		postReviewStatuses(ctx, repo, row.WantedHead)
		return nil
	})
}

// settlePullRow is settlePullReview's work on the row, under the pull request's lock: the answers posted, the reply
// turns that ended settled, the round's end, then the queued request, then a due reply.
func settlePullRow(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, row *anorak_model.PullReview) error {
	dropped, err := postPullAnswers(ctx, repo, pr, row)
	if err != nil {
		return err
	}
	if row, _, err = anorak_model.GetPullReview(ctx, pr.ID); err != nil { // posting moved its reviewers, which the next round reads
		return err
	}
	if err := settlePullReplies(ctx, pr); err != nil {
		return err
	}
	task, err := pullRowTask(ctx, repo, row)
	if err != nil || task != nil && pullRoundRuns(task) {
		return err
	}
	if row.State == anorak_model.PullReviewRunning {
		if task == nil {
			row.State = anorak_model.PullReviewIdle
		} else {
			row.State, row.StateDetail = pullRoundEnd(task)
		}
		if err := anorak_model.SavePullReview(ctx, row, "state", "state_detail"); err != nil {
			return err
		}
		if err := startQueuedPullReview(ctx, repo, pr, row); err != nil {
			return err
		}
	} else if row.State == anorak_model.PullReviewDue && row.Request != nil && !replyRuns(task) { // it waited for a reply turn
		if err := startQueuedPullReview(ctx, repo, pr, row); err != nil {
			return err
		}
	}
	if dropped != "" {
		state, detail, err := droppedState(ctx, repo, row, dropped)
		if err != nil {
			return err
		}
		if state != "" {
			row.State, row.StateDetail = state, detail
			if err := anorak_model.SavePullReview(ctx, row, "state", "state_detail"); err != nil {
				return err
			}
		}
	}
	if row, err = rereadPullRow(ctx, row); err != nil {
		return err
	}
	return startPullReply(ctx, repo, pr, row)
}

// droppedState is the row's state after an answer was dropped for reason: closed for a closed pull request, off when
// reviews are, else dropped, but only over how a round ended, never over a round that runs or a state the gate gave.
func droppedState(ctx context.Context, repo *repo_model.Repository, row *anorak_model.PullReview, reason string) (anorak_model.PullReviewState, *anorak_model.PullReviewDetail, error) {
	if reason == agent.PullDropClosed || reason == agent.PullDropMerged {
		return anorak_model.PullReviewClosed, nil, nil
	}
	if !slices.Contains([]anorak_model.PullReviewState{anorak_model.PullReviewIdle, anorak_model.PullReviewFailed, anorak_model.PullReviewStopped, anorak_model.PullReviewDropped}, row.State) {
		return "", nil, nil
	}
	if s, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID); err != nil || !s.PullReviews {
		return anorak_model.PullReviewOff, nil, err
	}
	return anorak_model.PullReviewDropped, &anorak_model.PullReviewDetail{Reason: reason, UserID: row.RunAsID}, nil
}

// StopPullReview ends the pull request's reviews for now (docs/anorak/agents.md, "What starts a review"): its running
// turn stops with reason pull_closed or reviews_off, the queued request goes, and the row is closed or off.
func StopPullReview(ctx context.Context, pr *issues_model.PullRequest, reason string) error {
	state := map[string]anorak_model.PullReviewState{"pull_closed": anorak_model.PullReviewClosed, "reviews_off": anorak_model.PullReviewOff}[reason]
	if state == "" {
		return fmt.Errorf("no such reason to stop a pull request's reviews: %q", reason)
	}
	return withPullReviewLocked(ctx, pr.ID, func(ctx context.Context) error {
		row, has, err := anorak_model.GetPullReview(ctx, pr.ID)
		if err != nil || !has {
			return err
		}
		repo, err := repo_model.GetRepositoryByID(ctx, row.RepoID)
		if err != nil {
			return err
		}
		return stopPullReviewLocked(ctx, repo, row, state, reason)
	})
}

// stopPullReviewLocked is StopPullReview's work on the row, under the pull request's lock.
func stopPullReviewLocked(ctx context.Context, repo *repo_model.Repository, row *anorak_model.PullReview, state anorak_model.PullReviewState, reason string) error {
	if task, err := pullRowTask(ctx, repo, row); err != nil {
		return err
	} else if task != nil {
		if _, err := appendAgentTask(ctx, repo, task.Index, func(task *anorak_model.AgentTask) (*writePlan, error) {
			if task == nil || !task.Status.IsActive() {
				return &writePlan{done: true}, nil
			}
			return &writePlan{events: stopEvents(task, reason)}, nil
		}); err != nil {
			return err
		}
	}
	row.Request, row.State, row.StateDetail = nil, state, nil
	if err := anorak_model.SavePullReview(ctx, row, "request", "state", "state_detail"); err != nil {
		return err
	}
	postReviewStatuses(ctx, repo, row.WantedHead)
	return nil
}
