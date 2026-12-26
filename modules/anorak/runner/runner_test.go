// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/agent/agenttest"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/runnertest"
	"gitea.dev/modules/json"
	"gitea.dev/modules/test"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestImports keeps the runner buildable without the server's packages.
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
			path, _ := strconv.Unquote(imp.Path.Value)
			own := path == "gitea.dev/modules/json" || path == "gitea.dev/modules/anorak/agent" || strings.HasPrefix(path, "gitea.dev/modules/anorak/runner/")
			assert.False(t, strings.HasPrefix(path, "gitea.dev/") && !own, "%s imports %s", file, path)
		}
	}
}

func TestLoadConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runner.json")
	require.NoError(t, (&runner.Config{URL: "https://anorak.example/", UUID: "u", Token: "t"}).Save(path))
	fi, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	cfg, err := runner.LoadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, 1, cfg.MaxParallel)
	assert.Equal(t, path+".spool", cfg.SpoolDir)
	require.NoError(t, os.Chmod(path, 0o644))
	_, err = runner.LoadConfig(path)
	assert.ErrorContains(t, err, "chmod go-rwx")

	negative := int64(-1)
	require.NoError(t, (&runner.Config{URL: "https://anorak.example/", UUID: "u", Token: "t", SaveSpoolReserve: &negative}).Save(path))
	_, err = runner.LoadConfig(path)
	assert.ErrorContains(t, err, "not negative")
}

const adminSecret = "corp-12345678"

// fakeServer is the runner API with one lease to hand out. It records every request body.
type fakeServer struct {
	t            *testing.T
	srv          *httptest.Server
	lease        agent.Lease
	renew        func(req agent.RenewRequest) (int, any)
	deltas       func() (int, any)
	deltaBodies  func(agent.DeltaBatch)
	heartbeat    func(req agent.HeartbeatRequest) (int, any)
	modelChecks  func(path string, b []byte) (int, any)
	register     func() (int, any)
	refuseEvents func() (int, any)     // a refusal instead of the acks, when it answers a status
	saved        http.HandlerFunc      // answers the lease's saved-work calls, when set
	save         http.HandlerFunc      // answers a same-files turn's save calls, when set
	holdLease    atomic.Bool           // polls find no lease while set
	controlDials atomic.Int32          // terminal control sockets dialled
	conversation []agent.Envelope      // what the lease's conversation holds
	public       []agent.Envelope      // and as the journal keeps it, when set
	ownTask      []agent.Envelope      // what a lookup of the task's own events after the attempt's start answers, when set
	echo         bool                  // and the events the host sent too, as the server's projection does
	memory       *agent.MemorySnapshot // the owner's notes; nil answers the turn has no memory
	memoryFails  atomic.Int32          // memory calls answered 502 before the first that goes through
	attachments  map[string][]byte     // the task's attachments by UUID
	review       *agent.MemoryReview   // granted with the acks of a batch holding turn.completed, when set
	reviewTurn   []agent.Envelope      // what the review's conversation holds
	reviewDone   atomic.Int32
	titles       chan agent.TitleResult                    // the title results the host sent, when set
	mcp          func(path string, body []byte) (int, any) // answers the MCP job calls, when set
	nodeMCP      func(path string, body []byte) (int, any) // answers a node turn's program env and tool steps, when set
	noTasks      bool                                      // answers task lookups as an older server, without the routes
	branch       func() (int, any)                         // answers where the task branch stands; nil answers as an older server
	removals     atomic.Int32                              // pipeline triggers removed at the version the card read

	mu          sync.Mutex
	polled      bool
	polledAgain bool // a poll after the lease was handed out, so the attempt that had it is over
	bodies      bytes.Buffer
	events      []agent.RunnerEvent
	seq         int64
	renews      []agent.RenewRequest
	memoryCalls []agent.MemoryRequest
	reviewCalls []agent.MemoryRequest
}

func newFakeServer(t *testing.T) *fakeServer {
	f := &fakeServer{t: t, lease: agent.Lease{
		Attempt: uuid.Must(uuid.NewV7()).String(), Gen: 1, Task: 1, Turn: uuid.Must(uuid.NewV7()).String(), Mode: agent.PhasePlan,
		Engine: "claude", Login: agent.LoginSubscription, GitToken: agenttest.RegisteredSecret, Head: 3,
	}}
	f.renew = func(agent.RenewRequest) (int, any) {
		return 200, agent.RenewResponse{ExpiresAt: time.Now().Add(time.Minute)}
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeServer) serve(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.bodies.Write(b)
	f.mu.Unlock()
	reply := func(status int, v any) {
		w.WriteHeader(status)
		if v != nil {
			_ = json.NewEncoder(w).Encode(v)
		}
	}
	path := strings.TrimPrefix(r.URL.Path, agent.RunnerAPIPrefix)
	if path == agent.TerminalControlPath {
		f.controlDials.Add(1)
	}
	switch {
	case path == "/register" && f.register != nil:
		reply(f.register())
	case path == "/heartbeat":
		if f.heartbeat != nil {
			var req agent.HeartbeatRequest
			_ = json.Unmarshal(b, &req)
			reply(f.heartbeat(req))
			return
		}
		reply(200, agent.RunnerConfig{ID: 1, Protocol: 1, Redact: []agent.RedactRule{{Name: "corp", Pattern: `corp-[0-9]{8}`}}})
	case path == "/poll" && f.holdLease.Load():
		reply(http.StatusNoContent, nil)
	case path == "/poll":
		f.mu.Lock()
		polled := f.polled
		f.polledAgain = f.polledAgain || polled
		f.polled = true
		f.mu.Unlock()
		if polled {
			reply(http.StatusNoContent, nil)
		} else {
			reply(200, f.lease)
		}
	case f.save != nil && strings.HasSuffix(path, agent.LeaseSavePath):
		r.Body = io.NopCloser(bytes.NewReader(b))
		f.save(w, r)
	case f.saved != nil && strings.Contains(path, "/saved"):
		f.saved(w, r)
	case strings.Contains(path, "/attachments/"):
		data, ok := f.attachments[path[strings.LastIndex(path, "/")+1:]]
		if !ok {
			reply(404, agent.ProtocolError{Code: "not_found", Message: "no such attachment of the task"})
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	case strings.HasSuffix(path, "/review/conversation"):
		reply(200, agent.ConversationPage{Events: append([]agent.Envelope{}, f.reviewTurn...)})
	case strings.HasSuffix(path, "/review/memory") && r.Method == http.MethodGet:
		reply(200, f.memory)
	case strings.HasSuffix(path, "/review/memory"):
		var req agent.MemoryRequest
		_ = json.Unmarshal(b, &req)
		f.mu.Lock()
		f.reviewCalls = append(f.reviewCalls, req)
		f.mu.Unlock()
		reply(200, agent.MemoryAnswer{Changed: true, Entries: []string{req.Content}, Gauge: "USER 0% — 10/1,375"})
	case strings.HasPrefix(path, "/model-servers/checks/") && f.modelChecks != nil:
		reply(f.modelChecks(path, b))
	case strings.HasPrefix(path, "/mcp-jobs/") && f.mcp != nil:
		reply(f.mcp(path, b))
	case (strings.Contains(path, "/mcp-env/") || strings.Contains(path, "/node-tools/")) && f.nodeMCP != nil:
		reply(f.nodeMCP(path, b))
	case strings.HasPrefix(path, "/titles/") && f.titles != nil:
		var res agent.TitleResult
		_ = json.Unmarshal(b, &res)
		f.titles <- res
		reply(http.StatusNoContent, nil)
	case strings.HasSuffix(path, "/review/done"):
		f.reviewDone.Add(1)
		reply(http.StatusNoContent, nil)
	case strings.HasSuffix(path, "/memory") && r.Method == http.MethodGet:
		if f.memory == nil {
			reply(http.StatusForbidden, agent.ProtocolError{Code: "forbidden", Message: "memory is the owner's"})
			return
		}
		reply(200, f.memory)
	case strings.HasSuffix(path, "/memory"):
		var req agent.MemoryRequest
		_ = json.Unmarshal(b, &req)
		f.mu.Lock()
		f.memoryCalls = append(f.memoryCalls, req)
		f.mu.Unlock()
		if f.memoryFails.Add(-1) >= 0 {
			reply(http.StatusBadGateway, nil)
			return
		}
		reply(200, agent.MemoryAnswer{Changed: true, Entries: []string{req.Content}, Gauge: "USER 0% — 10/1,375"})
	case strings.HasSuffix(path, "/cards"): // remove_pipeline_trigger's, the one tool the engine tests call
		reply(200, agent.ToolCard{
			Summary: "Remove the push trigger from pipeline #3 build", Pin: "pin", Seal: "seal",
			Request: agent.LeaseRequest{Method: http.MethodDelete, Path: "/pipelines/3/triggers/push", Query: map[string]string{"expect": "5"}},
		})
	case strings.Contains(path, "/pipelines/"):
		if r.Method == http.MethodDelete {
			if r.URL.Query().Get("expect") != "5" {
				reply(http.StatusConflict, agent.ProtocolError{Code: "conflict", Message: "the pipeline changed since you approved: ask again"})
				return
			}
			f.removals.Add(1)
		}
		reply(200, agent.Pipeline{PipelineSummary: agent.PipelineSummary{ID: 3, Name: "build", Triggers: []agent.PipelineTrigger{{ID: "push", Type: "push"}}}, Version: 5})
	case strings.HasSuffix(path, "/branch") && f.branch != nil:
		reply(f.branch())
	case strings.Contains(path, "/tasks") && f.noTasks:
		reply(404, nil)
	case f.ownTask != nil && strings.Contains(path, "/tasks/1/") && strings.HasSuffix(path, "/conversation"):
		reply(200, agent.TaskConversationPage{Head: 99, Events: f.ownTask})
	case strings.Contains(path, "/tasks/") && strings.HasSuffix(path, "/conversation"):
		reply(200, agent.TaskConversationPage{Head: 2, Events: []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Other", Text: "do something else"})}})
	case strings.HasSuffix(path, "/tasks"):
		reply(200, agent.TaskPage{Tasks: []agent.TaskSummary{{Index: 2, Title: "Other", Status: agent.StatusRunning}}})
	case strings.HasSuffix(path, "/conversation"):
		events := append([]agent.Envelope{}, f.conversation...)
		if r.URL.Query().Get("view") == "public" && f.public != nil {
			events = append([]agent.Envelope{}, f.public...)
		}
		if f.echo {
			f.mu.Lock()
			for _, e := range f.events {
				events = append(events, agent.Envelope{Kind: e.Kind, Turn: e.Turn, Data: e.Data})
			}
			f.mu.Unlock()
		}
		reply(200, agent.ConversationPage{Events: events})
	case strings.HasSuffix(path, "/renew"):
		var req agent.RenewRequest
		_ = json.Unmarshal(b, &req)
		f.mu.Lock()
		f.renews = append(f.renews, req)
		f.mu.Unlock()
		reply(f.renew(req))
	case strings.HasSuffix(path, "/events"):
		if f.refuseEvents != nil {
			if status, body := f.refuseEvents(); status != 0 {
				reply(status, body)
				return
			}
		}
		var batch agent.EventBatch
		_ = json.Unmarshal(b, &batch)
		acks := agent.EventAcks{}
		f.mu.Lock()
		for _, e := range batch.Events {
			f.seq++
			f.events = append(f.events, e)
			acks.Acks = append(acks.Acks, agent.RunnerAck{ID: e.ID, Seq: f.seq})
			if e.Kind == agent.KindTurnCompleted {
				acks.Review = f.review
			}
		}
		f.mu.Unlock()
		reply(200, acks)
	case strings.HasSuffix(path, "/deltas"):
		if f.deltaBodies != nil {
			var batch agent.DeltaBatch
			_ = json.Unmarshal(b, &batch)
			f.deltaBodies(batch)
		}
		if f.deltas != nil {
			reply(f.deltas())
			return
		}
		reply(http.StatusNoContent, nil)
	default:
		reply(404, nil)
	}
}

func (f *fakeServer) kinds() []agent.Kind {
	f.mu.Lock()
	defer f.mu.Unlock()
	var kinds []agent.Kind
	for _, e := range f.events {
		kinds = append(kinds, e.Kind)
	}
	return kinds
}

// run starts a runner against the server with the engine, and stops it at the end of the test.
func (f *fakeServer) run(engine *runnertest.Engine, log io.Writer) *runner.Config {
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(f.t.TempDir(), "spool")}
	f.runWith(cfg, engine, log)
	return cfg
}

func (f *fakeServer) runWith(cfg *runner.Config, engine *runnertest.Engine, log io.Writer) {
	ctx, cancel := context.WithCancel(f.t.Context())
	done := make(chan error, 1)
	go func() { done <- runner.New(cfg, []runner.Engine{engine}, log).Run(ctx) }()
	f.t.Cleanup(func() {
		cancel()
		require.NoError(f.t, <-done)
	})
}

// TestRunnerSinks runs every fixture through what the runner sends and logs: durable events, live text finished
// normally, live text cut off by the engine's exit, and a logged server error. None of it leaves unsanitized.
func TestRunnerSinks(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, time.Minute, time.Minute, time.Second))
	f := newFakeServer(t)
	failedOnce := false
	f.deltas = func() (int, any) {
		if !failedOnce {
			failedOnce = true
			return 500, agent.ProtocolError{Code: "internal", Message: "echoing " + agenttest.SecretFixtures[0].Secret}
		}
		return http.StatusNoContent, nil
	}
	secrets := append([]string{adminSecret}, func() (s []string) {
		for _, fx := range agenttest.SecretFixtures {
			s = append(s, fx.Text)
		}
		return s
	}()...)
	engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
		for _, text := range secrets {
			cut := len(text) / 2
			s.Delta(runner.Delta{Kind: agent.KindDeltaMessage, Start: true, Text: text[:cut]})
			s.Delta(runner.Delta{Kind: agent.KindDeltaMessage, Text: text[cut:] + " ok", End: true})
			s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: "said " + text})
		}
		last := agenttest.SecretFixtures[1].Text
		s.Delta(runner.Delta{Kind: agent.KindDeltaThinking, Start: true, Text: last[:len(last)-4]})
		// the engine exits with the text open: the runner scans its tail and fails the turn
	}}
	var log bytes.Buffer
	var logMu sync.Mutex
	f.run(engine, writerFunc(func(p []byte) (int, error) {
		logMu.Lock()
		defer logMu.Unlock()
		return log.Write(p)
	}))
	require.Eventually(t, func() bool {
		kinds := f.kinds()
		return len(kinds) > 0 && kinds[len(kinds)-1] == agent.KindTurnFailed
	}, 10*time.Second, 10*time.Millisecond)

	f.mu.Lock()
	sent := f.bodies.String()
	f.mu.Unlock()
	logMu.Lock()
	logged := log.String()
	logMu.Unlock()
	for name, out := range map[string]string{"sent": sent, "logged": logged} {
		agenttest.AssertNoSecrets(t, out)
		for _, secret := range []string{adminSecret, f.lease.GitToken} {
			assert.NotContains(t, out, secret, name)
		}
	}
	assert.Contains(t, sent, "[REDACTED:corp]", "the admin's rules came with the heartbeat")
	assert.Contains(t, sent, `"start":true`)
	assert.Contains(t, logged, "live text dropped", "the server's error was logged, redacted")
}

// TestRunnerStops covers the two ways an attempt ends early: a fenced renewal, and renewals that keep failing until
// the lease would run out.
func TestRunnerStops(t *testing.T) {
	t.Cleanup(runner.SetTimings(1500*time.Millisecond, 100*time.Millisecond, 50*time.Millisecond, 500*time.Millisecond))
	waitForever := func(s *runnertest.Session) { <-s.Stopped() }

	t.Run("Fenced", func(t *testing.T) {
		f := newFakeServer(t)
		f.renew = func(agent.RenewRequest) (int, any) { return 409, agent.ProtocolError{Code: "fenced", Message: "gone"} }
		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: waitForever}
		f.run(engine, io.Discard)
		require.Eventually(t, func() bool { return len(engine.Sessions()) == 1 }, 5*time.Second, 10*time.Millisecond)
		select {
		case <-engine.Sessions()[0].Stopped():
		case <-time.After(5 * time.Second):
			t.Fatal("a fenced renewal did not stop the engine")
		}
	})

	t.Run("Unrenewable", func(t *testing.T) {
		f := newFakeServer(t)
		f.renew = func(agent.RenewRequest) (int, any) { return 500, nil }
		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: waitForever}
		f.run(engine, io.Discard)
		require.Eventually(t, func() bool { return len(engine.Sessions()) == 1 }, 5*time.Second, 10*time.Millisecond)
		started := time.Now()
		select {
		case <-engine.Sessions()[0].Stopped():
			assert.Less(t, time.Since(started), 1500*time.Millisecond, "stopped before the lease could run out")
		case <-time.After(5 * time.Second):
			t.Fatal("unconfirmed renewals did not stop the engine")
		}
	})
}

// TestRunnerCommands delivers one answer twice: the engine gets it once, and the runner acknowledges the cursor.
func TestRunnerCommands(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 100*time.Millisecond, 50*time.Millisecond, time.Second))
	f := newFakeServer(t)
	requestID := uuid.Must(uuid.NewV7()).String()
	answer := agent.Command{ID: uuid.Must(uuid.NewV7()).String(), Seq: 9, Op: agent.CommandAnswer, RequestID: requestID, Decision: agent.AllowOnce}
	answered := 0
	f.renew = func(req agent.RenewRequest) (int, any) {
		resp := agent.RenewResponse{ExpiresAt: time.Now().Add(time.Minute), Commands: []agent.Command{}, Cursor: max(req.Ack, 3)}
		if answered < 2 { // the second time as if the first answer's response was lost
			answered++
			resp.Commands, resp.Cursor = []agent.Command{answer}, 9
		}
		return 200, resp
	}
	answers := make(chan runnertest.Answer, 4)
	engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
		s.Event(agent.KindApprovalRequested, agent.ApprovalRequested{RequestID: requestID, CallID: "c1", Tool: "bash", Options: []agent.ApprovalDecision{agent.AllowOnce}})
		a, ok := s.WaitAnswer()
		if ok {
			answers <- a
		}
		<-s.Stopped()
	}}
	f.run(engine, io.Discard)
	select {
	case a := <-answers:
		assert.Equal(t, runnertest.Answer{RequestID: requestID, Decision: agent.AllowOnce}, a)
	case <-time.After(5 * time.Second):
		t.Fatal("the answer never reached the engine")
	}
	require.Eventually(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.renews) > 0 && f.renews[len(f.renews)-1].Ack == 9
	}, 5*time.Second, 10*time.Millisecond)
	assert.Empty(t, answers, "a command delivered twice is carried out once")
}

// TestRunnerSpool starts a runner where a previous one left unacknowledged events: it sends them with their IDs and as
// they were queued (a sub-agent's fields too), and with an engine that can't resume, lets the lease run out.
func TestRunnerSpool(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, time.Minute, time.Minute, time.Second))
	f := newFakeServer(t)
	f.polled = true
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	require.NoError(t, os.Mkdir(cfg.SpoolDir, 0o700))
	left := agent.RunnerEvent{ID: uuid.Must(uuid.NewV7()).String(), Kind: agent.KindMessageAgent, Turn: f.lease.Turn, Data: json.Value(`{"text":"almost done"}`)}
	step := agent.RunnerEvent{
		ID: uuid.Must(uuid.NewV7()).String(), Kind: agent.KindToolCall, Turn: f.lease.Turn,
		Data: json.Value(`{"call_id":"toolu_in","tool":"Agent","title":"Look","input":{"prompt":"look"},"parent":"toolu_a","sub_agent":{"name":"Look","background":true}}`),
	}
	b, err := json.Marshal(map[string]any{"lease": f.lease, "events": []agent.RunnerEvent{left, step}})
	require.NoError(t, err)
	spooled := filepath.Join(cfg.SpoolDir, f.lease.Attempt+".json")
	require.NoError(t, os.WriteFile(spooled, b, 0o600))
	engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(*runnertest.Session) {}}
	f.runWith(cfg, engine, io.Discard)
	require.Eventually(t, func() bool {
		_, err := os.Stat(spooled)
		return os.IsNotExist(err)
	}, 5*time.Second, 10*time.Millisecond)
	f.mu.Lock()
	defer f.mu.Unlock()
	require.Len(t, f.events, 2)
	assert.Equal(t, left.ID, f.events[0].ID)
	assert.Equal(t, step.ID, f.events[1].ID)
	assert.JSONEq(t, string(step.Data), string(f.events[1].Data), "unchanged")
	assert.Empty(t, engine.Sessions(), "the engine can't resume, so nothing restarts the turn here")
}

// TestRunnerPromptNodeRecovered: a prompt node's attempt left by a restart never resumes its engine. One whose answer
// was still spooled sends it and ends the turn without starting the engine; an unanswered one starts it afresh.
func TestRunnerPromptNodeRecovered(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	recovered := func(t *testing.T, spooled func(f *fakeServer) []agent.RunnerEvent) (*fakeServer, *runnertest.Engine, *reviewSandbox) {
		f := newFakeServer(t)
		f.polled, f.echo = true, true
		f.lease.Mode, f.lease.GitToken, f.lease.CredentialOwner = agent.PhaseNode, "", 2
		f.lease.Node = &agent.NodeTurn{Outputs: []agent.NodeOutput{{Name: "body", Type: agent.OutputText}}, MaxTurns: 1, Commit: strings.Repeat("a", 40), NoWorkspace: true}
		f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorSystem, agent.TaskCreated{Title: "summarize", Text: "Summarize", Mode: agent.PhaseNode})}
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
		require.NoError(t, os.Mkdir(cfg.SpoolDir, 0o700))
		b, err := json.Marshal(map[string]any{"lease": f.lease, "events": spooled(f)})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(cfg.SpoolDir, f.lease.Attempt+".json"), b, 0o600))
		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) { // not Resumable: a resume would start nothing
			for _, tool := range s.Turn.Tools {
				if tool.Name == "submit_outputs" {
					_, _ = tool.Call(t.Context(), json.Value(`{"body":"fresh"}`))
				}
			}
			s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
		}}
		sb := &reviewSandbox{fakeSandbox: &fakeSandbox{}}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- runner.New(cfg, []runner.Engine{engine}, io.Discard).WithSandbox(sb).Run(ctx) }()
		t.Cleanup(func() {
			cancel()
			require.NoError(t, <-done)
		})
		return f, engine, sb
	}

	t.Run("Unanswered", func(t *testing.T) {
		f, engine, sb := recovered(t, func(*fakeServer) []agent.RunnerEvent { return nil })
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Len(t, engine.Sessions(), 1, "started afresh, not resumed")
		assert.Empty(t, sb.prepared, "no workspace")
		assert.Equal(t, []agent.NodeCompleted{{Outputs: map[string]json.Value{"body": json.Value(`"fresh"`)}}}, sent[agent.NodeCompleted](f, agent.KindNodeCompleted))
	})

	t.Run("AnswerSpooled", func(t *testing.T) {
		f, engine, _ := recovered(t, func(f *fakeServer) []agent.RunnerEvent {
			return []agent.RunnerEvent{{ID: uuid.Must(uuid.NewV7()).String(), Kind: agent.KindNodeCompleted, Turn: f.lease.Turn, Data: json.Value(`{"outputs":{"body":"spooled"}}`)}}
		})
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Empty(t, engine.Sessions(), "the answer is in: no second call")
		assert.Equal(t, []agent.NodeCompleted{{Outputs: map[string]json.Value{"body": json.Value(`"spooled"`)}}}, sent[agent.NodeCompleted](f, agent.KindNodeCompleted))
	})
}

type writerFunc func([]byte) (int, error)

func (w writerFunc) Write(p []byte) (int, error) { return w(p) }

// allSecrets is a text that holds every fixture secret. The registered one is a secret only while an attempt whose git
// token it is runs.
func allSecrets(withRegistered bool) string {
	var b strings.Builder
	for _, fx := range agenttest.SecretFixtures {
		if withRegistered || fx.Secret != agenttest.RegisteredSecret {
			b.WriteString(fx.Text + " ")
		}
	}
	return b.String()
}

type syncWriter struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *syncWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

// TestRunnerErrors sends every fixture through the errors the runner returns and logs: a server's refusal of its
// first heartbeat, registration, and an engine that fails to start with the lease's git token in its message.
func TestRunnerErrors(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, time.Minute, time.Minute, time.Second))
	t.Run("Returned", func(t *testing.T) {
		f := newFakeServer(t)
		f.heartbeat = func(agent.HeartbeatRequest) (int, any) {
			return 500, agent.ProtocolError{Code: "internal", Message: allSecrets(false)}
		}
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
		err := runner.New(cfg, nil, io.Discard).Run(t.Context())
		require.Error(t, err)
		agenttest.AssertNoSecrets(t, err.Error())
		f.register = func() (int, any) { return 401, agent.ProtocolError{Code: "invalid_token", Message: allSecrets(false)} }
		_, err = runner.RegisterRunner(t.Context(), f.srv.URL, "x", "laptop", 1, nil, nil)
		require.Error(t, err)
		agenttest.AssertNoSecrets(t, err.Error())
	})

	t.Run("Logged", func(t *testing.T) {
		f := newFakeServer(t)
		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, StartErr: errors.New("no luck with " + allSecrets(true))}
		var log syncWriter
		f.run(engine, &log)
		require.Eventually(t, func() bool {
			kinds := f.kinds()
			return len(kinds) > 0 && kinds[len(kinds)-1] == agent.KindTurnFailed
		}, 5*time.Second, 10*time.Millisecond)
		logged := log.String()
		assert.Contains(t, logged, "no luck with")
		agenttest.AssertNoSecrets(t, logged)
	})
}

// TestRunnerDeadline stops attempts the lease can't be confirmed for, wherever they are stuck: starting the engine, or
// handing it an answer it never takes.
func TestRunnerDeadline(t *testing.T) {
	t.Cleanup(runner.SetTimings(1500*time.Millisecond, 100*time.Millisecond, 50*time.Millisecond, 500*time.Millisecond))
	t.Run("SlowStart", func(t *testing.T) {
		f := newFakeServer(t)
		f.renew = func(agent.RenewRequest) (int, any) { return 500, nil }
		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, BlockStart: true, StartCancelled: make(chan struct{}, 1)}
		started := time.Now()
		f.run(engine, io.Discard)
		select {
		case <-engine.StartCancelled:
			assert.Less(t, time.Since(started), 1500*time.Millisecond)
		case <-time.After(5 * time.Second):
			t.Fatal("a start that outlived the lease was not cancelled")
		}
	})

	t.Run("BlockedAnswer", func(t *testing.T) {
		f := newFakeServer(t)
		var answered sync.Once
		f.renew = func(agent.RenewRequest) (int, any) {
			status, body := 500, any(nil)
			answered.Do(func() {
				status, body = 200, agent.RenewResponse{Commands: []agent.Command{{ID: "cmd", Seq: 9, Op: agent.CommandAnswer, RequestID: "r", Decision: agent.AllowOnce}}, Cursor: 9}
			})
			return status, body
		}
		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, BlockAnswer: true, Script: func(s *runnertest.Session) { <-s.Stopped() }}
		f.run(engine, io.Discard)
		require.Eventually(t, func() bool { return len(engine.Sessions()) == 1 }, 5*time.Second, 10*time.Millisecond)
		started := time.Now()
		select {
		case <-engine.Sessions()[0].Stopped():
			assert.Less(t, time.Since(started), 1500*time.Millisecond)
		case <-time.After(5 * time.Second):
			t.Fatal("an answer the engine never took kept the attempt past its lease")
		}
	})
}

// TestRunnerFailedCommand is an answer the engine refuses: the attempt ends, and the answer is never acknowledged.
func TestRunnerFailedCommand(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	f := newFakeServer(t)
	f.renew = func(agent.RenewRequest) (int, any) {
		return 200, agent.RenewResponse{Commands: []agent.Command{{ID: "cmd", Seq: 9, Op: agent.CommandAnswer, RequestID: "r", Decision: agent.AllowOnce}}, Cursor: 9}
	}
	engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, AnswerErr: errors.New("not now"), Script: func(s *runnertest.Session) { <-s.Stopped() }}
	f.run(engine, io.Discard)
	require.Eventually(t, func() bool { return len(engine.Sessions()) == 1 }, 5*time.Second, 10*time.Millisecond)
	select {
	case <-engine.Sessions()[0].Stopped():
	case <-time.After(5 * time.Second):
		t.Fatal("a refused answer did not end the attempt")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.renews {
		assert.Zero(t, r.Ack, "the refused answer was never acknowledged")
	}
}

// TestRunnerSpoolSafety refuses a spool others can use, keeps spooled events through failures that can change, and
// resumes delta offsets past those reserved.
func TestRunnerSpoolSafety(t *testing.T) {
	t.Cleanup(runner.SetTimings(1500*time.Millisecond, 100*time.Millisecond, 50*time.Millisecond, 500*time.Millisecond))
	spoolWith := func(t *testing.T, f *fakeServer, events []agent.RunnerEvent, nextOffset int64) (*runner.Config, string) {
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
		require.NoError(t, os.Mkdir(cfg.SpoolDir, 0o700))
		b, err := json.Marshal(map[string]any{"lease": f.lease, "events": events, "next_offset": nextOffset})
		require.NoError(t, err)
		path := filepath.Join(cfg.SpoolDir, f.lease.Attempt+".json")
		require.NoError(t, os.WriteFile(path, b, 0o600))
		return cfg, path
	}
	event := agent.RunnerEvent{ID: uuid.Must(uuid.NewV7()).String(), Kind: agent.KindMessageAgent, Data: json.Value(`{"text":"kept"}`)}

	t.Run("Unsafe", func(t *testing.T) {
		f := newFakeServer(t)
		cfg, _ := spoolWith(t, f, nil, 0)
		require.NoError(t, os.Chmod(cfg.SpoolDir, 0o755))
		err := runner.New(cfg, nil, io.Discard).Run(t.Context())
		assert.ErrorContains(t, err, "chmod go-rwx")
	})

	t.Run("KeptThroughFailures", func(t *testing.T) {
		// the server stays busy for the spooled event; the runner retries it and, shut down, keeps it for the next start
		f := newFakeServer(t)
		f.polled = true
		var tries atomic.Int32
		f.refuseEvents = func() (int, any) {
			tries.Add(1)
			return 503, agent.ProtocolError{Code: "busy", Message: "later"}
		}
		cfg, path := spoolWith(t, f, []agent.RunnerEvent{event}, 0)
		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Resumable: true, Script: func(s *runnertest.Session) { <-s.Stopped() }}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- runner.New(cfg, []runner.Engine{engine}, io.Discard).Run(ctx) }()
		require.Eventually(t, func() bool { return tries.Load() >= 3 }, 5*time.Second, 10*time.Millisecond)
		cancel()
		require.NoError(t, <-done)
		b, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Contains(t, string(b), event.ID)
		assert.Empty(t, engine.Sessions(), "the engine resumes only once the event went")
	})

	t.Run("ResumedOffsets", func(t *testing.T) {
		f := newFakeServer(t)
		f.polled = true
		var sent []agent.RunnerDelta
		var sentMu sync.Mutex
		f.deltaBodies = func(b agent.DeltaBatch) {
			sentMu.Lock()
			sent = append(sent, b.Deltas...)
			sentMu.Unlock()
		}
		cfg, _ := spoolWith(t, f, nil, 2048)
		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Resumable: true, Script: func(s *runnertest.Session) {
			s.Delta(runner.Delta{Kind: agent.KindDeltaMessage, Start: true, Text: strings.Repeat("plain ", 2000), End: true})
			s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
		}}
		f.runWith(cfg, engine, io.Discard)
		require.Eventually(t, func() bool {
			sentMu.Lock()
			defer sentMu.Unlock()
			return len(sent) > 0
		}, 5*time.Second, 10*time.Millisecond)
		sentMu.Lock()
		defer sentMu.Unlock()
		assert.GreaterOrEqual(t, sent[0].Offset, int64(2048), "a resumed attempt never reuses an offset the server has seen")
	})

	t.Run("EngineState", func(t *testing.T) {
		// what the engine saved, such as its session's ID, comes back to it when it resumes after a crash
		f := newFakeServer(t)
		f.polled = true
		cfg, path := spoolWith(t, f, nil, 0)
		f.lease.Author = &agent.LeaseAuthor{Name: "Ann Lee", Email: "2+ann@noreply.test"}
		b, err := json.Marshal(map[string]any{"lease": f.lease, "engine_state": json.Value(`{"session":"s-1"}`)})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, b, 0o600))
		saved := make(chan json.Value, 1)
		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Resumable: true, Script: func(s *runnertest.Session) {
			assert.Equal(t, f.lease.Author, s.Turn.Lease.Author, "who its commits name, as spooled")
			saved <- s.Turn.State.Saved()
			assert.NoError(t, s.Turn.State.Save(json.Value(`{"session":"s-2"}`)))
			<-s.Stopped()
		}}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- runner.New(cfg, []runner.Engine{engine}, io.Discard).Run(ctx) }()
		select {
		case got := <-saved:
			assert.JSONEq(t, `{"session":"s-1"}`, string(got))
		case <-time.After(5 * time.Second):
			t.Fatal("the spooled attempt did not resume")
		}
		require.Eventually(t, func() bool {
			b, err := os.ReadFile(path)
			return err == nil && strings.Contains(string(b), `"s-2"`)
		}, 5*time.Second, 10*time.Millisecond)
		cancel()
		require.NoError(t, <-done)
		assert.ErrorIs(t, engine.Sessions()[0].Turn.State.Save(json.Value(`{}`)), context.Canceled, "an ended attempt's spool doesn't come back")
	})
}

// TestRunnerShutdown stops the runner while its engine runs: Run returns only after the engine stopped.
func TestRunnerShutdown(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, time.Minute, time.Minute, time.Second))
	f := newFakeServer(t)
	engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) { <-s.Stopped() }}
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runner.New(cfg, []runner.Engine{engine}, io.Discard).Run(ctx) }()
	require.Eventually(t, func() bool { return len(engine.Sessions()) == 1 }, 5*time.Second, 10*time.Millisecond)
	cancel()
	require.NoError(t, <-done)
	select {
	case <-engine.Sessions()[0].Stopped():
	default:
		t.Fatal("Run returned before the engine stopped")
	}
}

// TestRunnerJoinsEngineStop has an engine that finishes its turn and takes a while to stop: the runner waits for it.
func TestRunnerJoinsEngineStop(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, time.Minute, time.Minute, time.Second))
	f := newFakeServer(t)
	engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, StopDelay: 200 * time.Millisecond, Script: func(s *runnertest.Session) {
		s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
	}}
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runner.New(cfg, []runner.Engine{engine}, io.Discard).Run(ctx) }()
	require.Eventually(t, func() bool {
		kinds := f.kinds()
		return len(kinds) == 1 && kinds[0] == agent.KindTurnCompleted
	}, 5*time.Second, 10*time.Millisecond)
	cancel()
	require.NoError(t, <-done)
	select {
	case <-engine.Sessions()[0].StopDone():
	default:
		t.Fatal("Run returned before the engine finished stopping")
	}
}

// TestRunnerOffsetReservation can't write its spool when a text starts: that text is dropped rather than sent with
// offsets no restart would know were used, and the next one, once the spool is writable, starts at the same offset.
func TestRunnerOffsetReservation(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, time.Minute, time.Minute, time.Second))
	f := newFakeServer(t)
	var sent []agent.RunnerDelta
	var sentMu sync.Mutex
	f.deltaBodies = func(b agent.DeltaBatch) {
		sentMu.Lock()
		sent = append(sent, b.Deltas...)
		sentMu.Unlock()
	}
	first, second := make(chan struct{}), make(chan struct{})
	text := strings.Repeat("plain ", 2000)
	engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
		for _, step := range []chan struct{}{first, second} {
			select {
			case <-step:
			case <-s.Stopped():
				return
			}
			if step == second {
				break
			}
			s.Delta(runner.Delta{Kind: agent.KindDeltaMessage, Start: true, Text: text, End: true})
			s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: "first done"})
		}
		s.Delta(runner.Delta{Kind: agent.KindDeltaMessage, Start: true, Text: text, End: true})
		s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
	}}
	cfg := f.run(engine, io.Discard)
	require.Eventually(t, func() bool { return len(engine.Sessions()) == 1 }, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, os.MkdirAll(cfg.SpoolDir, 0o700))
	require.NoError(t, os.Chmod(cfg.SpoolDir, 0o500))
	close(first)
	require.Eventually(t, func() bool { return len(f.kinds()) == 1 }, 5*time.Second, 10*time.Millisecond)
	sentMu.Lock()
	assert.Empty(t, sent, "nothing went out on offsets the spool doesn't hold")
	sentMu.Unlock()
	require.NoError(t, os.Chmod(cfg.SpoolDir, 0o700))
	close(second)
	require.Eventually(t, func() bool { return len(f.kinds()) == 2 }, 5*time.Second, 10*time.Millisecond)
	sentMu.Lock()
	defer sentMu.Unlock()
	require.NotEmpty(t, sent)
	assert.Equal(t, int64(0), sent[0].Offset)
}

// TestRunnerRuleUpdate learns an admin rule from a heartbeat in the middle of a turn: what follows is redacted with
// it, and the text the engine had open when the rule came ends without what the old rules held back.
func TestRunnerRuleUpdate(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, time.Minute, time.Minute, time.Second))
	t.Cleanup(runner.SetHeartbeat(50 * time.Millisecond))
	f := newFakeServer(t)
	var heartbeats atomic.Int32
	f.heartbeat = func(agent.HeartbeatRequest) (int, any) {
		cfg := agent.RunnerConfig{ID: 1, Protocol: 1}
		if heartbeats.Add(1) > 1 {
			cfg.Redact = []agent.RedactRule{{Name: "corp", Pattern: `corp-[0-9]{8}`}}
		}
		return 200, cfg
	}
	ruled := make(chan struct{})
	engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
		s.Delta(runner.Delta{Kind: agent.KindDeltaMessage, Start: true, Text: "the key is corp-1234"})
		select {
		case <-ruled:
		case <-s.Stopped():
			return
		}
		s.Delta(runner.Delta{Kind: agent.KindDeltaMessage, Text: "5678, keep it", End: true})
		s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: "the key is " + adminSecret})
		s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
	}}
	f.run(engine, io.Discard)
	require.Eventually(t, func() bool { return len(engine.Sessions()) == 1 && heartbeats.Load() >= 3 }, 5*time.Second, 10*time.Millisecond)
	close(ruled)
	require.Eventually(t, func() bool { return len(f.kinds()) == 2 }, 5*time.Second, 10*time.Millisecond)
	f.mu.Lock()
	defer f.mu.Unlock()
	sent := f.bodies.String()
	assert.NotContains(t, sent, adminSecret)
	assert.NotContains(t, sent, "corp-1234", "the open text's held-back part is dropped, not sent")
	assert.Contains(t, sent, "the key is [REDACTED:corp]")
}

// TestRunnerRuleBeforeFlush learns a rule after the engine's last event and before it closes, with a text still open:
// the tail the old rules held back never goes out.
func TestRunnerRuleBeforeFlush(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, time.Minute, time.Minute, time.Second))
	t.Cleanup(test.MockVariableValue(&runner.PollEvery, 20*time.Millisecond))
	t.Cleanup(runner.SetHeartbeat(50 * time.Millisecond))
	f := newFakeServer(t)
	var heartbeats atomic.Int32
	f.heartbeat = func(agent.HeartbeatRequest) (int, any) {
		cfg := agent.RunnerConfig{ID: 1, Protocol: 1}
		if heartbeats.Add(1) > 1 {
			cfg.Redact = []agent.RedactRule{{Name: "corp", Pattern: `corp-[0-9]{8}`}}
		}
		return 200, cfg
	}
	ruled := make(chan struct{})
	engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
		s.Delta(runner.Delta{Kind: agent.KindDeltaMessage, Start: true, Text: "the key is " + adminSecret})
		s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
		select { // the rule comes now, and the engine closes with the text open
		case <-ruled:
		case <-s.Stopped():
		}
	}}
	f.run(engine, io.Discard)
	require.Eventually(t, func() bool { return len(f.kinds()) == 1 && heartbeats.Load() >= 3 }, 5*time.Second, 10*time.Millisecond)
	close(ruled)
	require.Eventually(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.polledAgain
	}, 5*time.Second, 10*time.Millisecond, "the attempt ended and the runner asked for more work")
	f.mu.Lock()
	defer f.mu.Unlock()
	assert.NotContains(t, f.bodies.String(), adminSecret)
}

// TestRunnerCommandRestart picks up an attempt a previous run left after it carried out one command and was handing
// the engine another: the first is never carried out again, and the second, which the engine may have, ends the
// attempt rather than reach it twice.
func TestRunnerCommandRestart(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	answer := func(id string) agent.Command {
		return agent.Command{ID: id, Seq: 9, Op: agent.CommandAnswer, RequestID: "r", Decision: agent.AllowOnce}
	}
	run := func(t *testing.T, recovered map[string]any, commands []agent.Command) (*fakeServer, *runnertest.Engine, string) {
		f := newFakeServer(t)
		f.polled = true
		f.renew = func(agent.RenewRequest) (int, any) {
			return 200, agent.RenewResponse{Commands: commands, Cursor: 9} // every time, as if acknowledgments were lost
		}
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
		require.NoError(t, os.Mkdir(cfg.SpoolDir, 0o700))
		recovered["lease"] = f.lease
		b, err := json.Marshal(recovered)
		require.NoError(t, err)
		spooled := filepath.Join(cfg.SpoolDir, f.lease.Attempt+".json")
		require.NoError(t, os.WriteFile(spooled, b, 0o600))
		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Resumable: true, Script: func(s *runnertest.Session) { <-s.Stopped() }}
		f.runWith(cfg, engine, io.Discard)
		require.Eventually(t, func() bool { return len(engine.Sessions()) == 1 }, 5*time.Second, 10*time.Millisecond)
		return f, engine, spooled
	}

	t.Run("Done", func(t *testing.T) {
		f, engine, _ := run(t, map[string]any{"ack": 9, "done": []string{"a"}}, []agent.Command{answer("a")})
		require.Eventually(t, func() bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			return len(f.renews) >= 3
		}, 5*time.Second, 10*time.Millisecond)
		f.mu.Lock()
		assert.Equal(t, int64(9), f.renews[0].Ack, "the restored cursor is acknowledged from the first renewal")
		f.mu.Unlock()
		select {
		case <-engine.Sessions()[0].Stopped():
			t.Fatal("a command carried out before the restart ended the attempt")
		default:
		}
		assert.Zero(t, engine.Sessions()[0].Answered(), "it never reached the engine again")
	})

	t.Run("UncertainKept", func(t *testing.T) {
		// the recovered events go out and the spool is written again before the command comes back: the mark stays,
		// for a crash right then
		left := agent.RunnerEvent{ID: uuid.Must(uuid.NewV7()).String(), Kind: agent.KindMessageAgent, Data: json.Value(`{"text":"left"}`)}
		_, _, spooled := run(t, map[string]any{"delivering": "b", "events": []agent.RunnerEvent{left}}, nil)
		var file struct {
			Events     []agent.RunnerEvent `json:"events"`
			Delivering string              `json:"delivering"`
		}
		require.Eventually(t, func() bool {
			b, err := os.ReadFile(spooled)
			return err == nil && json.Unmarshal(b, &file) == nil && len(file.Events) == 0
		}, 5*time.Second, 10*time.Millisecond, "the spool was written again once the event went")
		assert.Equal(t, "b", file.Delivering)
	})

	t.Run("Uncertain", func(t *testing.T) {
		_, engine, _ := run(t, map[string]any{"delivering": "b"}, []agent.Command{answer("b")})
		select {
		case <-engine.Sessions()[0].Stopped():
		case <-time.After(5 * time.Second):
			t.Fatal("a command the engine may have had was not left alone")
		}
		_, delivered := engine.Sessions()[0].WaitAnswer()
		assert.False(t, delivered, "it never reached the engine again")
	})
}

// fakeSandbox records what the runner asks of a sandbox.
type fakeSandbox struct {
	mu           sync.Mutex
	prepared     []agent.Lease
	recovered    []bool
	note         *runner.WorkspaceNote
	reports      []agent.WorkspaceReport // its records, one per prepared task
	removals     []agent.WorkspaceRemoval
	saved        string // the ref Cleanup answers it saved to
	reconciled   int
	fail         error
	stderr       string                                            // what each program writes to standard error, a byte at a time
	started      chan io.Writer                                    // when set, gets each program's standard error to write to
	release      chan struct{}                                     // and the programs end when it closes
	peopleErr    error                                             // People fails with it
	people       []agent.HostUser                                  // People answers these instead of fakePeople, when set
	extra        []runner.InventoryEntry                           // mirrors and quarantines, which Workspaces leaves out
	imported     []string                                          // the saves ImportSavedWork fetched
	importLeases []agent.Lease                                     // and the leases it imported them for
	start        func(args []string) (*runner.Process, error)      // starts the engine's program instead, when set
	engineOut    func(person int64, args []string) ([]byte, error) // answers RunEngine, when set
	dir          string                                            // the workspaces' folder, /sandbox/worktree when empty
	bridge       bridgeStart                                       // starts the tools bridge, when set
	startOpts    chan runner.StartOptions                          // gets each program's start options, when set
	session      *runner.KeptSession                               // the session the workspaces' folder keeps
	made         bool                                              // the workspaces' prepare made their folder
}

type bridgeStart func(token string, engine *runner.Process) (*runner.Process, *runner.MCPStdio, error)

func (s *fakeSandbox) RunEngine(_ context.Context, person int64, _ string, _ bool, args ...string) ([]byte, error) {
	if s.engineOut == nil {
		return nil, errors.New("no engine program here")
	}
	return s.engineOut(person, args)
}

func (s *fakeSandbox) Prepare(_ context.Context, lease *agent.Lease, resume bool) (runner.Workspace, *runner.WorkspaceNote, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prepared = append(s.prepared, *lease)
	s.recovered = append(s.recovered, resume)
	if s.fail != nil {
		return nil, nil, s.fail
	}
	r := agent.WorkspaceReport{Person: lease.CredentialOwner, OSUser: "anorak-test", Repo: lease.Repo.ID, Kind: agent.WorkspaceKindOf(lease.WorkspaceMode, lease.Mode), Task: lease.Task, Gen: 1}
	if !slices.Contains(s.reports, r) {
		s.reports = append(s.reports, r)
	}
	return &fakeWorkspace{sb: s, dir: cmp.Or(s.dir, "/sandbox/worktree"), stderr: s.stderr, started: s.started, release: s.release, start: s.start, bridge: s.bridge, startOpts: s.startOpts}, s.note, nil
}

func (s *fakeSandbox) ImportSavedWork(_ context.Context, lease *agent.Lease, fetch func(io.Writer) (*agent.SavedWorkMetadata, error)) ([]agent.SavedRef, error) {
	var b bytes.Buffer
	meta, err := fetch(&b)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.imported = append(s.imported, b.String())
	s.importLeases = append(s.importLeases, *lease)
	return []agent.SavedRef{{Name: "refs/anorak/saved/server/9/heads/x", SHA: meta.Manifest.Refs[0].SHA}}, nil
}

func (s *fakeSandbox) Workspaces() ([]agent.WorkspaceReport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.reports), nil
}

func (s *fakeSandbox) BindSave(context.Context, runner.SaveInstruction) error { return nil }

func (s *fakeSandbox) Inventory() ([]runner.InventoryEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries := make([]runner.InventoryEntry, 0, len(s.reports)+len(s.extra))
	for _, r := range s.reports {
		entries = append(entries, runner.InventoryEntry{WorkspaceReport: r, State: "ready"})
	}
	return append(entries, s.extra...), nil
}

func (s *fakeSandbox) Cleanup(_ context.Context, rm agent.WorkspaceRemoval) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removals = append(s.removals, rm)
	s.reports = slices.DeleteFunc(s.reports, func(r agent.WorkspaceReport) bool { return r == rm.WorkspaceReport })
	return s.saved, nil
}

func (s *fakeSandbox) Reconcile(context.Context) ([]runner.SavedWork, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reconciled++
	if s.saved == "" {
		return nil, nil
	}
	return []runner.SavedWork{{Workspace: agent.WorkspaceReport{Person: 2, Repo: 7, Kind: agent.WorkspaceBuild, Task: 9, Gen: 1}, Ref: "refs/anorak/saved/task-9/1"}}, nil
}

var fakePeople = []agent.HostUser{{ID: 2, OSUser: "anorak-tj"}, {ID: 4, OSUser: "anorak-sam"}}

func (s *fakeSandbox) People() ([]agent.HostUser, error) {
	if s.peopleErr != nil {
		return nil, s.peopleErr
	}
	if s.people != nil {
		return s.people, nil
	}
	return fakePeople, nil
}

func (s *fakeSandbox) removedCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.removals)
}

type fakeWorkspace struct {
	sb          *fakeSandbox
	dir, stderr string
	started     chan io.Writer
	release     chan struct{}
	start       func(args []string) (*runner.Process, error)
	bridge      bridgeStart
	startOpts   chan runner.StartOptions
}

func (w *fakeWorkspace) StartWith(ctx context.Context, stderr io.Writer, opts runner.StartOptions, engine string, args ...string) (*runner.Process, error) {
	if w.startOpts != nil {
		w.startOpts <- opts
	}
	return w.Start(ctx, stderr, engine, args...)
}

func (w *fakeWorkspace) Dir() string { return w.dir }

func (w *fakeWorkspace) Diff(_ context.Context, req runner.DiffRequest) (*runner.DiffAnswer, error) {
	return &runner.DiffAnswer{Diff: "+fixed " + req.File, Files: []string{"a.go"}}, nil
}

func (s *fakeSandbox) PullReviews() bool { return true }

func (w *fakeWorkspace) TakeSession() (*runner.KeptSession, error) {
	w.sb.mu.Lock()
	defer w.sb.mu.Unlock()
	kept := w.sb.session
	w.sb.session = nil
	return kept, nil
}

func (w *fakeWorkspace) Made() bool {
	w.sb.mu.Lock()
	defer w.sb.mu.Unlock()
	return w.sb.made
}

func (w *fakeWorkspace) KeepSession(s *runner.KeptSession) error {
	w.sb.mu.Lock()
	defer w.sb.mu.Unlock()
	w.sb.session = s
	return nil
}

func (w *fakeWorkspace) StartBridge(_ context.Context, _ io.Writer, token string, engine *runner.Process) (*runner.Process, *runner.MCPStdio, error) {
	if w.bridge == nil {
		return nil, nil, runner.ErrNoBridge
	}
	return w.bridge(token, engine)
}

func (w *fakeWorkspace) Start(_ context.Context, stderr io.Writer, _ string, args ...string) (*runner.Process, error) {
	if w.start != nil {
		return w.start(args)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range len(w.stderr) {
			_, _ = stderr.Write([]byte{w.stderr[i]})
		}
		if w.started != nil {
			w.started <- stderr
			<-w.release
		}
	}()
	wait := func() error {
		<-done
		return nil
	}
	return runner.NewProcess(nil, nil, wait, func() error { return nil }), nil
}

// TestRunnerSandbox runs a turn in a sandbox: the workspace is prepared before the engine starts and recorded, reported
// on heartbeats, and removed once the server says the task is finished. What the engine's programs write to standard
// error is logged redacted, a line at a time. A workspace that can't be prepared fails the turn.
func TestRunnerSandbox(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, time.Minute, time.Minute, time.Second))
	t.Cleanup(runner.SetHeartbeat(50 * time.Millisecond))
	t.Run("Workspace", func(t *testing.T) {
		f := newFakeServer(t)
		f.lease.CredentialOwner, f.lease.Repo = 2, agent.LeaseRepo{ID: 7, Owner: "o", Name: "r", CloneURL: "https://public.invalid/o/r.git"}
		f.lease.Repos = []agent.LeaseAddedRepo{{ID: 8, Owner: "o", Name: "lib", CloneURL: "https://public.invalid/o/lib.git", Folder: ".anorak-repos/o/lib", BaseBranch: "main", BaseSHA: strings.Repeat("a", 40)}}
		var reported atomic.Bool
		var people atomic.Value
		f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
			people.Store(req.Users)
			cfg := agent.RunnerConfig{ID: 1, Protocol: 1}
			if len(req.Workspaces) == 1 && req.Workspaces[0].Person == 2 && req.Workspaces[0].Repo == 7 && req.Workspaces[0].Task == 1 {
				reported.Store(true)
				cfg.Remove = []agent.WorkspaceRemoval{{WorkspaceReport: req.Workspaces[0], Reason: agent.RemovalTaskDone}}
			}
			return 200, cfg
		}
		sb := &fakeSandbox{stderr: allSecrets(true) + "\nlast words", note: &runner.WorkspaceNote{Head: "abc", Behind: true}, saved: "refs/anorak/saved/task-1/1"}
		var workspace, note atomic.Value
		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
			workspace.Store(s.Turn.Worktree.Dir())
			note.Store(s.Turn.Workspace)
			p, err := s.Turn.Worktree.Start(t.Context(), "sh")
			if assert.NoError(t, err) {
				assert.NoError(t, p.Wait())
			}
			s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
		}}
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		var log syncWriter
		go func() { done <- runner.New(cfg, []runner.Engine{engine}, &log).WithSandbox(sb).Run(ctx) }()
		require.Eventually(t, func() bool { return sb.removedCount() == 1 }, 5*time.Second, 10*time.Millisecond, "the finished task's workspace was removed")
		cancel()
		require.NoError(t, <-done)
		assert.True(t, reported.Load())
		assert.Equal(t, fakePeople, people.Load(), "the heartbeat reports who the sandbox maps")
		assert.Equal(t, "/sandbox/worktree", workspace.Load())
		assert.Equal(t, sb.note, note.Load(), "the engine hears where a kept workspace stands")
		assert.Equal(t, []bool{false}, sb.recovered, "a new attempt changes the folder as prepare decides")
		assert.Equal(t, f.srv.URL+"/o/r.git", sb.prepared[0].Repo.CloneURL, "cloned from the server the host was registered with")
		assert.Equal(t, f.srv.URL+"/o/lib.git", sb.prepared[0].Repos[0].CloneURL, "an added repo too")
		require.Len(t, sb.removals, 1)
		assert.Equal(t, agent.RemovalTaskDone, sb.removals[0].Reason)
		assert.Equal(t, 1, sb.reconciled, "the sandbox finished what a restart cut short before the first heartbeat")
		assert.Contains(t, log.String(), "ref=refs/anorak/saved/task-1/1", "the host log says where the save went")
		assert.Contains(t, log.String(), "ref=refs/anorak/saved/task-9/1", "also for a removal a restart finished")

		logged := log.String()
		agenttest.AssertNoSecrets(t, logged)
		assert.Contains(t, logged, `msg="engine stderr" attempt=`)
		assert.Contains(t, logged, `engine=sh line=[REDACTED:private_key]`, "a secret across lines too")
		assert.Contains(t, logged, `remote: token [REDACTED:secret] accepted`)
		assert.Contains(t, logged, `line="last words"`, "what has no line end yet is logged when the program ends")
	})

	t.Run("StderrRules", func(t *testing.T) {
		// a rule that comes while a program runs redacts what it writes from then on, even across lines
		f := newFakeServer(t)
		var ruled atomic.Bool
		var heartbeats atomic.Int32
		f.heartbeat = func(agent.HeartbeatRequest) (int, any) {
			cfg := agent.RunnerConfig{ID: 1, Protocol: 1}
			if ruled.Load() {
				heartbeats.Add(1)
				cfg.Redact = []agent.RedactRule{{Name: "corp", Pattern: `corp-[0-9]{4}\n[0-9]{4}`}, {Name: "quoted", Pattern: `corp-"[0-9]{4}`}}
			}
			return 200, cfg
		}
		sb := &fakeSandbox{started: make(chan io.Writer), release: make(chan struct{})}
		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
			p, err := s.Turn.Worktree.Start(t.Context(), "sh")
			if assert.NoError(t, err) {
				assert.NoError(t, p.Wait())
			}
			s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
		}}
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		var log syncWriter
		go func() { done <- runner.New(cfg, []runner.Engine{engine}, &log).WithSandbox(sb).Run(ctx) }()
		stderr := <-sb.started
		// past what the stream holds back, so it waits for its line end, which the log escapes to corp-\"1234
		_, _ = stderr.Write([]byte(`corp-"1234` + strings.Repeat("y", 8*1024)))
		ruled.Store(true)
		require.Eventually(t, func() bool { return heartbeats.Load() >= 2 }, 5*time.Second, 10*time.Millisecond)
		_, _ = stderr.Write([]byte("corp-1234\n9876 done\n"))
		// a line without an end is logged in pieces rather than held whole
		_, _ = stderr.Write([]byte(strings.Repeat("x", 32*1024)))
		close(sb.release)
		require.Eventually(t, func() bool { return len(f.kinds()) == 1 }, 5*time.Second, 10*time.Millisecond)
		cancel()
		require.NoError(t, <-done)
		logged := log.String()
		assert.NotContains(t, logged, "corp-1234")
		assert.NotContains(t, logged, `1234yyyy`)
		assert.NotContains(t, logged, "9876 done")
		assert.Contains(t, logged, `line="[REDACTED:quoted]yyyy`)
		assert.Contains(t, logged, `[REDACTED:corp] done"`)
		assert.Equal(t, 2, strings.Count(logged, "engine=sh line=x"))
	})

	t.Run("ManyWorkspaces", func(t *testing.T) {
		// more workspaces than a heartbeat takes, one task in two people's sandboxes
		sb := &fakeSandbox{}
		for task := int64(1); task <= 300; task++ {
			sb.reports = append(sb.reports, agent.WorkspaceReport{Person: 2, OSUser: "anorak-a", Repo: 1, Kind: agent.WorkspaceBuild, Task: task, Gen: 1})
		}
		sb.reports = append(sb.reports, agent.WorkspaceReport{Person: 3, OSUser: "anorak-b", Repo: 1, Kind: agent.WorkspaceBuild, Task: 300, Gen: 1})
		sb.reports[0].Blocked = true
		sb.extra = []runner.InventoryEntry{
			{WorkspaceReport: agent.WorkspaceReport{Person: 2, OSUser: "anorak-a", Repo: 1, Kind: agent.WorkspaceBuild, Task: 9, Gen: 1}, Quarantine: "1-9-1", Blocker: &agent.Blocker{Code: agent.BlockerQuarantined}},
			{WorkspaceReport: agent.WorkspaceReport{Person: 2, OSUser: "anorak-a", Repo: 1, Kind: agent.WorkspaceMirror, Gen: 2}, State: "ready", Blocker: &agent.Blocker{Code: agent.BlockerTooMany}},
		}
		f := newFakeServer(t)
		f.holdLease.Store(true)
		var wrong atomic.Value
		f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
			cfg := agent.RunnerConfig{ID: 1, Protocol: 1}
			if len(req.Workspaces) > agent.MaxWorkspaces || len(slices.Compact(slices.Clone(req.Workspaces))) != len(req.Workspaces) {
				wrong.Store(fmt.Sprintf("a heartbeat reported %d workspaces, or one twice", len(req.Workspaces)))
			}
			if req.Blocked != 3 || req.Blockers != nil {
				wrong.Store(fmt.Sprintf("a heartbeat counted %d entries left for the admin of all the host's, not 3 (a blocked mirror is one), or listed them in format 2", req.Blocked))
			}
			for _, w := range req.Workspaces {
				if w.Task == 300 {
					cfg.Remove = append(cfg.Remove, agent.WorkspaceRemoval{WorkspaceReport: w, Reason: agent.RemovalTaskDone})
				}
			}
			return 200, cfg
		}
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- runner.New(cfg, nil, io.Discard).WithSandbox(sb).Run(ctx) }()
		require.Eventually(t, func() bool { return sb.removedCount() == 2 }, 5*time.Second, 10*time.Millisecond, "the last task's workspaces were reported in time, and removed")
		cancel()
		require.NoError(t, <-done)
		assert.Nil(t, wrong.Load())
		for _, rm := range sb.removals {
			assert.Equal(t, int64(300), rm.Task)
		}
	})

	t.Run("PeopleUnreadable", func(t *testing.T) {
		// a sandbox config that can't be read is reported as mapping nobody, so the server runs nothing here
		f := newFakeServer(t)
		f.holdLease.Store(true)
		reports := make(chan []agent.HostUser, 8)
		f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
			select {
			case reports <- req.Users:
			default:
			}
			return 200, agent.RunnerConfig{ID: 1, Protocol: 1}
		}
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		var log syncWriter
		go func() {
			done <- runner.New(cfg, nil, &log).WithSandbox(&fakeSandbox{peopleErr: errors.New("config owned by someone else")}).Run(ctx)
		}()
		assert.Empty(t, <-reports)
		assert.Empty(t, <-reports, "so the first heartbeat finished before the runner stops")
		cancel()
		require.NoError(t, <-done)
		assert.Contains(t, log.String(), "reported as nobody")
	})

	t.Run("PrepareFails", func(t *testing.T) {
		for err, want := range map[error]string{
			errors.New("no disk"):      `{"reason":"workspace_failed","retryable":true}`,
			runner.ErrWorkspaceBlocked: `{"reason":"workspace_blocked","retryable":false}`,
			fmt.Errorf("prepare: %w", &runner.BlockedError{Code: agent.BlockerUnattributed, Detail: "user 3's mirror"}): `{"reason":"workspace_blocked","retryable":false,"blocker":"unattributed"}`,
			runner.ErrWorkspaceBusy:      `{"reason":"workspace_busy","retryable":false}`,
			runner.ErrWorkspaceSaving:    `{"reason":"workspace_saving","retryable":true}`,
			runner.ErrWorkspaceAbandoned: "",
		} {
			f := newFakeServer(t)
			engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(*runnertest.Session) {}}
			cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			var log syncWriter
			go func() {
				done <- runner.New(cfg, []runner.Engine{engine}, &log).WithSandbox(&fakeSandbox{fail: err}).Run(ctx)
			}()
			if want == "" {
				require.Eventually(t, func() bool { return strings.Contains(log.String(), "the lease will run out") }, 5*time.Second, 10*time.Millisecond)
			} else {
				require.Eventually(t, func() bool {
					kinds := f.kinds()
					return len(kinds) == 1 && kinds[0] == agent.KindTurnFailed
				}, 5*time.Second, 10*time.Millisecond)
			}
			cancel()
			require.NoError(t, <-done)
			assert.Empty(t, engine.Sessions(), "the engine never started")
			f.mu.Lock()
			if want == "" {
				assert.Empty(t, f.events, "an abandoned attempt reports no turn.failed")
			} else {
				assert.JSONEq(t, want, string(f.events[0].Data))
			}
			f.mu.Unlock()
		}
	})
}

// TestRunnerReportFormats reports in format 2 until an answer confirms protocol 3, then the whole inventory in format
// 3 with the users' UIDs; again in format 2 after an answer says 2, and at once in format 2 when a server refuses a
// format-3 report, as one rolled back does. A config it can't read is reported as unknown users in format 3.
func TestRunnerReportFormats(t *testing.T) {
	t.Cleanup(runner.SetHeartbeat(10 * time.Millisecond))
	mirror := runner.InventoryEntry{WorkspaceReport: agent.WorkspaceReport{Person: 2, OSUser: "anorak-tj", OSUID: 1002, Repo: 7, Kind: agent.WorkspaceMirror, Gen: 1}, State: "ready"}
	run := func(t *testing.T, sb *fakeSandbox, answers []int, want int) []agent.HeartbeatRequest {
		f := newFakeServer(t)
		f.holdLease.Store(true)
		var mu sync.Mutex
		var reqs []agent.HeartbeatRequest
		f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
			mu.Lock()
			defer mu.Unlock()
			reqs = append(reqs, req)
			protocol := agent.ProtocolMax
			if n := len(reqs) - 1; n < len(answers) {
				protocol = answers[n]
			}
			if protocol == 0 {
				return http.StatusRequestEntityTooLarge, agent.ProtocolError{Code: "http", Message: "too large"}
			}
			return http.StatusOK, agent.RunnerConfig{ID: 1, Protocol: protocol}
		}
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- runner.New(cfg, nil, io.Discard).WithSandbox(sb).Run(ctx) }()
		require.Eventually(t, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(reqs) >= want
		}, 10*time.Second, time.Millisecond)
		cancel()
		require.NoError(t, <-done)
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(reqs[:want])
	}
	formats := func(reqs []agent.HeartbeatRequest) (out []int) {
		for _, r := range reqs {
			out = append(out, agent.FormatOf(r.ReportFormat))
		}
		return out
	}

	people := []agent.HostUser{{ID: 2, OSUser: "anorak-tj", UID: 1002}}
	reqs := run(t, &fakeSandbox{extra: []runner.InventoryEntry{mirror}, people: people}, []int{3, 2, 3, 0, 3}, 6)
	assert.Equal(t, []int{2, 3, 2, 3, 2, 3}, formats(reqs), "the fourth refused, sent again at once in format 2")
	assert.Equal(t, []agent.HostUser{{ID: 2, OSUser: "anorak-tj"}}, reqs[0].Users, "format 2 names no UIDs")
	assert.Empty(t, reqs[0].Inventory)
	assert.Equal(t, people, reqs[1].Users)
	assert.Equal(t, []agent.InventoryEntry{mirror}, reqs[1].Inventory)
	assert.Empty(t, reqs[1].Workspaces)

	reqs = run(t, &fakeSandbox{peopleErr: errors.New("config owned by someone else")}, []int{3}, 2)
	assert.False(t, reqs[0].UsersUnknown, "format 2 can't say")
	assert.True(t, reqs[1].UsersUnknown)
	assert.Empty(t, reqs[1].Users)
}

// clearingSandbox carries out clears: it answers every listed entry with its attempt, saying whether the server takes
// clears.
type clearingSandbox struct {
	*fakeSandbox
	mu    sync.Mutex
	takes []bool
}

func (s *clearingSandbox) Clears(_ context.Context, entries []runner.InventoryEntry, serverTakes bool) ([]runner.InventoryEntry, error) {
	s.mu.Lock()
	s.takes = append(s.takes, serverTakes)
	s.mu.Unlock()
	var asks []runner.InventoryEntry
	for _, e := range entries {
		e.Clear = &agent.ClearRequest{Attempt: 2}
		asks = append(asks, e)
	}
	return asks, nil
}

// TestRunnerClears sends a host's clears only in format 3, and only to a server whose last answer said it takes them.
func TestRunnerClears(t *testing.T) {
	t.Cleanup(runner.SetHeartbeat(10 * time.Millisecond))
	mirror := runner.InventoryEntry{WorkspaceReport: agent.WorkspaceReport{Person: 2, OSUser: "anorak-tj", OSUID: 1002, Repo: 7, Kind: agent.WorkspaceMirror, Gen: 1}, State: "ready", Blocker: &agent.Blocker{Code: agent.BlockerExportFailed}}
	sb := &clearingSandbox{fakeSandbox: &fakeSandbox{extra: []runner.InventoryEntry{mirror}, people: []agent.HostUser{{ID: 2, OSUser: "anorak-tj", UID: 1002}}}}
	f := newFakeServer(t)
	f.holdLease.Store(true)
	var mu sync.Mutex
	var reqs []agent.HeartbeatRequest
	f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
		mu.Lock()
		defer mu.Unlock()
		reqs = append(reqs, req)
		return http.StatusOK, agent.RunnerConfig{ID: 1, Protocol: 3, Clears: len(reqs) >= 3}
	}
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runner.New(cfg, nil, io.Discard).WithSandbox(sb).Run(ctx) }()
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(reqs) >= 5
	}, 10*time.Second, time.Millisecond)
	cancel()
	require.NoError(t, <-done)
	mu.Lock()
	defer mu.Unlock()
	assert.Empty(t, reqs[0].Clears, "format 2")
	assert.Empty(t, reqs[1].Clears, "format 3, to a server that didn't say it takes clears")
	assert.Empty(t, reqs[2].Clears)
	want := mirror
	want.Clear = &agent.ClearRequest{Attempt: 2}
	assert.Equal(t, []agent.InventoryEntry{want}, reqs[3].Clears, "once the server said so")
	assert.Equal(t, []agent.InventoryEntry{mirror}, reqs[3].Inventory, "the inventory carries no clear")
	sb.mu.Lock()
	defer sb.mu.Unlock()
	assert.Equal(t, []bool{false, false, false, true}, sb.takes[:4], "the sandbox takes new requests only once the server said so")
}

// TestImportSavedWork fetches a save through an attempt running here and hands it to the sandbox with that attempt's
// lease; another generation, or the attempt once its turn is over, imports nothing.
func TestImportSavedWork(t *testing.T) {
	f := newFakeServer(t)
	bundle := []byte("a saved bundle")
	sum := sha256.Sum256(bundle)
	meta := agent.SavedWorkMetadata{
		SavedWork: agent.SavedWork{ID: 9, Kind: agent.WorkspaceMirror, Tasks: []int64{}, Size: int64(len(bundle)), Checksum: hex.EncodeToString(sum[:])},
		Manifest:  &agent.SaveManifest{Version: agent.SaveManifestVersion, Kind: agent.WorkspaceMirror, Refs: []agent.SavedRef{{Name: "refs/heads/x", SHA: strings.Repeat("a", 40)}}},
	}
	f.saved = func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, agent.RunnerAPIPrefix+"/leases/"+f.lease.Attempt+"/saved/9", r.URL.Path)
		assert.Equal(t, "1", r.URL.Query().Get("gen"))
		writeSaved(w, meta, bundle, true)
	}
	sb := &fakeSandbox{started: make(chan io.Writer), release: make(chan struct{})}
	engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
		p, err := s.Turn.Worktree.Start(t.Context(), "sh")
		if assert.NoError(t, err) {
			assert.NoError(t, p.Wait())
		}
		s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
	}}
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	r := runner.New(cfg, []runner.Engine{engine}, io.Discard).WithSandbox(sb)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	<-sb.started // the turn's program runs, so its attempt is here

	_, err := r.ImportSavedWork(t.Context(), f.lease.Attempt, f.lease.Gen+1, 9)
	require.ErrorContains(t, err, "no such attempt")
	refs, err := r.ImportSavedWork(t.Context(), f.lease.Attempt, f.lease.Gen, 9)
	require.NoError(t, err)
	assert.Equal(t, []agent.SavedRef{{Name: "refs/anorak/saved/server/9/heads/x", SHA: strings.Repeat("a", 40)}}, refs)
	sb.mu.Lock()
	assert.Equal(t, []string{string(bundle)}, sb.imported)
	assert.Equal(t, f.lease.Attempt, sb.importLeases[0].Attempt)
	sb.mu.Unlock()

	close(sb.release)
	require.Eventually(t, func() bool { return len(f.kinds()) == 1 }, 5*time.Second, 10*time.Millisecond)
	cancel()
	require.NoError(t, <-done)
	_, err = r.ImportSavedWork(t.Context(), f.lease.Attempt, f.lease.Gen, 9)
	assert.ErrorContains(t, err, "no such attempt", "once the turn is over")
}

// terminalSandbox is a fakeSandbox with terminals, keeping the windows it was given and noting the ones closed.
type terminalSandbox struct {
	*fakeSandbox
	windows []agent.TerminalWindowReport
	closed  chan agent.TerminalWindowReport
	stops   atomic.Int32
}

func (*terminalSandbox) TerminalsAvailable() bool       { return true }
func (*terminalSandbox) StartTerminals(context.Context) {}
func (s *terminalSandbox) StopTerminals()               { s.stops.Add(1) }

func (*terminalSandbox) OpenTerminal(context.Context, runner.TerminalOpen) (runner.Terminal, error) {
	return nil, runner.ErrTerminalNoWorkspace
}

func (s *terminalSandbox) TerminalWindows() ([]agent.TerminalWindowReport, error) {
	return s.windows, nil
}

func (s *terminalSandbox) CloseTerminalWindows(_ context.Context, w agent.TerminalWindowReport) error {
	s.closed <- w
	return nil
}

// TestRunnerTerminalClosures reports the sandbox's terminal windows in the heartbeat and closes those the answer says
// to, and ends every shell while the server refuses terminals as it does with agents off.
func TestRunnerTerminalClosures(t *testing.T) {
	t.Cleanup(runner.SetHeartbeat(50 * time.Millisecond))
	project := agent.TerminalWindowReport{Person: 2, Repo: 7, Kind: agent.WorkspaceProjectFolder}
	task := agent.TerminalWindowReport{Person: 2, Repo: 7, Kind: agent.WorkspaceBuild, Task: 1}
	f := newFakeServer(t)
	var reported atomic.Value
	f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
		reported.Store(req.Terminals)
		return 200, agent.RunnerConfig{ID: 1, Protocol: 1, CloseTerminals: []agent.TerminalWindowReport{task}}
	}
	f.holdLease.Store(true)
	sb := &terminalSandbox{fakeSandbox: &fakeSandbox{}, windows: []agent.TerminalWindowReport{project, task}, closed: make(chan agent.TerminalWindowReport, 16)}
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runner.New(cfg, nil, io.Discard).WithSandbox(sb).Run(ctx) }()
	select {
	case w := <-sb.closed:
		assert.Equal(t, task, w)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "no window was closed")
	}
	require.Eventually(t, func() bool { return sb.stops.Load() > 0 }, 5*time.Second, 10*time.Millisecond, "the fake server answers 404, as with agents off")
	cancel()
	require.NoError(t, <-done)
	assert.Equal(t, []agent.TerminalWindowReport{project, task}, reported.Load())
}

// appSandbox is a fakeSandbox that runs apps, reporting the ones it was given and noting the stops and reserved ports.
type appSandbox struct {
	*fakeSandbox
	reports  []agent.AppReport
	stopped  chan appStops
	reserved atomic.Value
	started  atomic.Bool
}

func (*appSandbox) PreviewsAvailable() bool        { return true }
func (s *appSandbox) StartApps(context.Context)    { s.started.Store(true) }
func (*appSandbox) StopApps()                      {}
func (*appSandbox) SetAppsChanged(func())          {}
func (s *appSandbox) SetReservedPorts(ports []int) { s.reserved.Store(ports) }

func (s *appSandbox) AppReports(context.Context) ([]agent.AppReport, error) { return s.reports, nil }

func (*appSandbox) AppOutput(context.Context, string) ([]byte, error) {
	return nil, runner.ErrAppNotFound
}

func (*appSandbox) DialApp(context.Context, runner.AppDial) (*net.TCPConn, error) {
	return nil, runner.ErrAppNotFound
}

type appStops struct {
	stops []agent.AppStop
	ended []string
}

func (s *appSandbox) StopAppRuns(_ context.Context, stops []agent.AppStop, ended []string) error {
	s.stopped <- appStops{stops, ended}
	return nil
}

// TestRunnerApps lists ext:previews for a sandbox that runs apps, reports all its apps in the heartbeat, and passes on
// the answer's stops, with the ended runs the heartbeat named, and the server's ports, with its address's on this
// machine.
func TestRunnerApps(t *testing.T) {
	t.Cleanup(runner.SetHeartbeat(50 * time.Millisecond))
	run := uuid.Must(uuid.NewV7()).String()
	app := agent.AppReport{Run: run, Person: 2, Repo: 7, Kind: agent.WorkspaceBuild, Task: 1, Source: agent.AppSourceAgent, State: agent.AppRunning, Ports: []int{5173}}
	ended := agent.AppReport{Run: uuid.Must(uuid.NewV7()).String(), Person: 2, Repo: 7, Kind: agent.WorkspaceBuild, Task: 2, Source: agent.AppSourceAgent, State: agent.AppExited, Status: "0", Ended: 1766100000}
	stop := agent.AppStop{Run: run, Reason: agent.AppStopIdle}
	f := newFakeServer(t)
	var reported, extensions atomic.Value
	var all atomic.Bool
	f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
		reported.Store(req.Apps)
		all.Store(req.AppsAll)
		if req.Capabilities != nil {
			extensions.Store(req.Capabilities.Extensions)
		}
		return 200, agent.RunnerConfig{ID: 1, Protocol: 1, StopApps: []agent.AppStop{stop}, ReservedPorts: []int{2222}}
	}
	f.holdLease.Store(true)
	sb := &appSandbox{fakeSandbox: &fakeSandbox{}, reports: []agent.AppReport{app, ended}, stopped: make(chan appStops, 16)}
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runner.New(cfg, nil, io.Discard).WithSandbox(sb).Run(ctx) }()
	select {
	case got := <-sb.stopped:
		assert.Equal(t, appStops{[]agent.AppStop{stop}, []string{ended.Run}}, got)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "no app was stopped")
	}
	cancel()
	require.NoError(t, <-done)
	assert.True(t, sb.started.Load())
	assert.Equal(t, []agent.AppReport{app, ended}, reported.Load())
	assert.True(t, all.Load())
	assert.Contains(t, extensions.Load(), agent.ExtensionPreviews)
	assert.Contains(t, extensions.Load(), agent.ExtensionPullReviews, "its sandbox runs pull request turns")
	port, err := strconv.Atoi(f.srv.URL[strings.LastIndexByte(f.srv.URL, ':')+1:])
	require.NoError(t, err)
	assert.ElementsMatch(t, []int{2222, port}, sb.reserved.Load())
}

// TestRunnerMemory: a turn of a person with memory starts with their notes and the memory tool, whose call reaches the
// server under one key, tried once more after a failure; any other turn gets neither.
func TestRunnerMemory(t *testing.T) {
	memoryTool := func(s *runnertest.Session) *runner.Tool {
		if i := slices.IndexFunc(s.Turn.Tools, func(tool runner.Tool) bool { return tool.Name == "memory" }); i >= 0 {
			return &s.Turn.Tools[i]
		}
		return nil
	}
	t.Run("Owner", func(t *testing.T) {
		f := newFakeServer(t)
		f.memory = &agent.MemorySnapshot{Head: "abc", Notes: []agent.MemoryNote{{Note: "user", Entries: []string{"Prefers short PRs."}, Gauge: "USER 1% — 18/1,375"}}}
		f.memoryFails.Store(1)
		answers := make(chan string, 1)
		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
			assert.Equal(t, f.memory, s.Turn.Memory)
			tool := memoryTool(s)
			if !assert.NotNil(t, tool) {
				answers <- ""
				return
			}
			out, err := tool.Call(t.Context(), json.Value(`{"action":"add","note":"user","content":"Uses pnpm."}`))
			assert.NoError(t, err)
			answers <- out
			s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
		}}
		f.run(engine, io.Discard)
		select {
		case out := <-answers:
			assert.JSONEq(t, `{"changed":true,"entries":["Uses pnpm."],"gauge":"USER 0% — 10/1,375"}`, out)
		case <-time.After(10 * time.Second):
			require.Fail(t, "the turn never called the tool")
		}
		f.mu.Lock()
		calls := slices.Clone(f.memoryCalls)
		f.mu.Unlock()
		require.Len(t, calls, 2, "a failed call is tried once more")
		assert.NotEmpty(t, calls[0].Key)
		assert.Equal(t, agent.MemoryRequest{Gen: f.lease.Gen, Key: calls[0].Key, Action: "add", Note: "user", Content: "Uses pnpm."}, calls[1], "under the same key")
	})
	t.Run("Shared", func(t *testing.T) {
		f := newFakeServer(t)
		f.memory = &agent.MemorySnapshot{Head: "abc", Shared: true, Notes: []agent.MemoryNote{{Note: "repo", Repo: "tj/app", Entries: []string{}, Gauge: "REPO 0% — 0/5,000"}}}
		answers := make(chan string, 1)
		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
			tool := memoryTool(s)
			if !assert.NotNil(t, tool) {
				answers <- ""
				return
			}
			assert.Contains(t, string(tool.InputSchema), `"enum":["user","memory","repo","mine"]`)
			assert.Contains(t, tool.Description, "only when they ask for something for themselves alone")
			out, err := tool.Call(runner.WithCallID(t.Context(), "toolu 01/x"), json.Value(`{"action":"add","note":"mine","content":"Short replies."}`))
			assert.NoError(t, err)
			answers <- out
			s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
		}}
		f.run(engine, io.Discard)
		select {
		case <-answers:
		case <-time.After(10 * time.Second):
			require.Fail(t, "the turn never called the tool")
		}
		f.mu.Lock()
		calls := slices.Clone(f.memoryCalls)
		f.mu.Unlock()
		require.Len(t, calls, 1)
		assert.Equal(t, "toolu_01_x", calls[0].Call, "the call's ID as the journal keeps it")
		assert.Equal(t, "mine", calls[0].Note)
	})
	t.Run("NotTheOwner", func(t *testing.T) {
		f := newFakeServer(t)
		seen := make(chan bool, 1)
		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
			seen <- s.Turn.Memory == nil && memoryTool(s) == nil
			s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
		}}
		f.run(engine, io.Discard)
		select {
		case none := <-seen:
			assert.True(t, none, "no snapshot and no tool")
		case <-time.After(10 * time.Second):
			require.Fail(t, "the turn never started")
		}
	})
}

// TestRunnerReviewTurnTools: a review turn gets submit_review alone and no memory, spent already when an earlier
// attempt of the turn answered; other turns don't get it.
func TestRunnerReviewTurnTools(t *testing.T) {
	names := func(s *runnertest.Session) []string {
		var n []string
		for _, tool := range s.Turn.Tools {
			n = append(n, tool.Name)
		}
		return n
	}
	run := func(t *testing.T, mode agent.Phase, answered bool, script func(*runnertest.Session)) {
		f := newFakeServer(t)
		f.lease.Mode = mode
		if answered {
			e := envelope(agent.KindReviewCompleted, agent.ActorAgent, agent.ReviewCompleted{Verdict: agent.VerdictSignOff, Summary: "Fine."})
			e.Turn = f.lease.Turn
			f.conversation = []agent.Envelope{e}
		}
		f.memory = &agent.MemorySnapshot{Head: "abc"}
		done := make(chan struct{})
		f.run(&runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
			defer close(done)
			script(s)
			s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
		}}, io.Discard)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			require.Fail(t, "the turn never started")
		}
	}
	review := `{"verdict":"sign_off","summary":"Fine."}`
	run(t, agent.PhaseReview, false, func(s *runnertest.Session) {
		assert.Equal(t, []string{"submit_review"}, names(s))
		assert.Nil(t, s.Turn.Memory)
		_, err := s.Turn.Tools[0].Call(t.Context(), json.Value(`{"verdict":"sign_off"}`))
		assert.Error(t, err, "no summary")
		_, err = s.Turn.Tools[0].Call(t.Context(), json.Value(review))
		assert.NoError(t, err, "an invalid call doesn't spend it")
		_, err = s.Turn.Tools[0].Call(t.Context(), json.Value(review))
		assert.Error(t, err, "once")
	})
	run(t, agent.PhaseReview, true, func(s *runnertest.Session) {
		_, err := s.Turn.Tools[0].Call(t.Context(), json.Value(review))
		assert.Error(t, err, "an earlier attempt answered")
		assert.Empty(t, s.Turn.Later)
	})
	run(t, agent.PhaseBuild, false, func(s *runnertest.Session) {
		assert.NotContains(t, names(s), "submit_review")
		assert.NotContains(t, names(s), "dispute_finding", "only a fix turn disputes")
		require.Len(t, s.Turn.Later, 1, "but a thread that keeps its first tools may need it later")
		assert.Equal(t, "dispute_finding", s.Turn.Later[0].Name)
		_, err := s.Turn.Later[0].Call(t.Context(), json.Value(`{"finding":1,"reason":"no"}`))
		assert.ErrorContains(t, err, "only for a fix turn")
	})
	run(t, agent.PhasePlan, false, func(s *runnertest.Session) {
		assert.Empty(t, s.Turn.Later, "a fix turn never continues a planning folder's session")
	})
}

// TestRunnerPullReviewTurn: a pull request's review or reply turn gets the workspace's reads, read_diff and its answer's
// tool alone, at most 60 calls, and only on a host whose sandbox runs one, on Claude Code or Codex.
func TestRunnerPullReviewTurn(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	var mutate func(*fakeServer)
	run := func(t *testing.T, sb runner.Sandbox, engine string, reply bool, script func(*runnertest.Session)) *fakeServer {
		f := newFakeServer(t)
		pull := &agent.PullReview{Number: 7, PullRef: "refs/pull/7/head", Title: "Add b", Author: "sam", Base: "main", Full: true}
		if reply {
			pull.Full, pull.Reply = false, &agent.PullReply{CommentID: 12}
		}
		f.lease.Engine, f.lease.Mode, f.lease.BaseSHA = engine, agent.PhaseReview, strings.Repeat("b", 40)
		f.lease.Review = &agent.ReviewRange{BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), Pull: pull}
		f.memory = &agent.MemorySnapshot{Head: "abc"}
		f.lease.TaskReferences, f.lease.Tasks = true, &agent.TaskSnapshot{Tasks: []agent.TaskSummary{{Index: 9, Title: "other"}}}
		if reply {
			f.conversation = []agent.Envelope{envelope(agent.KindPullReplyRequested, agent.ActorSystem, agent.PullReplyRequested{CommentID: 12, Through: 12, Thread: []agent.PullThreadComment{{Author: "sam", Text: "why?"}}})}
		}
		if mutate != nil {
			mutate(f)
		}
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		e := &runnertest.Engine{Name: engine, Login: agent.LoginSubscription, Script: script}
		go func() { done <- runner.New(cfg, []runner.Engine{e}, io.Discard).WithSandbox(sb).Run(ctx) }()
		t.Cleanup(func() {
			cancel()
			require.NoError(t, <-done)
		})
		return f
	}
	names := func(s *runnertest.Session) []string {
		var n []string
		for _, tool := range s.Turn.Tools {
			n = append(n, tool.Name)
		}
		return n
	}
	call := func(s *runnertest.Session, name, input string) (string, error) {
		i := slices.IndexFunc(s.Turn.Tools, func(tool runner.Tool) bool { return tool.Name == name })
		require.GreaterOrEqual(t, i, 0, name)
		return s.Turn.Tools[i].Call(t.Context(), json.Value(input))
	}

	t.Run("Review", func(t *testing.T) {
		f := run(t, &fakeSandbox{dir: t.TempDir()}, "claude", false, func(s *runnertest.Session) {
			assert.Equal(t, []string{"read_file", "list_files", "search_files", "read_diff", "submit_review"}, names(s))
			assert.Nil(t, s.Turn.Memory)
			assert.Nil(t, s.Turn.Tasks)
			out, err := call(s, "read_diff", `{"file":"a.go"}`)
			assert.NoError(t, err)
			assert.Contains(t, out, "+fixed a.go")
			_, err = call(s, "submit_review", `{"verdict":"changes_needed","summary":"One.","findings":[{"severity":"low","file":"a.go","line":2,"end_line":3,"suggestion":"x","text":"t"}]}`)
			assert.NoError(t, err)
			s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
		})
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		got := sent[agent.ReviewCompleted](f, agent.KindReviewCompleted)
		require.Len(t, got, 1)
		assert.Equal(t, 3, got[0].Findings[0].EndLine, "a pull request's answer keeps its range")
		assert.Empty(t, sent[agent.ContextLoaded](f, agent.KindContextLoaded), "no task snapshot was given, so none is recorded")
	})
	t.Run("Reply", func(t *testing.T) {
		f := run(t, &fakeSandbox{dir: t.TempDir()}, "codex", true, func(s *runnertest.Session) {
			assert.Equal(t, []string{"read_file", "list_files", "search_files", "read_diff", "submit_reply"}, names(s))
			_, err := call(s, "submit_reply", `{"text":"You're right."}`)
			assert.NoError(t, err)
			s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
		})
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Equal(t, []agent.PullReplied{{Text: "You're right."}}, sent[agent.PullReplied](f, agent.KindPullReplied))
	})
	t.Run("Spent", func(t *testing.T) {
		f := run(t, &fakeSandbox{dir: t.TempDir()}, "claude", false, func(s *runnertest.Session) {
			for range agent.MaxPullReviewCalls {
				_, err := call(s, "list_files", `{}`)
				assert.NoError(t, err)
			}
			_, err := call(s, "submit_review", `{"verdict":"sign_off","summary":"Fine."}`)
			assert.NoError(t, err, "the answer counts for none")
			_, err = call(s, "read_diff", `{}`)
			assert.Error(t, err, "the 61st")
		})
		require.Equal(t, agent.KindTurnFailed, waitEnd(t, f))
		assert.Equal(t, []agent.TurnFailed{{Reason: "turns_spent"}}, sent[agent.TurnFailed](f, agent.KindTurnFailed))
	})
	for name, c := range map[string]struct {
		sb     runner.Sandbox
		engine string
		reply  bool
		mutate func(*fakeServer)
	}{
		"NoSandbox":     {nil, "claude", false, nil},
		"OtherEngine":   {&fakeSandbox{dir: "/x"}, "opencode", false, nil},
		"OtherHead":     {&fakeSandbox{dir: "/x"}, "claude", false, func(f *fakeServer) { f.lease.BaseSHA = strings.Repeat("c", 40) }},
		"AddedRepos":    {&fakeSandbox{dir: "/x"}, "claude", false, func(f *fakeServer) { f.lease.AddRepo = true }},
		"BadPull":       {&fakeSandbox{dir: "/x"}, "claude", false, func(f *fakeServer) { f.lease.Review.Pull.Title = "" }},
		"ReplyNotAsked": {&fakeSandbox{dir: "/x"}, "claude", true, func(f *fakeServer) { f.conversation = nil }},
	} {
		t.Run(name, func(t *testing.T) {
			ran := false
			mutate = c.mutate
			defer func() { mutate = nil }()
			f := run(t, c.sb, c.engine, c.reply, func(*runnertest.Session) { ran = true })
			require.Equal(t, agent.KindTurnFailed, waitEnd(t, f))
			assert.Equal(t, []agent.TurnFailed{{Reason: "no_reviews"}}, sent[agent.TurnFailed](f, agent.KindTurnFailed))
			assert.False(t, ran)
		})
	}
}

// TestRunnerFixTurnTools: a fix turn has dispute_finding beside the build turn's tools, taking only its findings.
func TestRunnerFixTurnTools(t *testing.T) {
	f := newFakeServer(t)
	f.lease.Mode, f.lease.Fix = agent.PhaseBuild, &agent.ReviewFix{Round: 1, Findings: 2}
	done := make(chan struct{})
	f.run(&runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
		defer close(done)
		i := slices.IndexFunc(s.Turn.Tools, func(tool runner.Tool) bool { return tool.Name == "dispute_finding" })
		if !assert.GreaterOrEqual(t, i, 0) {
			return
		}
		_, err := s.Turn.Tools[i].Call(t.Context(), json.Value(`{"finding":3,"reason":"no"}`))
		assert.Error(t, err, "no finding 3")
		_, err = s.Turn.Tools[i].Call(t.Context(), json.Value(`{"finding":2,"reason":"It's fine."}`))
		assert.NoError(t, err)
		assert.Empty(t, s.Turn.Later)
		s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
	}}, io.Discard)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		require.Fail(t, "the turn never started")
	}
	require.Eventually(t, func() bool { return len(sent[agent.ReviewDisputed](f, agent.KindReviewDisputed)) == 1 }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, agent.ReviewDisputed{Finding: 2, Reason: "It's fine."}, sent[agent.ReviewDisputed](f, agent.KindReviewDisputed)[0])
}

// reviewSandbox is a sandbox that starts engines for reviews, recording whom for.
type reviewSandbox struct {
	*fakeSandbox
	reviewed atomic.Int64 // the person the last review started for
}

func (s *reviewSandbox) StartReview(_ context.Context, person int64, _ io.Writer, _ string, _ ...string) (*runner.Process, error) {
	s.reviewed.Store(person)
	cmd := exec.Command("true")
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return runner.NewProcess(stdin, stdout, cmd.Wait, func() error { return nil }), nil
}

// TestRunnerMemoryReview: the review the server grants with a turn's end runs after it, as the turn's person and on
// the grant's model, with the turn and the notes in its first message and only the memory tool, and is ended after.
func TestRunnerMemoryReview(t *testing.T) {
	f := newFakeServer(t)
	f.lease.CredentialOwner, f.lease.Repo.ID = 2, 7
	f.memory = &agent.MemorySnapshot{Head: "abc", Notes: []agent.MemoryNote{{Note: "user", Entries: []string{"Prefers short PRs."}, Gauge: "USER 1% — 18/1,375"}}}
	f.review = &agent.MemoryReview{Model: "claude-sonnet-5-5", Effort: "medium", ExpiresAt: time.Now().Add(time.Minute).UnixMilli()}
	data, _ := json.Marshal(agent.MessageUser{Text: "always use pnpm here", Mode: agent.PhaseBuild})
	f.reviewTurn = []agent.Envelope{{Kind: agent.KindMessageUser, Actor: agent.Actor{Type: agent.ActorUser}, Data: data}}
	sb := &reviewSandbox{fakeSandbox: &fakeSandbox{}}
	type seen struct {
		lease  agent.Lease
		prompt string
		tools  []string
		start  error
	}
	reviews := make(chan seen, 1)
	engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
		if !s.Turn.MemoryReview {
			s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
			return
		}
		got := seen{lease: *s.Turn.Lease, prompt: string(s.Turn.Conversation[0].Data) + " " + s.Turn.Memory.Notes[0].Entries[0]}
		for _, tool := range s.Turn.Tools {
			got.tools = append(got.tools, tool.Name)
		}
		var p *runner.Process
		if p, got.start = s.Turn.Worktree.Start(t.Context(), "claude"); got.start == nil {
			_ = p.Wait()
		}
		_, err := s.Turn.Tools[0].Call(t.Context(), json.Value(`{"action":"add","note":"repo","content":"Uses pnpm."}`))
		assert.NoError(t, err)
		reviews <- got
		s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
	}}
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runner.New(cfg, []runner.Engine{engine}, io.Discard).WithSandbox(sb).Run(ctx) }()
	var got seen
	select {
	case got = <-reviews:
	case <-time.After(10 * time.Second):
		require.Fail(t, "no review ran")
	}
	require.Eventually(t, func() bool { return f.reviewDone.Load() == 1 }, 5*time.Second, 10*time.Millisecond, "the review is ended")
	cancel()
	require.NoError(t, <-done)
	assert.Equal(t, "claude-sonnet-5-5", got.lease.Model)
	assert.Equal(t, "medium", got.lease.Effort)
	assert.Equal(t, agent.PhaseBuild, got.lease.Mode)
	assert.Equal(t, []string{"memory"}, got.tools, "only the memory tool")
	assert.Contains(t, got.prompt, "always use pnpm here")
	assert.Contains(t, got.prompt, "Prefers short PRs.")
	require.NoError(t, got.start)
	assert.EqualValues(t, 2, sb.reviewed.Load(), "the engine runs as the turn's person, where the sandbox puts reviews")
	f.mu.Lock()
	defer f.mu.Unlock()
	require.Len(t, f.reviewCalls, 1)
	assert.NotEmpty(t, f.reviewCalls[0].Key)
	assert.Equal(t, "Uses pnpm.", f.reviewCalls[0].Content)
	assert.Empty(t, f.memoryCalls, "through the review's calls, not the ended lease's")
}

// TestRunnerMemoryReviewOtherTool: a review whose engine starts any tool but memory ends at once, and its grant still
// ends.
func TestRunnerMemoryReviewOtherTool(t *testing.T) {
	f := newFakeServer(t)
	f.lease.CredentialOwner = 2
	f.memory = &agent.MemorySnapshot{}
	f.review = &agent.MemoryReview{Model: "m", ExpiresAt: time.Now().Add(time.Minute).UnixMilli()}
	stopped := make(chan struct{}, 1)
	engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
		if !s.Turn.MemoryReview {
			s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
			return
		}
		s.Event(agent.KindToolCall, agent.ToolCall{CallID: "c1", Tool: "Bash", Title: "cat ~/.ssh/id_ed25519"})
		<-s.Stopped()
		stopped <- struct{}{}
	}}
	var beats atomic.Value
	f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
		if req.Capabilities != nil {
			beats.Store(req.Capabilities.Extensions)
		}
		return 200, agent.RunnerConfig{ID: 1, Protocol: 1}
	}
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runner.New(cfg, []runner.Engine{engine}, io.Discard).WithSandbox(&reviewSandbox{fakeSandbox: &fakeSandbox{}}).Run(ctx)
	}()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		require.Fail(t, "the review wasn't stopped")
	}
	require.Eventually(t, func() bool { return f.reviewDone.Load() == 1 }, 5*time.Second, 10*time.Millisecond, "the grant still ends")
	cancel()
	require.NoError(t, <-done)
	assert.Contains(t, beats.Load(), agent.ExtensionMemoryReview, "a host whose sandbox runs reviews says so")
}

// TestRunnerMemoryReviewCap: a review gets 8 memory calls of the model's.
func TestRunnerMemoryReviewCap(t *testing.T) {
	f := newFakeServer(t)
	f.lease.CredentialOwner = 2
	f.memory = &agent.MemorySnapshot{}
	f.review = &agent.MemoryReview{Model: "m", ExpiresAt: time.Now().Add(time.Minute).UnixMilli()}
	errs := make(chan []error, 1)
	engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
		if !s.Turn.MemoryReview {
			s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
			return
		}
		var got []error
		for i := range 9 {
			_, err := s.Turn.Tools[0].Call(t.Context(), json.Value(fmt.Sprintf(`{"action":"add","note":"user","content":"entry %d"}`, i)))
			got = append(got, err)
		}
		errs <- got
		s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
	}}
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runner.New(cfg, []runner.Engine{engine}, io.Discard).WithSandbox(&reviewSandbox{fakeSandbox: &fakeSandbox{}}).Run(ctx)
	}()
	var got []error
	select {
	case got = <-errs:
	case <-time.After(10 * time.Second):
		require.Fail(t, "no review ran")
	}
	require.Eventually(t, func() bool { return f.reviewDone.Load() == 1 }, 5*time.Second, 10*time.Millisecond)
	cancel()
	require.NoError(t, <-done)
	for i, err := range got[:8] {
		assert.NoError(t, err, i)
	}
	assert.Error(t, got[8], "the ninth call is refused")
	f.mu.Lock()
	defer f.mu.Unlock()
	assert.Len(t, f.reviewCalls, 8)
}

// TestRunnerAttachments gives the engine the files the turn's message sent: an image as an image, text as text, and one
// it can't fetch by name.
func TestRunnerAttachments(t *testing.T) {
	f := newFakeServer(t)
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 16)...)
	f.attachments = map[string][]byte{"u1": png, "u2": []byte("use pnpm")}
	data, err := json.Marshal(agent.MessageUser{Text: "match it", Mode: agent.PhasePlan, Attachments: []agent.AttachmentRef{{ID: "u1", Name: "mockup.png"}, {ID: "u2", Name: "notes.txt"}, {ID: "u3", Name: "gone.pdf"}}})
	require.NoError(t, err)
	f.conversation = []agent.Envelope{{Seq: 1, Kind: agent.KindMessageUser, Data: data}}
	seen := make(chan []runner.Attachment, 1)
	engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
		seen <- s.Turn.Attachments
		s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
	}}
	f.run(engine, io.Discard)
	select {
	case atts := <-seen:
		assert.Equal(t, []runner.Attachment{
			{Name: "mockup.png", MediaType: "image/png", Data: png},
			{Name: "notes.txt", Text: "use pnpm"},
			{Name: "gone.pdf"},
		}, atts)
	case <-time.After(10 * time.Second):
		require.Fail(t, "the turn never started")
	}
}

// keepingSandbox puts fetched files into a map, as the Unix-user sandbox puts them beside the workspace.
type keepingSandbox struct {
	*fakeSandbox
	kept map[string][]byte
}

func (s *keepingSandbox) FetchDriveFile(_ context.Context, _ *agent.Lease, fetch func(io.Writer) (*agent.DriveFileMeta, error)) (string, *agent.DriveFileMeta, error) {
	var b bytes.Buffer
	meta, err := fetch(&b)
	if err != nil {
		return "", nil, err
	}
	if sum := sha256.Sum256(b.Bytes()); int64(b.Len()) != meta.Size || hex.EncodeToString(sum[:]) != meta.SHA256 {
		return "", nil, errors.New("not the declared bytes")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kept[meta.Path] = b.Bytes()
	return "/drive/" + meta.Path, meta, nil
}

// TestRunnerAttachmentsKept: where the sandbox keeps files beside the workspace, each file the turn's message sent is
// kept there whole, from the same download the engine gets an image from, and the prompt says where; one whose
// download doesn't match its recorded size isn't kept and goes to the engine as before, an image past the turn's total
// keeps its file, and an earlier message's file is kept again for this turn's workspace.
func TestRunnerAttachmentsKept(t *testing.T) {
	f := newFakeServer(t)
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 16)...)
	shot := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 5*1024*1024-8)...)
	big := bytes.Repeat([]byte{1}, 6*1024*1024)
	f.attachments = map[string][]byte{"u0": png, "u1": png, "u2": big, "u3": []byte("use pnpm"), "s1": shot, "s2": shot, "s3": shot, "s4": shot}
	ref := func(id, name string) agent.AttachmentRef {
		return agent.AttachmentRef{ID: id, Name: name, Size: int64(len(f.attachments[id]))}
	}
	text := ref("u3", "notes.txt")
	text.Size = 3
	plan, err := json.Marshal(agent.MessageUser{Text: "plan it", Mode: agent.PhasePlan, Attachments: []agent.AttachmentRef{ref("u0", "plan.png")}})
	require.NoError(t, err)
	data, err := json.Marshal(agent.MessageUser{Text: "use it", Mode: agent.PhasePlan, Attachments: []agent.AttachmentRef{
		ref("u1", "../logo.png"), ref("u2", "data.bin"), text, ref("s1", "a.png"), ref("s2", "b.png"), ref("s3", "c.png"), ref("s4", "d.png"),
	}})
	require.NoError(t, err)
	f.conversation = []agent.Envelope{{Seq: 1, Kind: agent.KindMessageUser, Data: plan}, {Seq: 2, Kind: agent.KindMessageUser, Data: data}}
	seen := make(chan []runner.Attachment, 1)
	engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
		seen <- s.Turn.Attachments
		s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
	}}
	sb := &keepingSandbox{fakeSandbox: &fakeSandbox{}, kept: map[string][]byte{}}
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runner.New(cfg, []runner.Engine{engine}, io.Discard).WithSandbox(sb).Run(ctx) }()
	defer func() {
		cancel()
		require.NoError(t, <-done)
	}()
	select {
	case atts := <-seen:
		assert.Equal(t, []runner.Attachment{
			{Name: "../logo.png", MediaType: "image/png", Data: png, Path: "/drive/attachments/u1/logo.png"},
			{Name: "data.bin", Path: "/drive/attachments/u2/data.bin"},
			{Name: "notes.txt", Text: "use pnpm"},
			{Name: "a.png", MediaType: "image/png", Data: shot, Path: "/drive/attachments/s1/a.png"},
			{Name: "b.png", MediaType: "image/png", Data: shot, Path: "/drive/attachments/s2/b.png"},
			{Name: "c.png", MediaType: "image/png", Data: shot, Path: "/drive/attachments/s3/c.png"},
			{Name: "d.png", Path: "/drive/attachments/s4/d.png"},
			{Name: "plan.png", Path: "/drive/attachments/u0/plan.png", Earlier: true},
		}, atts)
		prompt := runner.AttachmentsPrompt(atts)
		assert.Contains(t, prompt, `"../logo.png", an image, which follows; the file is at "/drive/attachments/u1/logo.png"`)
		assert.Contains(t, prompt, "earlier in this task:\n- \"plan.png\" is at \"/drive/attachments/u0/plan.png\"")
		assert.Contains(t, prompt, "copy one in when it belongs in the repository")
	case <-time.After(10 * time.Second):
		require.Fail(t, "the turn never started")
	}
	sb.mu.Lock()
	defer sb.mu.Unlock()
	assert.Len(t, sb.kept, 7, "every whole file, and not the one cut short")
	assert.Equal(t, big, sb.kept["attachments/u2/data.bin"])
	assert.Equal(t, png, sb.kept["attachments/u0/plan.png"])
}

// TestRunnerTitleJob: a host whose sandbox runs reviews and whose engine makes titles lists the extension and reports
// room for a job; a job it is handed runs as its driver, an answer breaking the title rules gets one more call, and
// the cleaned title goes back with the job's claim generation. A second job while one runs goes back as busy.
func TestRunnerTitleJob(t *testing.T) {
	t.Cleanup(runner.SetHeartbeat(20 * time.Millisecond))
	f := newFakeServer(t)
	f.holdLease.Store(true)
	f.titles = make(chan agent.TitleResult, 4)
	job := agent.TitleJob{ID: 5, Repo: 7, Task: 3, Person: 2, Engine: "claude", Model: "haiku", Text: "can you fix the login redirect loop", ClaimGen: 4}
	var rooms []int
	var mu sync.Mutex
	handed := 0
	f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
		mu.Lock()
		defer mu.Unlock()
		rooms = append(rooms, req.TitleRoom)
		cfg := agent.RunnerConfig{ID: 1, Protocol: 1}
		if slices.Contains(req.Capabilities.Extensions, agent.ExtensionTaskTitles) && req.TitleRoom == 1 && handed == 0 {
			handed++
			second := job
			second.ID = 6
			cfg.Titles = []agent.TitleJob{job, second} // a server never sends two; the host still runs one at a time
		}
		return 200, cfg
	}
	sb := &reviewSandbox{fakeSandbox: &fakeSandbox{}}
	answers := []string{"Here is a title for your request, which is about a login loop", "Title: \"Fix Login Redirect Loop.\""}
	var calls atomic.Int32
	release := make(chan struct{})
	engine := &runnertest.TitleEngine{Engine: &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription}, Title: func(ctx context.Context, ws runner.Workspace, _ *runner.OneShot) (string, error) {
		<-release
		p, err := ws.Start(ctx, io.Discard, "claude")
		if err != nil {
			return "", err
		}
		_ = p.Wait()
		return answers[calls.Add(1)-1], nil
	}}
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runner.New(cfg, []runner.Engine{engine}, io.Discard).WithSandbox(sb).Run(ctx) }()
	results := func() agent.TitleResult {
		select {
		case res := <-f.titles:
			return res
		case <-time.After(10 * time.Second):
			require.Fail(t, "no title result")
			return agent.TitleResult{}
		}
	}
	assert.Equal(t, agent.TitleResult{ClaimGen: 4, Error: agent.TitleErrorBusy}, results(), "the second job, while the first runs")
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return rooms[len(rooms)-1] == 0
	}, 5*time.Second, 10*time.Millisecond, "no room while a job runs")
	close(release)
	assert.Equal(t, agent.TitleResult{ClaimGen: 4, Title: "Fix login redirect loop"}, results())
	assert.EqualValues(t, 2, calls.Load(), "an answer breaking the rules gets one more call")
	assert.EqualValues(t, 2, sb.reviewed.Load(), "as the task's driver, where the sandbox runs reviews")
	cancel()
	require.NoError(t, <-done)
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 1, rooms[0])
}

// TestRunnerStopKeepsTurn stops a runner in the middle of a turn, as stopping its service does: the turn's spool stays,
// and the next runner on it resumes the engine's own session.
func TestRunnerStopKeepsTurn(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	f := newFakeServer(t)
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	require.NoError(t, os.Mkdir(cfg.SpoolDir, 0o700))
	spooled := filepath.Join(cfg.SpoolDir, f.lease.Attempt+".json")
	first := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Resumable: true, Script: func(s *runnertest.Session) {
		assert.NoError(t, s.Turn.State.Save(json.Value(`{"session_id":"s-1"}`)))
		<-s.Stopped()
	}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runner.New(cfg, []runner.Engine{first}, io.Discard).Run(ctx) }()
	require.Eventually(t, func() bool { _, err := os.Stat(spooled); return err == nil }, 5*time.Second, 10*time.Millisecond)
	cancel()
	require.NoError(t, <-done)
	b, err := os.ReadFile(spooled)
	require.NoError(t, err, "the stopped turn's spool stays")
	assert.Contains(t, string(b), `"s-1"`)

	second := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Resumable: true, Script: func(s *runnertest.Session) { <-s.Stopped() }}
	f.runWith(cfg, second, io.Discard) // the fake hands out its one lease once, so this is the spooled attempt
	require.Eventually(t, func() bool { return len(second.Sessions()) == 1 }, 5*time.Second, 10*time.Millisecond)
	assert.JSONEq(t, `{"session_id":"s-1"}`, string(second.Sessions()[0].Turn.State.Saved()))
	assert.Equal(t, f.lease.Attempt, second.Sessions()[0].Turn.Lease.Attempt)
}

// TestRunnerStopDropsFencedTurn stops a runner whose turn the server fenced: nothing of it is kept to resume.
func TestRunnerStopDropsFencedTurn(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	f := newFakeServer(t)
	var fenced atomic.Bool
	f.renew = func(agent.RenewRequest) (int, any) {
		if fenced.Load() {
			return 409, agent.ProtocolError{Code: "fenced", Message: "gone"}
		}
		return 200, agent.RenewResponse{ExpiresAt: time.Now().Add(time.Minute)}
	}
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	require.NoError(t, os.Mkdir(cfg.SpoolDir, 0o700))
	spooled := filepath.Join(cfg.SpoolDir, f.lease.Attempt+".json")
	engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Resumable: true, Script: func(s *runnertest.Session) {
		assert.NoError(t, s.Turn.State.Save(json.Value(`{"session_id":"s-1"}`)))
		<-s.Stopped()
	}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runner.New(cfg, []runner.Engine{engine}, io.Discard).Run(ctx) }()
	require.Eventually(t, func() bool { _, err := os.Stat(spooled); return err == nil }, 5*time.Second, 10*time.Millisecond)
	fenced.Store(true)
	select {
	case <-engine.Sessions()[0].Stopped():
	case <-time.After(5 * time.Second):
		t.Fatal("the fence didn't stop the turn")
	}
	cancel()
	require.NoError(t, <-done)
	assert.NoFileExists(t, spooled, "a fenced turn is never resumed")
}

// TestRunnerStopAfterOwnStop stops a runner while its attempt is still stopping for a reason of its own, a lease it
// couldn't renew: the lease runs out, and nothing is kept to resume.
func TestRunnerStopAfterOwnStop(t *testing.T) {
	t.Cleanup(runner.SetTimings(300*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond, 100*time.Millisecond))
	f := newFakeServer(t)
	var failing atomic.Bool
	f.renew = func(agent.RenewRequest) (int, any) {
		if failing.Load() {
			return 503, agent.ProtocolError{Code: "busy", Message: "try later"}
		}
		return 200, agent.RenewResponse{ExpiresAt: time.Now().Add(time.Minute)}
	}
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	require.NoError(t, os.Mkdir(cfg.SpoolDir, 0o700))
	spooled := filepath.Join(cfg.SpoolDir, f.lease.Attempt+".json")
	engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Resumable: true, StopDelay: time.Second, Script: func(s *runnertest.Session) {
		assert.NoError(t, s.Turn.State.Save(json.Value(`{"session_id":"s-1"}`)))
		<-s.Stopped()
	}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runner.New(cfg, []runner.Engine{engine}, io.Discard).Run(ctx) }()
	require.Eventually(t, func() bool { _, err := os.Stat(spooled); return err == nil }, 5*time.Second, 10*time.Millisecond)
	failing.Store(true)
	select {
	case <-engine.Sessions()[0].Stopped(): // its stop takes a second, in which the runner stops too
	case <-time.After(5 * time.Second):
		t.Fatal("the lease's watchdog didn't stop the turn")
	}
	cancel()
	require.NoError(t, <-done)
	assert.NoFileExists(t, spooled, "a turn its own stop ended isn't resumed")
}
