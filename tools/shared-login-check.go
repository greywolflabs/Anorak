// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// shared-login-check runs engine sessions side by side on the agent host account's own Claude Code and Codex logins
// while forcing a token refresh, to show whether two turns of one account can share a login
//. It runs on the host as its account, with the built-in host
// stopped (tools/shared-login-check.sh), and prints outcomes only, never a token.
//
//	go build -o shared-login-check tools/shared-login-check.go
//	shared-login-check [-expiry] /etc/anorak/agent-runner-sandbox.json
//
// With -expiry it only says when each stored access token expires, so a run can follow a natural refresh.

//go:build ignore

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"gitea.dev/modules/anorak/runner/claude"
	"gitea.dev/modules/anorak/runner/codex"
)

const (
	rounds  = 3
	askWait = 3 * time.Minute
	prompt  = "Reply with the single word ok."
)

type sandboxConfig struct {
	Mode      string            `json:"mode"`
	Users     map[string]string `json:"users"`
	Path      string            `json:"path"`
	Engines   map[string]string `json:"engines"`
	EngineEnv map[string]string `json:"engine_env"`
}

// session is one engine process that answers prompts one after another, as a turn's does.
type session interface {
	ask(ctx context.Context) error
	close()
}

// engine is how the check opens sessions on one engine and reads its login.
type engine struct {
	name    string
	program string
	env     []string
	tmp     string
	creds   string                          // the file the login lives in
	lock    string                          // the file the engine locks while it writes the login, if it does
	tokens  func(doc map[string]any) string // the stored tokens, joined, for a hash
	expiry  string                          // the field of the login that says when to refresh: a path of keys, dot-separated
	// expired is a value of the expiry that makes the engine refresh
	expired func(doc map[string]any) (any, error)
	// before and forced are the round's tokens' hashes before it and right after it forced the refresh
	before, forced string
	notShown       string // why the round showed nothing although every run answered
	// expiresAt is when the stored access token expires, as the engine reads it, if the login says
	expiresAt func(doc map[string]any) (time.Time, bool)
	open      func(ctx context.Context) (session, error)
	// signedIn says whether the engine's own sign-in check says the account is signed in
	signedIn func(ctx context.Context) bool
	// configParses says whether the engine's own config, which every one of its processes writes, still reads
	configParses func() bool
}

func main() {
	os.Exit(run())
}

func run() int {
	args := os.Args[1:]
	expiryOnly := len(args) == 2 && args[0] == "-expiry"
	if expiryOnly {
		args = args[1:]
	}
	if len(args) != 1 {
		return fail("usage: shared-login-check [-expiry] <agent-runner-sandbox.json>")
	}
	raw, err := os.ReadFile(args[0])
	if err != nil {
		return fail("read the sandbox config: %v", err)
	}
	var cfg sandboxConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fail("the sandbox config: %v", err)
	}
	me, err := user.Current()
	if err != nil {
		return fail("who runs this: %v", err)
	}
	account := ""
	for _, u := range cfg.Users {
		account = u
	}
	if cfg.Mode != "account" || len(cfg.Users) != 1 || account != me.Username {
		return fail("the check runs only on a host in the account mode, as its account (%q), not as %q", account, me.Username)
	}
	tmp, err := os.MkdirTemp("", "shared-login-check-")
	if err != nil {
		return fail("a folder of its own: %v", err)
	}
	defer os.RemoveAll(tmp)
	env := []string{"HOME=" + me.HomeDir, "USER=" + me.Username, "LOGNAME=" + me.Username, "PATH=" + cfg.Path, "LANG=C.UTF-8", "GIT_TERMINAL_PROMPT=0"}
	for k, v := range cfg.EngineEnv {
		env = append(env, k+"="+v)
	}
	dir := func(key, def string) string {
		if d := cfg.EngineEnv[key]; d != "" {
			return d
		}
		return filepath.Join(me.HomeDir, def)
	}

	// a stop ends the sessions and the round still puts the expiry back
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stop()
	ran, failed := 0, false
	for _, e := range []*engine{
		claudeEngine(cfg.Engines["claude"], env, tmp, dir("CLAUDE_CONFIG_DIR", ".claude"), me.HomeDir),
		codexEngine(cfg.Engines["codex"], env, tmp, dir("CODEX_HOME", ".codex")),
	} {
		if expiryOnly {
			if e.program != "" {
				version, _ := e.output(ctx, "--version")
				fmt.Printf("%s: %s\n", e.name, strings.TrimSpace(string(version)))
				e.printExpiry()
			}
			continue
		}
		n, ok := check(ctx, e)
		ran += n
		failed = failed || !ok
	}
	switch {
	case expiryOnly:
		return 0
	case ctx.Err() != nil:
		fmt.Println("stopped before the end")
		return 1
	case ran == 0:
		fmt.Println("no engine ran a round, so nothing was shown")
		return 1
	case failed:
		return 1
	}
	return 0
}

func fail(format string, args ...any) int {
	fmt.Fprintf(os.Stderr, "shared-login-check: "+format+"\n", args...)
	return 2
}

// check runs both rounds on the engine, each rounds times, and says how many ran and whether every one passed.
func check(ctx context.Context, e *engine) (int, bool) {
	if e.program == "" {
		fmt.Printf("%s: skipped, the host doesn't run it\n", e.name)
		return 0, true
	}
	version, _ := e.output(ctx, "--version")
	fmt.Printf("%s: %s\n", e.name, strings.TrimSpace(string(version)))
	if _, err := os.Stat(e.creds); err != nil {
		fmt.Printf("%s: skipped, its login isn't in a file here\n", e.name)
		return 0, true
	}
	if !e.signedIn(ctx) {
		fmt.Printf("%s: skipped, the account isn't signed in\n", e.name)
		return 0, true
	}
	e.printExpiry()
	ran, ok := 0, true
	for i := range rounds {
		for _, r := range []struct {
			name string
			run  func(context.Context, *engine) []error
		}{
			{"both refresh at once", together},
			{"a running session keeps working after another refreshed", during},
			{"a session that read the login before another refreshed it refreshes after", stale},
		} {
			if ctx.Err() != nil {
				return ran, false
			}
			outcome, stop := e.round(ctx, r.run)
			fmt.Printf("%s: round %d, %s: %s\n", e.name, i+1, r.name, outcome)
			ran++
			ok = ok && (strings.HasPrefix(outcome, "PASS") || strings.HasPrefix(outcome, "NOT SHOWN"))
			if stop {
				return ran, false
			}
		}
	}
	return ran, ok
}

// together forces the refresh and starts two sessions at once, so both find the token due.
func together(ctx context.Context, e *engine) []error {
	if err := e.force(); err != nil {
		return []error{err}
	}
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { errs[i] = e.once(ctx) })
	}
	wg.Wait()
	return errs
}

// during has a session answer once, forces the refresh, lets a second session refresh, then has the first answer
// again: it keeps the tokens it read before in memory, so this shows it neither fails nor puts them back.
func during(ctx context.Context, e *engine) []error {
	s, err := e.open(ctx)
	if err != nil {
		return []error{err}
	}
	defer s.close()
	first := s.ask(ctx)
	if err := e.force(); err != nil {
		return []error{first, err}
	}
	return []error{first, e.once(ctx), s.ask(ctx)}
}

// stale starts a session on the forced login, lets a second session refresh it, then has the first answer, so it must
// take the stored tokens rather than refresh with the refresh token it read. A first session that refreshed while
// starting held nothing stale, which the round says.
func stale(ctx context.Context, e *engine) []error {
	if err := e.force(); err != nil {
		return []error{err}
	}
	s, err := e.open(ctx)
	if err != nil {
		return []error{err}
	}
	defer s.close()
	if b, err := e.read(); err == nil && e.rotated(e.hash(b)) {
		e.notShown = "the first session refreshed while starting, so it held nothing stale"
	}
	return []error{e.once(ctx), s.ask(ctx)}
}

// round runs one round and says how it went, and whether the check must stop for this engine. Unless the tokens
// rotated, it puts the expiry back as it was, so nothing it forced stays.
func (e *engine) round(ctx context.Context, run func(context.Context, *engine) []error) (string, bool) {
	before, err := e.read()
	if err != nil {
		return "FAIL, can't read the login: " + err.Error(), true
	}
	beforeDoc, beforeTokens := e.parse(before)
	if beforeDoc == nil {
		return "FAIL, the login isn't JSON", true
	}
	e.before, e.forced, e.notShown = beforeTokens, beforeTokens, ""
	errs := run(ctx, e)
	afterRuns, _ := e.read()
	_, runTokens := e.parse(afterRuns)
	refreshed := e.rotated(runTokens)
	again := e.once(ctx)
	signedIn := e.signedIn(ctx)

	var problems []string
	for i, err := range errs {
		if err != nil {
			problems = append(problems, fmt.Sprintf("run %d %s", i+1, classify(err)))
		}
	}
	if again != nil {
		problems = append(problems, "the run after "+classify(again))
	}
	if !e.configParses() {
		problems = append(problems, "the engine's config no longer parses")
	}
	now, _ := e.read()
	nowDoc, nowTokens := e.parse(now)
	putBack := ""
	switch {
	case nowDoc == nil: // the engines replace it whole, so the login as it was is the best there is
		putBack = e.writeBack(before)
	case !e.rotated(nowTokens): // nothing rotated: only the forced expiry goes, whatever else changed stays
		putBack = e.putBack(lookup(beforeDoc, e.expiry))
	}
	why := ""
	if putBack != "" {
		problems = append(problems, "putting the expiry back failed: "+putBack)
	}
	if len(problems) > 0 {
		why = " (" + strings.Join(problems, "; ") + ")"
	}
	switch {
	case ctx.Err() != nil:
		return "STOPPED" + why, true
	case !signedIn && !e.rotated(nowTokens):
		return "FAIL, signed out without a refresh; the expiry was put back" + why, true
	case !signedIn:
		return "FAIL, signed out after the tokens rotated: sign in again on Settings → AI → Agents" + why, true
	case len(problems) > 0:
		return "FAIL" + why, false
	case !refreshed && e.rotated(nowTokens):
		return "INCONCLUSIVE, every run answered, but the refresh came only in the run after them" + why, false
	case !refreshed:
		return "INCONCLUSIVE, every run answered but the stored tokens didn't change, so no refresh was shown" + why, false
	case e.notShown != "":
		return "NOT SHOWN, every run answered and the account is still signed in, but " + e.notShown + why, false
	}
	return "PASS, every run answered, the tokens were refreshed and the account is still signed in" + why, false
}

// printExpiry says when the stored access token expires, never the token: a run soon after it lets the engine refresh
// by itself.
func (e *engine) printExpiry() {
	b, err := e.read()
	doc, _ := e.parse(b)
	at, ok := time.Time{}, false
	if err == nil && doc != nil {
		at, ok = e.expiresAt(doc)
	}
	switch {
	case !ok:
		fmt.Printf("%s: can't tell when the stored access token expires\n", e.name)
	case time.Until(at) > 0:
		fmt.Printf("%s: the stored access token expires at %s, in %s\n", e.name, at.UTC().Format(time.RFC3339), time.Until(at).Round(time.Minute))
	default:
		fmt.Printf("%s: the stored access token expired at %s, %s ago\n", e.name, at.UTC().Format(time.RFC3339), time.Since(at).Round(time.Minute))
	}
}

func (e *engine) read() ([]byte, error) {
	return os.ReadFile(e.creds)
}

// parse reads the login, and a hash of its tokens: nil and "" when it isn't JSON.
func (e *engine) parse(b []byte) (map[string]any, string) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var doc map[string]any
	if dec.Decode(&doc) != nil {
		return nil, ""
	}
	return doc, e.hashOf(doc)
}

func (e *engine) hashOf(doc map[string]any) string {
	sum := sha256.Sum256([]byte(e.tokens(doc)))
	return string(sum[:])
}

func (e *engine) hash(b []byte) string {
	_, h := e.parse(b)
	return h
}

// rotated says whether tokens with this hash came from a refresh in the round, not from before it or its forcing.
func (e *engine) rotated(tokens string) bool {
	return tokens != "" && tokens != e.before && tokens != e.forced
}

var errUnchanged = errors.New("left as it is")

// edit sets the login's expiry to what value gives for the login as it is, from one read and under the engine's own
// write lock, so no refresh the engine stores in between is lost. It returns what it wrote.
func (e *engine) edit(value func(doc map[string]any) (any, error)) ([]byte, error) {
	var out []byte
	err := e.locked(func() error {
		b, err := e.read()
		if err != nil {
			return err
		}
		doc, _ := e.parse(b)
		if doc == nil {
			return errors.New("the login isn't JSON")
		}
		v, err := value(doc)
		if err != nil {
			return err
		}
		keys := strings.Split(e.expiry, ".")
		m := doc
		for _, k := range keys[:len(keys)-1] {
			if m, _ = m[k].(map[string]any); m == nil {
				return errors.New("the login has no " + e.expiry)
			}
		}
		if v == nil {
			delete(m, keys[len(keys)-1])
		} else {
			m[keys[len(keys)-1]] = v
		}
		if out, err = json.Marshal(doc); err != nil {
			return err
		}
		return e.writeAtomic(out)
	})
	return out, err
}

// locked runs f holding the lock the engine takes while it writes the login, when it has one.
func (e *engine) locked(f func() error) error {
	if e.lock == "" {
		return f()
	}
	l, err := os.OpenFile(e.lock, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer l.Close()
	if err := syscall.Flock(int(l.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	return f()
}

// force sets the login's expiry to the value that makes the engine refresh and keeps the tokens' hash after it.
func (e *engine) force() error {
	out, err := e.edit(e.expired)
	if err == nil {
		e.forced = e.hash(out)
	}
	return err
}

// putBack sets the expiry back to value unless the tokens rotated meanwhile.
func (e *engine) putBack(value any) string {
	_, err := e.edit(func(doc map[string]any) (any, error) {
		if e.rotated(e.hashOf(doc)) {
			return nil, errUnchanged
		}
		return value, nil
	})
	if err != nil && !errors.Is(err, errUnchanged) {
		return err.Error()
	}
	return ""
}

func (e *engine) writeBack(b []byte) string {
	if err := e.locked(func() error { return e.writeAtomic(b) }); err != nil {
		return err.Error()
	}
	return ""
}

func lookup(doc map[string]any, path string) any {
	var v any = doc
	for _, k := range strings.Split(path, ".") {
		m, _ := v.(map[string]any)
		if v = m[k]; v == nil {
			return nil
		}
	}
	return v
}

// writeAtomic replaces the login file, keeping its mode.
func (e *engine) writeAtomic(b []byte) error {
	st, err := os.Stat(e.creds)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(e.creds), ".shared-login-check-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(st.Mode().Perm()); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), e.creds)
}

// once opens a session, has it answer once, and closes it.
func (e *engine) once(ctx context.Context) error {
	s, err := e.open(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	return s.ask(ctx)
}

// output runs the program for its output, as the host runs it.
func (e *engine) output(ctx context.Context, args ...string) ([]byte, error) {
	cmd := e.command(ctx, e.tmp, args...)
	return cmd.Output()
}

func (e *engine) command(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, e.program, args...)
	cmd.Env, cmd.Dir = e.env, dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // its helpers end with it
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

// process is a session's program, in an empty folder of its own, with its error output kept apart.
type process struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.Reader
	stderr lockedBuffer
	once   sync.Once
	err    error
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (e *engine) start(ctx context.Context, args ...string) (*process, error) {
	dir, err := os.MkdirTemp(e.tmp, e.name+"-")
	if err != nil {
		return nil, err
	}
	p := &process{cmd: e.command(ctx, dir, args...)}
	p.cmd.Stderr = &p.stderr
	if p.stdin, err = p.cmd.StdinPipe(); err != nil {
		return nil, err
	}
	if p.stdout, err = p.cmd.StdoutPipe(); err != nil {
		return nil, err
	}
	return p, p.cmd.Start()
}

// ended is why the program ended on its own: its exit status and what its error output names.
func (p *process) ended(name string) error {
	p.once.Do(func() { p.err = p.cmd.Wait() })
	return fmt.Errorf("%s ended (%v): %s", name, p.err, p.stderr.String())
}

func (p *process) stop() {
	_ = p.stdin.Close()
	_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	p.once.Do(func() { p.err = p.cmd.Wait() })
}

var errorWords = regexp.MustCompile(`(?i)\b(401|403|429|unauthorized|invalid_grant|refresh|expired|rate limit|timeout|deadline exceeded|exit status \d+|signal: \w+)\b`)

// classify names an error by a few words, never what the engine said, which could quote a token.
func classify(err error) string {
	words := errorWords.FindAllString(err.Error(), 4)
	if len(words) == 0 {
		return "failed"
	}
	return "failed (" + strings.ToLower(strings.Join(words, ", ")) + ")"
}

func claudeEngine(program string, env []string, tmp, configDir, home string) *engine {
	e := &engine{name: "claude", program: program, env: env, tmp: tmp, creds: filepath.Join(configDir, ".credentials.json"), expiry: "claudeAiOauth.expiresAt"}
	e.tokens = func(doc map[string]any) string {
		return fmt.Sprint(lookup(doc, "claudeAiOauth.accessToken"), "\x00", lookup(doc, "claudeAiOauth.refreshToken"))
	}
	e.expired = func(map[string]any) (any, error) { return time.Now().Add(-time.Minute).UnixMilli(), nil }
	e.expiresAt = func(doc map[string]any) (time.Time, bool) {
		n, ok := lookup(doc, e.expiry).(json.Number)
		ms, err := n.Int64()
		return time.UnixMilli(ms), ok && err == nil && ms > 0
	}
	e.signedIn = func(ctx context.Context) bool {
		out, _ := e.output(ctx, "auth", "status", "--json")
		var st struct {
			LoggedIn bool `json:"loggedIn"`
		}
		return json.Unmarshal(out, &st) == nil && st.LoggedIn
	}
	e.open = func(ctx context.Context) (session, error) {
		p, err := e.start(ctx, "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
			"--no-session-persistence", "--strict-mcp-config", "--tools", "", "--settings", `{"disableAllHooks":true}`)
		if err != nil {
			return nil, err
		}
		conn := claude.NewConn(p.stdin, p.stdout, claude.Handler{})
		s := &claudeSession{p: p, conn: conn}
		initCtx, cancel := context.WithTimeout(ctx, askWait)
		defer cancel()
		if _, err := conn.InitializeRaw(initCtx, nil); err != nil {
			s.close()
			return nil, err
		}
		return s, nil
	}
	e.configParses = func() bool {
		path := filepath.Join(home, ".claude.json")
		if d := filepath.Dir(e.creds); d != filepath.Join(home, ".claude") {
			path = filepath.Join(d, ".claude.json")
		}
		b, err := os.ReadFile(path)
		return errors.Is(err, os.ErrNotExist) || err == nil && json.Valid(b)
	}
	return e
}

type claudeSession struct {
	p    *process
	conn *claude.Conn
}

func (s *claudeSession) ask(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, askWait)
	defer cancel()
	if err := s.conn.SendUser(ctx, prompt); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case m, ok := <-s.conn.Messages():
			if !ok {
				return s.p.ended("claude")
			}
			if m.Type != "result" {
				continue
			}
			var r claude.Result
			if err := json.Unmarshal(m.Raw, &r); err != nil {
				return err
			}
			if r.IsError || r.Subtype != "success" {
				return fmt.Errorf("claude's turn ended %s (api status %d): %s", r.Subtype, r.APIErrorStatus, strings.Join(r.Errors, "; "))
			}
			return nil
		}
	}
}

func (s *claudeSession) close() {
	_ = s.conn.Close()
	s.p.stop()
}

func codexEngine(program string, env []string, tmp, home string) *engine {
	e := &engine{name: "codex", program: program, env: env, tmp: tmp, creds: filepath.Join(home, "auth.json"), lock: filepath.Join(home, "auth.lock"), expiry: "tokens.access_token"}
	e.tokens = func(doc map[string]any) string {
		return fmt.Sprint(lookup(doc, "tokens.access_token"), "\x00", lookup(doc, "tokens.refresh_token"))
	}
	// Codex refreshes once the access token's own exp is 5 minutes away, reading it without checking the signature,
	// so the forced token is the stored one with an exp in the past; last_refresh counts only without an exp
	e.expired = func(doc map[string]any) (any, error) {
		token, _ := lookup(doc, e.expiry).(string)
		parts := strings.Split(token, ".")
		claims, ok := jwtClaims(token)
		if !ok {
			return nil, errors.New("the stored access token has no exp to move")
		}
		claims["exp"] = time.Now().Add(-time.Minute).Unix()
		payload, err := json.Marshal(claims)
		if err != nil {
			return nil, err
		}
		return parts[0] + "." + base64.RawURLEncoding.EncodeToString(payload) + "." + parts[2], nil
	}
	e.expiresAt = func(doc map[string]any) (time.Time, bool) {
		token, _ := lookup(doc, e.expiry).(string)
		claims, ok := jwtClaims(token)
		if !ok {
			return time.Time{}, false
		}
		exp, err := claims["exp"].(json.Number).Int64()
		return time.Unix(exp, 0), err == nil
	}
	e.signedIn = func(ctx context.Context) bool {
		out, err := e.command(ctx, e.tmp, "login", "status").CombinedOutput() // it answers on its error output
		return err == nil && strings.Contains(string(out), "Logged in using")
	}
	e.open = func(ctx context.Context) (session, error) {
		p, err := e.start(ctx, "app-server")
		if err != nil {
			return nil, err
		}
		conn := codex.NewConn(p.stdin, p.stdout, nil)
		s := &codexSession{p: p, conn: conn}
		initCtx, cancel := context.WithTimeout(ctx, askWait)
		defer cancel()
		var init codex.InitializeResult
		var thread codex.ThreadResult
		err = conn.Call(initCtx, codex.MethodInitialize, &codex.InitializeParams{ClientInfo: codex.ClientInfo{Name: "Anorak", Version: "check"}}, &init)
		if err == nil {
			err = conn.Notify(initCtx, codex.MethodInitialized)
		}
		if err == nil {
			err = conn.Call(initCtx, codex.MethodThreadStart, &codex.ThreadParams{Ephemeral: true}, &thread)
		}
		if err != nil {
			s.close()
			return nil, err
		}
		s.thread = thread.Thread.ID
		return s, nil
	}
	e.configParses = func() bool { return true }
	return e
}

type codexSession struct {
	p      *process
	conn   *codex.Conn
	thread string
}

func (s *codexSession) ask(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, askWait)
	defer cancel()
	var started json.RawMessage
	if err := s.conn.Call(ctx, codex.MethodTurnStart, &codex.TurnStartParams{ThreadID: s.thread, Input: []codex.UserInput{{Type: "text", Text: prompt}}}, &started); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case n, ok := <-s.conn.Notifications():
			if !ok {
				return s.p.ended("codex")
			}
			if n.Method != codex.NotifyTurnCompleted {
				continue
			}
			var t codex.TurnNotification
			if err := json.Unmarshal(n.Params, &t); err != nil {
				return err
			}
			if t.Turn.Status != codex.TurnCompleted {
				reason := ""
				if t.Turn.Error != nil {
					reason = t.Turn.Error.Message
				}
				return fmt.Errorf("codex's turn ended %s: %s", t.Turn.Status, reason)
			}
			return nil
		}
	}
}

func (s *codexSession) close() {
	_ = s.conn.Close()
	s.p.stop()
}

// jwtClaims reads a JWT's claims, without checking it, when it has a positive exp.
func jwtClaims(token string) (map[string]any, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	var claims map[string]any
	if dec.Decode(&claims) != nil {
		return nil, false
	}
	exp, ok := claims["exp"].(json.Number)
	n, err := exp.Int64()
	return claims, ok && err == nil && n > 0
}
