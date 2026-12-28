// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/timeutil"
	"gitea.dev/services/cron"
)

// A sent task's pull request upstream (docs/anorak/agents.md, "Upstream"): its state, checks and reviews, read from
// GitHub when the task's page asks and at most so often, and for open ones every few minutes in the background.

// How long what GitHub said of an open pull request serves, and of a closed or merged one.
const (
	upstreamPullFresh  = time.Minute
	upstreamPullSettle = 10 * time.Minute
)

// upstreamPullSyncMax is how many open pull requests one background pass reads.
const upstreamPullSyncMax = 100

var registerUpstreamPullsTask = func() error {
	return cron.RegisterTask("anorak_sync_upstream_pulls", &cron.BaseConfig{Enabled: true, Schedule: "@every 5m"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error { return syncUpstreamPulls(ctx) })
}

// refreshUpstreamPull reads the send's pull request from GitHub unless what it said last is still fresh: the pull
// request itself, then its head's checks and its reviews, whose reads failing keep what was read of them before. A
// failed read counts as a read too, so a pull request GitHub won't show waits its turn like the others.
//
// Without the repo's own sign-in it reads with accountToken, the account sign-in of the person looking who may send the
// task, or anonymously, as a public repo allows; the background pass never uses a person's sign-in (rule 17).
func refreshUpstreamPull(ctx context.Context, repo *repo_model.Repository, sent *anorak_model.AgentUpstreamSend, accountToken string) error {
	fresh := upstreamPullFresh
	if sent.PullState == "closed" || sent.PullState == "merged" {
		fresh = upstreamPullSettle
	}
	// an anonymous read may have failed on a private upstream, which the viewer's own sign-in reads at once
	if sent.PullNumber == 0 || time.Since(sent.PolledUnix.AsTime()) < fresh && (sent.PolledSignedIn || accountToken == "") {
		return nil
	}
	owner, name, ok := upstreamOf(repo)
	if !ok {
		return errNoUpstream
	}
	sent.PolledUnix = timeutil.TimeStampNow()
	c, err := upstreamPullClient(ctx, repo, sent, owner, name, accountToken)
	if err == nil {
		err = readUpstreamPull(ctx, c, fmt.Sprintf("/repos/%s/%s", owner, name), sent)
	}
	sent.PolledSignedIn = err == nil && c.token != "" // a sign-in that couldn't read it lets another try at once
	// only onto the pull request it read, as a send may have moved the row to a new one meanwhile; also when the read ran
	// out of time, so it waits its turn
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, saveErr := db.GetEngine(saveCtx).ID(sent.ID).Where("pull_number = ?", sent.PullNumber).
		Cols("pull_state", "checks_state", "approvals", "changes_requested", "polled_unix", "polled_signed_in").Update(sent); saveErr != nil {
		return saveErr
	}
	return err
}

// upstreamPullClient signs in to read the upstream's pull request as the repo's own sign-in opens it, else with
// accountToken, or reads anonymously, as a public repo allows.
func upstreamPullClient(ctx context.Context, repo *repo_model.Repository, sent *anorak_model.AgentUpstreamSend, owner, name, accountToken string) (*githubClient, error) {
	row, has, err := anorak_model.GetAgentUpstream(ctx, repo.ID)
	if err != nil || !has || row.Kind == "" {
		return &githubClient{token: accountToken}, err
	}
	token, err := upstreamToken(ctx, row)
	if err == nil && row.Kind == upstreamApp && (sent.HeadOwner != owner || sent.HeadName != name) {
		token, err = upstreamAppToken(ctx, row, owner, name)
	}
	return &githubClient{token: token}, err
}

// upstreamPages is how many pages of 100 a pull request's checks or reviews are read to.
const upstreamPages = 10

func readUpstreamPull(ctx context.Context, c *githubClient, base string, sent *anorak_model.AgentUpstreamSend) error {
	var pr struct {
		State  string `json:"state"`
		Merged bool   `json:"merged"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if _, err := c.call(ctx, http.MethodGet, fmt.Sprintf("%s/pulls/%d", base, sent.PullNumber), &pr); err != nil {
		return err
	}
	sent.PullState = pr.State
	if pr.Merged {
		sent.PullState = "merged"
	}
	if checks, err := upstreamChecks(ctx, c, base, pr.Head.SHA); err == nil {
		sent.ChecksState = checks
	} else {
		log.Debug("read the checks of %s@%s: %v", base, pr.Head.SHA, err)
	}
	if approvals, changes, err := upstreamReviews(ctx, c, base, sent.PullNumber); err == nil {
		sent.Approvals, sent.ChangesRequested = approvals, changes
	} else {
		log.Debug("read the reviews of %s#%d: %v", base, sent.PullNumber, err)
	}
	return nil
}

// upstreamChecks is a commit's commit statuses and check runs together: failure, pending, success, or empty without any.
func upstreamChecks(ctx context.Context, c *githubClient, base, sha string) (string, error) {
	var status struct {
		State      string `json:"state"`
		TotalCount int    `json:"total_count"`
	}
	if _, err := c.call(ctx, http.MethodGet, fmt.Sprintf("%s/commits/%s/status", base, sha), &status); err != nil {
		return "", err
	}
	seen := map[string]bool{}
	if status.TotalCount > 0 {
		seen[status.State] = true
	}
	for page := 1; page <= upstreamPages; page++ {
		var runs struct {
			TotalCount int `json:"total_count"`
			CheckRuns  []struct {
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
			} `json:"check_runs"`
		}
		if _, err := c.call(ctx, http.MethodGet, fmt.Sprintf("%s/commits/%s/check-runs?per_page=100&page=%d", base, sha, page), &runs); err != nil {
			return "", err
		}
		for _, r := range runs.CheckRuns {
			switch {
			case r.Status != "completed":
				seen["pending"] = true
			case r.Conclusion == "stale": // superseded, says nothing
			case r.Conclusion == "failure" || r.Conclusion == "timed_out" || r.Conclusion == "cancelled" || r.Conclusion == "action_required":
				seen["failure"] = true
			default:
				seen["success"] = true
			}
		}
		if len(runs.CheckRuns) < 100 || page*100 >= runs.TotalCount {
			break
		}
	}
	switch {
	case seen["failure"] || seen["error"]:
		return "failure", nil
	case seen["pending"]:
		return "pending", nil
	case seen["success"]:
		return "success", nil
	}
	return "", nil
}

// upstreamReviews counts each reviewer's last verdict on a pull request: approvals and changes requested.
func upstreamReviews(ctx context.Context, c *githubClient, base string, number int64) (int, int, error) {
	latest := map[int64]string{}
	for page := 1; page <= upstreamPages; page++ {
		var reviews []struct {
			User *struct {
				ID int64 `json:"id"`
			} `json:"user"`
			State string `json:"state"`
		}
		if _, err := c.call(ctx, http.MethodGet, fmt.Sprintf("%s/pulls/%d/reviews?per_page=100&page=%d", base, number, page), &reviews); err != nil {
			return 0, 0, err
		}
		for _, r := range reviews {
			if r.User != nil && (r.State == "APPROVED" || r.State == "CHANGES_REQUESTED" || r.State == "DISMISSED") {
				latest[r.User.ID] = r.State
			}
		}
		if len(reviews) < 100 {
			break
		}
	}
	approvals, changes := 0, 0
	for _, state := range latest {
		switch state {
		case "APPROVED":
			approvals++
		case "CHANGES_REQUESTED":
			changes++
		}
	}
	return approvals, changes, nil
}

// syncUpstreamPulls reads the open pull requests of tasks that aren't closed, the least recently read first.
func syncUpstreamPulls(ctx context.Context) error {
	var sends []*anorak_model.AgentUpstreamSend
	if err := db.GetEngine(ctx).Table("anorak_upstream_send").Alias("s").
		Join("INNER", []string{"anorak_agent_task", "t"}, "t.repo_id = s.repo_id AND t.`index` = s.task_index").
		Where("s.pull_number > 0 AND s.pull_state IN ('', 'open') AND t.status <> ?", agent.StatusDone).
		OrderBy("s.polled_unix").Limit(upstreamPullSyncMax).Select("s.*").Find(&sends); err != nil {
		return err
	}
	for _, sent := range sends {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		repo, err := repo_model.GetRepositoryByID(ctx, sent.RepoID)
		if err != nil {
			continue
		}
		_, err = globallock.TryLockAndDo(ctx, fmt.Sprintf("anorak_upstream_pull_%d", sent.ID), func(ctx context.Context) error {
			return refreshUpstreamPull(ctx, repo, sent, "")
		})
		if err != nil && !errors.Is(err, errNoUpstream) {
			log.Warn("read %s's pull request upstream for task %d: %v", repo.FullName(), sent.TaskIndex, err)
		}
	}
	return nil
}
