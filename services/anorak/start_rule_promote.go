// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"maps"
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

// draftStartRules checks the start rules a draft brings to a repository's own store, read at the draft's head as the
// sync would read production after the promote: a rule that can't be used, or posts a status another pipeline posts,
// is a finding of its file, as is a workflow_run waiting for a pipeline no repository posts, or one of a repository the
// draft's owner can't read. It answers what starts each changed pipeline file and what changes in it, unless nothing
// starts it before or after; in a shared pipeline repo only for the files that run there, before or after.
func draftStartRules(ctx context.Context, owner *user_model.User, store *repo_model.Repository, d *Draft) (map[string]*ProposalStartsOn, []ProposalFinding, error) {
	code, runsHereOnly, err := startRuleHome(ctx, store)
	if err != nil || code == nil {
		return nil, nil, err
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, store)
	if err != nil {
		return nil, nil, err
	}
	defer closer.Close()
	read := func(sha string) (map[string]*StartRule, error) {
		commit, err := gitRepo.GetCommit(ctx, sha)
		if err != nil {
			return nil, err
		}
		rules, _, err := readStartRules(ctx, gitRepo, commit)
		return rules, err
	}
	before, err := read(d.Base)
	if err != nil {
		return nil, nil, err
	}
	after, err := read(d.Head)
	if err != nil {
		return nil, nil, err
	}
	return startRulesCheck(ctx, owner, store, code, runsHereOnly, before, after, d.Changes)
}

// startRulesCheck is draftStartRules on the rules before and after a change to the store's production.
func startRulesCheck(ctx context.Context, owner *user_model.User, store, code *repo_model.Repository, runsHereOnly bool, before, after map[string]*StartRule, changes []DraftChange) (map[string]*ProposalStartsOn, []ProposalFinding, error) {
	renames := map[string]string{}
	for _, c := range changes {
		if c.Op == "rename" {
			renames[c.From] = c.Path
		}
	}
	all, err := anorak_model.ListTriggers(ctx, code.ID)
	if err != nil {
		return nil, nil, err
	}
	var owned, others []*anorak_model.Trigger
	for _, t := range all {
		if t.IsFileOwned() && t.CIRepoID == store.ID {
			owned = append(owned, t)
		} else if !runsHereOnly { // a pipeline repo's other triggers never run: they block nothing and post no status
			others = append(others, t)
		}
	}
	live := maps.Clone(after) // what the sync will run, the others' rules left as the page reads them
	homeRules(live, runsHereOnly, ownedPaths(owned, renames))
	plan := planStartRules(store, live, true, owned, others, renames)
	names := map[string]bool{}
	for _, t := range others {
		names[t.Name] = true
	}
	for _, rule := range plan.Rules {
		if rule.Starts() {
			names[rule.Name] = true
		}
	}

	out := map[string]*ProposalStartsOn{}
	var findings []ProposalFinding
	for _, c := range changes {
		rule, ok := after[c.Path]
		if !ok || c.Op == "delete" {
			continue
		}
		prev, hadPrev := before[cmp.Or(c.From, c.Path)]
		wasHere := hadPrev && prev.RunsHere
		if runsHereOnly && !rule.RunsHere && !(wasHere && len(rule.Problems) > 0) {
			if wasHere {
				out[c.Path] = &ProposalStartsOn{Added: []string{}, Removed: startEventTypes(prev.Events), Changed: []string{}, Events: []*anorak_model.EventConfig{}, RunsHere: "off"}
			}
			continue
		}
		for _, ev := range rule.Events {
			for _, name := range ev.Triggers {
				repo, n, err := ParseChainSource(name)
				switch {
				case err != nil:
				case repo == "" || strings.EqualFold(repo, code.FullName()):
					if n == rule.Name || !names[n] {
						rule.Problems = append(rule.Problems, "on: workflow_run waits for "+n+", which no pipeline of this repository posts")
					}
				default:
					source, err := readableChainRepo(ctx, owner, repo)
					if err != nil && !errors.Is(err, util.ErrNotExist) {
						return nil, nil, err
					}
					has := false
					if err == nil {
						if has, err = anorak_model.HasTriggerNamed(ctx, source.ID, n); err != nil {
							return nil, nil, err
						}
					}
					if !has { // one message for a missing repo, one the owner can't read and a missing pipeline
						rule.Problems = append(rule.Problems, "on: workflow_run waits for "+name+", which no pipeline you can read posts")
					}
				}
			}
		}
		for _, problem := range rule.Problems {
			findings = append(findings, ProposalFinding{File: c.Path, Field: "starts_on", Message: problem})
		}
		var old []*anorak_model.EventConfig
		if hadPrev && len(prev.Problems) == 0 && (!runsHereOnly || wasHere) {
			old = prev.Events
		}
		s := startsOnChange(old, rule.Events)
		if runsHereOnly && !wasHere {
			s.RunsHere = "on"
		}
		if len(s.Added) == 0 && len(s.Removed) == 0 && len(s.Changed) == 0 && s.RunsHere == "" && len(rule.Events) == 0 {
			continue // a rule-less file keeps the trigger lines that say who calls it
		}
		for _, ev := range rule.Events {
			if ev.Type == "push" && matchRefFilters(ev, git.RefNameFromBranch(code.DefaultBranch)) {
				s.NextPush = code.DefaultBranch
			}
		}
		out[c.Path] = s
	}
	return out, findings, nil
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
