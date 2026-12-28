// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"sync"
	"time"

	"gitea.dev/modules/anorak/speech"
	"gitea.dev/modules/log"
)

// Recordings while people talk, with the epic's rule 4 limits.

// VoiceTypingLimits are the limits on one person's recordings. Tests make them shorter.
var VoiceTypingLimits = struct {
	Length    time.Duration // one recording, in sound and on the clock
	Quiet     time.Duration // without talking, which stops a recording
	NoSound   time.Duration // without any sound arriving
	Hour      time.Duration // of recording per person in an hour
	PaceCheck bool          // sound may come only as fast as anyone talks
}{Length: 5 * time.Minute, Quiet: time.Minute, NoSound: 10 * time.Second, Hour: 30 * time.Minute, PaceCheck: true}

const (
	// VoicePieceMax is the most sound one message may carry.
	VoicePieceMax  = 64 * 1024
	voicePaceBurst = 3 * time.Second // sound may run this far ahead of the clock, as a network delivers it in bursts
	voiceClockLate = 10 * time.Second
)

// VoiceStop is why a recording ended, or was refused: each has a plain message under agents.voice_typing.stop.
type VoiceStop string

const (
	VoiceStopAsked     VoiceStop = "asked"
	VoiceStopReplaced  VoiceStop = "replaced" // the person started another
	VoiceStopTooLong   VoiceStop = "too_long"
	VoiceStopQuiet     VoiceStop = "quiet"
	VoiceStopNoSound   VoiceStop = "no_sound"
	VoiceStopHour      VoiceStop = "hour"
	VoiceStopTooFast   VoiceStop = "too_fast"
	VoiceStopBadPiece  VoiceStop = "bad_message"
	VoiceRefusedBusy   VoiceStop = "busy"
	VoiceRefusedHour   VoiceStop = "hour_used"
	VoiceRefusedOff    VoiceStop = "off"
	VoiceRefusedFailed VoiceStop = "failed"
)

type voiceUse struct {
	end    time.Time
	length time.Duration
}

// voiceRecordings are the recordings in progress. Each holds its place until its last call ends, so the ones writing
// out their last words count too.
var voiceRecordings = struct {
	sync.Mutex
	max       int
	all       map[*VoiceRecording]struct{}
	byUser    map[int64]*VoiceRecording // the one taking sound
	finishing map[int64]*VoiceRecording // one the person replaced, writing out its last words
	used      map[int64][]voiceUse
}{
	max: 8, all: map[*VoiceRecording]struct{}{}, byUser: map[int64]*VoiceRecording{},
	finishing: map[int64]*VoiceRecording{}, used: map[int64][]voiceUse{},
}

// VoiceRecording is one person's recording: sound comes in with Add until it stops, by Stop, a limit or the clock.
type VoiceRecording struct {
	userID  int64
	use     string
	started time.Time
	live    *speech.Live

	mu        sync.Mutex
	received  int64
	lastSound time.Time
	stopped   chan struct{}
	why       VoiceStop
	last      *speech.Result // the last settle or whole-recording call that worked
	lastErr   error          // and the last that failed
	released  bool
}

// usedThisHour is the person's recording in the last hour, without the one in progress. The lock is held.
func usedThisHour(userID int64, now time.Time) time.Duration {
	var total time.Duration
	uses := voiceRecordings.used[userID][:0]
	for _, u := range voiceRecordings.used[userID] {
		if now.Sub(u.end) < time.Hour {
			uses = append(uses, u)
			total += u.length
		}
	}
	if len(uses) == 0 {
		delete(voiceRecordings.used, userID)
	} else {
		voiceRecordings.used[userID] = uses
	}
	return total
}

// StartVoiceRecording starts a recording for the person, stopping one they have going, which still writes out its
// last words. use says where it is used, for the log. update gets the words as they come. Refused: busy, or the
// person's hour is used.
func StartVoiceRecording(ctx context.Context, userID int64, use string, setup *VoiceTypingSetup, update func(speech.LiveUpdate)) (*VoiceRecording, VoiceStop) {
	now := time.Now()
	r := &VoiceRecording{userID: userID, use: use, started: now, lastSound: now, stopped: make(chan struct{})}
	r.live = speech.NewLive(ctx, func(ctx context.Context, wav []byte, prompt string, live bool) (string, error) {
		res, err := transcribe(ctx, setup, wav, prompt, live)
		if live {
			if err != nil {
				return "", err
			}
			return res.Text, nil
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if err != nil {
			r.lastErr = err
			return "", err
		}
		r.last = res
		return res.Text, nil
	}, update)
	voiceRecordings.Lock()
	taken := len(voiceRecordings.all)
	if old := voiceRecordings.byUser[userID]; old != nil {
		old.stopLocked(VoiceStopReplaced)
		if older := voiceRecordings.finishing[userID]; older != nil {
			older.live.Cancel() // one finishing recording per person: the older one ends without its last words
		}
		voiceRecordings.finishing[userID] = old
		taken-- // the person's own place, which they hand on
	}
	refused := VoiceStop("")
	switch {
	case usedThisHour(userID, now) >= VoiceTypingLimits.Hour:
		refused = VoiceRefusedHour
	case taken >= voiceRecordings.max:
		refused = VoiceRefusedBusy
	default:
		voiceRecordings.all[r] = struct{}{}
		voiceRecordings.byUser[userID] = r
	}
	voiceRecordings.Unlock()
	if refused != "" {
		r.live.Abort()
		return nil, refused
	}
	go r.watch()
	log.Info("Voice typing: user %d started a recording (%s)", userID, use)
	return r, ""
}

// watch stops the recording on the clock: past its longest length, or when sound stopped arriving.
func (r *VoiceRecording) watch() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-r.stopped:
			return
		case now := <-tick.C:
			r.mu.Lock()
			silent := now.Sub(r.lastSound)
			r.mu.Unlock()
			switch {
			case now.Sub(r.started) >= VoiceTypingLimits.Length+voiceClockLate:
				r.Stop(VoiceStopTooLong)
			case silent >= VoiceTypingLimits.NoSound:
				r.Stop(VoiceStopNoSound)
			}
		}
	}
}

// Add takes a piece of sound, then stops the recording when it reached a limit.
func (r *VoiceRecording) Add(pcm []byte) {
	now := time.Now()
	r.mu.Lock() // stopLocked takes it too: no piece gets in once the length was counted
	select {
	case <-r.stopped:
		r.mu.Unlock()
		return
	default:
	}
	r.received += int64(len(pcm))
	r.lastSound = now
	tooFast := VoiceTypingLimits.PaceCheck &&
		float64(r.received) > (now.Sub(r.started)+voicePaceBurst).Seconds()*speech.BytesPerSecond
	if !tooFast {
		r.live.Add(pcm)
	}
	r.mu.Unlock()
	if tooFast {
		r.Stop(VoiceStopTooFast)
		return
	}
	length := r.live.Length()
	voiceRecordings.Lock()
	hour := usedThisHour(r.userID, now) + length
	voiceRecordings.Unlock()
	switch {
	case length >= VoiceTypingLimits.Length:
		r.Stop(VoiceStopTooLong)
	case r.live.QuietFor() >= VoiceTypingLimits.Quiet:
		r.Stop(VoiceStopQuiet)
	case hour >= VoiceTypingLimits.Hour:
		r.Stop(VoiceStopHour)
	}
}

// Stop ends the recording's sound, for why. The first reason stays.
func (r *VoiceRecording) Stop(why VoiceStop) {
	voiceRecordings.Lock()
	defer voiceRecordings.Unlock()
	r.stopLocked(why)
}

// stopLocked takes no more sound and counts the recording's length towards the person's hour. The registry's lock is
// held.
func (r *VoiceRecording) stopLocked(why VoiceStop) {
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case <-r.stopped:
		return
	default:
	}
	r.why = why
	close(r.stopped)
	if voiceRecordings.byUser[r.userID] == r {
		delete(voiceRecordings.byUser, r.userID)
	}
	voiceRecordings.used[r.userID] = append(voiceRecordings.used[r.userID], voiceUse{end: time.Now(), length: r.live.Length()})
}

// release gives the recording's place back, once its last call ended.
func (r *VoiceRecording) release() {
	voiceRecordings.Lock()
	defer voiceRecordings.Unlock()
	if r.released {
		return
	}
	r.released = true
	delete(voiceRecordings.all, r)
	if voiceRecordings.finishing[r.userID] == r {
		delete(voiceRecordings.finishing, r.userID)
	}
}

// Stopped is closed once the recording takes no more sound.
func (r *VoiceRecording) Stopped() <-chan struct{} { return r.stopped }

// Why is why the recording stopped, empty while it hasn't.
func (r *VoiceRecording) Why() VoiceStop {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.why
}

// VoiceFinal is how a recording ended: its text, and for Test with my voice the last call that worked, or else the
// last failure.
type VoiceFinal struct {
	speech.LiveResult
	Last    *speech.Result
	LastErr error
}

// Finish writes out the rest once it stopped, then gives the recording's place back.
func (r *VoiceRecording) Finish(ctx context.Context) VoiceFinal {
	res := r.live.Finish(ctx)
	r.release()
	r.mu.Lock()
	defer r.mu.Unlock()
	log.Info("Voice typing: user %d's recording (%s) ended after %s: %s", r.userID, r.use, r.live.Length().Round(time.Second), r.why)
	return VoiceFinal{LiveResult: res, Last: r.last, LastErr: r.lastErr}
}

// Abort drops the recording without another call, as when the person went away.
func (r *VoiceRecording) Abort() {
	r.Stop(VoiceStopAsked)
	r.live.Abort()
	r.release()
	log.Info("Voice typing: user %d's recording (%s) dropped after %s", r.userID, r.use, r.live.Length().Round(time.Second))
}
