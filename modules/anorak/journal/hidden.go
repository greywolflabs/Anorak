// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package journal

import (
	"bufio"
	"context"
	"errors"
	"io/fs"
	"os"
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
)

// HidesObject reports whether the object with the full ID id, a commit, tree or blob read by ID in the code repo, is
// reached only from the journals of the tasks at indexes: in the code repo while it holds them, or in the store, where a
// move took them and left their objects in the code repo until git prunes them.
func HidesObject(ctx context.Context, code, store git.RepositoryFacade, indexes []int64, id string) (bool, error) {
	if len(indexes) == 0 {
		return false, nil
	}
	hidden, err := reachedOnlyFrom(ctx, code, indexes, id)
	if hidden || err != nil {
		return hidden, err
	}
	if _, err := os.Stat(gitrepo.RepoLocalPath(store)); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	out, _, err := gitcmd.NewCommand("cat-file", "--batch-check=%(objectname)").WithStdinBytes([]byte(id + "\n")).WithRepo(store).RunStdString(ctx)
	if err != nil || strings.HasSuffix(strings.TrimSpace(out), " missing") { // the store holds only journals
		return false, err
	}
	return reachedOnlyFrom(ctx, store, indexes, id)
}

// reachedOnlyFrom reports whether the repo's journals of the tasks at indexes reach the object and its other refs don't.
func reachedOnlyFrom(ctx context.Context, repo git.RepositoryFacade, indexes []int64, id string) (bool, error) {
	refs, err := TaskRefs(ctx, repo)
	if err != nil {
		return false, err
	}
	cmd := gitcmd.NewCommand("rev-list", "--objects", "--no-object-names")
	var excludes []string
	for _, index := range indexes {
		if ref := agent.TaskRef(index); refs[ref] != "" {
			cmd.AddDynamicArguments(ref)
			excludes = append(excludes, ref)
		}
	}
	if len(excludes) == 0 {
		return false, nil
	}
	cmd.AddArguments("--not")
	for _, ref := range excludes {
		cmd.AddOptionFormat("--exclude=%s", ref)
	}
	cmd.AddArguments("--all")
	stdout, closer := cmd.MakeStdoutPipe()
	defer closer()
	found := false
	err = cmd.WithRepo(repo).WithPipelineFunc(func(gitcmd.Context) error {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if strings.EqualFold(scanner.Text(), id) {
				found = true
				return nil
			}
		}
		return scanner.Err()
	}).RunWithStderr(ctx)
	return found, err
}
