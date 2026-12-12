// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build ignore

package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"gitea.dev/build/release"
)

// Builds Anorak's release assets into an empty directory, from a tree whose frontend and embedded files are generated
// already (make release-anorak does both), with the install script stamped with the tag, checks a release directory
// against its SHA256SUMS and release.json, or says what a tag releases:
//
//	go run build/anorak-release.go -tag v1.2.3 -out dist/anorak
//	go run build/anorak-release.go -verify dist/anorak
//	go run build/anorak-release.go -tag v1.2.3-rc.1 -describe  # version=1.2.3-rc.1, prerelease=true
func main() {
	tag := flag.String("tag", "", "the release tag, like v1.2.3 or v1.2.3-rc.1")
	out := flag.String("out", "", "an empty or missing directory for the assets")
	verify := flag.String("verify", "", "check this release directory against its SHA256SUMS and release.json instead")
	describe := flag.Bool("describe", false, "print the tag's version and whether it is a pre-release, as version= and prerelease= lines")
	installer := flag.String("installer", "tools/install.sh", "the install script the release carries, stamped with the tag")
	flag.Parse()
	var err error
	if *verify != "" {
		err = release.Verify(*verify)
	} else if *describe {
		var version string
		var prerelease bool
		if version, prerelease, err = release.ParseTag(*tag); err == nil {
			fmt.Printf("version=%s\nprerelease=%t\n", version, prerelease)
		}
	} else {
		err = build(*tag, *out, *installer)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "anorak-release:", err)
		os.Exit(1)
	}
}

func build(tag, out, installer string) error {
	version, prerelease, err := release.ParseTag(tag)
	if err != nil {
		return err
	}
	if out == "" {
		return errors.New("-out is required")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	if entries, err := os.ReadDir(out); err != nil || len(entries) > 0 {
		return errors.Join(fmt.Errorf("%s must be empty, so nothing from an earlier build is published", out), err)
	}
	src, err := os.ReadFile(installer)
	if err != nil {
		return err
	}
	stamped, err := release.StampInstaller(src, tag)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, release.InstallerName), stamped, 0o755); err != nil {
		return err
	}
	m := &release.Manifest{Schema: 1, Tag: tag, Version: version, Prerelease: prerelease, BuildTags: release.BuildTags}
	if m.Commit, err = output("git", "rev-parse", "HEAD"); err != nil {
		return err
	}
	if m.Go, err = output("go", "env", "GOVERSION"); err != nil {
		return err
	}
	m.Node, _ = output("node", "--version")
	if server, repo, run := os.Getenv("GITHUB_SERVER_URL"), os.Getenv("GITHUB_REPOSITORY"), os.Getenv("GITHUB_RUN_ID"); server != "" && repo != "" && run != "" {
		m.Run = server + "/" + repo + "/actions/runs/" + run
	}
	names := []string{release.ManifestName, release.InstallerName}
	for _, t := range release.Targets {
		name := t.AssetName(version)
		path := filepath.Join(out, name)
		fmt.Println("building", name)
		cmd := exec.Command("go", "build", "-trimpath", "-tags", release.BuildTags,
			"-ldflags", "-s -w -X main.Version="+version+" -X main.Tags="+release.BuildTags, "-o", path, ".")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+t.OS, "GOARCH="+t.Arch, t.LevelVar+"="+t.Level)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("building %s: %w", name, err)
		}
		sum, size, err := release.FileSHA256(path)
		if err != nil {
			return err
		}
		m.Assets = append(m.Assets, release.Asset{Name: name, OS: t.OS, Arch: t.Arch, Level: t.Level, Size: size, SHA256: sum})
		names = append(names, name)
	}
	if err := release.WriteManifest(out, m); err != nil {
		return err
	}
	if err := release.WriteSums(out, names); err != nil {
		return err
	}
	return release.Verify(out)
}

func output(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).Output()
	return strings.TrimSpace(string(out)), err
}
