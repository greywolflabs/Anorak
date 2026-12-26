// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	pull_service "gitea.dev/services/pull"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakPullReviewReplyNotifier: a reviewer's reply posted under the pull request's lock, as the queue posts it,
// reaches the real notifier with its marker, which passes it over without waiting for that lock and records nothing.
func TestAnorakPullReviewReplyNotifier(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&setting.AnorakAgents.PullReviews, true)()
	ctx := t.Context()
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	require.NoError(t, pr.LoadIssue(ctx))
	require.NoError(t, pr.Issue.LoadRepo(ctx))
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	review, err := issues_model.CreateReview(ctx, issues_model.CreateReviewOptions{Type: issues_model.ReviewTypeComment, Issue: pr.Issue, Reviewer: user2})
	require.NoError(t, err)
	first, err := issues_model.CreateComment(ctx, &issues_model.CreateCommentOptions{
		Type: issues_model.CommentTypeCode, Doer: user2, Repo: pr.Issue.Repo, Issue: pr.Issue, Content: "Shout.",
		TreePath: "README.md", LineNum: 1, ReviewID: review.ID, CommitSHA: "4a357436d925b5c974181ff12a994538ddc5a269", Patch: "@@ -1 +1 @@",
	})
	require.NoError(t, err)

	lockCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	start := time.Now()
	var reply *issues_model.Comment
	require.NoError(t, globallock.LockAndDo(lockCtx, anorak_model.PullReviewLockKey(pr.ID), func(ctx context.Context) error {
		reply, err = pull_service.PostAgentReply(ctx, &pull_service.AgentReply{Doer: user2, Issue: pr.Issue, First: first, Content: "Because.", Marker: &anorak_model.AgentMadeComment{
			IssueID: pr.IssueID, RepoID: pr.Issue.RepoID, Source: anorak_model.MadeCommentReviewer, Kind: anorak_model.MadeCommentReply,
		}})
		return err
	}))
	assert.Less(t, time.Since(start), 10*time.Second, "the hook never waits for the lock its poster holds")
	assert.Equal(t, []any{first.ReviewID, first.TreePath, first.Line}, []any{reply.ReviewID, reply.TreePath, reply.Line}, "in the conversation")
	unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentMadeComment{CommentID: reply.ID, ReviewID: review.ID, Kind: anorak_model.MadeCommentReply})
	unittest.AssertNotExistsBean(t, &anorak_model.PullConversation{PullID: pr.ID})
}
