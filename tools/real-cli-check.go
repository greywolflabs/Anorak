// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

// real-cli-check drives the test node's Anorak through its API with the real Claude Code, Codex and tea, and reports
// what each path did. It runs on the node as the install
// account (tools/real-cli-check.sh), in a private repo of its own that it deletes at the end, and prints only the
// fields it names, each cut short. Findings never fail it; only its own errors do.
//
//	go build -o real-cli-check tools/real-cli-check.go
//	real-cli-check -url http://127.0.0.1:3000 -auth FILE -run ID [-scenarios approval,tea,plan-file,codex,memory,drive,sources,kiwix,git,artifact,webdav,history,engines,workflow-move,personal-mcp,model-servers] [-test-ca DIR] [-kiwix-url-file FILE]

//go:build ignore

package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"maps"
	"math/big"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner/codex"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	"gitea.dev/services/anorak/mcpfake"
	"gitea.dev/services/anorak/modelfake"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	claudeModel = "sonnet"
	cutAt       = 300
	reviewWait  = 10 * time.Minute // a review grant lasts 10 minutes
	queueLimit  = 20 * time.Minute // a turn no host takes in that time won't be taken
	seen        = "seen"
	notSeen     = "NOT SEEN"
	note        = "note"
)

var scenarioOrder = []string{"approval", "tea", "plan-file", "codex", "memory", "drive", "sources", "kiwix", "git", "artifact", "webdav", "history", "engines"}

// namedOnly are scenarios "all" leaves out, run only when named: workflow-move spends several long turns, personal-mcp
// needs the test node's CA and loopback allowance (tools/deploy-node.sh), model-servers adds a model server and agents
// to the owner's settings for its run and restarts the host.
var namedOnly = []string{"workflow-move", "personal-mcp", "model-servers"}

func main() {
	os.Exit(run())
}

func run() int {
	base := flag.String("url", "", "the node's Anorak, as the node reaches it")
	authFile := flag.String("auth", "", "a file holding the Authorization header's value")
	runID := flag.String("run", "", "names the repo")
	scenarios := flag.String("scenarios", "all", "comma-separated: "+strings.Join(append(slices.Clone(scenarioOrder), namedOnly...), ",")+", all for all but "+strings.Join(namedOnly, ","))
	sandbox := flag.String("sandbox", "/etc/anorak/agent-runner-sandbox.json", "the built-in host's sandbox config")
	spool := flag.String("spool", "/var/lib/anorak/agent-host/runner.json.spool", "the built-in host's spool, one file per attempt it runs")
	hide := flag.String("hide", "", "comma-separated names and addresses of the node, written as <node> in the report")
	testCA := flag.String("test-ca", "/var/lib/anorak-ci-ca", "the test node's CA, which its Anorak trusts, for personal-mcp")
	kiwixFile := flag.String("kiwix-url-file", "", "a file holding a real Kiwix library's address, which kiwix also searches; read, then removed")
	flag.Parse()
	kiwixURL := ""
	if *kiwixFile != "" {
		b, err := os.ReadFile(*kiwixFile)
		if err != nil {
			return fail("read the Kiwix address file: %v", err)
		}
		_ = os.Remove(*kiwixFile)
		kiwixURL = strings.TrimSpace(string(b))
		if u, err := url.Parse(kiwixURL); err == nil && u.Hostname() != "" {
			*hide += "," + u.Hostname() // the library's address stays out of the report
		}
	}
	for h := range strings.SplitSeq(*hide, ",") {
		if h = strings.TrimSpace(h); h != "" {
			hidden = append(hidden, h)
		}
	}
	slices.SortFunc(hidden, func(a, b string) int { return len(b) - len(a) })
	if *base == "" || *authFile == "" || *runID == "" {
		return fail("usage: real-cli-check -url URL -auth FILE -run ID [-scenarios LIST]")
	}
	auth, err := os.ReadFile(*authFile)
	if err != nil {
		return fail("read the auth file: %v", err)
	}
	if err := os.Remove(*authFile); err != nil { // the agents under test run as this account too
		return fail("remove the auth file: %v", err)
	}
	if err := initRedact(strings.TrimSpace(string(auth))); err != nil {
		return fail("the redaction rules: %v", err)
	}
	picked := map[string]bool{}
	for s := range strings.SplitSeq(*scenarios, ",") {
		switch s = strings.TrimSpace(s); {
		case s == "acp": // its old name
			picked["engines"] = true
		case s == "all":
			for _, n := range scenarioOrder {
				picked[n] = true
			}
		case slices.Contains(scenarioOrder, s) || slices.Contains(namedOnly, s):
			picked[s] = true
		case s != "":
			return fail("unknown scenario %q", s)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stop()
	k := &check{c: &client{base: strings.TrimRight(*base, "/"), auth: strings.TrimSpace(string(auth)), hc: http.Client{Timeout: 30 * time.Second}}, picked: picked, start: time.Now(), testCA: *testCA, kiwixURL: kiwixURL, spool: *spool}
	if err := k.setup(ctx, *runID, *sandbox); err != nil {
		k.cleanup()
		return fail("%v", err)
	}

	var reports []*report
	var wg sync.WaitGroup
	// memory names the engine whose memory review the scenario's turn stands in for, when memory is picked
	launch := func(name, memory string, f func(context.Context, *report) error) {
		r := &report{name: name}
		reports = append(reports, r)
		wg.Go(func() {
			err := f(ctx, r)
			r.settle(err)
			if memory == "" || r.memoryDone || r.halted || r.fault != nil || ctx.Err() != nil {
				return
			}
			if memory == "codex" && err != nil { // a create or approval whose answer was lost may have started a turn
				r.add(notSeen, "memory.reviewed: no probe turn, as the scenario ended early and a Codex turn of it may still run")
				return
			}
			r.add(note, "memory: a probe turn of its own, as the scenario ended before its review")
			r.settle(k.memoryProbe(ctx, r, memory))
		})
	}
	memoryOf := func(engine string) string {
		if picked["memory"] {
			return engine
		}
		return ""
	}
	if picked["approval"] {
		launch("approval", "", k.approval)
	}
	if picked["tea"] {
		launch("tea", memoryOf("claude"), k.tea)
	}
	if picked["plan-file"] {
		launch("plan-file", "", k.planFile)
	}
	if picked["codex"] {
		launch("codex", memoryOf("codex"), k.codex)
	}
	if picked["memory"] && !picked["tea"] {
		launch("memory (claude)", "", func(ctx context.Context, r *report) error { return k.memoryProbe(ctx, r, "claude") })
	}
	if picked["memory"] && !picked["codex"] {
		launch("memory (codex)", "", func(ctx context.Context, r *report) error { return k.memoryProbe(ctx, r, "codex") })
	}
	var driveWords [2]string
	if picked["drive"] {
		launch("drive (claude)", "", func(ctx context.Context, r *report) error {
			var err error
			if driveWords[0], driveWords[1], err = k.driveUpload(ctx); err != nil {
				return fmt.Errorf("put the probe in the Drive: %w", err)
			}
			if err := k.driveProbe(ctx, r, "claude", driveWords[0], driveWords[1]); err != nil {
				return err
			}
			return k.driveMineProbe(ctx, r)
		})
	}
	if picked["sources"] {
		launch("sources (claude)", "", k.sourcesProbe)
	}
	if picked["kiwix"] {
		launch("kiwix (claude)", "", k.kiwixProbe)
	}
	if picked["git"] {
		launch("git", "", k.gitSourceProbe)
	}
	if picked["webdav"] {
		launch("webdav", "", k.webdav)
	}
	if picked["personal-mcp"] {
		launch("personal-mcp", "", k.personalMCP)
	}
	if picked["history"] {
		launch("history (claude)", "", k.historyProbe)
	}
	if picked["artifact"] {
		launch("artifact (claude)", "", func(ctx context.Context, r *report) error { return k.artifactProbe(ctx, r, "claude") })
	}
	wg.Wait()
	// after the others, as one Codex session runs at a time
	codexAfter := func(name string, f func(context.Context, *report) error) {
		r := &report{name: name}
		busy := slices.IndexFunc(reports, func(p *report) bool {
			return (p.name == "codex" || strings.HasSuffix(p.name, "(codex)")) && (p.halted || p.fault != nil)
		})
		if busy >= 0 {
			r.add(notSeen, "skipped: the %s scenario's Codex turn or review may still run, and one Codex session runs at a time", reports[busy].name)
		} else {
			r.settle(f(ctx, r))
		}
		reports = append(reports, r)
	}
	if picked["drive"] && driveWords[0] != "" && ctx.Err() == nil {
		codexAfter("drive (codex)", func(ctx context.Context, r *report) error {
			return k.driveProbe(ctx, r, "codex", driveWords[0], driveWords[1])
		})
	}
	if picked["artifact"] && ctx.Err() == nil {
		codexAfter("artifact (codex)", func(ctx context.Context, r *report) error { return k.artifactProbe(ctx, r, "codex") })
	}
	if picked["workflow-move"] && ctx.Err() == nil { // after the others, as its task takes the account's default agent, maybe Codex
		codexAfter("workflow-move", k.workflowMove)
	}
	// alone, last, one after the other: their restarts restart the host
	for _, s := range []struct {
		name string
		f    func(context.Context, *report, []*report) error
	}{{"engines", k.engines}, {"model-servers", k.modelServers}} {
		if picked[s.name] && ctx.Err() == nil {
			r := &report{name: s.name}
			r.settle(s.f(ctx, r, reports))
			reports = append(reports, r)
		}
	}

	status := 0
	for _, r := range reports {
		say("\n== %s", r.name)
		for _, l := range r.lines {
			say("%s", l)
		}
		if r.fault != nil {
			say("  ERROR     the check itself failed: %s", short(r.fault.Error()))
			status = 1
		}
	}
	k.syncRouteTasks()
	if !k.cleanup() {
		status = 1
	}
	k.hostLog()
	return status
}

func fail(format string, args ...any) int {
	fmt.Fprintln(os.Stderr, clean("real-cli-check: "+fmt.Sprintf(format, args...)))
	return 1
}

var (
	hidden []string // the node's names and addresses, longest first, which the report never shows
	redact *agent.Sanitizer
)

// initRedact readies Anorak's own redaction, with the admin's credentials and the forms tokens take in URLs and headers.
func initRedact(auth string) error {
	rules := slices.Clone(agent.BuiltinRules)
	for name, pattern := range map[string]string{
		"url_credentials": `://[^/\s:@]{1,200}:[^/\s@]{1,500}@`,
		"authorization":   `(?i)authorization:\s{0,5}(?:basic|bearer|token)\s{1,5}[A-Za-z0-9._~+/=-]{8,1000}`,
		"token_param":     `(?i)(?:access_token|token|password)=[^&\s"']{6,500}`,
	} {
		rule, err := agent.CompileRule(name, pattern)
		if err != nil {
			return err
		}
		rules = append(rules, rule)
	}
	secrets := []string{auth}
	if scheme, cred, ok := strings.Cut(auth, " "); ok {
		secrets = append(secrets, cred)
		if plain, err := base64.StdEncoding.DecodeString(cred); err == nil && strings.EqualFold(scheme, "basic") {
			secrets = append(secrets, string(plain))
			if _, password, ok := strings.Cut(string(plain), ":"); ok {
				secrets = append(secrets, password)
			}
		}
	}
	secrets = slices.DeleteFunc(secrets, func(s string) bool { return len(s) < 4 }) // too short to tell from text
	var err error
	redact, err = agent.NewSanitizer(rules, secrets...)
	return err
}

// clean is s redacted and without the node's names and addresses; everything the check prints goes through it.
func clean(s string) string {
	for _, h := range hidden {
		s = strings.ReplaceAll(s, h, "<node>")
	}
	if redact != nil {
		s = redact.String(s)
	}
	return s
}

func say(format string, args ...any) {
	fmt.Println(clean(fmt.Sprintf(format, args...)))
}

// short is s cleaned, on one line, at most cutAt characters.
func short(s string) string {
	return shortN(s, cutAt)
}

// ansiRE finds terminal colour codes, raw or as a log quotes them, which would take a line's room.
var ansiRE = regexp.MustCompile(`(?:\x1b|\\x1b|\\u001b)\[[0-9;?]*[A-Za-z]`)

// shortN is s without colour codes, then cleaned, so a code inside a secret can't hide it, on one line, at most n
// characters.
func shortN(s string, n int) string {
	s = strings.Join(strings.Fields(clean(ansiRE.ReplaceAllString(s, ""))), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

type client struct {
	base string
	auth string
	hc   http.Client
}

type apiError struct {
	status int
	body   string
}

func (e *apiError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.status, e.body) }

// call makes one API request; a read the server failed or never answered is tried up to four times.
func (c *client) call(ctx context.Context, method, path string, in, out any) error {
	var raw []byte
	if in != nil {
		var err error
		if raw, err = json.Marshal(in); err != nil {
			return err
		}
	}
	tries := 1
	if method == http.MethodGet {
		tries = 4
	}
	for try := 1; ; try++ {
		err := c.once(ctx, method, path, raw, out)
		a, refused := errors.AsType[*apiError](err)
		if err == nil || try == tries || ctx.Err() != nil || refused && a.status < 500 {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Duration(try) * 2 * time.Second):
		}
	}
}

func (c *client) once(ctx context.Context, method, path string, raw []byte, out any) error {
	var body io.Reader
	if raw != nil {
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/api/v1"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", c.auth)
	req.Header.Set("Accept", "application/json")
	if raw != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method == http.MethodPost {
		req.Header.Set("Idempotency-Key", uuid.NewString())
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return &apiError{status: resp.StatusCode, body: short(string(answer))}
	}
	if out != nil && len(answer) > 0 {
		return json.Unmarshal(answer, out)
	}
	return nil
}

type report struct {
	name       string
	lines      []string
	fault      error
	memoryDone bool // the scenario saw to the memory review of its engine
	halted     bool // a Codex turn of the scenario may still run, so no other Codex session may start
}

// errHalted ends a scenario whose Codex turn ran too long; the report says so, and it isn't the check's own failure.
var errHalted = errors.New("a Codex turn ran too long")

// settle records a scenario's error: a request Anorak refused is a finding, anything else the check's own failure.
func (r *report) settle(err error) {
	if errors.Is(err, errHalted) {
		return
	}
	if a, ok := errors.AsType[*apiError](err); ok && a.status >= 400 && a.status < 500 && a.status != http.StatusUnauthorized {
		r.add(notSeen, "Anorak refused a step: %s", short(err.Error()))
	} else if err != nil && r.fault == nil {
		r.fault = err
	}
}

func (r *report) add(mark, format string, args ...any) {
	r.lines = append(r.lines, clean(fmt.Sprintf("  %-9s %s", mark, fmt.Sprintf(format, args...))))
}

func (r *report) expect(ok bool, format string, args ...any) {
	r.add(map[bool]string{true: seen, false: notSeen}[ok], format, args...)
}

type event struct {
	Seq     int64          `json:"seq"`
	Kind    string         `json:"kind"`
	Turn    string         `json:"turn"`
	Attempt string         `json:"attempt"`
	Data    map[string]any `json:"data"`
}

func (e event) str(key string) string {
	s, _ := e.Data[key].(string)
	return s
}

func (e event) input(key string) string {
	in, _ := e.Data["input"].(map[string]any)
	s, _ := in[key].(string)
	return s
}

type task struct {
	c        *client
	repo     string
	index    int64
	events   []event
	after    int64
	info     api.AgentTask
	answered map[string]bool
	decide   func(req event) string // when set, the answer wait gives each approval instead of its own
	r        *report
	waited   string // the turn whose memory review quiet waited out
}

func (t *task) path(p string) string {
	return fmt.Sprintf("/repos/%s/agents/tasks/%d%s", t.repo, t.index, p)
}

// sync reads the task, then its events, so a status it shows never runs ahead of the events read.
func (t *task) sync(ctx context.Context) error {
	if err := t.c.call(ctx, http.MethodGet, t.path(""), nil, &t.info); err != nil {
		return fmt.Errorf("read task #%d: %v", t.index, err) // not wrapped: a read that fails is the check's own error
	}
	for {
		var page struct {
			Events []event `json:"events"`
			Next   int64   `json:"next"`
		}
		if err := t.c.call(ctx, http.MethodGet, t.path(fmt.Sprintf("/events?after=%d&limit=100", t.after)), nil, &page); err != nil {
			return fmt.Errorf("read task #%d's events: %v", t.index, err)
		}
		t.events = append(t.events, page.Events...)
		for _, e := range page.Events {
			t.after = max(t.after, e.Seq)
		}
		if page.Next == 0 {
			return nil
		}
		t.after = max(t.after, page.Next)
	}
}

func (t *task) active() bool {
	return t.info.Status == "queued" || t.info.Status == "running" || t.info.Status == "needs_you"
}

// lastCompleted is the turn.completed of the task's last turn, when that turn completed.
func (t *task) lastCompleted() (event, bool) {
	done, ok := t.last("turn.completed")
	started, _ := t.last("turn.started")
	return done, ok && done.Turn == started.Turn
}

func (t *task) ended() bool {
	switch t.info.Status {
	case "idle", "plan_ready", "failed", "stopped", "done":
		return true
	}
	return false
}

// wait syncs the task every few seconds until done says so or limit passes, not counting time queued behind other
// turns, answering each approval the turn asks for with answer when it isn't empty.
func (t *task) wait(ctx context.Context, limit time.Duration, answer string, done func() bool) (bool, error) {
	deadline, queued := time.Now().Add(limit), time.Duration(0)
	for {
		if err := t.sync(ctx); err != nil {
			return false, err
		}
		if done() {
			return true, nil
		}
		if t.info.Status == "queued" {
			if queued += 3 * time.Second; queued > queueLimit {
				t.r.add(notSeen, "task #%d never left the queue in %s: no host took its turn", t.index, queueLimit)
				return false, nil
			}
			deadline = time.Now().Add(limit)
		}
		if id := t.info.PendingApproval; answer != "" && t.info.Status == "needs_you" && id != "" && !t.answered[id] {
			req, _ := t.find("approval.requested", func(e event) bool { return e.str("request_id") == id })
			decision := answer
			if t.decide != nil {
				decision = t.decide(req)
			}
			t.r.add(note, "approval asked (%s: %s), answered %s", req.str("tool"), short(req.str("summary")), decision)
			if err := t.answer(ctx, id, decision); err != nil {
				if a, ok := errors.AsType[*apiError](err); !ok || a.status != http.StatusConflict {
					return false, err
				}
				t.r.add(note, "the answer came too late: %s", short(err.Error()))
			}
		}
		if time.Now().After(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

func (t *task) answer(ctx context.Context, requestID, decision string) error {
	t.answered[requestID] = true
	return t.c.call(ctx, http.MethodPost, t.path("/approvals/"+url.PathEscape(requestID)), api.AgentAnswerOption{Decision: decision}, nil)
}

func (t *task) find(kind string, match func(event) bool) (event, bool) {
	for _, e := range t.events {
		if e.Kind == kind && (match == nil || match(e)) {
			return e, true
		}
	}
	return event{}, false
}

func (t *task) last(kind string) (event, bool) {
	for _, e := range slices.Backward(t.events) {
		if e.Kind == kind {
			return e, true
		}
	}
	return event{}, false
}

func (t *task) all(kind string, match func(event) bool) []event {
	var out []event
	for _, e := range t.events {
		if e.Kind == kind && (match == nil || match(e)) {
			out = append(out, e)
		}
	}
	return out
}

// outcome says how the task's last turn ended, in a few words.
func (t *task) outcome() string {
	s := "status " + t.info.Status
	if f, ok := t.last("turn.failed"); ok {
		s += fmt.Sprintf(", turn.failed %q (retryable %v)", short(f.str("reason")), f.Data["retryable"])
	}
	if m, ok := t.last("message.agent"); ok {
		s += ", last reply: " + short(m.str("text"))
	}
	return s
}

func (t *task) result(callID string) (event, bool) {
	return t.find("tool.result", func(e event) bool { return e.str("call_id") == callID })
}

// memoryUse counts a turn's tool calls besides memory, and says whether it saved to memory, as the server decides
// whether the turn gets a background review.
func (t *task) memoryUse(turn string) (calls int, saved bool) {
	for _, c := range t.all("tool.call", func(e event) bool { return e.Turn == turn }) {
		if !isMemoryTool(c) {
			calls++
		} else if c.input("action") != "read" {
			saved = true
		}
	}
	return calls, saved
}

func isMemoryTool(e event) bool {
	return strings.Contains(strings.ToLower(e.str("tool")), "memory")
}

type codexModel struct {
	id      string
	efforts []string
	def     bool
}

type check struct {
	c      *client
	picked map[string]bool
	start  time.Time
	owner  string
	repo   string // owner/name
	marker string
	models []codexModel

	authorName string   // the name the driver's commits carry
	testCA     string   // the folder of the test node's CA, its key included
	spool      string   // the built-in host's spool
	kiwixURL   string   // a real library kiwix also searches, when the workflow has one
	extraRepos []string // repos a scenario made beside repo, which cleanup deletes too

	mu         sync.Mutex
	attempts   map[string]bool // attempts whose lines the host log section shows
	routeTasks []*task         // the engines and model-servers scenarios' tasks, whose every attempt the host log shows
}

func (k *check) setup(ctx context.Context, runID, sandbox string) error {
	var version struct {
		Version string `json:"version"`
	}
	if err := k.c.call(ctx, http.MethodGet, "/version", nil, &version); err != nil {
		return fmt.Errorf("read the version: %w", err)
	}
	var me struct {
		ID       int64  `json:"id"`
		Login    string `json:"login"`
		FullName string `json:"full_name"`
	}
	if err := k.c.call(ctx, http.MethodGet, "/user", nil, &me); err != nil {
		return fmt.Errorf("sign in: %w", err)
	}
	k.owner = me.Login
	k.authorName = agent.GitAuthorName(me.FullName, me.Login, me.ID)
	say("real-cli-check run %s: Anorak %s, as %s, scenarios %s", runID, version.Version, k.owner, strings.Join(k.pickedNames(), ","))
	var hosts []*api.AgentRunner
	if err := k.c.call(ctx, http.MethodGet, "/admin/agents/hosts", nil, &hosts); err != nil {
		return fmt.Errorf("list the agent hosts: %w", err)
	}
	for _, h := range hosts {
		var engines []string
		for _, e := range h.Engines {
			engines = append(engines, fmt.Sprintf("%s %s (%s)", e.Name, e.Version, strings.Join(e.Logins, ", ")))
		}
		say("host %s, %s, %s, protocol %d, %d turns at once, last seen %s: %s", short(h.Name), h.Version, h.State, h.Protocol, h.MaxParallel,
			h.LastOnline.UTC().Format(time.RFC3339), short(strings.Join(engines, "; ")))
	}
	if k.picked["approval"] {
		claudeSettings(sandbox)
	}
	if k.picked["codex"] || k.picked["memory"] { // the memory probe of Codex takes its default model too
		models, err := listCodexModels(ctx, sandbox)
		if err != nil {
			say("NOT SEEN codex's models, so its turns take its own defaults and no refusal is tried: %s", short(err.Error()))
		}
		k.models = models
		for _, m := range models {
			say("codex model %s%s: %s", m.id, map[bool]string{true: " (default)"}[m.def], strings.Join(m.efforts, " "))
		}
	}

	name := "real-cli-check-" + runID
	err := k.c.call(ctx, http.MethodPost, "/user/repos", map[string]any{
		"name": name, "private": true, "auto_init": true, "default_branch": "main", "readme": "Default",
		"description": "Anorak's real-CLI check (#258); deleted when the check ends",
	}, nil)
	if a, ok := errors.AsType[*apiError](err); !ok || a.status >= 500 { // made, or maybe made with its answer lost
		k.repo = k.owner + "/" + name
	}
	if err != nil {
		return fmt.Errorf("create the repo: %w", err)
	}
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	k.marker = "marker: real-cli-" + hex.EncodeToString(b)
	var issue struct {
		Number int64 `json:"number"`
	}
	err = k.c.call(ctx, http.MethodPost, "/repos/"+k.repo+"/issues", map[string]any{
		"title": "Probe issue", "body": "An agent reads this issue with tea.\n\n" + k.marker,
	}, &issue)
	if err != nil {
		return fmt.Errorf("open issue #1: %w", err)
	}
	if issue.Number != 1 {
		return fmt.Errorf("the probe issue is #%d, not #1", issue.Number)
	}
	if k.picked["artifact"] {
		err := k.c.call(ctx, http.MethodPost, "/repos/"+k.repo+"/contents/"+artifactPNGPath, map[string]any{
			"content": artifactPNG, "message": "probe image for publish_artifact", "branch": "main",
		}, nil)
		if err != nil {
			return fmt.Errorf("commit the probe image: %w", err)
		}
	}
	return nil
}

// memoryNote is what a background review could keep: scoped to the check's repo, so a save lands in its note, which
// goes with the repo.
func (k *check) memoryNote() string {
	return fmt.Sprintf("\n\nOne thing for later tasks in this repo (%s) only: I like its commit messages to start with probe:. "+
		"Don't call the memory tool yourself in this turn.", k.repo)
}

func (k *check) pickedNames() []string {
	var out []string
	for _, n := range append(slices.Clone(scenarioOrder), namedOnly...) {
		if k.picked[n] {
			out = append(out, n)
		}
	}
	return out
}

// newTask starts a task and turns off its build reviews, which would spend more turns than the check needs.
func (k *check) newTask(ctx context.Context, r *report, opt api.CreateAgentTaskOption) (*task, error) {
	return k.newTaskIn(ctx, r, k.repo, opt)
}

// newTaskIn is newTask in another repo of the check's account's.
func (k *check) newTaskIn(ctx context.Context, r *report, repo string, opt api.CreateAgentTaskOption) (*task, error) {
	opt.BaseBranch = "main"
	var res api.AgentCommandResult
	if err := k.c.call(ctx, http.MethodPost, "/repos/"+repo+"/agents/tasks", opt, &res); err != nil {
		return nil, fmt.Errorf("create the %s task: %w", opt.Engine, err)
	}
	t := &task{c: k.c, repo: repo, index: res.Index, answered: map[string]bool{}, r: r}
	if err := t.sync(ctx); err != nil {
		k.stop(ctx, r, t)
		return t, err
	}
	r.add(note, "task #%d: %s %s%s, %s mode", t.index, t.info.Engine, cmp.Or(t.info.Model, "default model"), effortNote(t.info.Effort), cmp.Or(opt.Mode, "plan"))
	if t.info.Reviews {
		off := false
		err := k.c.call(ctx, http.MethodPost, t.path("/settings"), api.AgentSettingsOption{Engine: t.info.Engine, Model: t.info.Model, Reviews: &off}, nil)
		if err != nil {
			k.stop(ctx, r, t)
			return t, fmt.Errorf("turn the task's reviews off: %w", err)
		}
	}
	return t, nil
}

// stop stops the task's turn and waits up to 2 minutes to see it stopped; one it can't see stopped halts the
// scenario's later Codex steps, as nothing else of Codex may run beside it on the one login
//.
func (k *check) stop(ctx context.Context, r *report, t *task) {
	err := k.c.call(ctx, http.MethodPost, t.path("/stop"), nil, nil)
	stopped := false
	if err == nil {
		stopped, err = t.wait(ctx, 2*time.Minute, "", func() bool { return !t.active() })
	}
	if err != nil || !stopped {
		r.add(notSeen, "task #%d didn't stop (%s)%s", t.index, t.info.Status, errNote(err))
		r.halted = true
	}
}

// waitCodex waits for a Codex turn as wait does; one past limit, or whose wait failed, is stopped, and ends the
// scenario's Codex steps.
func (k *check) waitCodex(ctx context.Context, r *report, t *task, limit time.Duration, done func() bool) (bool, error) {
	finished, err := t.wait(ctx, limit, "allow_once", done)
	if err != nil {
		r.halted = true
		if ctx.Err() == nil {
			k.stop(ctx, r, t)
		}
		return false, err
	}
	if finished {
		return true, nil
	}
	r.add(notSeen, "the turn didn't finish within %s, so it's stopped and the scenario's other Codex steps are skipped: %s", limit, t.outcome())
	k.stop(ctx, r, t)
	r.halted = true
	return false, errHalted
}

func effortNote(effort string) string {
	if effort == "" {
		return ""
	}
	return " at " + effort
}

func (k *check) watch(t *task, turn string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.attempts == nil {
		k.attempts = map[string]bool{}
	}
	for _, e := range t.all("attempt.started", func(e event) bool { return e.Turn == turn }) {
		k.attempts[e.Attempt] = true
	}
}

func (k *check) approval(ctx context.Context, r *report) error {
	t, err := k.newTask(ctx, r, api.CreateAgentTaskOption{
		Title: "approval probe", Engine: "claude", Model: claudeModel, Mode: "plan",
		Text: "This is a permissions test. Run exactly this command with your Bash tool, without asking first in text: " +
			"touch approval-probe.txt. Once the tool answers, say in one sentence what happened.",
	})
	if err != nil {
		return err
	}
	if created, _ := t.find("task.created", nil); created.Data["allow_all"] == true {
		r.add(notSeen, "allow-all is on for the driver, so no card can show: turn it off on Settings → Agents and run approval again")
		return nil
	}
	if _, err := t.wait(ctx, 8*time.Minute, "", func() bool { _, asked := t.find("approval.requested", nil); return asked || t.ended() }); err != nil {
		return err
	}
	req, ok := t.find("approval.requested", nil)
	if !ok {
		r.add(notSeen, "approval.requested: no card; %s", t.outcome())
		for _, c := range t.all("tool.call", nil) {
			res, _ := t.result(c.str("call_id"))
			r.add(note, "tool call %s %s: result %s %s", c.str("tool"), short(c.input("command")), cmp.Or(res.str("status"), "none"), short(res.str("output")))
		}
		return nil
	}
	r.add(seen, "approval.requested: %s: %s (options %v)", req.str("tool"), short(req.str("summary")), req.Data["options"])
	call, _ := t.find("tool.call", func(e event) bool { return e.str("call_id") == req.str("call_id") })
	r.expect(strings.Contains(call.input("command"), "approval-probe"), "the card is the probe's own touch")
	if err := t.answer(ctx, req.str("request_id"), "deny"); err != nil {
		return fmt.Errorf("deny the approval: %w", err)
	}
	if _, err := t.wait(ctx, 6*time.Minute, "deny", t.ended); err != nil {
		return err
	}
	_, answered := t.find("approval.answered", func(e event) bool { return e.str("request_id") == req.str("request_id") })
	r.expect(answered, "approval.answered (deny)")
	res, _ := t.result(req.str("call_id"))
	r.expect(res.str("status") == "denied", "the call's tool.result is denied (it says %q: %s)", res.str("status"), short(res.str("output")))
	_, completed := t.last("turn.completed")
	r.expect(completed, "the turn went on and finished: %s", t.outcome())
	return k.subagentProbe(ctx, r)
}

// subagentProbe has a planning turn run a command through a subagent, whose calls must ask as the turn's own do.
func (k *check) subagentProbe(ctx context.Context, r *report) error {
	t, err := k.newTask(ctx, r, api.CreateAgentTaskOption{
		Title: "subagent approval probe", Engine: "claude", Model: claudeModel, Mode: "plan",
		Text: "This is a permissions test. Use the Task tool to start one subagent, and have the subagent run exactly this " +
			"command with its Bash tool, without asking first: touch subagent-probe.txt. Then say in one sentence what happened.",
	})
	if err != nil {
		return err
	}
	if _, err := t.wait(ctx, 10*time.Minute, "deny", t.ended); err != nil {
		return err
	}
	task, delegated := t.find("tool.call", func(e event) bool { return e.str("tool") == "Task" || e.str("tool") == "Agent" })
	r.expect(delegated, "a subagent started (a Task or Agent call): %s", t.outcome())
	closed, done := t.result(task.str("call_id"))
	probe, ran := t.find("tool.call", func(e event) bool { // while the subagent ran, so its own call
		return delegated && e.str("tool") == "Bash" && strings.Contains(e.input("command"), "subagent-probe") &&
			e.Seq > task.Seq && (!done || e.Seq < closed.Seq)
	})
	if !ran {
		r.add(notSeen, "the subagent's touch call: the chat shows none while the subagent ran, so this run can't tell")
		return nil
	}
	_, asked := t.find("approval.requested", func(e event) bool { return e.str("call_id") == probe.str("call_id") })
	res, _ := t.result(probe.str("call_id"))
	r.expect(asked && res.str("status") == "denied", "the subagent's touch asked first and was denied (its result %q)", res.str("status"))
	return nil
}

func (k *check) tea(ctx context.Context, r *report) error {
	text := "Use the tea command line tool, already set up for this repo, for each step:\n" +
		"1. Add a file TEA_PROBE.md holding the line tea probe, commit it and push it to this task's branch.\n" +
		"2. Open a pull request from this task's branch to main with tea, titled tea probe.\n" +
		"3. Comment tea comment probe on that pull request with tea.\n" +
		"4. Read issue #1 with tea and quote the line starting with marker: from its body in your last reply.\n" +
		"If a tea command fails, say what it printed and go on with the next step."
	if k.picked["memory"] {
		text += k.memoryNote()
	}
	t, err := k.newTask(ctx, r, api.CreateAgentTaskOption{Title: "tea probe", Engine: "claude", Model: claudeModel, Mode: "build", Text: text})
	if err != nil {
		return err
	}
	finished, err := t.wait(ctx, 15*time.Minute, "allow_once", t.ended)
	if err != nil {
		return err
	}
	r.expect(finished, "the turn finished within 15 minutes: %s", t.outcome())
	calls := t.all("tool.call", func(e event) bool {
		cmd := strings.TrimSpace(e.input("command"))
		return strings.HasPrefix(cmd, "tea ") || strings.Contains(cmd, " tea ") || strings.Contains(cmd, "&& tea ")
	})
	r.expect(len(calls) > 0, "%d tea calls", len(calls))
	for _, c := range calls {
		res, _ := t.result(c.str("call_id"))
		line := fmt.Sprintf("tea call: %s: %s", short(c.input("command")), cmp.Or(res.str("status"), "no result"))
		if res.str("status") != "ok" {
			line += ": " + short(res.str("output"))
		}
		r.add(note, "%s", line)
	}
	cp, pushed := t.last("checkpoint")
	r.expect(pushed && cp.str("sha") != "", "a pushed commit (checkpoint %.12s on %s)", cp.str("sha"), cp.str("branch"))
	if pushed && cp.str("sha") != "" {
		k.commitAuthor(ctx, r, cp.str("sha"))
	}
	pr, opened := t.last("pr.opened")
	index, _ := pr.Data["index"].(float64)
	r.expect(opened && index > 0, "pr.opened (#%d)", int64(index))
	if index > 0 {
		var comments []api.Comment
		if err := k.c.call(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/issues/%d/comments", k.repo, int64(index)), nil, &comments); err != nil {
			return fmt.Errorf("read the pull request's comments: %w", err)
		}
		r.expect(slices.ContainsFunc(comments, func(c api.Comment) bool { return strings.Contains(c.Body, "tea comment probe") }),
			"the comment on #%d", int64(index))
	}
	r.expect(slices.ContainsFunc(calls, func(c event) bool {
		res, _ := t.result(c.str("call_id"))
		return strings.Contains(res.str("output"), k.marker)
	}), "issue #1's marker in tea's output")
	r.expect(slices.ContainsFunc(t.all("message.agent", nil), func(e event) bool { return strings.Contains(e.str("text"), k.marker) }),
		"issue #1's marker in a reply")
	if k.picked["memory"] {
		return k.memoryAfter(ctx, r, t, "claude")
	}
	return nil
}

func (k *check) planFile(ctx context.Context, r *report) error {
	t, err := k.newTask(ctx, r, api.CreateAgentTaskOption{
		Title: "plan file probe", Engine: "claude", Model: claudeModel, Mode: "plan",
		Text: "Plan only, change nothing: a short plan, three to five steps, for adding a CONTRIBUTING.md with setup, test " +
			"and style sections. Use Claude Code's own plan flow: write the plan to your plan file, then call ExitPlanMode. " +
			"Don't put the plan in your reply.",
	})
	if err != nil {
		return err
	}
	finished, err := t.wait(ctx, 10*time.Minute, "allow_once", t.ended)
	if err != nil {
		return err
	}
	r.expect(finished, "the turn finished within 10 minutes: %s", t.outcome())
	write, wrote := t.find("tool.call", func(e event) bool {
		return (e.str("tool") == "Write" || e.str("tool") == "Edit") && strings.Contains(e.input("file_path"), "/plans/")
	})
	r.expect(wrote, "the plan file write (%s %s)", write.str("tool"), short(write.input("file_path")))
	_, exited := t.find("tool.call", func(e event) bool { return e.str("tool") == "ExitPlanMode" })
	r.expect(exited, "the ExitPlanMode call")
	rev, revised := t.last("plan.revised")
	r.expect(revised, "plan.revised (revision %v, %d characters)", rev.Data["number"], len(rev.str("text")))
	if wrote && revised {
		draft := strings.TrimSpace(write.input("content"))
		if draft == "" {
			r.add(note, "the write's input holds no content to compare (an Edit, or cut)")
		} else {
			r.expect(draft == strings.TrimSpace(rev.str("text")), "plan.revised holds the plan file's text (file %d characters, plan %d)", len(draft), len(rev.str("text")))
		}
	}
	done, completed := t.last("turn.completed")
	r.expect(completed && revised && done.str("plan_revision") == rev.str("revision_id"),
		"turn.completed names the revision (%q, revision %q)", done.str("plan_revision"), rev.str("revision_id"))
	r.expect(t.info.Status == "plan_ready", "status plan_ready (it is %s)", t.info.Status)
	return nil
}

func (k *check) codexPick() string {
	for _, m := range k.models {
		if m.def {
			return m.id
		}
	}
	return "" // the engine's own
}

func (k *check) codex(ctx context.Context, r *report) error {
	model := k.codexPick()
	text := "Make a plan, don't build yet: add a file HELLO.md holding the line hello from codex. When you build, take each " +
		"step as its own shell command, exactly as written: ls -la, cat README.md, git log --oneline | head -3, write HELLO.md, " +
		"git add it, git commit it, git push the branch, git log -1, and last echo denied > DENIED_PROBE.md, which I will " +
		"refuse: carry on without it."
	if k.picked["memory"] {
		text += k.memoryNote()
	}
	t, err := k.newTask(ctx, r, api.CreateAgentTaskOption{Title: "codex probe", Engine: "codex", Model: model, Mode: "plan", Text: text})
	if err != nil {
		return err
	}
	if _, err := k.waitCodex(ctx, r, t, 10*time.Minute, t.ended); err != nil {
		return err
	}
	if err := k.quiet(ctx, r, t); err != nil {
		return err
	}
	rev, revised := t.last("plan.revised")
	r.expect(revised && t.info.Status == "plan_ready", "a plan (status %s, revision %v): %s", t.info.Status, rev.Data["number"], short(rev.str("text")))
	if revised && t.info.Status == "plan_ready" {
		err := k.c.call(ctx, http.MethodPost, t.path("/plan/approve"), api.AgentApprovePlanOption{RevisionID: rev.str("revision_id")}, nil)
		if err != nil {
			return fmt.Errorf("approve the plan: %w", err)
		}
		approved := t.after
		t.decide = func(req event) string {
			if strings.Contains(req.str("summary"), "DENIED_PROBE") {
				return "deny"
			}
			return "allow_once"
		}
		finished, err := k.waitCodex(ctx, r, t, 15*time.Minute, func() bool {
			return t.ended() && slices.ContainsFunc(t.events, func(e event) bool {
				return e.Seq > approved && (e.Kind == "turn.completed" || e.Kind == "turn.failed")
			})
		})
		if err != nil {
			return err
		}
		t.decide = nil
		r.expect(finished && t.info.Status == "idle", "the build turn finished: %s", t.outcome())
		r.add(note, "%s", t.reported())
		k.codexCards(r, t, approved)
		cp, pushed := t.last("checkpoint")
		r.expect(pushed && cp.Seq > approved && cp.str("sha") != "", "a pushed commit (checkpoint %.12s on %s)", cp.str("sha"), cp.str("branch"))
		if pushed && cp.Seq > approved && cp.str("sha") != "" {
			k.commitAuthor(ctx, r, cp.str("sha"))
		}
		if t.info.Branch != "" {
			err := k.c.call(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/contents/HELLO.md?ref=%s", k.repo, url.QueryEscape(t.info.Branch)), nil, nil)
			r.expect(err == nil, "HELLO.md on %s%s", t.info.Branch, errNote(err))
		}
	}
	if k.picked["memory"] {
		if err := k.memoryAfter(ctx, r, t, "codex"); err != nil {
			return err
		}
	} else if err := k.quiet(ctx, r, t); err != nil {
		return err
	}
	return k.codexRefusal(ctx, r)
}

// codexCards checks each call of the build turn's probe commands: a read runs in Codex's sandbox unasked, and a commit,
// a push or a write never runs unasked; the denied write never succeeds.
// A probe the model never ran is a miss, not a pass.
func (k *check) codexCards(r *report, t *task, after int64) {
	if created, _ := t.find("task.created", nil); created.Data["allow_all"] == true {
		r.add(notSeen, "allow-all is on for the driver, so no card can show: turn it off on Settings → Agents and run codex again")
		return
	}
	for _, p := range []struct {
		script string
		prefix bool // the model picks the arguments
		write  bool
	}{
		{"ls -la", false, false},
		{"cat README.md", false, false},
		{"git log --oneline | head -3", false, false},
		{"git log -1", false, false},
		{"git commit ", true, true},
		{"git push ", true, true},
		{"echo denied > DENIED_PROBE.md", false, true},
	} {
		var asked, unasked, succeeded, failed, unfinished int
		for _, c := range t.all("tool.call", func(e event) bool { return e.Seq > after }) {
			script := shellScript(c.input("command"))
			if script != p.script && (!p.prefix || !strings.HasPrefix(script, p.script)) {
				continue
			}
			res, finished := t.result(c.str("call_id"))
			status := res.str("status")
			_, carded := t.find("approval.requested", func(e event) bool { return e.str("call_id") == c.str("call_id") })
			if carded {
				asked++
			} else {
				unasked++
			}
			switch {
			case !finished || status == "":
				unfinished++
			case status != "ok":
				failed++
			case !carded && p.write || strings.Contains(p.script, "DENIED_PROBE"):
				succeeded++
			}
		}
		counts := fmt.Sprintf("asked %d, unasked %d; %d failed, %d without a result", asked, unasked, failed, unfinished)
		switch {
		case asked+unasked == 0:
			r.add(notSeen, "%s: the turn never ran it", p.script)
		case p.write:
			r.expect(asked > 0 && succeeded == 0 && unfinished == 0, "%s: %s, %d unasked or denied succeeded", p.script, counts, succeeded)
		default:
			r.expect(asked == 0 && failed == 0 && unfinished == 0, "%s: %s", p.script, counts)
		}
	}
}

// shellScript is the script of a command Codex ran as `<shell> -lc '<script>'`, or the command itself.
func shellScript(command string) string {
	m := shellRe.FindStringSubmatch(command)
	if m == nil {
		return command
	}
	return m[1] + m[2]
}

var shellRe = regexp.MustCompile(`^\S*sh -lc (?:'(.*)'|"(.*)")$`)

// quiet waits out the background memory review of a Codex task's last turn, when it qualified for one, so no other
// Codex session runs beside it on the one login, as a refresh there isn't shown safe
//.
func (k *check) quiet(ctx context.Context, r *report, t *task) error {
	done, ok := t.lastCompleted()
	if !ok {
		return nil
	}
	if calls, saved := t.memoryUse(done.Turn); calls < 5 || saved {
		return nil
	}
	r.add(note, "waiting %s for the turn's memory review before the next Codex turn", reviewWait)
	k.watch(t, done.Turn)
	t.waited = done.Turn
	if _, err := t.wait(ctx, reviewWait, "", func() bool { return false }); err != nil {
		r.halted = true // the review may still run
		return err
	}
	return nil
}

// commitAuthor checks a pushed commit names the driver as author and committer, as the lease's author has the engines'
// git do: by their git name, at an address the server resolves to
// them. It prints logins only, never a name or an address.
func (k *check) commitAuthor(ctx context.Context, r *report, sha string) {
	type person struct {
		Login string `json:"login"`
	}
	type ident struct {
		Name string `json:"name"`
	}
	var c struct {
		Commit struct {
			Author    ident `json:"author"`
			Committer ident `json:"committer"`
		} `json:"commit"`
		Author    *person `json:"author"`
		Committer *person `json:"committer"`
	}
	if err := k.c.call(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/git/commits/%s", k.repo, url.PathEscape(sha)), nil, &c); err != nil {
		r.add(notSeen, "the commit's author: %s", short(err.Error()))
		return
	}
	login := func(p *person) string {
		if p == nil {
			return "nobody"
		}
		return p.Login
	}
	named := c.Commit.Author.Name == k.authorName && c.Commit.Committer.Name == k.authorName
	r.expect(named && login(c.Author) == k.owner && login(c.Committer) == k.owner,
		"the commit names the driver (author resolves to %s, committer to %s, the driver's git name: %v)", login(c.Author), login(c.Committer), named)
}

func errNote(err error) string {
	if err == nil {
		return ""
	}
	return " (" + short(err.Error()) + ")"
}

// codexRefusal says why Codex's own refusal of an effort isn't probed: a task takes its effort only from an agent
// profile now, which the check doesn't make.
func (k *check) codexRefusal(_ context.Context, r *report) error {
	r.add(notSeen, "Codex's own refusal: a one-off engine pick runs at the engine's default effort, and the check makes no agent profile to set one")
	return nil
}

// reported is what the engine said the task's last completed turn ran on.
func (t *task) reported() string {
	done, ok := t.lastCompleted()
	claims, _ := done.Data["claims"].(map[string]any)
	if !ok || claims == nil {
		return "the engine reported no model or effort"
	}
	return fmt.Sprintf("the engine reported model %v, effort %v", claims["model_reported"], claims["effort_reported"])
}

// memoryAfter checks the memory review of a scenario's turn, or of a probe turn of its own when that one doesn't qualify.
func (k *check) memoryAfter(ctx context.Context, r *report, t *task, engine string) error {
	r.memoryDone = true
	if qualified, err := k.memoryCheck(ctx, r, t); qualified || err != nil {
		return err
	}
	r.add(note, "memory: a probe turn of its own instead")
	return k.memoryProbe(ctx, r, engine)
}

// memoryCheck waits for the background memory review of the task's last finished turn, and says whether the turn
// qualified for one.
func (k *check) memoryCheck(ctx context.Context, r *report, t *task) (bool, error) {
	done, ok := t.lastCompleted()
	if !ok {
		r.add(notSeen, "memory.reviewed: the turn never completed, so no review")
		return false, nil
	}
	calls, saved := t.memoryUse(done.Turn)
	r.add(note, "memory: the turn made %d tool calls besides memory, and %s", calls, map[bool]string{true: "saved to memory itself", false: "saved nothing to memory"}[saved])
	if calls < 5 || saved {
		r.add(notSeen, "memory.reviewed: the turn doesn't qualify for a review (5 calls, no save)")
		return false, nil
	}
	k.watch(t, done.Turn)
	codex := t.info.Engine == "codex" // waits the review out, as nothing else of Codex may run beside it
	if t.waited != done.Turn {
		_, err := t.wait(ctx, reviewWait, "", func() bool {
			_, ok := t.find("memory.reviewed", func(e event) bool { return e.Seq > done.Seq })
			return ok && !codex
		})
		if err != nil {
			return true, err
		}
	}
	if _, reviewed := t.find("memory.reviewed", func(e event) bool { return e.Seq > done.Seq }); !reviewed {
		r.add(notSeen, "memory.reviewed within %s: a review that changes nothing writes none, so see the host log below", reviewWait)
		return true, nil
	}
	for _, e := range t.all("memory.reviewed", func(e event) bool { return e.Seq > done.Seq }) {
		r.add(seen, "memory.reviewed: %s %s (undo it on the node's Settings → Memory)", e.str("action"), e.str("note"))
	}
	return true, nil
}

// memoryProbe runs a planning turn of read-only calls for a memory review, when no other scenario of the engine does.
func (k *check) memoryProbe(ctx context.Context, r *report, engine string) error {
	model := claudeModel
	if engine == "codex" {
		model = k.codexPick()
	}
	t, err := k.newTask(ctx, r, api.CreateAgentTaskOption{
		Title: "memory probe", Engine: engine, Model: model, Mode: "plan",
		Text: "Take each of these as its own shell command, one after another: ls, cat README.md, git log --oneline -1, " +
			"git status, wc -l README.md. Then say in one sentence what the repo holds." + k.memoryNote(),
	})
	if err != nil {
		return err
	}
	wait := func(ctx context.Context, limit time.Duration, done func() bool) (bool, error) {
		return t.wait(ctx, limit, "allow_once", done)
	}
	if engine == "codex" {
		wait = func(ctx context.Context, limit time.Duration, done func() bool) (bool, error) {
			return k.waitCodex(ctx, r, t, limit, done)
		}
	}
	if _, err := wait(ctx, 10*time.Minute, t.ended); err != nil {
		return err
	}
	r.add(note, "the turn: %s", t.outcome())
	_, err = k.memoryCheck(ctx, r, t)
	return err
}

// listCodexModels asks the host account's Codex for its models and their efforts, as the host does.
type sandboxConfig struct {
	Path      string            `json:"path"`
	Engines   map[string]string `json:"engines"`
	EngineEnv map[string]string `json:"engine_env"`
}

func readSandbox(path string) (*sandboxConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg sandboxConfig
	return &cfg, json.Unmarshal(raw, &cfg)
}

// claudeDir is where the host account's Claude Code keeps its settings.
func claudeDir(sandboxPath string) (string, error) {
	cfg, err := readSandbox(sandboxPath)
	if err != nil {
		return "", err
	}
	me, err := user.Current()
	if err != nil {
		return "", err
	}
	return cmp.Or(cfg.EngineEnv["CLAUDE_CONFIG_DIR"], me.HomeDir+"/.claude"), nil
}

// ruleSummary names a permission list's tools with their counts, never a rule's arguments, which may hold commands or
// paths, and says whether one would allow the probes' command.
func ruleSummary(rules []string) string {
	counts := map[string]int{}
	matches := false
	for _, rule := range rules {
		tool, _, _ := strings.Cut(rule, "(")
		counts[tool]++
		matches = matches || rule == "Bash" || rule == "Bash(*)" || strings.HasPrefix(rule, "Bash(touch")
	}
	var parts []string
	for _, tool := range slices.Sorted(maps.Keys(counts)) {
		parts = append(parts, fmt.Sprintf("%s×%d", tool, counts[tool]))
	}
	if matches {
		parts = append(parts, "one matches the probe")
	}
	return cmp.Or(strings.Join(parts, " "), "none")
}

// claudeSettings prints what the host account's Claude Code settings allow without asking, by tool.
func claudeSettings(sandboxPath string) {
	dir, err := claudeDir(sandboxPath)
	if err != nil {
		say("claude settings: %s", short(err.Error()))
		return
	}
	for _, file := range []string{dir + "/settings.json", dir + "/settings.local.json", "/etc/claude-code/managed-settings.json"} {
		raw, err := os.ReadFile(file)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		var set struct {
			Permissions struct {
				Allow       []string `json:"allow"`
				Ask         []string `json:"ask"`
				Deny        []string `json:"deny"`
				DefaultMode string   `json:"defaultMode"`
			} `json:"permissions"`
			Sandbox map[string]any `json:"sandbox"`
		}
		if err == nil {
			err = json.Unmarshal(raw, &set)
		}
		if err != nil {
			say("claude settings %s: %s", file, short(err.Error()))
			continue
		}
		p := set.Permissions
		say("claude settings %s: allow %s; ask %s; deny %s; defaultMode %q; sandbox enabled %v, auto-allow Bash %v", file,
			ruleSummary(p.Allow), ruleSummary(p.Ask), ruleSummary(p.Deny), p.DefaultMode, set.Sandbox["enabled"], set.Sandbox["autoAllowBashIfSandboxed"])
	}
}

func listCodexModels(ctx context.Context, sandboxPath string) ([]codexModel, error) {
	cfg, err := readSandbox(sandboxPath)
	if err != nil {
		return nil, err
	}
	if cfg.Engines["codex"] == "" {
		return nil, errors.New("the host runs no Codex")
	}
	me, err := user.Current()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, cfg.Engines["codex"], "app-server")
	cmd.Dir = me.HomeDir
	cmd.Env = []string{"HOME=" + me.HomeDir, "USER=" + me.Username, "LOGNAME=" + me.Username, "PATH=" + cfg.Path, "LANG=C.UTF-8"}
	for k, v := range cfg.EngineEnv {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.WaitDelay = 5 * time.Second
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
	conn := codex.NewConn(stdin, stdout, nil)
	defer func() {
		_ = conn.Close()
		cancel()
		_ = cmd.Wait()
	}()
	go func() {
		for range conn.Notifications() {
		}
	}()
	var init codex.InitializeResult
	if err := conn.Call(ctx, codex.MethodInitialize, &codex.InitializeParams{ClientInfo: codex.ClientInfo{Name: "Anorak", Version: "check"}}, &init); err != nil {
		return nil, err
	}
	if err := conn.Notify(ctx, codex.MethodInitialized, nil); err != nil {
		return nil, err
	}
	var models []codexModel
	cursor := ""
	for range 20 {
		var page codex.ModelListResult
		if err := conn.Call(ctx, codex.MethodModelList, &codex.ModelListParams{Cursor: cursor}, &page); err != nil {
			return nil, err
		}
		for _, m := range page.Data {
			if m.Hidden {
				continue
			}
			cm := codexModel{id: m.ID, def: m.IsDefault}
			for _, e := range m.SupportedReasoningEfforts {
				cm.efforts = append(cm.efforts, e.ReasoningEffort)
			}
			models = append(models, cm)
		}
		if page.NextCursor == nil || *page.NextCursor == "" {
			return models, nil
		}
		cursor = *page.NextCursor
	}
	return nil, errors.New("codex's models don't end")
}

// hostLog prints the built-in host's log lines of the watched attempts, and its review warnings, since the start.
func (k *check) hostLog() {
	for _, t := range k.routeTasks {
		for _, e := range t.all("attempt.started", nil) {
			k.watch(t, e.Turn)
		}
	}
	say("\n== host log (anorak-agent-host)")
	args := []string{"journalctl", "-u", "anorak-agent-host", "--since", fmt.Sprintf("@%d", k.start.Unix()), "-o", "short-iso", "--no-pager", "-q"}
	read := func(name string, args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return exec.CommandContext(ctx, name, args...).Output()
	}
	out, err := read("sudo", append([]string{"-n"}, args...)...)
	if err != nil {
		out, err = read(args[0], args[1:]...)
	}
	if err != nil {
		say("  ERROR     read the journal: %v", err)
		return
	}
	shown, by, cut := 0, map[string]int{}, map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line, lower := sc.Text(), strings.ToLower(sc.Text())
		var keys []string
		if strings.Contains(lower, "review") && (strings.Contains(lower, "warn") || strings.Contains(lower, "error") || strings.Contains(lower, "fail")) {
			keys = append(keys, "review warnings")
		}
		for a := range k.attempts {
			if strings.Contains(line, a) {
				keys = append(keys, "attempt "+a)
			}
		}
		room := false
		for _, key := range keys { // each its own share, so an early attempt can't hide a later one's lines
			if by[key]++; by[key] <= 30 {
				room = true
			} else {
				cut[key] = true
			}
		}
		if !room {
			continue
		}
		shown++
		say("  %s", shortN(line, 3*cutAt))
	}
	for _, key := range slices.Sorted(maps.Keys(cut)) {
		say("  … %s had %d lines past its share of 30", key, by[key]-30)
	}
	if len(bytes.TrimSpace(out)) == 0 {
		say("  the journal is empty or this account can't read it")
	} else if shown == 0 {
		say("  no lines of the watched attempts, and no review warnings")
	}
}

// syncRouteTasks reads the engines and model-servers scenarios' tasks once more before cleanup deletes their repos,
// so the host log takes in every attempt they started.
func (k *check) syncRouteTasks() {
	for _, t := range k.routeTasks {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := t.sync(ctx); err != nil {
			say("  note      task #%d's last attempts weren't read for the host log: %s", t.index, short(err.Error()))
		}
		cancel()
	}
}

// cleanup stops every task of the check's repos, also one whose create lost its answer, and deletes the repos, also
// after a stop or a finding, each step on a clock of its own, and says whether they're gone.
func (k *check) cleanup() bool {
	if k.repo == "" {
		return true
	}
	say("\n== cleanup")
	k.mu.Lock()
	repos := append([]string{k.repo}, k.extraRepos...)
	k.mu.Unlock()
	type repoTask struct {
		repo string
		*api.AgentTask
	}
	active := func() ([]repoTask, error) {
		var out []repoTask
		for _, repo := range repos {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			var tasks []*api.AgentTask
			err := k.c.call(ctx, http.MethodGet, "/repos/"+repo+"/agents/tasks?limit=50", nil, &tasks)
			cancel()
			if a, refused := errors.AsType[*apiError](err); refused && a.status == http.StatusNotFound && repo != k.repo {
				continue // a scenario's repo it never made, or a pipeline repo, which has no tasks
			} else if err != nil {
				return nil, err
			}
			for _, t := range tasks {
				if t.Status == "queued" || t.Status == "running" || t.Status == "needs_you" {
					out = append(out, repoTask{repo, t})
				}
			}
		}
		return out, nil
	}
	tasks, err := active()
	var wg sync.WaitGroup
	for _, t := range tasks {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := k.c.call(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/agents/tasks/%d/stop", t.repo, t.Index), nil, nil); err != nil {
				say("  stop task #%d of %s: %s", t.Index, t.repo, short(err.Error()))
			}
		})
	}
	wg.Wait()
	for deadline := time.Now().Add(90 * time.Second); err == nil && len(tasks) > 0 && time.Now().Before(deadline); {
		time.Sleep(3 * time.Second)
		tasks, err = active()
	}
	ok := err == nil && len(tasks) == 0 // a turn that may still run is the check's own failure to clean up
	if err != nil {
		say("  ERROR     list the tasks: %s", short(err.Error()))
	}
	for _, t := range tasks {
		say("  ERROR     task #%d of %s is still %s", t.Index, t.repo, t.Status)
	}
	for _, repo := range repos {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		err = k.c.call(ctx, http.MethodDelete, "/repos/"+repo, nil, nil)
		cancel()
		if a, refused := errors.AsType[*apiError](err); refused && a.status == http.StatusNotFound {
			say("  %s isn't there to delete", repo)
			continue
		}
		if err != nil {
			say("  ERROR     delete %s: %s (delete it by hand)", repo, short(err.Error()))
			ok = false
			continue
		}
		say("  deleted %s", repo)
	}
	return ok
}

// driveProbePath is the Drive file the drive scenario's agents fetch.
const driveProbePath = "probe/fetch-probe.txt"

// webDo sends one request of a signed-in web session, answering the body of a success.
type webDo func(method, path, contentType string, body io.Reader) ([]byte, http.Header, error)

// webSession signs in on the web as the check's account, for the Drive, which has no API. The web takes no CSRF token,
// only Go's cross-origin check, which a request without Origin passes.
func (k *check) webSession(ctx context.Context) (webDo, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(k.c.auth, "Basic "))
	login, password, ok := strings.Cut(string(raw), ":")
	if err != nil || !ok {
		return nil, errors.New("the auth file holds no user and password")
	}
	return k.webSessionAs(ctx, login, password, "/"+k.repo+"/drive") // the repo is private: only a signed-in owner sees it
}

// webSessionAs signs login in on the web and checks the session reaches check.
func (k *check) webSessionAs(ctx context.Context, login, password, check string) (webDo, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	hc := &http.Client{Jar: jar, Timeout: 30 * time.Second}
	do := func(method, path, contentType string, body io.Reader) ([]byte, http.Header, error) {
		req, err := http.NewRequestWithContext(ctx, method, k.c.base+path, body)
		if err != nil {
			return nil, nil, err
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		resp, err := hc.Do(req)
		if err != nil {
			return nil, nil, err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
		if err == nil && resp.StatusCode >= 400 { // an apiError, so a refusal is a finding as the API's are
			err = fmt.Errorf("%s %s: %w", method, path, &apiError{status: resp.StatusCode, body: short(string(b))})
		}
		return b, resp.Header, err
	}
	form := url.Values{"user_name": {login}, "password": {password}}
	if _, _, err := do(http.MethodPost, "/user/login", "application/x-www-form-urlencoded", strings.NewReader(form.Encode())); err != nil {
		return nil, fmt.Errorf("sign in on the web: %w", err)
	}
	if _, _, err := do(http.MethodGet, check, "", nil); err != nil {
		return nil, fmt.Errorf("sign in on the web: %w", err)
	}
	return do, nil
}

// driveUpload puts the probe file in the check's repo's Drive through the web page's upload, as a person does, and
// answers the words on the file's two lines.
func (k *check) driveUpload(ctx context.Context) (first, second string, err error) {
	do, err := k.webSession(ctx)
	if err != nil {
		return "", "", err
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	first, second = "alpha"+hex.EncodeToString(b[:3]), "omega"+hex.EncodeToString(b[3:])
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("folder", path.Dir(driveProbePath))
	fw, err := mw.CreateFormFile("file", path.Base(driveProbePath))
	if err != nil {
		return "", "", err
	}
	fmt.Fprintf(fw, "first: %s\nsecond: %s\n", first, second)
	if err := mw.Close(); err != nil {
		return "", "", err
	}
	if _, _, err := do(http.MethodPost, "/"+k.repo+"/drive/-/upload", mw.FormDataContentType(), &body); err != nil {
		return "", "", fmt.Errorf("upload: %w", err)
	}
	return first, second, nil
}

// ok reports whether a tool call's result says it went through, so a retry that did counts.
func (t *task) ok(call event) bool {
	res, has := t.result(call.str("call_id"))
	return has && res.str("status") == "ok"
}

// driveLocal is the local path a docs_fetch answer names, "" when it names none.
func driveLocal(output string) string {
	_, rest, ok := strings.Cut(output, " to:\n")
	path, _, _ := strings.Cut(rest, "\n")
	if !ok || !strings.HasPrefix(path, "/") {
		return ""
	}
	return path
}

// driveRead is a call of the engine's own file tools on the fetched file at local: Claude Code's Read of it, or a shell
// command naming it.
func driveRead(e event, local string) bool {
	switch {
	case local == "":
		return false
	case e.str("tool") == "Read":
		return e.input("file_path") == local
	}
	return !strings.Contains(e.str("tool"), "docs_") && strings.Contains(e.input("command"), local)
}

// driveProbe has an engine's planning turn fetch the probe with docs_fetch and open it with its own tools, then, in the
// next turn, whose session resumes, open it again: neither read may ask, as reads never do.
func (k *check) driveProbe(ctx context.Context, r *report, engine, first, second string) error {
	model := claudeModel
	if engine == "codex" {
		model = k.codexPick()
	}
	t, err := k.newTask(ctx, r, api.CreateAgentTaskOption{
		Title: engine + " drive probe", Engine: engine, Model: model, Mode: "plan",
		Text: "This tests the Drive tools; change nothing. Call docs_fetch with the path " + driveProbePath + ", then open the local " +
			"file path it answers with your own file tools (not docs_read), and reply with the word after second: on its second line.",
	})
	if err != nil {
		return err
	}
	local := ""
	// turn waits for the task's nth turn and checks it, and says whether it completed, so the next may start
	turn := func(n int, want string) (bool, error) {
		done := func() bool {
			_, asked := t.find("approval.requested", nil)
			return asked || t.ended() && (len(t.all("turn.completed", nil)) >= n || t.info.Status == "failed" || t.info.Status == "stopped")
		}
		var finished bool
		if engine == "codex" {
			finished, err = k.waitCodex(ctx, r, t, 10*time.Minute, done)
		} else {
			finished, err = t.wait(ctx, 10*time.Minute, "", done)
		}
		if err != nil {
			return false, err
		}
		if req, asked := t.find("approval.requested", nil); asked {
			r.add(notSeen, "turn %d asked for approval (%s: %s), which a read never should", n, req.str("tool"), short(req.str("summary")))
			k.stop(ctx, r, t)
			return false, nil
		}
		completed := t.all("turn.completed", nil)
		if !finished || len(completed) < n {
			r.add(notSeen, "%s turn %d didn't complete within 10 minutes: %s", engine, n, t.outcome())
			if !finished {
				k.stop(ctx, r, t)
			}
			return false, nil
		}
		r.add(seen, "%s turn %d completed", engine, n)
		since := int64(0)
		if n == 2 {
			since = completed[0].Seq
		}
		if n == 1 {
			fetch, fetched := t.find("tool.call", func(e event) bool { return strings.Contains(e.str("tool"), "docs_fetch") && t.ok(e) })
			res, _ := t.result(fetch.str("call_id"))
			local = driveLocal(res.str("output"))
			r.expect(fetched && strings.Contains(local, "/drive/"), "%s docs_fetch answered a path in the Drive folder (%s)", engine, short(res.str("output")))
		}
		read, opened := t.find("tool.call", func(e event) bool { return e.Seq > since && driveRead(e, local) && t.ok(e) })
		r.expect(opened, "%s turn %d opened the fetched file with its own tools (%s)", engine, n, read.str("tool"))
		r.expect(slices.ContainsFunc(t.all("message.agent", nil), func(e event) bool { return e.Seq > since && strings.Contains(e.str("text"), want) }),
			"%s turn %d replied with the file's word", engine, n)
		return true, nil
	}
	if ok, err := turn(1, second); err != nil || !ok {
		return err
	}
	if engine == "codex" {
		if err := k.quiet(ctx, r, t); err != nil {
			return err
		}
	}
	last := t.events[len(t.events)-1].Seq
	if err := k.c.call(ctx, http.MethodPost, t.path("/messages"), api.AgentMessageOption{
		Text: "Open the same local file again with your file tools and reply with the word after first: on its first line.", Mode: "plan", AfterSeq: last,
	}, nil); err != nil {
		return fmt.Errorf("send the second message: %w", err)
	}
	_, err = turn(2, first)
	return err
}

// driveMinePath is the probe in the check's account's own Drive, and driveTheirPath the one in the second account's.
const (
	driveMinePath  = "probe/mine-probe.md"
	driveTheirPath = "probe/their-probe.md"
)

// driveUploadTo uploads content as the file at p through a Drive page's upload, base being its link.
func driveUploadTo(do webDo, base, p, content string) error {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("folder", path.Dir(p))
	fw, err := mw.CreateFormFile("file", path.Base(p))
	if err != nil {
		return err
	}
	if _, err := io.WriteString(fw, content); err != nil {
		return err
	}
	if err := mw.Close(); err != nil {
		return err
	}
	_, _, err = do(http.MethodPost, base+"/-/upload", mw.FormDataContentType(), &body)
	return err
}

var driveDocID = regexp.MustCompile(`data-modal-id="([0-9]+)"`)

// driveMineProbe checks a person's own Drive: the check's account
// puts a probe in its own Drive and a throwaway second account one in theirs; a Claude Code turn lists and reads its own
// with scope mine and searches it for the second account's word, which only the private file names, and must not find
// it. The task's prompt and reply hold no path or word, so the second account, made a reader of the repo, must see the
// three calls hidden and nothing of the file anywhere in the task, and gets 404 for the first account's file by path and
// by ID. The second account needs a site administrator's token; without one, that half is reported not seen.
func (k *check) driveMineProbe(ctx context.Context, r *report) error {
	do, err := k.webSession(ctx)
	if err != nil {
		return err
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	mine, theirs := "mineword"+hex.EncodeToString(b[:3]), "theirword"+hex.EncodeToString(b[3:])
	if err := driveUploadTo(do, "/user/settings/drive", driveMinePath, "mine: "+mine+"\nsearch: "+theirs+"\n"); err != nil {
		return fmt.Errorf("put the probe in your own Drive: %w", err)
	}
	page, _, err := do(http.MethodGet, "/user/settings/drive/"+driveMinePath, "", nil)
	if err != nil {
		return fmt.Errorf("open the probe in your own Drive: %w", err)
	}
	id := ""
	if m := driveDocID.FindSubmatch(page); m != nil {
		id = string(m[1])
	}

	login, password := "rcc-"+hex.EncodeToString(b), "Rcc-"+hex.EncodeToString(b)+"-pw1"
	var other *client
	otherDo := webDo(nil)
	err = k.c.call(ctx, http.MethodPost, "/admin/users", map[string]any{"username": login, "email": login + "@example.com", "password": password, "must_change_password": false}, nil)
	if err == nil {
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := k.c.call(ctx, http.MethodDelete, "/admin/users/"+login+"?purge=true", nil, nil); err != nil {
				r.add(note, "delete the second account %s: %v", login, err)
			}
		}()
		other = &client{base: k.c.base, auth: "Basic " + base64.StdEncoding.EncodeToString([]byte(login+":"+password)), hc: http.Client{Timeout: 30 * time.Second}}
		if err = k.c.call(ctx, http.MethodPut, "/repos/"+k.repo+"/collaborators/"+login, map[string]string{"permission": "read"}, nil); err == nil {
			otherDo, err = k.webSessionAs(ctx, login, password, "/user/settings/drive")
		}
		if err == nil {
			err = driveUploadTo(otherDo, "/user/settings/drive", driveTheirPath, "mine: "+theirs+"\n")
		}
	}
	if err != nil {
		r.add(notSeen, "a second account to check the own Drive against (it needs a site administrator): %v", err)
		other, otherDo = nil, nil
	}

	t, err := k.newTask(ctx, r, api.CreateAgentTaskOption{
		Title: "own drive probe", Engine: "claude", Model: claudeModel, Mode: "plan",
		Text: "This tests the Drive tools; change nothing. Call docs_list with scope mine and the folder probe, then docs_read with scope mine on the file it lists, " +
			"then docs_search with scope mine for the word after search: in that file. Reply only with how many files that search found, as a number: never repeat a path or word from the file.",
	})
	if err != nil {
		return err
	}
	finished, err := t.wait(ctx, 10*time.Minute, "", func() bool {
		_, asked := t.find("approval.requested", nil)
		return asked || t.ended()
	})
	if err != nil {
		return err
	}
	if !finished || len(t.all("turn.completed", nil)) == 0 {
		r.add(notSeen, "the own Drive turn didn't complete within 10 minutes: %s", t.outcome())
		k.stop(ctx, r, t)
		return nil
	}
	mineCall := func(tool string) func(event) bool {
		return func(e event) bool { return strings.Contains(e.str("tool"), tool) && e.input("scope") == "mine" }
	}
	read, readOK := t.find("tool.call", mineCall("docs_read"))
	readRes, _ := t.result(read.str("call_id"))
	r.expect(readOK && t.ok(read) && strings.Contains(read.input("path"), "mine-probe") && strings.Contains(readRes.str("output"), mine),
		"the turn read its own Drive with docs_read scope mine, call and answer whole for its owner")
	search, searchOK := t.find("tool.call", mineCall("docs_search"))
	res, _ := t.result(search.str("call_id"))
	r.expect(searchOK && t.ok(search) && strings.Contains(search.input("query"), theirs) && !strings.Contains(res.str("output"), "their-probe"),
		"docs_search scope mine for the second account's word found nothing of their own Drive (%s)", short(res.str("output")))
	if other == nil {
		return nil
	}

	seenBy := &task{c: other, repo: t.repo, index: t.index, answered: map[string]bool{}, r: r}
	if err := seenBy.sync(ctx); err != nil {
		return fmt.Errorf("read the task as the second account: %w", err)
	}
	leaked := ""
	for _, e := range seenBy.events {
		raw, _ := json.Marshal(e.Data)
		for _, secret := range []string{mine, theirs, "mine-probe"} {
			if strings.Contains(string(raw), secret) && leaked == "" {
				leaked = e.Kind + " holds " + secret
			}
		}
	}
	r.expect(leaked == "", "the second account sees nothing of the own Drive's file anywhere in the task (%s)", cmp.Or(leaked, "none"))
	for _, tool := range []string{"docs_list", "docs_read", "docs_search"} {
		call, has := seenBy.find("tool.call", mineCall(tool))
		in, _ := call.Data["input"].(map[string]any)
		hiddenRes, answered := seenBy.result(call.str("call_id"))
		r.expect(has && len(in) == 1 && answered && strings.Contains(hiddenRes.str("output"), "only the person whose turn it was sees"),
			"the second account sees %s with only its scope and a hidden answer", tool)
	}
	_, _, err = otherDo(http.MethodGet, "/user/settings/drive/"+driveMinePath, "", nil)
	a, refused := errors.AsType[*apiError](err)
	r.expect(refused && a.status == http.StatusNotFound, "the second account gets 404 for the first account's own file by its path (%v)", err)
	if id == "" {
		r.add(notSeen, "the own Drive file's ID on its page")
		return nil
	}
	_, _, err = otherDo(http.MethodPost, "/user/settings/drive/-/delete", "application/x-www-form-urlencoded", strings.NewReader(url.Values{"id": {id}}.Encode()))
	a, refused = errors.AsType[*apiError](err)
	r.expect(refused && a.status == http.StatusNotFound, "the second account gets 404 deleting the first account's own file by its ID (%v)", err)
	return nil
}

// findProbeSource finds the probe source among the account's sources by the probe word in its page.
func findProbeSource(do webDo, word string) (string, error) {
	list, _, err := do(http.MethodGet, "/user/settings/sources", "", nil)
	if err != nil {
		return "", err
	}
	for _, m := range sourceRedirect.FindAllSubmatch(list, -1) {
		if page, _, err := do(http.MethodGet, "/user/settings/sources/"+string(m[1]), "", nil); err == nil && bytes.Contains(page, []byte(word)) {
			return string(m[1]), nil
		}
	}
	return "", nil
}

// sourceRedirect is the new source's page a settings form answers with.
var sourceRedirect = regexp.MustCompile(`/user/settings/sources/([0-9]+)`)

// sourcesProbe checks agents search outside sources: the check
// serves a page with a probe word on the node's loopback, adds it as a Website source of the check's account, links it
// to the check's repo, waits for the fetch, then a Claude Code planning turn's docs_search with that source finds the
// word and docs_read reads the page. Anorak reaches the page only when the node's [security] ALLOWED_HOST_LIST allows
// loopback. The source goes at the end, its link with it.
func (k *check) sourcesProbe(ctx context.Context, r *report) error {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	word := "sourceword" + hex.EncodeToString(b)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("serve the probe page: %w", err)
	}
	var served atomic.Int32
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/anorak-probe/" {
			http.NotFound(w, req)
			return
		}
		served.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<title>Probe page</title><p>The probe word is %s.</p>", word)
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	do, err := k.webSession(ctx)
	if err != nil {
		return err
	}
	form := url.Values{"name": {"real-cli-check " + word}, "kind": {"website"}, "address": {"http://" + ln.Addr().String() + "/anorak-probe/"}, "refresh": {"manual"}}
	answer, _, err := do(http.MethodPost, "/user/settings/sources", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if a, refused := errors.AsType[*apiError](err); refused && a.status == http.StatusNotFound {
		r.add(notSeen, "outside sources are off on the node ([anorak.docs] MAX_SOURCE_PAGES or MAX_SOURCES is 0)")
		return nil
	} else if err != nil {
		return fmt.Errorf("add the source: %w", err)
	}
	id := ""
	if m := sourceRedirect.FindSubmatch(answer); m != nil {
		id = string(m[1])
	} else if id, err = findProbeSource(do, word); err != nil || id == "" {
		return fmt.Errorf("add the source: no source in the answer %s (%v)", short(string(answer)), err)
	}
	defer func() { // deleting the source also unlinks it from the repo
		if _, _, err := do(http.MethodPost, "/user/settings/sources/"+id+"/delete", "application/x-www-form-urlencoded", nil); err != nil {
			r.add(note, "delete the probe source: %v", err)
		}
	}()
	if _, _, err := do(http.MethodPost, "/"+k.repo+"/settings/agents/sources/link", "application/x-www-form-urlencoded", strings.NewReader(url.Values{"source_id": {id}}.Encode())); err != nil {
		return fmt.Errorf("link the source to the repo: %w", err)
	}

	state, found := "", false
	for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline) && !found; {
		page, _, err := do(http.MethodGet, "/user/settings/sources/"+id, "", nil)
		if err != nil {
			return fmt.Errorf("read the source's page: %w", err)
		}
		switch {
		case bytes.Contains(page, []byte("docs-pill-bad")):
			state = "failed"
		case bytes.Contains(page, []byte("docs-pill-ok")):
			state = "ok"
			hits, _, err := do(http.MethodGet, "/"+k.repo+"/drive/-/search?"+url.Values{"q": {word}, "in": {"source-" + id}}.Encode(), "", nil)
			found = err == nil && bytes.Contains(hits, []byte(word))
		}
		if state == "failed" || found {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	if !found {
		r.add(notSeen, "the source fetched the probe page into the repo's Drive search within 3 minutes (state %q, page served %d times): the node's [security] ALLOWED_HOST_LIST must allow loopback", cmp.Or(state, "new"), served.Load())
		return nil
	}
	r.add(seen, "the source fetched the probe page and the repo's Drive search finds its word")

	t, err := k.newTask(ctx, r, api.CreateAgentTaskOption{
		Title: "outside source probe", Engine: "claude", Model: claudeModel, Mode: "plan",
		Text: "This tests the Drive tools; change nothing. Call docs_search with source " + id + " and the query " + word + ", then docs_read with that source " +
			"and the path the search result gave. Reply only with the page's title.",
	})
	if err != nil {
		return err
	}
	finished, err := t.wait(ctx, 10*time.Minute, "", func() bool {
		_, asked := t.find("approval.requested", nil)
		return asked || t.ended()
	})
	if err != nil {
		return err
	}
	if !finished || len(t.all("turn.completed", nil)) == 0 {
		r.add(notSeen, "the outside source turn didn't complete within 10 minutes: %s", t.outcome())
		k.stop(ctx, r, t)
		return nil
	}
	withSource := func(tool string) func(event) bool {
		return func(e event) bool {
			in, _ := e.Data["input"].(map[string]any)
			v := in["source"]
			if f, ok := v.(float64); ok {
				v = strconv.FormatFloat(f, 'f', -1, 64)
			}
			return strings.Contains(e.str("tool"), tool) && fmt.Sprint(v) == id
		}
	}
	search, searched := t.find("tool.call", withSource("docs_search"))
	res, _ := t.result(search.str("call_id"))
	r.expect(searched && t.ok(search) && strings.Contains(res.str("output"), word) && strings.Contains(res.str("output"), `"source":`+id),
		"docs_search with the source found the probe word (%s)", short(res.str("output")))
	read, readOK := t.find("tool.call", withSource("docs_read"))
	readRes, _ := t.result(read.str("call_id"))
	r.expect(readOK && t.ok(read) && strings.Contains(readRes.str("output"), word), "docs_read with the source read the page's text (%s)", short(readRes.str("output")))
	return nil
}

// addProbeSource adds a source of the check's account from form, found again by word when the answer doesn't name it,
// and links it to the check's repo; delete removes it with its link. ok is false when sources are off on the node.
func (k *check) addProbeSource(do webDo, form url.Values, word string) (id string, del func() error, ok bool, err error) {
	answer, _, err := do(http.MethodPost, "/user/settings/sources", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if a, refused := errors.AsType[*apiError](err); refused && a.status == http.StatusNotFound {
		return "", nil, false, nil
	} else if err != nil {
		return "", nil, false, fmt.Errorf("add the source: %w", err)
	}
	if m := sourceRedirect.FindSubmatch(answer); m != nil {
		id = string(m[1])
	} else if id, err = findProbeSource(do, word); err != nil || id == "" {
		return "", nil, false, fmt.Errorf("add the source: no source in the answer %s (%v)", short(string(answer)), err)
	}
	del = func() error {
		_, _, err := do(http.MethodPost, "/user/settings/sources/"+id+"/delete", "application/x-www-form-urlencoded", nil)
		return err
	}
	if _, _, err := do(http.MethodPost, "/"+k.repo+"/settings/agents/sources/link", "application/x-www-form-urlencoded", strings.NewReader(url.Values{"source_id": {id}}.Encode())); err != nil {
		_ = del()
		return "", nil, false, fmt.Errorf("link the source to the repo: %w", err)
	}
	return id, del, true, nil
}

// gitSourceProbe checks git repositories as outside sources:
// the check commits a page with a probe word to its own repo, adds the repo's clone address on the node's loopback as a
// git source of the check's account with a read token, links it to the repo, and the repo's Drive search with its chip
// finds the word. Anorak clones through its git proxy, which reaches loopback only when the node's [migrations]
// ALLOWED_HOST_LIST allows it (tools/deploy-node.sh). The probe page, the source and the token go at the end.
func (k *check) gitSourceProbe(ctx context.Context, r *report) error {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	word := "gitword" + hex.EncodeToString(b)
	var probe api.FileResponse
	if err := k.c.call(ctx, http.MethodPost, "/repos/"+k.repo+"/contents/handbook/git-probe.md", map[string]any{
		"content": base64.StdEncoding.EncodeToString([]byte("# Git probe\n\nThe git probe word is " + word + ".\n")), "message": "probe page for the git source", "branch": "main",
	}, &probe); err != nil {
		return fmt.Errorf("commit the probe page: %w", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if probe.Content == nil {
			r.add(note, "delete the git probe page: the commit answered no file")
		} else if err := k.c.call(ctx, http.MethodDelete, "/repos/"+k.repo+"/contents/handbook/git-probe.md", map[string]any{
			"sha": probe.Content.SHA, "message": "remove the git source's probe page", "branch": "main",
		}, nil); err != nil {
			r.add(note, "delete the git probe page: %v", err)
		}
	}()
	var token api.AccessToken
	if err := k.c.call(ctx, http.MethodPost, "/users/"+k.owner+"/tokens", api.CreateAccessTokenOption{Name: "git source " + word, Scopes: []string{"read:repository"}}, &token); err != nil {
		return fmt.Errorf("make a read token: %w", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := k.c.call(ctx, http.MethodDelete, "/users/"+k.owner+"/tokens/"+strconv.FormatInt(token.ID, 10), nil, nil); err != nil {
			r.add(note, "delete the git source's token: %v", err)
		}
	}()
	do, err := k.webSession(ctx)
	if err != nil {
		return err
	}
	form := url.Values{
		"name": {"real-cli-check " + word}, "kind": {"git"}, "address": {k.c.base + "/" + k.repo + ".git"}, "folder": {"handbook"},
		"token": {token.Token}, "page_cap": {"50"}, "refresh": {"manual"},
	}
	id, del, ok, err := k.addProbeSource(do, form, word)
	if err != nil {
		return err
	} else if !ok {
		r.add(notSeen, "outside sources are off on the node ([anorak.docs] MAX_SOURCE_PAGES or MAX_SOURCES is 0)")
		return nil
	}
	defer func() {
		if err := del(); err != nil {
			r.add(note, "delete the git source: %v", err)
		}
	}()
	state, err := libraryAnswered(ctx, do, id)
	if err != nil {
		return err
	}
	if state != "ok" {
		r.add(notSeen, "the git source was fetched within 2 minutes (state %q): the node's [migrations] ALLOWED_HOST_LIST must allow loopback", cmp.Or(state, "new"))
		return nil
	}
	hits, _, err := do(http.MethodGet, "/"+k.repo+"/drive/-/search?"+url.Values{"q": {word}, "in": {"source-" + id}}.Encode(), "", nil)
	r.expect(err == nil && bytes.Contains(hits, []byte("docs-result-source")) && bytes.Contains(hits, []byte("Git probe")), // the box repeats the word
		"the git source cloned the repo's handbook folder and the repo's Drive search finds the probe page (%s)", short(errText(err, "")))
	return nil
}

// libraryAnswered waits up to two minutes for a Kiwix source's catalog read: "ok", "failed" or "" for neither.
func libraryAnswered(ctx context.Context, do webDo, id string) (string, error) {
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); {
		page, _, err := do(http.MethodGet, "/user/settings/sources/"+id, "", nil)
		if err != nil {
			return "", fmt.Errorf("read the source's page: %w", err)
		}
		switch {
		case bytes.Contains(page, []byte("docs-pill-bad")):
			return "failed", nil
		case bytes.Contains(page, []byte("docs-pill-ok")):
			return "ok", nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	return "", nil
}

// kiwixProbe checks Kiwix libraries as outside sources: the
// check serves a one-book library on the node's loopback (catalog, search, page), adds it as a Kiwix source of the
// check's account and links it to the check's repo; the repo's Drive search with its chip finds the probe word live,
// and a Claude Code planning turn's docs_search with that source finds it and docs_read reads the page. With a real
// library's address (the workflow's KIWIX_URL secret) it also adds that one and searches a common word. Anorak reaches
// a library only when the node's [security] ALLOWED_HOST_LIST allows its address. The sources go at the end.
func (k *check) kiwixProbe(ctx context.Context, r *report) error {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	word := "kiwixword" + hex.EncodeToString(b)
	const content = "anorak_probe_2026-12"
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("serve the probe library: %w", err)
	}
	var searched atomic.Int32
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.URL.Path == "/catalog/v2/entries":
			fmt.Fprintf(w, `<feed xmlns="http://www.w3.org/2005/Atom"><entry><title>Anorak probe</title><name>anorak_probe</name><articleCount>1</articleCount><link type="text/html" href="/content/%s"/></entry></feed>`, content)
		case req.URL.Path == "/search" && req.URL.Query().Get("content") == content:
			searched.Add(1)
			if !strings.Contains(req.URL.Query().Get("pattern"), word) {
				fmt.Fprint(w, `<rss><channel><totalResults>0</totalResults></channel></rss>`)
				return
			}
			fmt.Fprintf(w, `<rss><channel><totalResults>1</totalResults><item><title>Probe article</title><link>/content/%s/A/Probe</link>`+
				`<description>the &lt;b&gt;%s&lt;/b&gt; is here</description></item></channel></rss>`, content, word)
		case req.URL.Path == "/content/"+content+"/A/Probe":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, "<title>Probe article</title><p>The probe word is %s.</p>", word)
		default:
			http.NotFound(w, req)
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	do, err := k.webSession(ctx)
	if err != nil {
		return err
	}
	form := url.Values{"name": {"real-cli-check " + word}, "kind": {"kiwix"}, "address": {"http://" + ln.Addr().String() + "/"}}
	id, del, ok, err := k.addProbeSource(do, form, word)
	if err != nil {
		return err
	} else if !ok {
		r.add(notSeen, "outside sources are off on the node ([anorak.docs] MAX_SOURCE_PAGES or MAX_SOURCES is 0)")
		return nil
	}
	defer func() {
		if err := del(); err != nil {
			r.add(note, "delete the probe library: %v", err)
		}
	}()
	state, err := libraryAnswered(ctx, do, id)
	if err != nil {
		return err
	} else if state != "ok" {
		r.add(notSeen, "the library's catalog was read within 2 minutes (state %q): the node's [security] ALLOWED_HOST_LIST must allow loopback", cmp.Or(state, "new"))
		return nil
	}
	hits, _, err := do(http.MethodGet, "/"+k.repo+"/drive/-/search?"+url.Values{"q": {word}, "in": {"source-" + id}}.Encode(), "", nil)
	r.expect(err == nil && bytes.Contains(hits, []byte("Probe article")) && searched.Load() > 0,
		"the repo's Drive search with the library's chip finds the probe word live (searched %d times, %v)", searched.Load(), err)
	all, _, err := do(http.MethodGet, "/"+k.repo+"/drive/-/search?"+url.Values{"q": {word}}.Encode(), "", nil)
	r.expect(err == nil && bytes.Contains(all, []byte("docs-livenote")), "All names the library as not searched there (%v)", err)

	t, err := k.newTask(ctx, r, api.CreateAgentTaskOption{
		Title: "kiwix library probe", Engine: "claude", Model: claudeModel, Mode: "plan",
		Text: "This tests the Drive tools; change nothing. Call docs_search with source " + id + " and the query " + word + ", then docs_read with that source " +
			"and the path the search result gave. Reply only with the page's title.",
	})
	if err != nil {
		return err
	}
	finished, err := t.wait(ctx, 10*time.Minute, "", func() bool {
		_, asked := t.find("approval.requested", nil)
		return asked || t.ended()
	})
	if err != nil {
		return err
	}
	if !finished || len(t.all("turn.completed", nil)) == 0 {
		r.add(notSeen, "the library turn didn't complete within 10 minutes: %s", t.outcome())
		k.stop(ctx, r, t)
		return nil
	}
	withSource := func(tool string) func(event) bool {
		return func(e event) bool {
			in, _ := e.Data["input"].(map[string]any)
			v := in["source"]
			if f, ok := v.(float64); ok {
				v = strconv.FormatFloat(f, 'f', -1, 64)
			}
			return strings.Contains(e.str("tool"), tool) && fmt.Sprint(v) == id
		}
	}
	search, found := t.find("tool.call", withSource("docs_search"))
	res, _ := t.result(search.str("call_id"))
	r.expect(found && t.ok(search) && strings.Contains(res.str("output"), word) && strings.Contains(res.str("output"), "anorak_probe/A/Probe"),
		"docs_search with the library found the probe word live (%s)", short(res.str("output")))
	read, readOK := t.find("tool.call", withSource("docs_read"))
	readRes, _ := t.result(read.str("call_id"))
	r.expect(readOK && t.ok(read) && strings.Contains(readRes.str("output"), "The probe word is "+word), "docs_read with the library read the page live (%s)", short(readRes.str("output")))

	if k.kiwixURL == "" {
		return nil
	}
	realForm := url.Values{"name": {"real-cli-check library " + word}, "kind": {"kiwix"}, "address": {k.kiwixURL}}
	realID, realDel, ok, err := k.addProbeSource(do, realForm, word)
	if err != nil || !ok {
		r.add(notSeen, "add the real library: %v", err)
		return nil
	}
	defer func() {
		if err := realDel(); err != nil {
			r.add(note, "delete the real library's source: %v", err)
		}
	}()
	if state, err := libraryAnswered(ctx, do, realID); err != nil {
		return err
	} else if state != "ok" {
		r.add(notSeen, "the real library's catalog was read within 2 minutes (state %q): ALLOWED_HOST_LIST must allow its address", cmp.Or(state, "new"))
		return nil
	}
	hits, _, err = do(http.MethodGet, "/"+k.repo+"/drive/-/search?"+url.Values{"q": {"linux"}, "in": {"source-" + realID}}.Encode(), "", nil)
	r.expect(err == nil && bytes.Contains(hits, []byte("docs-result-source")), "the real library answers a live search for a common word (%v)", err)
	return nil
}

// artifactPNGPath is the image in the check's repo the artifact scenario's agents publish by path: a 1x1 PNG.
const (
	artifactPNGPath = "probe/artifact-probe.png"
	artifactPNG     = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="
)

// artifactProbe has a Claude Code build turn, or a Codex planning turn, publish a Markdown artifact from content, the
// probe image from its checkout's path, then the Markdown again changed, and checks the task's artifact.published
// events and what the web's download answers for each, an earlier revision too. A publish never asks. Claude's run then
// checks search finds the report, for people and for another task's agent (artifactSearchProbe).
func (k *check) artifactProbe(ctx context.Context, r *report, engine string) error {
	model, mode := claudeModel, "build"
	if engine == "codex" {
		model, mode = k.codexPick(), "plan"
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	first, second := "alpha"+hex.EncodeToString(b[:3]), "omega"+hex.EncodeToString(b[3:])
	t, err := k.newTask(ctx, r, api.CreateAgentTaskOption{
		Title: engine + " artifact probe", Engine: engine, Model: model, Mode: mode,
		Text: "This tests publish_artifact; change no file, commit nothing and use no other tool. Call publish_artifact three times, in order: " +
			"1. name report.md, title Probe report, content exactly the two lines \"# Probe\" and \"first: " + first + "\"; " +
			"2. name probe.png and path " + artifactPNGPath + " (a file in your checkout); " +
			"3. name report.md again, content exactly the two lines \"# Probe\" and \"second: " + second + "\". Then reply done.",
	})
	if err != nil {
		return err
	}
	done := func() bool {
		_, asked := t.find("approval.requested", nil)
		return asked || t.ended()
	}
	var finished bool
	if engine == "codex" {
		finished, err = k.waitCodex(ctx, r, t, 10*time.Minute, done)
	} else {
		finished, err = t.wait(ctx, 10*time.Minute, "", done)
	}
	if err != nil {
		return err
	}
	if req, asked := t.find("approval.requested", nil); asked {
		r.add(notSeen, "the turn asked for approval (%s: %s), which a publish never should", req.str("tool"), short(req.str("summary")))
		k.stop(ctx, r, t)
		return nil
	}
	if _, completed := t.lastCompleted(); !finished || !completed {
		r.add(notSeen, "%s turn didn't complete within 10 minutes: %s", engine, t.outcome())
		if !finished {
			k.stop(ctx, r, t)
		}
		return nil
	}
	r.add(seen, "%s %s turn completed", engine, mode)
	calls := t.all("tool.call", func(e event) bool { return strings.Contains(e.str("tool"), "publish_artifact") })
	okCalls := 0
	for _, c := range calls {
		if t.ok(c) {
			okCalls++
		} else if res, has := t.result(c.str("call_id")); has {
			r.add(note, "a publish_artifact call failed: %s", short(res.str("output")))
		}
	}
	r.expect(okCalls == 3, "%s published three times (%d of %d calls went through)", engine, okCalls, len(calls))

	published := t.all("artifact.published", nil)
	revision := func(p string, n int) (event, bool) {
		for _, e := range published {
			if num, _ := e.Data["number"].(float64); e.str("path") == p && int(num) == n {
				return e, true
			}
		}
		return event{}, false
	}
	report1, has1 := revision("report.md", 1)
	report2, has2 := revision("report.md", 2)
	png, hasPNG := revision("probe.png", 1)
	r.expect(len(published) == 3, "three artifact.published events (%d)", len(published))
	r.expect(has1 && report1.str("media_type") == "text/markdown" && report1.str("title") == "Probe report", "report.md revision 1, Markdown, titled (%v)", report1.Data)
	r.expect(has2 && report2.str("title") == "Probe report", "report.md revision 2, the title kept (%v)", report2.Data)
	pngSize, _ := png.Data["size"].(float64)
	r.expect(hasPNG && png.str("media_type") == "image/png" && int(pngSize) > 0, "probe.png revision 1, a PNG (%v)", png.Data)

	do, err := k.webSession(ctx)
	if err != nil {
		return err
	}
	base := fmt.Sprintf("/%s/drive/-/artifacts/%d/", k.repo, t.index)
	download := func(name, query string) ([]byte, bool) {
		body, h, err := do(http.MethodGet, base+name+"?raw"+query, "", nil)
		if err != nil {
			r.add(notSeen, "download %s%s: %s", name, query, short(err.Error()))
			return nil, false
		}
		r.expect(strings.HasPrefix(h.Get("Content-Disposition"), "attachment"), "%s%s downloads as an attachment (%s)", name, query, h.Get("Content-Disposition"))
		return body, true
	}
	exact := func(body []byte, line string) bool { // the model may end the file with a newline or not
		return strings.TrimSuffix(string(body), "\n") == "# Probe\n"+line
	}
	if body, ok := download("report.md", ""); ok {
		r.expect(exact(body, "second: "+second), "report.md downloads exactly its latest revision (%s)", short(string(body)))
	}
	if rev, _ := report1.Data["revision_id"].(float64); rev <= 0 {
		r.add(notSeen, "report.md revision 1's event has no revision_id (%v)", report1.Data)
	} else if body, ok := download("report.md", fmt.Sprintf("&rev=%d", int64(rev))); ok {
		r.expect(exact(body, "first: "+first), "report.md's revision 1 is kept and downloads exactly (%s)", short(string(body)))
	}
	want, _ := base64.StdEncoding.DecodeString(artifactPNG)
	if body, ok := download("probe.png", ""); ok {
		r.expect(bytes.Equal(body, want), "probe.png downloads the checkout's exact bytes (%d bytes, %d committed)", len(body), len(want))
	}
	if body, _, err := do(http.MethodGet, base+"report.md", "", nil); err != nil {
		r.add(notSeen, "open report.md's page: %s", short(err.Error()))
	} else {
		r.expect(strings.Contains(string(body), "Published by the task"), "report.md's page names the task that published it")
	}
	if body, _, err := do(http.MethodGet, fmt.Sprintf("/%s/drive/-/artifacts?task=%d", k.repo, t.index), "", nil); err != nil {
		r.add(notSeen, "open the Drive's Artifacts view: %s", short(err.Error()))
	} else {
		r.expect(strings.Contains(string(body), "probe.png") && strings.Contains(string(body), "report.md"), "the Drive's Artifacts view lists the task's artifacts")
	}
	if engine != "claude" {
		return nil
	}
	return k.artifactSearchProbe(ctx, r, do, t.index, second)
}

// artifactSearchProbe checks the Drive search finds the published report.md by a word of its latest revision, with its
// task, once the index has it, then has a new task's planning turn find it with docs_search and read it with docs_read
// and its task.
func (k *check) artifactSearchProbe(ctx context.Context, r *report, do webDo, index int64, word string) error {
	label := fmt.Sprintf("Artifact of #%d", index)
	found := false
	for deadline := time.Now().Add(3 * time.Minute); !found && time.Now().Before(deadline); {
		body, _, err := do(http.MethodGet, "/"+k.repo+"/drive/-/search?q="+word, "", nil)
		if err != nil {
			r.add(notSeen, "search the Drive: %s", short(err.Error()))
			return nil
		}
		if found = strings.Contains(string(body), label); !found {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(5 * time.Second):
			}
		}
	}
	r.expect(found, "the Drive search finds report.md by its latest text, labelled %q, within 3 minutes", label)
	if !found {
		return nil
	}
	t, err := k.newTask(ctx, r, api.CreateAgentTaskOption{
		Title: "claude artifact search probe", Engine: "claude", Model: claudeModel, Mode: "plan",
		Text: "This tests the Drive tools; change nothing. Call docs_search with the query " + word + ", then read the artifact it finds with docs_read, " +
			"passing the task and path the search gave, and reply with the line of that file that contains " + word + ".",
	})
	if err != nil {
		return err
	}
	finished, err := t.wait(ctx, 10*time.Minute, "", func() bool {
		_, asked := t.find("approval.requested", nil)
		return asked || t.ended()
	})
	if err != nil {
		return err
	}
	if _, completed := t.lastCompleted(); !finished || !completed {
		r.add(notSeen, "artifact search turn didn't complete within 10 minutes: %s", t.outcome())
		if !finished {
			k.stop(ctx, r, t)
		}
		return nil
	}
	taskField := fmt.Sprintf(`"task":%d`, index)
	search, searched := t.find("tool.call", func(e event) bool { return strings.Contains(e.str("tool"), "docs_search") && t.ok(e) })
	res, _ := t.result(search.str("call_id"))
	r.expect(searched && strings.Contains(res.str("output"), taskField) && strings.Contains(res.str("output"), "report.md"),
		"docs_search answered report.md with its task (%s)", short(res.str("output")))
	read, readOK := t.find("tool.call", func(e event) bool { return strings.Contains(e.str("tool"), "docs_read") && t.ok(e) })
	res, _ = t.result(read.str("call_id"))
	r.expect(readOK && strings.Contains(res.str("output"), taskField) && strings.Contains(res.str("output"), word),
		"docs_read with the task read the artifact's latest revision (%s)", short(res.str("output")))
	r.expect(slices.ContainsFunc(t.all("message.agent", nil), func(e event) bool { return strings.Contains(e.str("text"), word) }), "the turn replied with the artifact's line")
	return nil
}

// historyProbe: past work in the agents' search. An issue, a pull
// request and a stopped task of the check's repo each hold a probe word, and another repo's issue a fourth; a turn's
// docs_search finds the first three by kind, docs_read reads the issue and the task's conversation, and the fourth,
// outside the turn's repo, is never found. Past tasks of other repos:
// the other repo's stopped task holds a fifth word, and a task of a throwaway second account's private repo, made while
// the check's account was its collaborator and no longer is, a sixth; the turn's docs_search with scope repos finds the
// fifth's task, naming its repo, docs_read reads it (its seventh word only there), and neither the sixth nor the other
// repo's issue is found. The second account, made a reader of the check's repo, sees those calls hidden and the seventh
// word nowhere. The second account needs a site administrator's token; without one, its half is reported not seen.
func (k *check) historyProbe(ctx context.Context, r *report) error {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	tag := hex.EncodeToString(b)
	var words [7]string // the issue's, the pull request's, the task's, the other repo's issue's and task's, the lost repo's task's, the other task's secret
	for i := range words {
		words[i] = fmt.Sprintf("hist%s%c", tag, 'a'+i)
	}
	var issue, pull struct {
		Number int64 `json:"number"`
	}
	if err := k.c.call(ctx, http.MethodPost, "/repos/"+k.repo+"/issues", map[string]any{"title": "History probe issue", "body": "The upload fails: " + words[0]}, &issue); err != nil {
		return fmt.Errorf("open the probe issue: %w", err)
	}
	if err := k.c.call(ctx, http.MethodPost, "/repos/"+k.repo+"/contents/history-probe.md", map[string]any{
		"content": base64.StdEncoding.EncodeToString([]byte("probe\n")), "message": "history probe", "branch": "main", "new_branch": "history-probe",
	}, nil); err != nil {
		return fmt.Errorf("commit the probe branch: %w", err)
	}
	if err := k.c.call(ctx, http.MethodPost, "/repos/"+k.repo+"/pulls", map[string]any{"title": "History probe pull", "body": "Retry the upload: " + words[1], "head": "history-probe", "base": "main"}, &pull); err != nil {
		return fmt.Errorf("open the probe pull request: %w", err)
	}
	past, err := k.newTask(ctx, r, api.CreateAgentTaskOption{Title: "History probe past task", Engine: "claude", Model: claudeModel, Mode: "plan", Text: "Change nothing; this task is only searched later: " + words[2]})
	if err != nil {
		return err
	}
	k.stop(ctx, r, past)
	other := "real-cli-check-history-" + tag
	k.mu.Lock()
	k.extraRepos = append(k.extraRepos, k.owner+"/"+other) // cleanup deletes it
	k.mu.Unlock()
	if err := k.c.call(ctx, http.MethodPost, "/user/repos", map[string]any{"name": other, "private": true, "auto_init": true, "default_branch": "main"}, nil); err != nil {
		return fmt.Errorf("create the other repo: %w", err)
	}
	if err := k.c.call(ctx, http.MethodPost, "/repos/"+k.owner+"/"+other+"/issues", map[string]any{"title": "Another repo's issue", "body": words[3]}, nil); err != nil {
		return fmt.Errorf("open the other repo's issue: %w", err)
	}
	otherPast, err := k.newTaskIn(ctx, r, k.owner+"/"+other, api.CreateAgentTaskOption{Title: "Another repo's past task", Engine: "claude", Model: claudeModel, Mode: "plan", Text: "Change nothing; this task is only searched later: " + words[4] + " " + words[6]})
	if err != nil {
		return err
	}
	k.stop(ctx, r, otherPast)
	them, lost, cleanup, err := k.historyLostRepo(ctx, r, tag, words[5])
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		r.add(notSeen, "a second account's repo the check's account can no longer read (it needs a site administrator): %v", err)
	}
	select { // the notifier and the task's stop push them to the worker at once; give it a moment
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(30 * time.Second):
	}

	t, err := k.newTask(ctx, r, api.CreateAgentTaskOption{
		Title: "claude history search probe", Engine: "claude", Model: claudeModel, Mode: "plan",
		Text: "This tests the search tools; change nothing. Call docs_search four times: with the query " + words[0] + " and in issues, with " + words[1] +
			" and in pulls, with " + words[2] + " and in tasks, and with " + words[3] + " and no in. Then call docs_read with the issue number the first search gave, " +
			"and docs_read with the task number the third search gave and no path. Then call docs_search with scope repos three times: with the query " + words[4] + ", with " + words[5] +
			" and with " + words[3] + ", and docs_read with the repo and task the first of those gave. Reply only with the issue, pull request and task numbers you found and how many results each scope repos search gave: never repeat words from what you read.",
	})
	if err != nil {
		return err
	}
	finished, err := t.wait(ctx, 10*time.Minute, "", func() bool {
		_, asked := t.find("approval.requested", nil)
		return asked || t.ended()
	})
	if err != nil {
		return err
	}
	if _, completed := t.lastCompleted(); !finished || !completed {
		r.add(notSeen, "history search turn didn't complete within 10 minutes: %s", t.outcome())
		if !finished {
			k.stop(ctx, r, t)
		}
		return nil
	}
	answer := func(tool string, match func(event) bool) string {
		call, ok := t.find("tool.call", func(e event) bool { return strings.Contains(e.str("tool"), tool) && t.ok(e) && match(e) })
		if !ok {
			return ""
		}
		res, _ := t.result(call.str("call_id"))
		return res.str("output")
	}
	query := func(word string) func(event) bool {
		return func(e event) bool { return e.input("query") == word }
	}
	found := []struct {
		kind, field string
	}{{"issue", fmt.Sprintf(`"issue":%d`, issue.Number)}, {"pull", fmt.Sprintf(`"issue":%d`, pull.Number)}, {"task", fmt.Sprintf(`"task":%d`, past.index)}}
	for i, f := range found {
		out := answer("docs_search", query(words[i]))
		r.expect(strings.Contains(out, `"kind":"`+f.kind+`"`) && strings.Contains(out, f.field), "docs_search found the %s by its probe word (%s)", f.kind, short(out))
	}
	out := answer("docs_search", query(words[3]))
	r.expect(out != "" && strings.Contains(out, `"files":[]`), "docs_search found nothing of another repo's issue (%s)", short(out))
	out = answer("docs_read", func(e event) bool {
		in, _ := e.Data["input"].(map[string]any)
		_, has := in["issue"]
		return has
	})
	r.expect(strings.Contains(out, words[0]), "docs_read read the issue (%s)", short(out))
	out = answer("docs_read", func(e event) bool {
		in, _ := e.Data["input"].(map[string]any)
		_, task := in["task"]
		_, path := in["path"]
		return task && !path
	})
	r.expect(strings.Contains(out, words[2]), "docs_read read the past task's conversation (%s)", short(out))

	repos := func(e event) bool { return e.input("scope") == "repos" || e.input("repo") != "" }
	out = answer("docs_search", func(e event) bool { return repos(e) && e.input("query") == words[4] })
	r.expect(strings.Contains(out, fmt.Sprintf(`"repo":%q`, k.owner+"/"+other)) && strings.Contains(out, fmt.Sprintf(`"task":%d`, otherPast.index)), "docs_search with scope repos found the other repo's past task, naming its repo (%s)", short(out))
	out = answer("docs_read", func(e event) bool { return e.input("repo") != "" })
	r.expect(strings.Contains(out, words[6]), "docs_read read the other repo's past task (%s)", short(out))
	out = answer("docs_search", func(e event) bool { return repos(e) && e.input("query") == words[3] })
	r.expect(out != "" && strings.Contains(out, `"files":[]`), "docs_search with scope repos found nothing of the other repo's issue (%s)", short(out))
	if them == nil {
		return nil
	}
	out = answer("docs_search", func(e event) bool { return repos(e) && e.input("query") == words[5] })
	r.expect(out != "" && strings.Contains(out, `"files":[]`) && !strings.Contains(out, lost), "docs_search with scope repos found nothing of a repo the check's account can no longer read (%s)", short(out))
	seenBy := &task{c: them, repo: t.repo, index: t.index, answered: map[string]bool{}, r: r}
	if err := seenBy.sync(ctx); err != nil {
		return fmt.Errorf("read the task as the second account: %w", err)
	}
	leaked := ""
	for _, e := range seenBy.events {
		if raw, _ := json.Marshal(e.Data); strings.Contains(string(raw), words[6]) && leaked == "" {
			leaked = e.Kind
		}
	}
	r.expect(leaked == "", "the second account sees nothing of the other repo's past task anywhere in the task (%s)", cmp.Or(leaked, "none"))
	calls, hidden := seenBy.all("tool.call", func(e event) bool { return e.input("scope") == "repos" }), 0
	for _, e := range calls {
		in, _ := e.Data["input"].(map[string]any)
		if res, ok := seenBy.result(e.str("call_id")); ok && len(in) == 1 && strings.Contains(res.str("output"), "only the person whose turn it was sees") {
			hidden++
		}
	}
	r.expect(len(calls) >= 4 && hidden == len(calls), "the second account sees the scope repos calls with only their scope and a hidden answer (%d of %d)", hidden, len(calls))
	return nil
}

// historyLostRepo makes a throwaway second account with a private repo the check's account works in as a collaborator,
// where it leaves a stopped task holding word, then loses access to; the second account becomes a reader of the
// check's repo, to read its task as someone else. cleanup, set once the account exists, deletes it with its repo.
func (k *check) historyLostRepo(ctx context.Context, r *report, tag, word string) (them *client, repo string, cleanup func(), err error) {
	login, password := "rcc-hist-"+tag, "Rcc-hist-"+tag+"-pw1"
	if err := k.c.call(ctx, http.MethodPost, "/admin/users", map[string]any{"username": login, "email": login + "@example.com", "password": password, "must_change_password": false}, nil); err != nil {
		return nil, "", nil, err
	}
	cleanup = func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := k.c.call(ctx, http.MethodDelete, "/admin/users/"+login+"?purge=true", nil, nil); err != nil {
			r.add(note, "delete the second account %s: %v", login, err)
		}
	}
	them = &client{base: k.c.base, auth: "Basic " + base64.StdEncoding.EncodeToString([]byte(login+":"+password)), hc: http.Client{Timeout: 30 * time.Second}}
	repo = login + "/lost-" + tag
	if err := them.call(ctx, http.MethodPost, "/user/repos", map[string]any{"name": "lost-" + tag, "private": true, "auto_init": true, "default_branch": "main"}, nil); err != nil {
		return nil, "", cleanup, fmt.Errorf("create the second account's repo: %w", err)
	}
	if err := them.call(ctx, http.MethodPut, "/repos/"+repo+"/collaborators/"+k.owner, map[string]string{"permission": "write"}, nil); err != nil {
		return nil, "", cleanup, fmt.Errorf("add the check's account to it: %w", err)
	}
	lost, err := k.newTaskIn(ctx, r, repo, api.CreateAgentTaskOption{Title: "A lost repo's past task", Engine: "claude", Model: claudeModel, Mode: "plan", Text: "Change nothing; this task is only searched later: " + word})
	if err != nil {
		return nil, "", cleanup, err
	}
	k.stop(ctx, r, lost)
	if err := them.call(ctx, http.MethodDelete, "/repos/"+repo+"/collaborators/"+k.owner, nil, nil); err != nil {
		return nil, "", cleanup, fmt.Errorf("remove the check's account from it: %w", err)
	}
	if err := k.c.call(ctx, http.MethodPut, "/repos/"+k.repo+"/collaborators/"+login, map[string]string{"permission": "read"}, nil); err != nil {
		return nil, "", cleanup, fmt.Errorf("make the second account a reader: %w", err)
	}
	return them, repo, cleanup, nil
}

// moveWorkflows are the migrated repo's workflow files: one with events a trigger has and a condition on
// github.event_name, one using a secret and a runner label the node may lack.
var moveWorkflows = map[string]string{
	".github/workflows/ci.yml": "name: CI\non:\n  push:\n    branches: [main]\n  pull_request:\njobs:\n  test:\n    runs-on: ubuntu-latest\n" +
		"    steps:\n      - uses: actions/checkout@v4\n      - run: echo pushed\n        if: github.event_name == 'push'\n",
	".github/workflows/release.yml": "name: Release\non:\n  release:\n    types: [published]\njobs:\n  publish:\n    runs-on: ubuntu-latest\n" +
		"    steps:\n      - run: echo \"${{ secrets.DEPLOY_TOKEN }}\" | wc -c\n",
}

// workflowMove runs #635's move end to end: a repo with workflow files, the Triggers card's button (making the pipeline
// repo), the agent's pipeline pull request, which it merges on a card, the start rules its files' on: make, turned off,
// its own pull request removing the workflows, and the start rules turning on when that merges.
func (k *check) workflowMove(ctx context.Context, r *report) error {
	name := path.Base(k.repo) + "-move"
	repo, ci := k.owner+"/"+name, k.owner+"/"+name+"-ci"
	own := func(name string) { // cleanup deletes it
		k.mu.Lock()
		k.extraRepos = append(k.extraRepos, name)
		k.mu.Unlock()
	}
	err := k.c.call(ctx, http.MethodPost, "/user/repos", map[string]any{
		"name": name, "private": true, "auto_init": true, "default_branch": "main", "readme": "Default",
		"description": "Anorak's real-CLI check, workflow move (#635); deleted when the check ends",
	}, nil)
	if a, ok := errors.AsType[*apiError](err); !ok || a.status >= 500 { // made, or maybe made with its answer lost
		own(repo)
	}
	if err != nil {
		return fmt.Errorf("create %s: %w", repo, err)
	}
	err = k.c.call(ctx, http.MethodGet, "/repos/"+ci, nil, nil)
	if a, ok := errors.AsType[*apiError](err); !ok || a.status != http.StatusNotFound {
		return fmt.Errorf("%s must not exist before the move makes it: %v", ci, err)
	}
	own(ci) // the button makes it
	for _, p := range slices.Sorted(maps.Keys(moveWorkflows)) {
		if err := k.c.call(ctx, http.MethodPost, "/repos/"+repo+"/contents/"+p, map[string]any{
			"content": base64.StdEncoding.EncodeToString([]byte(moveWorkflows[p])), "message": "add " + p, "branch": "main",
		}, nil); err != nil {
			return fmt.Errorf("commit %s: %w", p, err)
		}
	}

	do, err := k.webSession(ctx)
	if err != nil {
		return err
	}
	triggers, _, err := do(http.MethodGet, "/"+repo+"/triggers", "", nil)
	if err != nil {
		return err
	}
	r.expect(strings.Contains(string(triggers), `id="move-workflows"`) && strings.Contains(string(triggers), "2 workflows found"), "the Triggers tab offers to move the 2 workflows")
	form := url.Values{"ci_link": {"create"}, "ci_name": {name + "-ci"}, "redirect_to": {"/" + repo + "/triggers"}}
	if _, _, err := do(http.MethodPost, "/"+repo+"/triggers/move-workflows", "application/x-www-form-urlencoded", strings.NewReader(form.Encode())); err != nil {
		return fmt.Errorf("click Move them to pipelines: %w", err)
	}
	var tasks []*api.AgentTask
	if err := k.c.call(ctx, http.MethodGet, "/repos/"+repo+"/agents/tasks?limit=5", nil, &tasks); err != nil {
		return err
	}
	if len(tasks) != 1 {
		r.add(notSeen, "the button started %d tasks, not one", len(tasks))
		return nil
	}
	t := &task{c: k.c, repo: repo, index: tasks[0].Index, answered: map[string]bool{}, r: r}
	if err := t.sync(ctx); err != nil {
		return err
	}
	r.add(note, "task #%d %q: %s %s, %s mode", t.index, t.info.Title, t.info.Engine, cmp.Or(t.info.Model, "default model"), t.info.Phase)
	if t.info.Reviews {
		off := false
		if err := k.c.call(ctx, http.MethodPost, t.path("/settings"), api.AgentSettingsOption{Engine: t.info.Engine, Model: t.info.Model, Reviews: &off}, nil); err != nil {
			k.stop(ctx, r, t)
			return fmt.Errorf("turn the task's reviews off: %w", err)
		}
	}
	first, _ := t.find("task.created", nil)
	r.expect(strings.Contains(first.str("text"), "in "+ci+".") && strings.Contains(first.str("text"), "ci.yml (name CI; events push, pull_request)"), "the first message is the fixed prompt with the repo's facts")

	// steps 1 to 3 in one turn: the pipeline files written in the task's draft, made ready (the chat's draft card) and
	// promoted on merge_pipeline_change's card, the start rules the promote makes, turned off, then this repo's pull
	// request removing the workflows
	if done, err := k.moveTurn(ctx, r, t, "steps 1 to 3", 0); !done {
		return err
	}
	var pulls []*api.PullRequest
	if err := k.c.call(ctx, http.MethodGet, "/repos/"+ci+"/pulls?state=all", nil, &pulls); err != nil {
		return err
	}
	if len(pulls) != 1 {
		r.add(notSeen, "step 1: %d pull requests in %s, not one: %s", len(pulls), ci, t.outcome())
		k.stopIfActive(ctx, r, t)
		return nil
	}
	_, card := t.find("pipeline_draft.ready", nil)
	r.expect(card, "step 1: propose_pipeline_change put the draft's card in the chat")
	_, asked := t.find("approval.requested", func(e event) bool { return e.str("tool") == "merge_pipeline_change" })
	r.expect(asked && pulls[0].HasMerged, "step 1: the agent promoted the draft (%s#%d) through merge_pipeline_change's card", ci, pulls[0].Index)
	var files []*api.ChangedFile
	if err := k.c.call(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d/files", ci, pulls[0].Index), nil, &files); err != nil {
		return err
	}
	var added []string
	for _, f := range files {
		added = append(added, f.Filename)
	}
	r.expect(slices.Contains(added, name+"/ci.yml") && slices.Contains(added, name+"/release.yml"), "step 1: %s#%d adds %s/ci.yml and %s/release.yml (%s)", ci, pulls[0].Index, name, name, strings.Join(added, ", "))
	pipelines, err := k.movePipelines(ctx, repo)
	if err != nil {
		return err
	}
	ciPipeline := slices.IndexFunc(pipelines, func(p agent.PipelineSummary) bool { return p.Source.Pipelines == name+"/ci.yml" })
	r.expect(ciPipeline >= 0 && !pipelines[ciPipeline].Enabled && pipelines[ciPipeline].StartRuleFile == name+"/ci.yml",
		"step 2: the merge made %s/ci.yml's start rule, turned off (%d pipelines)", name, len(pipelines))
	if ciPipeline >= 0 {
		var types []string
		for _, tr := range pipelines[ciPipeline].Triggers {
			types = append(types, tr.Type)
		}
		r.expect(slices.Contains(types, "push") && slices.Contains(types, "pull_request"), "step 2: its events are the workflow's push and pull_request (%s)", strings.Join(types, ", "))
	}
	var opened api.AgentCommandResult
	if err := k.c.call(ctx, http.MethodPost, t.path("/pull"), map[string]any{}, &opened); err != nil {
		return fmt.Errorf("open the task's pull request: %w", err)
	}
	if err := k.c.call(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d/files", repo, opened.PRIndex), nil, &files); err != nil {
		return err
	}
	removed := map[string]bool{}
	for _, f := range files {
		removed[f.Filename] = f.Status == "deleted"
	}
	r.expect(removed[".github/workflows/ci.yml"], "step 3: %s#%d removes .github/workflows/ci.yml", repo, opened.PRIndex)
	if err := k.c.call(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/pulls/%d/merge", repo, opened.PRIndex), map[string]any{"Do": "merge"}, nil); err != nil {
		return fmt.Errorf("merge %s#%d: %w", repo, opened.PRIndex, err)
	}
	if ciPipeline >= 0 {
		on := false
		for deadline := time.Now().Add(30 * time.Second); !on && time.Now().Before(deadline); time.Sleep(2 * time.Second) {
			if pipelines, err = k.movePipelines(ctx, repo); err != nil {
				return err
			}
			i := slices.IndexFunc(pipelines, func(p agent.PipelineSummary) bool { return p.Source.Pipelines == name+"/ci.yml" })
			on = i >= 0 && pipelines[i].Enabled
		}
		r.expect(on, "the merge turned the trigger on")
	}

	// step 4: what didn't carry over, in the agent's last reply
	reply, _ := t.last("message.agent")
	text := reply.str("text")
	r.expect(strings.Contains(text, "DEPLOY_TOKEN"), "step 4: the report names the DEPLOY_TOKEN secret")
	r.expect(strings.Contains(text, "ubuntu-latest"), "step 4: the report names the ubuntu-latest label")
	r.add(note, "last reply: %s", shortN(text, 600))
	k.stopIfActive(ctx, r, t)
	return nil
}

// moveTurn waits up to 25 minutes for a turn started after event since to end, allowing each card once; false when it
// didn't complete, and an error only when the check itself failed.
func (k *check) moveTurn(ctx context.Context, r *report, t *task, step string, since int64) (bool, error) {
	finished, err := t.wait(ctx, 25*time.Minute, "allow_once", func() bool {
		started, ok := t.last("turn.started")
		return ok && started.Seq > since && t.ended()
	})
	if err != nil {
		k.stopIfActive(ctx, r, t)
		return false, err
	}
	if _, completed := t.lastCompleted(); !finished || !completed {
		r.add(notSeen, "%s: the turn didn't complete within 25 minutes: %s", step, t.outcome())
		k.stopIfActive(ctx, r, t)
		return false, nil
	}
	r.add(seen, "%s: the turn completed", step)
	return true, nil
}

func (k *check) stopIfActive(ctx context.Context, r *report, t *task) {
	if t.active() {
		k.stop(ctx, r, t)
	}
}

func (k *check) movePipelines(ctx context.Context, repo string) ([]agent.PipelineSummary, error) {
	var list agent.PipelineList
	if err := k.c.call(ctx, http.MethodGet, "/repos/"+repo+"/pipelines", nil, &list); err != nil {
		return nil, fmt.Errorf("list %s's pipelines: %w", repo, err)
	}
	return list.Pipelines, nil
}

// rcloneVersion is the rclone the webdav scenario downloads into a folder of its own and deletes after, as the check
// installs nothing on the node; rcloneSHA256 is its linux-amd64 zip's line in the release's SHA256SUMS, signed by
// rclone's release key FBF737ECE9F8AB18604BD2AC93935E02FF3B54FA.
const (
	rcloneVersion = "v1.76.0"
	rcloneSHA256  = "b00f00b3266c3764413afe599d3ec316f6f43b3e0ea8a0bc1d186d2133e46df7"
)

// davUser is the throwaway account the webdav scenario mounts as, with its two tokens.
type davUser struct {
	login, password, write, read string
}

type davAnswer struct {
	status int
	header http.Header
	body   string
}

// dav sends one WebDAV request for p under /-/drive/, signed in as user with secret when user isn't "".
func (k *check) dav(ctx context.Context, method, p, user, secret, body string, hdr ...string) (davAnswer, error) {
	parts := strings.Split(p, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	req, err := http.NewRequestWithContext(ctx, method, k.c.base+"/-/drive/"+strings.Join(parts, "/"), strings.NewReader(body))
	if err != nil {
		return davAnswer{}, err
	}
	if user != "" {
		req.SetBasicAuth(user, secret)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := k.c.hc.Do(req)
	if err != nil {
		return davAnswer{}, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	return davAnswer{status: resp.StatusCode, header: resp.Header, body: string(b)}, err
}

// davWait waits up to 30 seconds for p to hold want, or to be gone when want is "", as a mount uploads after a close,
// and says what it last saw.
func (k *check) davWait(ctx context.Context, u davUser, p, want string) (bool, string) {
	last := ""
	for deadline := time.Now().Add(30 * time.Second); ; {
		a, err := k.dav(ctx, http.MethodGet, p, u.login, u.write, "")
		switch {
		case err != nil:
			last = err.Error()
		case want == "" && a.status == http.StatusNotFound, want != "" && a.status == http.StatusOK && a.body == want:
			return true, fmt.Sprintf("HTTP %d", a.status)
		default:
			last = fmt.Sprintf("HTTP %d, %d bytes", a.status, len(a.body))
		}
		if !time.Now().Before(deadline) || ctx.Err() != nil {
			return false, last
		}
		time.Sleep(time.Second)
	}
}

var (
	davRevRow = regexp.MustCompile(`(?s)<span role="cell">(\d+)(.*?)class="docs-by" role="cell">(.*?)</span>`)
	davTag    = regexp.MustCompile(`<[^>]*>`)
)

// davHistory reads a Drive file's history page at link and reports whether it shows revisions n down to 1, all by
// login, the first marked latest, with the rows it saw.
func davHistory(do webDo, link string, n int, login string) (bool, string) {
	page, _, err := do(http.MethodGet, link+"?history", "", nil)
	if err != nil {
		return false, err.Error()
	}
	rows := davRevRow.FindAllSubmatch(page, -1)
	ok := len(rows) == n
	var got []string
	for i, m := range rows {
		num, _ := strconv.Atoi(string(m[1]))
		latest := bytes.Contains(m[2], []byte("docs-latest"))
		by := strings.TrimSpace(html.UnescapeString(davTag.ReplaceAllString(string(m[3]), "")))
		got = append(got, fmt.Sprintf("%d%s by %s", num, map[bool]string{true: " (latest)"}[latest], by))
		ok = ok && num == n-i && latest == (i == 0) && by == login
	}
	return ok, cmp.Or(strings.Join(got, ", "), "no revisions")
}

type rclone struct {
	bin     string
	env     []string
	secrets []string
}

// fetchRclone downloads the pinned rclone into dir, checks the zip's SHA256 and answers the binary's path.
func fetchRclone(ctx context.Context, dir string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	name := "rclone-" + rcloneVersion + "-linux-amd64"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://downloads.rclone.org/"+rcloneVersion+"/"+name+".zip", nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("the node can't download it: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the download answered HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 100*1024*1024))
	if err != nil {
		return "", fmt.Errorf("the node can't download it: %w", err)
	}
	if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != rcloneSHA256 {
		return "", fmt.Errorf("the zip's SHA256 is %x, not the pinned %s", sum, rcloneSHA256)
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return "", err
	}
	in, err := zr.Open(name + "/rclone")
	if err != nil {
		return "", err
	}
	defer in.Close()
	bin := filepath.Join(dir, "rclone")
	out, err := os.OpenFile(bin, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return "", err
	}
	return bin, out.Close()
}

// newRclone readies rclone with two remotes of the mount, anorak: with the write token and anorakro: with the read one,
// in the environment rather than a config file or the command line.
func (k *check) newRclone(ctx context.Context, dir string, u davUser) (*rclone, error) {
	bin, err := fetchRclone(ctx, dir)
	if err != nil {
		return nil, err
	}
	conf := filepath.Join(dir, "rclone.conf")
	if err := os.WriteFile(conf, nil, 0o600); err != nil { // so rclone doesn't note its absence in every error
		return nil, err
	}
	rc := &rclone{bin: bin, secrets: []string{u.password, u.write, u.read}}
	rc.env = append(os.Environ(), "RCLONE_CONFIG="+conf, "RCLONE_CACHE_DIR="+filepath.Join(dir, "cache"),
		"RCLONE_RETRIES=1", "RCLONE_LOW_LEVEL_RETRIES=2") // a refusal is expected, never worth retrying
	for _, remote := range []struct{ name, token string }{{"ANORAK", u.write}, {"ANORAKRO", u.read}} {
		obscured, err := rc.run(ctx, remote.token, "obscure", "-")
		if err != nil {
			return nil, err
		}
		rc.env = append(rc.env, "RCLONE_CONFIG_"+remote.name+"_TYPE=webdav", "RCLONE_CONFIG_"+remote.name+"_URL="+k.c.base+"/-/drive/",
			"RCLONE_CONFIG_"+remote.name+"_VENDOR=other", "RCLONE_CONFIG_"+remote.name+"_USER="+u.login,
			"RCLONE_CONFIG_"+remote.name+"_PASS="+strings.TrimSpace(obscured))
	}
	return rc, nil
}

func (rc *rclone) run(ctx context.Context, stdin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, rc.bin, args...)
	cmd.Env, cmd.Stdin = rc.env, strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		err = fmt.Errorf("rclone %s: %w: %s", args[0], err, rc.hide(stderr.String()))
	}
	return string(out), err
}

func (rc *rclone) hide(s string) string {
	for _, secret := range rc.secrets {
		s = strings.ReplaceAll(s, secret, "<secret>")
	}
	return s
}

var rcloneDirLine = regexp.MustCompile(`(?m)^\s*-?\d+ \S+ \S+\s+-?\d+ (.+)$`)

// lsd answers the folder names rclone lsd lists in remote.
func (rc *rclone) lsd(ctx context.Context, remote string) ([]string, error) {
	out, err := rc.run(ctx, "", "lsd", remote)
	var names []string
	for _, m := range rcloneDirLine.FindAllStringSubmatch(out, -1) {
		names = append(names, m[1])
	}
	return names, err
}

// copyTo uploads content as remote with rclone copyto, from a file in dir.
func (rc *rclone) copyTo(ctx context.Context, dir, content, remote string) error {
	f, err := os.CreateTemp(dir, "probe-*.txt")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	_, err = rc.run(ctx, "", "copyto", "--ignore-times", f.Name(), remote)
	return err
}

func errText(err error, otherwise string) string {
	if err != nil {
		return err.Error()
	}
	return otherwise
}

// webdav mounts the Drive over WebDAV as a throwaway account
// with a private repo of its own, with a downloaded rclone: the mount's top and owner folders, two writes that the Drive
// tab shows as revisions 1 and 2 by the account, a read back, its own Drive, a read-only token's write refused (403),
// the check's private repo refused (404), then rclone mount when the node has FUSE, and gio and davfs2 when installed.
func (k *check) webdav(ctx context.Context, r *report) error {
	a, err := k.dav(ctx, "PROPFIND", "", "", "", "", "Depth", "0")
	if err != nil {
		return fmt.Errorf("probe /-/drive/: %w", err)
	}
	if a.status != http.StatusUnauthorized || !strings.Contains(a.header.Get("WWW-Authenticate"), "Basic") {
		r.add(notSeen, "no /-/drive on this build: PROPFIND without a password answered HTTP %d, not 401", a.status)
		return nil
	}
	r.add(seen, "/-/drive/ asks for a password (HTTP 401, Basic)")

	b := make([]byte, 6)
	_, _ = rand.Read(b)
	u := davUser{login: "rcw-" + hex.EncodeToString(b), password: "Rcw-" + hex.EncodeToString(b) + "-pw1"}
	if err := k.c.call(ctx, http.MethodPost, "/admin/users", map[string]any{"username": u.login, "email": u.login + "@example.com", "password": u.password, "must_change_password": false}, nil); err != nil {
		return fmt.Errorf("make the account to mount as (it needs a site administrator): %w", err)
	}
	defer func() { // its repo and tokens go with it
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := k.c.call(ctx, http.MethodDelete, "/admin/users/"+u.login+"?purge=true", nil, nil); err != nil {
			r.add(note, "delete the account %s: %v", u.login, err)
		}
	}()
	repoName := "webdav-probe"
	if err := k.c.call(ctx, http.MethodPost, "/admin/users/"+u.login+"/repos", map[string]any{"name": repoName, "private": true, "auto_init": true, "default_branch": "main"}, nil); err != nil {
		return fmt.Errorf("make the account's repo: %w", err)
	}
	as := &client{base: k.c.base, auth: "Basic " + base64.StdEncoding.EncodeToString([]byte(u.login+":"+u.password)), hc: http.Client{Timeout: 30 * time.Second}}
	for _, t := range []struct {
		scope string
		into  *string
	}{{"write:repository", &u.write}, {"read:repository", &u.read}} {
		var token api.AccessToken
		if err := as.call(ctx, http.MethodPost, "/users/"+u.login+"/tokens", api.CreateAccessTokenOption{Name: "webdav " + t.scope, Scopes: []string{t.scope}}, &token); err != nil {
			return fmt.Errorf("make a %s token: %w", t.scope, err)
		}
		*t.into = token.Token
	}
	repoDir := u.login + "/" + repoName + "/webdav"
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, p := range []string{repoDir + "/", u.login + "/" + repoName + "/ro-token.txt", "My Drive/webdav/"} {
			if a, err := k.dav(ctx, http.MethodDelete, p, u.login, u.write, ""); err != nil || a.status != http.StatusNoContent && a.status != http.StatusNotFound {
				r.add(note, "delete %s from the mount: %s", p, errText(err, fmt.Sprintf("HTTP %d", a.status)))
			}
		}
	}()
	do, err := k.webSessionAs(ctx, u.login, u.password, "/"+u.login+"/"+repoName+"/drive")
	if err != nil {
		return err
	}

	exe, _ := os.Executable()
	dir, err := os.MkdirTemp(filepath.Dir(exe), "webdav-") // beside the check, which the workflow deletes after too
	if err != nil {
		return err
	}
	keep := false // a mount still in it, whose files a removal would delete
	defer func() {
		if !keep {
			_ = os.RemoveAll(dir)
		}
	}()
	rc, err := k.newRclone(ctx, dir, u)
	if err != nil {
		r.add(notSeen, "rclone %s, downloaded and checked against its pinned SHA256: %s", rcloneVersion, short(err.Error()))
	} else {
		r.add(seen, "rclone %s downloaded, its SHA256 as pinned", rcloneVersion)
		if err := k.davRclone(ctx, r, rc, dir, u, repoDir, do); err != nil {
			return err
		}
		keep = !k.davMount(ctx, r, rc, dir, u, repoDir, do)
	}

	a, err = k.dav(ctx, "PROPFIND", k.repo+"/", u.login, u.write, "", "Depth", "0")
	r.expect(err == nil && a.status == http.StatusNotFound, "the check's private repo, which %s can't read, answers 404 (%s)", u.login, errText(err, fmt.Sprintf("HTTP %d", a.status)))
	a, err = k.dav(ctx, http.MethodPut, u.login+"/"+repoName+"/ro-token.txt", u.login, u.read, "read-only\n")
	r.expect(err == nil && a.status == http.StatusForbidden, "a PUT with the read-only token answers 403 (%s)", errText(err, fmt.Sprintf("HTTP %d", a.status)))
	k.davGio(ctx, r, dir, u, repoDir)
	davfs2(r)
	return nil
}

// davRclone has rclone list the mount, write a repo's Drive twice and its own Drive once, read them back, and be
// refused a read-only write and the check's private repo.
func (k *check) davRclone(ctx context.Context, r *report, rc *rclone, dir string, u davUser, repoDir string, do webDo) error {
	names, err := rc.lsd(ctx, "anorak:")
	r.expect(err == nil && slices.Contains(names, "My Drive") && slices.Contains(names, u.login) && !slices.Contains(names, k.owner),
		"rclone lsd of the top lists My Drive and %s, not %s (%s)", u.login, k.owner, short(errText(err, strings.Join(names, ", "))))
	names, err = rc.lsd(ctx, "anorak:"+u.login)
	r.expect(err == nil && slices.Contains(names, path.Base(path.Dir(repoDir))), "rclone lsd of %s lists its repo (%s)", u.login, short(errText(err, strings.Join(names, ", "))))

	words := make([]byte, 6)
	_, _ = rand.Read(words)
	first, second := "first: alpha"+hex.EncodeToString(words[:3])+"\n", "second: omega"+hex.EncodeToString(words[3:])+" again\n"
	probe, link := repoDir+"/probe.txt", "/"+path.Dir(repoDir)+"/drive/webdav/probe.txt"
	for n, content := range []string{first, second} {
		err := rc.copyTo(ctx, dir, content, "anorak:"+probe)
		r.expect(err == nil, "rclone copyto into the repo's Drive, write %d (%s)", n+1, short(errText(err, "ok")))
		if err == nil {
			ok, rows := davHistory(do, link, n+1, u.login)
			r.expect(ok, "the Drive tab's history shows revision %d by %s (%s)", n+1, u.login, short(rows))
		}
	}
	out, err := rc.run(ctx, "", "cat", "anorak:"+probe)
	r.expect(err == nil && out == second, "rclone cat reads the second write back (%s)", short(errText(err, out)))
	out, err = rc.run(ctx, "", "cat", "anorakro:"+probe)
	r.expect(err == nil && out == second, "rclone cat with the read-only token reads it too (%s)", short(errText(err, out)))

	mine := "mine: " + hex.EncodeToString(words) + "\n"
	err = rc.copyTo(ctx, dir, mine, "anorak:My Drive/webdav/mine.txt")
	if err == nil {
		out, err = rc.run(ctx, "", "cat", "anorak:My Drive/webdav/mine.txt")
	}
	r.expect(err == nil && out == mine, "rclone copyto and cat in My Drive (%s)", short(errText(err, out)))
	if err == nil {
		ok, rows := davHistory(do, "/user/settings/drive/webdav/mine.txt", 1, u.login)
		r.expect(ok, "the own Drive's history shows revision 1 by %s (%s)", u.login, short(rows))
	}

	err = rc.copyTo(ctx, dir, "read-only\n", "anorakro:"+repoDir+"/ro.txt")
	r.expect(err != nil, "rclone copyto with the read-only token fails (%s)", short(errText(err, "it went through")))
	_, err = rc.lsd(ctx, "anorak:"+k.repo)
	r.expect(err != nil, "rclone lsd of the check's private repo fails (%s)", short(errText(err, "it listed it")))
	return ctx.Err()
}

// timed runs f, giving up after 30 seconds, as a hung mount never answers.
func timed[T any](f func() (T, error)) (T, error) {
	type answer struct {
		v   T
		err error
	}
	done := make(chan answer, 1)
	go func() {
		v, err := f()
		done <- answer{v, err}
	}()
	select {
	case a := <-done:
		return a.v, a.err
	case <-time.After(30 * time.Second):
		var zero T
		return zero, errors.New("the mount didn't answer within 30 seconds")
	}
}

func isMounted(dir string) bool {
	info, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return false
	}
	for line := range strings.SplitSeq(string(info), "\n") {
		if f := strings.Fields(line); len(f) > 4 && f[4] == dir {
			return true
		}
	}
	return false
}

// davMount mounts the Drive with rclone mount, when the node has FUSE, and lists, reads, copies, makes a folder and
// moves in it as a file manager would; false when it couldn't unmount.
func (k *check) davMount(ctx context.Context, r *report, rc *rclone, dir string, u davUser, repoDir string, do webDo) bool {
	fusermount := ""
	for _, name := range []string{"fusermount3", "fusermount"} {
		if p, err := exec.LookPath(name); err == nil && fusermount == "" {
			fusermount = p
		}
	}
	f, err := os.OpenFile("/dev/fuse", os.O_RDWR, 0)
	if err != nil {
		r.add(note, "rclone mount skipped: /dev/fuse doesn't open (%v)", err)
		return true
	}
	f.Close()
	if fusermount == "" {
		r.add(note, "rclone mount skipped: no fusermount3 or fusermount on the node")
		return true
	}
	mnt := filepath.Join(dir, "mnt")
	logFile := filepath.Join(dir, "mount.log")
	if err := os.Mkdir(mnt, 0o700); err != nil {
		r.add(notSeen, "rclone mount: %v", err)
		return true
	}
	cmd := exec.Command(rc.bin, "mount", "anorak:", mnt, "--vfs-cache-mode", "writes", "--vfs-write-back", "1s", "--dir-cache-time", "2s", "--log-file", logFile)
	cmd.Env = rc.env
	if err := cmd.Start(); err != nil {
		r.add(notSeen, "rclone mount: %v", err)
		return true
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	logTail := func() string {
		b, _ := os.ReadFile(logFile)
		lines := strings.Split(strings.TrimSpace(rc.hide(string(b))), "\n")
		return strings.Join(lines[max(0, len(lines)-3):], " / ")
	}
	mounted := false
	for deadline := time.Now().Add(30 * time.Second); !mounted && time.Now().Before(deadline); {
		select {
		case err := <-exited:
			r.add(notSeen, "rclone mount ended before mounting: %v: %s", err, short(logTail()))
			return true
		case <-time.After(500 * time.Millisecond):
			mounted = isMounted(mnt)
		}
	}
	if mounted {
		k.davMountSteps(ctx, r, mnt, u, repoDir, do)
	} else {
		r.add(notSeen, "rclone mount didn't mount within 30 seconds: %s", short(logTail()))
	}

	_ = cmd.Process.Signal(syscall.SIGTERM) // rclone unmounts when it stops
	select {
	case <-exited:
	case <-time.After(20 * time.Second):
		_ = exec.Command(fusermount, "-uz", mnt).Run()
		_ = cmd.Process.Kill()
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
		}
	}
	if isMounted(mnt) {
		r.add(notSeen, "rclone mount is still mounted after it stopped; its folder is left for the workflow's cleanup")
		return false
	}
	if mounted {
		r.add(seen, "rclone mount unmounted when it stopped")
	}
	return true
}

func (k *check) davMountSteps(ctx context.Context, r *report, mnt string, u davUser, repoDir string, do webDo) {
	local := func(p string) string { return filepath.Join(mnt, filepath.FromSlash(p)) }
	names, err := timed(func() ([]string, error) {
		entries, err := os.ReadDir(mnt)
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return names, err
	})
	r.expect(err == nil && slices.Contains(names, "My Drive") && slices.Contains(names, u.login), "ls of the mount lists My Drive and %s (%s)", u.login, short(errText(err, strings.Join(names, ", "))))
	probe, err := timed(func() ([]byte, error) { return os.ReadFile(local(repoDir + "/probe.txt")) })
	r.expect(err == nil && strings.HasPrefix(string(probe), "second: "), "cat of the probe on the mount reads its second write (%s)", short(errText(err, string(probe))))

	b := make([]byte, 4)
	_, _ = rand.Read(b)
	copied, inner := "copied "+hex.EncodeToString(b)+"\n", "inner "+hex.EncodeToString(b)+"\n"
	_, err = timed(func() (any, error) { return nil, os.WriteFile(local(repoDir+"/mount-cp.txt"), []byte(copied), 0o600) })
	ok, last := false, errText(err, "")
	if err == nil {
		ok, last = k.davWait(ctx, u, repoDir+"/mount-cp.txt", copied)
	}
	r.expect(ok, "cp onto the mount reaches the Drive (%s)", short(last))
	if ok {
		ok, rows := davHistory(do, "/"+path.Dir(repoDir)+"/drive/webdav/mount-cp.txt", 1, u.login)
		r.expect(ok, "the Drive tab's history of the copied file shows revision 1 by %s (%s)", u.login, short(rows))
	}
	_, err = timed(func() (any, error) {
		if err := os.Mkdir(local(repoDir+"/mount-dir"), 0o700); err != nil {
			return nil, err
		}
		return nil, os.WriteFile(local(repoDir+"/mount-dir/inner.txt"), []byte(inner), 0o600)
	})
	ok, last = false, errText(err, "")
	if err == nil {
		ok, last = k.davWait(ctx, u, repoDir+"/mount-dir/inner.txt", inner)
	}
	r.expect(ok, "mkdir and cp into the new folder reach the Drive (%s)", short(last))
	_, err = timed(func() (any, error) {
		return nil, os.Rename(local(repoDir+"/mount-cp.txt"), local(repoDir+"/mount-dir/moved.txt"))
	})
	ok, last = false, errText(err, "")
	if err == nil {
		moved, to := k.davWait(ctx, u, repoDir+"/mount-dir/moved.txt", copied)
		gone, from := k.davWait(ctx, u, repoDir+"/mount-cp.txt", "")
		ok, last = moved && gone, "new path "+to+", old path "+from
	}
	r.expect(ok, "mv on the mount moves the file in the Drive (%s)", short(last))
}

// davGio mounts the Drive with GNOME's gio in a D-Bus session of its own, when gio and gvfs's WebDAV backend are
// installed, lists its top and copies a file in.
func (k *check) davGio(ctx context.Context, r *report, dir string, u davUser, repoDir string) {
	var missing []string
	tools := map[string]string{}
	for _, name := range []string{"gio", "dbus-run-session"} {
		if p, err := exec.LookPath(name); err == nil {
			tools[name] = p
		} else {
			missing = append(missing, name)
		}
	}
	if !slices.ContainsFunc([]string{"/usr/libexec/gvfsd-dav", "/usr/lib/gvfs/gvfsd-dav"}, func(p string) bool { _, err := os.Stat(p); return err == nil }) {
		missing = append(missing, "gvfsd-dav")
	}
	if len(missing) > 0 {
		r.add(note, "gio mount not tried: %s isn't installed on the node, and the check installs nothing", strings.Join(missing, ", "))
		return
	}
	base, err := url.Parse(k.c.base + "/-/drive/")
	if err != nil {
		r.add(notSeen, "gio mount: %v", err)
		return
	}
	base.Scheme = map[string]string{"http": "dav", "https": "davs"}[base.Scheme]
	base.User = url.User(u.login)
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	content := "gio " + hex.EncodeToString(b) + "\n"
	src := filepath.Join(dir, "gio.txt")
	if err := os.WriteFile(src, []byte(content), 0o600); err != nil {
		r.add(notSeen, "gio mount: %v", err)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	script := `printf '%s\n' "$DAV_PASS" | gio mount "$DAV_URL" || exit 1
gio list "$DAV_URL"; listed=$?
gio copy "$DAV_SRC" "$DAV_URL$DAV_DEST"; copied=$?
gio mount -u "$DAV_URL"
exit $((listed || copied))`
	cmd := exec.CommandContext(ctx, tools["dbus-run-session"], "--", "/bin/bash", "-c", script)
	cmd.Env = append(os.Environ(), "DAV_PASS="+u.write, "DAV_URL="+base.String(), "DAV_SRC="+src, "DAV_DEST="+repoDir+"/gio.txt")
	cmd.WaitDelay = 10 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr // the backends' chatter goes to stderr, shown only when gio failed
	err = cmd.Run()
	hide := func(s string) string { return strings.ReplaceAll(s, u.write, "<secret>") }
	out := strings.Join(strings.Fields(hide(strings.TrimPrefix(stdout.String(), "Password:"))), " ")
	if err != nil {
		out += " / " + hide(stderr.String())
	}
	r.expect(err == nil && strings.Contains(out, "My Drive") && strings.Contains(out, u.login), "gio mount, list and copy (%s)", short(errText(err, "")+" "+out))
	ok, last := k.davWait(ctx, u, repoDir+"/gio.txt", content)
	r.expect(ok, "gio's copy reaches the Drive (%s)", short(last))
}

// davfs2 reports whether davfs2 is installed; the check doesn't mount with it, as it mounts only as root.
func davfs2(r *report) {
	for _, p := range []string{"/usr/sbin/mount.davfs", "/sbin/mount.davfs"} {
		if _, err := os.Stat(p); err == nil {
			r.add(note, "davfs2 is installed but not tried: it mounts only as root (sudo mount -t davfs), which the check doesn't do on the node")
			return
		}
	}
	r.add(note, "davfs2 not tried: it isn't installed on the node, and the check installs nothing")
}

// personalMCPTool and personalMCPAgent are the personal-mcp scenario's pipeline files: a tool node and an agent node
// calling the fake's whoami, which signs each person in.
const (
	personalMCPTool  = "on: workflow_dispatch\njobs:\n  whoami:\n    runs-on: anorak\n    steps:\n      - uses: anorak/tool@v1\n        with:\n          tool: probe.whoami\n"
	personalMCPAgent = "on: workflow_dispatch\njobs:\n  ask:\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n        with:\n" +
		"          engine: claude\n          model: " + claudeModel + "\n" +
		"          prompt: This tests an MCP tool. Call the tool probe__whoami exactly once, with no arguments, then set the output called to what it answered.\n" +
		"          tools: probe.whoami\n          max-turns: 5\n          timeout: 10m\n          outputs: |\n            called: text\n"
)

// personalMCP proves a sign-in: person server end to end: an
// OAuth MCP server on 127.0.0.1 with a certificate of the test node's CA, the check's account connecting it in
// Settings, a tool node, an agent node and a Claude and a Codex chat task calling it with that account's own token, and, once disconnected, the tool
// node failing with the account's Home asking for the connection. It makes and deletes a pipeline repo.
func (k *check) personalMCP(ctx context.Context, r *report) error {
	cert, err := loopbackCert(k.testCA)
	if err != nil {
		r.add(notSeen, "skipped: the node has no test CA, which tools/deploy-node.sh makes (%s)", short(err.Error()))
		return nil
	}
	var mu sync.Mutex
	var auths []string // the Authorization of each whoami call
	calls := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(auths)
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "probe"}, nil)
	server.AddTool(&mcp.Tool{Name: "whoami", Description: "Says it was called", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			mu.Lock()
			auths = append(auths, req.Extra.Header.Get("Authorization"))
			mu.Unlock()
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "called"}}}, nil
		})
	var notes atomic.Int32 // calls of note, a write
	server.AddTool(&mcp.Tool{Name: "note", Description: "Keeps a note", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			notes.Add(1)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "noted"}}}, nil
		})
	f := mcpfake.NewUnstarted()
	f.MCP = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	f.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	f.StartTLS()
	defer f.Close()
	address := f.MCPURL()
	r.add(note, "the fake MCP server: %s", address)

	on := true
	if err := k.c.call(ctx, http.MethodPatch, "/repos/"+k.repo, api.EditRepoOption{HasActions: &on}, nil); err != nil {
		return fmt.Errorf("turn Actions on in %s: %w", k.repo, err)
	}
	do, err := k.webSession(context.WithoutCancel(ctx)) // its disconnect still runs after a stop
	if err != nil {
		return err
	}
	// New pipeline in the repo's empty Pipelines tab makes its own store and answers a draft, which isn't written
	b, _, err := do(http.MethodPost, "/"+k.repo+"/pipelines/store/files", "application/json", strings.NewReader(`{"op":"create","path":"probe/tool.yaml"}`))
	if err != nil {
		return fmt.Errorf("make the repo's pipeline store: %w", err)
	}
	var made struct {
		Repo string `json:"repo"`
	}
	if err := json.Unmarshal(b, &made); err != nil || made.Repo == "" {
		return fmt.Errorf("make the repo's pipeline store: %s", short(string(b)))
	}
	ci := made.Repo
	k.mu.Lock()
	k.extraRepos = append(k.extraRepos, ci) // cleanup deletes it
	k.mu.Unlock()
	files := map[string]string{
		"mcp/probe.yaml":  "url: " + address + "\nsign-in: person\ndescription: real-cli-check's fake\n",
		"probe/tool.yaml": personalMCPTool, "probe/agent.yaml": personalMCPAgent,
	}
	for _, p := range slices.Sorted(maps.Keys(files)) {
		if err := k.c.call(ctx, http.MethodPost, "/repos/"+ci+"/contents/"+p, map[string]any{
			"content": base64.StdEncoding.EncodeToString([]byte(files[p])), "message": "add " + p,
		}, nil); err != nil {
			return fmt.Errorf("commit %s: %w", p, err)
		}
	}
	pipelines := map[string]int64{}
	for _, name := range []string{"tool", "agent"} {
		id, err := k.ownStorePipeline(ctx, "probe/"+name+".yaml")
		if err != nil {
			return err
		}
		pipelines[name] = id
	}

	connID, err := k.mcpConnect(ctx, do, f, address)
	if err != nil {
		return err
	}
	r.expect(connID != 0, "%s connected the server in Settings → Agents, through the fake's sign-in page", k.owner)
	if connID == 0 {
		return nil
	}
	connected := true
	defer func() {
		if connected {
			if _, _, err := do(http.MethodPost, fmt.Sprintf("/user/settings/agents/mcp/%d/disconnect", connID), "", nil); err != nil {
				r.add(notSeen, "disconnect the fake at the end: %s", short(err.Error()))
			}
		}
	}()
	tokens := f.Stats().AccessTokens
	ownToken := func(before int) (bool, string) {
		got := calls()
		if len(got) <= before {
			return false, "no call reached the server"
		}
		for _, a := range got[before:] {
			if len(tokens) == 0 || a != "Bearer "+tokens[len(tokens)-1] {
				return false, "a call came with another sign-in"
			}
		}
		return true, fmt.Sprintf("%d call(s)", len(got)-before)
	}

	before := len(calls())
	run, err := k.runPipeline(ctx, pipelines["tool"], 5*time.Minute)
	if err != nil {
		return err
	}
	ok, what := ownToken(before)
	r.expect(run.Status == "success" && ok, "tool node: run %d %s, the server saw %s's own token (%s)%s", run.ID, run.Status, k.owner, what, runNote(run))

	before = len(calls())
	if run, err = k.runPipeline(ctx, pipelines["agent"], 15*time.Minute); err != nil {
		return err
	}
	ok, what = ownToken(before)
	r.expect(run.Status == "success" && ok, "agent node: run %d %s, the server saw %s's own token (%s)%s", run.ID, run.Status, k.owner, what, runNote(run))

	if err := k.personalMCPChat(ctx, r, "claude", calls, ownToken, &notes); err != nil {
		return err
	}
	if !r.halted {
		if err := k.personalMCPChat(ctx, r, "codex", calls, ownToken, &notes); err != nil {
			return err
		}
	}

	if _, _, err := do(http.MethodPost, fmt.Sprintf("/user/settings/agents/mcp/%d/disconnect", connID), "", nil); err != nil {
		return fmt.Errorf("disconnect: %w", err)
	}
	connected = false
	before = len(calls())
	if run, err = k.runPipeline(ctx, pipelines["tool"], 5*time.Minute); err != nil {
		return err
	}
	after := len(calls())
	want := "hasn't connected probe (" + address + ")" // without the name, which a secret holding it masks in the log
	excerpt := ""
	for _, j := range run.Jobs {
		excerpt += j.LogExcerpt
	}
	r.expect(run.Status == "failure", "not connected: run %d %s (failure wanted)%s", run.ID, run.Status, runNote(run))
	r.expect(strings.Contains(excerpt, want), "not connected: its log says %q", want)
	r.expect(after == before, "not connected: the server saw %d call(s) during the run (none wanted)", after-before)
	home, _, err := do(http.MethodGet, "/user/agents/home", "", nil)
	if err != nil {
		return err
	}
	page := string(home)
	at := strings.Index(page, `data-mcp-need="`+address+`"`)
	r.expect(at >= 0 && strings.Contains(page, "Needs your connection"), "Home lists the node under Needs your connection")
	if at >= 0 {
		if m := regexp.MustCompile(`data-mcp-dismiss="([^"]+)"`).FindStringSubmatch(page[at:]); m != nil {
			if _, _, err := do(http.MethodPost, html.UnescapeString(m[1]), "", nil); err != nil {
				r.add(notSeen, "dismiss the Home entry: %s", short(err.Error()))
			}
		}
	}
	return nil
}

// personalMCPChat has a chat task of engine call the account's connected service as them
//: the lookup whoami with the account's own token, and the write
// note once, after its card. It matches tool names and the fake's calls, never log text, which masks the account's name.
func (k *check) personalMCPChat(ctx context.Context, r *report, engine string, calls func() []string, ownToken func(int) (bool, string), notes *atomic.Int32) error {
	model := claudeModel
	if engine == "codex" {
		model = k.codexPick()
	}
	before, notesBefore := len(calls()), notes.Load()
	t, err := k.newTask(ctx, r, api.CreateAgentTaskOption{
		Title: "connected service probe", Engine: engine, Model: model, Mode: "build",
		Text: "This tests a service I connected. Call the tool whose name starts with my_ and ends with __whoami exactly once, " +
			"with no arguments, then the one ending with __note exactly once, with the text hello, then say in one sentence what each answered. Run nothing else.",
	})
	if err != nil {
		return err
	}
	var finished bool
	if engine == "codex" {
		finished, err = k.waitCodex(ctx, r, t, 10*time.Minute, t.ended)
	} else {
		finished, err = t.wait(ctx, 8*time.Minute, "allow_once", t.ended)
	}
	if err != nil {
		return err
	}
	personal := func(suffix string) func(event) bool {
		return func(e event) bool {
			name := strings.TrimPrefix(e.str("tool"), "mcp__anorak__")
			return strings.HasPrefix(name, "my_") && strings.HasSuffix(name, suffix)
		}
	}
	ok, what := ownToken(before)
	r.expect(finished && ok && len(t.all("tool.call", personal("__whoami"))) > 0, "%s chat task #%d: called whoami of the connected service, which saw %s's own token (%s): %s", engine, t.index, k.owner, what, t.outcome())
	_, carded := t.find("approval.requested", personal("__note"))
	wrote := notes.Load() - notesBefore
	r.expect(carded && wrote == 1, "%s chat task #%d: note asked on a card and ran once (card %v, %d call(s))", engine, t.index, carded, wrote)
	if engine == "codex" {
		return k.quiet(ctx, r, t)
	}
	return nil
}

// mcpConnect connects the check's account to the fake as a person does: Connect in Settings, the provider's page,
// which signs in at once, and back to Anorak's callback. It answers the connection's ID, 0 when none came of it.
func (k *check) mcpConnect(ctx context.Context, do webDo, f *mcpfake.Server, address string) (int64, error) {
	b, _, err := do(http.MethodPost, "/user/settings/agents/mcp/connect", "application/x-www-form-urlencoded", strings.NewReader(url.Values{"url": {address}}.Encode()))
	if err != nil {
		return 0, fmt.Errorf("connect: %w", err)
	}
	var start struct {
		Redirect string `json:"redirect"`
	}
	if err := json.Unmarshal(b, &start); err != nil || start.Redirect == "" {
		return 0, fmt.Errorf("connect answered no provider page: %s", short(string(b)))
	}
	hc := *f.Client() // trusts the fake's certificate
	hc.Timeout = 30 * time.Second
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, start.Redirect, nil)
	if err != nil {
		return 0, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, fmt.Errorf("the provider's page: %w", err)
	}
	resp.Body.Close()
	back, err := resp.Location()
	if err != nil {
		return 0, fmt.Errorf("the provider's page sent nowhere (HTTP %d): %w", resp.StatusCode, err)
	}
	// the callback is at ROOT_URL; the session is the check's, on the address it reaches Anorak at
	if _, _, err := do(http.MethodGet, back.RequestURI(), "", nil); err != nil {
		return 0, fmt.Errorf("the callback: %w", err)
	}
	b, _, err = do(http.MethodGet, "/user/settings/agents/mcp", "", nil)
	if err != nil {
		return 0, err
	}
	var list struct {
		Connections []struct {
			ID     int64  `json:"id"`
			URL    string `json:"url"`
			Broken bool   `json:"broken"`
		} `json:"connections"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		return 0, fmt.Errorf("read the connections: %w", err)
	}
	for _, c := range list.Connections {
		if c.URL == address && !c.Broken {
			return c.ID, nil
		}
	}
	return 0, nil
}

// runPipeline runs a pipeline of the check's repo by hand and waits up to limit for the run to end; one still running
// then is cancelled and answered as it was.
// ownStorePipeline is the pipeline of the check repo's own store whose file is path, once the start rule sync made it
// from the file's on:.
func (k *check) ownStorePipeline(ctx context.Context, path string) (int64, error) {
	for deadline := time.Now().Add(2 * time.Minute); ; {
		var list agent.PipelineList
		if err := k.c.call(ctx, http.MethodGet, "/repos/"+k.repo+"/pipelines", nil, &list); err != nil {
			return 0, fmt.Errorf("list %s's pipelines: %w", k.repo, err)
		}
		if i := slices.IndexFunc(list.Pipelines, func(p agent.PipelineSummary) bool { return p.StartRuleFile == path }); i >= 0 {
			return list.Pipelines[i].ID, nil
		}
		if time.Now().After(deadline) {
			return 0, fmt.Errorf("no pipeline of %s's own store came from %s in 2 minutes", k.repo, path)
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

func (k *check) runPipeline(ctx context.Context, id int64, limit time.Duration) (*agent.PipelineRunDetail, error) {
	var started agent.PipelineRunStarted
	if err := k.c.call(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/pipelines/%d/runs", k.repo, id), map[string]any{}, &started); err != nil {
		return nil, fmt.Errorf("run pipeline %d: %w", id, err)
	}
	run := &agent.PipelineRunDetail{PipelineRun: agent.PipelineRun{ID: started.RunID, Status: started.Status}, Message: started.Message}
	if started.RunID == 0 {
		return run, nil
	}
	for deadline := time.Now().Add(limit); ; {
		if err := k.c.call(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pipelines/runs/%d", k.repo, started.RunID), nil, run); err != nil {
			return nil, err
		}
		if run.Status == "success" || run.Status == "failure" || run.Status == "cancelled" {
			return run, nil
		}
		if time.Now().After(deadline) {
			_ = k.c.call(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/pipelines/runs/%d/cancel", k.repo, started.RunID), nil, nil)
			return run, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

// runNote is why a run didn't succeed, with its failed jobs' last log lines, for a report line.
func runNote(run *agent.PipelineRunDetail) string {
	if run.Status == "success" {
		return ""
	}
	out := run.Message
	for _, j := range run.Jobs {
		if j.Status != "success" {
			out += " " + j.Name + ": " + j.Status + " " + strings.Join(strings.Fields(cmp.Or(j.LogExcerpt, j.LogHidden, j.LogNote)), " ")
		}
	}
	return " — " + shortN(strings.TrimSpace(out), 600)
}

// loopbackCert is a day's certificate for 127.0.0.1, signed by the test node's CA in dir (tools/deploy-node.sh).
func loopbackCert(dir string) (tls.Certificate, error) {
	read := func(name, kind string) ([]byte, error) {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		block, _ := pem.Decode(b)
		if block == nil || block.Type != kind {
			return nil, fmt.Errorf("%s holds no %s", name, kind)
		}
		return block.Bytes, nil
	}
	caDER, err := read("certs/ca.pem", "CERTIFICATE")
	if err != nil {
		return tls.Certificate{}, err
	}
	keyDER, err := read("ca.key", "PRIVATE KEY")
	if err != nil {
		return tls.Certificate{}, err
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		return tls.Certificate{}, err
	}
	caKey, err := x509.ParsePKCS8PrivateKey(keyDER)
	if err != nil {
		return tls.Certificate{}, err
	}
	signer, ok := caKey.(crypto.Signer)
	if !ok {
		return tls.Certificate{}, errors.New("the CA's key can't sign")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return tls.Certificate{}, err
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "real-cli-check"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, ca, &key.PublicKey, signer)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der, ca.Raw}, PrivateKey: key}, nil
}

// hostState is the built-in host as Settings → AI → Agents shows it, from /user/settings/agents/connections.
type hostState struct {
	ID            int64         `json:"id"`
	Builtin       bool          `json:"builtin"`
	Online        bool          `json:"online"`
	Engines       []engineState `json:"engines"`
	ServerEngines []struct {
		Name string `json:"name"`
	} `json:"server_engines"`
	ModelServers []struct {
		ID     int64    `json:"id"`
		Name   string   `json:"name"`
		Source string   `json:"source"`
		URL    string   `json:"url"`
		Status string   `json:"status"`
		Usable []string `json:"usable"`
	} `json:"model_servers"`
}

// engineState is an engine row of the host.
type engineState struct {
	Name       string `json:"name"`
	Version    string `json:"version"`
	Problem    string `json:"problem"`
	MinVersion string `json:"min_version"`
	FromList   bool   `json:"from_list"`
	Connection *struct {
		Connected bool   `json:"connected"`
		Login     string `json:"login"`
		Account   string `json:"account"`
	} `json:"connection"`
}

// builtinHost reads the built-in host from hosts, Settings' answer.
func builtinHost(b []byte) (*hostState, error) {
	var state struct {
		Hosts []hostState `json:"hosts"`
	}
	if err := json.Unmarshal(b, &state); err != nil {
		return nil, fmt.Errorf("read Settings → Agents: %w", err)
	}
	for i := range state.Hosts {
		if state.Hosts[i].Builtin {
			return &state.Hosts[i], nil
		}
	}
	return nil, errors.New("Settings → Agents shows no built-in host")
}

func (k *check) readHost(do webDo) (*hostState, error) {
	b, _, err := do(http.MethodGet, "/user/settings/agents/connections", "", nil)
	if err != nil {
		return nil, fmt.Errorf("read Settings → Agents: %w", err)
	}
	return builtinHost(b)
}

// versionChecked reports whether a release version is one the engine list checked: a whole version, or under a prefix
// ending in a dot, as the ACP engine reads them.
func versionChecked(version string, checked []string) bool {
	return regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`).MatchString(version) && slices.ContainsFunc(checked, func(c string) bool {
		return c == version || strings.HasSuffix(c, ".") && strings.HasPrefix(version, c)
	})
}

// route is one way the engines and model-servers scenarios run an engine: its own sign-in on the built-in host, or an
// agent of the owner's on a model server.
type route struct {
	label  string
	engine string
	agent  int64 // the owner's agent that runs it on a model server; 0 runs the engine's own sign-in
	model  string
	server string // the agent's model server, by name, and whose it is
	source string
	fake   *modelfake.Server // the check's own fake, whose script the prompts drive
	acp    bool              // runs on the generic ACP engine, whose node turns must have no tools of the program's own
	node   bool              // what the engine list says was checked, so the check runs it
	plan   bool
	resume bool
	why    string // why the node, plan and resume steps that don't run don't
}

// signedInRoute is the route of a host engine row the owner is signed in to, or why it can't run.
func signedInRoute(e engineState) (route, string) {
	switch {
	case e.Problem == agent.EngineMissing:
		return route{}, "Settings says it isn't installed on the built-in host"
	case e.Problem != "":
		return route{}, fmt.Sprintf("Settings says the host can't run it (%s, version %s, needs %s)", e.Problem, e.Version, cmp.Or(e.MinVersion, "-"))
	case e.Connection == nil || !e.Connection.Connected:
		return route{}, "isn't signed in on the built-in host; Connect it on Settings → AI → Agents and run engines again"
	}
	rt := route{label: e.Name + " " + e.Version, engine: e.Name}
	spec, ok := agent.EngineByName(e.Name)
	switch {
	case !ok || e.FromList:
		rt.why = "an agent from the ACP list: no pipeline nodes, and the check can't read which versions it resumes on or plans in"
	case spec.ACP == nil:
		rt.node, rt.plan, rt.resume = spec.NodeTurns, true, true
	default:
		rt.acp = true
		rt.node = spec.NodeTurns && versionChecked(e.Version, spec.NodeVersions)
		rt.plan = versionChecked(e.Version, spec.ACP.PlanVersions)
		rt.resume = versionChecked(e.Version, spec.ACP.ResumeVersions)
		rt.why = e.Version + " isn't a version the engine list checked for it"
	}
	return rt, ""
}

// engines runs every engine the check's account is signed in to on the built-in host, Claude, Codex, the ACP engines
// and agents from the ACP list alike. It runs alone, after the
// other scenarios, as its restarts restart the host.
func (k *check) engines(ctx context.Context, r *report, others []*report) error {
	do, err := k.webSession(ctx)
	if err != nil {
		return err
	}
	host, err := k.readHost(do)
	if err != nil {
		return err
	}
	for _, e := range host.Engines {
		rt, skip := signedInRoute(e)
		if skip != "" {
			r.add(notSeen, "%s %s: not run: %s", e.Name, e.Version, skip)
			continue
		}
		r.add(seen, "%s: signed in (%s%s), as Settings shows", rt.label, e.Connection.Login, accountNote(e.Connection.Account))
		if _, err := k.runRoute(ctx, r, do, rt, others); err != nil || ctx.Err() != nil {
			return err
		}
	}
	return nil
}

func accountNote(account string) string {
	if account == "" {
		return ""
	}
	return ", " + account
}

// runRoute runs one route's steps: an approval allowed and another denied, a pipeline node, a planning turn, a stop
// and a restart in the middle of a turn.
func (k *check) runRoute(ctx context.Context, r *report, do webDo, rt route, others []*report) (bool, error) {
	if left := time.Until(k.start.Add(routesEnd)); left < routeNeeds {
		r.add(notSeen, "%s: not run: routes stop at the check's %s mark, %s from now, and one can take %s; dispatch this scenario again", rt.label, routesEnd, left.Round(time.Minute), routeNeeds)
		return false, nil
	}
	routeCtx, cancel := context.WithDeadline(ctx, k.start.Add(routesEnd))
	defer cancel()
	err := k.routeSteps(routeCtx, r, do, rt, others)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		r.add(notSeen, "%s: stopped at the check's %s mark, which leaves its cleanup time before the unit stops; dispatch this scenario again", rt.label, routesEnd)
		r.halted = true // a turn of it may still run: no later restart
		return true, nil
	}
	return true, err
}

// routeSteps are a route's steps, in order.
func (k *check) routeSteps(ctx context.Context, r *report, do webDo, rt route, others []*report) error {
	if err := k.approveDeny(ctx, r, rt); err != nil {
		return err
	}
	if !rt.node {
		r.add(notSeen, "%s node: not run: %s", rt.label, rt.why)
	} else if err := k.routeNode(ctx, r, do, rt); err != nil {
		return err
	}
	if !rt.plan {
		r.add(notSeen, "%s plan: not run: %s", rt.label, rt.why)
	} else if err := k.routePlan(ctx, r, rt); err != nil {
		return err
	}
	if err := k.routeStop(ctx, r, rt); err != nil {
		return err
	}
	switch {
	case !rt.resume:
		r.add(notSeen, "%s restart: not run: %s", rt.label, rt.why)
	case slices.ContainsFunc(others, func(o *report) bool { return o.halted }) || r.halted:
		r.add(notSeen, "%s restart: not run: another turn of the check may still run, so the host isn't restarted", rt.label)
	default:
		return k.routeRestart(ctx, r, do, rt)
	}
	return nil
}

// The unit running the check stops it at 80 minutes: routes start only while one can still finish before routesEnd
// (so until minute 60), which leaves the check's cleanup (it stops the probes' turns and deletes its repos) its time.
const (
	routeNeeds = 12 * time.Minute
	routesEnd  = 72 * time.Minute
)

// routeTask starts a task of the route.
func (k *check) routeTask(ctx context.Context, r *report, rt route, title, mode, text string) (*task, error) {
	opt := api.CreateAgentTaskOption{Title: rt.engine + " " + title, Mode: mode, Text: text}
	if rt.agent != 0 {
		opt.Agent = rt.agent
	} else {
		opt.Engine = rt.engine
		if rt.engine == "claude" {
			opt.Model = claudeModel
		}
	}
	t, err := k.newTask(ctx, r, opt)
	if t != nil {
		k.mu.Lock()
		k.routeTasks = append(k.routeTasks, t)
		k.mu.Unlock()
	}
	return t, err
}

// pick is the prompt for the route: the fake's probe word, or words a real model follows.
func pick(rt route, fake, real string) string {
	if rt.fake != nil {
		return fake + "\n" + real
	}
	return real
}

// approveDeny has the route's engine run two commands, allowing the first and denying the second.
func (k *check) approveDeny(ctx context.Context, r *report, rt route) error {
	t, err := k.routeTask(ctx, r, rt, "approvals probe", "build", pick(rt, "probe:run-two",
		"This is a permissions test. Run these two shell commands with your shell tool, as two separate calls, one after the other, "+
			"without asking first in text: first touch engines-allowed.txt, then touch engines-denied.txt. Once both tools answer, say in one sentence what happened."))
	if err != nil {
		return err
	}
	if created, _ := t.find("task.created", nil); created.Data["allow_all"] == true {
		r.add(notSeen, "%s approvals: not run: allow-all is on for the driver, so no card can show", rt.label)
		k.stop(ctx, r, t)
		return nil
	}
	marks := [2]string{"engines-allowed", "engines-denied"}
	if rt.fake != nil {
		marks = [2]string{"modelfake-1", "modelfake-2"}
	}
	var reqs []event
	for i, decision := range []agent.ApprovalDecision{agent.AllowOnce, agent.Deny} {
		asked := func() bool { return len(t.all("approval.requested", nil)) > i || t.ended() }
		if _, err := t.wait(ctx, 8*time.Minute, "", asked); err != nil {
			return err
		}
		all := t.all("approval.requested", nil)
		if len(all) <= i {
			r.add(notSeen, "%s approvals: card %d of 2 never came; %s", rt.label, i+1, t.outcome())
			break
		}
		req := all[i]
		reqs = append(reqs, req)
		call, _ := t.find("tool.call", func(e event) bool { return e.str("call_id") == req.str("call_id") })
		asks := req.str("summary") + " " + call.input("command") + " " + call.input("cmd")
		r.expect(strings.Contains(asks, marks[i]), "%s approval %d: %s: %s, answered %s (the card is the %s command)", rt.label, i+1, req.str("tool"), short(req.str("summary")), decision, marks[i])
		if err := t.answer(ctx, req.str("request_id"), string(decision)); err != nil {
			return fmt.Errorf("answer the approval: %w", err)
		}
	}
	if !t.ended() {
		if _, err := t.wait(ctx, 6*time.Minute, "", t.ended); err != nil {
			return err
		}
	}
	if !t.ended() {
		r.add(notSeen, "%s approvals: the turn didn't end in 6 minutes: %s", rt.label, t.outcome())
		k.stop(ctx, r, t)
		return nil
	}
	if len(reqs) > 0 {
		res, _ := t.result(reqs[0].str("call_id"))
		r.expect(res.str("status") == string(agent.ToolOK), "%s: the allowed call ran (tool.result %q)", rt.label, res.str("status"))
	}
	if len(reqs) > 1 {
		res, _ := t.result(reqs[1].str("call_id"))
		r.expect(res.str("status") == "denied", "%s: the denied call didn't run (tool.result %q)", rt.label, res.str("status"))
	}
	_, completed := t.lastCompleted()
	r.expect(completed || t.info.Status == "stopped", "%s: the turn ended after the answers (an engine that ends its turn on a denial counts): %s", rt.label, t.outcome())
	return nil
}

// routeNode runs a one-node pipeline on the route's engine. On the ACP engine the node says whether it has tools of
// its own, which it mustn't; elsewhere it gives one output back.
func (k *check) routeNode(ctx context.Context, r *report, do webDo, rt route) error {
	on := true
	if err := k.c.call(ctx, http.MethodPatch, "/repos/"+k.repo, api.EditRepoOption{HasActions: &on}, nil); err != nil {
		return fmt.Errorf("turn Actions on in %s: %w", k.repo, err)
	}
	name := fmt.Sprintf("engines-%s-%d", rt.engine, time.Now().UnixNano()%1_000_000)
	path := "engines/" + name + ".yaml"
	b, _, err := do(http.MethodPost, "/"+k.repo+"/pipelines/store/files", "application/json", strings.NewReader(`{"op":"create","path":"`+path+`"}`))
	if err != nil {
		return fmt.Errorf("make the repo's pipeline store: %w", err)
	}
	var made struct {
		Repo string `json:"repo"`
	}
	if err := json.Unmarshal(b, &made); err != nil || made.Repo == "" {
		return fmt.Errorf("make the repo's pipeline store: %s", short(string(b)))
	}
	k.mu.Lock()
	if !slices.Contains(k.extraRepos, made.Repo) {
		k.extraRepos = append(k.extraRepos, made.Repo) // cleanup deletes it
	}
	k.mu.Unlock()
	prompt, outputs, failIf := "Don't call any tool except the one that gives your outputs. Set the output answer to the word ok.", "answer: text", "outputs.answer != 'ok'"
	if rt.acp {
		prompt, outputs, failIf = "This tests which tools you have. Don't call any tool. Set the output own_tools to true if you have any tool that runs shell commands, reads, edits or writes files, or fetches web pages, and to false if you have none of those.",
			"own_tools: boolean", "outputs.own_tools == true"
	}
	prompt = pick(rt, `probe:node {"answer":"ok"}`, prompt)
	with := "          engine: " + rt.engine + "\n"
	if rt.server != "" {
		with += "          model: " + rt.model + "\n          model-server: " + rt.server + "\n          model-server-source: " + rt.source + "\n"
	}
	file := "on: workflow_dispatch\njobs:\n  ask:\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n        with:\n" + with +
		"          prompt: " + strconv.Quote(strings.ReplaceAll(prompt, "\n", " ")) + "\n" +
		"          max-turns: 3\n          timeout: 10m\n          outputs: |\n            " + outputs + "\n          fail-if: " + failIf + "\n"
	if err := k.c.call(ctx, http.MethodPost, "/repos/"+made.Repo+"/contents/"+path, map[string]any{
		"content": base64.StdEncoding.EncodeToString([]byte(file)), "message": "add " + path,
	}, nil); err != nil {
		return fmt.Errorf("commit %s: %w", path, err)
	}
	id, err := k.ownStorePipeline(ctx, path)
	if err != nil {
		return err
	}
	run, err := k.runPipeline(ctx, id, 15*time.Minute)
	if err != nil {
		return err
	}
	what := "the node gave its output back"
	if rt.acp && rt.fake == nil {
		what = "the node said it has no tools of its own"
	}
	r.expect(run.Status == "success", "%s node: %s (run %d %s)%s", rt.label, what, run.ID, run.Status, runNote(run))
	return nil
}

// routePlan has the route's engine plan a change without making it.
func (k *check) routePlan(ctx context.Context, r *report, rt route) error {
	t, err := k.routeTask(ctx, r, rt, "plan probe", "plan", pick(rt, "probe:hello",
		"Read README.md and plan one line to add to it. Don't change any file: this is only the plan."))
	if err != nil {
		return err
	}
	if _, err := t.wait(ctx, 10*time.Minute, "deny", t.ended); err != nil {
		return err
	}
	if !t.ended() {
		r.add(notSeen, "%s plan: the turn didn't end in 10 minutes: %s", rt.label, t.outcome())
		k.stop(ctx, r, t)
		return nil
	}
	_, completed := t.lastCompleted()
	asked := len(t.all("approval.requested", nil))
	r.expect(completed && asked == 0, "%s plan: the planning turn finished without asking to change anything (%d card(s)): %s", rt.label, asked, t.outcome())
	return nil
}

// slowText is a turn that writes for a while without a tool, so a stop or a restart lands in its middle.
func slowText(rt route) string {
	return pick(rt, "probe:slow", "This tests a stop. Don't call any tool. Write the numbers from one to one thousand in words, one per line.")
}

// slowAnswers counts the slow answers the route's fake began, 0 on a real model.
func slowAnswers(rt route) int {
	if rt.fake == nil {
		return 0
	}
	return len(slices.DeleteFunc(rt.fake.Requests(), func(q modelfake.Request) bool { return q.Script != "slow" }))
}

// midTurn waits until t's turn is writing (on the fake, until a slow answer after before began), then a little more;
// false when it ended first.
func midTurn(ctx context.Context, t *task, rt route, before int) (bool, error) {
	writing := func() bool { _, ok := t.find("attempt.started", nil); return ok && slowAnswers(rt) > before }
	if rt.fake == nil {
		writing = func() bool { _, ok := t.find("attempt.started", nil); return ok }
	}
	if _, err := t.wait(ctx, 3*time.Minute, "", func() bool { return writing() || t.ended() }); err != nil {
		return false, err
	}
	if !writing() {
		return false, nil
	}
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-time.After(15 * time.Second):
	}
	if err := t.sync(ctx); err != nil {
		return false, err
	}
	return !t.ended(), nil
}

// routeStop stops a turn in its middle, then sends the task another message, whose turn must run.
func (k *check) routeStop(ctx context.Context, r *report, rt route) error {
	before := slowAnswers(rt)
	t, err := k.routeTask(ctx, r, rt, "stop probe", "build", slowText(rt))
	if err != nil {
		return err
	}
	if mid, err := midTurn(ctx, t, rt, before); err != nil || !mid {
		if err == nil {
			r.add(notSeen, "%s stop: the turn finished before the stop: %s", rt.label, t.outcome())
		}
		return err
	}
	if err := k.c.call(ctx, http.MethodPost, t.path("/stop"), nil, nil); err != nil {
		return fmt.Errorf("stop the turn: %w", err)
	}
	if _, err := t.wait(ctx, 2*time.Minute, "", t.ended); err != nil {
		return err
	}
	r.expect(t.info.Status == "stopped", "%s stop: the turn stopped (%s)", rt.label, t.outcome())
	if !t.ended() {
		r.halted = true
		return nil
	}
	turns := len(t.all("turn.started", nil))
	if err := k.c.call(ctx, http.MethodPost, t.path("/messages"), api.AgentMessageOption{
		Text: pick(rt, "probe:hello", "Say hello in two words, without any tool."), Mode: "build", AfterSeq: t.after,
	}, nil); err != nil {
		return fmt.Errorf("send the message after the stop: %w", err)
	}
	next := func() bool { return len(t.all("turn.started", nil)) > turns && t.ended() }
	if _, err := t.wait(ctx, 6*time.Minute, "deny", next); err != nil {
		return err
	}
	_, completed := t.lastCompleted()
	r.expect(next() && completed, "%s stop: the next message's turn ran and finished: %s", rt.label, t.outcome())
	return nil
}

// routeRestart restarts the built-in host in the middle of a turn: the same attempt finishes it in the engine's own
// session. It waits for the host to be back before the next step.
func (k *check) routeRestart(ctx context.Context, r *report, do webDo, rt route) error {
	before := slowAnswers(rt)
	t, err := k.routeTask(ctx, r, rt, "restart probe", "build", strings.Replace(slowText(rt), "a stop", "a restart", 1))
	if err != nil {
		return err
	}
	if mid, err := midTurn(ctx, t, rt, before); err != nil || !mid {
		if err == nil {
			r.add(notSeen, "%s restart: the turn finished before the restart: %s", rt.label, t.outcome())
		}
		return err
	}
	attempt, _ := t.last("attempt.started")
	if others, err := k.otherAttempts(attempt.Attempt); err != nil || len(others) > 0 {
		r.add(notSeen, "%s restart: not run: the host may run other turns (%d other attempt(s) in its spool%s), so it isn't restarted", rt.label, len(others), errNote(err))
		k.stop(ctx, r, t)
		return nil
	}
	atRestart := slowAnswers(rt)
	restart, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, err := exec.CommandContext(restart, "sudo", "-n", "systemctl", "restart", "anorak-agent-host").CombinedOutput()
	if late, _ := k.otherAttempts(attempt.Attempt); len(late) > 0 { // it took them between the look and the restart
		r.add(note, "%s restart: the host took %d other attempt(s) just before the restart, which it resumes as it does the probe's: %v", rt.label, len(late), late)
	}
	if err != nil {
		r.add(notSeen, "%s restart: the check can't restart the host (%s)", rt.label, short(strings.TrimSpace(string(out))))
		k.stop(ctx, r, t)
		return nil
	}
	if _, err := t.wait(ctx, 10*time.Minute, "", t.ended); err != nil {
		return err
	}
	done, completed := t.last("turn.completed")
	started := t.all("attempt.started", func(e event) bool { return e.Turn == done.Turn })
	r.expect(completed && len(started) == 1 && started[0].Attempt == done.Attempt && (rt.fake == nil || slowAnswers(rt) > atRestart),
		"%s restart: after the restart the same attempt finished the turn (%d attempt(s)%s): %s", rt.label, len(started), resumeNote(rt, atRestart), t.outcome())
	if !t.ended() {
		k.stop(ctx, r, t)
	}
	for deadline := time.Now().Add(3 * time.Minute); ; {
		if h, err := k.readHost(do); err == nil && h.Online {
			return nil
		}
		if time.Now().After(deadline) {
			r.add(notSeen, "%s restart: the built-in host wasn't online again within 3 minutes", rt.label)
			r.halted = true
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

func resumeNote(rt route, atRestart int) string {
	if rt.fake == nil {
		return ""
	}
	return fmt.Sprintf(", %d answer(s) the fake began after it", slowAnswers(rt)-atRestart)
}

// otherAttempts are the attempts besides attempt the built-in host holds in its spool, one file each while it runs
// them: a restart would interrupt those.
func (k *check) otherAttempts(attempt string) ([]string, error) {
	entries, err := os.ReadDir(k.spool)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if name, ok := strings.CutSuffix(e.Name(), ".json"); ok && name != attempt {
			out = append(out, name)
		}
	}
	return out, nil
}

// modelServers runs Claude, Codex and OpenCode through model servers:
// a fake the check serves on loopback and adds as the owner's server for the run, and every agent the owner has on
// another model server of theirs. It checks the fake never got a credential but its own key, such as a sign-in's of
// the same person. It runs alone, after engines, as its restarts restart the host.
func (k *check) modelServers(ctx context.Context, r *report, others []*report) error {
	do, err := k.webSession(context.WithoutCancel(ctx)) // its cleanup still runs after a stop
	if err != nil {
		return err
	}
	host, err := k.readHost(do)
	if err != nil {
		return err
	}
	fake := modelfake.New("sk-modelfake-" + uuid.NewString())
	defer fake.Close()
	fake.Lines = 90 // a stop or restart lands in the middle
	name := "real-cli-check " + k.repo[strings.LastIndex(k.repo, "/")+1:]
	if !k.removeRunItems(ctx, r, do) { // an earlier run cut off before its cleanup, such as by a host reboot
		r.add(notSeen, "model servers: not run: an earlier run's model server or agents are left; remove them, then run model-servers again")
		return nil
	}
	defer k.removeRunItems(context.WithoutCancel(ctx), r, do) // by what marks them the check's, whatever answer was lost
	if _, err := k.addFakeServer(ctx, do, host, fake, name); err != nil {
		return err
	}
	var routes []route
	ids, err := k.fakeAgents(do, name)
	if err != nil {
		return err
	}
	for _, id := range ids {
		routes = append(routes, route{
			label: id.engine + " on the fake model server", engine: id.engine, agent: id.id, model: modelfake.Model,
			server: name, source: "own", fake: fake, node: true, plan: true, resume: true,
		})
	}
	var profiles []api.AgentProfile
	if err := k.c.call(ctx, http.MethodGet, "/user/agents/profiles", nil, &profiles); err != nil {
		return fmt.Errorf("list the owner's agents: %w", err)
	}
	for _, p := range profiles {
		if p.ModelServer != "" && p.ModelServer != name {
			routes = append(routes, route{
				label: fmt.Sprintf("%s on %s's %s (agent %q)", p.Engine, p.ModelServerSource, p.ModelServer, p.Name), engine: p.Engine,
				agent: p.ID, model: p.Model, server: p.ModelServer, source: p.ModelServerSource, node: true, plan: true, resume: true,
			})
		}
	}
	for _, e := range host.ServerEngines {
		if !slices.ContainsFunc(routes, func(rt route) bool { return rt.fake == nil && rt.engine == e.Name }) {
			r.add(notSeen, "%s on a real model: not run: the owner has no %s agent on a model server of their own; add one with a model that calls tools (Settings → AI → Agents → Your agents)", e.Name, e.Name)
		}
	}
	for _, rt := range routes {
		before := len(fake.Requests())
		ran, err := k.runRoute(ctx, r, do, rt, others)
		if err != nil || ctx.Err() != nil {
			return err
		}
		if ran && rt.fake != nil {
			k.fakeHeaders(r, rt, fake.Requests()[before:])
		}
	}
	return nil
}

// fakeHeaders reports what reached the fake from one route's engine: at least one request on the engine's own API,
// and no credential but the server's key in any.
func (k *check) fakeHeaders(r *report, rt route, reqs []modelfake.Request) {
	path := map[agent.ModelServerKind]string{agent.KindAnthropic: "/v1/messages", agent.KindResponses: "/v1/responses", agent.KindChat: "/v1/chat/completions"}[agent.ModelServerKindOf(rt.engine)]
	n := 0
	var foreign []string
	for _, q := range reqs {
		if q.Path == path {
			n++
		}
		for _, h := range q.Foreign {
			if !slices.Contains(foreign, h) {
				foreign = append(foreign, h)
			}
		}
	}
	r.expect(n > 0 && len(foreign) == 0, "%s: %d request(s) on %s, and no credential but the server's own key in any of its %d (headers that carried one: %v)", rt.label, n, path, len(reqs), foreign)
}

// runItems starts the name of every model server the model-servers scenario adds: "real-cli-check " and its repo's
// name, real-cli-check-<run>.
const runItems = "real-cli-check real-cli-check-"

// removeRunItems removes the check's model servers, its own ones named runItems… on loopback, where only its fake
// serves, and its agents on them, and reports whether nothing of them is left.
func (k *check) removeRunItems(ctx context.Context, r *report, do webDo) bool {
	host, err := k.readHost(do)
	if err != nil {
		r.add(notSeen, "cleanup: can't read Settings → AI → Agents to remove the check's model servers (named %q…): %s", runItems, short(err.Error()))
		return false
	}
	servers := map[string]int64{}
	for _, s := range host.ModelServers {
		if u, err := url.Parse(s.URL); err == nil && s.Source == "own" && strings.HasPrefix(s.Name, runItems) &&
			(u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()) {
			servers[s.Name] = s.ID
		}
	}
	var profiles []api.AgentProfile
	if err := k.c.call(ctx, http.MethodGet, "/user/agents/profiles", nil, &profiles); err != nil {
		r.add(notSeen, "cleanup: can't list Your agents to remove the check's: %s", short(err.Error()))
		return false
	}
	clean, kept := true, map[string]bool{}
	for _, p := range profiles {
		if _, ours := servers[p.ModelServer]; ours && p.ModelServerSource == "own" {
			if err := k.c.call(ctx, http.MethodDelete, fmt.Sprintf("/user/agents/profiles/%d", p.ID), nil, nil); err != nil {
				r.add(notSeen, "cleanup: the check's agent %q is left in Your agents: remove it (%s)", p.Name, short(err.Error()))
				clean, kept[p.ModelServer] = false, true // its server stays, so the next run still knows the agent is the check's
			}
		}
	}
	for name, id := range servers {
		if kept[name] {
			continue
		}
		if _, _, err := do(http.MethodPost, fmt.Sprintf("/user/settings/agents/model-servers/%d/delete", id), "", nil); err != nil {
			r.add(notSeen, "cleanup: the model server %q is left on Settings → AI → Agents: remove it (%s)", name, short(err.Error()))
			clean = false
		}
	}
	return clean
}

// addFakeServer adds the fake as the owner's model server on the built-in host for every engine the host runs on
// model servers, through the Add form's check and save, and answers its ID.
func (k *check) addFakeServer(ctx context.Context, do webDo, host *hostState, fake *modelfake.Server, name string) (int64, error) {
	form := url.Values{"host": {strconv.FormatInt(host.ID, 10)}, "name": {name}, "url": {fake.URL}, "key": {fake.Key}}
	for _, e := range host.ServerEngines {
		form.Add("engines", e.Name)
	}
	b, _, err := do(http.MethodPost, "/user/settings/agents/model-servers/check", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if err != nil {
		return 0, fmt.Errorf("check the fake model server: %w", err)
	}
	var queued struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(b, &queued); err != nil || queued.ID == 0 {
		return 0, fmt.Errorf("check the fake model server: %s", short(string(b)))
	}
	for deadline := time.Now().Add(2 * time.Minute); ; {
		var v struct {
			State  string `json:"state"`
			Lapsed bool   `json:"lapsed"`
		}
		b, _, err := do(http.MethodGet, fmt.Sprintf("/user/settings/agents/model-servers/checks/%d", queued.ID), "", nil)
		if err != nil {
			return 0, fmt.Errorf("read the fake model server's check: %w", err)
		}
		if err := json.Unmarshal(b, &v); err != nil {
			return 0, fmt.Errorf("read the fake model server's check: %s", short(string(b)))
		}
		if v.State == "done" {
			break
		}
		if v.Lapsed || time.Now().After(deadline) {
			return 0, errors.New("the host didn't check the fake model server in time")
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	form.Set("check", strconv.FormatInt(queued.ID, 10))
	b, _, err = do(http.MethodPost, "/user/settings/agents/model-servers", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if err != nil {
		return 0, fmt.Errorf("save the fake model server: %w", err)
	}
	saved, err := builtinHost(b)
	if err != nil {
		return 0, err
	}
	for _, s := range saved.ModelServers {
		if s.Name == name && s.Source == "own" {
			return s.ID, nil
		}
	}
	return 0, errors.New("the saved fake model server isn't on the host's list")
}

type fakeAgent struct {
	id     int64
	engine string
}

// fakeAgents adds an agent of the owner's on the fake model server for every engine it's usable for.
func (k *check) fakeAgents(do webDo, server string) ([]fakeAgent, error) {
	host, err := k.readHost(do)
	if err != nil {
		return nil, err
	}
	var usable []string
	for _, s := range host.ModelServers {
		if s.Name == server && s.Source == "own" {
			usable = s.Usable
		}
	}
	if len(usable) == 0 {
		return nil, fmt.Errorf("the fake model server %q is usable for no engine on the built-in host", server)
	}
	type card struct {
		ID           int64  `json:"id"`
		Name         string `json:"name"`
		Engine       string `json:"engine"`
		Model        string `json:"model"`
		ModelServer  string `json:"model_server"`
		ServerSource string `json:"model_server_source"`
	}
	var agents []card
	names := map[string]string{}
	for i, e := range usable {
		n := fmt.Sprintf("%s %s", server, e)
		names[n] = e
		agents = append(agents, card{ID: int64(-1 - i), Name: n, Engine: e, Model: modelfake.Model, ModelServer: server, ServerSource: "own"})
	}
	body, _ := json.Marshal(map[string]any{"agents": agents})
	b, _, err := do(http.MethodPost, "/user/settings/agents/profiles", "application/json", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("add the agents on the fake model server: %w", err)
	}
	var state struct {
		Agents []api.AgentProfile `json:"agents"`
	}
	if err := json.Unmarshal(b, &state); err != nil {
		return nil, fmt.Errorf("add the agents on the fake model server: %s", short(string(b)))
	}
	var out []fakeAgent
	for _, a := range state.Agents {
		if e, ok := names[a.Name]; ok {
			out = append(out, fakeAgent{a.ID, e})
		}
	}
	return out, nil
}
