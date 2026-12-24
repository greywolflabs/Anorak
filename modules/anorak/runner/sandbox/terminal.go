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
	"os"
	"os/exec"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
)

// A person's terminals are a tmux server of their own on the
// host, run in the foreground by a launcher that lasts no longer than the runner, with a session per repo, r<repo>,
// holding a window per workspace: "project" in the project folder, t<task> in a task's build folder. Each window's
// shell runs under a launcher of its own, which reaps whatever the shell started, detached processes too, before the
// window goes. Names and folders come from the host's records, never from a request.

var (
	errNoTmux = errors.New("the host's admin hasn't set tmux in the sandbox config, so it has no terminals")
	// terminalReady bounds a terminal server's start.
	terminalReady = 10 * time.Second
)

// TerminalWindow is a folder's terminal window, kept on its record before the window is made and cleared once the
// window's launcher confirmed every process it started gone.
type TerminalWindow struct {
	Exec string `json:"exec"`
}

// TerminalEnsureResponse is the window terminal-ensure found or made, or that the recorded one is gone for good, so
// another execution makes the next.
type TerminalEnsureResponse struct {
	Window string `json:"window,omitempty"` // tmux's window ID
	Gone   bool   `json:"gone,omitempty"`
}

// TerminalCloseResponse is where a window terminal-close asked to end stands: closed, which the record may forget, its
// launcher killed before it confirmed its processes gone, which the host's admin checks, or neither, still closing.
type TerminalCloseResponse struct {
	Closed bool `json:"closed,omitempty"`
	Killed bool `json:"killed,omitempty"`
}

// terminalWindowName is the window of a workspace: the project folder's, or a task's build folder's.
func terminalWindowName(k Key) (string, error) {
	switch {
	case k.Kind == agent.WorkspaceProjectFolder:
		return "project", nil
	case k.Kind == agent.WorkspaceBuild && k.Task > 0:
		return "t" + strconv.FormatInt(k.Task, 10), nil
	}
	return "", fmt.Errorf("a %s folder has no terminal", k.Kind)
}

// terminals is the runner's side of the people's terminal servers.
type terminals struct {
	mu      sync.Mutex
	ctx     context.Context // the servers' lifetime; nil while terminals are stopped
	cancel  context.CancelFunc
	servers map[string]chan struct{} // by OS user, closed once the server's launcher ended
	wg      sync.WaitGroup
	// attachMu guards attached apart from mu, which a server's start holds for seconds, so an attachment that
	// registers under a scope's lock never waits on it
	attachMu sync.Mutex
	attached map[Key]map[*TerminalAttachment]struct{} // by the record's key, while each one's launcher runs
}

// TerminalsAvailable reports whether the admin's config names a tmux, which terminals need.
func (u *UnixUser) TerminalsAvailable() bool { return u.records != nil && u.cfg.Tmux != "" }

// StartTerminals lets terminal servers start, lazily, each lasting until ctx ends or StopTerminals.
func (u *UnixUser) StartTerminals(ctx context.Context) {
	u.terms.mu.Lock()
	defer u.terms.mu.Unlock()
	if u.terms.ctx == nil {
		u.terms.ctx, u.terms.cancel = context.WithCancel(ctx)
	}
}

// StopTerminals ends every terminal server, with every shell in it, and waits until each launcher confirmed its
// processes gone.
func (u *UnixUser) StopTerminals() {
	u.terms.mu.Lock()
	cancel := u.terms.cancel
	u.terms.ctx, u.terms.cancel = nil, nil
	u.terms.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	u.terms.wg.Wait()
}

// terminalServer starts the person's tmux server unless it runs, and returns once it takes connections.
func (u *UnixUser) terminalServer(k Key) error {
	u.terms.mu.Lock()
	defer u.terms.mu.Unlock()
	if u.terms.ctx == nil || u.terms.ctx.Err() != nil {
		return errors.New("the host's terminals are stopped")
	}
	if done := u.terms.servers[k.OSUser]; done != nil {
		select {
		case <-done:
		default:
			return nil
		}
	}
	cmd := u.command(u.terms.ctx, k.OSUser, k.Person, "terminal-server", "--runner-pid", strconv.Itoa(os.Getpid()))
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var pr *proofs // the windows' apps' connections it proves, when the host runs apps
	if u.PreviewsAvailable() {
		in, toServer, err := os.Pipe()
		if err != nil {
			return err
		}
		defer in.Close()
		cmd.Stdin, pr = in, newProofs(toServer)
	}
	if err := cmd.Start(); err != nil {
		if pr != nil {
			pr.close()
		}
		return err
	}
	done, ready := make(chan struct{}), make(chan error, 1)
	if u.terms.servers == nil {
		u.terms.servers = map[string]chan struct{}{}
	}
	u.terms.servers[k.OSUser] = done
	go func() {
		lines := bufio.NewScanner(stdout)
		lines.Buffer(make([]byte, 0, 4096), 1024*1024)
		var err error
		switch {
		case !lines.Scan():
			err = cmp.Or(lines.Err(), io.ErrUnexpectedEOF)
		case lines.Text() != "ready":
			err = fmt.Errorf("the terminal server answered %.64q", lines.Text())
		}
		ready <- err
		u.followTerminalPorts(k.OSUser, k.UID, done, lines, pr)
		_, _ = io.Copy(io.Discard, stdout) // after a line too long, the rest, which the server must still write
	}()
	u.terms.wg.Go(func() {
		_ = cmd.Wait()
		if pr != nil {
			pr.close()
		}
		close(done)
	})
	select {
	case err = <-ready:
	case <-done:
		err = errors.New("it ended")
	case <-time.After(terminalReady):
		err = errors.New("it didn't take connections in time")
	}
	if err != nil {
		_ = cmd.Cancel()
		<-done
		return fmt.Errorf("the terminal server: %w: %s", err, strings.TrimSpace(errOut.String()))
	}
	return nil
}

// lockScopeCtx is lockScope giving up when ctx ends.
func (u *UnixUser) lockScopeCtx(ctx context.Context, k Key) (func(), error) {
	unlockScope, err := u.lockOfCtx(ctx, scope{OSUser: k.OSUser, Repo: k.Repo})
	if err != nil {
		return nil, err
	}
	unlock, err := u.lockOfCtx(ctx, k)
	if err != nil {
		unlockScope()
		return nil, err
	}
	return func() { unlock(); unlockScope() }, nil
}

// tryLockScope is lockScopeCtx without waiting: false when another operation holds either lock.
func (u *UnixUser) tryLockScope(k Key) (func(), bool) {
	unlockScope, ok := u.tryLockOf(scope{OSUser: k.OSUser, Repo: k.Repo})
	if !ok {
		return nil, false
	}
	unlock, ok := u.tryLockOf(k)
	if !ok {
		unlockScope()
		return nil, false
	}
	return func() { unlock(); unlockScope() }, true
}

func newExecID() (string, error) {
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return "", err
	}
	return hex.EncodeToString(id), nil
}

// EnsureTerminalWindow makes the workspace's terminal window unless it runs, starting the person's terminal server
// first, and answers tmux's ID of the window. The same window again keeps its shell. The workspace must be ready and
// held by no save or removal; its record keeps the window's execution before the window is made.
func (u *UnixUser) EnsureTerminalWindow(ctx context.Context, k Key) (string, error) {
	if u.records == nil {
		return "", errors.New("the sandbox keeps no workspace records")
	}
	if u.cfg.Tmux == "" {
		return "", errNoTmux
	}
	window, err := terminalWindowName(k)
	if err != nil {
		return "", err
	}
	unlock, err := u.lockScopeCtx(ctx, k)
	if err != nil {
		return "", err
	}
	defer unlock()
	for range 2 { // a second time with a new execution, when the recorded window is gone for good
		rec, has, err := u.records.load(k)
		if err != nil {
			return "", err
		}
		if !has || rec.State != StateReady || rec.Save != nil || rec.Removal != nil {
			return "", fmt.Errorf("%w: the workspace isn't ready for a terminal, or a save or removal holds it", runner.ErrTerminalNoWorkspace)
		}
		if err := u.terminalServer(k); err != nil {
			return "", err
		}
		if rec.Terminal == nil {
			exec, err := newExecID()
			if err != nil {
				return "", err
			}
			rec.Terminal = &TerminalWindow{Exec: exec}
			if err := u.records.save(rec); err != nil {
				return "", err
			}
		}
		out, err := run(u.command(ctx, k.OSUser, k.Person, "terminal-ensure", "--repo", strconv.FormatInt(k.Repo, 10), "--window", window,
			"--exec", rec.Terminal.Exec, "--runner-pid", strconv.Itoa(os.Getpid())), nil)
		if err != nil {
			return "", err
		}
		var resp TerminalEnsureResponse
		if err := json.Unmarshal(out, &resp); err != nil {
			return "", fmt.Errorf("terminal-ensure answered %q: %w", out, err)
		}
		if !resp.Gone {
			return resp.Window, nil
		}
		rec.Terminal = nil
		if err := u.records.save(rec); err != nil {
			return "", err
		}
	}
	return "", errors.New("the workspace's terminal window keeps going")
}

// CloseTerminalWindow ends the workspace's terminal window: its launcher ends the shell and every process it started,
// detached ones too, and confirms them gone, and only then does the record let the window go. A launcher that was
// killed before it confirmed that leaves the record as it is, for the host's admin.
func (u *UnixUser) CloseTerminalWindow(ctx context.Context, k Key) error {
	if u.records == nil {
		return errors.New("the sandbox keeps no workspace records")
	}
	if _, err := terminalWindowName(k); err != nil {
		return err
	}
	unlock, err := u.lockScopeCtx(ctx, k)
	if err != nil {
		return err
	}
	defer unlock()
	rec, has, err := u.records.load(k)
	if err != nil || !has {
		return err
	}
	return u.closeTerminal(ctx, rec)
}

// closeTerminal is CloseTerminalWindow for a record already loaded, with the scope locked.
func (u *UnixUser) closeTerminal(ctx context.Context, rec *Record) error {
	if rec.Terminal == nil {
		return nil
	}
	for _, done := range u.detachTerminal(rec.Key) { // its command ends each launcher soon after it is cancelled
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	window, err := terminalWindowName(rec.Key)
	if err != nil {
		return err
	}
	out, err := run(u.command(ctx, rec.OSUser, rec.Person, "terminal-close", "--repo", strconv.FormatInt(rec.Repo, 10), "--window", window,
		"--exec", rec.Terminal.Exec), nil)
	if err != nil {
		return err
	}
	var resp TerminalCloseResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		return fmt.Errorf("terminal-close answered %q: %w", out, err)
	}
	if !resp.Closed {
		return fmt.Errorf("the window %s's launcher was killed before it confirmed its processes gone; the host's admin checks them", window)
	}
	rec.Terminal = nil
	return u.records.save(rec)
}

// TerminalProject is what a person's first terminal in a repo needs to make their project folder there: the repo,
// its default branch and that branch's head, and a short-lived read-only token for the fetch, which the server sends
// with the attach request.
type TerminalProject struct {
	Repo     int64
	CloneURL string
	Branch   string
	BaseSHA  string
	Token    string
	Making   func() // called just before the folder is made, when it is
}

// EnsureTerminalProject makes the person's project folder for the repo at its default branch, for their first terminal
// there, and answers its key; a project folder they have already is never changed. The folder's record names no task,
// so the next turn that uses it moves a clean one to its task's branch, as for any other task.
func (u *UnixUser) EnsureTerminalProject(ctx context.Context, person int64, p TerminalProject) (Key, error) {
	if u.records == nil {
		return Key{}, errors.New("the sandbox keeps no workspace records")
	}
	osUser, err := u.osUser(person)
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
	key := Key{Person: person, OSUser: osUser, UID: uid, Repo: p.Repo, Kind: agent.WorkspaceProjectFolder}
	unlock, err := u.lockScopeCtx(ctx, key)
	if err != nil {
		return Key{}, err
	}
	defer unlock()
	if rec, has, err := u.records.load(key); err != nil || has {
		if err == nil && (rec.State != StateReady || rec.Save != nil || rec.Removal != nil) {
			err = errors.New("the project folder isn't ready, or a save or removal holds it")
		}
		return key, err
	}
	if p.Making != nil {
		p.Making()
	}
	mirror, err := u.claimMirror(key, 0)
	if err != nil {
		return Key{}, err
	}
	made := false
	defer func() {
		if !made {
			_ = u.dropUnusedClaim(key.Mirror()) // a failure is retried at the next start
		}
	}()
	req := PrepareRequest{CloneURL: p.CloneURL, Repo: p.Repo, Kind: agent.WorkspaceProjectFolder, Branch: p.Branch, BaseSHA: p.BaseSHA, Token: p.Token, Terminal: true}
	resp, err := u.prepareCall(ctx, osUser, person, &req)
	if err != nil {
		return Key{}, err
	}
	if d := resp.Quarantined; d != nil {
		d.Key = key
		if err := u.records.saveDamaged(d); err != nil {
			return Key{}, err
		}
	}
	if resp.Action != ActionCreate {
		return Key{}, fmt.Errorf("the launcher's prepare answered %q for a new project folder", resp.Action)
	}
	gen, err := u.records.nextGen()
	if err != nil {
		return Key{}, err
	}
	rec := &Record{Key: key, Gen: gen, State: StateCreating, Target: resp.Target}
	if err := u.records.save(rec); err != nil {
		return Key{}, err
	}
	req.Apply, req.Record = true, rec
	if _, err := u.prepareCall(ctx, osUser, person, &req); err != nil {
		return Key{}, err
	}
	rec.State, rec.Target, rec.LastBase = StateReady, nil, p.BaseSHA
	mirror.State = StateReady
	if err := u.records.saveMirror(mirror); err != nil {
		return Key{}, err
	}
	if err := u.records.save(rec); err != nil {
		return Key{}, err
	}
	made = true
	return key, nil
}

// drainTerminal asks the folder's terminal window to end, as the account the record names, without waiting, and
// reports whether it is still open, or its launcher was killed before it confirmed its processes gone. A window that
// ended is forgotten on the record, saved at once. An account that is gone, or another under the name, confirms
// nothing. Call it with the scope locked.
func (u *UnixUser) drainTerminal(ctx context.Context, rec *Record) (open, killed bool, err error) {
	if rec.Terminal == nil {
		return false, false, nil
	}
	for _, done := range u.detachTerminal(rec.Key) {
		select {
		case <-done:
		default:
			return true, false, nil // the window ends once its attachments have
		}
	}
	window, err := terminalWindowName(rec.Key)
	if err != nil {
		return false, false, err
	}
	if account, err := user.Lookup(rec.OSUser); err != nil || account.Uid != strconv.Itoa(rec.UID) {
		return true, false, nil //nolint:nilerr // nothing can confirm the window gone
	}
	out, err := run(u.historical(ctx, rec.OSUser, rec.UID, "terminal-close", "--repo", strconv.FormatInt(rec.Repo, 10), "--window", window,
		"--exec", rec.Terminal.Exec, "--nowait"), nil)
	if err != nil {
		return false, false, err
	}
	var resp TerminalCloseResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		return false, false, fmt.Errorf("terminal-close answered %q: %w", out, err)
	}
	if !resp.Closed {
		return !resp.Killed, resp.Killed, nil
	}
	rec.Terminal = nil
	return false, false, u.records.save(rec)
}

// TerminalAttachment is an attachment to a workspace's terminal window, which the relay carries: input and sizes go
// in, and the terminal's output, its ready and its closed come out, as terminal frames. Closing it ends only the
// attachment; the window's shell stays.
type TerminalAttachment struct {
	op      string // the launcher's
	cmd     *exec.Cmd
	cancel  context.CancelFunc
	in      io.WriteCloser
	out     *os.File
	errOut  *bytes.Buffer
	sendMu  sync.Mutex
	done    chan struct{} // closed once the launcher ended, with waitErr set
	waitErr error
	drained atomic.Bool
}

// Send writes the terminal's input, in frames of at most agent.MaxTerminalData.
func (a *TerminalAttachment) Send(input []byte) error {
	a.sendMu.Lock()
	defer a.sendMu.Unlock()
	for chunk := range slices.Chunk(input, agent.MaxTerminalData) {
		if err := agent.WriteTerminalFrame(a.in, agent.TerminalFrame{Type: agent.TerminalData, Data: chunk}); err != nil {
			return err
		}
	}
	return nil
}

// Resize sets the terminal's size, each 1 to agent.MaxTerminalSize.
func (a *TerminalAttachment) Resize(rows, cols int) error {
	if rows < 1 || rows > agent.MaxTerminalSize || cols < 1 || cols > agent.MaxTerminalSize {
		return fmt.Errorf("%w: a size of %d by %d", agent.ErrTerminalFrame, rows, cols)
	}
	a.sendMu.Lock()
	defer a.sendMu.Unlock()
	return agent.WriteTerminalFrame(a.in, agent.TerminalFrame{Type: agent.TerminalResize, Rows: uint16(rows), Cols: uint16(cols)})
}

// Receive is the attachment's next frame: the terminal's output, its ready, or its closed, which is the last.
func (a *TerminalAttachment) Receive() (agent.TerminalFrame, error) {
	f, err := agent.ReadTerminalFrame(a.out)
	if err == nil && f.Type == agent.TerminalResize {
		err = fmt.Errorf("%w: a resize from the terminal", agent.ErrTerminalFrame)
	}
	return f, err
}

// Drained reports whether the sandbox ended the attachment because the window was being closed, for a save, a removal,
// a turn that changes the folder or CloseTerminalWindow, rather than the attachment or its window ending by itself.
func (a *TerminalAttachment) Drained() bool { return a.drained.Load() }

// Close ends the attachment, its input first so it detaches, and waits for its launcher. A Send in progress doesn't
// hold it up: closing the input ends that write.
func (a *TerminalAttachment) Close() error {
	_ = a.in.Close()
	_, _ = io.Copy(io.Discard, a.out)
	<-a.done
	_ = a.out.Close()
	if a.waitErr != nil {
		return fmt.Errorf("sandbox %s: %w: %s", a.op, a.waitErr, strings.TrimSpace(a.errOut.String()))
	}
	return nil
}

// detachTerminal asks every attachment to the key's window to end, as a drain does before it ends the window, and
// answers channels each closed once that attachment's launcher ended. Call it with the scope locked.
func (u *UnixUser) detachTerminal(k Key) []chan struct{} {
	u.terms.attachMu.Lock()
	defer u.terms.attachMu.Unlock()
	var done []chan struct{}
	for a := range u.terms.attached[k] {
		a.drained.Store(true)
		a.cancel()
		done = append(done, a.done)
	}
	return done
}

// AttachTerminal attaches to the workspace's terminal window, which EnsureTerminalWindow made, on a terminal of rows
// by cols. The window is the one the record names, checked under the scope's lock, which is held until the launcher
// started, so a drain that follows ends the attachment before the window; the attachment itself holds no lock.
func (u *UnixUser) AttachTerminal(ctx context.Context, k Key, rows, cols int) (*TerminalAttachment, error) {
	if u.records == nil {
		return nil, errors.New("the sandbox keeps no workspace records")
	}
	window, err := terminalWindowName(k)
	if err != nil {
		return nil, err
	}
	unlock, err := u.lockScopeCtx(ctx, k)
	if err != nil {
		return nil, err
	}
	defer unlock()
	rec, has, err := u.records.load(k)
	if err != nil {
		return nil, err
	}
	if !has || rec.State != StateReady || rec.Save != nil || rec.Removal != nil || rec.Terminal == nil {
		return nil, fmt.Errorf("%w: the workspace has no terminal window to attach to", runner.ErrTerminalNoWorkspace)
	}
	attachCtx, cancel := context.WithCancel(ctx)
	cmd := u.command(attachCtx, k.OSUser, k.Person, "terminal-attach", "--repo", strconv.FormatInt(k.Repo, 10), "--window", window,
		"--exec", rec.Terminal.Exec, "--rows", strconv.Itoa(rows), "--cols", strconv.Itoa(cols))
	u.terms.attachMu.Lock()
	defer u.terms.attachMu.Unlock()
	a, err := startAttachment("terminal-attach", cmd, cancel, func(a *TerminalAttachment) {
		u.terms.attachMu.Lock()
		delete(u.terms.attached[rec.Key], a)
		if len(u.terms.attached[rec.Key]) == 0 {
			delete(u.terms.attached, rec.Key)
		}
		u.terms.attachMu.Unlock()
	})
	if err != nil {
		return nil, err
	}
	if u.terms.attached == nil {
		u.terms.attached = map[Key]map[*TerminalAttachment]struct{}{}
	}
	if u.terms.attached[rec.Key] == nil {
		u.terms.attached[rec.Key] = map[*TerminalAttachment]struct{}{}
	}
	u.terms.attached[rec.Key][a] = struct{}{}
	return a, nil
}

// startAttachment starts the launcher of an attachment, cmd running op, which cancel ends, and calls ended once it did.
func startAttachment(op string, cmd *exec.Cmd, cancel context.CancelFunc, ended func(*TerminalAttachment)) (*TerminalAttachment, error) {
	// its own pipe rather than StdoutPipe, which Wait would close under the last frames
	out, w, err := os.Pipe()
	if err != nil {
		cancel()
		return nil, err
	}
	a := &TerminalAttachment{op: op, cmd: cmd, cancel: cancel, out: out, errOut: &bytes.Buffer{}, done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = w, a.errOut
	if a.in, err = cmd.StdinPipe(); err == nil {
		err = cmd.Start()
	}
	w.Close()
	if err != nil {
		cancel()
		out.Close()
		return nil, err
	}
	go func() {
		err := cmd.Wait()
		// a launcher that ended cleanly once cancelled, by a drain or the caller, did what it was asked
		if (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) && cmd.ProcessState != nil && cmd.ProcessState.Success() {
			err = nil
		}
		a.waitErr = err
		ended(a)
		cancel()
		close(a.done)
	}()
	return a, nil
}

// OpenTerminal attaches to the terminal of the person's workspace the request names, making its window when it has
// none: the OS user is the one the admin's config maps the person to, and the workspace one the sandbox's records
// hold, a project folder or a task's build folder. A project folder the person has none of yet is made from the
// request's project, when it has one.
func (u *UnixUser) OpenTerminal(ctx context.Context, req runner.TerminalOpen) (runner.Terminal, error) {
	osUser, err := u.osUser(req.Person)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", runner.ErrTerminalUnmapped, err)
	}
	account, err := user.Lookup(osUser)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", runner.ErrTerminalUnmapped, err)
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil {
		return nil, err
	}
	k := Key{Person: req.Person, OSUser: osUser, UID: uid, Repo: req.Repo, Kind: req.Kind, Task: req.Task}
	if p := req.Project; p != nil && req.Kind == agent.WorkspaceProjectFolder {
		if _, err := u.EnsureTerminalProject(ctx, req.Person, TerminalProject{
			Repo: req.Repo, CloneURL: req.CloneURL, Branch: p.Branch, BaseSHA: p.BaseSHA, Token: p.Token, Making: req.Making,
		}); err != nil {
			return nil, fmt.Errorf("%w: %w", runner.ErrTerminalNoWorkspace, err)
		}
	}
	if _, err := u.EnsureTerminalWindow(ctx, k); err != nil {
		return nil, err
	}
	a, err := u.AttachTerminal(ctx, k, req.Rows, req.Cols)
	if err != nil {
		return nil, err
	}
	return a, nil
}

// TerminalWindows are the workspaces whose record keeps a terminal window, under every OS user, each once.
func (u *UnixUser) TerminalWindows() ([]agent.TerminalWindowReport, error) {
	if u.records == nil {
		return nil, nil
	}
	all, err := u.records.list()
	if err != nil {
		return nil, err
	}
	var windows []agent.TerminalWindowReport
	for _, rec := range all {
		if w := (agent.TerminalWindowReport{Person: rec.Person, Repo: rec.Repo, Kind: rec.Kind, Task: rec.Task}); rec.Terminal != nil && w.Valid() && !slices.Contains(windows, w) {
			windows = append(windows, w)
		}
	}
	slices.SortFunc(windows, func(a, b agent.TerminalWindowReport) int {
		return cmp.Or(cmp.Compare(a.Person, b.Person), cmp.Compare(a.Repo, b.Repo), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Task, b.Task))
	})
	return windows, nil
}

// CloseTerminalWindows asks the windows of every record of that workspace to end, under each record's scope lock and
// as the account the record names, also one the admin's config no longer maps, without waiting: one still open, or
// whose lock another operation holds, such as a turn's prepare, is asked again at the next heartbeat, which this never
// holds up.
func (u *UnixUser) CloseTerminalWindows(ctx context.Context, w agent.TerminalWindowReport) error {
	if u.records == nil {
		return nil
	}
	all, err := u.records.list()
	if err != nil {
		return err
	}
	var errs []error
	for _, rec := range all {
		if rec.Terminal == nil || rec.Person != w.Person || rec.Repo != w.Repo || rec.Kind != w.Kind || rec.Task != w.Task {
			continue
		}
		unlock, ok := u.tryLockScope(rec.Key)
		if !ok {
			continue
		}
		if rec, has, err := u.records.load(rec.Key); err != nil {
			errs = append(errs, err)
		} else if has {
			if _, _, err := u.drainTerminal(ctx, rec); err != nil {
				errs = append(errs, err)
			}
		}
		unlock()
	}
	return errors.Join(errs...)
}
