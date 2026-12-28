// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gitea.dev/modules/json"
)

// EnvelopeVersion is the envelope "v" the server writes.
const EnvelopeVersion = 1

type Kind string

const (
	KindTaskCreated       Kind = "task.created"
	KindMessageUser       Kind = "message.user"
	KindComment           Kind = "comment"
	KindTurnStarted       Kind = "turn.started"
	KindAttemptStarted    Kind = "attempt.started"
	KindMessageAgent      Kind = "message.agent"
	KindAgentThinking     Kind = "agent.thinking"
	KindToolCall          Kind = "tool.call"
	KindToolResult        Kind = "tool.result"
	KindApprovalRequested Kind = "approval.requested"
	KindApprovalAnswered  Kind = "approval.answered"
	KindApprovalVoided    Kind = "approval.voided"
	KindPlanRevised       Kind = "plan.revised"
	KindPlanApproved      Kind = "plan.approved"
	KindCheckpoint        Kind = "checkpoint"
	KindContextLoaded     Kind = "context.loaded"
	KindTurnCompleted     Kind = "turn.completed"
	KindTurnFailed        Kind = "turn.failed"
	KindLeaseLost         Kind = "lease.lost"
	KindTaskStopped       Kind = "task.stopped"
	KindTaskResumed       Kind = "task.resumed"
	KindTaskTakeover      Kind = "task.takeover"
	KindPROpened          Kind = "pr.opened"
	KindTaskClosed        Kind = "task.closed"
	KindTaskReopened      Kind = "task.reopened"
	KindTaskSettings      Kind = "task.settings"
	KindTaskRenamed       Kind = "task.renamed"
	KindCommandNoop       Kind = "command.noop"
	KindWorkspaceSaved    Kind = "workspace.saved"
	KindMemoryReviewed    Kind = "memory.reviewed"
	KindReviewRequested   Kind = "review.requested"
	KindReviewCompleted   Kind = "review.completed"
	KindReviewSkipped     Kind = "review.skipped"
	KindReviewFixes       Kind = "review.fixes"
	KindReviewDisputed    Kind = "review.disputed"
	KindReviewStalled     Kind = "review.stalled"
	KindNodeCompleted     Kind = "node.completed"
	KindUpstreamSent      Kind = "upstream.sent"
	KindCIPullMerged      Kind = "ci_pull.merged"
	KindPipelineDraft     Kind = "pipeline_draft.ready"
	KindFleetDraft        Kind = "fleet_draft.ready"
	KindIssueLinked       Kind = "issue.linked"
	KindIssueUnlinked     Kind = "issue.unlinked"
	KindIssueCreated      Kind = "issue.created"
	KindEpicCreated       Kind = "epic.created"
	KindEpicUnmade        Kind = "epic.unmade"
	KindAutopilotStopped  Kind = "autopilot.stopped"
	KindArtifactPublished Kind = "artifact.published"
	KindArtifactDeleted   Kind = "artifact.deleted"
	KindHistorySummarized Kind = "history.summarized"

	// The kinds of a task's added repos (docs/anorak/agents.md, "Added repos").
	KindRepoAdded          Kind = "repo.added"
	KindRepoRemoved        Kind = "repo.removed"
	KindRepoBranchCreating Kind = "repo.branch_creating"
	KindRepoBranchMade     Kind = "repo.branch_made"
	KindRepoUsed           Kind = "repo.used"
	KindRepoPROpened       Kind = "repo_pr.opened"
	KindRepoPRMerged       Kind = "repo_pr.merged"
	KindMergeOrdered       Kind = "merge.ordered"
	KindMergeAllStarted    Kind = "merge_all.started"
	KindMergeAllStopped    Kind = "merge_all.stopped"
	KindMergeAllFinished   Kind = "merge_all.finished"

	// The kinds of a pull request's reviews (docs/anorak/agents.md, "Pull request review journal kinds").
	KindPullReviewPosted   Kind = "pull.review_posted"
	KindPullReviewDropped  Kind = "pull.review_dropped"
	KindPullReplyRequested Kind = "pull.reply_requested"
	KindPullReplied        Kind = "pull.replied"
	KindPullReplyPosted    Kind = "pull.reply_posted"
	KindPullFixLanding     Kind = "pull.fix_landing"
	KindPullFixLanded      Kind = "pull.fix_landed"
	KindPullFixHeld        Kind = "pull.fix_held"

	KindDeltaMessage    Kind = "delta.message"
	KindDeltaThinking   Kind = "delta.thinking"
	KindDeltaToolOutput Kind = "delta.tool_output"
)

type kindInfo struct {
	live   bool // never saved, only published
	runner bool // a runner may send it
}

var kinds = map[Kind]kindInfo{
	KindTaskCreated:        {},
	KindMessageUser:        {},
	KindComment:            {},
	KindTurnStarted:        {},
	KindAttemptStarted:     {},
	KindMessageAgent:       {runner: true},
	KindAgentThinking:      {runner: true},
	KindToolCall:           {runner: true},
	KindToolResult:         {runner: true},
	KindApprovalRequested:  {runner: true},
	KindApprovalAnswered:   {},
	KindApprovalVoided:     {runner: true}, // only given_up, see runnerBatchState.validate
	KindPlanRevised:        {runner: true},
	KindPlanApproved:       {},
	KindCheckpoint:         {runner: true},
	KindContextLoaded:      {runner: true},
	KindTurnCompleted:      {runner: true},
	KindTurnFailed:         {runner: true},
	KindLeaseLost:          {},
	KindTaskStopped:        {},
	KindTaskResumed:        {},
	KindTaskTakeover:       {},
	KindPROpened:           {},
	KindTaskClosed:         {},
	KindTaskReopened:       {},
	KindTaskSettings:       {},
	KindTaskRenamed:        {},
	KindCommandNoop:        {},
	KindWorkspaceSaved:     {},
	KindMemoryReviewed:     {},
	KindReviewRequested:    {},
	KindReviewCompleted:    {runner: true},
	KindReviewSkipped:      {},
	KindReviewFixes:        {},
	KindReviewDisputed:     {runner: true},
	KindReviewStalled:      {},
	KindNodeCompleted:      {runner: true},
	KindUpstreamSent:       {},
	KindCIPullMerged:       {},
	KindPipelineDraft:      {},
	KindFleetDraft:         {},
	KindIssueLinked:        {},
	KindIssueUnlinked:      {},
	KindIssueCreated:       {},
	KindEpicCreated:        {},
	KindEpicUnmade:         {},
	KindAutopilotStopped:   {},
	KindArtifactPublished:  {},
	KindArtifactDeleted:    {},
	KindHistorySummarized:  {runner: true},
	KindRepoAdded:          {},
	KindRepoRemoved:        {},
	KindRepoBranchCreating: {},
	KindRepoBranchMade:     {},
	KindRepoUsed:           {},
	KindRepoPROpened:       {},
	KindRepoPRMerged:       {},
	KindMergeOrdered:       {},
	KindMergeAllStarted:    {},
	KindMergeAllStopped:    {},
	KindMergeAllFinished:   {},
	KindPullReviewPosted:   {},
	KindPullReviewDropped:  {},
	KindPullReplyRequested: {},
	KindPullReplied:        {runner: true},
	KindPullReplyPosted:    {},
	KindPullFixLanding:     {},
	KindPullFixLanded:      {},
	KindPullFixHeld:        {},
	KindPublishLanding:     {},
	KindPublishEnded:       {},
	KindDeltaMessage:       {live: true, runner: true},
	KindDeltaThinking:      {live: true, runner: true},
	KindDeltaToolOutput:    {live: true, runner: true},
}

// ExtensionPrefix starts the kinds plugins may add later. They are stored and shown generically and never change status.
const ExtensionPrefix = "x."

func (k Kind) IsCore() bool     { _, ok := kinds[k]; return ok }
func (k Kind) IsLive() bool     { return kinds[k].live }
func (k Kind) FromRunner() bool { return kinds[k].runner || k == KindProjectUnsaved }

// IsExtension reports whether k has the form x.<extension>.<name>.
func (k Kind) IsExtension() bool {
	rest, ok := strings.CutPrefix(string(k), ExtensionPrefix)
	ext, name, found := strings.Cut(rest, ".")
	return ok && found && ext != "" && name != ""
}

// ValidID reports whether id is a canonical lowercase UUIDv7.
func ValidID(id string) bool {
	if len(id) != 36 || id[14] != '7' || !strings.ContainsRune("89ab", rune(id[19])) {
		return false
	}
	for i, c := range id {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
		} else if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

type ActorType string

const (
	ActorUser   ActorType = "user"
	ActorAgent  ActorType = "agent"
	ActorRunner ActorType = "runner"
	ActorSystem ActorType = "system"
)

// Actor is always set by the server, never taken from a runner or a client.
type Actor struct {
	Type     ActorType `json:"type"`
	UserID   int64     `json:"user_id,omitzero"`
	RunnerID int64     `json:"runner_id,omitzero"`
}

func validDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil && strings.ToLower(s) == s
}

func (a Actor) valid() bool {
	switch a.Type {
	case ActorUser:
		return a.UserID != 0 && a.RunnerID == 0
	case ActorRunner:
		return a.RunnerID > 0 && a.UserID == 0
	case ActorAgent, ActorSystem:
		return a.UserID == 0 && a.RunnerID == 0
	}
	return false
}

// ClientRef carries server digests of a user command's scoped idempotency key and of its canonical request, so a
// retry is recognized from the journal alone. See the envelope's client field in docs/anorak/agents.md.
type ClientRef struct {
	Key     string `json:"key"`
	Request string `json:"request"`
}

// Envelope is one event. Durable events have a Seq; live-only events have Stream, Offset and After instead.
type Envelope struct {
	V        int        `json:"v"`
	ID       string     `json:"id,omitzero"`
	Task     int64      `json:"task"`
	Seq      int64      `json:"seq,omitzero"`
	Time     time.Time  `json:"time"`
	Kind     Kind       `json:"kind"`
	Turn     string     `json:"turn,omitzero"`
	Attempt  string     `json:"attempt,omitzero"`
	Gen      int64      `json:"gen,omitzero"`
	Actor    Actor      `json:"actor"`
	Client   *ClientRef `json:"client,omitzero"`
	Received string     `json:"received,omitzero"` // the server digest of an event a runner sent, as received, before server sanitizing
	Stream   string     `json:"stream,omitzero"`
	Offset   int64      `json:"offset,omitzero"`
	After    int64      `json:"after,omitzero"`
	Data     json.Value `json:"data,omitzero"`
}

var ErrDamaged = errors.New("damaged event")

// Validate checks the structural rules of a durable or live event. An unknown core kind in a known version is damage.
func (e *Envelope) Validate() error {
	if e.V != EnvelopeVersion {
		return fmt.Errorf("%w: unknown envelope version %d", ErrDamaged, e.V)
	}
	if !e.Kind.IsCore() && !e.Kind.IsExtension() {
		return fmt.Errorf("%w: unknown kind %q", ErrDamaged, e.Kind)
	}
	if e.Task <= 0 || e.Time.IsZero() || !e.Actor.valid() {
		return fmt.Errorf("%w: no task, time or valid actor", ErrDamaged)
	}
	if (e.Actor.Type == ActorAgent || e.Actor.Type == ActorRunner) && (!ValidID(e.Turn) || !ValidID(e.Attempt) || e.Gen <= 0) {
		return fmt.Errorf("%w: an event from a runner has a turn, attempt and gen", ErrDamaged)
	}
	if e.Kind.IsLive() {
		if e.Seq != 0 || e.ID != "" || e.Client != nil || !ValidID(e.Stream) || e.Offset < 0 || e.After < 0 {
			return fmt.Errorf("%w: a live event has a stream and no seq", ErrDamaged)
		}
		return nil
	}
	if e.Seq <= 0 || !ValidID(e.ID) {
		return fmt.Errorf("%w: a durable event has an id and a seq", ErrDamaged)
	}
	if fromRunner := e.Actor.Type == ActorAgent || e.Actor.Type == ActorRunner; fromRunner && !validDigest(e.Received) || !fromRunner && e.Received != "" {
		return fmt.Errorf("%w: exactly the events from a runner have a received digest", ErrDamaged)
	}
	if e.Stream != "" || e.Offset != 0 || e.After != 0 {
		return fmt.Errorf("%w: a durable event has no stream", ErrDamaged)
	}
	return nil
}

// TriggerOf gives the status change a durable event asks for, and false for events that change no status.
func TriggerOf(e *Envelope) (Trigger, bool, error) {
	switch e.Kind {
	case KindTaskCreated:
		var d TaskCreated
		if err := json.Unmarshal(e.Data, &d); err != nil {
			return "", false, fmt.Errorf("%w: %s: %w", ErrDamaged, e.Kind, err)
		}
		if d.Origin != nil && d.Origin.Pull != nil {
			return TriggerCreatedIdle, true, nil // a pull request's reviews start with their round
		}
		return TriggerCreated, true, nil
	case KindAttemptStarted:
		return TriggerAttemptStarted, true, nil
	case KindApprovalRequested:
		return TriggerApprovalRequested, true, nil
	case KindApprovalAnswered:
		return TriggerApprovalAnswered, true, nil
	case KindApprovalVoided:
		var d ApprovalVoided
		if err := json.Unmarshal(e.Data, &d); err != nil {
			return "", false, fmt.Errorf("%w: %s: %w", ErrDamaged, e.Kind, err)
		}
		if d.Reason == VoidGivenUp {
			return TriggerApprovalWithdrawn, true, nil
		}
		return "", false, nil // the server's, in the batch of the change that voids it
	case KindTurnCompleted:
		var d TurnCompleted
		if err := json.Unmarshal(e.Data, &d); err != nil {
			return "", false, fmt.Errorf("%w: %s: %w", ErrDamaged, e.Kind, err)
		}
		if d.PlanRevision != "" {
			return TriggerTurnPlanReady, true, nil
		}
		return TriggerTurnIdle, true, nil
	case KindTurnFailed:
		return TriggerTurnFailed, true, nil
	case KindLeaseLost:
		var d LeaseLost
		if err := json.Unmarshal(e.Data, &d); err != nil {
			return "", false, fmt.Errorf("%w: %s: %w", ErrDamaged, e.Kind, err)
		}
		if d.Losses >= MaxLeaseLosses {
			return TriggerLeaseLostFinal, true, nil
		}
		return TriggerLeaseLost, true, nil
	case KindMessageUser:
		return TriggerMessage, true, nil
	case KindPlanApproved:
		return TriggerPlanApproved, true, nil
	case KindPlanRevised:
		if e.Actor.Type == ActorUser {
			return TriggerPlanEdited, true, nil
		}
	case KindTaskResumed:
		return TriggerResumed, true, nil
	case KindTaskStopped:
		return TriggerStopped, true, nil
	case KindTaskTakeover:
		return TriggerTakeover, true, nil
	case KindTaskClosed:
		var d TaskClosed
		if err := json.Unmarshal(e.Data, &d); err != nil {
			return "", false, fmt.Errorf("%w: %s: %w", ErrDamaged, e.Kind, err)
		}
		if d.Reason == CloseArchived {
			return TriggerArchived, true, nil
		}
		return TriggerClosed, true, nil
	case KindTaskReopened:
		return TriggerReopened, true, nil
	case KindReviewRequested:
		var d ReviewRequested
		if err := json.Unmarshal(e.Data, &d); err != nil {
			return "", false, fmt.Errorf("%w: %s: %w", ErrDamaged, e.Kind, err)
		}
		if d.Pull != nil {
			return TriggerPullReviewRequested, true, nil
		}
		return TriggerReviewRequested, true, nil
	case KindReviewFixes:
		return TriggerReviewFixes, true, nil
	case KindPullReplyRequested:
		return TriggerPullReplyRequested, true, nil
	}
	return "", false, nil
}

// Data of the durable kinds, by kind. Content fields are sanitized before they are saved or published.

type TaskCreated struct {
	Title         string          `json:"title"`
	BaseBranch    string          `json:"base_branch"`
	Engine        string          `json:"engine"`
	Model         string          `json:"model"`
	DriverID      int64           `json:"driver_id"`
	Text          string          `json:"text"`
	WorkspaceMode WorkspaceMode   `json:"workspace_mode,omitzero"` // the repo's setting when the task was created
	AllowAll      bool            `json:"allow_all,omitzero"`      // the driver's setting: every tool runs without asking
	Effort        string          `json:"effort,omitzero"`         // the reasoning effort; empty for the engine's own
	Agent         *Copy           `json:"agent,omitzero"`          // what the task runs as; Engine, Model and Effort are its
	Mode          Phase           `json:"mode,omitzero"`           // the first turn's, build or empty for plan
	Branch        string          `json:"branch,omitzero"`         // set when the first turn builds
	BranchSHA     string          `json:"branch_sha,omitzero"`     // the base branch's head the branch is created at, set with Branch
	Reviewers     []Copy          `json:"reviewers,omitzero"`      // the agents that review each build turn, the driver's first Reviewers
	Reviews       bool            `json:"reviews,omitzero"`        // whether they do; on when there are reviewers
	Attachments   []AttachmentRef `json:"attachments,omitempty"`   // the files sent with the first instruction
	AutoTitle     bool            `json:"auto_title,omitzero"`     // the title came from the instruction, so the agent may rename the task once
	Origin        *NodeOrigin     `json:"origin,omitzero"`         // a node task's pipeline run and job, or a pull request's
	Issues        []IssueLink     `json:"issues,omitempty"`        // the issues the task starts linked to
	Permissions   Permissions     `json:"permissions,omitempty"`   // the driver's answers for what agents may do, every group
	Autopilot     bool            `json:"autopilot,omitzero"`      // an epic's auto pilot started it for its step
}

// AIModel is an engine with a model and a reasoning effort, empty for the engine's defaults, run on its sign-in or, when
// Server names one, on that model server of the agent host: the person's own or the host admin's, by ServerSource.
type AIModel struct {
	Engine       string `json:"engine"`
	Model        string `json:"model,omitzero"`
	Effort       string `json:"effort,omitzero"`
	Server       string `json:"server,omitzero"`
	ServerSource string `json:"server_source,omitzero"`
}

// Where a model server comes from.
const (
	ServerOwn   = "own"
	ServerAdmin = "admin"
)

// MaxServerName bounds a model server's name, in characters.
const MaxServerName = 64

// ValidServerName reports whether a model server's name has the form of one.
func ValidServerName(name string) bool {
	return name != "" && utf8.ValidString(name) && utf8.RuneCountInString(name) <= MaxServerName && !strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) })
}

// Valid reports whether the model has the form of one: an engine's name, a model and an effort, and a server with its
// source, whose models take no effort, or none.
func (m AIModel) Valid() bool {
	server := m.Server == "" && m.ServerSource == "" ||
		ValidServerName(m.Server) && (m.ServerSource == ServerOwn || m.ServerSource == ServerAdmin) && m.Model != "" && m.Effort == ""
	return engineNameRe.MatchString(m.Engine) && ValidModel(m.Model) && ValidEffort(m.Effort) && server
}

// SameServer reports whether both run on one model server: the same name, whatever its case, from the same source.
func (m AIModel) SameServer(o AIModel) bool {
	return m.Server != "" && strings.EqualFold(m.Server, o.Server) && m.ServerSource == o.ServerSource
}

// MaxReviewers is how many reviewers a task may have, and MaxAgentList how many agents each of a person's lists holds.
const (
	MaxReviewers = 8
	MaxAgentList = 16
)

// MaxAgentName and MaxAgentInstructions are an agent's limits, in characters.
const (
	MaxAgentName         = 64
	MaxAgentInstructions = 8000
)

// Copy is a person's agent as a task or turn took it.
// ID 0 is a one-off model pick, with no instructions. The model's fields are flattened, so a bare AIModel of an older
// journal reads as a copy with no name.
type Copy struct {
	ID   int64  `json:"id,omitzero"`
	Name string `json:"name,omitzero"`
	AIModel
	Instructions string `json:"instructions,omitzero"`
}

// Valid reports whether the copy has the form of an agent's.
func (c Copy) Valid() bool {
	return c.ID >= 0 && c.AIModel.Valid() && utf8.RuneCountInString(c.Name) <= MaxAgentName &&
		utf8.RuneCountInString(c.Instructions) <= MaxAgentInstructions && (c.ID != 0 || c.Instructions == "")
}

// Named is the copy without its instructions, as review events name a reviewer: its turn's turn.started holds them.
func (c Copy) Named() Copy {
	c.Instructions = ""
	return c
}

// TaskSettings is what the driver chose for the task's next turns: its engine, model and reasoning effort, empty for
// the engine's default. A turn that already started keeps what it started with.
type TaskSettings struct {
	Engine string `json:"engine"`
	Model  string `json:"model,omitzero"`
	Effort string `json:"effort,omitzero"`
	Agent  *Copy  `json:"agent,omitzero"` // what the next turns run as; Engine, Model and Effort are its
	// Reviewers and Reviews, when set, replace the agents that review each build turn and whether they do
	//; left out, the task keeps its own.
	Reviewers *[]Copy `json:"reviewers,omitzero"`
	Reviews   *bool   `json:"reviews,omitzero"`
	// MCPAllowed, when set, replaces the digest of the repo's MCP servers the driver allowed; empty takes it back.
	MCPAllowed *string `json:"mcp_allowed,omitzero"`
}

var (
	modelRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/\[\]-]{0,127}$`)
	effortRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,15}$`)
)

// ValidModel reports whether a model name is one a person may ask for: empty for the engine's default, or a name or
// alias that can't pass for a command line flag.
func ValidModel(m string) bool { return m == "" || modelRe.MatchString(m) }

// ValidEffort reports whether a reasoning effort has the form of one, empty for the engine's default; which ones an
// engine takes, its host says (EngineInfo.Efforts).
func ValidEffort(e string) bool { return e == "" || effortRe.MatchString(e) }

type MessageUser struct {
	Text        string          `json:"text"`
	Mode        Phase           `json:"mode"`
	Attachments []AttachmentRef `json:"attachments,omitempty"`
	Branch      string          `json:"branch,omitzero"`     // set by the task's first build turn, when no plan approval set it
	BranchSHA   string          `json:"branch_sha,omitzero"` // the base branch's head the branch is created at, set with Branch
	// RepoBranches are the branches of the added repos that have none yet, set with Branch
	RepoBranches map[int64]RepoBranch `json:"repo_branches,omitempty"`
	Queued       string               `json:"queued,omitzero"` // the waiting message it sends, which its projection clears
}

// QueuedMessage is the driver's message waiting for the agent's turn to end, kept off the journal until it is sent.
type QueuedMessage struct {
	Text        string          `json:"text"`
	Mode        Phase           `json:"mode"`
	Attachments []AttachmentRef `json:"attachments,omitempty"`
}

// AttachmentRef is a file a person sent with a message, kept as one of the repo's attachments.
type AttachmentRef struct {
	ID   string `json:"id"` // the attachment's UUID
	Name string `json:"name"`
	Size int64  `json:"size"`
}

type Comment struct {
	Text string `json:"text"`
}

type TurnStarted struct {
	Mode     Phase        `json:"mode"`
	Identity TurnIdentity `json:"identity"`
	Review   *ReviewRange `json:"review,omitzero"` // a review turn's change
	Fix      *ReviewFix   `json:"fix,omitzero"`    // a fix turn's place in the loop
	Node     *NodeTurn    `json:"node,omitzero"`   // a node turn's tools, outputs and commit
}

type AttemptStarted struct {
	RunnerID     int64     `json:"runner_id"`
	ConnectionID int64     `json:"connection_id"`
	Gen          int64     `json:"gen"`
	ExpiresAt    time.Time `json:"expires_at"` // the lease's first expiry, so a lease granted just before a crash still expires
	BaseSHA      string    `json:"base_sha"`
	// Repos are the task's added repos as the attempt starts them, so its lease reads the same after any change.
	Repos []AttemptRepo `json:"repos,omitempty"`
}

// AttemptRepo is an added repo as an attempt starts it: its folder, branch and base as they stood at the grant, and the
// commit it starts from.
type AttemptRepo struct {
	RepoID     int64  `json:"repo_id"`
	Folder     string `json:"folder"`
	BaseBranch string `json:"base_branch"`
	Branch     string `json:"branch,omitempty"`
	BaseSHA    string `json:"base_sha"`
	AddedSeq   int64  `json:"added_seq,omitzero"` // the repo.added it is of, so one added again isn't taken for it
}

type MessageAgent struct {
	Text string `json:"text"`
}

type Thinking struct {
	Text string `json:"text"`
}

type ToolCall struct {
	CallID string     `json:"call_id"`
	Tool   string     `json:"tool"`
	Title  string     `json:"title"`
	Input  json.Value `json:"input,omitzero"`
	// Parent is the call_id of the earlier sub-agent call of the turn this call was made under, empty for the main
	// agent's; SubAgent marks the call that starts a sub-agent
	Parent   string        `json:"parent,omitzero"`
	SubAgent *SubAgentCall `json:"sub_agent,omitzero"`
}

type ToolStatus string

const (
	ToolOK     ToolStatus = "ok"
	ToolError  ToolStatus = "error"
	ToolDenied ToolStatus = "denied"
)

type ToolResult struct {
	CallID       string     `json:"call_id"`
	Status       ToolStatus `json:"status"`
	Output       string     `json:"output"`
	OmittedBytes int64      `json:"omitted_bytes,omitzero"`
	// SubAgent is the engine's own report on the sub-agent whose call this result ends, claims like a turn's
	SubAgent *SubAgentResult `json:"sub_agent,omitzero"`
}

type ApprovalDecision string

const (
	AllowOnce ApprovalDecision = "allow_once"
	AllowTask ApprovalDecision = "allow_task" // and that tool (for Bash, that exact command) for the rest of the task
	AllowAll  ApprovalDecision = "allow_all"  // and every tool for the rest of the task
	Deny      ApprovalDecision = "deny"
)

var approvalOptions = []ApprovalDecision{AllowOnce, AllowTask, AllowAll, Deny}

// ApprovalOptions are the answers to a tool call's approval request this server takes, which a lease carries.
func ApprovalOptions() []ApprovalDecision { return slices.Clone(approvalOptions) }

// Offered are the answers a host offers under a lease whose server takes these: an older server sends none, and takes
// allow_once, allow_task and deny, as does one naming none this host knows.
func Offered(takes []ApprovalDecision) []ApprovalDecision {
	var offered []ApprovalDecision
	for _, d := range approvalOptions {
		if slices.Contains(takes, d) {
			offered = append(offered, d)
		}
	}
	if len(offered) == 0 {
		return []ApprovalDecision{AllowOnce, AllowTask, Deny}
	}
	return offered
}

func (d ApprovalDecision) Valid() bool { return slices.Contains(approvalOptions, d) }

// Allows reports whether the answer lets the call run.
func (d ApprovalDecision) Allows() bool { return d == AllowOnce || d == AllowTask || d == AllowAll }

type ApprovalRequested struct {
	RequestID string             `json:"request_id"`
	CallID    string             `json:"call_id"`
	Tool      string             `json:"tool"`
	Summary   string             `json:"summary"`
	Options   []ApprovalDecision `json:"options"`
	// Permission is an ask_permission card's content, and PermissionPin the pin of what it was read from, which the
	// approved call must match.
	Permission    *PermissionCard `json:"permission,omitzero"`
	PermissionPin string          `json:"permission_pin,omitzero"`
	// Pin is a runner tool's card's pin of the request its call sends (ToolCard), and Seal the server's seal of a card it
	// made: of a runner tool's words and pin, or of an ask_permission card's.
	Pin  string `json:"pin,omitzero"`
	Seal string `json:"seal,omitzero"`
	// Edit is an add_repo card's public name (ToolCard.Edit), sealed with it.
	Edit string `json:"edit,omitzero"`
	// Parent is the sub-agent call the asking call was made under, when the host knows it.
	Parent string `json:"parent,omitzero"`
}

type ApprovalAnswered struct {
	RequestID string           `json:"request_id"`
	Decision  ApprovalDecision `json:"decision"`
}

type ApprovalVoided struct {
	RequestID string `json:"request_id"`
	Reason    string `json:"reason"` // lease_lost, failed, stopped, takeover or closed, or a runner's VoidGivenUp
}

// VoidGivenUp is the reason of a runner's approval.voided: the engine gave the call up while its card waited.
const VoidGivenUp = "given_up"

type PlanRevised struct {
	RevisionID string `json:"revision_id"`
	Number     int    `json:"number"`
	Text       string `json:"text"`
	BasedOn    string `json:"based_on,omitzero"`
	Steps      []Step `json:"steps,omitempty"` // the job's steps when it is to be an epic, see ValidSteps
}

type PlanApproved struct {
	RevisionID string `json:"revision_id"`
	Number     int    `json:"number"`
	Branch     string `json:"branch,omitzero"`     // set once, when this approval starts the task's first build turn
	BranchSHA  string `json:"branch_sha,omitzero"` // the base branch's head the branch is created at, set with Branch
	// RepoBranches are the branches of the added repos that have none yet, set with Branch
	RepoBranches map[int64]RepoBranch `json:"repo_branches,omitempty"`
}

type Checkpoint struct {
	SHA     string `json:"sha"`
	Branch  string `json:"branch"`
	Adopted bool   `json:"adopted,omitzero"` // the attempt took over a head it did not push
	// Repos are the added repos' branches whose heads moved from their last checkpoint, by repo ID
	Repos map[int64]RepoCheckpoint `json:"repos,omitempty"`
}

// RepoCheckpoint is an added repo's branch head in a checkpoint.
type RepoCheckpoint struct {
	SHA      string `json:"sha"`
	Adopted  bool   `json:"adopted,omitzero"`   // the attempt took over a head it did not push
	AddedSeq int64  `json:"added_seq,omitzero"` // the add of the repo it was taken in, from the lease
}

// The kinds of a context item that name the repo's other tasks a turn read, or a linked issue it was given, rather than a
// file the engine loaded.
const (
	ContextTasksSnapshot    = "tasks_snapshot"    // the lease's snapshot, given to the session at its start
	ContextTasksList        = "tasks_list"        // a page of the repo's tasks the agent looked up
	ContextTaskConversation = "task_conversation" // a page of another task's conversation: Task, FromSeq and ToSeq
	ContextIssue            = "issue"             // a linked issue of the lease, given to the session at its start: Issue
	// ContextHistorySummary is the summary the turn's replay gave in place of earlier turns: FromSeq, ToSeq, FromTurn,
	// ToTurn and SummarySeq, the history.summarized's seq
	ContextHistorySummary = "history_summary"
	// ContextHistoryLeftOut is earlier turns the turn's replay left out without a summary: FromSeq, ToSeq, FromTurn and
	// ToTurn of the lines it dropped
	ContextHistoryLeftOut = "history_left_out"
	// ContextSession is how the attempt's session started (docs/anorak/agents.md, "The record of a turn's session"):
	// Reason continued, or new with Why
	ContextSession = "session"
	// ContextCompaction is the engine shortening its session by itself: Trigger, BeforeTokens and AfterTokens
	ContextCompaction = "compaction"
)

// The reasons of a session item, and the one of a task or issue item a continued session had from an earlier turn.
const (
	SessionContinued = "continued"
	SessionNew       = "new"
	ContextKept      = "kept"
)

// SessionReasons are why a turn's session started new, in the order a session item names them.
var SessionReasons = []string{
	"first", "takeover", "unfinished", "between", "too_much", "engine", "model_server", "other_task", "instructions",
	"rules", "references", "pause", "compacted", "state", "gone", "continue_failed", "folder", "none",
}

// KnownSessionReasons are the codes of why this server knows, each once, in the order given: a later host's are dropped.
func KnownSessionReasons(why []string) []string {
	var known []string
	for _, code := range why {
		if slices.Contains(SessionReasons, code) && !slices.Contains(known, code) {
			known = append(known, code)
		}
	}
	return known
}

// MaxCompactionTokens bounds a compaction item's figures.
const MaxCompactionTokens = 100_000_000

var compactionTriggerRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// MaxContextItems bounds one context.loaded.
const MaxContextItems = 64

// The scopes of a context item the engine took from the account rather than the repo, which only the turn's account
// reads by name: the journal holds them as counts.
const (
	ContextScopeManaged = "managed"
	ContextScopeUser    = "user"
	ContextScopeLocal   = "local" // the repo folder's own, not committed, such as CLAUDE.local.md
	ContextScopePlugin  = "plugin"
	ContextScopeRepo    = "repo"
	ContextScopeSystem  = "system" // the engine's own
)

// ContextScopes are the scopes a context item may have; an item without one is from before scopes.
var ContextScopes = map[string]bool{ContextScopeManaged: true, ContextScopeUser: true, ContextScopeLocal: true, ContextScopePlugin: true, ContextScopeRepo: true, ContextScopeSystem: true}

// AccountScope reports whether the scope is the account's, so an item's name is private.
func AccountScope(scope string) bool {
	return scope == ContextScopeManaged || scope == ContextScopeUser || scope == ContextScopeLocal || scope == ContextScopePlugin
}

// ValidContextName reports whether a skill's, MCP server's or plugin's name is one as an engine reports it, such as
// "claude.ai Slack" or "review@marketplace": no path, no control characters.
func ValidContextName(name string) bool {
	return name != "" && len(name) <= 256 && strings.TrimSpace(name) == name && utf8.ValidString(name) &&
		!strings.ContainsAny(name, "/\\") && !strings.ContainsFunc(name, unicode.IsControl)
}

// ContextReasons are why an engine loaded a file, as it says.
var ContextReasons = map[string]bool{"session_start": true, "nested": true, "glob": true, "include": true, "compact": true, "skill_call": true}

// ContextTransports are how an MCP server is reached.
var ContextTransports = map[string]bool{"stdio": true, "http": true, "sse": true, "sdk": true}

type ContextItem struct {
	Path string `json:"path"`
	Kind string `json:"kind"` // instructions, skill, mcp, plugin or config, or one of the task and issue kinds above, which have no path
	// Name is a skill's, MCP server's or plugin's, in place of a path where the engine names no file.
	Name    string `json:"name,omitzero"`
	SHA     string `json:"sha,omitzero"`
	Task    int64  `json:"task,omitzero"`
	FromSeq int64  `json:"from_seq,omitzero"`
	ToSeq   int64  `json:"to_seq,omitzero"`
	Issue   int64  `json:"issue,omitzero"`
	// FromTurn, ToTurn and SummarySeq are a history_summary's, FromTurn and ToTurn a history_left_out's too
	FromTurn   int    `json:"from_turn,omitzero"`
	ToTurn     int    `json:"to_turn,omitzero"`
	SummarySeq int64  `json:"summary_seq,omitzero"`
	Confirmed  bool   `json:"confirmed"` // the engine reported loading it, or asked for it
	Scope      string `json:"scope,omitzero"`
	Reason     string `json:"reason,omitzero"`
	Order      int    `json:"order,omitzero"`     // the engine's load order in the attempt, later winning over earlier in a scope
	Status     string `json:"status,omitzero"`    // an MCP server's, as the engine reports it
	Transport  string `json:"transport,omitzero"` // an MCP server's
	// Count is how many items of the kind and scope this one stands for, without path or name: the journal's form of
	// the account's, or those past an engine's cap; for tasks_snapshot, the tasks it named.
	Count   int `json:"count,omitzero"`
	LeftOut int `json:"left_out,omitzero"` // tasks_snapshot only: the repo's tasks it left out
	// Why is a new session's reasons, from SessionReasons
	Why []string `json:"why,omitzero"`
	// Trigger, BeforeTokens and AfterTokens are a compaction's, each as the engine says it, zero when it doesn't
	Trigger      string `json:"trigger,omitzero"`
	BeforeTokens int64  `json:"before_tokens,omitzero"`
	AfterTokens  int64  `json:"after_tokens,omitzero"`
}

type ContextLoaded struct {
	Items []ContextItem `json:"items"`
}

type TurnCompleted struct {
	PlanRevision string         `json:"plan_revision,omitzero"`
	Claims       *RunnerClaims  `json:"claims,omitzero"`
	Close        bool           `json:"close,omitzero"`    // the agent asked to close the task, which the server does after the turn
	Title        string         `json:"title,omitzero"`    // the agent's short title for a task named from its instruction, see ShortTitle
	Headline     string         `json:"headline,omitzero"` // the agent's one line on where the task stands, see ShortHeadline
	Publish      *PublishAnswer `json:"publish,omitzero"`  // a Before each push task's answer_push
	// HeldTitle is the agent's title the server kept on the task's title job instead of renaming the task, set by the
	// server only; an older server ignores it, and the task keeps its name
	HeldTitle string `json:"held_title,omitzero"`
	// Steps are the agent's last set_steps of the turn: in a planning turn the steps of its plan_revision, in a build
	// turn those the epic is made from as the turn ends
	Steps []Step `json:"steps,omitempty"`
}

// FailWorkspaceBlocked is a turn.failed reason: the host won't use the turn's folders until its admin checks them.
const FailWorkspaceBlocked = "workspace_blocked"

// Turn.failed reasons of a task with added repos that its host can't prepare: the home repo or the task's folder
// already holds an .anorak-repos the host didn't make, or the task runs in the person's project folder.
const (
	FailAddedFolderTaken  = "added_folder_taken"
	FailAddedReposProject = "added_repos_project"
)

// FailFreeModelsRefused is a turn.failed reason: the engine's free models refused the turn, for their shared limit or,
// as OpenCode's do, for a request without the engine's own tools, which a node turn never has.
const FailFreeModelsRefused = "free_models_refused"

type TurnFailed struct {
	Reason        string         `json:"reason"`
	Retryable     bool           `json:"retryable"`
	ContextWindow *ContextWindow `json:"context_window,omitzero"` // as it stood when the turn failed, a claim
	Blocker       BlockerCode    `json:"blocker,omitzero"`        // why a workspace_blocked one is, never its detail
	// Detail is why the agent host refused to start an engine_failed one's engine, as ProgramNote cleans it: the
	// journal keeps it apart, for the turn's person and site admins alone.
	Detail string `json:"detail,omitzero"`
}

type LeaseLost struct {
	Attempt string `json:"attempt"`
	Gen     int64  `json:"gen"`
	Losses  int    `json:"losses"` // in this turn, counting this one
}

// WorkspaceSaved says work a task used was saved on the server, read-only: a note for its readers and its agent's
// next turn, which changes no status, also on a stopped or done task.
type WorkspaceSaved struct {
	SavedID int64      `json:"saved_id"`
	Reason  SaveReason `json:"reason"`
}

type TaskStopped struct {
	Reason string `json:"reason"` // driver, admin, archived, transferred, recovered, driver_deleted, access_revoked, host_retired or pipeline
}

type TakeoverCheckpoint string

const (
	CheckpointSaved     TakeoverCheckpoint = "saved"
	CheckpointNotSaved  TakeoverCheckpoint = "not_saved"
	CheckpointNotNeeded TakeoverCheckpoint = "not_needed"
)

type TaskTakeover struct {
	FromUserID  int64              `json:"from_user_id"`
	ToUserID    int64              `json:"to_user_id"`
	Checkpoint  TakeoverCheckpoint `json:"checkpoint"`
	FencedGen   int64              `json:"fenced_gen,omitzero"`
	AllowAll    bool               `json:"allow_all,omitzero"`    // the new driver's setting, as task.created's
	Permissions Permissions        `json:"permissions,omitempty"` // the new driver's, as task.created's
}

type PROpened struct {
	Index int64 `json:"index"`
}

// MaxAddedRepos is how many repos a task may change besides its home repo.
const MaxAddedRepos = 9

// AddedRepoFolder is where an added repo's folder is inside the task's, by its full name when added.
func AddedRepoFolder(fullName string) string { return AddedReposDir + "/" + fullName }

// AddedReposDir is the folder inside a task's that holds its added repos' folders.
const AddedReposDir = ".anorak-repos"

// ValidAddedRepoFolder reports whether folder is AddedReposDir/<owner>/<name> with an owner and a name a repo can
// have, so a host can take it as a path inside the task's folder.
func ValidAddedRepoFolder(folder string) bool {
	rest, ok := strings.CutPrefix(folder, AddedReposDir+"/")
	owner, name, ok2 := strings.Cut(rest, "/")
	return ok && ok2 && validFolderName(owner) && validFolderName(name)
}

// validFolderName is one path element of a repo's full name (a name such as .github is one): no separator, not . or
// .., at most 255 bytes.
func validFolderName(s string) bool {
	return s != "" && s != "." && s != ".." && len(s) <= 255 && !strings.ContainsAny(s, "/\\\x00") && strings.TrimSpace(s) == s
}

// Who added a repo, repo.added's added_by.
const (
	AddedByPerson = "person"
	AddedByAgent  = "agent"
)

// RepoBranch is an added repo's task branch and the commit it is made at.
type RepoBranch struct {
	Branch    string `json:"branch"`
	BranchSHA string `json:"branch_sha"`
}

// RepoAdded is a repo the task changes besides its home repo, by ID, its name and folder as they were when added. The
// branch is left out while the task has no home branch: the event that sets that sets this too, as RepoBranches.
type RepoAdded struct {
	RepoID     int64  `json:"repo_id"`
	FullName   string `json:"full_name"`
	Folder     string `json:"folder"`
	BaseBranch string `json:"base_branch"`
	BaseSHA    string `json:"base_sha"`
	Branch     string `json:"branch,omitzero"`
	BranchSHA  string `json:"branch_sha,omitzero"`
	PublicName string `json:"public_name,omitzero"` // the generic name, for a repo more open than home
	AddedBy    string `json:"added_by"`
}

type RepoRemoved struct {
	RepoID int64 `json:"repo_id"`
}

// RepoBranchCreating is written right before the server's create push of an added repo's branch.
type RepoBranchCreating struct {
	RepoID  int64     `json:"repo_id"`
	Started time.Time `json:"started"`
}

type RepoBranchMade struct {
	RepoID int64  `json:"repo_id"`
	SHA    string `json:"sha"`
}

// RepoUsed is the first build attempt that prepared an added repo's folder.
type RepoUsed struct {
	RepoID  int64  `json:"repo_id"`
	BaseSHA string `json:"base_sha"`
	// Attempt is the live attempt that took the repo in its turn through add_repo, which then works in it as in a repo
	// its lease named.
	Attempt string `json:"attempt,omitzero"`
}

// RepoPROpened is a pull request from an added repo's task branch; pr.opened stays the home repo's.
type RepoPROpened struct {
	RepoID int64 `json:"repo_id"`
	Index  int64 `json:"index"`
}

// RepoPRMerged is the merge of an added repo's pull request, or of home's while a Merge all run merges it.
type RepoPRMerged struct {
	RepoID int64  `json:"repo_id"`
	Index  int64  `json:"index"`
	SHA    string `json:"sha"`          // the merge commit
	Run    string `json:"run,omitzero"` // the Merge all run that merged it
}

// MergeOrdered is the order Merge all merges in: every repo the task changes, home included.
type MergeOrdered struct {
	Repos []int64 `json:"repos"`
}

// MergePR is a pull request as a Merge all run pinned it.
type MergePR struct {
	PRID  int64  `json:"pr_id"`
	Index int64  `json:"index,omitzero"`
	Head  string `json:"head"`
	Base  string `json:"base,omitzero"`
}

type MergeAllStarted struct {
	Run   string            `json:"run"`
	Order []int64           `json:"order"`
	PRs   map[int64]MergePR `json:"prs"`
	By    int64             `json:"by"` // who the run acts as
}

type MergeAllStopped struct {
	Run    string `json:"run"`
	RepoID int64  `json:"repo_id"`
	Reason string `json:"reason"`
}

type MergeAllFinished struct {
	Run string `json:"run"`
}

// The states of a task's latest Merge all run.
const (
	MergeRunning  = "running"
	MergeStopped  = "stopped"
	MergeFinished = "finished"
)

// Why a Merge all run stopped.
const (
	MergeStopPRChanged    = "pr_changed"
	MergeStopChecks       = "checks"
	MergeStopNotMergeable = "not_mergeable"
	MergeStopNoPermission = "no_permission"
	MergeStopFailed       = "merge_failed"
)

// CommandNoop records a user command that changed nothing, so it is still in the journal under its client key.
type CommandNoop struct {
	Operation string `json:"operation"`
}

type TaskClosed struct {
	Reason string `json:"reason"` // closed, merged, agent or archived
}

// CloseArchived is the reason of a close that puts the task away without completing it, also once completed.
const CloseArchived = "archived"

// TaskRenamed is a new title for the task, by its driver or the server. It never renames the branch or a pull request.
type TaskRenamed struct {
	Title string `json:"title"`
}

// UpstreamSent is a task's work pushed to its branch on GitHub and its pull request there, opened or updated.
type UpstreamSent struct {
	Repo   string `json:"repo"` // owner/name of the upstream, where the pull request is
	Number int64  `json:"number"`
	URL    string `json:"url"`
	Branch string `json:"branch"` // the branch pushed to, on the upstream or a fork
	SHA    string `json:"sha"`
}

// CIPullMerged is the merge of the pull request a task opened in a pipeline repo its repo links to (propose_pipeline_change),
// after which the task page suggests CIPullMergedReply.
type CIPullMerged struct {
	Repo  string `json:"repo"` // owner/name of the pipeline repo
	Index int64  `json:"index"`
	URL   string `json:"url"`
	Fleet bool   `json:"fleet,omitzero"` // the task's draft of the instance's fleet went live
}

// PipelineDraftReady is a task's draft in a pipeline repository made ready to promote by propose_pipeline_change: the
// chat shows its card, whose state the task's git answers.
type PipelineDraftReady struct {
	Repo   string   `json:"repo"` // owner/name of the pipeline repo
	Branch string   `json:"branch"`
	Head   string   `json:"head"`
	Files  []string `json:"files"`
	Note   string   `json:"note,omitempty"` // the agent's title, Promote's suggested note
}

// FleetDraftReady is a task's draft of the instance's fleet put up for promotion by propose_runner_change: the chat
// shows its card, whose state the task's git answers.
type FleetDraftReady struct {
	Branch string             `json:"branch"`
	Head   string             `json:"head"`
	Files  []RunnerChangeFile `json:"files"`
	Counts []string           `json:"counts,omitempty"` // like "go 2 → 5"
	Note   string             `json:"note,omitempty"`
}

// MaxIssueLinks is how many issues a task may be linked to.
const MaxIssueLinks = 10

// IssueLink is a link of a task to an issue, by ID alone, since every reader of the task's code reads the journal and the
// issue may be private. It is issue.linked's data, which also changes Closes of a link the task has.
type IssueLink struct {
	IssueID int64 `json:"issue_id"`
	Closes  bool  `json:"closes"` // the pull request closes the issue on merge; always written
}

// IssueUnlinkTransferred is the reason of the system's issue.unlinked for a link of a task whose repo was transferred.
const IssueUnlinkTransferred = "transferred"

type IssueUnlinked struct {
	IssueID int64  `json:"issue_id"`
	Reason  string `json:"reason,omitzero"` // only the system's, IssueUnlinkTransferred
}

// The kinds of issue Anorak makes, a made issue's marker and issue.created's kind (docs/anorak/agents.md, "Auto issues
// and epics").
const (
	MadeIssueTask = "task" // the task's own issue
	MadeIssueTool = "tool" // the agent's create_issue
	MadeIssueEpic = "epic"
	MadeIssueStep = "step"
)

// ValidMadeIssueKind reports whether k is one of the kinds of issue Anorak makes.
func ValidMadeIssueKind(k string) bool {
	return k == MadeIssueTask || k == MadeIssueTool || k == MadeIssueEpic || k == MadeIssueStep
}

// IssueCreated says Anorak made an issue for the task, which links it as issue.linked would: written by the system,
// by the issue's ID alone, as for links.
type IssueCreated struct {
	IssueID int64  `json:"issue_id"`
	Kind    string `json:"kind"`
	Closes  bool   `json:"closes"` // always written
}

// Where an epic's steps came from, epic.created's from.
const (
	EpicFromPlan = "plan" // the approved plan revision's
	EpicFromTurn = "turn" // a build turn's turn.completed
)

// EpicColumns are an epic's project's columns, by ID.
type EpicColumns struct {
	Todo  int64 `json:"todo"`
	Doing int64 `json:"doing"`
	Done  int64 `json:"done"`
}

// EpicStepRef is one step of an epic by its number and issue ID.
type EpicStepRef struct {
	Number int   `json:"number"`
	Issue  int64 `json:"issue"`
}

// AutopilotStopped is an epic's auto pilot switching off while it followed this task, and why.
type AutopilotStopped struct {
	Reason string `json:"reason"`
	Epic   int64  `json:"epic"` // the epic issue's ID
	Step   int    `json:"step,omitzero"`
}

// EpicCreated records the epic a task made (docs/anorak/agents.md, "Epics"), by IDs alone, as links are: written by the
// system after the issue.created and issue.linked events of its pieces, in one batch. It records every step, also those
// left unlinked, which no issue.created names.
type EpicCreated struct {
	Epic       int64         `json:"epic"`
	Project    int64         `json:"project"` // 0 for none
	Columns    EpicColumns   `json:"columns,omitzero"`
	Steps      []EpicStepRef `json:"steps"`
	From       string        `json:"from"`
	RevisionID string        `json:"revision_id,omitzero"` // the approved plan revision, with From plan
	Incomplete bool          `json:"incomplete,omitzero"`  // some steps couldn't be made
}

// EpicUnmade records an epic made a single issue again by a person (docs/anorak/agents.md, "Make it single"): the step
// issues deleted and closed, and whether its project was deleted, by IDs alone.
type EpicUnmade struct {
	Epic           int64   `json:"epic"`
	Deleted        []int64 `json:"deleted"`
	Closed         []int64 `json:"closed"`
	ProjectDeleted bool    `json:"project_deleted"`
}

// CIPullMergedReply is the reply the task page and Home suggest once the task's pipeline draft went live, so the agent
// carries on with what followed it.
const CIPullMergedReply = "It's live: carry on"

// Data of the live-only kinds.

type Delta struct {
	CallID string `json:"call_id,omitzero"` // for delta.tool_output
	Text   string `json:"text"`
}

// MaxContextCount bounds an item's count, which only engines' lists reach.
const MaxContextCount = 10_000

var contextSHARe = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// contextStatusRe is an MCP server's status, which each engine words its own way.
var contextStatusRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9 _-]{0,31}$`)

// repoPath reports whether the path is one in the repo: what isn't is the account's, and needs its scope.
func repoPath(p string) bool {
	return !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "~") && !slices.Contains(strings.Split(p, "/"), "..")
}

// Valid reports whether the item is one the server takes.
func (item *ContextItem) Valid() bool {
	taskFields := item.Task != 0 || item.FromSeq != 0 || item.ToSeq != 0 || item.Issue != 0 || item.FromTurn != 0 || item.ToTurn != 0 || item.SummarySeq != 0
	fileFields := item.Name != "" || item.Scope != "" || item.Reason != "" || item.Order != 0 || item.Status != "" || item.Transport != ""
	kept := item.Name == "" && item.Scope == "" && (item.Reason == "" || item.Reason == ContextKept) && item.Order == 0 && item.Status == "" && item.Transport == ""
	compactionFields := item.Trigger != "" || item.BeforeTokens != 0 || item.AfterTokens != 0
	if (len(item.Why) > 0 || compactionFields) && item.Kind != ContextSession && item.Kind != ContextCompaction {
		return false
	}
	switch item.Kind {
	case "instructions", "skill", "mcp", "plugin", "config":
		var one int // of path, name and count
		for _, set := range []bool{item.Path != "", item.Name != "", item.Count != 0} {
			if set {
				one++
			}
		}
		account := AccountScope(item.Scope)
		mcpFields := item.Kind == "mcp" || (item.Status == "" && item.Transport == "")
		return one == 1 && len(item.Path) <= 4096 && (item.Path == "" || account || repoPath(item.Path)) &&
			(item.Name == "" || item.Scope != "" && ValidContextName(item.Name)) &&
			item.Count >= 0 && item.Count <= MaxContextCount && (item.Count == 0 || item.Scope != "") &&
			(item.SHA == "" || item.Path != "" && contextSHARe.MatchString(item.SHA)) &&
			(item.Scope == "" || ContextScopes[item.Scope]) && (item.Reason == "" || ContextReasons[item.Reason]) &&
			item.Order >= 0 && mcpFields && (item.Status == "" || contextStatusRe.MatchString(item.Status)) &&
			(item.Transport == "" || ContextTransports[item.Transport]) && !taskFields && item.LeftOut == 0
	case ContextTasksSnapshot:
		return item.Path == "" && item.SHA == "" && !taskFields && kept && item.Count >= 0 && item.LeftOut >= 0
	case ContextTasksList:
		return item.Path == "" && item.SHA == "" && !taskFields && !fileFields && item.Count == 0 && item.LeftOut == 0
	case ContextTaskConversation:
		return item.Path == "" && item.SHA == "" && item.Task > 0 && item.FromSeq > 0 && item.FromSeq <= item.ToSeq && item.Issue == 0 && item.FromTurn == 0 && item.ToTurn == 0 && item.SummarySeq == 0 && !fileFields && item.Count == 0 && item.LeftOut == 0
	case ContextHistorySummary:
		return item.Path == "" && item.SHA == "" && item.Task == 0 && item.Issue == 0 && item.FromSeq > 0 && item.FromSeq <= item.ToSeq && item.SummarySeq > item.ToSeq &&
			item.FromTurn >= 0 && item.FromTurn <= item.ToTurn && !fileFields && item.Count == 0 && item.LeftOut == 0
	case ContextHistoryLeftOut:
		return item.Path == "" && item.SHA == "" && item.Task == 0 && item.Issue == 0 && item.FromSeq > 0 && item.FromSeq <= item.ToSeq && item.SummarySeq == 0 &&
			item.FromTurn >= 0 && item.FromTurn <= item.ToTurn && !fileFields && item.Count == 0 && item.LeftOut == 0
	case ContextIssue:
		return item.Path == "" && item.SHA == "" && item.Issue > 0 && item.Task == 0 && item.FromSeq == 0 && item.ToSeq == 0 && item.FromTurn == 0 && item.ToTurn == 0 && item.SummarySeq == 0 && kept && item.Count == 0 && item.LeftOut == 0
	case ContextSession:
		why := item.Reason == SessionContinued && len(item.Why) == 0 || item.Reason == SessionNew && slices.Equal(KnownSessionReasons(item.Why), item.Why)
		return item.Path == "" && item.SHA == "" && !taskFields && why && item.Name == "" && item.Scope == "" && item.Order == 0 && item.Status == "" && item.Transport == "" &&
			!compactionFields && item.Count == 0 && item.LeftOut == 0
	case ContextCompaction:
		return item.Path == "" && item.SHA == "" && !taskFields && !fileFields && item.Count == 0 && item.LeftOut == 0 && len(item.Why) == 0 &&
			(item.Trigger == "" || compactionTriggerRe.MatchString(item.Trigger)) &&
			item.BeforeTokens >= 0 && item.BeforeTokens <= MaxCompactionTokens && item.AfterTokens >= 0 && item.AfterTokens <= MaxCompactionTokens
	}
	return false
}

// MergeOrderSet is the set_merge_order tool's call and the server's answer: every repo of the task by owner/name, its
// own included, in merge order.
type MergeOrderSet struct {
	Repos []string `json:"repos"`
}

// ToolAddRepo is the runner tool an agent asks to add a repo to its task with, on a card whatever the driver's settings.
const ToolAddRepo = "add_repo"

// AddRepoCall is the add_repo tool's call, as its card pins it: the repo by its name and ID when the card was made,
// the generic name of the more-open case, and what the card showed: the privacy warning, and the branch.
type AddRepoCall struct {
	Repo   string `json:"repo"`
	RepoID int64  `json:"repo_id"`
	Name   string `json:"name,omitzero"`
	Warn   bool   `json:"warn,omitzero"`
	Public bool   `json:"public,omitzero"`
	Base   string `json:"base,omitzero"` // the branch it starts from
	Branch string `json:"branch,omitzero"`
}
