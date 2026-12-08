// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package migrations

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/util"
)

// dropAgentConversations keeps an Anorak repo's conversations, refs/anorak/* in a code repo that still holds them
//, out of a per-repo export's mirror clone at dir. It rebuilds
// the clone from its other refs in a fresh repo, which gets only what those refs reach, whatever git keeps on a gc.
func dropAgentConversations(ctx context.Context, dir string, timeout time.Duration) error {
	clone := gitrepo.RepositoryUnmanaged(dir)
	refs, _, runErr := gitcmd.NewCommand("for-each-ref", "--format=%(refname)").WithRepo(clone).RunStdString(ctx)
	if runErr != nil {
		return runErr
	}
	var refspecs []string // one per namespace under refs/ but refs/anorak, or per ref directly under refs/
	conversations := false
	for ref := range strings.FieldsSeq(refs) {
		if strings.HasPrefix(ref, "refs/anorak/") {
			conversations = true
			continue
		}
		spec := "+" + ref + ":" + ref
		if namespace, _, nested := strings.Cut(strings.TrimPrefix(ref, "refs/"), "/"); nested {
			spec = "+refs/" + namespace + "/*:refs/" + namespace + "/*"
		}
		if !slices.Contains(refspecs, spec) {
			refspecs = append(refspecs, spec)
		}
	}
	if !conversations {
		return nil
	}
	format, _, runErr := gitcmd.NewCommand("rev-parse", "--show-object-format").WithRepo(clone).RunStdString(ctx)
	if runErr != nil {
		return runErr
	}
	// a mirror's HEAD may be detached, at a commit only it reaches, which is fetched and kept detached
	headRef, _, runErr := gitcmd.NewCommand("symbolic-ref", "-q", "HEAD").WithRepo(clone).RunStdString(ctx)
	detached := gitcmd.IsErrorExitCode(runErr, 1)
	if runErr != nil && !detached {
		return runErr
	}
	var headID string
	if detached {
		if headID, _, runErr = gitcmd.NewCommand("rev-parse", "--verify", "HEAD").WithRepo(clone).RunStdString(ctx); runErr != nil {
			return runErr
		}
		refspecs = append(refspecs, "HEAD")
	}
	fresh, err := os.MkdirTemp(filepath.Dir(dir), filepath.Base(dir)+".tmp-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(fresh)
	rebuilt := gitrepo.RepositoryUnmanaged(fresh)
	if err := gitcmd.NewCommand("init", "--bare", "--quiet").AddOptionValues("--object-format", strings.TrimSpace(format)).AddDynamicArguments(fresh).Run(ctx); err != nil {
		return err
	}
	if len(refspecs) > 0 {
		fetch := gitcmd.NewCommand("fetch", "--quiet", "--no-tags", "--no-write-fetch-head").AddDynamicArguments(dir).AddDynamicArguments(refspecs...)
		if err := fetch.WithRepo(rebuilt).WithTimeout(timeout).Run(ctx); err != nil {
			return err
		}
	}
	setHead := gitcmd.NewCommand("symbolic-ref", "HEAD").AddDynamicArguments(strings.TrimSpace(headRef))
	if detached {
		setHead = gitcmd.NewCommand("update-ref", "--no-deref", "HEAD").AddDynamicArguments(strings.TrimSpace(headID))
	}
	if err := setHead.WithRepo(rebuilt).Run(ctx); err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(dir, "config"), filepath.Join(fresh, "config")); err != nil { // the clone's remote settings, as an export keeps them
		return err
	}
	if err := util.RemoveAllWithRetry(dir); err != nil {
		return err
	}
	return os.Rename(fresh, dir)
}
