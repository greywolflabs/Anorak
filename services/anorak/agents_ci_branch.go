// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
)

// ciBranchName is a task's branch name in a CI repo, under its repo's name, so two repos' tasks never meet there.
func ciBranchName(repo *repo_model.Repository, taskBranch string) string {
	return repo.Name + "/" + taskBranch
}

// leaseCIRepo is the pipeline repository a CI branch call names by full name among those the repository links or uses a
// pipeline of, or with no name the one linked pipeline repository the driver can change; the driver must be able to
// write to it.
func leaseCIRepo(ctx context.Context, d *pipelineDriver, name string) (*repo_model.Repository, error) {
	if name == "" {
		return defaultCIRepo(ctx, d)
	}
	repos, err := anorak_model.ListReachableCIRepos(ctx, d.repo.ID)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(repos, func(r *repo_model.Repository) bool { return strings.EqualFold(r.FullName(), name) })
	if i < 0 {
		return nil, agentErr(http.StatusForbidden, "refused", "%s is not a pipeline repository this repository links to or uses a pipeline of", name)
	}
	if can, err := canWriteCode(ctx, repos[i], d.driver); err != nil || !can {
		return nil, cmp.Or[error](err, agentErr(http.StatusForbidden, "refused", "%s can't push to %s", d.driver.Name, repos[i].FullName()))
	}
	return repos[i], nil
}

// defaultCIRepo is the one linked pipeline repository the driver can change. It picks and names only the linked
// repositories the turn's lease already names (readable by the driver and the turn's account), since whoever reads
// the task reads them.
func defaultCIRepo(ctx context.Context, d *pipelineDriver) (*repo_model.Repository, error) {
	links, err := anorak_model.ListCILinks(ctx, d.repo.ID)
	if err != nil {
		return nil, err
	}
	var writable []*repo_model.Repository
	var names []string
	for _, r := range links {
		shown, err := nameableCIRepo(ctx, d, r)
		if err != nil {
			return nil, err
		}
		if !shown {
			continue
		}
		names = append(names, r.FullName())
		if can, err := canWriteCode(ctx, r, d.driver); err != nil {
			return nil, err
		} else if can {
			writable = append(writable, r)
		}
	}
	listed := func() string {
		if len(names) == 0 {
			return ""
		}
		return " (" + strings.Join(names, ", ") + ")"
	}
	switch {
	case len(writable) == 1:
		return writable[0], nil
	case len(writable) > 1:
		return nil, agentErr(http.StatusConflict, "choose", "this repository links several pipeline repositories %s can change%s: name one with repo", d.driver.Name, listed())
	case len(links) > 0:
		return nil, agentErr(http.StatusForbidden, "refused", "%s can't change the pipeline repositories this repository links%s: ask the person for write access there, or to link one they can change", d.driver.Name, listed())
	}
	return nil, agentErr(http.StatusConflict, "no_pipeline_repo", "this repository links no pipeline repository: ask the person to make one (a new repository of type Pipeline) and link it in Settings › Pipelines, or offer to link one they have with link_pipeline_repo")
}

// nameableCIRepo reports whether ci's name may go into the task: the driver reads it, and so does the turn's account,
// whose readable links the lease names.
func nameableCIRepo(ctx context.Context, d *pipelineDriver, ci *repo_model.Repository) (bool, error) {
	users := []*user_model.User{d.driver}
	if d.lease != nil && d.lease.turn.Identity.CredentialOwnerID != d.driver.ID {
		_, account, err := user_model.GetPossibleUserByID(ctx, d.lease.turn.Identity.CredentialOwnerID)
		if err != nil {
			return false, err
		}
		users = append(users, account)
	}
	for _, u := range users {
		perm, err := access_model.GetDoerRepoPermission(ctx, ci, u)
		if err != nil || !perm.CanRead(unit_model.TypeCode) {
			return false, err
		}
	}
	return true, nil
}

func canWriteCode(ctx context.Context, repo *repo_model.Repository, doer *user_model.User) (bool, error) {
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	return err == nil && perm.CanWrite(unit_model.TypeCode), err
}

// AgentLeaseStartCIBranch makes the task's branch in a linked CI repo from its default branch, or answers the one it
// made before. Anorak makes the ref, as the driver through the hooks like a task's own branch, since an agent push
// never creates one.
func AgentLeaseStartCIBranch(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, repoName string) (*agent.CIBranch, error) {
	d, err := leaseChangeDriver(ctx, runner, attemptID, gen)
	if err == nil {
		err = checkLeaseTool(ctx, d.lease, attemptID, "start_pipeline_change")
	}
	if err != nil {
		return nil, err
	}
	if d.branch == "" {
		return nil, agentErr(http.StatusConflict, "no_branch", "the task has no branch yet")
	}
	ci, err := leaseCIRepo(ctx, d, repoName)
	if err != nil {
		return nil, err
	}
	name := ciBranchName(d.repo, d.branch)
	if name == ci.DefaultBranch {
		return nil, agentErr(http.StatusConflict, "collision", "%s is %s's default branch", name, ci.FullName())
	}
	var b *anorak_model.AgentCIBranch
	err = globallock.LockAndDo(ctx, fmt.Sprintf("anorak_ci_branch_%d_%s", ci.ID, name), func(ctx context.Context) error {
		b, err = startCIBranch(ctx, d.taskID, d.repo, d.driver, ci, name)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &agent.CIBranch{Repo: ci.FullName(), Branch: b.Branch, CloneURL: repo_model.ComposeHTTPSCloneURL(ctx, ci.OwnerName, ci.Name), BaseBranch: ci.DefaultBranch, BaseSHA: b.BaseSHA}, nil
}

var errCIBranchCollision = agentErr(http.StatusConflict, "collision", "a branch of that name is someone else's in the pipeline repository")

// startCIBranch reserves the row first and makes the ref after, so a crash in between leaves a row a retry recovers
// from: it takes a ref only at the reserved commit and pushed by the driver, as the agent acts as the driver anyway.
func startCIBranch(ctx context.Context, taskID int64, code *repo_model.Repository, driver *user_model.User, ci *repo_model.Repository, name string) (*anorak_model.AgentCIBranch, error) {
	release, err := globallock.Lock(ctx, taskCIBranchesLockKey(taskID))
	if err != nil {
		return nil, err
	}
	defer release()
	if _, has, err := anorak_model.GetAgentTaskByID(ctx, taskID); err != nil || !has { // deleted since the lease check
		return nil, cmp.Or[error](err, agentErr(http.StatusNotFound, "not_found", "the task is gone"))
	}
	b, has, err := anorak_model.GetAgentCIBranch(ctx, taskID, ci.ID)
	if err != nil {
		return nil, err
	}
	switch {
	case has && b.State == anorak_model.CIBranchReady:
		if head, err := taskBranchHead(ctx, ci, name); err != nil || head != "" {
			return b, err
		}
		// promoted or discarded: it starts again from production
		base, err := taskBranchHead(ctx, ci, ci.DefaultBranch)
		if err != nil || base == "" {
			return nil, cmp.Or[error](err, agentErr(http.StatusConflict, "no_base", "%s has no default branch yet", ci.FullName()))
		}
		if err := anorak_model.ResetAgentCIBranch(ctx, b.ID, base, driver.ID); err != nil {
			return nil, err
		}
		b.BaseSHA, b.MakerID, b.State = base, driver.ID, anorak_model.CIBranchReserved
	case has && b.State == anorak_model.CIBranchCollision:
		return nil, errCIBranchCollision
	case !has:
		head, err := taskBranchHead(ctx, ci, name)
		if err != nil {
			return nil, err
		}
		if head != "" {
			return nil, errCIBranchCollision // there before this task asked: never ours
		}
		base, err := taskBranchHead(ctx, ci, ci.DefaultBranch)
		if err != nil || base == "" {
			return nil, cmp.Or[error](err, agentErr(http.StatusConflict, "no_base", "%s has no default branch yet", ci.FullName()))
		}
		b = &anorak_model.AgentCIBranch{TaskID: taskID, RepoID: code.ID, CIRepoID: ci.ID, Branch: name, BaseSHA: base, MakerID: driver.ID}
		if err := anorak_model.InsertAgentCIBranch(ctx, b); err != nil {
			return nil, err
		}
	}
	for range 2 { // a push refused because the ref appeared meanwhile is looked at once more
		head, err := taskBranchHead(ctx, ci, name)
		if err != nil {
			return nil, err
		}
		if head == "" {
			if b.MakerID != driver.ID { // the task changed hands since the reservation
				if err := anorak_model.SetAgentCIBranchMaker(ctx, b.ID, driver.ID); err != nil {
					return nil, err
				}
				b.MakerID = driver.ID
			}
			err = git.PushManaged(ctx, ci, ci, git.PushOptions{
				Branch:         b.BaseSHA + ":" + git.BranchPrefix + name,
				ForceWithLease: git.BranchPrefix + name + ":", // only if the branch is still absent
				Env:            repo_module.PushingEnvironment(driver, ci),
			})
			if git.IsErrPushRejected(err) || git.IsErrPushOutOfDate(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			return b, anorak_model.SetAgentCIBranchState(ctx, b.ID, anorak_model.CIBranchReady)
		}
		branch, err := git_model.GetBranchExisting(ctx, ci.ID, name)
		if err != nil && !git_model.IsErrBranchNotExist(err) {
			return nil, err
		}
		if head == b.BaseSHA && err == nil && branch.PusherID == b.MakerID {
			return b, anorak_model.SetAgentCIBranchState(ctx, b.ID, anorak_model.CIBranchReady)
		}
		break
	}
	if err := anorak_model.SetAgentCIBranchState(ctx, b.ID, anorak_model.CIBranchCollision); err != nil {
		return nil, err
	}
	return nil, errCIBranchCollision
}

// leaseCIBranch is the task's ready branch in the CI repo a propose call names, or with none named its only one, else
// the default one's, still reachable and still writable by the driver.
func leaseCIBranch(ctx context.Context, d *pipelineDriver, repoName string) (*anorak_model.AgentCIBranch, *repo_model.Repository, error) {
	if repoName == "" {
		branches, err := anorak_model.ListAgentCIBranches(ctx, d.taskID)
		if err != nil {
			return nil, nil, err
		}
		ready := slices.DeleteFunc(branches, func(b *anorak_model.AgentCIBranch) bool {
			return b.State != anorak_model.CIBranchReady || isFleetRow(ctx, b)
		})
		if len(ready) == 1 {
			ci, err := repo_model.GetRepositoryByID(ctx, ready[0].CIRepoID)
			if err != nil {
				return nil, nil, err
			}
			repoName = ci.FullName()
		}
	}
	ci, err := leaseCIRepo(ctx, d, repoName)
	if err != nil {
		return nil, nil, err
	}
	b, has, err := anorak_model.GetAgentCIBranch(ctx, d.taskID, ci.ID)
	if err != nil {
		return nil, nil, err
	}
	if !has || b.State != anorak_model.CIBranchReady {
		return nil, nil, agentErr(http.StatusConflict, "no_branch", "the task has no branch in %s: call start_pipeline_change first", ci.FullName())
	}
	return b, ci, nil
}

// AgentLeaseProposeCIChange checks (check) or makes ready to promote the task's draft, its branch in a pipeline
// repository: Promote's checks run as the driver, then the chat gets the draft's card. Nothing is opened or merged.
// at, when given, is the commit the card showed the branch at: a branch that moved since is refused.
func AgentLeaseProposeCIChange(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, repoName, title, at string, check bool) (*agent.CIChangeCheck, *agent.CIDraft, error) {
	d, err := leaseChangeDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, nil, err
	}
	b, ci, err := leaseCIBranch(ctx, d, repoName)
	if err != nil {
		return nil, nil, err
	}
	c, err := ciChangeCheck(ctx, ci, b.Branch, ci.DefaultBranch, git.BranchPrefix+b.Branch)
	if err != nil {
		return nil, nil, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, ci, d.driver)
	if err != nil {
		return nil, nil, err
	}
	pc, err := CheckPromote(ctx, d.driver, perm, ci, b.Branch)
	if err != nil {
		return nil, nil, draftAgentErr(err, ci, b.Branch)
	}
	if check {
		return c, nil, nil
	}
	if at != "" && (at != c.At || at != pc.Head) {
		return nil, nil, agentErr(http.StatusConflict, "conflict", "%s moved since the card showed it: ask again", b.Branch)
	}
	if err := checkLeaseTool(ctx, d.lease, attemptID, "propose_pipeline_change"); err != nil {
		return nil, nil, err
	}
	data, err := json.Marshal(agent.PipelineDraftReady{Repo: ci.FullName(), Branch: b.Branch, Head: pc.Head, Files: c.Files, Note: strings.TrimSpace(title)})
	if err != nil {
		return nil, nil, err
	}
	if _, err := appendAgentTask(ctx, d.repo, d.task, func(t *anorak_model.AgentTask) (*writePlan, error) {
		if t == nil {
			return &writePlan{done: true}, nil
		}
		return &writePlan{events: []agent.Envelope{{Kind: agent.KindPipelineDraft, Actor: agent.Actor{Type: agent.ActorSystem}, Data: data}}}, nil
	}); err != nil {
		return nil, nil, err
	}
	next := "The person sees the change's card in the chat and applies it there with Apply; apply it yourself with merge_pipeline_change only when they ask you to."
	if pc.Ask {
		next = d.driver.Name + " can't apply changes in " + ci.FullName() + ": Apply on the change's card asks someone who can for a review, so don't call merge_pipeline_change."
	}
	if n, err := anorak_model.ListCILinkUsers(ctx, ci.ID); err == nil && len(n) > 1 {
		next += fmt.Sprintf(" Once applied it is live in each of the %d repositories linked to %s.", len(n), ci.FullName())
	}
	return c, &agent.CIDraft{Repo: ci.FullName(), Branch: b.Branch, Head: pc.Head, Files: c.Files, URL: absoluteLink(draftPageLink(ci, b.Branch)), State: "ready", Next: next}, nil
}

// draftAgentErr is what an agent tool says when Promote's checks refuse the task's draft at branch in ci.
func draftAgentErr(err error, ci *repo_model.Repository, branch string) error {
	var invalid *ProposalInvalid
	var field *ProposalFieldError
	var refused *ProposalRefused
	var stale *ProposalStale
	var blocked *PromoteBlocked
	switch {
	case errors.Is(err, util.ErrNotExist):
		return agentErr(http.StatusConflict, "nothing_ahead", "%s has nothing %s's %s hasn't: push your commits first", branch, ci.FullName(), ci.DefaultBranch)
	case errors.As(err, new(*DraftBehind)):
		return agentErr(http.StatusConflict, "behind", "%s's %s changed since %s started: merge it into your branch, push, and call again", ci.FullName(), ci.DefaultBranch, branch)
	case errors.As(err, &invalid):
		lines := make([]string, 0, len(invalid.Findings))
		for _, f := range invalid.Findings {
			lines = append(lines, strings.TrimPrefix(f.File+" "+f.Field+": "+f.Message, " "))
		}
		return agentErr(http.StatusUnprocessableEntity, "invalid", "the draft can't go live as it is; fix and push: %s", strings.Join(lines, "; "))
	case errors.As(err, &field):
		return agentErr(http.StatusUnprocessableEntity, "invalid", "the draft can't go live as it is: %s", field.Message)
	case errors.As(err, &refused):
		return agentErr(http.StatusForbidden, "refused", "%s", refused.Message)
	case errors.As(err, &stale):
		return agentErr(http.StatusConflict, "moved", "%s got new commits after its card: nothing was promoted, ask again", branch)
	case errors.As(err, &blocked):
		return agentErr(http.StatusConflict, "unmergeable", "it can't go live now: %s", blocked.Message)
	case errors.Is(err, util.ErrPermissionDenied):
		return agentErr(http.StatusForbidden, "refused", "the driver can't promote in %s", ci.FullName())
	}
	return err
}

// AgentLeaseMergeCIChange checks (check) or promotes, as the driver, the task's draft in a pipeline repository, at the
// head its card showed, as Promote does on the Pipelines tab. It refuses, saying so, when the driver can't promote
// there or production asks for a review first: the person promotes from the draft's card then.
func AgentLeaseMergeCIChange(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, repoName string, card agent.CIMergeCard, check bool) (*agent.CIMergeCheck, *agent.CIPull, error) {
	d, err := leaseChangeDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, nil, err
	}
	b, ci, err := leaseCIBranch(ctx, d, repoName)
	if err != nil {
		return nil, nil, err
	}
	if merged, err := promotedPull(ctx, ci, b); err != nil || merged != nil {
		if merged != nil && check {
			return nil, nil, agentErr(http.StatusConflict, "merged", "the task's change in %s was applied already (%s#%d): go on", ci.FullName(), ci.FullName(), merged.Number)
		}
		return nil, merged, err // a repeat changes nothing
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, ci, d.driver)
	if err != nil {
		return nil, nil, err
	}
	pc, err := CheckPromote(ctx, d.driver, perm, ci, b.Branch)
	if err != nil {
		return nil, nil, draftAgentErr(err, ci, b.Branch)
	}
	switch {
	case pc.Ask:
		return nil, nil, agentErr(http.StatusForbidden, "refused", "%s can't apply changes in %s: Apply on the change's card in the chat asks someone who can for a review", d.driver.Name, ci.FullName())
	case pc.Review != nil && pc.Review.Approvals > 0:
		return nil, nil, agentErr(http.StatusConflict, "review", "%s asks for %d approval(s) before changes go live: the person applies it with Apply on the change's card in the chat, which asks for the review", ci.FullName(), pc.Review.Approvals)
	}
	if check {
		c, err := ciChangeCheck(ctx, ci, b.Branch, ci.DefaultBranch, pc.Head) // the commit the card pins
		if err != nil {
			return nil, nil, err
		}
		return &agent.CIMergeCheck{CIChangeCheck: *c, URL: absoluteLink(draftPageLink(ci, b.Branch)), Head: pc.Head}, nil, nil
	}
	if err := checkLeaseTool(ctx, d.lease, attemptID, "merge_pipeline_change"); err != nil {
		return nil, nil, err
	}
	if card.Head == "" || card.Head != pc.Head {
		return nil, nil, agentErr(http.StatusConflict, "moved", "%s got new commits after its card: nothing was promoted, ask again", b.Branch)
	}
	out, err := PromoteDraft(ctx, &PromoteInput{Doer: d.driver, Perm: perm, Repo: ci, Head: card.Head, Branch: b.Branch})
	if err != nil {
		return nil, nil, draftAgentErr(err, ci, b.Branch)
	}
	answer := &agent.CIPull{Repo: ci.FullName(), Number: out.Number, URL: out.URL, State: "merged", Next: promotedNext(ctx, d.repo, ci)}
	if out.Waiting {
		answer.State, answer.Next = "waiting", "it goes live by itself once the repository's rules let it: "+util.IfZero(out.Why, "its checks")
	} else if v, err := ProductionVersion(ctx, ci); err == nil && v != nil {
		answer.Version = v.Number
	}
	return nil, answer, nil
}

// promotedNext says what follows an apply: a linked pipeline repository's files say what starts them, a pipeline
// repository the code repository only uses a pipeline of runs a file once a use of it is made.
func promotedNext(ctx context.Context, code, ci *repo_model.Repository) string {
	if linked, err := anorak_model.IsCILinked(ctx, code.ID, ci.ID); err == nil && linked {
		return "It is live: each pipeline's on: block is what starts it in every repository linked to " + ci.FullName() + ", this one included, so don't call create_pipeline. Your next pipeline change starts again with start_pipeline_change."
	}
	return "It is live in " + ci.FullName() + ", which this repository doesn't link: add or change this repository's use of it with create_pipeline. Your next pipeline change starts again with start_pipeline_change."
}

// absoluteLink is a page's link, as Link() gives it, as a full address for agents.
func absoluteLink(link string) string {
	return setting.AppURL + strings.TrimPrefix(link, setting.AppSubURL+"/")
}

// promotedPull is the task draft's pull request once it was promoted and its branch removed, nil otherwise.
func promotedPull(ctx context.Context, ci *repo_model.Repository, b *anorak_model.AgentCIBranch) (*agent.CIPull, error) {
	if b.PullID == 0 {
		return nil, nil //nolint:nilnil // not promoted
	}
	if head, err := taskBranchHead(ctx, ci, b.Branch); err != nil || head != "" {
		return nil, err
	}
	pr, err := issues_model.GetPullRequestByID(ctx, b.PullID)
	if err != nil || !pr.HasMerged {
		return nil, err
	}
	return &agent.CIPull{Repo: ci.FullName(), Number: pr.Index, URL: ci.HTMLURL() + "/pulls/" + strconv.FormatInt(pr.Index, 10), State: "merged"}, nil
}

// buttonMergeStyle is the style the Merge button offers first: the default one when allowed, else the first allowed.
func buttonMergeStyle(cfg *repo_model.PullRequestsConfig) repo_model.MergeStyle {
	if cfg.DefaultMergeStyle != repo_model.MergeStyleManuallyMerged && cfg.IsMergeStyleAllowed(cfg.DefaultMergeStyle) {
		return cfg.DefaultMergeStyle
	}
	for _, style := range []repo_model.MergeStyle{repo_model.MergeStyleMerge, repo_model.MergeStyleRebase, repo_model.MergeStyleRebaseMerge, repo_model.MergeStyleSquash, repo_model.MergeStyleFastForwardOnly} {
		if cfg.IsMergeStyleAllowed(style) {
			return style
		}
	}
	return ""
}

// ciChangeCheck is what a CI branch has, at head (its ref, or a commit read once), that base hasn't: its commits and
// changed files.
func ciChangeCheck(ctx context.Context, ci *repo_model.Repository, branch, base, head string) (*agent.CIChangeCheck, error) {
	at, _, err := gitcmd.NewCommand("rev-parse").AddDynamicArguments(head + "^{commit}").WithRepo(ci).RunStdString(ctx)
	if err != nil {
		return nil, err
	}
	at = strings.TrimSpace(at) // one read of the branch, so the count, the files and at agree
	count, _, err := gitcmd.NewCommand("rev-list", "--count").AddDynamicArguments(git.BranchPrefix + base + ".." + at).WithRepo(ci).RunStdString(ctx)
	if err != nil {
		return nil, err
	}
	commits, _ := strconv.Atoi(strings.TrimSpace(count))
	if commits == 0 {
		return nil, agentErr(http.StatusConflict, "nothing_ahead", "%s has nothing %s's %s hasn't: push your commits first", branch, ci.FullName(), base)
	}
	out, _, err := gitcmd.NewCommand("diff", "--name-only", "-z").AddDynamicArguments(git.BranchPrefix + base + "..." + at).WithRepo(ci).RunStdString(ctx)
	if err != nil {
		return nil, err
	}
	files := strings.FieldsFunc(out, func(r rune) bool { return r == 0 }) // -z: names as they are, spaces and all
	return &agent.CIChangeCheck{Repo: ci.FullName(), Branch: branch, BaseBranch: base, Commits: commits, Files: files[:min(len(files), agent.MaxCIChangeFiles)], At: at}, nil
}

// taskCIBranchesLockKey is held while a task's CI branch rows are made and while a deleted task's are taken away, so a
// call that passed its lease check before the delete makes no row after it.
func taskCIBranchesLockKey(taskID int64) string {
	return fmt.Sprintf("anorak_ci_branches_task_%d", taskID)
}

// takeTaskCIBranches deletes a deleted task's CI branch rows, answering them.
func takeTaskCIBranches(ctx context.Context, taskID int64) ([]*anorak_model.AgentCIBranch, error) {
	release, err := globallock.Lock(ctx, taskCIBranchesLockKey(taskID))
	if err != nil {
		return nil, err
	}
	defer release()
	branches, err := anorak_model.ListAgentCIBranches(ctx, taskID)
	if err != nil {
		return nil, err
	}
	return branches, anorak_model.DeleteAgentCIBranches(ctx, taskID)
}

// deleteTaskCIBranches deletes a deleted task's rows and, with withBranch, its branches in CI repos, as its own branch is.
func deleteTaskCIBranches(ctx context.Context, doer *user_model.User, task *anorak_model.AgentTask, withBranch bool) {
	branches, err := takeTaskCIBranches(ctx, task.ID)
	if err != nil {
		log.Error("delete the CI branch rows of task %d: %v", task.ID, err) // the branches of the rows read still go
	}
	for _, b := range branches {
		if !withBranch || b.State == anorak_model.CIBranchCollision {
			continue
		}
		ci, err := repo_model.GetRepositoryByID(ctx, b.CIRepoID)
		if err != nil {
			continue // the CI repo is gone, and its branch with it
		}
		perm, err := access_model.GetDoerRepoPermission(ctx, ci, doer)
		if err != nil || !perm.CanWrite(unit_model.TypeCode) {
			continue
		}
		if b.State == anorak_model.CIBranchReserved && !reservedCIBranchMade(ctx, ci, b) {
			continue
		}
		deleteTaskBranch(ctx, doer, ci, b.Branch) // which keeps one an open pull request uses
	}
}

// reservedCIBranchMade reports whether a reserved row's branch is the one its push made before the row could be
// marked ready, by the same test startCIBranch recovers it with.
func reservedCIBranchMade(ctx context.Context, ci *repo_model.Repository, b *anorak_model.AgentCIBranch) bool {
	head, err := taskBranchHead(ctx, ci, b.Branch)
	if err != nil || head != b.BaseSHA {
		return false
	}
	branch, err := git_model.GetBranchExisting(ctx, ci.ID, b.Branch)
	return err == nil && branch.PusherID == b.MakerID
}

// noteCIPullMerged writes ci_pull.merged into the journal of each task whose CI branch's pull request pr is, once.
func noteCIPullMerged(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest) {
	rows, err := anorak_model.ListAgentCIBranchesOfPull(ctx, pr.ID)
	if err != nil {
		log.Error("CI branches of pull request %d: %v", pr.ID, err)
		return
	}
	var actorID int64 // the poster's, without a merger
	if doer != nil {
		actorID = doer.ID
	}
	for _, b := range rows {
		noteCIPullMergedOf(ctx, b, pr, actorID)
	}
}

// noteCIPullMergedOf writes ci_pull.merged for one row, as actorID, unless the row says it's written. The row is marked
// only once the event is, so a write that failed is written by the next call, which the task's git answer makes for a
// merged pull request still unmarked; one that landed before the process stopped is found in the journal instead.
func noteCIPullMergedOf(ctx context.Context, b *anorak_model.AgentCIBranch, pr *issues_model.PullRequest, actorID int64) {
	if b.MergeNoted || b.PullID != pr.ID {
		return
	}
	if err := noteCIPullMergedLocked(ctx, b.ID, pr, actorID); err != nil {
		log.Error("note the merge of pull request %d in task %d: %v", pr.ID, b.TaskID, err)
	}
}

func noteCIPullMergedLocked(ctx context.Context, rowID int64, pr *issues_model.PullRequest, actorID int64) error {
	release, err := globallock.Lock(ctx, fmt.Sprintf("anorak-ci-merge-note:%d", rowID)) // one writer per row, so it's written once
	if err != nil {
		return err
	}
	defer release()
	b, has, err := db.GetByID[anorak_model.AgentCIBranch](ctx, rowID)
	if err != nil || !has || b.MergeNoted || b.PullID != pr.ID {
		return err
	}
	task, has, err := db.GetByID[anorak_model.AgentTask](ctx, b.TaskID)
	if err != nil || !has {
		return err
	}
	repo, err := repo_model.GetRepositoryByID(ctx, task.RepoID)
	if err != nil {
		return err
	}
	if err := pr.LoadIssue(ctx); err != nil {
		return err
	}
	if err := pr.Issue.LoadRepo(ctx); err != nil {
		return err
	}
	data, err := json.Marshal(agent.CIPullMerged{Repo: pr.Issue.Repo.FullName(), Index: pr.Index, URL: pr.Issue.HTMLURL(ctx), Fleet: isFleetRow(ctx, b)})
	if err != nil {
		return err
	}
	if actorID == 0 {
		actorID = pr.Issue.PosterID
	}
	if b.MergeNoteAfter > 0 { // a write began before and may have landed
		written, err := journalHasCIPullMerged(ctx, repo, task.Index, b.MergeNoteAfter, pr)
		if err != nil {
			return err
		}
		if written {
			_, err = anorak_model.NoteAgentCIBranchMerged(ctx, b.ID, pr.ID)
			return err
		}
	}
	if err := anorak_model.StartAgentCIBranchMergeNote(ctx, b.ID, pr.ID, max(task.HeadSeq, 1)); err != nil {
		return err
	}
	if _, err = appendAgentTask(ctx, repo, task.Index, func(t *anorak_model.AgentTask) (*writePlan, error) {
		if t == nil || t.ID != b.TaskID {
			return &writePlan{done: true}, nil
		}
		return &writePlan{events: []agent.Envelope{{Kind: agent.KindCIPullMerged, Actor: agent.Actor{Type: agent.ActorUser, UserID: actorID}, Data: data}}}, nil
	}); err != nil {
		return err
	}
	_, err = anorak_model.NoteAgentCIBranchMerged(ctx, b.ID, pr.ID)
	return err
}

// journalHasCIPullMerged reports whether the task's journal holds the ci_pull.merged of pr after seq after.
func journalHasCIPullMerged(ctx context.Context, repo *repo_model.Repository, index, after int64, pr *issues_model.PullRequest) (bool, error) {
	for {
		events, next, err := ListAgentEvents(ctx, repo, index, after, 0)
		if err != nil {
			return false, err
		}
		for _, e := range events {
			var d agent.CIPullMerged
			if e.Kind == agent.KindCIPullMerged && json.Unmarshal(e.Data, &d) == nil && d.Index == pr.Index && strings.EqualFold(d.Repo, pr.Issue.Repo.FullName()) {
				return true, nil
			}
		}
		if next <= after {
			return false, nil
		}
		after = next
	}
}

// taskCIBranchesGit is the task's ready branches in CI repos as its git shows them to doer, those whose CI repo doer
// can read, and whether one's checks are pending. Its merge comes as ci_pull.merged, which the page reads it again on.
func taskCIBranchesGit(ctx context.Context, doer *user_model.User, task *anorak_model.AgentTask) ([]*api.AgentGitCIBranch, bool) {
	rows, err := anorak_model.ListAgentCIBranches(ctx, task.ID)
	if err != nil {
		log.Error("AgentTaskGit: CI branches of task %d: %v", task.ID, err)
		return nil, false
	}
	var out []*api.AgentGitCIBranch
	settling := false
	for _, b := range rows {
		if b.State != anorak_model.CIBranchReady || isFleetRow(ctx, b) { // the fleet draft is taskFleetDraftGit's
			continue
		}
		ci, err := repo_model.GetRepositoryByID(ctx, b.CIRepoID)
		if err != nil {
			continue
		}
		perm, err := access_model.GetDoerRepoPermission(ctx, ci, doer)
		if err != nil || !perm.CanRead(unit_model.TypeCode) {
			continue
		}
		link := ci.Link()
		g := &api.AgentGitCIBranch{
			Repo: ci.FullName(), RepoURL: link, Branch: b.Branch, Base: ci.DefaultBranch, State: "ok",
			URL:        link + "/src/branch/" + util.PathEscapeSegments(b.Branch),
			DraftURL:   draftPageLink(ci, b.Branch),
			CompareURL: link + "/compare/" + util.PathEscapeSegments(ci.DefaultBranch) + "..." + util.PathEscapeSegments(b.Branch),
		}
		out = append(out, g)
		head, err := taskBranchHead(ctx, ci, b.Branch)
		if err == nil {
			g.Draft = taskDraftCard(ctx, doer, task, ci, b, head)
		}
		if err != nil || head == "" {
			g.State = "deleted"
		} else {
			if base, err := taskBranchHead(ctx, ci, ci.DefaultBranch); err == nil && base != "" {
				if facts := loadGitFacts(ctx, ci, base, head, false); facts.err == nil {
					g.Ahead, g.Behind = facts.ahead, facts.behind
				}
			}
			if g.Checks, err = commitChecks(ctx, ci, head); err != nil {
				log.Error("AgentTaskGit: checks of %s in %s: %v", b.Branch, ci.FullName(), err)
			} else if g.Checks.State == "pending" {
				settling = true
			}
		}
		if b.PullID == 0 || !perm.CanRead(unit_model.TypePullRequests) {
			continue
		}
		pr, err := issues_model.GetPullRequestByID(ctx, b.PullID)
		if err == nil {
			err = pr.LoadIssue(ctx)
		}
		if err == nil {
			pr.Issue.Repo = ci // its link names it
			g.Pull, err = pullOf(ctx, pr)
		}
		if err != nil {
			log.Error("AgentTaskGit: pull request %d of %s: %v", b.PullID, ci.FullName(), err)
		} else if pr.HasMerged && !b.MergeNoted {
			noteCIPullMergedOf(ctx, b, pr, pr.MergerID) // its merge notice was missed
		}
	}
	return out, settling
}
