// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// InventoryResponse is what an OS user's sandbox holds on disk, which the runner compares with its records at
// startup: each mirror with the tasks its saved refs name, and each quarantined folder by its name.
type InventoryResponse struct {
	Mirrors     []MirrorInventory `json:"mirrors"`
	Quarantines []string          `json:"quarantines"`
}

// MirrorInventory is one mirror on disk.
type MirrorInventory struct {
	Repo  int64   `json:"repo"`
	Tasks []int64 `json:"tasks,omitempty"` // from refs/anorak/saved/task-<n>/*
	// Unreadable is a mirror that isn't the account's own, or that git can't read: it is there, and nothing in it
	// was read or changed.
	Unreadable bool `json:"unreadable,omitempty"`
	// Fetched is a mirror holding nothing but what prepare fetched from the server: no ref outside refs/remotes/
	// and no workspace made from it, so nothing of anyone's.
	Fetched bool `json:"fetched,omitempty"`
}

// inventory lists every mirror and quarantined folder of the sandbox, for an operation acting as the OS user a
// record names, so the runner forgets a record only for what is confirmed gone. It reads and changes only mirrors that
// are that account's own: in each it deletes the refs an export left when it was interrupted too hard to clean them,
// since no export runs while the runner starts.
func (l layout) inventory(ctx context.Context, c *AdminConfig, osUser string, uid int) (*InventoryResponse, error) {
	resp := &InventoryResponse{Mirrors: []MirrorInventory{}, Quarantines: []string{}}
	mirrors := filepath.Dir(l.mirror(0))
	entries, err := os.ReadDir(mirrors)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	env := l.exportEnv(c, osUser)
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".git")
		repo, err := strconv.ParseInt(name, 10, 64)
		if !ok || err != nil || repo <= 0 || l.mirror(repo) != filepath.Join(mirrors, e.Name()) {
			continue
		}
		m := MirrorInventory{Repo: repo}
		mirror := l.mirror(repo)
		git := func(args ...string) (string, error) {
			return l.gitOut(ctx, env, mirror, append([]string{"--git-dir=" + mirror}, args...)...)
		}
		var refs string
		if err := l.owned(uid, mirror); err == nil {
			if err = l.dropTempRefs(git); err == nil {
				refs, err = l.forEachRef(ctx, env, mirror, "%(refname)")
			}
			m.Unreadable = err != nil
		} else {
			m.Unreadable = true
		}
		m.Fetched = !m.Unreadable && onlyFetched(mirror, refs)
		for ref := range strings.FieldsSeq(refs) {
			task, _, _ := strings.Cut(strings.TrimPrefix(ref, "refs/anorak/saved/task-"), "/")
			if n, err := strconv.ParseInt(task, 10, 64); strings.HasPrefix(ref, "refs/anorak/saved/task-") && err == nil && n > 0 {
				m.Tasks = addTask(m.Tasks, n)
			}
		}
		resp.Mirrors = append(resp.Mirrors, m)
	}
	damaged := filepath.Join(l.root, "worktrees", ".damaged")
	entries, err = os.ReadDir(damaged)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, e := range entries {
		if quarantineName.MatchString(e.Name()) { // listed whoever owns it: what is there is never forgotten
			resp.Quarantines = append(resp.Quarantines, e.Name())
		}
	}
	return resp, nil
}

// onlyFetched reports, conservatively, whether a mirror holds nothing but what prepare fetches: refs/remotes/* and
// nothing else, read from the files themselves too, so a ref git can't read or a symbolic ref pointing nowhere counts;
// no reflog but of remote-tracking refs, logs/HEAD included; HEAD a symbolic ref; and no folder made from it. Objects no ref
// reaches, and changes to the remote-tracking refs themselves, are beyond what a save holds anyway.
func onlyFetched(mirror, refs string) bool {
	if slices.ContainsFunc(strings.Fields(refs), func(ref string) bool { return !strings.HasPrefix(ref, "refs/remotes/") }) {
		return false
	}
	if worktrees, err := os.ReadDir(filepath.Join(mirror, "worktrees")); err == nil && len(worktrees) > 0 || err != nil && !errors.Is(err, os.ErrNotExist) {
		return false
	}
	if head, err := os.ReadFile(filepath.Join(mirror, "HEAD")); err != nil || !strings.HasPrefix(string(head), "ref: ") {
		return false
	}
	local := func(dir, keep string) bool { // a file under dir that isn't under keep
		found := false
		err := filepath.WalkDir(filepath.Join(mirror, dir), func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(mirror, path)
			if !d.IsDir() && !strings.HasPrefix(rel, keep) {
				found = true
				return filepath.SkipAll
			}
			return nil
		})
		return found || err != nil && !errors.Is(err, os.ErrNotExist)
	}
	if local("refs", "refs/remotes/") || local("logs", "logs/refs/remotes/") { // logs/HEAD too: a bare mirror logs nothing itself
		return false
	}
	packed, err := os.ReadFile(filepath.Join(mirror, "packed-refs"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false
	}
	for line := range strings.SplitSeq(string(packed), "\n") {
		if _, name, ok := strings.Cut(line, " "); ok && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "^") && !strings.HasPrefix(name, "refs/remotes/") {
			return false
		}
	}
	return true
}
