// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/egress"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/services/cron"

	"xorm.io/builder"
)

// ACPListURL is the official ACP list (https://agentclientprotocol.com).
var ACPListURL = "https://cdn.agentclientprotocol.com/registry/v1/latest/registry.json"

const (
	acpListMax   = 4 * 1024 * 1024
	acpListFresh = 10 * time.Minute
)

var acpListClient = func() *http.Client {
	return &http.Client{Timeout: 30 * time.Second, Transport: egress.NewSecurityPolicy("anorak-acp-list").NewHTTPTransport()}
}

// ACPListEntry is one agent on the ACP list, as the list gives it.
type ACPListEntry struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Version      string          `json:"version"`
	Description  string          `json:"description"`
	Authors      []string        `json:"authors"`
	License      string          `json:"license"`
	Repository   string          `json:"repository"`
	Website      string          `json:"website"`
	Distribution ACPDistribution `json:"distribution"`
}

// ACPDistribution is how an entry's files come: a download per kind of machine, an npm package or a PyPI one.
type ACPDistribution struct {
	Binary map[string]ACPListDownload `json:"binary,omitzero"`
	Npx    *ACPListPackage            `json:"npx,omitzero"`
	Uvx    *ACPListPackage            `json:"uvx,omitzero"`
}

type ACPListDownload struct {
	Archive string            `json:"archive"`
	Cmd     string            `json:"cmd"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	SHA256  string            `json:"sha256"`
}

type ACPListPackage struct {
	Package string            `json:"package"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
}

// BuiltIn reports whether Anorak runs the entry's agent as an engine of its own, so it can't be added from the list, and
// that engine's name, empty when Anorak has none.
func (e *ACPListEntry) BuiltIn() (engine string, ok bool) {
	engine, ok = agent.ACPBuiltins[e.ID]
	return engine, ok
}

// Missing are the kinds of machine Anorak runs agents on whose download has no checksum on the list.
func (e *ACPListEntry) Missing() []string {
	var out []string
	for _, p := range agent.ACPPlatforms() {
		if d, ok := e.Distribution.Binary[p]; ok && d.SHA256 == "" {
			out = append(out, p)
		}
	}
	return out
}

// ACPListing is the list as last read, the error of the last read when it failed (the last good list stays), and when.
type ACPListing struct {
	Entries []ACPListEntry
	Read    time.Time
	Err     string
}

var acpList struct {
	mu      sync.Mutex
	listing ACPListing
	tried   time.Time
}

// GetACPList is the ACP list, read again when the copy is older than acpListFresh.
func GetACPList(ctx context.Context) ACPListing {
	acpList.mu.Lock()
	defer acpList.mu.Unlock()
	if time.Since(acpList.tried) < acpListFresh {
		return acpList.listing
	}
	acpList.tried = time.Now()
	entries, err := fetchACPList(ctx)
	if err != nil {
		acpList.listing.Err = err.Error()
		log.Warn("%s read the ACP list: %v", logPrefix, err)
		return acpList.listing
	}
	acpList.listing = ACPListing{Entries: entries, Read: time.Now()}
	return acpList.listing
}

func fetchACPList(ctx context.Context) ([]ACPListEntry, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ACPListURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := acpListClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the ACP list answered %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, acpListMax+1))
	if err != nil {
		return nil, err
	}
	if len(body) > acpListMax {
		return nil, errors.New("the ACP list is bigger than Anorak reads")
	}
	return parseACPList(body)
}

func parseACPList(body []byte) ([]ACPListEntry, error) {
	var list struct {
		Version string         `json:"version"`
		Agents  []ACPListEntry `json:"agents"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("the ACP list isn't JSON Anorak reads: %w", err)
	}
	if list.Version == "" || len(list.Agents) == 0 {
		return nil, errors.New("the ACP list has no version or no agents")
	}
	out := slices.DeleteFunc(list.Agents, func(e ACPListEntry) bool { return !agent.ValidACPID(e.ID) || e.Name == "" })
	if len(out) == 0 {
		return nil, errors.New("the ACP list has no agent Anorak can read")
	}
	slices.SortFunc(out, func(a, b ACPListEntry) int { return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return out, nil
}

// ACPCandidate is the pin an admin would allow for an entry: for a download, each kind of machine Anorak runs agents on
// with its checksum from the list or, where the list has none, one the admin pasted from the maker's release page;
// machines with neither are left out.
func ACPCandidate(e *ACPListEntry, pasted map[string]string) (agent.ACPAgent, error) {
	pin := agent.ACPAgent{ID: e.ID, Name: e.Name, Version: e.Version, Revision: 1}
	if _, builtIn := e.BuiltIn(); builtIn {
		return pin, fmt.Errorf("%s is one of Anorak's own engines", e.Name)
	}
	if len(e.Distribution.Binary) == 0 {
		return packageCandidate(e, pin)
	}
	pin.Kind, pin.Downloads = agent.ACPBinary, map[string]agent.ACPDownload{}
	for _, p := range agent.ACPPlatforms() {
		d, ok := e.Distribution.Binary[p]
		if !ok {
			continue
		}
		sum, source := d.SHA256, agent.SourceList
		if sum == "" {
			sum, source = pasted[p], agent.SourceAdmin
		}
		if sum == "" {
			continue
		}
		pin.Downloads[p] = agent.ACPDownload{URL: d.Archive, SHA256: sum, Source: source, Cmd: d.Cmd, Args: d.Args, Env: envVars(d.Env)}
	}
	if len(pin.Downloads) == 0 {
		return pin, fmt.Errorf("the list gives no checksum for %s's downloads; paste one from its release page", e.Name)
	}
	return pin, pin.Validate()
}

func envVars(env map[string]string) []agent.EnvVar {
	out := make([]agent.EnvVar, 0, len(env))
	for name, value := range env {
		out = append(out, agent.EnvVar{Name: name, Value: value})
	}
	slices.SortFunc(out, func(a, b agent.EnvVar) int { return cmp.Compare(a.Name, b.Name) })
	return out
}

// refreshACPListVersions writes down the newest version the list shows for each allowed agent, for the Update notice.
func refreshACPListVersions(ctx context.Context) error {
	listing := GetACPList(ctx)
	if listing.Read.IsZero() {
		return nil
	}
	rows, err := anorak_model.ACPAgents(ctx)
	if err != nil {
		return err
	}
	for _, r := range rows {
		i := slices.IndexFunc(listing.Entries, func(e ACPListEntry) bool { return e.ID == r.AgentID })
		if i < 0 || listing.Entries[i].Version == r.ListVersion {
			continue
		}
		if _, err := db.GetEngine(ctx).Where(builder.Eq{"id": r.ID}).Cols("list_version").NoAutoTime().
			Update(&anorak_model.ACPAgent{ListVersion: listing.Entries[i].Version}); err != nil {
			return err
		}
	}
	return nil
}

var registerACPListTask = func() error {
	return cron.RegisterTask("anorak_acp_list_versions", &cron.BaseConfig{Enabled: true, RunAtStart: false, Schedule: "@every 1h"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error {
			return refreshACPListVersions(ctx)
		})
}

// packageCandidate is the pin of an npm or PyPI agent before its check, which works out its whole package set.
func packageCandidate(e *ACPListEntry, pin agent.ACPAgent) (agent.ACPAgent, error) {
	switch {
	case e.Distribution.Npx != nil:
		at := strings.LastIndex(e.Distribution.Npx.Package, "@")
		if at <= 0 {
			return pin, fmt.Errorf("%s's npm package names no version", e.Name)
		}
		pin.Kind = agent.ACPNpm
		pin.Package = &agent.ACPPackage{Name: e.Distribution.Npx.Package[:at], Version: e.Distribution.Npx.Package[at+1:], Args: e.Distribution.Npx.Args, Env: envVars(e.Distribution.Npx.Env)}
	case e.Distribution.Uvx != nil:
		name, version, ok := strings.Cut(e.Distribution.Uvx.Package, "==")
		if !ok {
			return pin, fmt.Errorf("%s's PyPI package names no version", e.Name)
		}
		pin.Kind = agent.ACPPyPI
		pin.Package = &agent.ACPPackage{Name: name, Version: version, Args: e.Distribution.Uvx.Args, Env: envVars(e.Distribution.Uvx.Env)}
	default:
		return pin, fmt.Errorf("the list gives %s no download Anorak takes", e.Name)
	}
	return pin, pin.ValidateCandidate()
}

// crossCheckPackage checks a package agent's set as its check wrote it down against the registry itself: the agent's
// own package's checksum must be the one npm or PyPI gives for that version, so a host can't have pinned another.
func crossCheckPackage(ctx context.Context, pin *agent.ACPAgent) error {
	p := pin.Package
	if p == nil {
		return nil
	}
	var want []string
	if pin.Kind == agent.ACPNpm {
		var lock struct {
			Packages map[string]struct {
				Integrity string `json:"integrity"`
			} `json:"packages"`
		}
		if err := json.Unmarshal([]byte(p.Lock), &lock); err != nil {
			return err
		}
		var meta struct {
			Dist struct {
				Integrity string `json:"integrity"`
			} `json:"dist"`
		}
		if err := getJSON(ctx, "https://registry.npmjs.org/"+url.PathEscape(p.Name)+"/"+url.PathEscape(p.Version), &meta); err != nil {
			return err
		}
		if got := lock.Packages["node_modules/"+p.Name].Integrity; got == "" || got != meta.Dist.Integrity {
			return fmt.Errorf("%s %s's checksum isn't the one npm gives", p.Name, p.Version)
		}
		return nil
	}
	var meta struct {
		URLs []struct {
			Digests struct {
				SHA256 string `json:"sha256"`
			} `json:"digests"`
		} `json:"urls"`
	}
	if err := getJSON(ctx, "https://pypi.org/pypi/"+url.PathEscape(p.Name)+"/"+url.PathEscape(p.Version)+"/json", &meta); err != nil {
		return err
	}
	for _, u := range meta.URLs {
		want = append(want, u.Digests.SHA256)
	}
	root := false
	for line := range strings.Lines(p.Lock) {
		if m := pinnedRequirement.FindStringSubmatch(line); m != nil {
			root = pyPINormal(m[1]) == pyPINormal(p.Name)
			continue
		}
		if h, ok := strings.CutPrefix(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(line), "\\")), "--hash=sha256:"); ok && root && !slices.Contains(want, h) {
			return fmt.Errorf("%s %s's checksum %s isn't one PyPI gives", p.Name, p.Version, h)
		}
	}
	return nil
}

var pinnedRequirement = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)(\[[^\]]*\])?==`)

func pyPINormal(name string) string {
	return strings.ToLower(regexp.MustCompile(`[-_.]+`).ReplaceAllString(name, "-"))
}

func getJSON(ctx context.Context, address string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	resp, err := acpListClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", address, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, acpListMax)).Decode(out)
}
