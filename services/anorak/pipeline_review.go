// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"reflect"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/anorak/putlive"
	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/organization"
	access_model "gitea.dev/models/perm/access"
	pull_model "gitea.dev/models/pull"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"
	"gitea.dev/services/automerge"
	issue_service "gitea.dev/services/issue"
	pull_service "gitea.dev/services/pull"

	"xorm.io/builder"
)

// maxReviewApprovals is the most approvals "Before changes go live" offers.
const maxReviewApprovals = 2

// ReviewRule is what a pipeline repository's production asks for before changes go live.
type ReviewRule struct {
	Approvals int64 `json:"approvals"`        // 0: no review needed
	Custom    bool  `json:"custom,omitempty"` // a rule set by hand in the store that the setting can't show
}

// managedRule is the protection rule "Before changes go live" keeps on production: n approvals by people who may
// promote, no pushing straight to it, a newer save cancels earlier approvals, and a request for changes holds it.
func managedRule(repo *repo_model.Repository, n int64) *git_model.ProtectedBranch {
	return &git_model.ProtectedBranch{RepoID: repo.ID, RuleName: repo.DefaultBranch, RequiredApprovals: n, DismissStaleApprovals: true, BlockOnRejectedReviews: true}
}

// ruleBookkeeping are a rule's fields that aren't what it asks for.
var ruleBookkeeping = map[string]bool{"ID": true, "RepoID": true, "Repo": true, "RuleName": true, "Priority": true, "RequiredApprovals": true, "CreatedUnix": true, "UpdatedUnix": true}

// isManagedRule reports whether rule is exactly the managed rule on production for some number of approvals.
func isManagedRule(rule *git_model.ProtectedBranch, production string) bool {
	if rule.RuleName != production || rule.RequiredApprovals < 1 || rule.RequiredApprovals > maxReviewApprovals {
		return false
	}
	empty := func(v reflect.Value) bool { return v.IsZero() || v.Kind() == reflect.Slice && v.Len() == 0 }
	want, got := reflect.ValueOf(*managedRule(&repo_model.Repository{}, 1)), reflect.ValueOf(*rule)
	for i := range want.NumField() {
		f := want.Type().Field(i)
		if !f.IsExported() || ruleBookkeeping[f.Name] {
			continue
		}
		w, g := want.Field(i), got.Field(i)
		if empty(w) && empty(g) {
			continue
		}
		if !reflect.DeepEqual(w.Interface(), g.Interface()) {
			return false
		}
	}
	return true
}

// ReadReviewRule reads what repo's production asks for: the managed rule's approvals, or Custom when any other
// protection rule covers production.
func ReadReviewRule(ctx context.Context, repo *repo_model.Repository) (*ReviewRule, error) {
	rules, err := git_model.FindRepoProtectedBranchRules(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	r := &ReviewRule{}
	for _, rule := range rules {
		if !rule.Match(repo.DefaultBranch) {
			continue
		}
		if isManagedRule(rule, repo.DefaultBranch) {
			r.Approvals = rule.RequiredApprovals
		} else {
			r.Custom = true
		}
	}
	if r.Custom {
		r.Approvals = 0
	}
	return r, nil
}

// SetReviewRule sets "Before changes go live" on repo's production: n approvals, 0 for none. It writes or removes the
// rule named after production, a hand-made one of that name included; other rules covering production stay.
func SetReviewRule(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, n int64) error {
	if n < 0 || n > maxReviewApprovals {
		return util.ErrInvalidArgument
	}
	existing, err := git_model.GetProtectedBranchRuleByName(ctx, repo.ID, repo.DefaultBranch)
	if err != nil {
		return err
	}
	if n == 0 {
		if existing == nil {
			return nil
		}
		if err := git_model.DeleteProtectedBranch(ctx, repo, existing.ID); err != nil {
			return err
		}
		audit.RecordAs(ctx, doer, audit_model.RepositoryBranchProtectionRemove, repo, "rule", existing.RuleName)
		return nil
	}
	if existing != nil && existing.RequiredApprovals == n && isManagedRule(existing, repo.DefaultBranch) {
		return nil
	}
	rule := managedRule(repo, n)
	if existing != nil {
		rule.ID, rule.Priority = existing.ID, existing.Priority
	}
	if err := pull_service.CreateOrUpdateProtectedBranch(ctx, repo, rule, git_model.WhitelistOptions{}); err != nil {
		return err
	}
	audit.RecordAs(ctx, doer, util.Iif(existing == nil, audit_model.RepositoryBranchProtectionAdd, audit_model.RepositoryBranchProtectionUpdate), repo, "rule", rule.RuleName)
	return nil
}

// approvalsMissing is how many more approvals production's protection asks of pr, nil for one not opened yet.
func approvalsMissing(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest) (required, missing int64, err error) {
	rule, err := git_model.GetFirstMatchProtectedBranchRule(ctx, repo.ID, repo.DefaultBranch)
	if err != nil || rule == nil || rule.RequiredApprovals == 0 {
		return 0, 0, err
	}
	granted := int64(0)
	if pr != nil {
		granted = issues_model.GetGrantedApprovalsCount(ctx, rule, pr)
	}
	return rule.RequiredApprovals, max(0, rule.RequiredApprovals-granted), nil
}

// ReviewCandidate is a person or team a promote can ask for a review.
type ReviewCandidate struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Team   bool   `json:"team,omitempty"`
	Avatar string `json:"avatar,omitempty"`
}

// reviewCandidates are the people and teams who can review pull requests in repo (a store's follow its code repo) and
// may promote there, the doer left out.
func reviewCandidates(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) ([]*user_model.User, []*organization.Team, error) {
	users, err := pull_service.GetReviewers(ctx, repo, doer.ID, doer.ID)
	if err != nil {
		return nil, nil, err
	}
	var people []*user_model.User
	for _, u := range users {
		p, err := access_model.GetIndividualUserRepoPermission(ctx, repo, u)
		if err != nil {
			return nil, nil, err
		}
		if p.CanPromote() {
			people = append(people, u)
		}
	}
	all, err := pull_service.GetReviewerTeams(ctx, repo)
	if err != nil {
		return nil, nil, err
	}
	var teams []*organization.Team
	for _, t := range all {
		if ok, err := access_model.TeamCanPromote(ctx, t, repo); err != nil {
			return nil, nil, err
		} else if ok {
			teams = append(teams, t)
		}
	}
	return people, teams, nil
}

func candidateList(ctx context.Context, people []*user_model.User, teams []*organization.Team) []ReviewCandidate {
	out := make([]ReviewCandidate, 0, len(people)+len(teams))
	for _, u := range people {
		out = append(out, ReviewCandidate{ID: u.ID, Name: u.Name, Avatar: u.AvatarLinkWithSize(ctx, 28)})
	}
	for _, t := range teams {
		out = append(out, ReviewCandidate{ID: t.ID, Name: t.Name, Team: true})
	}
	return out
}

// pickReviewers resolves the people and teams the doer picked to ask, each a candidate.
func pickReviewers(ctx context.Context, in *PromoteInput) ([]*user_model.User, []*organization.Team, error) {
	if len(in.Reviewers)+len(in.Teams) == 0 {
		return nil, nil, &ProposalFieldError{Field: "ask", Message: "pick someone who can promote to ask"}
	}
	people, teams, err := reviewCandidates(ctx, in.Doer, in.Repo)
	if err != nil {
		return nil, nil, err
	}
	var pickedPeople []*user_model.User
	for _, id := range in.Reviewers {
		i := slices.IndexFunc(people, func(u *user_model.User) bool { return u.ID == id })
		if i < 0 {
			return nil, nil, &ProposalFieldError{Field: "ask", Message: "someone you picked can't promote here"}
		}
		pickedPeople = append(pickedPeople, people[i])
	}
	var pickedTeams []*organization.Team
	for _, id := range in.Teams {
		i := slices.IndexFunc(teams, func(t *organization.Team) bool { return t.ID == id })
		if i < 0 {
			return nil, nil, &ProposalFieldError{Field: "ask", Message: "a team you picked can't promote here"}
		}
		pickedTeams = append(pickedTeams, teams[i])
	}
	return pickedPeople, pickedTeams, nil
}

// requestReviews asks the picked people and teams to review the draft's pull request, as the doer.
func requestReviews(ctx context.Context, in *PromoteInput, pr *issues_model.PullRequest, people []*user_model.User, teams []*organization.Team) error {
	if err := pr.LoadIssue(ctx); err != nil {
		return err
	}
	pr.Issue.Repo = in.Repo
	for _, u := range people {
		if _, err := issue_service.ReviewRequest(ctx, pr.Issue, in.Doer, &in.Perm, u, true); err != nil && !issues_model.IsErrNotValidReviewRequest(err) {
			return err
		}
	}
	for _, t := range teams {
		if _, err := issue_service.TeamReviewRequest(ctx, pr.Issue, in.Doer, t, true); err != nil && !issues_model.IsErrNotValidReviewRequest(err) {
			return err
		}
	}
	return nil
}

// scheduleDraftMerge sets the draft's pull request to merge by itself as the doer once production's rules let it, if
// nothing but those rules stops them merging it.
func scheduleDraftMerge(ctx context.Context, in *PromoteInput, pr *issues_model.PullRequest, style repo_model.MergeStyle, message string) error {
	fresh, err := issues_model.GetPullRequestByID(ctx, pr.ID)
	if err != nil {
		return err
	}
	if err := pull_service.CheckPullMergeable(ctx, in.Doer, &in.Perm, fresh, pull_service.MergeCheckTypeAuto, style, false); err != nil {
		if why, ok := mergeCheckReason(err, in.Doer.Name); ok {
			return &PromoteBlocked{Message: why, Pull: &Promoted{Number: pr.Index, URL: pullLink(in.Repo, pr.Index)}}
		}
		return err
	}
	_, err = automerge.ScheduleAutoMerge(ctx, in.Doer, fresh, style, message, false)
	if pull_model.IsErrAlreadyScheduledToAutoMerge(err) {
		return nil
	}
	return err
}

// TakeBack closes the pull request of a draft of the person's ("" for their own) and stops its merging by itself; the
// draft stays.
func TakeBack(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, branch string) error {
	ref, err := doerDraft(ctx, repo, doer, branch)
	if err != nil {
		return err
	}
	release, err := draftLock(ctx, repo.ID, ref.Branch)
	if err != nil {
		return err
	}
	defer release()
	pr, has, err := DraftPull(ctx, repo, ref.Branch)
	if err != nil {
		return err
	} else if !has {
		return util.ErrNotExist
	}
	return closeWaitingPull(ctx, doer, repo, pr)
}

// closeWaitingPull stops a pull request into production merging by itself and closes it.
func closeWaitingPull(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, pr *issues_model.PullRequest) error {
	if err := automerge.RemoveScheduledAutoMerge(ctx, doer, pr); err != nil {
		return err
	}
	pr.Issue.Repo = repo
	return issue_service.CloseIssue(ctx, pr.Issue, doer, "")
}

// DraftReview is where a draft's open pull request stands while it waits to go live.
type DraftReview struct {
	State string   `json:"state"`           // waiting, changes, blocked or approved
	Names []string `json:"names"`           // waiting: the people and teams still asked; changes: who asked for changes
	Why   string   `json:"why,omitempty"`   // blocked: what stops it, in Gitea's words
	Auto  bool     `json:"auto,omitempty"`  // it merges by itself once it may
	Asker string   `json:"asker,omitempty"` // who opened it, for promoters looking at someone's ask
}

// ReadDraftReview reads where the draft's pull request stands: nil when nothing holds it and it doesn't merge by itself.
func ReadDraftReview(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest) (*DraftReview, error) {
	if err := pr.LoadIssue(ctx); err != nil {
		return nil, err
	}
	auto, scheduled, err := pull_model.GetScheduledMergeByPullID(ctx, pr.ID)
	if err != nil {
		return nil, err
	}
	r := &DraftReview{Names: []string{}, Auto: auto}
	reviews, _, err := issues_model.GetReviewsByIssueID(ctx, pr.Issue.ID)
	if err != nil {
		return nil, err
	}
	if err := reviews.LoadReviewers(ctx); err != nil {
		return nil, err
	}
	for _, rv := range reviews {
		if rv.Type == issues_model.ReviewTypeReject && !rv.Dismissed && rv.Reviewer != nil {
			r.Names = append(r.Names, rv.Reviewer.Name)
		}
	}
	if len(r.Names) > 0 {
		r.State = "changes"
		return r, nil
	}
	_, missing, err := approvalsMissing(ctx, repo, pr)
	if err != nil {
		return nil, err
	}
	if missing > 0 {
		r.State, r.Names = "waiting", requestedNames(ctx, reviews)
		return r, nil
	}
	if !auto {
		r.Names = requestedNames(ctx, reviews) // an ask to promote waits for those it asked
		if len(r.Names) == 0 {
			return nil, nil //nolint:nilnil // nothing holds it: the bar offers Promote
		}
		r.State = "waiting"
		return r, nil
	}
	r.State = "approved"
	doer, err := user_model.GetUserByID(ctx, scheduled.DoerID)
	if err != nil {
		return nil, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return nil, err
	}
	if err := pull_service.CheckPullMergeable(ctx, doer, &perm, pr, pull_service.MergeCheckTypeGeneral, scheduled.MergeStyle, false); err != nil {
		if why, ok := mergeCheckReason(err, doer.Name); ok && !errors.Is(err, pull_service.ErrIsChecking) {
			r.State, r.Why = "blocked", why
		}
	}
	return r, nil
}

// requestedNames are the people and teams a pull request's reviews still wait for.
func requestedNames(ctx context.Context, reviews issues_model.ReviewList) []string {
	names := []string{}
	for _, rv := range reviews {
		if rv.Type != issues_model.ReviewTypeRequest {
			continue
		}
		if rv.ReviewerTeamID != 0 {
			if t, err := organization.GetTeamByID(ctx, rv.ReviewerTeamID); err == nil {
				names = append(names, t.Name)
			}
		} else if rv.Reviewer != nil {
			names = append(names, rv.Reviewer.Name)
		}
	}
	return names
}

// PromoteReview is what the Promote dialog says when production asks for approvals first.
type PromoteReview struct {
	Approvals  int64             `json:"approvals"` // production asks for this many
	Candidates []ReviewCandidate `json:"candidates"`
}

// promoteReviewOf is the dialog's review part for a draft of the doer's: who can be asked, when production asks for
// approvals first or the doer may not promote (ask); nil when it can go live now.
func promoteReviewOf(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, branch string, ask bool) (*PromoteReview, error) {
	pr, has, err := DraftPull(ctx, repo, branch)
	if err != nil {
		return nil, err
	}
	return reviewOf(ctx, doer, repo, util.Iif(has, pr, nil), ask)
}

// reviewOf is the review part of a dialog whose changes go into production through pr (nil before it's opened).
func reviewOf(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, pr *issues_model.PullRequest, ask bool) (*PromoteReview, error) {
	required, missing, err := approvalsMissing(ctx, repo, pr)
	if err != nil || missing == 0 && !ask {
		return nil, err
	}
	people, teams, err := reviewCandidates(ctx, doer, repo)
	if err != nil {
		return nil, err
	}
	return &PromoteReview{Approvals: required, Candidates: candidateList(ctx, people, teams)}, nil
}

// maxAsksListed bounds the asks to promote a Pipelines page lists.
const maxAsksListed = 5

// DraftAsk is another person's draft, their agent task's, or their Restore, waiting for someone who can promote.
type DraftAsk struct {
	Owner   *user_model.User
	Branch  string                  // the draft's
	Task    *anorak_model.AgentTask // a task's draft
	Changes int
	Restore string // a Restore's note, with Pull its pull request
	Pull    int64
}

// ListAsks lists the open pull requests from other people's drafts, their agent tasks' and their Restores into repo's
// production, newest first.
func ListAsks(ctx context.Context, repo *repo_model.Repository, doerID int64) ([]DraftAsk, error) {
	var prs []*issues_model.PullRequest
	if err := db.GetEngine(ctx).Join("INNER", "issue", "issue.id = pull_request.issue_id").
		Where("pull_request.base_repo_id = ? AND pull_request.head_repo_id = ? AND pull_request.base_branch = ?", repo.ID, repo.ID, repo.DefaultBranch).
		And("pull_request.has_merged = ? AND issue.is_closed = ? AND issue.poster_id <> ?", false, false, doerID).
		And(builder.Like{"pull_request.head_branch", "drafts/%"}.Or(builder.Like{"pull_request.head_branch", "restores/%"}).
			Or(builder.In("pull_request.head_branch", builder.Select("branch").From("anorak_agent_ci_branch").Where(builder.Eq{"ci_repo_id": repo.ID})))).
		Desc("pull_request.id").Limit(maxAsksListed).Find(&prs); err != nil {
		return nil, err
	}
	asks := make([]DraftAsk, 0, len(prs))
	for _, pr := range prs {
		restore := putlive.RestoreOwnerID(pr.HeadBranch)
		ref, ok, err := ResolveDraft(ctx, repo, pr.HeadBranch)
		if err != nil {
			return nil, err
		}
		if !ok && restore == 0 || ok && ref.OwnerID == doerID {
			continue
		}
		u, err := user_model.GetUserByID(ctx, max(ref.OwnerID, restore))
		if user_model.IsErrUserNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		if restore != 0 {
			if err := pr.LoadIssue(ctx); err != nil {
				return nil, err
			}
			asks = append(asks, DraftAsk{Owner: u, Restore: pr.Issue.Title, Pull: pr.Index})
			continue
		}
		d, err := ReadDraft(ctx, repo, ref.Branch)
		if err != nil {
			return nil, err
		}
		if d.Exists() {
			asks = append(asks, DraftAsk{Owner: u, Branch: ref.Branch, Task: ref.Task, Changes: d.Count()})
		}
	}
	return asks, nil
}
