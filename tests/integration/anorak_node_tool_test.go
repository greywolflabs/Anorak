// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"testing"
	"time"

	runnerv1 "gitea.dev/actionslib/runner/v1"
	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	perm_model "gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	webhook_module "gitea.dev/modules/webhook"
	actions_service "gitea.dev/services/actions"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/builtin"
	pull_service "gitea.dev/services/pull"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// toolJob is a tool node job; with holds its with: lines after tool.
func toolJob(id, needs, tool, with string) string {
	s := "  " + id + ":\n"
	if needs != "" {
		s += "    needs: " + needs + "\n"
	}
	return s + "    runs-on: anorak\n    steps:\n      - uses: anorak/tool@v1\n        with:\n          tool: " + tool + "\n" + with
}

// TestAnorakNodeTool runs tool nodes through the built-in runner: each acts on the run's code repo as the person the
// run is for, with what that person may do there.
func TestAnorakNodeTool(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		defer test.MockVariableValue(&builtin.PollInterval, 50*time.Millisecond)()
		defer test.MockVariableValue(&builtin.ReconcileInterval, 200*time.Millisecond)()

		head := "on: workflow_call\njobs:\n"
		files := map[string]string{
			"pipelines/comment.yaml": head + toolJob("read", "", "read_pull_request", "") +
				toolJob("comment", "read", "comment_on_pull_request", "          body: ${{ needs.read.outputs.title }} by ${{ needs.read.outputs.author }}\n"),
			"pipelines/merge.yaml":        head + toolJob("merge", "", "merge_pull_request", ""),
			"pipelines/merge-2.yaml":      head + toolJob("merge", "", "merge_pull_request", "          number: 2\n          style: squash\n"),
			"pipelines/merge-3.yaml":      head + toolJob("merge", "", "merge_pull_request", "          number: 3\n"),
			"pipelines/stored.yaml":       head + toolJob("comment", "", "comment_on_issue", "          number: 1\n          body: stored\n"),
			"pipelines/label.yaml":        head + toolJob("label", "", "add_label", "          number: ${{ github.event.number }}\n          labels: ${{ github.event.labels }}\n"),
			"pipelines/issue.yaml":        head + toolJob("issue", "", "open_issue", "          title: ${{ github.event.title }}\n          body: opened by a node\n          labels: ${{ github.event.labels }}\n"),
			"pipelines/open.yaml":         head + toolJob("open", "", "open_pull_request", "          head: ${{ github.event.head }}\n          title: ${{ github.event.title }}\n          draft: true\n"),
			"pipelines/push.yaml":         head + toolJob("push", "", "push", "          branch: ${{ github.event.branch }}\n          sha: ${{ github.event.sha }}\n          create: ${{ github.event.create }}\n"),
			"pipelines/issue-stored.yaml": head + toolJob("issue", "", "open_issue", "          title: restarted\n"),
			"pipelines/open-stored.yaml":  head + toolJob("open", "", "open_pull_request", "          head: restarted\n          title: restarted pull\n"),
			"pipelines/review.yaml": head + toolJob("review", "", "post_pull_review", "          number: ${{ github.event.number }}\n          verdict: sign_off\n          summary: Looks fine\n"+
				`          findings: '[{"severity":"high","file":"review.txt","line":1,"text":"Say more","suggestion":"review, said more"},{"severity":"low","text":"Not on the diff"}]'`+"\n"),
			"pipelines/review-bad.yaml": head + toolJob("review", "", "post_pull_review", "          number: ${{ github.event.number }}\n          verdict: changes_needed\n          summary: Bad\n"+
				`          findings: '[{"severity":"huge","text":"x"}]'`+"\n"),
			"pipelines/reply.yaml": head + toolJob("reply", "", "reply_to_review_comment", "          comment_id: ${{ github.event.comment }}\n          body: Done\n"),
			"pipelines/diff.yaml":  head + toolJob("diff", "", "read_diff", "          number: ${{ github.event.number }}\n          base: ${{ github.event.base }}\n"),
			"pipelines/loop.yaml": head + toolJob("push", "", "push", "          branch: next\n          sha: ${{ github.sha }}\n          create: true\n") +
				toolJob("open", "push", "open_pull_request", "          head: next\n          title: Loop\n") +
				"  approve:\n    needs: open\n    runs-on: anorak\n    steps:\n      - uses: anorak/approval@v1\n        with:\n          approvers: user2\n" +
				toolJob("merge", "[open, approve]", "merge_pull_request", "          number: ${{ needs.open.outputs.number }}\n"),
		}
		rig := newBuiltinRig(t, "tool", files)
		user2, user4 := rig.user, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, rig.codeRepo, user4, perm_model.AccessModeRead))

		openPR := func(t *testing.T, headRepo *repo_model.Repository, poster *user_model.User, headBranch, title string) (*issues_model.PullRequest, string) {
			branch := testCreateFileInBranch(t, poster, headRepo, createFileInBranchOptions{OldBranch: "main", NewBranch: headBranch}, map[string]string{title + ".txt": title})
			require.NoError(t, pull_service.NewPullRequest(ctx, &pull_service.NewPullRequestOptions{
				Repo:  rig.codeRepo,
				Issue: &issues_model.Issue{RepoID: rig.codeRepo.ID, Title: title, PosterID: poster.ID, Poster: poster, IsPull: true},
				PullRequest: &issues_model.PullRequest{
					HeadRepoID: headRepo.ID, BaseRepoID: rig.codeRepo.ID, HeadBranch: headBranch, BaseBranch: "main", HeadRepo: headRepo, BaseRepo: rig.codeRepo, Type: issues_model.PullRequestGitea,
				},
			}))
			issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: rig.codeRepo.ID, Title: title})
			var pr *issues_model.PullRequest
			require.Eventually(t, func() bool {
				pr = unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{IssueID: issue.ID})
				return pr.Status == issues_model.PullRequestStatusMergeable
			}, 20*time.Second, 50*time.Millisecond, "Gitea checks %s", title)
			issue.Repo = rig.codeRepo
			pr.Issue = issue
			return pr, branch.Commit.SHA
		}
		// startWith starts a push run whose payload gives the file's ${{ github.event.* }} fields
		startWith := func(file string, starter int64, payload string) *actions_model.ActionRun {
			run := &actions_model.ActionRun{
				Title: file, RepoID: rig.codeRepo.ID, OwnerID: rig.codeRepo.OwnerID, WorkflowID: file, TriggerUserID: starter,
				Ref: "refs/heads/main", CommitSHA: rig.codeSHA, Event: webhook_module.HookEventPush, TriggerEvent: string(webhook_module.HookEventPush),
				EventPayload: payload, Status: actions_model.StatusWaiting, IsScopedRun: true, WorkflowRepoID: rig.ciRepo.ID, WorkflowCommitSHA: rig.ciSHA,
			}
			require.NoError(t, actions_service.PrepareRunAndInsert(ctx, []byte(files[file]), run, nil))
			return run
		}
		start := func(file string, starter int64, pr *issues_model.PullRequest, sha string) *actions_model.ActionRun {
			run := &actions_model.ActionRun{
				Title: file, RepoID: rig.codeRepo.ID, OwnerID: rig.codeRepo.OwnerID, WorkflowID: file, TriggerUserID: starter,
				Ref: "refs/heads/main", CommitSHA: rig.codeSHA, Event: webhook_module.HookEventPush, TriggerEvent: string(webhook_module.HookEventPush),
				EventPayload: "{}", Status: actions_model.StatusWaiting, IsScopedRun: true, WorkflowRepoID: rig.ciRepo.ID, WorkflowCommitSHA: rig.ciSHA,
			}
			if pr != nil {
				run.Event, run.TriggerEvent = webhook_module.HookEventPullRequest, string(webhook_module.HookEventPullRequest)
				run.Ref, run.CommitSHA, run.EventPayload = fmt.Sprintf("refs/pull/%d/head", pr.Index), sha, fmt.Sprintf(`{"number":%d}`, pr.Index)
			}
			require.NoError(t, actions_service.PrepareRunAndInsert(ctx, []byte(files[file]), run, nil))
			return run
		}
		outputs := func(task *actions_model.ActionTask) map[string]string {
			rows, err := actions_model.FindTaskOutputByTaskID(ctx, task.ID)
			require.NoError(t, err)
			out := map[string]string{}
			for _, r := range rows {
				out[r.OutputKey] = r.OutputValue
			}
			return out
		}
		merged := func(pr *issues_model.PullRequest) *issues_model.PullRequest {
			return unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: pr.ID})
		}

		pr1, sha1 := openPR(t, rig.codeRepo, user2, "feature", "first")

		t.Run("CommentOnTheRunsPullRequest", func(t *testing.T) {
			run := start("pipelines/comment.yaml", user2.ID, pr1, sha1)
			waitRun(t, run, actions_model.StatusSuccess)
			comment := unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{IssueID: pr1.IssueID, Content: "first by user2"}) // a read tool's outputs feed the comment
			assert.Equal(t, user2.ID, comment.PosterID, "posted as the person who started the run")
			out := outputs(builtinTaskOf(t, run, "comment"))
			assert.Equal(t, strconv.FormatInt(comment.ID, 10), out["id"])
			assert.Contains(t, out["url"], fmt.Sprintf("/pulls/%d#issuecomment-%d", pr1.Index, comment.ID))
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "comment").ID), "comment_on_pull_request #1: done")
		})

		t.Run("ReaderCantMerge", func(t *testing.T) {
			run := start("pipelines/merge.yaml", user4.ID, pr1, sha1)
			waitRun(t, run, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "merge").ID), "user4 can't merge pull request #1: user4 may not merge it")
			assert.False(t, merged(pr1).HasMerged)
		})

		t.Run("LockedPullRequest", func(t *testing.T) {
			require.NoError(t, issues_model.LockIssue(ctx, &issues_model.IssueLockOptions{Doer: user2, Issue: pr1.Issue}))
			defer func() {
				issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: pr1.IssueID})
				issue.Repo = rig.codeRepo
				require.NoError(t, issues_model.UnlockIssue(ctx, &issues_model.IssueLockOptions{Doer: user2, Issue: issue}))
			}()
			run := start("pipelines/comment.yaml", user4.ID, pr1, sha1)
			waitRun(t, run, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "comment").ID), "pull request #1 is locked, and user4 can't write to it")
			assert.Equal(t, actions_model.StatusSuccess, builtinTaskOf(t, run, "read").Status, "a reader still reads it")
		})

		t.Run("BranchProtectionHolds", func(t *testing.T) {
			rule := &git_model.ProtectedBranch{RepoID: rig.codeRepo.ID, RuleName: "main", RequiredApprovals: 1}
			require.NoError(t, git_model.UpdateProtectBranch(ctx, rig.codeRepo, rule, git_model.WhitelistOptions{}))
			defer func() { require.NoError(t, git_model.DeleteProtectedBranch(ctx, rig.codeRepo, rule.ID)) }()
			run := start("pipelines/merge.yaml", user2.ID, pr1, sha1)
			waitRun(t, run, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "merge").ID), "user2 can't merge pull request #1: ")
			assert.False(t, merged(pr1).HasMerged)
		})

		t.Run("MergesTheRunsPullRequest", func(t *testing.T) {
			run := start("pipelines/merge.yaml", user2.ID, pr1, sha1)
			waitRun(t, run, actions_model.StatusSuccess)
			pr := merged(pr1)
			require.True(t, pr.HasMerged)
			assert.Equal(t, map[string]string{"merged": "true", "sha": pr.MergedCommitID}, outputs(builtinTaskOf(t, run, "merge")))
			assert.Equal(t, user2.ID, pr.MergerID)

			again := start("pipelines/merge.yaml", user2.ID, pr1, sha1)
			waitRun(t, again, actions_model.StatusSuccess) // already merged: it answers from the pull request
			assert.Equal(t, pr.MergedCommitID, outputs(builtinTaskOf(t, again, "merge"))["sha"])
		})

		t.Run("NoPullRequestToDefaultTo", func(t *testing.T) {
			run := start("pipelines/merge.yaml", user2.ID, nil, "")
			waitRun(t, run, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "merge").ID), "give number: this run isn't for a pull request")
		})

		t.Run("ForkPullRequest", func(t *testing.T) {
			fork, err := repo_service.ForkRepository(ctx, user4, user4, repo_service.ForkRepoOptions{BaseRepo: rig.codeRepo, Name: "tool-fork"})
			require.NoError(t, err)
			pr2, forkHead := openPR(t, fork, user4, "fork-feature", "from a fork")
			require.EqualValues(t, 2, pr2.Index)
			run := start("pipelines/merge-2.yaml", user2.ID, nil, "")
			waitRun(t, run, actions_model.StatusSuccess)
			assert.True(t, merged(pr2).HasMerged, "merged into the run's code repo")
			branch, err := git_model.GetBranchExisting(ctx, fork.ID, "fork-feature")
			require.NoError(t, err)
			assert.Equal(t, forkHead, branch.CommitID, "the fork's branch is left alone")
		})

		// a node lost by a restart: picked outside the runner, its reservation left as the crash left it, then reconciled
		builtinRow := func() *actions_model.ActionRunner {
			row, err := actions_model.GetRunnerByUUID(ctx, actions_model.BuiltinRunnerUUID)
			require.NoError(t, err)
			return row
		}
		lost := func(file, tool, payload string, crash func(call *anorak_model.NodeToolCall)) (*actions_model.ActionRun, *actions_model.ActionTask) {
			restoreReconcile := test.MockVariableValue(&builtin.ReconcileInterval, time.Hour)
			restoreLive := test.MockVariableValue(&builtin.MaxLive, 0)
			time.Sleep(300 * time.Millisecond) // a reconcile already under way finishes first
			run := startWith(file, user2.ID, payload)
			var picked *runnerv1.Task
			require.Eventually(t, func() bool {
				p, ok, _, err := actions_service.TryPickTask(ctx, builtinRow())
				picked = p
				return err == nil && ok
			}, 20*time.Second, 50*time.Millisecond)
			task, err := actions_model.GetTaskByID(ctx, picked.GetId())
			require.NoError(t, err)
			call, err := anorak_model.ReserveNodeToolCall(ctx, &anorak_model.NodeToolCall{ActionsTaskID: task.ID, RepoID: rig.codeRepo.ID, ActorID: user2.ID, Tool: tool})
			require.NoError(t, err)
			crash(call)
			restoreLive()
			restoreReconcile()
			return run, task
		}

		t.Run("RestartAfterTheResultWasStored", func(t *testing.T) {
			run, task := lost("pipelines/stored.yaml", "comment_on_issue", "{}", func(call *anorak_model.NodeToolCall) {
				require.NoError(t, anorak_model.FinishNodeToolCall(ctx, call.ID, `{"outputs":{"id":"42","url":"u"}}`, false))
			})
			waitRun(t, run, actions_model.StatusSuccess)
			assert.Equal(t, map[string]string{"id": "42", "url": "u"}, outputs(task), "it answers what it stored")
			unittest.AssertNotExistsBean(t, &issues_model.Comment{Content: "stored"})
		})

		t.Run("RestartAfterTheMerge", func(t *testing.T) {
			pr3, sha3 := openPR(t, rig.codeRepo, user2, "third", "third")
			require.EqualValues(t, 3, pr3.Index)
			run, task := lost("pipelines/merge-3.yaml", "merge_pull_request", "{}", func(*anorak_model.NodeToolCall) {
				require.NoError(t, pull_service.Merge(ctx, pr3.ID, user2, repo_model.MergeStyleMerge, sha3, "merged before the crash", false))
			})
			waitRun(t, run, actions_model.StatusSuccess)
			pr := merged(pr3)
			require.True(t, pr.HasMerged)
			assert.Equal(t, map[string]string{"merged": "true", "sha": pr.MergedCommitID}, outputs(task), "it reads back the merge")
		})

		failsWith := func(t *testing.T, run *actions_model.ActionRun, job, msg string) {
			waitRun(t, run, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, job).ID), msg)
		}

		t.Run("AddLabel", func(t *testing.T) {
			labelsOut := func(run *actions_model.ActionRun) (labels []string) {
				require.NoError(t, json.Unmarshal([]byte(outputs(builtinTaskOf(t, run, "label"))["labels"]), &labels))
				return labels
			}
			for _, name := range []string{"bug", "docs"} {
				require.NoError(t, issues_model.NewLabel(ctx, &issues_model.Label{RepoID: rig.codeRepo.ID, Name: name, Color: "#ee0701"}))
			}
			run := startWith("pipelines/label.yaml", user2.ID, `{"number": 1, "labels": "bug, docs, bug"}`)
			waitRun(t, run, actions_model.StatusSuccess)
			assert.ElementsMatch(t, []string{"bug", "docs"}, labelsOut(run))
			labelComments := func() int {
				return unittest.GetCount(t, &issues_model.Comment{IssueID: pr1.IssueID, Type: issues_model.CommentTypeLabel})
			}
			before := labelComments()

			again := startWith("pipelines/label.yaml", user2.ID, `{"number": 1, "labels": "bug"}`)
			waitRun(t, again, actions_model.StatusSuccess)
			assert.ElementsMatch(t, []string{"bug", "docs"}, labelsOut(again))
			assert.Equal(t, before, labelComments(), "a label it already has changes nothing")

			failsWith(t, startWith("pipelines/label.yaml", user2.ID, `{"number": 1, "labels": "nope"}`), "label", "has no label named nope")
			failsWith(t, startWith("pipelines/label.yaml", user4.ID, `{"number": 1, "labels": "bug"}`), "label", "user4 can't label pull requests in")
		})

		t.Run("OpenIssue", func(t *testing.T) {
			run := startWith("pipelines/issue.yaml", user2.ID, `{"title": "From a node", "labels": "bug"}`)
			waitRun(t, run, actions_model.StatusSuccess)
			issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: rig.codeRepo.ID, Title: "From a node"})
			assert.Equal(t, user2.ID, issue.PosterID)
			require.NoError(t, issue.LoadLabels(ctx))
			require.Len(t, issue.Labels, 1)
			assert.Equal(t, "bug", issue.Labels[0].Name)
			out := outputs(builtinTaskOf(t, run, "issue"))
			assert.Equal(t, strconv.FormatInt(issue.Index, 10), out["number"])
			assert.Contains(t, out["url"], fmt.Sprintf("/issues/%d", issue.Index))

			failsWith(t, startWith("pipelines/issue.yaml", user4.ID, `{"title": "Labelled by a reader", "labels": "bug"}`), "issue", "user4 can't label issues in")
		})

		t.Run("OpenPullRequest", func(t *testing.T) {
			testCreateFileInBranch(t, user2, rig.codeRepo, createFileInBranchOptions{OldBranch: "main", NewBranch: "proposal"}, map[string]string{"proposal.txt": "x"})
			run := startWith("pipelines/open.yaml", user2.ID, `{"head": "proposal", "title": "Proposed"}`)
			waitRun(t, run, actions_model.StatusSuccess)
			pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: rig.codeRepo.ID, HeadBranch: "proposal"})
			issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: pr.IssueID})
			assert.Equal(t, setting.Repository.PullRequest.WorkInProgressPrefixes[0]+" Proposed", issue.Title, "draft")
			assert.Equal(t, "main", pr.BaseBranch)
			assert.Equal(t, user2.ID, issue.PosterID)
			assert.Equal(t, strconv.FormatInt(issue.Index, 10), outputs(builtinTaskOf(t, run, "open"))["number"])

			failsWith(t, startWith("pipelines/open.yaml", user2.ID, `{"head": "proposal", "title": "Twice"}`), "open", fmt.Sprintf("pull request #%d is already open from proposal into main", issue.Index))
		})

		t.Run("Push", func(t *testing.T) {
			ahead := testCreateFileInBranch(t, user2, rig.codeRepo, createFileInBranchOptions{OldBranch: "main", NewBranch: "ahead"}, map[string]string{"ahead.txt": "x"}).Commit.SHA
			mainSHA := rig.codeSHA
			push := func(starter int64, branch, sha string, create bool) *actions_model.ActionRun {
				return startWith("pipelines/push.yaml", starter, fmt.Sprintf(`{"branch": %q, "sha": %q, "create": %t}`, branch, sha, create))
			}
			at := func(branch string) string {
				b, err := git_model.GetBranchExisting(ctx, rig.codeRepo.ID, branch)
				require.NoError(t, err)
				return b.CommitID
			}

			created := push(user2.ID, "pushed", ahead, true)
			waitRun(t, created, actions_model.StatusSuccess)
			assert.Equal(t, map[string]string{"branch": "pushed", "sha": ahead, "previous_sha": ""}, outputs(builtinTaskOf(t, created, "push")))
			assert.Equal(t, ahead, at("pushed"))

			waitRun(t, push(user2.ID, "target", mainSHA, true), actions_model.StatusSuccess)
			moved := push(user2.ID, "target", ahead[:10], false)
			waitRun(t, moved, actions_model.StatusSuccess)
			assert.Equal(t, map[string]string{"branch": "target", "sha": ahead, "previous_sha": mainSHA}, outputs(builtinTaskOf(t, moved, "push")))

			failsWith(t, push(user2.ID, "target", mainSHA, false), "push", "isn't ahead of target")
			assert.Equal(t, ahead, at("target"), "never forced")
			failsWith(t, push(user2.ID, "missing", ahead, false), "push", "has no branch missing; set create: true to make it")
			failsWith(t, push(user4.ID, "target", ahead, false), "push", "user4 can't push to")

			locked := &git_model.ProtectedBranch{RepoID: rig.codeRepo.ID, RuleName: "locked*"}
			require.NoError(t, git_model.UpdateProtectBranch(ctx, rig.codeRepo, locked, git_model.WhitelistOptions{}))
			failsWith(t, push(user2.ID, "locked-1", ahead, true), "push", "user2 can't push to the protected branch locked-1")

			waitRun(t, push(user2.ID, "guarded", mainSHA, true), actions_model.StatusSuccess)
			guarded := &git_model.ProtectedBranch{RepoID: rig.codeRepo.ID, RuleName: "guarded", CanPush: true, ProtectedFilePatterns: "*.txt"}
			require.NoError(t, git_model.UpdateProtectBranch(ctx, rig.codeRepo, guarded, git_model.WhitelistOptions{}))
			failsWith(t, push(user2.ID, "guarded", ahead, false), "push", "user2 can't push to guarded: the push was rejected")
			assert.Equal(t, mainSHA, at("guarded"))
		})

		t.Run("RestartAfterOpeningAnIssue", func(t *testing.T) {
			run, task := lost("pipelines/issue-stored.yaml", "open_issue", "{}", func(call *anorak_model.NodeToolCall) {
				issue := &issues_model.Issue{RepoID: rig.codeRepo.ID, Repo: rig.codeRepo, Title: "restarted", PosterID: user2.ID, Poster: user2}
				require.NoError(t, issues_model.NewIssue(ctx, rig.codeRepo, issue, nil, nil))
				require.NoError(t, anorak_model.SetNodeToolCallWritten(ctx, call.ID, issue.ID))
			})
			waitRun(t, run, actions_model.StatusSuccess)
			issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: rig.codeRepo.ID, Title: "restarted", IsPull: false})
			assert.Equal(t, strconv.FormatInt(issue.Index, 10), outputs(task)["number"], "it reads back the issue")
			assert.Equal(t, 1, unittest.GetCount(t, &issues_model.Issue{RepoID: rig.codeRepo.ID, Title: "restarted", IsPull: false}), "never opened twice")
		})

		t.Run("RestartAfterOpeningAPullRequest", func(t *testing.T) {
			testCreateFileInBranch(t, user2, rig.codeRepo, createFileInBranchOptions{OldBranch: "main", NewBranch: "restarted"}, map[string]string{"restarted.txt": "x"})
			run, task := lost("pipelines/open-stored.yaml", "open_pull_request", "{}", func(call *anorak_model.NodeToolCall) {
				issue := &issues_model.Issue{RepoID: rig.codeRepo.ID, Title: "restarted pull", PosterID: user2.ID, Poster: user2, IsPull: true}
				require.NoError(t, pull_service.NewPullRequest(ctx, &pull_service.NewPullRequestOptions{
					Repo: rig.codeRepo, Issue: issue,
					PullRequest: &issues_model.PullRequest{HeadRepoID: rig.codeRepo.ID, BaseRepoID: rig.codeRepo.ID, HeadBranch: "restarted", BaseBranch: "main", HeadRepo: rig.codeRepo, BaseRepo: rig.codeRepo, Type: issues_model.PullRequestGitea},
					InTx:        func(ctx context.Context) error { return anorak_model.SetNodeToolCallWritten(ctx, call.ID, issue.ID) },
				}))
			})
			waitRun(t, run, actions_model.StatusSuccess)
			pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: rig.codeRepo.ID, HeadBranch: "restarted"})
			assert.Equal(t, strconv.FormatInt(pr.Index, 10), outputs(task)["number"], "it reads back the pull request")
			assert.Equal(t, 1, unittest.GetCount(t, &issues_model.PullRequest{BaseRepoID: rig.codeRepo.ID, HeadBranch: "restarted"}), "never opened twice")
		})

		t.Run("RestartAfterTheBranchMoved", func(t *testing.T) {
			first := testCreateFileInBranch(t, user2, rig.codeRepo, createFileInBranchOptions{OldBranch: "main", NewBranch: "retried"}, map[string]string{"r1.txt": "x"}).Commit.SHA
			elsewhere := testCreateFileInBranch(t, user2, rig.codeRepo, createFileInBranchOptions{OldBranch: "main", NewBranch: "elsewhere"}, map[string]string{"e.txt": "x"}).Commit.SHA
			moved := testCreateFileInBranch(t, user2, rig.codeRepo, createFileInBranchOptions{OldBranch: "retried"}, map[string]string{"r2.txt": "x"}).Commit.SHA
			run, _ := lost("pipelines/push.yaml", "push", fmt.Sprintf(`{"branch": "retried", "sha": %q}`, elsewhere), func(call *anorak_model.NodeToolCall) {
				require.NoError(t, anorak_model.SetNodeToolCallTarget(ctx, call.ID, 0, "refs/heads/retried", first, elsewhere))
			})
			waitRun(t, run, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "push").ID), "retried moved since an earlier attempt, so the node can't tell whether it pushed; nothing was pushed again")
			branch, err := git_model.GetBranchExisting(ctx, rig.codeRepo.ID, "retried")
			require.NoError(t, err)
			assert.Equal(t, moved, branch.CommitID)
		})

		// last: its trigger runs on every later push to main
		t.Run("PullRequestReviews", func(t *testing.T) {
			t.Cleanup(func() {
				require.NoError(t, db.TruncateBeans(ctx, &anorak_model.AgentMadeComment{}, &anorak_model.PullSuggestion{}))
			})
			s, err := anorak_model.GetAgentRepoSetting(ctx, rig.codeRepo.ID)
			require.NoError(t, err)
			had := s.ID != 0
			s.ReviewApproves = true // a pipeline's review still never approves
			_, err = anorak_model.SaveAgentRepoSettingIf(ctx, s, builder.Eq{"repo_id": rig.codeRepo.ID}, "review_approves")
			require.NoError(t, err)
			t.Cleanup(func() {
				s.ReviewApproves = false
				if had {
					_, err = anorak_model.SaveAgentRepoSettingIf(ctx, s, builder.Eq{"repo_id": rig.codeRepo.ID}, "review_approves")
				} else {
					_, err = db.DeleteByID[anorak_model.AgentRepoSetting](ctx, s.ID)
				}
				require.NoError(t, err)
			})
			pr, sha := openPR(t, rig.codeRepo, user2, "review", "review")
			number := fmt.Sprintf(`{"number":%d}`, pr.Index)
			reviews := func() int64 {
				n, err := db.GetEngine(ctx).Where("issue_id = ? AND reviewer_id = ?", pr.IssueID, user2.ID).Count(new(issues_model.Review))
				require.NoError(t, err)
				return n
			}

			run := startWith("pipelines/review.yaml", user2.ID, number)
			waitRun(t, run, actions_model.StatusSuccess)
			review := unittest.AssertExistsAndLoadBean(t, &issues_model.Review{IssueID: pr.IssueID, ReviewerID: user2.ID})
			assert.Equal(t, issues_model.ReviewTypeComment, review.Type, "never an approval, whatever the option says")
			out := outputs(builtinTaskOf(t, run, "review"))
			assert.Equal(t, strconv.FormatInt(review.ID, 10), out["id"])
			timeline := unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ReviewID: review.ID, Type: issues_model.CommentTypeReview})
			assert.Contains(t, out["url"], fmt.Sprintf("#issuecomment-%d", timeline.ID))
			assert.Contains(t, timeline.Content, "Looks fine")
			assert.Contains(t, timeline.Content, "Not on the diff", "a finding without a place goes in the text")
			made := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentMadeComment{CommentID: timeline.ID})
			assert.Equal(t, anorak_model.AgentMadeComment{Source: "pipeline", Pipeline: "review", Kind: "review", Verdict: "sign_off", High: 1, Low: 1, HeadSHA: sha},
				anorak_model.AgentMadeComment{Source: made.Source, Pipeline: made.Pipeline, Kind: made.Kind, Verdict: made.Verdict, High: made.High, Low: made.Low, HeadSHA: made.HeadSHA})
			assert.Zero(t, made.TaskID)
			code := unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ReviewID: review.ID, Type: issues_model.CommentTypeCode})
			assert.Equal(t, "review.txt", code.TreePath)
			assert.Equal(t, "high", unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentMadeComment{CommentID: code.ID, Source: "pipeline"}).Severity)
			assert.Equal(t, []string{"review, said more"}, unittest.AssertExistsAndLoadBean(t, &anorak_model.PullSuggestion{CommentID: code.ID}).NewLines, "Apply works on it")
			feet, err := anorak_model.AgentMadeReviewsOfIssue(ctx, pr.IssueID)
			require.NoError(t, err)
			assert.Empty(t, feet, "no Review again under a pipeline's review")
			statuses, err := git_model.GetLatestCommitStatus(ctx, rig.codeRepo.ID, sha, db.ListOptionsAll)
			require.NoError(t, err)
			for _, st := range statuses {
				assert.NotEqual(t, "anorak-review", st.Context)
			}

			t.Run("MalformedFindings", func(t *testing.T) {
				before := reviews()
				failsWith(t, startWith("pipelines/review-bad.yaml", user2.ID, number), "review", "a finding needs a severity of high, medium or low")
				assert.Equal(t, before, reviews())
			})
			t.Run("RetryPostsOnce", func(t *testing.T) {
				before := reviews()
				run, _ := lost("pipelines/review.yaml", "post_pull_review", number, func(*anorak_model.NodeToolCall) {}) // the crash came before the post committed
				waitRun(t, run, actions_model.StatusSuccess)
				assert.Equal(t, before+1, reviews())
				run, task := lost("pipelines/review.yaml", "post_pull_review", number, func(call *anorak_model.NodeToolCall) {
					require.NoError(t, anorak_model.SetNodeToolCallWritten(ctx, call.ID, timeline.ID)) // it committed, the result wasn't stored
				})
				waitRun(t, run, actions_model.StatusSuccess)
				assert.Equal(t, before+1, reviews(), "it reads back what it posted")
				assert.Equal(t, strconv.FormatInt(review.ID, 10), outputs(task)["id"])
			})
			t.Run("Reply", func(t *testing.T) {
				run := startWith("pipelines/reply.yaml", user2.ID, fmt.Sprintf(`{"comment":%d}`, code.ID))
				waitRun(t, run, actions_model.StatusSuccess)
				reply := unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{IssueID: pr.IssueID, Content: "Done"})
				assert.Equal(t, []any{issues_model.CommentTypeCode, review.ID, code.TreePath, code.Line, user2.ID}, []any{reply.Type, reply.ReviewID, reply.TreePath, reply.Line, reply.PosterID})
				m := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentMadeComment{CommentID: reply.ID})
				assert.Equal(t, []string{"pipeline", "reply", "reply"}, []string{m.Source, m.Kind, m.Pipeline})
				assert.Equal(t, strconv.FormatInt(reply.ID, 10), outputs(builtinTaskOf(t, run, "reply"))["id"])
				unittest.AssertNotExistsBean(t, &anorak_model.PullConversation{FirstCommentID: code.ID}) // no reply turn
				failsWith(t, startWith("pipelines/reply.yaml", user2.ID, `{"comment":4}`), "reply", rig.codeRepo.FullName()+" has no review comment 4")
				gitRepo, err := git.OpenRepository(ctx, rig.codeRepo)
				require.NoError(t, err)
				defer gitRepo.Close()
				pending, err := pull_service.CreateCodeComment(ctx, user4, gitRepo, pr.Issue, 1, "draft", "review.txt", true, 0, sha, nil)
				require.NoError(t, err)
				failsWith(t, startWith("pipelines/reply.yaml", user2.ID, fmt.Sprintf(`{"comment":%d}`, pending.ID)), "reply", fmt.Sprintf("has no review comment %d", pending.ID)) // only its author sees it
			})
			t.Run("LockedReply", func(t *testing.T) {
				require.NoError(t, issues_model.LockIssue(ctx, &issues_model.IssueLockOptions{Doer: user2, Issue: pr.Issue}))
				defer func() {
					issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: pr.IssueID})
					issue.Repo = rig.codeRepo
					require.NoError(t, issues_model.UnlockIssue(ctx, &issues_model.IssueLockOptions{Doer: user2, Issue: issue}))
				}()
				failsWith(t, startWith("pipelines/reply.yaml", user4.ID, fmt.Sprintf(`{"comment":%d}`, code.ID)), "reply", fmt.Sprintf("pull request #%d is locked, and user4 can't write to it", pr.Index))
			})
			t.Run("ReadDiffFromBase", func(t *testing.T) {
				second := testCreateFileInBranch(t, user2, rig.codeRepo, createFileInBranchOptions{OldBranch: "review", NewBranch: "review"}, map[string]string{"second.txt": "2"}).Commit.SHA
				gitRepo, err := git.OpenRepository(ctx, rig.codeRepo)
				require.NoError(t, err)
				defer gitRepo.Close()
				require.Eventually(t, func() bool {
					id, err := gitRepo.GetRefCommitID(ctx, pr.GetGitHeadRefName())
					return err == nil && id == second
				}, 20*time.Second, 50*time.Millisecond, "the pull request's head moves")
				run := startWith("pipelines/diff.yaml", user2.ID, fmt.Sprintf(`{"number":%d,"base":%q}`, pr.Index, sha))
				waitRun(t, run, actions_model.StatusSuccess)
				out := outputs(builtinTaskOf(t, run, "diff"))
				assert.JSONEq(t, `["second.txt"]`, out["files"], "only the commits after base")
				assert.NotContains(t, out["diff"], "review.txt")
				failsWith(t, startWith("pipelines/diff.yaml", user2.ID, fmt.Sprintf(`{"number":%d,"base":%q}`, pr.Index, sha1)), "diff", fmt.Sprintf("base must be a commit of pull request #%d", pr.Index))
				failsWith(t, startWith("pipelines/diff.yaml", user2.ID, fmt.Sprintf(`{"number":%d,"base":"main"}`, pr.Index)), "diff", "base must be a commit")
			})
		})

		t.Run("PullRequestReviewsOff", func(t *testing.T) {
			defer test.MockVariableValue(&setting.AnorakAgents.PullReviews, false)()
			failsWith(t, startWith("pipelines/reply.yaml", user2.ID, `{"comment":1}`), "reply", `"reply_to_review_comment" isn't an Anorak tool`)
		})

		t.Run("LoopGuard", func(t *testing.T) {
			_, err := anorak_service.CreateTrigger(ctx, rig.codeRepo, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
				Name: "loop", CIRepoID: rig.ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Pipelines: "pipelines/loop.yaml",
				Events: []*anorak_model.EventConfig{{Type: "push", Branches: []string{"topic", "main"}}}, Enabled: true,
			})
			require.NoError(t, err)
			topic := testCreateFileInBranch(t, user2, rig.codeRepo, createFileInBranchOptions{OldBranch: "main", NewBranch: "topic"}, map[string]string{"loop.txt": "x"}).Commit.SHA

			runOf := func(sha string) *anorak_model.Run {
				run := &anorak_model.Run{}
				require.Eventually(t, func() bool {
					has, err := db.GetEngine(ctx).Where("repo_id = ? AND commit_sha = ? AND trigger_name = ?", rig.codeRepo.ID, sha, "loop").Get(run)
					return err == nil && has
				}, 20*time.Second, 50*time.Millisecond, "a loop run on %s", sha)
				return run
			}
			first := runOf(topic)
			assert.Zero(t, first.Depth, "a person's push")
			files, err := anorak_model.ListRunFiles(ctx, first.ID)
			require.NoError(t, err)
			require.Len(t, files, 1)
			actionRun := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: files[0].ActionRunID})

			task := builtinTaskOf(t, actionRun, "approve")
			var a *anorak_model.NodeApproval
			require.Eventually(t, func() bool {
				a, err = anorak_model.GetNodeApproval(ctx, task.ID)
				require.NoError(t, err)
				return a != nil
			}, 20*time.Second, 50*time.Millisecond, "the approval waits")
			pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: rig.codeRepo.ID, HeadBranch: "next"})
			require.Eventually(t, func() bool {
				return unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: pr.ID}).Status == issues_model.PullRequestStatusMergeable
			}, 20*time.Second, 50*time.Millisecond, "Gitea checks the opened pull request")
			require.NoError(t, anorak_service.DecideApproval(ctx, user2, rig.codeRepo, a, true, ""))
			waitRun(t, actionRun, actions_model.StatusSuccess)

			merged := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: pr.ID})
			require.True(t, merged.HasMerged)
			refused := runOf(merged.MergedCommitID)
			require.Eventually(t, func() bool {
				return unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{ID: refused.ID}).Status.IsDone()
			}, 20*time.Second, 50*time.Millisecond)
			refused = unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{ID: refused.ID})
			assert.Equal(t, anorak_model.RunFailure, refused.Status)
			assert.Equal(t, fmt.Sprintf("Not started: run #%d caused this event, and pipelines/loop.yaml already ran in that chain (loop guard)", first.ID), refused.Message)
			assert.Equal(t, first.ID, refused.CausedByRunID)
			assert.Equal(t, 1, refused.Depth)
			unittest.AssertNotExistsBean(t, &anorak_model.RunFile{RunID: refused.ID})
			statuses, err := git_model.GetLatestCommitStatus(ctx, rig.codeRepo.ID, merged.MergedCommitID, db.ListOptionsAll)
			require.NoError(t, err)
			assert.Empty(t, statuses, "a refused run posts no status")
		})
	})
}
