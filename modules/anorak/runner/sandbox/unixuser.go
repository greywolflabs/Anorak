// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
)

// UnixUser is the runner's side of the Unix-user sandbox: it starts the launcher as each person's OS user, which the
// admin allows with a sudo rule such as
//
//	anorak-runner ALL=(anorak-tj) NOPASSWD: /usr/local/bin/anorak agent-runner sandbox *
//
// In ModeAccount a host that runs as the account itself, as the built-in host does, starts it directly.
type UnixUser struct {
	cfg        *AdminConfig
	configPath string
	launcher   func(ctx context.Context, osUser string, args ...string) *exec.Cmd
	stub       func(args ...string) (command string, argv []string, env map[string]string) // the launcher as a program the person's agent runs itself
	records    *records
	clearDir   string   // the host's admin's clear requests, once the runner takes them
	journal    *journal // a retiring host's, once attached; read through currentJournal
	saves      *saveSpool
	imports    importSpace // room imports take on the sandboxes' filesystem, when the spool is elsewhere
	terms      terminals
	apps       apps
	pictures   previewBrowsers
	locksMu    sync.Mutex
	locks      map[any]chan struct{} // one per workspace key, and one per scope taken before it; held while full
	// acpInstalled and acpChanged are the runner's, for agents from the ACP list: where one is installed, and whom to
	// tell when a launcher found its files changed.
	acpInstalled func(string) (runner.ACPInstall, bool)
	acpChanged   func(string)
}

// scope is the folders an OS user keeps for a repo, the mirror and every workspace made from it, whose paths don't
// say whose they are. Its lock is taken before any workspace's.
type scope struct {
	OSUser string
	Repo   int64
}

var _ runner.Sandbox = (*UnixUser)(nil)

// NewUnixUser reads the admin's config, which the runner checks too, so it never acts on one others could change.
func NewUnixUser(configPath string) (*UnixUser, error) {
	c, err := LoadAdminConfig(configPath)
	if err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return &UnixUser{cfg: c, configPath: configPath, launcher: func(ctx context.Context, osUser string, args ...string) *exec.Cmd {
		return c.launcherCommand(ctx, exe, []string{"agent-runner", "sandbox"}, osUser, args)
	}, stub: func(args ...string) (string, []string, map[string]string) {
		return exe, append([]string{"agent-runner", "sandbox"}, args...), nil
	}}, nil
}

// launcherCommand starts the launcher as osUser with sudo, or in ModeAccount, for the account the host runs as itself,
// directly, with what sudo would give it: the account's home and the config's PATH, nothing of the host's.
func (c *AdminConfig) launcherCommand(ctx context.Context, exe string, prefix []string, osUser string, args []string) *exec.Cmd {
	argv := append(slices.Clone(prefix), args...)
	if account, own := ownAccount(osUser); c.Mode == ModeAccount && own {
		cmd := exec.CommandContext(ctx, exe, argv...) //nolint:forbidigo // as below
		cmd.Env = []string{"HOME=" + account.HomeDir, "USER=" + osUser, "LOGNAME=" + osUser, "PATH=" + c.Path, utf8Env()}
		return cmd
	}
	return exec.CommandContext(ctx, "sudo", append([]string{"-n", "-u", osUser, "--", exe}, argv...)...) //nolint:forbidigo // the runner imports none of the server's process wrappers; Cancel stops it gracefully
}

// ownAccount reports whether osUser is the account the runner runs as, by its real and effective UID, which the
// launcher checks again.
func ownAccount(osUser string) (*user.User, bool) {
	u, err := lookupUser(osUser)
	return u, err == nil && u.Uid == strconv.Itoa(os.Getuid()) && os.Geteuid() == os.Getuid()
}

// boundWait gives sudo a deadline after it is asked to stop, past which it is killed: the launcher behind it then
// finishes on its own. A launcher the host started directly is never killed so, since its cleanup ends what it
// started only before it exits.
func boundWait(cmd *exec.Cmd) {
	if filepath.Base(cmd.Path) == "sudo" {
		cmd.WaitDelay = 2 * stopGrace
	}
}

// keptLayout refuses a host whose records were made with another layout of the sandbox, another mode or root: the
// records name no folders, which follow from the layout, so it would lose track of them. Retire the host to change it.
func (u *UnixUser) keptLayout() error {
	path := filepath.Join(u.records.dir, "layout")
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(u.records.dir, 0o700); err != nil {
			return err
		}
		return writePrivate(path, []byte(u.cfg.layoutID()), 0o600)
	}
	if err != nil {
		return err
	}
	if string(b) != u.cfg.layoutID() {
		return fmt.Errorf("the host's workspaces were made with the sandbox's %q, and its config now says %q: retire the host to change that", b, u.cfg.layoutID())
	}
	return nil
}

// KeepRecordsIn keeps the host's workspace records in dir, a directory of the runner's own next to its spool.
func (u *UnixUser) KeepRecordsIn(dir string) {
	u.records = &records{dir: dir}
}

// lockScope takes the scope's lock and then the key's; release them together.
func (u *UnixUser) lockScope(k Key) func() {
	unlockScope := u.lockOf(scope{OSUser: k.OSUser, Repo: k.Repo})
	unlock := u.lockOf(k)
	return func() { unlock(); unlockScope() }
}

// lock is k's lock, made the first time it is asked for.
func (u *UnixUser) lock(k any) chan struct{} {
	u.locksMu.Lock()
	defer u.locksMu.Unlock()
	if u.locks == nil {
		u.locks = map[any]chan struct{}{}
	}
	ch := u.locks[k]
	if ch == nil {
		ch = make(chan struct{}, 1)
		u.locks[k] = ch
	}
	return ch
}

// tryLockOf takes k's lock if it is free.
func (u *UnixUser) tryLockOf(k any) (func(), bool) {
	ch := u.lock(k)
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, true
	default:
		return nil, false
	}
}

func (u *UnixUser) lockOf(k any) func() {
	ch := u.lock(k)
	ch <- struct{}{}
	return func() { <-ch }
}

// lockOfCtx is lockOf giving up when ctx ends.
func (u *UnixUser) lockOfCtx(ctx context.Context, k any) (func(), error) {
	ch := u.lock(k)
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (u *UnixUser) command(ctx context.Context, osUser string, person int64, op string, args ...string) *exec.Cmd {
	cmd := u.launcher(ctx, osUser, append([]string{op, "--config", u.configPath, "--user", strconv.FormatInt(person, 10)}, args...)...)
	// the launcher stops its program on SIGTERM, which sudo passes on; a hard kill would leave it to its other watches
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	boundWait(cmd)
	return cmd
}

func run(cmd *exec.Cmd, stdin []byte) ([]byte, error) {
	var out, errOut bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(stdin), &out, &errOut
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("sandbox %s: %w: %s", cmd.Args[len(cmd.Args)-1], err, strings.TrimSpace(errOut.String()))
	}
	return out.Bytes(), nil
}

// osUser is the OS user a person runs as in the admin's config now; the launcher checks it against its own reading.
func (u *UnixUser) osUser(person int64) (string, error) {
	c, err := LoadAdminConfig(u.configPath)
	if err != nil {
		return "", err
	}
	return c.OSUser(person)
}

// Prepare makes the turn's workspace ready in two launcher calls: inspect, which decides from the host's record and
// the folder what to do, then, for a new folder or a change to a clean one, apply, once the record says what is under
// way. A crash in between leaves a record that says so.
func (u *UnixUser) Prepare(ctx context.Context, lease *agent.Lease, resume bool) (runner.Workspace, *runner.WorkspaceNote, error) {
	if u.records == nil {
		return nil, nil, errors.New("the sandbox keeps no workspace records")
	}
	osUser, err := u.osUser(lease.CredentialOwner)
	if err != nil {
		return nil, nil, err
	}
	account, err := user.Lookup(osUser)
	if err != nil {
		return nil, nil, err
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil {
		return nil, nil, err
	}
	kind := agent.WorkspaceKindOf(lease.WorkspaceMode, lease.Mode)
	key := Key{Person: lease.CredentialOwner, OSUser: osUser, UID: uid, Repo: lease.Repo.ID, Kind: kind}
	if kind != agent.WorkspaceProjectFolder {
		key.Task = lease.Task
	}
	added := make([]int64, 0, len(lease.Repos))
	for _, r := range lease.Repos {
		added = append(added, r.ID)
	}
	if len(added) > 0 && kind != agent.WorkspaceBuild && kind != agent.WorkspacePlan {
		return nil, nil, &runner.RefusedError{Reason: agent.FailAddedReposProject, Detail: "added repos need the task's own folder"}
	}
	if err := validAddedRepos(key.Repo, lease.Repos); err != nil {
		return nil, nil, err
	}
	unlock, kids, err := u.lockUnit(key, added...)
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	mirror, err := u.claimMirror(key, lease.Task)
	if err != nil {
		return nil, nil, err
	}
	prepared := false
	defer func() {
		if !prepared {
			_ = u.dropUnusedClaim(key.Mirror()) // a failure is retried at the next start
		}
	}()
	rec, has, err := u.records.load(key)
	if err != nil {
		return nil, nil, err
	}
	if !has {
		rec = nil
	}
	if rec != nil && rec.Save != nil {
		return nil, nil, runner.ErrWorkspaceSaving
	}
	if rec != nil && rec.State == StateRecoveryRequired {
		return nil, nil, errRecoveryRequired
	}
	if rec != nil {
		if err := u.waitHold(ctx, rec); err != nil {
			return nil, nil, err
		}
	}
	if rec == nil && len(kids) > 0 { // a task folder no record knows holds no child the host can tell apart
		if err := u.evacuateAll(ctx, nil, kids, nil); err != nil {
			return nil, nil, err
		}
		kids = nil
	}
	req := PrepareRequest{
		CloneURL: lease.Repo.CloneURL, Repo: lease.Repo.ID, Task: lease.Task, Kind: kind, Branch: lease.Branch, BaseSHA: lease.BaseSHA,
		Token: lease.GitToken, Recover: resume, Record: rec, Hold: rec != nil && (rec.Terminal != nil || appActive(rec.App)), Children: len(kids) > 0,
		SameFiles: lease.WorkspaceMode == agent.WorkspaceSameFiles && kind == agent.WorkspaceBuild,
	}
	if lease.Node != nil {
		req.PullRef = lease.Node.PullRef
	}
	if lease.Mode == agent.PhaseReview && lease.Review != nil && lease.Review.Pull != nil { // a fork's head is only there
		req.PullRef = lease.Review.Pull.PullRef
	}
	call := func() (*PrepareResponse, error) {
		resp, err := u.prepareCall(ctx, osUser, lease.CredentialOwner, &req)
		if err != nil || resp.Action != ActionEvacuate || req.Hold {
			return resp, err
		}
		// the task folder is moved or made again: its children go first, their work kept
		if err := u.evacuateAll(ctx, rec, kids, nil); err != nil {
			return nil, err
		}
		kids, req.Children = nil, false
		return u.prepareCall(ctx, osUser, lease.CredentialOwner, &req)
	}
	resp, err := call()
	if err != nil {
		return nil, nil, err
	}
	if req.Hold && resp.Action != ActionKeep && resp.Action != ActionBusy && resp.Action != ActionBlocked {
		// the folder changes: its terminal window and its app end first, and then the folder, which they may have
		// changed, is decided again
		if err := u.closeTerminal(ctx, rec); err != nil {
			return nil, nil, err
		}
		switch open, killed, err := u.endApp(ctx, rec, agent.AppStopFolderMoved, true); {
		case err != nil:
			return nil, nil, err
		case killed:
			return nil, nil, errRecoveryRequired // endApp held the record for the host's admin
		case open:
			return nil, nil, fmt.Errorf("%w: the folder's app, an earlier runner's, is still ending", runner.ErrWorkspaceHeld)
		}
		req.Hold = false
		if resp, err = call(); err != nil {
			return nil, nil, err
		}
	}
	if d := resp.Quarantined; d != nil {
		d.Key = key
		if err := u.records.saveDamaged(d); err != nil {
			return nil, nil, err
		}
	}
	made := false
	switch resp.Action {
	case ActionAbandon:
		return nil, nil, cmp.Or(u.removeRecord(ctx, key), runner.ErrWorkspaceAbandoned)
	case ActionBlocked:
		rec.State = StateRecoveryRequired
		return nil, nil, cmp.Or(u.records.save(rec), errRecoveryRequired)
	case ActionBusy:
		return nil, nil, runner.ErrWorkspaceBusy
	case ActionCreate, ActionChange, ActionFinish:
		made = resp.Action == ActionCreate || rec != nil && rec.State == StateCreating // a create a crash interrupted is made again
		switch resp.Action {
		case ActionCreate:
			gen, err := u.records.nextGen()
			if err != nil {
				return nil, nil, err
			}
			var kept []runner.KeptWork // its children went first, while it was the old folder's
			if rec != nil {
				kept = rec.KeptAdded
			}
			rec = &Record{Key: key, Gen: gen, State: StateCreating, Target: resp.Target, KeptAdded: kept}
		case ActionChange:
			rec.State, rec.Start, rec.Target = StateChanging, resp.Current, resp.Target
		}
		rec.Session = nil // it read the folder as it was
		if err := u.records.save(rec); err != nil {
			return nil, nil, err
		}
		req.Apply, req.Finish, req.Record = true, resp.Action == ActionFinish, rec
		if resp, err = u.prepareCall(ctx, osUser, lease.CredentialOwner, &req); err != nil {
			return nil, nil, err
		}
	case ActionKeep:
	default:
		return nil, nil, fmt.Errorf("the launcher's prepare answered %q", resp.Action)
	}
	rec.State, rec.Start, rec.Target = StateReady, nil, nil
	rec.LastBase, rec.Rewound = lease.BaseSHA, resp.Rewound
	rec.Attempt, rec.LeaseGen, rec.Turn = lease.Attempt, lease.Gen, lease.Turn
	if kind == agent.WorkspaceProjectFolder {
		rec.LastTask = lease.Task
	}
	// both histories are written before the turn runs, so a save names every task whose attempts used them
	mirror.State, mirror.Tasks = StateReady, addTask(mirror.Tasks, lease.Task)
	if err := u.records.saveMirror(mirror); err != nil {
		return nil, nil, err
	}
	rec.Tasks = addTask(rec.Tasks, lease.Task)
	if err := u.records.save(rec); err != nil {
		return nil, nil, err
	}
	folders, err := u.prepareChildren(ctx, lease, rec, osUser, kids)
	if err != nil {
		return nil, nil, err
	}
	note := resp.Note
	for _, w := range rec.KeptAdded {
		if i := slices.IndexFunc(lease.Repos, func(r agent.LeaseAddedRepo) bool { return r.ID == w.Repo }); i >= 0 {
			if note == nil {
				note = &runner.WorkspaceNote{}
			}
			w.Folder = lease.Repos[i].Folder
			note.Kept = append(note.Kept, w)
		}
	}
	prepared = true
	token := lease.GitToken
	if lease.WorkspaceMode == agent.WorkspaceSameFiles { // its save is the host's: the agent's git fetches with the read token and pushes nothing
		token = lease.ReadToken
	}
	return &workspace{
		u: u, key: key, gen: rec.Gen, attempt: lease.Attempt, osUser: osUser, person: lease.CredentialOwner, dir: resp.Dir, added: folders, token: token, readToken: lease.ReadToken, cloneURL: lease.Repo.CloneURL, pushRepos: pushReposOf(lease), mcpAllowed: lease.MCPAllowed, author: lease.Author, node: lease.Mode == agent.PhaseNode, modelServer: lease.ModelServer, model: lease.Model, readOnly: lease.Mode == agent.PhasePlan || lease.Mode == agent.PhaseReview, made: made,
		pull: lease.Mode == agent.PhaseReview && lease.Review != nil && lease.Review.Pull != nil,
	}, note, nil
}

func newBlocker(code agent.BlockerCode, detail string) *agent.Blocker {
	if len(detail) > agent.MaxBlockerDetail {
		detail = strings.ToValidUTF8(detail[:agent.MaxBlockerDetail], "")
	}
	return &agent.Blocker{Code: code, Detail: detail, Since: time.Now().Unix()}
}

// setBlocker records a blocker, keeping when it began while the same one holds, and reports whether it changed.
func setBlocker(blocker **agent.Blocker, code agent.BlockerCode, detail string) bool {
	b := newBlocker(code, detail)
	if old := *blocker; old != nil && old.Code == code {
		if old.Detail == b.Detail {
			return false
		}
		b.Since = old.Since
	}
	*blocker = b
	return true
}

// claimMirror returns the record of the mirror the workspace is made from, recorded as creating before prepare first
// makes the mirror. It refuses, recording why, when someone else's records hold the OS user's folders for the repo,
// whose paths would be shared, or when the mirror's task history can't take another task without a save leaving one
// out. Call it with the scope locked.
func (u *UnixUser) claimMirror(key Key, task int64) (*MirrorRecord, error) {
	mirror, has, err := u.records.loadMirror(key.Mirror())
	if err != nil {
		return nil, err
	}
	if has && mirror.Save != nil {
		return nil, runner.ErrWorkspaceSaving
	}
	if !has {
		gen, err := u.records.nextGen()
		if err != nil {
			return nil, err
		}
		mirror = &MirrorRecord{MirrorKey: key.Mirror(), Gen: gen, State: StateRefused}
	}
	block := func(code, cause agent.BlockerCode, detail string) (*MirrorRecord, error) {
		if !has || mirror.Blocker == nil || mirror.Blocker.Code != code {
			mirror.Blocker = newBlocker(code, detail)
			if err := u.records.saveMirror(mirror); err != nil {
				return nil, err
			}
		}
		return nil, &runner.BlockedError{Code: cause, Detail: detail}
	}
	other, cause, err := u.collision(key)
	if err != nil {
		return nil, err
	}
	if other != "" {
		return block(agent.BlockerAccountCollision, cause, other)
	}
	if _, found := slices.BinarySearch(mirror.Tasks, task); task > 0 && !found && len(mirror.Tasks) >= agent.MaxSaveTasks {
		return block(agent.BlockerTooMany, agent.BlockerTooMany, fmt.Sprintf("the mirror was used by %d tasks, as many as a save can name", len(mirror.Tasks)))
	}
	cleared := mirror.Blocker != nil && mirror.Blocker.Code == agent.BlockerAccountCollision // a full history stays reported
	if cleared {
		mirror.Blocker = nil
	}
	if mirror.State == StateRefused {
		mirror.State, cleared = StateCreating, true // recorded before prepare first makes the mirror
	}
	if cleared || !has {
		if err := u.records.saveMirror(mirror); err != nil {
			return nil, err
		}
	}
	return mirror, nil
}

// collision describes another person's, or another account's of the same name, records of the OS user's folders for
// the repo, which the workspace would share, and the blocker of what holds them; empty when there are none. Call it
// with the scope locked.
func (u *UnixUser) collision(key Key) (string, agent.BlockerCode, error) {
	other := func(person int64, osUser string, uid int, repo int64) bool {
		return osUser == key.OSUser && repo == key.Repo && (person != key.Person || uid != key.UID)
	}
	mirrors, err := u.records.listMirrors()
	if err != nil {
		return "", "", err
	}
	for _, m := range mirrors {
		switch {
		case m.State == StateRefused || !other(m.Person, m.OSUser, m.UID, m.Repo):
		case m.Person == UnattributedPerson:
			return fmt.Sprintf("%s's folders for repository %d hold a mirror whose records don't agree on whose it is", key.OSUser, key.Repo), agent.BlockerUnattributed, nil
		default:
			return fmt.Sprintf("%s's folders for repository %d still hold user %d's mirror (uid %d)", key.OSUser, key.Repo, m.Person, m.UID), agent.BlockerAccountCollision, nil
		}
	}
	recs, err := u.records.list() // after the mirrors: an unattributed one is the cause, its records only part of it
	if err != nil {
		return "", "", err
	}
	for _, r := range recs {
		if other(r.Person, r.OSUser, r.UID, r.Repo) {
			return fmt.Sprintf("%s's folders for repository %d still hold user %d's workspaces (uid %d)", key.OSUser, key.Repo, r.Person, r.UID), agent.BlockerAccountCollision, nil
		}
	}
	kids, err := u.records.listAdded()
	if err != nil {
		return "", "", err
	}
	for _, k := range kids {
		if other(k.Person, k.OSUser, k.UID, k.Added) {
			return fmt.Sprintf("%s's folders for repository %d still hold user %d's added repo folders (uid %d)", key.OSUser, key.Repo, k.Person, k.UID), agent.BlockerAccountCollision, nil
		}
	}
	damaged, err := u.records.listDamaged()
	if err != nil {
		return "", "", err
	}
	for _, d := range damaged {
		if other(d.Person, d.OSUser, d.UID, d.Repo) {
			return fmt.Sprintf("%s's folders for repository %d still hold user %d's quarantined folder %s", key.OSUser, key.Repo, d.Person, filepath.Base(d.Path)), agent.BlockerQuarantined, nil
		}
	}
	return "", "", nil
}

// errRecoveryRequired is a turn refused for a folder the host couldn't safely recover.
var errRecoveryRequired error = &runner.BlockedError{Code: agent.BlockerRecoveryRequired}

// holdWait is how long prepare waits for an earlier attempt's programs to be confirmed gone.
var holdWait = 30 * time.Second

// waitHold waits until the executions recorded in the folder are confirmed gone, and then forgets them. One whose
// launcher was killed leaves the folder for the host's admin.
func (u *UnixUser) waitHold(ctx context.Context, rec *Record) error {
	deadline := time.Now().Add(holdWait)
	for {
		running, killed, err := u.probe(ctx, rec)
		if err != nil {
			return err
		}
		if killed {
			rec.State = StateRecoveryRequired
			return cmp.Or(u.records.save(rec), errRecoveryRequired)
		}
		if !running {
			rec.Execs = nil
			return nil
		}
		if time.Now().After(deadline) {
			return runner.ErrWorkspaceHeld
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// probe asks the launcher, as the OS user the record names, whether the folder's executions may still run. One the
// host can no longer run as counts as running, since nothing can confirm it gone.
// idle says whether nothing of the folder may still run before it is saved or removed: its executions, which probe
// confirms, and its terminal window and app, which drainTerminal and endApp ask to end without waiting. A turn's
// prepare waits for its executions alone, and keeps a terminal's shell and an app.
func (u *UnixUser) idle(ctx context.Context, rec *Record) (running, killed bool, err error) {
	if running, killed, err = u.probe(ctx, rec); err != nil || killed {
		return running, killed, err
	}
	open, windowKilled, err := u.drainTerminal(ctx, rec)
	if err != nil || windowKilled {
		return running || open, windowKilled, err
	}
	appOpen, appKilled, err := u.endApp(ctx, rec, agent.AppStopFolderRemoved, false)
	return running || open || appOpen, appKilled, err
}

func (u *UnixUser) probe(ctx context.Context, rec *Record) (running, killed bool, err error) {
	if len(rec.Execs) == 0 {
		return false, false, nil
	}
	if account, err := user.Lookup(rec.OSUser); err != nil || account.Uid != strconv.Itoa(rec.UID) {
		return true, false, nil //nolint:nilerr // the account is gone, or another is under that name: nothing can confirm these
	}
	b, err := json.Marshal(ProbeRequest{Execs: rec.Execs})
	if err != nil {
		return false, false, err
	}
	// as the account the record names, also when the config no longer maps the person to it
	out, err := run(u.historical(ctx, rec.OSUser, rec.UID, "probe"), b)
	if err != nil {
		return false, false, err
	}
	var resp ProbeResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		return false, false, err
	}
	return resp.Running, resp.Killed, nil
}

// addExec records an execution in the folder's record before it starts, so its programs hold the folder even
// across a restart. It refuses a folder that changed since its attempt prepared it.
func (u *UnixUser) addExec(key Key, gen int64, attempt, id string) error {
	defer u.lockScope(key)()
	rec, has, err := u.records.load(key)
	if err != nil {
		return err
	}
	if !has || rec.Gen != gen || rec.Attempt != attempt || rec.State != StateReady {
		return errors.New("the workspace changed since its attempt prepared it")
	}
	mirror, _, err := u.records.loadMirror(key.Mirror())
	if err != nil {
		return err
	}
	if rec.Save != nil || mirror != nil && mirror.Save != nil {
		return runner.ErrWorkspaceSaving
	}
	rec.Execs = append(rec.Execs, id)
	return u.records.save(rec)
}

// swapSession puts session on the folder's record in place of the one it holds, which it answers. It refuses a
// folder that changed since its attempt prepared it, as addExec does.
func (u *UnixUser) swapSession(key Key, gen int64, attempt string, session *runner.KeptSession) (*runner.KeptSession, error) {
	defer u.lockScope(key)()
	rec, has, err := u.records.load(key)
	if err != nil {
		return nil, err
	}
	if !has || rec.Gen != gen || rec.Attempt != attempt || rec.State != StateReady {
		return nil, errors.New("the workspace changed since its attempt prepared it")
	}
	held := rec.Session
	if held != nil || session != nil {
		rec.Session = session
		err = u.records.save(rec)
	}
	return held, err
}

func (u *UnixUser) prepareCall(ctx context.Context, osUser string, person int64, req *PrepareRequest) (*PrepareResponse, error) {
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	out, err := run(u.command(ctx, osUser, person, "prepare"), b)
	if err != nil {
		return nil, err
	}
	var resp PrepareResponse
	if err := json.Unmarshal(out, &resp); err != nil || resp.Dir == "" {
		return nil, errors.New("the launcher's prepare answered no workspace")
	}
	return &resp, nil
}

// People reads the admin's config again, so a person the admin removes stops being reported at once. The launcher
// reads it on every operation too.
func (u *UnixUser) People() ([]agent.HostUser, error) {
	c, err := LoadAdminConfig(u.configPath)
	if err != nil {
		return nil, err
	}
	people := make([]agent.HostUser, 0, len(c.Users))
	for id, osUser := range c.Users {
		n, _ := strconv.ParseInt(id, 10, 64) // LoadAdminConfig checked every key
		uid := -1
		if account, err := lookupUser(osUser); err == nil {
			if v, err := strconv.Atoi(account.Uid); err == nil {
				uid = v
			}
		}
		people = append(people, agent.HostUser{ID: n, OSUser: osUser, UID: uid})
	}
	slices.SortFunc(people, func(a, b agent.HostUser) int { return cmp.Compare(a.ID, b.ID) })
	return people, nil
}

// Workspaces are the host's records of the folders it keeps, in a stable order.
func (u *UnixUser) Workspaces() ([]agent.WorkspaceReport, error) {
	if u.records == nil {
		return nil, nil
	}
	all, err := u.records.list()
	if err != nil {
		return nil, err
	}
	reports := make([]agent.WorkspaceReport, 0, len(all))
	for _, r := range all {
		report := agent.WorkspaceReport{Person: r.Person, OSUser: r.OSUser, OSUID: r.UID, Repo: r.Repo, Kind: r.Kind, Task: r.Task, Gen: r.Gen}
		if r.State == StateRecoveryRequired {
			report.Blocked = true
		}
		reports = append(reports, report)
	}
	slices.SortFunc(reports, func(a, b agent.WorkspaceReport) int {
		return cmp.Or(cmp.Compare(a.Person, b.Person), cmp.Compare(a.OSUser, b.OSUser), cmp.Compare(a.Repo, b.Repo), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Task, b.Task))
	})
	return reports, nil
}

// Cleanup removes a workspace the server said to, only at the generation it named. The record turns removing, with
// its reason, before the launcher acts, so a restart finishes the removal; a folder held for the host's admin stays.
func (u *UnixUser) Cleanup(ctx context.Context, rm agent.WorkspaceRemoval) (string, error) {
	if u.records == nil {
		return "", nil
	}
	if rm.Reason != agent.RemovalTaskDone && rm.Reason != agent.RemovalRepoDeleted {
		return "", fmt.Errorf("no removal for %q", rm.Reason)
	}
	key := Key{Person: rm.Person, OSUser: rm.OSUser, UID: rm.OSUID, Repo: rm.Repo, Kind: rm.Kind, Task: rm.Task}
	unlock, _, err := u.lockUnit(key)
	if err != nil {
		return "", err
	}
	defer unlock()
	rec, has, err := u.records.load(key)
	if err != nil || !has || rec.Gen != rm.Gen || rec.State == StateRecoveryRequired {
		return "", err // gone, made again since, or held for the host's admin
	}
	if rec.Save != nil {
		if rm.Reason == agent.RemovalTaskDone {
			return "", nil // its work is being saved on the server, which then says when it goes
		}
		// a deleted repo's: kept on the record, and finished beside the save's steps, as its own OS user
		write, err := authorize(&Removal{Reason: agent.RemovalRepoDeleted}, rec.Save, &rec.Removal, &rec.Blocker)
		if err != nil || !write {
			return "", err
		}
		return "", u.records.save(rec)
	}
	running, killed, err := u.idle(ctx, rec)
	switch {
	case err != nil:
		return "", err
	case killed:
		rec.State = StateRecoveryRequired
		return "", u.records.save(rec)
	case running:
		return "", nil // the next answer tries again
	}
	rec.Execs = nil
	switch {
	case rec.State != StateRemoving:
		rec.NoSave = rec.State == StateCreating // nothing of the person's reached it
		rec.State, rec.Reason = StateRemoving, rm.Reason
		if err := u.records.save(rec); err != nil {
			return "", err
		}
	case rm.Reason == agent.RemovalRepoDeleted && rec.Reason != agent.RemovalRepoDeleted:
		rec.Reason = agent.RemovalRepoDeleted // a deleted repo's folder goes without a save, also one already going
		if err := u.records.save(rec); err != nil {
			return "", err
		}
	}
	return u.finishRemoval(ctx, rec)
}

// finishRemoval runs the launcher's cleanup as the OS user the record names, which must still be the person's: one
// the config no longer maps them to keeps its folders until their work can be saved on the server
//.
func (u *UnixUser) finishRemoval(ctx context.Context, rec *Record) (string, error) {
	osUser, err := u.osUser(rec.Person)
	if err != nil || osUser != rec.OSUser {
		return "", nil //nolint:nilerr // not mapped to that OS user anymore: kept
	}
	if account, err := user.Lookup(osUser); err != nil || account.Uid != strconv.Itoa(rec.UID) {
		return "", nil //nolint:nilerr // another account under that name: kept
	}
	kids, err := u.records.childrenOf(rec.Key)
	if err != nil {
		return "", err
	}
	if err := u.evacuateAll(ctx, rec, kids, nil); err != nil {
		return "", err
	}
	req := CleanupRequest{
		Repo: rec.Repo, Kind: rec.Kind, Task: rec.Task, Gen: rec.Gen, Save: rec.Reason == agent.RemovalTaskDone && !rec.NoSave,
		Message: fmt.Sprintf("Saved by the agent host before removing the workspace\n\nReason: %s\nTask: %d\nTurn: %s\nAttempt: %s\n", rec.Reason, rec.Task, rec.Turn, rec.Attempt),
	}
	if rec.Reason == agent.RemovalRepoDeleted {
		all, err := u.records.list()
		if err != nil {
			return "", err
		}
		child, err := u.records.addedInScope(rec.OSUser, rec.Repo)
		if err != nil {
			return "", err
		}
		req.Mirror = !child && !slices.ContainsFunc(all, func(o *Record) bool {
			return o.Key != rec.Key && o.Person == rec.Person && o.OSUser == rec.OSUser && o.UID == rec.UID && o.Repo == rec.Repo
		})
	}
	b, err := json.Marshal(req)
	if err != nil {
		return "", err
	}
	out, err := run(u.command(ctx, osUser, rec.Person, "cleanup"), b)
	if err != nil {
		return "", err
	}
	var resp CleanupResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		return "", err
	}
	if d := resp.Quarantined; d != nil {
		d.Key = rec.Key
		if err := u.records.saveDamaged(d); err != nil {
			return "", err
		}
	}
	if req.Mirror {
		gone, err := u.savesOfScope(rec.Mirror())
		if err != nil {
			return "", err
		}
		if err := u.records.removeDamaged(rec.Person, rec.OSUser, rec.UID, rec.Repo, agent.RemovalRepoDeleted); err != nil {
			return "", err
		}
		if err := u.records.removeMirror(rec.Mirror(), agent.RemovalRepoDeleted); err != nil {
			return "", err
		}
		for _, save := range gone {
			if err := u.dropSave(save); err != nil {
				return "", err
			}
		}
	}
	return resp.Saved, u.removeRecord(ctx, rec.Key)
}

// Reconcile settles what a restart cut short, before the host reports or acts on its workspaces: executions it can
// confirm gone are forgotten, a killed launcher's folder is held for the host's admin, a half-made folder is removed,
// an interrupted change is finished or held, and an interrupted removal is finished.
func (u *UnixUser) Reconcile(ctx context.Context) ([]runner.SavedWork, error) {
	if u.records == nil {
		return nil, nil
	}
	if err := u.keptLayout(); err != nil {
		return nil, err
	}
	if err := u.seed(); err != nil {
		return nil, err
	}
	// unused claims go before the survey, so a mirror one left on disk is found with no record, and never claimed
	mirrors, err := u.records.listMirrors()
	if err != nil {
		return nil, err
	}
	for _, m := range mirrors {
		if m.State == StateCreating {
			unlock := u.lockOf(scope{OSUser: m.OSUser, Repo: m.Repo})
			err := u.dropUnusedClaim(m.MirrorKey)
			unlock()
			if err != nil {
				return nil, err
			}
		}
	}
	surveyErr := errors.Join(u.reconcileAdded(ctx), u.survey(ctx, false), u.reconcileSpool())
	all, err := u.records.list()
	if err != nil {
		return nil, err
	}
	var saved []runner.SavedWork
	var errs []error
	for _, rec := range all {
		if rec.Save != nil && rec.State != StateRemoving || rec.Removal != nil {
			continue // its save's own steps recover it once protocol 3 is confirmed, or its kept removal finishes
		}
		unlock, _, err := u.lockUnit(rec.Key)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		ref, err := u.reconcile(ctx, rec)
		errs = append(errs, u.reconcileApp(ctx, rec.Key))
		unlock()
		errs = append(errs, err)
		if ref != "" {
			saved = append(saved, runner.SavedWork{Workspace: agent.WorkspaceReport{Person: rec.Person, OSUser: rec.OSUser, OSUID: rec.UID, Repo: rec.Repo, Kind: rec.Kind, Task: rec.Task, Gen: rec.Gen}, Ref: ref})
		}
	}
	return saved, errors.Join(append(errs, surveyErr)...)
}

// seed gives records from before task histories and mirror records what is still known: a workspace's own task, a
// project folder's last task, and a record of every mirror a workspace or quarantined folder was made from, with
// their tasks. Evidence is grouped by the folders' paths, an OS user's for a repo: when it names more than one person
// or UID there, the mirror is recorded as unattributed, never given to one of them. A history longer than a save can
// name is reported. Use the host never recorded can't be recovered. It changes nothing when run again.
func (u *UnixUser) seed() error {
	all, err := u.records.list()
	if err != nil {
		return err
	}
	damaged, err := u.records.listDamaged()
	if err != nil {
		return err
	}
	mirrors, err := u.records.listMirrors()
	if err != nil {
		return err
	}
	type evidence struct {
		owners map[MirrorKey]bool
		tasks  []int64
	}
	scopes := map[scope]*evidence{}
	add := func(k MirrorKey, tasks ...int64) {
		sc := scope{OSUser: k.OSUser, Repo: k.Repo}
		e := scopes[sc]
		if e == nil {
			e = &evidence{owners: map[MirrorKey]bool{}}
			scopes[sc] = e
		}
		e.owners[k] = true
		for _, t := range tasks {
			e.tasks = addTask(e.tasks, t)
		}
	}
	for _, rec := range all {
		changed := false
		if len(rec.Tasks) == 0 {
			rec.Tasks = addTask(nil, cmp.Or(rec.Task, rec.LastTask))
			changed = len(rec.Tasks) > 0
		}
		if b := overLimit(rec.Tasks); b != nil && rec.Blocker == nil && !clearing(rec.Clear) {
			rec.Blocker, changed = b, true
		}
		if changed {
			if err := u.records.save(rec); err != nil {
				return err
			}
		}
		add(rec.Mirror(), rec.Tasks...)
	}
	for _, d := range damaged {
		add(d.Mirror(), d.Task)
	}
	known := map[MirrorKey]bool{}
	unattributed := map[scope]*MirrorRecord{}
	attributed := map[scope][]MirrorKey{}
	for _, m := range mirrors {
		known[m.MirrorKey] = true
		sc := scope{OSUser: m.OSUser, Repo: m.Repo}
		if m.Person == UnattributedPerson {
			unattributed[sc] = m
		}
		if m.State == StateRefused || m.Person == UnattributedPerson {
			continue
		}
		attributed[sc] = append(attributed[sc], m.MirrorKey)
		if b := overLimit(m.Tasks); b != nil && m.Blocker == nil && !clearing(m.Clear) {
			m.Blocker = b
			if err := u.records.saveMirror(m); err != nil {
				return err
			}
		}
		add(m.MirrorKey, m.Tasks...)
	}
	for sc, e := range scopes {
		create := func(k MirrorKey, blocker *agent.Blocker) error {
			if known[k] {
				return nil
			}
			gen, err := u.records.nextGen()
			if err != nil {
				return err
			}
			return u.records.saveMirror(&MirrorRecord{MirrorKey: k, Gen: gen, State: StateReady, Tasks: e.tasks, Blocker: cmp.Or(blocker, overLimit(e.tasks))})
		}
		if len(e.owners) > 1 || unattributed[sc] != nil {
			if err := u.consolidate(sc, unattributed[sc], e.owners, e.tasks, attributed[sc]); err != nil {
				return err
			}
			continue
		}
		for k := range e.owners {
			if err := create(k, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

// consolidate makes the one record of a mirror whose records don't agree on whose it is: an unattributed record with
// every task they name, written first, and then the mirror records that gave it to one person retired, so a crash in
// between is finished at the next start.
func (u *UnixUser) consolidate(sc scope, rec *MirrorRecord, owners map[MirrorKey]bool, tasks []int64, retire []MirrorKey) error {
	names := make([]string, 0, len(owners))
	for k := range owners {
		names = append(names, fmt.Sprintf("user %d (uid %d)", k.Person, k.UID))
	}
	slices.Sort(names)
	changed := rec == nil
	if rec == nil {
		gen, err := u.records.nextGen()
		if err != nil {
			return err
		}
		rec = &MirrorRecord{
			MirrorKey: MirrorKey{Person: UnattributedPerson, OSUser: sc.OSUser, UID: UnattributedUID, Repo: sc.Repo}, Gen: gen, State: StateReady,
			Blocker: newBlocker(agent.BlockerUnattributed, "records name "+strings.Join(names, ", ")),
		}
	}
	for _, t := range tasks {
		if merged := addTask(rec.Tasks, t); len(merged) != len(rec.Tasks) {
			rec.Tasks, changed = merged, true
		}
	}
	if changed {
		if err := u.records.saveMirror(rec); err != nil {
			return err
		}
	}
	for _, k := range retire {
		m, has, err := u.records.loadMirror(k)
		if err != nil || !has {
			return err
		}
		if m.Save != nil { // its save goes on as bound; the conflict is left for the host's admin
			if m.Blocker == nil {
				m.Blocker = newBlocker(agent.BlockerUnattributed, "records name "+strings.Join(names, ", "))
				if err := u.records.saveMirror(m); err != nil {
					return err
				}
			}
			continue
		}
		if err := u.records.removeMirror(k, ""); err != nil {
			return err
		}
	}
	return nil
}

// dropUnusedClaim forgets a mirror claim prepare recorded but never used: a creating record that no workspace or
// quarantined folder was made from, so nothing of the person's reached the mirror; a later prepare fetches it again.
// A mirror left on disk without a record is found by the host's inventory of the sandboxes. Call it with the scope
// locked.
func (u *UnixUser) dropUnusedClaim(k MirrorKey) error {
	m, has, err := u.records.loadMirror(k)
	if err != nil || !has || m.State != StateCreating || m.Save != nil {
		return err
	}
	recs, err := u.records.list()
	if err != nil {
		return err
	}
	damaged, err := u.records.listDamaged()
	if err != nil {
		return err
	}
	if slices.ContainsFunc(recs, func(r *Record) bool { return r.Mirror() == k }) || slices.ContainsFunc(damaged, func(d *Damaged) bool { return d.Mirror() == k }) {
		return nil
	}
	return u.records.removeMirror(k, "")
}

// overLimit is the blocker of a task history longer than a save can name, nil for one that fits.
func overLimit(tasks []int64) *agent.Blocker {
	return overLimitFor(tasks, "")
}

// overLimitFor is overLimit for a save of a reason, whose bounds may be higher.
func overLimitFor(tasks []int64, reason agent.SaveReason) *agent.Blocker {
	_, most := agent.SaveBounds(reason)
	if len(tasks) <= most {
		return nil
	}
	return newBlocker(agent.BlockerTooMany, fmt.Sprintf("used by %d tasks, more than the %d a save can name", len(tasks), most))
}

// Inventory is the host's workspaces, mirrors and quarantined folders, in a stable order.
func (u *UnixUser) Inventory() ([]runner.InventoryEntry, error) {
	if u.records == nil {
		return nil, nil
	}
	recs, err := u.records.list()
	if err != nil {
		return nil, err
	}
	mirrors, err := u.records.listMirrors()
	if err != nil {
		return nil, err
	}
	damaged, err := u.records.listDamaged()
	if err != nil {
		return nil, err
	}
	entries := make([]runner.InventoryEntry, 0, len(recs)+len(mirrors)+len(damaged))
	for _, r := range recs {
		entries = append(entries, recordEntry(r))
	}
	for _, m := range mirrors {
		entries = append(entries, mirrorEntry(m))
	}
	for _, d := range damaged {
		entries = append(entries, damagedEntry(d))
	}
	slices.SortFunc(entries, func(a, b runner.InventoryEntry) int {
		return cmp.Or(cmp.Compare(a.Person, b.Person), cmp.Compare(a.OSUser, b.OSUser), cmp.Compare(a.Repo, b.Repo), cmp.Compare(a.Kind, b.Kind),
			cmp.Compare(a.Task, b.Task), cmp.Compare(a.Quarantine, b.Quarantine))
	})
	return entries, nil
}

func recordEntry(r *Record) runner.InventoryEntry {
	e := runner.InventoryEntry{WorkspaceReport: agent.WorkspaceReport{Person: r.Person, OSUser: r.OSUser, OSUID: r.UID, Repo: r.Repo, Kind: r.Kind, Task: r.Task, Gen: r.Gen}, State: string(r.State), Blocker: r.Blocker}
	if r.Save != nil {
		e.State, e.Operation = string(r.Save.Phase), r.Save.Operation
	}
	if r.Removal != nil {
		e.State = string(StateRemoving)
	}
	if r.State == StateRecoveryRequired {
		e.Blocked = true
		if e.Blocker == nil {
			e.Blocker = &agent.Blocker{Code: agent.BlockerRecoveryRequired}
		}
	}
	return e
}

func mirrorEntry(m *MirrorRecord) runner.InventoryEntry {
	e := runner.InventoryEntry{WorkspaceReport: agent.WorkspaceReport{Person: m.Person, OSUser: m.OSUser, OSUID: m.UID, Repo: m.Repo, Kind: agent.WorkspaceMirror, Gen: m.Gen}, State: string(m.State), Blocker: m.Blocker}
	if m.Person == UnattributedPerson && (m.Blocker == nil || m.Blocker.Code != agent.BlockerUnattributed) {
		// a mirror of no one's always reports why, its save's own blocker in the detail
		e.Blocker = &agent.Blocker{Code: agent.BlockerUnattributed, Detail: "no record of whose it is"}
		if m.Blocker != nil {
			e.Blocker = newBlocker(agent.BlockerUnattributed, string(m.Blocker.Code)+": "+m.Blocker.Detail)
			e.Blocker.Since = m.Blocker.Since
		}
	}
	if m.Save != nil {
		e.State, e.Operation = string(m.Save.Phase), m.Save.Operation
	}
	if m.Removal != nil {
		e.State = string(StateRemoving)
	}
	return e
}

func damagedEntry(d *Damaged) runner.InventoryEntry {
	e := runner.InventoryEntry{
		WorkspaceReport: agent.WorkspaceReport{Person: d.Person, OSUser: d.OSUser, OSUID: d.UID, Repo: d.Repo, Kind: d.Kind, Task: d.Task, Gen: d.Gen},
		Quarantine:      filepath.Base(d.Path), Blocker: cmp.Or(d.Blocker, &agent.Blocker{Code: agent.BlockerQuarantined, Detail: d.Path}),
	}
	if d.Save != nil {
		e.State, e.Operation = string(d.Save.Phase), d.Save.Operation
	}
	if d.Removal != nil {
		e.State = string(StateRemoving)
	}
	return e
}

func (u *UnixUser) reconcile(ctx context.Context, rec *Record) (string, error) {
	running, killed, err := u.idle(ctx, rec)
	if err != nil {
		return "", err
	}
	if killed {
		rec.State = StateRecoveryRequired
		return "", u.records.save(rec)
	}
	if !running && len(rec.Execs) > 0 {
		rec.Execs = nil
		if err := u.records.save(rec); err != nil {
			return "", err
		}
	}
	if running {
		return "", nil
	}
	switch {
	case rec.State == StateRemoving && rec.Reason == agent.RemovalTaskDone && (!rec.NoSave || rec.Save != nil):
		return "", nil // waits for the server's next answer, which may now ask for a save on the server instead
	case rec.State == StateRemoving:
		return u.finishRemoval(ctx, rec)
	case rec.State == StateCreating && rec.Save != nil:
		return "", nil // its save finds nothing in it, and the server says when it goes
	case rec.State == StateCreating: // nothing of the person's reached it: removed now, made again on next use
		rec.State, rec.Reason, rec.NoSave = StateRemoving, agent.RemovalTaskDone, true
		if err := u.records.save(rec); err != nil {
			return "", err
		}
		return u.finishRemoval(ctx, rec)
	case rec.State == StateChanging:
		return "", u.settle(ctx, rec)
	}
	return "", nil
}

// settle finishes a change a restart interrupted, through the launcher as the OS user the record names, or leaves the
// folder for the host's admin. One the host can no longer run as waits for the folder's next prepare.
func (u *UnixUser) settle(ctx context.Context, rec *Record) error {
	if account, err := user.Lookup(rec.OSUser); err != nil || account.Uid != strconv.Itoa(rec.UID) {
		return nil //nolint:nilerr // the account is gone, or another is under that name
	}
	b, err := json.Marshal(SettleRequest{Repo: rec.Repo, Kind: rec.Kind, Task: rec.Task, Record: rec})
	if err != nil {
		return err
	}
	out, err := run(u.historical(ctx, rec.OSUser, rec.UID, "settle"), b)
	if err != nil {
		return err
	}
	var resp SettleResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		return err
	}
	if resp.Finished {
		rec.State, rec.Start, rec.Target = StateReady, nil, nil
	} else {
		rec.State = StateRecoveryRequired
	}
	return u.saveLive(ctx, rec)
}

// saveLive writes a record unless the step it is for ended meanwhile, so nothing a closed gate cut short is kept.
func (u *UnixUser) saveLive(ctx context.Context, rec *Record) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return u.records.save(rec)
}

func (u *UnixUser) saveMirrorLive(ctx context.Context, m *MirrorRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return u.records.saveMirror(m)
}

type workspace struct {
	mu      sync.Mutex // guards pushRepos and added
	pushMu  sync.Mutex // serializes editPushRepos
	u       *UnixUser
	key     Key
	gen     int64
	attempt string
	osUser  string
	person  int64
	dir     string
	token   string
	// readToken and cloneURL give the engine's git the instance's other repositories, read only
	readToken, cloneURL string
	pushRepos           []string           // but these linked CI repositories and added repos get token
	added               []string           // the added repos' folders inside dir
	mcpAllowed          string             // the lease's
	author              *agent.LeaseAuthor // the lease's
	node                bool               // a pipeline node's turn
	readOnly            bool               // a planning or review turn
	modelServer         *agent.LeaseModelServer
	model               string
	made                bool // this attempt's prepare made the folder
	pull                bool // a pull request turn's, whose engine gets none of the repo's instructions (ExecHeader.NoRepoContext)
}

func (w *workspace) Dir() string { return w.dir }

func (w *workspace) Made() bool { return w.made }

func (w *workspace) TakeSession() (*runner.KeptSession, error) {
	return w.u.swapSession(w.key, w.gen, w.attempt, nil)
}

func (w *workspace) KeepSession(s *runner.KeptSession) error {
	_, err := w.u.swapSession(w.key, w.gen, w.attempt, s)
	return err
}

// editPushRepos changes the repos besides its own the attempt's token pushes to, for its running programs too: the
// credential helper reads them on every call. pushMu keeps two tools' edits from losing one another.
func (w *workspace) editPushRepos(ctx context.Context, edit func([]string) []string) error {
	w.pushMu.Lock()
	defer w.pushMu.Unlock()
	w.mu.Lock()
	repos := edit(slices.Clone(w.pushRepos))
	same := slices.Equal(repos, w.pushRepos)
	w.mu.Unlock()
	if same {
		return nil
	}
	b, err := json.Marshal(PushListRequest{Attempt: w.attempt, Repos: repos})
	if err != nil {
		return err
	}
	if _, err := run(w.u.command(ctx, w.osUser, w.person, "push-list"), b); err != nil {
		return err
	}
	w.mu.Lock()
	w.pushRepos = repos
	w.mu.Unlock()
	return nil
}

func (w *workspace) Start(ctx context.Context, stderr io.Writer, engine string, args ...string) (*runner.Process, error) {
	return w.StartWith(ctx, stderr, runner.StartOptions{}, engine, args...)
}

// StartWith is Start with the names of the tools bridge's tools, for the engine's rules. A program the launcher refused
// to start for a missing sign-in, setup or processor feature ends with runner.ErrLoginRequired, runner.ErrNeedsSetup or
// runner.ErrUnsupportedCPU.
func (w *workspace) StartWith(ctx context.Context, stderr io.Writer, opts runner.StartOptions, engine string, args ...string) (*runner.Process, error) {
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	exec := hex.EncodeToString(id)
	if err := w.u.addExec(w.key, w.gen, w.attempt, exec); err != nil {
		return nil, err
	}
	flags := append([]string{"--dir", w.dir, "--exec", exec, "--runner-pid", strconv.Itoa(os.Getpid())}, w.u.acpFlags(engine)...)
	cmd := w.u.command(ctx, w.osUser, w.person, "exec", append(append(flags, "--", engine), args...)...)
	refusal := &headBuffer{n: 4 * 1024} // the launcher's, before the program writes anything
	own := &launcherLines{out: stderr}
	cmd.Stderr = io.MultiWriter(own, refusal) // through a pipe Wait drains, within WaitDelay
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	w.mu.Lock()
	pushRepos, added := w.pushRepos, w.added
	w.mu.Unlock()
	h := ExecHeader{Token: w.token, ReadToken: w.readToken, CloneURL: w.cloneURL, PushRepos: pushRepos, Author: w.author, Node: w.node, ReadOnly: w.readOnly, Tools: opts.Tools, Attempt: w.attempt, Added: added, NoRepoContext: w.pull}
	if w.modelServer != nil {
		h.ModelServer, h.Model = w.modelServer, w.model
	}
	if engine == agent.EngineClaude { // the Claude adapter's own sandbox side: Codex reads no repo's own config in a folder its account hasn't trusted
		h.Claude = &ClaudeExec{MCPAllowed: w.mcpAllowed}
	}
	header, _ := json.Marshal(h)
	if _, err := stdin.Write(append(header, '\n')); err != nil {
		_ = cmd.Cancel()
		_ = cmd.Wait()
		if said := own.end(); said != "" { // it refused before it read the header
			return nil, fmt.Errorf("%w: %w", &runner.LauncherSaid{Line: said}, err)
		}
		return nil, err
	}
	stop := func() error {
		err := cmd.Cancel()
		if errors.Is(err, os.ErrProcessDone) {
			return nil
		}
		return err
	}
	wait := func() error {
		err := cmd.Wait()
		err = w.u.startRefused(engine, refusal.String(), err)
		if said := own.end(); err != nil && said != "" {
			err = fmt.Errorf("%w: %w", &runner.LauncherSaid{Line: said}, err)
		}
		return err
	}
	p := runner.NewProcess(stdin, stdout, wait, stop)
	p.PID = cmd.Process.Pid
	return p, nil
}

// Engines are the engines the admin's config names.
func (u *UnixUser) Engines() []string { return slices.Sorted(maps.Keys(u.cfg.Engines)) }

// RunEngine runs an engine's program as a person's OS user outside any workspace, for a short check, and answers what
// it wrote to its standard output, at most 64 KiB of it, also when it exits with an error, which it answers too, as
// runner.ErrProgramMissing when the program can't start, and with a runner.ProgramSaid when it said why.
func (u *UnixUser) RunEngine(ctx context.Context, person int64, engine string, stderr bool, args ...string) ([]byte, error) {
	osUser, err := u.osUser(person)
	if err != nil {
		return nil, err
	}
	flags := append([]string{"--runner-pid", strconv.Itoa(os.Getpid())}, u.acpFlags(engine)...)
	if stderr {
		flags = append(flags, "--stderr")
	}
	cmd := u.command(ctx, osUser, person, "engine", append(append(flags, "--", engine), args...)...)
	out, errOut := &headBuffer{n: engineOutput}, &headBuffer{n: 4 * 1024}
	cmd.Stdout, cmd.Stderr = out, errOut
	if err := cmd.Run(); err != nil {
		launcher, said := launcherSaid(errOut.String())
		if strings.Contains(launcher, errProgramMissing.Error()) {
			err = fmt.Errorf("%w: %w", runner.ErrProgramMissing, err)
		} else if strings.Contains(launcher, runner.ErrUnsupportedCPU.Error()) {
			err = fmt.Errorf("%w: %w", runner.ErrUnsupportedCPU, err)
		} else {
			err = u.acpRefused(engine, launcher, err)
		}
		if said != "" {
			err = fmt.Errorf("%w: %w", &runner.ProgramSaid{Line: said}, err)
		}
		return out.Bytes(), fmt.Errorf("sandbox engine: %w: %s", err, strings.TrimSpace(launcher))
	}
	return out.Bytes(), nil
}

// launcherSaid splits the launcher's standard error into its own lines and the line it passed on from the program,
// which stays out of errors and logs.
func launcherSaid(stderr string) (launcher, said string) {
	var own strings.Builder
	for l := range strings.Lines(stderr) {
		if line, ok := strings.CutPrefix(l, programSaid); ok {
			said = strings.TrimRight(line, "\n")
		} else {
			own.WriteString(l)
		}
	}
	return own.String(), said
}

// startRefused wraps how exec ended in why the launcher refused to start the program, when it said so in its head.
func (u *UnixUser) startRefused(engine, head string, err error) error {
	for _, refused := range []error{runner.ErrLoginRequired, runner.ErrNeedsSetup, runner.ErrUnsupportedCPU} {
		if err != nil && strings.Contains(head, refused.Error()) {
			return fmt.Errorf("%w: %w", refused, err)
		}
	}
	return u.acpRefused(engine, head, err)
}

// launcherLines passes exec's standard error on to out, taking out the launcher's own lines for the runner until the
// program starts, after which it passes everything on as it comes.
type launcherLines struct {
	out     io.Writer
	mu      sync.Mutex
	line    []byte // the launcher's line so far
	started bool
	refused string
}

func (l *launcherLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.started {
		_, _ = l.out.Write(p)
		return len(p), nil
	}
	for i, b := range p {
		if b != '\n' {
			if l.line = append(l.line, b); len(l.line) > 4*1024 { // no line of the launcher's: pass it all on as it comes
				l.started = true
				_, _ = l.out.Write(l.line)
				_, _ = l.out.Write(p[i+1:])
				l.line = nil
				return len(p), nil
			}
			continue
		}
		line := string(l.line)
		l.line = l.line[:0]
		if line == programStarts {
			l.started = true
			_, _ = l.out.Write(p[i+1:])
			return len(p), nil
		}
		if said, ok := strings.CutPrefix(line, launcherRefused); ok {
			l.refused = said
		} else {
			_, _ = l.out.Write([]byte(line + "\n"))
		}
	}
	return len(p), nil
}

// end passes on what is left once exec ended, and answers why the launcher refused, "" when it didn't.
func (l *launcherLines) end() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.line) > 0 && !l.started {
		_, _ = l.out.Write(l.line)
		l.line = nil
	}
	return l.refused
}

// StartReview starts one of the sandbox's engines as a person's OS user for a background memory review, in an empty
// folder of its own with no git credential, as Workspace.Start starts one in a workspace.
func (u *UnixUser) StartReview(ctx context.Context, person int64, stderr io.Writer, engine string, args ...string) (*runner.Process, error) {
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	return u.startReview(ctx, person, stderr, hex.EncodeToString(id), engine, args)
}

// probeID names the folder every probe of a person's runs in, under reviews/ as a review's. Probes run one at a time.
var probeID = strings.Repeat("0", 32)

// StartProbe starts one of the sandbox's engines as a person's OS user as StartReview does, in the same empty folder
// every time.
func (u *UnixUser) StartProbe(ctx context.Context, person int64, stderr io.Writer, engine string, args ...string) (*runner.Process, error) {
	return u.startReview(ctx, person, stderr, probeID, engine, args)
}

func (u *UnixUser) startReview(ctx context.Context, person int64, stderr io.Writer, id, engine string, args []string) (*runner.Process, error) {
	return u.startReviewWith(ctx, person, stderr, id, engine, u.acpFlags(engine), true, args)
}

// startReviewWith is startReview with the launcher's flags for an agent from the ACP list, and whether a refusal for
// its changed files blocks it.
func (u *UnixUser) startReviewWith(ctx context.Context, person int64, stderr io.Writer, id, engine string, acp []string, blocks bool, args []string) (*runner.Process, error) {
	osUser, err := u.osUser(person)
	if err != nil {
		return nil, err
	}
	l, err := u.cfg.sandboxOf(osUser)
	if err != nil {
		return nil, err
	}
	flags := append([]string{"--exec", id, "--runner-pid", strconv.Itoa(os.Getpid())}, acp...)
	cmd := u.command(ctx, osUser, person, "review", append(append(flags, "--", engine), args...)...)
	refusal := &headBuffer{n: 4 * 1024}
	cmd.Stderr = io.MultiWriter(stderr, refusal)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	stop := func() error {
		err := cmd.Cancel()
		if errors.Is(err, os.ErrProcessDone) {
			return nil
		}
		return err
	}
	wait := cmd.Wait
	if blocks {
		wait = func() error { return u.acpRefused(engine, refusal.String(), cmd.Wait()) }
	}
	p := runner.NewProcess(stdin, stdout, wait, stop)
	p.Dir = l.reviewDir(id)
	return p, nil
}

// StartMCP starts a program MCP server as a person's OS user, in an empty folder of its own, with start's environment,
// which goes to the launcher on its standard input, never in its arguments.
func (u *UnixUser) StartMCP(ctx context.Context, person int64, stderr io.Writer, start *runner.MCPStart) (*runner.Process, error) {
	osUser, err := u.osUser(person)
	if err != nil {
		return nil, err
	}
	header, err := json.Marshal(start)
	if err != nil {
		return nil, err
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	cmd := u.command(ctx, osUser, person, "mcp", "--exec", hex.EncodeToString(id), "--runner-pid", strconv.Itoa(os.Getpid()))
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	stop := func() error {
		err := cmd.Cancel()
		if errors.Is(err, os.ErrProcessDone) {
			return nil
		}
		return err
	}
	if _, err := stdin.Write(append(header, '\n')); err != nil {
		_ = stop()
		_ = cmd.Wait()
		return nil, err
	}
	return runner.NewProcess(stdin, stdout, cmd.Wait, stop), nil
}

// historical is the launcher run as the OS user and UID a record names, for the operations that may act for an
// account the config no longer maps.
func (u *UnixUser) historical(ctx context.Context, osUser string, uid int, op string, args ...string) *exec.Cmd {
	cmd := u.launcher(ctx, osUser, append([]string{op, "--config", u.configPath, "--os-user", osUser, "--uid", strconv.Itoa(uid)}, args...)...)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	boundWait(cmd)
	return cmd
}

// ExportResult is what Export found: a manifest whose bundle it wrote, nothing to save, more than a save holds, or a
// folder that failed validation and was quarantined.
type ExportResult struct {
	Manifest    *agent.SaveManifest
	Empty       bool
	TooMany     string
	Failed      string // what keeps a cleared export from being saved, such as a file git can't hold
	Quarantined bool
	evacuate    bool
}

// exportLock serializes exports of one OS user's mirror of a repo, whose temporary refs each export clears.
type exportLock scope

// Export writes the bundle of a workspace's work, or of a mirror's (Kind mirror), to w, only at the generation the
// entry names, with the record's tasks in its manifest. It holds no record lock while it runs, since what keeps the
// folder still is the record's state, but one export of a mirror runs at a time. When w fails, the launcher is
// stopped, and w's error answered.
func (u *UnixUser) Export(ctx context.Context, e runner.InventoryEntry, message string, w io.Writer) (*ExportResult, error) {
	if u.records == nil || e.Quarantine != "" {
		return nil, errors.New("only a workspace or a mirror is exported")
	}
	tasks, err := u.recordedTasks(e)
	if err != nil {
		return nil, err
	}
	if len(tasks) > agent.MaxSaveTasks {
		return &ExportResult{TooMany: fmt.Sprintf("%d tasks, more than the %d a save names", len(tasks), agent.MaxSaveTasks)}, nil
	}
	defer u.lockOf(exportLock{OSUser: e.OSUser, Repo: e.Repo})()
	return u.exportLocked(ctx, e, message, tasks, "", w)
}

// exportLocked is Export with the mirror's export lock held, the tasks the manifest names, and the save's reason, whose
// bounds the export keeps to.
func (u *UnixUser) exportLocked(ctx context.Context, e runner.InventoryEntry, message string, tasks []int64, reason agent.SaveReason, w io.Writer) (*ExportResult, error) {
	var kids []*AddedRecord
	if e.Quarantine == "" && e.Kind != agent.WorkspaceMirror {
		var err error
		if kids, err = u.records.childrenOf(entryKey(e)); err != nil {
			return nil, err
		}
	}
	b, err := json.Marshal(ExportRequest{Repo: e.Repo, Kind: e.Kind, Task: e.Task, Gen: e.Gen, Quarantine: e.Quarantine, Cleared: reason == agent.SaveCleared, Message: message, Tasks: tasks, Children: len(kids) > 0})
	if err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	cmd := u.historical(ctx, e.OSUser, actingUID(e.OSUser, e.OSUID), "export")
	var errOut bytes.Buffer
	cmd.Stdin, cmd.Stderr = bytes.NewReader(b), &errOut
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	var writeErr error
	dst := writerFunc(func(p []byte) (int, error) {
		n, err := w.Write(p)
		if err != nil {
			writeErr = err
			stop() // nothing more is wanted: the launcher and its git stop
		}
		return n, err
	})
	res, readErr := func() (*ExportResult, error) {
		br := bufio.NewReaderSize(stdout, agent.MaxClearedManifestBytes+64*1024)
		frame, err := readExportFrame(br)
		if err != nil {
			return nil, err
		}
		res := &ExportResult{Empty: frame.Empty, TooMany: frame.TooMany, Failed: frame.Failed, Quarantined: frame.Quarantined != nil, evacuate: frame.Evacuate}
		if m := frame.Manifest; m != nil {
			if !slices.Equal(m.Tasks, tasks) {
				return nil, errors.New("the export's manifest doesn't name the record's tasks")
			}
			res.Manifest = m
			if _, err := io.Copy(dst, br); err != nil {
				return nil, err
			}
		}
		if d := frame.Quarantined; d != nil {
			if err := u.recordQuarantine(ctx, e, d); err != nil {
				return nil, err
			}
		}
		return res, nil
	}()
	if readErr != nil && writeErr == nil {
		_, _ = io.Copy(io.Discard, stdout) // the launcher's own error, if it failed first, says more
	}
	waitErr := cmd.Wait()
	switch {
	case writeErr != nil:
		return nil, writeErr
	case waitErr != nil:
		return nil, fmt.Errorf("sandbox export: %w: %s", waitErr, strings.TrimSpace(errOut.String()))
	case readErr == nil && res.evacuate && len(kids) > 0:
		// the folder failed validation: its children go first, their work kept, and then it is quarantined as any
		if err := u.evacuateUnit(ctx, entryKey(e)); err != nil {
			return nil, err
		}
		return u.exportLocked(ctx, e, message, tasks, reason, w)
	case readErr == nil && res.evacuate:
		return nil, errors.New("the export asked for added repos' folders to go, and none are recorded")
	}
	return res, readErr
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// recordedTasks are the tasks the entry's record names, which must be at the entry's generation.
func (u *UnixUser) recordedTasks(e runner.InventoryEntry) ([]int64, error) {
	key := Key{Person: e.Person, OSUser: e.OSUser, UID: e.OSUID, Repo: e.Repo, Kind: e.Kind, Task: e.Task}
	defer u.lockScope(key)()
	if e.Quarantine != "" {
		_, d, err := u.records.loadDamaged(e.Quarantine)
		if err != nil || d.Key != key || d.Gen != e.Gen {
			return nil, cmp.Or(err, errors.New("the quarantined folder's record changed since it was reported"))
		}
		return frozenOr(d.ownSave(), d.Tasks), nil
	}
	if e.Kind == agent.WorkspaceMirror {
		m, has, err := u.records.loadMirror(key.Mirror())
		if err != nil || !has || m.Gen != e.Gen {
			return nil, cmp.Or(err, errors.New("the mirror's record changed since it was reported"))
		}
		return frozenOr(m.Save, m.Tasks), nil
	}
	rec, has, err := u.records.load(key)
	if err != nil || !has || rec.Gen != e.Gen {
		return nil, cmp.Or(err, errors.New("the workspace's record changed since it was reported"))
	}
	return frozenOr(rec.Save, rec.Tasks), nil
}

// frozenOr is a bound save's frozen tasks, or else the record's.
func frozenOr(save *SaveBinding, tasks []int64) []int64 {
	if save != nil && save.TasksFrozen {
		return slices.Clone(save.Tasks)
	}
	return slices.Clone(tasks)
}

// recordQuarantine records a folder export quarantined, which keeps its work there, in place of its record.
func (u *UnixUser) recordQuarantine(ctx context.Context, e runner.InventoryEntry, d *Damaged) error {
	key := Key{Person: e.Person, OSUser: e.OSUser, UID: e.OSUID, Repo: e.Repo, Kind: e.Kind, Task: e.Task}
	defer u.lockScope(key)()
	d.Key = key
	rec, has, err := u.records.load(key)
	if err != nil {
		return err
	}
	if has {
		d.Save, d.Removal = rec.Save, rec.Removal // the save stays known, blocked with the quarantine, and the server's word with it
		d.Tasks = frozenOr(rec.Save, rec.Tasks)
		if clearing(rec.Clear) {
			// the clear goes on with the quarantined folder, saved as itself: the save it carried never removes it
			d.Clear = rec.Clear
			if d.Removal != nil && d.Removal.Reason == agent.RemovalSaved {
				d.Removal = nil
			}
		}
	}
	if err := u.records.saveDamaged(d); err != nil {
		return err
	}
	return u.removeRecord(ctx, key)
}

// Remove deletes exactly what the entry names, at its generation: a workspace, a mirror or a quarantined folder,
// through the launcher as the OS user the record names, and then its record. The server decides when; this only
// carries it out.
func (u *UnixUser) Remove(ctx context.Context, e runner.InventoryEntry) error {
	if u.records == nil {
		return nil
	}
	key := entryKey(e)
	unlock, _, err := u.lockUnit(key)
	if err != nil {
		return err
	}
	defer unlock()
	return u.removeLocked(ctx, e, key)
}

// removeLocked is Remove's work, with the scope's lock held.
func (u *UnixUser) removeLocked(ctx context.Context, e runner.InventoryEntry, key Key) error {
	req := RemoveRequest{Repo: e.Repo, Kind: e.Kind, Task: e.Task, Quarantine: e.Quarantine}
	forget := func() error { return u.removeRecord(ctx, key) }
	switch {
	case e.Quarantine != "":
		path, d, err := u.records.loadDamaged(e.Quarantine)
		if err != nil {
			return err
		}
		if d.Key != key || d.Gen != e.Gen || filepath.Base(d.Path) != e.Quarantine {
			return errors.New("the quarantine's record names another folder than the entry")
		}
		forget = func() error {
			if err := u.records.removeDamagedAt(path, d, ""); err != nil {
				return err
			}
			return syncDir(u.records.dir)
		}
	case e.Kind == agent.WorkspaceMirror:
		m, has, err := u.records.loadMirror(key.Mirror())
		if err != nil || !has || m.Gen != e.Gen {
			return cmp.Or(err, errors.New("the mirror's record changed since it was reported"))
		}
		forget = func() error { return u.records.removeMirror(key.Mirror(), "") }
	default:
		rec, has, err := u.records.load(key)
		if err != nil || !has || rec.Gen != e.Gen {
			return cmp.Or(err, errors.New("the workspace's record changed since it was reported"))
		}
		switch open, killed, err := u.drainTerminal(ctx, rec); {
		case err != nil:
			return err
		case killed:
			rec.State = StateRecoveryRequired
			return cmp.Or(u.records.save(rec), runner.ErrSaveBlocked)
		case open:
			return errSaveNotReady // its terminal window ends first
		}
		switch open, killed, err := u.endApp(ctx, rec, agent.AppStopFolderRemoved, false); {
		case err != nil:
			return err
		case killed:
			return runner.ErrSaveBlocked // endApp held the record for the host's admin
		case open:
			return errSaveNotReady // its app ends first
		}
		kids, err := u.records.childrenOf(key)
		if err != nil {
			return err
		}
		if err := u.evacuateAll(ctx, rec, kids, nil); err != nil {
			return err
		}
	}
	b, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if _, err := run(u.historical(ctx, e.OSUser, actingUID(e.OSUser, e.OSUID), "remove"), b); err != nil {
		return err
	}
	return forget()
}

// survey compares each sandbox on disk with the host's records, at startup, through the launcher's inventory as each
// OS user: the config's and those records name; a sandbox root that's gone, in a folder that's there (a volume not
// mounted yet keeps its records), counts as empty. A mirror no record names is recorded as
// unattributed, never given to anyone; tasks its saved refs name join its history; and a record of a quarantined
// folder, or of a mirror nothing else references, is forgotten only when its folder is confirmed gone. An account the
// host can't act as is left as it is, except at a retiring host's last survey: final, a sandbox still there that it
// can't look into fails it.
func (u *UnixUser) survey(ctx context.Context, final bool) error {
	c, err := LoadAdminConfig(u.configPath)
	if err != nil {
		return err
	}
	osUsers := map[string]bool{}
	recorded := map[string]bool{}
	for _, osUser := range c.Users {
		osUsers[osUser] = true
	}
	recs, err := u.records.list()
	if err != nil {
		return err
	}
	for _, r := range recs {
		osUsers[r.OSUser], recorded[r.OSUser] = true, true
	}
	mirrors, err := u.records.listMirrors()
	if err != nil {
		return err
	}
	for _, m := range mirrors {
		osUsers[m.OSUser], recorded[m.OSUser] = true, true
	}
	damaged, err := u.records.listDamaged()
	if err != nil {
		return err
	}
	for _, d := range damaged {
		osUsers[d.OSUser], recorded[d.OSUser] = true, true
	}
	if j := u.currentJournal(); j != nil {
		remembered, err := j.accounts()
		if err != nil {
			return err
		}
		for _, osUser := range remembered {
			osUsers[osUser] = true
		}
	}
	var errs []error
	for _, osUser := range slices.Sorted(maps.Keys(osUsers)) {
		l, err := c.sandboxOf(osUser)
		if err != nil {
			if final {
				errs = append(errs, err)
			}
			continue // an account gone, whose records say so on their own
		}
		root := l.root
		_, statErr := os.Lstat(root)
		gone := errors.Is(statErr, os.ErrNotExist)
		if gone {
			parent, parentErr := os.Stat(filepath.Dir(root)) // through a link, which may point at a volume not mounted
			gone = parentErr == nil && parent.IsDir() && recorded[osUser]
		}
		if statErr != nil && !gone {
			if final && !errors.Is(statErr, os.ErrNotExist) {
				errs = append(errs, statErr)
			}
			continue
		}
		account, err := lookupUser(osUser)
		var uid int
		if err == nil {
			uid, err = strconv.Atoi(account.Uid)
		}
		if err != nil {
			if final && statErr == nil {
				errs = append(errs, fmt.Errorf("the sandbox %s is still there, but its account %s can't be looked up, so what it holds can't be checked: remove it by hand once nothing in it is needed: %w", root, osUser, err))
			}
			continue
		}
		var inv InventoryResponse // a root that's gone holds nothing, so records of what was in it go
		if statErr == nil {
			out, err := run(u.historical(ctx, osUser, uid, "inventory"), nil)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if err := json.Unmarshal(out, &inv); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		errs = append(errs, u.applyInventory(osUser, uid, &inv))
	}
	return errors.Join(errs...)
}

// applyInventory brings the records of one OS user's sandbox in line with what its inventory found there.
func (u *UnixUser) applyInventory(osUser string, uid int, inv *InventoryResponse) error {
	quarantines := map[string]bool{}
	for _, q := range inv.Quarantines {
		quarantines[q] = true
	}
	present := map[int64]*MirrorInventory{}
	for i := range inv.Mirrors {
		present[inv.Mirrors[i].Repo] = &inv.Mirrors[i]
	}
	recs, err := u.records.list()
	if err != nil {
		return err
	}
	damaged, err := u.records.listDamaged()
	if err != nil {
		return err
	}
	mirrors, err := u.records.listMirrors()
	if err != nil {
		return err
	}
	repos := map[int64]bool{}
	for repo := range present {
		repos[repo] = true
	}
	for _, m := range mirrors {
		if m.OSUser == osUser {
			repos[m.Repo] = true
		}
	}
	remaining := make([]*Damaged, 0, len(damaged))
	for _, d := range damaged {
		if d.OSUser != osUser || quarantines[filepath.Base(d.Path)] {
			remaining = append(remaining, d)
			continue
		}
		unlock := u.lockOf(scope{OSUser: osUser, Repo: d.Repo})
		err := u.records.removeDamagedAt(filepath.Join(u.records.dir, "damaged-"+filepath.Base(d.Path)+".json"), d, "")
		unlock()
		if err != nil {
			return err
		}
	}
	damaged = remaining // a forgotten quarantine references no mirror any more
	for repo := range repos {
		unlock := u.lockOf(scope{OSUser: osUser, Repo: repo})
		err := u.applyMirror(osUser, uid, repo, present[repo], recs, damaged, mirrors)
		unlock()
		if err != nil {
			return err
		}
	}
	return syncDir(u.records.dir)
}

// applyMirror brings the records of one mirror in line with its inventory, nil when it isn't on disk. Call it with
// the scope locked.
func (u *UnixUser) applyMirror(osUser string, uid int, repo int64, found *MirrorInventory, recs []*Record, damaged []*Damaged, mirrors []*MirrorRecord) error {
	var own []*MirrorRecord
	for _, m := range mirrors {
		if m.OSUser == osUser && m.Repo == repo && m.State != StateRefused {
			own = append(own, m)
		}
	}
	if found == nil {
		referenced := slices.ContainsFunc(recs, func(r *Record) bool { return r.OSUser == osUser && r.Repo == repo }) ||
			slices.ContainsFunc(damaged, func(d *Damaged) bool { return d.OSUser == osUser && d.Repo == repo })
		if !referenced {
			child, err := u.records.addedInScope(osUser, repo)
			if err != nil {
				return err
			}
			referenced = child
		}
		if referenced {
			return nil
		}
		for _, m := range own {
			if m.State != StateCreating && m.Save == nil { // an unused claim goes its own way; a bound save is kept
				if err := u.records.removeMirror(m.MirrorKey, ""); err != nil {
					return err
				}
			}
		}
		return nil
	}
	// the folder on disk is the account's under its current UID: a record under an older UID stays, as history, but
	// doesn't make the mirror recorded
	current := slices.DeleteFunc(slices.Clone(own), func(m *MirrorRecord) bool { return m.Person != UnattributedPerson && m.UID != uid })
	if len(current) == 0 && found.Fetched {
		return nil // only the server's data, nothing of anyone's: whoever prepares next uses it
	}
	if len(current) == 0 {
		gen, err := u.records.nextGen()
		if err != nil {
			return err
		}
		return u.records.saveMirror(&MirrorRecord{
			MirrorKey: MirrorKey{Person: UnattributedPerson, OSUser: osUser, UID: UnattributedUID, Repo: repo}, Gen: gen, State: StateReady, Tasks: found.Tasks,
			Blocker: newBlocker(agent.BlockerUnattributed, fmt.Sprintf("found in %s's sandbox with no record of whose it is", osUser)),
		})
	}
	for _, m := range current {
		changed := false
		for _, t := range found.Tasks {
			if merged := addTask(m.Tasks, t); len(merged) != len(m.Tasks) {
				m.Tasks, changed = merged, true
			}
		}
		if b := overLimit(m.Tasks); b != nil && m.Blocker == nil && !clearing(m.Clear) {
			m.Blocker, changed = b, true
		}
		if changed {
			if err := u.records.saveMirror(m); err != nil {
				return err
			}
		}
	}
	return nil
}

// operationTaken reports whether a record other than the subject's own, a quarantined one included, keeps the
// operation, also one bound before a restart: two folders sharing an operation would share its spool directory.
func (u *UnixUser) operationTaken(op string, subject agent.WorkspaceReport, quarantine string) (bool, error) {
	recs, err := u.records.list()
	if err != nil {
		return false, err
	}
	mirrors, err := u.records.listMirrors()
	if err != nil {
		return false, err
	}
	damaged, err := u.records.listDamaged()
	if err != nil {
		return false, err
	}
	var held []runner.InventoryEntry
	for _, r := range recs {
		if r.Save != nil {
			held = append(held, recordEntry(r))
		}
	}
	for _, m := range mirrors {
		if m.Save != nil {
			held = append(held, mirrorEntry(m))
		}
	}
	for _, d := range damaged {
		if d.Save != nil {
			held = append(held, damagedEntry(d))
		}
	}
	own := runner.InventoryEntry{WorkspaceReport: subject, Quarantine: quarantine}.Identity()
	return slices.ContainsFunc(held, func(e runner.InventoryEntry) bool { return e.Operation == op && e.Identity() != own }), nil
}

// BindSave records the server's save instruction on the record of the workspace, mirror or quarantined folder it
// names, at its generation, under the scope's lock, before anything else happens to that folder: from then on prepare,
// the executions and a finished task's cleanup leave it alone, and a restart resumes the save. The same instruction
// again changes nothing; another operation for a bound generation is refused, as is a generation the host doesn't
// have. A quarantined folder takes only a cleared save, while its clear runs, in place of the save it carried.
func (u *UnixUser) BindSave(ctx context.Context, inst runner.SaveInstruction) error {
	r := inst.Subject
	if u.records == nil {
		return errors.New("the sandbox keeps no workspace records")
	}
	cleared := inst.Reason == agent.SaveCleared
	if !inst.Reason.Valid() || !agent.ValidOperation(inst.Operation) || !agent.ValidSaveSubject(r) && !(cleared && agent.ValidClearedSubject(r)) ||
		inst.Quarantine != "" && !cleared {
		return fmt.Errorf("an invalid save instruction for %+v", r)
	}
	key := Key{Person: r.Person, OSUser: r.OSUser, UID: r.OSUID, Repo: r.Repo, Kind: r.Kind, Task: r.Task}
	defer u.lockScope(key)()
	if err := ctx.Err(); err != nil {
		return err // waited for the lock past the instruction's end
	}
	if taken, err := u.operationTaken(inst.Operation, r, inst.Quarantine); err != nil || taken {
		return cmp.Or(err, fmt.Errorf("the operation %s is another folder's", inst.Operation))
	}
	bind := func(save **SaveBinding, gen int64, cs *ClearState, write func() error) error {
		switch {
		case cs != nil && slices.Contains(cs.Dropped, inst.Operation):
			return fmt.Errorf("the operation %s is a save a clear replaced", inst.Operation)
		case gen != r.Gen:
			return fmt.Errorf("no record of generation %d of %+v", r.Gen, key)
		case *save != nil && (*save).Operation == inst.Operation && (*save).Reason == inst.Reason:
			return nil
		case *save != nil:
			return fmt.Errorf("generation %d of %+v is already being saved under another operation or reason", r.Gen, key)
		}
		*save = &SaveBinding{Operation: inst.Operation, Reason: inst.Reason, Phase: SavePhaseDraining, Quarantine: inst.Quarantine}
		return write()
	}
	switch {
	case inst.Quarantine != "":
		_, d, err := u.records.loadDamaged(inst.Quarantine)
		if err != nil || d.Key != key {
			return cmp.Or(err, fmt.Errorf("no record of the quarantined folder %s of %+v", inst.Quarantine, key))
		}
		if !clearing(d.Clear) {
			return fmt.Errorf("the quarantined folder %s isn't being cleared", inst.Quarantine)
		}
		var carried *SaveBinding
		if d.Save != nil && d.ownSave() == nil && d.Gen == r.Gen {
			// the save it carried from the workspace it was is replaced for good: only its own removes the folder
			carried, d.Save = d.Save, nil
			d.Clear.Dropped = append(d.Clear.Dropped, carried.Operation)
		}
		if err := bind(&d.Save, d.Gen, d.Clear, func() error { return u.records.saveDamaged(d) }); err != nil {
			return err
		}
		return u.dropSave(carried)
	case r.Kind == agent.WorkspaceMirror:
		m, has, err := u.records.loadMirror(key.Mirror())
		if err != nil || !has || m.State == StateRefused {
			return cmp.Or(err, fmt.Errorf("no record of the mirror %+v", key.Mirror()))
		}
		return bind(&m.Save, m.Gen, m.Clear, func() error { return u.records.saveMirror(m) })
	}
	rec, has, err := u.records.load(key)
	if err != nil || !has {
		return cmp.Or(err, fmt.Errorf("no record of %+v", key))
	}
	return bind(&rec.Save, rec.Gen, rec.Clear, func() error { return u.records.save(rec) })
}

// pushReposOf is the repos besides its own the lease's token pushes to: the linked pipeline repos and the task's added
// repos.
func pushReposOf(lease *agent.Lease) []string {
	repo := lease.Repo
	out := slices.Clone(repo.CILinks)
	for _, r := range lease.Repos {
		if name := r.Owner + "/" + r.Name; !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}
