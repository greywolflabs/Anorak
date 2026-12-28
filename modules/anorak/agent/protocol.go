// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"cmp"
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

// The runner protocol versions this build speaks. Version 2 has hosts shared by a repo's writers instead of personal
// runners, and the people a host maps; version 3 has a host's whole inventory and its users' UIDs, and the saves of
// their work on the server.
const (
	ProtocolMin = 2
	ProtocolMax = 3
)

// The report formats a host's request is in: 2 has its workspace records, 3 its whole inventory and its users' UIDs. A
// request names none for 2. The server reads each request by its own format, whatever protocol it answers, and a host
// sends 3 only once an answer confirmed protocol 3.
const (
	ReportFormat2 = 2
	ReportFormat3 = 3
)

// FormatOf is the format a request names, 2 when it names none; 0 when it names one the build doesn't know.
func FormatOf(format int) int {
	switch format {
	case 0, ReportFormat2:
		return ReportFormat2
	case ReportFormat3:
		return ReportFormat3
	}
	return 0
}

const (
	LeaseTTL   = 30 * time.Second
	LeaseRenew = 10 * time.Second
	// TakeoverWait is how long a takeover waits for the old attempt's checkpoint before fencing it.
	TakeoverWait = 30 * time.Second
	// Heartbeat is how often a runner reports in, which also brings it the admin's redaction rules.
	Heartbeat = 30 * time.Second
)

// RunnerAPIPrefix is where the runner API is served. A runner sends its UUID in RunnerUUIDHeader and its token as
// "Authorization: Bearer <token>".
const (
	RunnerAPIPrefix  = "/api/anorak/runner/v1"
	RunnerUUIDHeader = "X-Anorak-Runner-UUID"
)

// SandboxUnixUser is the only sandbox in v0: an OS user per person.
const SandboxUnixUser = "unix-user"

var ErrUnsupportedProtocol = errors.New("unsupported_protocol")

type ProtocolRange struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// Negotiate picks the highest protocol version both sides speak.
func Negotiate(runner ProtocolRange) (int, error) {
	v := min(runner.Max, ProtocolMax)
	if runner.Min > runner.Max || v < max(runner.Min, ProtocolMin) {
		return 0, ErrUnsupportedProtocol
	}
	return v, nil
}

type EngineInfo struct {
	Name    string  `json:"name"` // claude or codex
	Version string  `json:"version"`
	Logins  []Login `json:"logins"`
	// Efforts are the reasoning efforts the engine takes, as the host found it; an older host, or an engine without
	// them, lists none, and gets no effort. Once the host listed models, they are their efforts.
	Efforts []string    `json:"efforts,omitzero"`
	Models  []ModelInfo `json:"models,omitzero"`  // as the engine's program last listed them for a signed-in person
	Problem string      `json:"problem,omitzero"` // why the host can't run it now, as its last check found
	// Checked is when the host last checked an agent from the ACP list's installed files before starting it for a turn.
	Checked int64 `json:"checked,omitzero"`
}

// What an EngineInfo's Problem says.
const (
	EngineMissing    = "missing"         // its program can't start
	EngineTooOld     = "too_old"         // its program is older than the oldest version Anorak checked
	EngineNeedsSetup = "needs_setup"     // the host lacks the setup Anorak runs its program with
	EngineBadCPU     = "unsupported_cpu" // the host's processor can't run its program
	// an agent from the ACP list's, on its host
	EngineInstalling    = "installing"
	EngineInstallFailed = "install_failed" // its download failed; the host tries again
	EngineNoDownload    = "no_download"    // the list has no download for this kind of machine
	EngineBlocked       = "blocked"        // its download, or its installed files, didn't match what was pinned
	// an engine of Anorak's own with an EnginePin, which the host installs when someone connects it
	EngineNotInstalled = "not_installed"
)

// EngineOff reports whether an engine with that problem doesn't run on its host unless someone connects it, or can't
// run there at all, so pickers leave that host's out; tasks for one installing still wait for it.
func EngineOff(problem string) bool {
	return problem == EngineNotInstalled || problem == EngineNoDownload || problem == EngineBadCPU
}

var engineProblems = []string{EngineMissing, EngineTooOld, EngineNeedsSetup, EngineBadCPU, EngineInstalling, EngineInstallFailed, EngineNoDownload, EngineBlocked, EngineNotInstalled}

// MaxHostEngines bounds the engines a host reports: Anorak's own and MaxACPAgents from the list.
const MaxHostEngines = 32

type ModelInfo struct {
	ID      string   `json:"id"`
	Name    string   `json:"name,omitzero"`
	Efforts []string `json:"efforts,omitzero"`
	Default bool     `json:"default,omitzero"` // the program's own default
}

const (
	MaxEngineModels      = 32
	MaxEngineModelsBytes = 16 * 1024
	MaxHostModelsBytes   = 32 * 1024 // keeps a host's capabilities within a MySQL TEXT column
	MaxModelEfforts      = 8
	MaxModelName         = 64
)

// Valid reports whether the model has an ID a person may ask for, a short printable name and efforts that are some.
func (m ModelInfo) Valid() bool {
	if m.ID == "" || !ValidModel(m.ID) || len(m.Name) > MaxModelName || !utf8.ValidString(m.Name) ||
		strings.ContainsFunc(m.Name, notPrintable) || len(m.Efforts) > MaxModelEfforts {
		return false
	}
	for i, e := range m.Efforts {
		if e == "" || !ValidEffort(e) || slices.Contains(m.Efforts[:i], e) {
			return false
		}
	}
	return true
}

func notPrintable(r rune) bool { return unicode.In(r, unicode.Cc, unicode.Cf) }

// SanitizeModel makes what an engine's program listed fit Valid, unless its ID can't.
func SanitizeModel(m ModelInfo) (ModelInfo, bool) {
	if m.ID == "" || !ValidModel(m.ID) {
		return ModelInfo{}, false
	}
	name := strings.Map(func(r rune) rune {
		if notPrintable(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(m.Name, ""))
	for len(name) > MaxModelName {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	var efforts []string
	for _, e := range m.Efforts {
		if e != "" && ValidEffort(e) && !slices.Contains(efforts, e) && len(efforts) < MaxModelEfforts {
			efforts = append(efforts, e)
		}
	}
	return ModelInfo{ID: m.ID, Name: name, Efforts: efforts, Default: m.Default}, true
}

// CleanModels is the valid models, each once, within MaxEngineModels and MaxEngineModelsBytes.
func CleanModels(models []ModelInfo) []ModelInfo {
	return CleanModelsWithin(models, MaxEngineModelsBytes)
}

func CleanModelsWithin(models []ModelInfo, maxBytes int) []ModelInfo {
	var clean []ModelInfo
	size := 2
	for _, m := range models {
		if len(clean) == MaxEngineModels {
			break
		}
		if !m.Valid() || slices.ContainsFunc(clean, func(c ModelInfo) bool { return c.ID == m.ID }) {
			continue
		}
		if size += modelSize(m); size > maxBytes {
			break
		}
		clean = append(clean, m)
	}
	return clean
}

// ModelsSize is the models' size as CleanModelsWithin counts it.
func ModelsSize(models []ModelInfo) int {
	if len(models) == 0 {
		return 0
	}
	size := 2
	for _, m := range models {
		size += modelSize(m)
	}
	return size
}

func modelSize(m ModelInfo) int {
	b, _ := json.Marshal(m)
	return len(b) + 1
}

// ModelEfforts are all the models' efforts, in the order they first come, at most 8.
func ModelEfforts(models []ModelInfo) []string {
	var efforts []string
	for _, m := range models {
		for _, e := range m.Efforts {
			if !slices.Contains(efforts, e) && len(efforts) < 8 {
				efforts = append(efforts, e)
			}
		}
	}
	return efforts
}

// ExtensionCapabilityPrefix starts an extension a runner lists in Capabilities.Extensions.
const ExtensionCapabilityPrefix = "ext:"

// ExtensionSaveIntake is a host that takes `save`, `remove saved` and the removal of mirrors and quarantined folders,
// which the server sends no other host: an older one would take a quarantined folder's removal for a live folder's.
const ExtensionSaveIntake = ExtensionCapabilityPrefix + "save-intake"

// ExtensionFirstTurnAttachments is a host that gives a task's first turn the files task.created sent: an older one
// would run it without them.
const ExtensionFirstTurnAttachments = ExtensionCapabilityPrefix + "first-turn-attachments"

// ExtensionAgentInstructions is a host that gives the engine the lease's Instructions: an older one would run the turn
// without them, so the server leases a turn with instructions to no other host.
const ExtensionAgentInstructions = ExtensionCapabilityPrefix + "agent-instructions"

// ExtensionAddedRepos is a host that works in a task's added repos (docs/anorak/agents.md, "Added repos"): an older one
// would leave them out, so the server leases a task with added repos to no other host.
const ExtensionAddedRepos = ExtensionCapabilityPrefix + "added-repos"

// ExtensionSameFiles is a host that runs a project's same-files chats and saves their Work turns
// (docs/anorak/agents.md, "Same files: the save"): an older one would run one as a task with no branch to push to, so
// the server leases such a chat to no other host.
const ExtensionSameFiles = ExtensionCapabilityPrefix + "same-files"

// ExtensionKeepSessions is a host that keeps sessions as the lease's KeepSessions says when its own file doesn't
//: an older one reads only its file.
const ExtensionKeepSessions = ExtensionCapabilityPrefix + "keep-sessions"

// Capabilities is what a runner reports when it registers, and again whenever it changes.
type Capabilities struct {
	Protocol    ProtocolRange `json:"protocol"`
	Engines     []EngineInfo  `json:"engines"`
	Sandbox     string        `json:"sandbox"` // unix-user in v0
	MaxParallel int           `json:"max_parallel"`
	Extensions  []string      `json:"extensions"`
	Platform    string        `json:"platform,omitzero"` // the ACP list's name for its kind of machine, from a host with ExtensionACPAgents
	// KeepSessions is the host's own file's keep_sessions, which wins over the host page's switch; absent when the file
	// has none.
	KeepSessions *bool `json:"keep_sessions,omitzero"`
	// PreviewBrowser is the host's preview browser as its last check found it, from a host with ExtensionPreviews.
	PreviewBrowser *PreviewBrowserReport `json:"preview_browser,omitzero"`
}

// Supports reports whether the runner can run a turn on engine with login.
func (c *Capabilities) Supports(engine string, login Login) bool {
	for _, e := range c.Engines {
		if e.Name == engine && slices.Contains(e.Logins, login) {
			return true
		}
	}
	return false
}

// Problem is why the runner can't run the engine now, as it reported; empty for one it can or doesn't have.
func (c *Capabilities) Problem(engine string) string {
	for _, e := range c.Engines {
		if e.Name == engine {
			return e.Problem
		}
	}
	return ""
}

func ValidExtension(name string) bool {
	rest, ok := strings.CutPrefix(name, ExtensionCapabilityPrefix)
	return ok && rest != "" && len(name) <= 64
}

var engineNameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// Validate checks what a runner reports before the server stores it. The protocol range is checked by Negotiate.
func (c *Capabilities) Validate() error {
	if c.Sandbox != SandboxUnixUser {
		return fmt.Errorf("sandbox must be %s", SandboxUnixUser)
	}
	if c.MaxParallel < 1 || c.MaxParallel > 64 {
		return errors.New("max_parallel must be between 1 and 64")
	}
	if len(c.Engines) > MaxHostEngines || len(c.Extensions) > 32 {
		return fmt.Errorf("at most %d engines and 32 extensions", MaxHostEngines)
	}
	seen := map[string]bool{}
	modelsSize := 0
	for _, e := range c.Engines {
		if !engineNameRe.MatchString(e.Name) || seen[e.Name] {
			return fmt.Errorf("engine %q needs a unique name of lowercase letters, digits, - and _", e.Name)
		}
		seen[e.Name] = true
		if len(e.Version) > 64 || !utf8.ValidString(e.Version) || len(e.Logins) == 0 {
			return fmt.Errorf("engine %s needs a version of at most 64 bytes and a login", e.Name)
		}
		for _, l := range e.Logins {
			if l != LoginSubscription && l != LoginAPIKey {
				return fmt.Errorf("engine %s has an unknown login %q", e.Name, l)
			}
		}
		if e.Problem != "" && !slices.Contains(engineProblems, e.Problem) || e.Checked < 0 {
			return fmt.Errorf("engine %s has an unknown problem %q", e.Name, e.Problem)
		}
		if len(e.Efforts) > 8 {
			return fmt.Errorf("engine %s lists more than 8 efforts", e.Name)
		}
		for i, effort := range e.Efforts {
			if effort == "" || !ValidEffort(effort) || slices.Contains(e.Efforts[:i], effort) {
				return fmt.Errorf("engine %s has an invalid or repeated effort %q", e.Name, effort)
			}
		}
		if clean := CleanModels(e.Models); len(clean) != len(e.Models) {
			return fmt.Errorf("engine %s lists more than %d models, more than %d bytes of them, or one that is invalid or repeated", e.Name, MaxEngineModels, MaxEngineModelsBytes)
		}
		if modelsSize += ModelsSize(e.Models); modelsSize > MaxHostModelsBytes {
			return fmt.Errorf("the engines list more than %d bytes of models", MaxHostModelsBytes)
		}
	}
	if c.PreviewBrowser != nil {
		if err := c.PreviewBrowser.Validate(); err != nil {
			return err
		}
	}
	if slices.Contains(c.Extensions, ExtensionPreviewBrowser) && (c.PreviewBrowser == nil || c.PreviewBrowser.State != PreviewBrowserReady || !slices.Contains(c.Extensions, ExtensionPreviews)) {
		return errors.New("a host lists the preview browser only beside previews, while it is ready")
	}
	if c.Platform != "" && !slices.Contains(acpPlatforms, c.Platform) {
		return fmt.Errorf("platform %q isn't a kind of machine Anorak runs agents on", c.Platform)
	}
	for _, x := range c.Extensions {
		if !ValidExtension(x) {
			return fmt.Errorf("extension %q must be ext:<name>, at most 64 bytes", x)
		}
	}
	return nil
}

// RunnerCommand is what a renewal response tells the runner to do next.
type RunnerCommand string

const (
	CommandAnswer     RunnerCommand = "answer"
	CommandInterrupt  RunnerCommand = "interrupt"
	CommandCheckpoint RunnerCommand = "checkpoint"
	CommandStop       RunnerCommand = "stop"
	// CommandRepoRemoved says an added repo left the task: the host stops sending it the push token.
	CommandRepoRemoved RunnerCommand = "repo_removed"
)

// EngineOp is an operation every engine adapter in the runner implements.
type EngineOp string

const (
	EngineStart     EngineOp = "start"
	EngineSend      EngineOp = "send"
	EngineAnswer    EngineOp = "answer"
	EngineInterrupt EngineOp = "interrupt"
	EngineStop      EngineOp = "stop"
	EngineResume    EngineOp = "resume"
)

// RegisterRequest registers a runner with a single-use registration token. Users are the people its sandbox maps, as
// on a heartbeat.
type RegisterRequest struct {
	Token        string       `json:"token"`
	Name         string       `json:"name"`
	Version      string       `json:"version"`
	Capabilities Capabilities `json:"capabilities"`
	Users        []HostUser   `json:"users"`
	ReportFormat int          `json:"report_format,omitzero"`
}

// HostUser is one person a host's sandbox maps, with the OS user their turns run as and, in format 3, that account's
// UID when the host reported it, -1 when it couldn't be resolved: such a person counts as not mapped to a usable
// account, never as unmapped.
type HostUser struct {
	ID     int64  `json:"id"`
	OSUser string `json:"os_user"`
	UID    int    `json:"uid,omitzero"`
}

var osUserRe = regexp.MustCompile(`^[a-z_][a-z0-9_.-]{0,31}$`) // dots for macOS's and directories' first.last names

// ValidOSUser reports whether name is an OS user name a sandbox may map.
func ValidOSUser(name string) bool { return osUserRe.MatchString(name) }

// ValidateHostUsers checks a host's report of the people it maps, in its format: at most MaxHostUsers, positive IDs,
// valid OS user names, no person or OS user twice, since an OS user is the boundary between people, and in format 3 a
// UID or -1.
func ValidateHostUsers(users []HostUser, format int) error {
	if len(users) > MaxHostUsers {
		return fmt.Errorf("a host maps at most %d people", MaxHostUsers)
	}
	ids, osUsers := map[int64]bool{}, map[string]bool{}
	for _, u := range users {
		if u.ID <= 0 || !ValidOSUser(u.OSUser) || u.UID < -1 || u.UID != 0 && format != ReportFormat3 {
			return errors.New("users are positive Anorak user IDs with OS user names, and in format 3 their UIDs")
		}
		if ids[u.ID] || osUsers[u.OSUser] {
			return fmt.Errorf("Anorak user %d or OS user %s is mapped twice", u.ID, u.OSUser)
		}
		ids[u.ID], osUsers[u.OSUser] = true, true
	}
	return nil
}

// RegisterResponse holds the runner's credentials, which the server shows only once.
type RegisterResponse struct {
	UUID  string `json:"uuid"`
	Token string `json:"token"`
	RunnerConfig
}

// HeartbeatRequest reports a runner in. Capabilities, when set, replace what the runner reported before. Users are all
// the Anorak users its sandbox maps to OS users, at most MaxHostUsers, and replace the previous report; the server
// dispatches only their turns, and only while the report is fresh. Workspaces are the host's records of the folders
// it keeps, at most MaxWorkspaces, so the server can say which to remove. A runner with more reports them in turns.
type HeartbeatRequest struct {
	Version      string            `json:"version"`
	Capabilities *Capabilities     `json:"capabilities,omitzero"`
	Users        []HostUser        `json:"users"`
	Workspaces   []WorkspaceReport `json:"workspaces,omitzero"` // format 2
	// Blocked counts all the host's workspaces left for its admin, also those this heartbeat doesn't list.
	Blocked      int `json:"blocked,omitzero"`
	ReportFormat int `json:"report_format,omitzero"`
	// Inventory is format 3's report of what the host keeps, at most MaxWorkspaces entries and MaxInventoryBytes of
	// them, in turns when it keeps more: an entry missing from one heartbeat says nothing.
	Inventory []InventoryEntry `json:"inventory,omitzero"`
	// Blockers is a format-3 host's list of what it keeps that needs its admin, sent whenever it read its inventory:
	// present and empty says there is none, absent says nothing.
	Blockers *BlockerReport `json:"blockers,omitzero"`
	// Clears are entries the host's admin cleared, each with its Clear, at most MaxClears, sent only to a server whose
	// answer said it takes them: the server saves each, under a new operation for a higher attempt.
	Clears []InventoryEntry `json:"clears,omitzero"`
	// UsersUnknown is a format-3 host that couldn't read its config: Users are then ignored, and the people it mapped
	// before stay as they were, their report no fresher.
	UsersUnknown bool `json:"users_unknown,omitzero"`
	// Terminals are a host with terminals' windows, at most MaxTerminalWindows of them, in turns when it has more.
	Terminals []TerminalWindowReport `json:"terminals,omitzero"`
	// Apps are a host with ExtensionPreviews's app runs, at most MaxAppReports of them, in turns when it has more.
	Apps []AppReport `json:"apps,omitzero"`
	// AppsAll says Apps holds every app the host has: a terminal window missing from it listens on no port.
	AppsAll bool `json:"apps_all,omitzero"`
	// Connections are the engine sign-ins of the people the host maps, as it last checked them by asking each engine
	// as each person, at most MaxConnectionReports of them. One missing says nothing.
	Connections []ConnectionReport `json:"connections,omitzero"`
	// Limits are the plan limit windows of the people's sign-ins, as their engines last said them, at most
	// MaxLimitReports and MaxLimitBytes of them, in turns when there are more, sent only to a server whose answer said
	// it takes them. One missing, or a window missing from one, says nothing.
	Limits []LimitReport `json:"limits,omitzero"`
	// TitleRoom is 1 when a host with ExtensionTaskTitles can take a title job now, as on PollRequest.
	TitleRoom int `json:"title_room,omitzero"`
	// MCPRoom is 1 when a host with ExtensionMCPPrograms can take an MCP job now, as on PollRequest.
	MCPRoom int `json:"mcp_room,omitzero"`
	// ModelCheckRoom is how many model server checks a host with ExtensionModelServers can take now, as on PollRequest.
	ModelCheckRoom int `json:"model_check_room,omitzero"`
	// ACPAgents is the ACPAgentsDigest of the pins a host with ExtensionACPAgents holds since it started, empty before
	// the server sent any: the server sends RunnerConfig.ACPAgents whenever its own differ.
	ACPAgents string `json:"acp_agents,omitzero"`
	// ACPCheckRoom is 1 when a host with ExtensionACPAgents can take an ACP check now: the answer may hold one.
	ACPCheckRoom int `json:"acp_check_room,omitzero"`
}

// PollRequest is a host's poll for a turn. An older host sends no body.
type PollRequest struct {
	// TitleRoom is 1 when a host with ExtensionTaskTitles can take a title job now: the server may answer one with the
	// lease, and holds the host's title slot until its result comes or its claim lapses.
	TitleRoom int `json:"title_room,omitzero"`
	// MCPRoom is 1 when a host with ExtensionMCPPrograms can take an MCP job now: the server may answer one with the
	// lease, or alone in a lease with no attempt when there's no turn.
	MCPRoom int `json:"mcp_room,omitzero"`
	// ModelCheckRoom is how many model server checks a host with ExtensionModelServers can take now, at most
	// MaxModelChecks: the server may answer as many with the lease, or alone in a lease with no attempt.
	ModelCheckRoom int `json:"model_check_room,omitzero"`
}

// MaxConnectionReports bounds a heartbeat's connection reports.
const MaxConnectionReports = 256

// ConnectionReport is whether a person is signed in to an engine on the host, as the engine's own program said when
// the host asked it as them: metadata only, never a credential or the account's name or address. Note is the
// program's own line, through ProgramNote, for a check that failed or a sign-in it won't run for.
type ConnectionReport struct {
	Person    int64            `json:"person"`
	Engine    string           `json:"engine"`
	Connected bool             `json:"connected"`
	Login     Login            `json:"login,omitzero"`   // how they are signed in, when they are
	Account   string           `json:"account,omitzero"` // the plan's name, as the engine shows it
	Result    ConnectionResult `json:"result,omitzero"`
	Note      string           `json:"note,omitzero"`
}

// ConnectionResult is what a sign-in check found beyond signed in or out, for a server that takes it
// (RunnerConfig.ConnectionNotes).
type ConnectionResult string

const (
	// CheckFailed is a status command that failed or answered something Anorak doesn't know: the sign-in stays as the
	// server has it.
	CheckFailed ConnectionResult = "check_failed"
	// SignInUnusable is a sign-in the program won't run for, such as an account it says isn't eligible.
	SignInUnusable ConnectionResult = "unusable"
)

// ValidateConnections checks connection reports.
func ValidateConnections(reports []ConnectionReport) error {
	if len(reports) > MaxConnectionReports {
		return fmt.Errorf("more than %d connection reports", MaxConnectionReports)
	}
	for _, r := range reports {
		switch {
		case r.Person <= 0 || !engineNameRe.MatchString(r.Engine):
			return errors.New("a connection report needs a person and an engine name")
		case r.Connected && r.Login != LoginSubscription && r.Login != LoginAPIKey:
			return errors.New("a connected report needs a known login")
		case !r.Connected && r.Login != "":
			return errors.New("a report that isn't connected has no login")
		case len(r.Account) > 64 || !accountRe.MatchString(r.Account):
			return errors.New("a connection report's account is at most 64 letters, digits, spaces and _.-")
		case r.Result != "" && (r.Connected || r.Result != CheckFailed && r.Result != SignInUnusable):
			return errors.New("a connection report's result is check_failed or unusable, and not connected")
		case r.Note != "" && r.Result == "" || !ValidNote(r.Note):
			return fmt.Errorf("a connection report's note is one line of at most %d bytes, with a result", MaxNoteBytes)
		}
	}
	return nil
}

var accountRe = regexp.MustCompile(`^[A-Za-z0-9 _.\-]*$`)

const (
	// MaxHeartbeatBytes is the largest heartbeat body a server takes.
	MaxHeartbeatBytes = 1024 * 1024
	// MaxInventoryBytes bounds a heartbeat's inventory, as encoded, below the heartbeat's own limit.
	MaxInventoryBytes = 768 * 1024
	// MaxBlockerEntries and MaxBlockerReportBytes bound a heartbeat's blockers, the latter as encoded.
	MaxBlockerEntries     = 50
	MaxBlockerReportBytes = 32 * 1024
	// MaxClears bounds a heartbeat's clears.
	MaxClears = 16
)

// ValidateClears checks a heartbeat's clears as inventory entries, each with its Clear.
func ValidateClears(entries []InventoryEntry) error {
	if len(entries) > MaxClears {
		return fmt.Errorf("at most %d clears", MaxClears)
	}
	if slices.ContainsFunc(entries, func(e InventoryEntry) bool { return e.Clear == nil || e.Clear.Attempt < 0 }) {
		return errors.New("a clear without its attempt")
	}
	return ValidateInventory(entries)
}

// BlockerReport is the first entries, in inventory order, of what a host keeps that needs its admin, and how many
// there are in all.
type BlockerReport struct {
	Entries []InventoryEntry `json:"entries"`
	Total   int              `json:"total"`
}

// Validate checks a report as the server keeps it: entries that need the admin, within the bounds.
func (b *BlockerReport) Validate() error {
	if len(b.Entries) > MaxBlockerEntries || b.Total < len(b.Entries) {
		return errors.New("a blocker report out of bounds")
	}
	if slices.ContainsFunc(b.Entries, func(e InventoryEntry) bool { return !e.NeedsAdmin() }) {
		return errors.New("a blocker report entry that needs no admin")
	}
	if raw, _ := json.Marshal(b); len(raw) > MaxBlockerReportBytes {
		return fmt.Errorf("a blocker report over %d bytes", MaxBlockerReportBytes)
	}
	return ValidateInventory(b.Entries)
}

// InventorySize is how many bytes entries take as the host measures a page: each encoded, plus a separator.
func InventorySize(entries []InventoryEntry) (size int) {
	for _, e := range entries {
		b, _ := json.Marshal(e)
		size += len(b) + 1
	}
	return size
}

// ValidateReport checks a heartbeat's report of the host's workspaces by its format: format 2's workspace records, or
// format 3's inventory, never both, and users_unknown only in format 3.
func ValidateReport(req *HeartbeatRequest) error {
	if err := ValidateConnections(req.Connections); err != nil {
		return err
	}
	if err := ValidateApps(req.Apps); err != nil {
		return err
	}
	switch FormatOf(req.ReportFormat) {
	case ReportFormat2:
		if len(req.Inventory) > 0 || req.UsersUnknown {
			return errors.New("an inventory or unknown users need report format 3")
		}
		return ValidateWorkspaceReports(req.Workspaces)
	case ReportFormat3:
		if len(req.Workspaces) > 0 {
			return errors.New("report format 3 reports an inventory instead of workspaces")
		}
		if InventorySize(req.Inventory) > MaxInventoryBytes {
			return fmt.Errorf("an inventory over %d bytes", MaxInventoryBytes)
		}
		return ValidateInventory(req.Inventory)
	}
	return fmt.Errorf("an unknown report format %d", req.ReportFormat)
}

const (
	// MaxWorkspaces is how many workspaces one heartbeat may report.
	MaxWorkspaces = 256
	// MaxHostUsers is how many people one host may map.
	MaxHostUsers = 1024
)

// WorkspaceReport is one of a host's workspaces as its record names it: whose, made by which OS user, which folder,
// and the generation of the folder there now.
type WorkspaceReport struct {
	Person int64         `json:"person"`
	OSUser string        `json:"os_user"`
	OSUID  int           `json:"os_uid"`
	Repo   int64         `json:"repo"`
	Kind   WorkspaceKind `json:"kind"`
	Task   int64         `json:"task,omitzero"` // 0 for a project folder
	Gen    int64         `json:"gen"`
	// Blocked is a workspace the host can't safely recover, left for the host's admin.
	Blocked bool `json:"blocked,omitzero"`
}

// RemovalReason is why the server tells a host to remove a workspace.
type RemovalReason string

const (
	// RemovalTaskDone is a finished task's folder, removed after its unsaved work is saved.
	RemovalTaskDone RemovalReason = "task_done"
	// RemovalRepoDeleted is a deleted repo's folder, removed without a save, with the person's mirror of it.
	RemovalRepoDeleted RemovalReason = "repo_deleted"
	// RemovalSaved is a folder or mirror whose save the server confirmed, removed on the receipt it names.
	RemovalSaved RemovalReason = "saved"
)

// WorkspaceRemoval tells a host to remove one of its workspaces, mirrors or quarantined folders, only at the generation
// (and quarantine) the report named, so an old answer can't remove a folder made again since. A removal for a save
// names its operation and the receipt the server holds.
type WorkspaceRemoval struct {
	WorkspaceReport
	Quarantine  string        `json:"quarantine,omitzero"`
	Reason      RemovalReason `json:"reason"`
	Operation   string        `json:"operation,omitzero"`
	Disposition *SaveReceipt  `json:"disposition,omitzero"`
}

// SaveOrder tells a host to save a workspace or mirror at the generation its subject names, under an operation, with
// a token for that operation's calls that the next heartbeat renews.
type SaveOrder struct {
	Subject WorkspaceReport `json:"subject"`
	// Quarantine names the quarantined folder of the subject a cleared save is of; only a host that sends clears gets one.
	Quarantine string     `json:"quarantine,omitzero"`
	Reason     SaveReason `json:"reason"`
	Operation  string     `json:"operation"`
	Token      string     `json:"token"`
}

// ValidateWorkspaceReports checks a heartbeat's workspaces before the server answers for any of them.
func ValidateWorkspaceReports(reports []WorkspaceReport) error {
	if len(reports) > MaxWorkspaces {
		return fmt.Errorf("at most %d workspaces", MaxWorkspaces)
	}
	for _, r := range reports {
		project := r.Kind == WorkspaceProjectFolder
		if r.Person <= 0 || r.Repo <= 0 || r.Gen <= 0 || !ValidOSUser(r.OSUser) || r.OSUID < 0 ||
			!project && r.Kind != WorkspaceBuild && r.Kind != WorkspacePlan || project != (r.Task == 0) || r.Task < 0 {
			return fmt.Errorf("an invalid workspace: %+v", r)
		}
	}
	return nil
}

// RunnerConfig is what the server tells a runner when it registers and on every heartbeat. Remove are the
// heartbeat's workspaces the host should remove; any other stays.
type RunnerConfig struct {
	ID       int64              `json:"id"`
	Protocol int                `json:"protocol"`
	Redact   []RedactRule       `json:"redact"` // the admin's rules; the built-in ones are in BuiltinRules
	Remove   []WorkspaceRemoval `json:"remove,omitzero"`
	// Save and SaveLimits are protocol 3's: the saves to make, and the server's limits on what it takes.
	Save       []SaveOrder `json:"save,omitzero"`
	SaveLimits *SaveLimits `json:"save_limits,omitzero"`
	// Retirement is the host's retirement, once it is removed: it takes no new work, finishes what it holds, then goes.
	Retirement string `json:"retirement,omitzero"`
	// Clears says the server takes the host's clears: an older server never says so, and is sent none.
	Clears bool `json:"clears,omitzero"`
	// ConnectionNotes says the server takes connection reports with a Result: an older server is sent none.
	ConnectionNotes bool `json:"connection_notes,omitzero"`
	// PlanLimits says the server takes plan limit reports: an older server is sent none.
	PlanLimits bool `json:"plan_limits,omitzero"`
	// CloseTerminals are reported terminal windows the host must close: their person may no longer use the repo's
	// agents on it.
	CloseTerminals []TerminalWindowReport `json:"close_terminals,omitzero"`
	// StopApps are reported app runs the host must stop, at most MaxAppReports. One the heartbeat it answers reported
	// ended is confirmed: the host stops reporting it.
	StopApps []AppStop `json:"stop_apps,omitzero"`
	// ReservedPorts are the server's own ports (HTTP, SSH, previews), which a host never reports as an app's; at most
	// MaxReservedPorts. Absent keeps what the host had.
	ReservedPorts []int `json:"reserved_ports,omitzero"`
	// Titles holds at most one title job, for a host that reported TitleRoom 1.
	Titles []TitleJob `json:"titles,omitzero"`
	// MCPJobs holds at most one MCP job, for a host that reported MCPRoom 1.
	MCPJobs []MCPJob `json:"mcp_jobs,omitzero"`
	// ModelServerChecks holds at most the ModelCheckRoom the host reported.
	ModelServerChecks []ModelServerCheck `json:"model_server_checks,omitzero"`
	// ACPAgents are the agents from the ACP list the site's admins allowed, for a host with ExtensionACPAgents whose
	// heartbeat named other ones; an empty list takes them all away.
	ACPAgents *[]ACPAgent `json:"acp_agents,omitzero"`
	// ACPChecks holds at most the ACPCheckRoom the host reported.
	ACPChecks []ACPCheck `json:"acp_checks,omitzero"`
}

// RedactRule is one of the admin's redaction patterns, to compile with CompileRule.
type RedactRule struct {
	Name    string `json:"name"`
	Pattern string `json:"pattern"`
}

// ProtocolError is the body of every refused runner call.
type ProtocolError struct {
	Code    string `json:"error"`
	Message string `json:"message"`
}

// Lease is a dispatched attempt: everything the runner needs to run it. The conversation so far is read page by page
// from the lease's conversation, through seq Head.
type Lease struct {
	Attempt   string    `json:"attempt"`
	Gen       int64     `json:"gen"`
	ExpiresAt time.Time `json:"expires_at"`
	Repo      LeaseRepo `json:"repo"`
	Task      int64     `json:"task"`
	Turn      string    `json:"turn"`
	Mode      Phase     `json:"mode"`
	Engine    string    `json:"engine"`
	Login     Login     `json:"login"`
	Model     string    `json:"model"`
	// CredentialOwner is the user whose engine connection runs the turn, so the runner's sandbox runs it as their
	// OS user.
	CredentialOwner int64  `json:"credential_owner"`
	BaseBranch      string `json:"base_branch"`
	Branch          string `json:"branch,omitzero"` // empty until the task's first build turn
	BaseSHA         string `json:"base_sha"`        // the commit the attempt starts from
	GitToken        string `json:"git_token"`       // fetches the repository, and pushes the task branch in a build turn
	// ReadToken fetches the instance's other repositories the turn's account can read, never pushing; an older host
	// ignores it.
	ReadToken string `json:"read_token,omitempty"`
	// Author is who the turn's commits name by default, the driver; an older host ignores it, and with none from an
	// older server the engines invent one.
	Author *LeaseAuthor `json:"author,omitzero"`
	Head   int64        `json:"head"`
	// WorkspaceMode is the task's, as task.created recorded it.
	WorkspaceMode WorkspaceMode `json:"workspace_mode"`
	// Decisions are the answers to an approval request the server takes (Offered); an older host ignores them.
	Decisions []ApprovalDecision `json:"decisions,omitzero"`
	// Effort is the turn's reasoning effort, as its identity froze it, empty for the engine's own.
	Effort string `json:"effort,omitzero"`
	// Instructions are the person's instructions of the agent the turn runs as, as its identity froze them; only a host
	// with ExtensionAgentInstructions gets a lease with them.
	Instructions string `json:"instructions,omitzero"`
	// ContextReports says the server takes DeltaBatch.Context; an older server doesn't, and refuses a batch with it.
	ContextReports bool `json:"context_reports,omitzero"`
	// TaskReferences says the server takes context.loaded's task items; an older server refuses them.
	TaskReferences bool `json:"task_references,omitzero"`
	// IssueReferences says the server takes context.loaded's issue items; an older server refuses them.
	IssueReferences bool `json:"issue_references,omitzero"`
	// ContextItems says the server takes context.loaded's name, scope, reason, order, status, transport, count and
	// left_out, and the plugin kind; an older server drops the fields.
	ContextItems bool `json:"context_items,omitzero"`
	// KeptSessions says the server takes context.loaded's session and compaction items and the kept reason of its task
	// and issue items; an older server refuses the batch with
	// them.
	KeptSessions bool `json:"kept_sessions,omitzero"`
	// KeepSessions is the host page's kept sessions switch as the turn was leased
	//: a host whose own file says keep_sessions follows the
	// file, an older host ignores it, and an older server never says it.
	KeepSessions bool `json:"keep_sessions,omitzero"`
	// PipelineTools says the server answers the lease's pipeline calls, so the runner offers the pipeline tools.
	PipelineTools bool `json:"pipeline_tools,omitzero"`
	// PipelineRuns says the server also answers the pipeline run calls, which servers with only PipelineTools lack.
	PipelineRuns bool `json:"pipeline_runs,omitzero"`
	// PipelineCreate says the server also answers the pipeline create call.
	PipelineCreate bool `json:"pipeline_create,omitzero"`
	// PipelineActions offers test_pipeline_node, read_pipeline_node_test, test_mcp_server and link_pipeline_repo
	//; an older server never says it.
	PipelineActions bool `json:"pipeline_actions,omitzero"`
	// CIBranches says the server answers the calls that make a task's branch in a linked pipeline repo and propose it.
	CIBranches bool `json:"ci_branches,omitzero"`
	// RunnerTemplates says the server answers the runner template reads: there is a fleet and the driver reads it.
	// FleetDrafts says this build turn's driver may write the fleet repository, so the server takes draft_runner_template's
	// writes into the task's own fleet draft and propose_runner_change's card of it. An older server's runner_changes
	// (pull request proposals) is no longer offered.
	RunnerTemplates bool `json:"runner_templates,omitzero"`
	FleetDrafts     bool `json:"fleet_drafts,omitzero"`
	// AskPermission says the server answers the permission-asks calls of a build turn, so the runner offers
	// ask_permission.
	AskPermission bool `json:"ask_permission,omitzero"`
	// ToolCards says the server makes the cards of the runner tools that ask (POST /leases/<attempt>/cards), so the
	// runner asks it for them; an older server doesn't, and a newer host's calls of those tools then say to update the
	// server.
	ToolCards bool `json:"tool_cards,omitzero"`
	// UnsavedChanges offers the tools on the driver's own unsaved pipeline changes: reads in a planning or build turn,
	// changes in a build turn. Only a turn a person drives, on
	// their own account, gets it.
	UnsavedChanges bool `json:"unsaved_changes,omitzero"`
	// AddRepo says the server answers add_repo's card and call in this build turn
	//, and the repos call a resumed host reads them back from.
	AddRepo bool `json:"add_repo,omitzero"`
	// WithdrawApprovals says the server takes a runner's approval.voided (VoidGivenUp) for a card whose call the engine
	// gave up; an older server refuses the kind, so a runner withdraws nothing without it.
	WithdrawApprovals bool `json:"withdraw_approvals,omitzero"`
	// DocsTools says the server answers the lease's Drive calls, so the runner offers the docs tools.
	DocsTools bool `json:"docs_tools,omitzero"`
	// DocsFetch says the server also streams a Drive file's original, so a host whose sandbox can put it in the
	// workspace's Drive folder offers docs_fetch.
	DocsFetch bool `json:"docs_fetch,omitzero"`
	// DocsArtifacts says the server's Drive search also answers people's tasks' artifacts, each with its task, when the
	// runner asks (artifacts=1), and that docs/text and docs/file take that task, so the runner offers task on
	// docs_read and docs_fetch.
	DocsArtifacts bool `json:"docs_artifacts,omitzero"`
	// DocsMine says docs, docs/text and docs/search take scope=mine, the own Drive of the turn's credential owner, who is
	// its driver, in a person's task, so the runner offers scope
	// on docs_list, docs_read and docs_search; never on docs_fetch.
	DocsMine bool `json:"docs_mine,omitzero"`
	// DocsSources says docs, docs/text and docs/search take source, an outside source's number
	//: one linked to the repo and live, or with scope=mine one
	// of the person's own; and that docs and docs/search answer sources' pages only when the runner asks (sources=1),
	// so an older runner never gets a hit it can't read. DocsSourceList names the repo's live linked sources for the
	// tool descriptions, never a person's own.
	DocsSources    bool             `json:"docs_sources,omitzero"`
	DocsSourceList []DriveSourceRef `json:"docs_source_list,omitzero"`
	// DocsWrite says the server takes a build turn's Drive changes (docs/state, docs/deleted, docs/file, docs/change;
	// issue 769), and that docs takes task, a task's artifacts, so the runner
	// offers the Drive write tools and task on docs_list. Never on a planning, review or node turn.
	DocsWrite bool `json:"docs_write,omitzero"`
	// DocsHistory says docs/search answers the repo's past tasks' conversations, issues and pull requests when the
	// runner asks (history=1) and takes in (DriveIn*), and docs/text reads a task's conversation (task without path) and
	// an issue or pull request (issue), so the runner offers in and issue
	//.
	DocsHistory bool `json:"docs_history,omitzero"`
	// DocsHistoryRepos says docs/search and docs/text take scope=repos with history=1: past tasks of the driver's other
	// repos, answered only to a person's turn run on their own account, whose journal keeps them for that person alone
	//, so the runner offers scope repos and repo.
	DocsHistoryRepos bool `json:"docs_history_repos,omitzero"`
	// CreateIssue says the server takes create_issue (POST /leases/<attempt>/issues): a build turn whose driver could post
	// an issue in the task's repo or a pipeline repo it links.
	// PublishAnswer says the turn is a Before each push task's, so the runner offers answer_push and sends its answer
	// with the turn's end (docs/anorak/agents.md, "Before each push").
	PublishAnswer bool `json:"publish_answer,omitzero"`
	CreateIssue   bool `json:"create_issue,omitzero"`
	// SetSteps says the server takes set_steps' steps on the turn's plan.revised and turn.completed: a planning or build
	// turn, not a fix, of a task that may still become an epic.
	SetSteps bool `json:"set_steps,omitzero"`
	// ArtifactsTools says the server takes the turn's artifacts (POST /leases/<attempt>/artifacts), so the runner offers
	// publish_artifact.
	ArtifactsTools bool `json:"artifacts_tools,omitzero"`
	// ArtifactMaxSize is the largest artifact the server takes, [anorak.docs] MAX_FILE_SIZE, set with ArtifactsTools.
	ArtifactMaxSize int64 `json:"artifact_max_size,omitzero"`
	// AppTools says the server takes the task's app (POST /leases/<attempt>/apps): a build turn of a person's task on a
	// host listing ExtensionPreviews with every Preview switch on, so the runner offers start_app, app_status and
	// stop_app.
	AppTools bool `json:"app_tools,omitzero"`
	// MCPAllowed is the digest of the repo's MCP servers the task's driver allowed (see ParseMCPConfig), empty for none:
	// a Claude Code turn starts the repo's own only when they still have it. An older server sends none, so they stay
	// off; an older host ignores it and starts them, as before.
	MCPAllowed string `json:"mcp_allowed,omitzero"`
	// PersonalMCP says the driver has MCP connections this turn may use (GET /leases/<attempt>/personal-mcp), set only
	// in a person's planning or build turn. An older host ignores it and offers none.
	PersonalMCP bool `json:"personal_mcp,omitzero"`
	// HistorySummary is the model a main or fix turn summarizes the earlier turns its replay leaves out with, and says
	// the server takes history.summarized and the history_summary item; set for a host with ExtensionHistorySummary on
	// every turn but a node's, as a review turn reuses a summary.
	HistorySummary *HistorySummaryLease `json:"history_summary,omitzero"`
	// Review is the change a review turn reads, set only in one.
	Review *ReviewRange `json:"review,omitzero"`
	// Fix is a fix turn's place in the loop, set only in one.
	Fix *ReviewFix `json:"fix,omitzero"`
	// Node is what a node turn may do and must answer, set only in one.
	Node *NodeTurn `json:"node,omitzero"`
	// NodeTools describe the tool set's tools a node turn's node lists, set only in one.
	NodeTools []NodeToolSpec `json:"node_tools,omitzero"`
	// Tasks are the repo's other tasks as the attempt was granted, as reference for its engine; an older server sends
	// none.
	Tasks *TaskSnapshot `json:"tasks,omitzero"`
	// Issues are the task's linked issues the driver read as the attempt was granted, as reference for its engine; an
	// older server sends none.
	Issues []LinkedIssue `json:"issues,omitzero"`
	// PullLines is the block of the task's linked issues for a pull request the agent opens, as the server would write
	// it; empty without one.
	PullLines string `json:"pull_lines,omitzero"`
	// FixesPull says the task is a Fix with an agent task, whose commits Anorak puts on the pull request it fixes; an
	// older server sends none.
	FixesPull bool `json:"fixes_pull,omitzero"`
	// Epic is the epic of a step task's step as the attempt was granted, as reference for its engine; none for other
	// tasks, and an older server sends none.
	Epic *LeaseEpic `json:"epic,omitzero"`
	// Title is a title job for a host whose poll reported TitleRoom 1, usually the leased task's own.
	Title *TitleJob `json:"title_job,omitzero"`
	// MCPJob is an MCP job for a host whose poll reported MCPRoom 1. A lease with no Attempt carries only jobs.
	MCPJob *MCPJob `json:"mcp_job,omitzero"`
	// ModelServerChecks are checks for a host whose poll reported ModelCheckRoom, at most that many.
	ModelServerChecks []ModelServerCheck `json:"model_server_checks,omitzero"`
	// ModelServer is the model server the turn runs on, for Login LoginModelServer, sent only to a host with
	// ExtensionModelServers.
	ModelServer *LeaseModelServer `json:"model_server,omitzero"`
	// Repos are the task's added repos as the attempt was granted, sent only to a host with ExtensionAddedRepos.
	Repos []LeaseAddedRepo `json:"repos,omitzero"`
}

// LeaseAddedRepo is one of a task's added repos (docs/anorak/agents.md, "Added repos"): its folder inside the task's,
// where the attempt starts it, and the one branch its push token reaches there.
type LeaseAddedRepo struct {
	ID         int64  `json:"id"`
	Owner      string `json:"owner"`
	Name       string `json:"name"`
	CloneURL   string `json:"clone_url"`
	Folder     string `json:"folder"` // .anorak-repos/<owner>/<name> as the repo was added
	BaseBranch string `json:"base_branch"`
	Branch     string `json:"branch,omitzero"` // empty until the task's first build turn, as Lease.Branch
	BaseSHA    string `json:"base_sha"`
	// AddedSeq is the seq of the repo.added the entry is of, so a host tells a removal before it from one after.
	AddedSeq int64 `json:"added_seq,omitzero"`
}

// Valid checks what a host builds a folder from: a positive ID, a folder AddedRepoFolder could have made, a commit,
// and a branch git takes when there is one.
func (r *LeaseAddedRepo) Valid() bool {
	return r.ID > 0 && ValidAddedRepoFolder(r.Folder) && validObjectID(r.BaseSHA) && (r.Branch == "" || validSavedRefName("refs/heads/"+r.Branch))
}

// LeaseAuthor is a git identity, as GIT_AUTHOR_NAME and GIT_AUTHOR_EMAIL take it.
type LeaseAuthor struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// MaxAuthorBytes bounds a LeaseAuthor's name, and MaxAuthorEmailBytes its address, which is never cut, as it must stay
// one the server links to its user, so it holds any no-reply domain.
const (
	MaxAuthorBytes      = 256
	MaxAuthorEmailBytes = 1024
)

// cleanIdent is s as git keeps a part of an ident: no control characters, '<' or '>', none of the characters git strips
// from its ends, and at most limit bytes on a character boundary.
func cleanIdent(s string, limit int) string {
	crud := func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(`,:;"'\`, r) }
	s = strings.TrimFunc(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '<' || r == '>' {
			return -1
		}
		return r
	}, s), crud)
	for len(s) > limit {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return strings.TrimFunc(s, crud)
}

// CleanGitName is s as git keeps a name in an ident, within MaxAuthorBytes; empty when nothing is left, as with a name of
// only characters git strips, which it refuses.
func CleanGitName(s string) string {
	return cleanIdent(s, MaxAuthorBytes)
}

// GitAuthorName is who a user's agent commits name: their full name, else their username, else their ID.
func GitAuthorName(fullName, username string, id int64) string {
	return cmp.Or(CleanGitName(fullName), CleanGitName(username), fmt.Sprintf("user-%d", id))
}

// Usable reports whether git can take the author as it is: both halves set and already clean.
func (a *LeaseAuthor) Usable() bool {
	return a != nil && a.Name != "" && a.Email != "" && CleanGitName(a.Name) == a.Name && cleanIdent(a.Email, MaxAuthorEmailBytes) == a.Email
}

type LeaseRepo struct {
	ID       int64    `json:"id"`
	Owner    string   `json:"owner"`
	Name     string   `json:"name"`
	CloneURL string   `json:"clone_url"`
	CIRepo   bool     `json:"ci_repo,omitzero"`     // its pipeline files run for other repos' triggers
	CILinks  []string `json:"ci_links,omitempty"`   // the pipeline repos a code repo's pipelines come from, by full name
	CIUsedBy []string `json:"ci_used_by,omitempty"` // the public code repos linked to a pipeline repo, at most MaxCIUsedBy
	Project  bool     `json:"project,omitzero"`     // its work comes in with Add to the project, not with a pull request
}

// MaxCIUsedBy is how many code repos a pipeline repo's lease names.
const MaxCIUsedBy = 20

// RunnerEvent is one durable event a runner sends. A retry sends the same ID.
type RunnerEvent struct {
	ID   string     `json:"id"`
	Kind Kind       `json:"kind"`
	Turn string     `json:"turn"`
	Data json.Value `json:"data"`
}

// RunnerAck acknowledges a durable event with its seq.
type RunnerAck struct {
	ID  string `json:"id"`
	Seq int64  `json:"seq"`
}

// RunnerDelta is a live-only event as a runner sends it. Offset numbers the attempt's deltas from 0, one by one, and
// Start marks the first chunk of a new text of its kind and call.
type RunnerDelta struct {
	Kind   Kind   `json:"kind"`
	Turn   string `json:"turn"`
	Offset int64  `json:"offset"`
	Start  bool   `json:"start,omitzero"`
	CallID string `json:"call_id,omitzero"`
	Text   string `json:"text"`
}

type EventBatch struct {
	Gen    int64         `json:"gen"`
	Events []RunnerEvent `json:"events"`
}

type EventAcks struct {
	Acks   []RunnerAck   `json:"acks"`
	Review *MemoryReview `json:"review,omitzero"` // with the ack of a turn.completed the server wants reviewed
}

type DeltaBatch struct {
	Gen    int64         `json:"gen"`
	Deltas []RunnerDelta `json:"deltas"`
	// Context is the session's context window as it stands, live only, when the lease says ContextReports.
	Context *ContextWindow `json:"context,omitzero"`
}

// RenewRequest renews a lease. Ack is the cursor of the last renewal whose commands the runner carried out.
type RenewRequest struct {
	Gen int64 `json:"gen"`
	Ack int64 `json:"ack"`
}

// RenewResponse extends the lease, with the commands from the durable events after the acknowledged cursor through
// Cursor. A command is identified by its event's ID, so one delivered twice is carried out once.
type RenewResponse struct {
	ExpiresAt time.Time `json:"expires_at"`
	Commands  []Command `json:"commands"`
	Cursor    int64     `json:"cursor"`
}

type Command struct {
	ID        string           `json:"id"`
	Seq       int64            `json:"seq"`
	Op        RunnerCommand    `json:"op"`
	RequestID string           `json:"request_id,omitzero"`
	Decision  ApprovalDecision `json:"decision,omitzero"`
	RepoID    int64            `json:"repo_id,omitzero"`
}

// LeaseBranch is where the task's branch stands on the server, for the checkpoints of a build turn.
type LeaseBranch struct {
	Head       string `json:"head"`       // empty while the task has no branch or it is missing
	Checkpoint string `json:"checkpoint"` // the last recorded checkpoint, else the commit the branch was created at
	// Repos are the attempt's added repos' branches, by repo ID; an older server sends none.
	Repos map[int64]LeaseBranch `json:"repos,omitzero"`
}

// ConversationPage is a page of the durable events an attempt starts from. Next is the seq to continue after, 0 at
// the lease's head.
type ConversationPage struct {
	Events []Envelope `json:"events"`
	Next   int64      `json:"next"`
}

// CIBranch is a task's branch in one of its repo's linked pipeline repos, made from that repo's default branch.
type CIBranch struct {
	Repo       string `json:"repo"` // the pipeline repo's full name
	Branch     string `json:"branch"`
	CloneURL   string `json:"clone_url"`
	BaseBranch string `json:"base_branch"` // the pipeline repo's default branch, which its pull request goes to
	BaseSHA    string `json:"base_sha"`
}

// CIChangeCheck is what proposing a CI branch would open, for its approval card.
type CIChangeCheck struct {
	Repo       string   `json:"repo"`
	Branch     string   `json:"branch"`
	BaseBranch string   `json:"base_branch"`
	Commits    int      `json:"commits"`
	Files      []string `json:"files"`       // at most MaxCIChangeFiles
	At         string   `json:"at,omitzero"` // the commit the branch is at, which a proposal of what the card showed names
}

// CIMergeCheck is what merging a CI branch's pull request would merge, for its approval card.
type CIMergeCheck struct {
	CIChangeCheck
	Number int64  `json:"number"`
	URL    string `json:"url"`
	Head   string `json:"head"` // the commit the card shows, which the merge refuses to go past
}

// CIMergeCard is what a merge card showed, which the approved merge must still find.
type CIMergeCard struct {
	Number int64  `json:"number"`
	Base   string `json:"base"`
	Head   string `json:"head"`
}

// MaxCIChangeFiles is how many changed files a CI change's card lists.
const MaxCIChangeFiles = 50

// CIPull is the pull request a CI branch was proposed in.
type CIPull struct {
	Repo    string `json:"repo"`
	Number  int64  `json:"number"`
	URL     string `json:"url"`
	State   string `json:"state"`             // open, merged, waiting (to merge by itself once its review or checks let it) or closed
	Version int    `json:"version,omitempty"` // production's version once merged, as History numbers it
	Next    string `json:"next,omitempty"`    // what the agent does now
}

// CIDraft is a task's draft in a pipeline repository, ready for the person to promote.
type CIDraft struct {
	Repo   string   `json:"repo"`
	Branch string   `json:"branch"`
	Head   string   `json:"head"`
	Files  []string `json:"files"`
	URL    string   `json:"url"`   // the Pipelines page on the draft
	State  string   `json:"state"` // ready
	Next   string   `json:"next"`
}
