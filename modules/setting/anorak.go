// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import "fmt"

// AnorakAgents holds the agents settings that other modules need. ENABLED and the redaction rules are read by
// services/anorak.
var AnorakAgents = struct {
	// SavedWorkStorage keeps the work saved from removed people's workspaces, never in the repo's own object store.
	SavedWorkStorage *Storage
	SavedWorkMaxSize int64 // bytes, the largest saved bundle accepted
	// SavedWorkMaxObjectSize bounds each object git must hold in memory to check a bundle: commits, trees, tags and
	// deltas. Blobs that aren't deltas are streamed, and aren't bounded by it.
	SavedWorkMaxObjectSize int64
	// TerminalRelayURL is where the server's other processes reach this one, to carry a terminal to the process that
	// holds its host's control socket. Each process of a deployment behind a load balancer sets its own.
	TerminalRelayURL string
	// AddedRepos lets tasks change repos besides their own:
	// not an app.ini key; tests switch it off to stand for a server without it
	AddedRepos bool
}{AddedRepos: true}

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
	AnorakAgents.TerminalRelayURL = sec.Key("TERMINAL_RELAY_URL").MustString(LocalURL)
	AnorakAgents.SavedWorkStorage, err = getStorage(rootCfg, "anorak_saved_work", "", nil)
	return err
}
