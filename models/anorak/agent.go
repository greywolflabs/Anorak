// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/container"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// The agents tables, specified in docs/anorak/agents.md. A task's journal in git is the record of truth: the task,
// plan revision, turn and attempt tables are its projection and can be rebuilt from the refs, while leases, runners
// and connections are operational state. Every table has an indexed owner_id: the repo's owner for rows of a repo,
// the user for connections and retired personal hosts, the organization for its agent hosts.

type AgentTask struct {
	ID               int64               `xorm:"pk autoincr"`
	OwnerID          int64               `xorm:"INDEX NOT NULL"`
	RepoID           int64               `xorm:"UNIQUE(repo_index) NOT NULL"`
	Index            int64               `xorm:"UNIQUE(repo_index) NOT NULL"`
	Title            string              `xorm:"NOT NULL DEFAULT ''"`
	BaseBranch       string              `xorm:"NOT NULL DEFAULT ''"`
	Branch           string              `xorm:"NOT NULL DEFAULT ''"`             // empty until the first build turn
	BranchSHA        string              `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"` // the commit the branch was created at
	Phase            agent.Phase         `xorm:"VARCHAR(8) NOT NULL"`
	Status           agent.Status        `xorm:"VARCHAR(16) INDEX NOT NULL"`
	CreatorID        int64               `xorm:"INDEX NOT NULL"`
	DriverID         int64               `xorm:"INDEX NOT NULL"`
	Engine           string              `xorm:"VARCHAR(32) NOT NULL DEFAULT ''"`
	Model            string              `xorm:"NOT NULL DEFAULT ''"`
	Effort           string              `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"` // the reasoning effort, empty for the engine's own
	Agent            agent.Copy          `xorm:"JSON TEXT"`                       // what it runs as, the copy its latest turn took; Engine, Model and Effort are its
	LatestRevision   int                 `xorm:"NOT NULL DEFAULT 0"`              // the number of the newest plan revision
	ApprovedRevision int                 `xorm:"NOT NULL DEFAULT 0"`              // the number of the newest approved one
	HeadSeq          int64               `xorm:"NOT NULL DEFAULT 0"`
	HeadCommit       string              `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"` // the journal commit this projection is at
	PublishedSeq     int64               `xorm:"NOT NULL DEFAULT 0"`
	Generation       int64               `xorm:"NOT NULL DEFAULT 0"`              // the highest lease generation in the journal
	TurnID           string              `xorm:"VARCHAR(36) NOT NULL DEFAULT ''"` // the current or last turn
	PendingApproval  string              `xorm:"VARCHAR(36) NOT NULL DEFAULT ''"` // the request ID waiting for the driver
	PendingOptions   string              `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"` // its answers, comma-separated
	LastCheckpoint   string              `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	PRIndex          int64               `xorm:"NOT NULL DEFAULT 0"`
	PendingStop      string              `xorm:"VARCHAR(16) INDEX NOT NULL DEFAULT ''"` // a stop decided in a database transaction, until its task.stopped is durable
	Damaged          bool                `xorm:"NOT NULL DEFAULT false"`
	Archived         bool                `xorm:"INDEX NOT NULL DEFAULT false"`            // closed as archived rather than completed, until reopened
	WorkspaceMode    agent.WorkspaceMode `xorm:"VARCHAR(16) NOT NULL DEFAULT 'worktree'"` // as task.created recorded it
	Reviewers        []agent.Copy        `xorm:"JSON TEXT"`                               // the agents that review each build turn, each the copy it last took
	MCPAllowed       string              `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`         // the digest of the repo's MCP servers the driver allowed
	Reviews          bool                `xorm:"NOT NULL DEFAULT false"`                  // whether they do
	ReviewHead       string              `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`         // the head the latest review turn reads
	ReviewedHead     string              `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`         // the head the latest answered review read
	ReviewStalled    string              `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"`         // why the review loop stopped for the person, until the next turn
	AutoTitle        bool                `xorm:"NOT NULL DEFAULT false"`                  // the title came from the instruction, until the agent renames the task
	NodeRunID        int64               `xorm:"INDEX NOT NULL DEFAULT 0"`                // a pipeline's agent node: the Actions run it belongs to
	PullID           int64               `xorm:"INDEX NOT NULL DEFAULT 0"`                // a pull request's reviews: the pull request
	PullRound        *PullRound          `xorm:"JSON TEXT"`                               // their latest round
	FixCommentID     int64               `xorm:"INDEX NOT NULL DEFAULT 0"`                // Fix with an agent: the review comment whose suggested change it makes
	PublishAttempt   string              `xorm:"VARCHAR(32) INDEX NOT NULL DEFAULT ''"`   // Before each push: the attempt it checks and may add commits to
	Unlisted         bool                `xorm:"NOT NULL DEFAULT false"`                  // a node task kept out of task lists: its run links to it
	TitleLocked      bool                `xorm:"NOT NULL DEFAULT false"`                  // a person renamed the task, so nothing renames it automatically
	PullLinesSeq     int64               `xorm:"NOT NULL DEFAULT 0"`                      // the latest event that changes its pull requests' issue lines
	PullLinesDone    int64               `xorm:"NOT NULL DEFAULT 0"`                      // the PullLinesSeq they were last written for; the projection never writes it
	PullLinesFailed  bool                `xorm:"NOT NULL DEFAULT false"`                  // the last write of them failed, so they are out of date; neither
	Permissions      agent.Permissions   `xorm:"JSON TEXT"`                               // the driver's answers for what agents may do, as task.created or the latest takeover recorded them
	FileChanged      bool                `xorm:"NOT NULL DEFAULT false"`                  // the agent changed a file in a build turn, which is when the task's issue is due
	TurnEdits        []string            `xorm:"JSON TEXT"`                               // the current build turn's file-editing calls with no result yet, until FileChanged
	SubAgentsRunning int                 `xorm:"NOT NULL DEFAULT 0"`                      // its anorak_agent_sub_agent rows running, 0 with no running turn
	IssueDue         bool                `xorm:"INDEX NOT NULL DEFAULT false"`            // the task's own issue waits to be made; the projection never clears it
	IssueRetitle     bool                `xorm:"INDEX NOT NULL DEFAULT false"`            // its automatic title changed, so the task's issue may follow it
	NoIssue          string              `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"`         // why its driver couldn't post the task's issue
	Autopilot        bool                `xorm:"NOT NULL DEFAULT false"`                  // an epic's auto pilot started it, as task.created says
	App              *agent.TaskApp      `xorm:"JSON TEXT"`                               // its app as x.preview.* say, nil before one started or after a takeover
	Added            *agent.TaskAdded    `xorm:"JSON TEXT"`                               // what its latest Add to the project brought in, nil before one
	Saved            *agent.TaskSaved    `xorm:"JSON TEXT"`                               // a same-files chat's latest save, nil before one
	Unsaved          *agent.TaskUnsaved  `xorm:"JSON TEXT"`                               // why its folder may hold work no save has, until the next save
	NoticeSeq        int64               `xorm:"NOT NULL DEFAULT 0"`                      // the latest event its driver didn't cause, which marks the task unread until they see it
	// the driver's message waiting for the turn to end, for nobody else; the projection only clears it. Each save gives it a new ID
	QueuedID string               `xorm:"VARCHAR(36) NOT NULL DEFAULT ''"`
	Queued   *agent.QueuedMessage `xorm:"JSON LONGTEXT"`
	// what Home shows of the task, folded from its events as the task page reads them
	FoldVersion     int                `xorm:"NOT NULL DEFAULT 0"` // the inbox fold the row was built with; older rows are backfilled
	FoldSeq         int64              `xorm:"NOT NULL DEFAULT 0"` // the last event this fold saw; behind head_seq when an older process projected after it
	LastAgentText   string             `xorm:"TEXT"`               // the first line of the latest turn's agent message, outside reviews
	Headline        string             `xorm:"TEXT"`               // the latest turn's set_headline, outside reviews
	Replies         []string           `xorm:"JSON TEXT"`          // the latest suggest_replies call's replies
	RepliesSeq      int64              `xorm:"NOT NULL DEFAULT 0"` // that call's seq
	RepliesLive     bool               `xorm:"NOT NULL DEFAULT false"`
	AskedMode       agent.Phase        `xorm:"VARCHAR(8) NOT NULL DEFAULT ''"` // the mode a reply goes in, as the task page sends it
	Activity        string             `xorm:"TEXT"`                           // the running turn's latest tool, cut short
	ActivityUnix    timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	TurnReview      bool               `xorm:"NOT NULL DEFAULT false"` // the current or last turn is a review
	TurnSaves       bool               `xorm:"NOT NULL DEFAULT false"` // the current or last turn is a same-files Work turn, whose completion saves
	TurnStartedUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	StatusSince     timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	FailReason      string             `xorm:"TEXT"` // why the task failed, a turn.failed reason or lease_lost, while it is failed; why it was stopped, while it is stopped
	// the latest Merge all run, from merge_all.*
	MergeRun       string                  `xorm:"VARCHAR(36) NOT NULL DEFAULT ''"`
	MergeState     string                  `xorm:"VARCHAR(16) INDEX NOT NULL DEFAULT ''"` // running, stopped or finished
	MergeBy        int64                   `xorm:"NOT NULL DEFAULT 0"`
	MergeOrder     []int64                 `xorm:"JSON TEXT"`
	MergePins      map[int64]agent.MergePR `xorm:"JSON TEXT"`
	MergeStoppedAt int64                   `xorm:"NOT NULL DEFAULT 0"` // the repo it stopped at
	MergeReason    string                  `xorm:"VARCHAR(32) NOT NULL DEFAULT ''"`
	MergeHomeSHA   string                  `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"` // home's merge commit, once its merge in the run is recorded
	CreatedUnix    timeutil.TimeStamp      `xorm:"created"`
	UpdatedUnix    timeutil.TimeStamp      `xorm:"updated"`
}

func (*AgentTask) TableName() string { return "anorak_agent_task" }

// AgentTaskIndex allocates task indexes per repo. They are never reused.
type AgentTaskIndex db.ResourceIndex

func (*AgentTaskIndex) TableName() string { return "anorak_agent_task_index" }

type AgentPlanRevision struct {
	ID          int64              `xorm:"pk autoincr"`
	OwnerID     int64              `xorm:"INDEX NOT NULL"`
	RepoID      int64              `xorm:"INDEX NOT NULL"`
	TaskID      int64              `xorm:"UNIQUE(task_number) NOT NULL"`
	Number      int                `xorm:"UNIQUE(task_number) NOT NULL"`
	RevisionID  string             `xorm:"VARCHAR(36) UNIQUE NOT NULL"`
	BasedOn     string             `xorm:"VARCHAR(36) NOT NULL DEFAULT ''"`
	AuthorID    int64              `xorm:"NOT NULL DEFAULT 0"` // 0 when the agent wrote it
	Text        string             `xorm:"LONGTEXT"`
	Steps       []agent.Step       `xorm:"JSON TEXT"` // the job's steps when it is to be an epic
	Seq         int64              `xorm:"NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*AgentPlanRevision) TableName() string { return "anorak_agent_plan_revision" }

type AgentTurn struct {
	ID           int64                  `xorm:"pk autoincr"`
	OwnerID      int64                  `xorm:"INDEX NOT NULL"`
	RepoID       int64                  `xorm:"INDEX NOT NULL"`
	TaskID       int64                  `xorm:"INDEX NOT NULL"`
	TurnID       string                 `xorm:"VARCHAR(36) UNIQUE NOT NULL"`
	Mode         agent.Phase            `xorm:"VARCHAR(8) NOT NULL"`
	Identity     agent.TurnIdentity     `xorm:"JSON TEXT"`
	Seq          int64                  `xorm:"NOT NULL"`                        // of its turn.started
	ContentBytes int64                  `xorm:"NOT NULL DEFAULT 0"`              // counted against agent.MaxTurnBytes
	Checkpoint   string                 `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"` // its latest checkpoint's SHA
	Review       *agent.ReviewRange     `xorm:"JSON TEXT"`                       // a review turn's change
	Answer       *agent.ReviewCompleted `xorm:"JSON TEXT"`                       // a review turn's answer
	Fix          *agent.ReviewFix       `xorm:"JSON TEXT"`                       // a fix turn's place in the loop
	Disputes     int                    `xorm:"NOT NULL DEFAULT 0"`              // the findings a fix turn disputed
	Node         *agent.NodeTurn        `xorm:"JSON TEXT"`                       // a node turn's tools, outputs and commit
	Outputs      map[string]json.Value  `xorm:"JSON TEXT"`                       // a node turn's answer
	Publish      *agent.PublishAnswer   `xorm:"JSON TEXT"`                       // a Before each push task's answer_push
	StartedUnix  int64                  `xorm:"INDEX NOT NULL DEFAULT 0"`        // its turn.started's time, 0 for turns from before it was kept
	EndedUnix    int64                  `xorm:"INDEX NOT NULL DEFAULT 0"`        // when it finished, failed or was stopped, 0 while it runs
	Waits        []TurnWait             `xorm:"JSON TEXT"`                       // the approval cards and questions it waited on
	PullPost     string                 `xorm:"VARCHAR(8) NOT NULL DEFAULT ''"`  // a pull request answer's pull.review_posted or _dropped: posted or dropped
	ReplyText    string                 `xorm:"TEXT"`                            // a reply turn's pull.replied
	ReplyComment int64                  `xorm:"NOT NULL DEFAULT 0"`              // the comment its reply was posted as
	CreatedUnix  timeutil.TimeStamp     `xorm:"created"`
}

// TurnWait is a time a turn waited for someone to answer, left out of how long it ran. To is 0 while it waits.
type TurnWait struct {
	From int64 `json:"from"`
	To   int64 `json:"to"`
}

func (*AgentTurn) TableName() string { return "anorak_agent_turn" }

// AgentEvent indexes one journal event, so retries and replays are recognized without reading git.
type AgentEvent struct {
	ID            int64  `xorm:"pk autoincr"`
	OwnerID       int64  `xorm:"INDEX NOT NULL"`
	RepoID        int64  `xorm:"INDEX NOT NULL"`
	TaskID        int64  `xorm:"UNIQUE(task_seq) NOT NULL"`
	Seq           int64  `xorm:"UNIQUE(task_seq) NOT NULL"`
	TaskEvent     string `xorm:"VARCHAR(64) UNIQUE NOT NULL"` // task ID and event ID, unique together
	Kind          string `xorm:"VARCHAR(32) NOT NULL"`
	TurnID        string `xorm:"VARCHAR(36) INDEX NOT NULL DEFAULT ''"`
	Received      string `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	ClientKey     string `xorm:"VARCHAR(64) INDEX NOT NULL DEFAULT ''"`
	ClientRequest string `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	Commit        string `xorm:"VARCHAR(64) NOT NULL"` // the journal commit that holds it
}

func (*AgentEvent) TableName() string { return "anorak_agent_event" }

type ReceiptState string

const (
	ReceiptRunning ReceiptState = "running"
	ReceiptDone    ReceiptState = "done"
)

// AgentReceipt makes a user command idempotent, see "Command receipts" in docs/anorak/agents.md. It is operational
// state: only a done receipt, whose command is in the journal, is ever deleted.
type AgentReceipt struct {
	ID          int64              `xorm:"pk autoincr"`
	OwnerID     int64              `xorm:"INDEX NOT NULL"`
	RepoID      int64              `xorm:"INDEX NOT NULL"`
	ClientKey   string             `xorm:"VARCHAR(64) UNIQUE NOT NULL"`
	Request     string             `xorm:"VARCHAR(64) NOT NULL"`
	State       ReceiptState       `xorm:"VARCHAR(16) INDEX NOT NULL"`
	ClaimToken  string             `xorm:"VARCHAR(64) NOT NULL"`
	ClaimedAt   int64              `xorm:"NOT NULL"`           // unix milliseconds
	TaskIndex   int64              `xorm:"NOT NULL DEFAULT 0"` // the task, or the index a create reserved
	Response    string             `xorm:"TEXT"`
	DoneUnix    timeutil.TimeStamp `xorm:"INDEX NOT NULL DEFAULT 0"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*AgentReceipt) TableName() string { return "anorak_agent_receipt" }

type AgentAttempt struct {
	ID           int64               `xorm:"pk autoincr"`
	OwnerID      int64               `xorm:"INDEX NOT NULL"`
	RepoID       int64               `xorm:"INDEX NOT NULL"`
	TaskID       int64               `xorm:"INDEX NOT NULL"`
	TurnID       string              `xorm:"VARCHAR(36) INDEX NOT NULL"`
	AttemptID    string              `xorm:"VARCHAR(36) UNIQUE NOT NULL"`
	RunnerID     int64               `xorm:"INDEX NOT NULL"`
	ConnectionID int64               `xorm:"NOT NULL"`
	Gen          int64               `xorm:"NOT NULL"`
	BaseSHA      string              `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	Seq          int64               `xorm:"NOT NULL"`      // of its attempt.started
	Tasks        *agent.TaskSnapshot `xorm:"JSON TEXT"`     // the repo's other tasks as it was granted, which its engine gets
	Issues       []agent.LinkedIssue `xorm:"JSON LONGTEXT"` // the task's linked issues as it was granted, likewise
	PullLines    string              `xorm:"TEXT"`          // the pull request block as it was granted
	Epic         *agent.LeaseEpic    `xorm:"JSON TEXT"`     // a step task's epic as it was granted
	Repos        []agent.AttemptRepo `xorm:"JSON TEXT"`     // the task's added repos as it starts them, from attempt.started
	CreatedUnix  timeutil.TimeStamp  `xorm:"created"`
}

func (*AgentAttempt) TableName() string { return "anorak_agent_attempt" }

type LeaseState string

const (
	LeaseActive   LeaseState = "active"
	LeaseExpiring LeaseState = "expiring"
	LeaseEnded    LeaseState = "ended"
)

// AgentLease is the task's current lease. There is one row per task, so a task can never have two active leases.
type AgentLease struct {
	ID          int64              `xorm:"pk autoincr"`
	OwnerID     int64              `xorm:"INDEX NOT NULL"`
	RepoID      int64              `xorm:"INDEX NOT NULL"`
	TaskID      int64              `xorm:"UNIQUE NOT NULL"`
	AttemptID   string             `xorm:"VARCHAR(36) NOT NULL"`
	Gen         int64              `xorm:"NOT NULL"`
	RunnerID    int64              `xorm:"INDEX NOT NULL"`
	State       LeaseState         `xorm:"VARCHAR(16) INDEX NOT NULL"`
	ExpiresAt   int64              `xorm:"INDEX NOT NULL"` // unix milliseconds, by the server's clock
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (*AgentLease) TableName() string { return "anorak_agent_lease" }

// AgentRunner is a registered `anorak agent-runner`. OwnerID 0 is an instance runner.
// AgentRunner is an agent host: a registered `anorak agent-runner`. It belongs to its level, as Actions runners do:
// the instance (OwnerID and RepoID 0), an organization (OwnerID) or a repository (RepoID). Rows from before hosts
// were shared have LevelPersonal, with their user in OwnerID, and are refused.
type AgentRunner struct {
	ID             int64              `xorm:"pk autoincr"`
	OwnerID        int64              `xorm:"INDEX NOT NULL"`
	RepoID         int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	Level          HostLevel          `xorm:"VARCHAR(16) NOT NULL DEFAULT 'personal'"`
	UUID           string             `xorm:"VARCHAR(36) UNIQUE NOT NULL"`
	Name           string             `xorm:"NOT NULL DEFAULT ''"`
	Version        string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	TokenHash      string             `xorm:"UNIQUE"`
	TokenSalt      string             `xorm:"NOT NULL DEFAULT ''"`
	TokenLastEight string             `xorm:"VARCHAR(8) NOT NULL DEFAULT ''"`
	Protocol       int                `xorm:"NOT NULL DEFAULT 0"`
	Capabilities   agent.Capabilities `xorm:"JSON TEXT"`
	UsersUnix      timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"` // when the host last reported the people it maps
	// UsersFormat is the report format of that report: 3's carries the people's UIDs, so even an empty one says who
	// is mapped; 2's says nothing of UIDs.
	UsersFormat int `xorm:"NOT NULL DEFAULT 2"`
	// BlockedWorkspaces counts what the host last reported needing its admin: workspaces, mirrors and quarantined
	// folders (only those it couldn't safely recover, before #1092).
	BlockedWorkspaces int `xorm:"NOT NULL DEFAULT 0"`
	// Blockers are the first of those, as the host last listed them, and BlockersUnix when; nil from a host that
	// never listed them.
	Blockers       *agent.BlockerReport `xorm:"JSON LONGTEXT"`
	BlockersUnix   timeutil.TimeStamp   `xorm:"NOT NULL DEFAULT 0"`
	LastOnlineUnix timeutil.TimeStamp   `xorm:"INDEX"`
	// State is active, or retiring once it is removed: it takes no new work, finishes its people's, and then goes.
	State        HostState          `xorm:"VARCHAR(16) NOT NULL DEFAULT 'active'"`
	RetirementID string             `xorm:"VARCHAR(36) NOT NULL DEFAULT ''"` // the same for every start of one retirement
	RetiringUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	// Builtin is the instance's own host, which the install sets up on the server, running agents as the account that
	// installed it; it serves only the instance's owner.
	Builtin bool `xorm:"NOT NULL DEFAULT false"`
	// KeepSessions is the host page's kept sessions switch: on, off, or empty while nobody set it, which is on
	//.
	KeepSessions string `xorm:"VARCHAR(8) NOT NULL DEFAULT ''"`
	// TitleClaimUntil (unix ms) holds the host's one title job slot, taken before a job is claimed for it
	TitleClaimUntil int64              `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix     timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix     timeutil.TimeStamp `xorm:"updated"`
}

func (*AgentRunner) TableName() string { return "anorak_agent_runner" }

// Active is a host that takes work: not retiring.
func (r *AgentRunner) Active() bool { return r.State != HostRetiring }

// The host page's kept sessions switch, as AgentRunner.KeepSessions keeps it.
const (
	KeepSessionsOn  = "on"
	KeepSessionsOff = "off"
)

// KeepsSessions is whether the host page's switch keeps sessions: unless an admin turned it off.
func (r *AgentRunner) KeepsSessions() bool {
	return r.KeepSessions != KeepSessionsOff
}

type ConnectionStatus string

const (
	ConnectionConnected    ConnectionStatus = "connected"
	ConnectionDisconnected ConnectionStatus = "disconnected"
	ConnectionError        ConnectionStatus = "error"
	ConnectionUnusable     ConnectionStatus = "unusable" // signed in to an account the engine won't run for
)

// AgentConnection is one person's engine sign-in on one runner, or their way to one of its model servers. It holds
// metadata only: the engine keeps the credentials in the person's sandbox, and Anorak never stores them.
type AgentConnection struct {
	ID            int64              `xorm:"pk autoincr"`
	OwnerID       int64              `xorm:"UNIQUE(owner_runner_engine_server) NOT NULL"` // the user who signed in
	RunnerID      int64              `xorm:"UNIQUE(owner_runner_engine_server) INDEX NOT NULL"`
	Engine        string             `xorm:"VARCHAR(32) UNIQUE(owner_runner_engine_server) NOT NULL"`
	ModelServerID int64              `xorm:"UNIQUE(owner_runner_engine_server) NOT NULL DEFAULT 0"` // 0 for a sign-in
	Login         agent.Login        `xorm:"VARCHAR(16) NOT NULL"`
	Status        ConnectionStatus   `xorm:"VARCHAR(16) NOT NULL"`
	Account       string             `xorm:"NOT NULL DEFAULT ''"` // what the engine reports to show, like the plan name
	CheckedUnix   timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	// CheckFailed is a last check that got no answer Anorak reads, which kept the status; Note is the engine's own line,
	// for it or an unusable sign-in, shown only to the owner.
	CheckFailed bool               `xorm:"NOT NULL DEFAULT false"`
	Note        string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (*AgentConnection) TableName() string { return "anorak_agent_connection" }

// SetAgentConnection keeps a host's latest word on a person's sign-in to an engine on it, in their one sign-in row for
// the host and engine: connected with the login it reports, disconnected with the login it had, unusable, or a failed
// check, which keeps what the row had. It reports whether what the row shows changed, beyond when it was checked.
func SetAgentConnection(ctx context.Context, ownerID, runnerID int64, r agent.ConnectionReport) (changed bool, err error) {
	err = db.WithTx(ctx, func(ctx context.Context) error {
		status := ConnectionDisconnected
		switch {
		case r.Connected:
			status = ConnectionConnected
		case r.Result == agent.SignInUnusable:
			status = ConnectionUnusable
		}
		failed := r.Result == agent.CheckFailed
		c, has, err := db.Get[AgentConnection](ctx, builder.Eq{"owner_id": ownerID, "runner_id": runnerID, "engine": r.Engine, "model_server_id": 0})
		if err != nil {
			return err
		}
		now := timeutil.TimeStampNow()
		if !has {
			changed = true
			_, err = db.GetEngine(ctx).Insert(&AgentConnection{
				OwnerID: ownerID, RunnerID: runnerID, Engine: r.Engine, Login: r.Login, Status: status, Account: r.Account, CheckedUnix: now, CheckFailed: failed, Note: r.Note,
			})
			return err
		}
		was := *c
		c.CheckedUnix, c.CheckFailed, c.Note = now, failed, r.Note
		if !failed {
			c.Status, c.Account = status, r.Account
		}
		if r.Connected {
			c.Login = r.Login
		}
		changed = c.Status != was.Status || c.Account != was.Account || c.Login != was.Login || c.CheckFailed != was.CheckFailed || c.Note != was.Note
		_, err = db.GetEngine(ctx).ID(c.ID).Cols("login", "status", "account", "checked_unix", "check_failed", "note").Update(c)
		return err
	})
	return changed && err == nil, err
}

func init() {
	db.RegisterModel(new(AgentTask))
	db.RegisterModel(new(AgentTaskIndex))
	db.RegisterModel(new(AgentPlanRevision))
	db.RegisterModel(new(AgentTurn))
	db.RegisterModel(new(AgentAttempt))
	db.RegisterModel(new(AgentLease))
	db.RegisterModel(new(AgentRunner))
	db.RegisterModel(new(AgentRunnerToken))
	db.RegisterModel(new(AgentHostUser))
	db.RegisterModel(new(AgentRepoSetting))
	db.RegisterModel(new(AgentHostWorkspace))
	db.RegisterModel(new(AgentConnection))
	db.RegisterModel(new(AgentEvent))
	db.RegisterModel(new(AgentReceipt))
}

// agentRepoTables are the tables whose rows belong to one repo.
var agentRepoTables = []any{
	new(AgentTask), new(AgentPlanRevision), new(AgentTurn), new(AgentAttempt), new(AgentLease), new(AgentEvent), new(AgentReceipt), new(AgentAttachment), new(MemoryReview),
	new(AgentPrivateEvent), new(AgentTitleJob), new(AgentIssueLink), new(AgentTaskRepo), new(AgentSubAgent), new(AgentApp), new(Project), new(ProjectOp),
}

// agentPersonRepoTables are the tables whose rows belong to a person in one repo, so a transfer leaves them be, and
// the rows go only with the repo or the person.
var agentPersonRepoTables = []any{new(AgentRepoDefault), new(ProjectPick), new(AgentTaskPin), new(AgentTaskSeen), new(AgentRepoSetup), new(MCPAllowance), new(MCPJob), new(AgentFolderOpening)}

func GetAgentTask(ctx context.Context, repoID, index int64) (*AgentTask, bool, error) {
	return db.Get[AgentTask](ctx, builder.Eq{"repo_id": repoID, "`index`": index})
}

// GetAgentTaskByID finds a task by its ID, in any repo.
func GetAgentTaskByID(ctx context.Context, id int64) (*AgentTask, bool, error) {
	if id <= 0 {
		return nil, false, nil
	}
	return db.Get[AgentTask](ctx, builder.Eq{"id": id})
}

// LockAgentTask reads a task, its row locked until the transaction ends where the database has row locks: what the
// transaction decides of it holds against an event projected meanwhile.
func LockAgentTask(ctx context.Context, id int64) (*AgentTask, bool, error) {
	return lockRow[AgentTask](ctx, id)
}

// LockAgentRunner is LockAgentTask for an agent host's row.
func LockAgentRunner(ctx context.Context, id int64) (*AgentRunner, bool, error) {
	return lockRow[AgentRunner](ctx, id)
}

func lockRow[T any](ctx context.Context, id int64) (*T, bool, error) {
	sess := db.GetEngine(ctx).ID(id)
	if setting.Database.Type.IsMySQL() || setting.Database.Type.IsPostgreSQL() {
		sess = sess.ForUpdate()
	}
	row := new(T)
	has, err := sess.NoAutoCondition().Get(row)
	return row, has, err
}

// GetAgentTasksByIDs maps the repo's tasks by ID, leaving out IDs it has none with.
func GetAgentTasksByIDs(ctx context.Context, repoID int64, ids []int64) (map[int64]*AgentTask, error) {
	found := make(map[int64]*AgentTask, len(ids))
	if len(ids) == 0 {
		return found, nil
	}
	return found, db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID}).In("id", ids).Find(&found)
}

// AgentTaskTitles maps the titles of the repo's tasks indexes, leaving out those it has none with.
func AgentTaskTitles(ctx context.Context, repoID int64, indexes []int64) (map[int64]string, error) {
	var tasks []*AgentTask
	if err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID}).In("`index`", indexes).Cols("`index`", "title").Find(&tasks); err != nil {
		return nil, err
	}
	titles := make(map[int64]string, len(tasks))
	for _, t := range tasks {
		titles[t.Index] = t.Title
	}
	return titles, nil
}

// AgentTasksOnBranches are the repo's tasks whose branch is one of branches.
func AgentTasksOnBranches(ctx context.Context, repoID int64, branches []string) ([]*AgentTask, error) {
	var found []*AgentTask
	if len(branches) == 0 {
		return found, nil
	}
	return found, db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID}).In("branch", branches).Find(&found)
}

// GetAgentTasksInRepos is GetAgentTasksByIDs of tasks in any of repoIDs.
func GetAgentTasksInRepos(ctx context.Context, repoIDs, ids []int64) (map[int64]*AgentTask, error) {
	found := make(map[int64]*AgentTask, len(ids))
	if len(ids) == 0 || len(repoIDs) == 0 {
		return found, nil
	}
	return found, db.GetEngine(ctx).In("repo_id", repoIDs).In("id", ids).Find(&found)
}

// FailedWaitsFor is how long a failed task waits on its driver; then it goes quiet.
const FailedWaitsFor = 3 * 24 * time.Hour

// NeedsDriverCond selects the user's tasks that ask them something, Home's inbox's Needs you: a tool approval, a plan,
// suggested replies, a stalled review loop, a recent failure or a held message. A node task waits for nobody. An empty replies list
// is live but asks nothing.
func NeedsDriverCond(userID int64, now time.Time) builder.Cond {
	failedSince := timeutil.TimeStamp(now.Add(-FailedWaitsFor).Unix())
	return builder.Eq{"driver_id": userID, "node_run_id": 0, "pull_id": 0}.And(
		builder.In("status", agent.StatusNeedsYou, agent.StatusPlanReady).
			Or(builder.Eq{"status": agent.StatusIdle}.And(builder.Eq{"replies_live": true}.And(builder.Neq{"replies": "[]"}).Or(builder.Neq{"review_stalled": ""}))).
			Or(builder.Eq{"status": agent.StatusFailed}.And(builder.Gte{"status_since": failedSince})).
			Or(builder.Neq{"queued_id": ""}.And(builder.In("status", agent.StatusIdle, agent.StatusStopped, agent.StatusFailed))),
	)
}

// CountAgentTasksNeedingDriver counts the repo's tasks that ask the user something, as NeedsDriverCond selects them.
func CountAgentTasksNeedingDriver(ctx context.Context, repoID, userID int64) (int64, error) {
	return db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID}.And(NeedsDriverCond(userID, time.Now()))).Count(new(AgentTask))
}

// CountAgentTasksNeedingDriverByRepo counts, by repo, the tasks in the repos that ask the user something.
func CountAgentTasksNeedingDriverByRepo(ctx context.Context, userID int64, repoIDs []int64) (map[int64]int, error) {
	counts := make(map[int64]int, len(repoIDs))
	if len(repoIDs) == 0 {
		return counts, nil
	}
	var rows []struct {
		RepoID int64
		N      int
	}
	err := db.GetEngine(ctx).Table(new(AgentTask)).Select("repo_id, COUNT(*) AS n").Where(builder.In("repo_id", repoIDs).And(NeedsDriverCond(userID, time.Now()))).GroupBy("repo_id").Find(&rows)
	for _, r := range rows {
		counts[r.RepoID] = r.N
	}
	return counts, err
}

// AgentTaskMaxIndex is the highest task index the repo has given out, 0 for none.
func AgentTaskMaxIndex(ctx context.Context, repoID int64) (int64, error) {
	var idx int64
	_, err := db.GetEngine(ctx).SQL("SELECT max_index FROM anorak_agent_task_index WHERE group_id = ?", repoID).Get(&idx)
	return idx, err
}

// NextAgentTaskIndex allocates the next task index of the repo. Run inside a caller's transaction, the index is
// reserved only if that transaction commits; on its own, it commits at once.
func NextAgentTaskIndex(ctx context.Context, repoID int64) (int64, error) {
	return db.WithTx2(ctx, func(ctx context.Context) (int64, error) {
		return db.GetNextResourceIndex(ctx, "anorak_agent_task_index", repoID)
	})
}

// DeleteAgentRowsByRepo removes a deleted repo's agent rows, and cancels its saves, whose bundles a sweep deletes. Its
// journal goes with its git directory.
func DeleteAgentRowsByRepo(ctx context.Context, repoID int64) error {
	// its hosts first, as a removal updates a host's row before its tasks', so the two never wait on each other
	repoLevel := builder.Eq{"repo_id": repoID, "level": HostLevelRepo}
	if _, err := db.GetEngine(ctx).Where(repoLevel).Delete(new(AgentRunnerToken)); err != nil {
		return err
	}
	if err := RetireAgentHostsInTx(ctx, repoLevel); err != nil {
		return err
	}
	// then in the order deleting or forgetting a host takes them: evidence, the repo's setting, saves, then the rest
	if _, err := db.GetEngine(ctx).Table(new(AgentHostWorkspace)).Where("repo_id = ?", repoID).Update(map[string]any{"repo_deleted": true}); err != nil {
		return err
	}
	if _, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Delete(new(AgentRepoSetting)); err != nil {
		return err
	}
	if _, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Delete(new(AgentUpstream)); err != nil {
		return err
	}
	if _, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Delete(new(AgentUpstreamSend)); err != nil {
		return err
	}
	if _, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Delete(new(Publish)); err != nil {
		return err
	}
	if _, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Delete(new(PublishException)); err != nil {
		return err
	}
	if _, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Delete(new(AgentJournalStore)); err != nil {
		return err
	}
	if err := cancelAgentSavesByRepo(ctx, repoID); err != nil {
		return err
	}
	if err := deleteAgentIssueLinks(ctx, builder.Eq{"issue_repo_id": repoID}); err != nil { // other repos' tasks' links to its issues
		return err
	}
	if _, err := db.GetEngine(ctx).Where("issue_repo_id = ?", repoID).Delete(new(AgentMadeIssue)); err != nil {
		return err
	}
	if err := forgetAgentMadeIssueTasks(ctx, builder.Eq{"task_repo_id": repoID}); err != nil { // its tasks made issues in other repos
		return err
	}
	if err := deleteAgentEpics(ctx, builder.Eq{"repo_id": repoID}); err != nil { // its issues are gone with it
		return err
	}
	if _, err := db.GetEngine(ctx).Where(builder.In("task_id", builder.Select("id").From("anorak_agent_task").Where(builder.Eq{"repo_id": repoID}))).Delete(new(AgentAppGrant)); err != nil {
		return err
	}
	if err := deleteAgentApps(ctx, builder.Eq{"repo_id": repoID}); err != nil { // their host is told to stop a run the server doesn't have
		return err
	}
	for _, table := range slices.Concat(agentRepoTables, agentPersonRepoTables, []any{new(PullReview), new(PullConversation), new(PullRequestID), new(AgentMadeComment), new(PullSuggestion)}) {
		if _, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Delete(table); err != nil {
			return err
		}
	}
	return db.DeleteResourceIndex(ctx, "anorak_agent_task_index", repoID)
}

// DeleteAgentTaskRows removes a task's rows and the attachments only its messages hold, and answers the attachments'
// files to remove once that commits. Its receipts expire as any do, and saved work naming it goes only with its repo.
func DeleteAgentTaskRows(ctx context.Context, task *AgentTask) ([]string, error) {
	return db.WithTx2(ctx, func(ctx context.Context) ([]string, error) {
		if _, err := db.GetEngine(ctx).ID(task.ID).Delete(new(AgentTask)); err != nil { // the task's row before its children's, as projectCommit takes them
			return nil, err
		}
		var held []int64
		if err := db.GetEngine(ctx).Table(new(AgentAttachment)).Where("task_id = ?", task.ID).
			And(builder.NotIn("attachment_id", builder.Select("attachment_id").From("anorak_agent_attachment").Where(builder.Neq{"task_id": task.ID}))).
			Cols("attachment_id").Find(&held); err != nil {
			return nil, err
		}
		var attachments []*repo_model.Attachment
		if len(held) > 0 {
			if err := db.GetEngine(ctx).In("id", held).Find(&attachments); err != nil {
				return nil, err
			}
		}
		if _, err := repo_model.DeleteAttachments(ctx, attachments, false); err != nil {
			return nil, err
		}
		for _, table := range []any{new(AgentPlanRevision), new(AgentTurn), new(AgentAttempt), new(AgentLease), new(AgentEvent), new(AgentAttachment), new(MemoryReview), new(AgentPrivateEvent), new(AgentTitleJob), new(AgentIssueLink), new(AgentTaskRepo), new(AgentSubAgent), new(ProjectOp), new(PullRequestID)} {
			if _, err := db.GetEngine(ctx).Where("task_id = ?", task.ID).Delete(table); err != nil {
				return nil, err
			}
		}
		if err := DeleteAgentAppGrants(ctx, task.ID); err != nil {
			return nil, err
		}
		if err := deleteAgentApps(ctx, builder.Eq{"task_id": task.ID}); err != nil { // their host is told to stop a run the server doesn't have
			return nil, err
		}
		// the row stays, so its number never goes back
		if _, err := db.GetEngine(ctx).Table(new(AgentFolderOpening)).Where("task_id = ?", task.ID).Update(map[string]any{"task_id": 0}); err != nil {
			return nil, err
		}
		for _, table := range []any{new(AgentTaskPin), new(AgentTaskSeen)} {
			if _, err := db.GetEngine(ctx).Where("repo_id = ? AND task_index = ?", task.RepoID, task.Index).Delete(table); err != nil {
				return nil, err
			}
		}
		if err := forgetAgentMadeIssueTasks(ctx, builder.Eq{"task_id": task.ID}); err != nil { // the issues it made stay
			return nil, err
		}
		if err := forgetAgentMadeCommentTasks(ctx, builder.Eq{"task_id": task.ID}); err != nil { // the comments it posted stay
			return nil, err
		}
		if _, err := db.GetEngine(ctx).Table(new(AgentEpic)).Where("maker_task_id = ?", task.ID).Update(map[string]any{"maker_task_id": 0}); err != nil { // its epic stays
			return nil, err
		}
		if err := deleteTaskHistory(ctx, task.ID); err != nil {
			return nil, err
		}
		paths := make([]string, len(attachments))
		for i, a := range attachments {
			paths[i] = a.RelativePath()
		}
		return paths, nil
	})
}

// MoveAgentRowsToOwner gives a transferred repo's agent rows its new owner, and marks its active tasks to stop and its
// tasks' issue links to go, in the transfer's transaction.
func MoveAgentRowsToOwner(ctx context.Context, repoID, ownerID int64) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		for _, table := range append(agentRepoTables, new(AgentSave)) {
			if _, err := db.GetEngine(ctx).Table(table).Where("repo_id = ?", repoID).Update(map[string]any{"owner_id": ownerID}); err != nil {
				return err
			}
		}
		if err := MarkAgentIssueUnlinks(ctx, repoID); err != nil {
			return err
		}
		if err := moveAgentEpicsToOwner(ctx, repoID, ownerID); err != nil {
			return err
		}
		return MarkAgentPendingStops(ctx, repoID, "transferred")
	})
}

// UpdateAgentTaskCols writes the named columns of a task's row.
func UpdateAgentTaskCols(ctx context.Context, task *AgentTask, cols ...string) error {
	_, err := db.GetEngine(ctx).ID(task.ID).Cols(cols...).Update(task)
	return err
}

// SetQueuedMessage writes the task's waiting message, which leaves its place in the lists ordered by activity.
func SetQueuedMessage(ctx context.Context, task *AgentTask) error {
	_, err := db.GetEngine(ctx).ID(task.ID).NoAutoTime().Cols("queued_id", "queued").Update(task)
	return err
}

// ClearQueuedMessage forgets the task's waiting message, only the one named id unless that is empty.
func ClearQueuedMessage(ctx context.Context, taskID int64, id string) error {
	sess := db.GetEngine(ctx).Where("id = ?", taskID)
	if id != "" {
		sess = sess.And("queued_id = ?", id)
	}
	_, err := sess.NoAutoTime().Cols("queued_id", "queued").Update(new(AgentTask))
	return err
}

// ClearQueuedMessagesOf forgets every message the user has waiting, as their account goes.
func ClearQueuedMessagesOf(ctx context.Context, userID int64) error {
	_, err := db.GetEngine(ctx).Where("driver_id = ? AND queued_id <> ''", userID).NoAutoTime().Cols("queued_id", "queued").Update(new(AgentTask))
	return err
}

func GetAgentLease(ctx context.Context, taskID int64) (*AgentLease, bool, error) {
	return db.Get[AgentLease](ctx, builder.Eq{"task_id": taskID})
}

func GetAgentEventByKey(ctx context.Context, taskID int64, eventID string) (*AgentEvent, bool, error) {
	return db.Get[AgentEvent](ctx, builder.Eq{"task_event": strconv.FormatInt(taskID, 10) + "/" + eventID})
}

// AgentEventIDsHeld answers which of the event IDs the task has.
func AgentEventIDsHeld(ctx context.Context, taskID int64, eventIDs []string) (container.Set[string], error) {
	held := container.Set[string]{}
	if len(eventIDs) == 0 {
		return held, nil
	}
	prefix := strconv.FormatInt(taskID, 10) + "/"
	keys := make([]string, len(eventIDs))
	for i, id := range eventIDs {
		keys[i] = prefix + id
	}
	var found []string
	if err := db.GetEngine(ctx).Table(new(AgentEvent)).In("task_event", keys).Cols("task_event").Find(&found); err != nil {
		return nil, err
	}
	for _, k := range found {
		held.Add(strings.TrimPrefix(k, prefix))
	}
	return held, nil
}

// FindAgentEventByClientKey finds the event a user command wrote, in one task or, for index 0, in any task of the repo.
func FindAgentEventByClientKey(ctx context.Context, repoID, taskID int64, clientKey string) (*AgentEvent, bool, error) {
	cond := builder.Eq{"repo_id": repoID, "client_key": clientKey}
	if taskID != 0 {
		cond["task_id"] = taskID
	}
	return db.Get[AgentEvent](ctx, cond)
}

func GetAgentPlanRevision(ctx context.Context, taskID int64, number int) (*AgentPlanRevision, bool, error) {
	return db.Get[AgentPlanRevision](ctx, builder.Eq{"task_id": taskID, "number": number})
}

func GetAgentTurn(ctx context.Context, turnID string) (*AgentTurn, bool, error) {
	return db.Get[AgentTurn](ctx, builder.Eq{"turn_id": turnID})
}

func CountAgentEvents(ctx context.Context, taskID int64, turnID, kind string) (int64, error) {
	return db.GetEngine(ctx).Where("task_id = ? AND turn_id = ? AND kind = ?", taskID, turnID, kind).Count(new(AgentEvent))
}

// MarkAgentPendingStops records, in the caller's transaction, that the repo's active tasks must stop, for an archive
// or a transfer. Renewal, ingest and dispatch honor it at once, and the task.stopped that clears it follows.
func MarkAgentPendingStops(ctx context.Context, repoID int64, reason string) error {
	_, err := db.GetEngine(ctx).Table(new(AgentTask)).
		Where("repo_id = ? AND pending_stop = '' AND status IN (?, ?, ?)", repoID, agent.StatusQueued, agent.StatusRunning, agent.StatusNeedsYou).
		Update(map[string]any{"pending_stop": reason})
	return err
}

// AgentBuildTurnsSince counts a task's build turns that started after journal seq since, and gives the seqs of the
// turn.failed events that ended any of them.
func AgentBuildTurnsSince(ctx context.Context, taskID, since int64) (count int64, failed []int64, err error) {
	count, err = db.GetEngine(ctx).Where("task_id = ? AND mode = ? AND seq > ?", taskID, agent.PhaseBuild, since).Count(new(AgentTurn))
	if err != nil {
		return 0, nil, err
	}
	err = db.GetEngine(ctx).Table("anorak_agent_event").Cols("anorak_agent_event.seq").
		Join("INNER", "anorak_agent_turn", "anorak_agent_turn.turn_id = anorak_agent_event.turn_id").
		Where("anorak_agent_event.task_id = ? AND anorak_agent_event.kind = ? AND anorak_agent_turn.mode = ? AND anorak_agent_turn.seq > ?", taskID, agent.KindTurnFailed, agent.PhaseBuild, since).
		Find(&failed)
	return count, failed, err
}

// LatestAgentEventSeq is the seq of a task's latest event of kind, 0 when it has none.
func LatestAgentEventSeq(ctx context.Context, taskID int64, kind agent.Kind) (int64, error) {
	var seq int64
	_, err := db.GetEngine(ctx).Table("anorak_agent_event").Where("task_id = ? AND kind = ?", taskID, kind).Select("COALESCE(MAX(seq), 0)").Get(&seq)
	return seq, err
}

// CountAgentBuildAttempts counts a task's attempts of build turns. The first one marks the task branch as set up.
func CountAgentBuildAttempts(ctx context.Context, taskID int64) (int64, error) {
	return db.GetEngine(ctx).Table("anorak_agent_attempt").
		Join("INNER", "anorak_agent_turn", "anorak_agent_turn.turn_id = anorak_agent_attempt.turn_id").
		Where("anorak_agent_attempt.task_id = ? AND anorak_agent_turn.mode = ?", taskID, agent.PhaseBuild).
		Count()
}

// AgentRepoLockKey is the global lock every durable agent write of a repo holds, and that archive and transfer take
// to fence the repo's tasks with nothing written in between.
func AgentRepoLockKey(repoID int64) string {
	return "anorak_agents_repo_" + strconv.FormatInt(repoID, 10)
}

// AgentOwnerLockKey is the lock an owner's rename holds while its directory moves, and git starting in one of its repos'
// agents stores, which it opens by path, holds until it has the store open.
func AgentOwnerLockKey(ownerID int64) string {
	return "anorak_agents_owner_" + strconv.FormatInt(ownerID, 10)
}

// AgentJournalMigrationLockKey is the lock a migration of the repo's journals into its store holds throughout, and
// that a rename, transfer or deletion of the repo takes before its agent lock, so none moves or removes the store while
// the migration fills it. Order: the owner's lock, then this, then the agent lock.
func AgentJournalMigrationLockKey(repoID int64) string {
	return "anorak_agents_migration_" + strconv.FormatInt(repoID, 10)
}

// CatchUpAgentTasks brings the repo's task projections up to their journals, so a fence sees every turn already
// written. services/anorak sets it; models cannot reach git.
var CatchUpAgentTasks = func(context.Context, int64) error { return nil }

// LockAgentRepoForFence takes the repo's agent lock and catches its tasks up, for an archive or transfer that marks
// the active ones to stop. Take it before the fence's transaction begins and release it after that commits, so no
// agent write lands in between and no transaction waits on the lock.
func LockAgentRepoForFence(ctx context.Context, repoID int64) (func(), error) {
	release, err := globallock.Lock(ctx, AgentRepoLockKey(repoID))
	if err != nil {
		return nil, err
	}
	if err := CatchUpAgentTasks(ctx, repoID); err != nil {
		release()
		return nil, err
	}
	return release, nil
}
