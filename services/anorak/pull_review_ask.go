// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// pullCommentsPage is how many comments above the bookmark one read takes.
const pullCommentsPage = 50

// notePullComments handles a new comment of a pull request for its reviews; it only logs, as the pass reads what it
// loses.
func notePullComments(ctx context.Context, issue *issues_model.Issue, c *issues_model.Comment) {
	if !setting.AnorakAgents.PullReviews || !issue.IsPull || c == nil {
		return
	}
	made, err := db.Exist[anorak_model.AgentMadeComment](ctx, builder.Eq{"comment_id": c.ID})
	if err != nil || made { // posted under the pull request's lock, which its poster still holds
		if err != nil {
			log.Error("%s the marker of comment %d: %v", logPrefix, c.ID, err)
		}
		return
	}
	pr, err := issues_model.GetPullRequestByIssueID(ctx, issue.ID)
	if err == nil {
		err = pullReviewComments(ctx, pr, c.ID)
	}
	if err != nil {
		log.Error("%s the comments of pull request issue %d for its reviews: %v", logPrefix, issue.ID, err)
	}
}

// pullReviewComments handles, under the pull request's lock, its comments above the row's bookmark and the comment own
// (docs/anorak/agents.md, "`/review`, Review again and the yes").
func pullReviewComments(ctx context.Context, pr *issues_model.PullRequest, own int64) error {
	if err := pr.LoadBaseRepo(ctx); err != nil {
		return err
	}
	return withPullReviewLocked(ctx, pr.ID, func(ctx context.Context) error {
		fresh, err := lockedPull(ctx, pr)
		if err != nil {
			return err
		}
		return pullReviewCommentsLocked(ctx, fresh.BaseRepo, fresh, own)
	})
}

// lockedPull reads the pull request and its issue again under its lock, so a close or merge that landed before the
// lock is seen.
func lockedPull(ctx context.Context, pr *issues_model.PullRequest) (*issues_model.PullRequest, error) {
	fresh, err := issues_model.GetPullRequestByID(ctx, pr.ID)
	if err != nil {
		return nil, err
	}
	fresh.BaseRepo = pr.BaseRepo
	return fresh, fresh.LoadIssue(ctx)
}

// pullReviewCommentsLocked is pullReviewComments' work: each comment above the bookmark in order, a /review a person
// may ask asked for, and a reply to the reviewer recorded, in the write that moves the bookmark past it, every other one
// passed over; then a due reply starts when it can. own, the hook's comment,
// is handled also below the bookmark, as a comment can commit after a higher one; the request's ID keeps it to once.
// A row the hook's comment makes starts its bookmark just below it.
func pullReviewCommentsLocked(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, own int64) error {
	s, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID)
	if err != nil || !s.PullReviews || !AgentsEligible(ctx, repo) { // switching on moves the bookmark past these
		return err
	}
	row, has, err := anorak_model.GetPullReview(ctx, pr.ID)
	if err != nil || !has && own == 0 {
		return err
	}
	if !has {
		if err := pullTransition(ctx, pr, anorak_model.PullReviewReconcile, own); err != nil {
			return err
		}
		if row, err = rereadPullRow(ctx, &anorak_model.PullReview{PullID: pr.ID}); err != nil {
			return err
		}
	}
	if own > 0 && own <= row.CommentsThrough {
		c, err := issues_model.GetCommentByID(ctx, own)
		if err != nil && !issues_model.IsErrCommentNotExist(err) {
			return err
		}
		if err == nil && c.IssueID == pr.IssueID {
			if asked, err := pullReviewComment(ctx, repo, pr, row, c); err != nil {
				return err
			} else if asked {
				if row, err = rereadPullRow(ctx, row); err != nil {
					return err
				}
			}
		}
	}
	for {
		var page []*issues_model.Comment
		if err := db.GetEngine(ctx).Where(builder.Eq{"issue_id": pr.IssueID}.And(builder.Gt{"id": row.CommentsThrough})).
			OrderBy("id").Limit(pullCommentsPage).Find(&page); err != nil {
			return err
		}
		moved := false
		for _, c := range page {
			row.CommentsThrough = c.ID
			asked, err := pullReviewComment(ctx, repo, pr, row, c)
			if err != nil {
				return err
			}
			if moved = !asked; asked { // the round's write moved what the gate reads, its rounds among them
				if row, err = rereadPullRow(ctx, row); err != nil {
					return err
				}
			}
		}
		if moved {
			if err := anorak_model.SavePullReview(ctx, row, "comments_through"); err != nil {
				return err
			}
		}
		if len(page) < pullCommentsPage {
			return startPullReply(ctx, repo, pr, row)
		}
	}
}

// pullReviewComment asks for a full review when c is a /review a person who may ask wrote on an open pull request, or
// records a reply to the reviewer, writing the row's bookmark with it; it reports whether it wrote the row.
func pullReviewComment(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, row *anorak_model.PullReview, c *issues_model.Comment) (bool, error) {
	if c.Type == issues_model.CommentTypeCode {
		return pullReviewReply(ctx, repo, pr, row, c)
	}
	if c.Type != issues_model.CommentTypeComment || pr.Issue.IsClosed || pr.HasMerged {
		return false, nil
	}
	if word, _ := splitCommand(commentCommand(c.Content)); word != "/review" {
		return false, nil
	}
	if made, err := db.Exist[anorak_model.AgentMadeComment](ctx, builder.Eq{"comment_id": c.ID}); err != nil || made {
		return false, err
	}
	poster, err := user_model.GetUserByID(ctx, c.PosterID)
	if user_model.IsErrUserNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if may, err := pullMayAsk(ctx, repo, pr, row, poster); err != nil || !may {
		return false, err
	}
	head, err := pullHead(ctx, repo, pr)
	if err != nil {
		return false, err
	}
	_, err = askPullReview(ctx, repo, pr, row, head, PullReviewAsk{ID: pullCommentID(c.ID), Full: true, Why: anorak_model.PullReviewCommand}, "comments_through")
	return true, err
}

// pullCommentID is the request ID of a /review comment.
func pullCommentID(id int64) string { return "comment:" + strconv.FormatInt(id, 10) }

// pullMayAsk is whether u may ask for a review of the pull request: Code write on its repository, or its poster while a
// writer's yes holds (one that needs no yes has a writer as poster).
func pullMayAsk(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, row *anorak_model.PullReview, u *user_model.User) (bool, error) {
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, u)
	if err != nil || perm.CanWrite(unit_model.TypeCode) {
		return err == nil, err
	}
	if u.ID != pr.Issue.PosterID {
		return false, nil
	}
	return pullReviewCleared(ctx, row, pr)
}

// The actions of Review again and the yes.
const (
	PullReviewAgain = "review"
	PullReviewYes   = "yes"
)

// PullReviewAnswer is what Review again and the yes answer: the row's state, whether a request waits on it, and
// whether this one changed nothing in the request already queued.
type PullReviewAnswer struct {
	State         anorak_model.PullReviewState `json:"state"`
	Queued        bool                         `json:"queued"`
	AlreadyQueued bool                         `json:"already_queued"`
}

// AskPullReviewAs is Review again (action review) and the yes (action yes) for the head the doer's page showed
// (docs/anorak/agents.md, "`/review`, Review again and the yes"). Under the pull request's lock, a key used before
// answers as it did then; a first request checks the head and the state, the yes records who gave it, and both ask
// through the gate. The answer's receipt is written once the request is recorded: a crash before it leaves the request's
// ID queued or written, so a retry starts nothing and answers the row as it is.
func AskPullReviewAs(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, pr *issues_model.PullRequest, action, head, key string) (*PullReviewAnswer, error) {
	if !setting.AnorakAgents.PullReviews || !AgentsEligible(ctx, repo) {
		return nil, errAgentsNotFound
	}
	if key == "" {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "an Idempotency-Key is required")
	}
	if action != PullReviewAgain && action != PullReviewYes || !fullCommitID.MatchString(head) {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "action must be review or yes, and head the full commit ID")
	}
	pr.BaseRepo = repo
	clientKey := serverDigest(strconv.FormatInt(doer.ID, 10), strconv.FormatInt(repo.ID, 10), "pull:"+strconv.FormatInt(pr.ID, 10), "agent-review", key)
	request := serverDigest(action, head)
	var answer *PullReviewAnswer
	err := withPullReviewLocked(ctx, pr.ID, func(ctx context.Context) error {
		receipt, has, err := db.Get[anorak_model.AgentReceipt](ctx, builder.Eq{"client_key": clientKey})
		if err != nil {
			return err
		}
		if has {
			if receipt.Request != request {
				return errKeyReused
			}
			answer = &PullReviewAnswer{}
			return json.Unmarshal([]byte(receipt.Response), answer)
		}
		fresh, err := lockedPull(ctx, pr)
		if err != nil {
			return err
		}
		if answer, err = askPullReviewAs(ctx, doer, repo, fresh, action, head, "key:"+clientKey); err != nil {
			return err
		}
		b, err := json.Marshal(answer)
		if err != nil {
			return err
		}
		return db.Insert(ctx, &anorak_model.AgentReceipt{
			OwnerID: repo.OwnerID, RepoID: repo.ID, ClientKey: clientKey, Request: request, State: anorak_model.ReceiptDone,
			Response: string(b), DoneUnix: timeutil.TimeStampNow(),
		})
	})
	return answer, err
}

// askPullReviewAs is AskPullReviewAs' work under the pull request's lock, for the request ID id.
func askPullReviewAs(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, pr *issues_model.PullRequest, action, head, id string) (*PullReviewAnswer, error) {
	s, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	row, has, err := anorak_model.GetPullReview(ctx, pr.ID)
	if err != nil {
		return nil, err
	}
	if has && row.Request != nil && slices.Contains(row.Request.IDs, id) { // a retry whose first try lost its receipt
		return pullAnswer(row, true), nil
	}
	if task, err := pullRowTask(ctx, repo, row); err != nil {
		return nil, err
	} else if task != nil {
		if written, err := anorak_model.WrittenPullRequestIDs(ctx, task.ID, []string{id}); err != nil || len(written) > 0 {
			return pullAnswer(row, true), err
		}
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return nil, err
	}
	writer := perm.CanWrite(unit_model.TypeCode)
	if action == PullReviewYes && !writer {
		return nil, agentErr(http.StatusForbidden, "forbidden", "Only people with write access can say yes to this review")
	}
	if action == PullReviewAgain && !writer && doer.ID != pr.Issue.PosterID { // its author, a reader, waits for a yes below
		return nil, agentErr(http.StatusForbidden, "forbidden", "Only people with write access, and the pull request's author once its review is allowed, can ask for a review")
	}
	state := func(st anorak_model.PullReviewState, msg string) error {
		e := agentErr(http.StatusConflict, "state", "%s", msg)
		e.Current = map[string]any{"state": st}
		return e
	}
	if !s.PullReviews {
		return nil, state(anorak_model.PullReviewOff, "Pull request reviews are off.")
	}
	if pr.Issue.IsClosed || pr.HasMerged {
		return nil, state(anorak_model.PullReviewClosed, "This pull request is closed")
	}
	now, err := pullHead(ctx, repo, pr)
	if err != nil {
		return nil, err
	}
	if head != now {
		return nil, agentErr(http.StatusConflict, "moved", "New commits arrived. Look at them and click again.")
	}
	if !has { // made as the pass would make it
		if err := pullTransition(ctx, pr, anorak_model.PullReviewReconcile, 0); err != nil {
			return nil, err
		}
		if row, err = rereadPullRow(ctx, &anorak_model.PullReview{PullID: pr.ID}); err != nil {
			return nil, err
		}
	}
	trusted, err := pullFromWriter(ctx, repo, pr)
	if err != nil {
		return nil, err
	}
	cleared, err := pullReviewCleared(ctx, row, pr)
	if err != nil {
		return nil, err
	}
	needsYes := !trusted && !cleared
	ask := PullReviewAsk{ID: id, Full: true, Why: anorak_model.PullReviewAgain}
	var cols []string
	switch {
	case action == PullReviewYes && !needsYes:
		return nil, state(row.State, "This pull request isn't waiting for a yes")
	case action == PullReviewAgain && needsYes:
		return nil, state(row.State, "This pull request waits for a yes first")
	case action == PullReviewYes:
		if row.ClearedComment, err = pullCommentsThrough(ctx, pr); err != nil {
			return nil, err
		}
		row.ClearedBy, row.ClearedHead = doer.ID, head
		row.AutoSeq++
		ask = PullReviewAsk{ID: id, Also: fmt.Sprintf("auto:%s:%d", head, row.AutoSeq), Why: anorak_model.PullReviewYes}
		cols = []string{"cleared_by", "cleared_head", "cleared_comment", "auto_seq"}
	}
	already, err := askPullReview(ctx, repo, pr, row, head, ask, cols...)
	if err != nil {
		return nil, err
	}
	if row, err = rereadPullRow(ctx, row); err != nil {
		return nil, err
	}
	return pullAnswer(row, already), nil
}

// pullAnswer is the answer the row gives a request.
func pullAnswer(row *anorak_model.PullReview, already bool) *PullReviewAnswer {
	return &PullReviewAnswer{State: row.State, Queued: row.Request != nil, AlreadyQueued: already}
}
