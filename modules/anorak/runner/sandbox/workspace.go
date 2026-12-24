// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
)

// What prepare's inspect phase answers. Inspect changes no folder except to quarantine a damaged one; apply makes the
// change the runner recorded first, so a crash in between leaves a record that says what was under way.
const (
	ActionKeep    = "keep"    // the folder stays as it is
	ActionCreate  = "create"  // a new folder at Target
	ActionChange  = "change"  // a clean folder moves from Current to Target
	ActionFinish  = "finish"  // a change a crash interrupted is finished
	ActionAbandon = "abandon" // the resumed attempt's folder is gone or damaged
	ActionBlocked = "blocked" // the folder is in no state the host can recover from
	ActionBusy    = "busy"    // a project folder holds another task's changes
	ActionDrain   = "drain"   // the folder can't stay as it is, and its terminal window ends before it changes
	// ActionEvacuate is a task folder that would be moved or made again while it holds added repos' folders: they
	// go first, their work kept, and prepare is asked again.
	ActionEvacuate = "evacuate"
	// ActionSetAside is an added repo's folder that fails validation, or that no record knows: its files are kept in its
	// repo's mirror and it goes before it is made again.
	ActionSetAside = "set_aside"
)

// PrepareResponse is what the launcher's prepare answers.
type PrepareResponse struct {
	Dir         string                `json:"dir"`
	Action      string                `json:"action,omitempty"`
	Current     *Position             `json:"current,omitempty"`
	Target      *Position             `json:"target,omitempty"`
	Quarantined *Damaged              `json:"quarantined,omitempty"`
	Note        *runner.WorkspaceNote `json:"note,omitempty"`
	Rewound     string                `json:"rewound,omitempty"`
}

// folder is prepare's view of one workspace folder. Git runs in a kept folder only after validate, and then with its
// admin directory and work tree named, so it discovers nothing an agent left there.
type folder struct {
	l      layout
	ctx    context.Context
	env    []string
	mirror string
	dir    string
	req    *PrepareRequest
	// owner, when set, is the UID of the OS user a record names, whose own the folder and its git metadata must be
	// before anything reads or changes them, for an operation acting for an account the config may no longer map.
	owner *int
}

// mine checks the paths are the owner's own, when the folder has one: directories from the sandbox's root on, and
// files themselves.
func (f *folder) mine(dirs []string, files ...string) error {
	if f.owner == nil {
		return nil
	}
	for _, d := range dirs {
		if err := f.l.owned(*f.owner, d); err != nil {
			return err
		}
	}
	for _, file := range files {
		if _, err := os.Lstat(file); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := ownedBy(*f.owner, file); err != nil {
			return err
		}
	}
	return nil
}

func (f *folder) inspect() (*PrepareResponse, error) {
	resp := &PrepareResponse{Dir: f.dir}
	rec := f.req.Record
	switch {
	case rec != nil && rec.State == StateCreating && f.req.Children:
		resp.Action = ActionEvacuate
		return resp, nil
	case rec != nil && rec.State == StateCreating:
		resp.Action = ActionCreate // nothing of the person's reached it
		return resp, f.setTarget(resp)
	case rec != nil && rec.State == StateChanging:
		admin, err := f.validate()
		if err == nil && rec.Start != nil && rec.Target != nil {
			ok, err := f.midChange(admin, rec.Start, rec.Target)
			if err != nil {
				return nil, err
			}
			if ok {
				resp.Action, resp.Target = ActionFinish, rec.Target
				return resp, nil
			}
		}
		resp.Action = ActionBlocked
		return resp, nil
	}
	var admin string
	if rec != nil {
		var err error
		admin, err = f.validate()
		if err != nil {
			switch {
			case f.req.Hold:
				resp.Action = ActionDrain // nothing is set aside while a terminal's shell may run in it
				return resp, nil
			case f.req.Added != nil:
				resp.Action = ActionSetAside
				return resp, nil
			case f.req.Children:
				resp.Action = ActionEvacuate
				return resp, nil
			}
			if resp.Quarantined, err = f.quarantine(rec.Gen); err != nil {
				return nil, err
			}
			admin = ""
		}
	} else if _, err := os.Lstat(f.dir); err == nil {
		switch {
		case f.req.Added != nil:
			resp.Action = ActionSetAside
			return resp, nil
		case f.req.Children:
			resp.Action = ActionEvacuate
			return resp, nil
		}
		// a folder no record knows, such as one whose record was lost, is kept aside rather than made over
		if resp.Quarantined, err = f.quarantine(0); err != nil {
			return nil, err
		}
	}
	if f.req.Recover {
		if admin == "" {
			resp.Action = ActionAbandon
			return resp, nil
		}
		resp.Action = ActionKeep
		return resp, f.setNote(resp, admin)
	}
	if admin == "" {
		resp.Action = ActionCreate
		return resp, f.setTarget(resp)
	}
	current, err := f.position(admin)
	if err != nil {
		return nil, err
	}
	if f.req.Kind == agent.WorkspaceProjectFolder && rec.LastTask != f.req.Task {
		dirty, err := f.dirty(admin)
		if err != nil {
			return nil, err
		}
		hostOnly, err := f.hostOnly(current.Commit)
		if err != nil {
			return nil, err
		}
		if dirty || hostOnly {
			resp.Action = ActionBusy
			return resp, nil
		}
		resp.Action, resp.Current = ActionChange, current
		return resp, f.setTarget(resp)
	}
	unsaved, err := f.unsaved(admin, current)
	if err != nil {
		return nil, err
	}
	if unsaved && f.req.Kind == agent.WorkspacePlan {
		resp.Action = ActionCreate // a planning copy holds no work: one a command changed is made again at the base
		if f.req.Children {
			resp.Action = ActionEvacuate
		}
		return resp, f.setTarget(resp)
	}
	if !unsaved {
		if err := f.setTarget(resp); err != nil {
			return nil, err
		}
		if *resp.Target != *current {
			resp.Action, resp.Current = ActionChange, current
			return resp, nil
		}
	}
	resp.Action, resp.Target = ActionKeep, nil
	if err := f.setNote(resp, admin); err != nil {
		return nil, err
	}
	if unsaved && f.req.SameFiles { // its turn's save takes it along, and the agent hears so
		if resp.Note == nil {
			resp.Note = &runner.WorkspaceNote{Head: current.Commit, BaseSHA: f.req.BaseSHA}
		}
		resp.Note.Unsaved = true
	}
	return resp, nil
}

// apply makes the change the runner recorded: a new folder, or a clean one moved to its target.
func (f *folder) apply() (*PrepareResponse, error) {
	rec := f.req.Record
	if rec == nil || rec.Target == nil {
		return nil, errors.New("apply needs the recorded target")
	}
	var admin string
	switch rec.State {
	case StateCreating:
		if f.req.Children {
			return nil, errors.New("a task folder is made again only once its added repos' folders are gone")
		}
		if f.req.Added == nil {
			if err := f.l.removeDriveOf(f.dir); err != nil { // first, so a crash never leaves it without its folder
				return nil, err
			}
		}
		if err := os.RemoveAll(f.dir); err != nil {
			return nil, err
		}
		if err := f.inMirror("worktree", "prune"); err != nil {
			return nil, err
		}
		if err := f.inMirror("worktree", "add", "--force", "--detach", f.dir, f.req.BaseSHA); err != nil {
			return nil, err
		}
		var err error
		if admin, err = f.validate(); err != nil {
			return nil, err
		}
	case StateChanging:
		var err error
		if admin, err = f.validate(); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("apply has nothing to do in state %q", rec.State)
	}
	force := false
	if f.req.Finish {
		// what a checkout leaves half done, such as a target file written before the index, an ordinary checkout
		// refuses to overwrite; forcing is safe only for a folder holding nothing but the two commits' content
		ok, err := f.midChange(admin, rec.Start, rec.Target)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, errors.New("the interrupted change is no longer in a state it can be finished from")
		}
		force = true
	}
	if err := f.checkout(admin, rec.Target, force); err != nil {
		return nil, err
	}
	resp := &PrepareResponse{Dir: f.dir}
	return resp, f.setNote(resp, admin)
}

// setTarget is where a clean folder goes: detached at the base for planning, and for building the task branch, which
// is set to the base unless it holds commits only this host has, so prepare never moves a branch past them.
func (f *folder) setTarget(resp *PrepareResponse) error {
	if f.req.Kind == agent.WorkspacePlan || f.req.Branch == "" { // a same-files chat's folder has no branch either
		resp.Target = &Position{Commit: f.req.BaseSHA}
		return nil
	}
	resp.Target = &Position{Commit: f.req.BaseSHA, Branch: f.req.Branch}
	tip, err := f.out(f.mirror, "--git-dir="+f.mirror, "rev-parse", "--verify", "--quiet", "refs/heads/"+f.req.Branch)
	if err != nil {
		return nil //nolint:nilerr // no such branch yet
	}
	hostOnly, err := f.hostOnly(tip)
	if err != nil {
		return err
	}
	if hostOnly {
		resp.Target.Commit = tip
	}
	return nil
}

func (f *folder) checkout(admin string, t *Position, force bool) error {
	args := []string{"checkout", "--quiet"}
	if force {
		args = append(args, "--force")
	}
	if t.Branch == "" {
		return f.inFolder(admin, append(args, "--detach", t.Commit)...)
	}
	tip, err := f.out(f.mirror, "--git-dir="+f.mirror, "rev-parse", "--verify", "--quiet", "refs/heads/"+t.Branch)
	if err == nil && tip == t.Commit {
		return f.inFolder(admin, append(args, t.Branch)...)
	}
	return f.inFolder(admin, append(args, "-B", t.Branch, t.Commit)...)
}

// setNote says where the folder stands against the lease, when that isn't simply at the base, such as on commits only
// this host has, and carries the record's unresolved rewind: the tip of commits the server's branch dropped that the folder still holds.
func (f *folder) setNote(resp *PrepareResponse, admin string) error {
	pos, err := f.position(admin)
	if err != nil {
		return err
	}
	has := func(ancestor, of string) (bool, error) {
		return f.try(f.mirror, "--git-dir="+f.mirror, "merge-base", "--is-ancestor", ancestor, of)
	}
	contains, err := has(f.req.BaseSHA, pos.Commit)
	if err != nil {
		return err
	}
	// a tip is unresolved while the folder holds it and the server's branch doesn't
	unresolved := func(tip string) (bool, error) {
		if tip == "" {
			return false, nil
		}
		held, err := has(tip, pos.Commit)
		if err != nil || !held {
			return false, err
		}
		back, err := has(tip, f.req.BaseSHA)
		return !back, err
	}
	var rewound string
	if rec := f.req.Record; rec != nil {
		// an earlier rewind stays until it is resolved, whatever the branch did since; a new one counts only then
		for _, tip := range []string{rec.Rewound, rec.LastBase} {
			ok, err := unresolved(tip)
			if err != nil {
				return err
			}
			if ok {
				rewound = tip
				break
			}
		}
	}
	resp.Rewound = rewound
	offBranch := f.req.Kind != agent.WorkspacePlan && pos.Branch != f.req.Branch
	if pos.Commit == f.req.BaseSHA && !offBranch && rewound == "" {
		return nil
	}
	resp.Note = &runner.WorkspaceNote{Head: pos.Commit, Branch: pos.Branch, BaseSHA: f.req.BaseSHA, Behind: !contains, OffBranch: offBranch, Rewound: rewound}
	return nil
}

// validate checks a kept folder before any git runs in it, and returns its admin directory in the mirror: the
// folder's .git is a regular file naming exactly one, whose gitdir names the folder back and whose commondir is the
// mirror, with no symlink on the way to any of them.
func (f *folder) validate() (string, error) {
	if err := f.l.realDirs(f.dir); err != nil {
		return "", err
	}
	if fi, err := os.Lstat(f.dir); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("%s is no folder", f.dir)
	}
	if err := f.mine([]string{f.dir}, filepath.Join(f.dir, ".git")); err != nil {
		return "", err
	}
	link, err := readRegular(filepath.Join(f.dir, ".git"))
	if err != nil {
		return "", err
	}
	admin, ok := strings.CutPrefix(link, "gitdir: ")
	worktrees := filepath.Join(f.mirror, "worktrees")
	if !ok || filepath.Dir(admin) != worktrees || filepath.Clean(admin) != admin {
		return "", fmt.Errorf("%s/.git doesn't name an admin directory of the mirror", f.dir)
	}
	if err := f.l.realDirs(admin); err != nil {
		return "", err
	}
	if fi, err := os.Lstat(admin); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("%s is no directory", admin)
	}
	if err := f.mine([]string{admin}, filepath.Join(admin, "gitdir"), filepath.Join(admin, "commondir"), filepath.Join(admin, "HEAD"), filepath.Join(admin, "index")); err != nil {
		return "", err
	}
	if back, err := readRegular(filepath.Join(admin, "gitdir")); err != nil || back != filepath.Join(f.dir, ".git") {
		return "", fmt.Errorf("%s doesn't name %s back", admin, f.dir)
	}
	if common, err := readRegular(filepath.Join(admin, "commondir")); err != nil || common != "../.." {
		return "", fmt.Errorf("%s isn't the mirror's", admin)
	}
	return admin, nil
}

func readRegular(path string) (string, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is no regular file", path)
	}
	b, err := os.ReadFile(path)
	return strings.TrimSuffix(string(b), "\n"), err
}

// quarantine moves a folder that failed validation aside, as it is, with no git run in it. Its admin directory, which
// holds the index and so any staged version, is kept, locked against worktree prune and pointed at where the folder
// went; a commit its HEAD names that the server lacks is also kept under refs/anorak/saved.
func (f *folder) quarantine(gen int64) (*Damaged, error) {
	if f.owner != nil { // nothing of someone else's is read, moved or changed
		if err := f.mine([]string{f.mirror, filepath.Join(f.mirror, "worktrees")}); err != nil {
			return nil, err
		}
		if _, err := os.Lstat(f.dir); err == nil {
			if err := f.mine([]string{f.dir}, filepath.Join(f.dir, ".git")); err != nil {
				return nil, err
			}
		}
	}
	damaged := filepath.Join(f.l.root, "worktrees", ".damaged")
	if err := f.l.private(damaged); err != nil {
		return nil, err
	}
	d := &Damaged{Gen: gen, Path: f.l.damagedPath(f.req.Repo, f.dir, gen)}
	_, gone := os.Lstat(f.dir)
	_, err := os.Lstat(d.Path)
	if gen > 0 && gone != nil && err == nil {
		if err := f.mine([]string{d.Path}); err != nil {
			return nil, err
		}
		return d, f.l.removeDriveOf(f.dir) // moved there by an earlier try that a crash kept from saying so
	}
	if gen == 0 || err == nil {
		d.Path = filepath.Join(damaged, fmt.Sprintf("%d-%s-%d-%d", f.req.Repo, filepath.Base(f.dir), gen, time.Now().UnixNano()))
	}
	if admin := f.adminOf(); admin != "" {
		if err := f.mine([]string{admin}, filepath.Join(admin, "HEAD"), filepath.Join(admin, "gitdir"), filepath.Join(admin, "locked")); err != nil {
			return nil, err // someone else's metadata: left as it is, with the folder
		}
		original, unresolved := readRegular(filepath.Join(admin, "HEAD"))
		head := strings.TrimPrefix(original, "ref: ")
		if unresolved == nil {
			head, unresolved = f.out(f.mirror, "--git-dir="+f.mirror, "rev-parse", "--verify", "--quiet", head+"^{commit}")
		}
		if unresolved == nil {
			hostOnly, err := f.hostOnly(head)
			if err != nil {
				return nil, err
			}
			if hostOnly {
				if _, err := f.keep(head); err != nil {
					return nil, err
				}
				d.Head = head
			}
		}
		if err := writePrivate(filepath.Join(admin, "locked"), []byte("quarantined by the agent host\n"), 0o600); err != nil {
			return nil, err
		}
		// detached, so its branch can be checked out again elsewhere; what HEAD said stays beside it
		if err := writePrivate(filepath.Join(admin, "HEAD.quarantined"), []byte(original+"\n"), 0o600); err != nil {
			return nil, err
		}
		if unresolved != nil {
			head = f.req.BaseSHA // empty at cleanup, where no folder replaces it
		}
		if head != "" {
			if err := writePrivate(filepath.Join(admin, "HEAD"), []byte(head+"\n"), 0o600); err != nil {
				return nil, err
			}
		}
		if err := writePrivate(filepath.Join(admin, "gitdir"), []byte(filepath.Join(d.Path, ".git")+"\n"), 0o600); err != nil {
			return nil, err
		}
	}
	if _, err := os.Lstat(f.dir); err == nil {
		if err := f.l.removeDriveOf(f.dir); err != nil {
			return nil, err
		}
		if err := os.Rename(f.dir, d.Path); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// damagedPath is where quarantine moves a folder of a generation, fixed so a retry finds what an earlier try moved.
func (l layout) damagedPath(repo int64, dir string, gen int64) string {
	if gen <= 0 {
		return ""
	}
	return filepath.Join(l.root, "worktrees", ".damaged", fmt.Sprintf("%d-%s-%d", repo, filepath.Base(dir), gen))
}

// adminOf finds the admin directory in the mirror whose gitdir names the folder, without reading the folder. It
// follows no symlink: metadata reached through one is left alone.
func (f *folder) adminOf() string {
	worktrees := filepath.Join(f.mirror, "worktrees")
	if err := f.l.realDirs(worktrees); err != nil {
		return ""
	}
	entries, err := os.ReadDir(worktrees)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		admin := filepath.Join(worktrees, e.Name())
		if !e.IsDir() || f.l.realDirs(admin) != nil || f.mine([]string{admin}, filepath.Join(admin, "gitdir")) != nil {
			continue // someone else's is never read
		}
		if back, err := readRegular(filepath.Join(admin, "gitdir")); err == nil && back == filepath.Join(f.dir, ".git") {
			return admin
		}
	}
	return ""
}

// save keeps a folder's unsaved work, as git stash --include-untracked records it, without changing the folder's
// files, index or HEAD: a commit of the index, one of the untracked files git doesn't ignore, and one of the working
// tree with HEAD and those two as parents, kept under refs/anorak/saved. It always makes new commits, so the message
// is there even when only commits were unsaved.
func (f *folder) save(admin, message string) (string, error) {
	commit, err := f.snapshotCommit(admin, message)
	if err != nil {
		return "", err
	}
	return f.keep(commit)
}

// snapshotCommit makes the commits save keeps, without a ref: the working tree's, whose parents are HEAD, the index
// and the untracked files git doesn't ignore, in that order.
func (f *folder) snapshotCommit(admin, message string) (string, error) {
	tmp, err := os.MkdirTemp(filepath.Join(f.l.root, "run"), "save-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	// every step works on copies of the index, so the folder's own, which git would otherwise rewrite, is untouched
	index, err := f.snapshot(admin, tmp)
	if err != nil {
		return "", err
	}
	env := append(slices.Clone(f.env), "GIT_AUTHOR_NAME=Anorak agent host", "GIT_AUTHOR_EMAIL=agent-host@anorak.invalid",
		"GIT_COMMITTER_NAME=Anorak agent host", "GIT_COMMITTER_EMAIL=agent-host@anorak.invalid")
	raw := func(index, stdin string, args ...string) (string, error) {
		return f.l.gitRaw(f.ctx, append(slices.Clone(env), "GIT_INDEX_FILE="+index), f.dir, stdin,
			append([]string{"--no-optional-locks", "--git-dir=" + admin, "--work-tree=" + f.dir}, args...)...)
	}
	git := func(index, stdin string, args ...string) (string, error) {
		out, err := raw(index, stdin, args...)
		return strings.TrimSpace(out), err
	}
	worktreeIndex := filepath.Join(tmp, "worktree")
	if b, err := os.ReadFile(index); err == nil {
		if err := os.WriteFile(worktreeIndex, b, 0o600); err != nil {
			return "", err
		}
	}
	head, err := git(index, "", "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	indexTree, err := git(index, "", "write-tree")
	if err != nil {
		return "", err
	}
	indexCommit, err := git(index, "", "commit-tree", indexTree, "-p", head, "-m", "the index of the saved work")
	if err != nil {
		return "", err
	}
	untracked, err := raw(index, "", "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return "", err
	}
	untrackedIndex := filepath.Join(tmp, "untracked")
	if untracked != "" {
		if _, err := git(untrackedIndex, untracked, "update-index", "--add", "-z", "--stdin"); err != nil {
			return "", err
		}
	}
	untrackedTree, err := git(untrackedIndex, "", "write-tree")
	if err != nil {
		return "", err
	}
	untrackedCommit, err := git(index, "", "commit-tree", untrackedTree, "-m", "the untracked files of the saved work")
	if err != nil {
		return "", err
	}
	if _, err := git(worktreeIndex, "", "add", "--all", "--", "."); err != nil {
		return "", err
	}
	tree, err := git(worktreeIndex, "", "write-tree")
	if err != nil {
		return "", err
	}
	return git(index, "", "commit-tree", tree, "-p", head, "-p", indexCommit, "-p", untrackedCommit, "-m", message)
}

func readRegularBytes(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is no regular file", path)
	}
	return os.ReadFile(path)
}

// keep points a new ref under refs/anorak/saved at commit. Refs are numbered per task, or for the project folder, and
// created only, so nothing is ever overwritten.
func (f *folder) keep(commit string) (string, error) {
	prefix := "refs/anorak/saved/task-" + strconv.FormatInt(f.req.Task, 10) + "/"
	if f.req.Kind == agent.WorkspaceProjectFolder {
		prefix = "refs/anorak/saved/project/"
	}
	refs, err := f.out(f.mirror, "--git-dir="+f.mirror, "for-each-ref", "--format=%(refname)", prefix)
	if err != nil {
		return "", err
	}
	var n int64
	for ref := range strings.FieldsSeq(refs) {
		if i, err := strconv.ParseInt(strings.TrimPrefix(ref, prefix), 10, 64); err == nil {
			n = max(n, i)
		}
	}
	for range 8 {
		n++
		ref := prefix + strconv.FormatInt(n, 10)
		if err := f.inMirror("update-ref", ref, commit, ""); err == nil {
			return ref, nil
		}
	}
	return "", errors.New("no free ref to keep the work under")
}

func (f *folder) position(admin string) (*Position, error) {
	commit, err := f.out(f.dir, "--git-dir="+admin, "--work-tree="+f.dir, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	branch, err := f.out(f.dir, "--git-dir="+admin, "--work-tree="+f.dir, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		branch = "" // detached
	}
	return &Position{Commit: commit, Branch: branch}, nil
}

// dirty reports staged or unstaged changes to tracked files, files marked skip-worktree or assume-unchanged included,
// or untracked files git doesn't ignore. It reads a copy of the index, so the folder's own stays as it was. In a
// same-files folder a repository of its own and a submodule's commit don't count, as its save never takes them.
func (f *folder) dirty(admin string) (bool, error) {
	tmp, err := f.tempDir()
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(tmp)
	index, err := f.snapshot(admin, tmp)
	if err != nil {
		return false, err
	}
	if f.req == nil || !f.req.SameFiles {
		status, err := f.withIndex(admin, index, "", "status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=dirty")
		return strings.TrimSpace(status) != "", err
	}
	status, err := f.withIndex(admin, index, "", "status", "--porcelain", "-z", "--untracked-files=all", "--ignore-submodules=all")
	if err != nil {
		return false, err
	}
	for e := range strings.SplitSeq(status, "\x00") {
		if e != "" && !(strings.HasPrefix(e, "?? ") && strings.HasSuffix(e, "/")) { // with every untracked file listed, only a repository of its own ends in a slash
			return true, nil
		}
	}
	return false, nil
}

func (f *folder) tempDir() (string, error) {
	return os.MkdirTemp(filepath.Join(f.l.root, "run"), "index-")
}

// snapshot copies the folder's index into tmp with every skip-worktree and assume-unchanged mark cleared, so git
// compares those files with the disk too, and no command touches the folder's own index.
func (f *folder) snapshot(admin, tmp string) (string, error) {
	index := filepath.Join(tmp, "index")
	if b, err := readRegularBytes(filepath.Join(admin, "index")); err == nil {
		if err := os.WriteFile(index, b, 0o600); err != nil {
			return "", err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	paths, err := f.withIndex(admin, index, "", "ls-files", "-z")
	if err != nil || paths == "" {
		return index, err
	}
	for _, flag := range []string{"--no-skip-worktree", "--no-assume-unchanged"} {
		if _, err := f.withIndex(admin, index, paths, "update-index", flag, "-z", "--stdin"); err != nil {
			return "", err
		}
	}
	return index, nil
}

// withIndex runs git in the folder on the given index file, taking no optional locks, and returns its raw output.
func (f *folder) withIndex(admin, index, stdin string, args ...string) (string, error) {
	env := append(slices.Clone(f.env), "GIT_INDEX_FILE="+index)
	return f.l.gitRaw(f.ctx, env, f.dir, stdin, append([]string{"--no-optional-locks", "--git-dir=" + admin, "--work-tree=" + f.dir}, args...)...)
}

// hostOnly reports commits reachable from rev that no refs/remotes/origin/* reaches. serverRefs don't count: a pull
// request's head kept there may be gone from the server.
func (f *folder) hostOnly(rev string) (bool, error) {
	n, err := f.out(f.mirror, "--git-dir="+f.mirror, "rev-list", "--count", rev, "--not", "--remotes=origin")
	return n != "0", err
}

func (f *folder) unsaved(admin string, at *Position) (bool, error) {
	dirty, err := f.dirty(admin)
	if err != nil || dirty {
		return dirty, err
	}
	return f.hostOnly(at.Commit)
}

// midChange reports whether a folder that was clean at start is somewhere a checkout to target can leave it: HEAD on
// either, and every path's index entry and file matching one of the two in content, type and mode, with no other
// untracked file. Anything else is left for the host's admin.
func (f *folder) midChange(admin string, start, target *Position) (bool, error) {
	pos, err := f.position(admin)
	if err != nil {
		return false, err
	}
	if pos.Commit != start.Commit && pos.Commit != target.Commit || pos.Branch != start.Branch && pos.Branch != target.Branch {
		return false, nil
	}
	tmp, err := f.tempDir()
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(tmp)
	index, err := f.snapshot(admin, tmp)
	if err != nil {
		return false, err
	}
	paths := func(args ...string) ([]string, error) {
		out, err := f.withIndex(admin, index, "", args...)
		return strings.FieldsFunc(out, func(r rune) bool { return r == 0 }), err
	}
	for _, cached := range []bool{true, false} {
		diff := []string{"diff", "--no-renames", "--ignore-submodules=dirty", "--name-only", "-z"}
		if cached {
			diff = append(diff, "--cached")
		}
		fromStart, err := paths(append(diff, start.Commit)...)
		if err != nil {
			return false, err
		}
		fromTarget, err := paths(append(diff, target.Commit)...)
		if err != nil {
			return false, err
		}
		for _, p := range fromStart {
			if slices.Contains(fromTarget, p) {
				return false, nil
			}
		}
	}
	untracked, err := paths("ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return false, err
	}
	for _, p := range untracked {
		if ok, err := f.writtenFromTarget(target.Commit, p); err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

// writtenFromTarget reports whether an untracked path is exactly what checking out target writes there: the same
// type and mode, and the same content, or for a symlink the same link, read without following it.
func (f *folder) writtenFromTarget(target, p string) (bool, error) {
	entry, err := f.out(f.mirror, "--git-dir="+f.mirror, "ls-tree", "--full-tree", target, "--", p)
	mode, rest, ok := strings.Cut(entry, " ")
	if err != nil || !ok {
		return false, err
	}
	_, blob, ok := strings.Cut(strings.SplitN(rest, "\t", 2)[0], " ")
	if !ok {
		return false, nil
	}
	path := filepath.Join(f.dir, p)
	fi, err := os.Lstat(path)
	if err != nil {
		return false, nil //nolint:nilerr // gone since git listed it
	}
	var content string
	switch {
	case mode == "120000" && fi.Mode()&os.ModeSymlink != 0:
		link, err := os.Readlink(path)
		if err != nil {
			return false, nil //nolint:nilerr // not a link we can read
		}
		content, err = f.l.gitIn(f.ctx, f.env, f.mirror, link, "--git-dir="+f.mirror, "hash-object", "--stdin")
		if err != nil {
			return false, err
		}
	case (mode == "100644" || mode == "100755") && fi.Mode().IsRegular() && (fi.Mode()&0o111 != 0) == (mode == "100755"):
		content, err = f.out(f.dir, "--git-dir="+f.mirror, "--work-tree="+f.dir, "hash-object", "--", p)
		if err != nil {
			return false, err
		}
	default:
		return false, nil
	}
	return content == blob, nil
}

func (f *folder) inMirror(args ...string) error {
	return f.l.git(f.ctx, f.env, f.mirror, append([]string{"--git-dir=" + f.mirror}, args...)...)
}

func (f *folder) inFolder(admin string, args ...string) error {
	return f.l.git(f.ctx, f.env, f.dir, append([]string{"--git-dir=" + admin, "--work-tree=" + f.dir}, args...)...)
}

func (f *folder) out(dir string, args ...string) (string, error) {
	return f.l.gitOut(f.ctx, f.env, dir, args...)
}

// try runs a git command that answers by its exit status: true for 0, false for 1.
func (f *folder) try(dir string, args ...string) (bool, error) {
	_, err := f.out(dir, args...)
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}
