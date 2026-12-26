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
	"maps"
	"os"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
)

var (
	// ErrAppRunning is a start refused because the folder's app runs already.
	ErrAppRunning = runner.ErrAppRunning
	// ErrAppLimit is a start refused because the host runs as many apps as its admin allows.
	ErrAppLimit   = runner.ErrAppLimit
	errNoPreviews = errors.New("the agent host's admin hasn't let it run apps")
	// appStarts bounds how long an app's launcher takes to start its program.
	appStarts = 10 * time.Second
	// appSettleEvery is how often the host asks again about apps whose launcher, an earlier runner's, is still ending.
	appSettleEvery = 5 * time.Second
	// errAppsUnconfirmed is a start that would leave more ended runs the server hasn't confirmed than a record keeps.
	errAppsUnconfirmed = errors.New("the server hasn't confirmed how this folder's earlier apps ended: try again once it has")
)

// maxAppsBefore bounds the ended runs a record keeps besides its current one.
const maxAppsBefore = 8

// apps is the runner's side of the tasks' apps: each launcher it runs, while it runs, and the ports of the terminal
// windows' processes, as each person's terminal server last found them.
type apps struct {
	mu        sync.Mutex
	ctx       context.Context // the launchers' lifetime; nil while apps are stopped
	cancel    context.CancelFunc
	running   map[Key]*appProc
	settling  map[Key]struct{} // apps whose launcher, an earlier runner's, is still ending
	starting  int              // starts admitted under the host's limit whose launcher isn't in running yet
	launching map[Key]string   // the run each of those starts, once its record names it
	wg        sync.WaitGroup
	reserved  []int
	changed   func()
	terminals map[string]*terminalPorts // by OS user, while its terminal server runs
}

// terminalPorts are the ports of an OS user's terminal windows, from the terminal server whose launcher ends with done.
type terminalPorts struct {
	uid     int
	done    chan struct{}
	windows []TerminalPorts
	proofs  *proofs // the terminal server's, nil when it takes none
}

// appProc is an app run whose launcher this runner started.
type appProc struct {
	run    string
	exec   string
	task   int64 // whose app it is, also in a project folder
	port   int
	proofs *proofs // its launcher's, for the connections the host makes to it
	cancel context.CancelFunc
	done   chan struct{} // closed once the launcher ended
	errOut bytes.Buffer  // the launcher's own complaints, never the app's output

	mu     sync.Mutex
	state  agent.AppState
	ports  []int
	ended  bool // the launcher said how the app ended
	status string
	reason agent.AppStopReason // set once the host asked it to stop
}

// final is how the run ended, once done is closed: lost when its launcher ended without saying, which only a kill does.
func (p *appProc) final() (state agent.AppState, status string, reason agent.AppStopReason, lost bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case !p.ended:
		return agent.AppCrashed, "lost", "", true
	case p.reason != "":
		return agent.AppStopped, p.status, p.reason, false
	case p.status == "0":
		return agent.AppExited, p.status, "", false
	}
	return agent.AppCrashed, p.status, "", false
}

func (p *appProc) isDone() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// stop asks the launcher to end the app, once, keeping the first reason.
func (p *appProc) stop(reason agent.AppStopReason) {
	p.mu.Lock()
	if p.reason == "" {
		p.reason, p.state = reason, agent.AppStopping
	}
	p.mu.Unlock()
	p.cancel()
}

// PreviewsAvailable reports whether the admin's config lets the host run apps.
func (u *UnixUser) PreviewsAvailable() bool { return u.records != nil && u.cfg.Previews }

// SetAppsChanged names whom to tell when an app's state or ports change.
func (u *UnixUser) SetAppsChanged(f func()) {
	u.apps.mu.Lock()
	u.apps.changed = f
	u.apps.mu.Unlock()
}

// SetReservedPorts are the ports never reported as an app's: the server's own.
func (u *UnixUser) SetReservedPorts(ports []int) {
	u.apps.mu.Lock()
	u.apps.reserved = slices.Clone(ports)
	u.apps.mu.Unlock()
}

func (u *UnixUser) appsChanged() {
	u.apps.mu.Lock()
	f := u.apps.changed
	u.apps.mu.Unlock()
	if f != nil {
		f()
	}
	go u.checkPictures() // a picture's box takes a while to stop
}

// StartApps lets apps start, each lasting until ctx ends, StopApps, or it is stopped.
func (u *UnixUser) StartApps(ctx context.Context) {
	u.apps.mu.Lock()
	defer u.apps.mu.Unlock()
	if u.apps.ctx == nil {
		u.apps.ctx, u.apps.cancel = context.WithCancel(ctx)
		appsCtx := u.apps.ctx
		u.apps.wg.Go(func() { u.settleApps(appsCtx) })
	}
}

// settleApps asks again, every appSettleEvery, about the apps whose launcher, an earlier runner's, was still ending,
// until each ended, and has the heartbeat say how.
func (u *UnixUser) settleApps(ctx context.Context) {
	for tick := time.NewTicker(appSettleEvery); ; {
		select {
		case <-ctx.Done():
			tick.Stop()
			return
		case <-tick.C:
		}
		u.apps.mu.Lock()
		keys := slices.Collect(maps.Keys(u.apps.settling))
		u.apps.mu.Unlock()
		for _, k := range keys {
			unlock, ok := u.tryLockScope(k)
			if !ok {
				continue
			}
			switch rec, has, err := u.records.load(k); {
			case err != nil:
			case !has || !appActive(rec.App):
				u.setSettling(k, false)
			case u.proc(k, rec.App.Run) != nil:
				if p := u.proc(k, rec.App.Run); !p.isDone() {
					u.setSettling(k, false) // its launcher runs: it writes the end itself
				} else if u.recordAppEnd(rec, p) == nil {
					u.dropProc(k, p)
					u.setSettling(k, false)
					u.appsChanged()
				}
			default:
				if open, _, err := u.settleApp(ctx, rec, hostStopped); err == nil && !open {
					u.appsChanged()
				}
			}
			unlock()
		}
	}
}

func (u *UnixUser) setSettling(k Key, settling bool) {
	u.apps.mu.Lock()
	defer u.apps.mu.Unlock()
	if !settling {
		delete(u.apps.settling, k)
		return
	}
	if u.apps.settling == nil {
		u.apps.settling = map[Key]struct{}{}
	}
	u.apps.settling[k] = struct{}{}
}

// StopApps ends every app as the host's program stops, and waits until each launcher confirmed its processes gone and
// its record says so. A restart never takes an app over.
func (u *UnixUser) StopApps() {
	u.apps.mu.Lock()
	cancel := u.apps.cancel
	u.apps.ctx, u.apps.cancel = nil, nil
	for _, p := range u.apps.running {
		p.stop(agent.AppStopHostStopped)
	}
	u.apps.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	u.apps.wg.Wait()
}

// followTerminalPorts keeps the ports an OS user's terminal server reports, until it ends.
func (u *UnixUser) followTerminalPorts(osUser string, uid int, done chan struct{}, lines *bufio.Scanner, pr *proofs) {
	for lines.Scan() {
		var l terminalPortsLine
		if json.Unmarshal(lines.Bytes(), &l) != nil {
			continue
		}
		if l.Proof != nil {
			if pr != nil {
				pr.answer(*l.Proof)
			}
			continue
		}
		u.apps.mu.Lock()
		if u.apps.terminals == nil {
			u.apps.terminals = map[string]*terminalPorts{}
		}
		u.apps.terminals[osUser] = &terminalPorts{uid: uid, done: done, windows: l.Windows, proofs: pr}
		u.apps.mu.Unlock()
		u.appsChanged()
	}
	u.apps.mu.Lock()
	t := u.apps.terminals[osUser]
	gone := t != nil && t.done == done
	if gone {
		delete(u.apps.terminals, osUser)
	}
	u.apps.mu.Unlock()
	if gone {
		u.appsChanged()
	}
}

// proc is the launcher this runner runs for the key's run, nil when it has none.
func (u *UnixUser) proc(k Key, run string) *appProc {
	u.apps.mu.Lock()
	defer u.apps.mu.Unlock()
	if p := u.apps.running[k]; p != nil && p.run == run {
		return p
	}
	return nil
}

// AppStart is an app the server asked the host to start for a task, under the run ID it made.
type AppStart struct {
	Person, Repo int64
	Kind         agent.WorkspaceKind // the task's build folder, or the project folder its tasks share
	Task         int64               // the task whose app it is
	Run          string
	Command      []string
	Dir          string // inside the folder, "." for the folder itself
	Port         int    // the port the agent expects, 0 for any
}

// appRun is the record's run named run, current or before, nil when it has none.
func (r *Record) appRun(run string) *AppRun {
	for _, a := range r.appRuns() {
		if a.Run == run {
			return a
		}
	}
	return nil
}

// appActive reports whether a record's app may still run.
func appActive(a *AppRun) bool { return a != nil && !a.State.Ended() }

// StartApp starts a task's app in its folder, as the person's OS user, once the folder is ready and held by no save,
// removal or clear, and returns once its program started. A folder runs one app at a time: a start while one runs is
// refused, and one that ended is kept among the runs before, of which those the server confirmed, but the newest, are
// forgotten. The record keeps the run before its launcher starts.
func (u *UnixUser) StartApp(ctx context.Context, s AppStart) error {
	if !u.PreviewsAvailable() {
		return errNoPreviews
	}
	folderTask := s.Task
	switch {
	case !agent.ValidID(s.Run) || s.Task <= 0 || s.Port < 0 || s.Port > 65535:
		return errors.New("an app names its run, its task and at most one port")
	case s.Kind == agent.WorkspaceProjectFolder:
		folderTask = 0
	case s.Kind != agent.WorkspaceBuild:
		return errAppFolder
	}
	if err := checkApp(s.Command, s.Dir); err != nil {
		return err
	}
	osUser, err := u.osUser(s.Person)
	if err != nil {
		return err
	}
	account, err := user.Lookup(osUser)
	if err != nil {
		return err
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil {
		return err
	}
	k := Key{Person: s.Person, OSUser: osUser, UID: uid, Repo: s.Repo, Kind: s.Kind, Task: folderTask}
	unlock, err := u.lockScopeCtx(ctx, k)
	if err != nil {
		return err
	}
	defer unlock()
	rec, has, err := u.records.load(k)
	if err != nil {
		return err
	}
	if !has || rec.State != StateReady || rec.Save != nil || rec.Removal != nil || clearing(rec.Clear) {
		return fmt.Errorf("%w: the folder isn't ready, or a save, removal or clear holds it", runner.ErrWorkspaceHeld)
	}
	if appActive(rec.App) {
		if rec.App.Task != s.Task {
			return fmt.Errorf("%w: task %d's", ErrAppRunning, rec.App.Task)
		}
		return ErrAppRunning
	}
	appsCtx, err := u.admitApp()
	if err != nil {
		return err
	}
	var p *appProc
	defer func() {
		u.apps.mu.Lock()
		u.apps.starting--
		delete(u.apps.launching, k)
		if p != nil {
			if u.apps.running == nil {
				u.apps.running = map[Key]*appProc{}
			}
			u.apps.running[k] = p
		}
		u.apps.mu.Unlock()
		u.appsChanged()
	}()
	var gone []*AppRun
	if rec.App != nil {
		before := rec.appRuns()
		kept := []*AppRun{before[0]}
		for _, a := range before[1:] {
			if a.Confirmed {
				gone = append(gone, a)
			} else {
				kept = append(kept, a)
			}
		}
		if len(kept) > maxAppsBefore {
			return errAppsUnconfirmed
		}
		rec.AppsBefore, rec.App = kept, nil
	}
	execID, err := newExecID()
	if err != nil {
		return err
	}
	rec.App = &AppRun{Run: s.Run, Exec: execID, Task: s.Task, Dir: s.Dir, Command: s.Command, Port: s.Port, Started: time.Now().Unix(), State: agent.AppStarting}
	u.apps.mu.Lock()
	if u.apps.launching == nil {
		u.apps.launching = map[Key]string{}
	}
	u.apps.launching[k] = s.Run // before the record names it, so a report never takes it for an earlier runner's
	u.apps.mu.Unlock()
	if err := u.records.save(rec); err != nil {
		return err
	}
	if len(gone) > 0 { // once the record no longer names them; one that stays is forgotten at the next replacement
		n := len(rec.AppsBefore)
		for _, a := range gone {
			if u.forgetRun(ctx, rec, a) != nil {
				rec.AppsBefore = append(rec.AppsBefore, a)
			}
		}
		if len(rec.AppsBefore) > n {
			_ = u.records.save(rec)
		}
	}
	if p, err = u.launchApp(appsCtx, rec, osUser); err != nil {
		_, _, serr := u.settleApp(ctx, rec, func(a *AppRun) { a.State, a.Status = agent.AppCrashed, "not started" })
		return errors.Join(fmt.Errorf("the app didn't start: %w", err), serr)
	}
	return nil
}

// admitApp takes one of the host's places for an app, which the caller gives back by lowering starting: a launcher
// that hasn't ended holds one, a start under way too, and so does a terminal window listening on a port, which is
// never stopped for it.
func (u *UnixUser) admitApp() (context.Context, error) {
	u.apps.mu.Lock()
	defer u.apps.mu.Unlock()
	if u.apps.ctx == nil || u.apps.ctx.Err() != nil {
		return nil, errors.New("the host's apps are stopped")
	}
	held := u.apps.starting + len(u.apps.settling)
	for _, p := range u.apps.running {
		if !p.isDone() {
			held++
		}
	}
	for _, t := range u.apps.terminals {
		held += len(t.windows)
	}
	if held >= u.cfg.maxApps() {
		return nil, ErrAppLimit
	}
	u.apps.starting++
	return u.apps.ctx, nil
}

// launchApp starts the record's app's launcher and waits for it to say the program started, then follows it.
func (u *UnixUser) launchApp(appsCtx context.Context, rec *Record, osUser string) (*appProc, error) {
	a := rec.App
	req, err := json.Marshal(AppRunRequest{Repo: rec.Repo, Kind: rec.Kind, Task: rec.Task, Dir: a.Dir, Command: a.Command, Exec: a.Exec})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(appsCtx)
	cmd := u.command(ctx, osUser, rec.Person, "app-run", "--runner-pid", strconv.Itoa(os.Getpid()))
	cmd.WaitDelay = appStopGrace + 2*stopGrace // sudo waits while the launcher gives the app its grace
	p := &appProc{run: a.Run, exec: a.Exec, task: a.Task, port: a.Port, cancel: cancel, done: make(chan struct{}), state: agent.AppStarting}
	out, w, err := os.Pipe() // not StdoutPipe, which Wait would close under the last line
	if err != nil {
		cancel()
		return nil, err
	}
	in, toLauncher, err := os.Pipe() // the request's line, then the proofs', for as long as it runs
	if err != nil {
		cancel()
		out.Close()
		w.Close()
		return nil, err
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, w, &limitedBuffer{b: &p.errOut, n: 4096}
	err = cmd.Start()
	w.Close()
	in.Close()
	if err == nil {
		_ = toLauncher.SetWriteDeadline(time.Now().Add(appStarts))
		_, err = toLauncher.Write(append(req, '\n')) // one value a line: the module's encoder ends none
	}
	if err != nil {
		cancel()
		if cmd.Process != nil {
			_ = cmd.Wait()
		}
		out.Close()
		toLauncher.Close()
		return nil, err
	}
	p.proofs = newProofs(toLauncher)
	lines := bufio.NewReader(out)
	first := make(chan error, 1)
	go func() {
		var l appLine
		b, err := lines.ReadBytes('\n')
		if err == nil {
			err = json.Unmarshal(b, &l)
		}
		if err == nil && l.Type != appLineStarted {
			err = fmt.Errorf("the launcher said %q first", l.Type)
		}
		first <- err
	}()
	select {
	case err = <-first:
	case <-time.After(appStarts):
		err = errors.New("its launcher didn't start it in time")
	}
	if err != nil {
		cancel()
		p.proofs.close()
		_ = cmd.Wait()
		out.Close()
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(p.errOut.String()))
	}
	k := rec.Key
	u.apps.wg.Go(func() {
		defer out.Close()
		defer p.proofs.close()
		for {
			b, err := lines.ReadBytes('\n')
			if err != nil {
				break
			}
			var l appLine
			if json.Unmarshal(b, &l) != nil {
				continue
			}
			if p.take(l) {
				u.appsChanged()
			}
		}
		_ = cmd.Wait()
		cancel()
		close(p.done)
		u.appEnded(k, p)
	})
	return p, nil
}

// take follows one of the launcher's lines, and reports whether the app's state or ports changed.
func (p *appProc) take(l appLine) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch l.Type {
	case appLineProof:
		go p.proofs.answer(proofAnswer{ID: l.ID, OK: l.OK}) // not under p.mu
	case appLinePorts:
		changed := !slices.Equal(p.ports, l.Ports)
		p.ports = l.Ports
		if p.state == agent.AppStarting && (p.port == 0 && len(l.Ports) > 0 || slices.Contains(l.Ports, p.port)) {
			p.state, changed = agent.AppRunning, true
		}
		return changed
	case appLineEnded:
		p.ended, p.status = true, l.Status
		if len(p.status) > 16 {
			p.status = p.status[:16]
		}
	}
	return false
}

// appEnded writes how the run ended on its record, unless a stopper did already or another run replaced it, and lets
// it go.
func (u *UnixUser) appEnded(k Key, p *appProc) {
	unlock := u.lockScope(k)
	rec, has, err := u.records.load(k)
	if err == nil && has && rec.App != nil && rec.App.Run == p.run && rec.App.Exec == p.exec && appActive(rec.App) {
		err = u.recordAppEnd(rec, p)
	}
	if err != nil {
		u.setSettling(k, true) // settleApps writes how it ended again, keeping it until then
	} else {
		u.dropProc(k, p)
	}
	unlock()
	u.appsChanged()
}

func (u *UnixUser) dropProc(k Key, p *appProc) {
	u.apps.mu.Lock()
	if u.apps.running[k] == p {
		delete(u.apps.running, k)
	}
	u.apps.mu.Unlock()
}

// recordAppEnd writes the ended run on its record. A run whose launcher was killed may have left processes behind,
// so its folder is held for the host's admin.
func (u *UnixUser) recordAppEnd(rec *Record, p *appProc) error {
	state, status, reason, lost := p.final()
	rec.App.State, rec.App.Status, rec.App.Reason, rec.App.Ended = state, status, reason, time.Now().Unix()
	if lost {
		rec.State = StateRecoveryRequired
	}
	return u.records.save(rec)
}

// endApp asks the record's app to stop for reason, and reports whether it is still ending, or its launcher was killed
// before it confirmed its processes gone, in which case the record is held for the host's admin. With wait it waits
// for the end. An app whose launcher went with an earlier runner ended then, unless its launcher still runs. Call it
// with the scope locked.
func (u *UnixUser) endApp(ctx context.Context, rec *Record, reason agent.AppStopReason, wait bool) (open, killed bool, err error) {
	if !appActive(rec.App) {
		return false, false, nil
	}
	if p := u.proc(rec.Key, rec.App.Run); p != nil {
		p.stop(reason)
		if wait {
			select {
			case <-p.done:
			case <-ctx.Done():
				return true, false, ctx.Err()
			}
		} else {
			select {
			case <-p.done:
			default:
				u.appsChanged()
				return true, false, nil
			}
		}
		_, _, _, lost := p.final()
		return false, lost, u.recordAppEnd(rec, p)
	}
	return u.settleApp(ctx, rec, hostStopped)
}

// hostStopped is how an app whose launcher went with an earlier runner ended: with it.
func hostStopped(a *AppRun) { a.State, a.Reason = agent.AppStopped, agent.AppStopHostStopped }

// settleApp settles an app no launcher of this runner follows by its execution, as the record's account: still
// running (an earlier runner's launcher, ending), killed before it confirmed its processes gone, which holds the
// folder for the host's admin, or ended, as ended says.
func (u *UnixUser) settleApp(ctx context.Context, rec *Record, ended func(*AppRun)) (open, killed bool, err error) {
	if account, err := user.Lookup(rec.OSUser); err != nil || account.Uid != strconv.Itoa(rec.UID) {
		u.setSettling(rec.Key, true)
		return true, false, nil //nolint:nilerr // nothing can confirm it gone
	}
	b, err := json.Marshal(ProbeRequest{Execs: []string{rec.App.Exec}})
	if err != nil {
		return false, false, err
	}
	out, err := run(u.historical(ctx, rec.OSUser, rec.UID, "probe"), b)
	if err != nil {
		return false, false, err
	}
	var resp ProbeResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		return false, false, err
	}
	switch {
	case resp.Running:
		u.setSettling(rec.Key, true)
		return true, false, nil
	case resp.Killed:
		rec.App.State, rec.App.Status, rec.State = agent.AppCrashed, "lost", StateRecoveryRequired
	default:
		ended(rec.App)
	}
	rec.App.Ended = time.Now().Unix()
	if err := u.records.save(rec); err != nil {
		return false, resp.Killed, err // still settling: asked again
	}
	u.setSettling(rec.Key, false)
	return false, resp.Killed, nil
}

// forgetRun removes an ended run's output file and its execution's lock, as the account the record names. An
// account that is gone, or another under the name, has nothing of it left to remove.
func (u *UnixUser) forgetRun(ctx context.Context, rec *Record, a *AppRun) error {
	if a == nil {
		return nil
	}
	if appActive(a) {
		return errors.New("the app hasn't ended")
	}
	if account, err := user.Lookup(rec.OSUser); err == nil && account.Uid == strconv.Itoa(rec.UID) {
		if _, err := run(u.historical(ctx, rec.OSUser, rec.UID, "app-forget", "--exec", a.Exec), nil); err != nil {
			return err
		}
	}
	return nil
}

// StopApp stops the app of the workspace's record for reason, and waits until it ended.
func (u *UnixUser) StopApp(ctx context.Context, k Key, reason agent.AppStopReason) error {
	return u.stopApp(ctx, k, "", reason)
}

// stopApp is StopApp of the record's run named run only, any run when run is "".
func (u *UnixUser) stopApp(ctx context.Context, k Key, run string, reason agent.AppStopReason) error {
	unlock, err := u.lockScopeCtx(ctx, k)
	if err != nil {
		return err
	}
	defer unlock()
	rec, has, err := u.records.load(k)
	if err != nil || !has || run != "" && (rec.App == nil || rec.App.Run != run) { // another run since: not this stop's
		return err
	}
	open, killed, err := u.endApp(ctx, rec, reason, true)
	switch {
	case err != nil:
		return err
	case killed:
		return errors.New("the app's launcher was killed before it confirmed its processes gone; the host's admin checks them")
	case open:
		return errors.New("the app's launcher, an earlier runner's, still runs")
	}
	return nil
}

// StopAppRuns takes the server's word on its runs: one still running is asked to stop, without waiting, and one the
// heartbeat it answers reported ended (ended) is confirmed, and no longer reported. A run whose record another
// operation holds is asked again at the next heartbeat.
func (u *UnixUser) StopAppRuns(ctx context.Context, stops []agent.AppStop, ended []string) error {
	if u.records == nil || len(stops) == 0 {
		return nil
	}
	all, err := u.records.list()
	if err != nil {
		return err
	}
	var errs []error
	for _, s := range stops {
		if !s.Reason.Valid() {
			continue
		}
		i := slices.IndexFunc(all, func(r *Record) bool { return r.appRun(s.Run) != nil })
		if i < 0 {
			continue
		}
		unlock, ok := u.tryLockScope(all[i].Key)
		if !ok {
			continue
		}
		rec, has, err := u.records.load(all[i].Key)
		var a *AppRun
		if has {
			a = rec.appRun(s.Run)
		}
		switch {
		case err != nil:
			errs = append(errs, err)
		case a == nil:
		case appActive(a):
			_, _, err = u.endApp(ctx, rec, s.Reason, false)
			errs = append(errs, err)
		case slices.Contains(ended, s.Run) && !a.Confirmed:
			a.Confirmed = true
			errs = append(errs, u.records.save(rec))
		}
		unlock()
	}
	return errors.Join(errs...)
}

// AppReports are the host's app runs, the agents' with their state and ports, ended ones until the server confirms
// them, and the ports the processes of terminal windows listen on.
func (u *UnixUser) AppReports(ctx context.Context) ([]agent.AppReport, error) {
	if !u.PreviewsAvailable() {
		return nil, nil
	}
	all, err := u.records.list()
	if err != nil {
		return nil, err
	}
	u.apps.mu.Lock()
	reserved := slices.Clone(u.apps.reserved)
	ports := func(found []int) []int {
		found = slices.DeleteFunc(slices.Clone(found), func(p int) bool { return slices.Contains(reserved, p) })
		return found[:min(len(found), agent.MaxAppPorts)]
	}
	terminals := maps.Clone(u.apps.terminals)
	launching := maps.Clone(u.apps.launching)
	u.apps.mu.Unlock()
	var reports []agent.AppReport
	for _, rec := range all {
		for _, a := range rec.appRuns() {
			if a.Confirmed {
				continue
			}
			r := agent.AppReport{Run: a.Run, Person: rec.Person, Repo: rec.Repo, Kind: rec.Kind, Task: a.Task, Source: agent.AppSourceAgent, State: a.State, Status: a.Status, Reason: a.Reason, Ended: a.Ended}
			switch p := u.proc(rec.Key, a.Run); {
			case !appActive(a), launching[rec.Key] == a.Run:
			case p != nil:
				p.mu.Lock()
				r.State, r.Ports = p.state, ports(p.ports)
				p.mu.Unlock()
			default:
				if now, has, err := u.records.load(rec.Key); err == nil && has { // it may have ended since the list
					if b := now.appRun(a.Run); b != nil && !appActive(b) {
						r.State, r.Status, r.Reason, r.Ended = b.State, b.Status, b.Reason, b.Ended
						break
					}
				}
				r.State = agent.AppStopping // its launcher went with an earlier runner: settled at the next drain or start
			}
			reports = append(reports, r)
		}
		t := terminals[rec.OSUser]
		window, err := terminalWindowName(rec.Key)
		if rec.Terminal == nil || t == nil || t.uid != rec.UID || err != nil || !(agent.TerminalWindowReport{Person: rec.Person, Repo: rec.Repo, Kind: rec.Kind, Task: rec.Task}).Valid() {
			continue
		}
		i := slices.IndexFunc(t.windows, func(w TerminalPorts) bool {
			return w.Repo == rec.Repo && w.Window == window && w.Exec == rec.Terminal.Exec
		})
		if i < 0 {
			continue
		}
		if p := ports(t.windows[i].Ports); len(p) > 0 {
			reports = append(reports, agent.AppReport{Person: rec.Person, Repo: rec.Repo, Kind: rec.Kind, Task: rec.Task, Source: agent.AppSourceTerminal, State: agent.AppRunning, Ports: p, Window: rec.Terminal.Exec})
		}
	}
	slices.SortFunc(reports, func(a, b agent.AppReport) int {
		return cmp.Or(cmp.Compare(a.Person, b.Person), cmp.Compare(a.Repo, b.Repo), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Task, b.Task), strings.Compare(string(a.Source), string(b.Source)))
	})
	return reports, nil
}

// limitedBuffer keeps the first n bytes written to it.
type limitedBuffer struct {
	mu sync.Mutex
	b  *bytes.Buffer
	n  int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if room := l.n - l.b.Len(); room > 0 {
		l.b.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

var _ io.Writer = (*limitedBuffer)(nil)

// removeRecord forgets a workspace's record, and first its ended apps' output, which goes with it. That removal is
// best effort: an account that is gone took the files along.
func (u *UnixUser) removeRecord(ctx context.Context, key Key) error {
	if rec, has, err := u.records.load(key); err == nil && has {
		for _, a := range rec.appRuns() {
			if !appActive(a) {
				_ = u.forgetRun(ctx, rec, a)
			}
		}
	}
	return u.records.remove(key)
}

// reconcileApp settles, at the runner's start, an app the record says may still run: its launcher went with the
// runner before.
func (u *UnixUser) reconcileApp(ctx context.Context, key Key) error {
	rec, has, err := u.records.load(key)
	if err != nil || !has || !appActive(rec.App) {
		return err
	}
	_, _, err = u.settleApp(ctx, rec, hostStopped)
	return err
}
