// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
)

// chainEvent is the finished run a workflow_run event is about, as its filters match it.
type chainEvent struct {
	repo     string // the finished run's repo's full name
	trigger  string // its trigger's name
	sameRepo bool   // the triggers being matched are in that repo, so their bare names name its triggers
	result   string
}

// matchChain reports whether ev waits for the finished run's trigger and result.
func matchChain(ev *anorak_model.EventConfig, c *chainEvent) bool {
	if len(ev.Results) > 0 && !slices.Contains(ev.Results, c.result) {
		return false
	}
	return slices.ContainsFunc(ev.Triggers, func(v string) bool {
		repo, name, err := ParseChainSource(v)
		return err == nil && name == c.trigger && (repo == "" && c.sameRepo || strings.EqualFold(repo, c.repo))
	})
}

// matchFinishedRun runs the workflow_run triggers that wait for run's trigger, now that run has ended. A debug run,
// a test of its trigger, starts nothing.
func matchFinishedRun(ctx context.Context, run *anorak_model.Run) {
	if run.Debug || !run.Status.IsDone() {
		return
	}
	candidates, err := anorak_model.ListChainTriggers(ctx, run.TriggerName)
	if err != nil {
		log.Error("%s triggers waiting for run %d: %v", logPrefix, run.ID, err)
		return
	} else if len(candidates) == 0 {
		return
	}
	source, err := repo_model.GetRepositoryByID(ctx, run.RepoID)
	if err != nil {
		log.Error("%s repo of finished run %d: %v", logPrefix, run.ID, err)
		return
	}
	var person *user_model.User // nobody for a schedule, whose chained runs start at once as its own do
	if run.TriggerUserID > 0 {
		if person, err = user_model.GetUserByID(ctx, run.TriggerUserID); err != nil {
			if !user_model.IsErrUserNotExist(err) {
				log.Error("%s who started run %d: %v", logPrefix, run.ID, err)
			}
			return
		}
	}
	var repoIDs []int64
	for _, t := range candidates {
		if !slices.Contains(repoIDs, t.RepoID) {
			repoIDs = append(repoIDs, t.RepoID)
		}
	}
	for _, id := range repoIDs {
		target := source
		if id != source.ID {
			if target, err = repo_model.GetRepositoryByID(ctx, id); err != nil {
				log.Error("%s repo %d waiting for run %d: %v", logPrefix, id, run.ID, err)
				continue
			}
		}
		matchChainRepo(ctx, run, source, target, person)
	}
}

// matchChainRepo runs target's triggers that wait for run. In run's own repo they run on its commit and post their
// status there, unless run had no commit of its own; in another repo on its default branch head, without a status.
func matchChainRepo(ctx context.Context, run *anorak_model.Run, source, target *repo_model.Repository, person *user_model.User) {
	same := target.ID == source.ID
	e := &matchEvent{
		typ:   "workflow_run",
		chain: &chainEvent{repo: source.FullName(), trigger: run.TriggerName, sameRepo: same, result: string(run.Status)},
		cause: func() (int64, error) { return run.ID, nil },
		fork:  run.IsForkPullRequest, // a fork's code gets no secrets through a chain, in any repo
		history: []anorak_model.TriggerFieldChange{
			{Field: "trigger_run", After: fmt.Sprintf("%s › %s #%d", source.FullName(), run.TriggerName, run.ID)},
			{Field: "result", After: string(run.Status)},
		},
	}
	if person != nil {
		var err error
		if e.needApproval, err = writeNeedsApproval(ctx, target, person); err != nil {
			log.Error("%s can %s write %s: %v", logPrefix, person.Name, target.FullName(), err)
			return
		}
	}
	payload := workflowRunPayloadFunc(ctx, run, source, target, person)
	if !same {
		e.noCancelOlder = true // runs for other repos' runs aren't older runs of the same thing
		e.allowTrigger = func(t *anorak_model.Trigger) bool { return chainSourceReadable(ctx, t, source) }
		matchDefaultBranchEvent(ctx, target, person, e, payload)
		return
	}
	ref := git.RefName(run.Ref)
	e.ref, e.sha, e.noStatus = ref, run.CommitSHA, run.NoStatus
	matchAndRun(ctx, target, e, func() *RunRequest {
		return &RunRequest{
			Doer: person, Ref: ref, CommitSHA: run.CommitSHA, Payload: payload, ForkPullRequest: e.fork, NeedApproval: e.needApproval,
		}
	})
}

// chainSourceReadable reports whether whoever last saved t can still read source's code, which they could when they
// picked its trigger.
func chainSourceReadable(ctx context.Context, t *anorak_model.Trigger, source *repo_model.Repository) bool {
	saverID, err := anorak_model.LastTriggerSaver(ctx, t.RepoID, t.ID)
	if err != nil {
		log.Error("%s who last saved trigger %d: %v", logPrefix, t.ID, err)
		return false
	}
	var ok bool
	if saverID > 0 {
		saver, err := user_model.GetUserByID(ctx, saverID)
		if err != nil && !user_model.IsErrUserNotExist(err) {
			log.Error("%s who last saved trigger %d: %v", logPrefix, t.ID, err)
			return false
		} else if err == nil {
			if ok, err = canReadCode(ctx, source, saver); err != nil {
				log.Error("%s can user %d read %s: %v", logPrefix, saverID, source.FullName(), err)
				return false
			}
		}
	}
	if !ok {
		log.Info("%s trigger %d not started for %s: whoever last saved it can't read that repository", logPrefix, t.ID, source.FullName())
	}
	return ok
}

// ChainTriggerChoices are the triggers the form suggests for a workflow_run event: repo's others by name, and those of
// its owner's other repos u can read as owner/repo/name.
func ChainTriggerChoices(ctx context.Context, repo *repo_model.Repository, u *user_model.User, triggerID int64) ([]string, error) {
	triggers, err := anorak_model.ListOwnerTriggers(ctx, repo.OwnerID, 500)
	if err != nil {
		return nil, err
	}
	var own, others []string
	readable := map[int64]*repo_model.Repository{}
	for _, t := range triggers {
		if t.RepoID == repo.ID {
			if t.ID != triggerID {
				own = append(own, t.Name)
			}
			continue
		}
		r, seen := readable[t.RepoID]
		if !seen {
			if r, err = repo_model.GetRepositoryByID(ctx, t.RepoID); err != nil {
				return nil, err
			}
			if ok, err := canReadCode(ctx, r, u); err != nil {
				return nil, err
			} else if !ok {
				r = nil
			}
			readable[t.RepoID] = r
		}
		if r != nil {
			others = append(others, r.FullName()+"/"+t.Name)
		}
	}
	return append(own, others...), nil
}
