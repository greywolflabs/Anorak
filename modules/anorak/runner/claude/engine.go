// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package claude

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/conversation"
	"gitea.dev/modules/json"

	"github.com/google/uuid"
)

// Name is the engine's name, which is also the program the sandbox's config names for it.
const Name = agent.EngineClaude

// hookID is the callback ID of the PreToolUse hook every session registers.
const hookID = "anorak_pre_tool_use"

// startTimeout bounds the CLI's start, up to its answer to initialize.
var startTimeout = time.Minute

// planRule is how a planning turn proposes a plan and what it may do.
const planRule = "Propose a plan with ExitPlanMode, passing the whole plan as plan. The file-editing tools are refused except on your plan file, and every command asks the person first, so read with Read, Grep and Glob."

// planSettings make a planning turn's CLI ask before a shell command or a fetch whatever the account's allow rules say,
// as an ask rule comes before every allow rule; the PreToolUse gate asks about any other tool but the reading ones.
const planSettings = `{"permissions":{"ask":["Bash","WebFetch"]}}`

// resumePrompt carries a turn on in the CLI's own session after a restart of the runner.
const resumePrompt = "The agent host restarted while this turn ran. Carry on with the turn where it left off."

// Engine is the Claude Code engine adapter. Each turn runs the sandbox's `claude` program, unmodified, in the turn's
// workspace as the person's account, with its own login and settings, and speaks the stream-json protocol to it.
type Engine struct {
	Logins []agent.Login

	mu      sync.Mutex
	version string   // what the CLI said its version is, at its last check
	efforts []string // the reasoning efforts its --help lists
	helpOf  string   // the version whose --help efforts came from
}

func (e *Engine) Info() agent.EngineInfo {
	e.mu.Lock()
	defer e.mu.Unlock()
	return agent.EngineInfo{Name: Name, Version: e.version, Logins: e.Logins, Efforts: slices.Clone(e.efforts)}
}

// effortHelpRe finds the levels `claude --help` lists for --effort: "--effort <level>  Effort level … (low, medium, …)".
var effortHelpRe = regexp.MustCompile(`--effort\s+<level>[^(]*\(([a-z0-9_, \n-]+)\)`)

// helpEfforts are the reasoning efforts a CLI's --help lists for --effort, none when it has no such flag.
func helpEfforts(help string) []string {
	m := effortHelpRe.FindStringSubmatch(help)
	if m == nil {
		return nil
	}
	var efforts []string
	for f := range strings.SplitSeq(m[1], ",") {
		if f = strings.TrimSpace(f); f != "" && agent.ValidEffort(f) && !slices.Contains(efforts, f) && len(efforts) < 8 {
			efforts = append(efforts, f)
		}
	}
	return efforts
}

// effortTaken reports whether the CLI takes the effort, as its --help said; before any check, as right after a
// restart, the CLI itself decides.
func (e *Engine) effortTaken(effort string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.helpOf == "" || slices.Contains(e.efforts, effort)
}

// Version is the CLI's version at its last check, empty before one.
func (e *Engine) Version() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.version
}

// authStatus is what the adapter reads of `claude auth status --json`: whether the person is signed in, how and to
// which plan. The answer also names the account's address and organization, which are never read.
type authStatus struct {
	LoggedIn         bool   `json:"loggedIn"`
	AuthMethod       string `json:"authMethod"`
	SubscriptionType string `json:"subscriptionType"`
}

// CheckConnection asks the CLI, as the person run runs it for, its version and whether they are signed in: with a
// Claude subscription (claude.ai, or a long-lived token of one) or otherwise, as with an API key or a cloud provider.
func (e *Engine) CheckConnection(ctx context.Context, run runner.EngineRun) (runner.Connection, error) {
	out, err := run(ctx, false, "--version")
	if err != nil {
		return runner.Connection{}, fmt.Errorf("claude --version: %w", err)
	}
	if v, _, _ := strings.Cut(strings.TrimSpace(string(out)), " "); v != "" && len(v) <= 64 {
		e.mu.Lock()
		e.version = v
		stale := e.helpOf != v
		e.mu.Unlock()
		if stale {
			if help, err := run(ctx, false, "--help"); err == nil {
				e.mu.Lock()
				e.efforts, e.helpOf = helpEfforts(string(help)), v
				e.mu.Unlock()
			}
		}
	}
	out, err = run(ctx, false, "auth", "status", "--json")
	var st authStatus
	if jerr := json.Unmarshal(out, &st); jerr != nil { // signed out may exit with an error, and still answer
		return runner.Connection{}, &runner.CheckFailed{Err: fmt.Errorf("claude auth status: %w", cmp.Or(err, jerr))}
	}
	if !st.LoggedIn || st.AuthMethod == "none" {
		return runner.Connection{}, nil
	}
	if err != nil { // a sign-in counts only from a command that succeeded
		return runner.Connection{}, &runner.CheckFailed{Err: fmt.Errorf("claude auth status: %w", err)}
	}
	login := agent.LoginAPIKey
	if st.AuthMethod == "claude.ai" || st.AuthMethod == "oauth_token" {
		login = agent.LoginSubscription
	}
	return runner.Connection{Connected: true, Login: login, Account: st.SubscriptionType}, nil
}

// probeArgs start the CLI for its answer to initialize only, without the tools, MCP servers or hooks it would run.
var probeArgs = []string{
	"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--no-session-persistence",
	"--strict-mcp-config", "--tools", "", "--settings", `{"disableAllHooks":true}`,
}

// ListModels reads the models from the CLI's answer to initialize, run as the person start runs it for.
func (e *Engine) ListModels(ctx context.Context, start runner.ProbeStart) ([]agent.ModelInfo, error) {
	proc, err := start(ctx, probeArgs...)
	if err != nil {
		return nil, err
	}
	conn := NewConn(proc.Stdin, proc.Stdout, Handler{})
	defer func() {
		_ = conn.Close()
		_ = proc.Stop()
		_ = proc.Wait()
	}()
	go func() {
		for range conn.Messages() {
		}
	}()
	raw, err := conn.InitializeRaw(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("ask claude its models: %w", err)
	}
	return initModels(raw)
}

// initModels decodes each listed model on its own, so one the adapter can't read is left out rather than all.
func initModels(raw json.Value) ([]agent.ModelInfo, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var resp struct {
		Models []json.Value `json:"models"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("claude's models: %w", err)
	}
	var models []agent.ModelInfo
	var resolvedTo []string
	resolved := ""
	for _, entry := range resp.Models {
		var m InitModel
		if json.Unmarshal(entry, &m) != nil {
			continue
		}
		if m.Value == "default" {
			resolved = m.ResolvedModel
			continue
		}
		info := agent.ModelInfo{ID: m.Value, Name: m.DisplayName}
		if m.SupportsEffort {
			info.Efforts = m.SupportedEffortLevels
		}
		if info, ok := agent.SanitizeModel(info); ok {
			models, resolvedTo = append(models, info), append(resolvedTo, m.ResolvedModel)
		}
	}
	i := slices.IndexFunc(models, func(m agent.ModelInfo) bool { return m.ID == resolved })
	if i < 0 {
		i = slices.Index(resolvedTo, resolved)
	}
	if resolved != "" && i >= 0 {
		models[i].Default = true
	}
	return models, nil
}

// state is what the adapter keeps in the attempt's spool: the CLI's session, which a resume after a crash continues
// unless a plan revision or an approval went out first.
type state struct {
	SessionID string `json:"session_id"`
	Published bool   `json:"published,omitzero"`
	// Cost is the session's running total in USD as the CLI reports it, which a resume carries on from: as the attempt
	// started, and as its turn ended once the session may be kept. A turn claims what its results add to it.
	Cost float64 `json:"cost,omitzero"`
	// Tokens are the session's running totals by model, kept and carried on as Cost: a turn claims what its results add
	// to them, which counts the requests that write no message, such as a compaction's.
	Tokens map[string]tokens `json:"tokens,omitzero"`
	// Ended says the turn's end saved Cost and Tokens: only such a state is continued, so a failed save can't claim a
	// turn twice.
	Ended bool `json:"ended,omitzero"`
	// Told are the digests of what a session that may be kept was given, by name: its rules' parts ("rules." and
	// "turn." and the part's name) and its reference blocks.
	Told map[string]string `json:"told,omitzero"`
	// At, Context and Cache are, as a kept session's turn ended, when its main chain's latest request that said its
	// size was answered, that request's input in tokens, cache included, and the kind of the session's cache writes.
	At      time.Time `json:"at,omitzero"`
	Context int64     `json:"context,omitzero"`
	Cache   string    `json:"cache,omitzero"`
	// Compacted says the CLI compacted the session: its summary may lack what the session was told, so it isn't
	// continued.
	Compacted bool `json:"compacted,omitzero"`
}

// pauseContext is the context, in tokens, past which a session whose prompt cache ran out starts new rather than
// continue: Claude Code writes the whole of it to the cache again, which costs more than a new session's start, about
// 40,000 tokens with Sonnet.
const pauseContext = 45_000

// cacheLife is how long the CLI's cache writes of the kind last unread; an unknown kind is taken as the shorter.
func cacheLife(kind string) time.Duration {
	if kind == "1h" {
		return time.Hour
	}
	return 5 * time.Minute
}

// pauseWhy is why a kept session can't continue at now for its age or size: "state" when either isn't known (or it
// ended after now), "pause" when its cache ran out and its context is past pauseContext.
func pauseWhy(kept state, now time.Time) string {
	switch age := now.Sub(kept.At); {
	case kept.At.IsZero() || kept.Context <= 0 || age < 0:
		return "state"
	case age > cacheLife(kept.Cache) && kept.Context > pauseContext:
		return "pause"
	}
	return ""
}

// Start starts a new session of the CLI for the turn, with the repo's other tasks and the task's conversation as its
// first message. A resumed session has them from then.
func (e *Engine) Start(ctx context.Context, turn *runner.Turn) (runner.Session, error) {
	st := state{SessionID: uuid.NewString()}
	if turn.MemoryReview {
		return e.open(ctx, turn, &conversation.History{}, st, false, conversation.ReviewPrompt(turn.Conversation, turn.Memory), nil, "--session-id", st.SessionID)
	}
	h := conversation.Read(turn.Conversation)
	opening := conversation.References(turn)
	if turn.Keep {
		opening, st.Told = conversation.KeptStart(turn, planRule, reviewRule)
	}
	prompt := opening + h.Prompt + runner.AttachmentsPrompt(turn.Attachments)
	return e.open(ctx, turn, h, st, false, prompt, runner.Images(turn.Attachments), "--session-id", st.SessionID)
}

// Resume continues the CLI's own session the attempt started before the runner restarted. One that published a plan
// revision or an approval can't: the conversation the attempt starts from doesn't hold them, so a new revision would
// repeat a number and an answer would name a request the session doesn't know. Its lease runs out instead, and the
// turn's next attempt carries on from the conversation.
func (e *Engine) Resume(ctx context.Context, turn *runner.Turn) (runner.Session, error) {
	var st state
	if pullTurn(turn.Lease) { // it keeps no session: the next attempt starts over
		return nil, runner.ErrResumeUnsupported
	}
	if raw := turn.State.Saved(); len(raw) == 0 || json.Unmarshal(raw, &st) != nil || st.Published {
		return nil, runner.ErrResumeUnsupported
	}
	if _, err := uuid.Parse(st.SessionID); err != nil {
		return nil, runner.ErrResumeUnsupported
	}
	st.Ended = false // the resumed turn's own end saves it, before the CLI starts here
	return e.open(ctx, turn, conversation.Read(turn.Conversation), st, false, resumePrompt, nil, "--resume", st.SessionID)
}

// Continue continues the session the folder's last turn ended,
// with the turn's own rules, the reference blocks that changed and what happened since as its message. The CLI
// keeps a session's system prompt whatever a resume passes, so a turn whose session rules differ from the session's
// can't, nor one that lost a block: it answers why by the parts' names
//.
func (e *Engine) Continue(ctx context.Context, turn *runner.Turn) (runner.Session, error) {
	var kept state
	if turn.Kept == nil || turn.MemoryReview || json.Unmarshal(turn.Kept.State, &kept) != nil {
		return nil, &runner.NoContinue{Why: []string{"state"}}
	}
	var why []string
	if _, err := uuid.Parse(kept.SessionID); err != nil {
		why = append(why, "state")
	}
	h, ok := conversation.Since(turn.Conversation, turn.Kept.Turn, turn.Lease.Turn)
	if !ok {
		why = append(why, "conversation")
	}
	if !kept.Ended {
		why = append(why, "cost")
	}
	if kept.Compacted {
		why = append(why, "compacted")
	}
	if w := pauseWhy(kept, time.Now()); w != "" && !slices.Contains(why, w) {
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
	st := state{SessionID: kept.SessionID, Cost: kept.Cost, Tokens: kept.Tokens, Told: c.Told, At: kept.At, Context: kept.Context, Cache: kept.Cache} // nothing of this attempt's is published yet
	prompt := c.Opening + h.Prompt + runner.AttachmentsPrompt(turn.Attachments)
	s, err := e.open(ctx, turn, h, st, true, prompt, runner.Images(turn.Attachments), "--resume", st.SessionID)
	if cs, ok := s.(*session); ok && err == nil {
		cs.had = c.Had
		c.LogContinued(turn)
	}
	return s, err
}

// pullTurn reports whether the turn is a pull request's review or reply turn.
func pullTurn(l *agent.Lease) bool {
	return l.Mode == agent.PhaseReview && l.Review != nil && l.Review.Pull != nil
}

// reviewRule is what a review turn refuses.
const reviewRule = "Anything that changes something is refused without asking."

// systemPrompt is the turn's rules the CLI appends to its own: for a session that may be kept only the parts that hold
// for the whole session, which the CLI keeps at a resume; the rest goes in its messages.
func systemPrompt(turn *runner.Turn) string {
	if turn.MemoryReview {
		return conversation.ReviewSystemPrompt
	}
	if !turn.Keep {
		return conversation.SystemPrompt(turn, planRule, reviewRule)
	}
	return conversation.SessionRules(turn, planRule, reviewRule)
}

// args are the CLI's arguments for the turn: stream-json both ways, the turn's mode, model, effort and tools.
func (e *Engine) args(turn *runner.Turn, sessionArgs ...string) ([]string, error) {
	args := []string{
		"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--include-partial-messages",
		"--permission-prompt-tool", "stdio", "--append-system-prompt", systemPrompt(turn),
	}
	switch {
	case turn.MemoryReview: // none of the CLI's tools or the account's MCP servers, asking about anything, nothing kept on disk
		args = append(args, "--tools", "", "--strict-mcp-config", "--no-session-persistence", "--permission-mode", "manual")
	case turn.Lease.Mode == agent.PhasePlan: // a build turn keeps the account's own permission mode and MCP servers
		args = append(args, "--permission-mode", "plan", "--strict-mcp-config", "--settings", planSettings) // only Anorak's own server, as Codex's planning turns
	case pullTurn(turn.Lease): // a pull request's: as a node turn, the runner's tools alone, bounded by the runner
		args = append(args, "--tools", "", "--strict-mcp-config", "--setting-sources", "", "--settings", `{"disableAllHooks":true}`, "--disable-slash-commands",
			"--permission-mode", "manual", "--max-turns="+strconv.Itoa(agent.MaxPullReviewCalls+2), "--no-session-persistence")
	case turn.Lease.Mode == agent.PhaseReview: // reading tools, the runner's own, and only the person's settings, not the reviewed change's
		args = append(args, "--permission-mode", "plan", "--tools", strings.Join(slices.Sorted(maps.Keys(reviewTools)), ","), "--strict-mcp-config", "--setting-sources", "user")
	case turn.Lease.Mode == agent.PhaseNode: // the runner's tools alone, no settings file (so no hooks or plugins), a bounded number of turns
		if turn.Lease.Node == nil {
			return nil, runner.ErrNodeUnsupported
		}
		args = append(args, "--tools", "", "--strict-mcp-config", "--setting-sources", "", "--settings", `{"disableAllHooks":true}`, "--disable-slash-commands",
			"--permission-mode", "manual", "--max-turns="+strconv.Itoa(turn.Lease.Node.MaxTurns+2)) // the runner counts the calls; the CLI also counts submit_outputs and the answer
		if turn.Lease.Node.NoWorkspace { // a prompt node's folder is gone after it, and a later attempt starts over
			args = append(args, "--no-session-persistence")
		}
	}
	if turn.Lease.Model != "" {
		args = append(args, "--model="+turn.Lease.Model) // one argument, so a value can never read as a flag
	}
	if effort := turn.Lease.Effort; effort != "" {
		if !e.effortTaken(effort) {
			return nil, fmt.Errorf("%w: claude takes no effort %q", runner.ErrEffortUnsupported, effort)
		}
		args = append(args, "--effort="+effort)
	}
	if len(turn.Tools) > 0 {
		args = append(args, "--mcp-config", toolServerConfig)
	}
	args = append(args, sessionArgs...)
	return args, nil
}

// open starts the CLI on the session st names and sends it prompt. It keeps st in the attempt's spool before the CLI
// starts, or with late once the CLI has the message: a restart then never resumes a kept session without its turn.
func (e *Engine) open(ctx context.Context, turn *runner.Turn, h *conversation.History, st state, late bool, prompt string, images []runner.Attachment, sessionArgs ...string) (runner.Session, error) {
	unsent := func(err error) error { // of a continue, before the instruction is sent
		if late {
			return fmt.Errorf("%w: %w", runner.ErrContinueUnsent, err)
		}
		return err
	}
	if turn.Worktree == nil {
		return nil, unsent(errors.New("the Claude Code engine runs only in a sandbox"))
	}
	args, err := e.args(turn, sessionArgs...)
	if err != nil {
		return nil, unsent(err)
	}
	s := &session{
		mode: turn.Lease.Mode, memoryReview: turn.MemoryReview, pull: pullTurn(turn.Lease), modelServer: turn.Lease.ModelServer != nil, version: e.Version(), state: turn.State, st: st, log: turn.Log,
		keep: turn.Keep, records: turn.Lease.KeptSessions && !turn.MemoryReview, base: st.Cost, baseBy: st.Tokens, total: st.Cost,
		out: make(chan runner.Output), requests: make(chan func()), loopDone: make(chan struct{}), stopped: make(chan struct{}), slot: make(chan struct{}, 1),
		settled: map[string]bool{}, grants: h.Grants, never: h.Never, decisions: turn.Lease.Decisions, withdraws: turn.Lease.WithdrawApprovals, denied: map[string]bool{},
		blocks: map[int]agent.Kind{}, planNumber: h.PlanNumber, planID: h.PlanID, own: map[string]runner.Tool{}, calls: &callIDs{},
	}
	if !late {
		if err := s.saveState(nil); err != nil {
			return nil, fmt.Errorf("keep the session's ID: %w", err)
		}
	}
	proc, err := turn.Worktree.Start(ctx, Name, args...)
	if err != nil {
		return nil, unsent(err)
	}
	s.proc = proc
	handler := Handler{CanUseTool: s.canUseTool, HookCallback: s.hook}
	if len(turn.Tools) > 0 {
		handler.MCPMessage = (&toolServer{tools: turn.Tools, calls: s.calls}).handle
		for _, t := range turn.Tools {
			s.own[toolName(t.Name)] = t
		}
	}
	s.conn = NewConn(proc.Stdin, proc.Stdout, handler)
	ictx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	hooks := map[string][]HookMatcher{"PreToolUse": {{Matcher: "*", HookCallbackIDs: []string{hookID}, Timeout: 60}}}
	if turn.Lease.ContextItems && !turn.MemoryReview {
		hooks["InstructionsLoaded"] = []HookMatcher{{HookCallbackIDs: []string{contextHookID}, Timeout: 10}}
	}
	ready, err := s.conn.Initialize(ictx, hooks)
	if err != nil {
		_ = s.conn.Close()
		_ = proc.Stop()
		_ = proc.Wait()
		if late && s.conn.StartupFailure() == "resume_target_not_found" { // the CLI no longer has the session
			return nil, fmt.Errorf("start claude: %w: %w", runner.ErrSessionGone, err)
		}
		return nil, unsent(fmt.Errorf("start claude: %w", err))
	}
	if turn.Lease.ContextItems && !turn.MemoryReview {
		s.context = &contextState{}
		uctx, cancel := context.WithTimeout(ictx, usageTimeout)
		if usage, err := s.conn.ContextUsage(uctx); err == nil { // a CLI that doesn't answer still runs the turn
			s.context.usage = usage
		}
		cancel()
	}
	if ready.Version != "" {
		s.version = ready.Version
	}
	if s.pull && (ready.Version == "" || !agent.PullReviewChecked(Name, ready.Version)) { // the CLI's own word, never an older probe // before the prompt, which holds the pull request
		_ = s.conn.Close()
		_ = proc.Stop()
		_ = proc.Wait()
		return nil, unsent(fmt.Errorf("%w: Claude Code %s isn't one Anorak checked loads none of a pull request's instructions", runner.ErrPullReviewUnsupported, s.version))
	}
	go s.run()
	blocks := make([]Image, 0, len(images))
	for _, img := range images {
		blocks = append(blocks, Image{MediaType: img.MediaType, Data: img.Data})
	}
	if err := s.conn.SendUser(ctx, prompt, blocks...); err != nil {
		_ = s.Stop()
		for range s.out { // the loop ends with the CLI
		}
		return nil, fmt.Errorf("send the turn to claude: %w", err)
	}
	if late {
		if err := s.saveState(nil); err != nil {
			_ = s.Stop()
			for range s.out {
			}
			return nil, fmt.Errorf("keep the session's ID: %w", err)
		}
	}
	return s, nil
}
