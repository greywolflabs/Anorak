// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import "os"

// accountShell is osUser's shell in /etc/passwd, which Go's os/user reads too in the release's builds, without cgo,
// so the two never disagree.
func accountShell(osUser string) (string, error) {
	f, err := os.Open("/etc/passwd")
	if err != nil {
		return "", err
	}
	defer f.Close()
	return passwdShell(f, osUser), nil
}
