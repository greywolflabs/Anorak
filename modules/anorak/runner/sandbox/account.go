// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package sandbox

import (
	"bufio"
	"io"
	"os"
	"strings"
)

// shellOf is replaced in tests, which pick the shell whose profile they write.
var shellOf = loginShell

// loginShell is the shell the person's OS user logs in with, from the system's user database, when /etc/shells lists
// it and it isn't one that refuses logins, or else /bin/sh.
func loginShell(osUser string) string {
	shell, err := accountShell(osUser)
	if err != nil {
		return "/bin/sh"
	}
	listed, err := os.ReadFile("/etc/shells")
	if err != nil {
		return "/bin/sh"
	}
	return pickShell(shell, listed)
}

// pickShell is shell when listed, an /etc/shells, names it and it is an executable file that doesn't refuse logins.
func pickShell(shell string, listed []byte) string {
	if shell == "" || strings.HasSuffix(shell, "/nologin") || strings.HasSuffix(shell, "/false") {
		return "/bin/sh"
	}
	for line := range strings.SplitSeq(string(listed), "\n") {
		if strings.TrimSpace(line) == shell {
			if fi, err := os.Stat(shell); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
				return shell
			}
		}
	}
	return "/bin/sh"
}

// passwdShell is osUser's shell in a passwd file, or "" when it has no entry.
func passwdShell(r io.Reader, osUser string) string {
	for s := bufio.NewScanner(r); s.Scan(); {
		if fields := strings.Split(s.Text(), ":"); len(fields) == 7 && fields[0] == osUser {
			return fields[6]
		}
	}
	return ""
}

// dsclShell is the shell in what `dscl -read /Users/<name> UserShell` prints: on the attribute's line, or on the next
// when the value is long or holds a space.
func dsclShell(out string) string {
	lines := strings.Split(out, "\n")
	for i, line := range lines {
		value, ok := strings.CutPrefix(line, "UserShell:")
		if !ok {
			continue
		}
		if strings.TrimSpace(value) == "" && i+1 < len(lines) {
			value = lines[i+1]
		}
		return strings.TrimSpace(value)
	}
	return ""
}
