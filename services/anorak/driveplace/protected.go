// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package driveplace

import (
	"os"
	"path/filepath"
	"strings"

	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
)

// InputError is a share address or folder Anorak refuses before trying it.
type InputError struct{ Msg string }

func (e *InputError) Error() string { return e.Msg }

func (e *InputError) Unwrap() error { return util.ErrInvalidArgument }

func inputError(msg string) error { return &InputError{Msg: msg} }

var systemFolders = []string{"/", "/etc", "/usr", "/bin", "/sbin", "/boot", "/proc", "/sys", "/dev", "/run", "/var/lib/anorak", "/lib", "/lib32", "/lib64", "/libx32"}

// ProtectedPaths are the folders a folder on the server may neither be in nor hold: Anorak's own data and the
// system's.
func ProtectedPaths() []string {
	paths := []string{
		setting.AppWorkPath, setting.AppDataPath, setting.RepoRootPath, setting.CustomPath, setting.Log.RootPath,
		setting.AnorakDocs.IndexerPath,
	}
	for _, s := range []*setting.Storage{
		setting.Attachment.Storage, setting.LFS.Storage, setting.Avatar.Storage, setting.RepoAvatar.Storage,
		setting.RepoArchive.Storage, setting.Packages.Storage, setting.Actions.LogStorage, setting.Actions.ArtifactStorage,
		setting.AnorakDocs.Storage, setting.AnorakAgents.SavedWorkStorage,
	} {
		if s != nil && s.Type == setting.LocalStorageType {
			paths = append(paths, s.Path, s.TemporaryPath)
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		paths = append(paths, home)
	}
	libs, _ := filepath.Glob("/lib*")
	return append(append(paths, systemFolders...), libs...)
}

// ServerName is the machine Anorak runs on, which isn't the one around it when Anorak runs in a VM or a container.
func ServerName() string {
	if h, err := os.Hostname(); err == nil && h != "" {
		return h
	}
	return "this server"
}

// CheckFolder checks a folder on the server: absolute, an existing folder, and after resolving links neither inside
// nor holding a protected path. It returns the resolved folder.
func CheckFolder(dir string, protected []string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", inputError("The folder must be an absolute path, such as /mnt/nas/team-docs.")
	}
	resolved, err := filepath.EvalSymlinks(filepath.Clean(dir))
	if err != nil {
		return "", inputError("There is no folder at " + dir + " on " + ServerName() + ", the machine Anorak runs on.")
	}
	if fi, err := os.Stat(resolved); err != nil || !fi.IsDir() {
		return "", inputError(dir + " on the server isn't a folder.")
	}
	for _, p := range protected {
		if p == "" || !filepath.IsAbs(p) {
			continue
		}
		for _, q := range resolvedForms(p) {
			if overlaps(resolved, q) {
				return "", inputError(dir + " is, holds or is inside a folder Anorak or the system needs (" + q + "). Mount the share somewhere of its own, such as /mnt/nas.")
			}
		}
	}
	return resolved, nil
}

// resolvedForms is the path as written and with its links resolved, which differ for a link or a moved folder.
func resolvedForms(p string) []string {
	p = filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(p); err == nil && r != p {
		return []string{p, r}
	}
	return []string{p}
}

// overlaps reports whether dir is protected, inside it, or holds it; everything is inside "/", so "/" only refuses
// itself.
func overlaps(dir, protected string) bool {
	return dir == protected || (protected != string(filepath.Separator) && within(dir, protected)) || within(protected, dir)
}

func within(child, parent string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
