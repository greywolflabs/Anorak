// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/organization"
	packages_model "gitea.dev/models/packages"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	actions_module "gitea.dev/modules/actions"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/repository"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	webhook_module "gitea.dev/modules/webhook"
	"gitea.dev/services/convert"
)

// EventPayload is the Actions view of an event: what each run of a trigger gets as its event, so workflows see github.event as usual.
type EventPayload struct {
	HookEvent    webhook_module.HookEventType
	TriggerEvent string
	Title        string
	JSON         string
}

// payloadFunc builds an event's payload on first use, since most events match no trigger.
type payloadFunc = func() (*EventPayload, error)

// withEventFields adds an event's own fields to the workflow_dispatch payload a file with settings gets instead.
func withEventFields(dispatch, event string) (string, error) {
	var fields, own map[string]json.Value
	if err := json.Unmarshal([]byte(event), &fields); err != nil {
		return "", err
	}
	if err := json.Unmarshal([]byte(dispatch), &own); err != nil {
		return "", err
	}
	maps.Copy(fields, own)
	b, err := json.MarshalDeterministic(fields)
	return string(b), err
}

// releasePayloadFunc is a release event's payload, its action the activity: edited carries Gitea's updated action, as
// its Actions does.
func releasePayloadFunc(ctx context.Context, doer *user_model.User, rel *repo_model.Release, activity string) payloadFunc {
	return sync.OnceValues(func() (*EventPayload, error) {
		action := api.HookReleaseAction(activity)
		if activity == "edited" {
			action = api.HookReleaseUpdated
		}
		payload, err := json.Marshal(&api.ReleasePayload{
			Action:     action,
			Release:    convert.ToAPIRelease(ctx, rel.Repo, rel),
			Repository: convert.ToRepo(ctx, rel.Repo, access_model.Permission{AccessMode: perm_model.AccessModeNone}),
			Sender:     convert.ToUser(ctx, doer, nil),
		})
		if err != nil {
			return nil, err
		}
		return &EventPayload{HookEvent: webhook_module.HookEventRelease, TriggerEvent: actions_module.GithubEventRelease, Title: rel.Title, JSON: string(payload)}, nil
	})
}

// packagePayloadFunc is a registry_package event's payload: Gitea Actions' package payload, its action published (GitHub's
// name, which Actions' types map Gitea's created to) or deleted, plus the linked repo and the owning org as webhooks send.
func packagePayloadFunc(ctx context.Context, doer *user_model.User, pd *packages_model.PackageDescriptor, activity string) payloadFunc {
	return sync.OnceValues(func() (*EventPayload, error) {
		apiPackage, err := convert.ToPackage(ctx, pd, doer)
		if err != nil {
			return nil, err
		}
		p := &api.PackagePayload{
			Action:     api.HookPackageAction(activity),
			Repository: convert.ToRepo(ctx, pd.Repository, access_model.Permission{AccessMode: perm_model.AccessModeNone}),
			Package:    apiPackage,
			Sender:     convert.ToUser(ctx, doer, nil),
		}
		if pd.Owner.IsOrganization() {
			p.Organization = convert.ToOrganization(ctx, organization.OrgFromUser(pd.Owner))
		}
		payload, err := json.Marshal(p)
		if err != nil {
			return nil, err
		}
		title := fmt.Sprintf("Package %s %s %s", pd.Package.Name, pd.Version.Version, activity)
		return &EventPayload{HookEvent: webhook_module.HookEventPackage, TriggerEvent: actions_module.GithubEventRegistryPackage, Title: title, JSON: string(payload)}, nil
	})
}

func pushPayloadFunc(ctx context.Context, pusher *user_model.User, repo *repo_model.Repository, opts *repository.PushUpdateOptions, commits *repository.PushCommits) payloadFunc {
	return sync.OnceValues(func() (*EventPayload, error) {
		apiCommits, apiHeadCommit, err := commits.ToAPIPayloadCommits(ctx, repo)
		if err != nil {
			return nil, err
		}
		apiPusher := convert.ToUser(ctx, pusher, nil)
		payload, err := json.Marshal(&api.PushPayload{
			Ref:        opts.RefFullName.String(),
			Before:     opts.OldCommitID,
			After:      opts.NewCommitID,
			CompareURL: setting.AppURL + commits.CompareURL,
			Commits:    apiCommits,
			HeadCommit: apiHeadCommit,
			Repo:       convert.ToRepo(ctx, repo, access_model.Permission{AccessMode: perm_model.AccessModeOwner}),
			Pusher:     apiPusher,
			Sender:     apiPusher,
		})
		if err != nil {
			return nil, err
		}
		title := opts.NewCommitID
		if apiHeadCommit != nil {
			title, _, _ = strings.Cut(strings.TrimSpace(apiHeadCommit.Message), "\n")
		}
		return &EventPayload{HookEvent: webhook_module.HookEventPush, TriggerEvent: actions_module.GithubEventPush, Title: title, JSON: string(payload)}, nil
	})
}

// schedulePayloadFunc is a scheduled run's payload, shaped as Actions' own scheduled runs: a push of commit by the Actions
// bot, with the cron entry under "schedule".
func schedulePayloadFunc(ctx context.Context, repo *repo_model.Repository, ref git.RefName, commit *git.Commit, entry string) payloadFunc {
	commits := repository.NewPushCommits()
	commits.HeadCommit = repository.CommitToPushCommit(commit)
	commits.Commits, commits.Len = []*repository.PushCommit{commits.HeadCommit}, 1
	push := pushPayloadFunc(ctx, user_model.NewActionsUser(), repo, &repository.PushUpdateOptions{RefFullName: ref, NewCommitID: commit.ID.String()}, commits)
	return sync.OnceValues(func() (*EventPayload, error) {
		p, err := push()
		if err != nil {
			return nil, err
		}
		var fields map[string]any
		if err := json.Unmarshal([]byte(p.JSON), &fields); err != nil {
			return nil, err
		}
		fields["schedule"] = entry
		payload, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		return &EventPayload{HookEvent: p.HookEvent, TriggerEvent: "schedule", Title: p.Title, JSON: string(payload)}, nil
	})
}

// pullRequestPayloadFunc is a pull request event's payload in Gitea Actions' shape for the activity type.
func pullRequestPayloadFunc(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest, act *pullActivity) payloadFunc {
	return sync.OnceValues(func() (*EventPayload, error) {
		if err := pr.LoadIssue(ctx); err != nil {
			return nil, err
		}
		p := &api.PullRequestPayload{
			Action:      api.HookIssueAction(act.name),
			Index:       pr.Index,
			PullRequest: convert.ToAPIPullRequest(ctx, pr, nil),
			Repository:  convert.ToRepo(ctx, pr.BaseRepo, access_model.Permission{AccessMode: perm_model.AccessModeNone}),
			Sender:      convert.ToUser(ctx, doer, nil),
			CommitID:    act.commitID,
		}
		hookEvent := webhook_module.HookEventPullRequest
		switch act.name { // the other activity types name their action alike
		case "synchronize":
			hookEvent, p.Action = webhook_module.HookEventPullRequestSync, api.HookIssueSynchronized
		case "edited":
			if act.oldBase != "" {
				p.Changes = &api.ChangesPayload{Ref: &api.ChangesFromPayload{From: act.oldBase}}
			}
		case "labeled", "unlabeled":
			hookEvent, p.Action = webhook_module.HookEventPullRequestLabel, labelAction(act.cleared)
			p.Changes = labelChanges(pr.BaseRepo, doer, act.added, act.removed)
		case "assigned", "unassigned":
			hookEvent = webhook_module.HookEventPullRequestAssign
		case "milestoned", "demilestoned":
			hookEvent = webhook_module.HookEventPullRequestMilestone
		case "review_requested", "review_request_removed":
			hookEvent = webhook_module.HookEventPullRequestReviewRequest
			p.RequestedReviewer = convert.ToUser(ctx, act.reviewer, nil)
		}
		payload, err := json.Marshal(p)
		if err != nil {
			return nil, err
		}
		return &EventPayload{HookEvent: hookEvent, TriggerEvent: actions_module.GithubEventPullRequest, Title: pr.Issue.Title, JSON: string(payload)}, nil
	})
}

// labelAction is Gitea's action for a label change, which its Actions sends for both labeled and unlabeled.
func labelAction(cleared bool) api.HookIssueAction {
	return util.Iif(cleared, api.HookIssueLabelCleared, api.HookIssueLabelUpdated)
}

func labelChanges(repo *repo_model.Repository, doer *user_model.User, added, removed []*issues_model.Label) *api.ChangesPayload {
	apiLabels := func(labels []*issues_model.Label) (out []*api.Label) {
		for _, l := range labels {
			out = append(out, convert.ToLabel(l, repo, doer))
		}
		return out
	}
	return &api.ChangesPayload{AddedLabels: apiLabels(added), RemovedLabels: apiLabels(removed)}
}

// issuesPayloadFunc is Gitea Actions' issues payload, its label changes keeping Gitea's label_updated and label_cleared
// actions, plus what Gitea's webhooks add: what an edit changed and the commit that closed it.
func issuesPayloadFunc(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, act *issueActivity) payloadFunc {
	return sync.OnceValues(func() (*EventPayload, error) {
		p := &api.IssuePayload{
			Action:     api.HookIssueAction(act.name),
			Index:      issue.Index,
			Issue:      convert.ToAPIIssue(ctx, doer, issue),
			Repository: convert.ToRepo(ctx, issue.Repo, access_model.Permission{AccessMode: perm_model.AccessModeNone}),
			Sender:     convert.ToUser(ctx, doer, nil),
			CommitID:   act.commitID,
		}
		hookEvent := webhook_module.HookEventIssues
		switch act.name { // the other activity types name their action alike
		case "edited":
			p.Changes = &api.ChangesPayload{}
			if act.oldTitle != nil {
				p.Changes.Title = &api.ChangesFromPayload{From: *act.oldTitle}
			}
			if act.oldBody != nil {
				p.Changes.Body = &api.ChangesFromPayload{From: *act.oldBody}
			}
		case "labeled", "unlabeled":
			hookEvent, p.Action = webhook_module.HookEventIssueLabel, labelAction(act.cleared)
			p.Changes = labelChanges(issue.Repo, doer, act.added, act.removed)
		case "assigned", "unassigned":
			hookEvent = webhook_module.HookEventIssueAssign
		case "milestoned", "demilestoned":
			hookEvent = webhook_module.HookEventIssueMilestone
		}
		payload, err := json.Marshal(p)
		if err != nil {
			return nil, err
		}
		return &EventPayload{HookEvent: hookEvent, TriggerEvent: actions_module.GithubEventIssues, Title: issue.Title, JSON: string(payload)}, nil
	})
}

// issueCommentPayloadFunc is Gitea Actions' comment payload, plus Anorak's command: the first line's first word and
// the rest of that line, which a command's arguments are.
func issueCommentPayloadFunc(ctx context.Context, doer *user_model.User, c *issues_model.Comment, act *commentActivity) payloadFunc {
	return sync.OnceValues(func() (*EventPayload, error) {
		issue := c.Issue
		if err := c.LoadPoster(ctx); err != nil {
			return nil, err
		}
		p := &api.IssueCommentPayload{
			Action:     api.HookIssueCommentAction(act.name),
			Issue:      convert.ToAPIIssue(ctx, doer, issue),
			Comment:    convert.ToAPIComment(ctx, issue.Repo, c),
			Repository: convert.ToRepo(ctx, issue.Repo, access_model.Permission{AccessMode: perm_model.AccessModeNone}),
			Sender:     convert.ToUser(ctx, doer, nil),
			IsPull:     issue.IsPull,
		}
		if act.oldBody != nil {
			p.Changes = &api.ChangesPayload{Body: &api.ChangesFromPayload{From: *act.oldBody}}
		}
		base, err := json.Marshal(p)
		if err != nil {
			return nil, err
		}
		var fields map[string]any
		if err := json.Unmarshal(base, &fields); err != nil {
			return nil, err
		}
		name, args := splitCommand(commentCommand(c.Content))
		fields["command"] = map[string]string{"name": name, "args": args}
		payload, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		hookEvent := util.Iif(issue.IsPull, webhook_module.HookEventPullRequestComment, webhook_module.HookEventIssueComment)
		return &EventPayload{HookEvent: hookEvent, TriggerEvent: actions_module.GithubEventIssueComment, Title: issue.Title, JSON: string(payload)}, nil
	})
}

// pullRequestReviewPayloadFunc is Gitea Actions' review payload, plus GitHub's action names and review fields: Gitea
// sends "reviewed" for both submitted and edited, and nothing for dismissed.
func pullRequestReviewPayloadFunc(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest, review *issues_model.Review, activity string) payloadFunc {
	return sync.OnceValues(func() (*EventPayload, error) {
		hookEvent := webhook_module.HookEventPullRequestReviewComment
		switch review.Type {
		case issues_model.ReviewTypeApprove:
			hookEvent = webhook_module.HookEventPullRequestReviewApproved
		case issues_model.ReviewTypeReject:
			hookEvent = webhook_module.HookEventPullRequestReviewRejected
		}
		if err := pr.LoadIssue(ctx); err != nil {
			return nil, err
		}
		if err := review.LoadReviewer(ctx); err != nil {
			return nil, err
		}
		base, err := json.Marshal(&api.PullRequestPayload{
			Action:      api.HookIssueReviewed,
			Index:       pr.Index,
			PullRequest: convert.ToAPIPullRequest(ctx, pr, nil),
			Repository:  convert.ToRepo(ctx, pr.BaseRepo, access_model.Permission{AccessMode: perm_model.AccessModeNone}),
			Sender:      convert.ToUser(ctx, doer, nil),
			Review:      &api.ReviewPayload{Type: string(hookEvent), Content: review.Content},
		})
		if err != nil {
			return nil, err
		}
		var fields map[string]any
		if err := json.Unmarshal(base, &fields); err != nil {
			return nil, err
		}
		state := reviewState(review.Type)
		if activity == "dismissed" {
			state = "dismissed"
		}
		reviewFields, ok := fields["review"].(map[string]any)
		if !ok {
			return nil, errors.New("the review payload has no review")
		}
		maps.Copy(reviewFields, map[string]any{
			"id": review.ID, "state": state, "body": review.Content, "user": convert.ToUser(ctx, review.Reviewer, nil),
			"commit_id": review.CommitID, "submitted_at": review.CreatedUnix.AsTime(), "html_url": review.HTMLURL(ctx),
		})
		fields["action"] = activity
		payload, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		return &EventPayload{HookEvent: hookEvent, TriggerEvent: actions_module.GithubEventPullRequestReview, Title: pr.Issue.Title, JSON: string(payload)}, nil
	})
}

// createPayloadFunc is Gitea Actions' create payload, whose ref is the full ref name, plus GitHub's master_branch and
// pusher_type.
func createPayloadFunc(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, ref git.RefName, sha string) payloadFunc {
	return sync.OnceValues(func() (*EventPayload, error) {
		base, err := json.Marshal(&api.CreatePayload{
			Ref: ref.String(), Sha: sha, RefType: string(ref.RefType()),
			Repo:   convert.ToRepo(ctx, repo, access_model.Permission{AccessMode: perm_model.AccessModeNone}),
			Sender: convert.ToUser(ctx, doer, nil),
		})
		if err != nil {
			return nil, err
		}
		var fields map[string]any
		if err := json.Unmarshal(base, &fields); err != nil {
			return nil, err
		}
		fields["master_branch"], fields["pusher_type"] = repo.DefaultBranch, api.PusherTypeUser
		payload, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		return &EventPayload{HookEvent: webhook_module.HookEventCreate, TriggerEvent: actions_module.GithubEventCreate, Title: refEventTitle(ref, "created"), JSON: string(payload)}, nil
	})
}

// deletePayloadFunc is Gitea Actions' delete payload, whose ref is the full ref name.
func deletePayloadFunc(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, ref git.RefName) payloadFunc {
	return sync.OnceValues(func() (*EventPayload, error) {
		payload, err := json.Marshal(&api.DeletePayload{
			Ref: ref.String(), RefType: string(ref.RefType()), PusherType: api.PusherTypeUser,
			Repo:   convert.ToRepo(ctx, repo, access_model.Permission{AccessMode: perm_model.AccessModeNone}),
			Sender: convert.ToUser(ctx, doer, nil),
		})
		if err != nil {
			return nil, err
		}
		return &EventPayload{HookEvent: webhook_module.HookEventDelete, TriggerEvent: actions_module.GithubEventDelete, Title: refEventTitle(ref, "deleted"), JSON: string(payload)}, nil
	})
}

// refEventTitle names the ref in a run's title, since a delete run's own ref is the default branch.
func refEventTitle(ref git.RefName, verb string) string {
	return fmt.Sprintf("%s %s %s", util.Iif(ref.IsTag(), "Tag", "Branch"), ref.ShortName(), verb)
}

// workflowRunPayloadFunc is Actions' workflow_run payload for a finished run of source's trigger, as seen from
// target: workflow_run is its file's Actions run with the run's result as its conclusion, workflow its trigger, plus
// Anorak's trigger_run.
func workflowRunPayloadFunc(ctx context.Context, run *anorak_model.Run, source, target *repo_model.Repository, sender *user_model.User) payloadFunc {
	return sync.OnceValues(func() (*EventPayload, error) {
		wr, err := finishedActionRun(ctx, run)
		if err != nil {
			return nil, err
		}
		wr.Status, wr.Conclusion, wr.HeadSha, wr.HeadBranch = "completed", string(run.Status), run.CommitSHA, git.RefName(run.Ref).BranchName()
		wr.Event, wr.Path = run.TriggerEvent, run.PipelinePath
		if wr.Repository == nil {
			wr.Repository = convert.ToRepo(ctx, source, access_model.Permission{AccessMode: perm_model.AccessModeNone})
		}
		p := &api.WorkflowRunPayload{
			Action:      "completed",
			Workflow:    &api.ActionWorkflow{ID: run.PipelinePath, Name: run.TriggerName, Path: run.PipelinePath, State: "active"},
			WorkflowRun: wr,
			Repo:        convert.ToRepo(ctx, target, access_model.Permission{AccessMode: perm_model.AccessModeNone}),
			Sender:      convert.ToUser(ctx, sender, nil),
		}
		base, err := json.Marshal(p)
		if err != nil {
			return nil, err
		}
		var fields map[string]any
		if err := json.Unmarshal(base, &fields); err != nil {
			return nil, err
		}
		fields["trigger_run"] = map[string]any{
			"id": run.ID, "trigger": run.TriggerName, "repository": source.FullName(), "result": string(run.Status),
			"commit": run.CommitSHA, "ref": run.Ref, "event": run.TriggerEvent, "url": source.HTMLURL(ctx) + fmt.Sprintf("/triggers/runs/%d", run.ID),
		}
		payload, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		title := fmt.Sprintf("%s #%d %s", run.TriggerName, run.ID, run.Status)
		return &EventPayload{HookEvent: webhook_module.HookEventWorkflowRun, TriggerEvent: "workflow_run", Title: title, JSON: string(payload)}, nil
	})
}

// finishedActionRun is the Actions run of run's file, or one made of run itself when its file never got one.
func finishedActionRun(ctx context.Context, run *anorak_model.Run) (*api.ActionWorkflowRun, error) {
	files, err := anorak_model.ListRunFiles(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	if len(files) > 0 {
		actionRun, err := actions_model.GetRunByRepoAndID(ctx, run.RepoID, files[0].ActionRunID)
		if err == nil {
			return convert.ToActionWorkflowRun(ctx, actionRun, nil, false)
		} else if !errors.Is(err, util.ErrNotExist) {
			return nil, err
		}
	}
	return &api.ActionWorkflowRun{DisplayTitle: run.Title, CreatedAt: run.CreatedUnix.AsLocalTime(), UpdatedAt: run.UpdatedUnix.AsLocalTime(), PullRequests: []*api.PullRequestMinimal{}}, nil
}
