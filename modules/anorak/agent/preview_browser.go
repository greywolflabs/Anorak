// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"errors"
	"slices"
	"unicode"
)

// ExtensionPreviewBrowser is a host whose preview browser starts (docs/anorak/agents.md, "The preview browser"): it
// shows a Preview as a picture. A host lists it only beside ExtensionPreviews, and only while its PreviewBrowser is
// ready; a server never asks a host without it for a picture.
const ExtensionPreviewBrowser = ExtensionCapabilityPrefix + "preview-browser"

// PreviewBrowserState is whether a host's preview browser can start, or why not.
type PreviewBrowserState string

const (
	PreviewBrowserReady        PreviewBrowserState = "ready"
	PreviewBrowserMissing      PreviewBrowserState = "missing"       // no build where the host looks
	PreviewBrowserOld          PreviewBrowserState = "old"           // another version than the host's pin
	PreviewBrowserNoLibraries  PreviewBrowserState = "no_libraries"  // Detail: the first library it lacks
	PreviewBrowserNoNamespaces PreviewBrowserState = "no_namespaces" // the box can't be made
	PreviewBrowserNoSandbox    PreviewBrowserState = "no_sandbox"    // Chrome's own sandbox refused to start
	PreviewBrowserUnsupported  PreviewBrowserState = "unsupported"   // a system with no build or no box
	PreviewBrowserFailed       PreviewBrowserState = "failed"
)

var previewBrowserStates = []PreviewBrowserState{
	PreviewBrowserReady, PreviewBrowserMissing, PreviewBrowserOld, PreviewBrowserNoLibraries, PreviewBrowserNoNamespaces,
	PreviewBrowserNoSandbox, PreviewBrowserUnsupported, PreviewBrowserFailed,
}

// PreviewBrowserReport is a host's preview browser as its last check found it. Detail and Account are the host's
// words, shown as plain text: the library it lacks, and the OS account the check failed for, if not the host's own.
type PreviewBrowserReport struct {
	State   PreviewBrowserState `json:"state"`
	Version string              `json:"version,omitzero"`
	Detail  string              `json:"detail,omitzero"`
	Account string              `json:"account,omitzero"`
}

// PreviewBrowserPackages are the Debian 13 and Ubuntu 24.04 packages the preview browser's build loads, under their
// 64-bit time names (t64), the only installable ones there. tools/install.sh and docker/agent-host/Containerfile
// install the same, which a test checks.
var PreviewBrowserPackages = []string{
	"libasound2t64", "libatk-bridge2.0-0t64", "libatk1.0-0t64", "libatspi2.0-0t64", "libcairo2", "libcups2t64",
	"libdbus-1-3", "libdrm2", "libexpat1", "libgbm1", "libnspr4", "libnss3", "libpango-1.0-0", "libxcomposite1",
	"libxdamage1", "libxfixes3", "libxkbcommon0", "libxrandr2", "fonts-liberation",
}

// maxPreviewBrowserText bounds each of a report's texts.
const maxPreviewBrowserText = 128

// The picture's caps a host keeps (decision 3 of issue 1617).
const (
	MaxPictureWidth      = 2560 // device pixels
	MaxPictureHeight     = 1600
	MaxPictureRatio      = 2
	DefaultPictures      = 8 // at once on a host, the admin's preview_max_pictures
	MaxPicturesOnHost    = 64
	MaxPicturesPerPerson = 4
	// MaxPictureClip bounds a copied or pasted text's whole message.
	MaxPictureClip = 1024 * 1024
	// A picture's downloads and the uploads it holds at once.
	MaxPictureFile      = 100 * 1024 * 1024
	MaxPictureDownloads = 20
	MaxDownloadBytes    = 256 * 1024 * 1024
	MaxPictureUploads   = 16
	MaxUploadBytes      = 256 * 1024 * 1024
)

// PictureView is a picture's size in CSS pixels, the screen's pixel ratio, and whether it is a phone's (touch, mobile).
type PictureView struct {
	Width  int     `json:"width"`
	Height int     `json:"height"`
	Ratio  float64 `json:"ratio"`
	Phone  bool    `json:"phone,omitzero"`
}

// Fit keeps a view within the caps: the ratio at most 2, the device pixels at most 2560 × 1600.
func (v PictureView) Fit() PictureView {
	if !(v.Ratio >= 1) { // NaN too
		v.Ratio = 1
	}
	v.Ratio = min(v.Ratio, MaxPictureRatio)
	v.Width = min(max(v.Width, 1), int(MaxPictureWidth/v.Ratio))
	v.Height = min(max(v.Height, 1), int(MaxPictureHeight/v.Ratio))
	return v
}

func plainText(s string) bool {
	return len(s) <= maxPreviewBrowserText && !slices.ContainsFunc([]rune(s), func(r rune) bool {
		return r == unicode.ReplacementChar || !unicode.IsPrint(r)
	})
}

// Validate checks a report before the server stores it.
func (r *PreviewBrowserReport) Validate() error {
	if !slices.Contains(previewBrowserStates, r.State) {
		return errors.New("preview_browser has an unknown state")
	}
	if !plainText(r.Version) || !plainText(r.Detail) || !plainText(r.Account) {
		return errors.New("preview_browser's texts are printable and at most 128 bytes")
	}
	return nil
}
