// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// ProcessesResponse is what `sandbox processes` found of the OS user's programs in a folder: those holding it open,
// and, when the sandbox's accounts are its own, those it couldn't look into.
type ProcessesResponse struct {
	Found []FoundProcess `json:"found,omitempty"`
}

// FoundProcess is a program holding a folder open, by the path it holds, or one the launcher couldn't look into.
type FoundProcess struct {
	PID     int    `json:"pid"`
	Command string `json:"command"`
	Path    string `json:"path,omitempty"` // empty for one that couldn't be looked into
}

func (p FoundProcess) String() string {
	if p.Path == "" {
		return fmt.Sprintf("%s (pid %d, couldn't be looked into)", p.Command, p.PID)
	}
	return fmt.Sprintf("%s (pid %d, %s)", p.Command, p.PID, p.Path)
}

// procPaths is one of the account's processes and every path it holds: its working and root directory, its program,
// its open files and its mappings.
type procPaths struct {
	pid        int
	command    string
	paths      []string
	unreadable bool
}

// foldersOf is what a record's folder spans: a workspace's or quarantined folder's own directory, or a mirror with
// every workspace and quarantined folder made from it.
func (l layout) foldersOf(req *RemoveRequest) (dirs, prefixes []string, err error) {
	path, err := l.recordPath(req)
	if err != nil {
		return nil, nil, err
	}
	dirs = []string{path}
	if req.Kind == agent.WorkspaceMirror && req.Quarantine == "" {
		repo := strconv.FormatInt(req.Repo, 10)
		dirs = append(dirs, filepath.Join(l.root, "worktrees", repo))
		prefixes = append(prefixes, filepath.Join(l.root, "worktrees", ".damaged", repo+"-"))
	}
	for i, d := range dirs { // the paths the system answers are resolved
		if resolved, err := filepath.EvalSymlinks(d); err == nil {
			dirs[i] = resolved
		}
	}
	for i, p := range prefixes {
		if resolved, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
			prefixes[i] = filepath.Join(resolved, filepath.Base(p))
		}
	}
	return dirs, prefixes, nil
}

// processes lists the account's programs holding the record's folder open. One it can't look into counts only when
// strict: in account mode the account runs its owner's own programs too, some of which hide themselves from it.
func (l layout) processes(uid int, req *RemoveRequest, strict bool) (*ProcessesResponse, error) {
	dirs, prefixes, err := l.foldersOf(req)
	if err != nil {
		return nil, err
	}
	procs, err := listProcesses(uid)
	if err != nil {
		return nil, err
	}
	under := func(path string) bool {
		path = strings.TrimSuffix(path, " (deleted)") // a deleted file's last path still says where it was
		return slices.ContainsFunc(dirs, func(d string) bool { return path == d || strings.HasPrefix(path, d+"/") }) ||
			slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(path, p) })
	}
	resp := &ProcessesResponse{}
	self, parent := os.Getpid(), os.Getppid()
	for _, p := range procs {
		if p.pid == self || p.pid == parent {
			continue
		}
		if i := slices.IndexFunc(p.paths, under); i >= 0 { // the paths it could read count, whatever it couldn't
			resp.Found = append(resp.Found, FoundProcess{PID: p.pid, Command: p.command, Path: strings.TrimSuffix(p.paths[i], " (deleted)")})
		} else if p.unreadable && strict {
			resp.Found = append(resp.Found, FoundProcess{PID: p.pid, Command: p.command})
		}
	}
	return resp, nil
}

// recordPath is the folder a record names, as remove finds it.
func (l layout) recordPath(req *RemoveRequest) (string, error) {
	if req.Repo <= 0 {
		return "", errors.New("no folder without a repository")
	}
	switch {
	case req.Quarantine != "":
		if !quarantineName.MatchString(req.Quarantine) || !strings.HasPrefix(req.Quarantine, strconv.FormatInt(req.Repo, 10)+"-") {
			return "", fmt.Errorf("no quarantined folder %q of repository %d", req.Quarantine, req.Repo)
		}
		return filepath.Join(l.root, "worktrees", ".damaged", req.Quarantine), nil
	case req.Kind == agent.WorkspaceMirror && req.Task == 0:
		return l.mirror(req.Repo), nil
	case (req.Kind == agent.WorkspaceProjectFolder) == (req.Task == 0) && (req.Kind == agent.WorkspaceBuild || req.Kind == agent.WorkspacePlan || req.Kind == agent.WorkspaceProjectFolder):
		return l.workspace(req.Repo, req.Kind, req.Task), nil
	}
	return "", errors.New("no workspace, mirror or quarantined folder")
}

// Processes asks the launcher, as the OS user a record names, which of that account's programs hold the record's
// folder open. An account that is gone or another's confirms nothing.
func (u *UnixUser) Processes(ctx context.Context, osUser string, uid int, req RemoveRequest) ([]FoundProcess, error) {
	if account, err := user.Lookup(osUser); err != nil || account.Uid != strconv.Itoa(uid) {
		return nil, cmp.Or(err, fmt.Errorf("the OS user %s is uid %s now, not %d", osUser, account.Uid, uid))
	}
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	out, err := run(u.historical(ctx, osUser, uid, "processes"), b)
	if err != nil {
		return nil, err
	}
	var resp ProcessesResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, err
	}
	return resp.Found, nil
}
