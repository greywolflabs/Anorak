// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
)

var (
	// saveProtocol is the protocol every save step waits for; a test lowers it for a server that negotiates less.
	saveProtocol = 3
	// saveRetryEvery is how soon a save step that changed nothing runs again, unless what it waits on happens first.
	saveRetryEvery = agent.Heartbeat
	// saveBackoffFirst and saveBackoffLast are how long a failed save step waits first and at most, doubling between.
	saveBackoffFirst, saveBackoffLast = 30 * time.Second, 30 * time.Minute
)

// saveSlots is how many save steps run at once, apart from turns.
const saveSlots = 2

// saveSandbox is a sandbox whose saves the coordinator drives.
type saveSandbox interface {
	SaveSandbox
	BindSave(ctx context.Context, inst SaveInstruction) error
}

type saveStep string

const (
	stepDrain  saveStep = "drain"
	stepTasks  saveStep = "tasks"
	stepExport saveStep = "export"
	stepUpload saveStep = "upload"
	stepEmpty  saveStep = "empty"
	stepRemove saveStep = "remove"
)

// stepOf is a bound save's next step, or "" when it has none here.
func stepOf(s BoundSave) saveStep {
	if s.Removing {
		return "" // its removal's step runs instead
	}
	switch agent.SavePhase(s.State) {
	case agent.SavePhaseDraining:
		switch {
		case !s.TasksFrozen:
			return stepDrain
		case !s.TasksSent:
			return stepTasks
		}
		return stepExport
	case agent.SavePhaseArtifactReady:
		return stepUpload
	case agent.SavePhaseEmptyPending:
		return stepEmpty
	}
	return ""
}

// retried reports whether a save goes on despite its blocker, which it may outgrow on its own; the others wait for
// the host's admin.
func retried(b *agent.Blocker) bool {
	return b == nil || slices.Contains([]agent.BlockerCode{agent.BlockerSpoolFull, agent.BlockerAccountUnavailable, agent.BlockerQuarantined}, b.Code)
}

// saveState is what a step can change of a save, to tell whether the last one did.
type saveState struct {
	phase         string
	frozen, sent  bool
	blocker       agent.BlockerCode
	blockerDetail string
}

func stateOf(s BoundSave) saveState {
	st := saveState{phase: s.State, frozen: s.TasksFrozen, sent: s.TasksSent}
	if s.Blocker != nil {
		st.blocker, st.blockerDetail = s.Blocker.Code, s.Blocker.Detail
	}
	return st
}

type tried struct {
	state saveState
	again time.Time // when a step that left the save as it was runs again
}

type backoff struct {
	delay time.Duration
	until time.Time
}

// reservation is the workspace an operation is bound, or being bound, to: no other takes it.
type reservation struct {
	subject entryID
	pending int  // instructions binding it now
	bound   bool // one of them bound it
}

// saveCoordinator drives the host's bound saves to the server one short step at a time, at most saveSlots at once,
// the records being its queue. Every step waits for a heartbeat to confirm protocol 3, a server step for the save's
// token too, and an export for the server's limits; both stay in memory, the tokens redacted wherever they could
// show. What a step achieves goes on the save's record, the server's receipt last.
type saveCoordinator struct {
	sandbox saveSandbox
	client  *Client
	redact  *redactor
	log     *slog.Logger

	mu        sync.Mutex
	root      context.Context // ended by stop
	stopRoot  context.CancelFunc
	gate      context.Context // the steps', while protocol 3 is confirmed and nothing paused the save calls
	closeGate context.CancelFunc
	epoch     int         // counts the gate's openings
	running   map[int]int // steps running, by the epoch they began in
	removing  int         // removal steps running, which no gate holds back
	// authorizing counts removals being kept and authorized those kept, so a scan never starts a save's step from a
	// listing one of them overlapped.
	authorizing, authorized int
	protocol                int
	beats                   int64 // heartbeats begun
	paused                  bool  // every save call waits for a heartbeat begun after pausedAt
	pausedAt                int64
	tokens                  map[string]string
	subjects                map[string]*reservation
	limits                  *agent.SaveLimits
	inFlight                map[string]bool
	tried                   map[string]tried
	backoff                 map[string]backoff
	cancelled               map[string]bool // until a new instruction: the server says so for good, and says what goes
	turn                    int             // rotates where a scan starts, so no save goes first every time
	nudge                   chan struct{}
	wg                      sync.WaitGroup
}

func newSaveCoordinator(sb saveSandbox, client *Client, redact *redactor, log *slog.Logger) *saveCoordinator {
	c := &saveCoordinator{
		sandbox: sb, client: client, redact: redact, log: log,
		running: map[int]int{}, tokens: map[string]string{}, subjects: map[string]*reservation{},
		inFlight: map[string]bool{}, tried: map[string]tried{}, backoff: map[string]backoff{}, cancelled: map[string]bool{},
		nudge: make(chan struct{}, 1),
	}
	return c
}

// start runs the coordinator until stop; its gate stays closed until a heartbeat confirms protocol 3.
func (c *saveCoordinator) start(ctx context.Context) {
	c.mu.Lock()
	c.root, c.stopRoot = context.WithCancel(ctx)
	c.updateGateLocked()
	c.mu.Unlock()
	c.wg.Go(c.loop)
}

// stop ends every step and waits for them, then forgets the tokens.
func (c *saveCoordinator) stop() {
	c.mu.Lock()
	c.stopRoot()
	c.updateGateLocked()
	c.mu.Unlock()
	c.wg.Wait()
	c.mu.Lock()
	for _, token := range c.tokens {
		c.redact.unregister(token)
	}
	clear(c.tokens)
	c.mu.Unlock()
}

func (c *saveCoordinator) updateGateLocked() {
	open := c.root != nil && c.root.Err() == nil && c.protocol >= saveProtocol && !c.paused
	switch {
	case open && c.gate == nil:
		c.gate, c.closeGate = context.WithCancel(c.root)
		c.epoch++
		clear(c.tried) // what held the steps back changed
	case !open && c.gate != nil:
		c.closeGate()
		c.gate, c.closeGate = nil, nil
	}
}

// beginHeartbeat counts a heartbeat about to be sent, for heartbeatDone.
func (c *saveCoordinator) beginHeartbeat() int64 {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.beats++
	return c.beats
}

// heartbeatDone takes the protocol a heartbeat's answer confirms. One begun after the save calls were paused lifts
// the pause; a downgrade ends every running step.
func (c *saveCoordinator) heartbeatDone(beat int64, protocol int) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if beat > c.pausedAt {
		c.paused = false
	}
	c.setProtocolLocked(protocol)
	c.mu.Unlock()
	c.wake()
}

// downgrade closes the gate at once when the server refuses a format-3 report, before the format-2 one is sent: no
// save step runs while the host doesn't know the server's protocol anymore.
func (c *saveCoordinator) downgrade() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.setProtocolLocked(min(c.protocol, agent.ProtocolMin))
	c.mu.Unlock()
}

// setProtocolLocked takes a protocol, and below protocol 3 forgets the tokens and limits: after a downgrade only a new
// instruction gives a save the server's word again.
func (c *saveCoordinator) setProtocolLocked(protocol int) {
	c.protocol = protocol
	c.updateGateLocked()
	if protocol >= saveProtocol {
		return
	}
	for op, token := range c.tokens {
		c.redact.unregister(token)
		delete(c.tokens, op)
	}
	c.limits = nil
}

// instruct binds a save instruction to its record and keeps its token, and the server's limits, for its steps. The
// same instruction again changes nothing but the token.
func (c *saveCoordinator) instruct(ctx context.Context, inst SaveInstruction, token string, limits agent.SaveLimits) error {
	if inst.Operation == "" || token == "" || limits.MaxSize <= 0 || limits.MaxObjectSize <= 0 {
		return errors.New("a save instruction without its operation, token or limits")
	}
	op := inst.Operation
	c.mu.Lock()
	r := c.subjects[op]
	switch {
	case c.gate == nil:
		c.mu.Unlock()
		return errors.New("save instructions wait for protocol 3")
	case r != nil && r.subject != idOf(inst.Subject, inst.Quarantine):
		c.mu.Unlock()
		return fmt.Errorf("the operation %s is another workspace's", op)
	case r == nil:
		r = &reservation{subject: idOf(inst.Subject, inst.Quarantine)} // so no other workspace binds the operation meanwhile
		c.subjects[op] = r
	}
	r.pending++
	gate := c.gate
	c.wg.Add(1) // stop waits for it
	c.mu.Unlock()
	defer c.wg.Done()
	bind, cancel := context.WithCancel(gate) // ends the moment the gate closes
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()
	err := c.sandbox.BindSave(bind, inst)
	c.mu.Lock()
	defer c.mu.Unlock()
	r.pending--
	r.bound = r.bound || err == nil
	switch {
	case err != nil:
		if r.pending == 0 && !r.bound {
			delete(c.subjects, op) // nothing bound it, so free again
		}
		return err
	case gate.Err() != nil:
		return errors.New("save instructions wait for protocol 3") // bound; its token comes with the next one
	}
	if old := c.tokens[op]; old != token {
		c.redact.register(token)
		if old != "" {
			c.redact.unregister(old)
		}
		c.tokens[op] = token
	}
	c.limits = &limits
	delete(c.cancelled, op)
	clear(c.tried)
	c.wake()
	return nil
}

// fence counts a removal's word being kept outside authorize, such as a deleted repo's cleanup, so no scan starts a
// save's step from a listing it overlapped; the answer ends it.
func (c *saveCoordinator) fence() func() {
	if c == nil {
		return func() {}
	}
	c.mu.Lock()
	c.authorizing++
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		c.authorizing--
		c.authorized++
		c.mu.Unlock()
		c.wake()
	}
}

// authorize keeps the server's word to remove what an instruction names, once a heartbeat confirmed protocol 3. From
// then on the removal runs whatever the protocol: the server said so already.
func (c *saveCoordinator) authorize(ctx context.Context, inst RemovalInstruction) error {
	c.mu.Lock()
	gate := c.gate
	if gate == nil {
		c.mu.Unlock()
		return errors.New("removals wait for protocol 3")
	}
	c.wg.Add(1) // stop waits for it
	c.authorizing++
	c.mu.Unlock()
	defer c.wg.Done()
	keep, cancel := context.WithCancel(gate) // ends the moment the gate closes
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()
	err := c.sandbox.AuthorizeRemoval(keep, inst)
	c.mu.Lock()
	c.authorizing--
	c.authorized++
	c.mu.Unlock()
	if err != nil {
		return err
	}
	c.poke()
	return nil
}

// poke tells the coordinator something a save may wait on happened, such as a turn ending or a folder going.
func (c *saveCoordinator) poke() {
	if c == nil {
		return
	}
	c.mu.Lock()
	clear(c.tried)
	c.mu.Unlock()
	c.wake()
}

func (c *saveCoordinator) wake() {
	select {
	case c.nudge <- struct{}{}:
	default:
	}
}

func (c *saveCoordinator) loop() {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-c.root.Done():
			return
		case <-c.nudge:
		case <-timer.C:
		}
		timer.Reset(c.scan())
	}
}

// scan starts the next step of every save that has one now, while slots are free, and answers when to look again. The
// removals the server's word already allowed run whatever the gate says; every other step waits for it.
func (c *saveCoordinator) scan() time.Duration {
	c.mu.Lock()
	if c.root.Err() != nil {
		c.mu.Unlock()
		return saveRetryEvery
	}
	open, epoch, authorized := c.gate != nil && c.earlierStepsDoneLocked(), c.epoch, c.authorized
	c.mu.Unlock()
	removals, err := c.sandbox.Removals()
	if err != nil {
		c.log.Error("list the kept removals", "err", err)
	}
	var saves []BoundSave
	if open {
		if saves, err = c.sandbox.Saves(); err != nil {
			c.log.Error("list the bound saves", "err", err)
			open = false
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.root.Err() != nil {
		return saveRetryEvery
	}
	now := time.Now()
	next := saveRetryEvery
	waiting := func(until time.Time) bool {
		if until.After(now) {
			next = min(next, until.Sub(now))
			return true
		}
		return false
	}
	free := func(key string, state saveState) bool {
		if c.inFlight[key] || waiting(c.backoff[key].until) {
			return false
		}
		t, ok := c.tried[key]
		return !ok || t.state != state || !waiting(t.again)
	}
	for _, e := range removals {
		s := BoundSave{InventoryEntry: e}
		key, state := removalKey(e), stateOf(s)
		if e.Blocked || !free(key, state) { // a save's failures don't hold back its removal; recovery does
			continue
		}
		if c.runningLocked() >= saveSlots {
			return next
		}
		c.startLocked(key, s, stepRemove, "", state)
	}
	if !open || c.gate == nil || c.epoch != epoch || c.authorizing > 0 || c.authorized != authorized {
		return next // the gate closed, or a removal was kept, meanwhile; what changed scans again
	}
	if len(saves) > 0 {
		c.turn = (c.turn + 1) % len(saves)
		saves = slices.Concat(saves[c.turn:], saves[:c.turn])
	}
	for _, s := range saves {
		op, step := s.Operation, stepOf(s)
		if step == "" || s.Blocked || !retried(s.Blocker) || c.cancelled[op] {
			continue
		}
		state := stateOf(s)
		if !free(op, state) {
			continue
		}
		token := c.tokens[op]
		if step == stepTasks || step == stepUpload || step == stepEmpty {
			if token == "" {
				continue
			}
		} else {
			token = ""
		}
		if step == stepExport && c.limits == nil {
			continue
		}
		if c.runningLocked() >= saveSlots {
			break
		}
		c.startLocked(op, s, step, token, state)
	}
	return next
}

// removalKey is what a removal's steps go under: its save's operation, so no step of the save runs beside it, or the
// identity of what it removes.
func removalKey(e InventoryEntry) string {
	if e.Operation != "" {
		return e.Operation
	}
	return fmt.Sprintf("remove %d/%s/%d/%d/%s/%d/%d/%s", e.Person, e.OSUser, e.OSUID, e.Repo, e.Kind, e.Task, e.Gen, e.Quarantine)
}

func (c *saveCoordinator) runningLocked() int {
	n := c.removing
	for _, k := range c.running {
		n += k
	}
	return n
}

// earlierStepsDoneLocked reports whether every step begun before the gate last opened is over, so none of them runs
// beside the steps that follow.
func (c *saveCoordinator) earlierStepsDoneLocked() bool {
	for epoch, n := range c.running {
		if epoch < c.epoch && n > 0 {
			return false
		}
	}
	return true
}

// startLocked starts a step under key. A removal's runs until the coordinator stops; every other ends with the gate.
func (c *saveCoordinator) startLocked(key string, s BoundSave, step saveStep, token string, state saveState) {
	removal, epoch, ctx := step == stepRemove, c.epoch, c.gate
	if removal {
		ctx = c.root
		c.removing++
	} else {
		c.running[epoch]++
	}
	var limits agent.SaveLimits
	if c.limits != nil {
		limits = *c.limits
	}
	c.inFlight[key] = true
	c.tried[key] = tried{state: state}
	if token != "" {
		c.redact.register(token) // until the step's outcome is handled and logged
	}
	c.wg.Go(func() {
		c.handle(ctx, key, s, step, token, c.run(ctx, s, step, token, limits))
		c.mu.Lock()
		delete(c.inFlight, key)
		switch {
		case removal:
			c.removing--
		default:
			if c.running[epoch]--; c.running[epoch] == 0 {
				delete(c.running, epoch)
			}
		}
		if t, ok := c.tried[key]; ok {
			t.again = time.Now().Add(saveRetryEvery)
			c.tried[key] = t
		}
		c.mu.Unlock()
		if token != "" {
			c.redact.unregister(token)
		}
		c.wake()
	})
}

func (c *saveCoordinator) run(ctx context.Context, s BoundSave, step saveStep, token string, limits agent.SaveLimits) error {
	e, op := s.InventoryEntry, s.Operation
	switch step {
	case stepDrain:
		_, err := c.sandbox.DrainSave(ctx, e)
		return err
	case stepTasks:
		if err := c.client.FreezeSaveTasks(ctx, op, token, s.Tasks); err != nil {
			return err
		}
		return c.sandbox.SentTasks(ctx, e)
	case stepExport:
		return c.sandbox.ExportSave(ctx, e, limits)
	case stepUpload:
		up, err := c.sandbox.OpenSave(ctx, e)
		if err != nil {
			return err
		}
		receipt, err := c.client.UploadSave(ctx, op, token, up)
		if err != nil {
			return err
		}
		if receipt.Operation != op || receipt.Empty || receipt.SavedID <= 0 || receipt.Checksum != up.Checksum {
			return fmt.Errorf("%w: a receipt for another upload", ErrUnexpectedAnswer)
		}
		return c.complete(ctx, e, *receipt)
	case stepRemove:
		return c.sandbox.FinishRemoval(ctx, e)
	case stepEmpty:
		receipt, err := c.client.EmptySave(ctx, op, token)
		if err != nil {
			return err
		}
		if receipt.Operation != op || !receipt.Empty || receipt.SavedID != 0 || receipt.Checksum != "" {
			return fmt.Errorf("%w: a receipt for another resolution", ErrUnexpectedAnswer)
		}
		return c.complete(ctx, e, *receipt)
	}
	return nil
}

// complete keeps the server's receipt on the save's record, which ends its steps here: the server says when what it
// saved goes. A gate closed meanwhile keeps nothing, and the step runs again for the same receipt.
func (c *saveCoordinator) complete(ctx context.Context, e InventoryEntry, receipt agent.SaveReceipt) error {
	return c.sandbox.SaveReceived(ctx, e, receipt)
}

// handle acts on a step's outcome, from its error as the step returned it: what the server answers decides whether
// the save goes on, waits for a new token, a heartbeat or the host's admin, or is tried again later.
func (c *saveCoordinator) handle(ctx context.Context, op string, s BoundSave, step saveStep, token string, err error) {
	log := c.log.With("operation", op, "person", s.Person, "repo", s.Repo, "kind", s.Kind, "task", s.Task, "step", string(step))
	if err == nil {
		c.mu.Lock()
		delete(c.backoff, op)
		c.mu.Unlock()
		return
	}
	if ctx.Err() != nil {
		return // the gate closed or the host stops: no fault of the save's
	}
	switch e, isAPI := errors.AsType[*APIError](err); {
	case errors.Is(err, ErrSaveNotReady), errors.Is(err, ErrSaveBlocked):
		// the record moved on, or waits for the admin: the next scan sees which
	case errors.Is(err, ErrExportBusy):
		// tried again once saveRetryEvery passed
	case errors.Is(err, ErrArtifactChanged):
		c.block(ctx, log, s, agent.BlockerArtifactMissing, "the published bundle changed while it was uploaded")
	case !isAPI:
		c.retry(log, op, err)
	case e.Status == http.StatusUnauthorized, e.Status == http.StatusForbidden && e.Code == "retired",
		e.Status == http.StatusNotFound && e.Code == "http":
		log.Warn("the server refuses the host's save calls, which wait for a heartbeat", "err", err)
		c.pause()
	case e.Status == http.StatusForbidden:
		log.Warn("the save's token was refused, waiting for the next", "err", err)
		c.dropToken(op, token)
	case e.Status == http.StatusGone && e.Code == "cancelled":
		log.Info("the server cancelled the save", "err", err)
		c.mu.Lock()
		c.cancelled[op] = true
		c.mu.Unlock()
		c.dropToken(op, token)
	case e.Status == http.StatusRequestEntityTooLarge && e.Code == "oversized":
		c.block(ctx, log, s, agent.BlockerOversized, e.Code+": "+e.Message)
	case e.Status == http.StatusNotFound && e.Code == "not_found", e.Status == http.StatusConflict && e.Code == "save_conflict",
		e.Status == http.StatusUnprocessableEntity && e.Code == "invalid":
		c.block(ctx, log, s, agent.BlockerUploadFailed, e.Code+": "+e.Message)
	default:
		c.retry(log, op, err)
	}
}

// block records why a save waits for the host's admin, its detail sanitized as everything the host keeps, unless the
// step's gate closed meanwhile: then the step runs again and hears the same.
func (c *saveCoordinator) block(ctx context.Context, log *slog.Logger, s BoundSave, code agent.BlockerCode, detail string) {
	detail = c.redact.string(detail)
	err := c.sandbox.BlockSave(ctx, s.InventoryEntry, code, detail)
	switch {
	case ctx.Err() != nil, errors.Is(err, ErrSaveNotReady):
	case err != nil:
		c.retry(log, s.Operation, err)
	default:
		log.Error("the save waits for the host's admin", "blocker", code, "detail", detail)
	}
}

// retry backs a save off, doubling each time up to saveBackoffLast with a fifth either way, until a step succeeds.
func (c *saveCoordinator) retry(log *slog.Logger, op string, err error) {
	c.mu.Lock()
	b := c.backoff[op]
	b.delay = min(max(2*b.delay, saveBackoffFirst), saveBackoffLast)
	wait := b.delay - b.delay/5 + rand.N(2*b.delay/5+1)
	b.until = time.Now().Add(wait)
	c.backoff[op] = b
	c.mu.Unlock()
	log.Warn("a save step failed, tried again later", "err", err, "in", wait.Round(time.Second))
}

// dropToken forgets a refused token, unless a newer one replaced it meanwhile.
func (c *saveCoordinator) dropToken(op, token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tokens[op] == token {
		delete(c.tokens, op)
		c.redact.unregister(token)
	}
}

// pause stops every save call, and the steps running, until a heartbeat begun after now succeeds.
func (c *saveCoordinator) pause() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.paused, c.pausedAt = true, c.beats
	c.updateGateLocked()
}
