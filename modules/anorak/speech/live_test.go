// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package speech

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func putSample(b []byte, v int) {
	binary.LittleEndian.PutUint16(b, uint16(int16(v))) //nolint:gosec // test samples are within ±2^15
}

// Spoken words are runs of one sample value, 2000 + 10 × the word's number; quiet is zeros.
func word(n int, d time.Duration) []byte {
	b := make([]byte, bytesOf(d))
	for i := 0; i < len(b); i += 2 {
		putSample(b[i:], 2000+10*n)
	}
	return b
}

func quiet(d time.Duration) []byte { return make([]byte, bytesOf(d)) }

// noise is a room's hum: random samples up to ±520, about 300 RMS, which the speech server doesn't hear as words.
func noise(d time.Duration) []byte {
	b := make([]byte, bytesOf(d))
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // a fixed seed, so the hum is the same every run
	for i := 0; i < len(b); i += 2 {
		putSample(b[i:], r.IntN(1041)-520)
	}
	return b
}

// talk is the words from..to, each 0.4 s with 0.2 s between them: no pause long enough to settle at.
func talk(from, to int) []byte {
	var b []byte
	for n := from; n <= to; n++ {
		b = append(append(b, word(n, 400*time.Millisecond)...), quiet(200*time.Millisecond)...)
	}
	return b
}

func words(from, to int) string {
	var w []string
	for n := from; n <= to; n++ {
		w = append(w, fmt.Sprintf("w%d", n))
	}
	return strings.Join(w, " ")
}

// hear is a speech server that hears each run of one value, however short: a word cut in two comes out twice.
func hear(wav []byte) string {
	pcm := wav[44:]
	var out []string
	last := 0
	for i := 0; i+1 < len(pcm); i += 2 {
		v := sample(pcm[i:])
		if v < 600 {
			v = 0
		}
		if v != 0 && v != last {
			out = append(out, fmt.Sprintf("w%d", (v-2000)/10))
		}
		last = v
	}
	return strings.Join(out, " ")
}

type fakeCalls struct {
	mu      sync.Mutex
	fail    func(live bool, n int) bool      // the nth call of its kind fails
	answer  func(n int, heard string) string // the nth settle or whole call's answer
	live    int
	settles int
	prompts []string
	lengths []time.Duration // of each settle and whole call
}

func (f *fakeCalls) transcribe(_ context.Context, wav []byte, prompt string, live bool) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.settles
	if live {
		n = f.live
		f.live++
	} else {
		f.settles++
		f.prompts = append(f.prompts, prompt)
		f.lengths = append(f.lengths, durationOf(int64(len(wav)-44)))
	}
	if f.fail != nil && f.fail(live, n) {
		return "", errors.New("down")
	}
	if f.answer != nil && !live {
		return f.answer(n, hear(wav)), nil
	}
	return hear(wav), nil
}

func record(t *testing.T, f *fakeCalls, sound ...[]byte) (LiveResult, []LiveUpdate) {
	var mu sync.Mutex
	var updates []LiveUpdate
	l := NewLive(t.Context(), f.transcribe, func(u LiveUpdate) {
		mu.Lock()
		updates = append(updates, u)
		mu.Unlock()
	})
	for _, s := range sound {
		for len(s) > 0 {
			n := min(len(s), 3200)
			l.Add(s[:n])
			s = s[n:]
		}
	}
	res := l.Finish(t.Context())
	mu.Lock()
	defer mu.Unlock()
	for i := 1; i < len(updates); i++ {
		require.True(t, strings.HasPrefix(updates[i].Settled, updates[i-1].Settled), "settled text changed: %q then %q", updates[i-1].Settled, updates[i].Settled)
	}
	return res, updates
}

func TestLiveSettlesAtPauses(t *testing.T) {
	f := &fakeCalls{}
	res, updates := record(t, f, quiet(5*time.Second), talk(1, 3), quiet(time.Second), talk(4, 5))
	assert.Equal(t, LiveResult{Text: words(1, 5), Whole: true}, res)
	assert.Equal(t, words(1, 5), updates[len(updates)-1].Settled)
	assert.Equal(t, []string{"", words(1, 3), ""}, f.prompts) // the second settle has the first as its prompt; the whole pass none
	assert.Equal(t, 2200*time.Millisecond, f.lengths[0], "only the moment before the first word, the words and half the pause")
}

func TestLiveNoisyRoom(t *testing.T) {
	f := &fakeCalls{}
	talkOver := func(from, to int) []byte { // the room's hum between the words too
		var b []byte
		for n := from; n <= to; n++ {
			b = append(append(b, word(n, 400*time.Millisecond)...), noise(200*time.Millisecond)...)
		}
		return b
	}
	res, updates := record(t, f, noise(3*time.Second), talkOver(1, 3), noise(time.Second), talkOver(4, 5), noise(time.Second))
	assert.Equal(t, LiveResult{Text: words(1, 5), Whole: true}, res)
	assert.Equal(t, words(1, 5), updates[len(updates)-1].Settled)
	assert.Len(t, f.lengths, 3, "settled at both pauses, then the whole pass")
}

func TestLiveLongSteadyWord(t *testing.T) {
	f := &fakeCalls{}
	res, _ := record(t, f, word(1, 6*time.Second), quiet(time.Second))
	assert.Equal(t, LiveResult{Text: words(1, 1)}, res, "a word held for 6 s is still talk")
	assert.Len(t, f.lengths, 1, "one piece, not written out again as a whole")
}

func TestLiveNotInAPause(t *testing.T) {
	l := &Live{quietFrom: -1, wake: make(chan struct{}, 1)}
	l.Add(append(word(1, 2*time.Second), quiet(200*time.Millisecond)...))
	assert.True(t, l.liveDue(), "a gap between words")
	l.Add(quiet(200 * time.Millisecond))
	assert.False(t, l.liveDue(), "a pause may be about to settle")
	l.Add(word(2, 100*time.Millisecond))
	assert.True(t, l.liveDue())
}

func TestLiveWholePassLosingWords(t *testing.T) {
	f := &fakeCalls{answer: func(n int, heard string) string {
		if n == 2 {
			return "W1, w2." // the whole pass dropped words
		}
		return heard
	}}
	res, _ := record(t, f, talk(1, 3), quiet(time.Second), talk(4, 5))
	assert.Equal(t, LiveResult{Text: words(1, 5)}, res)

	f = &fakeCalls{answer: func(n int, heard string) string {
		if n == 2 {
			return "W1, w2, w3. W4, w5!" // punctuation and capitals only
		}
		return heard
	}}
	res, _ = record(t, f, talk(1, 3), quiet(time.Second), talk(4, 5))
	assert.Equal(t, LiveResult{Text: "W1, w2, w3. W4, w5!", Whole: true}, res)
}

func TestLiveCutsLongTalkOnce(t *testing.T) {
	f := &fakeCalls{fail: func(live bool, n int) bool { return !live && n == 2 }} // the whole pass fails: the pieces stay
	res, updates := record(t, f, talk(1, 60))                                     // 36 s with no pause
	assert.Equal(t, LiveResult{Text: words(1, 60)}, res, "each word once, none lost at the 25 s cut")
	assert.Equal(t, words(1, 60), updates[len(updates)-1].Settled)
	assert.LessOrEqual(t, f.lengths[0], maxOpen)
	assert.Greater(t, f.lengths[0], maxOpen-cutWindow)
}

func TestLiveUpdatesWhileTalking(t *testing.T) {
	f := &fakeCalls{}
	got := make(chan LiveUpdate, 100)
	l := NewLive(t.Context(), f.transcribe, func(u LiveUpdate) { got <- u })
	defer l.Abort()
	l.Add(talk(1, 4))
	select {
	case u := <-got:
		assert.Empty(t, u.Settled)
		assert.Equal(t, words(1, 4), u.Live)
	case <-time.After(5 * time.Second):
		t.Fatal("no live words")
	}
}

func TestLiveFailures(t *testing.T) {
	t.Run("a failed live call is skipped", func(t *testing.T) {
		f := &fakeCalls{fail: func(live bool, _ int) bool { return live }}
		res, _ := record(t, f, talk(1, 4), quiet(time.Second), talk(5, 6))
		assert.Equal(t, LiveResult{Text: words(1, 6), Whole: true}, res)
	})
	t.Run("a failed settle is retried, then kept for the next", func(t *testing.T) {
		f := &fakeCalls{fail: func(live bool, n int) bool { return !live && n < 2 }}
		res, updates := record(t, f, talk(1, 2), quiet(time.Second), talk(3, 4), quiet(time.Second))
		assert.Equal(t, LiveResult{Text: words(1, 4)}, res, "one piece in the end, not written out again")
		var problems []bool
		for _, u := range updates {
			problems = append(problems, u.Problem)
		}
		assert.Equal(t, []bool{true, false}, problems[len(problems)-2:])
		assert.Equal(t, words(1, 4), updates[len(updates)-1].Settled, "the second settle took the first's sound along")
	})
	t.Run("the last words fail", func(t *testing.T) {
		f := &fakeCalls{fail: func(live bool, n int) bool { return !live && n > 0 }}
		res, _ := record(t, f, talk(1, 2), quiet(time.Second), talk(3, 4))
		assert.Equal(t, LiveResult{Text: words(1, 2), Unwritten: true}, res)
	})
}

func TestLiveWholePass(t *testing.T) {
	t.Run("not past two minutes", func(t *testing.T) {
		f := &fakeCalls{}
		var sound [][]byte
		for range 26 { // 26 × 4.8 s
			sound = append(sound, talk(1, 3), quiet(3*time.Second))
		}
		res, _ := record(t, f, sound...)
		assert.False(t, res.Whole)
		assert.Len(t, f.prompts, 26)
	})
	t.Run("nothing said, no call", func(t *testing.T) {
		f := &fakeCalls{}
		res, updates := record(t, f, quiet(10*time.Second))
		assert.Equal(t, LiveResult{}, res)
		assert.Empty(t, updates)
		assert.Empty(t, f.prompts)
	})
}

func TestLiveQuietFor(t *testing.T) {
	l := NewLive(t.Context(), (&fakeCalls{}).transcribe, func(LiveUpdate) {})
	defer l.Abort()
	l.Add(talk(1, 1))
	l.Add(quiet(2 * time.Second))
	assert.Equal(t, 2200*time.Millisecond, l.QuietFor())
	assert.Equal(t, 2600*time.Millisecond, l.Length())
}

func TestTail(t *testing.T) {
	assert.Equal(t, "Short.", tail("Short."))
	long := strings.Repeat("Words go here. ", 20) + "Last one"
	got := tail(long)
	assert.LessOrEqual(t, len(got), maxPromptLen)
	assert.True(t, strings.HasPrefix(got, "Words"))
	assert.True(t, strings.HasSuffix(got, "Last one"))
}
