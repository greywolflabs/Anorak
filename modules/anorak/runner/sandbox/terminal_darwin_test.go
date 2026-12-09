// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// setsidCommand runs a command in a session of its own: macOS has no setsid(1).
const setsidCommand = "perl -MPOSIX -e 'POSIX::setsid(); exec @ARGV'"

func init() {
	// under /var/folders a test sandbox's tmux socket would pass the 104 bytes macOS takes
	_ = os.Setenv("TMPDIR", "/private/tmp")
}

// running counts the processes whose command line is exactly args, as ps shows them: arguments joined by spaces.
func running(t *testing.T, args ...string) int {
	t.Helper()
	out, err := exec.Command("/bin/ps", "-A", "-ww", "-o", "command=").Output()
	require.NoError(t, err)
	want, n := strings.Join(args, " "), 0
	for line := range strings.SplitSeq(string(out), "\n") {
		if strings.TrimSpace(line) == want {
			n++
		}
	}
	return n
}
