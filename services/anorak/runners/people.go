// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runners

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
)

// People's containers on a multi-user install: one per person,
// from the agent host image the install recorded (docker/agent-host), each with a uid/gid slot of its own.
const (
	PersonIDs  = 2048
	personBase = 65537 // after the account itself (0) and the 65536 IDs a container without a map gets
	slotLabel  = "sh.anorak.slot"
	ownerLabel = "sh.anorak.person"
	// personStop is how long a stop may take: Quadlet's TimeoutStopSec below, and then some
	personStop = 150 * time.Second
	// PeopleWait is how long a person's container may take to start, its image copy included, and so how long a
	// command for people's containers may wait for Podman (MayWait): a start cut short copies again from the beginning
	PeopleWait = 30 * time.Minute
)

// PeopleContracts are the image start contracts this Anorak speaks (the image's sh.anorak.agent-host.contract label)
var PeopleContracts = []int{1}

var (
	// BinaryPath is the server's binary as the install links it, which each person's host runs read-only
	BinaryPath = "/usr/local/bin/anorak"
	// ErrPeopleOff is a server whose install isn't multi-user with Podman
	ErrPeopleOff = errors.New("people's containers need a multi-user install with Podman")
	// ErrVolumeConflict is a person's volume left from another slot, which only an admin can sort out
	ErrVolumeConflict = errors.New("the person's volume belongs to another uid/gid slot")
	// LookupHost and LocalAddrs resolve ROOT_URL's name and list this machine's addresses; tests swap them
	LookupHost = net.LookupHost
	LocalAddrs = net.InterfaceAddrs

	memoryRE     = regexp.MustCompile(`^([1-9][0-9]*)([mg])$`)
	imageRE      = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	unitImageRE  = regexp.MustCompile(`(?m)^Image=([0-9a-f]{64})$`)
	duRE         = regexp.MustCompile(`^([0-9]+)\t(/.+)$`)
	personNameRE = regexp.MustCompile(`^anorak-(person|home|host)-([1-9][0-9]{0,18})$`)
)

// PersonLimits are a person's container's caps
type PersonLimits struct {
	Memory string  `json:"memory"`
	CPUs   float64 `json:"cpus"`
	Pids   int     `json:"pids"`
}

// PeopleConfig is what the install's containers.json says about people's containers
type PeopleConfig struct {
	Image     string       `json:"agent_host_image"`
	Contract  int          `json:"agent_host_image_contract"`
	MaxPeople int          `json:"max_people"`
	Limits    PersonLimits `json:"person_limits"`
	// Keep are the images a restore may want again, the install's backups', which pruning leaves
	Keep []string `json:"keep_agent_host_images"`
}

// People reads containers.json for people's containers, each time, as a later install run or an admin changes it
func People() (*PeopleConfig, error) {
	if !systemdRuns() {
		return nil, ErrUnsupported
	}
	data, err := os.ReadFile(ConfigPath)
	if err != nil {
		return nil, ErrPeopleOff
	}
	var c struct {
		Mode   string `json:"mode"`
		Engine string `json:"engine"`
		PeopleConfig
	}
	c.MaxPeople, c.Limits = 16, PersonLimits{Memory: "4g", CPUs: 2, Pids: 4096}
	if json.Unmarshal(data, &c) != nil || c.Mode != "multi" || c.Engine != "podman" {
		return nil, ErrPeopleOff
	}
	c.Keep = slices.DeleteFunc(c.Keep, func(id string) bool { return !imageRE.MatchString(id) }) // only ever protects
	return &c.PeopleConfig, c.check()
}

func (c *PeopleConfig) check() error {
	bad := func(field string, v any) error {
		return util.NewInvalidArgumentErrorf("%s in %s is %v, which people's containers can't use", field, ConfigPath, v)
	}
	switch {
	case !imageRE.MatchString(c.Image):
		return bad("agent_host_image", c.Image)
	case !slices.Contains(PeopleContracts, c.Contract):
		return util.NewInvalidArgumentErrorf("the agent host image speaks start contract %d, which this Anorak doesn't: install a release whose image it speaks", c.Contract)
	case c.MaxPeople < 1 || c.MaxPeople > 256:
		return bad("max_people", c.MaxPeople)
	case memoryBytes(c.Limits.Memory) < 512*1024*1024:
		return bad("person_limits.memory", c.Limits.Memory)
	case c.Limits.CPUs < 0.5 || c.Limits.CPUs > 64:
		return bad("person_limits.cpus", c.Limits.CPUs)
	case c.Limits.Pids < 256 || c.Limits.Pids > 65536:
		return bad("person_limits.pids", c.Limits.Pids)
	}
	return nil
}

func memoryBytes(s string) int64 {
	m := memoryRE.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || n > 1024*1024 {
		return 0
	}
	if m[2] == "g" {
		return n * 1024 * 1024 * 1024
	}
	return n * 1024 * 1024
}

func personUnitName(userID int64) string { return fmt.Sprintf("anorak-person-%d", userID) }

func personVolume(userID int64) string { return fmt.Sprintf("anorak-home-%d", userID) }

func personSecret(userID int64) string { return fmt.Sprintf("anorak-host-%d", userID) }

// SlotBase is where a slot's IDs start in the account's user namespace
func SlotBase(slot int) int { return personBase + slot*PersonIDs }

// PersonSpec is what a person's unit is made from
type PersonSpec struct {
	UserID int64
	Slot   int
	Image  string
	Limits PersonLimits
}

// personAddHost is ROOT_URL's name for --add-host, when this server is certainly the one answering there: it serves
// that name's certificate itself, or the name resolves to this machine. Then the container reaches it through Podman's
// host-gateway, also where the name's public address doesn't loop back; a proxy elsewhere is reached as people reach it.
func personAddHost() string {
	u, err := url.Parse(setting.AppURL)
	if err != nil {
		return ""
	}
	name := u.Hostname()
	if name == "" || net.ParseIP(name) != nil {
		return ""
	}
	if setting.EnableAcme { // the install's --domain: it fetches ROOT_URL's certificate itself
		return name
	}
	addrs, err := LookupHost(name)
	if err != nil {
		return ""
	}
	own, err := LocalAddrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		ip := net.ParseIP(a)
		for _, o := range own {
			if n, ok := o.(*net.IPNet); ok && ip != nil && !ip.IsLoopback() && n.IP.Equal(ip) {
				return name
			}
		}
	}
	return ""
}

// LoopbackRoot reports a ROOT_URL on this machine's loopback, which people's containers can't reach
func LoopbackRoot() (bool, error) { return loopbackRoot() }

// personUnit is a person's Quadlet unit. Its network is slirp4netns, as the runners': pasta gives the container this
// machine's own address, where ROOT_URL's would lead back into the container
func personUnit(s PersonSpec) string {
	base := strconv.Itoa(SlotBase(s.Slot))
	args := []string{
		"--secret " + personSecret(s.UserID) + ",target=anorak-host,mode=0400",
		"--uidmap 0:" + base + ":" + strconv.Itoa(PersonIDs), "--gidmap 0:" + base + ":" + strconv.Itoa(PersonIDs),
		"--memory " + s.Limits.Memory, "--memory-swap " + s.Limits.Memory,
		"--cpus " + strconv.FormatFloat(s.Limits.CPUs, 'f', -1, 64), "--pids-limit " + strconv.Itoa(s.Limits.Pids),
		"--stop-timeout 60", "--security-opt no-new-privileges",
		"--security-opt unmask=/proc/*", // the preview browser's box mounts its own /proc, which the kernel refuses while any of it is masked
	}
	if name := personAddHost(); name != "" {
		args = append(args, "--add-host "+name+":host-gateway")
	}
	return fmt.Sprintf(`# Made by Anorak: a person's agent host (docs/anorak/install.md, Containers)
[Unit]
Description=Anorak agent host of person %[1]d

[Container]
Image=%[2]s
ContainerName=%[3]s
Volume=%[4]s:/home/agent
Volume=%[5]s:/usr/local/bin/anorak:ro
Network=slirp4netns
PodmanArgs=%[6]s

[Service]
Restart=always
RestartSec=10
TimeoutStartSec=%[7]d
TimeoutStopSec=90

[Install]
WantedBy=default.target
`, s.UserID, strings.TrimPrefix(s.Image, "sha256:"), personUnitName(s.UserID), personVolume(s.UserID), BinaryPath, strings.Join(args, " "), int(PeopleWait.Seconds()))
}

// CheckPeople says why a person's container can't be made now: the limits' controllers, the binary, the image and its
// contract, and the account's user namespace holding every slot's IDs
func CheckPeople(ctx context.Context, c *PeopleConfig, image string) error {
	acc, err := CurrentAccount()
	if err != nil {
		return err
	}
	have, err := Controllers(acc.UID)
	if err != nil {
		return err
	}
	for _, need := range []string{"memory", "pids", "cpu"} {
		if !slices.Contains(have, need) {
			return fmt.Errorf("%s's user session can't limit containers' %s, which people's containers need: systemd doesn't hand it the controller", acc.Name, need)
		}
	}
	if _, err := os.Stat(BinaryPath); err != nil {
		return fmt.Errorf("people's containers run the server's binary, %s: %w", BinaryPath, err)
	}
	out, err := acc.run(ctx, "podman", "image", "inspect", "--format", `{{index .Labels "sh.anorak.agent-host.contract"}}`, strings.TrimPrefix(image, "sha256:"))
	if err != nil {
		return fmt.Errorf("the agent host image %s isn't in %s's Podman: run the install again: %w", image, acc.Name, err)
	}
	if n, err := strconv.Atoi(out); err != nil || !slices.Contains(PeopleContracts, n) {
		return fmt.Errorf("the agent host image %s speaks start contract %q, which this Anorak doesn't", image, out)
	}
	need := [2]int{personBase, SlotBase(c.MaxPeople)}
	for _, f := range []string{"/proc/self/uid_map", "/proc/self/gid_map"} {
		out, err := acc.run(ctx, "podman", "unshare", "cat", f)
		if err != nil {
			return err
		}
		if !covers(out, need) {
			return fmt.Errorf("%s's Podman maps too few subordinate IDs for %d people (%s: %s): run the install again with --max-people %d", acc.Name, c.MaxPeople, f, strings.Join(strings.Fields(out), " "), c.MaxPeople)
		}
	}
	return nil
}

// covers reports whether a uid_map's rows cover the IDs [need[0], need[1]) inside, without a gap
func covers(idMap string, need [2]int) bool {
	type row struct{ in, n int }
	var rows []row
	for line := range strings.SplitSeq(strings.TrimSpace(idMap), "\n") {
		f := strings.Fields(line)
		if len(f) != 3 {
			return false
		}
		in, err1 := strconv.Atoi(f[0])
		n, err2 := strconv.Atoi(f[2])
		if err1 != nil || err2 != nil {
			return false
		}
		rows = append(rows, row{in, n})
	}
	slices.SortFunc(rows, func(a, b row) int { return a.in - b.in })
	at := need[0]
	for _, r := range rows {
		if r.in <= at && r.in+r.n > at {
			at = r.in + r.n
		}
	}
	return at >= need[1]
}

// EnsurePersonVolume makes the person's volume, labelled with its slot, unless it is there; one labelled with another
// slot is ErrVolumeConflict, as its files belong to that slot's IDs
func EnsurePersonVolume(ctx context.Context, userID int64, slot int) error {
	acc, err := CurrentAccount()
	if err != nil {
		return err
	}
	name := personVolume(userID)
	if _, err := acc.run(ctx, "podman", "volume", "exists", name); err == nil {
		out, err := acc.run(ctx, "podman", "volume", "inspect", "--format", `{{index .Labels "`+slotLabel+`"}}`, name)
		if err != nil {
			return err
		}
		if n, err := strconv.Atoi(out); err != nil || n != slot {
			return ErrVolumeConflict
		}
		return nil
	} else if !exitCode(err, 1) {
		return err
	}
	_, err = acc.run(ctx, "podman", "volume", "create", "--label", ownerLabel+"="+strconv.FormatInt(userID, 10), "--label", slotLabel+"="+strconv.Itoa(slot), name)
	return err
}

// PersonSecretExists reports whether the person's host credentials are in Podman
func PersonSecretExists(ctx context.Context, userID int64) (bool, error) {
	acc, err := CurrentAccount()
	if err != nil {
		return false, err
	}
	if _, err := acc.run(ctx, "podman", "secret", "exists", personSecret(userID)); err == nil {
		return true, nil
	} else if !exitCode(err, 1) {
		return false, err
	}
	return false, nil
}

// WritePersonSecret replaces the person's host credentials, handed to Podman on its standard input, never an argument
func WritePersonSecret(ctx context.Context, userID int64, data []byte) error {
	if err := RemovePersonSecret(ctx, userID); err != nil {
		return err
	}
	acc, err := CurrentAccount()
	if err != nil {
		return err
	}
	if out, err := Stream.Run(ctx, acc.env(), bytes.NewReader(data), 30*time.Second, "podman", "secret", "create", personSecret(userID), "-"); err != nil {
		return fmt.Errorf("podman secret create %s: %w: %s", personSecret(userID), err, out)
	}
	return nil
}

// RemovePersonSecret removes the person's host credentials from Podman, when there
func RemovePersonSecret(ctx context.Context, userID int64) error {
	ok, err := PersonSecretExists(ctx, userID)
	if err != nil || !ok {
		return err
	}
	acc, err := CurrentAccount()
	if err != nil {
		return err
	}
	_, err = acc.run(ctx, "podman", "secret", "rm", personSecret(userID))
	return err
}

// WritePersonUnit writes the person's unit when it differs, which a running host takes at its next start
func WritePersonUnit(ctx context.Context, s PersonSpec) error {
	acc, err := CurrentAccount()
	if err != nil {
		return err
	}
	path := acc.unitFile(personUnitName(s.UserID))
	now := personUnit(s)
	old, err := os.ReadFile(path)
	if err == nil && string(old) == now && unitLoaded(ctx, acc, personUnitName(s.UserID)) {
		return nil
	}
	if err := os.MkdirAll(acc.unitDir(), 0o700); err != nil {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	if string(old) != now {
		if err := writeFile(path, []byte(now)); err != nil {
			return err
		}
	}
	if _, err := acc.run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
		_ = os.Remove(path) // so the next call writes it again and reloads
		return err
	}
	return nil
}

// unitLoaded reports whether systemd runs the unit from its current file, so a reload cut short by a crash is redone
func unitLoaded(ctx context.Context, acc Account, name string) bool {
	out, err := acc.run(ctx, "systemctl", "--user", "show", "--property=LoadState,NeedDaemonReload", name+".service")
	return err == nil && strings.Contains(out, "LoadState=loaded") && strings.Contains(out, "NeedDaemonReload=no")
}

// PersonUnitWritten reports whether the person's unit file is there
func PersonUnitWritten(userID int64) (bool, error) {
	acc, err := CurrentAccount()
	if err != nil {
		return false, err
	}
	_, err = os.Stat(acc.unitFile(personUnitName(userID)))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// StartPerson starts the person's host unless it runs
func StartPerson(ctx context.Context, userID int64) error {
	acc, err := CurrentAccount()
	if err != nil {
		return err
	}
	_, err = acc.run(ctx, "systemctl", "--user", "start", "--no-block", personUnitName(userID)+".service")
	return err
}

// StopPerson stops the person's host and returns once its container is gone, giving the host its whole stop time
func StopPerson(ctx context.Context, userID int64) error {
	acc, err := CurrentAccount()
	if err != nil {
		return err
	}
	name := personUnitName(userID)
	if out, err := Stream.Run(ctx, acc.env(), nil, personStop, "systemctl", "--user", "stop", name+".service"); err != nil && !exitCode(err, 5) { // 5: not loaded
		return fmt.Errorf("systemctl --user stop %s: %w: %s", name, err, out)
	}
	if _, err := acc.run(ctx, "podman", "container", "exists", name); err == nil {
		if out, err := Stream.Run(ctx, acc.env(), nil, personStop, "podman", "rm", "--force", "--ignore", "--time", "60", name); err != nil {
			return fmt.Errorf("podman rm %s: %w: %s", name, err, out)
		}
	} else if !exitCode(err, 1) {
		return err
	}
	return nil
}

// RemovePersonUnit stops the person's host and removes its unit
func RemovePersonUnit(ctx context.Context, userID int64) error {
	if err := StopPerson(ctx, userID); err != nil {
		return err
	}
	acc, err := CurrentAccount()
	if err != nil {
		return err
	}
	path := acc.unitFile(personUnitName(userID))
	for _, f := range []string{path + ".new", path} {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	mu.Lock() // also with the file already gone: a reload that failed after its removal is retried
	defer mu.Unlock()
	_, err = acc.run(ctx, "systemctl", "--user", "daemon-reload")
	return err
}

// RemovePersonVolume removes the person's volume, with everything in it, when there
func RemovePersonVolume(ctx context.Context, userID int64) error {
	acc, err := CurrentAccount()
	if err != nil {
		return err
	}
	name := personVolume(userID)
	if _, err := acc.run(ctx, "podman", "volume", "exists", name); err != nil {
		if exitCode(err, 1) {
			return nil
		}
		return err
	}
	_, err = acc.run(ctx, "podman", "volume", "rm", "--force", name)
	return err
}

// PersonUnit is what systemd says of a person's unit
type PersonUnit struct {
	Active  string    // ActiveState, "" when it has no unit
	Sub     string    // SubState: auto-restart while it waits to start again after failing
	Entered time.Time // when it last became active, zero when it never did
}

// Failed reports a unit that failed, or waits to start again after failing
func (u PersonUnit) Failed() bool {
	return u.Active == "failed" || u.Active == "activating" && u.Sub == "auto-restart"
}

// PersonUnitStatus reads the person's unit's state in one call
func PersonUnitStatus(ctx context.Context, userID int64) (PersonUnit, error) {
	acc, err := CurrentAccount()
	if err != nil {
		return PersonUnit{}, err
	}
	out, err := acc.run(ctx, "systemctl", "--user", "show", "--timestamp=unix", "--property=ActiveState,SubState,ActiveEnterTimestamp", personUnitName(userID)+".service")
	if err != nil {
		return PersonUnit{}, err
	}
	var u PersonUnit
	for line := range strings.Lines(out) {
		k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch k {
		case "ActiveState":
			u.Active = v
		case "SubState":
			u.Sub = v
		case "ActiveEnterTimestamp": // @<unix seconds>, empty when it never was active
			if n, err := strconv.ParseInt(strings.TrimPrefix(v, "@"), 10, 64); err == nil && n > 0 {
				u.Entered = time.Unix(n, 0)
			}
		}
	}
	return u, nil
}

// PersonUnitState is the person's unit's ActiveState, "" when it can't be read
func PersonUnitState(ctx context.Context, userID int64) string {
	u, _ := PersonUnitStatus(ctx, userID)
	return u.Active
}

// PersonObjects is what Podman and the unit folder hold of people's containers, by person
type PersonObjects struct {
	Units, Containers, Secrets map[int64]bool
	Volumes                    map[int64]string // the slot label, "" when it has none
}

// People lists the persons any of them names
func (o *PersonObjects) People() []int64 {
	var ids []int64
	for _, m := range []map[int64]bool{o.Units, o.Containers, o.Secrets} {
		for id := range m {
			ids = append(ids, id)
		}
	}
	for id := range o.Volumes {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// ListPersonObjects reads what Podman and the unit folder hold of people's containers, by their names only
func ListPersonObjects(ctx context.Context) (*PersonObjects, error) {
	acc, err := CurrentAccount()
	if err != nil {
		return nil, err
	}
	o := &PersonObjects{Units: map[int64]bool{}, Containers: map[int64]bool{}, Secrets: map[int64]bool{}, Volumes: map[int64]string{}}
	parse := func(name, kind string) int64 {
		m := personNameRE.FindStringSubmatch(name)
		if m == nil || m[1] != kind {
			return 0
		}
		id, _ := strconv.ParseInt(m[2], 10, 64)
		return id
	}
	files, err := filepath.Glob(filepath.Join(acc.unitDir(), "anorak-person-*.container"))
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if id := parse(strings.TrimSuffix(filepath.Base(f), ".container"), "person"); id > 0 {
			o.Units[id] = true
		}
	}
	out, err := acc.run(ctx, "podman", "ps", "--all", "--format", "{{.Names}}")
	if err != nil {
		return nil, err
	}
	for name := range strings.FieldsSeq(out) {
		if id := parse(name, "person"); id > 0 {
			o.Containers[id] = true
		}
	}
	if out, err = acc.run(ctx, "podman", "secret", "ls", "--format", "{{.Name}}"); err != nil {
		return nil, err
	}
	for name := range strings.FieldsSeq(out) {
		if id := parse(name, "host"); id > 0 {
			o.Secrets[id] = true
		}
	}
	if out, err = acc.run(ctx, "podman", "volume", "ls", "--format", `{{.Name}} {{index .Labels "`+slotLabel+`"}}`); err != nil {
		return nil, err
	}
	for line := range strings.SplitSeq(out, "\n") {
		name, slot, _ := strings.Cut(strings.TrimSpace(line), " ")
		if id := parse(name, "home"); id > 0 {
			o.Volumes[id] = strings.TrimSpace(slot)
		}
	}
	return o, nil
}

// WaitUserManager waits up to 5 minutes for the account's user manager, which at boot can start after the server
func WaitUserManager(ctx context.Context) error {
	acc, err := CurrentAccount()
	if err != nil {
		return err
	}
	_, cerr := Controllers(acc.UID)
	for i := 0; cerr != nil && i < 60; i++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
		_, cerr = Controllers(acc.UID)
	}
	return cerr
}

// AgentHostImage is one name of an agent host image in the account's Podman
type AgentHostImage struct{ ID, Name string }

// AgentHostImages lists the agent host images the release and the install name, as the install's purge picks them
func AgentHostImages(ctx context.Context) ([]AgentHostImage, error) {
	acc, err := CurrentAccount()
	if err != nil {
		return nil, err
	}
	out, err := acc.run(ctx, "podman", "image", "ls", "--no-trunc", "--filter", "reference=localhost/anorak-agent-host:*",
		"--filter", "label=sh.anorak.agent-host.contract", "--format", "{{.ID}} {{.Repository}}:{{.Tag}}")
	if err != nil {
		return nil, err
	}
	var images []AgentHostImage
	for line := range strings.SplitSeq(out, "\n") {
		id, name, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		id = "sha256:" + strings.TrimPrefix(id, "sha256:")
		if !imageRE.MatchString(id) || !strings.HasPrefix(name, "localhost/anorak-agent-host:") {
			return nil, fmt.Errorf("podman image ls gave %q, which isn't an agent host image", line)
		}
		images = append(images, AgentHostImage{ID: id, Name: name})
	}
	return images, nil
}

// RemoveAgentHostImage removes one name of an agent host image, unforced: the image goes with its last name, and
// stays while a container runs it
func RemoveAgentHostImage(ctx context.Context, name string) error {
	acc, err := CurrentAccount()
	if err != nil {
		return err
	}
	_, err = acc.run(ctx, "podman", "image", "rm", name)
	return err
}

// PersonUnitImages are the images people's unit files name, which a stopped unit starts again
func PersonUnitImages() (map[string]bool, error) {
	acc, err := CurrentAccount()
	if err != nil {
		return nil, err
	}
	files, err := filepath.Glob(filepath.Join(acc.unitDir(), "anorak-person-*.container*"))
	if err != nil {
		return nil, err
	}
	images := map[string]bool{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		for _, m := range unitImageRE.FindAllStringSubmatch(string(data), -1) {
			images["sha256:"+m[1]] = true
		}
	}
	return images, nil
}

// PersonVolumeSizes is the disk each person's volume uses, by person, as the account's namespace sees its files; a
// volume Podman can't measure is missing
func PersonVolumeSizes(ctx context.Context) (map[int64]int64, error) {
	acc, err := CurrentAccount()
	if err != nil {
		return nil, err
	}
	out, err := acc.run(ctx, "podman", "volume", "ls", "--filter", "label="+ownerLabel, "--format", "{{.Name}} {{.Mountpoint}}")
	if err != nil {
		return nil, err
	}
	byPath := map[string]int64{}
	args := []string{"unshare", "du", "-s", "-B1", "--"}
	for line := range strings.SplitSeq(out, "\n") {
		name, path, _ := strings.Cut(strings.TrimSpace(line), " ")
		m := personNameRE.FindStringSubmatch(name)
		if m == nil || m[1] != "home" || !safePathRE.MatchString(path) {
			continue
		}
		id, _ := strconv.ParseInt(m[2], 10, 64)
		byPath[path] = id
		args = append(args, path)
	}
	sizes := map[int64]int64{}
	if len(byPath) == 0 {
		return sizes, nil
	}
	out, _ = Stream.Run(ctx, acc.env(), nil, 2*time.Minute, "podman", args...) // du names what it can't read, and still sums the rest
	for line := range strings.SplitSeq(out, "\n") {
		if m := duRE.FindStringSubmatch(line); m != nil {
			if id, ok := byPath[m[2]]; ok {
				sizes[id], _ = strconv.ParseInt(m[1], 10, 64)
			}
		}
	}
	return sizes, nil
}
