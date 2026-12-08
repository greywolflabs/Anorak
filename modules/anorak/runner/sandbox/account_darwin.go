// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"context"
	"fmt"
	"os/exec"
	"time"

	"gitea.dev/modules/anorak/agent"
)

// accountShell is osUser's shell in Directory Services, where macOS keeps its accounts and Go's os/user finds them
// through libSystem, also without cgo; /etc/passwd lists only the system's own.
func accountShell(osUser string) (string, error) {
	if !agent.ValidOSUser(osUser) {
		return "", fmt.Errorf("%q isn't an OS user name a sandbox may map", osUser)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second) // a directory server may not answer
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/dscl", "/Search", "-read", "/Users/"+osUser, "UserShell").Output() //nolint:forbidigo // the runner imports none of the server's process wrappers
	if err != nil {
		return "", fmt.Errorf("dscl %s: %w", osUser, err)
	}
	return dsclShell(string(out)), nil
}
