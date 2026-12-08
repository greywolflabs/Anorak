// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"net/http"
	"time"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/timeutil"
)

// terminalTokenLifetime is how long a terminal read token fetches, enough for one clone to start.
const terminalTokenLifetime = 5 * time.Minute

var (
	errTerminalTokenRefused = agentErr(http.StatusForbidden, "terminal_refused", "the terminal token no longer allows this fetch")
	// errTerminalNothingToFetch is a repo whose default branch has no commit, so a first terminal can't make a folder.
	errTerminalNothingToFetch = errors.New("the repo has nothing to fetch")
)

// CheckTerminalGitAccess checks, at each use of a terminal read token, that its grant still holds: agents are on, the
// person may still use the repo's agents, the repo still runs theirs on the token's host, which maps the person, and
// the host's control claim the token was made under is live.
func CheckTerminalGitAccess(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, grant anorak_model.AgentTerminalGrant) error {
	if doer == nil || doer.ID != grant.Person || repo == nil || repo.ID != grant.Repo || !AgentsOn(ctx) {
		return errTerminalTokenRefused
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return err
	}
	if ok, err := CanRunAgents(ctx, doer, perm, repo); err != nil || !ok {
		return orRefused(err)
	}
	host, err := hostFor(ctx, repo, doer.ID)
	if err != nil || host == nil || host.ID != grant.Host {
		return orRefused(err)
	}
	if ok, err := hostMaps(ctx, host, doer.ID); err != nil || !ok {
		return orRefused(err)
	}
	c, has, err := anorak_model.GetAgentTerminalControl(ctx, grant.Host)
	if err != nil || !has || !c.Live(timeutil.TimeStampNow()) || c.Generation != grant.Generation {
		return orRefused(err)
	}
	return nil
}

func orRefused(err error) error {
	if err != nil {
		return err
	}
	return errTerminalTokenRefused
}

// terminalFirstUse records the server's evidence that the host may hold the person's workspaces in the repo, before
// the host hears anything that lets it make one, and answers what a first terminal needs to make the project folder, or
// errTerminalNothingToFetch for an empty repo.
func terminalFirstUse(ctx context.Context, req TerminalRequest, gen int64) (*agent.TerminalProject, error) {
	repo, err := repo_model.GetRepositoryByID(ctx, req.Repo)
	if err != nil {
		return nil, err
	}
	if repo.IsEmpty || repo.DefaultBranch == "" {
		return nil, errTerminalNothingToFetch
	}
	gitRepo, err := git.OpenRepository(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer gitRepo.Close()
	sha, err := gitRepo.GetBranchCommitID(ctx, repo.DefaultBranch)
	if err != nil {
		return nil, errTerminalNothingToFetch
	}
	if err := anorak_model.RecordAgentHostWorkspace(ctx, req.Host, req.Repo, req.Person); err != nil {
		return nil, err
	}
	token := anorak_model.AgentTerminalToken(anorak_model.AgentTerminalGrant{
		Host: req.Host, Person: req.Person, Repo: req.Repo, Generation: gen, Expires: timeutil.TimeStampNow().AddDuration(terminalTokenLifetime),
	})
	return &agent.TerminalProject{Owner: repo.OwnerName, Name: repo.Name, Branch: repo.DefaultBranch, BaseSHA: sha, Token: token}, nil
}

// terminalClosures are the reported terminal windows the host must close, those of a person who may no longer use the
// repo's agents on it: agents are off, the host retires, the repo is gone or runs their agents elsewhere, or the host
// no longer maps the person, or they can no longer run the repo's agents.
func terminalClosures(ctx context.Context, host *anorak_model.AgentRunner, windows []agent.TerminalWindowReport) ([]agent.TerminalWindowReport, error) {
	allowed := map[[2]int64]bool{}
	var closures []agent.TerminalWindowReport
	for _, w := range windows {
		k := [2]int64{w.Person, w.Repo}
		ok, seen := allowed[k]
		if !seen {
			var err error
			if ok, err = terminalAllowed(ctx, host, w.Person, w.Repo); err != nil {
				return nil, err
			}
			allowed[k] = ok
		}
		if !ok {
			closures = append(closures, w)
		}
	}
	return closures, nil
}

func terminalAllowed(ctx context.Context, host *anorak_model.AgentRunner, person, repoID int64) (bool, error) {
	if !host.Active() || !AgentsOn(ctx) {
		return false, nil
	}
	repo, err := repo_model.GetRepositoryByID(ctx, repoID)
	if repo_model.IsErrRepoNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if current, err := hostFor(ctx, repo, person); err != nil || current == nil || current.ID != host.ID {
		return false, err
	}
	if ok, err := hostMaps(ctx, host, person); err != nil || !ok {
		return false, err
	}
	doer, err := user_model.GetUserByID(ctx, person)
	if user_model.IsErrUserNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return false, err
	}
	return CanRunAgents(ctx, doer, perm, repo)
}
