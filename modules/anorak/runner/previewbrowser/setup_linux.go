// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package previewbrowser

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// The box's own bubblewrap (docs/anorak/agents.md, "The box"): a copy of the system's, which only BoxGroup may run,
// with an AppArmor profile of its own where the kernel restricts user namespaces (Ubuntu 24.04 and later), so Chrome's
// own sandbox starts inside the box. An apt hook copies it again whenever the system's changes.
const (
	BoxGroup      = "anorak-preview"
	SystemBwrap   = "/usr/bin/bwrap"
	boxProfile    = "/etc/apparmor.d/anorak-preview-box"
	boxAptHook    = "/etc/apt/apt.conf.d/50anorak-preview-box"
	restrictUsers = "/proc/sys/kernel/apparmor_restrict_unprivileged_userns"
)

// Bwrap is the box's bubblewrap in the preview browser's folder.
func Bwrap(dir string) string { return filepath.Join(dir, "bwrap") }

// SetupBox makes the box's bubblewrap in dir, as root: BoxGroup with members, the copy, its profile and the apt hook.
// Without the system's bubblewrap it does nothing, and the host says no_namespaces.
func SetupBox(ctx context.Context, dir string, members []string) error {
	if _, err := os.Stat(SystemBwrap); err != nil {
		return nil //nolint:nilerr // no bubblewrap, no box: the host's self-check says so
	}
	if !filepath.IsAbs(dir) || strings.ContainsFunc(dir, func(r rune) bool { // it goes into root's apt hook and the profile
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+", r))
	}) {
		return fmt.Errorf("the box's bubblewrap needs a folder named with letters, digits and / . _ - + only, not %q", dir)
	}
	group, err := boxGroup(ctx)
	if err != nil {
		return err
	}
	for _, m := range members {
		if err := joinGroup(ctx, m, group); err != nil {
			return err
		}
	}
	gid, err := strconv.Atoi(group.Gid)
	if err != nil {
		return err
	}
	if err := CopyBwrap(Bwrap(dir), gid); err != nil {
		return err
	}
	if _, err := os.Stat(restrictUsers); err == nil {
		if err := loadProfile(ctx, Bwrap(dir)); err != nil {
			return err
		}
	}
	if info, err := os.Stat(filepath.Dir(boxAptHook)); err == nil && info.IsDir() {
		hook := fmt.Sprintf("DPkg::Post-Invoke { \"if [ -f %[1]s ] && ! cmp -s %[2]s %[1]s; then install -o root -g %[3]s -m 0750 %[2]s %[1]s; fi\"; };\n",
			Bwrap(dir), SystemBwrap, BoxGroup)
		if err := os.WriteFile(boxAptHook, []byte(hook), 0o644); err != nil { //nolint:gosec // apt reads it as any config
			return err
		}
	}
	return nil
}

func boxGroup(ctx context.Context) (*user.Group, error) {
	if g, err := user.LookupGroup(BoxGroup); err == nil {
		return g, nil
	}
	if out, err := exec.CommandContext(ctx, "groupadd", "--system", BoxGroup).CombinedOutput(); err != nil { //nolint:forbidigo // a root setup command
		return nil, fmt.Errorf("groupadd: %w: %s", err, bytes.TrimSpace(out))
	}
	return user.LookupGroup(BoxGroup)
}

func joinGroup(ctx context.Context, name string, group *user.Group) error {
	u, err := user.Lookup(name)
	if err != nil {
		return err
	}
	if ids, err := u.GroupIds(); err == nil && slices.Contains(ids, group.Gid) {
		return nil
	}
	if out, err := exec.CommandContext(ctx, "usermod", "-a", "-G", BoxGroup, name).CombinedOutput(); err != nil { //nolint:forbidigo // a root setup command
		return fmt.Errorf("usermod: %w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

// CopyBwrap copies the system's bubblewrap to path, owned by root and gid, which alone may run it; never setuid.
func CopyBwrap(path string, gid int) error {
	b, err := os.ReadFile(SystemBwrap)
	if err != nil {
		return err
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, b, 0o600); err != nil { //nolint:gosec // root's own folder, checked in SetupBox
		return err
	}
	if err := errors.Join(os.Chown(tmp, 0, gid), os.Chmod(tmp, 0o750)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func loadProfile(ctx context.Context, bwrap string) error {
	profile := fmt.Sprintf(`# Made by Anorak: lets the preview browser's box, and Chrome's own sandbox in it, make user namespaces
abi <abi/4.0>,
include <tunables/global>

profile anorak-preview-box %s flags=(unconfined) {
  userns,
}
`, bwrap)
	if err := os.WriteFile(boxProfile, []byte(profile), 0o644); err != nil { //nolint:gosec // AppArmor's profiles are world-readable
		return err
	}
	if out, err := exec.CommandContext(ctx, "apparmor_parser", "-r", boxProfile).CombinedOutput(); err != nil { //nolint:forbidigo // a root setup command
		return fmt.Errorf("apparmor_parser: %w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

// boxBwrap is the bubblewrap a box runs: the box's own when the folder has one, refused when it differs from the
// system's (an update the apt hook didn't copy), else the system's.
func boxBwrap(dir string) (string, error) {
	own := Bwrap(dir)
	mine, err := os.ReadFile(own)
	if errors.Is(err, os.ErrNotExist) {
		return exec.LookPath("bwrap")
	}
	if err != nil {
		return "", err
	}
	system, err := os.ReadFile(SystemBwrap)
	if err != nil || !bytes.Equal(mine, system) {
		return "", errors.New("the box's bubblewrap isn't the system's")
	}
	return own, nil
}
