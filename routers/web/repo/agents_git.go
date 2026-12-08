// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	anorak_service "gitea.dev/services/anorak"
	auth_service "gitea.dev/services/auth"
	"gitea.dev/services/context"
	repo_service "gitea.dev/services/repository"
)

// AgentGitChecked lets a test act between a push token's check and the push it allowed.
var AgentGitChecked func(*http.Request)

// agentGitAccess applies an agent push token's limits to a git request: fetch and push of its task's repository only,
// smart HTTP only, while its attempt holds the lease. It returns the attempt, empty for any other credential.
func agentGitAccess(ctx *context.Context, repo *repo_model.Repository, serviceType string, isWiki bool) (string, bool) {
	if grant, ok := ctx.Data[auth_service.AnorakTerminalGrantKey].(anorak_model.AgentTerminalGrant); ok {
		return "", terminalGitAccess(ctx, repo, serviceType, isWiki, grant)
	}
	if readAttempt, _ := ctx.Data[auth_service.AnorakReadAttemptKey].(string); readAttempt != "" {
		return "", agentReadAccess(ctx, repo, serviceType, isWiki, readAttempt)
	}
	attemptID, _ := ctx.Data[auth_service.AnorakPushAttemptKey].(string)
	if attemptID == "" {
		return "", true
	}
	push := serviceType == ServiceTypeReceivePack
	if isWiki || (serviceType != ServiceTypeUploadPack && !push) {
		ctx.PlainText(http.StatusForbidden, "an agent push token only fetches and pushes over smart HTTP")
		return "", false
	}
	if _, err := anorak_service.CheckAgentGitAccess(ctx, repo, ctx.Doer, attemptID, push); err != nil {
		if ae, ok := errors.AsType[*anorak_service.AgentError](err); ok {
			ctx.PlainText(http.StatusForbidden, ae.Msg)
		} else {
			ctx.ServerError("CheckAgentGitAccess", err)
		}
		return "", false
	}
	if AgentGitChecked != nil {
		AgentGitChecked(ctx.Req)
	}
	return attemptID, true
}

// agentReadAccess applies an agent read token's limits to a git request: a fetch over smart HTTP only, of any
// repository the turn's account can read, while its attempt holds the lease.
func agentReadAccess(ctx *context.Context, repo *repo_model.Repository, serviceType string, isWiki bool, attemptID string) bool {
	if isWiki || serviceType != ServiceTypeUploadPack {
		ctx.PlainText(http.StatusForbidden, "an agent read token only fetches over smart HTTP")
		return false
	}
	if err := anorak_service.CheckAgentReadAccess(ctx, repo, ctx.Doer, attemptID); err != nil {
		if ae, ok := errors.AsType[*anorak_service.AgentError](err); ok {
			ctx.PlainText(http.StatusForbidden, ae.Msg)
		} else {
			ctx.ServerError("CheckAgentReadAccess", err)
		}
		return false
	}
	return true
}

// terminalGitAccess applies a terminal read token's limits to a git request: a fetch of its repository over smart HTTP
// only, while the person may still use the repo's agents on its host and the host's control claim it was made under
// holds.
func terminalGitAccess(ctx *context.Context, repo *repo_model.Repository, serviceType string, isWiki bool, grant anorak_model.AgentTerminalGrant) bool {
	if isWiki || serviceType != ServiceTypeUploadPack || repo.ID != grant.Repo {
		ctx.PlainText(http.StatusForbidden, "a terminal token only fetches its repository over smart HTTP")
		return false
	}
	if err := anorak_service.CheckTerminalGitAccess(ctx, repo, ctx.Doer, grant); err != nil {
		if ae, ok := errors.AsType[*anorak_service.AgentError](err); ok {
			ctx.PlainText(http.StatusForbidden, ae.Msg)
		} else {
			ctx.ServerError("CheckTerminalGitAccess", err)
		}
		return false
	}
	return true
}

// agentsStoreGitAccess limits a git request for a repo's agents store to a fetch over smart HTTP while agents are on,
// with a credential other than an agent's push, read or terminal token, of a store the repo has.
func agentsStoreGitAccess(ctx *context.Context, repo *repo_model.Repository, serviceType string) bool {
	if !anorak_service.AgentsOn(ctx) {
		ctx.PlainText(http.StatusNotFound, "Repository not found")
		return false
	}
	_, terminal := ctx.Data[auth_service.AnorakTerminalGrantKey].(anorak_model.AgentTerminalGrant)
	attemptID, _ := ctx.Data[auth_service.AnorakPushAttemptKey].(string)
	readAttempt, _ := ctx.Data[auth_service.AnorakReadAttemptKey].(string)
	switch {
	case serviceType != ServiceTypeUploadPack:
		ctx.PlainText(http.StatusForbidden, "the agents store is only fetched, over smart HTTP")
		return false
	case terminal || attemptID != "" || readAttempt != "":
		ctx.PlainText(http.StatusForbidden, "an agent's token doesn't read the agents store")
		return false
	}
	has, err := repo_service.HasAgentsStore(ctx, repo)
	if err != nil {
		ctx.ServerError("HasAgentsStore", err)
		return false
	}
	if !has {
		ctx.PlainText(http.StatusNotFound, "Repository not found")
	}
	return has
}

// runGit runs cmd in the handler's storage repo, or answers the request itself and returns false. A store's git starts
// through StartInAgentsStore, which checks again that it is the repo's own until git holds it.
func (h *serviceHandler) runGit(ctx *context.Context, cmd *gitcmd.Command) (bool, error) {
	if !h.isAgents {
		return true, cmd.WithRepo(h.getStorageRepo()).RunWithStderr(ctx)
	}
	started, err := repo_service.StartInAgentsStore(ctx, h.repo, func(store git.RepositoryFacade) error {
		return cmd.WithRepo(store).StartWithStderr(ctx)
	})
	switch {
	case !started && err != nil:
		ctx.ServerError("StartInAgentsStore", err)
		return false, nil
	case !started:
		ctx.PlainText(http.StatusNotFound, "Repository not found")
		return false, nil
	case err != nil:
		return true, err
	}
	return true, cmd.WaitWithStderr()
}
