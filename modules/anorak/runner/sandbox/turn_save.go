// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
)

// A same-files chat's save (docs/anorak/agents.md, "Same files: the save"): save-turn makes the one commit of the
// folder's files on the project's main branch, as the person's OS user in their mirror, without changing the folder,
// and writes its bundle; saved-turn brings the folder's checkout to the commit once the server took it.

// TurnSaveRequest is what save-turn and saved-turn read.
type TurnSaveRequest struct {
	CloneURL string             `json:"clone_url"`
	Repo     int64              `json:"repo"`
	Task     int64              `json:"task"`
	Turn     string             `json:"turn"`
	Branch   string             `json:"branch"` // the project's main branch
	Token    string             `json:"token"`
	Author   *agent.LeaseAuthor `json:"author,omitempty"`
	Title    string             `json:"title,omitempty"`
	// Built is the save saved-turn brings the folder to.
	Built *runner.TurnSaveBuilt `json:"built,omitempty"`
}

// TurnSaveFrame is save-turn's first line. The bundle follows it when Built is set; with neither set there is nothing
// to save.
type TurnSaveFrame struct {
	Built   *runner.TurnSaveBuilt `json:"built,omitempty"`
	Unsaved string                `json:"unsaved,omitempty"`
	Paths   []string              `json:"paths,omitempty"`
}

// saveRef keeps a save's commit in the mirror until its folder has it.
const saveRef = "refs/anorak/save/"

// turnFolder checks a same-files save's request and the chat's folder, and answers it with its admin directory.
func (l layout) turnFolder(ctx context.Context, c *AdminConfig, osUser string, req *TurnSaveRequest) (*folder, string, error) {
	u, err := url.Parse(req.CloneURL)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.User != nil {
		return nil, "", errors.New("the clone URL must be HTTPS or HTTP, without credentials")
	}
	if req.Repo <= 0 || req.Task <= 0 || req.Branch == "" || strings.HasPrefix(req.Branch, "-") {
		return nil, "", errors.New("a save needs a repository, a task and the project's main branch")
	}
	if err := l.setUp(); err != nil {
		return nil, "", err
	}
	mirror := l.mirror(req.Repo)
	if err := l.realDirs(mirror); err != nil {
		return nil, "", err
	}
	if err := writePrivate(filepath.Join(mirror, "config"), []byte(preparedMirrorConfig(req.CloneURL)), 0o600); err != nil {
		return nil, "", err
	}
	f := &folder{
		l: l, ctx: ctx, env: l.env(c, osUser, req.Token), mirror: mirror, dir: l.workspace(req.Repo, agent.WorkspaceBuild, req.Task),
		req: &PrepareRequest{Repo: req.Repo, Task: req.Task, Kind: agent.WorkspaceBuild},
	}
	if err := f.inMirror("check-ref-format", "refs/heads/"+req.Branch); err != nil {
		return nil, "", err
	}
	admin, err := f.validate()
	return f, admin, err
}

// saveTurn writes the frame and the bundle of the folder's save.
func (l layout) saveTurn(ctx context.Context, c *AdminConfig, osUser string, req *TurnSaveRequest, stdout io.Writer) error {
	if !agent.ValidID(req.Turn) || !req.Author.Usable() {
		return errors.New("a save names its turn and the lease's author")
	}
	f, admin, err := l.turnFolder(ctx, c, osUser, req)
	if err != nil {
		return err
	}
	origin := "refs/remotes/origin/" + req.Branch
	if err := f.inMirror("fetch", "--quiet", "--no-tags", "--", req.CloneURL, "+refs/heads/"+req.Branch+":"+origin); err != nil {
		return err
	}
	main, err := f.out(f.mirror, "--git-dir="+f.mirror, "rev-parse", "--verify", origin+"^{commit}")
	if err != nil {
		return err
	}
	at, err := f.position(admin)
	if err != nil {
		return err
	}
	tmp, err := f.tempDir()
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	index := filepath.Join(tmp, "index")
	git := func(stdin string, args ...string) (string, error) { return f.withIndex(admin, index, stdin, args...) }
	tree, skipped, err := f.filesTree(git, at.Commit)
	if err != nil {
		return err
	}
	env := append(slices.Clone(f.env), authorEnv(req.Author)...)
	commitTree := func(tree, parent, message string) (string, error) {
		return l.gitIn(ctx, env, f.mirror, message, "--git-dir="+f.mirror, "commit-tree", tree, "-p", parent)
	}
	merged := tree
	if at.Commit != main {
		base, err := f.out(f.mirror, "--git-dir="+f.mirror, "merge-base", at.Commit, main)
		if err != nil {
			return writeTurnFrame(stdout, &TurnSaveFrame{Unsaved: agent.UnsavedOffHistory})
		}
		ours, err := commitTree(tree, at.Commit, "the chat's folder")
		if err != nil {
			return err
		}
		out, clashed, err := l.mergeTree(ctx, env, f.mirror, base, ours, main)
		if err != nil {
			return err
		}
		if clashed {
			return writeTurnFrame(stdout, &TurnSaveFrame{Unsaved: agent.UnsavedClash, Paths: clashPaths(out)})
		}
		merged, _, _ = strings.Cut(out, "\x00")
	}
	mainTree, err := f.out(f.mirror, "--git-dir="+f.mirror, "rev-parse", main+"^{tree}")
	if err != nil {
		return err
	}
	if merged == mainTree { // the project has it all: the folder catches up, if it is behind
		if at.Commit != main {
			if err := f.bringTo(admin, tree, main); err != nil {
				return err
			}
		}
		return writeTurnFrame(stdout, &TurnSaveFrame{})
	}
	commit, err := commitTree(merged, main, saveMessage(req))
	if err != nil {
		return err
	}
	files, err := l.saveFiles(ctx, f, main, commit)
	if err != nil {
		return err
	}
	ref := saveRef + strconv.FormatInt(req.Task, 10)
	if err := f.inMirror("update-ref", ref, commit); err != nil {
		return err
	}
	if err := writeTurnFrame(stdout, &TurnSaveFrame{Built: &runner.TurnSaveBuilt{Commit: commit, Parent: main, Tree: tree, Files: files, Skipped: skipped}}); err != nil {
		return err
	}
	args := make([]string, 0, 2*len(agent.BundleCreateConfig)+6)
	for _, kv := range agent.BundleCreateConfig {
		args = append(args, "-c", kv)
	}
	args = append(args, "--git-dir="+f.mirror, "bundle", "create", "--quiet", "-", ref, "^"+main)
	return l.gitStream(ctx, f.env, f.mirror, nil, stdout, args...)
}

// filesTree is the tree of the folder's files as git add -A takes them, read into a temporary index from the folder's
// checkout, so its own index is never read or changed. A folder that is a git repository of its own is left as the
// checkout has it, and counted.
func (f *folder) filesTree(git func(stdin string, args ...string) (string, error), head string) (string, int, error) {
	if _, err := git("", "read-tree", head); err != nil {
		return "", 0, err
	}
	others, err := git("", "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return "", 0, err
	}
	skipped := 0
	var spec strings.Builder
	spec.WriteString(".\x00")
	for p := range strings.SplitSeq(others, "\x00") {
		if dir, ok := strings.CutSuffix(p, "/"); ok { // git lists a repository of its own as a folder, and nothing in it
			spec.WriteString(":(exclude,literal)" + dir + "\x00")
			skipped++
		}
	}
	if _, err := git(spec.String(), "add", "--all", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
		return "", 0, err
	}
	diff, err := git("", "diff-index", "--cached", "--raw", "-z", "--no-renames", head)
	if err != nil {
		return "", 0, err
	}
	var restore strings.Builder
	for _, e := range rawDiff(diff) {
		if e.newMode != "160000" && e.oldMode != "160000" { // a save never changes a submodule's commit, nor adds or drops one
			continue
		}
		skipped++
		if e.oldMode == "000000" {
			if _, err := git("", "update-index", "--force-remove", "--", e.path); err != nil {
				return "", 0, err
			}
			continue
		}
		fmt.Fprintf(&restore, "%s %s\t%s\x00", e.oldMode, e.oldSHA, e.path)
	}
	if restore.Len() > 0 {
		if _, err := git(restore.String(), "update-index", "-z", "--index-info"); err != nil {
			return "", 0, err
		}
	}
	tree, err := git("", "write-tree")
	return strings.TrimSpace(tree), skipped, err
}

type rawEntry struct{ oldMode, newMode, oldSHA, newSHA, path string }

// rawDiff reads git's --raw -z output.
func rawDiff(out string) []rawEntry {
	var entries []rawEntry
	fields := strings.Split(out, "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		meta := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(meta) < 5 {
			break
		}
		entries = append(entries, rawEntry{oldMode: meta[0], newMode: meta[1], oldSHA: meta[2], newSHA: meta[3], path: fields[i+1]})
	}
	return entries
}

// mergeTree merges ours and theirs from base, and answers the tree and the clashing paths git lists after it.
func (l layout) mergeTree(ctx context.Context, env []string, mirror, base, ours, theirs string) (string, bool, error) {
	full := make([]string, 0, 2*len(l.gitConfig())+10)
	for _, kv := range l.gitConfig() {
		full = append(full, "-c", kv[0]+"="+kv[1])
	}
	full = append(full, "--git-dir="+mirror, "merge-tree", "--write-tree", "--no-messages", "--name-only", "-z", "--merge-base="+base, ours, theirs)
	cmd := exec.CommandContext(ctx, "git", full...) //nolint:forbidigo,gosec // the runner imports none of the server's process wrappers; the arguments are the sandbox's own
	var out, errOut bytes.Buffer
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = mirror, env, &out, &errOut
	err := cmd.Run()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == 1 {
		return out.String(), true, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("git merge-tree: %w: %s", err, strings.TrimSpace(errOut.String()))
	}
	return out.String(), false, nil
}

// clashPaths are the paths a clashing merge-tree names after its tree, each once, at most an event's.
func clashPaths(out string) []string {
	var paths []string
	for i, p := range strings.Split(out, "\x00") {
		if i > 0 && p != "" && !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	return paths[:min(len(paths), agent.MaxUnsavedPaths)]
}

// saveMessage is the chat's title on one line, at most SaveTitleBytes, then the trailers that name the chat and turn.
func saveMessage(req *TurnSaveRequest) string {
	title := strings.Join(strings.Fields(req.Title), " ")
	if title == "" {
		title = "Chat " + strconv.FormatInt(req.Task, 10)
	}
	if len(title) > agent.SaveTitleBytes {
		title = strings.ToValidUTF8(title[:agent.SaveTitleBytes], "")
	}
	return fmt.Sprintf("%s\n\n%s: %d\n%s: %s\n", title, agent.TaskCommitTrailer, req.Task, agent.TurnSaveCommitTrailer, req.Turn)
}

// saveFiles counts what commit changed against its parent.
func (l layout) saveFiles(ctx context.Context, f *folder, parent, commit string) (agent.ProjectFiles, error) {
	var files agent.ProjectFiles
	out, err := l.gitRaw(ctx, f.env, f.mirror, "", "--git-dir="+f.mirror, "diff-tree", "-r", "--no-renames", "--raw", "-z", parent, commit)
	if err != nil {
		return files, err
	}
	for _, e := range rawDiff(out) {
		switch {
		case e.oldMode == "000000":
			files.Added++
		case e.newMode == "000000":
			files.Deleted++
		default:
			files.Changed++
		}
	}
	return files, nil
}

func writeTurnFrame(w io.Writer, frame *TurnSaveFrame) error {
	b, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

// savedTurn brings the folder to the commit the server took and drops the commit's ref.
func (l layout) savedTurn(ctx context.Context, c *AdminConfig, osUser string, req *TurnSaveRequest) error {
	b := req.Built
	if b == nil || !shaRe.MatchString(b.Commit) || !shaRe.MatchString(b.Parent) || !shaRe.MatchString(b.Tree) {
		return errors.New("saved-turn needs the save's commit, parent and tree")
	}
	f, admin, err := l.turnFolder(ctx, c, osUser, req)
	if err != nil {
		return err
	}
	if err := f.inMirror("cat-file", "-e", b.Commit+"^{commit}"); err != nil {
		return err
	}
	if err := f.bringTo(admin, b.Tree, b.Commit); err != nil {
		return err
	}
	_ = f.inMirror("update-ref", "refs/remotes/origin/"+req.Branch, b.Commit, b.Parent) // the server's branch, as the next fetch will find it
	_ = f.inMirror("update-ref", "-d", saveRef+strconv.FormatInt(req.Task, 10))
	return nil
}

// bringTo moves the folder's checkout and index to commit, made from the folder's files tree, and writes the files
// commit took from the project: only those the folder still has as tree had them, so nothing changed since is
// overwritten. Running it again changes nothing more.
func (f *folder) bringTo(admin, tree, commit string) error {
	diff, err := f.l.gitRaw(f.ctx, f.env, f.mirror, "", "--git-dir="+f.mirror, "diff-tree", "-r", "-z", "--no-renames", tree, commit+"^{tree}")
	if err != nil {
		return err
	}
	still := func(e rawEntry) (bool, error) { // already the commit's, or changed since the save, isn't
		mode, sha, err := f.fileAt(admin, e.path)
		return mode == e.oldMode && (mode == "000000" || sha == e.oldSHA), err
	}
	var writes []rawEntry
	for _, e := range rawDiff(diff) { // removals first, so a file can become a folder and a folder a file
		if e.oldMode == "160000" || e.newMode == "160000" {
			continue
		}
		if e.newMode != "000000" {
			writes = append(writes, e)
			continue
		}
		ok, err := still(e)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		path := filepath.Join(f.dir, e.path)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		for dir := filepath.Dir(path); strings.HasPrefix(dir, f.dir+"/"); dir = filepath.Dir(dir) {
			if os.Remove(dir) != nil { // a folder that holds more stays, and so do those above it
				break
			}
		}
	}
	var write strings.Builder
	for _, e := range writes {
		ok, err := still(e)
		if err != nil {
			return err
		}
		if ok {
			write.WriteString(e.path + "\x00")
		}
	}
	if write.Len() > 0 {
		tmp, err := f.tempDir()
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		index := filepath.Join(tmp, "index")
		if _, err := f.withIndex(admin, index, "", "read-tree", commit); err != nil {
			return err
		}
		if _, err := f.withIndex(admin, index, write.String(), "checkout-index", "--force", "-z", "--stdin"); err != nil {
			return err
		}
	}
	if err := f.inFolder(admin, "update-ref", "--no-deref", "HEAD", commit); err != nil {
		return err
	}
	if err := f.inFolder(admin, "read-tree", commit); err != nil {
		return err
	}
	_ = f.inFolder(admin, "update-index", "-q", "--refresh") // a file that differs says so with its status
	return nil
}

// fileAt is a folder path's mode and blob as git would take them, mode "000000" when nothing is there; a path under a
// symlink, or one git can't hold, is neither of a diff's sides.
func (f *folder) fileAt(admin, p string) (string, string, error) {
	path := filepath.Join(f.dir, p)
	for dir := filepath.Dir(path); dir != f.dir && strings.HasPrefix(dir, f.dir+"/"); dir = filepath.Dir(dir) {
		if fi, err := os.Lstat(dir); err == nil && !fi.IsDir() { //nolint:gosec // a path from git's own diff, under the folder
			return "", "", nil
		}
	}
	fi, err := os.Lstat(path) //nolint:gosec // a path from git's own diff, under the folder
	if errors.Is(err, os.ErrNotExist) {
		return "000000", "", nil
	}
	if err != nil {
		return "", "", err
	}
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		link, err := os.Readlink(path)
		if err != nil {
			return "", "", err
		}
		sha, err := f.l.gitIn(f.ctx, f.env, f.dir, link, "--git-dir="+admin, "hash-object", "--stdin")
		return "120000", sha, err
	case fi.Mode().IsRegular():
		mode := "100644"
		if fi.Mode()&0o111 != 0 {
			mode = "100755"
		}
		sha, err := f.out(f.dir, "--git-dir="+admin, "--work-tree="+f.dir, "hash-object", "--", p)
		return mode, sha, err
	}
	return "", "", nil
}

// BuildTurnSave makes the save of the lease's folder once its programs are confirmed gone, writing its bundle to bundle.
func (u *UnixUser) BuildTurnSave(ctx context.Context, lease *agent.Lease, title string, bundle io.Writer) (*runner.TurnSaveBuilt, error) {
	key, unlock, err := u.turnRecord(ctx, lease, true)
	if err != nil {
		return nil, err
	}
	defer unlock()
	line, err := json.Marshal(u.turnSaveRequest(lease, title, nil))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := u.command(ctx, key.OSUser, key.Person, "save-turn")
	var errOut bytes.Buffer
	cmd.Stdin, cmd.Stderr = bytes.NewReader(append(line, '\n')), &errOut
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	wait := func() error {
		if err := cmd.Wait(); err != nil {
			return fmt.Errorf("sandbox save-turn: %w: %s", err, strings.TrimSpace(errOut.String()))
		}
		return nil
	}
	out := bufio.NewReader(stdout)
	var frame TurnSaveFrame
	if err := readJSONLine(out, &frame); err != nil {
		cancel()
		return nil, errors.Join(err, wait())
	}
	if frame.Built != nil {
		if _, err := io.Copy(bundle, out); err != nil {
			cancel()
			return nil, errors.Join(err, wait())
		}
	}
	if err := wait(); err != nil {
		return nil, err
	}
	if frame.Unsaved != "" {
		return nil, &runner.UnsavedError{Reason: frame.Unsaved, Paths: frame.Paths}
	}
	return frame.Built, nil
}

// SavedTurn brings the lease's folder to the save the server took.
func (u *UnixUser) SavedTurn(ctx context.Context, lease *agent.Lease, built *runner.TurnSaveBuilt) error {
	key, unlock, err := u.turnRecord(ctx, lease, false)
	if err != nil {
		return err
	}
	defer unlock()
	line, err := json.Marshal(u.turnSaveRequest(lease, "", built))
	if err != nil {
		return err
	}
	_, err = run(u.command(ctx, key.OSUser, key.Person, "saved-turn"), append(line, '\n'))
	return err
}

func (u *UnixUser) turnSaveRequest(lease *agent.Lease, title string, built *runner.TurnSaveBuilt) *TurnSaveRequest {
	return &TurnSaveRequest{
		CloneURL: lease.Repo.CloneURL, Repo: lease.Repo.ID, Task: lease.Task, Turn: lease.Turn, Branch: lease.BaseBranch,
		Token: cmp.Or(lease.ReadToken, lease.GitToken), Author: lease.Author, Title: title, Built: built,
	}
}

// turnRecord takes the locks prepare takes for the lease's folder, which must still be the lease's, and with hold waits
// for its programs to be confirmed gone: held when they aren't within prepare's wait.
func (u *UnixUser) turnRecord(ctx context.Context, lease *agent.Lease, hold bool) (Key, func(), error) {
	if u.records == nil {
		return Key{}, nil, errors.New("the sandbox keeps no workspace records")
	}
	key, err := u.leaseKey(lease)
	if err != nil {
		return Key{}, nil, err
	}
	if key.Kind != agent.WorkspaceBuild || lease.WorkspaceMode != agent.WorkspaceSameFiles {
		return Key{}, nil, errors.New("only a same-files chat's Work turn is saved")
	}
	var unlocks []func()
	unlock := func() {
		for _, unlock := range slices.Backward(unlocks) {
			unlock()
		}
	}
	for _, k := range []any{scope{OSUser: key.OSUser, Repo: key.Repo}, key} {
		release, err := u.lockOfCtx(ctx, k)
		if err != nil {
			unlock()
			return Key{}, nil, err
		}
		unlocks = append(unlocks, release)
	}
	rec, has, err := u.records.load(key)
	if err == nil && (!has || rec.State != StateReady || rec.Attempt != lease.Attempt || rec.LeaseGen != lease.Gen || rec.Save != nil || rec.Removal != nil) {
		err = errors.New("the lease's folder isn't ready for its save, or a save or removal holds it")
	}
	if err == nil && hold {
		if err = u.waitHold(ctx, rec); errors.Is(err, runner.ErrWorkspaceHeld) {
			err = &runner.UnsavedError{Reason: agent.UnsavedHeld}
		} else if err == nil {
			err = u.records.save(rec)
		}
	}
	if err != nil {
		unlock()
		return Key{}, nil, err
	}
	return key, unlock, nil
}
