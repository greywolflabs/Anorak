// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package memory

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/globallock"
)

// The owner's store is a bare git repo holding their notes on one branch, every change a commit: USER.md, MEMORY.md
// and repos/<repo id>.md. A repo's store holds its shared MEMORY.md the same way. Each records its owner's or repo's
// ID and a random incarnation in its git config, so nothing else at its path is ever taken for it.

const (
	branch         = "refs/heads/main"
	ownerKey       = "anorak.memoryowner"
	repoKey        = "anorak.memoryrepo"
	incarnationKey = "anorak.incarnation"
	reposDir       = "repos"
)

// ErrCollision is a store path holding something that isn't the owner's store.
var ErrCollision = errors.New("the memory store's path holds something else")

// ErrMoved is a write whose base isn't the store's head any more: someone changed the notes meanwhile.
var ErrMoved = errors.New("the notes changed meanwhile")

// File is the store's path of a note: the repo's for NoteMine, and MEMORY.md of the repo's own store for NoteRepo.
func File(n Note, repoID int64) string {
	switch n {
	case NoteUser:
		return "USER.md"
	case NoteMemory, NoteRepo:
		return "MEMORY.md"
	}
	return reposDir + "/" + strconv.FormatInt(repoID, 10) + ".md"
}

// CreateStore makes the owner's store unless it is there already. The caller holds the owner's memory lock, which
// keeps the path from appearing between the check and the rename.
func CreateStore(ctx context.Context, store git.RepositoryFacade, ownerID int64) error {
	return create(ctx, store, ownerKey, ownerID)
}

// CreateRepoStore makes the repo's store unless it is there already, under the repo's memory lock.
func CreateRepoStore(ctx context.Context, store git.RepositoryFacade, repoID int64) error {
	return create(ctx, store, repoKey, repoID)
}

func create(ctx context.Context, store git.RepositoryFacade, key string, id int64) error {
	path := gitrepo.RepoLocalPath(store)
	switch info, err := os.Lstat(path); {
	case err == nil && info.IsDir():
		return owned(ctx, store, key, id)
	case err == nil:
		return ErrCollision // never through a link
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temp, err := os.MkdirTemp(filepath.Dir(path), filepath.Base(path)+".tmp-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	if err := gitcmd.NewCommand("init", "--bare", "--quiet", "--template=").AddDynamicArguments(temp).Run(ctx); err != nil {
		return err
	}
	staged := gitrepo.RepositoryUnmanaged(temp)
	for key, value := range map[string]string{key: strconv.FormatInt(id, 10), incarnationKey: rand.Text()} {
		if _, _, err := gitcmd.NewCommand("config", "--local").AddDynamicArguments(key, value).WithRepo(staged).RunStdString(ctx); err != nil {
			return err
		}
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return ErrCollision
	}
	return os.Rename(temp, path)
}

// Head is the store's head commit, empty before its first change.
func Head(ctx context.Context, store git.RepositoryFacade) (string, error) {
	stdout, _, err := gitcmd.NewCommand("rev-parse", "--verify", "--quiet").AddDynamicArguments(branch + "^{commit}").WithRepo(store).RunStdString(ctx)
	if gitcmd.IsErrorExitCode(err, 1) {
		return "", nil
	}
	return strings.TrimSpace(stdout), err
}

// RepoNotes are the IDs of the repos the store holds a note of at its head, none for a store without one.
func RepoNotes(ctx context.Context, store git.RepositoryFacade) ([]int64, error) {
	if _, err := os.Lstat(gitrepo.RepoLocalPath(store)); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	stdout, _, err := gitcmd.NewCommand("ls-tree", "-r", "-z", "--name-only").AddDynamicArguments(branch).AddDashesAndList(reposDir + "/").WithRepo(store).RunStdString(ctx)
	if err != nil {
		if head, headErr := Head(ctx, store); headErr == nil && head == "" {
			return nil, nil // made, before its first change
		}
		return nil, err
	}
	var ids []int64
	for name := range strings.SplitSeq(stdout, "\x00") {
		file, ok := strings.CutPrefix(name, reposDir+"/")
		if id, err := strconv.ParseInt(strings.TrimSuffix(file, ".md"), 10, 64); ok && strings.HasSuffix(file, ".md") && err == nil {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// Read is the files at commit, empty for a file it doesn't hold or an empty commit.
func Read(ctx context.Context, store git.RepositoryFacade, commit string, files ...string) (map[string]string, error) {
	out := make(map[string]string, len(files))
	if commit == "" {
		return out, nil
	}
	for _, f := range files {
		stdout, _, err := gitcmd.NewCommand("cat-file", "blob").AddDynamicArguments(commit + ":" + f).WithRepo(store).RunStdString(ctx)
		if err != nil {
			if exists, existsErr := hasPath(ctx, store, commit, f); existsErr != nil || exists {
				return nil, errors.Join(err, existsErr)
			}
			continue
		}
		out[f] = stdout
	}
	return out, nil
}

func hasPath(ctx context.Context, store git.RepositoryFacade, commit, file string) (bool, error) {
	stdout, _, err := gitcmd.NewCommand("ls-tree", "--name-only").AddDynamicArguments(commit).AddDashesAndList(file).WithRepo(store).RunStdString(ctx)
	return strings.TrimSpace(stdout) != "", err
}

// Change is a file's new content, or its removal when Remove is set.
type Change struct {
	Content string
	Remove  bool
}

// Write commits the changes on top of base, which must still be the store's head ("" for a store without one), and
// moves the head to it with a compare-and-swap, so a write made meanwhile is never lost: it returns ErrMoved instead.
// A file left empty is removed.
func Write(ctx context.Context, store git.RepositoryFacade, base string, changes map[string]Change, message string, sig *git.Signature) (string, error) {
	root, err := lsTree(ctx, store, base, "")
	if err != nil {
		return "", err
	}
	repos, err := lsTree(ctx, store, base, reposDir)
	if err != nil {
		return "", err
	}
	for file, c := range changes {
		entries, name := root, file
		if dir, rest, ok := strings.Cut(file, "/"); ok {
			if dir != reposDir || strings.Contains(rest, "/") {
				return "", fmt.Errorf("not a memory file: %q", file)
			}
			entries, name = repos, rest
		}
		if c.Remove || c.Content == "" {
			delete(entries, name)
			continue
		}
		blob, _, err := gitcmd.NewCommand("hash-object", "-w", "--stdin").WithRepo(store).WithStdinBytes([]byte(c.Content)).RunStdString(ctx)
		if err != nil {
			return "", err
		}
		entries[name] = "100644 blob " + strings.TrimSpace(blob)
	}
	delete(root, reposDir)
	if len(repos) > 0 {
		tree, err := mktree(ctx, store, repos)
		if err != nil {
			return "", err
		}
		root[reposDir] = "040000 tree " + tree
	}
	tree, err := mktree(ctx, store, root)
	if err != nil {
		return "", err
	}
	when := sig.When.Format(time.RFC3339)
	env := append(os.Environ(),
		"GIT_AUTHOR_NAME="+sig.Name, "GIT_AUTHOR_EMAIL="+sig.Email, "GIT_AUTHOR_DATE="+when,
		"GIT_COMMITTER_NAME="+sig.Name, "GIT_COMMITTER_EMAIL="+sig.Email, "GIT_COMMITTER_DATE="+when,
	)
	cmd := gitcmd.NewCommand("commit-tree", "--no-gpg-sign", "-F", "-").AddDynamicArguments(tree)
	if base != "" {
		cmd.AddArguments("-p").AddDynamicArguments(base)
	}
	commit, _, err := cmd.WithEnv(env).WithRepo(store).WithStdinBytes([]byte(message)).RunStdString(ctx)
	if err != nil {
		return "", err
	}
	commit = strings.TrimSpace(commit)
	old := base
	if old == "" {
		old = strings.Repeat("0", len(commit))
	}
	if _, _, err := gitcmd.NewCommand("update-ref").AddDynamicArguments(branch, commit, old).WithRepo(store).RunStdString(ctx); err != nil {
		if head, headErr := Head(ctx, store); headErr == nil && head != base {
			return "", ErrMoved
		}
		return "", err
	}
	return commit, nil
}

// lsTree is a directory's entries at commit as name to "mode type id", none for a commit or directory that has none.
func lsTree(ctx context.Context, store git.RepositoryFacade, commit, dir string) (map[string]string, error) {
	entries := map[string]string{}
	if commit == "" {
		return entries, nil
	}
	treeish := commit + "^{tree}"
	if dir != "" {
		if exists, err := hasPath(ctx, store, commit, dir); err != nil || !exists {
			return entries, err
		}
		treeish = commit + ":" + dir
	}
	stdout, _, err := gitcmd.NewCommand("ls-tree", "-z").AddDynamicArguments(treeish).WithRepo(store).RunStdString(ctx)
	if err != nil {
		return nil, err
	}
	for line := range strings.SplitSeq(stdout, "\x00") {
		if entry, name, ok := strings.Cut(line, "\t"); ok {
			entries[name] = entry
		}
	}
	return entries, nil
}

func mktree(ctx context.Context, store git.RepositoryFacade, entries map[string]string) (string, error) {
	var in strings.Builder
	for name, entry := range entries {
		in.WriteString(entry + "\t" + name + "\n")
	}
	stdout, _, err := gitcmd.NewCommand("mktree").WithRepo(store).WithStdinBytes([]byte(in.String())).RunStdString(ctx)
	return strings.TrimSpace(stdout), err
}

// owned refuses a store path that doesn't hold the store of the owner, or repo, key and id name.
func owned(ctx context.Context, store git.RepositoryFacade, key string, id int64) error {
	if got, err := configGet(ctx, store, key); err != nil || got != strconv.FormatInt(id, 10) {
		return ErrCollision
	}
	return nil
}

func configGet(ctx context.Context, repo git.RepositoryFacade, key string) (string, error) {
	stdout, _, err := gitcmd.NewCommand("config", "--local", "--get").AddDynamicArguments(key).WithRepo(repo).RunStdString(ctx)
	if gitcmd.IsErrorExitCode(err, 1) {
		return "", nil
	}
	return strings.TrimSpace(stdout), err
}

// StoreOf is the owner's store, under the repositories root by their ID, so a rename never moves it; no account can
// be named like its directory, which starts with a dot.
func StoreOf(ownerID int64) git.RepositoryFacade {
	id := strconv.FormatInt(ownerID, 10)
	return gitrepo.RepositoryManaged("anorak-memory-"+id, filepath.Join(".anorak-memory", id+".git"))
}

// StoreOwners are the IDs of the people who have a store, read from its directory's names: a store being made, under
// a temporary name, isn't one yet.
func StoreOwners() ([]int64, error) {
	dir := filepath.Dir(gitrepo.RepoLocalPath(StoreOf(0)))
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

// LockKey is the lock over the owner's store, which every change holds.
func LockKey(ownerID int64) string {
	return "anorak_memory_" + strconv.FormatInt(ownerID, 10)
}

// RepoStoreOf is the repo's store, by its ID beside the owners' stores.
func RepoStoreOf(repoID int64) git.RepositoryFacade {
	id := strconv.FormatInt(repoID, 10)
	return gitrepo.RepositoryManaged("anorak-memory-repo-"+id, filepath.Join(".anorak-memory", reposDir, id+".git"))
}

// RepoLockKey is the lock over the repo's store, which every read-modify-write of it and its removal hold.
func RepoLockKey(repoID int64) string {
	return "anorak_memory_repo_" + strconv.FormatInt(repoID, 10)
}

// RemoveRepoStore removes the repo's store, as when the repo is deleted: the caller has removed its row first, so
// a change waiting on the lock finds the repo gone and makes no store again.
func RemoveRepoStore(ctx context.Context, repoID int64) error {
	release, err := globallock.Lock(ctx, RepoLockKey(repoID))
	if err != nil {
		return err
	}
	defer release()
	store := RepoStoreOf(repoID)
	if _, err := os.Lstat(gitrepo.RepoLocalPath(store)); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := owned(ctx, store, repoKey, repoID); err != nil {
		return err
	}
	return os.RemoveAll(gitrepo.RepoLocalPath(store))
}

// RemoveFile removes a file from the owner's store, if the store has it, as when its repo is deleted. The store's
// history keeps it, as git keeps what it once held.
func RemoveFile(ctx context.Context, ownerID int64, file, message string, sig *git.Signature) error {
	store := StoreOf(ownerID)
	if _, err := os.Lstat(gitrepo.RepoLocalPath(store)); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	release, err := globallock.Lock(ctx, LockKey(ownerID))
	if err != nil {
		return err
	}
	defer release()
	if err := owned(ctx, store, ownerKey, ownerID); err != nil {
		return err
	}
	head, err := Head(ctx, store)
	if err != nil || head == "" {
		return err
	}
	if exists, err := hasPath(ctx, store, head, file); err != nil || !exists {
		return err
	}
	_, err = Write(ctx, store, head, map[string]Change{file: {Remove: true}}, message, sig)
	return err
}

// RemoveStore removes the owner's store, as when their account is deleted.
func RemoveStore(ctx context.Context, ownerID int64) error {
	release, err := globallock.Lock(ctx, LockKey(ownerID))
	if err != nil {
		return err
	}
	defer release()
	store := StoreOf(ownerID)
	if _, err := os.Lstat(gitrepo.RepoLocalPath(store)); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := owned(ctx, store, ownerKey, ownerID); err != nil {
		return err
	}
	return os.RemoveAll(gitrepo.RepoLocalPath(store))
}

// FileChange is a commit that changed a file, for its history.
type FileChange struct {
	Commit  string
	Parent  string // empty for the store's first commit
	When    time.Time
	Message string // the whole message: its subject, and its trailers
}

// Log is the latest changes of a file at head, newest first, at most limit.
func Log(ctx context.Context, store git.RepositoryFacade, head, file string, limit int) ([]FileChange, error) {
	if head == "" {
		return nil, nil
	}
	stdout, _, err := gitcmd.NewCommand("log", logFormat).AddOptionFormat("--max-count=%d", limit).
		AddDynamicArguments(head).AddDashesAndList(file).WithRepo(store).RunStdString(ctx)
	if err != nil {
		return nil, err
	}
	return logRecords(stdout), nil
}

const logFormat = "--format=%H%x00%P%x00%ct%x00%B%x1e"

func logRecords(stdout string) []FileChange {
	var changes []FileChange
	for record := range strings.SplitSeq(stdout, "\x1e") {
		parts := strings.SplitN(strings.TrimSpace(record), "\x00", 4)
		if len(parts) != 4 {
			continue
		}
		unix, _ := strconv.ParseInt(parts[2], 10, 64)
		parent, _, _ := strings.Cut(parts[1], " ")
		changes = append(changes, FileChange{Commit: parts[0], Parent: parent, When: time.Unix(unix, 0), Message: strings.TrimSpace(parts[3])})
	}
	return changes
}

// Versions is the file as each change left it and as it was before, by commit, in one git process. A commit that
// doesn't hold the file, as before the change that made it, reads as empty.
func Versions(ctx context.Context, store git.RepositoryFacade, file string, changes []FileChange) (after, before map[string]string, err error) {
	var in strings.Builder
	for _, c := range changes {
		in.WriteString(c.Commit + ":" + file + "\n")
		if c.Parent != "" {
			in.WriteString(c.Parent + ":" + file + "\n")
		}
	}
	after, before = make(map[string]string, len(changes)), make(map[string]string, len(changes))
	if len(changes) == 0 {
		return after, before, nil
	}
	stdout, _, runErr := gitcmd.NewCommand("cat-file", "--batch").WithRepo(store).WithStdinBytes([]byte(in.String())).RunStdBytes(ctx)
	if runErr != nil {
		return nil, nil, runErr
	}
	next := func() (string, error) { // one object of the batch: "<id> blob <size>\n<content>\n", or "<name> missing\n"
		header, rest, ok := bytes.Cut(stdout, []byte("\n"))
		if !ok {
			return "", errors.New("cat-file: short answer")
		}
		if bytes.HasSuffix(header, []byte(" missing")) {
			stdout = rest
			return "", nil
		}
		fields := strings.Fields(string(header))
		if len(fields) != 3 || fields[1] != "blob" {
			return "", fmt.Errorf("cat-file: unexpected %q", header)
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil || size+1 > len(rest) {
			return "", fmt.Errorf("cat-file: bad size in %q", header)
		}
		content := string(rest[:size])
		stdout = rest[size+1:]
		return content, nil
	}
	for _, c := range changes {
		if after[c.Commit], err = next(); err != nil {
			return nil, nil, err
		}
		if c.Parent != "" {
			if before[c.Commit], err = next(); err != nil {
				return nil, nil, err
			}
		}
	}
	return after, before, nil
}

// Changed reports whether commit, given by its full ID, is in head's history and changed file.
func Changed(ctx context.Context, store git.RepositoryFacade, head, commit, file string) (bool, error) {
	if _, err := git.NewIDFromString(commit); err != nil || head == "" || len(commit) != len(head) {
		return false, nil //nolint:nilerr // a malformed ID is no change of the note
	}
	if _, _, err := gitcmd.NewCommand("cat-file", "-e").AddDynamicArguments(commit + "^{commit}").WithRepo(store).RunStdString(ctx); err != nil {
		return false, nil //nolint:nilerr // an unknown commit is no change of the note
	}
	if _, _, err := gitcmd.NewCommand("merge-base", "--is-ancestor").AddDynamicArguments(commit, head).WithRepo(store).RunStdString(ctx); gitcmd.IsErrorExitCode(err, 1) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	stdout, _, err := gitcmd.NewCommand("diff-tree", "--no-commit-id", "--name-only", "-r", "--root").AddDynamicArguments(commit).
		AddDashesAndList(file).WithRepo(store).RunStdString(ctx)
	return strings.TrimSpace(stdout) != "", err
}

// Before is a file as it was before commit, a commit of the store: empty when commit made it, or is the store's first.
func Before(ctx context.Context, store git.RepositoryFacade, commit, file string) (string, error) {
	parent, _, err := gitcmd.NewCommand("rev-parse", "--verify", "--quiet").AddDynamicArguments(commit + "^").WithRepo(store).RunStdString(ctx)
	if gitcmd.IsErrorExitCode(err, 1) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	files, readErr := Read(ctx, store, strings.TrimSpace(parent), file)
	return files[file], readErr
}
