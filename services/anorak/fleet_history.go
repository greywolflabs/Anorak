// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"strings"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/git/gitcmd"
)

// FleetVersionsWithRunners says which of the commits have a runners/ folder, so History offers Restore only on versions
// that had a fleet. One git call.
func FleetVersionsWithRunners(ctx context.Context, repo *repo_model.Repository, commits []string) (map[string]bool, error) {
	out := make(map[string]bool, len(commits))
	if len(commits) == 0 {
		return out, nil
	}
	var in strings.Builder
	for _, c := range commits {
		in.WriteString(c + ":" + runnerfleet.Dir + "\n")
	}
	stdout, _, err := gitcmd.NewCommand("cat-file", "--batch-check=%(objecttype)").WithStdinBytes([]byte(in.String())).WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if len(lines) != len(commits) {
		return nil, fmt.Errorf("cat-file answered %d lines for %d commits", len(lines), len(commits))
	}
	for i, c := range commits {
		out[c] = lines[i] == "tree" // "<object> missing" when it had none, blob for a file named runners
	}
	return out, nil
}
