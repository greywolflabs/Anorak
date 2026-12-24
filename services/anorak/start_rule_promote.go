// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/util"
)

// ProposalStartsOn is what Promote changes in what starts a repository's own pipeline: event types added, removed and
// changed, and the events after it, which the page names.
type ProposalStartsOn struct {
	Added    []string                    `json:"added"`
	Removed  []string                    `json:"removed"`
	Changed  []string                    `json:"changed"`
	Events   []*anorak_model.EventConfig `json:"events"`              // after the promote
	Summary  string                      `json:"summary,omitempty"`   // the page's one line for Events
	NextPush string                      `json:"next_push,omitempty"` // the code repo's default branch, when its next push runs it
	RunsHere string                      `json:"runs_here,omitempty"` // in a shared pipeline repo: "on" or "off" when Promote turns runs-here so
}

// ProposalStartsIn is what a change does to what starts a pipeline in the code repositories linking its pipeline
// repository that the person can read: its file's rule before and after, the same in each of them.
type ProposalStartsIn struct {
	Repos   []ProposalStartsInRepo      `json:"repos"`
	Added   []string                    `json:"added"`
	Removed []string                    `json:"removed"`
	Changed []string                    `json:"changed"`
	Events  []*anorak_model.EventConfig `json:"events"`
	Summary string                      `json:"summary,omitempty"`
	Stops   bool                        `json:"stops,omitempty"` // deleted or moved away: Repos are where it starts now
}

// ProposalStartsInRepo is a code repository a pipeline starts in after a change.
type ProposalStartsInRepo struct {
	Repo     string `json:"repo"`
	On       bool   `json:"on"`                  // its start rule there is on, which that repository's admins switch
	NextPush string `json:"next_push,omitempty"` // the repository's default branch, when its next push runs it
}

// startRulesOutcome is what a change does to what starts its pipelines, by path: in the pipeline repository itself and
// in the code repositories linking it.
type startRulesOutcome struct {
	on map[string]*ProposalStartsOn
	in map[string]*ProposalStartsIn
}

// draftStartRules checks the start rules a draft brings, read at the draft's head as the sync would read production
// after the promote; see startRulesCheck.
func draftStartRules(ctx context.Context, doer *user_model.User, store *repo_model.Repository, d *Draft) (startRulesOutcome, []ProposalFinding, error) {
	if is, err := anorak_model.IsPipelineRepo(ctx, store.ID); err != nil || !is {
		return startRulesOutcome{}, nil, err
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, store)
	if err != nil {
		return startRulesOutcome{}, nil, err
	}
	defer closer.Close()
	read := func(sha string) (map[string]*StartRule, bool, error) {
		commit, err := gitRepo.GetCommit(ctx, sha)
		if err != nil {
			return nil, false, err
		}
		return readStartRules(ctx, gitRepo, commit)
	}
	before, _, err := read(d.Base)
	if err != nil {
		return startRulesOutcome{}, nil, err
	}
	after, complete, err := read(d.Head)
	if err != nil {
		return startRulesOutcome{}, nil, err
	}
	return startRulesCheck(ctx, doer, store, gitRepo, before, after, complete, d.Changes)
}

// startRulesCheck checks the rules before and after a change to store's production in every repository they make rows
// in, as the sync will write them: store itself for its runs-here rules (Starts on), and each code repository linking
// it that doer can read (Starts in). complete is false when after holds only the first files read. A rule that can't
// be used in one of them is a finding of its file, naming the repository: a status another pipeline there posts, a
// workflow_run waiting for a pipeline nobody there posts, or one of another repository doer can't read. Linking
// repositories doer can't read aren't checked, so nothing of theirs shows. It answers what starts each changed
// pipeline file and what changes in it, unless nothing starts it before or after. A file whose rule the change leaves as
// it was, such as one whose cards only moved, keeps the problems it already had without holding the change up.
func startRulesCheck(ctx context.Context, doer *user_model.User, store *repo_model.Repository, gitRepo *git.Repository, before, after map[string]*StartRule, complete bool, changes []DraftChange) (startRulesOutcome, []ProposalFinding, error) {
	out, findings, err := checkStartRules(ctx, doer, store, gitRepo, before, after, complete, changes)
	if err != nil || len(findings) == 0 {
		return out, findings, err
	}
	var same []DraftChange
	now := map[string]string{} // a same rule's path before the change to its path after
	for _, c := range changes {
		from := cmp.Or(c.From, c.Path)
		if c.Op != "delete" && before[from] != nil && after[c.Path] != nil && reflect.DeepEqual(before[from], after[c.Path]) {
			same = append(same, DraftChange{Path: from, Op: "update"})
			now[from] = c.Path
		}
	}
	if len(same) == 0 {
		return out, findings, nil
	}
	_, had, err := checkStartRules(ctx, doer, store, gitRepo, before, before, complete, same)
	if err != nil {
		return out, nil, err
	}
	old := map[ProposalFinding]bool{}
	for _, f := range had {
		f.File = now[f.File]
		old[f] = true
	}
	return out, slices.DeleteFunc(findings, func(f ProposalFinding) bool { return old[f] }), nil
}

// checkStartRules is startRulesCheck's check, with every problem of a changed file's rule.
func checkStartRules(ctx context.Context, doer *user_model.User, store *repo_model.Repository, gitRepo *git.Repository, before, after map[string]*StartRule, complete bool, changes []DraftChange) (startRulesOutcome, []ProposalFinding, error) {
	then := map[string]string{}
	for _, c := range changes {
		if c.Op == "rename" {
			then[c.From] = c.Path
		}
	}
	chains := &chainCheck{doer: doer, has: map[string]bool{}}
	out := startRulesOutcome{on: map[string]*ProposalStartsOn{}, in: map[string]*ProposalStartsIn{}}
	var findings []ProposalFinding
	seen := map[ProposalFinding]bool{}
	add := func(f ProposalFinding) {
		if !seen[f] {
			seen[f] = true
			findings = append(findings, f)
		}
	}
	production, err := gitRepo.GetBranchCommitID(ctx, store.DefaultBranch)
	if err != nil && !git.IsErrNotExist(err) { // none yet: no renames to follow
		return out, nil, err
	}

	linked, err := readableLinkingRepos(ctx, doer, store)
	if err != nil {
		return out, nil, err
	}
	ids := make([]int64, 0, len(linked))
	for _, d := range linked {
		ids = append(ids, d.repo.ID)
	}
	triggers, err := anorak_model.ListTriggersOfRepos(ctx, ids)
	if err != nil {
		return out, nil, err
	}
	plans := make([]*rulesIn, len(linked))
	planned := map[string]map[string]bool{} // the pipelines of each linking repository after the change, by lower-case name
	for i, d := range linked {              // first, as the sync writes them before the pipeline repository's own rows
		renames, err := pairRenames(ctx, gitRepo, d.synced, production, then)
		if err != nil {
			return out, nil, err
		}
		if plans[i], err = checkRulesIn(store, d.repo, false, triggers[d.repo.ID], after, complete, renames, func(r *StartRule) ([]string, error) {
			return chains.problems(ctx, d.repo, r, nil)
		}); err != nil {
			return out, nil, err
		}
		planned[strings.ToLower(d.repo.FullName())] = plans[i].names
	}

	own, err := anorak_model.ListTriggers(ctx, store.ID)
	if err != nil {
		return out, nil, err
	}
	state, err := anorak_model.GetLinkSync(ctx, store.ID, store.ID)
	if err != nil {
		return out, nil, err
	}
	renames, err := pairRenames(ctx, gitRepo, state.Commit, production, then)
	if err != nil {
		return out, nil, err
	}
	startOff, err := anorak_model.RunsHereStartsOff(ctx, store.ID)
	if err != nil {
		return out, nil, err
	}
	home, err := checkRulesIn(store, store, true, own, after, complete, renames, func(r *StartRule) ([]string, error) {
		return chains.problems(ctx, store, r, planned)
	})
	if err != nil {
		return out, nil, err
	}
	for _, c := range changes {
		rule, ok := after[c.Path]
		if !ok || c.Op == "delete" {
			continue
		}
		if r := home.Rules[c.Path]; r != nil {
			rule = r // with the problems it has here
		}
		prev, hadPrev := before[cmp.Or(c.From, c.Path)]
		wasHere := hadPrev && prev.RunsHere
		if !rule.RunsHere && !(wasHere && len(rule.Problems) > 0) {
			if wasHere {
				out.on[c.Path] = &ProposalStartsOn{Added: []string{}, Removed: startEventTypes(prev.Events), Changed: []string{}, Events: []*anorak_model.EventConfig{}, RunsHere: "off"}
			}
			continue
		}
		for _, problem := range rule.Problems {
			add(ProposalFinding{File: c.Path, Field: "starts_on", Message: problem})
		}
		var old []*anorak_model.EventConfig
		if wasHere && len(prev.Problems) == 0 {
			old = prev.Events
		}
		s := startsOnChange(old, rule.Events)
		if !wasHere {
			s.RunsHere = "on"
		}
		if len(s.Added) == 0 && len(s.Removed) == 0 && len(s.Changed) == 0 && s.RunsHere == "" && len(rule.Events) == 0 {
			continue // a rule-less file keeps the trigger lines that say who calls it
		}
		if row := home.Rows[c.Path]; ((row == nil && !startOff) || (row != nil && row.Enabled)) && pushesTo(rule.Events, store.DefaultBranch) {
			s.NextPush = store.DefaultBranch // the sync keeps a row's On, and makes a new one on unless a conversion starts them off
		}
		out.on[c.Path] = s
	}

	where := map[ProposalFinding][]string{} // a problem only a repository's rows bring, to the repositories it is in
	var order []ProposalFinding
	for i, d := range linked {
		plan := plans[i]
		for _, c := range changes {
			prev, hadPrev := before[cmp.Or(c.From, c.Path)]
			if _, ok := after[c.Path]; !ok || c.Op == "delete" {
				if !hadPrev {
					continue
				}
				for _, t := range plan.Gone { // it starts there now, and won't
					if t.Enabled && cmp.Or(plan.renames[t.File], t.File) == c.Path {
						s := startsInFor(out.in, c.Path, nil, nil)
						s.Removed, s.Stops = startEventTypes(prev.Events), true
						s.Repos = append(s.Repos, ProposalStartsInRepo{Repo: d.repo.FullName(), On: true})
					}
				}
				continue
			}
			rule := plan.Rules[c.Path]
			for i, problem := range rule.Problems {
				f := ProposalFinding{File: c.Path, Field: "starts_on", Message: problem}
				if i < plan.shared[c.Path] { // the file's own, or another repository's: the same in every repository
					add(f)
					continue
				}
				if where[f] == nil {
					order = append(order, f)
				}
				where[f] = append(where[f], d.repo.FullName())
			}
			if len(rule.Problems) > 0 || plan.Blocked[c.Path] != "" {
				continue // no row it starts by; a use by hand of the same file runs it there instead
			}
			var old []*anorak_model.EventConfig
			if hadPrev && len(prev.Problems) == 0 {
				old = prev.Events
			}
			if len(old) == 0 && len(rule.Events) == 0 {
				continue // a rule-less file keeps the trigger lines that say who calls it
			}
			s := startsInFor(out.in, c.Path, old, rule.Events)
			row := plan.Rows[c.Path]
			r := ProposalStartsInRepo{Repo: d.repo.FullName(), On: row == nil || row.Enabled} // the sync keeps a row's On, and makes a new one on
			if r.On && pushesTo(rule.Events, d.repo.DefaultBranch) {
				r.NextPush = d.repo.DefaultBranch
			}
			s.Repos = append(s.Repos, r)
		}
	}
	for _, f := range order {
		f.Message = "in " + strings.Join(where[f], ", ") + ": " + f.Message
		add(f)
	}
	return out, findings, nil
}

// startsInFor is path's entry of in, made comparing the events before and after when it has none yet.
func startsInFor(in map[string]*ProposalStartsIn, path string, before, after []*anorak_model.EventConfig) *ProposalStartsIn {
	if s := in[path]; s != nil {
		return s
	}
	c := startsOnChange(before, after)
	s := &ProposalStartsIn{Repos: []ProposalStartsInRepo{}, Added: c.Added, Removed: c.Removed, Changed: c.Changed, Events: c.Events}
	in[path] = s
	return s
}

// pushesTo reports whether a push to branch starts a pipeline with these events.
func pushesTo(events []*anorak_model.EventConfig, branch string) bool {
	return slices.ContainsFunc(events, func(ev *anorak_model.EventConfig) bool {
		return ev.Type == "push" && matchRefFilters(ev, git.RefNameFromBranch(branch))
	})
}

// rulesIn is what the rules after a change become in one repository.
type rulesIn struct {
	*startRulePlan
	renames map[string]string
	shared  map[string]int  // by path, how many of its first problems aren't this repository's own
	names   map[string]bool // the pipelines it has after the change
}

// checkRulesIn matches the rules after a change with code's rows as the sync will, on copies of the rules: code is
// store itself (runsHereOnly) or a repository linking it, all its triggers, and renames the paths its rows move to;
// cross is a rule's problems with pipelines of other repositories. A rule gets the problems it has there: its status
// another pipeline posts, or a workflow_run waiting for a pipeline that won't have a row: one refused, or one waiting
// for it in turn.
func checkRulesIn(store, code *repo_model.Repository, runsHereOnly bool, all []*anorak_model.Trigger, after map[string]*StartRule, complete bool, renames map[string]string, cross func(*StartRule) ([]string, error)) (*rulesIn, error) {
	var owned, others []*anorak_model.Trigger
	for _, t := range all {
		if t.IsFileOwned() && t.CIRepoID == store.ID {
			owned = append(owned, t)
		} else if !runsHereOnly { // a pipeline repo's other triggers never run: they block nothing and post no status
			others = append(others, t)
		}
	}
	live := make(map[string]*StartRule, len(after))
	for p, r := range after {
		c := *r
		c.Problems = slices.Clone(r.Problems)
		live[p] = &c
	}
	homeRules(live, runsHereOnly, ownedPaths(owned, renames))
	in := &rulesIn{startRulePlan: planStartRules(store, live, complete, owned, others, renames), renames: renames, shared: map[string]int{}}
	paths := slices.Sorted(maps.Keys(in.Rules))
	for _, p := range paths {
		rule := in.Rules[p]
		in.shared[p] = len(after[p].Problems) // the file's own; a status taken here comes after them
		if rule.HasRow() && in.Blocked[p] == "" {
			problems, err := cross(rule)
			if err != nil {
				return nil, err
			}
			rule.Problems = append(rule.Problems, problems...)
			in.shared[p] += len(problems)
		}
	}
	in.names = map[string]bool{} // as the sync makes rows: from the triggers it keeps, each rule once all it waits for has one
	for _, t := range others {
		in.names[t.Name] = true
	}
	for _, t := range owned {
		if !slices.Contains(in.Gone, t) {
			in.names[t.Name] = true
		}
	}
	waits := map[string][]string{}
	for _, p := range paths {
		rule := in.Rules[p]
		if !rule.HasRow() || in.Blocked[p] != "" {
			continue
		}
		waits[p] = []string{}
		for _, ev := range rule.Events {
			for _, name := range ev.Triggers {
				if repo, n, err := ParseChainSource(name); err == nil && (repo == "" || strings.EqualFold(repo, code.FullName())) {
					waits[p] = append(waits[p], n)
				}
			}
		}
	}
	for made := true; made; {
		made = false
		for _, p := range paths {
			rule, ns := in.Rules[p], waits[p]
			if ns == nil || !rule.HasRow() || slices.ContainsFunc(ns, func(n string) bool { return n == rule.Name || !in.names[n] }) {
				continue
			}
			if row := in.Rows[p]; row != nil && row.Name != rule.Name {
				delete(in.names, row.Name) // renamed: what waits for the old name later in the pass finds nothing
			}
			in.names[rule.Name], made = true, true
			delete(waits, p)
		}
	}
	for _, p := range paths {
		for _, n := range waits[p] {
			if rule := in.Rules[p]; n == rule.Name || !in.names[n] {
				rule.Problems = append(rule.Problems, "on: workflow_run waits for "+n+", which no pipeline of this repository posts")
			}
		}
	}
	return in, nil
}

// chainCheck checks the workflow_run sources of other repositories than a rule's own, as doer, once per name: what
// doer can't read is one message with a missing repository or pipeline, so private names don't leak.
type chainCheck struct {
	doer *user_model.User
	has  map[string]bool
}

// problems are rule's in code; planned has the pipelines readable repositories will have, by lower-case name.
func (c *chainCheck) problems(ctx context.Context, code *repo_model.Repository, rule *StartRule, planned map[string]map[string]bool) ([]string, error) {
	var problems []string
	for _, ev := range rule.Events {
		for _, name := range ev.Triggers {
			repo, n, err := ParseChainSource(name)
			if err != nil || repo == "" || strings.EqualFold(repo, code.FullName()) {
				continue
			}
			has, ok := planned[strings.ToLower(repo)][n], planned[strings.ToLower(repo)] != nil
			if !ok {
				if has, ok = c.has[name]; !ok {
					source, err := readableChainRepo(ctx, c.doer, repo)
					if err != nil && !errors.Is(err, util.ErrNotExist) {
						return nil, err
					}
					if err == nil {
						if has, err = anorak_model.HasTriggerNamed(ctx, source.ID, n); err != nil {
							return nil, err
						}
					}
					c.has[name] = has
				}
			}
			if !has {
				problems = append(problems, "on: workflow_run waits for "+name+", which no pipeline you can read posts")
			}
		}
	}
	return problems, nil
}

// linkingRepo is a code repository linking a pipeline repository, and the commit its rows were last brought in line at.
type linkingRepo struct {
	repo   *repo_model.Repository
	synced string
}

// readableLinkingRepos are the repositories store's start rules make rows in that link it, which doer can read and
// which aren't archived, by name: none while its conversion is pending, as the sync makes none.
func readableLinkingRepos(ctx context.Context, doer *user_model.User, store *repo_model.Repository) ([]linkingRepo, error) {
	dests, err := startRuleDests(ctx, store)
	if err != nil {
		return nil, err
	}
	var out []linkingRepo
	for _, d := range dests {
		if d.runsHereOnly || d.repo.IsArchived {
			continue
		}
		if ok, err := canReadCode(ctx, d.repo, doer); err != nil {
			return nil, err
		} else if !ok {
			continue
		}
		state, err := anorak_model.GetLinkSync(ctx, store.ID, d.repo.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, linkingRepo{repo: d.repo, synced: state.Commit})
	}
	slices.SortFunc(out, func(a, b linkingRepo) int { return strings.Compare(a.repo.FullName(), b.repo.FullName()) })
	return out, nil
}

// startEventTypes are the events' types, in order.
func startEventTypes(events []*anorak_model.EventConfig) []string {
	types := make([]string, 0, len(events))
	for _, e := range events {
		types = append(types, e.Type)
	}
	return types
}

// startsOnChange compares the events before and after by type.
func startsOnChange(before, after []*anorak_model.EventConfig) *ProposalStartsOn {
	s := &ProposalStartsOn{Added: []string{}, Removed: []string{}, Changed: []string{}, Events: after}
	if s.Events == nil {
		s.Events = []*anorak_model.EventConfig{}
	}
	find := func(list []*anorak_model.EventConfig, t string) *anorak_model.EventConfig {
		if i := slices.IndexFunc(list, func(e *anorak_model.EventConfig) bool { return e.Type == t }); i >= 0 {
			return list[i]
		}
		return nil
	}
	for _, ev := range after {
		prev := find(before, ev.Type)
		if prev == nil {
			s.Added = append(s.Added, ev.Type)
			continue
		}
		a, _ := json.Marshal(prev)
		b, _ := json.Marshal(ev)
		if string(a) != string(b) {
			s.Changed = append(s.Changed, ev.Type)
		}
	}
	for _, ev := range before {
		if find(after, ev.Type) == nil {
			s.Removed = append(s.Removed, ev.Type)
		}
	}
	return s
}
