// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"os"
	"path/filepath"
	"strings"
)

// codexLogin are the files of a Codex home that hold the person's sign-in: the stored login and the lock Codex takes to
// refresh it.
var codexLogin = []string{"auth.json", "auth.lock"}

// privateCodexHome makes own a pull request turn's Codex home, and its home too, so no skill of the account's reaches
// it either: empty but for links to the person's sign-in, so Codex reads and refreshes the stored login itself, never a
// copy, and none of the person's config, AGENTS.md or skills. It answers the person's Codex home, the last CODEX_HOME
// of env or the home's .codex. A sign-in kept outside auth.json, such as in a keyring, doesn't reach it, and the turn
// fails as signed out.
func privateCodexHome(env []string, home, own string) ([]string, string, error) {
	person := filepath.Join(home, ".codex")
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "CODEX_HOME="); ok && filepath.IsAbs(v) {
			person = v
		}
	}
	for _, name := range codexLogin {
		if _, err := os.Stat(filepath.Join(person, name)); err != nil { //nolint:gosec // the account's own Codex home, as its engine_env or home says
			continue // never a link that would make a file in the person's home
		}
		if err := os.Symlink(filepath.Join(person, name), filepath.Join(own, name)); err != nil {
			return nil, "", err
		}
	}
	// the login is a file, never a keyring entry keyed by this folder, which would go with it
	if err := os.WriteFile(filepath.Join(own, "config.toml"), []byte("cli_auth_credentials_store = \"file\"\n"), 0o600); err != nil { //nolint:gosec // the turn's own folder
		return nil, "", err
	}
	return append(env, "HOME="+own, "CODEX_HOME="+own), person, nil
}

// PullReviews says the sandbox runs pull request turns: it reads their diffs and starts their engines with none of the
// repository's instruction files or skills.
func (u *UnixUser) PullReviews() bool { return true }
