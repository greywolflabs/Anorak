// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakPullFixLand: a fix task's work lands on its pull request's head branch only as a fast-forward of the head
// it began from, as its driver, once its own loop has ended; anything else holds it with a reason and pushes nothing,
// and a crash on either side of the push is healed without a second push.
func TestAnorakPullFixLand(t *testing.T) {
	onGiteaRun(t, testAnorakPullFixLand) // landing pushes, and the push's hooks call the server
}

func testAnorakPullFixLand(t *testing.T, _ *url.URL) {
	ctx := t.Context()
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentInstance)))
	t.Cleanup(func() {
		ctx := context.Background()
		require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentInstance), new(anorak_model.PullSuggestion), new(anorak_model.AgentReceipt), new(anorak_model.AgentProfile)))
		require.NoError(t, anorak_model.DeleteAgentRowsByRepo(ctx, 1))
	})
	require.NoError(t, anorak_model.SetAgentInstance(ctx, 0, 2, anorak_model.AgentPolicyWriters))
	enableAnorakAgents(t, 1)
	t.Cleanup(test.MockVariableValue(&setting.AnorakAgents.PullReviews, true))
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	person := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, repo, person, perm_model.AccessModeWrite))
	conn := connectAnorakEngine(t, repo.ID, person.ID)
	coder := &anorak_model.AgentProfile{Name: "Coder", Engine: "claude", Model: "opus"}
	require.NoError(t, anorak_service.CreateAgentProfile(ctx, person.ID, coder))
	require.NoError(t, anorak_service.SetAgentLists(ctx, person.ID, &anorak_service.AgentLists{Coding: []int64{coder.ID}}))
	token := getUserToken(t, person.Name, auth_model.AccessTokenScopeWriteRepository)
	resume := anorak_service.PausePullFixes() // landed by hand, between the moves each case makes
	t.Cleanup(resume)
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2}) // index 3 of user2/repo1, head branch2
	require.NoError(t, pr.LoadIssue(ctx))

	git := func(args ...string) string {
		t.Helper()
		out, _, err := gitcmd.NewCommand(gitcmd.ToTrustedCmdArgs(args)...).WithRepo(repo).RunStdString(ctx)
		require.NoError(t, err)
		return strings.TrimSpace(out)
	}
	tip := func() string { return git("rev-parse", "refs/heads/"+pr.HeadBranch) }
	commit := func(parent string) string { // a commit on parent, made without a push
		return git("-c", "user.name=Fixer", "-c", "user.email=fixer@example.com", "commit-tree", parent+"^{tree}", "-p", parent, "-m", "fix "+uuid.NewString())
	}
	pushOnHead := func() string { // someone else's push, after the fix task started
		c := commit(tip())
		git("update-ref", "refs/heads/"+pr.HeadBranch, c)
		return c
	}
	suggest := func() *anorak_model.PullSuggestion {
		t.Helper()
		c, err := issues_model.CreateComment(ctx, &issues_model.CreateCommentOptions{
			Type: issues_model.CommentTypeCode, Doer: owner, Repo: repo, Issue: pr.Issue, TreePath: "README.md", LineNum: 1, Content: "Name the repo.",
		})
		require.NoError(t, err)
		s := &anorak_model.PullSuggestion{CommentID: c.ID, RepoID: repo.ID, PullID: pr.ID, Path: "README.md", Line: 1, EndLine: 1, CommitSHA: tip(), NewLines: []string{"# Repo one"}}
		require.NoError(t, db.Insert(ctx, s))
		return s
	}
	row := func(s *anorak_model.PullSuggestion) *anorak_model.PullSuggestion {
		return unittest.AssertExistsAndLoadBean(t, &anorak_model.PullSuggestion{ID: s.ID})
	}
	task := func(index int64) *anorak_model.AgentTask {
		t.Helper()
		got, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
		require.NoError(t, err)
		require.True(t, has)
		return got
	}
	fix := func(s *anorak_model.PullSuggestion) int64 {
		t.Helper()
		req := NewRequest(t, "POST", fmt.Sprintf("/api/v1/repos/user2/repo1/pulls/comments/%d/fix", s.CommentID)).AddTokenAuth(token).SetHeader("Idempotency-Key", uuid.NewString())
		return DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &api.AgentFixStarted{}).Task
	}
	turn := func(index int64, move string, events ...anorak_service.RunnerEvent) { // the turn queued now, which moves its branch to move
		t.Helper()
		attempt, gen, _, err := anorak_service.GrantLease(ctx, repo, index, conn.RunnerID, conn.ID)
		require.NoError(t, err)
		if move != "" {
			git("update-ref", "refs/heads/"+task(index).Branch, move)
		}
		id := task(index).TurnID
		for i := range events {
			events[i].ID, events[i].Turn = uuid.Must(uuid.NewV7()).String(), id
		}
		if len(events) == 0 || events[len(events)-1].Kind != agent.KindTurnFailed {
			events = append(events, anorak_service.RunnerEvent{ID: uuid.Must(uuid.NewV7()).String(), Kind: agent.KindTurnCompleted, Turn: id, Data: json.Value(`{}`)})
		}
		_, err = anorak_service.IngestRunnerBatch(ctx, repo, index, conn.RunnerID, attempt, gen, events)
		require.NoError(t, err)
	}
	built := func(s *anorak_model.PullSuggestion) (int64, string) { // a fix task whose build turn committed on its branch
		t.Helper()
		index := fix(s)
		c := commit(task(index).BranchSHA)
		turn(index, c)
		return index, c
	}
	land := func(index int64) { require.NoError(t, anorak_service.LandPullFix(ctx, repo, index)) }
	held := func(s *anorak_model.PullSuggestion, state, reason string) {
		t.Helper()
		got := row(s)
		assert.Equal(t, state, got.FixState)
		assert.Equal(t, reason, got.FixReason)
	}

	{ // LandsAsAFastForward, from the queue a write that ends its loop asks
		resume()
		s := suggest()
		head := tip()
		index, c := built(s)
		require.Eventually(t, func() bool { return row(s).FixState == anorak_model.FixFixed }, 10*time.Second, 20*time.Millisecond)
		anorak_service.PausePullFixes()
		assert.Equal(t, head, task(index).BranchSHA)
		assert.Equal(t, c, tip())
		got := row(s)
		assert.Equal(t, anorak_model.FixFixed, got.FixState)
		assert.Equal(t, c, got.FixedSHA)
		assert.Equal(t, c, got.LandingSHA)
		land(index)
		assert.Equal(t, c, tip(), "landing once")
	}
	{ // NoChange
		s := suggest()
		index := fix(s)
		turn(index, "")
		land(index)
		held(s, anorak_model.FixFailed, agent.FixNoChange)
	}
	{ // TurnFailed
		s := suggest()
		index := fix(s)
		turn(index, "", anorak_service.RunnerEvent{Kind: agent.KindTurnFailed, Data: json.Value(`{"reason":"engine_failed","retryable":false}`)})
		land(index)
		held(s, anorak_model.FixFailed, agent.FixTurnFailed)
	}
	{ // MovedOn
		s := suggest()
		index, _ := built(s)
		other := pushOnHead()
		land(index)
		held(s, anorak_model.FixHeld, agent.FixMoved)
		assert.Equal(t, other, tip())
	}
	{ // MovedBetweenTheCheckAndThePush
		s := suggest()
		index, c := built(s)
		var other string
		restore := anorak_service.MockLanding(func(context.Context) error { other = pushOnHead(); return nil }, nil)
		land(index)
		restore()
		held(s, anorak_model.FixHeld, agent.FixMoved)
		assert.Equal(t, other, tip(), "the lease refused it")
		assert.Equal(t, c, row(s).LandingSHA)
	}
	{ // Rewritten
		s := suggest()
		head := tip()
		index := fix(s)
		turn(index, commit(head+"^"))
		land(index)
		held(s, anorak_model.FixHeld, agent.FixRewritten)
		assert.Equal(t, head, tip())
	}
	{ // Protected
		s := suggest()
		head := tip()
		index, _ := built(s)
		rule := &git_model.ProtectedBranch{RepoID: repo.ID, RuleName: pr.HeadBranch}
		require.NoError(t, git_model.UpdateProtectBranch(ctx, repo, rule, git_model.WhitelistOptions{}))
		land(index)
		require.NoError(t, git_model.DeleteProtectedBranch(ctx, repo, rule.ID))
		held(s, anorak_model.FixHeld, agent.FixProtected)
		assert.Equal(t, head, tip())
	}
	{ // Closed
		s := suggest()
		index, _ := built(s)
		_, err := db.GetEngine(ctx).ID(pr.Issue.ID).Cols("is_closed").Update(&issues_model.Issue{IsClosed: true})
		require.NoError(t, err)
		land(index)
		_, err = db.GetEngine(ctx).ID(pr.Issue.ID).Cols("is_closed").Update(&issues_model.Issue{IsClosed: false})
		require.NoError(t, err)
		held(s, anorak_model.FixHeld, agent.FixClosed)
	}
	{ // NoLongerAllowedToPush
		s := suggest()
		head := tip()
		index, _ := built(s)
		require.NoError(t, repo_service.DeleteCollaboration(ctx, repo, person))
		land(index)
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, repo, person, perm_model.AccessModeWrite))
		held(s, anorak_model.FixHeld, agent.FixNoPush)
		assert.Equal(t, head, tip())
	}
	{ // CrashAfterThePush, then someone pushed on top and the task's next turn failed
		s := suggest()
		index, c := built(s)
		restore := anorak_service.MockLanding(nil, func(context.Context) error { return errors.New("crash") })
		require.Error(t, anorak_service.LandPullFix(ctx, repo, index))
		restore()
		assert.Equal(t, c, tip())
		assert.Equal(t, anorak_model.FixWorking, row(s).FixState)
		on := pushOnHead()
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, person)
		require.NoError(t, err)
		_, err = anorak_service.RunAgentCommand(ctx, person, perm, repo, index, anorak_service.AgentCommand{Op: anorak_service.OpMessage, IdempotencyKey: uuid.NewString(), AfterSeq: task(index).HeadSeq, Text: "and the tests", Mode: agent.PhaseBuild})
		require.NoError(t, err)
		turn(index, "", anorak_service.RunnerEvent{Kind: agent.KindTurnFailed, Data: json.Value(`{"reason":"engine_failed","retryable":false}`)})
		land(index) // the pass
		assert.Equal(t, anorak_model.FixFixed, row(s).FixState)
		assert.Equal(t, c, row(s).FixedSHA)
		assert.Equal(t, on, tip(), "nothing pushed again")
	}
	{ // ClosedBetweenTheRecordAndThePush: the pushed commit wins
		s := suggest()
		index, c := built(s)
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, person)
		require.NoError(t, err)
		restore := anorak_service.MockLanding(func(ctx context.Context) error {
			_, err := anorak_service.RunAgentCommand(ctx, person, perm, repo, index, anorak_service.AgentCommand{Op: anorak_service.OpClose, IdempotencyKey: uuid.NewString()})
			return err
		}, nil)
		land(index)
		restore()
		assert.Equal(t, c, tip())
		assert.Equal(t, anorak_model.FixFixed, row(s).FixState)
	}
	{ // CrashBeforeThePush
		s := suggest()
		head := tip()
		index, c := built(s)
		restore := anorak_service.MockLanding(func(context.Context) error { return errors.New("crash") }, nil)
		require.Error(t, anorak_service.LandPullFix(ctx, repo, index))
		restore()
		assert.Equal(t, head, tip())
		assert.Equal(t, c, row(s).LandingSHA)
		land(index)
		assert.Equal(t, c, tip())
		assert.Equal(t, head, git("rev-parse", c+"^"))
		assert.Equal(t, anorak_model.FixFixed, row(s).FixState)
	}
	{ // ActiveAgain: a turn queued before landing holds it until the task is idle again
		s := suggest()
		head := tip()
		index, c := built(s)
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, person)
		require.NoError(t, err)
		_, err = anorak_service.RunAgentCommand(ctx, person, perm, repo, index, anorak_service.AgentCommand{Op: anorak_service.OpMessage, IdempotencyKey: uuid.NewString(), AfterSeq: task(index).HeadSeq, Text: "and the tests", Mode: agent.PhaseBuild})
		require.NoError(t, err)
		land(index)
		assert.Equal(t, head, tip())
		assert.Equal(t, anorak_model.FixWorking, row(s).FixState)
		turn(index, "")
		land(index)
		assert.Equal(t, c, tip())
	}
	{ // AfterTheTaskOwnReview: no landing between the build turn and its review
		host, _, err := db.GetByID[anorak_model.AgentRunner](ctx, conn.RunnerID)
		require.NoError(t, err)
		host.Capabilities.Extensions = append(host.Capabilities.Extensions, agent.ExtensionReviewTurns, agent.ExtensionReviewFixes)
		_, err = db.GetEngine(ctx).ID(host.ID).Cols("capabilities").Update(host)
		require.NoError(t, err)
		reviewer := &anorak_model.AgentProfile{Name: "Reviewer", Engine: "claude", Model: "sonnet"}
		require.NoError(t, anorak_service.CreateAgentProfile(ctx, person.ID, reviewer))
		s := suggest()
		head := tip()
		index := fix(s)
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, person)
		require.NoError(t, err)
		_, err = anorak_service.RunAgentCommand(ctx, person, perm, repo, index, anorak_service.AgentCommand{Op: anorak_service.OpSettings, IdempotencyKey: uuid.NewString(), Reviewers: &[]int64{reviewer.ID}, Reviews: new(true)})
		require.NoError(t, err)
		c := commit(task(index).BranchSHA)
		turn(index, c)
		assert.Equal(t, agent.StatusQueued, task(index).Status, "its review follows in the same write")
		land(index)
		assert.Equal(t, head, tip())
		turn(index, "", anorak_service.RunnerEvent{Kind: agent.KindReviewCompleted, Data: json.Value(`{"verdict":"sign_off","summary":"Fine."}`)})
		land(index)
		assert.Equal(t, c, tip())
		assert.Equal(t, anorak_model.FixFixed, row(s).FixState)
	}
}
