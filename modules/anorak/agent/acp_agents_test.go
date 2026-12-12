// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func goosePin() ACPAgent {
	return ACPAgent{
		ID: "goose", Name: "goose", Version: "1.62.0", Revision: 1, Kind: ACPBinary, SignIn: []string{"configure"},
		Downloads: map[string]ACPDownload{"linux-x86_64": {
			URL: "https://github.com/block/goose/releases/download/v1.62.0/goose-x86_64-unknown-linux-gnu.tar.bz2", Source: SourceList,
			SHA256: "f161f421c5ccf604b344d750dbeab85fa1b651a2fe6ea6e697f0b7a0762acdb2", Cmd: "./goose", Args: []string{"acp"},
			Env: []EnvVar{{Name: "GOOSE_TELEMETRY", Value: "off"}},
		}},
	}
}

func TestACPAgentValidate(t *testing.T) {
	ok := goosePin()
	require.NoError(t, ok.Validate())
	for name, change := range map[string]func(*ACPAgent){
		"built-in id":   func(a *ACPAgent) { a.ID = "claude-acp" },
		"engine's name": func(a *ACPAgent) { a.ID = EngineOpenCode },
		"bad id":        func(a *ACPAgent) { a.ID = "Goose" },
		"bad version":   func(a *ACPAgent) { a.Version = "latest" },
		"no revision":   func(a *ACPAgent) { a.Revision = 0 },
		"http":          func(a *ACPAgent) { setDownload(a, func(d *ACPDownload) { d.URL = "http://example.com/x" }) },
		"short sum":     func(a *ACPAgent) { setDownload(a, func(d *ACPDownload) { d.SHA256 = "abc" }) },
		"upper sum":     func(a *ACPAgent) { setDownload(a, func(d *ACPDownload) { d.SHA256 = strings.ToUpper(d.SHA256) }) },
		"cmd out":       func(a *ACPAgent) { setDownload(a, func(d *ACPDownload) { d.Cmd = "../goose" }) },
		"cmd absolute":  func(a *ACPAgent) { setDownload(a, func(d *ACPDownload) { d.Cmd = "/bin/sh" }) },
		"PATH": func(a *ACPAgent) {
			setDownload(a, func(d *ACPDownload) { d.Env = []EnvVar{{Name: "PATH", Value: "/tmp"}} })
		},
		"LD_PRELOAD": func(a *ACPAgent) {
			setDownload(a, func(d *ACPDownload) { d.Env = []EnvVar{{Name: "LD_PRELOAD", Value: "x"}} })
		},
		"unknown machine": func(a *ACPAgent) { a.Downloads["windows-x86_64"] = a.Downloads["linux-x86_64"] },
		"package too":     func(a *ACPAgent) { a.Package = &ACPPackage{} },
		"no source":       func(a *ACPAgent) { setDownload(a, func(d *ACPDownload) { d.Source = "" }) },
	} {
		t.Run(name, func(t *testing.T) {
			a := goosePin()
			change(&a)
			assert.Error(t, a.Validate())
		})
	}
	admin := goosePin()
	setDownload(&admin, func(d *ACPDownload) { d.Source = SourceAdmin })
	require.NoError(t, admin.Validate())
	two := []ACPAgent{goosePin(), goosePin()}
	assert.ErrorContains(t, ValidateACPAgents(two), "twice")
}

func setDownload(a *ACPAgent, f func(*ACPDownload)) {
	d := a.Downloads["linux-x86_64"]
	f(&d)
	a.Downloads["linux-x86_64"] = d
}

func TestACPAgentsDigest(t *testing.T) {
	assert.Empty(t, ACPAgentsDigest(nil))
	a, b := goosePin(), goosePin()
	b.ID, b.Name = "vibe", "Mistral Vibe"
	assert.Equal(t, ACPAgentsDigest([]ACPAgent{a, b}), ACPAgentsDigest([]ACPAgent{b, a}), "id order")
	c := goosePin()
	c.Revision = 2
	assert.NotEqual(t, ACPAgentsDigest([]ACPAgent{a}), ACPAgentsDigest([]ACPAgent{c}))

	for _, p := range []string{"linux-aarch64", "darwin-x86_64", "darwin-aarch64", "windows-x86_64"} {
		a.Downloads[p] = a.Downloads["linux-x86_64"]
	}
	want := ACPAgentsDigest([]ACPAgent{a})
	for range 50 { // map order varies run to run: a digest that followed it made hosts install the agent again and again
		require.Equal(t, want, ACPAgentsDigest([]ACPAgent{a}))
	}
}

func TestACPAgentsAsEngines(t *testing.T) {
	t.Cleanup(func() { SetACPAgents(nil, "") })
	pin := goosePin()
	SetACPAgents([]ACPAgent{pin}, "linux-x86_64")
	e, ok := EngineByName("goose")
	require.True(t, ok)
	assert.True(t, e.FromList)
	assert.Equal(t, "g", e.Letter, "as the agent writes its name")
	assert.Equal(t, []string{"configure"}, e.SignArgs(EngineLogin))
	assert.False(t, e.Signs(EngineLogout), "an agent's own sign-out isn't known")
	assert.False(t, e.NodeTurns)
	assert.Equal(t, []string{"acp"}, e.ACP.Args)
	assert.Equal(t, "1.62.0", e.ACP.Pinned)
	assert.True(t, e.ACP.Status.Session)
	assert.Empty(t, e.ACP.PlanVersions)
	assert.Equal(t, []string{"GOOSE_TELEMETRY=off"}, e.ACP.Env("", false))
	names := []string{}
	for _, e := range Engines() {
		names = append(names, e.Name)
	}
	assert.Equal(t, "goose", names[len(names)-1], "after Anorak's own")
	assert.NotContains(t, NodeEngines(), "goose")
	assert.False(t, Reviews("goose"), "no review turns on a list agent")
	assert.True(t, Reviews(EngineClaude))

	pin.SignIn = []string{}
	SetACPAgents([]ACPAgent{pin}, "")
	e, _ = EngineByName("goose")
	assert.True(t, e.Signs(EngineLogin), "the program alone signs in")

	pin.SignIn = nil
	SetACPAgents([]ACPAgent{pin}, "darwin-aarch64")
	e, _ = EngineByName("goose")
	assert.Nil(t, e.SignArgs(EngineLogin), "added before a sign-in command was needed")
	assert.Empty(t, e.ACP.Args, "no download for that machine")
	SetACPAgents(nil, "")
	_, ok = EngineByName("goose")
	assert.False(t, ok)
}
