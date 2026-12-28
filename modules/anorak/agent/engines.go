// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The engines Anorak has adapters for.
const (
	EngineClaude = "claude"
	EngineCodex  = "codex"
)

// Engine is what Anorak knows about an engine apart from its adapter.
type Engine struct {
	Name    string // also the program the sandbox's config names for it
	Display string
	Letter  string // on its tile in the pages
	// SignIn and SignOut are the arguments of the program's own sign-in and sign-out, the only ones a host runs; an empty
	// SignIn runs the program with none.
	SignIn, SignOut []string
	// SignOutFiles are what a sign-out removes from the engine's home instead, for a program with no sign-out of its own.
	SignOutFiles []string
	// Homes are the folders the engine keeps its config, login and history in, each in the person's home.
	Homes []Home
	// NodeVersions are the version prefixes (ending in a dot) or whole versions checked to run nothing in a node turn with the adapter's settings.
	NodeVersions []string
	// PullReviewVersions are the version prefixes (ending in a dot) or whole versions the pull-reviews scenario of
	// tools/real-cli-check.go passed on, a prefix standing for the release line of a proven version: any other version
	// reviews no pull request until it passes too.
	PullReviewVersions []string
	// Review, Title and Summary are the models of a memory review, a task's title and a history summary; an engine
	// without a Model makes no such call.
	Review, Title, Summary ModelPick
	FallbackModels         []string // names every account takes, offered while no host lists the engine's models
	SharedLogin            bool     // one account's turns may run side by side
	NodeTurns              bool     // runs pipeline agent and prompt nodes
	ToolsAtStart           bool     // takes a task's tools only when its thread starts
	RepoFiles              RepoFiles
	ACP                    *ACP // runs on the generic ACP engine; nil for an engine with its own adapter
	FromList               bool // a site admin added it from the ACP list (ACPAgent)
}

// ACP is how the generic engine runs an agent over the Agent Client Protocol, and what was checked of it. Each list
// holds version prefixes, ending in a dot, or whole versions; a version none matches doesn't get that feature.
type ACP struct {
	Args           []string // the program's arguments that serve ACP on its standard input and output
	Efforts        []string // offered once EffortVersions holds the host's version
	EffortVersions []string // takes an effort through its thought-level option
	PlanVersions   []string // PlanMode changes nothing, so a planning turn runs in it
	PlanMode       string   // the planning mode's id, or the fragment of a URL id
	ResumeVersions []string // resumes its own session after a runner restart
	// ContinueVersions continue the session a folder's last turn kept:
	// the version passed the hand tests docs/anorak/agents.md names, and the measurement that follows takes it off again
	// unless it finds a gain. Never an agent's from the ACP list.
	ContinueVersions []string
	// SessionGone is a regular expression on the message of the refusal session/resume or session/load answers for a
	// session the program no longer has.
	SessionGone string
	// CompactionMeta is the _meta key of a session_info_update by which the program says it compacted its session,
	// with status "completed".
	CompactionMeta string
	// CompactionDrop says the program compacts its session without saying so: a usage_update whose context is under
	// half the latest one known, the kept session's at a continue, counts as a compaction.
	CompactionDrop bool
	// CacheLife is how long its model's prompt cache of a session is known to last unread, five minutes when unset, and
	// PauseContext the context, in tokens, past which a kept session older than that starts new, 45,000 when unset:
	// each from the engine's own measurement.
	CacheLife    time.Duration
	PauseContext int64
	// NodeArgs are added in a node turn, to turn every tool of the program's own off, as its engine step checked on the
	// engine's NodeVersions, so the node runs with Anorak's tools alone.
	NodeArgs []string
	// VersionArgs are the program's arguments that print its version; MinVersion is the oldest release its engine step
	// checked, and an older one runs nothing.
	VersionArgs []string
	MinVersion  string
	Status      SignInStatus // how the program tells whether the person is signed in
	// SignInPrompt is a regular expression on a line the program writes before its initialize answer when it waits for a
	// sign-in instead, which fails the turn with login_required.
	SignInPrompt string
	// Env is the program's environment beyond the sandbox's, for a run in the workspace dir, "" outside one, and in a
	// node turn or not; with NodeVersions it may turn the program's own tools off in node turns in place of NodeArgs.
	Env func(dir string, node bool) []string
	// Logout signs the person out with the protocol's logout, for a program with no sign-out command of its own.
	Logout bool
	// BridgeAsks is a program that asks before each call of Anorak's tools, which the session allows without a card:
	// the bridge applies Anorak's own gate as the call reaches it. Only for a program whose sandbox makes sure the
	// bridge's server name names nothing else.
	BridgeAsks bool
	Mode       string // the session mode every turn starts in; empty keeps the agent's own
	Pinned     string // the version an admin pinned, for an agent from the ACP list
}

// SignInStatus is a command of the program's own that says whether the person is signed in, and how to read its
// answer: the first rule that matches it decides, and an answer none matches is a failed check, never a sign-out. A
// command that failed is read by the rules without a Login alone, on its answer and on the line it wrote on its
// standard error.
type SignInStatus struct {
	Args   []string
	Stderr bool // it answers on its standard error
	// File, in place of Args, is a file in the engine's home that only a sign-in writes: the host checks it is there,
	// never reading it, and the host's setup, and answers StatusSignedIn, StatusSignedOut or StatusNeedsSetup.
	File string
	// Session, in place of Args or File, tells it by whether the program opens a session for the person: an agent from
	// the ACP list has no status command Anorak knows.
	Session bool
	Rules   []SignInRule
}

// What a host answers for an engine whose SignInStatus is a File.
const (
	StatusSignedIn   = "signed_in"
	StatusSignedOut  = "signed_out"
	StatusNeedsSetup = "needs_setup"
)

// SignInRule is a regular expression on a status answer, with its colours taken out, and what a match means: signed in
// with Login, signed out when Login is empty, or with Unusable signed in to an account the program won't run for.
type SignInRule struct {
	Match    string
	Login    Login
	Unusable bool
}

// Home is a variable naming a folder of the engine's, and the folder in the person's home it names there, empty for the
// home itself.
type Home struct{ Env, Dir string }

// ModelPick is a model and effort Anorak picks for an engine's own calls.
type ModelPick struct{ Model, Effort string }

// RepoFiles are a repository's files the engine reads on its own.
type RepoFiles struct {
	SkillDirs    []string // top folders of skills/<name>/SKILL.md
	MCP          string   // MCP servers it runs, only those the task's driver allowed
	Settings     string
	Instructions string // the base name of its instructions files, wherever they are
	RulesDir     string // more instructions, its .md files at any depth
}

var engines = []Engine{
	{
		Name: EngineClaude, Display: "Claude", Letter: "C", SignIn: []string{"auth", "login"}, SignOut: []string{"auth", "logout"},
		Homes:  []Home{{"CLAUDE_CONFIG_DIR", ".claude"}},
		Review: ModelPick{"claude-sonnet-5-5", "medium"}, Title: ModelPick{Model: "haiku"}, Summary: ModelPick{"claude-sonnet-5-5", "medium"},
		FallbackModels: []string{"opus", "sonnet", "haiku"}, SharedLogin: true, NodeTurns: true, PullReviewVersions: []string{"2.1."},
		RepoFiles: RepoFiles{SkillDirs: []string{".claude"}, MCP: ".mcp.json", Settings: ".claude/settings.json", Instructions: "CLAUDE.md", RulesDir: ".claude/rules/"},
	},
	{
		Name: EngineCodex, Display: "Codex", Letter: "X", SignIn: []string{"login", "--device-auth"}, SignOut: []string{"logout"},
		Homes: []Home{{"CODEX_HOME", ".codex"}}, NodeVersions: []string{"0.167.", "0.171.", "0.172.", "0.173."}, PullReviewVersions: []string{"0.171."},
		Review: ModelPick{"gpt-6-luna", "low"}, Title: ModelPick{"gpt-6-luna", "low"}, Summary: ModelPick{"gpt-6-luna", "medium"},
		SharedLogin: true, NodeTurns: true, ToolsAtStart: true, // no fallback models: none every account has
		RepoFiles: RepoFiles{SkillDirs: []string{".agents", ".codex"}, Settings: ".codex/config.toml"},
	},
	{
		// checked on 2.5.0, the version tools/install.sh installs, with the config openCodeEnv gives it
		Name: EngineOpenCode, Display: "OpenCode", Letter: "O",
		SignIn: []string{"auth", "login", "--standalone"}, SignOut: []string{"auth", "logout", "--standalone"}, // no background service left
		NodeVersions: []string{"2.5."}, NodeTurns: true,
		ACP: &ACP{
			Args: []string{"acp"}, Efforts: []string{"low", "medium", "high"}, EffortVersions: []string{"2.5."},
			PlanVersions: []string{"2.5."}, PlanMode: "plan", ResumeVersions: []string{"2.5."},
			ContinueVersions: []string{"2.5.0"}, SessionGone: `^Invalid params: session not found: `, CompactionMeta: "opencode/compaction", // #1525's hand tests
			// CacheLife stays the default, Anthropic's through it, though one session on its free default stayed cached 65 minutes: issue 1573
			VersionArgs: []string{"--version"}, MinVersion: "2.5.0",
			Status: SignInStatus{Args: []string{"auth", "list", "--standalone", "--format", "json"}, Rules: []SignInRule{
				{Match: `"method":\s*"key"`, Login: LoginAPIKey},
				{Match: `"type":\s*"credential"`, Login: LoginSubscription},
				{Match: `^\s*\[\s*\]\s*$`},
			}},
			Env: openCodeEnv,
		},
	},
	{
		// checked on 0.73.0 with the system settings `agent-runner gemini-setup` writes, the admin policy GeminiPolicy
		// builds and geminiEnv
		Name: EngineGemini, Display: "Gemini CLI", Letter: "G",
		SignIn: []string{}, SignOutFiles: []string{".gemini/oauth_creds.json", ".gemini/google_accounts.json"}, // what its /auth signout removes
		Homes: []Home{{"GEMINI_CLI_HOME", ""}}, NodeVersions: []string{"0.73."}, NodeTurns: true,
		RepoFiles: RepoFiles{Settings: ".gemini/settings.json", Instructions: "GEMINI.md"},
		ACP: &ACP{
			Args: []string{"--acp", "--allowed-mcp-server-names", geminiBridge, "-e", "none"}, PlanVersions: []string{"0.73."}, PlanMode: "plan",
			ResumeVersions: []string{"0.73."}, VersionArgs: []string{"--version"}, MinVersion: "0.73.0",
			Status: SignInStatus{File: ".gemini/oauth_creds.json", Rules: []SignInRule{
				{Match: `^` + StatusSignedIn + `\s*$`, Login: LoginSubscription},
				{Match: `^` + StatusSignedOut + `\s*$`},
			}},
			SignInPrompt: `Please visit the following URL to authorize`, Env: geminiEnv,
		},
	},
	{
		// checked on 1.5.27, the version tools/install.sh installs, with the settings, agents and refusals the sandbox
		// gives each turn (runner/sandbox/antigravity.go); releases come almost daily, so the checks name it exactly
		Name: EngineAntigravity, Display: "Antigravity", Letter: "A",
		SignIn: []string{"acp", "--login"}, NodeVersions: []string{"1.5.27"}, NodeTurns: true,
		RepoFiles: RepoFiles{SkillDirs: []string{".agents"}, Instructions: "GEMINI.md", RulesDir: ".agents/rules/"},
		ACP: &ACP{
			Args: []string{"acp"}, Efforts: []string{"low", "medium", "high"}, EffortVersions: []string{"1.5.27"},
			PlanVersions: []string{"1.5.27"}, PlanMode: "plan", ResumeVersions: []string{"1.5.27"},
			SessionGone: `^Failed to read session `, CompactionDrop: true, // #1525's hand tests; continues if #1571 finds it gains
			VersionArgs: []string{"--version"}, MinVersion: "1.5.27",
			// signed out it says "Please sign in" on its standard error and exits 1, and an account Google doesn't let
			// use it "Eligibility check failed", as for an age not verified; its signed-in answer, a JSON object, is
			// narrowed once a real sign-in is seen (#1034)
			Status: SignInStatus{Args: []string{"usage", "--json"}, Rules: []SignInRule{
				{Match: `Please sign in`},
				{Match: `Eligibility check failed`, Unusable: true},
				{Match: `^\s*\{[\s\S]*\}\s*$`, Login: LoginSubscription},
			}},
			Env: antigravityEnv, Logout: true, BridgeAsks: true,
		},
	},
}

// Engines are the engines Anorak knows, in the order pages and hosts list them: its own, then the agents admins added
// from the ACP list.
func Engines() []Engine {
	list := listed()
	out := make([]Engine, 0, len(engines)+len(list))
	for _, e := range slices.Concat(engines, list) {
		out = append(out, e.clone())
	}
	return out
}

// EngineByName is the engine of that name.
func EngineByName(name string) (Engine, bool) {
	all := slices.Concat(engines, listed())
	i := slices.IndexFunc(all, func(e Engine) bool { return e.Name == name })
	if i < 0 {
		return Engine{}, false
	}
	return all[i].clone(), true
}

func (e Engine) clone() Engine {
	e.SignIn, e.SignOut, e.NodeVersions, e.Homes = slices.Clone(e.SignIn), slices.Clone(e.SignOut), slices.Clone(e.NodeVersions), slices.Clone(e.Homes)
	e.PullReviewVersions = slices.Clone(e.PullReviewVersions)
	e.SignOutFiles = slices.Clone(e.SignOutFiles)
	e.FallbackModels, e.RepoFiles.SkillDirs = slices.Clone(e.FallbackModels), slices.Clone(e.RepoFiles.SkillDirs)
	if e.ACP != nil {
		acp := *e.ACP
		acp.Args, acp.Efforts, acp.EffortVersions = slices.Clone(acp.Args), slices.Clone(acp.Efforts), slices.Clone(acp.EffortVersions)
		acp.PlanVersions, acp.ResumeVersions, acp.NodeArgs = slices.Clone(acp.PlanVersions), slices.Clone(acp.ResumeVersions), slices.Clone(acp.NodeArgs)
		acp.ContinueVersions = slices.Clone(acp.ContinueVersions)
		acp.VersionArgs, acp.Status.Args, acp.Status.Rules = slices.Clone(acp.VersionArgs), slices.Clone(acp.Status.Args), slices.Clone(acp.Status.Rules)
		e.ACP = &acp
	}
	return e
}

// Reviews reports whether Anorak runs review turns on the engine: none on an agent from the ACP list, whose reviews it
// hasn't checked.
func Reviews(name string) bool {
	e, ok := EngineByName(name)
	return !ok || !e.FromList
}

// ReviewsPulls reports whether the engine may review pull requests: it runs review turns and has versions checked for it.
func ReviewsPulls(name string) bool {
	e, ok := EngineByName(name)
	return ok && !e.FromList && len(e.PullReviewVersions) > 0
}

var releaseRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`) // a prerelease may differ from the release checked

// PullReviewChecked reports whether the engine's program at version is covered by the proof: a release that one of its
// PullReviewVersions names, whole or as the release line (a prefix ending in a dot) of a proven version.
func PullReviewChecked(name, version string) bool {
	e, ok := EngineByName(name)
	return ok && !e.FromList && releaseRe.MatchString(version) && slices.ContainsFunc(e.PullReviewVersions, func(v string) bool {
		return v == version || strings.HasSuffix(v, ".") && strings.HasPrefix(version, v)
	})
}

// MockPullReviewVersions gives the engine those versions, for other packages' tests; it answers the undo.
func MockPullReviewVersions(name string, versions []string) func() {
	i := slices.IndexFunc(engines, func(e Engine) bool { return e.Name == name })
	was := engines[i].PullReviewVersions
	engines[i].PullReviewVersions = versions
	return func() { engines[i].PullReviewVersions = was }
}

// NodeEngines are the names of the engines that run pipeline nodes, the first the default.
func NodeEngines() []string {
	var out []string
	for _, e := range engines {
		if e.NodeTurns {
			out = append(out, e.Name)
		}
	}
	return out
}

// EngineDisplay is how pages name an engine: its display name, or the name a host gave for one Anorak doesn't know.
func EngineDisplay(name string) string {
	e, _ := EngineByName(name)
	return cmp.Or(e.Display, name)
}

// Signs reports whether a host runs the action, EngineLogin or EngineLogout, for the engine.
func (e Engine) Signs(action string) bool {
	return e.SignArgs(action) != nil || action == EngineLogout && (len(e.SignOutFiles) > 0 || e.ACP != nil && e.ACP.Logout)
}

// SignArgs are the program's arguments for EngineLogin or EngineLogout, nil for another action.
func (e Engine) SignArgs(action string) []string {
	switch action {
	case EngineLogin:
		return e.SignIn
	case EngineLogout:
		return e.SignOut
	}
	return nil
}
