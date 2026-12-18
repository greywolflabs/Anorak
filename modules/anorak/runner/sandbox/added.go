// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gitea.dev/modules/anorak/agent"
)

// A task's added repos on the host (docs/anorak/agents.md, "Added repos on agent hosts"): each is a folder inside the
// task's, .anorak-repos/<owner>/<name>, a worktree of the person's mirror of that repo, with a record of its own beside
// the task folder's. None of them reaches the server as a workspace: before one goes, its unsaved work is kept in the
// person's mirror of its own repo, whose save carries it, so an added repo's code never lands in home's saved work.

// addedKeptRefs is where a child's unsaved work is kept in its repo's mirror, under the child's generation, which says
// nothing of the task's home repo.
const addedKeptRefs = "refs/anorak/saved/added/"

// addedKeptMessage is the message of the commit a child's work is kept in: the repo's mirror save shows it to readers
// of that repo, who may not read home.
const addedKeptMessage = "Work an agent left in this repository's folder of a task, kept before the folder was removed"

// addedExclude keeps the children out of the task folder's own status and saves, in the home mirror's info/exclude.
const addedExclude = "/" + agent.AddedReposDir + "/"

// AddedTarget is the added repo a prepare is for, inside the task folder its request names.
type AddedTarget struct {
	Repo   int64  `json:"repo"`
	Folder string `json:"folder"`
}

// AddedRequest is the launcher's added operation on a task folder's added repos:
//   - root checks the task folder may hold them, and has the home mirror ignore them: Taken says why not;
//   - keep keeps one's unsaved work in its repo's mirror, under a new ref of its generation, running no git in a folder
//     that fails validation: Kept is the ref, empty when nothing needed keeping, and Failed why its work can't be kept;
//   - remove deletes one, its admin directory in its repo's mirror, and the folders between it and the task's once
//     they are empty.
type AddedRequest struct {
	Op     string              `json:"op"`
	Repo   int64               `json:"repo"` // the task's home repo
	Kind   agent.WorkspaceKind `json:"kind"` // the task folder's: build or plan
	Task   int64               `json:"task"`
	Added  int64               `json:"added,omitempty"`
	Folder string              `json:"folder,omitempty"`
	Gen    int64               `json:"gen,omitempty"`
	Known  []string            `json:"known,omitempty"` // root: the folders the host's records hold
}

type AddedResponse struct {
	Taken  string `json:"taken,omitempty"`
	Kept   string `json:"kept,omitempty"`
	Failed string `json:"failed,omitempty"`
}

// addedDir is an added repo's folder inside a task folder, for a folder name AddedRepoFolder makes.
func (l layout) addedDir(repo int64, kind agent.WorkspaceKind, task int64, folder string) (string, error) {
	if repo <= 0 || task <= 0 || kind != agent.WorkspaceBuild && kind != agent.WorkspacePlan || !agent.ValidAddedRepoFolder(folder) {
		return "", errors.New("an added repo's folder needs a repository, a task's build folder or planning copy, and .anorak-repos/<owner>/<name>")
	}
	return filepath.Join(l.workspace(repo, kind, task), filepath.FromSlash(folder)), nil
}

// makeAddedDirs makes the folders between a task folder and an added repo's, private, refusing any that is a symlink
// or no directory. The task folder itself is left as git made it.
func (l layout) makeAddedDirs(dir string) error {
	if err := l.realDirs(dir); err != nil {
		return err
	}
	for _, d := range []string{filepath.Dir(filepath.Dir(dir)), filepath.Dir(dir)} {
		if err := os.Mkdir(d, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		if fi, err := os.Lstat(d); err != nil || !fi.IsDir() {
			return fmt.Errorf("%s is not a directory of the sandbox", d)
		}
	}
	return nil
}

// addedOf is the folders of an exec's added repos inside its workspace dir, each a real directory of the sandbox; the
// project folder has none.
func (l layout) addedOf(dir string, folders []string) ([]string, error) {
	if len(folders) > 0 && filepath.Base(dir) == "project" {
		return nil, errors.New("the project folder has no added repos")
	}
	out := make([]string, 0, len(folders))
	for _, folder := range folders {
		if !agent.ValidAddedRepoFolder(folder) {
			return nil, fmt.Errorf("%q is not an added repo's folder", folder)
		}
		d := filepath.Join(dir, filepath.FromSlash(folder))
		if err := l.realDirs(d); err != nil {
			return nil, err
		}
		if fi, err := os.Lstat(d); err != nil || !fi.IsDir() {
			return nil, fmt.Errorf("%s is not a directory of the sandbox", d)
		}
		out = append(out, d)
	}
	return out, nil
}

// PushListRequest replaces a running attempt's push list (see writePushList).
type PushListRequest struct {
	Attempt string   `json:"attempt"`
	Repos   []string `json:"repos"`
}

var attemptIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// pushListAge is how long an attempt's push list stays after its last write, far longer than any lease.
const pushListAge = 7 * 24 * time.Hour

func (l layout) pushList(attempt string) string { return filepath.Join(l.root, "run", "push", attempt) }

// writePushList writes the repositories an attempt's token pushes to besides its own, one owner/name a line, where the
// credential helper reads them on every call, so a list changed mid-turn takes effect at once. The file is replaced by
// rename, which never follows a symlink, and lists left by attempts long over are removed. Which token the helper
// sends is advisory: the server checks every push.
func (l layout) writePushList(attempt string, repos []string) error {
	if !attemptIDRe.MatchString(attempt) {
		return errors.New("a push list needs an attempt ID")
	}
	dir := filepath.Dir(l.pushList(attempt))
	if err := l.private(dir); err != nil {
		return err
	}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > pushListAge {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
	return writePrivate(l.pushList(attempt), []byte(strings.ReplaceAll(pushRepos(repos), " ", "\n")+"\n"), 0o600)
}

func (l layout) added(ctx context.Context, c *AdminConfig, osUser string, owner *int, req *AddedRequest) (*AddedResponse, error) {
	switch req.Op {
	case "root":
		return l.addedRoot(ctx, c, osUser, owner, req)
	case "keep":
		return l.keepAdded(ctx, c, osUser, owner, req)
	case "remove":
		return &AddedResponse{}, l.removeAdded(ctx, c, osUser, owner, req)
	}
	return nil, fmt.Errorf("added has no operation %q", req.Op)
}

// addedRoot checks that the task folder's .anorak-repos is the host's to use: the home repo tracks nothing there, in
// HEAD's tree or the index, and on disk it holds only the folders the host's records know, two levels of plain
// directories. It then has the home mirror's info/exclude ignore it, kept as it was otherwise.
func (l layout) addedRoot(ctx context.Context, c *AdminConfig, osUser string, owner *int, req *AddedRequest) (*AddedResponse, error) {
	if req.Repo <= 0 || req.Task <= 0 || req.Kind != agent.WorkspaceBuild && req.Kind != agent.WorkspacePlan {
		return nil, errors.New("root needs a repository and a task's build folder or planning copy")
	}
	mirror := l.mirror(req.Repo)
	f := &folder{l: l, ctx: ctx, env: l.exportEnv(c, osUser), mirror: mirror, dir: l.workspace(req.Repo, req.Kind, req.Task), owner: owner, req: &PrepareRequest{Repo: req.Repo, Task: req.Task, Kind: req.Kind}}
	admin, err := f.validate()
	if err != nil {
		return nil, err
	}
	for _, args := range [][]string{{"ls-tree", "--name-only", "HEAD", "--", agent.AddedReposDir}, {"ls-files", "--stage", "--", agent.AddedReposDir}} {
		out, err := f.out(f.dir, append([]string{"--git-dir=" + admin, "--work-tree=" + f.dir}, args...)...)
		if err != nil {
			return nil, err
		}
		if out != "" {
			return &AddedResponse{Taken: "the repository itself has files in " + agent.AddedReposDir}, nil
		}
	}
	if taken := l.untrackedAdded(f.dir, req.Known); taken != "" {
		return &AddedResponse{Taken: taken}, nil
	}
	return &AddedResponse{}, l.excludeAdded(mirror)
}

// untrackedAdded is why the folder's .anorak-repos holds something the host didn't make, empty when it doesn't.
func (l layout) untrackedAdded(dir string, known []string) string {
	root := filepath.Join(dir, agent.AddedReposDir)
	fi, err := os.Lstat(root)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return ""
	case err != nil || !fi.IsDir():
		return agent.AddedReposDir + " is there already, and isn't a folder the agent host made"
	}
	owners, err := os.ReadDir(root)
	if err != nil {
		return agent.AddedReposDir + " can't be read"
	}
	for _, o := range owners {
		if !o.IsDir() || o.Type()&fs.ModeSymlink != 0 {
			return agent.AddedReposDir + "/" + o.Name() + " isn't a folder the agent host made"
		}
		names, err := os.ReadDir(filepath.Join(root, o.Name()))
		if err != nil {
			return agent.AddedReposDir + "/" + o.Name() + " can't be read"
		}
		for _, n := range names {
			folder := agent.AddedReposDir + "/" + o.Name() + "/" + n.Name()
			if !n.IsDir() || n.Type()&fs.ModeSymlink != 0 || !slices.Contains(known, folder) {
				return folder + " is there already, and isn't a folder the agent host made"
			}
		}
	}
	return ""
}

// usesAdded reports whether the mirror's folders have held added repos' folders, by its info/exclude, which only then
// names them; a repo whose own files are in .anorak-repos never does.
func usesAdded(mirror string) bool {
	b, err := readRegularBytes(filepath.Join(mirror, "info", "exclude"))
	return err == nil && slices.Contains(strings.Split(string(b), "\n"), addedExclude)
}

// excludeAdded adds addedExclude to the mirror's info/exclude, which every folder made from it shares, once, keeping
// what is there; a crash leaves the old file or the new one.
func (l layout) excludeAdded(mirror string) error {
	info := filepath.Join(mirror, "info")
	if err := l.realDirs(info); err != nil {
		return err
	}
	if err := os.MkdirAll(info, 0o700); err != nil {
		return err
	}
	path := filepath.Join(info, "exclude")
	old, err := readRegularBytes(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if slices.Contains(strings.Split(string(old), "\n"), addedExclude) {
		return nil
	}
	if len(old) > 0 && !bytes.HasSuffix(old, []byte("\n")) {
		old = append(old, '\n')
	}
	return writePrivate(path, append(old, addedExclude+"\n"...), 0o600)
}

// keepAdded keeps a child's unsaved work in its repo's mirror. A folder that validates is snapshotted as save keeps
// one, and kept only when it holds staged, unstaged or untracked changes or commits the server lacks; one that doesn't
// is kept whole, every file and its admin directory, as a quarantined folder's clear saves it, with no git run in it.
// The ref and its objects are synced before the answer, so the folder can go after it.
func (l layout) keepAdded(ctx context.Context, c *AdminConfig, osUser string, owner *int, req *AddedRequest) (*AddedResponse, error) {
	dir, err := l.addedDir(req.Repo, req.Kind, req.Task, req.Folder)
	if err != nil {
		return nil, err
	}
	if req.Added <= 0 || req.Added == req.Repo || req.Gen <= 0 {
		return nil, errors.New("keep needs the added repo and the folder's generation")
	}
	if err := l.realDirs(dir); err != nil {
		return &AddedResponse{Failed: err.Error()}, nil
	}
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return &AddedResponse{}, nil
	}
	mirror := l.mirror(req.Added)
	if err := l.realDirs(filepath.Join(mirror, "worktrees")); err != nil {
		return nil, err
	}
	env := append(l.exportEnv(c, osUser), "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.fsync", "GIT_CONFIG_VALUE_0=all")
	f := &folder{l: l, ctx: ctx, env: env, mirror: mirror, dir: dir, owner: owner, req: &PrepareRequest{Repo: req.Added, Task: req.Task, Kind: req.Kind}}
	ref, err := f.nextKept(req.Gen)
	if err != nil {
		return nil, err
	}
	if admin, err := f.validate(); err == nil {
		pos, err := f.position(admin)
		if err != nil {
			return nil, err
		}
		if unsaved, err := f.unsaved(admin, pos); err != nil || !unsaved {
			return &AddedResponse{}, err
		}
		commit, err := f.snapshotCommit(admin, addedKeptMessage)
		if err != nil {
			return nil, err
		}
		if err := f.inMirror("update-ref", ref, commit, ""); err != nil {
			return nil, err
		}
		return &AddedResponse{Kept: ref}, nil
	}
	failed, err := f.keepRaw(ref)
	if err != nil || failed != "" {
		return &AddedResponse{Failed: failed}, err
	}
	return &AddedResponse{Kept: ref}, nil
}

// nextKept is the next free ref of a child's generation.
func (f *folder) nextKept(gen int64) (string, error) {
	prefix := addedKeptRefs + strconv.FormatInt(gen, 10) + "/"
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
	return prefix + strconv.FormatInt(n+1, 10), nil
}

// keepRaw keeps a folder that fails validation whole, under ref: its files under files/ and its admin directory, but
// what git runs and gitdir, which names the home task's folder, under admin/, on its HEAD and its index where the
// mirror holds them.
func (f *folder) keepRaw(ref string) (string, error) {
	admin, failed := f.exportAdmin()
	if failed != "" {
		return failed, nil
	}
	root, err := os.OpenRoot(f.dir)
	if err != nil {
		return fmt.Sprintf("%s can't be read: %v", f.dir, cause(err)), nil
	}
	defer root.Close()
	files, failed := walkTree(root, f.dir, "files", true)
	if failed != "" {
		return failed, nil
	}
	if admin != "" {
		adminRoot, err := os.OpenRoot(admin)
		if err != nil {
			return fmt.Sprintf("%s can't be read: %v", admin, cause(err)), nil
		}
		defer adminRoot.Close()
		kept, failed := walkTree(adminRoot, admin, "admin", false, "gitdir")
		if failed != "" {
			return failed, nil
		}
		files = append(files, kept...)
	}
	git := func(args ...string) (string, error) {
		return f.l.gitOut(f.ctx, f.env, f.mirror, append([]string{"--git-dir=" + f.mirror}, args...)...)
	}
	var parents []string
	head, _ := quarantinedHead(admin, git)
	if head != "" {
		parents = append(parents, head)
	}
	staged, err := f.l.stagedCommit(f.ctx, f.env, f.mirror, admin, head)
	if err != nil {
		return "", err
	}
	if staged != "" {
		parents = append(parents, staged)
	}
	return f.l.fastImport(f.ctx, f.env, f.mirror, ref, addedKeptMessage, parents, files)
}

// removeAdded deletes a child, then its admin directory in its repo's mirror, found by its gitdir without reading the
// folder, and prunes what else of the mirror's worktrees is gone; then the empty folders between it and the task's.
func (l layout) removeAdded(ctx context.Context, c *AdminConfig, osUser string, owner *int, req *AddedRequest) error {
	dir, err := l.addedDir(req.Repo, req.Kind, req.Task, req.Folder)
	if err != nil {
		return err
	}
	if req.Added <= 0 || req.Added == req.Repo {
		return errors.New("remove needs the added repo")
	}
	if err := l.realDirs(dir); err != nil {
		return err
	}
	mirror := l.mirror(req.Added)
	f := &folder{l: l, ctx: ctx, env: l.exportEnv(c, osUser), mirror: mirror, dir: dir, owner: owner, req: &PrepareRequest{Repo: req.Added, Task: req.Task, Kind: req.Kind}}
	admin := f.adminOf()
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if admin != "" {
		if err := os.RemoveAll(admin); err != nil {
			return err
		}
	}
	if _, err := os.Lstat(mirror); err == nil {
		if err := f.inMirror("worktree", "prune"); err != nil {
			return err
		}
	}
	for _, d := range []string{filepath.Dir(dir), filepath.Dir(filepath.Dir(dir))} {
		if err := os.Remove(d); err != nil && !errors.Is(err, fs.ErrNotExist) {
			break // another child's, or something an agent put there: left as it is
		}
	}
	if err := syncDir(l.workspace(req.Repo, req.Kind, req.Task)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
