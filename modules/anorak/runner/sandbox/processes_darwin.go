// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"errors"
	"os/exec"
	"strconv"
	"strings"
)

// lsofPath is macOS's lsof; a test replaces it with a stub.
var lsofPath = "/usr/sbin/lsof"

// listProcesses asks lsof for every file the programs running as uid hold: working directory, program, open files
// and mappings alike, by path.
func listProcesses(uid int) ([]procPaths, error) {
	out, err := exec.Command(lsofPath, "-n", "-P", "-w", "-a", "-u", strconv.Itoa(uid), "-F", "pcn").Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && len(out) == 0 {
		return nil, nil // nothing open at all
	}
	if err != nil {
		return nil, err
	}
	var procs []procPaths
	for line := range strings.SplitSeq(string(out), "\n") {
		if line == "" {
			continue
		}
		field, value := line[0], line[1:]
		switch {
		case field == 'p':
			pid, err := strconv.Atoi(value)
			if err != nil {
				return nil, err
			}
			procs = append(procs, procPaths{pid: pid, command: value})
		case len(procs) == 0:
			return nil, errors.New("lsof answered a file before its process")
		case field == 'c':
			procs[len(procs)-1].command = value
		case field == 'n' && strings.HasPrefix(value, "/"):
			procs[len(procs)-1].paths = append(procs[len(procs)-1].paths, value)
		}
	}
	return procs, nil
}
