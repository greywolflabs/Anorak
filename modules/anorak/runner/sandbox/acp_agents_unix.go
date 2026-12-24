// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build unix

package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner/acpinstall"
)

// useACPAgent makes an agent from the ACP list the program the launcher runs for its engine: the install the runner
// names, once its record is the one the runner installed, nothing on the way is the person's to change (outside
// ModeAccount, where the account owns it all) and its files are as installed. The install is held until release.
func (c *AdminConfig) useACPAgent(id, root, digest string) (func(), error) {
	if !c.ACPAgents {
		return nil, errors.New("the host's admin hasn't let it run agents from the ACP list")
	}
	if _, configured := c.Engines[id]; configured || !agent.ValidACPID(id) {
		return nil, fmt.Errorf("%q isn't an agent from the ACP list", id)
	}
	_, pinned := agent.EnginePin(id) // an engine of Anorak's own, installed from its pin, keeps its own settings
	uid, gid := os.Getuid(), os.Getgid()
	check := func(p string, info fs.FileInfo) error {
		if c.Mode == ModeAccount {
			return nil
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("%s: no owner", p)
		}
		mode := info.Mode()
		if int(st.Uid) == uid || mode&0o002 != 0 && mode&fs.ModeSticky == 0 || mode&0o020 != 0 && int(st.Gid) == gid {
			return fmt.Errorf("%w: the person can change %s", acpinstall.ErrChanged, p)
		}
		return nil
	}
	o, err := acpinstall.Open(root, id, digest, check)
	if err != nil {
		return nil, err
	}
	if o.Record.Platform != acpinstall.Platform() || pinned && (o.Record.Runtime != "" || !agent.IsEnginePin(o.Record.Pin)) {
		o.Release()
		return nil, fmt.Errorf("%s was installed for %s, from another pin", id, o.Record.Platform)
	}
	release := o.Release
	if o.Record.Runtime != "" { // an npm agent runs on Anorak's Node.js, checked the same way
		bin, releaseRuntime, err := acpinstall.OpenRuntime(root, o.Record.Runtime, check)
		if err != nil {
			o.Release()
			return nil, err
		}
		c.Path = bin + ":" + c.Path
		release = func() {
			releaseRuntime()
			o.Release()
		}
	}
	if c.Engines == nil {
		c.Engines = map[string]string{}
	}
	c.Engines[id] = o.Program
	if !pinned {
		agent.SetACPAgents([]agent.ACPAgent{o.Record.Pin}, o.Record.Platform)
	}
	return release, nil
}
