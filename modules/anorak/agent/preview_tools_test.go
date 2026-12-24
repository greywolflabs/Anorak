// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestPreviewEvents: the server's app events carry nothing but a run, real ports, a page of the app's own, a known
// reason and an exit status or signal.
func TestPreviewEvents(t *testing.T) {
	const run = "0193b2a4-7c00-7000-8000-000000000001"
	started := PreviewStarted{Run: run, Ports: []int{3000, 5173}, Path: "/", Source: AppSourceAgent, Driver: 2}
	assert.True(t, started.Valid())
	for _, bad := range []func(*PreviewStarted){
		func(d *PreviewStarted) { d.Run = "r1" },
		func(d *PreviewStarted) { d.Ports = nil },
		func(d *PreviewStarted) { d.Ports = []int{5173, 3000} },
		func(d *PreviewStarted) { d.Ports = []int{70000} },
		func(d *PreviewStarted) { d.Path = "//evil.example" },
		func(d *PreviewStarted) { d.Path = "/a\nb" },
		func(d *PreviewStarted) { d.Path = "/" + strings.Repeat("a", MaxAppPath) },
		func(d *PreviewStarted) { d.Source = "x" },
		func(d *PreviewStarted) { d.Driver = 0 },
	} {
		d := started
		bad(&d)
		assert.False(t, d.Valid(), "%+v", d)
	}
	assert.True(t, (&PreviewPorts{Run: run, Ports: []int{8080}}).Valid())
	assert.True(t, (&PreviewPorts{Run: run}).Valid(), "listening on none for the moment")
	assert.True(t, (&PreviewStopped{Run: run, Reason: AppStopExited}).Valid())
	assert.True(t, (&PreviewStopped{Run: run, Reason: AppStopTakeover}).Valid())
	assert.False(t, (&PreviewStopped{Run: run, Reason: "because"}).Valid())
	for _, s := range []string{"1", "-1", "137", "SIGKILL", "lost", "not started"} {
		assert.True(t, (&PreviewCrashed{Run: run, Status: s}).Valid(), s)
	}
	for _, s := range []string{"", "1234", "SIGkill", "segfault at 0x0", "lost it"} {
		assert.False(t, (&PreviewCrashed{Run: run, Status: s}).Valid(), s)
	}
}

// TestAppStartRequestCheck: a command as a list, a folder inside the task's, a port and a page of the app's own.
func TestAppStartRequestCheck(t *testing.T) {
	ok := AppStartRequest{Command: []string{"npm", "run", "dev"}, Dir: "web/app", Port: 5173, Path: "/settings?tab=1"}
	assert.Empty(t, ok.Check())
	for _, bad := range []AppStartRequest{
		{},
		{Command: []string{""}},
		{Command: []string{"a\x00b"}},
		{Command: make([]string, MaxAppArgs+1)},
		{Command: []string{strings.Repeat("a", MaxAppCommand)}},
		{Command: []string{"x"}, Port: 65536},
		{Command: []string{"x"}, Path: "settings"},
		{Command: []string{"x"}, Dir: "/srv"},
		{Command: []string{"x"}, Dir: "web/../.."},
		{Command: []string{"x"}, Dir: `web\app`},
	} {
		assert.NotEmpty(t, bad.Check(), "%+v", bad)
	}
}

// TestToolOptions: start_app's card offers Allow for this task, which the server keeps; other runner tools' allow once.
func TestToolOptions(t *testing.T) {
	assert.Equal(t, []ApprovalDecision{AllowOnce, AllowTask, Deny}, ToolOptions(ToolStartApp))
	assert.Equal(t, []ApprovalDecision{AllowOnce, AllowTask, Deny}, ToolOptions("mcp__anorak__"+ToolStartApp))
	assert.Equal(t, []ApprovalDecision{AllowOnce, Deny}, ToolOptions(ToolStopApp))
	assert.Equal(t, []ApprovalDecision{AllowOnce, Deny}, ToolOptions("docs_write"))
}
