// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package sandbox is the agent runner's Unix-user sandbox: each person's turns run as an OS user of their own, in a
// home, mirrors and worktrees only that user can reach, through a launcher the runner starts with sudo. The OS user
// is the boundary; one person's concurrent tasks are not kept apart from each other.
package sandbox

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner/acpinstall"
	"gitea.dev/modules/json"
)

// errNotOwned is a path that isn't the account's own, for an operation acting for the OS user a record names: it is
// left as it is, never quarantined or changed.
var errNotOwned = errors.New("not the account's own")

// DefaultConfigPath is where the runner and the launcher read the admin's config unless told otherwise.
const DefaultConfigPath = "/etc/anorak/agent-runner-sandbox.json"

// AdminConfig is the host admin's say over the sandbox. It is in a file only root can change, so neither the runner
// nor an agent can widen it: which OS user each person runs as, where their sandboxes are, which engines exist and
// the PATH they get.
type AdminConfig struct {
	// Mode ModeAccount runs the one person the config maps as their OS account as it is, the way the built-in agent
	// host runs agents. Without it, each person's OS user has a
	// sandbox of its own under Root, and no group but its own.
	Mode    string            `json:"mode,omitempty"`
	Users   map[string]string `json:"users"`   // Anorak user ID → OS user
	Root    string            `json:"root"`    // the OS user's sandbox is Root/<OS user>; unused in ModeAccount
	Engines map[string]string `json:"engines"` // engine name → absolute path of its program
	Path    string            `json:"path"`
	// Tmux is the absolute path of tmux, 3.2 or later, which people's terminals run in; without it there are none.
	Tmux string `json:"tmux,omitempty"`
	// EngineEnv is, in ModeAccount, where the account keeps its engines' config when its login shell says so rather
	// than their defaults: the engines' Homes variables, such as CODEX_HOME, absolute. The engines' sign-ins in the terminal use
	// them.
	EngineEnv map[string]string `json:"engine_env,omitempty"`
	// ACPAgents lets the host run the agents from the ACP list the site's admins allowed, which the runner downloads,
	// checks and installs.
	ACPAgents bool `json:"acp_agents,omitempty"`
	// Previews lets the host run tasks' apps between turns, for the driver's Preview (decision F of
	// issue 1305), at most PreviewMaxApps of them at once, 16 when unset.
	Previews       bool `json:"previews,omitempty"`
	PreviewMaxApps int  `json:"preview_max_apps,omitempty"`
	// PreviewMaxPictures is how many pictures of apps the host's preview browsers show at once, 8 when unset
	// (docs/anorak/agents.md, "The preview browser"); PreviewBrowser is the folder `agent-runner preview-browser-setup`
	// filled, acpinstall.DefaultPreviewBrowserDir when unset.
	PreviewMaxPictures int    `json:"preview_max_pictures,omitempty"`
	PreviewBrowser     string `json:"preview_browser,omitempty"`

	accountHome string // ModeAccount: the account's home, from the system's user database
}

// engineEnvKeys are the variables EngineEnv may set, in the engines' order.
func engineEnvKeys() []string {
	var keys []string
	for _, e := range agent.Engines() {
		for _, h := range e.Homes {
			keys = append(keys, h.Env)
		}
	}
	return keys
}

// ModeAccount runs agents as the account, with its home, groups, tools and logins, and Anorak's folders in ~/.anorak.
// The account is trusted with all of it, as the person's own programs are.
const ModeAccount = "account"

// filesystem is a folder on the filesystem the sandboxes are on, which exists before any sandbox does.
func (c *AdminConfig) filesystem() string {
	if c.Mode == ModeAccount {
		return c.accountHome
	}
	return c.Root
}

// trustConfig is replaced in tests, which can't make root own a file.
var trustConfig = rootOwned

// LoadAdminConfig reads the admin's config, refusing one that anyone but root could have changed.
func LoadAdminConfig(path string) (*AdminConfig, error) {
	if err := trustConfig(path); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c AdminConfig
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	switch c.Mode {
	case "":
		if !filepath.IsAbs(c.Root) || filepath.Clean(c.Root) != c.Root || c.Root == "/" {
			return nil, fmt.Errorf("%s: root must be an absolute, clean directory", path)
		}
	case ModeAccount:
		if len(c.Users) != 1 {
			return nil, fmt.Errorf("%s: the account mode maps exactly one person", path)
		}
	default:
		return nil, fmt.Errorf("%s: unknown mode %q", path, c.Mode)
	}
	byOSUser := map[string]string{}
	for id, user := range c.Users {
		if n, err := strconv.ParseInt(id, 10, 64); err != nil || n <= 0 || !agent.ValidOSUser(user) {
			return nil, fmt.Errorf("%s: users maps Anorak user IDs to OS user names", path)
		}
		if other, taken := byOSUser[user]; taken {
			return nil, fmt.Errorf("%s: Anorak users %s and %s can't share the OS user %s", path, min(id, other), max(id, other), user)
		}
		byOSUser[user] = id
	}
	for name, program := range c.Engines {
		if !filepath.IsAbs(program) || filepath.Clean(program) != program {
			return nil, fmt.Errorf("%s: engine %s needs an absolute program path", path, name)
		}
	}
	if c.Tmux != "" && (!filepath.IsAbs(c.Tmux) || filepath.Clean(c.Tmux) != c.Tmux) {
		return nil, fmt.Errorf("%s: tmux needs an absolute program path", path)
	}
	keys := engineEnvKeys()
	for key, dir := range c.EngineEnv {
		if c.Mode != ModeAccount || !slices.Contains(keys, key) || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
			return nil, fmt.Errorf("%s: engine_env takes only %s and %s, as absolute directories, in the account mode", path,
				strings.Join(keys[:len(keys)-1], ", "), keys[len(keys)-1])
		}
	}
	if c.PreviewMaxApps < 0 || c.PreviewMaxApps > maxPreviewApps {
		return nil, fmt.Errorf("%s: preview_max_apps is 1 to %d", path, maxPreviewApps)
	}
	if c.PreviewMaxPictures < 0 || c.PreviewMaxPictures > agent.MaxPicturesOnHost {
		return nil, fmt.Errorf("%s: preview_max_pictures is 1 to %d", path, agent.MaxPicturesOnHost)
	}
	if c.PreviewBrowser != "" && (!filepath.IsAbs(c.PreviewBrowser) || filepath.Clean(c.PreviewBrowser) != c.PreviewBrowser) {
		return nil, fmt.Errorf("%s: preview_browser is an absolute folder", path)
	}
	if c.Path == "" {
		c.Path = defaultPath()
	}
	if c.Mode == ModeAccount {
		for _, osUser := range c.Users {
			u, err := lookupUser(osUser)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
			if u.Uid == "0" || !filepath.IsAbs(u.HomeDir) || filepath.Clean(u.HomeDir) != u.HomeDir || u.HomeDir == "/" {
				return nil, fmt.Errorf("%s: the account mode needs an account other than root, with a home of its own", path)
			}
			c.accountHome = u.HomeDir
		}
	}
	return &c, nil
}

const (
	maxPreviewApps     = 64
	defaultPreviewApps = 16
)

// maxApps is how many apps the host runs at once.
func (c *AdminConfig) maxApps() int { return cmp.Or(c.PreviewMaxApps, defaultPreviewApps) }

// previewBrowserDir is where the host looks for its preview browser.
func (c *AdminConfig) previewBrowserDir() string {
	return cmp.Or(c.PreviewBrowser, acpinstall.DefaultPreviewBrowserDir)
}

// OSUser is the OS user a person's turns run as.
func (c *AdminConfig) OSUser(anorakUser int64) (string, error) {
	user := c.Users[strconv.FormatInt(anorakUser, 10)]
	if user == "" {
		return "", fmt.Errorf("the sandbox has no OS user for Anorak user %d", anorakUser)
	}
	return user, nil
}

// layout is one OS user's sandbox. Every directory in it belongs to that user alone. In ModeAccount its root is
// ~/.anorak and its home the account's own, which the sandbox never changes.
type layout struct {
	root, homeDir string
	account       bool
}

func (c *AdminConfig) layout(osUser string) layout {
	if c.Mode == ModeAccount {
		return accountLayout(c.accountHome)
	}
	root := filepath.Join(c.Root, osUser)
	return layout{root: root, homeDir: filepath.Join(root, "home")}
}

func accountLayout(home string) layout {
	return layout{root: filepath.Join(home, ".anorak"), homeDir: home, account: true}
}

// sandboxOf is osUser's sandbox. In ModeAccount the home comes from the system's user database, also for an account
// the config no longer maps that a record names, whose own ~/.anorak its folders are in.
func (c *AdminConfig) sandboxOf(osUser string) (layout, error) {
	if c.Mode != ModeAccount || slices.Contains(slices.Collect(maps.Values(c.Users)), osUser) {
		return c.layout(osUser), nil
	}
	u, err := lookupUser(osUser)
	if err != nil {
		return layout{}, err
	}
	if !filepath.IsAbs(u.HomeDir) || filepath.Clean(u.HomeDir) != u.HomeDir || u.HomeDir == "/" {
		return layout{}, fmt.Errorf("%s has no home of its own", osUser)
	}
	return accountLayout(u.HomeDir), nil
}

// layoutID names where the sandbox puts people's folders, which the host's records don't name: they follow from it.
func (c *AdminConfig) layoutID() string {
	if c.Mode == ModeAccount {
		return ModeAccount
	}
	return "root " + c.Root
}

func (l layout) home() string    { return l.homeDir }
func (l layout) askpass() string { return filepath.Join(l.root, "run", "askpass") }

// gitconfig is the git config of what the sandbox runs itself; in ModeAccount it is Anorak's, beside the account's own.
func (l layout) gitconfig() string {
	if l.account {
		return filepath.Join(l.root, "gitconfig")
	}
	return filepath.Join(l.homeDir, ".gitconfig")
}

// ownDirs are the sandbox's directories the launcher makes and keeps private: never the account's home in ModeAccount.
func (l layout) ownDirs() []string {
	dirs := []string{filepath.Dir(l.askpass()), filepath.Dir(l.mirror(0)), filepath.Join(l.root, "worktrees")}
	if !l.account {
		dirs = append([]string{l.home()}, dirs...)
	}
	return dirs
}

func (l layout) mirror(repo int64) string {
	return filepath.Join(l.root, "mirrors", strconv.FormatInt(repo, 10)+".git")
}

// workspace is the folder of a kind of workspace: a task's build folder, its planning copy, or the project folder.
func (l layout) workspace(repo int64, kind agent.WorkspaceKind, task int64) string {
	name := strconv.FormatInt(task, 10)
	switch kind {
	case agent.WorkspacePlan:
		name = "plan-" + name
	case agent.WorkspaceProjectFolder:
		name = "project"
	}
	return filepath.Join(l.root, "worktrees", strconv.FormatInt(repo, 10), name)
}

// isWorkspace reports whether dir is a workspace of this sandbox, as prepare names them.
func (l layout) isWorkspace(dir string) bool {
	repo, name, ok := strings.Cut(strings.TrimPrefix(dir, filepath.Join(l.root, "worktrees")+"/"), "/")
	r, err := strconv.ParseInt(repo, 10, 64)
	if !ok || err != nil || r <= 0 {
		return false
	}
	if name == "project" {
		return l.workspace(r, agent.WorkspaceProjectFolder, 0) == dir
	}
	kind := agent.WorkspaceBuild
	if rest, isPlan := strings.CutPrefix(name, "plan-"); isPlan {
		kind, name = agent.WorkspacePlan, rest
	}
	t, err := strconv.ParseInt(name, 10, 64)
	return err == nil && t > 0 && l.workspace(r, kind, t) == dir
}

// realDirs refuses path when it, or a directory between it and the sandbox root, is a symlink or no directory, so the
// launcher acts on the sandbox's own directories only. What doesn't exist yet the launcher makes.
func (l layout) realDirs(path string) error {
	rel, err := filepath.Rel(l.root, path)
	if err != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, "../") {
		return fmt.Errorf("%s is not in the sandbox", path)
	}
	p := l.root
	for _, part := range append([]string{"."}, strings.Split(rel, "/")...) {
		p = filepath.Join(p, part)
		fi, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !fi.IsDir() {
			return fmt.Errorf("%s is not a directory of the sandbox", p)
		}
	}
	return nil
}

// defaultPath is the programs' path when the config names none; macOS keeps Homebrew's in /opt/homebrew/bin
func defaultPath() string {
	if runtime.GOOS == "darwin" {
		return "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"
	}
	return "/usr/local/bin:/usr/bin:/bin"
}

// utf8Env gives programs UTF-8 text with C's messages and order; macOS has no C.UTF-8 locale, only a UTF-8 LC_CTYPE
func utf8Env() string {
	if runtime.GOOS == "darwin" {
		return "LC_CTYPE=UTF-8"
	}
	return "LANG=C.UTF-8"
}
