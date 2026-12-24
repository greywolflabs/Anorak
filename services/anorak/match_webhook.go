// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	webhook_module "gitea.dev/modules/webhook"
	"gitea.dev/services/convert"
)

// webhookEvent is Actions' name for an outside call starting a workflow, so a file's github.event reads as there.
const webhookEvent = "repository_dispatch"

// MaxWebhookBody is the largest body a webhook call may send.
const MaxWebhookBody = 64 * 1024

var (
	ErrWebhookNotFound  = util.NewNotExistErrorf("no trigger has this webhook URL")
	ErrWebhookDisabled  = errors.New("the trigger is disabled or no longer has the Webhook event")
	ErrWebhookCannotRun = errors.New("the repository can't run pipelines now")
	ErrWebhookBody      = errors.New("the body must be empty or one JSON value")
)

// WebhookTarget is the trigger a webhook URL starts, ready to take a call.
type WebhookTarget struct {
	Repo    *repo_model.Repository
	Trigger *anorak_model.Trigger
	events  []*anorak_model.EventConfig
}

// WebhookResult is what a call started: its run, or why its filters started nothing.
type WebhookResult struct {
	RunID  int64
	Reason string // set when nothing ran
}

// HasWebhookEvent reports whether t has the Webhook event, so it can have a webhook URL.
func HasWebhookEvent(t *anorak_model.Trigger) bool {
	return slices.ContainsFunc(t.Events, func(ev *anorak_model.EventConfig) bool { return ev.Type == webhookEvent })
}

// IsWebhookToken reports whether s has a webhook token's shape, so other strings never reach the database.
func IsWebhookToken(s string) bool {
	return len(s) == 40 && strings.Trim(s, "0123456789abcdef") == ""
}

// FindWebhookTarget is the trigger a webhook URL's token starts: ErrWebhookNotFound for an unknown token,
// ErrWebhookDisabled for a trigger that can't take calls, ErrWebhookCannotRun for a repo that can't run.
func FindWebhookTarget(ctx context.Context, token string) (*WebhookTarget, error) {
	if !IsWebhookToken(token) || !setting.Actions.Enabled {
		return nil, ErrWebhookNotFound
	}
	hook, err := anorak_model.GetTriggerWebhookByToken(ctx, token)
	if errors.Is(err, util.ErrNotExist) {
		return nil, ErrWebhookNotFound
	} else if err != nil {
		return nil, err
	}
	t, err := anorak_model.GetTrigger(ctx, hook.RepoID, hook.TriggerID)
	if errors.Is(err, util.ErrNotExist) {
		return nil, ErrWebhookNotFound
	} else if err != nil {
		return nil, err
	}
	events := slices.DeleteFunc(slices.Clone(t.Events), func(ev *anorak_model.EventConfig) bool { return ev.Type != webhookEvent })
	if !t.Enabled || len(events) == 0 || !GetEventType(webhookEvent).Active {
		return nil, ErrWebhookDisabled
	}
	repo, err := repo_model.GetRepositoryByID(ctx, t.RepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return nil, ErrWebhookNotFound
	} else if err != nil {
		return nil, err
	}
	if ok, err := repoCanRun(ctx, repo, t); err != nil {
		return nil, err
	} else if !ok {
		return nil, ErrWebhookCannotRun
	}
	return &WebhookTarget{Repo: repo, Trigger: t, events: events}, nil
}

// webhookBody is what Anorak reads from a call's body; the whole body goes into the payload.
type webhookBody struct {
	ref           string
	inputs        map[string]any
	eventType     string
	clientPayload any
}

// parseWebhookBody reads a call's body: empty or one JSON value. An object may set ref, inputs and event_type; one with
// event_type is GitHub's repository_dispatch body, whose client_payload is its own field, and any other body is the
// client_payload whole.
func parseWebhookBody(body []byte) (*webhookBody, error) {
	var whole any = map[string]any{}
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &whole); err != nil {
			return nil, ErrWebhookBody
		}
	}
	b := &webhookBody{clientPayload: whole}
	obj, ok := whole.(map[string]any)
	if !ok {
		return b, nil
	}
	var errs pipeline.FieldErrors
	if v, has := obj["ref"]; has {
		if b.ref, ok = v.(string); !ok {
			errs = append(errs, pipeline.FieldError{Field: "ref", Message: "must be a branch name"})
		}
	}
	if v, has := obj["inputs"]; has && v != nil {
		if b.inputs, ok = v.(map[string]any); !ok {
			errs = append(errs, pipeline.FieldError{Field: "inputs", Message: "must be an object of the pipeline's params"})
		}
	}
	if v, has := obj["event_type"]; has {
		b.eventType, ok = v.(string)
		if !ok || checkFilterValue(GetEventType(webhookEvent), FilterEventTypes, b.eventType) != nil {
			errs = append(errs, pipeline.FieldError{Field: "event_type", Message: fmt.Sprintf("must be a name of 1 to %d characters, no spaces", maxEventTypeLen)})
		}
		b.clientPayload = obj["client_payload"]
		if b.clientPayload == nil {
			b.clientPayload = map[string]any{}
		}
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return b, nil
}

// webhookBranch is the branch a call runs on: the default branch when ref is empty, else ref as a branch name or
// refs/heads/ name that the webhook's branches allow.
func webhookBranch(repo *repo_model.Repository, ev *anorak_model.EventConfig, ref string) (string, error) {
	if ref == "" {
		return repo.DefaultBranch, nil
	}
	name, full := strings.CutPrefix(ref, git.BranchPrefix)
	if !full && strings.HasPrefix(ref, "refs/") || name == "" {
		return "", pipeline.FieldErrors{{Field: "ref", Message: "must be a branch name"}}
	}
	if name != repo.DefaultBranch && (len(ev.Branches) == 0 || !matchPatterns(ev.Branches, name)) {
		return "", pipeline.FieldErrors{{Field: "ref", Message: name + " isn't a branch this webhook may run on"}}
	}
	return name, nil
}

// matchWebhook is the branch a call runs on and which of events its event_type and ref let through; none when no
// event_type matches.
func matchWebhook(repo *repo_model.Repository, events []*anorak_model.EventConfig, b *webhookBody) (branch string, matched []*anorak_model.EventConfig, err error) {
	for _, ev := range events {
		if len(ev.EventTypes) > 0 && !slices.Contains(ev.EventTypes, b.eventType) {
			continue
		}
		name, refErr := webhookBranch(repo, ev, b.ref)
		if refErr != nil {
			err = refErr
			continue
		}
		branch, matched = name, append(matched, ev)
	}
	if len(matched) > 0 {
		err = nil
	}
	return branch, matched, err
}

// startWebhookRun is replaced in tests.
var startWebhookRun = startRun

// StartWebhookRun starts target's trigger for one call to its webhook URL, on its branch's head with no commit status.
// It returns ErrWebhookBody or pipeline.FieldErrors (ref, inputs, event_type) when the call can't run, and starts
// nothing then. actionsToken is a run's Actions token the caller sent, so the loop guard sees that run; "" for none.
func StartWebhookRun(ctx context.Context, target *WebhookTarget, body []byte, actionsToken string) (*WebhookResult, error) {
	b, err := parseWebhookBody(body)
	if err != nil {
		return nil, err
	}
	repo, t := target.Repo, target.Trigger
	branch, events, err := matchWebhook(repo, target.events, b)
	if err != nil {
		return nil, err
	}
	if len(events) == 0 {
		return &WebhookResult{Reason: fmt.Sprintf("event_type %q isn't one this trigger runs on", b.eventType)}, nil
	}
	ref := git.RefNameFromBranch(branch)
	commit, err := codeCommit(ctx, repo, ref)
	if errors.Is(err, util.ErrNotExist) {
		return nil, pipeline.FieldErrors{{Field: "ref", Message: "there is no branch " + branch}}
	} else if err != nil {
		return nil, err
	}
	req := &RunRequest{Ref: ref, CommitSHA: commit.ID.String(), NoStatus: true, Payload: repositoryDispatchPayloadFunc(ctx, repo, ref, b, b.inputs)}
	start := startOf(ctx, repo, req, webhookEvent, events)
	if start == nil {
		return &WebhookResult{Reason: "the trigger's condition isn't met"}, nil
	}
	params := maps.Clone(paramsOrEmpty(t.Params))
	maps.Copy(params, start.inputs)
	maps.Copy(params, b.inputs) // what the call says itself wins
	if len(b.inputs) > 0 && start.err == nil {
		if err := checkWebhookInputs(ctx, repo, t, params); err != nil {
			return nil, err
		}
	}
	ciRepos, err := ListVisiblePipelineRepos(ctx, repo)
	if err != nil {
		return nil, err
	}
	if fillRequest(ctx, req, repo, t, webhookEvent, ciRepos) {
		return &WebhookResult{Reason: "turned off: " + req.Err.Error()}, nil
	}
	start.apply(req)
	req.Params, req.CancelOlder = params, false // each call carries its own data, so none is an older run of another
	e := &matchEvent{typ: webhookEvent, ref: ref, sha: req.CommitSHA, noStatus: true, cause: webhookCause(ctx, actionsToken)}
	if b.eventType != "" {
		e.history = []anorak_model.TriggerFieldChange{{Field: "event_type", After: b.eventType}}
	}
	req.History = eventHistory(req, e)
	guardLoops(ctx, repo, e, []*RunRequest{req})
	run := startWebhookRun(ctx, req)
	if run == nil {
		return nil, ErrRunNotRecorded
	}
	return &WebhookResult{RunID: run.ID}, nil
}

// checkWebhookInputs checks a call's params against those the trigger's file declares at its CI ref. A source that
// doesn't resolve isn't the call's fault: the run reports it.
func checkWebhookInputs(ctx context.Context, repo *repo_model.Repository, t *anorak_model.Trigger, params map[string]any) error {
	source, errs, err := ResolveTriggerSource(ctx, repo, TriggerOptions{
		CIRepoID: t.CIRepoID, CIRefType: t.CIRefType, CIRef: t.CIRef, Pipelines: pipeline.FormatStages(t.Stages),
	})
	if err != nil || len(errs) > 0 || source.Params == nil {
		return err
	}
	paramErrs, ok := errors.AsType[pipeline.FieldErrors](pipeline.ValidateParams(source.Params, params))
	if !ok {
		return nil
	}
	for i := range paramErrs {
		paramErrs[i].Field = "inputs." + paramErrs[i].Field
	}
	return paramErrs
}

// webhookCause finds the Anorak run whose Actions token a call sent, 0 for none or a token that isn't a running task's.
func webhookCause(ctx context.Context, actionsToken string) func() (int64, error) {
	return sync.OnceValues(func() (int64, error) {
		if actionsToken == "" {
			return 0, nil
		}
		task, err := actions_model.GetRunningTaskByToken(ctx, actionsToken)
		if err != nil {
			return 0, nil //nolint:nilerr // a token that isn't a running task's names no run, and doesn't refuse the call
		}
		_, causeID, err := eventStarter(ctx, user_model.NewActionsUserWithTaskID(task.ID))
		if errors.Is(err, util.ErrNotExist) {
			return causeID, nil
		}
		return causeID, err
	})
}

// repositoryDispatchPayloadFunc is Actions' repository_dispatch payload: action the call's event_type (webhook without
// one), client_payload as parseWebhookBody reads it, plus Anorak's webhook: the ref and inputs the call set.
func repositoryDispatchPayloadFunc(ctx context.Context, repo *repo_model.Repository, ref git.RefName, b *webhookBody, inputs map[string]any) payloadFunc {
	return sync.OnceValues(func() (*EventPayload, error) {
		hook := map[string]any{"ref": ref.String()}
		if len(inputs) > 0 {
			hook["inputs"] = inputs
		}
		payload, err := json.Marshal(map[string]any{
			"action": util.IfZero(b.eventType, "webhook"), "branch": ref.BranchName(), "client_payload": b.clientPayload,
			"repository": convert.ToRepo(ctx, repo, access_model.Permission{AccessMode: perm_model.AccessModeNone}),
			"webhook":    hook,
		})
		if err != nil {
			return nil, err
		}
		title := "Webhook"
		if b.eventType != "" {
			title += ": " + b.eventType
		}
		return &EventPayload{HookEvent: webhook_module.HookEventType(webhookEvent), TriggerEvent: webhookEvent, Title: title, JSON: string(payload)}, nil
	})
}

// NewWebhookURL gives t a new webhook URL, replacing its old one, and returns it. Only its hash is kept, so this is
// the one time anyone sees it.
func NewWebhookURL(ctx context.Context, repo *repo_model.Repository, by TriggerChangeBy, t *anorak_model.Trigger) (string, error) {
	if !HasWebhookEvent(t) {
		return "", ErrWebhookDisabled
	}
	_, hadOne := anorak_model.GetTriggerWebhook(ctx, repo.ID, t.ID)
	token, err := anorak_model.NewTriggerWebhook(ctx, repo.ID, t.ID, by.Doer.ID)
	if err != nil {
		return "", err
	}
	change := util.Iif(hadOne == nil, "regenerated", "created")
	if err := anorak_model.InsertTriggerHistory(ctx, by.history(t, anorak_model.TriggerHistoryWebhook, []anorak_model.TriggerFieldChange{{Field: "webhook_url", After: change}})); err != nil {
		log.Error("%s history of trigger %d's webhook URL: %v", logPrefix, t.ID, err)
	}
	return WebhookURL(token), nil
}

// WebhookURLOnSave gives a just-saved t its first webhook URL when it has the Webhook event and no URL yet, and returns
// it; "" when there is nothing to show.
func WebhookURLOnSave(ctx context.Context, repo *repo_model.Repository, by TriggerChangeBy, t *anorak_model.Trigger) (string, error) {
	if !HasWebhookEvent(t) {
		return "", nil
	}
	if _, err := anorak_model.GetTriggerWebhook(ctx, repo.ID, t.ID); !errors.Is(err, util.ErrNotExist) {
		return "", err
	}
	return NewWebhookURL(ctx, repo, by, t)
}

// IsNewWebhookURL reports whether a flash message is a webhook URL a save or Regenerate just made.
func IsNewWebhookURL(s string) bool {
	token, ok := strings.CutPrefix(s, setting.AppURL+WebhookURLPath)
	return ok && IsWebhookToken(token)
}

// WebhookURLPath is where webhook calls go, below ROOT_URL.
const WebhookURLPath = "api/anorak/webhooks/"

// WebhookURL is a webhook token's URL.
func WebhookURL(token string) string {
	return setting.AppURL + WebhookURLPath + token
}

// MaskedWebhookURL is a webhook URL as the Triggers tab shows it after its one showing: only its last four characters.
func MaskedWebhookURL(w *anorak_model.TriggerWebhook) string {
	return setting.AppURL + WebhookURLPath + strings.Repeat("•", 16) + w.TokenLastFour
}
