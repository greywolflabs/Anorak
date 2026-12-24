// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// AnorakAgents holds the agents settings that other modules need. ENABLED and the redaction rules are read by
// services/anorak.
var AnorakAgents = anorakAgents{StarterProject: true, AddedRepos: true, PreviewPortFirst: 47100, PreviewPortLast: 47131, PreviewIdle: 2 * time.Hour}

type anorakAgents struct {
	// SavedWorkStorage keeps the work saved from removed people's workspaces, never in the repo's own object store.
	SavedWorkStorage *Storage
	SavedWorkMaxSize int64 // bytes, the largest saved bundle accepted
	// SavedWorkMaxObjectSize bounds each object git must hold in memory to check a bundle: commits, trees, tags and
	// deltas. Blobs that aren't deltas are streamed, and aren't bounded by it.
	SavedWorkMaxObjectSize int64
	// TerminalRelayURL is where the server's other processes reach this one, to carry a terminal to the process that
	// holds its host's control socket. Each process of a deployment behind a load balancer sets its own.
	TerminalRelayURL string
	// StarterProject is STARTER_PROJECT: everyone who may make projects gets "General questions" on their first visit
	// to Home (docs/anorak/agents.md, "Projects on Home")
	StarterProject bool
	// AddedRepos lets tasks change repos besides their own:
	// not an app.ini key; tests switch it off to stand for a server without it
	AddedRepos bool
	// PullReviews lets repositories review pull requests: not an
	// app.ini key, off until issue 1476 turns it on; tests switch it
	PullReviews bool
	// PreviewPortFirst and PreviewPortLast are PREVIEW_PORTS, the ports on ROOT_URL's host that serve tasks' apps when
	// no PREVIEW_DOMAIN is set; every one is an app's address, never Anorak's.
	PreviewPortFirst, PreviewPortLast int
	// PreviewDomain is PREVIEW_DOMAIN: each app port gets a name of its own under it instead of a port.
	PreviewDomain string
	// PreviewIdle is PREVIEW_IDLE, how long a task's app nobody looks at keeps running.
	PreviewIdle time.Duration
}

// maxPreviewPorts keeps the range, Anorak's HTTP and SSH ports within what a heartbeat's reserved_ports names (64).
const maxPreviewPorts = 60

// IsPreviewPort reports whether a port is one of PREVIEW_PORTS.
func (a *anorakAgents) IsPreviewPort(port int) bool {
	return port >= a.PreviewPortFirst && port <= a.PreviewPortLast
}

// IsPreviewHost reports whether a host name is a preview's under PREVIEW_DOMAIN.
func (a *anorakAgents) IsPreviewHost(hostname string) bool {
	return a.PreviewDomain != "" && strings.HasSuffix(strings.ToLower(hostname), "."+a.PreviewDomain)
}

func loadAnorakAgentsFrom(rootCfg ConfigProvider) (err error) {
	sec := rootCfg.Section("anorak.agents")
	AnorakAgents.SavedWorkMaxSize = sec.Key("SAVED_WORK_MAX_SIZE").MustInt64(1024 * 1024 * 1024)
	if AnorakAgents.SavedWorkMaxSize <= 0 {
		return fmt.Errorf("[anorak.agents] SAVED_WORK_MAX_SIZE must be positive, found %d", AnorakAgents.SavedWorkMaxSize)
	}
	AnorakAgents.SavedWorkMaxObjectSize = sec.Key("SAVED_WORK_MAX_OBJECT_SIZE").MustInt64(64 * 1024 * 1024)
	if AnorakAgents.SavedWorkMaxObjectSize <= 0 {
		return fmt.Errorf("[anorak.agents] SAVED_WORK_MAX_OBJECT_SIZE must be positive, found %d", AnorakAgents.SavedWorkMaxObjectSize)
	}
	AnorakAgents.StarterProject = sec.Key("STARTER_PROJECT").MustBool(true)
	AnorakAgents.TerminalRelayURL = sec.Key("TERMINAL_RELAY_URL").MustString(LocalURL)
	if AnorakAgents.PreviewPortFirst, AnorakAgents.PreviewPortLast, err = parsePreviewPorts(sec.Key("PREVIEW_PORTS").MustString("47100-47131")); err != nil {
		return err
	}
	if port, ok := anorakOwnPortIn(AnorakAgents.PreviewPortFirst, AnorakAgents.PreviewPortLast); ok {
		return fmt.Errorf("[anorak.agents] PREVIEW_PORTS must not hold Anorak's own port %d (ROOT_URL, HTTP_PORT or SSH_PORT)", port)
	}
	if AnorakAgents.PreviewDomain, err = parsePreviewDomain(sec.Key("PREVIEW_DOMAIN").String(), AppDomain); err != nil {
		return err
	}
	if AnorakAgents.PreviewIdle, err = parsePreviewIdle(sec.Key("PREVIEW_IDLE").MustString("2h")); err != nil {
		return err
	}
	AnorakAgents.SavedWorkStorage, err = getStorage(rootCfg, "anorak_saved_work", "", nil)
	return err
}

func parsePreviewIdle(v string) (time.Duration, error) {
	d, err := time.ParseDuration(strings.TrimSpace(v))
	if err != nil || d < 15*time.Minute || d > 24*time.Hour {
		return 0, fmt.Errorf("[anorak.agents] PREVIEW_IDLE must be a time from 15m to 24h, such as 2h, found %q", v)
	}
	return d, nil
}

func parsePreviewPorts(v string) (first, last int, err error) {
	a, b, ok := strings.Cut(strings.TrimSpace(v), "-")
	first, err1 := strconv.Atoi(strings.TrimSpace(a))
	last, err2 := strconv.Atoi(strings.TrimSpace(b))
	if !ok || err1 != nil || err2 != nil || first < 1024 || last > 65535 || first > last || last-first+1 > maxPreviewPorts {
		return 0, 0, fmt.Errorf("[anorak.agents] PREVIEW_PORTS must be a range like 47100-47131 of at most %d ports from 1024 to 65535, found %q", maxPreviewPorts, v)
	}
	return first, last, nil
}

// anorakOwnPortIn finds a port of Anorak's own in a preview range: a page there would be taken for a preview's.
func anorakOwnPortIn(first, last int) (int, bool) {
	own := []int{SSH.Port, SSH.ListenPort}
	if p, err := strconv.Atoi(HTTPPort); err == nil {
		own = append(own, p)
	}
	if u, err := url.Parse(AppURL); err == nil {
		if p, err := strconv.Atoi(u.Port()); err == nil {
			own = append(own, p)
		}
	}
	for _, p := range own {
		if p >= first && p <= last {
			return p, true
		}
	}
	return 0, false
}

// parsePreviewDomain checks PREVIEW_DOMAIN is a bare host name that Anorak's own isn't, nor one under it, which would
// make Anorak a preview.
func parsePreviewDomain(v, appDomain string) (string, error) {
	d := strings.ToLower(strings.TrimSpace(v))
	if d == "" {
		return "", nil
	}
	app := strings.ToLower(appDomain)
	if strings.ContainsAny(d, ":/ ") || net.ParseIP(d) != nil || !strings.Contains(d, ".") || strings.HasPrefix(d, ".") || strings.HasSuffix(d, ".") || app == d || strings.HasSuffix(app, "."+d) {
		return "", fmt.Errorf("[anorak.agents] PREVIEW_DOMAIN must be a host name that isn't Anorak's own or above it, found %q", v)
	}
	return d, nil
}
