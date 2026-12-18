// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// AddedReposWorkspace is a workspace a repo the agent added in its turn can join: its folder made inside the task's,
// and its push token sent there.
type AddedReposWorkspace interface {
	// AddRepo makes the added repo's folder ready, never touching the other repos' folders, and sends the push token
	// there.
	AddRepo(ctx context.Context, r agent.LeaseAddedRepo) error
	// DropPushRepo stops sending the push token to the repo owner/name, which left the task.
	DropPushRepo(ctx context.Context, fullName string) error
}

// PushReposWorkspace is a workspace whose push token can reach another repo while the turn runs.
type PushReposWorkspace interface {
	AddPushRepo(ctx context.Context, fullName string) error
}

// AddPushRepo is the workspace's PushReposWorkspace.AddPushRepo; a workspace without a push list pushes nowhere else.
func (w *Worktree) AddPushRepo(ctx context.Context, fullName string) error {
	if ws, ok := w.ws.(PushReposWorkspace); ok {
		return ws.AddPushRepo(ctx, fullName)
	}
	return nil
}

var errNoAddedRepos = errors.New("this agent host can't make another repository's folder in a running turn")

// AddRepo is the workspace's AddedReposWorkspace.AddRepo.
func (w *Worktree) AddRepo(ctx context.Context, r agent.LeaseAddedRepo) error {
	ws, ok := w.ws.(AddedReposWorkspace)
	if !ok {
		return errNoAddedRepos
	}
	return ws.AddRepo(ctx, r)
}

// DropPushRepo is the workspace's AddedReposWorkspace.DropPushRepo; a workspace without added repos has nothing to drop.
func (w *Worktree) DropPushRepo(ctx context.Context, fullName string) error {
	if ws, ok := w.ws.(AddedReposWorkspace); ok {
		return ws.DropPushRepo(ctx, fullName)
	}
	return nil
}

// addRepoTries is how often the approved call asks again when the server couldn't be reached: the add runs once under
// its card, so asking again answers what it did.
var (
	addRepoTries = 3
	addRepoRetry = 2 * time.Second
)

// addRepoTool asks the driver on a card to add a repository to the task, whatever their settings (docs/anorak/agents.md,
// "Adding a repo by the agent"), and once added makes its folder in the running turn through join.
func addRepoTool(lease *agent.Lease, c cardCalls, join func(context.Context, agent.LeaseAddedRepo) (string, error)) []Tool {
	if !lease.AddRepo || lease.Mode != agent.PhaseBuild {
		return nil
	}
	return []Tool{{
		Name:        agent.ToolAddRepo,
		Description: "Asks the task's driver on a card to add another repository to this task, so you can change it in this turn: its own branch there, and later its own pull request, which Merge all merges with this task's. Give repo as owner/name and why: what you need to change there, in your own words, which the driver reads. Reading another repository needs no add: clone it with your git token. When the repository is more open than this one, its branch and pull request take a generic name that says nothing of this task: give name to choose it, else the card suggests the task's title. Once the driver allows it, it answers the repository's folder, inside the task's, and its branch, the only one you can push there.",
		InputSchema: json.Value(`{"type":"object","properties":{"repo":{"type":"string","description":"owner/name"},"why":{"type":"string","minLength":1,"maxLength":300},"name":{"type":"string","description":"the generic name its branch and pull request take, when the repository is more open than this one"}},"required":["repo","why"],"additionalProperties":false}`),
		Asks:        true,
		Card:        c.card(agent.ToolAddRepo, nil),
		Call: func(ctx context.Context, _ json.Value) (string, error) {
			req, err := cardRequest(ctx)
			if err != nil {
				return "", err
			}
			var added agent.LeaseAddedRepo
			for try := 1; ; try++ {
				err = c.send(ctx, req, 0, nil, &added)
				if e, refused := errors.AsType[*APIError](err); err == nil || IsFenced(err) || refused && e.Status < http.StatusInternalServerError || try == addRepoTries || ctx.Err() != nil {
					break
				}
				select {
				case <-ctx.Done():
				case <-time.After(addRepoRetry):
				}
			}
			e, refused := errors.AsType[*APIError](err)
			switch {
			case IsFenced(err):
				return "", errors.New("the turn's lease has ended")
			case refused && e.Status < http.StatusInternalServerError:
				return "", errors.New(cmp.Or(e.Message, "the server refused to add the repository"))
			case err != nil:
				return "", errors.New("the server can't be reached now, and the repository may or may not be added: call add_repo again in a while")
			case !added.Valid():
				return "", errors.New("the server answered a repository the host can't make a folder for")
			}
			return join(ctx, added)
		},
	}}
}

// addedRepoAnswer tells the agent where an added repo is and how to work in it.
func addedRepoAnswer(r agent.LeaseAddedRepo) string {
	return fmt.Sprintf("Added %s/%s to the task. Its folder is %s, inside the task's, on the branch %s from %s: that branch is the only one your git token pushes there, and its pull request opens with this task's. Read its own AGENTS.md and CLAUDE.md before you change it. set_merge_order sets the order Merge all merges the pull requests in.", r.Owner, r.Name, r.Folder, r.Branch, r.BaseBranch)
}

// addedRepos keeps the lease's added repos in step with the agent's adds and the removals renewals bring, one change at
// a time: a removal from before an add the host knows is no removal of it.
type addedRepos struct {
	mu      sync.Mutex
	removed map[int64]int64 // the seq of the latest removal of each repo seen
}

// join adds r, which the server added, to the running attempt: its folder in the workspace, the push list and the
// lease the spool and the branch watch read.
func (a *attempt) join(ctx context.Context, w *Worktree, r agent.LeaseAddedRepo) (string, error) {
	a.added.mu.Lock()
	defer a.added.mu.Unlock()
	if a.added.removed[r.ID] > r.AddedSeq {
		return "", fmt.Errorf("%s/%s was removed from the task since it was added", r.Owner, r.Name)
	}
	r.CloneURL = agent.RepoCloneURL(a.r.cfg.URL, r.Owner, r.Name)
	if w == nil {
		return "", errNoAddedRepos
	}
	if err := w.AddRepo(ctx, r); err != nil {
		a.log.Error("make an added repo's folder in the turn", "repo", r.ID, "err", err)
		return "", fmt.Errorf("%s/%s is added to the task, but its folder couldn't be made here (%v): it is in your next turn", r.Owner, r.Name, err)
	}
	a.mu.Lock()
	a.lease.Repos = append(slices.DeleteFunc(a.lease.Repos, func(o agent.LeaseAddedRepo) bool { return o.ID == r.ID }), r)
	a.saveSpool()
	a.mu.Unlock()
	return addedRepoAnswer(r), nil
}

// leftTask stops sending the push token to an added repo a renewal says left the task at seq, unless the agent added it
// again since. Its folder stays until the next turn, whose workspace keeps its work and removes it.
func (a *attempt) leftTask(w *Worktree, repoID, seq int64) error {
	a.added.mu.Lock()
	defer a.added.mu.Unlock()
	if a.added.removed == nil {
		a.added.removed = map[int64]int64{}
	}
	a.added.removed[repoID] = max(a.added.removed[repoID], seq)
	a.mu.Lock()
	i := slices.IndexFunc(a.lease.Repos, func(r agent.LeaseAddedRepo) bool { return r.ID == repoID && r.AddedSeq < seq })
	var r agent.LeaseAddedRepo
	if i >= 0 {
		r = a.lease.Repos[i]
		a.lease.Repos = slices.Delete(slices.Clone(a.lease.Repos), i, i+1)
		a.saveSpool()
	}
	a.mu.Unlock()
	if i < 0 || w == nil {
		return nil
	}
	return w.DropPushRepo(a.ctx, r.Owner+"/"+r.Name)
}

// leaseRepos is a copy of the lease's added repos as they stand.
func (a *attempt) leaseRepos() []agent.LeaseAddedRepo {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.lease.Repos)
}

// worktree is the turn's workspace once prepared, else nil.
func (a *attempt) worktree() *Worktree {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.wt
}

// rereadRepos takes the attempt's added repos from the server before a resumed attempt prepares its workspace, so a
// repo the agent added before the restart, which the spool may not have, is made again, and one removed since isn't.
// A server it can't reach is asked again until the lease ends, never answered from the spool. It reports false when
// the attempt stopped.
func (a *attempt) rereadRepos() bool {
	var repos []agent.LeaseAddedRepo
	for {
		var err error
		if repos, err = a.r.client.LeaseRepos(a.ctx, a.lease.Attempt, a.lease.Gen); err == nil {
			break
		}
		if IsFenced(err) || permanent(err) {
			a.failed(err, "read the attempt's added repos")
			return false
		}
		a.log.Warn("read the attempt's added repos; asking again", "err", err)
		select {
		case <-a.ctx.Done():
			return false
		case <-time.After(addRepoRetry):
		}
	}
	for i := range repos {
		repos[i].CloneURL = agent.RepoCloneURL(a.r.cfg.URL, repos[i].Owner, repos[i].Name)
	}
	a.mu.Lock()
	a.lease.Repos = repos
	a.saveSpool()
	a.mu.Unlock()
	return true
}
