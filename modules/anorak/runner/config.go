// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package runner is `anorak agent-runner`: it registers with an Anorak server, takes leased turns, runs them on an
// engine and sends back what they produce. It imports no server package, only modules/anorak/agent and modules/json,
// so it can be built on its own.
package runner

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// Config is the runner's credentials and settings, kept in a file only its own OS user can read.
type Config struct {
	URL         string `json:"url"` // the Anorak server, like https://anorak.example/
	ID          int64  `json:"id"`
	UUID        string `json:"uuid"`
	Token       string `json:"token"`
	Name        string `json:"name"`
	MaxParallel int    `json:"max_parallel"`
	SpoolDir    string `json:"spool_dir"` // unacknowledged events, so a restart sends them; next to the file by default
	// SaveSpoolReserve is the free space the spool of saved bundles always leaves on its filesystem: 1 GiB when unset,
	// none when 0. SaveSpoolMax bounds the bytes of bundles it keeps and exports it runs: no bound when 0.
	SaveSpoolReserve *int64 `json:"save_spool_reserve,omitempty"`
	SaveSpoolMax     int64  `json:"save_spool_max,omitempty"`
	// ACPAgentsDir is where the host installs agents from the ACP list, next to the file by default: apart from the
	// private spool, as the people's accounts run them.
	ACPAgentsDir string `json:"acp_agents_dir,omitempty"`
	// KeepSessions turns kept sessions on or off whatever the host's page says
	//; absent, the page's switch in each lease decides.
	KeepSessions *bool `json:"keep_sessions,omitzero"`
}

// LoadConfig reads the runner's file, refusing one that its group or others can read, since it holds the token.
func LoadConfig(path string) (*Config, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if err := checkPrivate(path, fi); err != nil {
		return nil, fmt.Errorf("it holds the runner's token: %w", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if c.URL == "" || c.UUID == "" || c.Token == "" {
		return nil, errors.New(path + " is not a registered runner's file")
	}
	if c.MaxParallel < 1 {
		c.MaxParallel = 1
	}
	if c.SaveSpoolReserve != nil && *c.SaveSpoolReserve < 0 || c.SaveSpoolMax < 0 {
		return nil, errors.New(path + ": save_spool_reserve and save_spool_max are byte counts, not negative")
	}
	if c.SpoolDir == "" {
		c.SpoolDir = path + ".spool"
	}
	if c.ACPAgentsDir == "" {
		c.ACPAgentsDir = filepath.Join(filepath.Dir(path), "acp-agents")
	}
	return &c, nil
}

// Save writes the file with mode 0600, replacing it whole.
func (c *Config) Save(path string) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".anorak-runner-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// keepsSessions is whether a turn of the lease keeps sessions: as the host's own file says, else as its page does.
func (c *Config) keepsSessions(lease *agent.Lease) bool {
	if c.KeepSessions != nil {
		return *c.KeepSessions
	}
	return lease.KeepSessions
}
