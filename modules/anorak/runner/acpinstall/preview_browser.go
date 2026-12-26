// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package acpinstall

import "path/filepath"

// previewBrowserURL is Chrome for Testing's own download of PreviewBrowser's version.
const previewBrowserURL = "https://storage.googleapis.com/chrome-for-testing-public/159.0.8154.112/"

func previewBrowserFile(platform, sum string) RuntimeFile {
	dir := "chrome-headless-shell-" + platform
	return RuntimeFile{URL: previewBrowserURL + platform + "/" + dir + ".zip", SHA256: sum, Dir: dir}
}

// PreviewBrowser is the headless Chrome a host shows a Preview's picture with (docs/anorak/agents.md, "The preview
// browser"): Chrome for Testing's chrome-headless-shell 159.0.8154.112, each SHA-256 worked out from the archive once,
// as Google publishes none. docker/agent-host/Containerfile pins the same, which a test checks.
var PreviewBrowser = Runtime{Name: "chrome", Version: "159.0.8154.112", Files: map[string]RuntimeFile{
	"linux-x86_64":   previewBrowserFile("linux64", "698e182d4e1144476a76e1453057a7cd8b4a5532270ff8813942df620b02a802"),
	"linux-aarch64":  previewBrowserFile("linux-arm64", "c9133d3f2ab193c266b6b5611e65d30813c8168896e15d00440df4030757bd00"),
	"darwin-x86_64":  previewBrowserFile("mac-x64", "07deeee4d25bd2e561f7c5c215dd777e0d691f2088956f73d473323a8d3075a8"),
	"darwin-aarch64": previewBrowserFile("mac-arm64", "8f64b835cbc04ab0a6f6cf014fcf5b1acd97bc386045e96d5e3d8fddc9714a54"),
}}

// DefaultPreviewBrowserDir is where `agent-runner preview-browser-setup` puts PreviewBrowser, and the host looks for it,
// unless the host's admin says otherwise.
const DefaultPreviewBrowserDir = "/usr/local/lib/anorak/preview-browser"

// PreviewBrowserProgram is the program under a folder preview-browser-setup filled: its current version's.
func PreviewBrowserProgram(dir string) string {
	return filepath.Join(dir, current, "chrome-headless-shell")
}
