// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build unix

package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"gitea.dev/modules/json"

	"golang.org/x/sys/unix"
)

// keepCodexLogin puts back in the person's Codex home a login a pull request turn's Codex wrote in place of its link,
// under the lock Codex refreshes with, so a refreshed token is never left in a folder that goes after the turn. Only
// a whole login goes back, never an emptied or signed-out file.
func keepCodexLogin(own, person string) error {
	path := filepath.Join(own, "auth.json")
	info, err := os.Lstat(path) //nolint:gosec // the turn's own folder, which the launcher made
	if err != nil || !info.Mode().IsRegular() {
		return nil //nolint:nilerr // still the link, or no login at all
	}
	content, err := readWhole(path, 1024*1024)
	if err != nil {
		return err
	}
	if !validCodexLogin(content) {
		return errors.New("the login Codex left there is no whole login")
	}
	lock, err := os.OpenFile(filepath.Join(person, "auth.lock"), os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // the account's own Codex home
	if err != nil {
		return err
	}
	defer lock.Close()
	for i := 0; unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil; i++ {
		if i == 50 {
			return errors.New("the login's lock stayed taken")
		}
		time.Sleep(100 * time.Millisecond)
	}
	return writePrivate(filepath.Join(person, "auth.json"), content, 0o600)
}

// validCodexLogin reports whether content is a stored Codex login: its tokens or its API key.
func validCodexLogin(content []byte) bool {
	var login struct {
		Tokens map[string]any `json:"tokens"`
		Key    string         `json:"OPENAI_API_KEY"`
	}
	return json.Unmarshal(content, &login) == nil && (len(login.Tokens) > 0 || login.Key != "")
}
