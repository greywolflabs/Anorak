// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

// An imported repo follows its upstream (docs/anorak/agents.md, "Upstream"): Anorak fetches the upstream's branches into
// refs/upstream/heads/, which nobody else writes, never touching the repo's own branches.

// upstreamGit is where upstream repos are fetched from; tests point it at local ones.
var upstreamGit = "https://github.com/"

// upstreamFresh is how long a fetch serves before the next task fetches again, and upstreamRetry how long after a
// failed one.
const (
	upstreamFresh = time.Minute
	upstreamRetry = 5 * time.Minute
)

// errUpstreamFetching is a fetch asked for while another of the same repo runs.
var errUpstreamFetching = agentErr(http.StatusConflict, "fetching", "upstream's branches are being fetched already")

// FetchRepoUpstream fetches the repo's upstream's branches into refs/upstream/heads/, signed in with the repo's own
// sign-in, else doer's account sign-in when a person asked for it (nil when Anorak fetches by itself), and records when
// and how it went; while another fetch of the repo runs, it says so.
func FetchRepoUpstream(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, timeout time.Duration) error {
	if _, _, ok := upstreamOf(repo); !ok {
		return errNoUpstream
	}
	var err error
	acquired, lockErr := globallock.TryLockAndDo(ctx, fmt.Sprintf("anorak_upstream_fetch_%d", repo.ID), func(ctx context.Context) error {
		err = fetchRepoUpstream(ctx, doer, repo, timeout)
		return nil
	})
	if lockErr == nil && !acquired {
		return errUpstreamFetching
	}
	return cmp.Or(lockErr, err)
}

func fetchRepoUpstream(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, timeout time.Duration) error {
	owner, name, _ := upstreamOf(repo)
	row, has, err := anorak_model.GetAgentUpstream(ctx, repo.ID)
	if err != nil {
		return err
	}
	if !has {
		row = &anorak_model.AgentUpstream{RepoID: repo.ID}
	}
	var token string
	signer, err := upstreamSignIn(ctx, row, doer)
	if err == nil {
		token, err = signer.Token(ctx)
	}
	env := upstreamGitEnv(token)
	if err == nil {
		_, stderr, runErr := gitcmd.NewCommand("fetch", "--no-tags", "--prune", "--no-write-fetch-head", "--quiet").
			AddDynamicArguments(upstreamGit+owner+"/"+name+".git", "+refs/heads/*:"+agent.UpstreamRefPrefix+"heads/*").
			WithRepo(repo).WithEnv(env).WithTimeout(timeout).RunStdString(ctx)
		if runErr != nil {
			err = util.NewInvalidArgumentErrorf("git fetch: %s", util.SanitizeCredentialURLs(redactUpstream(stderr, token)))
		}
	}
	row.FetchedUnix, row.FetchError = timeutil.TimeStampNow(), ""
	if err != nil {
		row.FetchError = cutUTF8(redactUpstream(err.Error(), token), 1024)
	}
	if saveErr := saveUpstreamRow(context.WithoutCancel(ctx), row, "fetched_unix", "fetch_error"); saveErr != nil {
		return saveErr
	}
	return err
}

// fetchUpstreamIfStale fetches an imported repo's upstream before a turn starts a task's branch, unless it fetched
// within upstreamFresh, or tried and failed within upstreamRetry; waiting at most 30 seconds, a failure only leaves the
// task on what was fetched before.
func fetchUpstreamIfStale(ctx context.Context, repo *repo_model.Repository) {
	if _, _, ok := upstreamOf(repo); !ok {
		return
	}
	row, has, err := anorak_model.GetAgentUpstream(ctx, repo.ID)
	if err != nil {
		return
	}
	if wait := upstreamFresh; has {
		if row.FetchError != "" {
			wait = upstreamRetry
		}
		if time.Since(row.FetchedUnix.AsTime()) < wait {
			return
		}
	}
	// to its end even when the request goes; another running fetch is as good
	if err := FetchRepoUpstream(context.WithoutCancel(ctx), nil, repo, 30*time.Second); err != nil && !errors.Is(err, errUpstreamFetching) {
		log.Warn("fetch the upstream of %s: %v", repo.FullName(), err)
	}
}

// FetchTaskUpstream fetches the repo's upstream's branches for someone who may send the task, with their sign-in, and
// answers the task's preview again: a private upstream that Anorak can't fetch by itself gets its base this way.
func FetchTaskUpstream(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, index int64) (*UpstreamPreview, error) {
	task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, errAgentsNotFound
	}
	if may, err := mayTaskSendUpstream(ctx, doer, perm, repo, task); err != nil || !may {
		return nil, cmp.Or(err, error(agentErr(http.StatusForbidden, "forbidden", "only the task's driver or a repository admin fetches its upstream")))
	}
	// to its end even when the request goes, so what it fetched is recorded
	if err := FetchRepoUpstream(context.WithoutCancel(ctx), doer, repo, 10*time.Minute); err != nil {
		if _, ok := errors.AsType[*AgentError](err); ok {
			return nil, err
		}
		return nil, agentErr(http.StatusBadGateway, "fetch_failed", "fetching upstream's branches failed: %s", err.Error())
	}
	return PreviewUpstreamSend(ctx, doer, perm, repo, task)
}
