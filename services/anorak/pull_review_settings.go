// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"net/http"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// PullReviewSettings are a repository's pull request reviews as people see them (docs/anorak/agents.md, "Pull request
// review settings").
type PullReviewSettings struct {
	Enabled          bool
	RunAs            *user_model.User // nil while nobody was picked
	Reviewers        []*anorak_model.AgentProfile
	CountApproval    bool
	SkipDrafts       bool
	ReviewNewCommits bool
}

// PullReviewChange is a save of the settings: a nil field stays as it is.
type PullReviewChange struct {
	Enabled, CountApproval, SkipDrafts, ReviewNewCommits *bool
	RunAs                                                *user_model.User
	Reviewers                                            *[]int64
	Was                                                  *int64 // the person reviews ran as when the change was made, 0 for nobody
	Agent                                                bool   // made with an agent's push token
}

// errPullReviewsMoved is a save whose person changed meanwhile, by a takeover or a deleted account.
var errPullReviewsMoved = agentErr(http.StatusConflict, "stale", "the settings changed meanwhile: read them and try again")

var errPullReviewsByAgent = agentErr(http.StatusForbidden, "refused", "only a person switches reviews on, and decides whose login they run on and whether Looks good counts as their approval")

// GetRepoPullReviews reads the repository's settings, the defaults when it has none.
func GetRepoPullReviews(ctx context.Context, repo *repo_model.Repository) (*PullReviewSettings, error) {
	s, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	out := &PullReviewSettings{Enabled: s.PullReviews, CountApproval: s.ReviewApproves, SkipDrafts: !s.ReviewDraftsOn, ReviewNewCommits: !s.ReviewNewCommitsOff}
	if s.ReviewRunAs == 0 {
		return out, nil
	}
	if out.RunAs, err = user_model.GetUserByID(ctx, s.ReviewRunAs); user_model.IsErrUserNotExist(err) {
		return out, nil
	} else if err != nil {
		return nil, err
	}
	out.Reviewers, err = pullReviewersOf(ctx, s)
	return out, err
}

// pullReviewersOf are the row's reviewers that are still its person's agents, in their order.
func pullReviewersOf(ctx context.Context, s *anorak_model.AgentRepoSetting) ([]*anorak_model.AgentProfile, error) {
	profiles, err := anorak_model.ListAgentProfiles(ctx, s.ReviewRunAs)
	if err != nil {
		return nil, err
	}
	var out []*anorak_model.AgentProfile
	for _, id := range s.ReviewReviewers {
		if i := slices.IndexFunc(profiles, func(p *anorak_model.AgentProfile) bool { return p.ID == id }); i >= 0 {
			out = append(out, profiles[i])
		}
	}
	return out, nil
}

// SetRepoPullReviews is the one write of the settings. It checks the settings the change would give, as a whole, and
// saves all of it or nothing.
// A switch of the reviews then brings the first open pull requests' statuses in line, outside the agents' lock.
func SetRepoPullReviews(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, change *PullReviewChange) error {
	return globallock.LockAndDo(ctx, pullReviewSettingsKey(repo.ID), func(ctx context.Context) error {
		if err := withAgentsLocked(ctx, doer.ID, func(ctx context.Context) error { // the doer's agents hold still for the check
			return setRepoPullReviews(ctx, doer, repo, change)
		}); err != nil {
			return err
		}
		if _, err := sweepReviewStatuses(ctx, repo, reviewStatusBatch); err != nil {
			log.Warn("%s the anorak-review statuses of %s after a switch: %v", logPrefix, repo.FullName(), err) // the pass does the rest
		}
		return nil
	})
}

func setRepoPullReviews(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, change *PullReviewChange) error {
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return err
	}
	if !perm.IsAdmin() {
		return agentErr(http.StatusForbidden, "forbidden", "Only a repository admin changes these settings")
	}
	s, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID)
	if err != nil {
		return err
	}
	if change.Was != nil && *change.Was != s.ReviewRunAs {
		return errPullReviewsMoved
	}
	was := *s
	on := s.PullReviews
	if change.Enabled != nil {
		on = *change.Enabled
	}
	if change.Agent && (change.RunAs != nil || change.CountApproval != nil || on && !was.PullReviews ||
		change.Reviewers != nil && !slices.Equal(*change.Reviewers, was.ReviewReviewers)) {
		return errPullReviewsByAgent
	}
	if change.Agent {
		change.Reviewers = nil // the same reviewers again change nothing
	}
	if change.RunAs != nil && change.RunAs.ID != doer.ID {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "Reviews can only run as you: ask %s to turn them on", change.RunAs.Name)
	}
	picks := change.Reviewers != nil || change.CountApproval != nil
	// switching on spends someone's login, so only they do it; anyone else switching on takes over
	takeover := change.RunAs != nil || on && !was.PullReviews || s.ReviewRunAs == 0 && picks
	takeover = takeover && s.ReviewRunAs != doer.ID
	if takeover {
		s.ReviewRunAs, s.ReviewReviewers, s.ReviewApproves = doer.ID, nil, false // the earlier person's picks go
	}
	if picks && s.ReviewRunAs != doer.ID {
		name := "the person reviews run as"
		if u, err := user_model.GetUserByID(ctx, s.ReviewRunAs); err == nil {
			name = u.Name
		}
		return agentErr(http.StatusForbidden, "not_yours", "Only %s picks their reviewers and whether Looks good counts as their approval", name)
	}
	if change.Reviewers != nil {
		if err := checkPullReviewers(ctx, doer.ID, *change.Reviewers); err != nil {
			return err
		}
		s.ReviewReviewers = slices.Clone(*change.Reviewers)
	}
	if change.CountApproval != nil {
		s.ReviewApproves = *change.CountApproval
	}
	if change.SkipDrafts != nil {
		s.ReviewDraftsOn = !*change.SkipDrafts
	}
	if change.ReviewNewCommits != nil {
		s.ReviewNewCommitsOff = !*change.ReviewNewCommits
	}
	s.PullReviews = on
	if on && (!was.PullReviews || takeover || change.Reviewers != nil) {
		if err := checkPullReviewsOn(ctx, repo, s); err != nil {
			return err
		}
		if !was.PullReviews {
			s.PullReviewsSince = timeutil.TimeStampNow()
		}
	}
	var cols []string
	for _, c := range []struct {
		col     string
		changed bool
	}{
		{"pull_reviews", s.PullReviews != was.PullReviews},
		{"pull_reviews_since", s.PullReviewsSince != was.PullReviewsSince},
		{"review_run_as", s.ReviewRunAs != was.ReviewRunAs},
		{"review_reviewers", !slices.Equal(s.ReviewReviewers, was.ReviewReviewers)},
		{"review_approves", s.ReviewApproves != was.ReviewApproves},
		{"review_drafts_on", s.ReviewDraftsOn != was.ReviewDraftsOn},
		{"review_new_commits_off", s.ReviewNewCommitsOff != was.ReviewNewCommitsOff},
	} {
		if c.changed {
			cols = append(cols, c.col)
		}
	}
	if change.Agent && slices.ContainsFunc(cols, func(c string) bool { return c != "pull_reviews" }) {
		return errPullReviewsByAgent // an agent only switches reviews off
	}
	if len(cols) == 0 {
		return nil
	}
	if s.PullReviews != was.PullReviews { // owed until done, from the first pull request
		s.ReviewStatusSweep, s.ReviewStatusSweepAfter = anorak_model.ReviewStatusSweepOff, 0
		if s.PullReviews {
			s.ReviewStatusSweep = anorak_model.ReviewStatusSweepOn
		}
		cols = append(cols, "review_status_sweep", "review_status_sweep_after")
	}
	if saved, err := anorak_model.SaveAgentRepoSettingIf(ctx, s, builder.Eq{"review_run_as": was.ReviewRunAs}, cols...); err != nil || !saved {
		return cmp.Or[error](err, errPullReviewsMoved)
	}
	return nil
}

// checkPullReviewers refuses reviewers that aren't the person's Reviewers, are on an engine that can't review pull
// requests, are too many or named twice.
func checkPullReviewers(ctx context.Context, userID int64, ids []int64) error {
	if len(ids) > agent.MaxReviewers {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "pick at most %d reviewers, each once", agent.MaxReviewers)
	}
	profiles, err := anorak_model.ListAgentProfiles(ctx, userID)
	if err != nil {
		return err
	}
	lists, err := agentListsOf(ctx, userID, profiles)
	if err != nil {
		return err
	}
	for i, id := range ids {
		if slices.Contains(ids[:i], id) {
			return agentErr(http.StatusUnprocessableEntity, "invalid", "pick at most %d reviewers, each once", agent.MaxReviewers)
		}
		j := slices.IndexFunc(profiles, func(p *anorak_model.AgentProfile) bool { return p.ID == id })
		if j < 0 || !slices.Contains(lists.Reviewers, id) {
			return agentErr(http.StatusUnprocessableEntity, "invalid", "agent %d isn't one of your reviewers", id)
		}
		if !agent.ReviewsPulls(profiles[j].Engine) {
			return agentErr(http.StatusUnprocessableEntity, "invalid", "%s can't review pull requests yet: it runs on %s", profiles[j].Name, agent.EngineDisplay(profiles[j].Engine))
		}
	}
	return nil
}

// checkPullReviewsOn refuses settings with reviews on that can't review: the repository runs no agents, the person
// can't run them here, or no reviewer can run.
func checkPullReviewsOn(ctx context.Context, repo *repo_model.Repository, s *anorak_model.AgentRepoSetting) error {
	if !AgentsEligible(ctx, repo) {
		return agentErr(http.StatusForbidden, "not_eligible", "agents cannot run in this repository")
	}
	runAs, err := user_model.GetUserByID(ctx, s.ReviewRunAs)
	if user_model.IsErrUserNotExist(err) {
		return errPullReviewsMoved
	} else if err != nil {
		return err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, runAs)
	if err != nil {
		return err
	}
	if can, err := CanRunAgents(ctx, runAs, perm, repo); err != nil {
		return err
	} else if !can {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "%s can't run agents in this repository", runAs.Name)
	}
	reviewers, err := pullReviewersOf(ctx, s)
	if err != nil {
		return err
	}
	lists, err := GetAgentLists(ctx, s.ReviewRunAs)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(reviewers, func(p *anorak_model.AgentProfile) bool {
		return agent.ReviewsPulls(p.Engine) && slices.Contains(lists.Reviewers, p.ID)
	}) {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "Tick at least one reviewer")
	}
	return nil
}

// pullReviewRepos are the repositories whose reviews run as the person and tick the agent.
func pullReviewRepos(ctx context.Context, ownerID, id int64) (map[int64]bool, error) {
	rows, err := anorak_model.PullReviewRows(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	out := map[int64]bool{}
	for _, r := range rows {
		if slices.Contains(r.ReviewReviewers, id) {
			out[r.RepoID] = true
		}
	}
	return out, nil
}

// dropFromPullReviews takes the deleted agent out of the reviewers its person ticked.
func dropFromPullReviews(ctx context.Context, ownerID, id int64) error {
	rows, err := anorak_model.PullReviewRows(ctx, ownerID)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if slices.Contains(r.ReviewReviewers, id) {
			r.ReviewReviewers = slices.DeleteFunc(r.ReviewReviewers, func(v int64) bool { return v == id })
			// only while the reviews still run as the person: a takeover meanwhile brought its own reviewers
			if _, err := anorak_model.SaveAgentRepoSettingIf(ctx, r, builder.Eq{"review_run_as": ownerID}, "review_reviewers"); err != nil {
				return err
			}
		}
	}
	return nil
}
