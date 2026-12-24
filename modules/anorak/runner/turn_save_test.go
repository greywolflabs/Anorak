// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/runnertest"
	"gitea.dev/modules/json"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// saveSandbox is a sandbox that saves same-files turns: build answers its nth save, counted from 1.
type saveSandbox struct {
	*fakeSandbox
	build func(n int) (*runner.TurnSaveBuilt, error)

	lock   sync.Mutex
	titles []string
	saved  []runner.TurnSaveBuilt
}

func (s *saveSandbox) BuildTurnSave(_ context.Context, _ *agent.Lease, title string, bundle io.Writer) (*runner.TurnSaveBuilt, error) {
	s.lock.Lock()
	s.titles = append(s.titles, title)
	n := len(s.titles)
	s.lock.Unlock()
	built, err := s.build(n)
	if built != nil {
		_, _ = io.WriteString(bundle, "bundle of "+built.Commit)
	}
	return built, err
}

func (s *saveSandbox) SavedTurn(_ context.Context, _ *agent.Lease, built *runner.TurnSaveBuilt) error {
	s.lock.Lock()
	defer s.lock.Unlock()
	s.saved = append(s.saved, *built)
	return nil
}

func (s *saveSandbox) state() (titles []string, saved []runner.TurnSaveBuilt) {
	s.lock.Lock()
	defer s.lock.Unlock()
	return slices.Clone(s.titles), slices.Clone(s.saved)
}

func builtNumber(n int) *runner.TurnSaveBuilt {
	return &runner.TurnSaveBuilt{Commit: fmt.Sprintf("%040d", n), Parent: fmt.Sprintf("%040d", 100+n), Tree: fmt.Sprintf("%040d", 200+n), Files: agent.ProjectFiles{Added: 1}}
}

// saveCall is what a save call sent.
type saveCall struct {
	meta      agent.TurnSaveMetadata
	completed agent.RunnerEvent
	bundle    string
	checksum  string
	size      string
}

// saveServer answers the fake server's save calls with answer's status and body for the nth call, counted from 1; a
// 200 ends the turn with the call's turn.completed, as the server does.
func saveServer(t *testing.T, f *fakeServer, answer func(n int) (int, any)) func() []saveCall {
	var mu sync.Mutex
	var calls []saveCall
	f.save = func(w http.ResponseWriter, r *http.Request) {
		var c saveCall
		c.checksum, c.size = r.Header.Get(agent.SaveChecksumHeader), r.Header.Get(agent.SaveSizeHeader)
		_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		require.NoError(t, err)
		parts := multipart.NewReader(r.Body, params["boundary"])
		for _, name := range []string{agent.SavePartMetadata, agent.SavePartCompleted, agent.SavePartBundle} {
			p, err := parts.NextPart()
			require.NoError(t, err)
			assert.Equal(t, name, p.FormName())
			b, err := io.ReadAll(p)
			require.NoError(t, err)
			switch name {
			case agent.SavePartMetadata:
				require.NoError(t, json.Unmarshal(b, &c.meta))
			case agent.SavePartCompleted:
				require.NoError(t, json.Unmarshal(b, &c.completed))
			default:
				c.bundle = string(b)
			}
		}
		mu.Lock()
		calls = append(calls, c)
		n := len(calls)
		mu.Unlock()
		status, body := answer(n)
		if status == http.StatusOK {
			f.mu.Lock()
			f.events = append(f.events, c.completed)
			f.mu.Unlock()
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	return func() []saveCall {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
}

func sameFilesServer(t *testing.T) *fakeServer {
	f := newFakeServer(t)
	f.lease.Mode, f.lease.WorkspaceMode, f.lease.BaseBranch = agent.PhaseBuild, agent.WorkspaceSameFiles, "main"
	f.lease.CredentialOwner, f.lease.Repo = 2, agent.LeaseRepo{ID: 7, Owner: "o", Name: "r", CloneURL: "https://public.invalid/o/r.git"}
	f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Plans", Text: "write the plan"})}
	return f
}

func completing() *runnertest.Engine {
	return &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
		s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
	}}
}

func runSaving(t *testing.T, f *fakeServer, engine *runnertest.Engine, sb *saveSandbox) string {
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runner.New(cfg, []runner.Engine{engine}, io.Discard).WithSandbox(sb).Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done)
	})
	return cfg.SpoolDir
}

// spoolLeft reports whether the attempt's spool, or its bundle or one being written, is still there.
func spoolLeft(dir, attempt string) bool {
	entries, _ := os.ReadDir(dir)
	return slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		return strings.HasPrefix(e.Name(), attempt) || strings.HasPrefix(e.Name(), ".bundle-")
	})
}

// ended waits for the turn's end and its spool's removal, and answers the turn.completed and x.project.unsaved events
// the server got.
func ended(t *testing.T, f *fakeServer, spool string) []agent.RunnerEvent {
	require.Eventually(t, func() bool {
		return slices.Contains(f.kinds(), agent.KindTurnCompleted) && !spoolLeft(spool, f.lease.Attempt)
	}, 5*time.Second, 10*time.Millisecond, "the turn ended and its spool, bundle included, is gone")
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(f.events), func(e agent.RunnerEvent) bool {
		return e.Kind != agent.KindTurnCompleted && e.Kind != agent.KindProjectUnsaved
	})
}

// TestRunnerTurnSave: a same-files chat's completed Work turn ends through its save, made again on the main branch's
// new head when it moved, and the folder then takes the save; a save that can't be made or isn't taken ends the turn
// with the reason, its work left in the folder.
func TestRunnerTurnSave(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, time.Minute, time.Minute, time.Second))
	t.Cleanup(runner.SetHeartbeat(50 * time.Millisecond))
	t.Cleanup(runner.SetTurnSaveTimings(10*time.Millisecond, 10*time.Millisecond))

	t.Run("Saved", func(t *testing.T) {
		f := sameFilesServer(t)
		var extensions sync.Map
		f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
			for _, e := range req.Capabilities.Extensions {
				extensions.Store(e, true)
			}
			return 200, agent.RunnerConfig{ID: 1, Protocol: 1}
		}
		calls := saveServer(t, f, func(n int) (int, any) {
			if n == 1 {
				return http.StatusConflict, agent.ProtocolError{Code: "moved", Message: "the main branch moved"}
			}
			return http.StatusOK, agent.TurnSaveResult{Commit: builtNumber(2).Commit}
		})
		sb := &saveSandbox{fakeSandbox: &fakeSandbox{}, build: func(n int) (*runner.TurnSaveBuilt, error) { return builtNumber(n), nil }}
		events := ended(t, f, runSaving(t, f, completing(), sb))
		require.Len(t, events, 1, "only the save's turn.completed, which the server wrote")

		got := calls()
		require.Len(t, got, 2)
		for i, c := range got {
			b := builtNumber(i + 1)
			sum := sha256.Sum256([]byte(c.bundle))
			assert.Equal(t, agent.TurnSaveMetadata{Commit: b.Commit, Parent: b.Parent, Files: b.Files}, c.meta)
			assert.Equal(t, []string{"bundle of " + b.Commit, hex.EncodeToString(sum[:]), strconv.Itoa(len(c.bundle))}, []string{c.bundle, c.checksum, c.size})
			assert.Equal(t, []any{agent.KindTurnCompleted, f.lease.Turn, events[0].ID}, []any{c.completed.Kind, c.completed.Turn, c.completed.ID}, "the one held end")
		}
		titles, saved := sb.state()
		assert.Equal(t, []string{"Plans", "Plans"}, titles, "made again on the moved head")
		assert.Equal(t, []runner.TurnSaveBuilt{*builtNumber(2)}, saved)
		_, says := extensions.Load(agent.ExtensionSameFiles)
		assert.True(t, says, "a host whose sandbox saves says so")
	})

	unsaved := func(t *testing.T, e agent.RunnerEvent) agent.ProjectUnsaved {
		require.Equal(t, agent.KindProjectUnsaved, e.Kind)
		var u agent.ProjectUnsaved
		require.NoError(t, json.Unmarshal(e.Data, &u))
		return u
	}
	for _, c := range []struct {
		name   string
		build  func(n int) (*runner.TurnSaveBuilt, error)
		answer func(n int) (int, any)
		want   *agent.ProjectUnsaved
		calls  int
	}{
		{name: "Busy", answer: func(int) (int, any) { return http.StatusConflict, agent.ProtocolError{Code: "moved"} }, want: &agent.ProjectUnsaved{Reason: agent.UnsavedBusy}, calls: agent.MaxTurnSavePushTries},
		{name: "Protected", answer: func(int) (int, any) {
			return http.StatusForbidden, agent.ProtocolError{Code: agent.UnsavedProtected, Message: "main takes reviewed changes only"}
		}, want: &agent.ProjectUnsaved{Reason: agent.UnsavedProtected, Message: "main takes reviewed changes only"}, calls: 1},
		{name: "TooLarge", answer: func(int) (int, any) { return http.StatusRequestEntityTooLarge, agent.ProtocolError{Code: "too_large"} }, want: &agent.ProjectUnsaved{Reason: agent.UnsavedTooLarge}, calls: 1},
		{name: "Retried", answer: func(n int) (int, any) {
			if n == 1 {
				return http.StatusServiceUnavailable, agent.ProtocolError{Code: "busy"}
			}
			return http.StatusOK, agent.TurnSaveResult{}
		}, calls: 2},
		{name: "Clash", build: func(int) (*runner.TurnSaveBuilt, error) {
			return nil, &runner.UnsavedError{Reason: agent.UnsavedClash, Paths: []string{"plan.md"}}
		}, want: &agent.ProjectUnsaved{Reason: agent.UnsavedClash, Paths: []string{"plan.md"}}},
		{name: "Held", build: func(int) (*runner.TurnSaveBuilt, error) { return nil, &runner.UnsavedError{Reason: agent.UnsavedHeld} }, want: &agent.ProjectUnsaved{Reason: agent.UnsavedHeld}},
		{name: "Nothing", build: func(int) (*runner.TurnSaveBuilt, error) { return nil, nil }}, //nolint:nilnil // TurnSaver's nothing to save
	} {
		t.Run(c.name, func(t *testing.T) {
			f := sameFilesServer(t)
			answer, build := c.answer, c.build
			if answer == nil {
				answer = func(int) (int, any) { return http.StatusOK, agent.TurnSaveResult{} }
			}
			if build == nil {
				build = func(n int) (*runner.TurnSaveBuilt, error) { return builtNumber(n), nil }
			}
			calls := saveServer(t, f, answer)
			sb := &saveSandbox{fakeSandbox: &fakeSandbox{}, build: build}
			events := ended(t, f, runSaving(t, f, completing(), sb))
			assert.Len(t, calls(), c.calls)
			_, saved := sb.state()
			if c.want == nil {
				require.Len(t, events, 1)
				assert.Equal(t, agent.KindTurnCompleted, events[0].Kind)
				assert.Len(t, saved, min(c.calls, 1))
				return
			}
			require.Len(t, events, 2, "x.project.unsaved, then the turn's end")
			assert.Equal(t, *c.want, unsaved(t, events[0]))
			assert.Equal(t, agent.KindTurnCompleted, events[1].Kind)
			assert.Empty(t, saved)
		})
	}

	t.Run("NotCompleted", func(t *testing.T) {
		f := sameFilesServer(t)
		calls := saveServer(t, f, func(int) (int, any) { return http.StatusOK, agent.TurnSaveResult{} })
		sb := &saveSandbox{fakeSandbox: &fakeSandbox{}, build: func(n int) (*runner.TurnSaveBuilt, error) { return builtNumber(n), nil }}
		runSaving(t, f, &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(*runnertest.Session) {}}, sb)
		require.Eventually(t, func() bool { return slices.Contains(f.kinds(), agent.KindTurnFailed) }, 5*time.Second, 10*time.Millisecond)
		titles, _ := sb.state()
		assert.Empty(t, titles, "a turn that didn't complete saves nothing")
		assert.Empty(t, calls())
	})

	t.Run("PlanTurn", func(t *testing.T) {
		f := sameFilesServer(t)
		f.lease.Mode = agent.PhasePlan
		sb := &saveSandbox{fakeSandbox: &fakeSandbox{}, build: func(n int) (*runner.TurnSaveBuilt, error) { return builtNumber(n), nil }}
		events := ended(t, f, runSaving(t, f, completing(), sb))
		assert.Len(t, events, 1)
		titles, _ := sb.state()
		assert.Empty(t, titles, "only a Work turn is saved")
	})
}

// TestRunnerTurnSaveRecovered: a restart carries a spooled save on. With the lease still live the save is sent and the
// engine never starts again; with the lease ended, the server answers the save it took again, and the folder takes it;
// a save it never took leaves the work in the folder.
func TestRunnerTurnSaveRecovered(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, time.Minute, time.Minute, time.Second))
	t.Cleanup(runner.SetTurnSaveTimings(10*time.Millisecond, 10*time.Millisecond))
	for _, c := range []struct {
		name   string
		fenced bool
		answer int
		taken  bool // the server answered 200 before the restart, the folder hadn't followed
		saved  bool
	}{
		{name: "Live", answer: http.StatusOK, saved: true},
		{name: "Taken", fenced: true, answer: http.StatusOK, saved: true},
		{name: "NotTaken", fenced: true, answer: http.StatusUnprocessableEntity},
		{name: "TakenNotFollowed", fenced: true, taken: true, saved: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := sameFilesServer(t)
			f.polled = true
			if c.fenced {
				f.renew = func(agent.RenewRequest) (int, any) {
					return http.StatusConflict, agent.ProtocolError{Code: "fenced", Message: "the lease ended"}
				}
			}
			calls := saveServer(t, f, func(int) (int, any) { return c.answer, agent.ProtocolError{Code: "invalid"} })
			spool := filepath.Join(t.TempDir(), "spool")
			require.NoError(t, os.Mkdir(spool, 0o700))
			built := builtNumber(1)
			bundle := "bundle of " + built.Commit
			sum := sha256.Sum256([]byte(bundle))
			held := agent.RunnerEvent{ID: uuid.Must(uuid.NewV7()).String(), Kind: agent.KindTurnCompleted, Turn: f.lease.Turn, Data: json.Value(`{}`)}
			b, err := json.Marshal(map[string]any{
				"lease": f.lease, "held": held,
				"save": map[string]any{"title": "Plans", "built": built, "size": len(bundle), "checksum": hex.EncodeToString(sum[:]), "taken": c.taken},
			})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(spool, f.lease.Attempt+".json"), b, 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(spool, f.lease.Attempt+".bundle"), []byte(bundle), 0o600))
			sb := &saveSandbox{fakeSandbox: &fakeSandbox{}, build: func(n int) (*runner.TurnSaveBuilt, error) { return builtNumber(n), nil }}
			engine := completing()
			cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: spool}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- runner.New(cfg, []runner.Engine{engine}, io.Discard).WithSandbox(sb).Run(ctx) }()
			t.Cleanup(func() {
				cancel()
				require.NoError(t, <-done)
			})
			require.Eventually(t, func() bool {
				return !spoolLeft(spool, f.lease.Attempt) && (c.taken || len(calls()) > 0)
			}, 5*time.Second, 10*time.Millisecond, "the spool and its bundle are gone")
			got := calls()
			if c.taken {
				assert.Empty(t, got, "a save the server answered isn't sent again")
			} else {
				require.Len(t, got, 1)
				assert.Equal(t, []any{held.ID, bundle}, []any{got[0].completed.ID, got[0].bundle})
			}
			titles, saved := sb.state()
			assert.Empty(t, titles, "the save isn't made again")
			assert.Equal(t, c.saved, len(saved) == 1, "the folder takes a save the server took")
			assert.Empty(t, engine.Sessions(), "the engine doesn't run again")
		})
	}
}

// TestRunnerTurnSaveUnspooled: a save the spool can't record is never sent, so no save the server takes is one a
// restart couldn't follow; the turn is left to its lease with the work in the folder.
func TestRunnerTurnSaveUnspooled(t *testing.T) {
	t.Cleanup(runner.SetTurnSaveTimings(10*time.Millisecond, 10*time.Millisecond))
	f := sameFilesServer(t)
	calls := saveServer(t, f, func(int) (int, any) { return http.StatusOK, agent.TurnSaveResult{} })
	spool := filepath.Join(t.TempDir(), "spool")
	require.NoError(t, os.Mkdir(spool, 0o700))
	sb := &saveSandbox{fakeSandbox: &fakeSandbox{}, build: func(n int) (*runner.TurnSaveBuilt, error) {
		file := filepath.Join(spool, f.lease.Attempt+".json") // a folder that holds something: no spool write replaces it
		if err := os.Remove(file); err != nil {
			return nil, err
		}
		writeIn := filepath.Join(file, "x")
		if err := os.MkdirAll(writeIn, 0o700); err != nil {
			return nil, err
		}
		return builtNumber(n), nil
	}}
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: spool}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runner.New(cfg, []runner.Engine{completing()}, io.Discard).WithSandbox(sb).Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done)
	})
	require.Eventually(t, func() bool { titles, _ := sb.state(); return len(titles) > 0 }, 5*time.Second, 10*time.Millisecond)
	require.Never(t, func() bool {
		return len(calls()) > 0 || slices.Contains(f.kinds(), agent.KindTurnCompleted)
	}, 300*time.Millisecond, 10*time.Millisecond, "no save call and no turn end")
}
