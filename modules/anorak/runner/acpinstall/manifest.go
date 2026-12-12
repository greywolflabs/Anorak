// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package acpinstall

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ErrChanged is an installed agent whose files aren't the ones written down when it was installed.
var ErrChanged = errors.New("the agent's installed files changed since it was installed")

// Entry is one installed file, folder or link.
type Entry struct {
	Path   string `json:"path"` // relative, with "/"
	Kind   string `json:"kind"`
	Mode   uint32 `json:"mode"` // permission bits
	Size   int64  `json:"size,omitzero"`
	SHA256 string `json:"sha256,omitzero"`
	Target string `json:"target,omitzero"`
}

// An Entry's Kind.
const (
	KindDir  = "dir"
	KindFile = "file"
	KindLink = "link"
)

// Manifest is every entry under an install folder, sorted by path.
type Manifest []Entry

// Build writes down everything under dir: each file's mode, size and sha256, each folder, and each link's target, which
// must stay inside dir. More than maxFiles entries, or anything else (a device, a socket), fails it.
func Build(dir string, maxFiles int) (Manifest, error) {
	var m Manifest
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			if !d.IsDir() {
				return fmt.Errorf("%s isn't a folder", dir)
			}
			return nil
		}
		if len(m) >= maxFiles {
			return fmt.Errorf("more than %d installed entries", maxFiles)
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		e := Entry{Path: filepath.ToSlash(rel), Mode: uint32(info.Mode().Perm() | info.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky))}
		switch t := info.Mode().Type(); {
		case t == fs.ModeDir:
			e.Kind = KindDir
		case t.IsRegular():
			e.Kind, e.Size = KindFile, info.Size()
			if e.SHA256, err = hashFile(p); err != nil {
				return err
			}
		case t == fs.ModeSymlink:
			e.Kind, e.Mode = KindLink, 0
			if e.Target, err = os.Readlink(p); err != nil {
				return err
			}
			if !insideTarget(e.Path, e.Target) && !insideTree(dir, e.Target) {
				return fmt.Errorf("the installed link %s points outside its folder", e.Path)
			}
		default:
			return fmt.Errorf("%s is neither a file, a folder nor a link", e.Path)
		}
		m = append(m, e)
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(m, func(a, b Entry) int { return cmp.Compare(a.Path, b.Path) })
	return m, nil
}

// Verify checks dir holds exactly what want wrote down, nothing more and nothing less: ErrChanged, naming the first
// entry that differs, when it doesn't.
func Verify(dir string, want Manifest) error {
	got, err := Build(dir, len(want))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrChanged, err)
	}
	for i := range max(len(got), len(want)) {
		switch {
		case i >= len(got):
			return fmt.Errorf("%w: %s is gone", ErrChanged, want[i].Path)
		case i >= len(want):
			return fmt.Errorf("%w: %s is new", ErrChanged, got[i].Path)
		case got[i] != want[i]:
			return fmt.Errorf("%w: %s differs", ErrChanged, min(got[i].Path, want[i].Path))
		}
	}
	return nil
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// insideTree reports whether an absolute link target is inside dir, as a Python virtual environment's links are.
func insideTree(dir, target string) bool {
	clean := filepath.Clean(target)
	return filepath.IsAbs(target) && strings.HasPrefix(clean, filepath.Clean(dir)+string(filepath.Separator))
}
