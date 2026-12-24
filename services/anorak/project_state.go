// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"

	lru "github.com/hashicorp/golang-lru/v2"
)

// The project's own pages show one state of its files (docs/anorak/agents.md, "The project's page"): the main branch
// now, an own-branch chat's branch now, or a commit one of the project's own refs holds.

// ProjectState is which commit of a project a page shows.
type ProjectState struct {
	Chat *anorak_model.AgentTask // the own-branch chat whose files, nil for the project's own
	At   string                  // the commit the address named, in full; "" for a branch's head now
	SHA  string                  // the commit shown
}

// Live says the state follows a branch, so a page reads it again when the branch moves.
func (s *ProjectState) Live() bool { return s.At == "" }

// Query is the state as an address names it.
func (s *ProjectState) Query() url.Values {
	q := url.Values{}
	if s.Chat != nil {
		q.Set("chat", strconv.FormatInt(s.Chat.Index, 10))
	}
	if s.At != "" {
		q.Set("at", s.At)
	}
	return q
}

// ProjectStateLink is the address of the state's page under the project: path "files/<path>" or "history".
func ProjectStateLink(repo *repo_model.Repository, page string, s *ProjectState) string {
	link := repo.Link() + "/" + page
	if q := s.Query(); len(q) > 0 {
		link += "?" + q.Encode()
	}
	return link
}

var (
	ErrNoProjectState = agentErr(http.StatusNotFound, "not_found", "no such state of the project's files")
	commitIDPattern   = regexp.MustCompile(`^[0-9a-f]{7,64}$`)
)

// ProjectStateOf is the state an address names (chat 0 and at "" for the project now), once the reader may read it: a
// chat they can see with a branch git has, and a commit the project's own refs hold, the chat's branch when one is named.
// A commit only a chat's branch holds is that chat's state. Anything else is not_found, as a state that doesn't exist is.
func ProjectStateOf(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, chat int64, at string) (*ProjectState, error) {
	if project, err := anorak_model.IsProject(ctx, repo.ID); err != nil {
		return nil, err
	} else if !project {
		return nil, agentErr(http.StatusNotFound, "not_a_project", "the repository is not a project")
	}
	ctx, cancel := context.WithTimeout(ctx, gitContextTimeout)
	defer cancel()
	s := &ProjectState{}
	branch := repo.DefaultBranch
	if chat != 0 {
		task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, chat)
		if err != nil {
			return nil, err
		} else if !has || task.Branch == "" || NodeTaskHidden(perm, task) {
			return nil, ErrNoProjectState
		}
		s.Chat, branch = task, task.Branch
	}
	head, err := taskBranchHead(ctx, repo, branch)
	if err != nil {
		return nil, err
	} else if head == "" {
		return nil, ErrNoProjectState
	}
	if at == "" {
		s.SHA = head
		return s, nil
	}
	if !commitIDPattern.MatchString(at) {
		return nil, ErrNoProjectState
	}
	full, err := resolveCommit(ctx, repo, at)
	if err != nil {
		return nil, err
	} else if full == "" {
		return nil, ErrNoProjectState
	}
	var holds bool
	if s.Chat != nil {
		holds, err = commitHeldBy(ctx, repo, full, head)
	} else {
		s.Chat, holds, err = ProjectCommitHolder(ctx, perm, repo, full) // only a chat's branch holds it: that chat's state
	}
	if err != nil {
		return nil, err
	} else if !holds {
		return nil, ErrNoProjectState
	}
	s.At, s.SHA = full, full
	return s, nil
}

// resolveCommit is the full ID of the commit id names, "" when git has none.
func resolveCommit(ctx context.Context, repo *repo_model.Repository, id string) (string, error) {
	stdout, _, err := gitcmd.NewCommand("rev-parse", "--verify", "--quiet", "--end-of-options").AddDynamicArguments(id + "^{commit}").WithRepo(repo).RunStdString(ctx)
	if gitcmd.IsErrorExitCode(err, 1) || gitcmd.IsErrorExitCode(err, 128) {
		return "", nil
	}
	return strings.TrimSpace(stdout), err
}

// heldBy keeps which commits a head holds, which never changes for the pair.
var heldBy = func() *lru.Cache[string, bool] {
	c, _ := lru.New[string, bool](512)
	return c
}()

// commitHeldBy says whether head is c or has it among its ancestors.
func commitHeldBy(ctx context.Context, repo *repo_model.Repository, c, head string) (bool, error) {
	key := fmt.Sprintf("%d:%s:%s", repo.ID, c, head)
	if held, ok := heldBy.Get(key); ok {
		return held, nil
	}
	_, _, err := gitcmd.NewCommand("merge-base", "--is-ancestor").AddDynamicArguments(c, head).WithRepo(repo).RunStdString(ctx)
	if err != nil && !gitcmd.IsErrorExitCode(err, 1) {
		return false, err
	}
	heldBy.Add(key, err == nil)
	return err == nil, nil
}

// ProjectCommitHolder says whether the project's own refs hold the full commit ID c for the reader: the main branch,
// another branch or a tag, or the branch of a chat they can see. A ref of a chat they can't see doesn't count, nor
// anything outside refs/heads and refs/tags. chat is the one chat whose branch holds it when no other ref does.
func ProjectCommitHolder(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, c string) (chat *anorak_model.AgentTask, ok bool, err error) {
	if main, err := taskBranchHead(ctx, repo, repo.DefaultBranch); err != nil {
		return nil, false, err
	} else if main != "" {
		if held, err := commitHeldBy(ctx, repo, c, main); err != nil || held {
			return nil, held, err
		}
	}
	stdout, _, err := gitcmd.NewCommand("for-each-ref", "--format=%(refname)").AddOptionValues("--contains", c).
		AddArguments("refs/heads", "refs/tags").WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return nil, false, err
	}
	var branches []string
	for ref := range strings.SplitSeq(strings.TrimSpace(stdout), "\n") {
		if ref == "" {
			continue
		} else if branch, isBranch := strings.CutPrefix(ref, git.BranchPrefix); isBranch {
			branches = append(branches, branch)
		} else {
			return nil, true, nil // a tag
		}
	}
	tasks, err := anorak_model.AgentTasksOnBranches(ctx, repo.ID, branches)
	if err != nil {
		return nil, false, err
	}
	for _, b := range branches {
		i := slices.IndexFunc(tasks, func(t *anorak_model.AgentTask) bool { return t.Branch == b })
		switch {
		case i < 0:
			return nil, true, nil // a branch someone pushed that no chat has
		case !NodeTaskHidden(perm, tasks[i]) && (chat == nil || tasks[i].Index < chat.Index):
			chat = tasks[i]
		}
	}
	return chat, chat != nil, nil
}
