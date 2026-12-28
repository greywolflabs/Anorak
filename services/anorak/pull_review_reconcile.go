// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"

	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
)

// The pass's budget of rows, and the fixed shares of it; what a share leaves goes to the cursor.
const (
	pullPassBudget   = 200
	pullShareFlagged = 80
	pullShareClaims  = 20 // of the flagged share, for Apply's claimed suggestions
	pullShareFixes   = 20 // of the flagged share, for fixes still working
	pullShareMissing = 20
	pullShareSweep   = 20
)

var (
	pullReviewCursor  atomic.Int64 // the last row the cursor reached; from the start after a restart
	pullMissingCursor atomic.Int64 // the last pull request without a row looked at
	pullSweepCursor   atomic.Int64 // the repository whose owed statuses went last
)

// reconcilePullReviews heals what a crash or a lost hook left behind in pull request reviews (docs/anorak/agents.md,
// "Healing lost reviews"), in fixed shares of at most 200 rows: rows with work flagged, open pull requests without a
// row, a switch's owed statuses, then the cursor over every row. An error is logged and the pass goes on.
func reconcilePullReviews(ctx context.Context) {
	if !setting.AnorakAgents.PullReviews {
		return
	}
	now := timeutil.TimeStampNow()
	claims := settleClaimedSuggestions(ctx, pullShareClaims) // before any pull request's lock: never taken under one
	fixes := settleWorkingFixes(ctx, pullShareFixes)
	flagged, err := anorak_model.FlaggedPullReviews(ctx, now, pullShareFlagged-claims-fixes)
	if err != nil {
		log.Error("%s pull reviews with work flagged: %v", logPrefix, err)
	}
	for _, id := range flagged {
		healPullReview(ctx, id)
	}
	used := claims + fixes + len(flagged) + missingPullReviews(ctx, pullShareMissing) + sweepOwedReviewStatuses(ctx, pullShareSweep)
	cursorPullReviews(ctx, now, pullPassBudget-used, flagged)
}

// cursorPullReviews handles up to n rows after the cursor, going round to the first at the end, once a pass.
func cursorPullReviews(ctx context.Context, now timeutil.TimeStamp, n int, done []int64) {
	for from := pullReviewCursor.Load(); n > 0; {
		ids, err := anorak_model.PullReviewsAfter(ctx, from, now, done, n)
		if err != nil {
			log.Error("%s pull reviews after %d: %v", logPrefix, from, err)
			return
		}
		for _, id := range ids {
			healPullReview(ctx, id)
			pullReviewCursor.Store(id)
		}
		done, n = append(done, ids...), n-len(ids)
		if n == 0 {
			return
		}
		pullReviewCursor.Store(0)
		if from == 0 {
			return
		}
		from = 0
	}
}

// missingPullReviews gives up to n open pull requests without a row theirs, on a cursor of its own: a missed opened, or
// a switch-on that stopped part way. The transition's gate gives an automatic review only to one opened after reviews
// were switched on. It answers how many it looked at.
func missingPullReviews(ctx context.Context, n int) int {
	from := pullMissingCursor.Load()
	ids, err := anorak_model.OpenPullsWithoutReview(ctx, from, n)
	if err != nil {
		log.Error("%s open pull requests without reviews: %v", logPrefix, err)
		return 0
	}
	if len(ids) < n {
		pullMissingCursor.Store(0)
		if from != 0 {
			more, err := anorak_model.OpenPullsWithoutReview(ctx, 0, n-len(ids))
			if err != nil {
				log.Error("%s open pull requests without reviews: %v", logPrefix, err)
			}
			ids = append(ids, slices.DeleteFunc(more, func(id int64) bool { return slices.Contains(ids, id) })...)
		}
	}
	for _, id := range ids {
		pr, err := issues_model.GetPullRequestByID(ctx, id)
		if err == nil {
			err = pullReviewDue(ctx, pr, anorak_model.PullReviewReconcile)
		}
		if err != nil {
			log.Error("%s the reviews of pull request %d without a row: %v", logPrefix, id, err)
		}
		if len(ids) == n {
			pullMissingCursor.Store(id)
		}
	}
	return len(ids)
}

// sweepOwedReviewStatuses works through up to n pull requests of the repositories whose switch still owes statuses,
// starting with the one after the repository served last, so repositories take turns. It answers how many it did.
func sweepOwedReviewStatuses(ctx context.Context, n int) int {
	ids, err := anorak_model.ReviewStatusSweepRepos(ctx)
	if err != nil {
		log.Error("%s repositories owing review statuses: %v", logPrefix, err)
		return 0
	}
	last := pullSweepCursor.Load()
	i := max(slices.IndexFunc(ids, func(id int64) bool { return id > last }), 0)
	used := 0
	for _, id := range slices.Concat(ids[i:], ids[:i]) {
		if used >= n {
			break
		}
		pullSweepCursor.Store(id)
		repo, err := repo_model.GetRepositoryByID(ctx, id)
		if err != nil {
			log.Error("%s review statuses owed in repository %d: %v", logPrefix, id, err)
			continue
		}
		did, err := SweepReviewStatuses(ctx, repo, n-used)
		used += did
		if err != nil {
			log.Error("%s review statuses owed in %s: %v", logPrefix, repo.FullName(), err)
		}
	}
	return used
}

// healPullReview brings one row forward under its pull request's lock, then records the handling: a failure backs the
// row off, a success clears that, and either moves it behind the other flagged rows.
func healPullReview(ctx context.Context, id int64) {
	row, has, err := anorak_model.GetPullReviewByID(ctx, id)
	if err == nil && has {
		err = withPullReviewLocked(ctx, row.PullID, func(ctx context.Context) error {
			fresh, has, err := anorak_model.GetPullReview(ctx, row.PullID)
			if err != nil || !has || fresh.ID != id {
				return err
			}
			healed := healPullRow(ctx, fresh)
			return errors.Join(healed, anorak_model.NotePullReviewHandled(ctx, fresh, healed != nil))
		})
	}
	if err != nil {
		log.Error("%s heal the reviews of pull request row %d: %v", logPrefix, id, err)
	}
}

// healPullRow is healPullReview's work under the pull request's lock, each case idempotent and re-reading the row the
// one before may have written: the pull request as it is now, its approvals not on the head, the comments above the
// bookmark, the answers that wait and a round that ended unseen, a queued request never written, then a check not
// written.
func healPullRow(ctx context.Context, row *anorak_model.PullReview) error {
	repo, err := repo_model.GetRepositoryByID(ctx, row.RepoID)
	if err != nil {
		return err
	}
	pr, err := issues_model.GetPullRequestByID(ctx, row.PullID)
	if err != nil {
		return err
	}
	if row, err = healPullNow(ctx, repo, pr, row); err != nil {
		return err
	}
	if err := pullReviewCommentsLocked(ctx, repo, pr, 0); err != nil {
		return err
	}
	if row, err = rereadPullRow(ctx, row); err != nil {
		return err
	}
	if err := settlePullRow(ctx, repo, pr, row); err != nil { // posts what waits, ends what ended unseen, starts a due reply
		return err
	}
	if row, err = rereadPullRow(ctx, row); err != nil {
		return err
	}
	if row.Request != nil {
		if err := startQueuedPullReview(ctx, repo, pr, row); err != nil {
			return err
		}
		if row, err = rereadPullRow(ctx, row); err != nil {
			return err
		}
	}
	if row.StatusDue {
		return postReviewStatus(ctx, repo, row.WantedHead)
	}
	return nil
}

// heldAutoStates are the gate's states that keep an automatic round back until something outside the pull request
// changes; draft, waiting and closed come back as a transition, not_reviewed never.
var heldAutoStates = []anorak_model.PullReviewState{anorak_model.PullReviewNoLogin, anorak_model.PullReviewHostUpdate, anorak_model.PullReviewLimited}

// healPullNow compares the row with the pull request as it is now (cases 1 and 2): a closed or merged one stops; an open
// one's approvals not on its head are withdrawn, whatever the repository's setting; then, while its reviews are on, a
// missed transition is taken as the hook would have, and the automatic round the gate held back is asked for again.
func healPullNow(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, row *anorak_model.PullReview) (*anorak_model.PullReview, error) {
	pr.BaseRepo = repo
	if err := pr.LoadIssue(ctx); err != nil {
		return nil, err
	}
	if pr.Issue.IsClosed || pr.HasMerged {
		task, err := pullRowTask(ctx, repo, row)
		if err != nil || row.State == anorak_model.PullReviewClosed && (task == nil || !task.Status.IsActive()) {
			return row, err
		}
		if err := stopPullReviewLocked(ctx, repo, row, anorak_model.PullReviewClosed, "pull_closed"); err != nil {
			return nil, err
		}
		return rereadPullRow(ctx, row)
	}
	head, err := pullHead(ctx, repo, pr)
	if err != nil {
		return nil, err
	}
	if err := withdrawForEvent(ctx, repo, pr, row, "New commits arrived after this approval", head); err != nil {
		return nil, err
	}
	if s, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID); err != nil || !s.PullReviews {
		return row, err
	}
	if err := pullReviewDueLocked(ctx, pr, anorak_model.PullReviewReconcile); err != nil {
		return nil, err
	}
	if row, err = rereadPullRow(ctx, row); err != nil {
		return nil, err
	}
	if row.Request != nil || row.AutoSeq == 0 || row.WantedHead != head || !slices.Contains(heldAutoStates, row.State) {
		return row, nil
	}
	id := fmt.Sprintf("auto:%s:%d", head, row.AutoSeq)
	if task, err := pullRowTask(ctx, repo, row); err != nil {
		return nil, err
	} else if task != nil {
		if written, err := anorak_model.WrittenPullRequestIDs(ctx, task.ID, []string{id}); err != nil || len(written) > 0 {
			return row, err
		}
	}
	if _, err := askPullReview(ctx, repo, pr, row, head, PullReviewAsk{ID: id, Why: anorak_model.PullReviewReconcile}); err != nil {
		return nil, err
	}
	return rereadPullRow(ctx, row)
}

// rereadPullRow reads the row again after a case wrote it.
func rereadPullRow(ctx context.Context, row *anorak_model.PullReview) (*anorak_model.PullReview, error) {
	fresh, has, err := anorak_model.GetPullReview(ctx, row.PullID)
	if err != nil {
		return nil, err
	}
	if !has {
		return nil, errors.New("the row is gone")
	}
	return fresh, nil
}
