// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package previewbrowser

import (
	"bytes"
	"regexp"
	"strconv"
	"sync"

	"gitea.dev/modules/anorak/agent"
)

// gateReport is the box's gate's one message to the launcher, beside the listeners when it has them.
type gateReport struct {
	Ports  []int                     `json:"ports,omitzero"`
	State  agent.PreviewBrowserState `json:"state,omitzero"`
	Detail string                    `json:"detail,omitzero"`
}

// proxyFlags send every request, localhost's too, to the gate's first listener.
func proxyFlags(port int) []string {
	return []string{"--proxy-server=http://127.0.0.1:" + strconv.Itoa(port), "--proxy-bypass-list=<-loopback>"}
}

var (
	missingLibrary = regexp.MustCompile(`error while loading shared libraries: ([A-Za-z0-9._+-]{1,96}):`)
	noNamespaces   = regexp.MustCompile(`(?i)bwrap: .*(namespace|uid map|setting up uid|operation not permitted|permission denied)`)
	noSandbox      = regexp.MustCompile(`(?i)no usable sandbox|failed to move to new namespace|zygote could not fork|sandbox.*(failed|not supported)`)
)

// reason is why a box's browser stopped before it was handed over, from what the box wrote on its standard error.
func reason(stderr []byte) (agent.PreviewBrowserState, string) {
	if m := missingLibrary.FindSubmatch(stderr); m != nil {
		return agent.PreviewBrowserNoLibraries, string(m[1])
	}
	if noNamespaces.Match(stderr) {
		return agent.PreviewBrowserNoNamespaces, ""
	}
	if noSandbox.Match(stderr) {
		return agent.PreviewBrowserNoSandbox, ""
	}
	return agent.PreviewBrowserFailed, ""
}

// tail keeps the last bytes written to it, for reason: a box's standard error, never logged.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

const tailBytes = 8 * 1024

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > tailBytes {
		t.buf = bytes.Clone(t.buf[len(t.buf)-tailBytes:])
	}
	return len(p), nil
}

func (t *tail) bytes() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return bytes.Clone(t.buf)
}
