// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// ErrResumeUnsupported is what an engine that can't resume its own session after a runner restart answers. The lease
// then runs out, and the turn's next attempt rebuilds the context from the conversation.
var ErrResumeUnsupported = errors.New("the engine can't resume this session")

// ErrEffortUnsupported is what an engine answers to a reasoning effort it doesn't take; the turn fails for good.
var ErrEffortUnsupported = errors.New("the engine takes no such effort")

// ErrNodeUnsupported is what an engine answers to a node turn it can't run with every one of its own tools off, such
// as a version nobody checked; the turn fails for good.
var ErrNodeUnsupported = errors.New("the engine can't run node turns")

// ErrModeUnsupported is what an engine answers to a turn's mode it can't run as that mode promises, such as a planning
// turn on a version nobody checked changes nothing in its planning mode; the turn fails for good.
var ErrModeUnsupported = errors.New("the engine can't run this mode")

// ErrProgramMissing is an engine's program that can't start on the host: missing, or not one its account may run.
var ErrProgramMissing = errors.New("the engine's program can't start")

// ErrNeedsSetup is an engine the host lacks the setup of that Anorak runs its program with.
var ErrNeedsSetup = errors.New("the engine needs its host's setup")

// ErrUnsupportedCPU is an engine whose program the host's processor can't run.
var ErrUnsupportedCPU = errors.New("the host's processor can't run the engine's program")

// ErrLoginRequired is an engine the sandbox didn't start, as the person isn't signed in to it; the turn fails with
// login_required.
var ErrLoginRequired = errors.New("the engine's program needs its sign-in first")

// ErrNoContinue is what an engine answers to a kept session the turn can't continue, such as one whose rules changed;
// the turn starts a new session.
var ErrNoContinue = errors.New("the turn can't continue the kept session")

// NoContinue is ErrNoContinue naming why, for the host's log: the parts of the rules and the reference blocks that
// changed, never their text.
type NoContinue struct{ Why []string }

func (e *NoContinue) Error() string { return ErrNoContinue.Error() + ": " + strings.Join(e.Why, ",") }

func (e *NoContinue) Unwrap() error { return ErrNoContinue }

// ErrContinueUnsent wraps what stopped a continue before the turn's instruction could reach the engine: nothing of the
// turn ran, so it starts a new session in the same attempt. A continue that fails later fails the attempt.
var ErrContinueUnsent = errors.New("the kept session didn't start")

// ErrSessionGone is an ErrContinueUnsent for a kept session the engine no longer has.
var ErrSessionGone = fmt.Errorf("%w: the engine no longer has it", ErrContinueUnsent)

// KeptSession is the engine's session a folder's last turn ended, kept with the folder for its next turn to continue
//. It never holds a credential.
type KeptSession struct {
	Engine      string     `json:"engine"`
	Version     string     `json:"version,omitzero"` // the engine's, for the log
	ModelServer string     `json:"model_server,omitzero"`
	Task        int64      `json:"task"`
	Turn        string     `json:"turn"`  // the turn it ended
	State       json.Value `json:"state"` // the adapter's own, as the attempt's spool keeps it
}

// SessionKeeper is a workspace that keeps its folder's session between turns.
type SessionKeeper interface {
	// TakeSession removes the kept session from the folder and answers it, nil when there is none.
	TakeSession() (*KeptSession, error)
	KeepSession(s *KeptSession) error
	// Made reports whether this attempt's prepare made the folder, which then kept no session.
	Made() bool
}

// ContinuedSession is a session that continued a kept one, which names the reference blocks it didn't give again
// because the session had them from an earlier turn: memory, tasks, issues or epic.
type ContinuedSession interface {
	KeptBlocks() []string
}

// Continuer is an engine whose turn can continue the session its folder's last turn ended.
type Continuer interface {
	// Continue continues turn.Kept. It fails before the session ran anything, so the turn can still Start.
	Continue(ctx context.Context, turn *Turn) (Session, error)
}

// ContinuesNow is a Continuer that continues only while it says so, as an ACP engine does only on a version checked to
// continue; a Continuer without it always does. While it says no, its turns keep no session and send no record of one.
type ContinuesNow interface {
	Continues() bool
}

// continuing reports whether the engine's turns continue kept sessions now.
func continuing(e Engine) bool {
	if _, ok := e.(Continuer); !ok {
		return false
	}
	gate, ok := e.(ContinuesNow)
	return !ok || gate.Continues()
}

// Engine is an engine adapter, with the operations of docs/anorak/agents.md ("Engine operations"). The Claude Code
// and Codex adapters arrive with issue 83 and
// issue 84; a runner advertises only the engines it has adapters for.
type Engine interface {
	Info() agent.EngineInfo
	// Start starts a session for the turn: the conversation, mode, model, working tree and tool permissions.
	Start(ctx context.Context, turn *Turn) (Session, error)
	// Resume resumes the engine's own session after a runner restart, for the same driver only.
	Resume(ctx context.Context, turn *Turn) (Session, error)
}

// Turn is what an engine needs to run a leased attempt.
type Turn struct {
	Lease        *agent.Lease
	Conversation []agent.Envelope // the sanitized durable events through the lease's head
	Worktree     *Worktree        // the task's worktree in its person's sandbox; nil for a runner without one
	// Workspace says where a kept workspace stands against the lease when it isn't simply at its base; the engine
	// tells the agent. Nil when the workspace is at the base, or for a runner without a sandbox.
	Workspace *WorkspaceNote
	// State keeps the adapter's own state with the attempt's spool, so a resume after a restart finds it.
	State *EngineState
	// Tasks are the repo's other tasks when the turn started, which the engine gives the model as reference; nil until
	// the server sends them.
	Tasks *agent.TaskSnapshot
	// Tools are the runner's lookups the engine offers the model, on start and on resume.
	Tools []Tool
	// Later are tools a later build turn in the same folder may offer that this one doesn't, each refusing its call
	// here, for an engine that fixes a session's tools as it starts.
	Later []Tool
	// Memory is the notes of the turn's person as the attempt started, for a new session's first message; nil without memory.
	Memory *agent.MemorySnapshot
	// PersonalMCP is the driver's connected services as the attempt started, whose tools are in Tools; nil without any.
	PersonalMCP *agent.PersonalMCPListing
	// Attachments are the files the person sent with the turn's instruction, for a new session's first message.
	Attachments []Attachment
	// MemoryReview makes the session a background memory review of the turn in Conversation, with the notes in Memory:
	// no plan mode or workspace of the task's, and every tool but the runner's own refused without asking.
	MemoryReview bool
	// OneShot makes a MemoryReview session a one-shot call: its system prompt, its message and no tools, from
	// OneShotTurn.
	OneShot *OneShot
	// Kept is the session the folder's last turn ended, which Continuer.Continue continues; nil for a new session.
	Kept *KeptSession
	// Keep says the turn's session may be kept at its end, so the adapter's state says what the session was given.
	Keep bool
	Log  *slog.Logger // the attempt's, nil for none
}

// Tool is a lookup the runner answers for the model during a turn. The model gives only the input; whatever the lookup
// reads about, such as the repo, comes from the attempt.
type Tool struct {
	Name        string // letters, digits, _ and -, unique in the turn
	Description string
	InputSchema json.Value // the JSON Schema of the input, an object
	// Call answers an input. Its error is the tool failing, which the model reads.
	Call func(ctx context.Context, input json.Value) (string, error)
	// Group is the group of what agents may do that a tool named by the turn is in; a fixed tool's is agent.ToolGroups'.
	Group string
	// Asks makes the driver approve each call, once, whatever they allowed for the task: the adapter asks through Ask
	// and reports through Ended a call that ended, and Call refuses a call that wasn't approved.
	Asks bool
	// Card is what the approval card of a call of a tool that asks shows, and what the card was read from, such as the
	// request the call sends, which the approved call gets back through approvedFrom; or why it can't be asked.
	Card func(ctx context.Context, input json.Value) (card Asked, from string, err error)
	// MaskInput hides what the journal must not keep of a call's input, such as secret values.
	MaskInput func(input json.Value) json.Value
	guard     *approvals
}

// Asked is what an approval card of a tool that asks shows.
type Asked struct {
	Summary       string
	Permission    *agent.PermissionCard
	PermissionPin string
	Pin, Seal     string // the server's card's pin of the request and its seal, which approval.requested carries
	Edit          string // the name the card offers to edit, sealed with it
	Granted       bool   // the server's grant covers the call: it runs without asking
}

// JournalInput is a call's input as its tool.call keeps it.
func (t Tool) JournalInput(input json.Value) json.Value {
	if t.MaskInput == nil {
		return input
	}
	return t.MaskInput(input)
}

var errHiddenCard = errors.New("redaction had to hide part of this card, so it can't be allowed: ask again without secrets in the input")

var (
	errNotApproved = errors.New("not approved: the driver approves each call of this tool first, and nothing changed")
	errGivenUp     = errors.New("the call was given up before the change ran")
)

// approvalTTL is how long an allow waits for its call before it approves nothing.
var approvalTTL = time.Minute

// approvals are an attempt's approvals of calls of tools that ask. One call is asked about at a time, from its ask
// until it returns or its approval ends, and an allow approves the same input once.
type approvals struct {
	turn  chan struct{}
	mu    sync.Mutex
	key   string // the approved call, until it runs
	call  string // the engine's id for it
	from  string // what its card was read from
	req   string // its approval's request_id
	timer *time.Timer
	gen   int             // moves at every drop, so an answer to an ask from before approves nothing
	hide  map[string]bool // request_ids of sealed cards the host's redaction changed, which approve nothing
}

func newApprovals() *approvals {
	return &approvals{turn: make(chan struct{}, 1), hide: map[string]bool{}}
}

// hidden makes the approval of the card request approve nothing.
func (g *approvals) hidden(request string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hide[request] = true
}

// guard makes each tool that asks run only once approved, through g.
func (g *approvals) guard(tools []Tool) []Tool {
	for i, t := range tools {
		if !t.Asks {
			continue
		}
		call := t.Call
		tools[i].guard = g
		tools[i].Call = func(ctx context.Context, input json.Value) (string, error) {
			g.mu.Lock()
			// keyed by tool and input, not call id: an identical call that wasn't asked about takes the allow, to the same effect
			if key := approvalKey(t.Name, input); g.key == "" || g.key != key {
				g.mu.Unlock()
				return "", errNotApproved
			}
			approved := approvedCall{from: g.from, request: g.req}
			g.key, g.call, g.from, g.req = "", "", "", ""
			g.timer.Stop()
			g.mu.Unlock()
			defer func() { <-g.turn }()
			return call(context.WithValue(ctx, approvedFromKey{}, approved), input)
		}
	}
	return tools
}

type approvedFromKey struct{}

type approvedCall struct{ from, request string }

// approvedFrom is what the card of the approval a call runs under was read from, as its tool's Card said.
func approvedFrom(ctx context.Context) (string, bool) {
	a, ok := ctx.Value(approvedFromKey{}).(approvedCall)
	return a.from, ok
}

// approvedRequest is the request_id of the approval a call runs under.
func approvedRequest(ctx context.Context) string {
	a, _ := ctx.Value(approvedFromKey{}).(approvedCall)
	return a.request
}

// approvalKey names a call by its tool and its input's canonical JSON, so the same input written another way matches.
func approvalKey(tool string, input json.Value) string {
	var v any
	if json.Unmarshal(input, &v) != nil {
		return ""
	}
	b, err := json.MarshalDeterministic(v)
	if err != nil {
		return ""
	}
	return tool + "\x00" + string(b)
}

// free ends the approval that waits for its call, if any. g.mu is held.
func (g *approvals) free() {
	if g.key != "" {
		g.key, g.call, g.from, g.req = "", "", "", ""
		g.timer.Stop()
		<-g.turn
	}
}

// drop ends the approval that waits for its call, at an interrupt or the turn's end, and every ask before it.
func (g *approvals) drop() {
	if g == nil { // the attempt ended before its tools were made
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.gen++
	g.free()
}

// Ended ends the approval of the engine's call callID if that call ended without running, as when the engine gave
// it up after the driver allowed it.
func (t Tool) Ended(callID string) {
	if g := t.guard; g != nil {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.call == callID {
			g.free()
		}
	}
}

// Ask asks the driver about the engine's call callID of a tool that asks: ask shows them the card and answers the
// approval's request_id and whether they allowed it, which approves that call once. Until it runs, ends or the
// approval is dropped or runs out, every other such call waits here.
func (t Tool) Ask(ctx context.Context, callID string, input json.Value, ask func(Asked) (string, bool, error)) (bool, error) {
	g := t.guard
	if g == nil || t.Card == nil {
		return false, errNotApproved
	}
	key := approvalKey(t.Name, input)
	if key == "" {
		return false, errors.New("the input must be JSON")
	}
	g.mu.Lock()
	gen := g.gen // before the wait, so a call from before a drop is never asked about after it
	g.mu.Unlock()
	select {
	case g.turn <- struct{}{}:
	case <-ctx.Done():
		return false, context.Cause(ctx)
	}
	g.mu.Lock()
	stale := gen != g.gen
	g.mu.Unlock()
	var card Asked
	var from, req string
	var err error
	switch {
	case stale:
		err = errGivenUp
	default:
		card, from, err = t.Card(ctx, input) // once the turn is taken, so the card reads its target as it is now
	}
	if err == nil && len(card.Summary) > agent.MaxCardSummary { // the driver approves all of it or nothing
		err = errors.New("this change is too long to ask about: make a smaller one")
	}
	allowed := false
	switch {
	case err == nil && card.Granted: // the driver's Always for this task, which the server keeps, covers it: no card
		allowed = true
	case err == nil:
		req, allowed, err = ask(card)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case err == nil && allowed && (gen != g.gen || ctx.Err() != nil): // the engine gave the call up meanwhile
		err = errGivenUp
	case err == nil && allowed && g.hide[req]:
		err = errHiddenCard
	case err == nil && allowed:
		var timer *time.Timer
		timer = time.AfterFunc(approvalTTL, func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			if g.timer == timer {
				g.free()
			}
		})
		g.key, g.call, g.from, g.req, g.timer = key, callID, from, req, timer
		return true, nil
	}
	<-g.turn
	return false, err
}

// EngineState is an engine adapter's state for an attempt, such as its native session's ID, kept in the attempt's
// spool. It is the adapter's to read and write, and never holds a credential. A review's is kept in memory only.
type EngineState struct {
	a     *attempt
	local json.Value
}

// transientState is a session's state that nothing resumes, such as a review's.
func transientState() *EngineState { return &EngineState{} }

// Saved is the state the adapter saved last, nil when none.
func (s *EngineState) Saved() json.Value {
	if s == nil {
		return nil
	}
	if s.a == nil {
		return slices.Clone(s.local)
	}
	s.a.mu.Lock()
	defer s.a.mu.Unlock()
	return slices.Clone(s.a.engine)
}

// Save writes state into the attempt's spool before it returns, so a crash after it keeps the state.
func (s *EngineState) Save(state json.Value) error {
	if s == nil {
		return errors.New("the attempt keeps no engine state")
	}
	if s.a == nil {
		s.local = slices.Clone(state)
		return nil
	}
	s.a.mu.Lock()
	defer s.a.mu.Unlock()
	if s.a.ctx.Err() != nil {
		return context.Cause(s.a.ctx) // the attempt is over, and its spool must not come back
	}
	prev := s.a.engine
	s.a.engine = slices.Clone(state)
	if err := s.a.writeSpool(s.a.reserved); err != nil {
		s.a.engine = prev
		return err
	}
	return nil
}

// EngineRun runs an engine's program with args as one person, outside any workspace, and answers its standard output,
// or with stderr its standard error, also when it fails.
type EngineRun func(ctx context.Context, stderr bool, args ...string) ([]byte, error)

// Connection is a person's sign-in to an engine, as the engine's own program said: metadata only.
type Connection struct {
	Connected bool
	Login     agent.Login // how, when connected
	Account   string      // the plan's name, when the engine shows one
	// Unusable is a sign-in the program won't run for, with Note, the line it said why.
	Unusable bool
	Note     string
}

// ProgramSaid is a program that failed with Line, the first line it wrote on its standard error. Its text leaves the
// line out, so a log never holds it.
type ProgramSaid struct{ Line string }

func (p *ProgramSaid) Error() string { return "the program said why on its standard error" }

// ProgramLine is the line a failed program said, "" when it said none.
func ProgramLine(err error) string {
	if p, ok := errors.AsType[*ProgramSaid](err); ok {
		return p.Line
	}
	return ""
}

// LauncherSaid is a program the sandbox's launcher refused to start, with Line, why it said it did. Its text leaves the
// line out, as ProgramSaid's does.
type LauncherSaid struct{ Line string }

func (l *LauncherSaid) Error() string { return "the sandbox refused to start the program" }

// CheckFailed is a sign-in check whose status command failed or answered something unknown: the person's sign-in stays
// as the server has it, and the page says the check failed, with the line the program said, if any.
type CheckFailed struct{ Err error }

func (c *CheckFailed) Error() string { return c.Err.Error() }
func (c *CheckFailed) Unwrap() error { return c.Err }

// ConnectionChecker is an engine that tells whether a person is signed in to it, by asking its program as them.
type ConnectionChecker interface {
	CheckConnection(ctx context.Context, run EngineRun) (Connection, error)
}

// ModelLister is an engine whose program lists the models a signed-in person may pick, without a turn.
type ModelLister interface {
	ListModels(ctx context.Context, start ProbeStart) ([]agent.ModelInfo, error)
}

// LimitsReader is an engine whose program says a signed-in person's plan limits without a turn. Limits without windows
// are a sign-in that has none to say, such as an API key's.
type LimitsReader interface {
	ReadLimits(ctx context.Context, start ProbeStart) (*Limits, error)
}

// ProbeStart starts an engine's program with args as one person, in an empty folder of its own, which the Process
// names, with no git credential.
type ProbeStart func(ctx context.Context, args ...string) (*Process, error)

// ProbeSandbox is a sandbox that starts an engine's program for a probe, such as a model listing, as StartReview does
// but in the same folder every time, as an agent such as OpenCode keeps a record of each folder it opened a session in.
type ProbeSandbox interface {
	StartProbe(ctx context.Context, person int64, stderr io.Writer, engine string, args ...string) (*Process, error)
}

// EngineSandbox is a sandbox that runs an engine's program as a person outside any workspace, for short checks.
type EngineSandbox interface {
	RunEngine(ctx context.Context, person int64, engine string, stderr bool, args ...string) ([]byte, error)
}

// WorkspaceNote is where a kept workspace stands: prepare keeps unsaved work where it is rather than reset it, so the
// agent brings the folder up to date itself. The push hook still accepts only a fast-forward of the task branch.
type WorkspaceNote struct {
	Head      string `json:"head"`
	Branch    string `json:"branch,omitempty"` // checked out, empty when detached
	BaseSHA   string `json:"base_sha"`         // where the lease starts: the task branch's head on the server, or the base
	Behind    bool   `json:"behind,omitempty"` // the folder doesn't contain BaseSHA
	OffBranch bool   `json:"off_branch,omitempty"`
	// Rewound is the tip of commits the server's branch dropped that the folder still holds; they mustn't be pushed
	// back. It stays on every turn until the folder no longer holds them or the server has them again.
	Rewound string `json:"rewound,omitempty"`
	// Kept are the added repos whose folder was made again, and where an earlier one's unsaved work was kept.
	Kept []KeptWork `json:"kept,omitempty"`
	// Unsaved is a same-files chat's folder holding work an earlier turn left that isn't in the project yet.
	Unsaved bool `json:"unsaved,omitempty"`
}

// KeptWork is the ref in an added repo, seen from its folder, holding unsaved work of its folder's earlier copy.
type KeptWork struct {
	Repo   int64  `json:"repo"`
	Folder string `json:"folder"` // the repo's folder now
	Ref    string `json:"ref"`
}

// InventoryEntry is one thing the host keeps for a person in a repo, as a format-3 heartbeat reports it.
type InventoryEntry = agent.InventoryEntry

// Tombstone is a record of a retiring host that went: its inventory entry and why it may count as gone, kept until the
// server takes it.
type Tombstone struct {
	Entry       InventoryEntry     `json:"entry"`
	Basis       agent.RemovalBasis `json:"basis"`
	Disposition *agent.SaveReceipt `json:"disposition,omitempty"`
}

// RetirementSandbox is a sandbox that keeps a retiring host's account of what it held: a tombstone of every record
// that goes once a retirement journal is attached, and a survey of every sandbox it ever used.
type RetirementSandbox interface {
	// JournalRetirement keeps tombstones and the OS accounts the host used in dir from now on; the caller makes dir and
	// links it durably.
	JournalRetirement(dir string) error
	Tombstones() ([]Tombstone, error)
	DropTombstone(id agent.InventoryIdentity) error
	// Survey compares every sandbox the host ever used with its records again, as at a start.
	Survey(ctx context.Context) error
}

// SaveInstruction is the server's word to save a workspace or mirror, at the generation its subject names, under an
// operation. The token it comes with stays with the runner.
type SaveInstruction struct {
	Subject agent.WorkspaceReport `json:"subject"`
	// Quarantine names the quarantined folder of the subject a cleared save is of.
	Quarantine string           `json:"quarantine,omitempty"`
	Reason     agent.SaveReason `json:"reason"`
	Operation  string           `json:"operation"`
}

// BoundSave is a bound save as its next step needs it: its record's entry, and where its tasks stand.
type BoundSave struct {
	InventoryEntry
	Reason      agent.SaveReason
	Tasks       []int64 // the frozen list, once TasksFrozen
	TasksFrozen bool
	TasksSent   bool // the server has the frozen list
	Removing    bool // the server's word to remove it is kept: no save step runs anymore
}

// RemovalInstruction is the server's word to remove one workspace, mirror or quarantined folder of the host's, at
// the generation and quarantine its subject names: for its deleted repo, or for its save, whose operation and the
// receipt the server holds it names.
type RemovalInstruction struct {
	Subject     InventoryEntry
	Reason      agent.RemovalReason
	Operation   string
	Disposition *agent.SaveReceipt
}

// SaveUpload is a published bundle opened for its upload, which closes it. Reading Bundle to its end fails with
// ErrArtifactChanged when what it read isn't the bundle that was published.
type SaveUpload struct {
	Manifest *agent.SaveManifest
	Size     int64
	Checksum string // SHA-256, lowercase hex
	Bundle   io.ReadCloser
}

// SaveSandbox is a sandbox that saves work for the server. Each method is one short step of a bound save, which waits
// for nothing and changes nothing when the record no longer has the generation and operation its entry names.
type SaveSandbox interface {
	// Saves are the bound saves, without quarantined ones, which wait for the host's admin.
	Saves() ([]BoundSave, error)
	// DrainSave checks once that a draining save's folder runs nothing, or that no folder of a mirror's is left, and
	// then freezes the save's tasks. It reports whether they are frozen.
	DrainSave(ctx context.Context, e InventoryEntry) (bool, error)
	// SentTasks records that the server acknowledged the frozen tasks, unless ctx ended first.
	SentTasks(ctx context.Context, e InventoryEntry) error
	// ExportSave exports a save whose tasks the server has into the host's spool, within the server's limits.
	ExportSave(ctx context.Context, e InventoryEntry, limits agent.SaveLimits) error
	// OpenSave opens a published bundle for its upload. One gone or changed blocks the save with artifact_missing,
	// and answers ErrSaveBlocked.
	OpenSave(ctx context.Context, e InventoryEntry) (*SaveUpload, error)
	// SaveReceived keeps the server's receipt for an uploaded or empty save on its record, unless ctx ended first. One
	// that isn't the save's is refused, wrapping ErrUnexpectedAnswer.
	SaveReceived(ctx context.Context, e InventoryEntry, receipt agent.SaveReceipt) error
	// AuthorizeRemoval keeps the server's word to remove what an instruction names on its record, unless ctx ended
	// first: a save's checked against the receipt it names, which also stands in for one the host lost. The same word
	// again changes nothing; one for a deleted repo replaces a save's.
	AuthorizeRemoval(ctx context.Context, inst RemovalInstruction) error
	// Removals are the entries whose records keep the server's word to remove them.
	Removals() ([]InventoryEntry, error)
	// FinishRemoval removes what an entry's kept word names, with its record and its save's bundle, once nothing runs
	// in it or depends on it; until then it answers ErrSaveNotReady.
	FinishRemoval(ctx context.Context, e InventoryEntry) error
	// BlockSave records why a save can't go on until the host's admin acts, unless ctx ended first.
	BlockSave(ctx context.Context, e InventoryEntry, code agent.BlockerCode, detail string) error
}

// SavedWork is where a removal saved a workspace's unsaved work.
type SavedWork struct {
	Workspace agent.WorkspaceReport
	Ref       string
}

var (
	// ErrWorkspaceAbandoned is a resumed attempt whose workspace is gone or damaged: it ends without turn.failed, its
	// lease runs out, and the turn's next attempt starts in a new folder.
	ErrWorkspaceAbandoned = errors.New("the workspace of the resumed attempt is gone or damaged")
	// ErrWorkspaceBlocked is a workspace the host can't safely recover, held until the host's admin checks it.
	ErrWorkspaceBlocked = errors.New("the agent host's admin needs to check this workspace")
	// ErrWorkspaceHeld is a workspace whose earlier programs haven't been confirmed gone yet.
	ErrWorkspaceHeld = errors.New("an earlier attempt's programs are still running in the workspace")
	// ErrWorkspaceSaving is a folder, or the mirror it is made from, whose work is being saved on the server: it takes
	// no new turn until that save is done and the folder removed; the person tries again later.
	ErrWorkspaceSaving = errors.New("your earlier work here is still being saved; try again later")
	// ErrSaveNotReady is a save step for a record that isn't at that step: it changed, or the step is done.
	ErrSaveNotReady = errors.New("the save isn't at that step")
	// ErrExportBusy is another export of the same mirror running: the step is tried again soon.
	ErrExportBusy = errors.New("another export of the mirror is running")
	// ErrSaveBlocked is a save that waits for the host's admin.
	ErrSaveBlocked = errors.New("the save waits for the agent host's admin")
	// ErrArtifactChanged is a published bundle whose bytes aren't the ones published.
	ErrArtifactChanged = errors.New("the published bundle changed")
	// ErrWorkspaceBusy is a project folder holding another task's changes, which the person commits, stashes or
	// discards first.
	ErrWorkspaceBusy = errors.New("your project folder has changes from another task: commit, stash or discard them first")
)

// BlockedError is ErrWorkspaceBlocked naming the blocker that holds the workspace, which the turn's failure says.
type BlockedError struct {
	Code   agent.BlockerCode
	Detail string // for the host's log only
}

func (e *BlockedError) Error() string {
	if e.Detail == "" {
		return ErrWorkspaceBlocked.Error()
	}
	return ErrWorkspaceBlocked.Error() + ": " + e.Detail
}

func (e *BlockedError) Is(target error) bool { return target == ErrWorkspaceBlocked }

// RefusedError is a turn the host won't prepare for a reason of the task's, its turn.failed reason, which sending again
// doesn't change.
type RefusedError struct {
	Reason string
	Detail string // for the host's log only
}

func (e *RefusedError) Error() string {
	return "the agent host refused the turn's workspace (" + e.Reason + "): " + e.Detail
}

// Sandbox runs turns as their person's OS user, each in a workspace of the task's own, so the runner never runs engine
// code itself. issue 81 has the Unix-user one, in package sandbox.
// ClearSandbox is a sandbox whose admin can clear blocked entries with `agent-runner clear`.
type ClearSandbox interface {
	// Clears carries out the admin's clear requests before a heartbeat, taking new ones only when the server said it
	// takes clears, and answers the entries to ask the server about now.
	Clears(ctx context.Context, entries []InventoryEntry, serverTakes bool) ([]InventoryEntry, error)
}

type Sandbox interface {
	// Prepare makes the turn's workspace ready for the lease in the sandbox of the lease's credential owner, keeping
	// what an earlier attempt left there. resume is true only when resuming a spooled attempt after a restart, which
	// changes nothing in its folder.
	Prepare(ctx context.Context, lease *agent.Lease, resume bool) (Workspace, *WorkspaceNote, error)
	// Workspaces are the sandbox's records of the folders it keeps, which the host reports so the server can say
	// which to remove.
	Workspaces() ([]agent.WorkspaceReport, error)
	// BindSave records a save instruction on the record it names, before anything else happens to that folder, so it
	// takes no new turn from then on and a restart resumes the save. The same instruction again changes nothing;
	// another operation for a bound generation is refused.
	BindSave(ctx context.Context, inst SaveInstruction) error
	// Inventory is everything the sandbox keeps, workspaces, mirrors and quarantined folders, with where each stands
	// and what blocks it.
	Inventory() ([]InventoryEntry, error)
	// Cleanup removes a workspace the server said to, at the generation it named, saving its unsaved work first when
	// the reason says so, and answers the ref the save went under. A workspace whose record or OS user no longer
	// matches stays.
	Cleanup(ctx context.Context, removal agent.WorkspaceRemoval) (saved string, err error)
	// Reconcile finishes what a restart cut short, before the host reports or acts on its workspaces, and answers
	// where the removals it finished saved their work.
	Reconcile(ctx context.Context) ([]SavedWork, error)
	// People are the Anorak users the sandbox has an OS user for, as the admin's config has them now. The host reports
	// them, and runs only their turns.
	People() ([]agent.HostUser, error)
}

// TurnSaver is a sandbox that saves a same-files chat's Work turn into its project (docs/anorak/agents.md, "Same files:
// the save"), from the folder the lease's turn ran in.
type TurnSaver interface {
	// BuildTurnSave waits for the folder's programs to be gone, fetches the project's main branch and makes the save's
	// one commit on it, writing its bundle to bundle. It answers nil when there is nothing to save, and an *UnsavedError
	// when the save can't be made.
	BuildTurnSave(ctx context.Context, lease *agent.Lease, title string, bundle io.Writer) (*TurnSaveBuilt, error)
	// SavedTurn brings the folder's checkout to the commit the server took, writing only the files the commit took from
	// the project; running it again changes nothing more.
	SavedTurn(ctx context.Context, lease *agent.Lease, built *TurnSaveBuilt) error
}

// TurnSaveBuilt is a save's commit: Parent is the main branch's head it was made on, Tree the folder's own files.
type TurnSaveBuilt struct {
	Commit  string             `json:"commit"`
	Parent  string             `json:"parent"`
	Tree    string             `json:"tree"`
	Files   agent.ProjectFiles `json:"files"`
	Skipped int                `json:"skipped,omitzero"`
}

// UnsavedError is why a completed same-files turn's work can't be saved, as x.project.unsaved says it.
type UnsavedError struct {
	Reason string
	Paths  []string
}

func (e *UnsavedError) Error() string { return "not saved: " + e.Reason }

// DriveFetcher is a sandbox that puts a Drive file the server holds into the Drive folder of the lease's workspace, beside
// it and outside every checkout, while that workspace is the lease's, answering where it is; fetch answers what the file
// is once what it wrote is the whole file.
type DriveFetcher interface {
	FetchDriveFile(ctx context.Context, lease *agent.Lease, fetch func(io.Writer) (*agent.DriveFileMeta, error)) (string, *agent.DriveFileMeta, error)
}

// ArtifactReader is a sandbox that reads a file for publish_artifact as the lease's person: a regular file, relative to
// the lease's workspace when relative, of at most maxSize bytes, opened once and given to send with that open file's
// size. send's body ends only once the bytes are the whole file. A refusal for the model is an *ArtifactFileError.
type ArtifactReader interface {
	ReadArtifact(ctx context.Context, lease *agent.Lease, path string, maxSize int64, send func(size int64, body io.Reader) error) error
}

// ArtifactFileError says, in words for the model, why a file can't be published.
type ArtifactFileError struct{ Msg string }

func (e *ArtifactFileError) Error() string { return e.Msg }

// SavedWorkImporter is a sandbox that imports saved work the server holds into the person's mirror of a repo.
type SavedWorkImporter interface {
	// ImportSavedWork imports the save fetch writes into the lease's credential owner's mirror of its repo, the one the
	// lease's workspace was made from, while that workspace is the lease's, and answers the refs the save's refs became.
	// fetch answers the save's metadata once what it wrote is the whole save; nothing reaches the mirror before then.
	ImportSavedWork(ctx context.Context, lease *agent.Lease, fetch func(io.Writer) (*agent.SavedWorkMetadata, error)) ([]agent.SavedRef, error)
}

// StartOptions are what a sandbox may need to start an engine's program beyond its arguments.
type StartOptions struct {
	Tools []string // the names of the tools bridge's tools, which the program's rules may have to name
}

// OptionsWorkspace is a workspace that starts an engine's program with StartOptions.
type OptionsWorkspace interface {
	StartWith(ctx context.Context, stderr io.Writer, opts StartOptions, engine string, args ...string) (*Process, error)
}

// Workspace is a task's worktree in its person's sandbox.
type Workspace interface {
	Dir() string
	// Start starts one of the sandbox's engines in the workspace, as the person's OS user, with its standard error
	// going to stderr until its Wait returns. The program ends, with every process it started, when it is stopped,
	// when ctx ends, or when the runner goes.
	Start(ctx context.Context, stderr io.Writer, engine string, args ...string) (*Process, error)
}

// Worktree is a task's workspace as its engine sees it. What the engine's programs write to standard error goes to the
// runner's log, redacted.
type Worktree struct {
	ws    Workspace
	r     *redactor
	log   *slog.Logger
	quiet bool // its engines' standard error is dropped, not logged

	mu      sync.Mutex
	refused string // the last LauncherSaid line of a program it started
}

// LauncherSaid is why the sandbox last refused to start one of the worktree's programs, "" when it didn't.
func (w *Worktree) LauncherSaid() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.refused
}

func (w *Worktree) Dir() string { return w.ws.Dir() }

// Start starts one of the sandbox's engines in the worktree, as Workspace.Start does.
func (w *Worktree) Start(ctx context.Context, engine string, args ...string) (*Process, error) {
	return w.StartWith(ctx, StartOptions{}, engine, args...)
}

// StartWith is Start with opts, for a sandbox that takes them.
func (w *Worktree) StartWith(ctx context.Context, opts StartOptions, engine string, args ...string) (*Process, error) {
	start := func(stderr io.Writer) (*Process, error) {
		if ow, ok := w.ws.(OptionsWorkspace); ok {
			return ow.StartWith(ctx, stderr, opts, engine, args...)
		}
		return w.ws.Start(ctx, stderr, engine, args...)
	}
	stderr := io.Discard
	closeLog := func() {}
	if !w.quiet {
		l := newStderrLog(w.r, w.log.With("engine", engine))
		stderr, closeLog = l, l.Close
	}
	p, err := start(stderr)
	if err != nil {
		closeLog()
		return nil, w.keepRefusal(err)
	}
	wait := p.wait
	p.wait = func() error {
		err := wait()
		closeLog()
		return w.keepRefusal(err)
	}
	return p, nil
}

func (w *Worktree) keepRefusal(err error) error {
	if said, ok := errors.AsType[*LauncherSaid](err); ok {
		w.mu.Lock()
		w.refused = said.Line
		w.mu.Unlock()
	}
	return err
}

// Process is a program a sandbox started. Stdin and Stdout connect to it.
type Process struct {
	Stdin  io.WriteCloser
	Stdout io.ReadCloser
	PID    int    // what the runner started for it, whose descendants the program's are; 0 when not known
	Dir    string // the folder it runs in, when the sandbox names it
	wait   func() error
	stop   func() error
}

// NewProcess wraps a started program, with how to wait for it and how to stop it.
func NewProcess(stdin io.WriteCloser, stdout io.ReadCloser, wait, stop func() error) *Process {
	return &Process{Stdin: stdin, Stdout: stdout, wait: wait, stop: stop}
}

// Wait waits for the program to exit.
func (p *Process) Wait() error { return p.wait() }

// Stop asks the program to end, with what it started; Wait reports when it has.
func (p *Process) Stop() error { return p.stop() }

// Session is a running turn. Its output channel closes when the engine stops.
type Session interface {
	Output() <-chan Output
	// Send sends the next instruction in the same session.
	Send(ctx context.Context, text string) error
	// Answer answers an approval request.
	Answer(ctx context.Context, requestID string, decision agent.ApprovalDecision) error
	// Interrupt stops the current step and keeps the session.
	Interrupt(ctx context.Context) error
	// Stop ends the session and every process it started.
	Stop() error
}

// Output is one thing an engine produced: a durable event, or a piece of live text.
type Output struct {
	Event   *Event
	Delta   *Delta
	Context *agent.ContextWindow // the session's context window as it stands, live only
	Limits  *Limits              // plan limit windows the engine reported, live only
}

// Limits are plan limit windows an engine reported, read now: each replaces the window of its name, and the others
// stay as they were read. Limited is the engine saying the plan refuses work now, nil when this report doesn't say.
type Limits struct {
	Limited *bool
	Windows []agent.LimitWindow
	// NoRefusals says the report can't tell a refusal, only how much is used: a window keeps the one it had until its
	// reset time passes, and the plan's ends only when the whole-engine windows that kept one no longer do.
	NoRefusals bool
}

// Event is a durable event. The runner gives it its ID and turn, and sanitizes it before it leaves.
type Event struct {
	Kind agent.Kind
	Data any
}

// Delta is a piece of a streamed text. Start opens a new text of its kind and call, and End closes it.
type Delta struct {
	Kind   agent.Kind
	CallID string
	Start  bool
	End    bool
	Text   string
}
