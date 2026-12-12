// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package memory

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
)

// A repo's store keeps a cursor, journaledRef, at the latest commit whose chat line every task it names has, so a line
// a crash or an outage kept from its task's journal is written later, however much later.

const journaledRef = "refs/anorak/journaled"

// Since is the store's commits after from up to head, oldest first: all of head's history for an empty from.
func Since(ctx context.Context, store git.RepositoryFacade, from, head string) ([]FileChange, error) {
	if head == "" || head == from {
		return nil, nil
	}
	revs := head
	if from != "" {
		revs = from + ".." + head
	}
	stdout, _, err := gitcmd.NewCommand("log", "--reverse", logFormat).AddDynamicArguments(revs).WithRepo(store).RunStdString(ctx)
	if err != nil {
		return nil, err
	}
	return logRecords(stdout), nil
}

// Root is the first commit of head's history, false for a store without one.
func Root(ctx context.Context, store git.RepositoryFacade, head string) (FileChange, bool, error) {
	if head == "" {
		return FileChange{}, false, nil
	}
	stdout, _, err := gitcmd.NewCommand("log", "--max-parents=0", "--max-count=1", logFormat).AddDynamicArguments(head).WithRepo(store).RunStdString(ctx)
	if err != nil {
		return FileChange{}, false, err
	}
	records := logRecords(stdout)
	if len(records) == 0 {
		return FileChange{}, false, nil
	}
	return records[0], true, nil
}

// Journaled is the store's cursor, empty before it was first set.
func Journaled(ctx context.Context, store git.RepositoryFacade) (string, error) {
	stdout, _, err := gitcmd.NewCommand("rev-parse", "--verify", "--quiet").AddDynamicArguments(journaledRef + "^{commit}").WithRepo(store).RunStdString(ctx)
	if gitcmd.IsErrorExitCode(err, 1) {
		return "", nil
	}
	return strings.TrimSpace(stdout), err
}

// SetJournaled moves the cursor from old ("" while unset) to commit, unless another sweep moved it meanwhile.
func SetJournaled(ctx context.Context, store git.RepositoryFacade, commit, old string) error {
	if old == "" {
		old = strings.Repeat("0", len(commit))
	}
	_, _, err := gitcmd.NewCommand("update-ref").AddDynamicArguments(journaledRef, commit, old).WithRepo(store).RunStdString(ctx)
	return err
}

// RepoStores are the IDs of the repos that have a store, read from its directory's names as StoreOwners reads them.
func RepoStores() ([]int64, error) {
	dir := filepath.Dir(gitrepo.RepoLocalPath(RepoStoreOf(0)))
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var ids []int64
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".git")
		if id, err := strconv.ParseInt(name, 10, 64); ok && err == nil && id > 0 && e.IsDir() && strconv.FormatInt(id, 10) == name {
			ids = append(ids, id)
		}
	}
	return ids, nil
}
