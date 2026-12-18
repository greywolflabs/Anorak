// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runners

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"

	"github.com/google/uuid"
	"go.yaml.in/yaml/v4"
)

// The fleet's runners are runner containers too, under their own key prefix, which Reconcile leaves to the fleet
const fleetKeyPrefix = "anorak-fleet-"

var (
	fleetKeyRE    = regexp.MustCompile(`^anorak-fleet-[a-z][a-z0-9-]{0,30}-[0-9]{1,2}-[0-9a-f]{8}$`)
	cacheVolumeRE = regexp.MustCompile(`^anorak-cache-[a-z][a-z0-9-]{0,30}-[0-9a-f]{32}$`)
)

// A cache volume carries its template and key, which its name must hash to, so only the fleet's own are used or removed
const (
	cacheLabel    = "anorak.fleet-cache"
	cacheKeyLabel = "anorak.fleet-cache-key"
	cacheMount    = "/anorak-cache/" // in the runner container
	cacheLabels   = `{{.Name}} {{index .Labels "` + cacheLabel + `"}} {{index .Labels "` + cacheKeyLabel + `"}}`
)

// startGrace is how long a new unit may still read as stopped: a start without blocking is only queued
const startGrace = time.Minute

// FleetEvery is how often the fleet's runners are checked without a kick
var FleetEvery = 30 * time.Second

var kick = make(chan struct{}, 1)

// ExportImage writes a built image, name@sha256:…, as an OCI archive; the server sets it, as its images are kept there
var ExportImage func(ctx context.Context, ref string, w io.Writer) error

// LoadTimeout is how long a loading runner's Docker may take to answer before the slot starts over
var LoadTimeout = 10 * time.Minute

// maxLoads is how many runners load an image at once
const maxLoads = 4

// KickFleet asks for a pass soon: after an apply, or when a job ended, which ends a per-job runner
func KickFleet() {
	select {
	case kick <- struct{}{}:
	default:
	}
}

// StartFleet keeps the fleet's runner containers in line with the applied fleet, in passes on a kick and every
// FleetEvery. The fleet's slots, not systemd, own the runners' restarts.
func StartFleet(ctx context.Context) {
	go func() {
		t := time.NewTicker(FleetEvery)
		defer t.Stop()
		for {
			if err := FleetPass(ctx); err != nil {
				log.Error("runner fleet: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			case <-kick:
			}
		}
	}()
}

// FleetPass takes every slot as far as it can go now. Anything that fails leaves its slot in its phase for the next.
func FleetPass(ctx context.Context) error {
	mu.Lock()
	defer mu.Unlock()
	if !Enabled() { // read under the lock, so once containers are off no pass starts
		return nil
	}
	acc, err := CurrentAccount()
	if err != nil {
		return err
	}
	if idle, err := fleetIdle(ctx, acc); err != nil || idle {
		return err
	}
	have, err := Controllers(acc.UID) // at boot the user manager can start after the server
	if err != nil {
		return err
	}
	p := &fleetPass{ctx: ctx, acc: acc, exec: Exec, have: have}
	return p.run()
}

// fleetIdle reports a fleet never applied and no trial, with nothing of either left
func fleetIdle(ctx context.Context, acc Account) (bool, error) {
	if applied, err := anorak_model.LatestFleetApply(ctx, 0, anorak_model.FleetApplyApplied); err != nil || applied != nil {
		return false, err
	}
	if slots, err := anorak_model.ListFleetSlots(ctx, 0); err != nil || len(slots) > 0 {
		return false, err
	}
	if trials, err := anorak_model.ActiveFleetTrials(ctx); err != nil || len(trials) > 0 {
		return false, err
	}
	for _, prefix := range []string{fleetKeyPrefix, trialKeyPrefix} {
		if units, _ := filepath.Glob(filepath.Join(acc.unitDir(), prefix+"*.container")); len(units) > 0 {
			return false, nil
		}
	}
	caches, err := Exec.Run(ctx, acc.env(), "podman", "volume", "ls", "--quiet", "--filter", "label="+cacheLabel)
	return strings.TrimSpace(caches) == "", err
}

type fleetPass struct {
	ctx      context.Context
	acc      Account
	exec     Commands // the pass's own, as a pass in flight outlives a swap
	have     []string
	reload   bool     // unit files changed
	start    []string // units to start once reloaded
	starting []*anorak_model.FleetSlot
	gone     []int64 // slots taken apart, deleted once reloaded

	startingTrials []*anorak_model.FleetTrial
}

func (p *fleetPass) exe(name string, args ...string) (string, error) {
	out, err := p.exec.Run(p.ctx, p.acc.env(), name, args...)
	if err != nil {
		return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, out)
	}
	return out, nil
}

func (p *fleetPass) run() error {
	slots, err := anorak_model.ListFleetSlots(p.ctx, 0)
	if err != nil {
		return err
	}
	trials, err := anorak_model.ActiveFleetTrials(p.ctx)
	if err != nil {
		return err
	}
	if err := p.removeOrphans(slots, trials); err != nil {
		return err
	}
	if err := p.checkReady(slots); err != nil {
		return err
	}
	errs := p.loadImages(slots)
	for _, s := range slots {
		if s.Phase == anorak_model.FleetSlotRetiring {
			errs = append(errs, p.retire(s))
		}
	}
	for _, s := range slots {
		if s.Phase == anorak_model.FleetSlotDeleting {
			if err := p.remove(s.Key, s.RunnerID); err != nil {
				errs = append(errs, fmt.Errorf("slot %s: %w", s.Key, err))
				continue
			}
			p.gone = append(p.gone, s.ID)
		}
	}
	errs = append(errs, p.runTrials(trials)...)
	errs = append(errs, p.removeCaches())
	if err := p.addSlots(); err != nil {
		return errors.Join(append(errs, err)...)
	}
	if slots, err = anorak_model.ListFleetSlots(p.ctx, 0); err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, s := range slots {
		if s.Phase == anorak_model.FleetSlotCreating {
			if err := p.create(s); err != nil {
				errs = append(errs, fmt.Errorf("slot %s: %w", s.Key, err))
			}
		}
	}
	return errors.Join(append(errs, p.finish())...)
}

// finish reloads the user manager once for the pass, then starts what it made and forgets the slots it took apart
func (p *fleetPass) finish() error {
	if !p.reload && len(p.start) == 0 && len(p.gone) == 0 && len(p.startingTrials) == 0 {
		return nil
	}
	if _, err := p.exe("systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	for _, id := range p.gone {
		if err := anorak_model.DeleteFleetSlot(p.ctx, id); err != nil {
			return err
		}
	}
	if len(p.start) == 0 {
		return nil
	}
	if _, err := p.exe("systemctl", append([]string{"--user", "start", "--no-block"}, p.start...)...); err != nil {
		return err
	}
	loading := false
	if err := anorak_model.WithFleet(p.ctx, func(ctx context.Context) error {
		for _, s := range p.starting {
			to := anorak_model.FleetSlotReady
			if s.Image != "" { // its runner stays disabled until its image is in
				to, loading = anorak_model.FleetSlotLoading, true
			}
			if _, err := anorak_model.SetFleetSlotPhase(ctx, s, to); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, t := range p.startingTrials { // each has an image to load
		ok, err := anorak_model.MoveFleetTrial(p.ctx, t, func(n *anorak_model.FleetTrial) { n.Phase = anorak_model.FleetTrialLoading })
		if err != nil {
			return err
		}
		loading = loading || ok
	}
	if loading {
		KickFleet()
	}
	return nil
}

// removeOrphans takes apart fleet and trial units, containers and state that no slot or active trial names, as after a
// restore: only the server writes such unit files, so the prefixes are the fleet's alone. Runner rows aren't touched: a
// slot's or trial's row and its link are written together.
func (p *fleetPass) removeOrphans(slots []*anorak_model.FleetSlot, trials []*anorak_model.FleetTrial) error {
	known := map[string]bool{}
	for _, s := range slots {
		known[s.Key] = true
	}
	for _, t := range trials {
		known[t.Key] = true
	}
	var files []string
	for _, prefix := range []string{fleetKeyPrefix, trialKeyPrefix} {
		units, _ := filepath.Glob(filepath.Join(p.acc.unitDir(), prefix+"*.container"))
		states, _ := filepath.Glob(filepath.Join(filepath.Dir(p.acc.stateDir("x")), prefix+"*"))
		files = append(append(files, units...), states...)
	}
	seen := map[string]bool{}
	for _, f := range files {
		key := strings.TrimSuffix(filepath.Base(f), ".container")
		if !fleetKeyRE.MatchString(key) && !trialKeyRE.MatchString(key) || known[key] || seen[key] {
			continue
		}
		seen[key] = true
		log.Warn("runner fleet: %s belongs to no slot: removing it", key)
		if err := p.remove(key, 0); err != nil {
			return err
		}
	}
	return nil
}

func (p *fleetPass) unitStates(keys []string) (map[string]string, error) {
	states := map[string]string{}
	if len(keys) == 0 {
		return states, nil
	}
	args := []string{"--user", "show", "--property=Id,ActiveState"}
	for _, k := range keys {
		args = append(args, k+".service")
	}
	out, err := p.exe("systemctl", args...)
	if err != nil {
		return nil, err
	}
	var id string
	for line := range strings.SplitSeq(out, "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch k {
		case "Id":
			id = strings.TrimSuffix(v, ".service")
		case "ActiveState":
			states[id] = v
		}
	}
	return states, nil
}

// checkReady sends a ready slot whose runner is gone to deleting, a per-job runner's row going when its job ends. A
// stopped unit is a crash: a per-job runner is replaced, a long-lived one started again.
func (p *fleetPass) checkReady(slots []*anorak_model.FleetSlot) error {
	var ready []*anorak_model.FleetSlot
	var keys []string
	for _, s := range slots {
		if s.Phase == anorak_model.FleetSlotReady {
			ready = append(ready, s)
			keys = append(keys, s.Key)
		}
	}
	states, err := p.unitStates(keys)
	if err != nil {
		return err
	}
	for _, s := range ready {
		if s.OldConfig() && !s.PerJob { // its claims stopped already
			log.Info("runner fleet: %s was made for an older config: replacing it once its job ends", s.Key)
			if err := anorak_model.WithFleet(p.ctx, func(ctx context.Context) error {
				_, err := anorak_model.SetFleetSlotPhase(ctx, s, anorak_model.FleetSlotRetiring)
				return err
			}); err != nil {
				return err
			}
			continue
		}
		exists, err := runnerExists(p.ctx, s.RunnerID)
		if err != nil {
			return err
		}
		// on its next start, as WSL's address can change with each boot
		if err := setAddress(p.acc, s.Key); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Error("runner fleet: %s: %v", s.Key, err)
		}
		_, statErr := os.Stat(p.acc.unitFile(s.Key))
		switch state := states[s.Key]; {
		case exists && statErr == nil && (state == "active" || state == "activating" || state == "reloading"):
		case exists && statErr == nil && time.Since(s.CreatedUnix.AsTime()) < startGrace:
		case exists && statErr == nil && !s.PerJob:
			log.Warn("runner fleet: %s stopped (%s): starting it again", s.Key, state)
			if s.Image != "" { // disabled until its image is checked again
				var moved bool
				if err := anorak_model.WithFleet(p.ctx, func(ctx context.Context) (err error) {
					moved, err = anorak_model.SetFleetSlotLoading(ctx, s)
					return err
				}); err != nil {
					return err
				} else if !moved {
					continue
				}
			}
			p.start = append(p.start, s.Key+".service")
		default:
			if err := p.toDeleting(s); err != nil {
				return err
			}
		}
	}
	return nil
}

func runnerExists(ctx context.Context, id int64) (bool, error) {
	if id == 0 {
		return false, nil
	}
	_, err := actions_model.GetRunnerByID(ctx, id)
	if errors.Is(err, util.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (p *fleetPass) toDeleting(s *anorak_model.FleetSlot) error {
	return anorak_model.WithFleet(p.ctx, func(ctx context.Context) error {
		_, err := anorak_model.SetFleetSlotPhase(ctx, s, anorak_model.FleetSlotDeleting)
		return err
	})
}

// retire waits until a retiring slot's runner, disabled, has no job left. A claim re-reads the runner in its
// transaction, so once the disable has committed no job can be claimed after the check here.
func (p *fleetPass) retire(s *anorak_model.FleetSlot) error {
	idle, err := anorak_model.RetireFleetRunner(p.ctx, s.RunnerID)
	if err != nil || !idle {
		return err
	}
	return p.toDeleting(s)
}

// addSlots makes a creating slot for each place of the applied fleet that has no current one
func (p *fleetPass) addSlots() error {
	return anorak_model.WithFleet(p.ctx, func(ctx context.Context) error {
		applied, err := anorak_model.LatestFleetApply(ctx, 0, anorak_model.FleetApplyApplied)
		if err != nil || applied == nil {
			return err
		}
		spec, err := applied.LoadSpec()
		if err != nil {
			return err
		}
		slots, err := anorak_model.ListFleetSlots(ctx, 0)
		if err != nil {
			return err
		}
		held := map[string]bool{}
		for _, s := range slots {
			if s.Current() {
				held[s.Template+"/"+strconv.Itoa(s.Idx)] = true
			}
		}
		for _, t := range spec.Templates {
			for i := range t.Count {
				if held[t.Name+"/"+strconv.Itoa(i)] {
					continue
				}
				key, err := newFleetKey(t.Name, i)
				if err != nil {
					return err
				}
				if err := db.Insert(ctx, &anorak_model.FleetSlot{
					Template: t.Name, Idx: i, ApplyID: applied.ID, PolicyHash: t.PolicyHash, Labels: t.Labels, From: t.From, Image: t.Image, Policy: t.Policy,
					Caches: t.Caches, CPU: t.CPU, Memory: t.Memory, PerJob: t.PerJob, Key: key, Phase: anorak_model.FleetSlotCreating,
					Config: anorak_model.FleetRunnerConfig,
				}); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func newFleetKey(template string, idx int) (string, error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s%s-%d-%s", fleetKeyPrefix, template, idx, hex.EncodeToString(b)), nil
}

// create gives a creating slot its runner row, files and unit, started by finish. A slot found here with a runner
// already is a pass cut short: its unit is stopped first, as the token it was handed is replaced.
func (p *fleetPass) create(s *anorak_model.FleetSlot) error {
	if s.RunnerID != 0 {
		if err := p.stop(s.Key); err != nil {
			return err
		}
	}
	if err := p.makeCaches(s); err != nil {
		return err
	}
	var runner *actions_model.ActionRunner
	if err := anorak_model.WithFleet(p.ctx, func(ctx context.Context) error {
		return db.WithTx(ctx, func(ctx context.Context) error {
			cur, err := anorak_model.GetFleetSlot(ctx, s.ID)
			if err != nil || cur.Phase != anorak_model.FleetSlotCreating { // an apply retired it meanwhile
				return err
			}
			if cur.RunnerID == 0 {
				runner = &actions_model.ActionRunner{
					UUID: uuid.New().String(), Name: s.Key, AgentLabels: s.Labels, Ephemeral: s.PerJob,
					Description: "Fleet: " + s.Template, IsDisabled: s.Image != "",
				}
				runner.GenerateAndFillToken()
				if err := actions_model.CreateRunner(ctx, runner); err != nil {
					return err
				}
				return anorak_model.SetFleetSlotRunner(ctx, cur, runner.ID)
			}
			r, err := actions_model.GetRunnerByID(ctx, cur.RunnerID)
			if errors.Is(err, util.ErrNotExist) { // it ran its job already, or was deleted
				_, err = anorak_model.SetFleetSlotPhase(ctx, cur, anorak_model.FleetSlotDeleting)
				return err
			} else if err != nil {
				return err
			}
			r.GenerateAndFillToken()
			r.IsDisabled = r.IsDisabled || s.Image != ""
			runner = r
			return actions_model.UpdateRunner(ctx, r, "token_hash", "token_salt", "is_disabled")
		})
	}); err != nil || runner == nil {
		return err
	}
	image := s.From
	if s.Image != "" {
		image = s.Image
	}
	labels := make([]string, 0, len(s.Labels))
	for _, l := range s.Labels {
		labels = append(labels, l+":docker://"+image)
	}
	if err := p.writeFiles(runner, labels, slotSpec(s)); err != nil {
		return err
	}
	p.start = append(p.start, s.Key+".service")
	p.starting = append(p.starting, s)
	return nil
}

// runnerSpec is what a fleet runner's files are made from: a slot's, or a trial's
type runnerSpec struct {
	Key, Description string
	CPU              float64
	Memory           int64
	PerJob           bool
	Caches           []anorak_model.FleetCache
}

func slotSpec(s *anorak_model.FleetSlot) runnerSpec {
	return runnerSpec{Key: s.Key, Description: s.Template, CPU: s.CPU, Memory: s.Memory, PerJob: s.PerJob, Caches: s.Caches}
}

func (p *fleetPass) writeFiles(runner *actions_model.ActionRunner, labels []string, s runnerSpec) error {
	state := p.acc.stateDir(s.Key)
	if err := os.MkdirAll(state, 0o700); err != nil {
		return err
	}
	reg, err := json.MarshalIndent(registration{
		ID: runner.ID, UUID: runner.UUID, Name: runner.Name, Token: runner.Token, Address: address(), Labels: labels,
		Ephemeral: s.PerJob,
	}, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFile(filepath.Join(state, ".runner"), reg); err != nil {
		return err
	}
	// Docker's containerd image store keeps a loaded image by its digest, which the classic store doesn't, and pulls
	// stay off, so a job takes the loaded image or fails
	if err := writeFile(filepath.Join(state, "daemon.json"), []byte(`{"features":{"containerd-snapshotter":true}}`+"\n")); err != nil {
		return err
	}
	config, err := runnerConfig(s.Caches, s.PerJob)
	if err != nil {
		return err
	}
	if err := writeFile(filepath.Join(state, "config.yaml"), config); err != nil {
		return err
	}
	if err := os.MkdirAll(p.acc.unitDir(), 0o700); err != nil {
		return err
	}
	p.reload = true
	return writeFile(p.acc.unitFile(s.Key), []byte(fleetQuadlet(s, state, p.have)))
}

func (p *fleetPass) stop(key string) error {
	if _, err := p.exe("systemctl", "--user", "stop", key+".service"); err != nil && !exitCode(err, 5) {
		return err
	}
	_, err := p.exe("podman", "rm", "--force", "--ignore", key)
	return err
}

// remove takes a fleet runner apart, each step done when there is nothing left to do; its row goes last
func (p *fleetPass) remove(key string, runnerID int64) error {
	if !fleetKeyRE.MatchString(key) && !trialKeyRE.MatchString(key) {
		return fmt.Errorf("%q isn't a fleet runner", key)
	}
	if err := p.stop(key); err != nil {
		return err
	}
	if _, err := p.exe("podman", "volume", "exists", key+"-docker"); err == nil {
		if _, err := p.exe("podman", "volume", "rm", "--force", key+"-docker"); err != nil {
			return err
		}
	} else if !exitCode(err, 1) {
		return err
	}
	if err := os.RemoveAll(p.acc.stateDir(key)); err != nil {
		return err
	}
	for _, f := range []string{p.acc.unitFile(key) + ".new", p.acc.unitFile(key)} {
		if err := os.Remove(f); err == nil {
			p.reload = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if runnerID != 0 {
		if err := actions_model.DeleteRunner(p.ctx, runnerID); err != nil && !errors.Is(err, util.ErrNotExist) {
			return err
		}
	}
	log.Info("runner fleet: %s removed", key)
	return nil
}

func fleetQuadlet(s runnerSpec, state string, have []string) string {
	var caches strings.Builder
	for _, c := range s.Caches {
		fmt.Fprintf(&caches, "Volume=%s:%s%s\n", c.Volume, cacheMount, c.Volume)
	}
	args := []string{"--privileged"}
	for _, l := range []struct{ controller, arg string }{
		{"memory", fmt.Sprintf("--memory %dm", s.Memory/(1024*1024))},
		{"cpu", "--cpus " + strconv.FormatFloat(s.CPU, 'f', -1, 64)},
		{"pids", "--pids-limit 4096"},
	} {
		if slices.Contains(have, l.controller) {
			args = append(args, l.arg)
		}
	}
	return fmt.Sprintf(`# Made by Anorak's runner fleet: change it in the fleet repository's runners/ folder
[Unit]
Description=Anorak fleet runner %[1]s (%[5]s)

[Container]
Image=%[2]s
ContainerName=%[1]s
Volume=%[3]s:/data
Volume=%[1]s-docker:/var/lib/docker
Volume=%[3]s/daemon.json:/etc/docker/daemon.json:ro
%[6]sEnvironment=CONFIG_FILE=/data/config.yaml
Network=slirp4netns
UIDMap=0:0:%[7]d
GIDMap=0:0:%[7]d
PodmanArgs=%[4]s

[Service]
Restart=no
TimeoutStartSec=900

[Install]
WantedBy=default.target
`, s.Key, Image, state, strings.Join(args, " "), s.Description, caches.String(), personBase) // IDs as quadlet's
}

// runnerConfig is a fleet runner's act_runner config. Pulls stay off, so a job takes the loaded image or fails. Each
// cache is mounted into every job container; valid_volumes names those mounts only, so a workflow's own volumes can't
// reach the runner's files. A long-lived runner's jobs get no Docker, through which a job could read the runner's token
// and later jobs; a per-job runner's token and Docker end with its one job.
func runnerConfig(caches []anorak_model.FleetCache, perJob bool) ([]byte, error) {
	var c struct {
		Container struct {
			ForcePull    bool     `yaml:"force_pull"`
			Options      string   `yaml:"options,omitempty"`
			ValidVolumes []string `yaml:"valid_volumes,omitempty"`
			DockerHost   string   `yaml:"docker_host,omitempty"`
		} `yaml:"container"`
	}
	var opts []string
	for _, cache := range caches {
		opts = append(opts, "-v "+cacheMount+cache.Volume+":"+cache.Path)
		c.Container.ValidVolumes = append(c.Container.ValidVolumes, cacheMount+cache.Volume)
	}
	c.Container.Options = strings.Join(opts, " ")
	if !perJob {
		c.Container.DockerHost = noJobDocker
	}
	return yaml.Marshal(&c)
}

// makeCaches makes the slot's cache volumes, which outlive its runner, and checks one that exists is the fleet's own
func (p *fleetPass) makeCaches(s *anorak_model.FleetSlot) error {
	if len(s.Caches) == 0 {
		return nil
	}
	names := make([]string, 0, len(s.Caches))
	for _, c := range s.Caches {
		if _, err := p.exe("podman", "volume", "create", "--ignore", "--label", cacheLabel+"="+s.Template, "--label", cacheKeyLabel+"="+c.Key, c.Volume); err != nil {
			return err
		}
		names = append(names, c.Volume)
	}
	out, err := p.exe("podman", append([]string{"volume", "inspect", "--format", cacheLabels}, names...)...)
	if err != nil {
		return err
	}
	have := strings.Split(strings.TrimSpace(out), "\n")
	for _, c := range s.Caches {
		if !slices.Contains(have, c.Volume+" "+s.Template+" "+c.Key) {
			return fmt.Errorf("a volume named %s exists that the fleet didn't make: remove or rename it", c.Volume)
		}
	}
	return nil
}

// removeCaches removes the fleet's cache volumes that neither the applied fleet nor any slot uses, as when a template,
// a path, its repos, refs or events left. The fleet lock is held from reading what's used to the removal, so no apply
// makes one needed again in between. Podman refuses a volume a container still mounts; the next pass tries again.
func (p *fleetPass) removeCaches() error {
	out, err := p.exe("podman", "volume", "ls", "--quiet", "--filter", "label="+cacheLabel)
	if err != nil || strings.TrimSpace(out) == "" {
		return err
	}
	out, err = p.exe("podman", append([]string{"volume", "inspect", "--format", cacheLabels}, strings.Fields(out)...)...)
	if err != nil {
		return err
	}
	return anorak_model.WithFleet(p.ctx, func(ctx context.Context) error {
		used, err := anorak_model.FleetCacheVolumes(ctx, 0)
		if err != nil {
			return err
		}
		for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
			f := strings.Fields(line)
			if len(f) != 3 || used[f[0]] || !cacheVolumeRE.MatchString(f[0]) || anorak_model.FleetCacheVolume(f[1], f[2]) != f[0] {
				continue
			}
			if _, err := p.exe("podman", "volume", "rm", f[0]); err != nil {
				log.Warn("runner fleet: cache %s: %v", f[0], err)
				continue
			}
			log.Info("runner fleet: cache %s removed", f[0])
		}
		return nil
	})
}

// loadImages loads each loading slot's built image into its runner's own Docker, a few at a time, then enables the
// runner. A runner whose Docker doesn't answer within LoadTimeout starts over: a per-job one is replaced, a long-lived
// one restarted.
func (p *fleetPass) loadImages(slots []*anorak_model.FleetSlot) []error {
	var loading []*anorak_model.FleetSlot
	var keys []string
	for _, s := range slots {
		if s.Phase == anorak_model.FleetSlotLoading {
			loading, keys = append(loading, s), append(keys, s.Key)
		}
	}
	if len(loading) == 0 {
		return nil
	}
	states, err := p.unitStates(keys)
	if err != nil {
		return []error{err}
	}
	var mu sync.Mutex
	var errs []error
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxLoads)
	for _, s := range loading {
		if exists, err := runnerExists(p.ctx, s.RunnerID); err != nil || !exists {
			if err == nil {
				err = p.toDeleting(s) // deleted by hand while it loaded
			}
			errs = append(errs, err)
			continue
		}
		since := time.Since(s.PhaseUnix.AsTime())
		active := states[s.Key] == "active"
		if !active || !DockerUp(p.ctx, s.Key) {
			switch {
			case since < LoadTimeout:
				if !active && states[s.Key] != "activating" && since > startGrace {
					p.start = append(p.start, s.Key+".service") // a long-lived one found stopped, or a stop cut its start short
				}
			case s.PerJob:
				errs = append(errs, p.toDeleting(s))
			default:
				log.Warn("runner fleet: %s: its Docker didn't answer in %s: restarting it", s.Key, LoadTimeout)
				if err := p.stop(s.Key); err != nil {
					errs = append(errs, err)
					continue
				}
				if err := anorak_model.WithFleet(p.ctx, func(ctx context.Context) error { // the new start gets a whole LoadTimeout
					return anorak_model.RestartFleetSlotLoading(ctx, s)
				}); err != nil {
					errs = append(errs, err)
					continue
				}
				p.start = append(p.start, s.Key+".service")
			}
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			err := LoadImage(p.ctx, s.Key, s.Image, func(w io.Writer) error { return ExportImage(p.ctx, s.Image, w) })
			if err == nil {
				err = anorak_model.WithFleet(p.ctx, func(ctx context.Context) error {
					_, err := anorak_model.SetFleetSlotLoaded(ctx, s)
					return err
				})
			}
			if err != nil {
				mu.Lock()
				errs = append(errs, fmt.Errorf("slot %s: loading %s: %w", s.Key, s.Image, err))
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return errs
}
