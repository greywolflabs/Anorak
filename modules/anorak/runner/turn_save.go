// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/google/uuid"
)

// The save of a same-files chat's Work turn (docs/anorak/agents.md, "Same files: the save"): the engine's turn.completed
// is held, the sandbox makes the folder's one commit on the project's main branch, and the save call carries both, so
// the server ends the turn with the save. Each step is spooled before it is taken.

// Timings of a save, which tests shorten.
var (
	turnSaveRetry   = 5 * time.Second // after a save call that failed on the network or a busy server
	turnSaveUpdate  = 2 * time.Minute // bounds bringing the folder to the saved commit
	turnSaveBuilds  = 3               // tries to make the commit before the turn is left to its lease
	turnSaveBuildIn = time.Second     // between them
)

// savesTurn reports whether the turn's end waits for its save: a same-files chat's Work turn, on a sandbox that saves.
func (a *attempt) savesTurn() bool {
	_, ok := a.r.sandbox.(TurnSaver)
	return ok && a.lease.Mode == agent.PhaseBuild && a.lease.WorkspaceMode == agent.WorkspaceSameFiles
}

// holdEnd keeps the engine's turn.completed for the save instead of queueing it, spooled, so nothing ends the turn
// before the save does.
func (a *attempt) holdEnd(data any, title string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ctx.Err() != nil || a.dropped || a.ended || a.spent {
		return
	}
	_, raw, err := a.encode(data)
	if err != nil {
		a.log.Error("the turn's end could not be encoded", "err", err)
		return
	}
	a.held = &agent.RunnerEvent{ID: uuid.Must(uuid.NewV7()).String(), Kind: agent.KindTurnCompleted, Turn: a.lease.Turn, Data: raw}
	a.save = &turnSave{Title: cmp.Or(a.title, title)}
	a.ended = true
	a.saveSpool()
}

// chatTitle is the chat's title as the conversation last named it.
func chatTitle(conv []agent.Envelope) string {
	var title string
	for _, e := range conv {
		switch e.Kind {
		case agent.KindTaskCreated:
			var d agent.TaskCreated
			if json.Unmarshal(e.Data, &d) == nil {
				title = d.Title
			}
		case agent.KindTaskRenamed:
			var d agent.TaskRenamed
			if json.Unmarshal(e.Data, &d) == nil {
				title = d.Title
			}
		case agent.KindTurnCompleted:
			var d agent.TurnCompleted
			if json.Unmarshal(e.Data, &d) == nil && agent.ShortTitle(d.Title) != "" {
				title = agent.ShortTitle(d.Title)
			}
		}
	}
	return title
}

// saveTurn saves the folder of a turn whose end is held and ends the turn: through the save call when the server takes
// the save, otherwise with x.project.unsaved and the held turn.completed as events, or the end alone when there is
// nothing to save. A turn that loses its lease meanwhile ends as any fenced attempt, its work left in its folder.
func (a *attempt) saveTurn() {
	sb, _ := a.r.sandbox.(TurnSaver)
	builds := 0
	for a.ctx.Err() == nil {
		a.mu.Lock()
		s := *a.save
		a.mu.Unlock()
		if s.Taken {
			a.savedTurn(sb, s.Built)
			return
		}
		if s.Built == nil {
			built, size, sum, err := a.buildSave(sb, s.Title)
			unsaved, isUnsaved := errors.AsType[*UnsavedError](err)
			switch {
			case isUnsaved:
				a.release(&agent.ProjectUnsaved{Reason: unsaved.Reason, Paths: unsaved.Paths})
				return
			case err != nil && a.ctx.Err() == nil:
				if builds++; builds < turnSaveBuilds {
					a.log.Warn("make the turn's save, will retry", "err", err)
					a.pause(turnSaveBuildIn)
					continue
				}
				a.log.Error("make the turn's save; the lease will run out with the work left in the folder", "err", err)
				a.stop("the save could not be made", false)
				return
			case err != nil:
				return
			case built == nil:
				a.release(nil)
				return
			}
			s.Built, s.Size, s.Checksum = built, size, sum
			if err := a.setSave(s); err != nil { // a save sent unrecorded couldn't be followed after a restart
				a.log.Error("spool the turn's save; the lease will run out with the work left in the folder", "err", err)
				a.stop("the save could not be spooled", false)
				return
			}
		}
		result, err := a.sendSave(&s)
		protocol, _ := errors.AsType[*APIError](err)
		switch {
		case err == nil:
			s.Taken = true
			a.mu.Lock()
			*a.save = s
			if result.Review != nil {
				a.review = result.Review
			}
			a.saveSpool()
			a.mu.Unlock()
			a.savedTurn(sb, s.Built)
			return
		case errors.Is(err, os.ErrNotExist): // its bundle went: made again
			s.Built = nil
			a.logSpool(a.setSave(s))
		case IsFenced(err):
			a.failed(err, "save the turn")
			return
		case protocol != nil && protocol.Code == "moved":
			s.Built, s.Tries = nil, s.Tries+1
			a.logSpool(a.setSave(s))
			if s.Tries >= agent.MaxTurnSavePushTries {
				a.release(&agent.ProjectUnsaved{Reason: agent.UnsavedBusy})
				return
			}
		case protocol != nil && protocol.Status == http.StatusForbidden && protocol.Code == agent.UnsavedProtected:
			a.release(&agent.ProjectUnsaved{Reason: agent.UnsavedProtected, Message: protocol.Message})
			return
		case protocol != nil && protocol.Status == http.StatusRequestEntityTooLarge:
			a.release(&agent.ProjectUnsaved{Reason: agent.UnsavedTooLarge})
			return
		case permanent(err):
			a.failed(err, "save the turn")
			return
		default:
			if a.ctx.Err() == nil {
				a.log.Warn("send the turn's save, will retry", "err", err)
			}
			a.pause(turnSaveRetry)
		}
	}
}

func (a *attempt) setSave(s turnSave) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	*a.save = s
	return a.writeSpool(a.reserved)
}

func (a *attempt) logSpool(err error) {
	if err != nil {
		a.log.Error("spool", "err", err)
	}
}

func (a *attempt) pause(d time.Duration) {
	select {
	case <-a.ctx.Done():
	case <-time.After(d):
	}
}

// buildSave has the sandbox make the save's commit, its bundle going to the spool beside the attempt's file.
func (a *attempt) buildSave(sb TurnSaver, title string) (*TurnSaveBuilt, int64, string, error) {
	path, err := a.r.spool.path(a.lease.Attempt)
	if err != nil {
		return nil, 0, "", err
	}
	bundle := saveBundlePath(path)
	tmp, err := os.CreateTemp(a.r.spool.dir, ".bundle-*")
	if err != nil {
		return nil, 0, "", err
	}
	defer os.Remove(tmp.Name())
	hash := sha256.New()
	count := &countingWriter{}
	built, err := sb.BuildTurnSave(a.ctx, a.lease, title, io.MultiWriter(tmp, hash, count))
	if err == nil && built != nil {
		err = tmp.Sync() // on disk before the spool names it
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil || built == nil {
		return nil, 0, "", err
	}
	if err := os.Rename(tmp.Name(), bundle); err != nil {
		return nil, 0, "", err
	}
	return built, count.n, hex.EncodeToString(hash.Sum(nil)), nil
}

type countingWriter struct{ n int64 }

func (w *countingWriter) Write(p []byte) (int, error) {
	w.n += int64(len(p))
	return len(p), nil
}

// sendSave sends the built save with the held turn.completed. A fence that stops the attempt meanwhile doesn't cut the
// call off, so a save the server took is known as taken; the runner's own stop does.
func (a *attempt) sendSave(s *turnSave) (*agent.TurnSaveResult, error) {
	a.mu.Lock()
	held := *a.held
	a.mu.Unlock()
	return sendTurnSave(a.parent, a.r, a.lease, s, &held)
}

func sendTurnSave(parent context.Context, r *Runner, lease *agent.Lease, s *turnSave, held *agent.RunnerEvent) (*agent.TurnSaveResult, error) {
	path, err := r.spool.path(lease.Attempt)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(saveBundlePath(path))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	defer cancel()
	defer context.AfterFunc(parent, cancel)()
	meta := &agent.TurnSaveMetadata{Commit: s.Built.Commit, Parent: s.Built.Parent, Files: s.Built.Files, Skipped: s.Built.Skipped}
	return r.client.SaveTurn(ctx, lease.Attempt, lease.Gen, meta, held, s.Size, s.Checksum, f)
}

// savedTurn brings the folder to the commit the server took, which ended the turn, and forgets the save.
func (a *attempt) savedTurn(sb TurnSaver, built *TurnSaveBuilt) {
	updateSavedFolder(a.parent, a.r, sb, a.lease, built)
	a.mu.Lock()
	a.held, a.save = nil, nil
	a.saveSpool()
	a.mu.Unlock()
}

func updateSavedFolder(ctx context.Context, r *Runner, sb TurnSaver, lease *agent.Lease, built *TurnSaveBuilt) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), turnSaveUpdate) // the save is in the project: the folder follows, whatever else ends
	defer cancel()
	if err := sb.SavedTurn(ctx, lease, built); err != nil {
		r.log.Warn("bring the folder to the saved commit; its next turn finds the work as unsaved and saves nothing twice", "attempt", lease.Attempt, "err", err)
	}
}

// release ends the turn without a save: x.project.unsaved when there is something the person should hear, then the
// held turn.completed with its own ID, queued together so a restart sends both or neither.
func (a *attempt) release(unsaved *agent.ProjectUnsaved) {
	a.mu.Lock()
	if a.held == nil || a.dropped {
		a.mu.Unlock()
		return
	}
	if unsaved != nil {
		_, raw, err := a.encode(*unsaved)
		if err != nil {
			a.mu.Unlock()
			a.log.Error("an unsaved turn's event could not be encoded", "err", err)
			a.stop("the save's answer could not be sent", false)
			return
		}
		a.pending = append(a.pending, agent.RunnerEvent{ID: uuid.Must(uuid.NewV7()).String(), Kind: agent.KindProjectUnsaved, Turn: a.lease.Turn, Data: raw})
		a.log.Info("the turn's work stays in its folder", "reason", unsaved.Reason)
	}
	a.pending = append(a.pending, *a.held)
	a.held, a.save = nil, nil
	a.saveSpool()
	a.mu.Unlock()
	if path, err := a.r.spool.path(a.lease.Attempt); err == nil {
		_ = os.Remove(saveBundlePath(path))
	}
	signal(a.wake)
	a.drain()
}

// finishSave carries on the save of an attempt whose lease ended before a restart: the server took it, and its lease
// ended with it, when the save call answers 200 again, and then the folder follows. Any other answer leaves the work in
// the folder for the chat's next turn.
func (r *Runner) finishSave(ctx context.Context, f *spoolFile) {
	sb, ok := r.sandbox.(TurnSaver)
	if ok && f.Save.Built != nil && !f.Save.Taken {
		_, err := sendTurnSave(ctx, r, &f.Lease, f.Save, f.Held)
		if err != nil && !IsFenced(err) && !permanent(err) && !errors.Is(err, os.ErrNotExist) {
			r.log.Warn("finish a save a restart cut off; the next start tries again", "attempt", f.Lease.Attempt, "err", err)
			return
		}
		if err != nil {
			r.log.Info("a save a restart cut off wasn't taken; its work stays in the folder", "attempt", f.Lease.Attempt, "err", err)
			r.spool.remove(f.Lease.Attempt)
			return
		}
	}
	if ok && f.Save.Built != nil {
		updateSavedFolder(ctx, r, sb, &f.Lease, f.Save.Built)
	}
	r.spool.remove(f.Lease.Attempt)
}
