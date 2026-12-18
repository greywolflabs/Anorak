// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

// Package runners runs Actions runners in the install account's rootless Podman, each a Quadlet unit under the
// account's own systemd, which lingering keeps across logouts and reboots (docs/anorak/install.md, Containers).
package runners

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/process"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"

	"github.com/google/uuid"
)

// Image is act_runner with its own Docker inside, as tools/check-containers.sh proved it in rootless Podman
const Image = "docker.io/gitea/act_runner:0.6.1-dind@sha256:578925b4bdec5f60d93b5ba766cf02f2f9f32b1c8a4ec665ddf4d53d45f683c7"

// MaxManaged caps them, as each takes up to 3 GB and 2 CPUs
const MaxManaged = 4

const keyPrefix = anorak_model.RunnerContainerPrefix

// noJobDocker is act_runner's docker_host that keeps its Docker out of job containers (service containers and
// docker:// steps still run); the runner finds its Docker by itself
const noJobDocker = "-"

// containerConfig is an Add runner container's act_runner config: other keys keep act_runner's defaults. These take any
// repository's jobs, so like a long-lived fleet runner they give jobs no Docker.
const containerConfig = "container:\n    docker_host: \"" + noJobDocker + "\"\n"

// DefaultLabels are act_runner's own, whose images have the bash its steps run
var DefaultLabels = []string{
	"ubuntu-latest:docker://docker.gitea.com/runner-images:ubuntu-latest",
	"ubuntu-24.04:docker://docker.gitea.com/runner-images:ubuntu-24.04",
	"ubuntu-22.04:docker://docker.gitea.com/runner-images:ubuntu-22.04",
}

var (
	ErrNotEnabled = util.NewInvalidArgumentErrorf("runner containers need the install's containers with Podman, in single-user mode")
	ErrTooMany    = util.NewInvalidArgumentErrorf("at most %d runner containers", MaxManaged)
	ErrLoopback   = util.NewInvalidArgumentErrorf("ROOT_URL points at this machine's loopback, which a container can't reach, and containers can't reach this machine's own address instead, as the server doesn't serve plain HTTP on every interface or has no default route")
	// ErrUnsupported is a machine systemd doesn't run, which can't run them at all; it unwraps as ErrNotEnabled
	ErrUnsupported error = unsupportedError{}
)

type unsupportedError struct{}

func (unsupportedError) Error() string {
	if runtime.GOOS == "darwin" {
		return "runner containers run on Linux only: they need systemd and rootless Podman, which macOS doesn't have"
	}
	return "runner containers need systemd running this machine, and it doesn't"
}

func (unsupportedError) Unwrap() error { return ErrNotEnabled }

var (
	// ConfigPath is the install's note that containers are on (tools/install.sh)
	ConfigPath = "/etc/anorak/containers.json"
	// SystemdDir is there when systemd runs the machine (sd_booted), whose user manager runs the containers
	SystemdDir = "/run/systemd/system"
	// Exec runs the account's systemctl and podman; tests swap it
	Exec Commands = execCommands{}
	// CurrentAccount is the account Anorak runs as; tests swap it
	CurrentAccount = lookupAccount

	safePathRE = regexp.MustCompile(`^/[A-Za-z0-9._/-]+$`)
	labelRE    = regexp.MustCompile(`^[A-Za-z0-9._-]+(:docker://[A-Za-z0-9._/:@-]+)?$`)
)

var mu sync.Mutex // one Add or Remove at a time, as each reloads the user manager

// Commands runs a program with an environment of its own
type Commands interface {
	Run(ctx context.Context, env []string, name string, args ...string) (string, error)
}

type execCommands struct{}

// waitKey holds how long a command may wait at least, see MayWait
type waitKey struct{}

// MayWait lets the account's commands under ctx take up to d: a person's container's first start copies the agent
// host image, which holds every other Podman command of the account for minutes
func MayWait(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, waitKey{}, d)
}

func waitFor(ctx context.Context, d time.Duration) time.Duration {
	w, _ := ctx.Value(waitKey{}).(time.Duration)
	return max(d, w)
}

func (execCommands) Run(ctx context.Context, env []string, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, waitFor(ctx, 30*time.Second)) // a wedged user manager never holds the mutex for long
	defer cancel()
	cmd := process.CommandContext(ctx, name, args...)
	cmd.Env, cmd.Dir = env, "/"
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// Account is the install account: the server's home is Anorak's data folder, while Podman and the user manager use
// the passwd entry's
type Account struct {
	UID, Name, Home string
}

func lookupAccount() (Account, error) {
	u, err := user.Current()
	if err != nil {
		return Account{}, err
	}
	if !safePathRE.MatchString(u.HomeDir) { // it goes into unit files, which read % and spaces specially
		return Account{}, fmt.Errorf("the home %q has characters a unit file can't hold", u.HomeDir)
	}
	return Account{UID: u.Uid, Name: u.Username, Home: u.HomeDir}, nil
}

func (a Account) env() []string {
	run := "/run/user/" + a.UID
	return []string{
		"HOME=" + a.Home, "USER=" + a.Name, "LOGNAME=" + a.Name, "PATH=/usr/local/bin:/usr/bin:/bin",
		"XDG_RUNTIME_DIR=" + run, "DBUS_SESSION_BUS_ADDRESS=unix:path=" + run + "/bus",
	}
}

func (a Account) unitDir() string { return filepath.Join(a.Home, ".config", "containers", "systemd") }

func (a Account) unitFile(key string) string { return filepath.Join(a.unitDir(), key+".container") }

func (a Account) stateDir(key string) string {
	return filepath.Join(a.Home, ".local", "share", "anorak", "runners", key)
}

// deleting marks a delete in progress, beside the state folder so it outlives that folder's removal
func (a Account) deleting(key string) string { return a.stateDir(key) + ".deleting" }

func (a Account) run(ctx context.Context, name string, args ...string) (string, error) {
	out, err := Exec.Run(ctx, a.env(), name, args...)
	if err != nil {
		return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, out)
	}
	return out, nil
}

// Check says why runner containers can't be added: ErrUnsupported where systemd doesn't run the machine, ErrNotEnabled
// unless the install notes containers with Podman, in single-user mode. Read each time, as a later install run changes
// it without restarting the server.
func Check() error {
	if !systemdRuns() {
		return ErrUnsupported
	}
	data, err := os.ReadFile(ConfigPath)
	if err != nil {
		return ErrNotEnabled
	}
	var c struct {
		Mode   string `json:"mode"`
		Engine string `json:"engine"`
	}
	if json.Unmarshal(data, &c) != nil || c.Engine != "podman" || c.Mode != "single" {
		return ErrNotEnabled
	}
	return nil
}

// Enabled reports whether runner containers may be added
func Enabled() bool { return Check() == nil }

func systemdRuns() bool {
	fi, err := os.Stat(SystemdDir)
	return err == nil && fi.IsDir()
}

// IsManaged reports whether a runner is one of these, by its name, which Add sets before anything else
func IsManaged(r *actions_model.ActionRunner) bool {
	return anorak_model.IsRunnerContainer(r)
}

func managed(ctx context.Context) ([]*actions_model.ActionRunner, error) {
	all, err := db.Find[actions_model.ActionRunner](ctx, &actions_model.FindRunnerOptions{Filter: keyPrefix})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(r *actions_model.ActionRunner) bool { return !IsManaged(r) }), nil
}

// routeIP is this machine's address on its default route; a UDP dial sends nothing. Tests swap it.
var routeIP = func() (net.IP, error) {
	c, err := net.Dial("udp4", "192.0.2.1:9")
	if err != nil {
		return nil, err
	}
	defer c.Close()
	host, _, err := net.SplitHostPort(c.LocalAddr().String())
	if err != nil {
		return nil, err
	}
	return net.ParseIP(host), nil
}

// address is where a runner container reaches the server: containerAddress, else ROOT_URL
func address() string {
	a, err := containerAddress()
	if err != nil {
		log.Warn("runner containers: they use ROOT_URL, as %v", err)
		return setting.AppURL
	}
	return a
}

// containerAddress is where a container reaches a plain-HTTP server on every interface: this machine's own address, as
// ROOT_URL may name a proxy the machine can't reach (like the built-in agent host). It is an address, not a name, so
// the jobs inside reach it too (ACTIONS_RUNTIME_URL); slirp4netns, which the units name, sends it to the host, where
// pasta would keep it inside the container.
func containerAddress() (string, error) {
	if setting.Protocol != setting.HTTP || setting.HTTPAddr != "" && setting.HTTPAddr != "0.0.0.0" && setting.HTTPAddr != "::" {
		return "", errors.New("the server doesn't serve plain HTTP on every interface")
	}
	ip, err := routeIP()
	if err != nil {
		return "", fmt.Errorf("there's no default route: %w", err)
	}
	if ip == nil || ip.IsUnspecified() || ip.IsLoopback() {
		return "", fmt.Errorf("the default route's address %v isn't one a container reaches", ip)
	}
	return "http://" + net.JoinHostPort(ip.String(), setting.HTTPPort) + setting.AppSubURL + "/", nil
}

// loopbackRoot reports a ROOT_URL on this machine's loopback, which inside a container is the container
func loopbackRoot() (bool, error) {
	u, err := url.Parse(setting.AppURL)
	if err != nil {
		return false, err
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback(), nil
}

// CheckAddress refuses a loopback ROOT_URL when jobs can't fetch from containerAddress instead (JobURL)
func CheckAddress() error {
	loopback, err := loopbackRoot()
	if err != nil || !loopback {
		return err
	}
	if _, err := containerAddress(); err != nil {
		return ErrLoopback
	}
	return nil
}

// JobURL is the server's URL for a job on the runner, which it fetches code from and calls the API at: ROOT_URL, but on a
// loopback ROOT_URL (WSL's localhost) the address Anorak's own runner containers reach the server at. Only then, so
// links jobs write keep ROOT_URL wherever it works.
func JobURL(ctx context.Context, runnerID int64) (string, error) {
	if loopback, err := loopbackRoot(); err != nil || !loopback {
		return setting.AppURL, err
	}
	r, err := actions_model.GetRunnerByID(ctx, runnerID)
	if errors.Is(err, util.ErrNotExist) {
		return setting.AppURL, nil
	} else if err != nil {
		return "", err
	}
	if !ownContainer(r) {
		return setting.AppURL, nil
	}
	if a, err := containerAddress(); err == nil {
		return a, nil
	}
	return setting.AppURL, nil // CheckAddress refused to add it then
}

// ownContainer reports one of Anorak's runner containers, Add, fleet or trial: a site runner named by one of their keys
// whose state folder in the account holds its registration, which only the server writes
func ownContainer(r *actions_model.ActionRunner) bool {
	if r.OwnerID != 0 || r.RepoID != 0 || !anorak_model.IsRunnerContainerKey(r.Name) && !fleetKeyRE.MatchString(r.Name) && !trialKeyRE.MatchString(r.Name) {
		return false
	}
	acc, err := CurrentAccount()
	if err != nil {
		return false
	}
	data, err := os.ReadFile(filepath.Join(acc.stateDir(r.Name), ".runner"))
	if err != nil {
		return false
	}
	var reg registration
	return json.Unmarshal(data, &reg) == nil && reg.ID == r.ID && reg.UUID == r.UUID
}

// labelNames checks labels, `name` or `name:docker://image`, and gives the names the runner row keeps
func labelNames(labels []string) ([]string, error) {
	names := make([]string, 0, len(labels))
	for _, l := range labels {
		if !labelRE.MatchString(l) {
			return nil, util.NewInvalidArgumentErrorf("label %q isn't name or name:docker://image", l)
		}
		if actions_model.IsReservedRunnerLabel(l) {
			return nil, actions_model.ErrReservedRunnerLabel
		}
		name, _, _ := strings.Cut(l, ":")
		names = append(names, name)
	}
	return names, nil
}

// Add makes a runner container. The server creates the runner itself and hands it only its own credentials in its
// state file, so no registration token goes into a container. It starts in the background, its first start pulling
// the image.
func Add(ctx context.Context, labels []string) (*actions_model.ActionRunner, error) {
	if err := Check(); err != nil {
		return nil, err
	}
	if err := CheckAddress(); err != nil {
		return nil, err
	}
	if len(labels) == 0 {
		labels = DefaultLabels
	}
	names, err := labelNames(labels)
	if err != nil {
		return nil, err
	}
	acc, err := CurrentAccount()
	if err != nil {
		return nil, err
	}

	mu.Lock()
	defer mu.Unlock()
	if have, err := managed(ctx); err != nil {
		return nil, err
	} else if len(have) >= MaxManaged {
		return nil, ErrTooMany
	}
	have, err := Controllers(acc.UID) // before anything is made, so a runner never starts without its limits
	if err != nil {
		return nil, err
	}
	key, err := newKey()
	if err != nil {
		return nil, err
	}
	runner := &actions_model.ActionRunner{UUID: uuid.New().String(), Name: key, AgentLabels: names}
	runner.GenerateAndFillToken()
	if err := anorak_model.WithFleetLabels(ctx, func(ctx context.Context) error {
		if err := anorak_model.CheckFleetLabels(ctx, names); err != nil {
			return err
		}
		return actions_model.CreateRunner(ctx, runner)
	}); err != nil {
		return nil, err
	}
	if err := place(ctx, acc, runner, labels, have); err != nil {
		// a gone client mustn't leave a half-made runner
		if uerr := remove(context.WithoutCancel(ctx), acc, runner); uerr != nil {
			log.Error("runner container %s: undoing a failed add: %v", key, uerr)
		}
		return nil, err
	}
	return runner, nil
}

func newKey() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return keyPrefix + hex.EncodeToString(b), nil
}

// registration is act_runner 0.6.1's state file, whose presence makes the image skip registering
type registration struct {
	ID      int64    `json:"id"`
	UUID    string   `json:"uuid"`
	Name    string   `json:"name"`
	Token   string   `json:"token"`
	Address string   `json:"address"`
	Labels  []string `json:"labels"`
	// Ephemeral makes act_runner take one job and exit; the server deletes the row when that job ends
	Ephemeral bool `json:"ephemeral,omitempty"`
}

func place(ctx context.Context, acc Account, runner *actions_model.ActionRunner, labels, have []string) error {
	state := acc.stateDir(runner.Name)
	if err := os.MkdirAll(state, 0o700); err != nil {
		return err
	}
	reg, err := json.MarshalIndent(registration{
		ID: runner.ID, UUID: runner.UUID, Name: runner.Name, Token: runner.Token, Address: address(), Labels: labels,
	}, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFile(filepath.Join(state, ".runner"), reg); err != nil {
		return err
	}
	if err := writeFile(filepath.Join(state, "config.yaml"), []byte(containerConfig)); err != nil {
		return err
	}
	if err := os.MkdirAll(acc.unitDir(), 0o700); err != nil {
		return err
	}
	if err := writeFile(acc.unitFile(runner.Name), []byte(quadlet(runner.Name, state, have))); err != nil {
		return err
	}
	if _, err := acc.run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	_, err = acc.run(ctx, "systemctl", "--user", "start", "--no-block", runner.Name+".service")
	return err
}

// writeFile replaces a file at once, 0600
func writeFile(path string, data []byte) error {
	tmp := path + ".new"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Controllers lists the cgroup controllers the account's user session hands its containers, as a limit without its
// controller would stop the container from starting; an error means the user session isn't up, so they are unknown.
// Tests swap it.
var Controllers = func(uid string) ([]string, error) {
	data, err := os.ReadFile(fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%[1]s.slice/user@%[1]s.service/cgroup.controllers", uid))
	if err != nil {
		return nil, fmt.Errorf("the account's user session isn't running: %w", err)
	}
	return strings.Fields(string(data)), nil
}

// quadlet is an Add runner's unit. Its IDs are the account and the 65536 after it, as a single-user install's whole
// map, so none is a person's container's (SlotBase)
func quadlet(key, state string, have []string) string {
	args := []string{"--privileged"} // inside the account's user namespace, as rootless Podman's always is
	for _, l := range []struct{ controller, arg string }{
		{"memory", "--memory 3g"}, {"cpu", "--cpus 2"}, {"pids", "--pids-limit 4096"},
	} {
		if slices.Contains(have, l.controller) {
			args = append(args, l.arg)
		}
	}
	return fmt.Sprintf(`# Made by Anorak: delete this runner on Site Administration > Actions > Runners
[Unit]
Description=Anorak Actions runner %[1]s

[Container]
Image=%[2]s
ContainerName=%[1]s
Volume=%[3]s:/data
Volume=%[1]s-docker:/var/lib/docker
Environment=CONFIG_FILE=/data/config.yaml
Network=slirp4netns
UIDMap=0:0:%[5]d
GIDMap=0:0:%[5]d
PodmanArgs=%[4]s

[Service]
Restart=always
RestartSec=10
TimeoutStartSec=900

[Install]
WantedBy=default.target
`, key, Image, state, strings.Join(args, " "), personBase)
}

// markerStarted is a fence marker's content once its runner was stopped and given its token, until confirmStarts sees
// its new start run
const markerStarted = "started"

// confirmWait is confirmStarts' first wait; tests shorten it
var confirmWait = 10 * time.Second

// confirmStarts keeps each fenced runner's marker until its unit is active, starting it again while it isn't, with a
// wait that grows to 5 minutes, until the server stops
func confirmStarts(ctx context.Context, acc Account, names []string) {
	for wait := confirmWait; len(names) > 0; wait = min(2*wait, 5*time.Minute) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		names = confirmPass(ctx, acc, names)
	}
}

func confirmPass(ctx context.Context, acc Account, names []string) []string {
	mu.Lock()
	defer mu.Unlock()
	rows, err := managed(ctx)
	if err != nil {
		log.Error("runner containers: %v", err)
		return names
	}
	var left []string
	for _, name := range names {
		i := slices.IndexFunc(rows, func(r *actions_model.ActionRunner) bool { return r.Name == name })
		if i < 0 { // deleted meanwhile
			continue
		}
		if _, err := os.Stat(acc.deleting(name)); err == nil { // its delete is unfinished
			continue
		}
		if _, err := os.Stat(restartMarker(acc, name)); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			log.Error("runner container %s: %v", name, err)
			left = append(left, name)
			continue
		}
		out, err := acc.run(ctx, "systemctl", "--user", "show", "--property=Id,ActiveState", name+".service")
		var state string
		for line := range strings.SplitSeq(out, "\n") {
			if v, ok := strings.CutPrefix(line, "ActiveState="); ok {
				state = v
			}
		}
		switch {
		case err != nil:
			log.Error("runner container %s: %v", name, err)
		case rows[i].IsDisabled || state == "active":
			err := os.Remove(restartMarker(acc, name))
			if err == nil || errors.Is(err, os.ErrNotExist) {
				continue
			}
			log.Error("runner container %s: %v", name, err)
		case state != "activating":
			log.Warn("runner container %s isn't running on its new unit: starting it again", name)
			if _, err := acc.run(ctx, "systemctl", "--user", "start", "--no-block", name+".service"); err != nil {
				log.Error("runner container %s: %v", name, err)
			}
		}
		left = append(left, name)
	}
	return left
}

func restartMarker(acc Account, key string) string {
	return filepath.Join(acc.stateDir(key), ".restart")
}

// FenceOldContainers runs before the server takes runner requests. A runner container an older Anorak made gave its
// jobs its Docker, through which a job could read its token: its token is replaced, so neither the process still
// running nor a token read before fetches a job, and it gets today's config. Its new token waits for Reconcile, which
// hands it out once the user manager has the new unit, so a restart meanwhile can't run the old unit with a valid token.
// Only a failed token change fails, as it leaves the old token valid.
func FenceOldContainers(ctx context.Context) error {
	acc, err := CurrentAccount()
	if err != nil {
		return nil //nolint:nilerr // no account, no runner containers
	}
	mu.Lock()
	defer mu.Unlock()
	rows, err := managed(ctx)
	if err != nil {
		return err
	}
	runs := systemdRuns()
	for _, r := range rows {
		state := acc.stateDir(r.Name)
		if cur, _ := os.ReadFile(filepath.Join(state, "config.yaml")); runs && string(cur) == containerConfig {
			continue
		}
		r.GenerateAndFillToken() // never written down: the old token is dead, the runner fetches nothing
		if err := actions_model.UpdateRunner(ctx, r, "token_hash", "token_salt"); err != nil {
			return fmt.Errorf("runner container %s: %w", r.Name, err)
		}
		if !runs { // a row restored from another machine, whose container can't run here to take a token
			continue
		}
		// the marker first: without it the config would end the fence and Reconcile would hand out no token
		if err := writeFile(restartMarker(acc, r.Name), nil); err != nil {
			log.Error("runner container %s: %v", r.Name, err)
			continue
		}
		if err := writeFile(filepath.Join(state, "config.yaml"), []byte(containerConfig)); err != nil {
			log.Error("runner container %s: %v", r.Name, err)
		}
	}
	return nil
}

// issueToken gives a fenced runner container a fresh token in its .runner, once the user manager has its new unit and
// it is stopped; one whose config didn't get written stays fenced
func issueToken(ctx context.Context, acc Account, r *actions_model.ActionRunner) error {
	if cur, err := os.ReadFile(filepath.Join(acc.stateDir(r.Name), "config.yaml")); err != nil {
		return err
	} else if string(cur) != containerConfig {
		return errors.New("its config.yaml isn't today's, so it stays without a token")
	}
	path := filepath.Join(acc.stateDir(r.Name), ".runner")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var reg registration
	if err := json.Unmarshal(data, &reg); err != nil {
		return err
	}
	r.GenerateAndFillToken()
	if err := actions_model.UpdateRunner(ctx, r, "token_hash", "token_salt"); err != nil {
		return err
	}
	reg.Token = r.Token
	if data, err = json.MarshalIndent(reg, "", "  "); err != nil {
		return err
	}
	return writeFile(path, data)
}

// setAddress gives a runner container today's address, which it takes on its next start: one that can't reach the server
// restarts within seconds, and one that can isn't stopped mid-job
func setAddress(acc Account, key string) error {
	path := filepath.Join(acc.stateDir(key), ".runner")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var reg registration
	if err := json.Unmarshal(data, &reg); err != nil {
		return err
	}
	if reg.Address == address() {
		return nil
	}
	reg.Address = address()
	if data, err = json.MarshalIndent(reg, "", "  "); err != nil {
		return err
	}
	return writeFile(path, data)
}

// Delete deletes a runner, with its container, unit and files when it is one of these
func Delete(ctx context.Context, r *actions_model.ActionRunner) error {
	if !IsManaged(r) {
		return actions_model.DeleteRunner(ctx, r.ID)
	}
	acc, err := CurrentAccount()
	if err != nil {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	if !systemdRuns() {
		return forget(ctx, acc, r)
	}
	return remove(ctx, acc, r)
}

// forget deletes a runner container where systemd doesn't run the machine, so none of it runs here: what is left of
// its files, its token among them, and its row
func forget(ctx context.Context, acc Account, r *actions_model.ActionRunner) error {
	key := r.Name
	for _, f := range []string{acc.stateDir(key), acc.unitFile(key) + ".new", acc.unitFile(key), acc.deleting(key)} {
		if err := os.RemoveAll(f); err != nil {
			return err
		}
	}
	if err := actions_model.DeleteRunner(ctx, r.ID); err != nil && !errors.Is(err, util.ErrNotExist) {
		return err
	}
	log.Info("runner container %s removed: systemd doesn't run this machine, so it had no container here", key)
	return nil
}

// remove takes a runner container apart, each step done when there is nothing left to do, so a run cut short is
// finished by the next, at the latest by Reconcile, which its marker tells; the row, which names it, goes last
func remove(ctx context.Context, acc Account, r *actions_model.ActionRunner) error {
	key := r.Name
	if !anorak_model.IsRunnerContainerKey(key) {
		return fmt.Errorf("runner %d isn't a runner container", r.ID)
	}
	if err := os.MkdirAll(filepath.Dir(acc.deleting(key)), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(acc.deleting(key), nil, 0o600); err != nil {
		return err
	}
	if err := actions_model.SetRunnerDisabled(ctx, r, true); err != nil && !errors.Is(err, util.ErrNotExist) {
		return err
	}
	if _, err := acc.run(ctx, "systemctl", "--user", "stop", key+".service"); err != nil && !exitCode(err, 5) { // 5: not loaded
		return err
	}
	if _, err := acc.run(ctx, "podman", "rm", "--force", "--ignore", key); err != nil {
		return err
	}
	if _, err := acc.run(ctx, "podman", "volume", "exists", key+"-docker"); err == nil {
		if _, err := acc.run(ctx, "podman", "volume", "rm", "--force", key+"-docker"); err != nil {
			return err
		}
	} else if !exitCode(err, 1) { // 1: no such volume; anything else keeps the row for a retry
		return err
	}
	if err := os.RemoveAll(acc.stateDir(key)); err != nil {
		return err
	}
	for _, f := range []string{acc.unitFile(key) + ".new", acc.unitFile(key)} { // .new: a write a stop cut short
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if _, err := acc.run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	if err := actions_model.DeleteRunner(ctx, r.ID); err != nil && !errors.Is(err, util.ErrNotExist) {
		return err
	}
	if err := os.Remove(acc.deleting(key)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	log.Info("runner container %s removed", key)
	return nil
}

func exitCode(err error, code int) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == code
}

// State is the unit's state and the result of its last run, as systemd reports them
func State(ctx context.Context, r *actions_model.ActionRunner) string {
	if !systemdRuns() {
		return ErrUnsupported.Error()
	}
	acc, err := CurrentAccount()
	if err != nil {
		return err.Error()
	}
	out, err := acc.run(ctx, "systemctl", "--user", "show", "--property=ActiveState,SubState,Result", "--value", r.Name+".service")
	if err != nil {
		return "unknown"
	}
	f := strings.Fields(out)
	if len(f) != 3 {
		return out
	}
	return fmt.Sprintf("%s (%s), last result %s", f[0], f[1], f[2])
}

// Reconcile, at startup, finishes what a crash left of the Add runner containers: a delete cut short is finished, a
// runner row whose unit file never got written goes, unit files with an older image take the current one at their next
// restart, and unit files without a row are reported. The fleet's runners, under their own prefix, are FleetPass's.
func Reconcile(ctx context.Context) {
	acc, err := CurrentAccount()
	if err != nil {
		return
	}
	files, _ := filepath.Glob(filepath.Join(acc.unitDir(), keyPrefix+"*.container"))
	if rows, err := managed(ctx); err != nil || len(rows) == 0 && len(files) == 0 {
		return
	} else if !systemdRuns() {
		log.Info("runner containers: systemd doesn't run this machine, so the %d restored here can't run: delete them on the Runners page", len(rows))
		return
	}
	// at boot the server can start before the account's user manager, which the cleanup needs
	have, cerr := Controllers(acc.UID)
	for i := 0; cerr != nil && i < 60; i++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
		have, cerr = Controllers(acc.UID)
	}
	if cerr != nil {
		log.Warn("runner containers: %v after 5 minutes, so what a crash left stays until the next start", cerr)
		return
	}
	confirmStarts(ctx, acc, reconcileLocked(ctx, acc, have, files))
}

// reconcileLocked is Reconcile's pass under the lock: it answers the fenced runners it started, whose markers stay until
// confirmStarts sees them run
func reconcileLocked(ctx context.Context, acc Account, have, files []string) []string {
	mu.Lock()
	defer mu.Unlock()
	rows, err := managed(ctx)
	if err != nil {
		log.Error("runner containers: %v", err)
		return nil
	}
	known := map[string]bool{}
	var start []string
	var fenced []*actions_model.ActionRunner
	var confirm []string
	_, err = People()
	multi := !errors.Is(err, ErrPeopleOff) && !errors.Is(err, ErrUnsupported)
	for _, r := range rows {
		known[r.Name] = true
		if _, err := os.Stat(acc.deleting(r.Name)); err == nil {
			log.Warn("runner container %s: finishing its delete, which a stop cut short", r.Name)
			if err := remove(ctx, acc, r); err != nil {
				log.Error("runner container %s: %v", r.Name, err)
			}
			continue
		}
		old, err := os.ReadFile(acc.unitFile(r.Name))
		if errors.Is(err, os.ErrNotExist) {
			log.Warn("runner container %s has no unit file, so a crash cut its add short: removing it", r.Name)
			if err := remove(ctx, acc, r); err != nil {
				log.Error("runner container %s: %v", r.Name, err)
			}
			continue
		} else if err != nil {
			log.Error("runner container %s: %v", r.Name, err)
			continue
		}
		if now := quadlet(r.Name, acc.stateDir(r.Name), have); string(old) != now {
			// on multi-user one without its own IDs shares people's containers' since the switch restarted it: it is
			// fenced as below, the marker first, so a restart that fails is tried again
			if multi && !bytes.Contains(old, []byte("\nUIDMap=")) {
				if err := writeFile(restartMarker(acc, r.Name), nil); err != nil {
					log.Error("runner container %s: %v", r.Name, err)
					continue
				}
			}
			if err := writeFile(acc.unitFile(r.Name), []byte(now)); err != nil {
				log.Error("runner container %s: %v", r.Name, err)
				continue
			}
		}
		if err := setAddress(acc, r.Name); err != nil {
			log.Error("runner container %s: %v", r.Name, err)
		}
		if mark, err := os.ReadFile(restartMarker(acc, r.Name)); err == nil && string(mark) != markerStarted {
			fenced = append(fenced, r)
		} else if err == nil && !r.IsDisabled { // a server stop cut its confirming short
			confirm = append(confirm, r.Name)
		}
		if !r.IsDisabled {
			start = append(start, r.Name+".service")
		}
	}
	// a stop between an add's unit file and its start leaves a runner the user manager never started
	if len(start) > 0 || len(fenced) > 0 {
		if _, err := acc.run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
			log.Error("runner containers: %v", err)
		} else {
			// the user manager has the new units. A fenced runner is stopped first, ending a job it still runs, which
			// reaches its Docker and so the token written next; then it gets its token and starts with the rest
			for _, r := range fenced {
				if _, err := acc.run(ctx, "systemctl", "--user", "stop", r.Name+".service"); err != nil {
					log.Error("runner container %s: %v", r.Name, err)
					continue
				}
				if err := issueToken(ctx, acc, r); err != nil {
					log.Error("runner container %s: %v", r.Name, err)
					continue
				}
				if r.IsDisabled { // stopped, so any later start is on the new unit
					if err := os.Remove(restartMarker(acc, r.Name)); err != nil {
						log.Error("runner container %s: %v", r.Name, err)
					}
				} else if err := writeFile(restartMarker(acc, r.Name), []byte(markerStarted)); err != nil {
					log.Error("runner container %s: %v", r.Name, err)
				} else {
					confirm = append(confirm, r.Name)
				}
			}
			if len(start) > 0 {
				if _, err := acc.run(ctx, "systemctl", append([]string{"--user", "start", "--no-block"}, start...)...); err != nil {
					log.Error("runner containers: %v", err)
				}
			}
		}
	}
	for _, f := range files {
		if key := strings.TrimSuffix(filepath.Base(f), ".container"); !known[key] {
			log.Warn("runner container %s has a unit file but no runner, after a restore perhaps: remove %s and its container by hand", key, f)
		}
	}
	return confirm
}
