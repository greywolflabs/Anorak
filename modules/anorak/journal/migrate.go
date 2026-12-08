// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package journal

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
)

// A migration copies every ref under refs/anorak/tasks/ of the code repo into the store as it is, task journal or not,
// through git's pack protocol, so the store shares no object files with the code repo.
const (
	taskRefsPrefix = agent.TaskRefPrefix + "tasks/"
	// storeReadyKey records in the store what it was filled with: "<repo ID> <incarnation> <object format> <digest>"
	storeReadyKey = "anorak.ready"
)

// ErrIncomplete is a store whose refs or objects aren't exactly those of the journals it was filled from.
var ErrIncomplete = errors.New("the agents store doesn't hold the journals it was filled from")

// TaskRefs gives every ref under refs/anorak/tasks/ in the repo with the object it names, by ref name.
func TaskRefs(ctx context.Context, repo git.RepositoryFacade) (map[string]string, error) {
	stdout, _, err := gitcmd.NewCommand("for-each-ref", "--format=%(objectname) %(refname)").AddDynamicArguments(taskRefsPrefix).WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for line := range strings.SplitSeq(strings.TrimSpace(stdout), "\n") {
		if object, ref, ok := strings.Cut(line, " "); ok {
			refs[ref] = object
		}
	}
	return refs, nil
}

// CopyTaskRefs makes the store's refs under refs/anorak/tasks/ those of the code repo, with every object they reach,
// and removes the store's others. Only a store nothing activated may be filled.
func CopyTaskRefs(ctx context.Context, code, store git.RepositoryFacade) error {
	return gitcmd.NewCommand("fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--prune").
		AddDynamicArguments(gitrepo.RepoLocalPath(code), "+"+taskRefsPrefix+"*:"+taskRefsPrefix+"*").WithRepo(store).Run(ctx)
}

// VerifyTaskRefs checks that the store's refs under refs/anorak/tasks/ are exactly the manifest's, and that it holds
// every object they reach.
func VerifyTaskRefs(ctx context.Context, store git.RepositoryFacade, manifest map[string]string) error {
	refs, err := TaskRefs(ctx, store)
	if err != nil {
		return err
	}
	if !maps.Equal(refs, manifest) {
		return fmt.Errorf("%w: its refs differ", ErrIncomplete)
	}
	if len(manifest) == 0 {
		return nil
	}
	objects := strings.Join(slices.Sorted(maps.Values(manifest)), "\n") + "\n"
	if err := gitcmd.NewCommand("rev-list", "--objects", "--quiet", "--stdin").WithRepo(store).WithStdinBytes([]byte(objects)).Run(ctx); err != nil {
		return fmt.Errorf("%w: %w", ErrIncomplete, err)
	}
	return nil
}

// MarkReady records in the store that it holds the journals of the manifest with digest, for the repo and the
// incarnation it is bound to, before the code repo activates it.
func MarkReady(ctx context.Context, store git.RepositoryFacade, repoID int64, incarnation, objectFormat, digest string) error {
	return git.ManagedConfigSet(ctx, store, storeReadyKey, strconv.FormatInt(repoID, 10)+" "+incarnation+" "+objectFormat+" "+digest)
}

// DropTaskRefs deletes each of the code repo's refs under refs/anorak/tasks/ whose object the store's ref of that name
// holds: the same object, or a commit its journal grew from since, as agent writes after the activation make it. It
// gives back those it left: one the store lacks or holds otherwise. The caller holds the repo's agent lock and the
// store is activated, so nothing writes to the code repo's.
func DropTaskRefs(ctx context.Context, code, store git.RepositoryFacade) ([]string, error) {
	codeRefs, err := TaskRefs(ctx, code)
	if err != nil {
		return nil, err
	}
	storeRefs, err := TaskRefs(ctx, store)
	if err != nil {
		return nil, err
	}
	var left []string
	for _, ref := range slices.Sorted(maps.Keys(codeRefs)) {
		if held, err := holds(ctx, store, storeRefs[ref], codeRefs[ref]); err != nil {
			return left, err
		} else if !held {
			left = append(left, ref)
			continue
		}
		if err := gitcmd.NewCommand("update-ref", "-d").AddDynamicArguments(ref, codeRefs[ref]).WithRepo(code).Run(ctx); err != nil {
			return left, err
		}
	}
	return left, nil
}

// holds reports whether the store's head is object or a commit that has it as an ancestor.
func holds(ctx context.Context, store git.RepositoryFacade, head, object string) (bool, error) {
	if head == "" || head == object {
		return head != "", nil
	}
	err := gitcmd.NewCommand("merge-base", "--is-ancestor").AddDynamicArguments(object, head).WithRepo(store).Run(ctx)
	switch {
	case err == nil:
		return true, nil
	case gitcmd.IsErrorExitCode(err, 1), gitcmd.IsErrorExitCode(err, 128): // not an ancestor, or not commits both
		return false, nil
	}
	return false, err
}
