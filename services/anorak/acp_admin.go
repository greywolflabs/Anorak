// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner/acpinstall"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// ACPAdminAgent is one row of Site Administration → Agents' box of agents from the ACP list.
type ACPAdminAgent struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Letter      string         `json:"letter"`
	Version     string         `json:"version"`
	ListVersion string         `json:"list_version,omitzero"` // a newer version the list shows
	Source      string         `json:"source"`                // where its files come from, such as github.com/block/goose
	Kind        string         `json:"kind"`
	Pasted      bool           `json:"pasted,omitzero"`  // an admin pasted a checksum the list didn't give
	Others      int            `json:"others,omitzero"`  // the packages an npm or PyPI agent pulls in besides its own
	Mode        string         `json:"mode,omitzero"`    // the session mode its turns start in
	SignIn      string         `json:"sign_in,omitzero"` // its sign-in command, program first
	AddedBy     string         `json:"added_by"`
	AddedUnix   int64          `json:"added_unix"`
	UsedBy      int            `json:"used_by"`
	On          int            `json:"on"`  // hosts that have it installed, its files as installed
	All         int            `json:"all"` // the hosts it could be on
	Hosts       []ACPAdminHost `json:"hosts"`
}

// ACPAdminHost is how an agent from the ACP list stands on one host.
type ACPAdminHost struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Platform string `json:"platform,omitzero"`
	State    string `json:"state"` // ACPInstalled, ACPOff, ACPPending or an agent.EngineInfo Problem
	Checked  int64  `json:"checked,omitzero"`
}

// An ACPAdminHost's State besides a problem.
const (
	ACPInstalled = "installed"
	ACPOff       = "off"     // the host's owner hasn't let it take agents from the list
	ACPPending   = "pending" // it takes them, and hasn't said yet how this one stands
)

// ACPAdminBox is the box's rows, with each agent's state on every active host.
func ACPAdminBox(ctx context.Context) ([]ACPAdminAgent, error) {
	rows, err := anorak_model.ACPAgents(ctx)
	if err != nil || len(rows) == 0 {
		return []ACPAdminAgent{}, err
	}
	var hosts []*anorak_model.AgentRunner
	if err := db.GetEngine(ctx).Where(builder.Neq{"state": anorak_model.HostRetiring}).OrderBy("name").Find(&hosts); err != nil {
		return nil, err
	}
	adders := map[int64]string{}
	out := make([]ACPAdminAgent, 0, len(rows))
	for _, r := range rows {
		a := ACPAdminAgent{
			ID: r.AgentID, Name: r.Pin.Name, Letter: letterOf(r.Pin.Name), Version: r.Pin.Version, Kind: r.Pin.Kind,
			Source: sourceOf(&r.Pin), AddedUnix: int64(r.CreatedUnix), Hosts: []ACPAdminHost{}, Mode: r.Pin.Mode,
			SignIn: signInCommand(&r.Pin),
		}
		if r.ListVersion != "" && r.ListVersion != r.Pin.Version {
			a.ListVersion = r.ListVersion
		}
		for _, d := range r.Pin.Downloads {
			a.Pasted = a.Pasted || d.Source == agent.SourceAdmin
		}
		if p := r.Pin.Package; p != nil && r.Pin.Kind == agent.ACPNpm {
			_, a.Others, _ = acpinstall.CheckNpmLock([]byte(p.Lock), p.Name)
		} else if p != nil {
			a.Others, _ = acpinstall.CheckRequirements(p.Lock, p.Name)
		}
		if _, ok := adders[r.AddedBy]; !ok {
			adders[r.AddedBy] = ""
			if u, err := user_model.GetUserByID(ctx, r.AddedBy); err == nil {
				adders[r.AddedBy] = u.Name
			}
		}
		a.AddedBy = adders[r.AddedBy]
		used, err := db.GetEngine(ctx).Table(new(anorak_model.AgentConnection)).Where(builder.Eq{"engine": r.AgentID, "status": anorak_model.ConnectionConnected}).
			Distinct("owner_id").Count()
		if err != nil {
			return nil, err
		}
		a.UsedBy = int(used)
		for _, h := range hosts {
			a.Hosts = append(a.Hosts, acpHostState(h, r.AgentID))
		}
		a.All = len(a.Hosts)
		a.On = len(slices.DeleteFunc(slices.Clone(a.Hosts), func(h ACPAdminHost) bool { return h.State != ACPInstalled }))
		out = append(out, a)
	}
	return out, nil
}

func acpHostState(h *anorak_model.AgentRunner, engine string) ACPAdminHost {
	out := ACPAdminHost{ID: h.ID, Name: h.Name, Platform: h.Capabilities.Platform, State: ACPOff}
	if !slices.Contains(h.Capabilities.Extensions, agent.ExtensionACPAgents) {
		return out
	}
	out.State = ACPPending
	if i := slices.IndexFunc(h.Capabilities.Engines, func(e agent.EngineInfo) bool { return e.Name == engine }); i >= 0 {
		e := h.Capabilities.Engines[i]
		out.State, out.Checked = cmp.Or(e.Problem, ACPInstalled), e.Checked
	}
	return out
}

// signInCommand is the pin's sign-in command as the admin types it, empty when it has none.
func signInCommand(pin *agent.ACPAgent) string {
	if pin.SignIn == nil {
		return ""
	}
	return strings.Join(append([]string{ACPProgram(pin)}, pin.SignIn...), " ")
}

// ACPProgram is the name of a pin's program, which its sign-in command starts with.
func ACPProgram(pin *agent.ACPAgent) string {
	for _, d := range pin.Downloads {
		return strings.TrimSuffix(path.Base(path.Clean(d.Cmd)), ".exe")
	}
	if pin.Package != nil {
		return pin.Package.Bin
	}
	return pin.ID
}

func letterOf(name string) string {
	r, _ := utf8.DecodeRuneInString(name)
	return string(r)
}

// sourceOf names where a pin's files come from: a GitHub download's repository, else the download's host.
func sourceOf(pin *agent.ACPAgent) string {
	if pin.Package != nil {
		return pin.Package.Name
	}
	for _, p := range agent.ACPPlatforms() {
		d, ok := pin.Downloads[p]
		if !ok {
			continue
		}
		u, err := url.Parse(d.URL)
		if err != nil {
			return ""
		}
		if parts := strings.Split(strings.Trim(u.Path, "/"), "/"); u.Host == "github.com" && len(parts) >= 2 {
			return u.Host + "/" + parts[0] + "/" + parts[1]
		}
		return u.Host
	}
	return ""
}

// ACPAddEntry is one agent on the ACP list, as the Add page shows it.
type ACPAddEntry struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Letter      string            `json:"letter"`
	Version     string            `json:"version"`
	Description string            `json:"description"`
	Authors     string            `json:"authors"`
	License     string            `json:"license"`
	Repository  string            `json:"repository"`
	Source      string            `json:"source,omitzero"` // where its downloads come from: GitHub, or the download's host
	BuiltIn     bool              `json:"built_in,omitzero"`
	Engine      string            `json:"engine,omitzero"` // a built-in one's engine, which Connect opens
	Added       bool              `json:"added,omitzero"`
	Package     string            `json:"package,omitzero"` // an npm or PyPI agent's package, name and version
	Kind        string            `json:"kind"`
	Platforms   []string          `json:"platforms"` // the kinds of machine Anorak runs agents on that it has a download for
	Sums        map[string]string `json:"sums"`      // their checksums the list gives
	Cmd         string            `json:"cmd,omitzero"`
	Args        []string          `json:"args,omitzero"`
}

// ACPAddList is the Add page's list: every agent on the ACP list, when it was read, and why the last read failed.
type ACPAddList struct {
	Entries []ACPAddEntry `json:"entries"`
	Read    int64         `json:"read,omitzero"`
	Error   string        `json:"error,omitzero"`
	Hosts   []ACPHost     `json:"hosts"` // where the doer can check one
}

// ACPHost is a host an admin can check an agent on.
type ACPHost struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Platform string `json:"platform,omitzero"`
}

// GetACPAddList is the Add page's list for the doer.
func GetACPAddList(ctx context.Context, doer int64) (*ACPAddList, error) {
	listing := GetACPList(ctx)
	pins, err := ACPAgentPins(ctx)
	if err != nil {
		return nil, err
	}
	out := &ACPAddList{Entries: []ACPAddEntry{}, Error: listing.Err, Hosts: []ACPHost{}}
	if !listing.Read.IsZero() {
		out.Read = listing.Read.Unix()
	}
	for i := range listing.Entries {
		e := &listing.Entries[i]
		a := ACPAddEntry{
			ID: e.ID, Name: e.Name, Letter: letterOf(e.Name), Version: e.Version, Description: e.Description, Authors: strings.Join(e.Authors, ", "),
			License: e.License, Repository: e.Repository, Platforms: []string{}, Sums: map[string]string{},
			Added: slices.ContainsFunc(pins, func(p agent.ACPAgent) bool { return p.ID == e.ID }),
		}
		a.Engine, a.BuiltIn = e.BuiltIn()
		for _, p := range agent.ACPPlatforms() {
			if d, ok := e.Distribution.Binary[p]; ok {
				if a.Source == "" {
					if u, err := url.Parse(d.Archive); err == nil {
						a.Source = util.Iif(u.Host == "github.com", "GitHub", u.Host)
					}
				}
				a.Platforms = append(a.Platforms, p)
				a.Cmd, a.Args = d.Cmd, d.Args
				if d.SHA256 != "" {
					a.Sums[p] = d.SHA256
				}
			}
		}
		a.Kind = agent.ACPBinary
		if len(a.Platforms) == 0 {
			if e.Distribution.Npx != nil {
				a.Kind, a.Package, a.Args = agent.ACPNpm, e.Distribution.Npx.Package, e.Distribution.Npx.Args
			} else if e.Distribution.Uvx != nil {
				a.Kind, a.Package, a.Args = agent.ACPPyPI, e.Distribution.Uvx.Package, e.Distribution.Uvx.Args
			}
		}
		out.Entries = append(out.Entries, a)
	}
	var hosts []*anorak_model.AgentRunner
	if err := db.GetEngine(ctx).Where(builder.Neq{"state": anorak_model.HostRetiring}).
		And(builder.In("id", builder.Select("host_id").From("anorak_agent_host_user").Where(builder.Eq{"user_id": doer}))).OrderBy("name").Find(&hosts); err != nil {
		return nil, err
	}
	for _, h := range hosts {
		if runsACPAgents(h) && AgentHostOnline(h) {
			out.Hosts = append(out.Hosts, ACPHost{ID: h.ID, Name: h.Name, Platform: h.Capabilities.Platform})
		}
	}
	return out, nil
}

// QueueACPAddCheck queues the doer's check of an entry on the list, with checksums they pasted where it gives none.
func QueueACPAddCheck(ctx context.Context, doer, hostID int64, id string, pasted map[string]string) (int64, error) {
	listing := GetACPList(ctx)
	i := slices.IndexFunc(listing.Entries, func(e ACPListEntry) bool { return e.ID == id })
	if i < 0 {
		return 0, errACPAgentGone
	}
	candidate, err := ACPCandidate(&listing.Entries[i], pasted)
	if err != nil {
		return 0, agentErr(http.StatusUnprocessableEntity, "invalid", "%v", err)
	}
	return QueueACPCheck(ctx, doer, hostID, anorak_model.ACPCheckAdd, candidate, 0)
}

// UpdateACPAgentToList queues the check that updates an agent to the version the list shows now, on the host that has
// it installed, or any host the doer can check on.
func UpdateACPAgentToList(ctx context.Context, doer int64, id string) (int64, error) {
	listing := GetACPList(ctx)
	i := slices.IndexFunc(listing.Entries, func(e ACPListEntry) bool { return e.ID == id })
	if i < 0 {
		return 0, errACPAgentGone
	}
	a, has, err := db.Get[anorak_model.ACPAgent](ctx, builder.Eq{"agent_id": id})
	if err != nil || !has {
		return 0, cmpErr(err, errACPAgentGone)
	}
	pasted := map[string]string{}
	for p, d := range a.Pin.Downloads {
		if d.Source == agent.SourceAdmin && listing.Entries[i].Version == a.Pin.Version {
			pasted[p] = d.SHA256
		}
	}
	candidate, err := ACPCandidate(&listing.Entries[i], pasted)
	if err != nil {
		return 0, agentErr(http.StatusUnprocessableEntity, "invalid", "%v", err)
	}
	list, err := GetACPAddList(ctx, doer)
	if err != nil {
		return 0, err
	}
	host := int64(0) // one that has it installed, else any the new version has a download for
	box, err := ACPAdminBox(ctx)
	if err != nil {
		return 0, err
	}
	for _, h := range list.Hosts {
		if _, ok := candidate.Downloads[h.Platform]; !ok {
			continue
		}
		installed := slices.ContainsFunc(box, func(b ACPAdminAgent) bool {
			return b.ID == id && slices.ContainsFunc(b.Hosts, func(bh ACPAdminHost) bool { return bh.ID == h.ID && bh.State == ACPInstalled })
		})
		if installed || host == 0 {
			host = h.ID
		}
		if installed {
			break
		}
	}
	if host == 0 {
		return 0, errACPHostUnmapped
	}
	return UpdateACPAgent(ctx, doer, host, candidate)
}
