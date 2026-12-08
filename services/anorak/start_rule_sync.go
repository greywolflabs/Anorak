// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/util"
	"gitea.dev/services/gitdiff"
)

// readStartRules reads the start rule of every pipeline file of a store at a commit, by path. YAML without jobs:,
// which the file list doesn't show either, is no pipeline. complete is false when there were more files than it reads.
func readStartRules(ctx context.Context, gitRepo *git.Repository, commit *git.Commit) (rules map[string]*StartRule, complete bool, _ error) {
	entries, err := commit.Tree().ListEntriesRecursiveFast(ctx, gitRepo)
	if err != nil {
		return nil, false, err
	}
	read := pipelineFileReader(ctx, gitRepo, commit)
	rules = map[string]*StartRule{}
	for _, e := range entries {
		p := e.Name()
		if !e.IsRegular() && !e.IsExecutable() || pipeline.IsNodeFilePath(p) || !pipeline.IsPipelinePath(p) {
			continue
		}
		if len(rules) == maxParsedPipelineFiles {
			log.Warn("%s %s has more than %d pipeline files: the rest keep the start rules they have", logPrefix, commit.ID, maxParsedPipelineFiles)
			return rules, false, nil
		}
		content, err := read(p)
		switch {
		case errors.Is(err, ErrPipelineFileTooLarge):
			rules[p] = &StartRule{Name: fileStem(p), Problems: []string{err.Error()}}
			continue
		case err != nil:
			return nil, false, err
		}
		if jobs, err := pipeline.HasJobs(content); err == nil && !jobs {
			continue
		}
		rules[p] = StartRuleOf(p, content)
	}
	return rules, true, nil
}

// startRulePlan is what a code repo's start rule rows become for the start rules of its store's files.
type startRulePlan struct {
	Rules   map[string]*StartRule            // by path, with the problems only the other rows show: a status name taken
	Rows    map[string]*anorak_model.Trigger // a path's row, found under its old path when it was renamed
	Gone    []*anorak_model.Trigger          // rows whose file is gone or starts nothing any more
	Blocked map[string]string                // a path with no row yet that a trigger made by hand runs, to its name
}

// planStartRules matches the store's rules with the code repo's rows: owned, its pipeline files' rows; others, every
// other trigger of the code repo. renames maps an old path to its new one. When rules isn't complete, a row whose file
// wasn't read stays.
func planStartRules(store *repo_model.Repository, rules map[string]*StartRule, complete bool, owned, others []*anorak_model.Trigger, renames map[string]string) *startRulePlan {
	plan := &startRulePlan{Rules: rules, Rows: map[string]*anorak_model.Trigger{}, Blocked: map[string]string{}}
	for _, r := range owned {
		p := cmp.Or(renames[r.File], r.File)
		rule, ok := rules[p]
		if !ok && !complete {
			continue
		}
		if !ok || plan.Rows[p] != nil || len(rule.Events) == 0 && len(rule.Problems) == 0 {
			plan.Gone = append(plan.Gone, r)
			continue
		}
		plan.Rows[p] = r
	}

	taken := map[string]string{} // a status name to who posts it
	for _, t := range others {
		taken[t.Name] = "the pipeline " + t.Name
	}
	paths := slices.Sorted(func(yield func(string) bool) {
		for p := range rules {
			if !yield(p) {
				return
			}
		}
	})
	keeps := func(p string) bool { return plan.Rows[p] != nil && plan.Rows[p].Name == rules[p].Name }
	slices.SortStableFunc(paths, func(a, b string) int { // the ones keeping their row's name claim it first
		return cmp.Compare(util.Iif(keeps(a), 0, 1), util.Iif(keeps(b), 0, 1))
	})
	for _, p := range paths {
		rule := rules[p]
		if !rule.Starts() {
			continue
		}
		if who, ok := taken[rule.Name]; ok {
			rule.Problems = append(rule.Problems, fmt.Sprintf("%s already posts anorak/%s: set another anorak.status", who, rule.Name))
			continue
		}
		taken[rule.Name] = p
		if plan.Rows[p] != nil {
			continue
		}
		for _, t := range others {
			if t.CIRepoID == store.ID && followsProduction(t, store) && len(t.Stages) == 1 && slices.Equal(t.Stages[0], []string{p}) {
				plan.Blocked[p] = t.Name
				break
			}
		}
	}
	return plan
}

// followsProduction reports whether a trigger runs its pipeline repo's default branch.
func followsProduction(t *anorak_model.Trigger, ciRepo *repo_model.Repository) bool {
	return t.CIRefType == anorak_model.CIRefBranch && (t.CIRef == "" || t.CIRef == ciRepo.DefaultBranch)
}

// startRuleOptions are the trigger fields of a pipeline file's start rule: its own store's production, the settings'
// defaults.
func startRuleOptions(store *repo_model.Repository, p string, rule *StartRule) TriggerOptions {
	return TriggerOptions{
		Name: rule.Name, CIRepoID: store.ID, CIRefType: anorak_model.CIRefBranch, Pipelines: p, Params: map[string]any{},
		Events: rule.Events, CancelOlder: rule.CancelOlder, File: p,
	}
}

// startRuleHome is the repository a store's start rule rows live in: an own store's code repository, or a shared
// pipeline repository itself, which only has rows for its runs-here rules (runsHereOnly). nil for neither.
func startRuleHome(ctx context.Context, store *repo_model.Repository) (_ *repo_model.Repository, runsHereOnly bool, _ error) {
	code, err := anorak_model.StoreCodeRepo(ctx, store.ID)
	if err != nil || code != nil {
		return code, false, err
	}
	if is, err := anorak_model.IsPipelineRepo(ctx, store.ID); err != nil || !is {
		return nil, false, err
	}
	return store, true, nil
}

// OwnStoreRunsHereNote is a runs-here rule's note in an own store, whose pipelines always run for its repository.
const OwnStoreRunsHereNote = "anorak.runs-here only counts in a shared pipeline repository: this repository's own pipelines always run for it"

// homeRules keeps the rules a home runs. In a shared pipeline repository those are its runs-here rules, as there on:
// is otherwise only what a repository using the file gets suggested; a rule that can't be read stays when keep has its
// row, which keeps its last good rule. In an own store every rule stays, a runs-here one with a note.
func homeRules(rules map[string]*StartRule, runsHereOnly bool, keep map[string]bool) {
	for p, r := range rules {
		switch {
		case runsHereOnly && !r.RunsHere && (len(r.Problems) == 0 || !keep[p]):
			delete(rules, p)
		case !runsHereOnly && r.RunsHere:
			r.Notes = append(r.Notes, OwnStoreRunsHereNote)
		}
	}
}

// ownedPaths are the paths the owned rows are for now, after renames.
func ownedPaths(owned []*anorak_model.Trigger, renames map[string]string) map[string]bool {
	paths := map[string]bool{}
	for _, t := range owned {
		paths[cmp.Or(renames[t.File], t.File)] = true
	}
	return paths
}

// startRulesLock serializes bringing a store's start rules in line.
func startRulesLock(ctx context.Context, storeID int64) (globallock.ReleaseFunc, error) {
	return globallock.Lock(ctx, fmt.Sprintf("anorak_start_rules:%d", storeID))
}

// SyncStartRules brings the trigger rows of a repository's own store's pipelines in line with the files on the store's
// production branch: a row per file that has events, made, updated or removed, each in its own transaction. by is who
// moved production; heal, a page load making up for a missed move, which may not judge what depends on who. Only once
// every row is written does the store remember the commit, so a failure is tried again by the next move or page load.
func SyncStartRules(ctx context.Context, store *repo_model.Repository, by TriggerChangeBy, heal bool) error {
	return syncStartRules(ctx, store, by, heal, nil)
}

// SyncStartRulesOnMerge runs in the post-receive hook of a push by mergerID that merges pull request prID: before
// Gitea records the merge, and before the push runs any trigger, so a workflow move's start rules come turned off.
func SyncStartRulesOnMerge(ctx context.Context, store *repo_model.Repository, prID, mergerID int64, refs []git.RefName) {
	if !slices.ContainsFunc(refs, func(r git.RefName) bool { return r.IsBranch() && r.BranchName() == store.DefaultBranch }) {
		return
	}
	pr, err := issues_model.GetPullRequestByID(ctx, prID)
	if err != nil || pr.BaseRepoID != store.ID || pr.BaseBranch != store.DefaultBranch {
		return
	}
	merger, err := user_model.GetUserByID(ctx, mergerID)
	if err != nil {
		merger = nil
	}
	if err := syncStartRules(ctx, store, TriggerChangeBy{Doer: merger}, false, pr); err != nil {
		log.Error("%s start rules of %s on merging #%d: %v", logPrefix, store.FullName(), pr.Index, err)
	}
}

// syncStartRules is SyncStartRules; merging is the pull request the push being handled merges, nil when not known.
func syncStartRules(ctx context.Context, store *repo_model.Repository, by TriggerChangeBy, heal bool, merging *issues_model.PullRequest) error {
	if store.IsEmpty {
		return nil
	}
	code, runsHereOnly, err := startRuleHome(ctx, store)
	if err != nil || code == nil {
		return err
	}
	release, err := startRulesLock(ctx, store.ID)
	if err != nil {
		return err
	}
	defer release()
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, store)
	if err != nil {
		return err
	}
	defer closer.Close()
	commit, err := gitRepo.GetBranchCommit(ctx, store.DefaultBranch)
	if git.IsErrNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	head := commit.ID.String()
	synced, err := anorak_model.StartRulesCommit(ctx, store.ID)
	if err != nil || synced == head {
		return err
	}

	rules, complete, err := readStartRules(ctx, gitRepo, commit)
	if err != nil {
		return err
	}
	renames := map[string]string{}
	if synced != "" {
		if _, err := gitRepo.GetCommit(ctx, synced); err == nil { // gone after a force push: no renames to follow
			tree, err := gitdiff.GetDiffTree(ctx, gitRepo, false, synced, head)
			if err != nil {
				return err
			}
			for _, f := range tree.Files {
				if f.Status == "renamed" {
					renames[f.BasePath] = f.HeadPath
				}
			}
		}
	}
	all, err := anorak_model.ListTriggers(ctx, code.ID)
	if err != nil {
		return err
	}
	var owned, others []*anorak_model.Trigger
	for _, t := range all {
		if t.IsFileOwned() && t.CIRepoID == store.ID {
			owned = append(owned, t)
		} else if !runsHereOnly { // a pipeline repo's other triggers never run: they block nothing and post no status
			others = append(others, t)
		}
	}
	homeRules(rules, runsHereOnly, ownedPaths(owned, renames))
	plan := planStartRules(store, rules, complete, owned, others, renames)

	by.fromFile = true
	if by.Doer == nil || heal { // the history names the Actions user; a cross-repo workflow_run waits for a person
		by.Doer, by.nobody = user_model.NewActionsUser(), true
	}
	for _, t := range plan.Gone {
		if err := deleteTrigger(ctx, code, by, t.ID, optional.None[int64]()); err != nil && !errors.Is(err, util.ErrNotExist) {
			return err
		}
	}
	moveTask := util.Iif[int64](runsHereOnly, 0, -1) // looked up once a row is made; a shared pipeline repo has no move
	write := func(p string) error {
		opts := startRuleOptions(store, p, plan.Rules[p])
		if row := plan.Rows[p]; row != nil {
			opts.Version = row.Version
			_, err := updateTrigger(ctx, code, by, row.ID, opts, true)
			if errors.Is(err, ErrTriggerChanged) || errors.Is(err, util.ErrNotExist) {
				return nil // a person's change landed meanwhile, which the next sync of the file brings back in line
			}
			return err
		}
		if moveTask < 0 {
			if moveTask, err = moveTaskOfMerge(ctx, code, store, head, merging); err != nil {
				return err
			}
		}
		newBy := by
		if moveTask > 0 { // on with the move task's pull request in the code repo, so nothing runs twice
			newBy.AgentTask = moveTask
		}
		opts.Enabled = moveTask == 0
		t, err := CreateTrigger(ctx, code, newBy, opts)
		if err == nil {
			plan.Rows[p] = t
		}
		return err
	}
	var pending []string
	for p, rule := range plan.Rules {
		if rule.Starts() && plan.Blocked[p] == "" {
			pending = append(pending, p)
		}
	}
	slices.Sort(pending)
	refused := map[string]pipeline.FieldErrors{}
	for range 2 { // again for the rules that wait for one the first pass made
		clear(refused)
		for _, p := range pending {
			err := write(p)
			if errs, ok := errors.AsType[pipeline.FieldErrors](err); ok {
				refused[p] = errs
			} else if err != nil {
				return err
			}
		}
		if len(refused) == 0 || len(refused) == len(pending) {
			break
		}
		pending = slices.DeleteFunc(pending, func(p string) bool { return refused[p] == nil })
	}
	for p, errs := range refused {
		log.Info("%s start rule of %s in %s not applied: %v", logPrefix, p, store.FullName(), errs)
	}
	if heal && len(refused) > 0 {
		return nil // the refusal may depend on who: the next move of production, by a person, decides
	}
	return anorak_model.SetStartRulesCommit(ctx, store.ID, head)
}

// moveTaskOfMerge is the index of the code repo's open workflow-move task when head is the merge of that task's pipeline
// pull request into the store, else 0: merging is it while its merge is pushed, else the database says it merged at head.
func moveTaskOfMerge(ctx context.Context, code, store *repo_model.Repository, head string, merging *issues_model.PullRequest) (int64, error) {
	move, err := anorak_model.GetWorkflowMove(ctx, code.ID)
	if err != nil {
		return 0, err
	}
	task, open, err := openMoveTask(ctx, code.ID, move.TaskIndex)
	if err != nil || !open {
		return 0, err
	}
	branch, has, err := anorak_model.GetAgentCIBranch(ctx, task.ID, store.ID)
	if err != nil || !has {
		return 0, err
	}
	if merging != nil {
		return util.Iif(merging.HeadRepoID == store.ID && merging.HeadBranch == branch.Branch, task.Index, 0), nil
	}
	pr, err := latestPullFrom(ctx, store.ID, branch.Branch, store.ID)
	if err != nil || pr == nil {
		return 0, err
	}
	if pr.ID != branch.PullID && branch.PullID != 0 {
		if pr, err = issues_model.GetPullRequestByID(ctx, branch.PullID); err != nil {
			return 0, err
		}
	}
	if pr.HasMerged && pr.MergedCommitID == head {
		return task.Index, nil
	}
	return 0, nil
}

// latestPullFrom is the newest pull request from headRepoID's branch into baseRepoID, nil with none.
func latestPullFrom(ctx context.Context, headRepoID int64, branch string, baseRepoID int64) (*issues_model.PullRequest, error) {
	pr := new(issues_model.PullRequest)
	has, err := db.GetEngine(ctx).Where("head_repo_id = ? AND head_branch = ? AND base_repo_id = ? AND flow = ?", headRepoID, branch, baseRepoID, issues_model.PullRequestFlowGithub).
		OrderBy("id DESC").Get(pr)
	if err != nil || !has {
		return nil, err
	}
	return pr, nil
}

// ReadStartRules reads the start rule of every pipeline file of a store at a commit, by path, as the file list shows
// them; in an own store a runs-here one has its note.
func ReadStartRules(ctx context.Context, store *repo_model.Repository, commitSHA string) (map[string]*StartRule, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, store)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, commitSHA)
	if err != nil {
		return nil, err
	}
	rules, _, err := readStartRules(ctx, gitRepo, commit)
	if err != nil {
		return nil, err
	}
	if _, runsHereOnly, err := startRuleHome(ctx, store); err != nil {
		return nil, err
	} else if !runsHereOnly {
		homeRules(rules, false, nil)
	}
	return rules, nil
}
