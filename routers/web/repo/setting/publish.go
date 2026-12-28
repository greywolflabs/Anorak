// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"errors"
	"net/http"

	"gitea.dev/modules/anorak/secretscan"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/templates"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// The repository's Publish settings: the page and the JSON its
// card and the header's dialog use, through the same service functions as the REST API.

const tplPublish templates.TplName = "repo/settings/publish"

// publishTexts are the card's texts (repo.publish.*), drawn by web_src/js/features/repo-publish-card.ts.
var publishTexts = []string{
	"state_published", "state_queued", "state_pushing", "state_retrying", "state_paused", "state_stopping",
	"sync_default", "sync_all", "sync_manual", "last_push", "never_pushed", "pushes_as_you", "pushes_as_user",
	"pushes_as_repository", "next_try", "push_now", "change", "stop", "stop_confirm", "stop_hint", "publish_again",
	"diverged_how", "diverged_private", "diverged_after", "not_secret", "commit_message", "more_findings",
	"push_without_check", "push_without_check_confirm", "tags_not_moved", "not_sent", "skipped_changes",
	"skipped_check", "skip_check_pending", "branch_commits", "more_commits", "commits_unreadable", "bring_in",
	"bringing_in", "see_commits", "not_merged", "conflict_files", "by_hand", "take_over", "take_over_hint",
	"take_over_hint_repository", "state_getting_ready", "state_held", "before_line", "before_default_model",
	"attempt_running", "attempt_running_tag", "attempt_starting", "attempt_said_no", "attempt_held", "attempt_waiting",
	"attempt_skipped", "watch_it", "see_what_it_said", "see_the_run", "skip_this_time", "skip_confirm", "push_anyway",
	"push_anyway_confirm", "check_again_attempt", "run_it_as_me", "actions_settings", "before_line_pipeline",
	"attempt_running_pipeline", "attempt_running_tag_pipeline", "attempt_starting_pipeline", "attempt_waiting_pipeline",
	"attempt_skipped_pipeline", "skip_confirm_pipeline", "push_anyway_confirm_pipeline", "before_line_commits",
	"attempt_running_task", "see_its_task", "attempt_branch_kept", "attempt_landed",
}

// Publish shows where the repository is published and how its pushes are going, or how to publish it.
func Publish(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("repo.settings.publish")
	ctx.Data["PageIsSettingsPublish"] = true
	state, err := anorak_service.GetPublishState(ctx, ctx.Doer, ctx.Repo.Repository)
	if err != nil {
		ctx.ServerError("GetPublishState", err)
		return
	}
	ctx.Data["PublishState"] = state
	texts := make(map[string]string, len(publishTexts))
	for _, name := range publishTexts {
		texts[name] = ctx.Locale.TrString("repo.publish." + name)
	}
	ctx.Data["PublishTexts"] = texts
	ctx.HTML(http.StatusOK, tplPublish)
}

// publishJSON answers with v, or with an error's code and plain message for the dialog and the card to show.
func publishJSON(ctx *context.Context, v any, err error) {
	if ae, ok := errors.AsType[*anorak_service.AgentError](err); ok {
		ctx.JSON(ae.Status, map[string]string{"error": ae.Code, "message": ae.Msg})
		return
	} else if err != nil {
		ctx.ServerError("publish", err)
		return
	}
	ctx.JSON(http.StatusOK, v)
}

// PublishOptions is where the repository can be published and who under, with the doer's sign-in.
func PublishOptions(ctx *context.Context) {
	owners, err := anorak_service.PublishOwners(ctx, ctx.Doer, ctx.Repo.Repository, ctx.FormTrim("host"), ctx.FormTrim("base_url"))
	publishJSON(ctx, owners, err)
}

// PublishEngines is the engines and models an agent before each push can run on for the doer.
func PublishEngines(ctx *context.Context) {
	engines, err := anorak_service.BeforePushEngines(ctx, ctx.Doer, ctx.Repo.Repository)
	publishJSON(ctx, engines, err)
}

// PublishCommitsWarning is what branch protection looks like it will do to the agent's commits, if the doer saves
// Check and add commits.
func PublishCommitsWarning(ctx *context.Context) {
	warning, err := anorak_service.PublishCommitsWarning(ctx, ctx.Doer, ctx.Repo.Repository, ctx.FormString("sync"))
	publishJSON(ctx, map[string]string{"warning": warning}, err)
}

// PublishPipelines is the repository's pipelines that start Before publishing, for the Before each push field.
func PublishPipelines(ctx *context.Context) {
	pipelines, err := anorak_service.BeforePushPipelines(ctx, ctx.Doer, ctx.Repo.Repository)
	publishJSON(ctx, pipelines, err)
}

// beforePushForm is the dialog's Before each push field, or nil when the form has none.
func beforePushForm(ctx *context.Context) *api.PublishBeforePushOption {
	if _, ok := ctx.Req.Form["before_kind"]; !ok {
		return nil
	}
	return &api.PublishBeforePushOption{
		Kind: ctx.FormString("before_kind"), Engine: ctx.FormString("before_engine"), Model: ctx.FormString("before_model"),
		Effort: ctx.FormString("before_effort"), Prompt: ctx.FormString("before_prompt"), Mode: ctx.FormString("before_mode"),
		Trigger: ctx.FormInt64("before_trigger"),
	}
}

// publishAttemptForm names the attempt a card button is for.
func publishAttemptForm(ctx *context.Context) api.PublishAttemptOption {
	return api.PublishAttemptOption{Ref: ctx.FormString("ref"), Attempt: ctx.FormString("attempt")}
}

// PublishTarget checks a place on a host for the dialog.
func PublishTarget(ctx *context.Context) {
	target, err := anorak_service.CheckPublishTarget(ctx, ctx.Doer, ctx.Repo.Repository, ctx.FormTrim("host"), ctx.FormTrim("base_url"), ctx.FormString("owner"), ctx.FormString("name"))
	publishJSON(ctx, target, err)
}

// PublishState is the card's state, for live updates.
func PublishState(ctx *context.Context) {
	state, err := anorak_service.GetPublishState(ctx, ctx.Doer, ctx.Repo.Repository)
	publishJSON(ctx, state, err)
}

// PublishPost publishes the repository.
func PublishPost(ctx *context.Context) {
	state, err := anorak_service.Publish(ctx, ctx.Doer, ctx.Repo.Repository, api.PublishOption{
		Host: ctx.FormTrim("host"), BaseURL: ctx.FormTrim("base_url"), Owner: ctx.FormString("owner"), Name: ctx.FormString("name"), Private: ctx.FormBool("private"), Sync: ctx.FormString("sync"), Project: ctx.FormTrim("project"),
		BeforePush: beforePushForm(ctx),
	})
	publishJSON(ctx, state, err)
}

// PublishChangePost changes how it keeps up to date.
func PublishChangePost(ctx *context.Context) {
	state, err := anorak_service.ChangePublish(ctx, ctx.Doer, ctx.Repo.Repository, ctx.FormString("sync"), beforePushForm(ctx))
	publishJSON(ctx, state, err)
}

// PublishPushPost pushes now, once without the public check when asked and allowed.
func PublishPushPost(ctx *context.Context) {
	state, err := anorak_service.PushNow(ctx, ctx.Doer, ctx.Repo.Repository, ctx.FormBool("skip_check"))
	publishJSON(ctx, state, err)
}

// PublishNotSecretPost marks one of the public check's findings as not a secret.
func PublishNotSecretPost(ctx *context.Context) {
	state, err := anorak_service.MarkNotSecret(ctx, ctx.Doer, ctx.Repo.Repository, secretscan.Finding{
		Rule: ctx.FormString("rule"), Path: ctx.FormString("path"), Line: ctx.FormInt("line"), Commit: ctx.FormString("commit"),
	})
	publishJSON(ctx, state, err)
}

// PublishBringInPost brings the host's commits on a branch into Anorak.
func PublishBringInPost(ctx *context.Context) {
	state, err := anorak_service.BringInPublished(ctx, ctx.Doer, ctx.Repo.Repository, ctx.FormString("branch"), ctx.FormString("theirs"))
	publishJSON(ctx, state, err)
}

// PublishTakeOverPost takes pushing over with the doer's own sign-in.
func PublishTakeOverPost(ctx *context.Context) {
	state, err := anorak_service.TakeOverPublish(ctx, ctx.Doer, ctx.Repo.Repository)
	publishJSON(ctx, state, err)
}

// PublishTakeOverBeforePost has the agent before each push run as the doer.
func PublishTakeOverBeforePost(ctx *context.Context) {
	state, err := anorak_service.TakeOverBeforePush(ctx, ctx.Doer, ctx.Repo.Repository)
	publishJSON(ctx, state, err)
}

// PublishSkipPost lets the commit the agent is checking go, this attempt only.
func PublishSkipPost(ctx *context.Context) {
	state, err := anorak_service.SkipAttempt(ctx, ctx.Doer, ctx.Repo.Repository, publishAttemptForm(ctx))
	publishJSON(ctx, state, err)
}

// PublishPushAnywayPost lets a held commit go, this attempt only.
func PublishPushAnywayPost(ctx *context.Context) {
	state, err := anorak_service.PushAnyway(ctx, ctx.Doer, ctx.Repo.Repository, publishAttemptForm(ctx))
	publishJSON(ctx, state, err)
}

// PublishCheckAgainPost has the agent check a held commit again.
func PublishCheckAgainPost(ctx *context.Context) {
	state, err := anorak_service.CheckAgain(ctx, ctx.Doer, ctx.Repo.Repository, publishAttemptForm(ctx))
	publishJSON(ctx, state, err)
}

// PublishStopPost stops publishing; the repository on GitHub stays as it is.
func PublishStopPost(ctx *context.Context) {
	if err := anorak_service.StopPublishing(ctx, ctx.Doer, ctx.Repo.Repository); err != nil {
		publishJSON(ctx, nil, err)
		return
	}
	state, err := anorak_service.GetPublishState(ctx, ctx.Doer, ctx.Repo.Repository)
	publishJSON(ctx, state, err)
}
