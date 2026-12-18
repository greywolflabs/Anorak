// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gitea.dev/modules/anorak/agent"
)

// escapePrefix goes in front of a name a folder export keeps that git refuses in a tree, or checks the content of, such
// as .git: and once more in front of a name that already has it, so no two names meet. Restoring takes one off.
const escapePrefix = "~anorak~"

var (
	refusedNames = []string{".git", ".gitmodules", ".gitattributes", ".gitignore", ".mailmap"}
	// refusedShort are the NTFS short names of refusedNames, as git's fsck knows them
	refusedShort = regexp.MustCompile(`^(git|gitmod|gi7eba|gitatt|gi7d29|gitign|gi250a|mailma|maba30)~[0-9]+$`)
)

// refused reports whether git refuses a tree entry of this name, or reads its content as its own, on some filesystem:
// whatever its case, the characters HFS ignores, NTFS's trailing dots and spaces, streams and short names.
func refused(name string) bool {
	n := strings.Map(func(r rune) rune {
		if 0x200c <= r && r <= 0x200f || 0x202a <= r && r <= 0x202e || 0x206a <= r && r <= 0x206f || r == 0xfeff {
			return -1
		}
		return r
	}, name)
	if i := strings.IndexByte(n, ':'); i >= 0 {
		n = n[:i]
	}
	n = strings.ToLower(strings.TrimRight(n, ". "))
	return slices.Contains(refusedNames, n) || refusedShort.MatchString(n)
}

func unprefixed(name string) string {
	for strings.HasPrefix(name, escapePrefix) {
		name = name[len(escapePrefix):]
	}
	return name
}

// escapeName is a name as a folder export keeps it.
func escapeName(name string) string {
	if refused(unprefixed(name)) {
		return escapePrefix + name
	}
	return name
}

// unescapeName is the name escapeName kept as name.
func unescapeName(name string) string {
	if strings.HasPrefix(name, escapePrefix) && refused(unprefixed(name)) {
		return name[len(escapePrefix):]
	}
	return name
}

// adminSkipped are what a quarantined folder's admin directory holds that is git's to run, not the folder's state.
var adminSkipped = []string{"config", "config.worktree", "hooks"}

// treeEntry is one file a folder export keeps: its path in the snapshot's tree, where it is on disk, and its mode.
type treeEntry struct {
	name, path string
	root       *os.Root // read only through it, so nothing outside the walked directory is ever reached
	rel        string
	mode       string      // 100644, 100755 or 120000
	info       fs.FileInfo // as the walk saw it, so a file swapped in since is refused
}

// exportFolder snapshots a quarantined folder for its clear: every regular file and symlink in it, ignored ones too,
// symlinks never followed, under files/, and every file of its admin directory in the mirror but its config and hooks,
// raw, under admin/. Its parents are the commit its HEAD named and a commit of its index, each when the mirror holds
// it; the manifest says which it couldn't have. A file git can't hold, one that can't be read, or one changed while it
// is read answers why instead, and nothing is saved. A folder already gone answers nil.
func (l layout) exportFolder(ctx context.Context, env []string, mirror string, uid int, req *ExportRequest, git func(...string) (string, error)) (*agent.SaveManifest, string, error) {
	path, err := l.recordPath(&RemoveRequest{Repo: req.Repo, Kind: req.Kind, Task: req.Task, Quarantine: req.Quarantine})
	if err != nil {
		return nil, "", err
	}
	if exists, err := l.ownedExisting(uid, path); err != nil || !exists {
		return nil, "", err
	}
	f := &folder{l: l, ctx: ctx, env: env, mirror: mirror, dir: path, owner: &uid, req: &PrepareRequest{Repo: req.Repo, Task: req.Task, Kind: req.Kind}}
	admin, failed := f.exportAdmin()
	if failed != "" {
		return nil, failed, nil
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, fmt.Sprintf("%s can't be read: %v", path, cause(err)), nil
	}
	defer root.Close()
	var skip []string
	if usesAdded(mirror) {
		skip = append(skip, agent.AddedReposDir) // another repo's work is never home's
	}
	files, failed := walkTree(root, path, "files", true, skip...)
	if failed != "" {
		return nil, failed, nil
	}
	if admin != "" {
		adminRoot, err := os.OpenRoot(admin)
		if err != nil {
			return nil, fmt.Sprintf("%s can't be read: %v", admin, cause(err)), nil
		}
		defer adminRoot.Close()
		kept, failed := walkTree(adminRoot, admin, "admin", false)
		if failed != "" {
			return nil, failed, nil
		}
		files = append(files, kept...)
	}
	snapshot := &agent.SaveSnapshot{Roles: []agent.SnapshotRole{agent.SnapshotFiles}}
	m := &agent.SaveManifest{Version: agent.SaveManifestVersion, Kind: req.Kind, Snapshot: snapshot}
	var parents []string
	head, branch := quarantinedHead(admin, git)
	if head != "" {
		parents, m.Head, m.Branch = append(parents, head), head, branch
		snapshot.Roles = append(snapshot.Roles, agent.SnapshotHead)
	} else {
		snapshot.Missing = append(snapshot.Missing, agent.SnapshotHead)
	}
	staged, err := l.stagedCommit(ctx, env, mirror, admin, head)
	if err != nil {
		return nil, "", err
	}
	if staged != "" {
		parents = append(parents, staged)
		snapshot.Roles = append(snapshot.Roles, agent.SnapshotStaged)
	} else {
		snapshot.Missing = append(snapshot.Missing, agent.SnapshotStaged)
	}
	ref := exportRef + strconv.FormatInt(req.Gen, 10)
	if failed, err := l.fastImport(ctx, env, mirror, ref, req.Message, parents, files); err != nil || failed != "" {
		return nil, failed, err
	}
	commit, err := git("rev-parse", "--verify", ref)
	if err != nil {
		return nil, "", err
	}
	snapshot.Commit, m.Refs = commit, []agent.SavedRef{{Name: ref, SHA: commit}}
	return m, "", nil
}

// walkTree lists the regular files and symlinks under root, never following one, each name escaped, under prefix in
// the snapshot's tree; an admin directory's config and hooks are left out. Each directory is read only once it is
// checked to be the one its parent listed, and again after its entries are looked at, so a directory swapped meanwhile
// fails the walk instead of being walked in its place. A FIFO, socket or device in a folder, or anything that can't be
// read, answers why: git can't hold it, so nothing is saved. Other kinds in an admin directory, the host's, are left out.
func walkTree(root *os.Root, base, prefix string, folder bool, skip ...string) ([]treeEntry, string) {
	if !folder {
		skip = append(skip, adminSkipped...)
	}
	w := &treeWalk{root: root, base: base, prefix: prefix, folder: folder, skip: skip}
	info, err := root.Lstat(".")
	if err != nil {
		return nil, w.unreadable(".", err)
	}
	if failed := w.dir(".", info); failed != "" {
		return nil, failed
	}
	return w.entries, ""
}

type treeWalk struct {
	root         *os.Root
	base, prefix string
	folder       bool     // a folder's own files, not its admin directory: what git can't hold fails it
	skip         []string // names left out at the top
	entries      []treeEntry
}

func (w *treeWalk) path(rel string) string { return filepath.Join(w.base, rel) }

func (w *treeWalk) unreadable(rel string, err error) string {
	return fmt.Sprintf("%s can't be read: %v", w.path(rel), cause(err))
}

func (w *treeWalk) changed(rel string) string { return w.path(rel) + " changed while it was saved" }

func (w *treeWalk) dir(rel string, want fs.FileInfo) string {
	d, err := w.root.Open(rel)
	if err != nil {
		return w.unreadable(rel, err)
	}
	defer d.Close()
	fi, err := d.Stat()
	if err != nil || !fi.IsDir() || !os.SameFile(fi, want) {
		return w.changed(rel)
	}
	names, err := d.Readdirnames(-1)
	if err != nil {
		return w.unreadable(rel, err)
	}
	slices.Sort(names)
	type child struct {
		rel  string
		info fs.FileInfo
	}
	children := make([]child, 0, len(names))
	for _, n := range names {
		if rel == "." && slices.Contains(w.skip, n) {
			continue
		}
		c := filepath.Join(rel, n)
		info, err := w.root.Lstat(c)
		if err != nil {
			return w.unreadable(c, err)
		}
		children = append(children, child{c, info})
	}
	if now, err := w.root.Lstat(rel); err != nil || !os.SameFile(now, fi) {
		return w.changed(rel) // its entries may have been looked at in another directory
	}
	for _, c := range children {
		var name strings.Builder
		name.WriteString(w.prefix)
		for part := range strings.SplitSeq(filepath.ToSlash(c.rel), "/") {
			name.WriteString("/" + escapeName(part))
		}
		e := treeEntry{name: name.String(), path: w.path(c.rel), root: w.root, rel: c.rel, info: c.info}
		switch t := c.info.Mode().Type(); {
		case t.IsDir():
			if failed := w.dir(c.rel, c.info); failed != "" {
				return failed
			}
		case t&fs.ModeSymlink != 0:
			e.mode = "120000"
			w.entries = append(w.entries, e)
		case t.IsRegular():
			e.mode = "100644"
			if c.info.Mode().Perm()&0o111 != 0 {
				e.mode = "100755"
			}
			w.entries = append(w.entries, e)
		case w.folder:
			return fmt.Sprintf("%s is a %s, which git can't hold: look at it, remove it if nothing needs it, then clear again", e.path, kindOf(t))
		}
	}
	return ""
}

// cause is an error without the path it names, which the message says already.
func cause(err error) error {
	if inner := errors.Unwrap(err); inner != nil {
		return inner
	}
	return err
}

func kindOf(t fs.FileMode) string {
	switch {
	case t&fs.ModeNamedPipe != 0:
		return "FIFO"
	case t&fs.ModeSocket != 0:
		return "socket"
	case t&fs.ModeDevice != 0:
		return "device"
	}
	return "special file"
}

// quarantinedHead is the commit a quarantined folder's HEAD named, as the mirror holds it now, with its branch; empty
// when the mirror doesn't hold it.
func quarantinedHead(admin string, git func(...string) (string, error)) (head, branch string) {
	if admin == "" {
		return "", ""
	}
	original, err := readRegular(filepath.Join(admin, "HEAD.quarantined"))
	if err != nil {
		if original, err = readRegular(filepath.Join(admin, "HEAD")); err != nil {
			return "", ""
		}
	}
	target := strings.TrimPrefix(strings.TrimSpace(original), "ref: ")
	if !validObjectName(target) && (!strings.HasPrefix(target, "refs/") || strings.ContainsAny(target, " \t^~:?*[\\")) {
		return "", "" // nothing rev-parse may read as an option or an expression
	}
	commit, err := git("rev-parse", "--verify", "--quiet", target+"^{commit}")
	if err != nil {
		return "", ""
	}
	if b, ok := strings.CutPrefix(target, "refs/heads/"); ok {
		branch = b
	}
	return commit, branch
}

// stagedCommit is a commit of a quarantined folder's index, made from a copy of it, whose parent is head when there
// is one; empty when it has none, or git can't write its tree from the mirror's objects.
func (l layout) stagedCommit(ctx context.Context, env []string, mirror, admin, head string) (string, error) {
	if admin == "" {
		return "", nil
	}
	b, err := readRegularBytes(filepath.Join(admin, "index"))
	if err != nil {
		return "", nil //nolint:nilerr // no index to stage
	}
	tmp, err := os.MkdirTemp(filepath.Join(l.root, "run"), "save-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	index := filepath.Join(tmp, "index")
	if err := os.WriteFile(index, b, 0o600); err != nil {
		return "", err
	}
	env = append(slices.Clone(env), "GIT_INDEX_FILE="+index, "GIT_AUTHOR_NAME=Anorak agent host", "GIT_AUTHOR_EMAIL=agent-host@anorak.invalid",
		"GIT_COMMITTER_NAME=Anorak agent host", "GIT_COMMITTER_EMAIL=agent-host@anorak.invalid")
	tree, err := l.gitOut(ctx, env, mirror, "--git-dir="+mirror, "write-tree")
	if err != nil {
		return "", nil //nolint:nilerr // an index git can't read, or whose objects the host doesn't have: the manifest says it's missing
	}
	args := []string{"--git-dir=" + mirror, "commit-tree", tree, "-m", "the index of the quarantined folder"}
	if head != "" {
		args = append(args, "-p", head)
	}
	return l.gitOut(ctx, env, mirror, args...)
}

// fastImport writes the snapshot of a folder export as one commit under ref, its tree the entries, through git
// fast-import, which streams each file into the mirror. A file that changed or went while it was read answers why.
func (l layout) fastImport(ctx context.Context, env []string, mirror, ref, message string, parents []string, entries []treeEntry) (string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	full := make([]string, 0, 2*len(l.gitConfig())+4)
	for _, kv := range l.gitConfig() {
		full = append(full, "-c", kv[0]+"="+kv[1])
	}
	cmd := exec.CommandContext(ctx, "git", append(full, "--git-dir="+mirror, "fast-import", "--quiet", "--done", "--date-format=now")...) //nolint:forbidigo // the runner imports none of the server's process wrappers
	cmd.Dir, cmd.Env = mirror, env
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	failed, werr := writeImport(bufio.NewWriterSize(stdin, 64*1024), ref, message, parents, entries)
	if failed != "" || werr != nil {
		cancel() // killed before done, so no ref is written
	}
	_ = stdin.Close()
	err = cmd.Wait()
	switch {
	case failed != "":
		return failed, nil
	case werr != nil:
		return "", fmt.Errorf("git fast-import: %w: %s", werr, strings.TrimSpace(errOut.String()))
	case err != nil:
		return "", fmt.Errorf("git fast-import: %w: %s", err, strings.TrimSpace(errOut.String()))
	}
	return "", nil
}

func writeImport(w *bufio.Writer, ref, message string, parents []string, entries []treeEntry) (string, error) {
	fmt.Fprintf(w, "commit %s\ncommitter Anorak agent host <agent-host@anorak.invalid> now\ndata %d\n%s\n", ref, len(message), message)
	for i, p := range parents {
		if i == 0 {
			fmt.Fprintf(w, "from %s\n", p)
		} else {
			fmt.Fprintf(w, "merge %s\n", p)
		}
	}
	if _, err := w.WriteString("deleteall\n"); err != nil {
		return "", err
	}
	for _, e := range entries {
		fmt.Fprintf(w, "M %s inline %s\n", e.mode, quotePath(e.name))
		if failed, err := writeData(w, e); failed != "" || err != nil {
			return failed, err
		}
	}
	if _, err := w.WriteString("done\n"); err != nil {
		return "", err
	}
	return "", w.Flush()
}

// writeData writes one entry's content as fast-import data: a symlink's target, or a regular file read once without
// following a link, exactly the size it had when opened.
func writeData(w *bufio.Writer, e treeEntry) (string, error) {
	if e.mode == "120000" {
		target, err := e.root.Readlink(e.rel)
		if err != nil || !e.same() {
			return e.path + " changed while it was saved", nil
		}
		_, err = fmt.Fprintf(w, "data %d\n%s\n", len(target), target)
		return "", err
	}
	file, err := e.root.OpenFile(e.rel, os.O_RDONLY|openNonBlock, 0) // a link swapped in is followed only within the root, and refused as another file
	if err != nil {
		return fmt.Sprintf("%s can't be read: %v", e.path, cause(err)), nil
	}
	defer file.Close()
	fi, err := file.Stat()
	if err != nil || !fi.Mode().IsRegular() || !os.SameFile(fi, e.info) {
		return e.path + " changed while it was saved", nil
	}
	if _, err := fmt.Fprintf(w, "data %d\n", fi.Size()); err != nil {
		return "", err
	}
	r := &readOnce{r: file}
	if n, err := io.CopyN(w, r, fi.Size()); n < fi.Size() {
		if r.err == nil {
			return "", err // the write failed
		}
		return e.path + " changed while it was saved", nil
	}
	return "", w.WriteByte('\n')
}

// same reports whether the entry's path still names the file the walk saw.
func (e treeEntry) same() bool {
	fi, err := e.root.Lstat(e.rel)
	return err == nil && os.SameFile(fi, e.info)
}

// exportAdmin is adminOf for a folder export, which never saves a folder without git data it can't rule out: a
// worktrees directory it can't read, or one of its admin directories whose gitdir it can't read, answers why.
func (f *folder) exportAdmin() (admin, failed string) {
	worktrees := filepath.Join(f.mirror, "worktrees")
	unreadable := func(path string, err error) (string, string) {
		return "", fmt.Sprintf("%s can't be read, so the folder's git data can't be told apart: %v; repair it, then clear again", path, cause(err))
	}
	if err := f.l.realDirs(worktrees); err != nil {
		return unreadable(worktrees, err)
	}
	entries, err := os.ReadDir(worktrees)
	if errors.Is(err, fs.ErrNotExist) {
		return "", ""
	} else if err != nil {
		return unreadable(worktrees, err)
	}
	for _, e := range entries {
		dir := filepath.Join(worktrees, e.Name())
		if !e.IsDir() {
			continue
		}
		err := f.l.realDirs(dir)
		if err == nil {
			err = f.mine([]string{dir})
		}
		if errors.Is(err, errNotOwned) {
			continue // someone else's is never read
		} else if err != nil {
			return unreadable(dir, err) // one it can't look at may be the folder's
		}
		gitdir := filepath.Join(dir, "gitdir")
		back, err := readRegular(gitdir)
		if err == nil {
			err = f.mine(nil, gitdir)
		}
		if err != nil {
			return unreadable(gitdir, err)
		}
		if back == filepath.Join(f.dir, ".git") {
			return dir, ""
		}
	}
	return "", ""
}

// readOnce keeps its reader's error, so a short copy tells a file that shrank from a write that failed.
type readOnce struct {
	r   io.Reader
	err error
}

func (o *readOnce) Read(p []byte) (int, error) {
	n, err := o.r.Read(p)
	if err != nil {
		o.err = err
	}
	return n, err
}

// quotePath quotes a path as fast-import reads it, C style, so any byte but NUL and a newline's own meaning survive.
func quotePath(p string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(p); i++ {
		switch c := p[i]; {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c == '\n':
			b.WriteString(`\n`)
		case c < 0x20 || c >= 0x7f:
			fmt.Fprintf(&b, "\\%03o", c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}
