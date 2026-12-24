// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"gitea.dev/modules/json"
)

// ExtensionACPAgents is a host whose owner lets it run agents from the ACP list
//: only such a host is sent the pinned ones.
const ExtensionACPAgents = ExtensionCapabilityPrefix + "acp-agents"

// Bounds of the agents admins pin.
const (
	MaxACPAgents  = 24
	MaxACPLock    = 4 * 1024 * 1024
	maxACPArgs    = 32
	maxACPArgSize = 4 * 1024
)

// An ACPAgent's Kind: how its files come.
const (
	ACPBinary = "binary" // a download per kind of machine
	ACPNpm    = "npm"
	ACPPyPI   = "pypi"
)

// Where an ACPDownload's checksum came from.
const (
	SourceList  = "list"
	SourceAdmin = "admin" // pasted from the maker's release page
)

// ACPBuiltins are the ACP list's ids of agents Anorak runs as engines of its own, with settings it checked, so the list
// can't add them a second time, each with its engine's name; empty for one Anorak has no engine for.
var ACPBuiltins = map[string]string{
	"claude-acp": EngineClaude, "codex-acp": EngineCodex, "opencode": EngineOpenCode, "opencode-v2": EngineOpenCode, "gemini": EngineGemini,
	"github-copilot-cli": "", "antigravity-acp": EngineAntigravity,
}

// ACPAgent is an agent from the ACP list as a site admin allowed it: one version, with the checksum of every file a host
// runs of it. Its ID, the list's, is also its engine's name.
type ACPAgent struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Version  string `json:"version"`
	Revision int64  `json:"revision"` // grows with each Update and Try again, so hosts install again
	Kind     string `json:"kind"`
	// Downloads are a binary agent's, by the list's name for a kind of machine, such as linux-x86_64.
	Downloads map[string]ACPDownload `json:"downloads,omitzero"`
	Package   *ACPPackage            `json:"package,omitzero"` // an npm or PyPI agent's
	// SignIn are the arguments of its own sign-in command after its program's name; none when people sign in from the
	// Terminal themselves.
	SignIn []string `json:"sign_in,omitzero"`
	Mode   string   `json:"mode,omitzero"` // the session mode turns start in, as the admin picked; empty keeps the agent's own
}

// ACPDownload is one kind of machine's download.
type ACPDownload struct {
	URL    string   `json:"url"`
	SHA256 string   `json:"sha256"`
	Source string   `json:"source"`
	Cmd    string   `json:"cmd"` // the program, inside the download
	Args   []string `json:"args,omitzero"`
	Env    []EnvVar `json:"env,omitzero"`
}

// ACPPackage is an npm or PyPI agent: its package, and Lock, the whole set of packages it needs with each one's
// checksum, as written down when it was added (an npm package-lock.json, or hashed requirements for uv).
type ACPPackage struct {
	Name    string   `json:"name"`
	Version string   `json:"version"`
	Bin     string   `json:"bin"` // the program the package installs
	Args    []string `json:"args,omitzero"`
	Env     []EnvVar `json:"env,omitzero"`
	Lock    string   `json:"lock"`
}

// EnvVar is one variable of an agent's environment.
type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

var (
	acpIDRe      = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	acpVersionRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.+-]+)?$`)
	acpPlatforms = []string{"linux-x86_64", "linux-aarch64", "linux-x86_64-musl", "linux-aarch64-musl", "darwin-x86_64", "darwin-aarch64"}
	envNameRe    = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)
	sha256Re     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	binRe        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// envDenied are variables an agent's environment can't set: the sandbox's own, and those that change what runs.
var envDenied = []string{"PATH", "HOME", "USER", "LOGNAME", "SHELL", "TMPDIR", "NODE_OPTIONS", "NODE_PATH"}

var envDeniedPrefix = []string{"LD_", "DYLD_", "NPM_CONFIG_", "PYTHON", "UV_", "GIT_", "SSH_", "ANORAK"}

func isBuiltin(id string) bool {
	_, ok := ACPBuiltins[id]
	return ok
}

// ValidACPID reports whether id is the form of an ACP list id Anorak takes.
func ValidACPID(id string) bool { return acpIDRe.MatchString(id) }

// ACPPlatforms are the kinds of machine a host can be, in the list's names.
func ACPPlatforms() []string { return slices.Clone(acpPlatforms) }

// Validate checks a pin before it is stored or run.
func (a *ACPAgent) Validate() error { return a.validate(false) }

// ValidateCandidate checks a pin an admin's check is about to run, whose package set the check works out.
func (a *ACPAgent) ValidateCandidate() error { return a.validate(true) }

func (a *ACPAgent) validate(candidate bool) error {
	if !acpIDRe.MatchString(a.ID) || isBuiltin(a.ID) || slices.ContainsFunc(engines, func(e Engine) bool { return e.Name == a.ID }) {
		return fmt.Errorf("%q isn't an id Anorak takes from the ACP list", a.ID)
	}
	if a.Name == "" || len(a.Name) > 64 || !utf8.ValidString(a.Name) || strings.ContainsFunc(a.Name, unicode.IsControl) {
		return errors.New("an agent needs a name of at most 64 bytes")
	}
	if !acpVersionRe.MatchString(a.Version) || len(a.Version) > 64 {
		return fmt.Errorf("%q isn't a version", a.Version)
	}
	if a.Revision < 1 {
		return errors.New("an agent's revision starts at 1")
	}
	if err := validArgs(a.SignIn); err != nil {
		return fmt.Errorf("sign-in: %w", err)
	}
	if len(a.Mode) > 128 || strings.ContainsFunc(a.Mode, unicode.IsControl) {
		return errors.New("a mode is at most 128 bytes")
	}
	switch a.Kind {
	case ACPBinary:
		if a.Package != nil || len(a.Downloads) == 0 {
			return errors.New("a binary agent has downloads only")
		}
		for p, d := range a.Downloads {
			if !slices.Contains(acpPlatforms, p) {
				return fmt.Errorf("%q isn't a kind of machine Anorak runs agents on", p)
			}
			if err := d.validate(); err != nil {
				return fmt.Errorf("%s: %w", p, err)
			}
		}
	case ACPNpm, ACPPyPI:
		if a.Package == nil || len(a.Downloads) > 0 {
			return errors.New("a package agent has a package only")
		}
		return a.Package.validate(candidate)
	default:
		return fmt.Errorf("%q isn't a kind of agent", a.Kind)
	}
	return nil
}

func (d *ACPDownload) validate() error {
	if u, err := url.Parse(d.URL); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || len(d.URL) > 2048 {
		return errors.New("a download is an https address")
	}
	if !sha256Re.MatchString(d.SHA256) {
		return errors.New("a download needs a sha256 in lowercase hex")
	}
	if d.Source != SourceList && d.Source != SourceAdmin {
		return errors.New("a checksum comes from the list or an admin")
	}
	if !ValidACPCmd(d.Cmd) {
		return fmt.Errorf("%q isn't a program inside the download", d.Cmd)
	}
	if err := validArgs(d.Args); err != nil {
		return err
	}
	return validEnv(d.Env)
}

func (p *ACPPackage) validate(candidate bool) error {
	if p.Name == "" || len(p.Name) > 214 || strings.ContainsAny(p.Name, " \t\n\\") || strings.HasPrefix(p.Name, "-") {
		return errors.New("a package needs a name")
	}
	if !acpVersionRe.MatchString(p.Version) {
		return fmt.Errorf("%q isn't a version", p.Version)
	}
	if candidate && p.Bin == "" && p.Lock == "" { // the check works both out
		return errors.Join(validArgs(p.Args), validEnv(p.Env))
	}
	if !binRe.MatchString(p.Bin) {
		return fmt.Errorf("%q isn't a program name", p.Bin)
	}
	if p.Lock == "" || len(p.Lock) > MaxACPLock || !utf8.ValidString(p.Lock) {
		return fmt.Errorf("a package needs its set of packages, at most %d bytes", MaxACPLock)
	}
	if err := validArgs(p.Args); err != nil {
		return err
	}
	return validEnv(p.Env)
}

// ValidACPCmd reports whether cmd names a program inside a download: relative, without "..".
func ValidACPCmd(cmd string) bool {
	c := path.Clean(strings.TrimPrefix(cmd, "./"))
	return cmd != "" && len(cmd) <= 256 && !path.IsAbs(cmd) && !strings.ContainsAny(cmd, "\\\x00") && c != "." && c != ".." && !strings.HasPrefix(c, "../")
}

func validArgs(args []string) error {
	if len(args) > maxACPArgs {
		return fmt.Errorf("at most %d arguments", maxACPArgs)
	}
	for _, a := range args {
		if len(a) > maxACPArgSize || !utf8.ValidString(a) || strings.ContainsRune(a, 0) {
			return fmt.Errorf("an argument is at most %d bytes", maxACPArgSize)
		}
	}
	return nil
}

func validEnv(env []EnvVar) error {
	if len(env) > maxACPArgs {
		return fmt.Errorf("at most %d variables", maxACPArgs)
	}
	for i, v := range env {
		if !envNameRe.MatchString(v.Name) || slices.Contains(envDenied, v.Name) || slices.ContainsFunc(envDeniedPrefix, func(p string) bool { return strings.HasPrefix(v.Name, p) }) {
			return fmt.Errorf("an agent can't set %q", v.Name)
		}
		if slices.ContainsFunc(env[:i], func(o EnvVar) bool { return o.Name == v.Name }) {
			return fmt.Errorf("%s is set twice", v.Name)
		}
		if len(v.Value) > maxACPArgSize || strings.ContainsRune(v.Value, 0) {
			return fmt.Errorf("%s is longer than %d bytes", v.Name, maxACPArgSize)
		}
	}
	return nil
}

// ValidateACPAgents checks a set of pins: each valid, ids unique, at most MaxACPAgents.
func ValidateACPAgents(pins []ACPAgent) error {
	if len(pins) > MaxACPAgents {
		return fmt.Errorf("at most %d agents from the ACP list", MaxACPAgents)
	}
	for i := range pins {
		if err := pins[i].Validate(); err != nil {
			return err
		}
		if slices.ContainsFunc(pins[:i], func(o ACPAgent) bool { return o.ID == pins[i].ID }) {
			return fmt.Errorf("%s is pinned twice", pins[i].ID)
		}
	}
	return nil
}

// ACPAgentsDigest names a set of pins: the sha256 of their JSON in id order, the same for the same pins everywhere;
// empty for none.
func ACPAgentsDigest(pins []ACPAgent) string {
	if len(pins) == 0 {
		return ""
	}
	sorted := slices.Clone(pins)
	slices.SortFunc(sorted, func(a, b ACPAgent) int { return cmp.Compare(a.ID, b.ID) })
	b, err := json.MarshalDeterministic(sorted) // a map keyed by platform, whose keys only this sorts
	if err != nil {
		return ""
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Args are the agent's arguments that serve ACP, on a host of that platform; ok is false when it has no download for it.
func (a *ACPAgent) Args(platform string) (args []string, ok bool) {
	if a.Package != nil {
		return slices.Clone(a.Package.Args), true
	}
	d, ok := a.Downloads[platform]
	return slices.Clone(d.Args), ok
}

// Env is the agent's own environment, on a host of that platform.
func (a *ACPAgent) Env(platform string) []string {
	vars := a.Downloads[platform].Env
	if a.Package != nil {
		vars = a.Package.Env
	}
	out := make([]string, 0, len(vars))
	for _, v := range vars {
		out = append(out, v.Name+"="+v.Value)
	}
	return out
}

// Engine is the pin as an engine on a host of that platform: Work turns with Anorak's tools and approvals, nothing Anorak
// hasn't checked for it (no planning, reviews, nodes, effort or resume), its connection told by whether it opens a session.
func (a *ACPAgent) Engine(platform string) Engine {
	args, _ := a.Args(platform)
	env := a.Env(platform)
	letter, _ := utf8.DecodeRuneInString(a.Name)
	e := Engine{
		Name: a.ID, Display: a.Name, Letter: string(letter), FromList: true,
		ACP: &ACP{Args: args, Status: SignInStatus{Session: true}, Env: func(string, bool) []string { return slices.Clone(env) }, Mode: a.Mode, Pinned: a.Version},
	}
	if a.SignIn != nil { // empty: the program alone signs in
		e.SignIn = slices.Clone(a.SignIn)
	}
	return e
}

var listEngines atomic.Pointer[[]Engine]

// SetACPAgents makes the pins, as engines on a host of that platform, part of what Engines and EngineByName answer,
// after Anorak's own; the server passes no platform.
func SetACPAgents(pins []ACPAgent, platform string) {
	list := make([]Engine, 0, len(pins))
	for i := range pins {
		list = append(list, pins[i].Engine(platform))
	}
	slices.SortFunc(list, func(a, b Engine) int { return cmp.Compare(a.Name, b.Name) })
	listEngines.Store(&list)
}

func listed() []Engine {
	if l := listEngines.Load(); l != nil {
		return *l
	}
	return nil
}

// ACPCheck is a check of a candidate pin a host runs as Person, the admin who asked, before it is allowed or updated
// to: it installs it apart from the pinned ones, starts it, says hello in ACP, tries to open a session, and removes it.
type ACPCheck struct {
	ID        int64     `json:"id"`
	ClaimGen  int64     `json:"claim_gen"`
	Person    int64     `json:"person"`
	Pin       ACPAgent  `json:"pin"`
	ExpiresAt time.Time `json:"expires_at"`
}

// What an ACP check found wrong.
const (
	ACPCheckMismatch   = "mismatch"    // the download doesn't match its checksum
	ACPCheckNoDownload = "no_download" // none for the host's kind of machine
	ACPCheckNoProgram  = "no_program"  // the download has no program where the list says
	ACPCheckNotACP     = "not_acp"     // it started but didn't answer in ACP
	ACPCheckUnmapped   = "unmapped"    // the admin who asked has no OS user on the host
	ACPCheckFailed     = "failed"      // anything else, such as a download that failed
	// an npm or PyPI agent's
	ACPCheckInstallScript = "install_script" // a package runs a step of its own while it installs
	ACPCheckUnpinnable    = "unpinnable"     // not every package can be pinned to a checksum
)

var acpCheckProblems = []string{ACPCheckMismatch, ACPCheckNoDownload, ACPCheckNoProgram, ACPCheckNotACP, ACPCheckUnmapped, ACPCheckFailed, ACPCheckInstallScript, ACPCheckUnpinnable}

// ACPCheckResult is what an ACP check found: the agent's own version and, when it names them, the arguments of its
// sign-in command after its program and its session modes; or the problem.
type ACPCheckResult struct {
	ClaimGen int64    `json:"claim_gen"`
	Platform string   `json:"platform,omitzero"`
	Version  string   `json:"version,omitzero"`
	SignIn   []string `json:"sign_in,omitzero"`
	Modes    []string `json:"modes,omitzero"`
	Problem  string   `json:"problem,omitzero"`
	Busy     bool     `json:"busy,omitzero"` // the host couldn't take it now; the server offers it again
	// Lock, Bin and Others are a package agent's: its whole set of packages with their checksums, the program its
	// package installs, and how many packages it pulls in besides its own.
	Lock   string `json:"lock,omitzero"`
	Bin    string `json:"bin,omitzero"`
	Others int    `json:"others,omitzero"`
}

// Bounds of an ACP check.
const (
	MaxACPChecks    = 1 // at once on a host
	ACPCheckTimeout = 15 * time.Minute
	maxACPModes     = 32
)

// Clean keeps of a host's result only what Anorak shows: a known problem, a version, a valid sign-in and modes.
func (r ACPCheckResult) Clean() ACPCheckResult {
	out := ACPCheckResult{ClaimGen: r.ClaimGen, Busy: r.Busy}
	if r.Problem != "" {
		out.Problem = ACPCheckFailed
		if slices.Contains(acpCheckProblems, r.Problem) {
			out.Problem = r.Problem
		}
		return out
	}
	if slices.Contains(acpPlatforms, r.Platform) {
		out.Platform = r.Platform
	}
	if len(r.Version) <= 64 && utf8.ValidString(r.Version) && !strings.ContainsFunc(r.Version, unicode.IsControl) {
		out.Version = r.Version
	}
	if validArgs(r.SignIn) == nil {
		out.SignIn = r.SignIn
	}
	if len(r.Lock) <= MaxACPLock && utf8.ValidString(r.Lock) && binRe.MatchString(r.Bin) {
		out.Lock, out.Bin, out.Others = r.Lock, r.Bin, max(r.Others, 0)
	}
	for _, m := range r.Modes {
		if len(out.Modes) < maxACPModes && m != "" && len(m) <= 128 && !strings.ContainsFunc(m, unicode.IsControl) && !slices.Contains(out.Modes, m) {
			out.Modes = append(out.Modes, m)
		}
	}
	return out
}
