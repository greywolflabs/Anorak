// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testSaveToken = "anorak-save-token-1"
	bundleText    = "hello"
)

var (
	testSaveLimits = agent.SaveLimits{MaxSize: 1024, MaxObjectSize: 1024}
	bundleSum      = func() string { s := sha256.Sum256([]byte(bundleText)); return hex.EncodeToString(s[:]) }()
)

// fakeSaves is a sandbox's bound saves in memory, moving as the real steps move them.
type fakeSaves struct {
	Sandbox // the rest of a sandbox, which only the runner's own test reaches

	mu         sync.Mutex
	saves      []*BoundSave
	ready      map[string]bool  // DrainSave freezes these
	empty      map[string]bool  // ExportSave finds nothing in these
	exportErr  map[string]error // ExportSave fails with these
	bundle     func() io.Reader
	hold       chan struct{} // DrainSave waits for it, whatever its context says, when set
	binding    chan struct{} // BindSave closes it and then waits for bindHold, when set
	bindHold   chan struct{}
	bindAfter  bool          // and binds before it waits
	bindErr    error         // the next BindSave fails with it, after any wait
	listing    chan struct{} // Saves closes it and then waits for listHold, when set
	listHold   chan struct{}
	limits     []agent.SaveLimits
	steps      []string
	busy       map[string]bool
	overlap    bool // two steps of one save ran at once
	running    int
	most       int
	receipts   []agent.SaveReceipt // kept by SaveReceived
	unbound    []InventoryEntry    // a deleted repo's mirrors and quarantined folders whose removal is kept
	removed    []string            // what FinishRemoval removed, by removalKey
	removeErr  error               // FinishRemoval fails with it
	removeHold chan struct{}       // FinishRemoval waits for it, whatever its context says, when set
	inventory  []InventoryEntry    // what Inventory lists
	workspaces []agent.WorkspaceReport
	cleaned    []agent.WorkspaceRemoval // what Cleanup was given
	authorized []RemovalInstruction     // what AuthorizeRemoval was given
	bound      []SaveInstruction        // what BindSave was given
}

func newFakeSaves() *fakeSaves {
	return &fakeSaves{ready: map[string]bool{}, empty: map[string]bool{}, exportErr: map[string]error{}, busy: map[string]bool{}}
}

// add binds a save of a workspace at a phase, as a restart finds it.
func (f *fakeSaves) add(op string, kind agent.WorkspaceKind, task int64, phase agent.SavePhase, frozen, sent bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saves = append(f.saves, &BoundSave{
		InventoryEntry: InventoryEntry{WorkspaceReport: subject(kind, task), State: string(phase), Operation: op},
		Reason:         agent.SaveRemoved, Tasks: []int64{1}, TasksFrozen: frozen, TasksSent: sent,
	})
}

func subject(kind agent.WorkspaceKind, task int64) agent.WorkspaceReport {
	return agent.WorkspaceReport{Person: 2, OSUser: "anorak-tj", OSUID: 1002, Repo: 7, Kind: kind, Task: task, Gen: 1}
}

func (f *fakeSaves) enter(op, step string) func() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.steps = append(f.steps, step+" "+op)
	f.overlap = f.overlap || f.busy[op]
	f.busy[op] = true
	f.running++
	f.most = max(f.most, f.running)
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.busy, op)
		f.running--
	}
}

func (f *fakeSaves) findLocked(e InventoryEntry) *BoundSave {
	for _, s := range f.saves {
		if s.Operation == e.Operation && s.Gen == e.Gen {
			return s
		}
	}
	return nil
}

func (f *fakeSaves) save(op string) BoundSave {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.findLocked(InventoryEntry{Operation: op, WorkspaceReport: agent.WorkspaceReport{Gen: 1}})
	return *s
}

func (f *fakeSaves) stepsOf(op string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var steps []string
	for _, s := range f.steps {
		if step, sop, _ := strings.Cut(s, " "); sop == op {
			steps = append(steps, step)
		}
	}
	return steps
}

// Saves lists the saves, and then waits for listHold when it is set, so what it answers may be stale by then.
func (f *fakeSaves) Saves() ([]BoundSave, error) {
	f.mu.Lock()
	listing, hold := f.listing, f.listHold
	saves := make([]BoundSave, 0, len(f.saves))
	for _, s := range f.saves {
		c := *s
		c.Tasks = slices.Clone(s.Tasks)
		saves = append(saves, c)
	}
	f.mu.Unlock()
	if hold != nil {
		close(listing)
		<-hold
	}
	return saves, nil
}

func (f *fakeSaves) BindSave(ctx context.Context, inst SaveInstruction) error {
	f.mu.Lock()
	f.bound = append(f.bound, inst)
	binding, hold, after, fail := f.binding, f.bindHold, f.bindAfter, f.bindErr
	f.binding, f.bindHold, f.bindErr = nil, nil, nil // for this call only
	f.mu.Unlock()
	wait := func() {
		close(binding)
		<-hold
	}
	if hold != nil && !after {
		wait()
	}
	if fail != nil {
		return fail
	}
	if err := ctx.Err(); err != nil {
		return err // as the sandbox checks once it holds the folder's lock
	}
	f.mu.Lock()
	if f.findLocked(InventoryEntry{Operation: inst.Operation, WorkspaceReport: inst.Subject}) == nil {
		f.saves = append(f.saves, &BoundSave{
			InventoryEntry: InventoryEntry{WorkspaceReport: inst.Subject, State: string(agent.SavePhaseDraining), Operation: inst.Operation},
			Reason:         inst.Reason,
		})
	}
	f.mu.Unlock()
	if hold != nil && after {
		wait()
	}
	return nil
}

func (f *fakeSaves) DrainSave(_ context.Context, e InventoryEntry) (bool, error) {
	defer f.enter(e.Operation, "drain")()
	if f.hold != nil {
		<-f.hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.findLocked(e)
	if s == nil || s.State != string(agent.SavePhaseDraining) {
		return false, ErrSaveNotReady
	}
	if !f.ready[e.Operation] {
		return false, nil
	}
	s.Tasks, s.TasksFrozen = []int64{1}, true
	return true, nil
}

func (f *fakeSaves) SentTasks(ctx context.Context, e InventoryEntry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.findLocked(e).TasksSent = true
	return nil
}

func (f *fakeSaves) ExportSave(_ context.Context, e InventoryEntry, limits agent.SaveLimits) error {
	defer f.enter(e.Operation, "export")()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.limits = append(f.limits, limits)
	if err := f.exportErr[e.Operation]; err != nil {
		return err
	}
	s := f.findLocked(e)
	s.State = string(agent.SavePhaseArtifactReady)
	if f.empty[e.Operation] {
		s.State = string(agent.SavePhaseEmptyPending)
	}
	return nil
}

func (f *fakeSaves) OpenSave(_ context.Context, e InventoryEntry) (*SaveUpload, error) {
	defer f.enter(e.Operation, "open")()
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.findLocked(e)
	if s.State != string(agent.SavePhaseArtifactReady) {
		return nil, ErrSaveNotReady
	}
	var bundle io.Reader = strings.NewReader(bundleText)
	if f.bundle != nil {
		bundle = f.bundle()
	}
	return &SaveUpload{
		Manifest: &agent.SaveManifest{Version: agent.SaveManifestVersion, Kind: s.Kind, Tasks: s.Tasks},
		Size:     int64(len(bundleText)), Checksum: bundleSum, Bundle: io.NopCloser(bundle),
	}, nil
}

func (f *fakeSaves) SaveReceived(ctx context.Context, e InventoryEntry, receipt agent.SaveReceipt) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.findLocked(e)
	switch {
	case s.State == string(agent.SavePhaseArtifactReady) && !receipt.Empty:
		s.State = string(agent.SavePhaseReceiptDurable)
	case s.State == string(agent.SavePhaseEmptyPending) && receipt.Empty:
		s.State = string(agent.SavePhaseEmptyDurable)
	default:
		return ErrSaveNotReady
	}
	f.receipts = append(f.receipts, receipt)
	return nil
}

func (f *fakeSaves) AuthorizeRemoval(ctx context.Context, inst RemovalInstruction) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.authorized = append(f.authorized, inst)
	if s := f.findLocked(inst.Subject); s != nil {
		s.Removing = true
		return nil
	}
	if inst.Reason != agent.RemovalRepoDeleted {
		return ErrSaveNotReady
	}
	e := inst.Subject
	e.State = "removing"
	f.unbound = append(f.unbound, e)
	return nil
}

func (f *fakeSaves) Removals() ([]InventoryEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var entries []InventoryEntry
	for _, s := range f.saves {
		if s.Removing {
			e := s.InventoryEntry
			e.State = "removing"
			entries = append(entries, e)
		}
	}
	return append(entries, f.unbound...), nil
}

func (f *fakeSaves) FinishRemoval(ctx context.Context, e InventoryEntry) error {
	key := removalKey(e)
	defer f.enter(key, "remove")()
	if f.removeHold != nil {
		<-f.removeHold
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.removeErr != nil {
		return f.removeErr
	}
	f.saves = slices.DeleteFunc(f.saves, func(s *BoundSave) bool { return s.Operation != "" && s.Operation == e.Operation })
	f.unbound = slices.DeleteFunc(f.unbound, func(u InventoryEntry) bool { return removalKey(u) == key })
	f.removed = append(f.removed, key)
	return nil
}

func (f *fakeSaves) removedKeys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.removed)
}

func (f *fakeSaves) BlockSave(ctx context.Context, e InventoryEntry, code agent.BlockerCode, detail string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.findLocked(e).Blocker = &agent.Blocker{Code: code, Detail: detail}
	return nil
}

// saveServer answers the save endpoints, successfully unless answer says otherwise, and records each call.
type saveServer struct {
	srv    *httptest.Server
	mu     sync.Mutex
	calls  []string
	answer func(step, op string) (int, any) // a status of 0 answers successfully
	hang   chan struct{}                    // an upload waits for its request to end, and closes it, when set
}

func newSaveServer(t *testing.T) *saveServer {
	s := &saveServer{}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *saveServer) serve(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, agent.RunnerAPIPrefix+"/saves/")
	op, step, _ := strings.Cut(rest, "/")
	if step == "" {
		step = "upload"
	}
	var body string
	if step == "upload" {
		if mr, err := r.MultipartReader(); err == nil {
			for p, err := mr.NextPart(); err == nil; p, err = mr.NextPart() {
				b, _ := io.ReadAll(io.LimitReader(p, 4096))
				body += p.FormName() + "=" + string(b) + " "
			}
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 4096)) // to its end, so the server sees the client hang up
	} else {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
		body = string(b)
	}
	s.mu.Lock()
	s.calls = append(s.calls, strings.TrimSpace(step+" "+op+" "+r.Header.Get(agent.SaveTokenHeader)+" "+body))
	answer, hang := s.answer, s.hang
	s.mu.Unlock()
	if step == "upload" && hang != nil {
		close(hang)
		<-r.Context().Done()
		return
	}
	reply := func(status int, v any) {
		w.WriteHeader(status)
		switch v := v.(type) {
		case nil:
		case string:
			_, _ = io.WriteString(w, v)
		default:
			_ = json.NewEncoder(w).Encode(v)
		}
	}
	if answer != nil {
		if status, v := answer(step, op); status != 0 {
			reply(status, v)
			return
		}
	}
	switch step {
	case "tasks":
		reply(http.StatusNoContent, nil)
	case "empty":
		reply(http.StatusOK, agent.SaveReceipt{Operation: op, Empty: true})
	default:
		reply(http.StatusOK, agent.SaveReceipt{Operation: op, SavedID: 9, Checksum: r.Header.Get(agent.SaveChecksumHeader)})
	}
}

func (s *saveServer) callsOf(step string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var calls []string
	for _, c := range s.calls {
		if strings.HasPrefix(c, step+" ") {
			calls = append(calls, c)
		}
	}
	return calls
}

// shortSaveTimings lets a save that changed nothing, or failed, wait an hour, which only a poke or the test cuts.
func shortSaveTimings(t *testing.T) {
	retry, low, high := saveRetryEvery, saveBackoffFirst, saveBackoffLast
	saveRetryEvery, saveBackoffFirst, saveBackoffLast = time.Hour, time.Hour, time.Hour
	t.Cleanup(func() { saveRetryEvery, saveBackoffFirst, saveBackoffLast = retry, low, high })
}

// testCoordinator is a coordinator whose gate a protocol 3 heartbeat opened, without its loop: a test scans by hand.
func testCoordinator(t *testing.T, sb *fakeSaves, srv *saveServer, log io.Writer) *saveCoordinator {
	shortSaveTimings(t)
	redact := newRedactor()
	c := newSaveCoordinator(sb, NewClient(srv.srv.URL, "uuid", "token"), redact, slog.New(slog.NewTextHandler(&logWriter{r: redact, out: log}, nil)))
	c.root, c.stopRoot = context.WithCancel(t.Context())
	t.Cleanup(c.stopRoot)
	c.heartbeatDone(c.beginHeartbeat(), 3)
	return c
}

// step scans once and waits for the steps the scan started.
func (c *saveCoordinator) step() {
	c.scan()
	c.wg.Wait()
}

// completed answers the receipt a save's record keeps, once it does.
func (f *fakeSaves) completed(op string) (agent.SaveReceipt, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.receipts {
		if r.Operation == op {
			return r, true
		}
	}
	return agent.SaveReceipt{}, false
}

func instruction(op string, kind agent.WorkspaceKind, task int64) SaveInstruction {
	return SaveInstruction{Subject: subject(kind, task), Reason: agent.SaveRemoved, Operation: op}
}

// TestSaveCoordinatorCycle saves a workspace's bundle and resolves another's as empty, each a step at a time once
// its folder is drained, with the save's token and the server's limits; a save waits for the token and the limits a
// restart forgot, and then sends exactly what the record holds again.
func TestSaveCoordinatorCycle(t *testing.T) {
	sb, srv := newFakeSaves(), newSaveServer(t)
	c := testCoordinator(t, sb, srv, io.Discard)
	require.NoError(t, c.instruct(t.Context(), instruction("op-b", agent.WorkspaceBuild, 1), testSaveToken, testSaveLimits))
	require.NoError(t, c.instruct(t.Context(), instruction("op-e", agent.WorkspacePlan, 2), "anorak-save-token-2", testSaveLimits))
	sb.empty["op-e"] = true

	c.step()
	c.step()
	assert.Equal(t, []string{"drain"}, sb.stepsOf("op-b"), "a folder that still runs something waits, without taking a slot")
	sb.ready["op-b"], sb.ready["op-e"] = true, true
	c.poke()
	for range 5 {
		c.step()
	}
	assert.Equal(t, []string{"drain", "drain", "export", "open"}, sb.stepsOf("op-b"))
	assert.Equal(t, []string{"drain", "drain", "export"}, sb.stepsOf("op-e"))
	assert.Equal(t, []agent.SaveLimits{testSaveLimits, testSaveLimits}, sb.limits)
	assert.ElementsMatch(t, []string{"tasks op-b " + testSaveToken + ` {"tasks":[1]}`, `tasks op-e anorak-save-token-2 {"tasks":[1]}`}, srv.callsOf("tasks"))
	assert.Equal(t, []string{"upload op-b " + testSaveToken + ` manifest={"version":1,"kind":"build","refs":null,"tasks":[1]} bundle=hello`}, srv.callsOf("upload"))
	assert.Equal(t, []string{"empty op-e anorak-save-token-2"}, srv.callsOf("empty"))
	receipt, ok := sb.completed("op-b")
	require.True(t, ok)
	assert.Equal(t, agent.SaveReceipt{Operation: "op-b", SavedID: 9, Checksum: bundleSum}, receipt)
	receipt, ok = sb.completed("op-e")
	require.True(t, ok)
	assert.Equal(t, agent.SaveReceipt{Operation: "op-e", Empty: true}, receipt)
	c.step()
	assert.Len(t, srv.callsOf("upload"), 1, "a confirmed save isn't sent again")

	restarted := newFakeSaves()
	restarted.add("op-b", agent.WorkspaceBuild, 1, agent.SavePhaseArtifactReady, true, true)
	restarted.add("op-x", agent.WorkspaceBuild, 3, agent.SavePhaseDraining, true, true)
	again := testCoordinator(t, restarted, srv, io.Discard)
	again.step()
	assert.Len(t, srv.callsOf("upload"), 1, "no token yet")
	assert.Empty(t, restarted.stepsOf("op-x"), "no limits yet")
	require.NoError(t, again.instruct(t.Context(), instruction("op-b", agent.WorkspaceBuild, 1), "anorak-save-token-3", testSaveLimits))
	again.step()
	assert.Equal(t, []string{"export"}, restarted.stepsOf("op-x"))
	calls := srv.callsOf("upload")
	require.Len(t, calls, 2)
	assert.Contains(t, calls[1], "upload op-b anorak-save-token-3 ", "the same bundle, with the new token")
	receipt, _ = restarted.completed("op-b")
	assert.Equal(t, agent.SaveReceipt{Operation: "op-b", SavedID: 9, Checksum: bundleSum}, receipt)
}

// TestSaveCoordinatorAnswers follows each answer of the server to an upload: a failure it may outgrow is tried again
// after a backoff, a refusal for good waits for the host's admin, a refused token for the next, a cancelled save for
// a new instruction, and a refusal of the host itself for a heartbeat begun after it.
func TestSaveCoordinatorAnswers(t *testing.T) {
	type outcome struct {
		blocker   agent.BlockerCode
		detail    string
		backoff   bool
		noToken   bool
		cancelled bool
		paused    bool
	}
	refuse := func(status int, code, message string) func(string, string) (int, any) {
		return func(step, _ string) (int, any) {
			if step != "upload" {
				return 0, nil
			}
			if code == "" {
				return status, message
			}
			return status, agent.ProtocolError{Code: code, Message: message + " " + testSaveToken}
		}
	}
	for name, tc := range map[string]struct {
		answer func(string, string) (int, any)
		bundle func() io.Reader
		empty  bool // the save is to be resolved empty, not uploaded
		want   outcome
	}{
		"bundle receipt": {empty: true, answer: func(_, op string) (int, any) {
			return http.StatusOK, agent.SaveReceipt{Operation: op, SavedID: 9, Checksum: bundleSum}
		}, want: outcome{backoff: true}},
		"busy":         {answer: refuse(http.StatusServiceUnavailable, "busy", "later"), want: outcome{backoff: true}},
		"server error": {answer: refuse(http.StatusInternalServerError, "", "oops"), want: outcome{backoff: true}},
		"rate limited": {answer: refuse(http.StatusTooManyRequests, "", "slow down"), want: outcome{backoff: true}},
		"login page":   {answer: refuse(http.StatusOK, "", "<html>sign in</html>"), want: outcome{backoff: true}},
		"other receipt": {answer: func(string, string) (int, any) {
			return http.StatusOK, agent.SaveReceipt{Operation: "op-z", SavedID: 9, Checksum: bundleSum}
		}, want: outcome{backoff: true}},
		"wrong checksum": {answer: func(_, op string) (int, any) {
			return http.StatusOK, agent.SaveReceipt{Operation: op, SavedID: 9, Checksum: "ab"}
		}, want: outcome{backoff: true}},
		"oversized":      {answer: refuse(http.StatusRequestEntityTooLarge, "oversized", "too big"), want: outcome{blocker: agent.BlockerOversized, detail: "oversized: too big "}},
		"conflict":       {answer: refuse(http.StatusConflict, "save_conflict", "another bundle"), want: outcome{blocker: agent.BlockerUploadFailed, detail: "save_conflict: another bundle "}},
		"invalid":        {answer: refuse(http.StatusUnprocessableEntity, "invalid", "bad manifest"), want: outcome{blocker: agent.BlockerUploadFailed, detail: "invalid: bad manifest "}},
		"no such save":   {answer: refuse(http.StatusNotFound, "not_found", "no such save"), want: outcome{blocker: agent.BlockerUploadFailed, detail: "not_found: no such save "}},
		"other conflict": {answer: refuse(http.StatusConflict, "stale", "x"), want: outcome{backoff: true}},
		"token refused":  {answer: refuse(http.StatusForbidden, "invalid_token", "expired"), want: outcome{noToken: true}},
		"other refusal":  {answer: refuse(http.StatusForbidden, "forbidden", "no"), want: outcome{noToken: true}},
		"cancelled":      {answer: refuse(http.StatusGone, "cancelled", "repo deleted"), want: outcome{cancelled: true, noToken: true}},
		"unknown host":   {answer: refuse(http.StatusUnauthorized, "unauthorized", "who"), want: outcome{paused: true}},
		"retired host":   {answer: refuse(http.StatusForbidden, "retired", "retired"), want: outcome{paused: true}},
		"agents off":     {answer: refuse(http.StatusNotFound, "", "404 page not found"), want: outcome{paused: true}},
		"bundle changed": {bundle: func() io.Reader { return io.MultiReader(strings.NewReader("he"), failingReader{ErrArtifactChanged}) }, want: outcome{blocker: agent.BlockerArtifactMissing, detail: "the published bundle changed while it was uploaded"}},
	} {
		t.Run(name, func(t *testing.T) {
			sb, srv := newFakeSaves(), newSaveServer(t)
			phase, step := agent.SavePhaseArtifactReady, "upload"
			if tc.empty {
				phase, step = agent.SavePhaseEmptyPending, "empty"
			}
			sb.add("op-1", agent.WorkspaceBuild, 1, phase, true, true)
			sb.bundle = tc.bundle
			srv.answer = tc.answer
			var log bytes.Buffer
			c := testCoordinator(t, sb, srv, &log)
			require.NoError(t, c.instruct(t.Context(), instruction("op-1", agent.WorkspaceBuild, 1), testSaveToken, testSaveLimits))
			beat := c.beginHeartbeat() // begun before the refusal
			c.step()
			c.step()

			c.mu.Lock()
			got := outcome{backoff: c.backoff["op-1"].until.After(time.Now().Add(30 * time.Minute)), noToken: c.tokens["op-1"] == "", cancelled: c.cancelled["op-1"], paused: c.paused}
			c.mu.Unlock()
			if b := sb.save("op-1").Blocker; b != nil {
				got.blocker, got.detail = b.Code, b.Detail
				if strings.HasPrefix(b.Detail, tc.want.detail) {
					got.detail = tc.want.detail // then the server's message, its secrets redacted
				}
				assert.NotContains(t, b.Detail, testSaveToken)
			}
			assert.Equal(t, tc.want, got)
			assert.LessOrEqual(t, len(srv.callsOf(step)), 1, "nothing is tried again at once")
			_, done := sb.completed("op-1")
			assert.False(t, done)
			assert.NotContains(t, log.String(), testSaveToken)

			// what lets it go on
			srv.answer, sb.bundle = nil, nil
			switch {
			case tc.want.paused:
				c.heartbeatDone(beat, 3)
				c.step()
				assert.Len(t, srv.callsOf(step), 1, "a heartbeat begun before the refusal doesn't lift it")
				c.heartbeatDone(c.beginHeartbeat(), 3)
			case tc.want.cancelled, tc.want.noToken:
				c.step()
				assert.Len(t, srv.callsOf(step), 1, "waits for a new instruction")
				require.NoError(t, c.instruct(t.Context(), instruction("op-1", agent.WorkspaceBuild, 1), "anorak-save-token-2", testSaveLimits))
			case tc.want.backoff:
				c.step()
				assert.Len(t, srv.callsOf(step), 1, "backs off")
				c.mu.Lock()
				c.backoff["op-1"] = backoff{delay: c.backoff["op-1"].delay}
				c.mu.Unlock()
				c.poke()
			default:
				c.poke()
				c.step()
				_, done = sb.completed("op-1")
				assert.False(t, done, "waits for the host's admin")
				return
			}
			c.step()
			_, done = sb.completed("op-1")
			assert.True(t, done)
			c.mu.Lock()
			assert.NotContains(t, c.backoff, "op-1", "progress ends the backoff")
			c.mu.Unlock()
		})
	}
}

type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

// TestSaveCoordinatorWaits starts no step for a save that waits for the host's admin, tries again one whose blocker
// it may outgrow and an export another export held up only after a while or a poke, and gives the server's refusal
// of a task list its own answer.
func TestSaveCoordinatorWaits(t *testing.T) {
	sb, srv := newFakeSaves(), newSaveServer(t)
	sb.add("op-full", agent.WorkspaceBuild, 1, agent.SavePhaseDraining, true, true)
	sb.add("op-busy", agent.WorkspaceBuild, 2, agent.SavePhaseDraining, true, true)
	sb.add("op-many", agent.WorkspaceBuild, 3, agent.SavePhaseDraining, false, false)
	sb.add("op-held", agent.WorkspaceBuild, 4, agent.SavePhaseDraining, false, false)
	sb.add("op-tasks", agent.WorkspaceBuild, 5, agent.SavePhaseDraining, true, false)
	sb.mu.Lock()
	sb.saves[0].Blocker = &agent.Blocker{Code: agent.BlockerSpoolFull}
	sb.saves[2].Blocker = &agent.Blocker{Code: agent.BlockerTooMany}
	sb.saves[3].Blocked = true
	sb.mu.Unlock()
	sb.exportErr["op-full"], sb.exportErr["op-busy"] = nil, ErrExportBusy
	srv.answer = func(step, _ string) (int, any) {
		if step == "tasks" {
			return http.StatusConflict, agent.ProtocolError{Code: "save_conflict", Message: "another list"}
		}
		return 0, nil
	}
	c := testCoordinator(t, sb, srv, io.Discard)
	c.limits = &testSaveLimits
	c.tokens["op-tasks"] = testSaveToken

	c.step()
	c.step()
	assert.Equal(t, []string{"export"}, sb.stepsOf("op-full"))
	assert.Equal(t, []string{"export"}, sb.stepsOf("op-busy"), "held up, tried again only later")
	assert.Empty(t, sb.stepsOf("op-many"), "too many tasks wait for the admin")
	assert.Empty(t, sb.stepsOf("op-held"), "so does a folder the host couldn't recover")
	b := sb.save("op-tasks").Blocker
	require.NotNil(t, b)
	assert.Equal(t, agent.BlockerUploadFailed, b.Code)
	assert.False(t, sb.save("op-tasks").TasksSent)

	c.poke()
	c.step()
	assert.Equal(t, []string{"export", "export"}, sb.stepsOf("op-busy"))
	assert.Len(t, srv.callsOf("tasks"), 1)
}

// TestSaveCoordinatorGate runs no step, a local one neither, until a heartbeat confirms protocol 3, and ends the
// running ones when one says less: an upload cut short leaves no trace and runs again once the gate reopens and the
// steps begun before have ended.
func TestSaveCoordinatorGate(t *testing.T) {
	sb, srv := newFakeSaves(), newSaveServer(t)
	sb.add("op-u", agent.WorkspaceBuild, 1, agent.SavePhaseArtifactReady, true, true)
	sb.add("op-d", agent.WorkspaceBuild, 2, agent.SavePhaseDraining, false, false)
	c := testCoordinator(t, sb, srv, io.Discard)
	c.heartbeatDone(c.beginHeartbeat(), 2)
	require.Error(t, c.instruct(t.Context(), instruction("op-u", agent.WorkspaceBuild, 1), testSaveToken, testSaveLimits), "instructions wait too")
	c.step()
	assert.Empty(t, sb.stepsOf("op-d"))

	c.heartbeatDone(c.beginHeartbeat(), 3)
	require.NoError(t, c.instruct(t.Context(), instruction("op-u", agent.WorkspaceBuild, 1), testSaveToken, testSaveLimits))
	hang, hold := make(chan struct{}), make(chan struct{})
	srv.hang, sb.hold = hang, hold
	c.scan()
	<-hang
	c.heartbeatDone(c.beginHeartbeat(), 2)
	srv.mu.Lock()
	srv.hang = nil
	srv.mu.Unlock()
	require.Eventually(t, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return !c.inFlight["op-u"]
	}, 10*time.Second, time.Millisecond, "the upload ends with the gate")
	c.mu.Lock()
	assert.Empty(t, c.tokens, "a downgrade forgets the tokens")
	assert.Nil(t, c.limits, "and the limits")
	c.mu.Unlock()
	assert.Equal(t, testSaveToken, c.redact.string(testSaveToken))

	c.heartbeatDone(c.beginHeartbeat(), 3)
	c.scan()
	c.mu.Lock()
	assert.False(t, c.inFlight["op-u"], "nothing starts while a step begun before the downgrade runs")
	c.mu.Unlock()
	close(hold)
	c.wg.Wait()
	c.mu.Lock()
	assert.Empty(t, c.backoff, "a step the gate ended is no failure")
	c.mu.Unlock()
	assert.Nil(t, sb.save("op-u").Blocker)
	c.step()
	_, done := sb.completed("op-u")
	assert.False(t, done, "without a token until a new instruction")
	require.NoError(t, c.instruct(t.Context(), instruction("op-u", agent.WorkspaceBuild, 1), testSaveToken, testSaveLimits))
	c.step()
	_, done = sb.completed("op-u")
	assert.True(t, done)

	ended, end := context.WithCancel(t.Context())
	end()
	sb.add("op-p", agent.WorkspaceBuild, 4, agent.SavePhaseArtifactReady, true, true)
	require.ErrorIs(t, c.complete(ended, sb.save("op-p").InventoryEntry, agent.SaveReceipt{Operation: "op-p", SavedID: 9, Checksum: bundleSum}), context.Canceled)
	_, done = sb.completed("op-p")
	assert.False(t, done, "a receipt is kept only while its step's gate is open")
	sb.add("op-b", agent.WorkspaceBuild, 3, agent.SavePhaseArtifactReady, true, true)
	c.block(ended, c.log, sb.save("op-b"), agent.BlockerUploadFailed, "refused")
	assert.Nil(t, sb.save("op-b").Blocker, "nor a blocker")
	c.mu.Lock()
	assert.NotContains(t, c.backoff, "op-b", "and that is no failure")
	c.mu.Unlock()
}

func (f *fakeSaves) holdBinding(after bool) (entered, release chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.binding, f.bindHold, f.bindAfter = make(chan struct{}), make(chan struct{}), after
	return f.binding, f.bindHold
}

func (f *fakeSaves) has(op string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.saves, func(s *BoundSave) bool { return s.Operation == op })
}

// TestSaveCoordinatorIntake binds nothing and keeps no token for an instruction the gate closed on while it waited
// for the folder's lock, keeps no token either for one it closed on just after binding, and stops only once such an
// instruction is over.
func TestSaveCoordinatorIntake(t *testing.T) {
	sb, srv := newFakeSaves(), newSaveServer(t)
	c := testCoordinator(t, sb, srv, io.Discard)
	entered, release := sb.holdBinding(false)
	result := make(chan error, 1)
	go func() {
		result <- c.instruct(t.Context(), instruction("op-n", agent.WorkspaceBuild, 1), testSaveToken, testSaveLimits)
	}()
	<-entered
	c.pause()
	close(release)
	require.Error(t, <-result)
	assert.False(t, sb.has("op-n"), "nothing bound once the gate closed")
	c.mu.Lock()
	assert.Empty(t, c.tokens)
	assert.Empty(t, c.subjects, "and the operation is free again")
	c.mu.Unlock()

	c.heartbeatDone(c.beginHeartbeat(), 3)
	entered, release = sb.holdBinding(true)
	go func() {
		result <- c.instruct(t.Context(), instruction("op-m", agent.WorkspaceBuild, 2), testSaveToken, testSaveLimits)
	}()
	<-entered
	c.pause()
	close(release)
	require.Error(t, <-result)
	assert.True(t, sb.has("op-m"), "bound before the gate closed")
	c.mu.Lock()
	assert.Empty(t, c.tokens, "its token comes with the next instruction")
	assert.Contains(t, c.subjects, "op-m", "and the operation stays its subject's")
	c.mu.Unlock()

	c.heartbeatDone(c.beginHeartbeat(), 3)
	entered, release = sb.holdBinding(false)
	sb.mu.Lock()
	sb.bindErr = errors.New("refused")
	sb.mu.Unlock()
	go func() {
		result <- c.instruct(t.Context(), instruction("op-r", agent.WorkspaceBuild, 3), "anorak-save-token-a", testSaveLimits)
	}()
	<-entered
	require.NoError(t, c.instruct(t.Context(), instruction("op-r", agent.WorkspaceBuild, 3), "anorak-save-token-b", testSaveLimits))
	close(release)
	require.Error(t, <-result)
	c.mu.Lock()
	assert.Equal(t, "anorak-save-token-b", c.tokens["op-r"], "one instruction failing beside another that bound")
	c.mu.Unlock()
	require.Error(t, c.instruct(t.Context(), instruction("op-r", agent.WorkspaceBuild, 4), testSaveToken, testSaveLimits), "leaves the operation its workspace's")

	c.wg.Go(func() { <-c.root.Done() }) // as the loop start does
	entered, release = sb.holdBinding(false)
	go func() {
		result <- c.instruct(t.Context(), instruction("op-n", agent.WorkspaceBuild, 1), testSaveToken, testSaveLimits)
	}()
	<-entered
	stopped := make(chan struct{})
	go func() {
		c.stop()
		close(stopped)
	}()
	require.Never(t, func() bool {
		select {
		case <-stopped:
			return true
		default:
			return false
		}
	}, 50*time.Millisecond, 5*time.Millisecond, "stop waits for the instruction")
	close(release)
	require.Error(t, <-result)
	<-stopped
	assert.Equal(t, testSaveToken, c.redact.string(testSaveToken), "no token kept past stop")
}

func (f *fakeSaves) holdListing() (entered, release chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listing, f.listHold = make(chan struct{}), make(chan struct{})
	return f.listing, f.listHold
}

// TestSaveCoordinatorReopenDuringScan starts nothing from a scan the gate closed and reopened on while it listed the
// saves, as long as a step begun before still runs.
func TestSaveCoordinatorReopenDuringScan(t *testing.T) {
	sb, srv := newFakeSaves(), newSaveServer(t)
	sb.add("op-d", agent.WorkspaceBuild, 2, agent.SavePhaseDraining, false, false)
	sb.add("op-u", agent.WorkspaceBuild, 1, agent.SavePhaseArtifactReady, true, true)
	c := testCoordinator(t, sb, srv, io.Discard)
	hold := make(chan struct{})
	sb.hold = hold
	c.scan()
	require.Eventually(t, func() bool { return sb.runningNow() == 1 }, 10*time.Second, time.Millisecond)

	entered, release := sb.holdListing()
	scanned := make(chan struct{})
	go func() {
		c.scan()
		close(scanned)
	}()
	<-entered
	c.pause()
	c.heartbeatDone(c.beginHeartbeat(), 3)
	require.NoError(t, c.instruct(t.Context(), instruction("op-u", agent.WorkspaceBuild, 1), testSaveToken, testSaveLimits))
	close(release)
	<-scanned
	c.mu.Lock()
	assert.False(t, c.inFlight["op-u"], "nothing starts beside the step begun before")
	c.mu.Unlock()
	close(hold)
	c.wg.Wait()
	sb.mu.Lock()
	sb.listing, sb.listHold = nil, nil
	sb.mu.Unlock()
	c.step()
	_, done := sb.completed("op-u")
	assert.True(t, done)
}

func (f *fakeSaves) runningNow() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.running
}

// TestSaveCoordinatorSlots runs at most two steps at once and one per save, also while steps run through further
// scans, and lets the saves of workspaces go on while the saves of mirrors wait for them.
func TestSaveCoordinatorSlots(t *testing.T) {
	sb, srv := newFakeSaves(), newSaveServer(t)
	c := testCoordinator(t, sb, srv, io.Discard)
	require.NoError(t, c.instruct(t.Context(), instruction("ws-0", agent.WorkspaceBuild, 9), testSaveToken, testSaveLimits))
	hold := make(chan struct{})
	sb.hold = hold
	c.scan()
	require.Eventually(t, func() bool { return sb.runningNow() == 1 }, 10*time.Second, time.Millisecond)
	c.scan()
	close(hold)
	c.wg.Wait()
	assert.Equal(t, []string{"drain"}, sb.stepsOf("ws-0"), "one step of a save at a time")
	sb.hold = nil
	for i, op := range []string{"mirror-1", "mirror-2"} {
		require.NoError(t, c.instruct(t.Context(), SaveInstruction{Subject: agent.WorkspaceReport{Person: 2, OSUser: "anorak-tj", OSUID: 1002, Repo: int64(7 + i), Kind: agent.WorkspaceMirror, Gen: 1}, Reason: agent.SaveRemoved, Operation: op}, testSaveToken, testSaveLimits))
	}
	for i, op := range []string{"ws-1", "ws-2", "ws-3"} {
		require.NoError(t, c.instruct(t.Context(), instruction(op, agent.WorkspaceBuild, int64(i+1)), testSaveToken, testSaveLimits))
		sb.ready[op] = true
	}
	hold = make(chan struct{})
	sb.hold = hold
	c.scan()
	c.scan()
	require.Eventually(t, func() bool { return sb.runningNow() == saveSlots }, 10*time.Second, time.Millisecond)
	c.scan()
	close(hold)
	c.wg.Wait()
	sb.hold = nil
	for range 12 {
		c.step()
	}
	for _, op := range []string{"ws-1", "ws-2", "ws-3"} {
		_, done := sb.completed(op)
		assert.True(t, done, op)
	}
	_, done := sb.completed("mirror-1")
	assert.False(t, done, "waits for its workspaces")
	sb.ready["mirror-1"], sb.ready["mirror-2"] = true, true
	c.poke()
	for range 6 {
		c.step()
	}
	for _, op := range []string{"mirror-1", "mirror-2"} {
		_, done := sb.completed(op)
		assert.True(t, done, op)
	}
	assert.LessOrEqual(t, sb.most, saveSlots)
	assert.False(t, sb.overlap)
}

// Cleanup keeps a deleted repo's word on a bound save's record, as the sandbox does.
func (f *fakeSaves) Cleanup(_ context.Context, rm agent.WorkspaceRemoval) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleaned = append(f.cleaned, rm)
	for _, s := range f.saves {
		if s.WorkspaceReport == rm.WorkspaceReport && rm.Reason == agent.RemovalRepoDeleted {
			s.Removing = true
		}
	}
	return "", nil
}

func (f *fakeSaves) Reconcile(context.Context) ([]SavedWork, error) { return nil, nil }
func (f *fakeSaves) People() ([]agent.HostUser, error)              { return nil, nil }
func (f *fakeSaves) Workspaces() ([]agent.WorkspaceReport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.workspaces), nil
}

func (f *fakeSaves) Inventory() ([]InventoryEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.inventory), nil
}

// TestRunnerSaves drives saves from the runner's own loop: no step before a heartbeat confirms protocol 3, then a
// save goes through to the server, its token redacted while the runner runs and forgotten once it stops.
func TestRunnerSaves(t *testing.T) {
	shortSaveTimings(t)
	every := heartbeatEvery
	heartbeatEvery = 10 * time.Millisecond
	t.Cleanup(func() { heartbeatEvery = every })
	sb, saves := newFakeSaves(), newSaveServer(t)
	sb.add("op-1", agent.WorkspaceBuild, 1, agent.SavePhaseDraining, false, false)
	sb.ready["op-1"] = true
	sb.inventory = []InventoryEntry{{WorkspaceReport: subject(agent.WorkspaceBuild, 1), State: string(agent.SavePhaseDraining), Operation: "op-1"}}
	var protocol, beats atomic.Int32
	protocol.Store(2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch path := strings.TrimPrefix(r.URL.Path, agent.RunnerAPIPrefix); {
		case path == "/heartbeat":
			beats.Add(1)
			cfg := agent.RunnerConfig{ID: 1, Protocol: int(protocol.Load())}
			if cfg.Protocol >= 3 {
				order := agent.SaveOrder{Subject: subject(agent.WorkspaceBuild, 1), Reason: agent.SaveRemoved, Operation: "op-1", Token: testSaveToken}
				cfg.Save, cfg.SaveLimits = []agent.SaveOrder{order}, &testSaveLimits
			}
			_ = json.NewEncoder(w).Encode(cfg)
		case strings.HasPrefix(path, "/saves/"):
			saves.serve(w, r)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(srv.Close)
	r := New(&Config{URL: srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}, nil, io.Discard).WithSandbox(sb)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()

	require.Eventually(t, func() bool { return beats.Load() >= 3 }, 10*time.Second, time.Millisecond)
	assert.Empty(t, sb.stepsOf("op-1"), "protocol 2 runs no save step")
	protocol.Store(3)
	require.Eventually(t, func() bool { _, ok := sb.completed("op-1"); return ok }, 10*time.Second, time.Millisecond)
	assert.NotContains(t, r.redact.string(testSaveToken), testSaveToken, "redacted while the runner runs")

	cancel()
	require.NoError(t, <-done)
	assert.Equal(t, testSaveToken, r.redact.string(testSaveToken), "forgotten once the runner stopped")
}

// TestSaveCoordinatorRemoval keeps the server's word to remove a save's folder only once protocol 3 is confirmed, and
// then removes it whatever the protocol, as at a start before any heartbeat: no step of the save runs beside or after
// it, a removal that must wait tries again later or on a poke, a failing one backs off, and a gate closing doesn't
// end one that runs.
func TestSaveCoordinatorRemoval(t *testing.T) {
	sb, srv := newFakeSaves(), newSaveServer(t)
	sb.add("op-r", agent.WorkspaceBuild, 1, agent.SavePhaseArtifactReady, true, true)
	c := testCoordinator(t, sb, srv, io.Discard)
	require.NoError(t, c.instruct(t.Context(), instruction("op-r", agent.WorkspaceBuild, 1), testSaveToken, testSaveLimits))
	saved := RemovalInstruction{Subject: sb.save("op-r").InventoryEntry, Reason: agent.RemovalSaved, Operation: "op-r", Disposition: &agent.SaveReceipt{Operation: "op-r", SavedID: 9, Checksum: bundleSum}}
	c.heartbeatDone(c.beginHeartbeat(), 2)
	require.Error(t, c.authorize(t.Context(), saved), "only once protocol 3 is confirmed")
	c.heartbeatDone(c.beginHeartbeat(), 3)
	require.NoError(t, c.authorize(t.Context(), saved))
	sb.removeErr = ErrSaveNotReady
	c.step()
	c.step()
	assert.Empty(t, srv.callsOf("upload"), "no step of the save runs while its removal waits")
	sb.mu.Lock()
	sb.removeErr = nil
	sb.mu.Unlock()
	c.heartbeatDone(c.beginHeartbeat(), 2)
	c.poke()
	c.step()
	assert.Equal(t, []string{"op-r"}, sb.removedKeys(), "removed with the gate closed")
	assert.Empty(t, srv.callsOf("upload"), "and nothing of the save ran")

	// a start: the word is on the record before any heartbeat
	restarted := newFakeSaves()
	restarted.add("op-s", agent.WorkspaceBuild, 2, agent.SavePhaseReceiptDurable, true, true)
	restarted.saves[0].Removing = true
	quarantine := InventoryEntry{WorkspaceReport: subject(agent.WorkspaceBuild, 3), Quarantine: "7-build-3-1", Blocker: &agent.Blocker{Code: agent.BlockerQuarantined}}
	restarted.unbound = []InventoryEntry{quarantine}
	again := testCoordinator(t, restarted, srv, io.Discard)
	again.heartbeatDone(again.beginHeartbeat(), 0)
	restarted.removeErr = ErrSaveNotReady
	again.step()
	again.step()
	assert.Equal(t, []string{"remove", "remove"}, append(restarted.stepsOf("op-s"), restarted.stepsOf(removalKey(quarantine))...), "each tried once, then waits")
	restarted.mu.Lock()
	restarted.removeErr = errors.New("the launcher failed")
	restarted.mu.Unlock()
	again.poke()
	again.step()
	again.mu.Lock()
	assert.True(t, again.backoff["op-s"].until.After(time.Now().Add(30*time.Minute)), "a failure backs off")
	again.backoff = map[string]backoff{}
	again.mu.Unlock()
	restarted.mu.Lock()
	restarted.removeErr = nil
	restarted.mu.Unlock()
	again.poke()
	again.step()
	assert.ElementsMatch(t, []string{"op-s", removalKey(quarantine)}, restarted.removedKeys())

	// beside a running step of the save, and across a gate closing
	held := newFakeSaves()
	held.add("op-h", agent.WorkspaceBuild, 4, agent.SavePhaseDraining, false, false)
	hc := testCoordinator(t, held, srv, io.Discard)
	hold := make(chan struct{})
	held.hold = hold
	hc.scan()
	require.Eventually(t, func() bool { return held.runningNow() == 1 }, 10*time.Second, time.Millisecond)
	require.NoError(t, hc.authorize(t.Context(), RemovalInstruction{Subject: held.save("op-h").InventoryEntry, Reason: agent.RemovalRepoDeleted}))
	hc.scan()
	hc.mu.Lock()
	assert.Equal(t, 0, hc.removing, "not beside the drain still running")
	hc.mu.Unlock()
	close(hold)
	hc.wg.Wait()
	removing := make(chan struct{})
	held.removeHold = removing
	hc.scan()
	require.Eventually(t, func() bool { return held.runningNow() == 1 }, 10*time.Second, time.Millisecond)
	hc.heartbeatDone(hc.beginHeartbeat(), 2)
	close(removing)
	hc.wg.Wait()
	assert.Equal(t, []string{"op-h"}, held.removedKeys(), "a gate closing doesn't end it")
	assert.Equal(t, []string{"drain", "remove"}, held.stepsOf("op-h"))
}

// TestSaveCoordinatorRemovalHolds removes a save its failures blocked, though not a folder held for recovery, and
// starts no step of a save from a listing its removal's word overlapped.
func TestSaveCoordinatorRemovalHolds(t *testing.T) {
	sb, srv := newFakeSaves(), newSaveServer(t)
	sb.add("op-f", agent.WorkspaceBuild, 1, agent.SavePhaseArtifactReady, true, true)
	sb.add("op-k", agent.WorkspaceBuild, 2, agent.SavePhaseDraining, false, false)
	sb.mu.Lock()
	sb.saves[0].Blocker, sb.saves[0].Removing = &agent.Blocker{Code: agent.BlockerUploadFailed}, true
	sb.saves[1].Blocked, sb.saves[1].Removing = true, true
	sb.mu.Unlock()
	c := testCoordinator(t, sb, srv, io.Discard)
	c.step()
	assert.Equal(t, []string{"op-f"}, sb.removedKeys(), "a save's failure doesn't hold back its removal; recovery does")

	stale := newFakeSaves()
	stale.add("op-x", agent.WorkspaceBuild, 3, agent.SavePhaseDraining, false, false)
	stale.ready["op-x"] = true
	sc := testCoordinator(t, stale, srv, io.Discard)
	entered, release := stale.holdListing()
	scanned := make(chan struct{})
	go func() {
		sc.scan()
		close(scanned)
	}()
	<-entered
	require.NoError(t, sc.authorize(t.Context(), RemovalInstruction{Subject: stale.save("op-x").InventoryEntry, Reason: agent.RemovalRepoDeleted}))
	close(release)
	<-scanned
	sc.wg.Wait()
	assert.Empty(t, stale.stepsOf("op-x"), "no drain from the listing before the word")
	stale.mu.Lock()
	stale.listing, stale.listHold = nil, nil
	stale.mu.Unlock()
	sc.step()
	assert.Equal(t, []string{"remove"}, stale.stepsOf("op-x"))

	// the same for a deleted repo's word that the runner's cleanup keeps
	cleaned := newFakeSaves()
	cleaned.add("op-y", agent.WorkspaceBuild, 4, agent.SavePhaseEmptyPending, true, true)
	cc := testCoordinator(t, cleaned, srv, io.Discard)
	require.NoError(t, cc.instruct(t.Context(), instruction("op-y", agent.WorkspaceBuild, 4), testSaveToken, testSaveLimits))
	r := New(&Config{URL: srv.srv.URL, UUID: "u", Token: "t", SpoolDir: filepath.Join(t.TempDir(), "spool")}, nil, io.Discard).WithSandbox(cleaned)
	r.saves = cc
	entered, release = cleaned.holdListing()
	scanned = make(chan struct{})
	go func() {
		cc.scan()
		close(scanned)
	}()
	<-entered
	r.removeWorkspaces(t.Context(), []agent.WorkspaceRemoval{{WorkspaceReport: subject(agent.WorkspaceBuild, 4), Reason: agent.RemovalRepoDeleted}})
	close(release)
	<-scanned
	cc.wg.Wait()
	assert.Empty(t, srv.callsOf("empty"), "no resolution from the listing before the cleanup")
}
