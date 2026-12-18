// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// ExportRequest names the workspace, with Kind mirror the person's mirror of the repo, or with Quarantine a
// quarantined folder, whose work export writes.
type ExportRequest struct {
	Repo       int64               `json:"repo"`
	Kind       agent.WorkspaceKind `json:"kind"`
	Task       int64               `json:"task,omitempty"`
	Gen        int64               `json:"gen"`
	Quarantine string              `json:"quarantine,omitempty"`
	Cleared    bool                `json:"cleared,omitempty"` // a cleared save's, which holds more
	Message    string              `json:"message,omitempty"` // a workspace snapshot's commit message
	Tasks      []int64             `json:"tasks,omitempty"`   // the record's tasks, which the manifest names
	// Children says the workspace holds added repos' folders: one that fails validation answers Evacuate rather than
	// being quarantined with them inside.
	Children bool `json:"children,omitempty"`
}

// ExportFrame is the first line export writes. With Manifest set, the bundle follows it; otherwise there is nothing
// to save, too much to save in one bundle, something a cleared save can't hold, or the folder failed validation and
// was quarantined.
type ExportFrame struct {
	Manifest    *agent.SaveManifest `json:"manifest,omitempty"`
	Empty       bool                `json:"empty,omitempty"`
	TooMany     string              `json:"too_many,omitempty"`
	Failed      string              `json:"failed,omitempty"`
	Quarantined *Damaged            `json:"quarantined,omitempty"`
	Evacuate    bool                `json:"evacuate,omitempty"` // its added repos' folders go first; then export again
}

// RemoveRequest names exactly what remove deletes: a workspace, the person's mirror of the repo (Kind mirror), or a
// quarantined folder by its name.
type RemoveRequest struct {
	Repo       int64               `json:"repo"`
	Kind       agent.WorkspaceKind `json:"kind,omitempty"`
	Task       int64               `json:"task,omitempty"`
	Quarantine string              `json:"quarantine,omitempty"`
}

// exportRef is where export keeps a workspace's snapshot while it bundles it; stashRef keeps a mirror's stash
// entries the same way. Both are deleted after each export and before the next.
const (
	exportRef = "refs/anorak/export/"
	stashRef  = "refs/anorak/stash/"
)

var quarantineName = regexp.MustCompile(`^[1-9][0-9]*-[0-9a-z-]+-[0-9]+$`)

// ownedExisting checks, for an operation that acts as the OS user the record names, every part of path from the
// sandbox's root that exists: each is that account's own and no symlink, and each but the last a directory. It
// reports whether path itself exists, so an absence is only ever accepted beneath validated directories.
func (l layout) ownedExisting(uid int, path string) (bool, error) {
	if err := l.realDirs(path); err != nil {
		return false, err
	}
	rel, err := filepath.Rel(l.root, path)
	if err != nil {
		return false, err
	}
	p := l.root
	parts := []string{p}
	for part := range strings.SplitSeq(rel, "/") {
		if part != "." {
			p = filepath.Join(p, part)
			parts = append(parts, p)
		}
	}
	for _, p := range parts {
		if _, err := os.Lstat(p); errors.Is(err, os.ErrNotExist) {
			return false, nil
		} else if err != nil {
			return false, err
		}
		if err := ownedBy(uid, p); err != nil {
			return false, err
		}
	}
	return true, nil
}

// owned is ownedExisting for a path that must exist.
func (l layout) owned(uid int, path string) error {
	exists, err := l.ownedExisting(uid, path)
	if err == nil && !exists {
		err = fmt.Errorf("%s doesn't exist", path)
	}
	return err
}

// ownTopLevel checks the sandbox's own directories that operations change permissions in or write to, before any
// does, for an operation acting as the OS user a record names.
func (l layout) ownTopLevel(uid int) error {
	if err := l.owned(uid, l.root); err != nil {
		return err
	}
	for _, dir := range append(l.ownDirs(), filepath.Join(l.root, "run", "execs"), filepath.Join(l.root, "worktrees", ".damaged")) {
		if _, err := l.ownedExisting(uid, dir); err != nil {
			return err
		}
	}
	return nil
}

// exportEnv is the sandbox's environment with no global git config, since every setting comes on the command line
// and the person's home is the agent's to write.
func (l layout) exportEnv(c *AdminConfig, osUser string) []string {
	env := l.env(c, osUser, "")
	for i, kv := range env {
		if strings.HasPrefix(kv, "GIT_CONFIG_GLOBAL=") {
			env[i] = "GIT_CONFIG_GLOBAL=/dev/null"
		}
	}
	return env
}

// export writes a frame line and then, when there is work to save, a self-contained bundle of it to stdout. A
// workspace's unsaved work is snapshotted as save keeps it, the index and its files left as they are; a mirror's
// saved refs (except refs/anorak/saved/server/*, which came from the server), stash entries and local branches are
// bundled under their names, a stash entry n as refs/anorak/stash/n. Nothing is removed.
func (l layout) export(ctx context.Context, c *AdminConfig, osUser string, uid int, req *ExportRequest, stdout io.Writer) error {
	mirrorKind := req.Kind == agent.WorkspaceMirror
	project := req.Kind == agent.WorkspaceProjectFolder
	if req.Repo <= 0 || req.Gen <= 0 || (mirrorKind || project) != (req.Task == 0) ||
		!mirrorKind && !project && req.Kind != agent.WorkspaceBuild && req.Kind != agent.WorkspacePlan {
		return errors.New("export needs a repository, a workspace or mirror, and its generation")
	}
	if req.Quarantine != "" && (mirrorKind || !req.Cleared) {
		return errors.New("only a cleared save exports a quarantined folder, which is no mirror")
	}
	mirror := l.mirror(req.Repo)
	if err := l.owned(uid, mirror); errors.Is(err, errNotOwned) && req.Cleared {
		return writeFrame(stdout, &ExportFrame{Failed: fmt.Sprintf("the mirror isn't %s's, uid %d: bring back the account its files belong to", osUser, uid)})
	} else if err != nil {
		return err
	}
	if err := writePrivate(filepath.Join(mirror, "config"), []byte(keptMirrorConfig(mirror)), 0o600); err != nil {
		return err
	}
	run := filepath.Join(l.root, "run")
	if err := l.owned(uid, run); err != nil {
		return err
	}
	env := l.exportEnv(c, osUser)
	gitAt := func(ctx context.Context) func(...string) (string, error) {
		return func(args ...string) (string, error) {
			return l.gitOut(ctx, env, mirror, append([]string{"--git-dir=" + mirror}, args...)...)
		}
	}
	git := gitAt(ctx)
	if err := l.dropTempRefs(git); err != nil {
		return err
	}
	defer func() {
		// also when the export was cancelled; one interrupted harder is dropped at the next export or start
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = l.dropTempRefs(gitAt(cleanup))
	}()

	var frame ExportFrame
	if req.Quarantine != "" {
		m, failed, err := l.exportFolder(ctx, env, mirror, uid, req, git)
		if err != nil {
			return err
		}
		if failed != "" {
			return writeFrame(stdout, &ExportFrame{Failed: failed})
		}
		frame.Manifest = m
	} else if mirrorKind {
		refs, err := l.mirrorRefs(ctx, env, mirror, git)
		if err != nil {
			return err
		}
		frame.Manifest = &agent.SaveManifest{Version: agent.SaveManifestVersion, Kind: agent.WorkspaceMirror, Refs: refs}
	} else {
		dir := l.workspace(req.Repo, req.Kind, req.Task)
		// a folder already gone is validated, and quarantined, like a damaged one: quarantine finds the one an earlier
		// try moved, which a crash kept the runner from recording
		if _, err := l.ownedExisting(uid, dir); err != nil {
			return err
		}
		f := &folder{l: l, ctx: ctx, env: env, mirror: mirror, dir: dir, owner: &uid, req: &PrepareRequest{Repo: req.Repo, Task: req.Task, Kind: req.Kind}}
		admin, err := f.validate()
		if errors.Is(err, errNotOwned) {
			return err // someone else's: left as it is
		}
		if err != nil {
			if req.Children {
				frame.Evacuate = true
			} else if frame.Quarantined, err = f.quarantine(req.Gen); err != nil {
				return err
			}
			return writeFrame(stdout, &frame)
		}
		pos, err := f.position(admin)
		if err != nil {
			return err
		}
		unsaved, err := f.unsaved(admin, pos)
		if err != nil {
			return err
		}
		if unsaved {
			commit, err := f.snapshotCommit(admin, req.Message)
			if err != nil {
				return err
			}
			ref := exportRef + strconv.FormatInt(req.Gen, 10)
			if _, err := git("update-ref", ref, commit); err != nil {
				return err
			}
			frame.Manifest = &agent.SaveManifest{
				Version: agent.SaveManifestVersion, Kind: req.Kind, Head: pos.Commit, Branch: pos.Branch,
				Snapshot: &agent.SaveSnapshot{Commit: commit, Roles: []agent.SnapshotRole{agent.SnapshotHead, agent.SnapshotStaged, agent.SnapshotUntracked}},
				Refs:     []agent.SavedRef{{Name: ref, SHA: commit}},
			}
		}
	}
	m := frame.Manifest
	reason, manifestBytes := agent.SaveRemoved, agent.MaxSaveManifestBytes
	if req.Cleared {
		reason, manifestBytes = agent.SaveCleared, agent.MaxClearedManifestBytes
	}
	maxRefs, maxTasks := agent.SaveBounds(reason)
	switch {
	case m == nil || len(m.Refs) == 0:
		return writeFrame(stdout, &ExportFrame{Empty: true})
	case len(m.Refs) > maxRefs:
		return writeFrame(stdout, &ExportFrame{TooMany: fmt.Sprintf("%d refs, more than the %d a save holds", len(m.Refs), maxRefs)})
	case len(req.Tasks) > maxTasks:
		return writeFrame(stdout, &ExportFrame{TooMany: fmt.Sprintf("%d tasks, more than the %d a save names", len(req.Tasks), maxTasks)})
	}
	m.Tasks = req.Tasks
	header := len("# v3 git bundle\n@object-format=sha256\n\n")
	for _, r := range m.Refs {
		header += len(r.SHA) + 1 + len(r.Name) + 1
	}
	if b, err := json.Marshal(m); err != nil || len(b) > manifestBytes || header > agent.MaxBundleHeaderBytes {
		return writeFrame(stdout, &ExportFrame{TooMany: "the refs' names and tasks are longer than a save's manifest or bundle header holds"})
	}
	if err := writeFrame(stdout, &frame); err != nil {
		return err
	}
	args := make([]string, 0, 2*len(agent.BundleCreateConfig)+5)
	for _, kv := range agent.BundleCreateConfig {
		args = append(args, "-c", kv)
	}
	var refs strings.Builder
	for _, r := range m.Refs {
		refs.WriteString(r.Name + "\n")
	}
	args = append(args, "--git-dir="+mirror, "bundle", "create", "--quiet", "-", "--stdin") // a cleared save's names outgrow an argument list
	return l.gitStream(ctx, env, mirror, strings.NewReader(refs.String()), stdout, args...)
}

func writeFrame(w io.Writer, frame *ExportFrame) error {
	b, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

// mirrorRefs lists what a mirror's save holds: its saved refs except the server's, its local branches, and its stash
// entries, each made a ref named by its stash@{n} position, newest 0, listed oldest first.
// A ref git can't read, which for-each-ref would skip with only a warning, refuses the export, so a save never
// leaves out what it can't read.
func (l layout) mirrorRefs(ctx context.Context, env []string, mirror string, git func(...string) (string, error)) ([]agent.SavedRef, error) {
	out, err := l.forEachRef(ctx, env, mirror, "%(objectname) %(refname)", "refs/anorak/saved/", "refs/heads/", "refs/stash")
	if err != nil {
		return nil, err
	}
	var refs []agent.SavedRef
	var stash string
	for line := range strings.SplitSeq(out, "\n") {
		sha, name, ok := strings.Cut(line, " ")
		switch {
		case !ok || strings.HasPrefix(name, "refs/anorak/saved/server/"):
		case name == "refs/stash":
			stash = sha
		default:
			refs = append(refs, agent.SavedRef{Name: name, SHA: sha})
		}
	}
	if stash == "" {
		return refs, nil
	}
	stashes, err := git("reflog", "show", "--format=%H", "refs/stash")
	if err != nil {
		return nil, err
	}
	entries := strings.Fields(stashes) // newest first, as stash@{n} numbers them
	if len(entries) == 0 || entries[0] != stash {
		// a reflog git gc expired, or one that disagrees: the ref itself is the newest entry, never left out
		entries = append([]string{stash}, entries...)
	}
	for n, sha := range slices.Backward(entries) {
		name := stashRef + strconv.Itoa(n)
		if _, err := git("update-ref", name, sha); err != nil {
			return nil, err
		}
		refs = append(refs, agent.SavedRef{Name: name, SHA: sha})
	}
	return refs, nil
}

// forEachRef lists a mirror's refs matching the patterns, refusing when git warns about one it can't read, which it
// would otherwise skip with only that warning.
func (l layout) forEachRef(ctx context.Context, env []string, mirror, format string, patterns ...string) (string, error) {
	var out, warnings strings.Builder
	full := make([]string, 0, 2*len(l.gitConfig())+4+len(patterns))
	for _, kv := range l.gitConfig() {
		full = append(full, "-c", kv[0]+"="+kv[1])
	}
	full = append(full, "--git-dir="+mirror, "for-each-ref", "--format="+format)
	cmd := exec.CommandContext(ctx, "git", append(full, patterns...)...) //nolint:forbidigo // the runner imports none of the server's process wrappers
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = mirror, env, &out, &warnings
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git for-each-ref: %w: %s", err, strings.TrimSpace(warnings.String()))
	}
	if w := strings.TrimSpace(warnings.String()); w != "" {
		return "", fmt.Errorf("the mirror has refs git can't read: %s", w)
	}
	return strings.TrimSpace(out.String()), nil
}

// dropTempRefs deletes the refs an export made, also those an interrupted one left.
func (l layout) dropTempRefs(git func(...string) (string, error)) error {
	out, err := git("for-each-ref", "--format=%(refname)", exportRef, stashRef)
	if err != nil {
		return err
	}
	for name := range strings.FieldsSeq(out) {
		if _, err := git("update-ref", "-d", name); err != nil {
			return err
		}
	}
	return nil
}

// gitStream runs one git command with the sandbox's config and environment, writing its output to w as it comes.
func (l layout) gitStream(ctx context.Context, env []string, dir string, r io.Reader, w io.Writer, args ...string) error {
	full := make([]string, 0, 2*len(l.gitConfig())+len(args))
	for _, kv := range l.gitConfig() {
		full = append(full, "-c", kv[0]+"="+kv[1])
	}
	cmd := exec.CommandContext(ctx, "git", append(full, args...)...) //nolint:forbidigo // the runner imports none of the server's process wrappers
	cmd.Dir, cmd.Env, cmd.Stdin, cmd.Stdout = dir, env, r, w
	var errOut strings.Builder
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git %s: %w: %s", gitVerb(args), err, strings.TrimSpace(errOut.String()))
	}
	return nil
}

// remove deletes exactly what the request names, as the OS user the record names, after checking it and the
// directories on the way are that account's own. It never follows a symlink.
func (l layout) remove(uid int, req *RemoveRequest) error {
	path, err := l.recordPath(req)
	if err != nil {
		return fmt.Errorf("remove: %w", err)
	}
	exists, err := l.ownedExisting(uid, path)
	if err != nil {
		return err
	}
	if err := l.removeDriveOf(path); err != nil {
		return err
	}
	var admin string // a quarantined folder's kept git metadata goes with it, after it, so a retry still finds it
	if req.Quarantine != "" {
		admin = (&folder{l: l, mirror: l.mirror(req.Repo), dir: path, owner: &uid}).adminOf()
	}
	if exists {
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	if admin != "" {
		if err := os.RemoveAll(admin); err != nil {
			return err
		}
	}
	// synced, also when an earlier try removed it, before the runner forgets what it was told to remove
	if err := syncDir(filepath.Dir(path)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// readExportFrame reads export's frame line, at most a manifest's size, leaving the bundle after it in br.
func readExportFrame(br *bufio.Reader) (*ExportFrame, error) {
	line, err := br.ReadSlice('\n')
	if err != nil {
		return nil, fmt.Errorf("export's frame: %w", err)
	}
	var frame ExportFrame
	if err := json.Unmarshal(line, &frame); err != nil {
		return nil, fmt.Errorf("export's frame: %w", err)
	}
	return &frame, nil
}
