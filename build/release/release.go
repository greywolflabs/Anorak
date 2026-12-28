// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package release makes and checks Anorak's release assets (issue 193,
// docs/anorak/releases.md): one binary per supported platform, release.json saying how they were built, the install
// script, and SHA256SUMS over them all, which an install checks its download against.
package release

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"debug/macho"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gitea.dev/modules/json"
)

const (
	// SumsName is the checksum manifest every release carries, in sha256sum's format.
	SumsName = "SHA256SUMS"
	// ManifestName is the release's build record, which SHA256SUMS covers.
	ManifestName = "release.json"
	// BuildTags are the Go build tags of every release binary: the frontend, templates and options embedded.
	BuildTags = "bindata"
	// InstallerName is the install script a release carries, which installs that release (StampInstaller).
	InstallerName = "install.sh"
)

var (
	installerTag = regexp.MustCompile(`(?m)^release_tag=''$`)
	// the heredoc the upgrade helper goes in, empty in the repository's copy
	installerHelper = regexp.MustCompile(`(?m)^  cat <<'` + helperEnd + `'\n` + helperEnd + `$`)
)

const helperEnd = "ANORAK_UPGRADE_HELPER"

// StampInstaller writes tag into the install script src, in place of its one line setting an empty release_tag, so the
// release's copy installs that release only, and the upgrade helper (tools/upgrade-helper.sh) into its empty heredoc,
// so the release's copy sets that helper up.
func StampInstaller(src, helper []byte, tag string) ([]byte, error) {
	if _, _, err := ParseTag(tag); err != nil { // the tag goes into shell source that runs as root
		return nil, err
	}
	if n := len(installerTag.FindAllIndex(src, -1)); n != 1 {
		return nil, fmt.Errorf("the install script has %d release_tag='' lines, not one", n)
	}
	if n := len(installerHelper.FindAllIndex(src, -1)); n != 1 {
		return nil, fmt.Errorf("the install script has %d empty upgrade helper heredocs, not one", n)
	}
	lines := strings.Split(string(helper), "\n")
	if len(helper) == 0 || !bytes.HasSuffix(helper, []byte("\n")) || slices.Contains(lines, helperEnd) || installerTag.Match(helper) {
		return nil, errors.New("the upgrade helper must end with a newline and hold no " + helperEnd + " or release_tag='' line")
	}
	stamped := installerTag.ReplaceAllLiteral(src, []byte("release_tag='"+tag+"'"))
	return installerHelper.ReplaceAllLiteral(stamped, []byte("  cat <<'"+helperEnd+"'\n"+string(helper)+helperEnd)), nil
}

// A Target is a platform Anorak publishes a binary for, with the CPU level the binary needs, so it runs on any CPU of
// that architecture, including virtual ones without AVX.
type Target struct {
	OS, Arch, LevelVar, Level string
}

// Targets are the platforms an install supports.
var Targets = []Target{
	{OS: "linux", Arch: "amd64", LevelVar: "GOAMD64", Level: "v1"},
	{OS: "linux", Arch: "arm64", LevelVar: "GOARM64", Level: "v8.0"},
	{OS: "darwin", Arch: "arm64", LevelVar: "GOARM64", Level: "v8.0"}, // Apple silicon only
}

// AssetName is the target's binary in the release of version.
func (t Target) AssetName(version string) string {
	return "anorak-" + version + "-" + t.OS + "-" + t.Arch
}

var tagPattern = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\.(0|[1-9][0-9]*))?$`)

// ParseTag gives the version a release tag names, which is the tag without its leading "v", and whether it is a
// pre-release. Only vMAJOR.MINOR.PATCH, with an optional -alpha.N, -beta.N or -rc.N, is a release tag.
func ParseTag(tag string) (version string, prerelease bool, err error) {
	m := tagPattern.FindStringSubmatch(tag)
	if m == nil {
		return "", false, fmt.Errorf("%q isn't a release tag: vMAJOR.MINOR.PATCH, optionally with -alpha.N, -beta.N or -rc.N", tag)
	}
	return tag[1:], m[4] != "", nil
}

// Manifest is release.json.
type Manifest struct {
	Schema     int     `json:"schema"`
	Tag        string  `json:"tag"`
	Version    string  `json:"version"`
	Prerelease bool    `json:"prerelease"`
	Commit     string  `json:"commit"`
	Run        string  `json:"run,omitempty"` // the CI run that built it, when one did
	Go         string  `json:"go"`
	Node       string  `json:"node,omitempty"`
	BuildTags  string  `json:"build_tags"`
	Assets     []Asset `json:"assets"`
	Images     []Image `json:"images"` // added to schema 1, which only ever gains fields
}

// Asset is one binary of a release.
type Asset struct {
	Name   string `json:"name"`
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Level  string `json:"level"` // GOAMD64 or GOARM64
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// FileSHA256 is the hex SHA-256 of the file at path and its size.
func FileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// WriteManifest writes release.json into dir.
func WriteManifest(dir string, m *Manifest) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, ManifestName), append(data, '\n'), 0o644)
}

// WriteSums writes SHA256SUMS into dir over exactly the named files there: lowercase hex, two spaces, the file's name,
// one line each, sorted by name.
func WriteSums(dir string, names []string) error {
	var b strings.Builder
	for _, name := range slices.Sorted(slices.Values(names)) {
		if name != filepath.Base(name) || name == SumsName {
			return fmt.Errorf("%q can't be listed in %s", name, SumsName)
		}
		sum, _, err := FileSHA256(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%s  %s\n", sum, name)
	}
	return os.WriteFile(filepath.Join(dir, SumsName), []byte(b.String()), 0o644)
}

// ErrSums is a SHA256SUMS that doesn't match the files beside it, or isn't in its format.
var ErrSums = errors.New("the release's checksums don't match")

var sumLine = regexp.MustCompile(`^([0-9a-f]{64})  ([^/\\\s][^/\\]*)$`)

// ReadSums reads a SHA256SUMS, refusing anything but its format and a name listed twice.
func ReadSums(data []byte) (map[string]string, error) {
	sums := map[string]string{}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		m := sumLine.FindStringSubmatch(scanner.Text())
		if m == nil {
			return nil, fmt.Errorf("%w: %q isn't a checksum line", ErrSums, scanner.Text())
		}
		if _, dup := sums[m[2]]; dup {
			return nil, fmt.Errorf("%w: %s is listed twice", ErrSums, m[2])
		}
		sums[m[2]] = m[1]
	}
	return sums, scanner.Err()
}

// VerifyDir checks that dir holds exactly SHA256SUMS and the files it lists, each with its checksum.
func VerifyDir(dir string) error {
	data, err := os.ReadFile(filepath.Join(dir, SumsName))
	if err != nil {
		return err
	}
	sums, err := ReadSums(data)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var present []string
	for _, e := range entries {
		if e.Name() != SumsName {
			present = append(present, e.Name())
		}
	}
	if listed := slices.Sorted(maps.Keys(sums)); !slices.Equal(listed, present) {
		return fmt.Errorf("%w: it lists %v, the release holds %v", ErrSums, listed, present)
	}
	for name, want := range sums {
		got, _, err := FileSHA256(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("%w: %s", ErrSums, name)
		}
	}
	return nil
}

// Verify checks a release directory: SHA256SUMS over exactly its files, and release.json over its binaries and agent host
// images. It checks a directory built by the same revision, so never an older release without images.
func Verify(dir string) error {
	if err := VerifyDir(dir); err != nil {
		return err
	}
	if err := VerifyAssets(dir); err != nil {
		return err
	}
	m, err := ReadManifest(dir)
	if err != nil {
		return err
	}
	return VerifyImages(dir, m)
}

// ReadManifest reads release.json in dir.
func ReadManifest(dir string) (*Manifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, ManifestName))
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", ManifestName, err)
	}
	return &m, nil
}

// ErrAsset is a binary that release.json doesn't describe, or one that isn't built for its platform.
var ErrAsset = errors.New("the release's binaries don't match release.json")

// VerifyAssets checks that release.json in dir names one binary per target, in Targets' order and nothing else, each
// there with its size and digest and built for its platform. No runner runs macOS, so for the darwin binary this is all
// CI checks; the by-hand macOS check runs it.
func VerifyAssets(dir string) error {
	data, err := os.ReadFile(filepath.Join(dir, ManifestName))
	if err != nil {
		return err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("%w: %w", ErrAsset, err)
	}
	if len(m.Assets) != len(Targets) {
		return fmt.Errorf("%w: it lists %d binaries, not one for each of the %d targets", ErrAsset, len(m.Assets), len(Targets))
	}
	for i, t := range Targets {
		a := m.Assets[i]
		if a != (Asset{Name: t.AssetName(m.Version), OS: t.OS, Arch: t.Arch, Level: t.Level, Size: a.Size, SHA256: a.SHA256}) {
			return fmt.Errorf("%w: %s isn't the %s-%s binary of %s", ErrAsset, a.Name, t.OS, t.Arch, m.Version)
		}
		path := filepath.Join(dir, a.Name)
		sum, size, err := FileSHA256(path)
		if err != nil {
			return err
		}
		if sum != a.SHA256 || size != a.Size {
			return fmt.Errorf("%w: %s has another size or digest", ErrAsset, a.Name)
		}
		if err := checkFormat(path, t); err != nil {
			return fmt.Errorf("%w: %s: %w", ErrAsset, a.Name, err)
		}
	}
	return nil
}

const loadCmdCodeSignature = 0x1d // LC_CODE_SIGNATURE, which debug/macho has no name for

// checkFormat checks that the binary at path is an executable for t: ELF on Linux, and on macOS Mach-O with a code
// signature, without which Apple silicon won't run it (Go's linker signs it ad hoc, also when cross-compiling).
func checkFormat(path string, t Target) error {
	switch t.OS {
	case "linux":
		f, err := elf.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		if machine := map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64}[t.Arch]; f.Class != elf.ELFCLASS64 || f.Machine != machine {
			return fmt.Errorf("it's %v %v, not %v", f.Class, f.Machine, machine)
		}
	case "darwin":
		f, err := macho.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		if cpu := map[string]macho.Cpu{"arm64": macho.CpuArm64}[t.Arch]; f.Magic != macho.Magic64 || f.Cpu != cpu || f.Type != macho.TypeExec {
			return fmt.Errorf("it's a Mach-O %v %v, not a %v executable", f.Cpu, f.Type, cpu)
		}
		if !slices.ContainsFunc(f.Loads, func(l macho.Load) bool {
			raw := l.Raw()
			return len(raw) >= 4 && f.ByteOrder.Uint32(raw) == loadCmdCodeSignature
		}) {
			return errors.New("it isn't signed, and macOS on Apple silicon runs only signed programs")
		}
	default:
		return fmt.Errorf("there's no check for %s binaries", t.OS)
	}
	return nil
}
