// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"math"
	"slices"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"

	"xorm.io/builder"
)

// maxPullRepliesPerDay is how many reply turns a pull request's task starts in 24 hours.
const maxPullRepliesPerDay = 40

// pullReviewReply records c as due in its conversation when it is a reply, by someone who may ask, in a conversation the
// reviewer of the pull request's current task started (docs/anorak/agents.md, "Replies to the reviewer"), in the write
// that moves the row's bookmark; it reports whether it wrote the row.
func pullReviewReply(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, row *anorak_model.PullReview, c *issues_model.Comment) (bool, error) {
	if pr.Issue.IsClosed || pr.HasMerged || c.ReviewID == 0 || row.TaskIndex == 0 {
		return false, nil
	}
	if made, err := db.Exist[anorak_model.AgentMadeComment](ctx, builder.Eq{"comment_id": c.ID}); err != nil || made {
		return false, err
	}
	first, err := pullConversationFirst(ctx, c)
	if err != nil || first == nil || first.ID == c.ID {
		return false, err
	}
	marker, has, err := db.Get[anorak_model.AgentMadeComment](ctx, builder.Eq{"comment_id": first.ID})
	if err != nil || !has || marker.Source != anorak_model.MadeCommentReviewer || marker.Kind != anorak_model.MadeCommentCode ||
		marker.TaskID == 0 || marker.TaskIndex != row.TaskIndex {
		return false, err
	}
	conv, has, err := anorak_model.GetPullConversation(ctx, pr.ID, first.ID)
	if err != nil {
		return false, err
	}
	if has && conv.TurnID != "" && c.PosterID == row.RunAsID { // the reviewer's own reply, seen before its marker
		turn, has, err := anorak_model.GetAgentTurn(ctx, conv.TurnID)
		if err != nil || has && turn.ReplyText != "" && turn.PullPost == "" && turn.ReplyText == c.Content {
			return false, err
		}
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
	turn, has, err := anorak_model.GetAgentTurn(ctx, marker.TurnID)
	if err != nil || !has {
		return false, err
	}
	return true, db.WithTx(ctx, func(ctx context.Context) error {
		err := anorak_model.RecordPullReply(ctx, &anorak_model.PullConversation{
			RepoID: repo.ID, PullID: pr.ID, FirstCommentID: first.ID, ReviewerID: reviewerOf(turn).ID,
		}, c.ID)
		if err != nil {
			return err
		}
		return anorak_model.SavePullReview(ctx, row, "comments_through")
	})
}

// pullConversationCond selects the code comments of c's conversation: Gitea threads a reply under the review, file and
// line of the comment it answers.
func pullConversationCond(c *issues_model.Comment) builder.Cond {
	return builder.Eq{"issue_id": c.IssueID, "type": issues_model.CommentTypeCode, "review_id": c.ReviewID, "tree_path": c.TreePath, "line": c.Line}
}

// pullConversationFirst is the first comment of c's conversation, nil for none.
func pullConversationFirst(ctx context.Context, c *issues_model.Comment) (*issues_model.Comment, error) {
	first := &issues_model.Comment{}
	if has, err := db.GetEngine(ctx).Where(pullConversationCond(c)).OrderBy("id").Get(first); err != nil || !has {
		return nil, err
	}
	return first, nil
}

// startPullReply starts a reply turn for the conversation whose due reply is oldest, under the pull request's lock,
// when the task runs no turn and no round is queued (docs/anorak/agents.md, "Replies to the reviewer"): through the
// gate, within the day's limit, on the reviewer that started the conversation. A reply that can't be answered any more
// counts as handled.
func startPullReply(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, row *anorak_model.PullReview) error {
	if !setting.AnorakAgents.PullReviews || row.Request != nil {
		return nil
	}
	task, err := pullRowTask(ctx, repo, row)
	if err != nil || task == nil || task.Status.IsActive() {
		return err
	}
	conv, has, err := anorak_model.NextDuePullConversation(ctx, pr.ID)
	if err != nil || !has {
		return err
	}
	handled := func() error {
		conv.Through, conv.DueCommentID = max(conv.Through, conv.DueCommentID), 0
		return anorak_model.SavePullConversation(ctx, conv, "through", "due_comment_id")
	}
	if state, err := pullReviewGate(ctx, repo, pr, row, anorak_model.PullReviewReply); err != nil || state != anorak_model.PullReviewGo {
		return err
	}
	marker, has, err := db.Get[anorak_model.AgentMadeComment](ctx, builder.Eq{"comment_id": conv.FirstCommentID})
	if err != nil {
		return err
	}
	if !has || marker.TaskID != task.ID {
		return handled()
	}
	turns, err := pullReplyTurns(ctx, task)
	if err != nil {
		return err
	}
	if i := slices.IndexFunc(turns, func(t *anorak_model.AgentTurn) bool { return t.Review.Pull.Reply.CommentID == conv.DueCommentID }); i >= 0 {
		conv.TurnID = turns[i].TurnID // asked for before a crash lost the conversation's write
		if err := anorak_model.SavePullConversation(ctx, conv, "turn_id"); err != nil {
			return err
		}
		return settlePullReplies(ctx, pr)
	}
	if len(turns) >= maxPullRepliesPerDay {
		return nil
	}
	started, has, err := anorak_model.GetAgentTurn(ctx, marker.TurnID)
	if err != nil {
		return err
	}
	ticked, err := pullTicked(ctx, repo)
	if err != nil {
		return err
	}
	if !has || !slices.ContainsFunc(ticked, func(c agent.Copy) bool { return c.ID == reviewerOf(started).ID }) {
		return handled()
	}
	reviewed, has, err := db.Get[anorak_model.AgentMadeComment](ctx, builder.Eq{"review_id": marker.ReviewID, "kind": anorak_model.MadeCommentReview})
	if err != nil {
		return err
	}
	ask, err := pullReplyThread(ctx, conv)
	if err != nil {
		return err
	}
	if !has || ask == nil {
		return handled()
	}
	reviewer, err := currentCopy(ctx, task.DriverID, reviewerOf(started))
	if err != nil {
		return err
	}
	if err := pr.LoadIssue(ctx); err != nil {
		return err
	}
	if err := pr.Issue.LoadPoster(ctx); err != nil {
		return err
	}
	pull := pullFields(pr, row.Base.Seq, false)
	pull.Reply = &agent.PullReply{CommentID: conv.DueCommentID}
	change := agent.ReviewRange{BaseSHA: reviewed.BaseSHA, HeadSHA: reviewed.HeadSHA, Pull: &pull}
	turnID, wrote, skipped := newAgentID(), false, false
	if _, err := appendAgentTask(ctx, repo, task.Index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil {
			return nil, errAgentsNotFound
		}
		if task.Status.IsActive() {
			return &writePlan{done: true}, nil
		}
		l, err := newLoop(ctx, repo, task)
		if err != nil {
			return nil, err
		}
		l.pull = &pullRound{}
		switch {
		case !l.reviews(reviewer.Engine):
			l.skip(reviewer, agent.ReviewNoReviews)
		case !l.hostRuns(agent.ExtensionPullReviews):
			l.skip(reviewer, agent.ReviewHostUnsupported)
		}
		if skipped = len(l.events) > 0; skipped {
			return &writePlan{events: l.events}, nil
		}
		login, err := reviewLogin(ctx, repo, task.DriverID, reviewer.AIModel)
		if err != nil {
			return nil, err
		}
		if skipped = login == ""; skipped {
			l.skip(reviewer, agent.ReviewNotConnected)
			return &writePlan{events: l.events}, nil
		}
		requested, _ := json.Marshal(ask)
		turn, _ := json.Marshal(agent.TurnStarted{Mode: agent.PhaseReview, Identity: turnIdentity(repo, reviewer, task.DriverID, task.DriverID, login), Review: &change})
		system := agent.Actor{Type: agent.ActorSystem}
		wrote = true
		return &writePlan{events: startsTurn(
			agent.Envelope{Kind: agent.KindPullReplyRequested, Actor: system, Data: requested},
			agent.Envelope{Kind: agent.KindTurnStarted, Turn: turnID, Actor: system, Data: turn},
		)}, nil
	}); err != nil {
		return err
	}
	if skipped {
		return handled()
	}
	if !wrote { // another turn started meanwhile: the reply waits for it
		return nil
	}
	conv.TurnID, conv.Through = turnID, ask.Through
	return anorak_model.SavePullConversation(ctx, conv, "turn_id", "through")
}

// pullReplyThread is the pull.reply_requested of the conversation's due reply: its last 20 comments, an agent's named
// as such, through the newest; nil when the due reply is gone.
func pullReplyThread(ctx context.Context, conv *anorak_model.PullConversation) (*agent.PullReplyRequested, error) {
	first, err := issues_model.GetCommentByID(ctx, conv.FirstCommentID)
	if issues_model.IsErrCommentNotExist(err) {
		return nil, nil //nolint:nilnil // the conversation is gone
	} else if err != nil {
		return nil, err
	}
	var comments issues_model.CommentList
	if err := db.GetEngine(ctx).Where(pullConversationCond(first)).OrderBy("id").Find(&comments); err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(comments, func(c *issues_model.Comment) bool { return c.ID == conv.DueCommentID }) {
		return nil, nil //nolint:nilnil // the due reply was deleted
	}
	if err := comments.LoadPosters(ctx); err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(comments))
	for _, c := range comments {
		ids = append(ids, c.ID)
	}
	var made []int64
	if err := db.GetEngine(ctx).Table(new(anorak_model.AgentMadeComment)).In("comment_id", ids).Cols("comment_id").Find(&made); err != nil {
		return nil, err
	}
	line := first.UnsignedLine()
	if line > math.MaxInt32 {
		line = 0
	}
	ask := &agent.PullReplyRequested{CommentID: conv.DueCommentID, Through: comments[len(comments)-1].ID, Path: first.TreePath, Line: int(line)}
	for _, c := range comments[max(0, len(comments)-agent.MaxPullThread):] {
		author := c.Poster.Name
		if slices.Contains(made, c.ID) {
			author += " (agent)"
		}
		ask.Thread = append(ask.Thread, agent.PullThreadComment{Author: cutUTF8(author, 255), Text: cutUTF8(c.Content, 4*1024)})
	}
	return ask, nil
}

// pullReplyTurns are the task's reply turns started in the last 24 hours, for the limit.
func pullReplyTurns(ctx context.Context, task *anorak_model.AgentTask) ([]*anorak_model.AgentTurn, error) {
	var turns []*anorak_model.AgentTurn
	if err := db.GetEngine(ctx).Where(builder.Eq{"task_id": task.ID, "mode": agent.PhaseReview}.
		And(builder.Gt{"started_unix": time.Now().Add(-24 * time.Hour).Unix()})).OrderBy("seq").Find(&turns); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(turns, func(t *anorak_model.AgentTurn) bool {
		return t.Review == nil || t.Review.Pull == nil || t.Review.Pull.Reply == nil
	}), nil
}

// settlePullReplies ends the reply turns of the pull request's conversations that ended and whose answer, if any, was
// posted or dropped: a reply that came in above what the turn read stays due for the next one.
func settlePullReplies(ctx context.Context, pr *issues_model.PullRequest) error {
	convs, err := anorak_model.RunningPullConversations(ctx, pr.ID)
	if err != nil {
		return err
	}
	for _, conv := range convs {
		turn, has, err := anorak_model.GetAgentTurn(ctx, conv.TurnID)
		if err != nil {
			return err
		}
		if has && (turn.EndedUnix == 0 || turn.ReplyText != "" && turn.PullPost == "") {
			continue
		}
		if has && turn.Review != nil && turn.Review.Pull != nil && turn.Review.Pull.Reply != nil {
			conv.Through = max(conv.Through, turn.Review.Pull.Reply.CommentID)
		}
		conv.TurnID = ""
		if conv.DueCommentID <= conv.Through {
			conv.DueCommentID = 0
		}
		if err := anorak_model.SavePullConversation(ctx, conv, "turn_id", "through", "due_comment_id"); err != nil {
			return err
		}
	}
	return nil
}
