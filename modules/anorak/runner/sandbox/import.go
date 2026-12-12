// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// ImportRequest is the first line of the import operation's standard input, which goes on with the save's bundle,
// exactly its size.
type ImportRequest struct {
	Repo  int64                    `json:"repo"`
	Saved *agent.SavedWorkMetadata `json:"saved"`
}

// ImportResponse is the save's refs under the names the import put them in the mirror.
type ImportResponse struct {
	Refs []agent.SavedRef `json:"refs"`
}

var (
	// importReserve is the free space an import leaves on the sandbox's filesystem.
	importReserve int64 = DefaultSpoolReserve
	// importMaxObjectSize bounds an object git must hold in memory to import a save, as the server's
	// SAVED_WORK_MAX_OBJECT_SIZE does when it takes one.
	importMaxObjectSize int64 = 256 * 1024 * 1024
	// importCheckTimeout bounds an import's checks and its git, once the bundle is in.
	importCheckTimeout = 30 * time.Minute
)

// ImportedRefPrefix is where an import puts a save's refs in the mirror: refs/<name> goes under it as <name>. Export
// leaves these out, so imported work is never saved again as the person's.
func ImportedRefPrefix(saved int64) string {
	return "refs/anorak/saved/server/" + strconv.FormatInt(saved, 10) + "/"
}

func importDirPrefix(repo int64) string {
	return "import-" + strconv.FormatInt(repo, 10) + "-"
}

// readImportRequest reads the request line, leaving r at the bundle.
func readImportRequest(r *bufio.Reader) (*ImportRequest, error) {
	var line []byte
	for {
		chunk, err := r.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > agent.MaxSavedWorkMetadataBytes+64*1024 {
			return nil, errors.New("import's request line is too long")
		}
		if err == nil {
			break
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, fmt.Errorf("import reads a request: %w", err)
		}
	}
	var req ImportRequest
	if err := json.Unmarshal(line, &req); err != nil {
		return nil, fmt.Errorf("import reads a request: %w", err)
	}
	return &req, nil
}

// importSaved imports a save the server holds into the person's mirror of the repo, the one a turn's prepare made:
// every ref of its bundle under ImportedRefPrefix, created all at once or not at all, with no checkout and nothing
// else in the mirror changed. The bundle must be exactly the save's bytes; its objects are checked as git takes them,
// as the server checked them, and published only once its refs' history is complete. Importing the same save again
// changes nothing; a ref already there at another commit, or another ref under the save's prefix, refuses it.
func (l layout) importSaved(ctx context.Context, c *AdminConfig, osUser string, uid int, req *ImportRequest, bundle io.Reader) (*ImportResponse, error) {
	s := req.Saved
	if req.Repo <= 0 || s == nil || s.ID <= 0 || s.Size <= 0 || !validSHA256(s.Checksum) || s.Manifest == nil ||
		!slices.Contains([]agent.WorkspaceKind{agent.WorkspaceBuild, agent.WorkspacePlan, agent.WorkspaceProjectFolder, agent.WorkspaceMirror}, s.Kind) {
		return nil, errors.New("import needs a repository and a save with its ID, size, checksum, kind and manifest")
	}
	if err := s.Manifest.ValidateFor(s.Kind, s.Reason); err != nil { // a cleared save may hold more
		return nil, fmt.Errorf("the save's manifest: %w", err)
	}
	mirror, run := l.mirror(req.Repo), filepath.Join(l.root, "run")
	if exists, err := l.ownedExisting(uid, mirror); err != nil || !exists {
		return nil, cmp.Or(err, errors.New("the person has no mirror of the repo here; a turn's prepare makes it"))
	}
	if err := l.owned(uid, run); err != nil {
		return nil, err
	}
	if err := writePrivate(filepath.Join(mirror, "config"), []byte(keptMirrorConfig(mirror)), 0o600); err != nil {
		return nil, err
	}
	// left by an import of this repo killed before it cleaned up; the runner runs one import of a mirror at a time
	if old, err := filepath.Glob(filepath.Join(run, importDirPrefix(req.Repo)+"*")); err == nil {
		for _, dir := range old {
			_ = os.RemoveAll(dir)
		}
	}
	dir, err := os.MkdirTemp(run, importDirPrefix(req.Repo))
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	f, err := os.OpenFile(filepath.Join(dir, "saved.bundle"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if err := receiveBundle(f, bundle, s.Size, s.Checksum, l.root); err != nil {
		return nil, err
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	refs, format, headerLen, err := agent.ReadBundleHeader(f)
	if err != nil {
		return nil, err
	}
	if format != "sha1" {
		return nil, fmt.Errorf("the mirror holds sha1 objects, and the save's are %s", format)
	}
	if !agent.SameRefs(refs, s.Manifest.Refs) {
		return nil, errors.New("the bundle's refs aren't its manifest's")
	}
	ctx, cancel := context.WithTimeout(ctx, importCheckTimeout)
	defer cancel()
	if _, err := f.Seek(headerLen, io.SeekStart); err != nil {
		return nil, err
	}
	if err := agent.CheckPackSizes(ctx, f, 20, importMaxObjectSize); err != nil {
		return nil, fmt.Errorf("the save's pack: %w", err)
	}

	env := l.exportEnv(c, osUser)
	prefix := ImportedRefPrefix(s.ID)
	targets := make([]agent.SavedRef, 0, len(refs))
	for _, r := range s.Manifest.Refs {
		targets = append(targets, agent.SavedRef{Name: prefix + strings.TrimPrefix(r.Name, "refs/"), SHA: r.SHA})
	}
	want := map[string]string{}
	for _, t := range targets {
		want[t.Name] = t.SHA
	}
	conflicting := func(existing map[string]string) error {
		for name, sha := range existing {
			if want[name] != sha {
				return fmt.Errorf("the mirror's %s isn't the save's; nothing is imported", name)
			}
		}
		return nil
	}
	git := func(stdin io.Reader, args ...string) (string, error) {
		return l.gitFrom(ctx, env, mirror, stdin, append([]string{"--git-dir=" + mirror}, args...)...)
	}
	// the save's history is complete, its own refs left out so that their being there proves nothing
	connected := func() error {
		var shas strings.Builder
		for _, t := range targets {
			shas.WriteString(t.SHA + "\n")
		}
		// on stdin, as a cleared save's refs outgrow an argument list; --not applies to the arguments only
		_, err := git(strings.NewReader(shas.String()), "rev-list", "--objects", "--quiet", "--stdin", "--not", "--exclude="+prefix+"**", "--all")
		return err
	}
	// a ref naming an object the mirror lost fails the listing, and the save's objects may bring it back
	if existing, err := l.importedRefs(ctx, env, mirror, prefix); err == nil {
		if err := conflicting(existing); err != nil {
			return nil, err
		}
		if len(existing) == len(want) && connected() == nil {
			return &ImportResponse{Refs: targets}, nil // imported before, with every object
		}
	}
	if err := l.ingestPack(ctx, env, mirror, dir, f, headerLen); err != nil {
		return nil, err
	}
	if err := connected(); err != nil {
		return nil, fmt.Errorf("the save's history isn't complete: %w", err)
	}
	existing, err := l.importedRefs(ctx, env, mirror, prefix)
	if err != nil {
		return nil, err
	}
	if err := conflicting(existing); err != nil {
		return nil, err
	}
	var tx strings.Builder
	for _, t := range targets {
		verb := "create"
		if existing[t.Name] == t.SHA {
			verb = "verify"
		}
		fmt.Fprintf(&tx, "%s %s %s\n", verb, t.Name, t.SHA)
	}
	if _, err := git(strings.NewReader(tx.String()), "update-ref", "--no-deref", "--stdin"); err != nil {
		return nil, fmt.Errorf("the save's refs; nothing is imported: %w", err)
	}
	after, err := l.importedRefs(ctx, env, mirror, prefix)
	if err != nil {
		return nil, err
	}
	if len(after) != len(want) {
		return nil, errors.New("the mirror's imported refs aren't the save's after the import")
	}
	for name, sha := range want {
		if after[name] != sha {
			return nil, fmt.Errorf("the mirror's %s isn't the save's after the import", name)
		}
	}
	return &ImportResponse{Refs: targets}, nil
}

var errImportNoRoom = errors.New("the sandbox's filesystem ran out of room for the import")

// ingestPack indexes the bundle's pack into dir, every object checked as fsck does with the server's verdicts on names
// no worktree can hold (a bundle's own fetch would take the pack unchecked), and only then moves the pack into the
// mirror, its index last as git does, so a failure leaves nothing there. While git writes, the filesystem's reserve is
// watched.
func (l layout) ingestPack(ctx context.Context, env []string, mirror, dir string, f *os.File, headerLen int64) error {
	if _, err := f.Seek(headerLen, io.SeekStart); err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go func() {
		t := time.NewTicker(250 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if free, err := freeBytes(l.root); err == nil && free < importReserve {
					cancel(errImportNoRoom)
				}
			}
		}
	}()
	out, err := l.gitFrom(ctx, env, mirror, f, "-c", "core.bigFileThreshold=16m", "-c", "core.deltaBaseCacheLimit=16m", "--git-dir="+mirror,
		"index-pack", "--stdin", "--threads=1", "--strict=hasDot=error,hasDotdot=error,hasDotgit=error,fullPathname=error,emptyName=error",
		filepath.Join(dir, "saved.pack"))
	if err != nil {
		if cause := context.Cause(ctx); errors.Is(cause, errImportNoRoom) {
			return cause
		}
		return fmt.Errorf("the save's objects: %w", err)
	}
	hash, ok := strings.CutPrefix(out, "pack\t")
	if !ok || !validObjectName(hash) {
		return fmt.Errorf("git index-pack answered %q", out)
	}
	for _, ext := range []string{"pack", "rev", "idx"} {
		src, dst := filepath.Join(dir, "saved."+ext), filepath.Join(mirror, "objects", "pack", "pack-"+hash+"."+ext)
		if _, err := os.Lstat(src); ext == "rev" && errors.Is(err, os.ErrNotExist) {
			continue // written only where pack.writeReverseIndex is on
		}
		if _, err := os.Lstat(dst); err == nil {
			continue // the mirror has this pack already
		}
		if err := os.Rename(src, dst); err != nil {
			return err
		}
	}
	return nil
}

// receiveBundle copies exactly size bytes of the save into f, checking its SHA-256 and that nothing follows, and stops
// before the sandbox's filesystem falls under importReserve. The pack git writes from it and the pack's index need up
// to twice as much again.
func receiveBundle(f *os.File, bundle io.Reader, size int64, checksum, root string) error {
	free, err := freeBytes(root)
	if err != nil {
		return err
	}
	if free < importReserve || (free-importReserve)/3 < size {
		return fmt.Errorf("the sandbox's filesystem has %d bytes free, too few to import %d bytes", free, size)
	}
	sum := sha256.New()
	w := writerFunc(func(p []byte) (int, error) {
		if free, err := freeBytes(root); err != nil || free < importReserve+int64(len(p)) {
			return 0, cmp.Or(err, errImportNoRoom)
		}
		return f.Write(p)
	})
	n, err := io.Copy(io.MultiWriter(w, sum), io.LimitReader(bundle, size))
	if err != nil {
		return err
	}
	if n != size {
		return fmt.Errorf("the bundle ended after %d of its %d bytes", n, size)
	}
	if extra, _ := io.ReadFull(bundle, make([]byte, 1)); extra != 0 {
		return errors.New("more than the bundle follows the request")
	}
	if hex.EncodeToString(sum.Sum(nil)) != checksum {
		return errors.New("the bundle isn't the save: its checksum differs")
	}
	return f.Sync()
}

// importedRefs are the refs under prefix, by name.
func (l layout) importedRefs(ctx context.Context, env []string, mirror, prefix string) (map[string]string, error) {
	out, err := l.forEachRef(ctx, env, mirror, "%(objectname) %(refname)", prefix)
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for line := range strings.SplitSeq(out, "\n") {
		if sha, name, ok := strings.Cut(line, " "); ok {
			refs[name] = sha
		}
	}
	return refs, nil
}

// gitFrom runs one git command with stdin as its standard input, nil for none, and returns its output, trimmed.
func (l layout) gitFrom(ctx context.Context, env []string, dir string, stdin io.Reader, args ...string) (string, error) {
	full := make([]string, 0, 2*len(l.gitConfig())+len(args))
	for _, kv := range l.gitConfig() {
		full = append(full, "-c", kv[0]+"="+kv[1])
	}
	cmd := exec.CommandContext(ctx, "git", append(full, args...)...) //nolint:forbidigo // the runner imports none of the server's process wrappers
	cmd.Dir, cmd.Env, cmd.Stdin = dir, env, stdin
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", gitVerb(args), err, strings.TrimSpace(errOut.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

func validSHA256(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil && len(s) == sha256.Size*2 && strings.ToLower(s) == s
}

func validObjectName(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil && (len(s) == 40 || len(s) == 64)
}

// importSpace reserves room on the sandboxes' filesystem for imports running at once, when the spool is elsewhere.
type importSpace struct {
	mu       sync.Mutex
	reserved int64
}

func (s *importSpace) admit(root string, size int64) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	free, err := freeBytes(root)
	if err != nil {
		return nil, err
	}
	if free < importReserve+s.reserved || (free-importReserve-s.reserved)/3 < size {
		return nil, errImportNoRoom
	}
	s.reserved += 3 * size
	return func() {
		s.mu.Lock()
		s.reserved -= 3 * size
		s.mu.Unlock()
	}, nil
}

// importStage is the spool's copy of a save being fetched for an import. Told the save's size before any of it, it
// reserves room for every copy the import makes: the spool's, and the launcher's with the pack and its index on the
// sandboxes' filesystem, one reservation when both are one filesystem.
type importStage struct {
	u       *UnixUser
	f       *os.File
	w       *spoolWriter
	release []func()
}

func (s *importStage) Declared(size int64) error {
	if s.w != nil || size <= 0 || size > math.MaxInt64/4 {
		return fmt.Errorf("a save of %d bytes can't be imported", size)
	}
	same, err := sameFilesystem(s.u.saves.dir, s.u.cfg.filesystem())
	if err != nil {
		return err
	}
	spoolSize := size
	if same {
		spoolSize = 4 * size
	}
	release, err := s.u.saves.admit(spoolSize)
	if err != nil {
		return err
	}
	s.release = append(s.release, release)
	if !same {
		if release, err = s.u.imports.admit(s.u.cfg.filesystem(), size); err != nil {
			return err
		}
		s.release = append(s.release, release)
	}
	s.w = &spoolWriter{f: s.f, s: s.u.saves, limit: size, hash: sha256.New()}
	return nil
}

func (s *importStage) Write(p []byte) (int, error) {
	if s.w == nil {
		return 0, errors.New("the save's size came after its bytes")
	}
	return s.w.Write(p)
}

func (s *importStage) close() {
	for _, release := range s.release {
		release()
	}
	_ = s.f.Close()
	_ = os.Remove(s.f.Name())
}

// importsDir is where the spool keeps saves being fetched for an import; reconcileSpool removes what a stopped runner
// left there, as no operation is named so.
func (s *saveSpool) importsDir() string {
	return filepath.Join(s.dir, "imports")
}

// leaseKey is the record key of the lease's workspace, for the person the config maps now.
func (u *UnixUser) leaseKey(lease *agent.Lease) (Key, error) {
	osUser, err := u.osUser(lease.CredentialOwner)
	if err != nil {
		return Key{}, err
	}
	account, err := user.Lookup(osUser)
	if err != nil {
		return Key{}, err
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil {
		return Key{}, err
	}
	kind := agent.WorkspaceKindOf(lease.WorkspaceMode, lease.Mode)
	key := Key{Person: lease.CredentialOwner, OSUser: osUser, UID: uid, Repo: lease.Repo.ID, Kind: kind}
	if kind != agent.WorkspaceProjectFolder {
		key.Task = lease.Task
	}
	return key, nil
}

// importable checks that the lease's workspace is ready and the lease's, and that it and its mirror are held by no
// save or removal.
func (u *UnixUser) importable(key Key, lease *agent.Lease) error {
	rec, has, err := u.records.load(key)
	if err != nil {
		return err
	}
	if !has || rec.State != StateReady || rec.Attempt != lease.Attempt || rec.LeaseGen != lease.Gen || rec.Save != nil || rec.Removal != nil {
		return errors.New("the lease's workspace isn't ready for it, or a save or removal holds it")
	}
	m, has, err := u.records.loadMirror(key.Mirror())
	if err != nil {
		return err
	}
	if !has || m.State != StateReady || m.Save != nil || m.Removal != nil {
		return errors.New("the person's mirror isn't ready, or a save or removal holds it")
	}
	return nil
}

// ImportSavedWork imports a save the server holds into the mirror of the lease's credential owner, see
// runner.SavedWorkImporter. The save is fetched into the spool, under its reservation, before anything is locked; the
// launcher then imports it as the person the config maps now, with the mirror's export lock, its scope's and the
// workspace's held, after the records are checked again.
func (u *UnixUser) ImportSavedWork(ctx context.Context, lease *agent.Lease, fetch func(io.Writer) (*agent.SavedWorkMetadata, error)) ([]agent.SavedRef, error) {
	if u.records == nil || u.saves == nil {
		return nil, errors.New("the sandbox keeps no records or spool to import with")
	}
	key, err := u.leaseKey(lease)
	if err != nil {
		return nil, err
	}
	if err := u.importable(key, lease); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(u.saves.importsDir(), 0o700); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(u.saves.importsDir(), "saved-*")
	if err != nil {
		return nil, err
	}
	stage := &importStage{u: u, f: f}
	defer stage.close()
	meta, err := fetch(stage)
	if err != nil {
		return nil, err
	}
	if stage.w == nil || stage.w.n != meta.Size {
		return nil, errors.New("the fetched save isn't its metadata's size")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}

	// as export and prepare take them, each given up when the import is stopped, so a wait holds no spool room past it
	var unlocks []func()
	defer func() {
		for _, unlock := range slices.Backward(unlocks) {
			unlock()
		}
	}()
	for _, k := range []any{exportLock{OSUser: key.OSUser, Repo: key.Repo}, scope{OSUser: key.OSUser, Repo: key.Repo}, key} {
		unlock, err := u.lockOfCtx(ctx, k)
		if err != nil {
			return nil, err
		}
		unlocks = append(unlocks, unlock)
	}
	if err := u.importable(key, lease); err != nil {
		return nil, err
	}
	line, err := json.Marshal(ImportRequest{Repo: lease.Repo.ID, Saved: meta})
	if err != nil {
		return nil, err
	}
	cmd := u.command(ctx, key.OSUser, key.Person, "import")
	var out, errOut bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = io.MultiReader(bytes.NewReader(append(line, '\n')), f), &out, &errOut
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("sandbox import: %w: %s", err, strings.TrimSpace(errOut.String()))
	}
	var resp ImportResponse
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		return nil, fmt.Errorf("sandbox import answered %q: %w", out.String(), err)
	}
	return resp.Refs, nil
}
