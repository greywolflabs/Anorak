// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/speech"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	repo_router "gitea.dev/routers/web/repo"
	anorak_service "gitea.dev/services/anorak"

	gitea_ws "github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Spoken words are runs of one sample value, 2000 + 10 × the word's number; quiet is zeros. The fake speech server
// hears each run as its word, so a word cut in two would come out twice.
func voiceWords(from, to int) []byte {
	var b []byte
	for n := from; n <= to; n++ {
		w := make([]byte, speech.BytesPerSecond*4/10)
		for i := 0; i < len(w); i += 2 {
			binary.LittleEndian.PutUint16(w[i:], uint16(2000+10*n)) //nolint:gosec // word samples are 2000 to about 3000
		}
		b = append(append(b, w...), make([]byte, speech.BytesPerSecond/5)...)
	}
	return b
}

func voiceHeard(from, to int) string {
	var w []string
	for n := from; n <= to; n++ {
		w = append(w, fmt.Sprintf("w%d", n))
	}
	return strings.Join(w, " ")
}

// fakeHearing is a whisper.cpp server. It fails every call while fail is set, and clips longer than failLonger when
// that is set; while block is set it answers only when the caller gives up, counting those in cancelled.
type fakeHearing struct {
	*httptest.Server
	calls, cancelled atomic.Int32
	fail, block      atomic.Bool
	failLonger       atomic.Int64
}

func newFakeHearing(t *testing.T) *fakeHearing {
	f := &fakeHearing{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/inference" {
			http.NotFound(w, r)
			return
		}
		f.calls.Add(1)
		file, _, err := r.FormFile("file")
		if !assert.NoError(t, err) {
			return
		}
		wav, _ := io.ReadAll(io.LimitReader(file, 20*1024*1024))
		pcm := wav[44:]
		longer := time.Duration(f.failLonger.Load())
		switch {
		case f.block.Load():
			<-r.Context().Done()
			f.cancelled.Add(1)
			return
		case f.fail.Load() || longer > 0 && time.Duration(len(pcm))*time.Second/speech.BytesPerSecond > longer:
			http.Error(w, `{"error":"down"}`, http.StatusInternalServerError)
			return
		}
		var out []string
		last := 0
		for i := 0; i+1 < len(pcm); i += 2 {
			v := int(binary.LittleEndian.Uint16(pcm[i:])) // the words' samples are all positive
			if v != 0 && v != last {
				out = append(out, fmt.Sprintf("w%d", (v-2000)/10))
			}
			last = v
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"text": strings.Join(out, " ")})
	}))
	t.Cleanup(f.Close)
	return f
}

type voiceMessage struct {
	Type    string `json:"type"`
	Settled string `json:"settled"`
	Live    string `json:"live"`
	Problem string `json:"problem"`
	Text    string `json:"text"`
	Message string `json:"message"`
	Reason  string `json:"reason"`
	Whole   bool   `json:"whole"`
	Works   bool   `json:"works"`
}

// TestAnorakVoiceTypingLive: words while you talk over the voice socket.
// The engine's own cases (pauses, retries, the whole pass) are modules/anorak/speech's tests.
func TestAnorakVoiceTypingLive(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.VoiceTyping)))
		t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.VoiceTyping))) })
		limits := anorak_service.VoiceTypingLimits
		anorak_service.VoiceTypingLimits.PaceCheck = false // sound is fed as fast as it goes; the check has its own test
		t.Cleanup(func() { anorak_service.VoiceTypingLimits = limits })

		hearing, other := newFakeHearing(t), newFakeHearing(t)
		save := func(t *testing.T, on bool) {
			require.NoError(t, anorak_service.SaveVoiceTyping(ctx, &anorak_service.VoiceTypingChange{Enabled: &on, Address: &hearing.URL}))
		}
		save(t, true)
		appURL, err := url.Parse(setting.AppURL)
		require.NoError(t, err)
		origin := appURL.Scheme + "://" + appURL.Host

		dial := func(t *testing.T, s *TestSession, from string) (*gitea_ws.Conn, int, error) {
			header := http.Header{"Origin": {from}}
			c := s.GetRawCookie(setting.SessionConfig.CookieName)
			header.Set("Cookie", c.Name+"="+c.Value)
			conn, res, err := gitea_ws.Dial(ctx, "ws://"+u.Host+"/-/agents/voice", &gitea_ws.DialOptions{HTTPHeader: header})
			status := 0
			if res != nil {
				status = res.StatusCode
				if res.Body != nil {
					_ = res.Body.Close()
				}
			}
			if conn != nil {
				conn.SetReadLimit(-1)
				t.Cleanup(func() { _ = conn.CloseNow() })
			}
			return conn, status, err
		}
		read := func(t *testing.T, c *gitea_ws.Conn) voiceMessage {
			t.Helper()
			rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			_, b, err := c.Read(rctx)
			require.NoError(t, err)
			var m voiceMessage
			require.NoError(t, json.Unmarshal(b, &m))
			return m
		}
		// until reads up to the first message that matches, checking settled text only grows on the way
		until := func(t *testing.T, c *gitea_ws.Conn, match func(voiceMessage) bool) (voiceMessage, []voiceMessage) {
			t.Helper()
			var updates []voiceMessage
			for {
				m := read(t, c)
				if match(m) {
					return m, updates
				}
				require.Equal(t, "update", m.Type, "%+v", m)
				if len(updates) > 0 {
					require.True(t, strings.HasPrefix(m.Settled, updates[len(updates)-1].Settled), "settled text changed")
				}
				updates = append(updates, m)
			}
		}
		ended := func(m voiceMessage) bool { return m.Type == "finished" || m.Type == "error" }
		end := func(t *testing.T, c *gitea_ws.Conn) voiceMessage {
			t.Helper()
			m, _ := until(t, c, ended)
			return m
		}
		write := func(t *testing.T, c *gitea_ws.Conn, v any) {
			t.Helper()
			b, err := json.Marshal(v)
			require.NoError(t, err)
			require.NoError(t, c.Write(ctx, gitea_ws.MessageText, b))
		}
		sound := func(t *testing.T, c *gitea_ws.Conn, pcm []byte) {
			t.Helper()
			for len(pcm) > 0 {
				n := min(len(pcm), 32*1024)
				require.NoError(t, c.Write(ctx, gitea_ws.MessageBinary, pcm[:n]))
				pcm = pcm[n:]
			}
		}
		begin := func(t *testing.T, s *TestSession, start map[string]any) *gitea_ws.Conn {
			t.Helper()
			c, _, err := dial(t, s, origin)
			require.NoError(t, err)
			write(t, c, start)
			require.Equal(t, "ready", read(t, c).Type)
			return c
		}
		refused := func(t *testing.T, s *TestSession, start map[string]any) voiceMessage {
			t.Helper()
			c, _, err := dial(t, s, origin)
			require.NoError(t, err)
			write(t, c, start)
			m := read(t, c)
			require.Equal(t, "error", m.Type)
			return m
		}
		prompt := map[string]any{"type": "start", "use": "prompt"}
		stop := map[string]string{"type": "stop"}
		pause := make([]byte, speech.BytesPerSecond)

		t.Run("words while talking, each once across the 25 s cut", func(t *testing.T) {
			logs, stopLogs := test.NewLogCheckerAt(log.DEFAULT, log.TRACE)
			defer stopLogs()
			logs.Filter("w17", "w42")

			c := begin(t, loginUser(t, "user2"), prompt)
			sound(t, c, voiceWords(1, 3))
			m, _ := until(t, c, func(m voiceMessage) bool { return m.Live != "" })
			assert.Equal(t, voiceHeard(1, 3), m.Live, "live words before any pause")
			sound(t, c, voiceWords(4, 60)) // 34 s more, without a pause
			write(t, c, stop)
			m, updates := until(t, c, ended)
			assert.Equal(t, voiceMessage{Type: "finished", Text: voiceHeard(1, 60), Whole: true}, m)
			require.NotEmpty(t, updates)
			assert.Equal(t, voiceHeard(1, 60), updates[len(updates)-1].Settled)

			filtered, _ := logs.Check(100 * time.Millisecond)
			assert.Equal(t, []bool{false, false}, filtered, "no words in the log")
		})

		t.Run("the speech server failing", func(t *testing.T) {
			s := loginUser(t, "user2")
			hearing.fail.Store(true)
			c := begin(t, s, prompt)
			sound(t, c, append(voiceWords(1, 2), pause...))
			m, _ := until(t, c, func(m voiceMessage) bool { return m.Problem != "" }) // live calls skipped, the settle tried twice
			assert.Empty(t, m.Settled)
			hearing.fail.Store(false)
			sound(t, c, append(voiceWords(3, 4), pause...))
			m, _ = until(t, c, func(m voiceMessage) bool { return m.Settled != "" })
			assert.Equal(t, voiceHeard(1, 4), m.Settled, "the failed part settled with the next")
			assert.Empty(t, m.Problem)
			write(t, c, stop)
			assert.Equal(t, voiceMessage{Type: "finished", Text: voiceHeard(1, 4)}, end(t, c), "one piece, not written out again")

			hearing.failLonger.Store(int64(4 * time.Second)) // the whole-recording pass fails, the pieces stay
			defer hearing.failLonger.Store(0)
			c = begin(t, s, prompt)
			sound(t, c, append(append(append(voiceWords(1, 3), pause...), voiceWords(4, 6)...), pause...))
			sound(t, c, voiceWords(7, 8))
			write(t, c, stop)
			assert.Equal(t, voiceMessage{Type: "finished", Text: voiceHeard(1, 8)}, end(t, c))
		})

		t.Run("leaving during a call cancels it", func(t *testing.T) {
			hearing.block.Store(true)
			defer hearing.block.Store(false)
			cancelled, calls := hearing.cancelled.Load(), hearing.calls.Load()
			c := begin(t, loginUser(t, "user2"), prompt)
			sound(t, c, voiceWords(1, 3))
			require.Eventually(t, func() bool { return hearing.calls.Load() > calls }, 5*time.Second, 10*time.Millisecond)
			_ = c.CloseNow()
			require.Eventually(t, func() bool { return hearing.cancelled.Load() > cancelled }, 5*time.Second, 10*time.Millisecond)

			cancelled, calls = hearing.cancelled.Load(), hearing.calls.Load() // and after stop, while the last words are written
			c = begin(t, loginUser(t, "user2"), prompt)
			sound(t, c, voiceWords(1, 3))
			write(t, c, stop)
			require.Eventually(t, func() bool { return hearing.calls.Load() > calls }, 5*time.Second, 10*time.Millisecond)
			_ = c.CloseNow()
			require.Eventually(t, func() bool { return hearing.cancelled.Load() > cancelled }, 5*time.Second, 10*time.Millisecond)
		})

		t.Run("switching off ends an admin's own recording, not their test", func(t *testing.T) {
			defer test.MockVariableValue(&repo_router.AgentsLiveCheckInterval, 200*time.Millisecond)()
			s := loginUser(t, "user1")
			own := begin(t, s, prompt)
			save(t, false)
			defer save(t, true)
			_, _, err := own.Read(ctx)
			assert.Equal(t, gitea_ws.StatusCode(4404), gitea_ws.CloseStatus(err))
			trial := begin(t, s, map[string]any{"type": "start", "use": "test"})
			sound(t, trial, voiceWords(1, 1))
			time.Sleep(500 * time.Millisecond) // the switch is checked again meanwhile
			write(t, trial, stop)
			assert.Equal(t, "finished", end(t, trial).Type)
		})

		t.Run("off refuses the socket", func(t *testing.T) {
			save(t, false)
			defer save(t, true)
			c, _, err := dial(t, loginUser(t, "user2"), origin)
			require.NoError(t, err)
			_, _, err = c.Read(ctx)
			assert.Equal(t, gitea_ws.StatusCode(4404), gitea_ws.CloseStatus(err))
		})

		t.Run("works with agents off", func(t *testing.T) {
			require.NoError(t, anorak_model.SetAgentsEnabled(ctx, false))
			defer func() { require.NoError(t, anorak_model.SetAgentsEnabled(ctx, true)) }()
			c := begin(t, loginUser(t, "user2"), prompt)
			sound(t, c, voiceWords(1, 1))
			write(t, c, stop)
			assert.Equal(t, voiceHeard(1, 1), end(t, c).Text)
		})

		t.Run("another origin is refused", func(t *testing.T) {
			_, status, err := dial(t, loginUser(t, "user2"), "https://elsewhere.example")
			require.Error(t, err)
			assert.Equal(t, http.StatusForbidden, status)
		})

		t.Run("another recording stops the one before", func(t *testing.T) {
			s := loginUser(t, "user4")
			first := begin(t, s, prompt)
			sound(t, first, voiceWords(1, 2))
			second := begin(t, s, prompt)
			m := end(t, first)
			assert.Equal(t, voiceMessage{
				Type: "error", Reason: "replaced", Text: voiceHeard(1, 2),
				Message: "Stopped, as you started voice typing somewhere else. What was heard is kept.",
			}, m, "the first keeps its words")

			sound(t, second, voiceWords(3, 3))
			third := begin(t, s, prompt) // one after another: each ends, none is left holding a place
			assert.Equal(t, "replaced", end(t, second).Reason)
			sound(t, third, voiceWords(4, 4))
			write(t, third, stop)
			assert.Equal(t, voiceHeard(4, 4), end(t, third).Text)
		})

		t.Run("busy", func(t *testing.T) {
			sec := setting.CfgProvider.Section("anorak.voice_typing")
			sec.Key("MAX_RECORDINGS").SetValue("1")
			require.NoError(t, anorak_service.LoadVoiceTypingINI())
			defer func() {
				sec.DeleteKey("MAX_RECORDINGS")
				require.NoError(t, anorak_service.LoadVoiceTypingINI())
			}()
			first := begin(t, loginUser(t, "user5"), prompt)
			m := refused(t, loginUser(t, "user8"), prompt)
			assert.Equal(t, voiceMessage{Type: "error", Reason: "busy", Message: "Voice typing is busy, try again in a moment."}, m)
			write(t, first, stop)
			end(t, first)
			begin(t, loginUser(t, "user8"), prompt) // the place is free again
		})

		t.Run("limits end it and keep the words", func(t *testing.T) {
			anorak_service.VoiceTypingLimits.Length = 4 * time.Second
			anorak_service.VoiceTypingLimits.Quiet = 2 * time.Second
			anorak_service.VoiceTypingLimits.NoSound = time.Second
			defer func() { anorak_service.VoiceTypingLimits = limits; anorak_service.VoiceTypingLimits.PaceCheck = false }()
			s := loginUser(t, "user10")

			c := begin(t, s, prompt)
			sound(t, c, voiceWords(1, 8)) // 4.8 s
			m := end(t, c)
			assert.Equal(t, "too_long", m.Reason)
			assert.True(t, strings.HasPrefix(m.Text, voiceHeard(1, 6)), m.Text)

			c = begin(t, s, prompt)
			sound(t, c, append(voiceWords(1, 1), make([]byte, 3*speech.BytesPerSecond)...))
			assert.Equal(t, voiceMessage{
				Type: "error", Reason: "quiet", Text: voiceHeard(1, 1),
				Message: "Stopped after a minute without talking. What was heard is kept.",
			}, end(t, c))

			c = begin(t, s, prompt)
			sound(t, c, voiceWords(1, 1)) // then nothing arrives
			m = end(t, c)
			assert.Equal(t, "no_sound", m.Reason)
			assert.Equal(t, voiceHeard(1, 1), m.Text)
		})

		t.Run("30 minutes an hour", func(t *testing.T) {
			anorak_service.VoiceTypingLimits.Hour = 3 * time.Second
			defer func() { anorak_service.VoiceTypingLimits.Hour = limits.Hour }()
			s := loginUser(t, "user11")
			c := begin(t, s, prompt)
			sound(t, c, voiceWords(1, 6))
			m := end(t, c)
			assert.Equal(t, "hour", m.Reason)
			assert.NotEmpty(t, m.Text)
			assert.Equal(t, "hour_used", refused(t, s, prompt).Reason)
		})

		t.Run("broken messages", func(t *testing.T) {
			s := loginUser(t, "user12")
			for name, send := range map[string]func(c *gitea_ws.Conn){
				"odd piece": func(c *gitea_ws.Conn) { require.NoError(t, c.Write(ctx, gitea_ws.MessageBinary, []byte{1, 2, 3})) },
				"piece too big": func(c *gitea_ws.Conn) {
					require.NoError(t, c.Write(ctx, gitea_ws.MessageBinary, make([]byte, 64*1024+2)))
				},
				"big control": func(c *gitea_ws.Conn) {
					require.NoError(t, c.Write(ctx, gitea_ws.MessageText, []byte(`{"type":"stop","x":"`+strings.Repeat("x", 5000)+`"}`)))
				},
			} {
				c := begin(t, s, prompt)
				sound(t, c, voiceWords(1, 1))
				send(c)
				m := end(t, c)
				assert.Equal(t, "bad_message", m.Reason, name)
				assert.Equal(t, voiceHeard(1, 1), m.Text, name)
			}
			c, _, err := dial(t, s, origin)
			require.NoError(t, err)
			write(t, c, stop)
			assert.Equal(t, "bad_message", read(t, c).Reason, "start comes first")
		})

		t.Run("too fast", func(t *testing.T) {
			anorak_service.VoiceTypingLimits.PaceCheck = true
			defer func() { anorak_service.VoiceTypingLimits.PaceCheck = false }()
			c := begin(t, loginUser(t, "user13"), prompt)
			sound(t, c, voiceWords(1, 8)) // 4.8 s at once: more than 3 s ahead of the clock
			assert.Equal(t, "too_fast", end(t, c).Reason)
		})

		t.Run("Test with my voice", func(t *testing.T) {
			save(t, false)
			defer save(t, true)
			form := map[string]any{"type": "start", "use": "test", "form": map[string]any{"address": other.URL}}
			before := other.calls.Load()
			c := begin(t, loginUser(t, "user1"), form) // an admin, while voice typing is off, with the address typed
			sound(t, c, voiceWords(1, 4))
			write(t, c, stop)
			m := end(t, c)
			assert.True(t, m.Works)
			assert.Contains(t, m.Message, "Works. Heard “"+voiceHeard(1, 4)+"”")
			assert.Contains(t, m.Message, "whisper.cpp")
			assert.Greater(t, other.calls.Load(), before)

			other.fail.Store(true)
			c = begin(t, loginUser(t, "user1"), form)
			sound(t, c, append(voiceWords(1, 1), pause...))
			write(t, c, stop)
			m = end(t, c)
			other.fail.Store(false)
			assert.False(t, m.Works)
			assert.Equal(t, "The speech server answered with an error (500): down", m.Message)

			save(t, true)
			before = other.calls.Load()
			person := loginUser(t, "user2") // not an admin: a test or a form is refused, and the address never called
			assert.Equal(t, "bad_message", refused(t, person, form).Reason)
			assert.Equal(t, "bad_message", refused(t, person, map[string]any{"type": "start", "use": "prompt", "form": map[string]any{"address": other.URL}}).Reason)
			assert.Equal(t, before, other.calls.Load())
		})
	})
}
