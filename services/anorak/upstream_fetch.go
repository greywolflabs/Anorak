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
	repo_model "gitea.dev/models/repo"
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

// FetchRepoUpstream fetches the repo's upstream's branches into refs/upstream/heads/, signed in when the repo has a
// sign-in, and records when and how it went; while another fetch of the repo runs, it says so.
func FetchRepoUpstream(ctx context.Context, repo *repo_model.Repository, timeout time.Duration) error {
	if _, _, ok := upstreamOf(repo); !ok {
		return errNoUpstream
	}
	var err error
	acquired, lockErr := globallock.TryLockAndDo(ctx, fmt.Sprintf("anorak_upstream_fetch_%d", repo.ID), func(ctx context.Context) error {
		err = fetchRepoUpstream(ctx, repo, timeout)
		return nil
	})
	if lockErr == nil && !acquired {
		return errUpstreamFetching
	}
	return cmp.Or(lockErr, err)
}

func fetchRepoUpstream(ctx context.Context, repo *repo_model.Repository, timeout time.Duration) error {
	owner, name, _ := upstreamOf(repo)
	row, has, err := anorak_model.GetAgentUpstream(ctx, repo.ID)
	if err != nil {
		return err
	}
	if !has {
		row = &anorak_model.AgentUpstream{RepoID: repo.ID}
	}
	token, err := upstreamToken(ctx, row)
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
	if err := FetchRepoUpstream(context.WithoutCancel(ctx), repo, 30*time.Second); err != nil && !errors.Is(err, errUpstreamFetching) {
		log.Warn("fetch the upstream of %s: %v", repo.FullName(), err)
	}
}
