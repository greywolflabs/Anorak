// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package speech

import (
	"context"
	"encoding/binary"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Words while you talk, the epic's rule 3: one recording's
// sound, kept in memory only. Every length is sound time, the bytes received, so the same sound always cuts the same way.
const (
	frameBytes  = BytesPerSecond / 50     // 20 ms, the step loudness is measured in
	liveEvery   = 1500 * time.Millisecond // which always brings the half second of new sound a live call needs
	pauseLength = 600 * time.Millisecond
	maxOpen     = 25 * time.Second
	cutWindow   = 5 * time.Second
	leadIn      = 300 * time.Millisecond
	// WholeMax is the longest recording written out once more as a whole on stop.
	WholeMax = 2 * time.Minute

	quietFloor   = 250    // RMS on the 16-bit scale below which a frame is always quiet
	quietOver    = 2.5    // a frame is quiet below this many times the noise floor
	floorRise    = 0.01   // the noise floor drops to a quieter frame at once and rises this share of the way per quiet frame
	floorRiseOn  = 0.0005 // and this much per loud one: long steady talk stays talk, a room that got louder is learnt in seconds
	speechFrames = 3      // loud frames in a row that are talking, not a click or a blip of noise
	floorStart   = 500    // the most the first frame sets the noise floor to, as someone may talk at once
	maxPromptLen = 200
	wholeKeeps   = 85 // percent of the settled text's letters the whole-recording pass must have to replace it
)

// Transcriber writes a clip out, with the settled tail as the prompt. A live call may be dropped when the speech server
// is busy.
type Transcriber func(ctx context.Context, wav []byte, prompt string, live bool) (string, error)

// LiveUpdate is what the person sees while talking: settled text, which never changes, and the open part's text,
// which may. Problem says the speech server isn't answering, while the sound waits to be written out.
type LiveUpdate struct {
	Settled, Live string
	Problem       bool
}

// LiveResult is a recording's final text: the whole-recording pass when it worked, else the settled pieces.
// Unwritten is sound at the end that couldn't be written out.
type LiveResult struct {
	Text      string
	Whole     bool
	Unwritten bool
}

// Live is one recording: Add feeds it sound, a worker of its own calls the speech server, Finish settles the rest.
type Live struct {
	transcribe Transcriber
	update     func(LiveUpdate)
	ctx        context.Context
	cancel     context.CancelFunc
	wake       chan struct{}
	done       chan struct{}

	mu        sync.Mutex
	stopped   bool
	open      []byte // the sound since the last settled point
	openStart int64  // where open starts in the recording, in bytes
	total     int64
	whole     []byte // the whole recording while it is WholeMax or less
	wholeGone bool
	cuts      []int64
	settled   string
	pieces    int // settles that worked
	live      string
	problem   bool
	liveAt    int64 // total when the last live call started

	// loudness, frame by frame
	analysed  int64
	floor     float64 // the room's own level, which starts at the first frame's, up to floorStart
	loudRun   int
	lastLoud  int64     // the end of the last loud frame, 0 before one
	quietFrom int64     // where the current run of quiet frames started, -1 while loud
	cutFrom   int64     // the last cut, where the next pause or 25 s cap counts from
	loudSince bool      // a loud frame since cutFrom
	levels    []float64 // each frame's RMS since cutFrom

	result LiveResult
}

// NewLive starts a recording's worker. update is called from it after each change.
func NewLive(ctx context.Context, transcribe Transcriber, update func(LiveUpdate)) *Live {
	l := &Live{
		transcribe: transcribe, update: update, wake: make(chan struct{}, 1), done: make(chan struct{}),
		quietFrom: -1,
	}
	l.ctx, l.cancel = context.WithCancel(ctx)
	go l.run()
	return l
}

// Add takes a piece of 16 kHz mono 16-bit sound, of an even length.
func (l *Live) Add(pcm []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return
	}
	l.open = append(l.open, pcm...)
	l.total += int64(len(pcm))
	if l.total > bytesOf(WholeMax) {
		l.whole, l.wholeGone = nil, true
	} else if !l.wholeGone {
		l.whole = append(l.whole, pcm...)
	}
	l.analyse()
	l.signal()
}

// Length is how much sound the recording has.
func (l *Live) Length() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return durationOf(l.total)
}

// QuietFor is how long the recording has been quiet: since its start when nothing was loud yet.
func (l *Live) QuietFor() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return durationOf(l.analysed - l.lastLoud)
}

// Finish takes no more sound, settles the open part, writes out the whole recording when it is short enough, and
// answers the final text. It waits for calls in progress; ctx ending gives up on them.
func (l *Live) Finish(ctx context.Context) LiveResult {
	l.mu.Lock()
	if !l.stopped {
		l.stopped = true
		if l.loudSince || len(l.cuts) == 0 && l.openStart < l.cutFrom { // words since the last cut, or a failed settle's
			l.cuts = append(l.cuts, l.total)
		}
	}
	l.mu.Unlock()
	l.signal()
	select {
	case <-l.done:
	case <-ctx.Done():
		l.cancel()
		<-l.done
	}
	return l.result
}

// Cancel gives up on the recording's calls without waiting: Finish then answers at once with the text so far.
func (l *Live) Cancel() { l.cancel() }

// Abort drops the recording without another call, as when the person went away.
func (l *Live) Abort() {
	l.mu.Lock()
	l.stopped = true
	l.mu.Unlock()
	l.cancel()
	<-l.done
}

func (l *Live) signal() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// analyse measures each whole new frame and marks cuts: at the middle of a pause, or at the quietest moment of the last
// cutWindow when the part since the last cut reaches maxOpen.
func (l *Live) analyse() {
	for l.analysed+frameBytes <= l.total {
		at := l.analysed - l.openStart
		level := rms(l.open[at : at+frameBytes])
		if l.analysed == 0 {
			l.floor = min(level, floorStart)
		}
		l.analysed += frameBytes
		l.levels = append(l.levels, level)
		quiet := level < max(quietFloor, quietOver*l.floor)
		if level < l.floor {
			l.floor = level
		} else if quiet {
			l.floor += (level - l.floor) * floorRise
		} else {
			l.floor += (level - l.floor) * floorRiseOn
		}
		if quiet {
			l.loudRun = 0
			if l.quietFrom < 0 {
				l.quietFrom = l.analysed - frameBytes
			}
		} else if l.loudRun++; l.loudRun >= speechFrames {
			l.lastLoud, l.loudSince, l.quietFrom = l.analysed, true, -1
		}
		switch {
		case l.loudSince && l.quietFrom >= 0 && l.analysed-l.quietFrom >= bytesOf(pauseLength):
			l.cut(l.quietFrom + bytesOf(pauseLength)/2/frameBytes*frameBytes)
		case l.loudSince && l.analysed-l.cutFrom >= bytesOf(maxOpen):
			window := int(bytesOf(cutWindow) / frameBytes)
			from := len(l.levels) - window
			quietest := from
			for i := from; i < len(l.levels); i++ {
				if l.levels[i] < l.levels[quietest] {
					quietest = i
				}
			}
			l.cut(l.cutFrom + int64(quietest)*frameBytes)
		case !l.loudSince && len(l.cuts) == 0 && l.openStart == l.cutFrom && l.analysed-int64(l.loudRun)*frameBytes-l.openStart > bytesOf(leadIn):
			l.drop(l.analysed - int64(l.loudRun)*frameBytes - bytesOf(leadIn)) // nothing said yet: only the moment before the first word is kept
		}
	}
}

// cut marks a settling point at pos, inside the analysed sound.
func (l *Live) cut(pos int64) {
	l.cuts = append(l.cuts, pos)
	frames := int((pos - l.cutFrom) / frameBytes)
	l.levels = slices.Clone(l.levels[min(frames, len(l.levels)):])
	l.cutFrom = pos
	l.loudSince = l.lastLoud > pos
}

// drop lets go of the open part's sound before pos.
func (l *Live) drop(pos int64) {
	l.open = slices.Clone(l.open[pos-l.openStart:])
	frames := int((pos - l.cutFrom) / frameBytes)
	l.levels = slices.Clone(l.levels[min(max(frames, 0), len(l.levels)):])
	l.openStart, l.cutFrom = pos, pos
}

func (l *Live) run() {
	defer close(l.done)
	for {
		job := l.next()
		if job == nil {
			break
		}
		job()
	}
	l.mu.Lock()
	whole := l.whole
	l.result = LiveResult{Text: l.settled, Unwritten: l.lastLoud > l.openStart}
	if l.lastLoud == 0 || l.pieces == 1 && !l.result.Unwritten {
		whole = nil // nothing was said, which a speech server may answer with words it imagined, or one piece already has it all
	}
	l.open, l.whole = nil, nil
	l.mu.Unlock()
	if whole == nil || l.ctx.Err() != nil {
		return
	}
	// a speech server may drop words from a long clip, most of all repeated ones: then the pieces are better
	if text, err := l.transcribe(l.ctx, WAV(whole), "", false); err == nil && text != "" && letters(text)*100 >= letters(l.result.Text)*wholeKeeps {
		l.result = LiveResult{Text: text, Whole: true}
	}
}

// next is the worker's next call: a settle first, else a live one when due. It waits for one, and answers nil once
// the recording stopped and nothing is left to settle, or it was dropped.
func (l *Live) next() func() {
	for {
		l.mu.Lock()
		switch {
		case l.ctx.Err() != nil:
			l.mu.Unlock()
			return nil
		case len(l.cuts) > 0:
			cut := l.cuts[0]
			wav, prompt := WAV(l.open[:cut-l.openStart]), tail(l.settled)
			l.mu.Unlock()
			return func() { l.settle(cut, wav, prompt) }
		case l.stopped:
			l.mu.Unlock()
			return nil
		case l.liveDue():
			l.liveAt = l.total
			start, wav, prompt := l.openStart, WAV(l.open), tail(l.settled)
			l.mu.Unlock()
			return func() { l.liveCall(start, wav, prompt) }
		}
		l.mu.Unlock()
		select {
		case <-l.wake:
		case <-l.ctx.Done():
		}
	}
}

// liveDue reports whether a live call is due: words not yet settled, at least half a second of new sound, and not
// halfway into a pause, where the settle the pause brings would wait behind it. The lock is held.
func (l *Live) liveDue() bool {
	inPause := l.quietFrom >= 0 && l.analysed-l.quietFrom >= bytesOf(pauseLength/2)
	return l.lastLoud > l.openStart && !inPause && l.total-l.liveAt >= bytesOf(liveEvery)
}

// settle writes out the open part up to cut, trying twice. When both fail the cut is forgotten and its sound stays
// open, for the next cut to settle with it.
func (l *Live) settle(cut int64, wav []byte, prompt string) {
	text, err := l.transcribe(l.ctx, wav, prompt, false)
	if err != nil && l.ctx.Err() == nil {
		text, err = l.transcribe(l.ctx, wav, prompt, false)
	}
	l.mu.Lock()
	l.cuts = l.cuts[1:]
	if err != nil {
		l.problem = l.ctx.Err() == nil
		if l.stopped && len(l.cuts) == 0 && cut < l.total {
			l.cuts = append(l.cuts, l.total) // its last try is at stop
		}
	} else {
		l.settled = joinText(l.settled, text)
		l.pieces++
		l.open = slices.Clone(l.open[cut-l.openStart:])
		l.openStart, l.live, l.problem = cut, "", false
	}
	u := LiveUpdate{Settled: l.settled, Live: l.live, Problem: l.problem}
	l.mu.Unlock()
	if l.ctx.Err() == nil {
		l.update(u)
	}
}

func (l *Live) liveCall(start int64, wav []byte, prompt string) {
	text, err := l.transcribe(l.ctx, wav, prompt, true)
	if err != nil {
		return // the next live call or settle covers it
	}
	l.mu.Lock()
	if l.openStart != start {
		l.mu.Unlock()
		return
	}
	l.live = text
	u := LiveUpdate{Settled: l.settled, Live: l.live, Problem: l.problem}
	l.mu.Unlock()
	if l.ctx.Err() == nil {
		l.update(u)
	}
}

// letters counts letters and digits, which a whole-recording pass keeps while it changes punctuation and capitals.
func letters(s string) int {
	n := 0
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			n++
		}
	}
	return n
}

func joinText(a, b string) string {
	if b = strings.TrimSpace(b); a == "" || b == "" {
		return a + b
	}
	return a + " " + b
}

// tail is the last sentence or two of the settled text, the prompt that carries a word split across a cut.
func tail(settled string) string {
	if len(settled) <= maxPromptLen {
		return settled
	}
	t := settled[len(settled)-maxPromptLen:]
	for i, r := range t {
		if i > 0 && unicode.IsSpace(r) && strings.ContainsAny(t[i-1:i], ".?!") {
			if rest := strings.TrimSpace(t[i:]); rest != "" {
				return rest
			}
		}
	}
	if i := strings.IndexFunc(t, unicode.IsSpace); i >= 0 {
		t = t[i:]
	}
	return strings.TrimSpace(t)
}

// sample reads the 16-bit signed sample at the start of b.
func sample(b []byte) int {
	s := int(binary.LittleEndian.Uint16(b))
	if s >= 1<<15 {
		s -= 1 << 16
	}
	return s
}

func rms(frame []byte) float64 {
	var sum float64
	for i := 0; i+1 < len(frame); i += 2 {
		v := float64(sample(frame[i:]))
		sum += v * v
	}
	return math.Sqrt(sum / float64(len(frame)/2))
}

func bytesOf(d time.Duration) int64 { return int64(d) * BytesPerSecond / int64(time.Second) &^ 1 }

func durationOf(bytes int64) time.Duration {
	return time.Duration(bytes) * time.Second / BytesPerSecond
}
