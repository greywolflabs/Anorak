// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"fmt"
	"net"
	"strings"
	"time"

	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/log"
)

func init() {
	pipeline.PullReviewsOn = func() bool { return AnorakAgents.PullReviews }
}

// AnorakAgents holds the agents settings that other modules need. ENABLED and the redaction rules are read by
// services/anorak.
var AnorakAgents = anorakAgents{StarterProject: true, AddedRepos: true, PullReviews: true, PullReviewFixes: true, PreviewIdle: 2 * time.Hour}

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
	// app.ini key; tests switch it off to stand for a server without it
	PullReviews bool
	// PullReviewFixes lets people hand a review's suggested change to a coding agent (Fix with an agent,
	// issue 1477): not an app.ini key; tests switch it off to stand for a
	// server without it
	PullReviewFixes bool
	// PreviewDomain is PREVIEW_DOMAIN: each app port gets a name of its own under it, which offers the Real page beside
	// the picture.
	PreviewDomain string
	// PreviewIdle is PREVIEW_IDLE, how long a task's app nobody looks at keeps running.
	PreviewIdle time.Duration
	// GitHostsAllowHTTP is GIT_HOSTS_ALLOW_HTTP: a self-hosted GitLab may have a plain http:// address, whose sign-in
	// then crosses the network unencrypted (issue 1598, rule 13)
	GitHostsAllowHTTP bool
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
	AnorakAgents.GitHostsAllowHTTP = sec.Key("GIT_HOSTS_ALLOW_HTTP").MustBool(false)
	AnorakAgents.TerminalRelayURL = sec.Key("TERMINAL_RELAY_URL").MustString(LocalURL)
	if sec.HasKey("PREVIEW_PORTS") {
		log.Warn("[anorak.agents] PREVIEW_PORTS is no longer used: previews are pictures, and PREVIEW_DOMAIN also gives the real page")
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
