// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runnerfleet

import (
	"regexp"
	"slices"
	"strings"
)

const maxMissingCommands = 5

var (
	commandNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
	// each matches a whole line a shell or runtime prints for a command it can't find; a prefix holds no space or
	// quote, so an echoed or quoted example doesn't match
	missingRE = []*regexp.Regexp{
		regexp.MustCompile(`^(?:[^\s'"]+: (?:line \d+: )?)?(\S+): command not found$`),                         // bash
		regexp.MustCompile(`^(?:[^\s'"]*/)?(?:sh|ash|dash|busybox|[^\s'"]*\.sh): (?:\d+: )?(\S+): not found$`), // dash, busybox
		regexp.MustCompile(`^(?:[^\s'"]+: )?command not found: (\S+)$`),                                        // zsh
		regexp.MustCompile(`^env: ['‘]?([^\s'’]+)['’]?: No such file or directory$`),
		regexp.MustCompile(`^(?:[^'"]*: )?exec: "([^"\s]+)": executable file not found in \$PATH$`),            // Go's os/exec
		regexp.MustCompile(`^(?:\S+ : )?The term '([^'\s]+)' is not recognized as (?:the|a) name of a cmdlet`), // PowerShell
		regexp.MustCompile(`^'([^'\s]+)' is not recognized as an internal or external command,?$`),             // cmd.exe
	}
)

// MissingCommands lists the commands a job's log says couldn't be found, at most 5 and each once: a hint read from
// the shells' and runtimes' own messages, not a diagnosis.
func MissingCommands(log string) []string {
	var out []string
	for line := range strings.SplitSeq(log, "\n") {
		line = strings.TrimSpace(line)
		for _, re := range missingRE {
			m := re.FindStringSubmatch(line)
			if m == nil || !commandNameRE.MatchString(m[1]) || slices.Contains(out, m[1]) {
				continue
			}
			if out = append(out, m[1]); len(out) == maxMissingCommands {
				return out
			}
			break
		}
	}
	return out
}
