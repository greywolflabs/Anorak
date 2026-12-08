// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// intakeServer answers each heartbeat with what a test sets, and keeps what each one reported.
type intakeServer struct {
	mu      sync.Mutex
	answer  func(req agent.HeartbeatRequest) (int, any)
	reports []agent.HeartbeatRequest
	srv     *httptest.Server
}

func newIntakeServer(t *testing.T) *intakeServer {
	s := &intakeServer{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimPrefix(r.URL.Path, agent.RunnerAPIPrefix) != "/heartbeat" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var req agent.HeartbeatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		s.mu.Lock()
		s.reports = append(s.reports, req)
		answer := s.answer
		s.mu.Unlock()
		status, body := answer(req)
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *intakeServer) set(answer func(req agent.HeartbeatRequest) (int, any)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = answer
}

func (s *intakeServer) last() agent.HeartbeatRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reports[len(s.reports)-1]
}

func intakeRunner(t *testing.T, srv *intakeServer, sb *fakeSaves, log io.Writer) *Runner {
	shortSaveTimings(t)
	r := New(&Config{URL: srv.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}, nil, log).WithSandbox(sb)
	r.saves.start(t.Context())
	t.Cleanup(r.saves.stop)
	return r
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func (f *fakeSaves) routed() (cleaned []agent.WorkspaceRemoval, authorized []RemovalInstruction, bound []SaveInstruction) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cleaned, authorized, bound = f.cleaned, f.authorized, f.bound
	f.cleaned, f.authorized, f.bound = nil, nil, nil
	return cleaned, authorized, bound
}

// TestRunnerIntake takes a heartbeat's answer only for what it reported, by full identity, and routes each answer to
// its own path: today's removals of plain workspaces to cleanup, the server's word to remove a save's folder or a
// deleted repo's mirror or quarantined folder to the record, and saves to their binding. A quarantined folder is never
// taken for the live folder with its key, and protocol 2 takes none of the new answers.
func TestRunnerIntake(t *testing.T) {
	sb, srv := newFakeSaves(), newIntakeServer(t)
	saved, done, project := subject(agent.WorkspaceBuild, 1), subject(agent.WorkspaceBuild, 2), subject(agent.WorkspaceProjectFolder, 0)
	mirror := agent.WorkspaceReport{Person: 2, OSUser: "anorak-tj", OSUID: 1002, Repo: 7, Kind: agent.WorkspaceMirror, Gen: 2}
	quarantine := InventoryEntry{WorkspaceReport: saved, Quarantine: "7-build-1-1", Blocker: &agent.Blocker{Code: agent.BlockerQuarantined}}
	sb.add("op-w", agent.WorkspaceBuild, 1, agent.SavePhaseReceiptDurable, true, true)
	blockedProject := project
	blockedProject.Blocked = true // a folder left for its admin still takes the answers for its key
	sb.inventory = []InventoryEntry{
		{WorkspaceReport: saved, State: string(agent.SavePhaseReceiptDurable), Operation: "op-w"},
		{WorkspaceReport: done, State: "ready"},
		{WorkspaceReport: blockedProject, State: "recovery_required"},
		{WorkspaceReport: mirror, State: "ready"},
		quarantine,
	}
	sb.workspaces = []agent.WorkspaceReport{saved, done, project}
	log := &syncBuffer{}
	r := intakeRunner(t, srv, sb, log)
	assert.Contains(t, r.capabilities().Extensions, agent.ExtensionSaveIntake, "a host that saves says so")
	assert.NotContains(t, New(&Config{URL: srv.srv.URL, UUID: "u", Token: "t", MaxParallel: 1}, nil, io.Discard).capabilities().Extensions, agent.ExtensionSaveIntake)

	receipt := &agent.SaveReceipt{Operation: "op-w", SavedID: 9, Checksum: bundleSum}
	order := agent.SaveOrder{Subject: project, Reason: agent.SaveMoved, Operation: "op-p", Token: testSaveToken}
	full := agent.RunnerConfig{
		ID: 1, Protocol: 3, Save: []agent.SaveOrder{order, order}, SaveLimits: &testSaveLimits,
		Remove: []agent.WorkspaceRemoval{
			{WorkspaceReport: done, Reason: agent.RemovalTaskDone},
			{WorkspaceReport: saved, Quarantine: quarantine.Quarantine, Reason: agent.RemovalRepoDeleted},
			{WorkspaceReport: mirror, Reason: agent.RemovalRepoDeleted},
			{WorkspaceReport: saved, Reason: agent.RemovalSaved, Operation: "op-w", Disposition: receipt},
		},
	}
	answer := func(cfg agent.RunnerConfig) {
		srv.set(func(agent.HeartbeatRequest) (int, any) { return http.StatusOK, cfg })
	}

	// protocol 2: today's cleanup only, and a bound folder isn't reported
	answer(agent.RunnerConfig{ID: 1, Protocol: 2, Save: full.Save, SaveLimits: full.SaveLimits, Remove: full.Remove})
	require.NoError(t, r.heartbeat(t.Context()))
	assert.Equal(t, []agent.WorkspaceReport{done, project}, srv.last().Workspaces, "format 2 names no folder bound to a save")
	cleaned, authorized, bound := sb.routed()
	assert.Equal(t, []agent.WorkspaceRemoval{full.Remove[0]}, cleaned)
	assert.Empty(t, authorized)
	assert.Empty(t, bound)
	assert.Contains(t, log.String(), "an answer this host can't take, left", "a protocol-2 answer's save is refused before the gate")

	// protocol 3, once an answer confirmed it: each to its own path, a repeated answer taken once
	answer(agent.RunnerConfig{ID: 1, Protocol: 3})
	require.NoError(t, r.heartbeat(t.Context()))
	answer(full)
	require.NoError(t, r.heartbeat(t.Context()))
	require.Equal(t, agent.ReportFormat3, srv.last().ReportFormat)
	cleaned, authorized, bound = sb.routed()
	assert.Equal(t, []agent.WorkspaceRemoval{full.Remove[0]}, cleaned, "never a quarantined folder, a mirror or a saved removal")
	assert.Equal(t, []RemovalInstruction{
		{Subject: quarantine, Reason: agent.RemovalRepoDeleted},
		{Subject: sb.inventory[3], Reason: agent.RemovalRepoDeleted},
		{Subject: sb.inventory[0], Reason: agent.RemovalSaved, Operation: "op-w", Disposition: receipt},
	}, authorized)
	assert.Equal(t, []SaveInstruction{{Subject: project, Reason: agent.SaveMoved, Operation: "op-p"}}, bound)

	// nothing for what wasn't reported, for contradictions, without limits, or with an answer the host doesn't know
	otherGen, otherUID := done, project
	otherGen.Gen, otherUID.OSUID = 9, 2002
	reused := order
	reused.Subject = saved
	withToken := func(token string) agent.SaveOrder {
		o := order
		o.Token = token
		return o
	}
	savedWith := func(d *agent.SaveReceipt) agent.WorkspaceRemoval {
		return agent.WorkspaceRemoval{WorkspaceReport: saved, Reason: agent.RemovalSaved, Operation: "op-w", Disposition: d}
	}
	for name, cfg := range map[string]agent.RunnerConfig{
		"another generation":                  {Protocol: 3, Remove: []agent.WorkspaceRemoval{{WorkspaceReport: otherGen, Reason: agent.RemovalTaskDone}}},
		"another UID":                         {Protocol: 3, SaveLimits: &testSaveLimits, Save: []agent.SaveOrder{{Subject: otherUID, Reason: agent.SaveMoved, Operation: "op-x", Token: testSaveToken}}},
		"a quarantine as its live folder":     {Protocol: 3, Remove: []agent.WorkspaceRemoval{{WorkspaceReport: saved, Reason: agent.RemovalRepoDeleted}}},
		"two answers for one":                 {Protocol: 3, Remove: []agent.WorkspaceRemoval{{WorkspaceReport: done, Reason: agent.RemovalTaskDone}, {WorkspaceReport: done, Reason: agent.RemovalRepoDeleted}}},
		"one operation for two":               {Protocol: 3, SaveLimits: &testSaveLimits, Save: []agent.SaveOrder{order, reused}},
		"no limits":                           {Protocol: 3, Save: []agent.SaveOrder{order}},
		"an unknown reason":                   {Protocol: 3, Remove: []agent.WorkspaceRemoval{{WorkspaceReport: done, Reason: "later"}}},
		"a saved removal as legacy":           {Protocol: 3, Remove: []agent.WorkspaceRemoval{{WorkspaceReport: done, Reason: agent.RemovalSaved}}},
		"a mirror's task_done":                {Protocol: 3, Remove: []agent.WorkspaceRemoval{{WorkspaceReport: mirror, Reason: agent.RemovalTaskDone}}},
		"another operation's receipt":         {Protocol: 3, Remove: []agent.WorkspaceRemoval{savedWith(&agent.SaveReceipt{Operation: "op-z", SavedID: 9, Checksum: bundleSum})}},
		"an operation reaching out":           {Protocol: 3, SaveLimits: &testSaveLimits, Save: []agent.SaveOrder{{Subject: project, Reason: agent.SaveMoved, Operation: "..", Token: testSaveToken}}},
		"a receipt with a malformed checksum": {Protocol: 3, Remove: []agent.WorkspaceRemoval{savedWith(&agent.SaveReceipt{Operation: "op-w", SavedID: 9, Checksum: "invalid"})}},
		"one save with two tokens":            {Protocol: 3, SaveLimits: &testSaveLimits, Save: []agent.SaveOrder{order, withToken("")}},
		"one save with two other tokens":      {Protocol: 3, SaveLimits: &testSaveLimits, Save: []agent.SaveOrder{withToken(""), order}},
		"a receipt both empty and a bundle":   {Protocol: 3, Remove: []agent.WorkspaceRemoval{savedWith(&agent.SaveReceipt{Operation: "op-w", SavedID: 9, Checksum: bundleSum, Empty: true})}},
	} {
		t.Run(name, func(t *testing.T) {
			answer(cfg)
			require.NoError(t, r.heartbeat(t.Context()))
			cleaned, authorized, bound := sb.routed()
			if name == "a quarantine as its live folder" {
				// the live folder was reported too, bound to its save: its deleted repo's word goes to cleanup, as today
				assert.Equal(t, cfg.Remove, cleaned)
				cleaned = nil
			}
			assert.Empty(t, cleaned)
			assert.Empty(t, authorized)
			assert.Empty(t, bound)
		})
	}
}

// TestRunnerDowngrade closes the save gate the moment a server refuses a format-3 report, before the format-2 one is
// sent, and on a protocol-2 answer before anything in it can fail.
func TestRunnerDowngrade(t *testing.T) {
	sb, srv := newFakeSaves(), newIntakeServer(t)
	r := intakeRunner(t, srv, sb, io.Discard)
	gateOpen := func() bool {
		r.saves.mu.Lock()
		defer r.saves.mu.Unlock()
		return r.saves.gate != nil
	}
	srv.set(func(agent.HeartbeatRequest) (int, any) { return http.StatusOK, agent.RunnerConfig{ID: 1, Protocol: 3} })
	require.NoError(t, r.heartbeat(t.Context()))
	require.True(t, gateOpen())

	retried, release := make(chan struct{}), make(chan struct{})
	srv.set(func(req agent.HeartbeatRequest) (int, any) {
		if req.ReportFormat == agent.ReportFormat3 {
			return http.StatusRequestEntityTooLarge, agent.ProtocolError{Code: "too_large"}
		}
		close(retried)
		<-release
		return http.StatusOK, agent.RunnerConfig{ID: 1, Protocol: 3}
	})
	done := make(chan error, 1)
	go func() { done <- r.heartbeat(t.Context()) }()
	<-retried
	assert.False(t, gateOpen(), "closed before the format-2 report is answered")
	close(release)
	require.NoError(t, <-done)
	require.True(t, gateOpen())

	srv.set(func(agent.HeartbeatRequest) (int, any) {
		return http.StatusOK, agent.RunnerConfig{ID: 1, Protocol: 2, Redact: []agent.RedactRule{{Name: "bad", Pattern: "("}}}
	})
	require.Error(t, r.heartbeat(t.Context()))
	assert.False(t, gateOpen(), "a downgrade closes the gate even when the answer's rules fail")
}

// TestRunnerIntakeFence starts no save step between a heartbeat confirming protocol 3 and the removals its answer
// brings being kept: a scan in that window would start a step from a listing the answer is about to outdate.
func TestRunnerIntakeFence(t *testing.T) {
	sb, srv := newFakeSaves(), newIntakeServer(t)
	sb.add("op-d", agent.WorkspaceBuild, 1, agent.SavePhaseDraining, false, false)
	sb.ready["op-d"] = true
	ws := subject(agent.WorkspaceBuild, 1)
	sb.inventory = []InventoryEntry{{WorkspaceReport: ws, State: string(agent.SavePhaseDraining), Operation: "op-d"}}
	r := intakeRunner(t, srv, sb, io.Discard)
	hold := make(chan struct{})
	sb.removeHold = hold // the kept removal runs only once the test has looked
	t.Cleanup(func() { close(hold) })
	r.protocol = agent.ReportFormat3
	receipt := &agent.SaveReceipt{Operation: "op-d", SavedID: 9, Checksum: bundleSum}
	srv.set(func(agent.HeartbeatRequest) (int, any) {
		return http.StatusOK, agent.RunnerConfig{ID: 1, Protocol: 3, Remove: []agent.WorkspaceRemoval{{WorkspaceReport: ws, Reason: agent.RemovalSaved, Operation: "op-d", Disposition: receipt}}}
	})
	var started bool
	old := beforeIntake
	beforeIntake = func() {
		r.saves.scan()
		r.saves.mu.Lock()
		started = r.saves.inFlight["op-d"]
		r.saves.mu.Unlock()
	}
	t.Cleanup(func() { beforeIntake = old })
	require.NoError(t, r.heartbeat(t.Context()))
	assert.False(t, started, "no step while the answer is being taken")
	assert.True(t, sb.save("op-d").Removing, "its removal was kept")
	assert.NotContains(t, sb.stepsOf("op-d"), "drain")
}
