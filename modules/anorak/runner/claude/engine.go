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
}

// Start starts a new session of the CLI for the turn, with the repo's other tasks and the task's conversation as its
// first message. A resumed session has them from then.
func (e *Engine) Start(ctx context.Context, turn *runner.Turn) (runner.Session, error) {
	id := uuid.NewString()
	raw, err := json.Marshal(state{SessionID: id})
	if err != nil {
		return nil, err
	}
	if err := turn.State.Save(raw); err != nil {
		return nil, fmt.Errorf("keep the session's ID: %w", err)
	}
	if turn.MemoryReview {
		return e.open(ctx, turn, &conversation.History{}, id, conversation.ReviewPrompt(turn.Conversation, turn.Memory), nil, "--session-id", id)
	}
	h := conversation.Read(turn.Conversation)
	prompt := conversation.Memory(turn.Memory) + conversation.OtherTasks(turn.Tasks) + conversation.LinkedIssues(turn.Lease) + conversation.Epic(turn.Lease) + h.Prompt + runner.AttachmentsPrompt(turn.Attachments)
	return e.open(ctx, turn, h, id, prompt, runner.Images(turn.Attachments), "--session-id", id)
}

// Resume continues the CLI's own session the attempt started before the runner restarted. One that published a plan
// revision or an approval can't: the conversation the attempt starts from doesn't hold them, so a new revision would
// repeat a number and an answer would name a request the session doesn't know. Its lease runs out instead, and the
// turn's next attempt carries on from the conversation.
func (e *Engine) Resume(ctx context.Context, turn *runner.Turn) (runner.Session, error) {
	var st state
	if raw := turn.State.Saved(); len(raw) == 0 || json.Unmarshal(raw, &st) != nil || st.Published {
		return nil, runner.ErrResumeUnsupported
	}
	if _, err := uuid.Parse(st.SessionID); err != nil {
		return nil, runner.ErrResumeUnsupported
	}
	return e.open(ctx, turn, conversation.Read(turn.Conversation), st.SessionID, resumePrompt, nil, "--resume", st.SessionID)
}

// args are the CLI's arguments for the turn: stream-json both ways, the turn's mode, model, effort and tools.
func (e *Engine) args(turn *runner.Turn, sessionArgs ...string) ([]string, error) {
	system := conversation.SystemPrompt(turn, planRule, "Anything that changes something is refused without asking.")
	if turn.MemoryReview {
		system = conversation.ReviewSystemPrompt
	}
	args := []string{
		"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--include-partial-messages",
		"--permission-prompt-tool", "stdio", "--append-system-prompt", system,
	}
	switch {
	case turn.MemoryReview: // none of the CLI's tools or the account's MCP servers, asking about anything, nothing kept on disk
		args = append(args, "--tools", "", "--strict-mcp-config", "--no-session-persistence", "--permission-mode", "manual")
	case turn.Lease.Mode == agent.PhasePlan: // a build turn keeps the account's own permission mode and MCP servers
		args = append(args, "--permission-mode", "plan", "--strict-mcp-config", "--settings", planSettings) // only Anorak's own server, as Codex's planning turns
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

func (e *Engine) open(ctx context.Context, turn *runner.Turn, h *conversation.History, id, prompt string, images []runner.Attachment, sessionArgs ...string) (runner.Session, error) {
	if turn.Worktree == nil {
		return nil, errors.New("the Claude Code engine runs only in a sandbox")
	}
	args, err := e.args(turn, sessionArgs...)
	if err != nil {
		return nil, err
	}
	proc, err := turn.Worktree.Start(ctx, Name, args...)
	if err != nil {
		return nil, err
	}
	s := &session{
		mode: turn.Lease.Mode, memoryReview: turn.MemoryReview, modelServer: turn.Lease.ModelServer != nil, version: e.Version(), proc: proc, state: turn.State, id: id,
		out: make(chan runner.Output), requests: make(chan func()), loopDone: make(chan struct{}), stopped: make(chan struct{}), slot: make(chan struct{}, 1),
		settled: map[string]bool{}, grants: h.Grants, never: h.Never, decisions: turn.Lease.Decisions, withdraws: turn.Lease.WithdrawApprovals, denied: map[string]bool{},
		blocks: map[int]agent.Kind{}, planNumber: h.PlanNumber, planID: h.PlanID, own: map[string]runner.Tool{}, calls: &callIDs{},
	}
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
		return nil, fmt.Errorf("start claude: %w", err)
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
	return s, nil
}
