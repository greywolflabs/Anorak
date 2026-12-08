// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	actions_module "gitea.dev/modules/actions"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"

	"github.com/google/uuid"
)

// maxMovePromptFiles bounds the workflows a move prompt describes one by one; the agent lists the rest itself.
const maxMovePromptFiles = 100

// WorkflowMoveOffer is a code repo's workflow files on its default branch, as the move card offers them.
type WorkflowMoveOffer struct {
	Dir   string
	Files []string // their paths inside Dir, which name their runs
	Move  *anorak_model.WorkflowMove
	Task  *anorak_model.AgentTask // the open move task, nil for none
}

// WorkflowMoveOfferOf is the repo's offer, false when it has no workflow files on its default branch or is a pipeline
// repo, whose own workflows are meant to stay.
func WorkflowMoveOfferOf(ctx context.Context, repo *repo_model.Repository) (*WorkflowMoveOffer, bool, error) {
	if repo.IsEmpty {
		return nil, false, nil
	}
	if isCI, err := anorak_model.IsPipelineRepo(ctx, repo.ID); err != nil || isCI {
		return nil, false, err
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return nil, false, err
	}
	defer closer.Close()
	commit, err := gitRepo.GetBranchCommit(ctx, repo.DefaultBranch)
	if git.IsErrNotExist(err) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	dir, entries, err := actions_module.ListWorkflows(ctx, gitRepo, commit)
	if err != nil || len(entries) == 0 {
		return nil, false, err
	}
	offer := &WorkflowMoveOffer{Dir: dir}
	for _, e := range entries {
		offer.Files = append(offer.Files, e.Name())
	}
	if offer.Move, err = anorak_model.GetWorkflowMove(ctx, repo.ID); err != nil {
		return nil, false, err
	}
	if task, open, err := openMoveTask(ctx, repo.ID, offer.Move.TaskIndex); err != nil {
		return nil, false, err
	} else if open {
		offer.Task = task
	}
	return offer, true, nil
}

// openMoveTask is the recorded move task while it's open.
func openMoveTask(ctx context.Context, repoID, index int64) (*anorak_model.AgentTask, bool, error) {
	if index <= 0 {
		return nil, false, nil
	}
	task, has, err := anorak_model.GetAgentTask(ctx, repoID, index)
	if err != nil || !has || task.Status == agent.StatusDone {
		return nil, false, err
	}
	return task, true, nil
}

// moveWorkflow is one workflow file as the move prompt describes it.
type moveWorkflow struct {
	Path, Name string
	Events     []string // the events a trigger can have, as its on: gives them
	LeftOut    []string // the events it can't, each with why
	Reusable   bool     // on: workflow_call
	Disabled   bool
	Broken     string
}

// moveFacts is what the move prompt states: read on the code repo's default branch, so the agent doesn't guess.
type moveFacts struct {
	Repo, CIRepo, Dir string
	Workflows         []moveWorkflow
	More              int            // workflows past maxMovePromptFiles
	Others            map[string]int // other workflow folders with YAML files, which Actions doesn't run now
	Labels            []string       // the runner labels the repo's runners have
}

func readMoveFacts(ctx context.Context, repo, ci *repo_model.Repository) (*moveFacts, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	commit, err := gitRepo.GetBranchCommit(ctx, repo.DefaultBranch)
	if err != nil {
		return nil, err
	}
	dir, entries, err := actions_module.ListWorkflows(ctx, gitRepo, commit)
	if err != nil {
		return nil, err
	}
	cfg := repo.MustGetUnit(ctx, unit_model.TypeActions).ActionsConfig()
	f := &moveFacts{Repo: repo.FullName(), CIRepo: ci.FullName(), Dir: dir, Others: map[string]int{}}
	read := pipelineFileReader(ctx, gitRepo, commit)
	for i, e := range entries {
		if i == maxMovePromptFiles {
			f.More = len(entries) - i
			break
		}
		w := moveWorkflow{Path: path.Join(dir, e.Name()), Disabled: cfg.IsWorkflowDisabled(e.Name())}
		content, err := read(w.Path)
		if err == nil {
			w.Name, w.Events, w.LeftOut, w.Reusable, err = workflowOn(w.Path, content)
		}
		if err != nil {
			w.Broken = err.Error()
		}
		f.Workflows = append(f.Workflows, w)
	}
	for _, other := range setting.Actions.WorkflowDirs {
		if other == dir {
			continue
		}
		tree, err := commit.SubTree(ctx, gitRepo, other)
		if git.IsErrNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		all, err := tree.ListEntriesRecursiveFast(ctx, gitRepo)
		if err != nil {
			return nil, err
		}
		if n := len(slices.DeleteFunc(all, func(e *git.TreeEntry) bool {
			return !strings.HasSuffix(e.Name(), ".yml") && !strings.HasSuffix(e.Name(), ".yaml")
		})); n > 0 {
			f.Others[other] = n
		}
	}
	labels, err := runnerLabels(ctx, repo.OwnerID)
	if err != nil {
		return nil, err
	}
	for _, l := range labels.Names {
		if l != pipeline.AnorakLabel && !slices.Contains(f.Labels, l) {
			f.Labels = append(f.Labels, l)
		}
	}
	slices.Sort(f.Labels)
	return f, nil
}

// workflowOn reads a workflow's name and its on: as trigger events, the events left out, and whether it's reusable.
func workflowOn(p string, content []byte) (name string, events, leftOut []string, reusable bool, err error) {
	parsed, err := pipeline.Parse(content)
	if err != nil {
		return "", nil, nil, false, err
	}
	if g, _ := pipeline.ParseGraph(p, content); g != nil {
		reusable = g.Called
	}
	configs, notes := eventsFromOn(&parsed.On)
	for _, c := range configs {
		events = append(events, c.Type)
	}
	for _, n := range notes {
		if !strings.HasPrefix(n, "workflow_call ") { // it moves with the file
			leftOut = append(leftOut, n)
		}
	}
	return parsed.Name, events, leftOut, reusable, nil
}

// prompt is the move task's first message: the steps and the rules a pipeline run sets, with the repo's facts.
func (f *moveFacts) prompt() string {
	var b strings.Builder
	folder := path.Base(f.Repo)
	fmt.Fprintf(&b, "Move this repository's workflows to pipelines in %s.\n\n", f.CIRepo)
	fmt.Fprintf(&b, "Workflows in %s on the default branch:\n", f.Dir)
	for _, w := range f.Workflows {
		fmt.Fprintf(&b, "- %s", w.Path)
		var about []string
		if w.Name != "" {
			about = append(about, "name "+w.Name)
		}
		switch {
		case w.Broken != "":
			about = append(about, "doesn't parse: "+w.Broken)
		case len(w.Events) > 0:
			about = append(about, "events "+strings.Join(w.Events, ", "))
		case w.Reusable:
			about = append(about, "reusable (only workflow_call)")
		}
		if len(w.LeftOut) > 0 {
			about = append(about, "events a trigger can't have: "+strings.Join(w.LeftOut, "; "))
		}
		if w.Disabled {
			about = append(about, "disabled in Actions")
		}
		if len(about) > 0 {
			fmt.Fprintf(&b, " (%s)", strings.Join(about, "; "))
		}
		b.WriteString("\n")
	}
	if f.More > 0 {
		fmt.Fprintf(&b, "- and %d more in %s: list them from the checkout.\n", f.More, f.Dir)
	}
	for _, dir := range slices.Sorted(maps.Keys(f.Others)) {
		fmt.Fprintf(&b, "%s also has %d YAML files. Actions doesn't run them now because %s exists, but they start running once %s has no files left: ask me whether to remove them too before you open the pull request in step 3.\n", dir, f.Others[dir], f.Dir, f.Dir)
	}
	if len(f.Labels) > 0 {
		fmt.Fprintf(&b, "Runners here have the labels: %s.\n", strings.Join(f.Labels, ", "))
	} else {
		b.WriteString("No runner here reports any labels yet.\n")
	}
	fmt.Fprintf(&b, `
How a pipeline run differs from a workflow run:
- A trigger runs the pipeline file as one Actions run in this repository, at the event's commit, with this repository's runners, secrets and variables. actions/checkout checks out this repository, as before. A step's local action (uses: ./path) is read from that checkout, so actions and scripts in this repository keep working; a job's reusable workflow (uses: ./file.yml) is read from %[1]s.
- A pipeline file declares on: workflow_call; a bare workflow_dispatch: beside it only lets it run by hand, while one with inputs makes the file run directly instead. The trigger gives the event, so github.event holds its payload, but github.event_name reads workflow_call: rewrite conditions on github.event_name to use github.event or github.ref, and say so.
- A pipeline file's on: is what starts it, read by Anorak once the file is in production: only push, pull_request, pull_request_review, create, delete, release, repository_dispatch (the pipeline's Webhook: whatever called GitHub's dispatch API needs the URL a repository admin gets with Create URL on the pipeline's Starts on page), workflow_dispatch (run by hand) and schedule move. A workflow with other events (issues, pull_request_target, ...) stays in this repository. A workflow with workflow_run can move when every workflow it waits for moves too: Anorak waits for pipelines, not workflows, so write workflow_run in its on: with triggers: the status names of the pipelines it waits for (their file names without the extension, from the table) and results: [success] when its jobs only run on success (else success, failure and cancelled). A pipeline posts the commit status anorak/<its file name>; to post another name, add a top-level anorak: block with status: <name>.

Steps:
1. Call start_pipeline_change for %[1]s, clone it from the clone_url it answers outside this folder and check out its branch. For each workflow that can move, write a pipeline file %[2]s/<same file name>: on: is workflow_call, with the workflow_dispatch inputs as its inputs, plus the workflow's push, pull_request, pull_request_review, create, delete, release, repository_dispatch and schedule events as they are (and a bare workflow_dispatch: when it had one), which is what starts the pipeline; the jobs are the workflow's, changed only where the rules above need it. A workflow disabled in Actions moves with on: workflow_call alone, so nothing starts it; say so. A workflow calling another moved workflow calls its new path; a workflow that calls one that stays, stays too. Reusable workflows move with on: workflow_call alone. Keep a table: workflow, pipeline file, status name (the file name without its extension). Commit, push, call propose_pipeline_change titled "Move %[3]s's workflows to pipelines", which checks your draft and shows me its card, then merge_pipeline_change to promote it, whose card I approve. When production asks for a review first it refuses: tell me to promote it from the draft's card, and carry on once it is live. If I decline or it refuses otherwise, tell me why and stop there.
2. Once it is live, list_pipelines shows one pipeline per moved file with events, its start_rule_file set, turned off. If one is missing, read why on its Starts on page or in the file and tell me.
3. In this repository, remove only the workflows whose pipeline file went live (and the reusable ones only they called), commit, and ask me to open the task's pull request and merge it. When it merges, Anorak turns on the pipelines this move made, so the moved workflows stop and the pipelines start at the same commit: nothing runs twice and no event goes without CI. Turning one on or off yourself before then keeps it out of that.
4. End with the table and what didn't carry over: the secrets and variables the files use (add them under this repository's Settings, Actions: their values can't be copied), runs-on labels no runner here has (like ubuntu-latest), calls to workflows in other repositories, the workflows that stayed and why, and anything you changed by judgment.
`, f.CIRepo, folder, path.Base(f.Repo))
	return b.String()
}

// WorkflowMovePrompt is the move task's first message for the code repo and the pipeline repo it moves into.
func WorkflowMovePrompt(ctx context.Context, repo, ci *repo_model.Repository) (string, error) {
	f, err := readMoveFacts(ctx, repo, ci)
	if err != nil {
		return "", err
	}
	return f.prompt(), nil
}

// ErrWorkflowMoveBusy is a start while another holds the move: the open task, or nil while one is being started.
type ErrWorkflowMoveBusy struct{ Task *anorak_model.AgentTask }

func (e ErrWorkflowMoveBusy) Error() string {
	return "a move of this repository's workflows is already starting"
}

// StartWorkflowMove starts the repo's move task, as cmd describes it, into the pipeline repo ci answers, and records it,
// unless another start holds the move. ci runs once the move is claimed, so it may link or create the repo. It answers
// the task's index.
func StartWorkflowMove(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, ci func() (*repo_model.Repository, error), cmd AgentCommand) (int64, error) {
	move, err := anorak_model.GetWorkflowMove(ctx, repo.ID)
	if err != nil {
		return 0, err
	}
	if task, open, err := openMoveTask(ctx, repo.ID, move.TaskIndex); err != nil {
		return 0, err
	} else if open {
		return 0, ErrWorkflowMoveBusy{Task: task}
	}
	token, ok, err := anorak_model.ClaimWorkflowMove(ctx, repo.OwnerID, repo.ID, max(move.TaskIndex, 0), uuid.NewString())
	if err != nil {
		return 0, err
	} else if !ok {
		return 0, ErrWorkflowMoveBusy{}
	}
	index := int64(0)
	defer func() { // a task created but not recorded keeps the claim until it's stale, so no second one starts meanwhile
		if err := anorak_model.FinishWorkflowMoveClaim(ctx, repo.ID, token, index); err != nil {
			log.Error("FinishWorkflowMoveClaim(%s): %v", repo.FullName(), err)
		}
	}()
	into, err := ci()
	if err != nil {
		return 0, err
	}
	if cmd.Text, err = WorkflowMovePrompt(ctx, repo, into); err != nil {
		return 0, err
	}
	cmd.Op, cmd.Mode, cmd.BaseBranch, cmd.IdempotencyKey = OpCreate, agent.PhaseBuild, repo.DefaultBranch, "workflow-move-"+token
	result, err := RunAgentCommand(ctx, doer, perm, repo, 0, cmd)
	if err != nil {
		return 0, err
	}
	index = result.Index
	return index, nil
}

// TurnOnMovedTriggersOnMerge runs in the post-receive hook of a push by mergerID that merges pull request prID into its
// base branch: the merge has landed, and its push hasn't run any trigger yet.
func TurnOnMovedTriggersOnMerge(ctx context.Context, repoID, prID, mergerID int64, refs []git.RefName) {
	pr, err := issues_model.GetPullRequestByID(ctx, prID)
	if err != nil {
		log.Error("GetPullRequestByID(%d): %v", prID, err)
		return
	}
	if pr.BaseRepoID != repoID || !slices.ContainsFunc(refs, func(r git.RefName) bool { return r.IsBranch() && r.BranchName() == pr.BaseBranch }) {
		return // an update of the pull request's own branch
	}
	turnOnMovedTriggers(ctx, pr, mergerID)
}

// turnOnMovedTriggers turns on the triggers a repo's move task added when the task's pull request merges, as the
// task's driver, or the merger when the driver may no longer edit the repo's triggers: the merge removes the moved
// workflows, so the triggers take over at the same commit.
func turnOnMovedTriggers(ctx context.Context, pr *issues_model.PullRequest, mergerID int64) {
	move, err := anorak_model.GetWorkflowMove(ctx, pr.BaseRepoID)
	if err != nil || move.TaskIndex <= 0 {
		if err != nil {
			log.Error("GetWorkflowMove(%d): %v", pr.BaseRepoID, err)
		}
		return
	}
	task, has, err := anorak_model.GetAgentTask(ctx, pr.BaseRepoID, move.TaskIndex)
	if err != nil || !has || task.PRIndex != pr.Index {
		return
	}
	repo, err := repo_model.GetRepositoryByID(ctx, task.RepoID)
	if err != nil {
		log.Error("GetRepositoryByID(%d): %v", task.RepoID, err)
		return
	}
	var by *user_model.User
	for _, id := range []int64{task.DriverID, mergerID} {
		u, err := user_model.GetUserByID(ctx, id)
		if err != nil {
			continue
		}
		if perm, err := access_model.GetDoerRepoPermission(ctx, repo, u); err == nil && u.IsActive && !u.ProhibitLogin && CanEditTriggers(perm, repo) {
			by = u
			break
		}
	}
	if by == nil {
		log.Info("%s: not turning on the moved workflows' triggers: neither the task's driver nor the merger may edit them", repo.FullName())
		return
	}
	ids, err := anorak_model.TriggersOfMoveTask(ctx, repo.ID, task.Index)
	if err != nil {
		log.Error("TriggersOfMoveTask(%s, %d): %v", repo.FullName(), task.Index, err)
		return
	}
	for _, id := range ids {
		if err := db.WithTx(ctx, func(ctx context.Context) error {
			if _, err := anorak_model.LockTriggerVersion(ctx, repo.ID, id); err != nil { // as a person's toggle does
				return err
			}
			if still, err := anorak_model.TriggersOfMoveTask(ctx, repo.ID, task.Index); err != nil || !slices.Contains(still, id) {
				return err // toggled meanwhile
			}
			_, err := setTriggerEnabled(ctx, repo, TriggerChangeBy{Doer: by, AgentTask: task.Index}, id, true, nil)
			return err
		}); err != nil && !errors.Is(err, util.ErrNotExist) { // a deleted one stays gone
			log.Error("turn on trigger %d of %s: %v", id, repo.FullName(), err)
		}
	}
}

func userIDOf(doer *user_model.User) int64 {
	if doer == nil {
		return 0
	}
	return doer.ID
}
