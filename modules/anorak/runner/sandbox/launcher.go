// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/acpinstall"
	"gitea.dev/modules/anorak/runner/previewbrowser"
	"gitea.dev/modules/json"
)

var shaRe = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// stopGrace is how long a stopped program has between SIGTERM and SIGKILL.
var stopGrace = 2 * time.Second

// PrepareRequest is what the launcher's prepare reads from its standard input, so the token never shows in a process
// list.
type PrepareRequest struct {
	CloneURL string              `json:"clone_url"`
	Repo     int64               `json:"repo"`
	Task     int64               `json:"task"`
	Kind     agent.WorkspaceKind `json:"kind"`
	Branch   string              `json:"branch"`
	BaseSHA  string              `json:"base_sha"`
	Token    string              `json:"token"`
	// PullRef is a node turn's pull request head, fetched with the tags when no branch holds the base commit.
	PullRef string `json:"pull_ref,omitempty"`
	// Apply is the second phase: it makes the change inspect found, which the runner has recorded in Record.
	Apply   bool    `json:"apply,omitempty"`
	Recover bool    `json:"recover,omitempty"` // the same attempt resumed after a restart: nothing changes
	Finish  bool    `json:"finish,omitempty"`  // apply finishes a change a crash interrupted
	Record  *Record `json:"record,omitempty"`
	// Hold says a terminal window may run in the folder: inspect decides and sets nothing aside, answering drain for a
	// folder it would quarantine, so the window ends first.
	Hold bool `json:"hold,omitempty"`
	// Terminal makes a person's project folder for their first terminal in the repo, with no task.
	Terminal bool `json:"terminal,omitempty"`
	// Added makes or checks one of the task folder's added repos' folders instead, from the person's mirror of it.
	Added *AddedTarget `json:"added,omitempty"`
	// Children says the task folder holds added repos' folders the host keeps: whatever would move or remove it
	// whole answers evacuate instead, so they go first, their work kept.
	Children bool `json:"children,omitempty"`
	// SameFiles is a same-files chat's folder, which builds with no branch, detached at the project's main branch.
	SameFiles bool `json:"same_files,omitempty"`
}

// SettleRequest is a change a restart interrupted, which settle finishes or leaves for the host's admin.
type SettleRequest struct {
	Repo   int64               `json:"repo"`
	Kind   agent.WorkspaceKind `json:"kind"`
	Task   int64               `json:"task,omitempty"`
	Record *Record             `json:"record"`
}

// SettleResponse says whether settle finished the change.
type SettleResponse struct {
	Finished bool `json:"finished"`
}

// settle finishes a change a restart interrupted, before the host reports anything, only from a state the change can
// leave, as prepare would; otherwise the folder is left as it is.
func (l layout) settle(ctx context.Context, c *AdminConfig, osUser string, owner *int, req *SettleRequest) (*SettleResponse, error) {
	rec := req.Record
	if rec == nil || rec.State != StateChanging || rec.Start == nil || rec.Target == nil || req.Repo <= 0 {
		return nil, errors.New("settle needs a changing record")
	}
	mirror := l.mirror(req.Repo)
	for _, p := range []string{mirror, filepath.Join(mirror, "worktrees")} {
		if l.realDirs(p) != nil {
			return &SettleResponse{}, nil // damaged metadata: left for the host's admin
		}
		if owner != nil && l.owned(*owner, p) != nil {
			return &SettleResponse{}, nil // someone else's: left as it is, for the host's admin
		}
	}
	if err := l.setUp(); err != nil {
		return nil, err
	}
	if err := writePrivate(filepath.Join(mirror, "config"), []byte(keptMirrorConfig(mirror)), 0o600); err != nil {
		return nil, err
	}
	f := &folder{l: l, ctx: ctx, env: l.env(c, osUser, ""), mirror: mirror, dir: l.workspace(req.Repo, req.Kind, req.Task), owner: owner, req: &PrepareRequest{Repo: req.Repo, Task: req.Task, Kind: req.Kind, Record: rec}}
	admin, err := f.validate()
	if err != nil {
		return &SettleResponse{}, nil //nolint:nilerr // no valid folder: left for the host's admin
	}
	ok, err := f.midChange(admin, rec.Start, rec.Target)
	if err != nil || !ok {
		return &SettleResponse{}, nil //nolint:nilerr // not a state the change leaves
	}
	if err := f.checkout(admin, rec.Target, true); err != nil {
		return nil, err
	}
	return &SettleResponse{Finished: true}, nil
}

// CleanupRequest is what the launcher's cleanup reads from its standard input: a workspace to remove, after saving
// its unsaved work when Save is set.
type CleanupRequest struct {
	Repo    int64               `json:"repo"`
	Kind    agent.WorkspaceKind `json:"kind"`
	Task    int64               `json:"task,omitempty"`
	Gen     int64               `json:"gen"`
	Save    bool                `json:"save,omitempty"`
	Message string              `json:"message,omitempty"` // the saved commit's
	// Mirror also removes the person's mirror of the repo, with its saved refs, and its quarantined folders, when a
	// deleted repo's last workspace goes.
	Mirror bool `json:"mirror,omitempty"`
}

// CleanupResponse says what cleanup kept: the ref its save went under, or the folder it quarantined instead.
type CleanupResponse struct {
	Saved       string   `json:"saved,omitempty"`
	Quarantined *Damaged `json:"quarantined,omitempty"`
}

// ProbeRequest names the executions whose programs probe asks about.
type ProbeRequest struct {
	Execs []string `json:"execs"`
}

// ProbeResponse says whether any of them may still run, or ended without confirming its programs gone.
type ProbeResponse struct {
	Running bool `json:"running,omitempty"`
	Killed  bool `json:"killed,omitempty"`
}

var execIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ExecHeader is the first line the launcher's exec reads from its standard input; the rest goes to the program.
type ExecHeader struct {
	Token     string `json:"token"`
	ReadToken string `json:"read_token,omitempty"`
	CloneURL  string `json:"clone_url,omitempty"` // the task's repository, whose server alone gets the tokens
	// PushRepos are the CI repositories the task's repository links to, by full name, which also get the push token;
	// the server lets it update only the task's branch there.
	PushRepos []string `json:"push_repos,omitempty"`
	// Author is the lease's, who the engine's commits name by default (see authorEnv).
	Author *agent.LeaseAuthor `json:"author,omitempty"`
	// Claude is set for a Claude Code turn, which reads none of the folder's own settings (see claudeArgs).
	Claude *ClaudeExec `json:"claude,omitzero"` // not omitempty, which drops an empty ClaudeExec
	Node   bool        `json:"node,omitempty"`  // a pipeline node's turn, which an ACP engine's Env may run differently
	// ReadOnly is a planning or review turn, which Antigravity CLI runs with its file reads alone (see antigravityTurn).
	ReadOnly bool `json:"read_only,omitempty"`
	// ModelServer is the model server the turn runs on, its key included, and Model the turn's model there.
	ModelServer *agent.LeaseModelServer `json:"model_server,omitempty"`
	Model       string                  `json:"model,omitempty"`
	// Tools are the names of the tools bridge's tools, which an engine's rules may have to name (see geminiTurn).
	Tools []string `json:"tools,omitempty"`
	// Attempt names the attempt's push-list file, which the credential helper reads PushRepos from on every call, so a
	// change to them reaches a running engine (see writePushList).
	Attempt string `json:"attempt,omitempty"`
	// Added are the task's added repos' folders inside the workspace, which Claude Code is also given.
	Added []string `json:"added,omitempty"`
	// NoRepoContext is a pull request turn's: its engine starts in an empty private folder of its own, with none of
	// the repository's instruction files, skills or settings, and reads the code only through the runner's tools.
	NoRepoContext bool `json:"no_repo_context,omitempty"`
}

// Launch is `agent-runner sandbox <op>`, which the runner starts with sudo as a person's OS user. It does only these
// operations, within the admin's config, and only as the OS user the config maps the person to:
//   - prepare makes the sandbox's directories private, fetches the person's mirror of the repository with the lease's
//     token, and inspects the turn's workspace against the runner's record of it; a second call applies the change
//     the runner recorded, keeping what an earlier attempt left;
//   - exec runs one of the admin's engines in a workspace, with the sandbox's environment and nothing of the
//     runner's, and ends it with every process it started;
//   - cleanup removes a workspace the server said to, saving its unsaved work first when asked;
//   - export writes a workspace's or mirror's work as a bundle, and remove deletes exactly one workspace, mirror or
//     quarantined folder;
//   - import puts a save the server holds into the person's mirror under its own refs, for the person the config
//     maps now;
//   - artifact-read streams a file the person's account can read, for publish_artifact;
//   - save-turn makes a same-files chat's save from its folder and writes its bundle, and saved-turn brings the folder
//     to the save the server took;
//   - terminal-server runs the person's tmux server for as long as the runner, terminal-ensure finds or makes a
//     workspace's window, terminal-window is that window's process, which tmux runs, terminal-attach carries an
//     attachment to it as terminal frames, and terminal-close ends it;
//   - engine-login runs an engine's own sign-in or sign-out, from a table of its own, on a terminal it carries as
//     terminal-attach does;
//   - review runs one of the admin's engines for a background memory review, in an empty folder of its own and with
//     no git credential;
//   - mcp runs a pipeline repository's program MCP server, found on the config's path, in an empty folder of its own,
//     with the environment its header line sets;
//   - model-server checks a model server from the person's account, as their engines would call it;
//   - bridge listens for a turn's tools bridge in a private folder of its own and carries its connections to the
//     runner, and bridge-dial is the stub the person's agent runs itself to connect to it;
//   - processes lists the account's programs holding a record's folder open, before a clear saves and removes it;
//   - app-run runs a task's app in its folder for as long as the runner, or until told to stop, and app-forget removes
//     an ended run's output and lock;
//   - preview-browser starts a preview browser in its box and hands the box's way out to the runner.
//
// With --os-user and --uid instead of --user, probe, settle, export, remove and processes act for the OS user a record
// names, which the config may no longer map: the launcher must run as exactly that account, and acts only on that
// account's own folders. prepare and exec always follow the config.
func Launch(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) (err error) {
	if len(args) > 0 && args[0] == "exec" {
		defer func() { passRefusal(err) }()
	}
	if len(args) == 0 {
		return errors.New("usage: sandbox prepare|cleanup|settle|exec|diff|probe|processes|export|import|save-turn|saved-turn|drive-put|artifact-read|remove|inventory|terminal-server|terminal-ensure|terminal-window|terminal-attach|terminal-close|engine-login|review|mcp|model-server|bridge|bridge-dial|app-run|app-forget|preview-browser [flags]")
	}
	flags := flag.NewFlagSet("sandbox "+args[0], flag.ContinueOnError)
	configPath := flags.String("config", DefaultConfigPath, "the admin's sandbox config")
	anorakUser := flags.Int64("user", 0, "the Anorak user whose OS user this is")
	dir := flags.String("dir", "", "exec: the workspace")
	execID := flags.String("exec", "", "exec: the execution, whose lock says its programs may still run; review, mcp, bridge and bridge-dial: their folder's ID")
	runnerPID := flags.Int("runner-pid", 0, "exec, engine, engine-login, review, mcp and bridge: the runner process, whose end ends the program")
	within := flags.Int("within", 0, "bridge: the process whose descendants alone may connect, the turn's engine as the runner started it")
	fromStderr := flags.Bool("stderr", false, "engine: answer the program's standard error, and drop its standard output")
	recordedUser := flags.String("os-user", "", "probe, settle, export, remove: the OS user the record names")
	recordedUID := flags.Int("uid", -1, "with --os-user: that account's UID, as the record names it")
	repo := flags.Int64("repo", 0, "terminal: the repo whose session it is")
	window := flags.String("window", "", "terminal: the window, project or t<task>")
	rows := flags.Int("rows", 0, "terminal-attach and engine-login: the terminal's rows")
	cols := flags.Int("cols", 0, "terminal-attach and engine-login: the terminal's columns")
	nowait := flags.Bool("nowait", false, "terminal-close: ask the window to end and say where it stands, without waiting")
	acpAgent := flags.String("acp-agent", "", "exec, engine, engine-login and review: the agent from the ACP list to run, installed under --acp-root")
	acpRoot := flags.String("acp-root", "", "with --acp-agent: the folder the runner installs agents from the ACP list in")
	acpDigest := flags.String("acp-digest", "", "with --acp-agent: the sha256 of its install's record, as the runner installed it")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	c, err := LoadAdminConfig(*configPath)
	if err != nil {
		return err
	}
	var osUser string
	uid := os.Getuid()
	if *recordedUser != "" {
		if *anorakUser != 0 || !agent.ValidOSUser(*recordedUser) || *recordedUID < 0 || !slices.Contains([]string{"probe", "settle", "export", "remove", "added", "inventory", "terminal-close", "processes", "app-forget", "app-output"}, args[0]) {
			return errors.New("--os-user and --uid, without --user, are only for probe, settle, export, remove, added, inventory, terminal-close, processes, app-forget and app-output")
		}
		osUser = *recordedUser
		if err := runningAsUID(c, osUser, *recordedUID); err != nil {
			return err
		}
	} else {
		if osUser, err = c.OSUser(*anorakUser); err != nil {
			return err
		}
		if err := runningAs(c, osUser); err != nil {
			return err
		}
	}
	l, err := c.sandboxOf(osUser)
	if err != nil {
		return err
	}
	if *acpAgent != "" {
		if !slices.Contains([]string{"exec", "engine", "engine-login", "review"}, args[0]) {
			return errors.New("--acp-agent is only for exec, engine, engine-login and review")
		}
		release, err := c.useACPAgent(*acpAgent, *acpRoot, *acpDigest)
		if err != nil {
			return err
		}
		defer release()
	}
	var owner *int // set for an operation acting for the OS user a record names
	if *recordedUser != "" {
		if err := l.ownTopLevel(uid); err != nil {
			return err
		}
		owner = &uid
	}
	switch args[0] {
	case "prepare":
		var req PrepareRequest
		if err := json.NewDecoder(io.LimitReader(stdin, 64*1024)).Decode(&req); err != nil {
			return fmt.Errorf("prepare reads a request: %w", err)
		}
		resp, err := l.prepare(ctx, c, osUser, &req)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(resp)
	case "cleanup":
		var req CleanupRequest
		if err := json.NewDecoder(io.LimitReader(stdin, 64*1024)).Decode(&req); err != nil {
			return fmt.Errorf("cleanup reads a request: %w", err)
		}
		resp, err := l.cleanup(ctx, c, osUser, &req)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(resp)
	case "settle":
		var req SettleRequest
		if err := json.NewDecoder(io.LimitReader(stdin, 64*1024)).Decode(&req); err != nil {
			return fmt.Errorf("settle reads a request: %w", err)
		}
		resp, err := l.settle(ctx, c, osUser, owner, &req)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(resp)
	case "exec":
		return l.exec(c, osUser, *dir, *execID, *runnerPID, flags.Args(), stdin, stdout)
	case "diff":
		var req runner.DiffRequest
		if err := json.NewDecoder(io.LimitReader(stdin, 64*1024)).Decode(&req); err != nil {
			return fmt.Errorf("diff reads a request: %w", err)
		}
		return l.diff(ctx, c, osUser, *dir, &req, stdout)
	case "engine":
		return l.engine(c, osUser, *runnerPID, *fromStderr, flags.Args(), stdout)
	case "review":
		return l.review(c, osUser, *execID, *runnerPID, flags.Args(), stdin, stdout)
	case "mcp":
		return l.mcp(c, osUser, *execID, *runnerPID, stdin, stdout)
	case "model-server":
		return modelServer(ctx, stdin, stdout)
	case "bridge":
		return l.bridge(*execID, *runnerPID, *within, stdin, stdout)
	case "bridge-dial":
		return l.bridgeDial(*execID, stdin, stdout)
	case "export":
		var req ExportRequest // its tasks make it up to a cleared manifest's size
		if err := json.NewDecoder(io.LimitReader(stdin, agent.MaxClearedManifestBytes)).Decode(&req); err != nil {
			return fmt.Errorf("export reads a request: %w", err)
		}
		return l.export(ctx, c, osUser, uid, &req, stdout)
	case "import":
		in := bufio.NewReaderSize(stdin, 64*1024)
		req, err := readImportRequest(in)
		if err != nil {
			return err
		}
		resp, err := l.importSaved(ctx, c, osUser, uid, req, in)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(resp)
	case "save-turn", "saved-turn":
		var req TurnSaveRequest
		if err := json.NewDecoder(io.LimitReader(stdin, 64*1024)).Decode(&req); err != nil {
			return fmt.Errorf("%s reads a request: %w", args[0], err)
		}
		if args[0] == "saved-turn" {
			return l.savedTurn(ctx, c, osUser, &req)
		}
		return l.saveTurn(ctx, c, osUser, &req, stdout)
	case "drive-put":
		in := bufio.NewReaderSize(stdin, 64*1024)
		req, err := readDrivePutRequest(in)
		if err != nil {
			return err
		}
		resp, err := l.drivePut(req, in)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(resp)
	case "artifact-read":
		var req ArtifactReadRequest
		if err := json.NewDecoder(io.LimitReader(stdin, 64*1024)).Decode(&req); err != nil {
			return fmt.Errorf("artifact-read reads a request: %w", err)
		}
		return l.artifactRead(ctx, &req, stdout)
	case "app-run":
		// its input stays open after the request's line, for the proofs of the app's connections
		in := bufio.NewReaderSize(stdin, 3*maxAppCommand)
		line, err := in.ReadSlice('\n')
		var req AppRunRequest
		if err == nil {
			err = json.Unmarshal(line, &req)
		}
		if err != nil {
			return fmt.Errorf("app-run reads a request: %w", err)
		}
		return l.appRun(c, osUser, *runnerPID, &req, in, stdout)
	case "preview-browser":
		// its input stays open after the request's line: its end is the host's
		in := bufio.NewReaderSize(stdin, 4096)
		line, err := in.ReadSlice('\n')
		var req previewbrowser.BoxRequest
		if err == nil {
			err = json.Unmarshal(line, &req)
		}
		if err != nil {
			return fmt.Errorf("preview-browser reads a request: %w", err)
		}
		return previewbrowser.RunBox(ctx, acpinstall.PreviewBrowserProgram(c.previewBrowserDir()), &req, in, stdout)
	case "app-forget":
		return l.appForget(*execID)
	case "app-output":
		return l.appOutput(*execID, stdout)
	case "terminal-server":
		return l.terminalServer(ctx, c, osUser, *runnerPID, bufio.NewReaderSize(stdin, maxProofLine), stdout)
	case "terminal-ensure":
		resp, err := l.terminalEnsure(ctx, c, *configPath, osUser, *anorakUser, *repo, *window, *execID, *runnerPID)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(resp)
	case "terminal-window":
		return l.terminalWindow(c, osUser, *repo, *window, *execID, *runnerPID)
	case "terminal-attach":
		return l.terminalAttach(ctx, c, osUser, *repo, *window, *execID, *rows, *cols, stdin, stdout)
	case "engine-login":
		return l.engineLogin(c, osUser, *runnerPID, flags.Args(), *rows, *cols, stdin, stdout)
	case "terminal-close":
		resp, err := l.terminalClose(ctx, c, osUser, *repo, *window, *execID, !*nowait)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(resp)
	case "inventory":
		if owner == nil {
			return errors.New("inventory is for the OS user a record names, with --os-user and --uid")
		}
		resp, err := l.inventory(ctx, c, osUser, uid)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(resp)
	case "remove":
		var req RemoveRequest
		if err := json.NewDecoder(io.LimitReader(stdin, 64*1024)).Decode(&req); err != nil {
			return fmt.Errorf("remove reads a request: %w", err)
		}
		return l.remove(uid, &req)
	case "push-list":
		var req PushListRequest
		if err := json.NewDecoder(io.LimitReader(stdin, 64*1024)).Decode(&req); err != nil {
			return fmt.Errorf("push-list reads a request: %w", err)
		}
		return l.writePushList(req.Attempt, req.Repos)
	case "added":
		var req AddedRequest
		if err := json.NewDecoder(io.LimitReader(stdin, 64*1024)).Decode(&req); err != nil {
			return fmt.Errorf("added reads a request: %w", err)
		}
		resp, err := l.added(ctx, c, osUser, owner, &req)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(resp)
	case "processes":
		if owner == nil {
			return errors.New("processes is for the OS user a record names, with --os-user and --uid")
		}
		var req RemoveRequest
		if err := json.NewDecoder(io.LimitReader(stdin, 64*1024)).Decode(&req); err != nil {
			return fmt.Errorf("processes reads a request: %w", err)
		}
		resp, err := l.processes(uid, &req, c.Mode != ModeAccount)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(resp)
	case "probe":
		var req ProbeRequest
		if err := json.NewDecoder(io.LimitReader(stdin, 64*1024)).Decode(&req); err != nil {
			return fmt.Errorf("probe reads a request: %w", err)
		}
		resp, err := l.probe(req.Execs)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(resp)
	}
	return fmt.Errorf("the sandbox has no operation %q", args[0])
}

// runningAs checks the launcher runs as osUser, which sudo -u sets, with no group but its own unless the config runs
// the account as it is.
func runningAs(c *AdminConfig, osUser string) error {
	u, err := lookupUser(osUser)
	if err != nil {
		return err
	}
	if u.Uid != strconv.Itoa(os.Getuid()) || os.Geteuid() != os.Getuid() {
		return fmt.Errorf("the launcher runs as uid %d (effective %d), not as %s", os.Getuid(), os.Geteuid(), osUser)
	}
	if c.Mode == ModeAccount {
		return nil
	}
	return checkGroups(u)
}

// runningAsUID checks the launcher runs as osUser with exactly the UID a record names, so a reused name with another
// account behind it is refused.
func runningAsUID(c *AdminConfig, osUser string, uid int) error {
	if err := runningAs(c, osUser); err != nil {
		return err
	}
	if os.Getuid() != uid {
		return fmt.Errorf("%s is uid %d now, not %d as the record names", osUser, os.Getuid(), uid)
	}
	return nil
}

// checkGroups is replaced in tests, which run as a user with whatever groups it has.
var checkGroups = onlyOwnGroup

// onlyOwnGroup refuses an OS user with groups besides its own, which would give its programs what those groups reach.
func onlyOwnGroup(u *user.User) error {
	groups, err := os.Getgroups()
	if err != nil {
		return err
	}
	for _, g := range append(groups, os.Getgid()) {
		if strconv.Itoa(g) != u.Gid {
			return fmt.Errorf("%s may have no group but its own, %s", u.Username, u.Gid)
		}
	}
	return nil
}

// private makes dir, and every directory between it and the sandbox root, belong to this user alone.
func (l layout) private(dir string) error {
	if err := l.realDirs(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for p := dir; ; p = filepath.Dir(p) {
		if err := os.Chmod(p, 0o700); err != nil {
			return err
		}
		if p == l.root {
			return nil
		}
	}
}

func writePrivate(path string, content []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (l layout) setUp() error {
	for _, dir := range l.ownDirs() {
		if err := l.private(dir); err != nil {
			return err
		}
	}
	if err := writePrivate(l.askpass(), []byte(askpassScript), 0o700); err != nil {
		return err
	}
	if err := writePrivate(l.credentialHelper(), []byte(credentialHelperScript), 0o700); err != nil {
		return err
	}
	return writePrivate(l.gitconfig(), l.gitConfigFile(), 0o600)
}

// serverRefs keep the server's tags and pull request heads a node turn fetched, apart from the branches, which
// origin's fetch prunes. They only bring the commit: a planning copy holds no work to keep.
const serverRefs = "refs/remotes/server/"

func (l layout) prepare(ctx context.Context, c *AdminConfig, osUser string, req *PrepareRequest) (*PrepareResponse, error) {
	u, err := url.Parse(req.CloneURL)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.User != nil {
		return nil, errors.New("the clone URL must be HTTPS or HTTP, without credentials")
	}
	build := req.Kind == agent.WorkspaceBuild || req.Kind == agent.WorkspaceProjectFolder
	taskless := req.Terminal && req.Kind == agent.WorkspaceProjectFolder && req.Task == 0
	if !shaRe.MatchString(req.BaseSHA) || req.Repo <= 0 || req.Task <= 0 && !taskless || !build && req.Kind != agent.WorkspacePlan || build && (req.Branch == "") != (req.SameFiles && req.Kind == agent.WorkspaceBuild) {
		return nil, errors.New("prepare needs a repository, a task, a workspace kind, a base commit, and a branch to build on")
	}
	if err := l.setUp(); err != nil {
		return nil, err
	}
	env := l.env(c, osUser, req.Token)
	mirror, dir := l.mirror(req.Repo), l.workspace(req.Repo, req.Kind, req.Task)
	if req.Added != nil {
		if req.Added.Repo <= 0 || req.Added.Repo == req.Repo || req.Children || req.Terminal {
			return nil, errors.New("an added repo's folder needs a repository other than the task's")
		}
		if dir, err = l.addedDir(req.Repo, req.Kind, req.Task, req.Added.Folder); err != nil {
			return nil, err
		}
		if err := l.realDirs(dir); err != nil {
			return nil, err
		}
		if fi, err := os.Lstat(filepath.Dir(filepath.Dir(filepath.Dir(dir)))); err != nil || !fi.IsDir() {
			return nil, errors.New("the task's folder isn't there for its added repo's")
		}
		mirror = l.mirror(req.Added.Repo)
	}
	if err := l.realDirs(mirror); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(mirror); errors.Is(err, os.ErrNotExist) {
		if err := l.git(ctx, env, l.root, "init", "--bare", "--quiet", mirror); err != nil {
			return nil, err
		}
	}
	if err := writePrivate(filepath.Join(mirror, "config"), []byte(preparedMirrorConfig(req.CloneURL)), 0o600); err != nil {
		return nil, err
	}
	// git keeps the workspaces' admin directories here, so a symlink would lead it, and quarantine, elsewhere
	if err := l.realDirs(filepath.Join(mirror, "worktrees")); err != nil {
		return nil, err
	}
	f := &folder{l: l, ctx: ctx, env: env, mirror: mirror, dir: dir, req: req}
	if req.Added != nil {
		if err := l.makeAddedDirs(f.dir); err != nil {
			return nil, err
		}
	} else if err := l.private(filepath.Dir(f.dir)); err != nil {
		return nil, err
	}
	if req.Apply {
		return f.apply()
	}
	// not into refs/heads, where a workspace may have its branch checked out
	// every token stays with the server: the sandbox's git config follows no redirect, which would hand it elsewhere
	fetch := []string{"fetch", "--quiet", "--no-tags", "--prune", "--", req.CloneURL, "+refs/heads/*:refs/remotes/origin/*"}
	if err := f.inMirror(fetch...); err != nil {
		return nil, err
	}
	if err := f.inMirror("cat-file", "-e", req.BaseSHA+"^{commit}"); err != nil && req.Kind == agent.WorkspacePlan {
		more := []string{"fetch", "--quiet", "--no-tags", "--prune", "--", req.CloneURL, "+refs/tags/*:" + serverRefs + "tags/*"}
		if agent.ValidPullRef(req.PullRef) {
			more = append(more, "+"+req.PullRef+":"+serverRefs+req.PullRef[len("refs/"):])
		}
		if err := f.inMirror(more...); err != nil {
			return nil, err
		}
	}
	if err := f.inMirror("cat-file", "-e", req.BaseSHA+"^{commit}"); err != nil {
		return nil, fmt.Errorf("the base commit is not in the repository: %w", err)
	}
	return f.inspect()
}

func (l layout) exec(c *AdminConfig, osUser, dir, execID string, runnerPID int, args []string, stdin io.Reader, stdout io.Writer) error {
	if !l.isWorkspace(dir) {
		return fmt.Errorf("%s is not a workspace of this sandbox", dir)
	}
	if err := l.realDirs(dir); err != nil {
		return err
	}
	if len(args) == 0 {
		return errors.New("exec needs an engine")
	}
	program := c.Engines[args[0]]
	if program == "" {
		return fmt.Errorf("the sandbox has no engine %q", args[0])
	}
	if runnerPID <= 0 {
		return errors.New("exec needs the runner's process ID")
	}
	if !execIDRe.MatchString(execID) {
		return errors.New("exec needs an execution ID")
	}
	in := bufio.NewReader(stdin)
	line, err := in.ReadBytes('\n')
	if err != nil {
		return fmt.Errorf("exec reads a header line: %w", err)
	}
	var header ExecHeader
	if err := json.Unmarshal(line, &header); err != nil {
		return fmt.Errorf("exec reads a header line: %w", err)
	}
	children, err := l.addedOf(dir, header.Added)
	if err != nil {
		return err
	}
	if header.Attempt != "" {
		if err := l.writePushList(header.Attempt, header.PushRepos); err != nil {
			return err
		}
	}
	env := append(l.engineEnv(c, osUser, &header), acpEnv(args[0], dir, header.Node)...)
	if header.ModelServer != nil {
		env = withModelServer(env, args[0], &header, l.home(), dir)
	}
	drive := l.driveDirOf(dir) // for docs_fetch, made before the engine starts so Claude Code can be given it
	if drive != "" {
		l.sweepDriveDirs()
		if err := l.private(drive); err != nil {
			return err
		}
	}
	if err := engineReady(args[0], env); err != nil {
		return err
	}
	cwd, codexHome, personCodex := dir, "", "" // where the program starts, and a pull request turn's Codex home
	if header.NoRepoContext {
		if args[0] != agent.EngineCodex && args[0] != agent.EngineClaude {
			return fmt.Errorf("no engine but Claude Code and Codex reviews a pull request, not %s", args[0])
		}
		own, err := l.newTurnDir(args[0], dir)
		if err != nil {
			return err
		}
		if args[0] == agent.EngineCodex {
			if env, personCodex, err = privateCodexHome(env, l.home(), own); err != nil {
				return err
			}
			codexHome = own
		}
		cwd, children, drive = own, nil, ""
	}
	if args[0] == agent.EngineGemini {
		more, err := l.geminiTurn(dir, env, &header)
		if err != nil {
			return err
		}
		args = append(args, more...)
	}
	if args[0] == agent.EngineAntigravity {
		more, done, err := l.antigravityTurn(dir, env, &header)
		if err != nil {
			return err
		}
		defer done()
		args = append(args, more...)
	}
	if header.Claude != nil && !header.NoRepoContext { // a pull request turn's Claude Code gets none of the repo's
		own, err := l.newTurnDir("claude", dir)
		if err != nil {
			return err
		}
		more, moreEnv, err := claudeArgs(dir, own, header.Claude, children, slices.Contains(args, "--strict-mcp-config"), slices.Contains(args, "--setting-sources"))
		if err != nil {
			return err
		}
		if drive != "" {
			more = append(more, "--add-dir", drive)
		}
		args, env = append(args, more...), append(env, moreEnv...)
	}
	cmd := exec.Command(program, args[1:]...)
	if _, err := exec.LookPath(cmd.Path); err != nil { // missing or not a program: said before programStarts, unlike a start that fails later
		return err
	}
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = cwd, env, stdout, os.Stderr
	// copied outside Wait, which would otherwise wait for the runner to close its end even after the program exited
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	go func() {
		_, _ = io.Copy(pipe, in)
		_ = pipe.Close()
	}()
	stop := stopSignals() // from before the execution is held until it is let go, so a stop never kills it unconfirmed
	defer signal.Stop(stop)
	release, err := l.holdExecution(execID)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintln(os.Stderr, programStarts) // the program's own writes come only after it
	code, err := superviseWith(cmd, runnerPID, superviseOpts{stop: stop})
	release() // supervise returns only once every program it started is confirmed gone
	if codexHome != "" {
		if err := keepCodexLogin(codexHome, personCodex); err != nil { // the folder stays, holding what may be the only copy of a refreshed login
			fmt.Fprintf(os.Stderr, "keep the login Codex wrote in a pull request turn's home %s: %v\n", codexHome, err)
		} else if err := os.RemoveAll(codexHome); err != nil { //nolint:gosec // the turn's own folder; what Codex kept of the pull request goes, the links but not their files
			fmt.Fprintf(os.Stderr, "remove a pull request turn's Codex home: %v\n", err)
		}
	}
	if err != nil {
		return err
	}
	if code != 0 {
		return &ExitError{Code: code}
	}
	return nil
}

// reviewTimeout bounds a background memory review's engine.
const reviewTimeout = 4 * time.Minute

func (l layout) reviewDir(id string) string { return filepath.Join(l.root, "reviews", id) }

// sweepReviews removes the folders of reviews that can no longer run, left by a launcher that was killed.
func (l layout) sweepReviews() {
	entries, err := os.ReadDir(filepath.Join(l.root, "reviews"))
	if err != nil {
		return
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && execIDRe.MatchString(e.Name()) && time.Since(info.ModTime()) > 2*reviewTimeout {
			if err := os.RemoveAll(filepath.Join(l.root, "reviews", e.Name())); err != nil {
				fmt.Fprintf(os.Stderr, "remove a stale review's folder: %v\n", err)
			}
		}
	}
}

// review runs one of the admin's engines for a background memory review: in a new, empty, private folder under the
// sandbox's own, which it removes after, with the engine's environment and no git credential, its standard input and
// output the runner's. It ends, with whatever it started, after reviewTimeout or when the runner goes.
func (l layout) review(c *AdminConfig, osUser, id string, runnerPID int, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("review needs an engine")
	}
	program := c.Engines[args[0]]
	switch {
	case program == "":
		return fmt.Errorf("the sandbox has no engine %q", args[0])
	case runnerPID <= 0:
		return errors.New("review needs the runner's process ID")
	case !execIDRe.MatchString(id):
		return errors.New("review needs a review ID")
	}
	if err := l.setUp(); err != nil {
		return err
	}
	dir := l.reviewDir(id)
	if err := l.private(filepath.Dir(dir)); err != nil {
		return err
	}
	l.sweepReviews()
	if err := os.Mkdir(dir, 0o700); err != nil { // never one that's there already
		return err
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintf(os.Stderr, "remove the review's folder: %v\n", err) // the next review sweeps it
		}
	}()
	cmd := exec.Command(program, args[1:]...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, append(l.engineEnv(c, osUser, &ExecHeader{}), acpEnv(args[0], "", false)...), stdout, os.Stderr
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	go func() {
		_, _ = io.Copy(pipe, stdin)
		_ = pipe.Close()
	}()
	stop := stopSignals()
	defer signal.Stop(stop)
	timeout := time.AfterFunc(reviewTimeout, func() { stop <- os.Interrupt })
	defer timeout.Stop()
	code, err := superviseWith(cmd, runnerPID, superviseOpts{stop: stop})
	if err != nil {
		return err
	}
	if code != 0 {
		return &ExitError{Code: code}
	}
	return nil
}

// engineTimeout bounds an engine check, and engineOutput how much of its output the launcher keeps.
const (
	engineTimeout = 30 * time.Second
	engineOutput  = 64 * 1024
)

// engine runs an engine's program as the OS user outside any workspace, for a short check such as whether the person
// is signed in to it: in their home, with the engine's environment but no git credential. With no arguments, for an
// engine whose sign-in is a file, it answers fileStatus instead, running nothing. Its standard output, its
// first engineOutput bytes, is the launcher's; its standard error is dropped, as it may name the account, unless
// fromStderr asks for it instead, for a program that answers there. A program that fails has the first line of its
// standard error passed on, after programSaid on the launcher's, for the runner to clean up and show only the person
// it ran for. It ends,
// with whatever it started, after engineTimeout. The output goes through a pipe of the launcher's own, which exec
// doesn't wait on, so a process the program left behind holding it never keeps the launcher waiting: the wait ends
// with the program, and what it left behind is ended after.
func (l layout) engine(c *AdminConfig, osUser string, runnerPID int, fromStderr bool, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("engine needs an engine")
	}
	program := c.Engines[args[0]]
	if program == "" {
		return fmt.Errorf("the sandbox has no engine %q", args[0])
	}
	if runnerPID <= 0 {
		return errors.New("engine needs the runner's process ID")
	}
	if err := l.setUp(); err != nil { // a home of the sandbox's own, before any workspace made it
		return err
	}
	if err := cpuReady(args[0]); err != nil {
		return err
	}
	env := append(l.engineEnv(c, osUser, &ExecHeader{}), acpEnv(args[0], "", false)...)
	if e, _ := agent.EngineByName(args[0]); len(args) == 1 && e.ACP != nil && e.ACP.Status.File != "" {
		status, err := fileStatus(e, env)
		if err != nil {
			return err
		}
		_, err = io.WriteString(stdout, status)
		return err
	}
	out, err := newPipeHead(engineOutput)
	if err != nil {
		return err
	}
	defer out.close()
	said := out
	cmd := exec.Command(program, args[1:]...)
	cmd.Dir, cmd.Env = l.home(), env
	if fromStderr {
		cmd.Stderr = out.w
	} else {
		if said, err = newPipeHead(4 * 1024); err != nil {
			return err
		}
		defer said.close()
		cmd.Stdout, cmd.Stderr = out.w, said.w
	}
	stop := stopSignals()
	defer signal.Stop(stop)
	timeout := time.AfterFunc(engineTimeout, func() { stop <- os.Interrupt })
	defer timeout.Stop()
	code, err := superviseWith(cmd, runnerPID, superviseOpts{stop: stop})
	if cantStart(err) {
		err = fmt.Errorf("%w: %w", errProgramMissing, err)
	}
	out.finish()
	said.finish()
	if err != nil {
		return err
	}
	if _, err := stdout.Write(out.buf.Bytes()); err != nil {
		return err
	}
	if code != 0 {
		if line := firstLine(said.buf.String()); line != "" {
			_, _ = fmt.Fprintf(os.Stderr, "%s%s\n", programSaid, line)
		}
		return &ExitError{Code: code}
	}
	return nil
}

// programSaid starts the launcher's line passing on what a program it ran for a check said why it failed.
const programSaid = "anorak-program-said: "

// exec's own lines for the runner, which shows a turn's person why their agent didn't start: launcherRefused says why it
// refused, and counts only before programStarts, as only the launcher writes on its standard error until then.
const (
	programStarts   = "anorak-program-starts"
	launcherRefused = "anorak-refused: "
)

// passRefusal writes why exec refused on a line of its own, an error the program's exit status isn't.
func passRefusal(err error) {
	if _, exited := errors.AsType[*ExitError](err); err != nil && !exited {
		_, _ = fmt.Fprintf(os.Stderr, "%s%s\n", launcherRefused, firstLine(err.Error()))
	}
}

// firstLine is the first line of s with anything in it, at most 512 bytes of it.
func firstLine(s string) string {
	for l := range strings.Lines(s) {
		if l = strings.TrimSpace(strings.ReplaceAll(l, "\r", " ")); l != "" {
			return strings.ToValidUTF8(l[:min(len(l), 512)], "")
		}
	}
	return ""
}

// pipeHead is a pipe whose reader keeps the head of what comes and reads all of it, so the writer never blocks on a
// full pipe. Its reads go through the launcher's own pipe, which exec doesn't wait on.
type pipeHead struct {
	r, w    *os.File
	buf     *headBuffer
	drained chan struct{}
}

func newPipeHead(n int) (*pipeHead, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	p := &pipeHead{r: r, w: w, buf: &headBuffer{n: n}, drained: make(chan struct{})}
	go func() {
		defer close(p.drained)
		_, _ = io.Copy(p.buf, r)
	}()
	return p, nil
}

// finish closes the writing end, once supervision ended what the program left, and waits for what came.
func (p *pipeHead) finish() {
	_ = p.w.Close()
	select {
	case <-p.drained:
	case <-time.After(time.Second): // something holds it anyway: what came is enough
		_ = p.r.Close()
		<-p.drained
	}
}

func (p *pipeHead) close() {
	_ = p.r.Close()
	_ = p.w.Close()
}

// errProgramMissing is an engine's program that can't start, which the launcher says on its own standard error, where
// nothing of the program's goes.
var errProgramMissing = errors.New("the engine's program can't start")

// headBuffer keeps the first n bytes written to it, and takes the rest without keeping it. It has only Write, so
// io.Copy can't bypass the bound through a ReadFrom.
type headBuffer struct {
	buf bytes.Buffer
	n   int
}

func (b *headBuffer) Write(p []byte) (int, error) {
	if room := b.n - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *headBuffer) Bytes() []byte { return b.buf.Bytes() }

func (b *headBuffer) String() string { return b.buf.String() }

// ExitError is a program's exit status, which the launcher exits with.
type ExitError struct{ Code int }

func (e *ExitError) Error() string { return "exit status " + strconv.Itoa(e.Code) }

// cleanup removes a workspace. A save first validates the folder, as prepare does, and quarantines one that fails
// rather than read it; a save that fails leaves the folder where it is.
func (l layout) cleanup(ctx context.Context, c *AdminConfig, osUser string, req *CleanupRequest) (*CleanupResponse, error) {
	project := req.Kind == agent.WorkspaceProjectFolder
	if req.Repo <= 0 || req.Gen <= 0 || project != (req.Task == 0) || !project && req.Kind != agent.WorkspaceBuild && req.Kind != agent.WorkspacePlan {
		return nil, errors.New("cleanup needs a repository, a workspace and its generation")
	}
	if err := l.setUp(); err != nil {
		return nil, err
	}
	dir, mirror := l.workspace(req.Repo, req.Kind, req.Task), l.mirror(req.Repo)
	for _, p := range []string{filepath.Dir(dir), mirror, filepath.Join(mirror, "worktrees")} {
		if err := l.realDirs(p); err != nil {
			return nil, err
		}
	}
	damaged := filepath.Join(l.root, "worktrees", ".damaged")
	if err := l.realDirs(damaged); err != nil {
		return nil, err
	}
	resp := &CleanupResponse{}
	if _, err := os.Lstat(dir); err != nil && req.Save {
		// an earlier try quarantined the folder, and a crash kept the runner from recording it
		if path := l.damagedPath(req.Repo, dir, req.Gen); path != "" {
			if _, err := os.Lstat(path); err == nil {
				resp.Quarantined = &Damaged{Gen: req.Gen, Path: path}
			}
		}
	}
	if _, err := os.Lstat(dir); err == nil && req.Save {
		if err := writePrivate(filepath.Join(mirror, "config"), []byte(keptMirrorConfig(mirror)), 0o600); err != nil {
			return nil, err
		}
		f := &folder{l: l, ctx: ctx, env: l.env(c, osUser, ""), mirror: mirror, dir: dir, req: &PrepareRequest{Repo: req.Repo, Task: req.Task, Kind: req.Kind}}
		admin, err := f.validate()
		if err != nil {
			resp.Quarantined, err = f.quarantine(req.Gen)
			return resp, err
		}
		pos, err := f.position(admin)
		if err != nil {
			return nil, err
		}
		unsaved, err := f.unsaved(admin, pos)
		if err != nil {
			return nil, err
		}
		if unsaved {
			if resp.Saved, err = f.save(admin, req.Message); err != nil {
				return nil, err
			}
		}
	}
	if err := l.removeDriveOf(dir); err != nil {
		return nil, err
	}
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	if req.Mirror {
		if err := os.RemoveAll(mirror); err != nil {
			return nil, err
		}
		quarantined, err := filepath.Glob(filepath.Join(damaged, strconv.FormatInt(req.Repo, 10)+"-*"))
		if err != nil {
			return nil, err
		}
		for _, d := range quarantined {
			if err := os.RemoveAll(d); err != nil {
				return nil, err
			}
		}
	}
	return resp, nil
}
