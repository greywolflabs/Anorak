// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"
	"strconv"
	"time"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
	"xorm.io/xorm"
)

// PullReviewState is where a pull request's reviews stand (docs/anorak/agents.md, "The review's tables").
type PullReviewState string

const (
	PullReviewGo          PullReviewState = "" // the gate's answer when a review may run
	PullReviewDue         PullReviewState = "due"
	PullReviewRunning     PullReviewState = "running"
	PullReviewDraft       PullReviewState = "draft"
	PullReviewWaiting     PullReviewState = "waiting"
	PullReviewNotReviewed PullReviewState = "not_reviewed"
	PullReviewNoLogin     PullReviewState = "no_login"
	PullReviewHostUpdate  PullReviewState = "host_update"
	PullReviewLimited     PullReviewState = "limited"
	PullReviewFailed      PullReviewState = "failed"
	PullReviewStopped     PullReviewState = "stopped"
	PullReviewDropped     PullReviewState = "dropped"
	PullReviewIdle        PullReviewState = "idle"
	PullReviewClosed      PullReviewState = "closed"
	PullReviewOff         PullReviewState = "off"
)

// PullReviewWhy is what asked for a review.
type PullReviewWhy string

const (
	PullReviewOpened     PullReviewWhy = "opened"
	PullReviewPushed     PullReviewWhy = "pushed"
	PullReviewReady      PullReviewWhy = "ready"
	PullReviewReopened   PullReviewWhy = "reopened"
	PullReviewRetargeted PullReviewWhy = "retargeted"
	PullReviewCommand    PullReviewWhy = "command"
	PullReviewAgain      PullReviewWhy = "again"
	PullReviewYes        PullReviewWhy = "yes"
	PullReviewReconcile  PullReviewWhy = "reconcile"
	PullReviewReply      PullReviewWhy = "reply" // a reply turn, which the rounds' limit doesn't hold
)

// Automatic is whether nobody asked: the pull request changed, or the pass found such a change missed.
func (w PullReviewWhy) Automatic() bool {
	return w != PullReviewCommand && w != PullReviewAgain && w != PullReviewYes && w != PullReviewReply
}

// PullReviewDetail says more about a failed, stopped or dropped state.
type PullReviewDetail struct {
	Reviewer int64  `json:"reviewer,omitzero"`
	Reason   string `json:"reason,omitzero"`
	UserID   int64  `json:"user_id,omitzero"`
}

// PullReviewBase is the base branch and its merge base as the server last took them into account, and a counter raised
// when a new base branch changes what the pull request brings.
type PullReviewBase struct {
	Branch    string `json:"branch,omitzero"`
	MergeBase string `json:"merge_base,omitzero"`
	Seq       int64  `json:"seq,omitzero"`
}

// PullReviewRequest is the one queued request.
type PullReviewRequest struct {
	IDs  []string           `json:"ids"`
	Head string             `json:"head"`
	Full bool               `json:"full,omitzero"`
	Why  PullReviewWhy      `json:"why"`
	Unix timeutil.TimeStamp `json:"unix"`
}

// PullReviewRound is a round's first request ID and when it started.
type PullReviewRound struct {
	ID   string             `json:"id"`
	Unix timeutil.TimeStamp `json:"unix"`
}

// PullReviewer is the head a reviewer's latest posted answer read, the base counter then, and that answer's turn.
type PullReviewer struct {
	ID      int64  `json:"id"`
	Head    string `json:"head"`
	BaseSeq int64  `json:"base_seq,omitzero"`
	Turn    string `json:"turn"`
}

// PullReview is a pull request's reviews, the durable record the reconciliation pass works from. Every write holds the
// pull request's lock (PullReviewLockKey), but for the task projection's atomic updates.
type PullReview struct {
	ID              int64
	RepoID          int64              `xorm:"INDEX NOT NULL"`
	PullID          int64              `xorm:"UNIQUE NOT NULL"`
	TaskIndex       int64              `xorm:"NOT NULL DEFAULT 0"` // its current task, 0 for none
	RunAsID         int64              `xorm:"NOT NULL DEFAULT 0"` // that task's person
	TaskSeq         int64              `xorm:"NOT NULL DEFAULT 0"` // how many of its tasks were deleted, in the next one's create key
	State           PullReviewState    `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"`
	StateDetail     *PullReviewDetail  `xorm:"JSON TEXT"`
	WantedHead      string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	Base            PullReviewBase     `xorm:"JSON TEXT"`
	AutoSeq         int64              `xorm:"NOT NULL DEFAULT 0"`
	ReopenComment   int64              `xorm:"NOT NULL DEFAULT 0"` // the latest reopen counted as a transition
	Request         *PullReviewRequest `xorm:"JSON TEXT"`
	Rounds          []PullReviewRound  `xorm:"JSON TEXT"`
	Reviewers       []PullReviewer     `xorm:"JSON TEXT"`
	AnswersDue      bool               `xorm:"NOT NULL DEFAULT false"`
	CommentsThrough int64              `xorm:"NOT NULL DEFAULT 0"`
	StatusGen       int64              `xorm:"NOT NULL DEFAULT 0"`
	StatusDue       bool               `xorm:"NOT NULL DEFAULT false"`
	RetryAfter      timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	Failures        int                `xorm:"NOT NULL DEFAULT 0"`
	ClearedBy       int64              `xorm:"NOT NULL DEFAULT 0"`
	ClearedHead     string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	ClearedComment  int64              `xorm:"NOT NULL DEFAULT 0"`
	UpdatedUnix     timeutil.TimeStamp `xorm:"updated INDEX"`
}

func (*PullReview) TableName() string { return "anorak_pull_review" }

// PullRound is a pull request task's latest round as its journal tells it: its request IDs, the first being its own, where
// it starts, the head and base counter it reads, the reviewer whose turn runs, the first reviewer that gave no answer and why, and
// the person who stopped it.
type PullRound struct {
	IDs       []string          `json:"ids"`
	Seq       int64             `json:"seq,omitzero"` // of its first event, so a turn after it is the round's
	Head      string            `json:"head,omitzero"`
	BaseSeq   int64             `json:"base_seq,omitzero"`
	Full      bool              `json:"full,omitzero"`
	Reviewer  int64             `json:"reviewer,omitzero"`
	Turn      string            `json:"turn,omitzero"`
	Miss      *PullReviewDetail `json:"miss,omitzero"`
	StoppedBy int64             `json:"stopped_by,omitzero"`
}

// PullRequestID indexes the request IDs a pull request task's journal holds, so a request is known as written without
// reading the journal; the projection writes it, so a catch-up rebuilds it.
type PullRequestID struct {
	ID        int64
	RepoID    int64  `xorm:"INDEX NOT NULL"`
	PullID    int64  `xorm:"INDEX NOT NULL"`
	TaskID    int64  `xorm:"UNIQUE(task_request) NOT NULL"`
	RequestID string `xorm:"VARCHAR(100) UNIQUE(task_request) NOT NULL"`
	Round     string `xorm:"VARCHAR(100) NOT NULL"` // the round's own ID
}

func (*PullRequestID) TableName() string { return "anorak_pull_request_id" }

func init() {
	db.RegisterModel(new(PullReview))
	db.RegisterModel(new(PullRequestID))
}

// PullReviewLockKey is the pull request's lock.
func PullReviewLockKey(pullID int64) string {
	return "anorak_pull_review:" + strconv.FormatInt(pullID, 10)
}

// RoundsSince counts the rounds that started at since or later, each once.
func (r *PullReview) RoundsSince(since timeutil.TimeStamp) int {
	var ids []string
	for _, round := range r.Rounds {
		if round.Unix >= since && !slices.Contains(ids, round.ID) {
			ids = append(ids, round.ID)
		}
	}
	return len(ids)
}

// GetPullReview reads the pull request's row.
func GetPullReview(ctx context.Context, pullID int64) (*PullReview, bool, error) {
	r := &PullReview{}
	has, err := db.GetEngine(ctx).Where("pull_id = ?", pullID).Get(r)
	return r, has, err
}

// pullStatusCols are the columns the anorak-review check reads.
var pullStatusCols = []string{"state", "state_detail", "wanted_head", "base", "task_index", "request", "cleared_by", "cleared_head"}

// SavePullReview inserts a new row or updates the columns of a stored one. A write of a column the check reads raises
// status_gen and makes the check due, in the same write, and so for every other open row on the head it left or
// took, whose check is that commit's too.
func SavePullReview(ctx context.Context, r *PullReview, cols ...string) error {
	if r.ID != 0 && !slices.ContainsFunc(cols, func(c string) bool { return slices.Contains(pullStatusCols, c) }) {
		_, err := db.GetEngine(ctx).ID(r.ID).Cols(cols...).Update(r)
		return err
	}
	return db.WithTx(ctx, func(ctx context.Context) error {
		heads := []string{r.WantedHead}
		r.StatusDue = true
		if r.ID == 0 {
			r.StatusGen = 1
			if err := db.Insert(ctx, r); err != nil {
				return err
			}
		} else {
			was := &PullReview{}
			if _, err := db.GetEngine(ctx).ID(r.ID).Cols("wanted_head", "status_gen").Get(was); err != nil {
				return err
			}
			if _, err := db.GetEngine(ctx).ID(r.ID).Incr("status_gen").Cols(append(slices.Clone(cols), "status_due")...).Update(r); err != nil {
				return err
			}
			r.StatusGen = was.StatusGen + 1
			heads = append(heads, was.WantedHead)
		}
		return markPullStatusDue(ctx, r.RepoID, r.ID, heads)
	})
}

// markPullStatusDue makes the check due on the repository's other open rows at the heads.
func markPullStatusDue(ctx context.Context, repoID, exceptID int64, heads []string) error {
	heads = slices.DeleteFunc(slices.Clone(heads), func(h string) bool { return h == "" })
	if len(heads) == 0 {
		return nil
	}
	_, err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID}.And(builder.Neq{"id": exceptID, "state": PullReviewClosed}).And(builder.In("wanted_head", heads))).
		Incr("status_gen").Cols("status_due").Update(&PullReview{StatusDue: true})
	return err
}

// OpenPullReviewsAt are the rows of the repository's open pull requests whose head is sha, by pull request number.
func OpenPullReviewsAt(ctx context.Context, repoID int64, sha string) ([]*PullReview, error) {
	var rows []*PullReview
	return rows, db.GetEngine(ctx).Table("anorak_pull_review").Select("anorak_pull_review.*").
		Join("INNER", "pull_request", "pull_request.id = anorak_pull_review.pull_id").
		Join("INNER", "issue", "issue.id = pull_request.issue_id").
		Where(builder.Eq{"anorak_pull_review.repo_id": repoID, "anorak_pull_review.wanted_head": sha, "issue.is_closed": false, "pull_request.has_merged": false}.
			And(builder.Neq{"anorak_pull_review.state": PullReviewClosed})).
		OrderBy("pull_request.`index`").Find(&rows)
}

// ClearPullStatusDue records the row's check as written, unless the row changed since status_gen was read.
func ClearPullStatusDue(ctx context.Context, id, gen int64) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"id": id, "status_gen": gen}).Cols("status_due").Update(&PullReview{})
	return err
}

// ProjectPullStatus makes the check of the task's pull request due while its row is the task's: a round started, or a
// turn of it ended.
func ProjectPullStatus(ctx context.Context, task *AgentTask) error {
	_, err := db.GetEngine(ctx).Where("pull_id = ? AND repo_id = ? AND task_index = ?", task.PullID, task.RepoID, task.Index).
		Incr("status_gen").Cols("status_due").Update(&PullReview{StatusDue: true})
	return err
}

// AddPullRequestIDs records a round's request IDs, each once.
func AddPullRequestIDs(ctx context.Context, task *AgentTask, ids []string) error {
	for _, id := range ids {
		if has, err := db.Exist[PullRequestID](ctx, builder.Eq{"task_id": task.ID, "request_id": id}); err != nil || has {
			if err != nil {
				return err
			}
			continue
		}
		if err := db.Insert(ctx, &PullRequestID{RepoID: task.RepoID, PullID: task.PullID, TaskID: task.ID, RequestID: id, Round: ids[0]}); err != nil {
			return err
		}
	}
	return nil
}

// WrittenPullRequestIDs are those of ids the task's journal holds.
func WrittenPullRequestIDs(ctx context.Context, taskID int64, ids []string) ([]string, error) {
	var out []string
	if len(ids) == 0 {
		return out, nil
	}
	err := db.GetEngine(ctx).Table(new(PullRequestID)).Where(builder.Eq{"task_id": taskID}.And(builder.In("request_id", ids))).Cols("request_id").Find(&out)
	return out, err
}

// ProjectPullRound adds a round's first ID and start to its pull request's rows while the row's task is this one,
// dropping the rounds older than 24 hours before it, so the limit counts rounds.
func ProjectPullRound(ctx context.Context, task *AgentTask, round PullReviewRound) error {
	return updateTaskPullReview(ctx, task, func(r *PullReview) (string, bool) {
		if slices.ContainsFunc(r.Rounds, func(o PullReviewRound) bool { return o.ID == round.ID }) {
			return "", false
		}
		r.Rounds = append(slices.DeleteFunc(r.Rounds, func(o PullReviewRound) bool { return o.Unix < round.Unix-24*60*60 }), round)
		return "rounds", true
	})
}

// ProjectPullReviewer records the head a reviewer's posted answer read, while the row's task is this one.
func ProjectPullReviewer(ctx context.Context, task *AgentTask, reviewer PullReviewer) error {
	return updateTaskPullReview(ctx, task, func(r *PullReview) (string, bool) {
		r.Reviewers = append(slices.DeleteFunc(r.Reviewers, func(o PullReviewer) bool { return o.ID == reviewer.ID }), reviewer)
		return "reviewers", true
	})
}

// Whether a pull request answer was posted or dropped.
const (
	PullPosted  = "posted"
	PullDropped = "dropped"
)

// pullAnswerTurns selects a task's turns that answered and whose answer is neither posted nor dropped: a
// review.completed or pull.replied in its journal, as the event index keeps it.
func pullAnswerTurns(taskID int64) builder.Cond {
	return builder.Eq{"task_id": taskID, "pull_post": ""}.And(builder.In("turn_id",
		builder.Select("turn_id").From("anorak_agent_event").Where(builder.Eq{"task_id": taskID}.And(builder.In("kind", "review.completed", "pull.replied")))))
}

// WaitingPullAnswers are a pull request task's answers still to post whose turns ended, oldest first.
func WaitingPullAnswers(ctx context.Context, taskID int64) ([]*AgentTurn, error) {
	var turns []*AgentTurn
	return turns, db.GetEngine(ctx).Where(pullAnswerTurns(taskID).And(builder.Neq{"ended_unix": 0})).OrderBy("seq").Find(&turns)
}

// PullRoundTurns are a pull request task's turns from the round that starts at seq on, oldest first.
func PullRoundTurns(ctx context.Context, taskID, seq int64) ([]*AgentTurn, error) {
	var turns []*AgentTurn
	return turns, db.GetEngine(ctx).Where(builder.Eq{"task_id": taskID}.And(builder.Gt{"seq": seq})).OrderBy("seq").Find(&turns)
}

// ProjectPullAnswered records a pull request task's answer on its turn, posted or dropped (empty for a new answer), with
// cols of the turn from t, and on the row while it is the task's: whether an answer still waits, and that the check has
// changed.
func ProjectPullAnswered(ctx context.Context, task *AgentTask, turnID string, t AgentTurn, cols ...string) error {
	if t.PullPost != "" {
		cols = append(cols, "pull_post")
	}
	if len(cols) > 0 {
		if _, err := db.GetEngine(ctx).Where("task_id = ? AND turn_id = ?", task.ID, turnID).Cols(cols...).Update(&t); err != nil {
			return err
		}
	}
	due, err := db.GetEngine(ctx).Where(pullAnswerTurns(task.ID)).Exist(new(AgentTurn))
	if err != nil {
		return err
	}
	_, err = db.GetEngine(ctx).Where("pull_id = ? AND repo_id = ? AND task_index = ?", task.PullID, task.RepoID, task.Index).
		Incr("status_gen").Cols("answers_due", "status_due").Update(&PullReview{AnswersDue: due, StatusDue: true})
	return err
}

// updateTaskPullReview changes one column of the task's pull request row, unless the row moved to another task.
func updateTaskPullReview(ctx context.Context, task *AgentTask, change func(*PullReview) (string, bool)) error {
	r := &PullReview{}
	if has, err := db.GetEngine(ctx).Where("pull_id = ? AND repo_id = ? AND task_index = ?", task.PullID, task.RepoID, task.Index).Get(r); err != nil || !has {
		return err
	}
	col, changed := change(r)
	if !changed {
		return nil
	}
	_, err := db.GetEngine(ctx).ID(r.ID).Cols(col).Update(r)
	return err
}

// DeletePullReview removes a deleted pull request's row.
func DeletePullReview(ctx context.Context, pullID int64) error {
	_, err := db.GetEngine(ctx).Where("pull_id = ?", pullID).Delete(new(PullReview))
	return err
}

// GetPullReviewByID reads a row by its ID.
func GetPullReviewByID(ctx context.Context, id int64) (*PullReview, bool, error) {
	r := &PullReview{}
	has, err := db.GetEngine(ctx).ID(id).Get(r)
	return r, has, err
}

// pullReviewsJoined is the rows with their pull requests and issues, which a row may outlive for a moment.
func pullReviewsJoined(ctx context.Context) *xorm.Session {
	return db.GetEngine(ctx).Table("anorak_pull_review").
		Join("LEFT", "pull_request", "pull_request.id = anorak_pull_review.pull_id").
		Join("LEFT", "issue", "issue.id = pull_request.issue_id")
}

// pullClosed is whether the row's pull request is closed or merged.
var pullClosed = builder.Eq{"issue.is_closed": true}.Or(builder.Eq{"pull_request.has_merged": true})

// FlaggedPullReviews are up to n rows with work flagged and not backing off, the least recently handled first: a request
// or a reply with no turn due on a row unchanged for a minute, an answer or a check due, a round the row says runs on a
// closed pull request.
func FlaggedPullReviews(ctx context.Context, now timeutil.TimeStamp, n int) ([]int64, error) {
	var ids []int64
	return ids, pullReviewsJoined(ctx).Where(builder.Lte{"anorak_pull_review.retry_after": now}.And(builder.Or(
		builder.NotNull{"anorak_pull_review.request"}.And(builder.Lt{"anorak_pull_review.updated_unix": now - 60}),
		builder.Eq{"anorak_pull_review.answers_due": true},
		builder.Eq{"anorak_pull_review.status_due": true},
		builder.Eq{"anorak_pull_review.state": PullReviewRunning}.And(pullClosed),
		builder.Lt{"anorak_pull_review.updated_unix": now - 60}.And(builder.Exists(builder.Select("1").From("anorak_pull_conversation").
			Where(builder.Expr("anorak_pull_conversation.pull_id = anorak_pull_review.pull_id").And(pullReplyDue)))),
	))).OrderBy("anorak_pull_review.updated_unix, anorak_pull_review.id").Limit(n).Cols("anorak_pull_review.id").Find(&ids)
}

// PullReviewsAfter are up to n rows after the ID after, not backing off and not in skip, in repositories with reviews
// on, but for those closed on a closed or merged pull request, which agree and so have nothing to lose.
func PullReviewsAfter(ctx context.Context, after int64, now timeutil.TimeStamp, skip []int64, n int) ([]int64, error) {
	var ids []int64
	return ids, pullReviewsJoined(ctx).
		Join("INNER", "anorak_agent_repo", "anorak_agent_repo.repo_id = anorak_pull_review.repo_id").
		Where(builder.Gt{"anorak_pull_review.id": after}.And(builder.Lte{"anorak_pull_review.retry_after": now}).
			And(builder.Eq{"anorak_agent_repo.pull_reviews": true}).And(builder.NotIn("anorak_pull_review.id", skip)).
			And(builder.Not{builder.Eq{"anorak_pull_review.state": PullReviewClosed}.And(pullClosed)})).
		OrderBy("anorak_pull_review.id").Limit(n).Cols("anorak_pull_review.id").Find(&ids)
}

// maxPullRetry is the longest a row whose handling keeps failing waits.
const maxPullRetry = time.Hour

// NotePullReviewHandled records the pass's handling of the row, which moves it to the back of the flagged rows: a
// failure waits a minute, doubled per failure up to an hour; a success clears the wait.
func NotePullReviewHandled(ctx context.Context, r *PullReview, failed bool) error {
	failures, retry := 0, timeutil.TimeStamp(0)
	if failed {
		failures = r.Failures + 1
		wait := time.Minute
		for i := 1; i < failures && wait < maxPullRetry; i++ {
			wait *= 2
		}
		retry = timeutil.TimeStampNow().AddDuration(min(wait, maxPullRetry))
	}
	r.Failures, r.RetryAfter = failures, retry
	_, err := db.GetEngine(ctx).ID(r.ID).Cols("retry_after", "failures").Update(r)
	return err
}

// OpenPullsWithoutReview are up to n open pull requests after the ID after, in repositories with reviews on, that have
// no row.
func OpenPullsWithoutReview(ctx context.Context, after int64, n int) ([]int64, error) {
	var ids []int64
	return ids, db.GetEngine(ctx).Table("pull_request").
		Join("INNER", "issue", "issue.id = pull_request.issue_id").
		Join("INNER", "anorak_agent_repo", "anorak_agent_repo.repo_id = pull_request.base_repo_id").
		Join("LEFT", "anorak_pull_review", "anorak_pull_review.pull_id = pull_request.id").
		Where(builder.Gt{"pull_request.id": after}.And(builder.Eq{"issue.is_closed": false, "pull_request.has_merged": false, "anorak_agent_repo.pull_reviews": true}).
			And(builder.IsNull{"anorak_pull_review.id"})).
		OrderBy("pull_request.id").Limit(n).Cols("pull_request.id").Find(&ids)
}
