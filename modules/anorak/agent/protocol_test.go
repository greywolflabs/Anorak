// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"fmt"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestImports keeps the package usable by the agent runner without the server's packages.
func TestImports(t *testing.T) {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
		require.NoError(t, err)
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			require.NoError(t, err)
			assert.False(t, strings.HasPrefix(path, "gitea.dev/") && path != "gitea.dev/modules/json", "%s imports %s", file, path)
		}
	}
}

func TestNegotiate(t *testing.T) {
	v, err := Negotiate(ProtocolRange{Min: 1, Max: 4})
	require.NoError(t, err)
	assert.Equal(t, 3, v)
	v, err = Negotiate(ProtocolRange{Min: 2, Max: 2})
	require.NoError(t, err)
	assert.Equal(t, 2, v, "a host from before protocol 3")
	// version 1 had personal runners, which version 2 replaced
	for _, r := range []ProtocolRange{{Min: 1, Max: 1}, {Min: 4, Max: 5}, {Min: 0, Max: 0}, {Min: 2, Max: 1}} {
		_, err := Negotiate(r)
		assert.ErrorIs(t, err, ErrUnsupportedProtocol, "%v", r)
	}
}

func TestCapabilities(t *testing.T) {
	c := Capabilities{Engines: []EngineInfo{{Name: "claude", Logins: []Login{LoginSubscription}}}}
	assert.True(t, c.Supports("claude", LoginSubscription))
	assert.False(t, c.Supports("claude", LoginAPIKey))
	assert.False(t, c.Supports("codex", LoginSubscription))
	assert.True(t, ValidExtension("ext:lint"))
	assert.False(t, ValidExtension("ext:"))
	assert.False(t, ValidExtension("lint"))

	valid := func() Capabilities {
		return Capabilities{Sandbox: SandboxUnixUser, MaxParallel: 2, Engines: []EngineInfo{{Name: "claude", Version: "2.1.0", Logins: []Login{LoginSubscription, LoginAPIKey}, Efforts: []string{"low", "max"}, Models: []ModelInfo{{ID: "opus", Name: "Opus 5.5", Efforts: []string{"low", "max"}, Default: true}, {ID: "claude-haiku-4-5"}}}}, Extensions: []string{"ext:lint"}}
	}
	c = valid()
	require.NoError(t, c.Validate())
	c.Engines = nil
	require.NoError(t, c.Validate(), "a runner without engines can register; it gets no work")
	for name, change := range map[string]func(*Capabilities){
		"sandbox":         func(c *Capabilities) { c.Sandbox = "none" },
		"max_parallel":    func(c *Capabilities) { c.MaxParallel = 0 },
		"engine name":     func(c *Capabilities) { c.Engines[0].Name = "Claude Code" },
		"duplicate":       func(c *Capabilities) { c.Engines = append(c.Engines, c.Engines[0]) },
		"login":           func(c *Capabilities) { c.Engines[0].Logins = []Login{"oauth"} },
		"no login":        func(c *Capabilities) { c.Engines[0].Logins = nil },
		"version":         func(c *Capabilities) { c.Engines[0].Version = strings.Repeat("1", 65) },
		"extension":       func(c *Capabilities) { c.Extensions = []string{"lint"} },
		"many extensions": func(c *Capabilities) { c.Extensions = slices.Repeat([]string{"ext:a"}, 33) },
		"effort":          func(c *Capabilities) { c.Engines[0].Efforts = []string{"--max"} },
		"repeated effort": func(c *Capabilities) { c.Engines[0].Efforts = []string{"low", "low"} },
		"many efforts":    func(c *Capabilities) { c.Engines[0].Efforts = slices.Repeat([]string{"a"}, 9) },
		"model id":        func(c *Capabilities) { c.Engines[0].Models[1].ID = "--model" },
		"no model id":     func(c *Capabilities) { c.Engines[0].Models[1].ID = "" },
		"model name":      func(c *Capabilities) { c.Engines[0].Models[1].Name = "Opus\n5" },
		"bidi model name": func(c *Capabilities) { c.Engines[0].Models[1].Name = "Opus\u202e5" },
		"model effort":    func(c *Capabilities) { c.Engines[0].Models[1].Efforts = []string{"High"} },
		"repeated model":  func(c *Capabilities) { c.Engines[0].Models[1].ID = "opus" },
		"many models": func(c *Capabilities) {
			for i := range MaxEngineModels {
				c.Engines[0].Models = append(c.Engines[0].Models, ModelInfo{ID: fmt.Sprint("m", i)})
			}
		},
	} {
		c := valid()
		change(&c)
		assert.Error(t, c.Validate(), name)
	}

	models := []ModelInfo{{ID: "a", Efforts: []string{"low", "high"}}, {ID: "--b"}, {ID: "a"}, {ID: "c", Efforts: []string{"high", "max"}}}
	assert.Equal(t, []ModelInfo{models[0], models[3]}, CleanModels(models), "the invalid and repeated left out")
	assert.Equal(t, []string{"low", "high", "max"}, ModelEfforts(models))
	big := make([]ModelInfo, 0, 64)
	for i := range 64 {
		big = append(big, ModelInfo{ID: fmt.Sprint("m", i)})
	}
	assert.Len(t, CleanModels(big), MaxEngineModels)

	hostModels := func(c *Capabilities) { // ~12 KiB of models for each of 3 engines
		c.Engines = c.Engines[:1]
		for i := range 3 {
			e := EngineInfo{Name: fmt.Sprint("e", i), Logins: []Login{LoginAPIKey}}
			for j := range 30 {
				var efforts []string
				for k := range 8 {
					efforts = append(efforts, fmt.Sprintf("e%015d", k))
				}
				e.Models = append(e.Models, ModelInfo{ID: fmt.Sprintf("m%03d%s", j, strings.Repeat("x", 120)), Name: strings.Repeat("n", 64), Efforts: efforts})
			}
			c.Engines = append(c.Engines, e)
		}
	}
	c = valid()
	hostModels(&c)
	assert.ErrorContains(t, c.Validate(), "bytes of models", "within each engine's bounds, beyond the host's")

	m, ok := SanitizeModel(ModelInfo{ID: "opus", Name: "Opus\u202e 5\x00\xff" + strings.Repeat("é", 40), Efforts: []string{"low", "High", "low", "", "a", "b", "c", "d", "e", "f", "g", "h"}, Default: true})
	require.True(t, ok)
	assert.True(t, m.Valid())
	assert.Equal(t, "Opus 5"+strings.Repeat("é", 29), m.Name, "without format or control characters, cut whole")
	assert.Equal(t, []string{"low", "a", "b", "c", "d", "e", "f", "g"}, m.Efforts)
	assert.True(t, m.Default)
	_, ok = SanitizeModel(ModelInfo{ID: "--model"})
	assert.False(t, ok)
}

// TestSettingsValues: a model can't pass for a flag, an effort is a short lowercase word, and both may be empty.
func TestSettingsValues(t *testing.T) {
	for _, m := range []string{"", "opus", "opus[1m]", "claude-opus-5-5", "gpt-6.2-sol", "provider/model:tag"} {
		assert.True(t, ValidModel(m), m)
	}
	for _, m := range []string{"-rf", "--model", " opus", "opus model", strings.Repeat("a", 129), "o\npus"} {
		assert.False(t, ValidModel(m), m)
	}
	assert.True(t, ValidEffort(""))
	assert.True(t, ValidEffort("xhigh"))
	assert.False(t, ValidEffort("High"))
	assert.False(t, ValidEffort("-high"))
	assert.True(t, (&ContextWindow{UsedTokens: 122_000, WindowTokens: 200_000}).Valid())
	assert.False(t, (&ContextWindow{UsedTokens: -1}).Valid())
}

func TestNames(t *testing.T) {
	assert.Equal(t, "refs/anorak/tasks/42", TaskRef(42))
	assert.Equal(t, "task/42-add-dark-mode-toggle", TaskBranch(42, "Add dark mode toggle!"))
	assert.Equal(t, "task/7", TaskBranch(7, "✦ ✦"))
	assert.Equal(t, "fix-the-c-parser", Slug("  Fix the C++ parser  "))
	long := Slug(strings.Repeat("abcd ", 20))
	assert.LessOrEqual(t, len(long), 40)
	assert.False(t, strings.HasSuffix(long, "-"))
}

// TestValidateReport reads a heartbeat by its own report format: format 2's workspaces and users without UIDs, format
// 3's inventory, users' UIDs and unknown users, never the other's.
func TestValidateReport(t *testing.T) {
	ws := WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 7, Kind: WorkspaceBuild, Task: 1, Gen: 1}
	entry := InventoryEntry{WorkspaceReport: ws, State: "ready"}
	require.NoError(t, ValidateReport(&HeartbeatRequest{Workspaces: []WorkspaceReport{ws}}))
	require.NoError(t, ValidateReport(&HeartbeatRequest{ReportFormat: ReportFormat3, Inventory: []InventoryEntry{entry}, UsersUnknown: true}))
	for name, req := range map[string]HeartbeatRequest{
		"inventory in format 2":     {Inventory: []InventoryEntry{entry}},
		"unknown users in format 2": {UsersUnknown: true},
		"workspaces in format 3":    {ReportFormat: ReportFormat3, Workspaces: []WorkspaceReport{ws}},
		"an unknown format":         {ReportFormat: 4},
	} {
		require.Error(t, ValidateReport(&req), name)
	}
	big := entry
	big.Quarantine = "7-" + strings.Repeat("a", MaxInventoryBytes) + "-1"
	require.ErrorContains(t, ValidateReport(&HeartbeatRequest{ReportFormat: ReportFormat3, Inventory: []InventoryEntry{big}}), "bytes")
	users := []HostUser{{ID: 2, OSUser: "anorak-u2", UID: 1002}, {ID: 4, OSUser: "anorak-u4", UID: -1}}
	require.NoError(t, ValidateHostUsers(users, ReportFormat3))
	require.Error(t, ValidateHostUsers(users, ReportFormat2), "format 2 names no UIDs")
	require.Error(t, ValidateHostUsers([]HostUser{{ID: 2, OSUser: "anorak-u2", UID: -2}}, ReportFormat3))
	assert.True(t, ValidOSUser("first.last"), "macOS and directory accounts")
	for _, name := range []string{".hidden", "..", "a/b", "First", strings.Repeat("a", 33)} {
		assert.False(t, ValidOSUser(name), name)
	}
}

// TestValidateInventory takes a host's workspaces, mirrors and quarantined folders with where each stands, each named
// once, and only an unattributed mirror without a person or UID.
func TestValidateInventory(t *testing.T) {
	ws := WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 7, Kind: WorkspaceBuild, Task: 1, Gen: 1}
	mirror := WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 7, Kind: WorkspaceMirror, Gen: 2}
	unattributed := WorkspaceReport{OSUser: "anorak-u2", OSUID: -1, Repo: 7, Kind: WorkspaceMirror, Gen: 3}
	valid := []InventoryEntry{
		{WorkspaceReport: ws, State: "draining", Operation: "0190d9b3-0000-7000-8000-000000000001", Blocker: &Blocker{Code: BlockerSpoolFull, Detail: "no room"}},
		{WorkspaceReport: mirror, State: "refused", Blocker: &Blocker{Code: BlockerAccountCollision}},
		{WorkspaceReport: unattributed, State: "ready", Blocker: &Blocker{Code: BlockerUnattributed}},
		{WorkspaceReport: ws, Quarantine: "7-build-1-1", Blocker: &Blocker{Code: BlockerQuarantined, Detail: "/sandbox/worktrees/.damaged/7-build-1-1"}},
	}
	require.NoError(t, ValidateInventory(valid))
	require.Error(t, ValidateInventory(make([]InventoryEntry, MaxWorkspaces+1)))
	for name, change := range map[string]func(*InventoryEntry){
		"twice":                     func(e *InventoryEntry) { *e = valid[0] },
		"no person":                 func(e *InventoryEntry) { e.Person = 0 },
		"no UID":                    func(e *InventoryEntry) { e.OSUID = -1 },
		"a mirror's task":           func(e *InventoryEntry) { e.Kind, e.Task = WorkspaceMirror, 1 },
		"a quarantined mirror":      func(e *InventoryEntry) { e.Kind, e.Task, e.Quarantine = WorkspaceMirror, 0, "7-m-1" },
		"another repo's quarantine": func(e *InventoryEntry) { e.Quarantine = "8-build-1-1" },
		"a quarantine reaching out": func(e *InventoryEntry) { e.Quarantine = "7-x/../../mirrors/7.git" },
		"a quarantine too long":     func(e *InventoryEntry) { e.Quarantine = "7-" + strings.Repeat("a", 252) + "-1" },
		"no state":                  func(e *InventoryEntry) { e.State = "" },
		"an unknown state":          func(e *InventoryEntry) { e.State = "lost" },
		"an unknown blocker":        func(e *InventoryEntry) { e.Blocker = &Blocker{Code: "broken"} },
		"a long detail": func(e *InventoryEntry) {
			e.Blocker = &Blocker{Code: BlockerSpoolFull, Detail: strings.Repeat("x", MaxBlockerDetail+1)}
		},
		"a detail that isn't UTF-8":     func(e *InventoryEntry) { e.Blocker = &Blocker{Code: BlockerSpoolFull, Detail: "\xff"} },
		"a long operation":              func(e *InventoryEntry) { e.Operation = strings.Repeat("x", 65) },
		"an attributed mirror's UID -1": func(e *InventoryEntry) { e.WorkspaceReport, e.Blocker = mirror, nil; e.OSUID = -1 },
	} {
		e := InventoryEntry{WorkspaceReport: ws, State: "ready", Quarantine: ""}
		e.Task = 2
		change(&e)
		require.Error(t, ValidateInventory([]InventoryEntry{valid[0], e}), name)
	}
}

func TestValidOperation(t *testing.T) {
	for _, op := range []string{"0190d9b3-0000-7000-8000-000000000001", "op-1"} {
		assert.True(t, ValidOperation(op), op)
	}
	for _, op := range []string{"", ".", "..", "a/b", "../x", "-x", strings.Repeat("a", 65)} {
		assert.False(t, ValidOperation(op), op)
	}
}

// TestCleanGitName: an author name keeps what git takes in an ident, within MaxAuthorBytes on a character boundary, and
// Usable takes only an author already clean.
func TestCleanGitName(t *testing.T) {
	assert.Equal(t, "User Two", CleanGitName("   < U<se>r Tw<o > ><  "))
	assert.Equal(t, "ab", CleanGitName("a\r\x00\tb"))
	assert.Empty(t, CleanGitName(" \n "))
	assert.Empty(t, CleanGitName(`,`), "git refuses a name of only what it strips")
	assert.Empty(t, CleanGitName(`"';`))
	assert.Equal(t, "Lee, Ann", CleanGitName(`,Lee, Ann,`), "git strips only the ends")
	assert.Equal(t, "user-7", GitAuthorName(" ", `'`, 7))
	assert.True(t, (&LeaseAuthor{Name: "Ann", Email: "7+ann@" + strings.Repeat("a", 900)}).Usable(), "a long address, never cut")
	assert.Equal(t, strings.Repeat("é", 128), CleanGitName(strings.Repeat("é", 200)), "256 bytes of two-byte characters")
	assert.True(t, (&LeaseAuthor{Name: "Ann Lee", Email: "7+ann@noreply.test"}).Usable())
	for _, a := range []*LeaseAuthor{
		nil,
		{Email: "e"},
		{Name: "Ann"},
		{Name: "A\x00B", Email: "e"},
		{Name: "A\nB", Email: "e"},
		{Name: "A", Email: "<e>"},
		{Name: " Ann", Email: "e"},
		{Name: strings.Repeat("a", MaxAuthorBytes+1), Email: "e"},
		{Name: ",", Email: "e"},
		{Name: "Ann", Email: strings.Repeat("e", MaxAuthorEmailBytes+1)},
	} {
		assert.False(t, a.Usable(), "%+v", a)
	}
}
