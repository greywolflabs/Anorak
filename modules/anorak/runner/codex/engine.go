// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package codex

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/conversation"
	"gitea.dev/modules/json"
)

// Name is the engine's name, which is also the program the sandbox's config names for it.
const Name = agent.EngineCodex

// startTimeout bounds the app-server's start, up to the turn's start.
var startTimeout = time.Minute

// resumePrompt carries a turn on in Codex's own thread after a restart of the runner.
const resumePrompt = "The agent host restarted while this turn ran. Carry on with the turn where it left off."

// planRule is how a planning turn proposes a plan and what its sandbox and approvals refuse.
const planRule = "Propose a plan in a <proposed_plan> block, as Plan Mode says. Commands run in a read-only sandbox without network, and file changes, the account's MCP tools and connectors are refused."

// reviewRule is what a review turn's sandbox and approvals refuse.
const reviewRule = "Commands run in a read-only sandbox without network, and file changes, the account's MCP tools and connectors are refused."

// appsServer is the MCP server Codex runs for ChatGPT connectors, which its "apps" feature turns off rather than its
// own setting.
const appsServer = "codex_apps"

// Engine is the Codex engine adapter. Each turn runs the sandbox's `codex app-server`, unmodified, in the turn's
// workspace as the person's account, with its own login and configuration, and speaks its JSON-RPC protocol.
type Engine struct {
	Logins        []agent.Login
	ClientVersion string // Anorak's, which Codex hears with the client's name

	mu      sync.Mutex
	version string // what the CLI said its version is, at its last check
}

func (e *Engine) Info() agent.EngineInfo {
	return agent.EngineInfo{Name: Name, Version: e.Version(), Logins: e.Logins, Efforts: slices.Clone(efforts)}
}

// efforts are the reasoning efforts Codex has known; a model takes fewer, as model/list says, and Codex refuses the
// others.
var efforts = []string{"minimal", "low", "medium", "high", "xhigh", "max", "ultra"}

// effortRefused reports whether Codex refused a turn for its reasoning effort: an invalid-parameters error, or one
// saying an effort is unsupported, invalid or unknown, never a refusal that only mentions the word.
func effortRefused(err error) bool {
	rpcErr, ok := errors.AsType[*RPCError](err)
	if !ok {
		return false
	}
	msg := strings.ToLower(rpcErr.Message)
	if !strings.Contains(msg, "effort") {
		return false
	}
	return rpcErr.Code == rpcInvalidParams || strings.Contains(msg, "support") || strings.Contains(msg, "invalid") || strings.Contains(msg, "unknown")
}

const rpcInvalidParams = -32602

// Version is the CLI's version at its last check, empty before one.
func (e *Engine) Version() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.version
}

// CheckConnection asks the CLI, as the person run runs it for, its version and whether they are signed in: with
// ChatGPT, which is a subscription, or with an API key, as `codex login status` says on its standard error. Output it
// doesn't know is a failed check, not a sign-out.
func (e *Engine) CheckConnection(ctx context.Context, run runner.EngineRun) (runner.Connection, error) {
	out, err := run(ctx, false, "--version")
	if err != nil {
		return runner.Connection{}, fmt.Errorf("codex --version: %w", err)
	}
	if f := strings.Fields(string(out)); len(f) == 2 && f[0] == "codex-cli" && len(f[1]) <= 64 {
		e.mu.Lock()
		e.version = f[1]
		e.mu.Unlock()
	}
	out, err = run(ctx, true, "login", "status")
	for line := range strings.Lines(string(out)) { // a warning may come first on the same stream
		switch line = strings.TrimSpace(line); {
		case err != nil && strings.HasPrefix(line, "Logged in"): // a sign-in counts only from a command that succeeded
		case strings.HasPrefix(line, "Logged in using ChatGPT"):
			return runner.Connection{Connected: true, Login: agent.LoginSubscription}, nil
		case strings.HasPrefix(line, "Logged in using an API key"):
			return runner.Connection{Connected: true, Login: agent.LoginAPIKey}, nil
		case strings.HasPrefix(line, "Not logged in"):
			return runner.Connection{}, nil
		}
	}
	if err != nil {
		return runner.Connection{}, &runner.CheckFailed{Err: fmt.Errorf("codex login status: %w", err)}
	}
	return runner.Connection{}, &runner.CheckFailed{Err: errors.New("codex login status said something unknown")}
}

// ListModels lists the app-server's models that aren't hidden, run as the person start runs it for.
func (e *Engine) ListModels(ctx context.Context, start runner.ProbeStart) ([]agent.ModelInfo, error) {
	proc, err := start(ctx, "app-server")
	if err != nil {
		return nil, err
	}
	conn := NewConn(proc.Stdin, proc.Stdout, nil)
	defer func() {
		_ = conn.Close()
		_ = proc.Stop()
		_ = proc.Wait()
	}()
	go func() {
		for range conn.Notifications() {
		}
	}()
	var init InitializeResult
	if err := conn.Call(ctx, MethodInitialize, &InitializeParams{
		ClientInfo: ClientInfo{Name: "Anorak", Title: "Anorak", Version: e.ClientVersion},
	}, &init); err != nil {
		return nil, fmt.Errorf("ask codex its models: %w", err)
	}
	if err := conn.Notify(ctx, MethodInitialized, nil); err != nil {
		return nil, fmt.Errorf("ask codex its models: %w", err)
	}
	var models []agent.ModelInfo
	cursor := ""
	for range 20 {
		var page ModelListResult
		if err := conn.Call(ctx, MethodModelList, &ModelListParams{Cursor: cursor}, &page); err != nil {
			return nil, fmt.Errorf("ask codex its models: %w", err)
		}
		for _, m := range page.Data {
			if m.Hidden {
				continue
			}
			info := agent.ModelInfo{ID: m.ID, Name: m.DisplayName, Default: m.IsDefault}
			for _, r := range m.SupportedReasoningEfforts {
				info.Efforts = append(info.Efforts, r.ReasoningEffort)
			}
			if info, ok := agent.SanitizeModel(info); ok {
				models = append(models, info)
			}
		}
		if page.NextCursor == nil || *page.NextCursor == "" {
			return models, nil
		}
		cursor = *page.NextCursor
	}
	return nil, errors.New("codex's models don't end")
}

// state is what the adapter keeps in the attempt's spool: Codex's thread, which a resume after a crash continues once
// the turn reached it, unless a plan revision or an approval went out first.
type state struct {
	ThreadID  string `json:"thread_id"`
	Submitted bool   `json:"submitted,omitzero"`
	Published bool   `json:"published,omitzero"`
	// Ended says the turn's end saved At and Context: only such a state is continued.
	Ended bool `json:"ended,omitzero"`
	// Told are the digests of what a thread that may be kept was given, by name: its rules' parts and reference blocks
	// (conversation.KeptStart) and its tools ("tool." and the tool's name), which Codex fixes at the thread's start.
	Told map[string]string `json:"told,omitzero"`
	// At and Context are, as a kept thread's turn ended, when its latest request was answered and that request's
	// tokens, its output included.
	At      time.Time `json:"at,omitzero"`
	Context int64     `json:"context,omitzero"`
	// Compacted says Codex compacted the thread: its summary may lack what the thread was told, so it isn't continued.
	Compacted bool `json:"compacted,omitzero"`
}

// pauseContext is the context, in tokens, past which a thread whose prompt cache ran out starts new rather than
// continue: Codex then reads all of it uncached, more than a new thread's start, about 40,000 tokens.
const pauseContext = 45_000

// cacheLife is how long Codex's prompt cache of a thread was measured to last unread: warm after 2 hours, cold after 4
//. OpenAI promises only 30 minutes.
const cacheLife = 2 * time.Hour

// pauseWhy is why a kept thread can't continue at now for its age or size: "state" when either isn't known (or it
// ended after now), "pause" when its cache ran out and its context is past pauseContext.
func pauseWhy(kept state, now time.Time) string {
	switch age := now.Sub(kept.At); {
	case kept.At.IsZero() || kept.Context <= 0 || age < 0:
		return "state"
	case age > cacheLife && kept.Context > pauseContext:
		return "pause"
	}
	return ""
}

const toldTool = "tool."

// toolDigest is the digest of what Codex has of a dynamic tool.
func toolDigest(t runner.Tool) string {
	return conversation.Digest(t.Name + "\n" + t.Description + "\n" + string(t.InputSchema))
}

// input is a turn's message, with its attachments' images.
func input(prompt string, attachments []runner.Attachment) []UserInput {
	in := []UserInput{{Type: "text", Text: prompt}}
	for _, img := range runner.Images(attachments) {
		in = append(in, UserInput{Type: "image", URL: "data:" + img.MediaType + ";base64," + base64.StdEncoding.EncodeToString(img.Data)})
	}
	return in
}

// Start starts a new thread for the turn, with the repo's other tasks and the task's conversation as its first
// message.
func (e *Engine) Start(ctx context.Context, turn *runner.Turn) (runner.Session, error) {
	if turn.MemoryReview {
		return e.open(ctx, turn, &conversation.History{}, state{}, false, []UserInput{{Type: "text", Text: conversation.ReviewPrompt(turn.Conversation, turn.Memory)}})
	}
	h := conversation.Read(turn.Conversation)
	var st state
	opening := conversation.References(turn)
	if turn.Keep {
		opening, st.Told = conversation.KeptStart(turn, planRule, reviewRule)
		for _, t := range slices.Concat(turn.Tools, turn.Later) {
			st.Told[toldTool+t.Name] = toolDigest(t)
		}
	}
	return e.open(ctx, turn, h, st, false, input(opening+h.Prompt+runner.AttachmentsPrompt(turn.Attachments), turn.Attachments))
}

// Resume continues the thread the attempt started before the runner restarted, once the turn reached it. One that
// published a plan revision or an approval can't: the conversation the attempt starts from doesn't hold them. Its
// lease runs out instead, and the turn's next attempt carries on from the conversation.
func (e *Engine) Resume(ctx context.Context, turn *runner.Turn) (runner.Session, error) {
	var st state
	if l := turn.Lease; l.Mode == agent.PhaseReview && l.Review != nil && l.Review.Pull != nil { // its thread and home are gone: the next attempt starts over
		return nil, runner.ErrResumeUnsupported
	}
	if raw := turn.State.Saved(); len(raw) == 0 || json.Unmarshal(raw, &st) != nil || st.ThreadID == "" || !st.Submitted || st.Published {
		return nil, runner.ErrResumeUnsupported
	}
	st.Ended = false // the resumed turn's own end saves it
	return e.open(ctx, turn, conversation.Read(turn.Conversation), st, false, []UserInput{{Type: "text", Text: resumePrompt}})
}

// Continue continues the thread the folder's last turn ended,
// with the turn's own rules, the reference blocks that changed and what happened since as its message. Codex keeps a
// thread's developer instructions and tools whatever a resume passes, so a turn whose session rules differ, that lost
// a block or that offers a tool the thread lacks can't: it answers why by the log's names.
func (e *Engine) Continue(ctx context.Context, turn *runner.Turn) (runner.Session, error) {
	var kept state
	if turn.Kept == nil || turn.MemoryReview || json.Unmarshal(turn.Kept.State, &kept) != nil {
		return nil, &runner.NoContinue{Why: []string{"state"}}
	}
	var why []string
	if kept.ThreadID == "" || !kept.Ended {
		why = append(why, "state")
	}
	h, ok := conversation.Since(turn.Conversation, turn.Kept.Turn, turn.Lease.Turn)
	if !ok {
		why = append(why, "conversation")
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
	for k, d := range kept.Told { // a tool the turn doesn't offer stays in the thread, and its calls are refused
		if strings.HasPrefix(k, toldTool) {
			c.Told[k] = d
		}
	}
	for _, t := range turn.Tools {
		if d := toolDigest(t); kept.Told[toldTool+t.Name] != d {
			why = append(why, "tools")
			break
		}
	}
	if len(why) > 0 {
		return nil, &runner.NoContinue{Why: why}
	}
	st := state{ThreadID: kept.ThreadID, Told: c.Told, At: kept.At, Context: kept.Context} // nothing of this attempt's is published yet
	s, err := e.open(ctx, turn, h, st, true, input(c.Opening+h.Prompt+runner.AttachmentsPrompt(turn.Attachments), turn.Attachments))
	if cs, ok := s.(*session); ok && err == nil {
		cs.had = c.Had
		c.LogContinued(turn)
	}
	return s, err
}

// gone reports whether Codex refused to resume a thread because it no longer has it.
func gone(err error) bool {
	rpcErr, ok := errors.AsType[*RPCError](err)
	return ok && rpcErr.Code == rpcInvalidRequest && strings.HasPrefix(rpcErr.Message, "no rollout found for thread id")
}

const rpcInvalidRequest = -32600

// open starts the app-server on the thread st names, new when it names none, and starts the turn with input. With late,
// a continue's, everything before the turn's start fails as unsent, and st reaches the spool only once Codex took the
// turn: a restart then never resumes a kept thread without its turn.
func (e *Engine) open(ctx context.Context, turn *runner.Turn, h *conversation.History, st state, late bool, input []UserInput) (runner.Session, error) {
	unsent := func(err error) error {
		if late {
			return fmt.Errorf("%w: %w", runner.ErrContinueUnsent, err)
		}
		return err
	}
	if turn.Worktree == nil {
		return nil, unsent(errors.New("the Codex engine runs only in a sandbox"))
	}
	if effort := turn.Lease.Effort; effort != "" && !slices.Contains(efforts, effort) {
		return nil, unsent(fmt.Errorf("%w: codex takes no effort %q", runner.ErrEffortUnsupported, effort))
	}
	proc, err := turn.Worktree.Start(ctx, Name, "app-server")
	if err != nil {
		return nil, unsent(err)
	}
	s := newSession(turn, h, proc, e.Version())
	s.st, s.resumed, s.lastSize = st, st.ThreadID != "", st.Context
	s.conn = NewConn(proc.Stdin, proc.Stdout, s.serve)
	go s.run()
	sctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	if err := s.begin(sctx, turn, st.ThreadID, late, input, e.ClientVersion); err != nil {
		_ = s.Stop()
		for range s.out { // the loop ends with the server
		}
		return nil, fmt.Errorf("start codex: %w", err)
	}
	return s, nil
}

// developerInstructions are the thread's: a one-shot call's or memory review job's own, else Anorak's rules for the turn
// and then the person's instructions of its agent.
func (s *session) developerInstructions(turn *runner.Turn) string {
	switch {
	case turn.OneShot != nil:
		return turn.OneShot.System
	case s.memoryReview:
		return conversation.ReviewSystemPrompt
	case turn.Keep: // Codex keeps a thread's first ones at a resume; the rest goes in its messages
		return conversation.SessionRules(turn, planRule, reviewRule)
	}
	return conversation.SystemPrompt(turn, planRule, reviewRule)
}

// begin connects, opens the thread and starts the turn. A continue's (late) failure before the turn's start is unsent,
// or the thread gone when Codex no longer has it; from turn/start on Codex may have the message.
func (s *session) begin(ctx context.Context, turn *runner.Turn, threadID string, late bool, input []UserInput, clientVersion string) error {
	init, thread, err := s.openThread(ctx, turn, threadID, late, clientVersion)
	switch {
	case err != nil && late && gone(err):
		return fmt.Errorf("%w: %w", runner.ErrSessionGone, err)
	case err != nil && late:
		return fmt.Errorf("%w: %w", runner.ErrContinueUnsent, err)
	case err != nil:
		return err
	}
	go s.sessionLimits(ctx)
	if turn.Lease.ContextItems && !s.memoryReview {
		items := s.contextItems(ctx, init.CodexHome, thread)
		s.mu.Lock()
		s.pendingContext = items
		s.mu.Unlock()
	}
	mode := "default" // a build turn never inherits a resumed thread's planning mode
	if s.mode == agent.PhasePlan && !s.memoryReview {
		mode = "plan"
	}
	effort := turn.Lease.Effort
	s.mu.Lock()
	s.effort = cmp.Or(effort, thread.ReasoningEffort)
	s.mu.Unlock()
	var started TurnResult
	if err := s.conn.Call(ctx, MethodTurnStart, &TurnStartParams{
		ThreadID: thread.Thread.ID, Input: input, Effort: effort,
		CollaborationMode: &CollaborationMode{Mode: mode, Settings: ModeSettings{Model: thread.Model, ReasoningEffort: effort}},
	}, &started); err != nil {
		if effort != "" && effortRefused(err) {
			return fmt.Errorf("%w: %w", runner.ErrEffortUnsupported, err) // the model doesn't take it; trying again won't help
		}
		return err
	}
	s.mu.Lock()
	s.turnID = cmp.Or(s.turnID, started.Turn.ID)
	s.mu.Unlock()
	return s.reachedThread()
}

// openThread connects and starts the thread, or resumes the one threadID names, with the turn's settings, and keeps
// its ID in the spool unless late.
func (s *session) openThread(ctx context.Context, turn *runner.Turn, threadID string, late bool, clientVersion string) (*InitializeResult, *ThreadResult, error) {
	var init InitializeResult
	if err := s.conn.Call(ctx, MethodInitialize, &InitializeParams{
		ClientInfo:   ClientInfo{Name: "Anorak", Title: "Anorak", Version: clientVersion},
		Capabilities: Capabilities{ExperimentalAPI: true},
	}, &init); err != nil {
		return nil, nil, err
	}
	if s.version == "" { // "Anorak/<version> (...)"
		if _, rest, ok := strings.Cut(init.UserAgent, "/"); ok {
			if v, _, _ := strings.Cut(rest, " "); len(v) <= 64 {
				s.version = v
			}
		}
	}
	if err := s.conn.Notify(ctx, MethodInitialized, nil); err != nil {
		return nil, nil, err
	}
	if s.mode == agent.PhaseNode && !nodeChecked(s.version) {
		return nil, nil, fmt.Errorf("%w: Codex %s isn't one Anorak checked runs nothing in a node turn", runner.ErrNodeUnsupported, s.version)
	}
	if s.pull && (!nodeChecked(s.version) || !agent.PullReviewChecked(Name, s.version)) {
		return nil, nil, fmt.Errorf("%w: Codex %s isn't one Anorak checked loads none of a pull request's instructions", runner.ErrPullReviewUnsupported, s.version)
	}
	params := &ThreadParams{ThreadID: threadID, Model: turn.Lease.Model, DeveloperInstructions: s.developerInstructions(turn)}
	if s.mode.ReadOnly() || s.memoryReview { // a memory review's folder is empty, and it may change nothing else either
		config, err := s.planConfig(ctx)
		if err != nil {
			return nil, nil, err
		}
		params.Sandbox, params.ApprovalPolicy, params.Config = "read-only", "never", config
		if s.memoryReview || s.mode == agent.PhaseReview || s.mode == agent.PhaseNode { // nothing read from the change leaves through a search
			config["web_search"] = "disabled"
		}
		if s.sealed() {
			if err := s.nodeFeatures(ctx, config); err != nil {
				if s.pull && errors.Is(err, runner.ErrNodeUnsupported) {
					err = fmt.Errorf("%w: %w", runner.ErrPullReviewUnsupported, err)
				}
				return nil, nil, err
			}
		}
		// a prompt node's attempt never resumes, nor a pull request turn's, whose home is gone after it
		params.Ephemeral = s.memoryReview || s.pull || s.mode == agent.PhaseNode && turn.Lease.Node != nil && turn.Lease.Node.NoWorkspace
	} else { // reads run unasked; a write or the network asks the person, whatever the account's configuration says
		params.Sandbox, params.ApprovalPolicy, params.ApprovalsReviewer = "read-only", "on-request", "user"
	}
	if server := turn.Lease.ModelServer; server != nil {
		if params.Config == nil {
			params.Config = map[string]any{}
		}
		maps.Copy(params.Config, agent.CodexServerConfig(server))
	}
	var thread ThreadResult
	if threadID == "" {
		tools := turn.Tools
		if turn.Keep { // so a later turn that offers them can continue the thread
			tools = slices.Concat(tools, turn.Later)
		}
		for _, t := range tools {
			params.DynamicTools = append(params.DynamicTools, DynamicTool{Type: "function", Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
		}
		if err := s.conn.Call(ctx, MethodThreadStart, params, &thread); err != nil {
			return nil, nil, err
		}
	} else if err := s.conn.Call(ctx, MethodThreadResume, params, &thread); err != nil {
		return nil, nil, err
	}
	s.mu.Lock()
	s.threadID, s.model = thread.Thread.ID, thread.Model
	s.mu.Unlock()
	if err := checkApplied(params, &thread); err != nil {
		return nil, nil, err
	}
	if s.mode.ReadOnly() || s.memoryReview {
		if err := s.checkNoMCP(ctx); err != nil {
			return nil, nil, err
		}
	}
	if s.sealed() {
		if err := s.checkNodeFeatures(ctx); err != nil {
			if s.pull && errors.Is(err, runner.ErrNodeUnsupported) {
				err = fmt.Errorf("%w: %w", runner.ErrPullReviewUnsupported, err)
			}
			return nil, nil, err
		}
	}
	if s.pull {
		if err := s.checkNoRepoContext(ctx, init.CodexHome, &thread); err != nil {
			return nil, nil, err
		}
	}
	if late {
		return &init, &thread, nil
	}
	if err := s.update(func(st *state) { st.ThreadID = thread.Thread.ID }); err != nil {
		return nil, nil, fmt.Errorf("keep the thread's ID: %w", err)
	}
	return &init, &thread, nil
}

// checkApplied fails a thread whose sandbox or approvals Codex didn't take as asked, rather than run the turn with
// fewer of them.
func checkApplied(asked *ThreadParams, thread *ThreadResult) error {
	sb := thread.Sandbox
	approval := strings.Trim(string(thread.ApprovalPolicy), `"`)
	if sb.Type != "readOnly" || sb.NetworkAccess != nil && sb.NetworkAccess != false || approval != asked.ApprovalPolicy ||
		asked.ApprovalsReviewer != "" && thread.ApprovalsReviewer != asked.ApprovalsReviewer {
		return fmt.Errorf("codex took the sandbox %q (network %v) and approvals %s by %q, not a read-only sandbox and %s approvals",
			sb.Type, sb.NetworkAccess, cmp.Or(approval, "none"), thread.ApprovalsReviewer, asked.ApprovalPolicy)
	}
	return nil
}

// reachedThread keeps that the turn reached the thread, which a resume needs, and whatever the loop marked meanwhile.
func (s *session) reachedThread() error {
	return s.update(func(st *state) { st.Submitted = true })
}

// planConfig turns off, for a planning turn's thread, every MCP server the account's configuration names, its plugins
// and its connectors: a read-only sandbox doesn't stop a remote service from changing things. An empty table wouldn't:
// Codex merges configuration layers.
func (s *session) planConfig(ctx context.Context) (map[string]any, error) {
	servers := map[string]any{}
	cursor := ""
	for range 100 {
		var page MCPStatusResult
		if err := s.conn.Call(ctx, MethodMCPServerStats, &MCPStatusParams{Cursor: cursor}, &page); err != nil {
			return nil, fmt.Errorf("list the account's MCP servers: %w", err)
		}
		for _, srv := range page.Data {
			if srv.PluginID == nil && srv.Name != appsServer {
				servers[srv.Name] = map[string]any{"enabled": false}
			}
		}
		if page.NextCursor == nil || *page.NextCursor == "" {
			return map[string]any{
				"mcp_servers": servers,
				"features":    map[string]any{"apps": false, "plugins": false, "remote_plugin": false},
			}, nil
		}
		cursor = *page.NextCursor
	}
	return nil, errors.New("the account's MCP servers don't end")
}

// checkNoMCP fails a planning turn whose thread still has an MCP tool, rather than promise a read-only turn it can't.
func (s *session) checkNoMCP(ctx context.Context) error {
	cursor := ""
	for range 100 {
		var page MCPStatusResult
		if err := s.conn.Call(ctx, MethodMCPServerStats, &MCPStatusParams{ThreadID: s.thread(), Cursor: cursor}, &page); err != nil {
			return fmt.Errorf("list the thread's MCP servers: %w", err)
		}
		for _, srv := range page.Data {
			if len(srv.Tools) > 0 && (srv.RuntimeStatus == nil || *srv.RuntimeStatus != "disabled") {
				return fmt.Errorf("the MCP server %q couldn't be turned off for a planning turn", srv.Name)
			}
		}
		if page.NextCursor == nil || *page.NextCursor == "" {
			return nil
		}
		cursor = *page.NextCursor
	}
	return errors.New("the thread's MCP servers don't end")
}

// sealed is a turn that runs with Anorak's tools alone and every feature but nodeFeaturesOn off: a node turn's, or a
// pull request's.
func (s *session) sealed() bool { return s.mode == agent.PhaseNode || s.pull }

// checkNoRepoContext fails a pull request turn whose thread loaded an instruction file, has a skill that isn't Codex's
// own or the host admin's, or runs in the workspace, before any prompt: the pull request's AGENTS.md and skills are its
// author's.
func (s *session) checkNoRepoContext(ctx context.Context, home string, thread *ThreadResult) error {
	inside := func(p, dir string) bool {
		rel, err := filepath.Rel(dir, p)
		return dir != "" && err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
	}
	if len(thread.InstructionSources) > 0 {
		return fmt.Errorf("%w: Codex loaded %s", runner.ErrPullReviewUnsupported, strings.Join(thread.InstructionSources, ", "))
	}
	if home == "" || filepath.Clean(thread.Cwd) != filepath.Clean(home) || inside(thread.Cwd, s.workspace) {
		return fmt.Errorf("%w: Codex's thread runs in %s, not in its own private home", runner.ErrPullReviewUnsupported, thread.Cwd)
	}
	var skills SkillsListResult
	if err := s.conn.Call(ctx, MethodSkillsList, &SkillsListParams{Cwds: []string{thread.Cwd}}, &skills); err != nil {
		return fmt.Errorf("%w: list Codex's skills: %w", runner.ErrPullReviewUnsupported, err)
	}
	for _, entry := range skills.Data {
		for _, sk := range entry.Skills {
			if sk.Enabled && sk.Scope != "admin" && (sk.Scope != "system" || !inside(sk.Path, filepath.Join(home, "skills"))) {
				return fmt.Errorf("%w: Codex has the skill %q (%s) at %s", runner.ErrPullReviewUnsupported, sk.Name, sk.Scope, sk.Path)
			}
		}
	}
	return nil
}

// nodeVersions are the Codex versions checked to run no command, change no file and reach nothing else in a node turn
// with every feature off but nodeFeaturesOn. A newer one may bring a way to run something no feature turns off.
var nodeVersions = func() []string { e, _ := agent.EngineByName(Name); return e.NodeVersions }()

var releaseRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`) // a prerelease may differ from the release checked

func nodeChecked(version string) bool {
	return releaseRe.MatchString(version) && slices.ContainsFunc(nodeVersions, func(p string) bool { return strings.HasPrefix(version, p) })
}

// readsOn are features that read as on whatever the configuration says, and run nothing in a node turn: unified_exec
// once shell_tool is off, and daemon_updates, the background daemon updating Codex itself.
var readsOn = map[string]bool{"unified_exec": true, "daemon_updates": true}

// nodeFeaturesOn are the features a node turn keeps: none runs or reaches anything.
var nodeFeaturesOn = map[string]bool{
	"api_key_cyber_access_programs": true, "api_key_model_discovery": true, "compaction_image_budget": true,
	"content_item_kinds": true, "deferred_tool_world_state": true, "enable_request_compression": true, "fast_mode": true,
	"incremental_tools": true, "incremental_tools_legacy_gcp": true, "instant_interrupt": true,
	"prediction_preserve_parent_tools": true, "reasoning_effort_override": true, "system_proxy_fallback": true,
	"ultrafast_mode": true, "unbounded_connection_retries": true,
}

// nodeFeatures turns off, for a node turn's thread, every feature Codex lists but nodeFeaturesOn, so one that runs
// commands, changes files, browses or starts agents is off, and so is one nobody checked yet.
func (s *session) nodeFeatures(ctx context.Context, config map[string]any) error {
	off, ok := config["features"].(map[string]any)
	if !ok {
		off = map[string]any{}
		config["features"] = off
	}
	return s.eachFeature(ctx, "", func(name, stage string, _ bool) error {
		if stage != "removed" && !nodeFeaturesOn[name] {
			off[name] = false
		}
		return nil
	})
}

// checkNodeFeatures fails a node turn whose thread still has a feature on that it doesn't keep, rather than run with it.
func (s *session) checkNodeFeatures(ctx context.Context) error {
	shell := true
	err := s.eachFeature(ctx, s.thread(), func(name, stage string, enabled bool) error {
		switch {
		case name == "shell_tool":
			shell = enabled
		case !enabled || stage == "removed" || nodeFeaturesOn[name] || readsOn[name]:
		default:
			return fmt.Errorf("%w: the Codex feature %q couldn't be turned off", runner.ErrNodeUnsupported, name)
		}
		return nil
	})
	if err == nil && shell {
		err = fmt.Errorf("%w: Codex's shell couldn't be turned off", runner.ErrNodeUnsupported)
	}
	return err
}

func (s *session) eachFeature(ctx context.Context, threadID string, each func(name, stage string, enabled bool) error) error {
	cursor := ""
	for range 100 {
		var page FeatureListResult
		if err := s.conn.Call(ctx, MethodFeatureList, &FeatureListParams{ThreadID: threadID, Cursor: cursor}, &page); err != nil {
			return fmt.Errorf("%w: list Codex's features: %w", runner.ErrNodeUnsupported, err)
		}
		for _, f := range page.Data {
			if err := each(f.Name, f.Stage, f.Enabled); err != nil {
				return err
			}
		}
		if page.NextCursor == nil || *page.NextCursor == "" {
			return nil
		}
		cursor = *page.NextCursor
	}
	return errors.New("the list of Codex's features doesn't end")
}
