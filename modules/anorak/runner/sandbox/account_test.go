// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package sandbox

import (
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAccountShellParsers(t *testing.T) {
	passwd := "# local\nroot:x:0:0:root:/root:/bin/bash\nfirst.last:x:1000:1000:First,,,:/home/first.last:/usr/bin/zsh\nshort:x:1\n"
	assert.Equal(t, "/usr/bin/zsh", passwdShell(strings.NewReader(passwd), "first.last"))
	assert.Empty(t, passwdShell(strings.NewReader(passwd), "nobody"))
	assert.Empty(t, passwdShell(strings.NewReader(passwd), "short"))

	for _, c := range [][2]string{
		{"UserShell: /bin/zsh\n", "/bin/zsh"},
		{"UserShell:\n /Users/tj/My Shells/fish\n", "/Users/tj/My Shells/fish"},
		{"RecordName: tj\nUserShell: /opt/homebrew/bin/bash\n", "/opt/homebrew/bin/bash"},
		{"No such key: UserShell\n", ""},
		{"", ""},
	} {
		assert.Equal(t, c[1], dsclShell(c[0]), "%q", c[0])
	}
}

func TestPickShell(t *testing.T) {
	dir := t.TempDir()
	exe, plain := filepath.Join(dir, "exe"), filepath.Join(dir, "plain")
	require.NoError(t, os.WriteFile(exe, nil, 0o755))
	require.NoError(t, os.WriteFile(plain, nil, 0o644))
	listed := []byte("# shells\n" + exe + "\n" + plain + "\n/usr/sbin/nologin\n")
	assert.Equal(t, exe, pickShell(exe, listed))
	for _, shell := range []string{plain, "/usr/sbin/nologin", "/bin/false", ""} {
		assert.Equal(t, "/bin/sh", pickShell(shell, listed), shell)
	}
	assert.Equal(t, "/bin/sh", pickShell(exe, []byte("/bin/bash\n")))
}

// TestAccountLookupCurrent looks accounts up in the system's user database for real: the test's own, and those
// ANORAK_LOOKUP_USERS names, comma-separated, as the macOS check does with a second account.
func TestAccountLookupCurrent(t *testing.T) {
	me, err := user.Current()
	require.NoError(t, err)
	names := []string{me.Username}
	if more := os.Getenv("ANORAK_LOOKUP_USERS"); more != "" {
		names = append(names, strings.Split(more, ",")...)
	}
	for _, name := range names {
		found, err := user.Lookup(name)
		require.NoError(t, err, name)
		if name == me.Username {
			assert.Equal(t, me.Uid, found.Uid)
			assert.Equal(t, me.HomeDir, found.HomeDir)
		}
		shell, err := accountShell(name)
		require.NoError(t, err, name)
		assert.True(t, filepath.IsAbs(shell), "%s's shell %q", name, shell)
		t.Logf("%s: uid %s, home %s, shell %s, terminals run %s", name, found.Uid, found.HomeDir, shell, loginShell(name))
	}
}

// TestUTF8Env checks the programs' locale is one this system has, as perl warns otherwise
func TestUTF8Env(t *testing.T) {
	cmd := exec.Command("perl", "-e", "1")
	cmd.Env = []string{"PATH=/usr/bin:/bin", utf8Env()}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err)
	assert.Empty(t, string(out))
}
