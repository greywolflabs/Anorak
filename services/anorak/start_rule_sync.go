// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/anorak/putlive"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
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
		_, ok := rules[p]
		if !ok && !complete {
			continue
		}
		if !ok || plan.Rows[p] != nil {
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
		if !rule.HasRow() {
			continue
		}
		if plan.Rows[p] == nil { // a use by hand of the same file is no problem, even under the same name: it runs the file
			if i := slices.IndexFunc(others, func(t *anorak_model.Trigger) bool { return blocksFile(t, store) == p }); i >= 0 {
				plan.Blocked[p] = others[i].Name
				if _, ok := taken[rule.Name]; !ok {
					taken[rule.Name] = p
				}
				continue
			}
		}
		if who, ok := taken[rule.Name]; ok {
			rule.Problems = append(rule.Problems, fmt.Sprintf("%s already posts anorak/%s: set another anorak.status", who, rule.Name))
			continue
		}
		taken[rule.Name] = p
	}
	return plan
}

// FollowsProduction reports whether t runs its pipeline repository's live version: production's newest commit.
func FollowsProduction(t *anorak_model.Trigger, ciRepo *repo_model.Repository) bool {
	return t.CIRefType == anorak_model.CIRefBranch && (t.CIRef == "" || t.CIRef == ciRepo.DefaultBranch)
}

// startRuleOptions are the trigger fields of a pipeline file's start rule: its pipeline repository's production, the settings'
// defaults.
func startRuleOptions(store *repo_model.Repository, p string, rule *StartRule) TriggerOptions {
	return TriggerOptions{
		Name: rule.Name, CIRepoID: store.ID, CIRefType: anorak_model.CIRefBranch, Pipelines: p, Params: map[string]any{},
		Events: rule.RowEvents(), CancelOlder: rule.CancelOlder, File: p,
	}
}

// homeRules keeps the rules a home runs. In a shared pipeline repository those are its runs-here rules, as there on:
// is otherwise only what a repository using the file gets suggested; a rule that can't be read stays when keep has its
// row, which keeps its last good rule.
func homeRules(rules map[string]*StartRule, runsHereOnly bool, keep map[string]bool) {
	for p, r := range rules {
		if runsHereOnly && !r.RunsHere && (len(r.Problems) == 0 || !keep[p]) {
			delete(rules, p)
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

// startRulesVersion is the version of the sync's rules: a pair synced under an older one is brought in line again at
// the same commit. 2: a row for every pipeline file, also without events.
const startRulesVersion = 2

// SyncStartRules brings the trigger rows of a pipeline repository's pipelines in line with the files on its production
// branch, in every repository they start in: each code repository that links it, and the pipeline repository itself
// for its runs-here rules. A row per file, made, updated or removed, each in its own transaction. by is who moved
// production; heal, a page load making up for a missed move, which may not judge what depends on who. Each repository
// remembers the commit once all its rows are written, so a failure is tried again by the next move, page load or the
// periodic check, and one repository's failure doesn't hold back the others.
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

// startRuleDest is a repository a pipeline repository's start rules make rows in.
type startRuleDest struct {
	repo         *repo_model.Repository
	runsHereOnly bool  // the pipeline repo itself, which runs only its runs-here rules
	linkedBy     int64 // who linked it, whose access its rows are checked with; 0 (a converted store's link) checks the mover
}

// startRuleDests are the repositories store's start rules make rows in: the code repos linking it that may still use
// it, and store itself.
func startRuleDests(ctx context.Context, store *repo_model.Repository) ([]startRuleDest, error) {
	is, err := anorak_model.IsPipelineRepo(ctx, store.ID)
	if err != nil || !is {
		return nil, err
	}
	if pending, err := putlive.Pending(ctx, store.ID); err != nil || pending { // its conversion writes its rows first
		return nil, err
	}
	links, err := anorak_model.ListCILinkUsers(ctx, store.ID)
	if err != nil {
		return nil, err
	}
	var dests []startRuleDest
	for _, linking := range links {
		l := &anorak_model.CILink{}
		if _, err := db.GetEngine(ctx).Where("repo_id = ? AND ci_repo_id = ?", linking.ID, store.ID).Get(l); err != nil {
			return nil, err
		}
		dests = append(dests, startRuleDest{repo: linking, linkedBy: l.CreatedBy})
	}
	return append(dests, startRuleDest{repo: store, runsHereOnly: true}), nil
}

// syncStartRules is SyncStartRules; merging is the pull request the push being handled merges, nil when not known.
func syncStartRules(ctx context.Context, store *repo_model.Repository, by TriggerChangeBy, heal bool, merging *issues_model.PullRequest) error {
	if store.IsEmpty {
		return nil
	}
	release, err := startRulesLock(ctx, store.ID)
	if err != nil {
		return err
	}
	defer release()
	dests, err := startRuleDests(ctx, store)
	if err != nil || len(dests) == 0 {
		return err
	}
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
	s := &startRuleSync{store: store, gitRepo: gitRepo, commit: commit, head: commit.ID.String(), merging: merging}
	var errs []error
	for _, d := range dests {
		if err := s.syncDest(ctx, d, by, heal); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", d.repo.FullName(), err))
		}
	}
	return errors.Join(errs...)
}

// startRuleSync brings one pipeline repository's production commit into the repositories its rules make rows in.
type startRuleSync struct {
	store    *repo_model.Repository
	gitRepo  *git.Repository
	commit   *git.Commit
	head     string
	merging  *issues_model.PullRequest
	rules    map[string]*StartRule // read once, copied for each repository
	complete bool
}

// syncDest brings d's rows in line under the pair's lock, and records how far it got.
func (s *startRuleSync) syncDest(ctx context.Context, d startRuleDest, by TriggerChangeBy, heal bool) error {
	if !d.runsHereOnly {
		release, err := globallock.Lock(ctx, ciLinkLockKey(d.repo.ID, s.store.ID))
		if err != nil {
			return err
		}
		defer release()
		if linked, err := anorak_model.HasCILink(ctx, d.repo.ID, s.store.ID); err != nil || !linked {
			return err // unlinked meanwhile: the unlink removed its rows
		}
	}
	state, err := anorak_model.GetLinkSync(ctx, s.store.ID, d.repo.ID)
	if err != nil || state.Commit == s.head && state.Version == startRulesVersion && state.Error == "" {
		return err
	}
	if state.ID == 0 { // made before writing, so a forget meanwhile has a row to count on
		if err := anorak_model.SetLinkSync(ctx, state); err != nil {
			return err
		}
	}
	result, err := s.writeDest(ctx, d, by, heal, state.Commit)
	if err != nil {
		state.Version, state.Error = 0, err.Error() // the commit stays, to follow renames from
		if err2 := anorak_model.SetLinkSync(ctx, state); err2 != nil {
			log.Error("%s record the failed start rules of %s in %s: %v", logPrefix, s.store.FullName(), d.repo.FullName(), err2)
		}
		return err
	}
	state.Commit, state.Version, state.Error = s.head, startRulesVersion, ""
	if result.waitsForPerson { // page loads try again, the periodic check doesn't: it can't decide either
		state.Error = errWaitsForPerson
	}
	if result.changed {
		state.Version = 0
	}
	return anorak_model.SetLinkSync(ctx, state)
}

// blocksFile is the file of store a by-hand use t runs on its own following production, which keeps that file's linked
// row from being made; "" for any other trigger.
func blocksFile(t *anorak_model.Trigger, store *repo_model.Repository) string {
	if t.IsFileOwned() || t.CIRepoID != store.ID || !FollowsProduction(t, store) || len(t.Stages) != 1 || len(t.Stages[0]) != 1 {
		return ""
	}
	return t.Stages[0][0]
}

// errWaitsForPerson is the state of a pair whose heal left start rules that may depend on who moves production.
const errWaitsForPerson = "some start rules wait for the next save by a person"

// destBy is who d's rows are written as: a linked repository's linker while they are still its admin, else nobody,
// never the person who saved in the pipeline repository, who may not even read it. A converted store's link (linkedBy
// 0) and the pipeline repo itself keep the mover, nobody on a heal.
func destBy(ctx context.Context, d startRuleDest, by TriggerChangeBy, heal bool) (_ TriggerChangeBy, moverDecides bool, _ error) {
	by.fromFile = true
	if d.linkedBy == 0 {
		if by.Doer == nil || heal { // the history names the Actions user; a cross-repo workflow_run waits for a person
			by.Doer, by.nobody = user_model.NewActionsUser(), true
		}
		return by, true, nil
	}
	by.Doer, by.nobody = user_model.NewActionsUser(), true
	linker, err := user_model.GetUserByID(ctx, d.linkedBy)
	if user_model.IsErrUserNotExist(err) {
		return by, false, nil
	} else if err != nil {
		return by, false, err
	}
	perm, err := access_model.GetIndividualUserRepoPermission(ctx, d.repo, linker)
	if err != nil {
		return by, false, err
	}
	if linker.IsActive && !linker.ProhibitLogin && perm.IsAdmin() {
		by.Doer, by.nobody = linker, false
	}
	return by, false, nil
}

// readRules reads the rules at head once.
func (s *startRuleSync) readRules(ctx context.Context) (map[string]*StartRule, error) {
	if s.rules == nil {
		rules, complete, err := readStartRules(ctx, s.gitRepo, s.commit)
		if err != nil {
			return nil, err
		}
		s.rules, s.complete = rules, complete
	}
	out := make(map[string]*StartRule, len(s.rules))
	for p, r := range s.rules { // homeRules and planStartRules change them, for this repository only
		c := *r
		c.Events, c.Notes, c.Problems = slices.Clone(r.Events), slices.Clone(r.Notes), slices.Clone(r.Problems)
		out[p] = &c
	}
	return out, nil
}

// writeDest writes d's rows from the rules at head; synced is the commit d last matched.
func (s *startRuleSync) writeDest(ctx context.Context, d startRuleDest, by TriggerChangeBy, heal bool, synced string) (_ destResult, _ error) {
	rules, err := s.readRules(ctx)
	if err != nil {
		return destResult{}, err
	}
	renames, err := pairRenames(ctx, s.gitRepo, synced, s.head, nil)
	if err != nil {
		return destResult{}, err
	}
	code, store := d.repo, s.store
	all, err := anorak_model.ListTriggers(ctx, code.ID)
	if err != nil {
		return destResult{}, err
	}
	var owned, others []*anorak_model.Trigger
	for _, t := range all {
		if t.IsFileOwned() && t.CIRepoID == store.ID {
			owned = append(owned, t)
		} else if !d.runsHereOnly { // a pipeline repo's other triggers never run: they block nothing and post no status
			others = append(others, t)
		}
	}
	homeRules(rules, d.runsHereOnly, ownedPaths(owned, renames))
	plan := planStartRules(store, rules, s.complete, owned, others, renames)

	by, moverDecides, err := destBy(ctx, d, by, heal)
	if err != nil {
		return destResult{}, err
	}
	startOff := false // a converted store's runs-here rules, which it ignored, start off
	if d.runsHereOnly && code.ID == store.ID {
		if startOff, err = anorak_model.RunsHereStartsOff(ctx, store.ID); err != nil {
			return destResult{}, err
		}
	}
	freed := len(plan.Gone) > 0 // a name another pipeline repo's file waits for may be free now
	for _, t := range plan.Gone {
		if err := deleteTrigger(ctx, code, by, t.ID, optional.None[int64]()); err != nil && !errors.Is(err, util.ErrNotExist) {
			return destResult{}, err
		}
	}
	changed := false
	moveTask := util.Iif[int64](d.runsHereOnly, 0, -1) // looked up once a row is made; a shared pipeline repo has no move
	write := func(p string) error {
		opts := startRuleOptions(store, p, plan.Rules[p])
		if row := plan.Rows[p]; row != nil {
			opts.Version = row.Version
			freed = freed || row.Name != opts.Name
			_, err := updateTrigger(ctx, code, by, row.ID, opts, true)
			if errors.Is(err, ErrTriggerChanged) || errors.Is(err, util.ErrNotExist) {
				changed = true // a person's change landed meanwhile: the pair stays stale, so the periodic check retries
				return nil
			}
			return err
		}
		if moveTask < 0 {
			if moveTask, err = moveTaskOfMerge(ctx, code, store, s.head, s.merging); err != nil {
				return err
			}
		}
		newBy := by
		if moveTask > 0 { // on with the move task's pull request in the code repo, so nothing runs twice
			newBy.AgentTask = moveTask
		}
		opts.Enabled = moveTask == 0 && !startOff
		t, err := CreateTrigger(ctx, code, newBy, opts)
		if err == nil {
			plan.Rows[p] = t
		}
		return err
	}
	var pending []string
	for p, rule := range plan.Rules {
		if rule.HasRow() && plan.Blocked[p] == "" {
			pending = append(pending, p)
		}
	}
	slices.Sort(pending)
	refused := map[string]pipeline.FieldErrors{}
	for { // again while a pass makes rows others wait for
		clear(refused)
		for _, p := range pending {
			err := write(p)
			if errs, ok := errors.AsType[pipeline.FieldErrors](err); ok {
				refused[p] = errs
			} else if err != nil {
				return destResult{}, err
			}
		}
		if len(refused) == 0 || len(refused) == len(pending) {
			break
		}
		pending = slices.DeleteFunc(pending, func(p string) bool { return refused[p] == nil })
	}
	for p, errs := range refused {
		log.Info("%s start rule of %s in %s for %s not applied: %v", logPrefix, p, store.FullName(), code.FullName(), errs)
	}
	if startOff && len(refused) == 0 { // a refused one is made later, and must start off too (nothing blocks runs-here rows)
		if err := anorak_model.ClearRunsHereStartOff(ctx, store.ID); err != nil {
			return destResult{}, err
		}
	}
	if freed {
		if err := anorak_model.ForgetOtherLinkSyncs(ctx, code.ID, store.ID); err != nil {
			log.Error("%s forget the start rules of %s: %v", logPrefix, code.FullName(), err)
		}
	}
	// a refusal on a heal may depend on who: the next move of production, by a person, decides
	return destResult{waitsForPerson: heal && moverDecides && len(refused) > 0, changed: changed}, nil
}

// pairRenames are the renames between a pair's rows, last brought in line at synced, and the files at head, then the
// ones a change on top of head makes (then).
func pairRenames(ctx context.Context, gitRepo *git.Repository, synced, head string, then map[string]string) (map[string]string, error) {
	renames := map[string]string{}
	if synced != "" && head != "" && synced != head {
		if _, err := gitRepo.GetCommit(ctx, synced); err == nil { // gone after a force push: no renames to follow
			tree, err := gitdiff.GetDiffTree(ctx, gitRepo, false, synced, head)
			if err != nil {
				return nil, err
			}
			for _, f := range tree.Files {
				if f.Status == "renamed" {
					renames[f.BasePath] = f.HeadPath
				}
			}
		}
	}
	for from, to := range renames {
		if p, ok := then[to]; ok {
			renames[from] = p
		}
	}
	for from, to := range then {
		if _, ok := renames[from]; !ok {
			renames[from] = to
		}
	}
	return renames, nil
}

// destResult is what writeDest left undone.
type destResult struct {
	waitsForPerson bool // some rules were refused on a heal
	changed        bool // a row changed under it, so it may not match yet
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

// ReadStartRules reads the start rule of every pipeline file of a pipeline repository at a commit, by path, as the file
// list shows them.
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
	return rules, nil
}
