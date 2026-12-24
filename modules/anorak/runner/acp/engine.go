// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package acp

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/conversation"
	"gitea.dev/modules/anorak/runner/jsonrpc"
	"gitea.dev/modules/json"
)

// startTimeout bounds the agent's start, up to its first prompt.
var startTimeout = time.Minute

// resumePrompt carries a turn on in the agent's own session after a restart of the runner.
const resumePrompt = "The agent host restarted while this turn ran. Carry on with the turn where it left off."

// planRule is how a planning turn proposes its plan.
const planRule = "Propose your plan as your final message, and change nothing: no file, commit or push."

// reviewRule is what a review turn's mode and approvals refuse.
const reviewRule = "Anything that changes something is refused without asking."

// Engine runs an agent the engine list declares with ACP: each turn runs the sandbox's program for it, unmodified, in
// the turn's workspace as the person's account, with its own login and configuration.
type Engine struct {
	Spec          agent.Engine // its entry in agent.Engines, with ACP set
	Logins        []agent.Login
	ClientVersion string // Anorak's, which the agent hears with the client's name

	mu      sync.Mutex
	version string // what the agent said its version is, at its last start
}

func (e *Engine) Info() agent.EngineInfo {
	info := agent.EngineInfo{Name: e.Spec.Name, Version: e.Version(), Logins: e.Logins}
	if checked(info.Version, e.Spec.ACP.EffortVersions) {
		info.Efforts = slices.Clone(e.Spec.ACP.Efforts)
	}
	if e.tooOld(info.Version) {
		info.Problem = agent.EngineTooOld
	}
	return info
}

// Version is the agent's version at its last start, before one the version an admin pinned, if any.
func (e *Engine) Version() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return cmp.Or(e.version, e.Spec.ACP.Pinned)
}

var (
	versionRe = regexp.MustCompile(`([0-9]+)\.([0-9]+)\.([0-9]+)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?`)
	ansiRe    = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
)

// versionIn is the first version in a program's answer, with its prerelease and build, empty when it has none.
func versionIn(s string) string {
	if v := versionRe.FindString(s); len(v) <= 64 {
		return v
	}
	return ""
}

// olderThan reports whether version is older than the release floor: by its numbers, and a prerelease of the same numbers
// is older; build metadata counts for nothing. A version it can't read is not older.
func olderThan(version, floor string) bool {
	v, m := versionRe.FindStringSubmatch(version), versionRe.FindStringSubmatch(floor)
	if v == nil || m == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		a, _ := strconv.Atoi(v[i])
		b, _ := strconv.Atoi(m[i])
		if a != b {
			return a < b
		}
	}
	return v[4] != "" && m[4] == ""
}

// tooOld reports whether a version is older than the oldest one the engine list says was checked.
func (e *Engine) tooOld(version string) bool {
	return e.Spec.ACP.MinVersion != "" && olderThan(version, e.Spec.ACP.MinVersion)
}

// CheckConnection asks the program, as the person run runs it for, its version and, when it isn't older than the
// oldest checked, whether they are signed in, with the status command and rules the engine list gives it.
func (e *Engine) CheckConnection(ctx context.Context, run runner.EngineRun) (runner.Connection, error) {
	acp := e.Spec.ACP
	if len(acp.VersionArgs) == 0 || len(acp.Status.Args) == 0 && acp.Status.File == "" {
		return runner.Connection{}, fmt.Errorf("the engine list gives %s no version or status command", e.Spec.Display)
	}
	out, err := run(ctx, false, acp.VersionArgs...)
	if err != nil {
		return runner.Connection{}, fmt.Errorf("%s's version: %w", e.Spec.Display, err)
	}
	version := versionIn(string(out))
	if version == "" {
		return runner.Connection{}, fmt.Errorf("%s printed no version", e.Spec.Display)
	}
	e.mu.Lock()
	e.version = version
	e.mu.Unlock()
	if e.tooOld(version) {
		return runner.Connection{}, fmt.Errorf("%s %s is older than %s, the oldest checked", e.Spec.Display, version, acp.MinVersion)
	}
	if acp.Status.File != "" {
		out, err = run(ctx, false) // no arguments: the sandbox answers for the file
		if err == nil && strings.TrimSpace(string(out)) == agent.StatusNeedsSetup {
			return runner.Connection{}, fmt.Errorf("%s: %w", e.Spec.Display, runner.ErrNeedsSetup)
		}
	} else {
		out, err = run(ctx, acp.Status.Stderr, acp.Status.Args...)
	}
	answers := []string{ansiRe.ReplaceAllString(string(out), "")}
	if line := runner.ProgramLine(err); line != "" {
		answers = append(answers, ansiRe.ReplaceAllString(line, ""))
	}
	for i, answer := range answers {
		for _, rule := range acp.Status.Rules {
			re, rerr := regexp.Compile(rule.Match)
			if rerr != nil {
				return runner.Connection{}, fmt.Errorf("%s's status rule: %w", e.Spec.Display, rerr)
			}
			at := re.FindStringIndex(answer)
			switch {
			case at == nil:
				continue
			case rule.Unusable:
				return runner.Connection{Unusable: true, Note: lineAt(answer, at[0])}, nil
			case rule.Login == "":
				return runner.Connection{}, nil
			case err != nil || i > 0: // a sign-in counts only from a status command that succeeded
				continue
			}
			return runner.Connection{Connected: true, Login: rule.Login}, nil
		}
	}
	if err != nil {
		return runner.Connection{}, &runner.CheckFailed{Err: fmt.Errorf("%s's status: %w", e.Spec.Display, err)}
	}
	return runner.Connection{}, &runner.CheckFailed{Err: fmt.Errorf("%s's status said something unknown", e.Spec.Display)}
}

// lineAt is the line of s that holds its byte at.
func lineAt(s string, at int) string {
	start := strings.LastIndexByte(s[:at], '\n') + 1
	if end := strings.IndexByte(s[at:], '\n'); end >= 0 {
		return s[start : at+end]
	}
	return s[start:]
}

// CheckSession tells whether the person start runs the agent for is signed in by having it open a session, for an agent
// with no status command Anorak knows: one it opens is signed in, a refusal for a missing sign-in isn't, anything else
// is a failed check.
func (e *Engine) CheckSession(ctx context.Context, start runner.ProbeStart) (runner.Connection, error) {
	_, err := e.ListModels(ctx, start)
	switch {
	case err == nil:
		return runner.Connection{Connected: true, Login: agent.LoginSubscription}, nil
	case errors.Is(err, errLoginRequired):
		return runner.Connection{}, nil
	}
	return runner.Connection{}, err
}

// ChecksBySession reports whether the engine's connection check is CheckSession's.
func (e *Engine) ChecksBySession() bool { return e.Spec.ACP.Status.Session }

var releaseRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`) // a prerelease may differ from the release checked

// checked reports whether a release version is one of the checked ones: a prefix ending in a dot, or a whole version.
func checked(version string, prefixes []string) bool {
	return releaseRe.MatchString(version) && slices.ContainsFunc(prefixes, func(p string) bool {
		return version == p || strings.HasSuffix(p, ".") && strings.HasPrefix(version, p)
	})
}

// state is what the engine keeps in the attempt's spool: the agent's session, which a resume after a crash continues
// once the turn reached it, unless a plan revision or an approval went out first.
type state struct {
	SessionID string `json:"session_id"`
	Submitted bool   `json:"submitted,omitzero"`
	Published bool   `json:"published,omitzero"`
	// Ended says the turn's end saved At and Context, on a version checked to continue: only such a state is continued.
	Ended bool `json:"ended,omitzero"`
	// Told are the digests of what a session that may be kept was told, by name (conversation.KeptStart).
	Told map[string]string `json:"told,omitzero"`
	// At and Context are, as a kept session's turn ended, when its prompt was answered and its latest request's
	// tokens, its output included, as the agent's latest usage_update says.
	At      time.Time `json:"at,omitzero"`
	Context int64     `json:"context,omitzero"`
	// Compacted says the agent compacted the session, which drops the first prompt with Anorak's instructions.
	Compacted bool `json:"compacted,omitzero"`
}

// The pause rule's figures for an engine whose own measurement set none: past the shortest prompt cache life of the
// engines' providers, a kept session bigger than a new one's start starts new.
const (
	defaultCacheLife    = 5 * time.Minute
	defaultPauseContext = 45_000
)

// pauseWhy is why a kept session can't continue at now for its age or size: "state" when either isn't known (or it
// ended after now), "pause" when its cache ran out and its context is past the engine's limit.
func (e *Engine) pauseWhy(kept state, now time.Time) string {
	switch age := now.Sub(kept.At); {
	case kept.At.IsZero() || kept.Context <= 0 || age < 0:
		return "state"
	case age > cmp.Or(e.Spec.ACP.CacheLife, defaultCacheLife) && kept.Context > cmp.Or(e.Spec.ACP.PauseContext, defaultPauseContext):
		return "pause"
	}
	return ""
}

// continues reports whether the engine continues kept sessions on a version: one the engine list says was checked to,
// never an agent's from the ACP list.
func continues(spec agent.Engine, version string) bool {
	return !spec.FromList && checked(version, spec.ACP.ContinueVersions)
}

// Continues reports whether the engine's turns continue kept sessions, on its version at its last check or start.
func (e *Engine) Continues() bool { return continues(e.Spec, e.Version()) }

// Start starts a new session for the turn, with Anorak's instructions, the repo's other tasks and the task's
// conversation as its first prompt.
func (e *Engine) Start(ctx context.Context, turn *runner.Turn) (runner.Session, error) {
	switch {
	case turn.Lease.Mode == agent.PhaseNode && (turn.Lease.Node == nil || len(e.Spec.NodeVersions) == 0 || len(e.Spec.ACP.NodeArgs) == 0 && e.Spec.ACP.Env == nil):
		return nil, fmt.Errorf("%w: nobody checked %s runs with Anorak's tools alone", runner.ErrNodeUnsupported, e.Spec.Display)
	case turn.MemoryReview || turn.OneShot != nil:
		return nil, fmt.Errorf("%s makes no memory reviews or one-shot calls", e.Spec.Display)
	}
	h := conversation.Read(turn.Conversation)
	var st state
	rules, opening := conversation.SystemPrompt(turn, planRule, reviewRule), conversation.References(turn)
	if turn.Keep { // the session keeps its first prompt's instructions; the turn's own open every prompt
		rules = conversation.SessionRules(turn, planRule, reviewRule)
		opening, st.Told = conversation.KeptStart(turn, planRule, reviewRule)
	}
	text := "<anorak_instructions>\n" + rules + "\n</anorak_instructions>\n\n" + opening + h.Prompt + runner.AttachmentsPrompt(turn.Attachments)
	return session0(e.open(ctx, turn, h, st, false, text, runner.Images(turn.Attachments)))
}

// session0 is open's answer as a runner.Session, nil without one.
func session0(s *session, err error) (runner.Session, error) {
	if err != nil {
		return nil, err
	}
	return s, nil
}

// Resume continues the session the attempt opened before the runner restarted, once the turn reached it, on a version
// the engine list says resumes. One that published a plan revision or an approval can't: the conversation the attempt
// starts from doesn't hold them. Its lease runs out instead, and the turn's next attempt carries on from the
// conversation.
func (e *Engine) Resume(ctx context.Context, turn *runner.Turn) (runner.Session, error) {
	var st state
	if raw := turn.State.Saved(); len(raw) == 0 || json.Unmarshal(raw, &st) != nil || st.SessionID == "" || !st.Submitted || st.Published {
		return nil, runner.ErrResumeUnsupported
	}
	if turn.Lease.Mode == agent.PhaseNode || turn.Lease.Mode == agent.PhaseReview {
		return nil, runner.ErrResumeUnsupported
	}
	st.Ended = false // the resumed turn's own end saves it
	return session0(e.open(ctx, turn, conversation.Read(turn.Conversation), st, false, resumePrompt, nil))
}

// Continue continues the session the folder's last turn kept,
// on a version the engine list says was checked to, with the turn's own rules, the reference blocks that changed and
// what happened since as its prompt. The session keeps its first prompt's instructions, so a turn whose session rules
// differ or that lost a block can't: it answers why by the log's names.
func (e *Engine) Continue(ctx context.Context, turn *runner.Turn) (runner.Session, error) {
	var kept state
	if turn.Kept == nil || turn.MemoryReview || json.Unmarshal(turn.Kept.State, &kept) != nil {
		return nil, &runner.NoContinue{Why: []string{"state"}}
	}
	var why []string
	if kept.SessionID == "" || !kept.Ended || !e.Continues() || !continues(e.Spec, turn.Kept.Version) {
		why = append(why, "state")
	}
	h, ok := conversation.Since(turn.Conversation, turn.Kept.Turn, turn.Lease.Turn)
	if !ok {
		why = append(why, "conversation")
	}
	if kept.Compacted {
		why = append(why, "compacted")
	}
	if w := e.pauseWhy(kept, time.Now()); w != "" && !slices.Contains(why, w) {
		why = append(why, w)
	}
	c := conversation.KeptContinue(turn, planRule, reviewRule, kept.Told)
	for _, w := range c.Why {
		if !slices.Contains(why, w) {
			why = append(why, w)
		}
	}
	if len(why) > 0 {
		return nil, &runner.NoContinue{Why: why}
	}
	st := state{SessionID: kept.SessionID, Told: c.Told, At: kept.At, Context: kept.Context} // nothing of this attempt's is published yet
	s, err := e.open(ctx, turn, h, st, true, c.Opening+h.Prompt+runner.AttachmentsPrompt(turn.Attachments), runner.Images(turn.Attachments))
	switch {
	case err != nil && e.gone(err):
		return nil, fmt.Errorf("%w: %w", runner.ErrSessionGone, err)
	case err != nil:
		return nil, fmt.Errorf("%w: %w", runner.ErrContinueUnsent, err)
	}
	s.had = c.Had
	c.LogContinued(turn)
	return s, nil
}

// gone reports whether the agent refused to open a session again because it no longer has it, as the engine list's
// SessionGone says it answers.
func (e *Engine) gone(err error) bool {
	rpcErr, ok := errors.AsType[*RPCError](err)
	if !ok || e.Spec.ACP.SessionGone == "" {
		return false
	}
	re, rerr := regexp.Compile(e.Spec.ACP.SessionGone)
	return rerr == nil && re.MatchString(rpcErr.Message)
}

// open starts the program and opens the session st names, a new one when it names none, and sends the turn's prompt.
// With late, a continue's, st reaches the spool only once the agent took the prompt: a restart then never resumes a kept
// session without its turn.
func (e *Engine) open(ctx context.Context, turn *runner.Turn, h *conversation.History, st state, late bool, text string, images []runner.Attachment) (*session, error) {
	if turn.Worktree == nil {
		return nil, fmt.Errorf("%s runs only in a sandbox", e.Spec.Display)
	}
	args := slices.Clone(e.Spec.ACP.Args)
	if turn.Lease.Mode == agent.PhaseNode {
		args = append(args, e.Spec.ACP.NodeArgs...)
	}
	var opts runner.StartOptions
	for _, t := range turn.Tools { // what the bridge serves
		opts.Tools = append(opts.Tools, t.Name)
	}
	proc, err := turn.Worktree.StartWith(ctx, opts, e.Spec.Name, args...)
	if err != nil {
		return nil, err
	}
	var bridge *runner.Bridge
	if len(turn.Tools) > 0 {
		bridge, err = turn.Worktree.StartBridge(ctx, proc)
		if err = noBridge(turn, err); err != nil {
			_ = proc.Stop()
			_ = proc.Wait()
			return nil, err
		}
	}
	s := newSession(e.Spec, turn, h, proc, bridge)
	s.checkedVersion = e.Version()
	if s.signInPrompt, err = e.signInPrompt(); err != nil {
		_ = proc.Stop()
		_ = proc.Wait()
		return nil, err
	}
	if bridge != nil {
		go s.serveTools()
	}
	s.conn = jsonrpc.NewConn(proc.Stdin, proc.Stdout, s.serve, jsonrpc.Options{Name: e.Spec.Name, Stray: s.stray})
	go s.run()
	sctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	sessionID := st.SessionID
	if sessionID != "" && !late {
		st.Submitted = true
	}
	s.st = st
	err = s.begin(sctx, turn, sessionID, late, e.ClientVersion)
	if s.version != "" {
		e.mu.Lock()
		e.version = s.version
		e.mu.Unlock()
	}
	if errors.Is(err, errLoginRequired) {
		go s.fail("login_required", false) // the person signs in first; trying again won't help
		return s, nil
	}
	if err != nil {
		_ = s.Stop()
		for range s.out { // the loop ends with the agent
		}
		if s.signingIn.Load() {
			err = fmt.Errorf("%w: it asked for its sign-in", runner.ErrLoginRequired)
		} else if errors.Is(s.waitErr, runner.ErrLoginRequired) || errors.Is(s.waitErr, runner.ErrNeedsSetup) || errors.Is(s.waitErr, runner.ErrUnsupportedCPU) {
			err = s.waitErr // the sandbox refused to start it
		}
		return nil, fmt.Errorf("start %s: %w", e.Spec.Display, err)
	}
	prompt := []ContentBlock{{Type: "text", Text: text}}
	if s.images {
		for _, img := range images {
			prompt = append(prompt, ContentBlock{Type: "image", MimeType: img.MediaType, Data: base64.StdEncoding.EncodeToString(img.Data)})
		}
	}
	go s.prompts(prompt)
	return s, nil
}

// signInPrompt is the engine list's SignInPrompt, nil without one.
func (e *Engine) signInPrompt() (*regexp.Regexp, error) {
	if e.Spec.ACP.SignInPrompt == "" {
		return nil, nil //nolint:nilnil // no prompt is no error
	}
	re, err := regexp.Compile(e.Spec.ACP.SignInPrompt)
	if err != nil {
		return nil, fmt.Errorf("%s's sign-in prompt: %w", e.Spec.Display, err)
	}
	return re, nil
}

// noBridge is what a sandbox without the tools bridge means for the turn: build and planning turns run without the
// tools, and node and review turns, which need them, are refused. Other errors pass.
func noBridge(turn *runner.Turn, err error) error {
	switch {
	case !errors.Is(err, runner.ErrNoBridge):
		return err
	case turn.Lease.Mode == agent.PhaseNode:
		return fmt.Errorf("%w: %w", runner.ErrNodeUnsupported, err)
	case turn.Lease.Mode == agent.PhaseReview:
		return fmt.Errorf("%w: a review turn needs Anorak's tools: %w", runner.ErrModeUnsupported, err)
	}
	return nil
}

var errLoginRequired = errors.New("the agent needs its program's sign-in")

// loginRefusal reports whether the agent refused a request for a missing sign-in.
func loginRefusal(err error) bool {
	rpcErr, ok := errors.AsType[*RPCError](err)
	if !ok {
		return false
	}
	msg := strings.ToLower(rpcErr.Message)
	return rpcErr.Code == errAuthRequired && (strings.Contains(msg, "auth") || strings.Contains(msg, "login") || strings.Contains(msg, "sign in") ||
		strings.Contains(msg, "api key"))
}

// errorName is the name OpenCode gives a prompt's error, such as provider.transport for a provider it can't reach and
// provider.free-limit for its free models refusing; empty for another agent's.
func errorName(err error) string {
	rpcErr, ok := errors.AsType[*RPCError](err)
	if !ok {
		return ""
	}
	var data struct {
		ErrorName string `json:"errorName"`
	}
	_ = json.Unmarshal(rpcErr.Data, &data)
	return data.ErrorName
}

// begin connects, opens the session and sets its model, effort and mode. A continue (late) opens the kept session on
// a version checked to continue it.
func (s *session) begin(ctx context.Context, turn *runner.Turn, sessionID string, late bool, clientVersion string) error {
	var init InitializeResult
	if err := s.conn.Call(ctx, MethodInitialize, &InitializeParams{
		ProtocolVersion: ProtocolVersion, ClientInfo: Implementation{Name: "Anorak", Title: "Anorak", Version: clientVersion},
	}, &init); err != nil {
		return err
	}
	s.answered.Store(true)
	if init.ProtocolVersion != ProtocolVersion {
		return fmt.Errorf("%s speaks ACP version %d, not %d", s.spec.Display, init.ProtocolVersion, ProtocolVersion)
	}
	if init.AgentInfo != nil && len(init.AgentInfo.Version) <= 64 {
		s.version = init.AgentInfo.Version
	}
	s.version = cmp.Or(s.version, s.checkedVersion) // every feature's check reads it
	if floor := s.spec.ACP.MinVersion; floor != "" {
		switch v := versionIn(s.version); {
		case v == "":
			return fmt.Errorf("%s says no version, so it can't be shown to be %s or later", s.spec.Display, floor)
		case olderThan(v, floor):
			return fmt.Errorf("%s %s is older than %s, the oldest checked", s.spec.Display, v, floor)
		}
	}
	s.keep = turn.Keep && continues(s.spec, s.version) // the version a check before the start knew may differ
	if late && !s.keep {
		return fmt.Errorf("nobody checked %s %s continues a kept session", s.spec.Display, s.version)
	}
	s.images = init.AgentCapabilities.PromptCapabilities.Image
	acp := s.spec.ACP
	effort := turn.Lease.Effort
	if effort != "" && !checked(s.version, acp.EffortVersions) {
		return fmt.Errorf("%w: nobody checked %s %s takes an effort", runner.ErrEffortUnsupported, s.spec.Display, s.version)
	}
	if s.mode == agent.PhaseNode && !checked(s.version, s.spec.NodeVersions) {
		return fmt.Errorf("%w: nobody checked %s %s runs with Anorak's tools alone", runner.ErrNodeUnsupported, s.spec.Display, s.version)
	}
	if s.readOnlyMode() && !checked(s.version, acp.PlanVersions) {
		return fmt.Errorf("%w: nobody checked %s %s changes nothing in its planning mode", runner.ErrModeUnsupported, s.spec.Display, s.version)
	}
	var res SessionResult
	params := &SessionParams{Cwd: turn.Worktree.Dir(), MCPServers: []any{}}
	if s.bridge != nil { // on a resume too, which would otherwise tell the model the server is gone
		params.MCPServers = []any{mcpServer(s.bridge)}
	}
	if sessionID != "" {
		versions := acp.ResumeVersions
		if late {
			versions = acp.ContinueVersions
		}
		if err := s.reopen(ctx, &init, params, sessionID, versions, &res); err != nil {
			return err
		}
		res.SessionID = sessionID
	} else if err := s.conn.Call(ctx, MethodSessionNew, params, &res); err != nil {
		if loginRefusal(err) {
			return errLoginRequired
		}
		return err
	}
	if res.SessionID == "" {
		return errors.New("the agent opened no session")
	}
	s.mu.Lock()
	s.sessionID = res.SessionID
	s.mu.Unlock()
	s.settings(&res)
	if !late { // a continue's reaches the spool at the agent's first update for the prompt
		if err := s.update(func(st *state) { st.SessionID = res.SessionID }); err != nil {
			return fmt.Errorf("keep the session's ID: %w", err)
		}
	}
	if model := turn.Lease.Model; model != "" {
		if turn.Lease.ModelServer != nil {
			model = agent.ModelServerModel(s.spec.Name, model)
		}
		if err := s.setModel(ctx, model); err != nil {
			return err
		}
	}
	if effort != "" {
		o := s.option(CategoryThoughtLevel, "effort")
		if o == nil || !slices.Contains(o.Values(), effort) {
			return fmt.Errorf("%w: %s offers no effort %q", runner.ErrEffortUnsupported, s.spec.Display, effort)
		}
		if err := s.setOption(ctx, o.ID, effort); err != nil {
			return err
		}
	}
	if s.readOnlyMode() {
		return s.setMode(ctx, acp.PlanMode)
	}
	if acp.Mode != "" {
		return s.setMode(ctx, acp.Mode)
	}
	return nil
}

// readOnlyMode reports whether the turn runs in the agent's planning mode: a planning or review turn.
func (s *session) readOnlyMode() bool {
	return s.mode == agent.PhasePlan || s.mode == agent.PhaseReview
}

// reopen opens a session again, after a restart or for a continue, on a version in versions: with session/resume
// where the agent takes it, else with session/load, whose replay of the session's history is dropped, as the
// conversation already has it.
func (s *session) reopen(ctx context.Context, init *InitializeResult, params *SessionParams, sessionID string, versions []string, res *SessionResult) error {
	if !checked(s.version, versions) {
		return fmt.Errorf("%w: nobody checked %s %s opens its sessions again", runner.ErrResumeUnsupported, s.spec.Display, s.version)
	}
	params.SessionID = sessionID
	s.mu.Lock()
	s.sessionID = sessionID
	s.mu.Unlock()
	switch {
	case init.CanResume():
		return s.conn.Call(ctx, MethodSessionResume, params, res)
	case init.AgentCapabilities.LoadSession:
		s.mu.Lock()
		s.replaying = true
		s.mu.Unlock()
		err := s.conn.Call(ctx, MethodSessionLoad, params, res)
		s.inOrder(ctx, func() { // after the replay the agent wrote before its answer
			s.mu.Lock()
			s.replaying = false
			s.mu.Unlock()
		})
		return err
	}
	return fmt.Errorf("%w: %s can't open a session again", runner.ErrResumeUnsupported, s.spec.Display)
}

// settings keeps the session's settings an answer gave.
func (s *session) settings(res *SessionResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.options = res.ConfigOptions
	s.modes, s.models = nil, nil
	if res.Modes != nil {
		for _, m := range res.Modes.AvailableModes {
			s.modes = append(s.modes, m.ID)
		}
	}
	if res.Models != nil {
		s.model = res.Models.CurrentModelID
		for _, m := range res.Models.AvailableModels {
			s.models = append(s.models, m.ModelID)
		}
	}
	if o := s.optionLocked(CategoryModel, "model"); o != nil {
		s.model = o.Current()
	}
	if o := s.optionLocked(CategoryThoughtLevel, "effort"); o != nil {
		s.effort = o.Current()
	}
}

// option is the config option of the category, or of the ID for an agent that gives no categories.
func (s *session) option(category, id string) *ConfigOption {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.optionLocked(category, id)
}

func (s *session) optionLocked(category, id string) *ConfigOption {
	if o := optionIn(s.options, category, id); o != nil {
		c := *o
		return &c
	}
	return nil
}

func (s *session) setOption(ctx context.Context, id, value string) error {
	var res struct {
		ConfigOptions []ConfigOption `json:"configOptions"`
	}
	if err := s.conn.Call(ctx, MethodSetConfigOption, &SetConfigOptionParams{SessionID: s.session(), ConfigID: id, Value: value}, &res); err != nil {
		return err
	}
	if res.ConfigOptions != nil {
		s.settings(&SessionResult{ConfigOptions: res.ConfigOptions})
	}
	return nil
}

func (s *session) setModel(ctx context.Context, model string) error {
	if o := s.option(CategoryModel, "model"); o != nil {
		if !slices.Contains(o.Values(), model) {
			return fmt.Errorf("%s offers no model %q", s.spec.Display, model)
		}
		return s.setOption(ctx, o.ID, model)
	}
	s.mu.Lock()
	models := s.models
	s.mu.Unlock()
	if !slices.Contains(models, model) {
		return fmt.Errorf("%s offers no model %q", s.spec.Display, model)
	}
	if err := s.conn.Call(ctx, MethodSetModel, &SetModelParams{SessionID: s.session(), ModelID: model}, nil); err != nil {
		return err
	}
	s.mu.Lock()
	s.model = model
	s.mu.Unlock()
	return nil
}

// modeMatches reports whether a mode ID is the mode want: the same, or a URL whose fragment it is.
func modeMatches(id, want string) bool {
	return id == want || strings.HasSuffix(id, "#"+want)
}

// setMode puts the session in the mode the engine list names, and fails when the agent doesn't offer it.
func (s *session) setMode(ctx context.Context, want string) error {
	if o := s.option(CategoryMode, "mode"); o != nil {
		i := slices.IndexFunc(o.Values(), func(v string) bool { return modeMatches(v, want) })
		if i < 0 {
			return fmt.Errorf("%w: %s offers no mode %q", runner.ErrModeUnsupported, s.spec.Display, want)
		}
		if err := s.setOption(ctx, o.ID, o.Values()[i]); err != nil {
			return err
		}
		if o = s.option(CategoryMode, "mode"); o == nil || !modeMatches(o.Current(), want) {
			return fmt.Errorf("%s didn't take the mode %q", s.spec.Display, want)
		}
		return nil
	}
	s.mu.Lock()
	modes := s.modes
	s.mu.Unlock()
	i := slices.IndexFunc(modes, func(v string) bool { return modeMatches(v, want) })
	if i < 0 {
		return fmt.Errorf("%w: %s offers no mode %q", runner.ErrModeUnsupported, s.spec.Display, want)
	}
	return s.conn.Call(ctx, MethodSetMode, &SetModeParams{SessionID: s.session(), ModeID: modes[i]}, nil)
}

// rawCommand is the command of an execute tool call's input, empty when it has none.
func rawCommand(raw json.Value) string {
	var in struct {
		Command json.Value `json:"command"`
	}
	if json.Unmarshal(raw, &in) != nil || len(in.Command) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(in.Command, &s) == nil {
		return s
	}
	var parts []string
	if json.Unmarshal(in.Command, &parts) == nil {
		return strings.Join(parts, " ")
	}
	return ""
}
