// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
)

// Agents draft the fleet and people promote it: a task's own
// draft is its branch in the fleet repo, written by the server as the driver, never with the agent's git token.

// fleetTaskBranch is an agent task's draft branch in the fleet repo, named by the task, as every repository's tasks
// share the one fleet repo
func fleetTaskBranch(taskID int64) string { return "tasks/" + strconv.FormatInt(taskID, 10) }

// fleetEditLink is the Fleet page's Edit tab on a draft branch
func fleetEditLink(branch string) string {
	return setting.AppSubURL + "/-/admin/actions/fleet/edit?" + url.Values{"draft": {branch}}.Encode()
}

var (
	errNoFleetDraft      = agentErr(http.StatusConflict, "no_draft", "this task has no fleet draft yet: write it with draft_runner_template")
	errFleetDraftMoved   = agentErr(http.StatusConflict, "moved", "the fleet draft changed since you read it, as the person may edit it too: read it with list_runner_templates draft true and call again")
	errFleetDraftTaken   = agentErr(http.StatusConflict, "collision", "the fleet repository has a branch of this task's draft's name that isn't the task's")
	errFleetDraftOutside = agentErr(http.StatusForbidden, "refused", "this turn changes nothing: the fleet draft changes only in build turns")
)

// fleetDraftDriver is the driver of a call that changes the task's fleet draft: a build turn, a driver who may write the
// fleet repo, and Pipelines and Actions not set to Never
func fleetDraftDriver(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64) (*leaseDriver, *repo_model.Repository, error) {
	d, err := leaseTurnDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, nil, err
	}
	if d.turn.Mode != agent.PhaseBuild {
		return nil, nil, errFleetDraftOutside
	}
	if d.task.Permissions.Resolve(false)[agent.GroupPipelines] == agent.PermissionNever {
		e := agentErr(http.StatusForbidden, "refused", "%s", agent.PermissionNeverMessage(agent.GroupPipelines))
		e.Group = agent.GroupPipelines
		return nil, nil, e
	}
	fleet, err := fleetForDriver(ctx, d)
	if err != nil {
		return nil, nil, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, fleet, d.driver)
	if err != nil {
		return nil, nil, err
	}
	if !perm.CanWrite(unit_model.TypeCode) || fleet.IsArchived {
		return nil, nil, agentErr(http.StatusForbidden, "refused", "%s can't write to the fleet repository", d.driver.Name)
	}
	return d, fleet, nil
}

// startTaskFleetDraft makes the task's draft branch in the fleet repo from production, or answers the one it made
// before; after a promote or discard it starts again from production
func startTaskFleetDraft(ctx context.Context, d *leaseDriver, fleet *repo_model.Repository) (string, error) {
	name := fleetTaskBranch(d.task.ID)
	err := globallock.LockAndDo(ctx, fmt.Sprintf("anorak_ci_branch_%d_%s", fleet.ID, name), func(ctx context.Context) error {
		_, err := startCIBranch(ctx, d.task.ID, d.repo, d.driver, fleet, name)
		return err
	})
	if errors.Is(err, errCIBranchCollision) {
		return "", errFleetDraftTaken
	}
	return name, err
}

// taskFleetDraft is the task's draft of the fleet as its driver reads it, nil before the first write or once promoted
// or discarded
func taskFleetDraft(ctx context.Context, d *leaseDriver, fleet *repo_model.Repository) (*FleetDraft, error) {
	row, has, err := anorak_model.GetAgentCIBranch(ctx, d.task.ID, fleet.ID)
	if err != nil || !has || row.State != anorak_model.CIBranchReady {
		return nil, err
	}
	fd, err := ReadFleetDraft(ctx, d.driver, row.Branch)
	if errors.Is(err, util.ErrNotExist) {
		return nil, nil //nolint:nilnil // the task's draft isn't the driver's any more
	} else if err != nil || !fd.Draft.Exists() {
		return nil, err
	}
	return fd, nil
}

// fleetDraftSummary is what a fleet draft changes against production: its files, and fleet.yaml's count changes
func fleetDraftSummary(ctx context.Context, repo *repo_model.Repository, d *Draft) ([]agent.RunnerChangeFile, []string, error) {
	files := make([]agent.RunnerChangeFile, 0, len(d.Changes))
	for _, c := range d.Changes {
		files = append(files, agent.RunnerChangeFile{Path: c.Path, Op: c.Op})
	}
	_, proposal, old, err := fleetPromoteFiles(ctx, repo, d.Changes, d.Base, d.Head)
	if err != nil {
		return nil, nil, err
	}
	counts := []string{}
	for _, t := range fleetTouches(proposal, old) {
		if t.counted {
			counts = append(counts, fmt.Sprintf("%s %d → %d", t.name, t.from, t.to))
		}
	}
	return files, counts, nil
}

// fleetProblemsAt is why the fleet files at a commit don't load, as list_runner_templates words problems
func fleetProblemsAt(ctx context.Context, repo *repo_model.Repository, sha string) ([]agent.RunnerFleetProblem, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, sha)
	if err != nil {
		return nil, err
	}
	out := []agent.RunnerFleetProblem{}
	_, _, err = readFleetCommit(ctx, gitRepo, commit)
	problems, ok := errors.AsType[runnerfleet.Errors](err)
	if !ok {
		return out, err
	}
	for _, p := range fleetFindings(problems) {
		out = append(out, agent.RunnerFleetProblem{File: p.File, Line: p.Line, Field: p.Field, Message: p.Message})
	}
	return out, nil
}

// AgentLeaseWriteRunnerDraft answers draft_runner_template: it writes templates and counts, or a template made from a
// repository's files, into the task's own fleet draft as one commit by the driver on the head it reads, after bringing
// production's changes in. A head that moved meanwhile writes nothing.
func AgentLeaseWriteRunnerDraft(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, in *agent.RunnerDraftWrite) (*agent.RunnerDraft, error) {
	d, fleet, err := fleetDraftDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	writes := len(in.Templates)+len(in.Counts) > 0
	if writes && (in.Repo != "" || in.Stack != "" || in.Name != "") {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "give templates and counts, or repo, stack and name to make a template from a repository's files, not both")
	}
	if len(in.Templates) > 0 && in.Head == "" {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "templates replace whole files, so give head: the draft's head from list_runner_templates with draft true, or production's head before the draft exists")
	}
	for p, v := range in.Update {
		if v != "mine" && v != "production" || !fleetFile(p) {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "update gives a runners/ file mine or production")
		}
	}
	branch, err := startTaskFleetDraft(ctx, d, fleet)
	if err != nil {
		return nil, err
	}
	fd, err := ReadFleetDraft(ctx, d.driver, branch)
	if err != nil {
		return nil, err
	}
	if in.Head != "" && in.Head != fd.Draft.Head {
		return nil, errFleetDraftMoved
	}
	head, updated := fd.Draft.Head, false
	if fd.Draft.ProductionMoved() {
		before := fd.Editor.Files
		head, err = UpdateFleetDraft(ctx, d.driver, branch, head, in.Update)
		var conflicts *DraftConflicts
		switch {
		case errors.As(err, &conflicts):
			return nil, agentErr(http.StatusConflict, "conflicts", "production changed %s since your draft started, and so did your draft: call again with update giving each file mine (list_runner_templates draft true shows it) or production (list_runner_templates shows it)", strings.Join(conflicts.Files, ", "))
		case errors.As(err, new(*ProposalStale)):
			return nil, errFleetDraftMoved
		case err != nil:
			return nil, err
		}
		updated = true
		if fd, err = ReadFleetDraft(ctx, d.driver, branch); err != nil {
			return nil, err
		}
		if fd.Draft.Head != head {
			return nil, errFleetDraftMoved
		}
		if changed := fleetTemplatesChanged(before, fd.Editor.Files, in.Templates); len(changed) > 0 {
			return nil, agentErr(http.StatusConflict, "moved", "production's changes to %s came into the draft first, and your templates replace those files: read the draft with list_runner_templates draft true and write them again on top", strings.Join(changed, ", "))
		}
	}
	var made *agent.RunnerTemplateDraft
	templates, counts := in.Templates, in.Counts
	if in.Repo != "" || in.Stack != "" || in.Name != "" || !writes && in.Update == nil {
		if made, err = makeRunnerTemplate(ctx, d, in.Repo, in.Stack, in.Name, fd.Editor.Files); err != nil {
			return nil, err
		}
		if slices.ContainsFunc(fd.Editor.Files, func(f FleetEditorFile) bool { return f.Path == made.File }) {
			return nil, agentErr(http.StatusConflict, "exists", "%s is in the draft already: give name for another template, or change that one with templates and head", made.File)
		}
		templates, counts = map[string]*string{made.Name: &made.Content}, map[string]int{}
		if c, counted := fleetCountOf(fd.Editor.Files, made.Name); !counted || c == 0 {
			counts[made.Name] = 1
		}
	}
	if len(templates)+len(counts) > 0 {
		files, err := runnerChangeFiles(templates, counts, fd.Editor.Files)
		if err != nil {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s", err.Error())
		}
		_, err = SaveFleetDraft(ctx, &FleetDraftSave{Doer: d.driver, Branch: branch, Head: head, Files: files})
		var field *ProposalFieldError
		switch {
		case errors.As(err, new(*ProposalStale)), errors.Is(err, util.ErrNotExist):
			return nil, errFleetDraftMoved
		case errors.As(err, &field) && field.Field == "content":
			if !updated {
				return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "there is nothing to write: the draft already has these files as they are")
			}
		case err != nil:
			return nil, fleetDraftErr(err, fleetTextsOpen(ctx, d.repo, fleet))
		}
	}
	draft, err := FleetDraftAt(ctx, fleet, branch)
	if err != nil {
		return nil, err
	} else if !draft.Exists() {
		return nil, errFleetDraftMoved
	}
	out := &agent.RunnerDraft{Repository: fleet.FullName(), Branch: branch, Head: draft.Head, Updated: updated, Made: made}
	if out.Changes, out.Counts, err = fleetDraftSummary(ctx, fleet, draft); err != nil {
		return nil, err
	}
	if out.Problems, err = fleetProblemsAt(ctx, fleet, draft.Head); err != nil {
		return nil, err
	}
	out.Next = "Nothing is live. When the draft is ready, call propose_runner_change to show the person its card."
	if len(out.Problems) > 0 {
		out.Next = "Fix the problems with another draft_runner_template call, then call propose_runner_change."
	}
	return out, nil
}

// fleetTemplatesChanged is the template files of templates whose blob differs between two reads of the draft's files
func fleetTemplatesChanged(before, after []FleetEditorFile, templates map[string]*string) []string {
	blobs := func(files []FleetEditorFile) map[string]string {
		m := map[string]string{}
		for _, f := range files {
			m[f.Path] = f.Blob
		}
		return m
	}
	was, now := blobs(before), blobs(after)
	var changed []string
	for _, name := range slices.Sorted(maps.Keys(templates)) {
		if p := runnerfleet.TemplatesDir + "/" + name + ".yaml"; was[p] != now[p] {
			changed = append(changed, p)
		}
	}
	return changed
}

// fleetCountOf is a template's count in fleet.yaml among the files, and whether it has one
func fleetCountOf(files []FleetEditorFile, name string) (int, bool) {
	for _, f := range files {
		if f.Path == runnerfleet.FleetFile {
			c, ok := f.Counts[name]
			return c, ok
		}
	}
	return 0, false
}

// fleetChangeCheck is what a propose_runner_change card shows of the task's fleet draft
type fleetChangeCheck struct {
	repo   *repo_model.Repository
	branch string
	head   string
	files  []agent.RunnerChangeFile
	counts []string
	notes  []string // what Promote will still need or check
	title  string
}

// checkTaskFleetDraft checks the task's fleet draft as Promote does, as far as the driver may see: its files load,
// and for a site administrator also what Apply refuses and what it would ask to confirm
func checkTaskFleetDraft(ctx context.Context, d *leaseDriver, fleet *repo_model.Repository, title string) (*fleetChangeCheck, error) {
	fd, err := taskFleetDraft(ctx, d, fleet)
	if err != nil {
		return nil, err
	} else if fd == nil {
		return nil, errNoFleetDraft
	}
	draft := fd.Draft
	switch {
	case draft.ProductionMoved():
		return nil, agentErr(http.StatusConflict, "behind", "production changed since your fleet draft started: call draft_runner_template with your next change, or with update {} alone, to bring it in, then propose again")
	case len(draft.Changes) == 0:
		return nil, agentErr(http.StatusConflict, "nothing_ahead", "the fleet draft has nothing production hasn't: write it with draft_runner_template first")
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, fleet)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	if outside, err := draftChanges(ctx, gitRepo, draft.Base, draft.Head, func(p string) bool { return !fleetFile(p) }); err != nil {
		return nil, err
	} else if len(outside) > 0 {
		return nil, agentErr(http.StatusForbidden, "refused", "the fleet draft also changes files outside runners/, which Promote doesn't take")
	}
	c := &fleetChangeCheck{repo: fleet, branch: draft.Branch, head: draft.Head, notes: []string{}}
	if c.files, c.counts, err = fleetDraftSummary(ctx, fleet, draft); err != nil {
		return nil, err
	}
	_, proposal, old, err := fleetPromoteFiles(ctx, fleet, draft.Changes, draft.Base, draft.Head)
	if err != nil {
		return nil, err
	}
	c.title, _ = fleetSuggestion(proposal, old)
	if t := strings.TrimSpace(title); t != "" {
		c.title = t
	}
	if !d.driver.IsAdmin { // which repositories exist and how big this machine is are a site administrator's to see
		commit, err := gitRepo.GetCommit(ctx, draft.Head)
		if err != nil {
			return nil, err
		}
		fleetAt, _, err := readFleetCommit(ctx, gitRepo, commit)
		if problems, ok := errors.AsType[runnerfleet.Errors](err); ok {
			return nil, fleetDraftErr(&ProposalInvalid{Findings: fleetFindings(problems)}, fleetTextsOpen(ctx, d.repo, fleet))
		} else if err != nil {
			return nil, err
		}
		c.notes = append(append(c.notes, FleetGates(fleetAt)...), "a site administrator checks repositories and capacity at Promote")
		return c, nil
	}
	plan, err := planFleetAt(ctx, fleet, draft.Head)
	if err != nil {
		return nil, fleetDraftErr(err, fleetTextsOpen(ctx, d.repo, fleet))
	}
	for _, cf := range plan.confirms() {
		c.notes = append(c.notes, cf.Text)
	}
	c.notes = append(c.notes, fleetSecretNotes(plan.fleet, draft.Changes)...)
	if plan.notHere != nil {
		c.notes = append(c.notes, notHereText(plan.notHere))
	}
	return c, nil
}

// AgentLeaseProposeRunnerChange puts the task's fleet draft up for promotion at the head its card showed: the chat gets
// the draft's card. Nothing is promoted or applied.
func AgentLeaseProposeRunnerChange(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, in *agent.RunnerChange) (*agent.RunnerChangeReady, error) {
	d, fleet, err := fleetDraftDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	if in.Head == "" {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "a proposal carries the head its card showed")
	}
	c, err := checkTaskFleetDraft(ctx, d, fleet, in.Title)
	if err != nil {
		return nil, err
	}
	if c.head != in.Head {
		return nil, agentErr(http.StatusConflict, "moved", "the fleet draft changed since its card: nothing was put up, ask again")
	}
	if err := checkLeaseTool(ctx, d, attemptID, "propose_runner_change"); err != nil {
		return nil, err
	}
	if head, err := taskBranchHead(ctx, fleet, c.branch); err != nil {
		return nil, err
	} else if head != in.Head {
		return nil, agentErr(http.StatusConflict, "moved", "the fleet draft changed since its card: nothing was put up, ask again")
	}
	data, err := json.Marshal(agent.FleetDraftReady{Branch: c.branch, Head: c.head, Files: c.files, Counts: c.counts, Note: c.title})
	if err != nil {
		return nil, err
	}
	if _, err := appendAgentTask(ctx, d.repo, d.task.Index, func(t *anorak_model.AgentTask) (*writePlan, error) {
		if t == nil || t.ID != d.task.ID || t.DriverID != d.driver.ID { // gone, or handed on since the card
			return &writePlan{done: true}, nil
		}
		return &writePlan{events: []agent.Envelope{{Kind: agent.KindFleetDraft, Actor: agent.Actor{Type: agent.ActorSystem}, Data: data}}}, nil
	}); err != nil {
		return nil, err
	}
	next := "The person sees the draft's card in the chat; a site administrator promotes it from there or from the Fleet page, which applies it."
	if !d.driver.IsAdmin {
		next = d.driver.Name + " isn't a site administrator: a site administrator promotes it from the card or the Fleet page."
	}
	return &agent.RunnerChangeReady{Repo: fleet.FullName(), Branch: c.branch, Head: c.head, Files: c.files, Counts: c.counts, URL: absoluteLink(fleetEditLink(c.branch)), State: "ready", Next: next}, nil
}

// proposeRunnerChangeCard is propose_runner_change's card: the task's fleet draft's files and count changes, what
// Promote will still need, pinned to the draft's head and the note.
func proposeRunnerChangeCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	var in struct {
		Title string `json:"title"`
	}
	if json.Unmarshal(input, &in) != nil {
		return "", agent.LeaseRequest{}, cardInvalid("give title, a short note for the version, or nothing")
	}
	d, fleet, err := fleetDraftDriver(ctx, c.runner, c.attemptID, c.gen)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	check, err := checkTaskFleetDraft(ctx, d, fleet, in.Title)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	parts := make([]string, 0, len(check.files))
	for _, f := range check.files {
		part := map[string]string{"create": "adds", "delete": "removes"}[f.Op]
		if part == "" {
			part = "changes"
		}
		part += " " + f.Path
		if f.Path == runnerfleet.FleetFile && len(check.counts) > 0 {
			part += " (" + strings.Join(check.counts, ", ") + ")"
		}
		parts = append(parts, part)
	}
	summary := fmt.Sprintf("Put this task's fleet draft in %s up for promotion, %q: %s. A site administrator promotes it.", check.repo.FullName(), check.title, strings.Join(parts, "; "))
	if len(check.notes) > 0 {
		summary += " Before it applies: " + strings.Join(check.notes, "; ") + "."
	}
	body, err := json.Marshal(agent.RunnerChange{Head: check.head, Title: check.title})
	return summary, agent.LeaseRequest{Method: http.MethodPost, Path: "/runner-changes", Body: body}, err
}

// taskFleetDraftGit is the task's fleet draft as its git shows it to doer: nil when doer can't read the fleet repo or
// the task never drafted it. Promote and Try are only for site administrators; others see who can promote.
func taskFleetDraftGit(ctx context.Context, doer *user_model.User, task *anorak_model.AgentTask) *api.AgentGitFleetDraft {
	fleet, err := fleetRepoOrNil(ctx)
	if err != nil || fleet == nil {
		return nil
	}
	row, has, err := anorak_model.GetAgentCIBranch(ctx, task.ID, fleet.ID)
	if err != nil || !has || row.State != anorak_model.CIBranchReady {
		return nil
	}
	if doer == nil {
		return nil
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, fleet, doer)
	if err != nil || !perm.CanRead(unit_model.TypeCode) {
		return nil
	}
	admin := doer.IsAdmin
	open := fleet.Link() + "/compare/" + util.PathEscapeSegments(fleet.DefaultBranch) + "..." + util.PathEscapeSegments(row.Branch)
	if admin {
		open = fleetEditLink(row.Branch)
	}
	g := &api.AgentGitFleetDraft{Branch: row.Branch, State: "none", OpenURL: open, Files: []api.AgentGitFleetFile{}, Counts: []string{}}
	head, err := taskBranchHead(ctx, fleet, row.Branch)
	if err != nil {
		log.Error("fleet draft card of task %d: %v", task.ID, err)
		return g
	}
	if head == "" { // promoted or discarded
		if admin {
			g.OpenURL = setting.AppSubURL + "/-/admin/actions/fleet"
		} else {
			g.OpenURL = fleet.Link()
		}
		if row.PullID == 0 {
			return g
		}
		if pr, err := issues_model.GetPullRequestByID(ctx, row.PullID); err == nil && pr.HasMerged {
			g.State = "promoted"
			if v, err := VersionAt(ctx, fleet, pr.MergedCommitID); err == nil {
				g.Version = v.Number
			}
		}
		return g
	}
	draft, err := FleetDraftAt(ctx, fleet, row.Branch)
	if err == nil {
		var files []agent.RunnerChangeFile
		files, g.Counts, err = fleetDraftSummary(ctx, fleet, draft)
		for _, f := range files {
			g.Files = append(g.Files, api.AgentGitFleetFile{Path: f.Path, Op: f.Op})
		}
	}
	if err != nil {
		log.Error("fleet draft card of task %d: %v", task.ID, err)
		return g
	}
	g.Head, g.Behind = draft.Head, draft.ProductionMoved()
	if len(draft.Changes) > 0 {
		g.State = "draft"
	}
	if pr, has, err := DraftPull(ctx, fleet, row.Branch); err == nil && has {
		if review, err := ReadDraftReview(ctx, fleet, pr); err == nil && review != nil && review.State == "waiting" {
			g.State, g.Waiting = "waiting", review.Names
		}
	}
	if g.State != "draft" {
		return g
	}
	if !admin {
		g.Promoters = fleetPromoters(ctx)
		return g
	}
	g.PromoteURL = setting.AppSubURL + "/-/admin/actions/fleet/promote"
	g.EditURL = fleetEditLink(row.Branch)
	if fleetRunsHere() == nil {
		g.TryURL = g.EditURL + "&try=1"
	}
	return g
}

// maxFleetPromoters is how many site administrators a fleet draft's card names as the people who promote it
const maxFleetPromoters = 3

// fleetPromoters names the active site administrators, who promote the fleet: up to three, then how many more
func fleetPromoters(ctx context.Context) *api.AgentGitFleetPromoters {
	out := &api.AgentGitFleetPromoters{Names: []string{}}
	admins, total, err := user_model.SearchUsers(ctx, user_model.SearchUserOptions{
		Types: []user_model.UserType{user_model.UserTypeIndividual}, IsAdmin: optional.Some(true), IsActive: optional.Some(true),
		IsProhibitLogin: optional.Some(false), OrderBy: db.SearchOrderByAlphabetically, ListOptions: db.ListOptions{Page: 1, PageSize: maxFleetPromoters},
	})
	if err != nil {
		log.Error("site administrators for a fleet draft card: %v", err)
		return out
	}
	for _, u := range admins {
		out.Names = append(out.Names, u.Name)
	}
	out.More = max(int(total)-len(out.Names), 0)
	return out
}

// isFleetRow reports whether a task's CI branch row is its fleet draft, which isn't a pipeline draft
func isFleetRow(ctx context.Context, b *anorak_model.AgentCIBranch) bool {
	fleet, err := anorak_model.IsFleetRepo(ctx, b.CIRepoID)
	return err == nil && fleet
}
