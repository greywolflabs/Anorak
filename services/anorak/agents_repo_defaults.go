// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
)

// A person's repository defaults, as docs/anorak/agents.md
// ("Repository defaults") says: per repo they may start tasks in, the coding agent and reviewers a new task there takes.

const MaxRepoDefaults = 100 // a bound on the rows per person

// RepoDefault is one of the person's rows with its repo.
type RepoDefault struct {
	*anorak_model.AgentRepoDefault
	Repo *repo_model.Repository
}

// RepoUse is how one of the person's rows uses an agent: as its coding agent, or among its own reviewers, with the
// reviewers it keeps without it.
type RepoUse struct {
	RepoID        int64
	Coding        bool
	Reviewer      bool
	ReviewersLeft []int64
	PullReviews   bool // ticked to review the repository's pull requests
}

// MayStartTasks reports whether the doer may start tasks in the repo, as Home lists repos.
func MayStartTasks(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) (bool, error) {
	if !repo.UnitEnabled(ctx, unit_model.TypeAgents) {
		return false, nil
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return false, err
	}
	return CanRunAgents(ctx, doer, perm, repo)
}

func repoRefusal(err *AgentError, repoID int64) *AgentError {
	err.Current = map[string]any{"repo": repoID}
	return err
}

// ListRepoDefaults lists the doer's rows on repos they may still start tasks in, by the repos' names.
func ListRepoDefaults(ctx context.Context, doer *user_model.User) ([]*RepoDefault, error) {
	rows, err := anorak_model.ListAgentRepoDefaults(ctx, doer.ID)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	ids := make([]int64, len(rows))
	for i, r := range rows {
		ids[i] = r.RepoID
	}
	repos, err := repo_model.GetRepositoriesMapByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]*RepoDefault, 0, len(rows))
	for _, r := range rows {
		repo := repos[r.RepoID]
		if repo == nil {
			continue
		}
		if may, err := MayStartTasks(ctx, doer, repo); err != nil {
			return nil, err
		} else if may {
			out = append(out, &RepoDefault{AgentRepoDefault: r, Repo: repo})
		}
	}
	slices.SortFunc(out, func(a, b *RepoDefault) int {
		return strings.Compare(strings.ToLower(a.Repo.FullName()), strings.ToLower(b.Repo.FullName()))
	})
	return out, nil
}

// RepoDefaultChange is one row the Repository defaults card changed or added: the fields it set, the others staying as
// they are, so another tab's or the agent chip's change to them isn't undone.
type RepoDefaultChange struct {
	RepoID       int64
	CodingAgent  *int64  // nil keeps it; 0 is the person's default
	SetReviewers bool    // false keeps them
	Reviewers    []int64 // with SetReviewers: nil for the person's Reviewers, else the repo's own
}

// RepoDefaultsSave is what the card saves at once: the rows it changed or added and the repos whose rows it removed.
type RepoDefaultsSave struct {
	Rows    []*RepoDefaultChange
	Removed []int64
}

// checkRepoDefault refuses a row naming an agent that isn't one of owned, or reviewers that aren't 1 to
// agent.MaxReviewers of them, each once.
func checkRepoDefault(r *anorak_model.AgentRepoDefault, owned map[int64]bool) *AgentError {
	if r.CodingAgent != 0 && !owned[r.CodingAgent] {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "agent %d is not one of yours", r.CodingAgent)
	}
	if !r.OnlyReviewers {
		return nil
	}
	if len(r.Reviewers) == 0 || len(r.Reviewers) > agent.MaxReviewers {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "a repository's own reviewers are 1 to %d agents", agent.MaxReviewers)
	}
	for i, id := range r.Reviewers {
		if !owned[id] || slices.Contains(r.Reviewers[:i], id) {
			return agentErr(http.StatusUnprocessableEntity, "invalid", "a repository's reviewers are your agents, each once")
		}
	}
	return nil
}

func ownedAgents(ctx context.Context, ownerID int64) (map[int64]bool, []*anorak_model.AgentProfile, error) {
	profiles, err := anorak_model.ListAgentProfiles(ctx, ownerID)
	if err != nil {
		return nil, nil, err
	}
	owned := make(map[int64]bool, len(profiles))
	for _, p := range profiles {
		owned[p.ID] = true
	}
	return owned, profiles, nil
}

// pruneRepoDefaults deletes the person's rows whose repo is gone (one written while its repo was deleted can outlive
// it) and refuses more than MaxRepoDefaults left.
func pruneRepoDefaults(ctx context.Context, ownerID int64) error {
	rows, err := anorak_model.ListAgentRepoDefaults(ctx, ownerID)
	if err != nil {
		return err
	}
	ids := make([]int64, len(rows))
	for i, r := range rows {
		ids[i] = r.RepoID
	}
	repos, err := repo_model.GetRepositoriesMapByIDs(ctx, ids)
	if err != nil {
		return err
	}
	n := 0
	for _, r := range rows {
		if repos[r.RepoID] == nil {
			if err := anorak_model.DeleteAgentRepoDefault(ctx, ownerID, r.RepoID); err != nil {
				return err
			}
		} else {
			n++
		}
	}
	if n > MaxRepoDefaults {
		return agentErr(http.StatusUnprocessableEntity, "too_many", "you can have defaults for at most %d repositories", MaxRepoDefaults)
	}
	return nil
}

// SaveRepoDefaults saves the card's rows in one go under the doer's lock; one refusal saves nothing. A warning about
// a deleted agent goes once the person sets the field it's about.
func SaveRepoDefaults(ctx context.Context, doer *user_model.User, save *RepoDefaultsSave) error {
	return withAgentsLocked(ctx, doer.ID, func(ctx context.Context) error {
		owned, profiles, err := ownedAgents(ctx, doer.ID)
		if err != nil {
			return err
		}
		for _, repoID := range save.Removed {
			if err := anorak_model.DeleteAgentRepoDefault(ctx, doer.ID, repoID); err != nil {
				return err
			}
		}
		seen := map[int64]bool{}
		for _, c := range save.Rows {
			if seen[c.RepoID] || slices.Contains(save.Removed, c.RepoID) {
				return repoRefusal(agentErr(http.StatusUnprocessableEntity, "invalid", "the card names a repository twice"), c.RepoID)
			}
			seen[c.RepoID] = true
			// one refusal whether the repo is missing or just not theirs, naming neither
			cannot := repoRefusal(agentErr(http.StatusUnprocessableEntity, "invalid", "you can't start tasks in that repository"), c.RepoID)
			repo, err := repo_model.GetRepositoryByID(ctx, c.RepoID)
			if repo_model.IsErrRepoNotExist(err) {
				return cannot
			} else if err != nil {
				return err
			}
			if may, err := MayStartTasks(ctx, doer, repo); err != nil {
				return err
			} else if !may {
				return cannot
			}
			row, err := anorak_model.GetAgentRepoDefault(ctx, doer.ID, c.RepoID)
			if err != nil {
				return err
			}
			if row == nil {
				row = &anorak_model.AgentRepoDefault{OwnerID: doer.ID, RepoID: c.RepoID}
			}
			before := slices.Clone(row.Reviewers)
			if c.CodingAgent != nil {
				row.CodingAgent, row.CodingGone = *c.CodingAgent, ""
			}
			if c.SetReviewers {
				row.OnlyReviewers, row.Reviewers, row.ReviewersGone = c.Reviewers != nil, c.Reviewers, ""
			}
			if err := checkRepoDefault(row, owned); err != nil {
				return repoRefusal(err, c.RepoID)
			}
			if err := checkNewReviewers(profiles, row.Reviewers, func(id int64, _ string) bool { return slices.Contains(before, id) }); err != nil {
				return repoRefusal(err, c.RepoID)
			}
			if err := anorak_model.SaveAgentRepoDefault(ctx, row); err != nil {
				return err
			}
		}
		return pruneRepoDefaults(ctx, doer.ID)
	})
}

// SetRepoDefault changes the doer's row for one repo, as the API does, all under their agents lock: what c sets
// changes and clears its warning, what it leaves out stays, and a row left with nothing of its own and no warning is
// removed, as SetRepoDefaultAgent's tick removes it. It answers the row, nil once there is none.
func SetRepoDefault(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, c *RepoDefaultChange) (*anorak_model.AgentRepoDefault, error) {
	var out *anorak_model.AgentRepoDefault
	err := withAgentsLocked(ctx, doer.ID, func(ctx context.Context) error {
		owned, profiles, err := ownedAgents(ctx, doer.ID)
		if err != nil {
			return err
		}
		row, err := anorak_model.GetAgentRepoDefault(ctx, doer.ID, repo.ID)
		if err != nil {
			return err
		}
		if row == nil {
			row = &anorak_model.AgentRepoDefault{OwnerID: doer.ID, RepoID: repo.ID}
		}
		before := slices.Clone(row.Reviewers)
		if c.CodingAgent != nil {
			row.CodingAgent, row.CodingGone = *c.CodingAgent, ""
		}
		if c.SetReviewers {
			row.OnlyReviewers, row.Reviewers, row.ReviewersGone = c.Reviewers != nil, c.Reviewers, ""
		}
		if err := checkRepoDefault(row, owned); err != nil {
			return err
		}
		if err := checkNewReviewers(profiles, row.Reviewers, func(id int64, _ string) bool { return slices.Contains(before, id) }); err != nil {
			return err
		}
		if row.CodingAgent == 0 && !row.OnlyReviewers && row.CodingGone == "" && row.ReviewersGone == "" {
			return anorak_model.DeleteAgentRepoDefault(ctx, doer.ID, repo.ID)
		}
		if err := anorak_model.SaveAgentRepoDefault(ctx, row); err != nil {
			return err
		}
		out = row
		return pruneRepoDefaults(ctx, doer.ID)
	})
	return out, err
}

// SetRepoDefaultAgent is the agent chip's "Default for" tick: agentID, one of the doer's agents, becomes their coding
// agent in the repo, adding the row when there is none; 0 takes it back to their default, and removes a row left
// with nothing of its own and no warning to show.
func SetRepoDefaultAgent(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, agentID int64) error {
	return withAgentsLocked(ctx, doer.ID, func(ctx context.Context) error {
		if agentID != 0 {
			if p, err := anorak_model.GetAgentProfile(ctx, doer.ID, agentID); err != nil {
				return err
			} else if p == nil {
				return agentErr(http.StatusUnprocessableEntity, "invalid", "agent %d is not one of your agents", agentID)
			}
		}
		row, err := anorak_model.GetAgentRepoDefault(ctx, doer.ID, repo.ID)
		if err != nil {
			return err
		}
		switch {
		case row == nil && agentID == 0:
			return nil
		case row != nil && agentID == 0 && !row.OnlyReviewers && row.ReviewersGone == "":
			return anorak_model.DeleteAgentRepoDefault(ctx, doer.ID, repo.ID)
		case row == nil:
			row = &anorak_model.AgentRepoDefault{OwnerID: doer.ID, RepoID: repo.ID}
		}
		row.CodingAgent, row.CodingGone = agentID, ""
		if err := anorak_model.SaveAgentRepoDefault(ctx, row); err != nil {
			return err
		}
		return pruneRepoDefaults(ctx, doer.ID)
	})
}

// RepoDefaultAgent is the doer's coding agent for the repo, 0 when they have none there or it's gone.
func RepoDefaultAgent(ctx context.Context, doerID, repoID int64) (int64, error) {
	row, err := anorak_model.GetAgentRepoDefault(ctx, doerID, repoID)
	if err != nil || row == nil || row.CodingAgent == 0 {
		return 0, err
	}
	p, err := anorak_model.GetAgentProfile(ctx, doerID, row.CodingAgent)
	if err != nil || p == nil {
		return 0, err
	}
	return p.ID, nil
}

// defaultCodingCopy is what a task created without a pick runs as: the doer's coding agent for the repo when the repo's
// host runs it for them (signed in, or its model server answers), else their first Coding agent it runs, as the agent
// chip starts, else
// their first Coding agent, which the create's checks then refuse.
func defaultCodingCopy(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) (agent.Copy, error) {
	coding, _, err := ListedAgents(ctx, doer.ID)
	if err != nil {
		return agent.Copy{}, err
	}
	engines, err := RepoAgentEngines(ctx, repo, doer)
	if err != nil {
		return agent.Copy{}, err
	}
	runnable := func(p *anorak_model.AgentProfile) bool { return RunsOn(engines, profileModel(p)) }
	if id, err := RepoDefaultAgent(ctx, doer.ID, repo.ID); err != nil {
		return agent.Copy{}, err
	} else if id != 0 {
		p, err := anorak_model.GetAgentProfile(ctx, doer.ID, id)
		if err != nil {
			return agent.Copy{}, err
		}
		if p != nil && runnable(p) {
			return copyOf(p), nil
		}
	}
	if i := slices.IndexFunc(coding, runnable); i >= 0 {
		return copyOf(coding[i]), nil
	}
	if len(coding) > 0 {
		return copyOf(coding[0]), nil
	}
	return agent.Copy{}, agentErr(http.StatusUnprocessableEntity, "invalid", "a task needs an agent or an engine, and you have no Coding agents")
}

// defaultReviewerCopies are the reviewers a new task in the repo takes: the doer's own reviewers there that still
// exist, else the first agent.MaxReviewers of their Reviewers.
func defaultReviewerCopies(ctx context.Context, doerID, repoID int64) ([]agent.Copy, error) {
	row, err := anorak_model.GetAgentRepoDefault(ctx, doerID, repoID)
	if err != nil {
		return nil, err
	}
	if row != nil && row.OnlyReviewers {
		var out []agent.Copy
		for _, id := range row.Reviewers[:min(len(row.Reviewers), agent.MaxReviewers)] {
			p, err := anorak_model.GetAgentProfile(ctx, doerID, id)
			if err != nil {
				return nil, err
			}
			if p != nil {
				out = append(out, copyOf(p))
			}
		}
		if len(out) > 0 {
			return out, nil
		}
	}
	return firstReviewerCopies(ctx, doerID)
}

// repoUsesOf is how the person's rows use their agent, in the rows' order.
func repoUsesOf(ctx context.Context, ownerID, id int64) ([]RepoUse, error) {
	rows, err := anorak_model.ListAgentRepoDefaults(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	pulls, err := pullReviewRepos(ctx, ownerID, id)
	if err != nil {
		return nil, err
	}
	var uses []RepoUse
	for _, r := range rows {
		u := RepoUse{RepoID: r.RepoID, Coding: r.CodingAgent == id, Reviewer: r.OnlyReviewers && slices.Contains(r.Reviewers, id), PullReviews: pulls[r.RepoID]}
		if u.Reviewer {
			u.ReviewersLeft = slices.DeleteFunc(slices.Clone(r.Reviewers), func(v int64) bool { return v == id })
		}
		delete(pulls, r.RepoID)
		if u.Coding || u.Reviewer || u.PullReviews {
			uses = append(uses, u)
		}
	}
	for repoID := range pulls {
		uses = append(uses, RepoUse{RepoID: repoID, PullReviews: true})
	}
	return uses, nil
}

// dropFromRepoDefaults takes the deleted agent off the person's rows: a row coding with it falls back to their
// default, a narrowed list drops it, and a list left empty goes back to their Reviewers; each fallback names the agent
// for the card's warning.
func dropFromRepoDefaults(ctx context.Context, ownerID int64, p *anorak_model.AgentProfile) error {
	rows, err := anorak_model.ListAgentRepoDefaults(ctx, ownerID)
	if err != nil {
		return err
	}
	for _, r := range rows {
		changed := false
		if r.CodingAgent == p.ID {
			r.CodingAgent, r.CodingGone, changed = 0, p.Name, true
		}
		if r.OnlyReviewers && slices.Contains(r.Reviewers, p.ID) {
			r.Reviewers, changed = slices.DeleteFunc(r.Reviewers, func(v int64) bool { return v == p.ID }), true
			if len(r.Reviewers) == 0 {
				r.OnlyReviewers, r.Reviewers, r.ReviewersGone = false, nil, p.Name
			}
		}
		if changed {
			if err := anorak_model.SaveAgentRepoDefault(ctx, r); err != nil {
				return err
			}
		}
	}
	return nil
}

// NamedRepoUses are the uses on repos the doer may still start tasks in, with those repos, which the delete dialog
// names.
func NamedRepoUses(ctx context.Context, doer *user_model.User, uses []RepoUse) ([]RepoUse, map[int64]*repo_model.Repository, error) {
	if len(uses) == 0 {
		return nil, nil, nil
	}
	ids := make([]int64, len(uses))
	for i, u := range uses {
		ids[i] = u.RepoID
	}
	repos, err := repo_model.GetRepositoriesMapByIDs(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	out := make([]RepoUse, 0, len(uses))
	for _, u := range uses {
		repo := repos[u.RepoID]
		if repo == nil {
			continue
		}
		if may, err := MayStartTasks(ctx, doer, repo); err != nil {
			return nil, nil, err
		} else if may {
			out = append(out, u)
		}
	}
	slices.SortFunc(out, func(a, b RepoUse) int {
		return cmp.Compare(strings.ToLower(repos[a.RepoID].FullName()), strings.ToLower(repos[b.RepoID].FullName()))
	})
	return out, repos, nil
}

// DefaultEngines are the engines the doer's tasks start on when nothing else is picked, as the agent chip starts
// before its sign-in check: per repo their coding agent's there, else fallback, their first Coding agent's.
func DefaultEngines(ctx context.Context, doerID int64) (perRepo map[int64]string, fallback string, err error) {
	profiles, err := anorak_model.ListAgentProfiles(ctx, doerID)
	if err != nil {
		return nil, "", err
	}
	lists, err := agentListsOf(ctx, doerID, profiles)
	if err != nil {
		return nil, "", err
	}
	defaults, err := anorak_model.ListAgentRepoDefaults(ctx, doerID)
	if err != nil {
		return nil, "", err
	}
	perRepo, fallback = defaultEngines(profiles, lists.Coding, defaults)
	return perRepo, fallback, nil
}

func defaultEngines(profiles []*anorak_model.AgentProfile, coding []int64, defaults []*anorak_model.AgentRepoDefault) (map[int64]string, string) {
	engines := make(map[int64]string, len(profiles))
	for _, p := range profiles {
		engines[p.ID] = p.Engine
	}
	fallback := ""
	if len(coding) > 0 {
		fallback = engines[coding[0]]
	}
	perRepo := make(map[int64]string, len(defaults))
	for _, d := range defaults {
		if e := engines[d.CodingAgent]; e != "" {
			perRepo[d.RepoID] = e
		}
	}
	return perRepo, fallback
}
