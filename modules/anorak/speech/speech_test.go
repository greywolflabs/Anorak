// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package speech

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeServer answers like the given kind, recording each call's form.
func fakeServer(t *testing.T, kind, key, text string, forms *[]map[string]string) *httptest.Server {
	path := map[string]string{KindOpenAI: "/v1/audio/transcriptions", KindWhisperCpp: "/inference"}[kind]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models" && kind == KindOpenAI:
			_, _ = io.WriteString(w, `{"data":[{"id":"tts-1"},{"id":"Systran/faster-whisper-small"}]}`)
		case r.URL.Path != path:
			http.NotFound(w, r)
		case key != "" && r.Header.Get("Authorization") != "Bearer "+key:
			http.Error(w, `{"error":{"message":"Incorrect API key provided: `+r.Header.Get("Authorization")+`"}}`, http.StatusUnauthorized)
		default:
			mr, err := r.MultipartReader()
			require.NoError(t, err)
			parsed, err := mr.ReadForm(1024 * 1024)
			require.NoError(t, err)
			form := map[string]string{}
			for k, v := range parsed.Value {
				form[k] = v[0]
			}
			if f := parsed.File["file"]; len(f) == 1 {
				form["file"] = f[0].Header.Get("Content-Type")
			}
			*forms = append(*forms, form)
			_, _ = io.WriteString(w, `{"text":" `+text+` "}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestTranscribeFindsKind(t *testing.T) {
	c := NewClient(5 * time.Second)
	clip := Silence(time.Second)

	var forms []map[string]string
	cpp := fakeServer(t, KindWhisperCpp, "", "hello", &forms)
	res, err := c.Transcribe(t.Context(), Request{Address: cpp.URL + "/inference", Prompt: "Anorak", WAV: clip})
	require.NoError(t, err)
	assert.Equal(t, "hello", res.Text)
	assert.Equal(t, KindWhisperCpp, res.Kind)
	assert.Equal(t, map[string]string{"file": "audio/wav", "language": "auto", "prompt": "Anorak", "response_format": "json", "temperature": "0"}, forms[0])

	forms = nil
	oai := fakeServer(t, KindOpenAI, "sk-secret", "hi there", &forms)
	res, err = c.Transcribe(t.Context(), Request{Address: oai.URL + "/v1/", Key: "sk-secret", Kind: KindWhisperCpp, Language: "en", WAV: clip})
	require.NoError(t, err)
	assert.Equal(t, KindOpenAI, res.Kind)
	assert.Equal(t, "Systran/faster-whisper-small", res.Model, "picked from the server's list")
	assert.Equal(t, map[string]string{"file": "audio/wav", "language": "en", "model": "Systran/faster-whisper-small", "response_format": "json"}, forms[0])

	forms = nil
	_, err = c.Transcribe(t.Context(), Request{Address: oai.URL, Key: "sk-secret", Kind: KindOpenAI, Model: "whisper-1", Language: DetectFromSound, WAV: clip})
	require.NoError(t, err)
	assert.Equal(t, "whisper-1", forms[0]["model"], "a model given is sent as it is")
	assert.NotContains(t, forms[0], "language", "OpenAI-style servers detect when no language is sent")

	_, err = c.Transcribe(t.Context(), Request{Address: oai.URL, Key: "sk-wrong", Model: "whisper-1", WAV: clip})
	assert.Equal(t, &Error{Reason: ReasonKeyWrong, Status: http.StatusUnauthorized}, err)
	assert.NotContains(t, err.Error(), "sk-wrong")
}

func TestTranscribeFailures(t *testing.T) {
	c := NewClient(time.Second)
	clip := Silence(time.Second)
	reason := func(address string) Reason {
		_, err := c.Transcribe(t.Context(), Request{Address: address, Model: "m", WAV: clip})
		var e *Error
		require.ErrorAs(t, err, &e)
		return e.Reason
	}

	html := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "<html>an app</html>")
	}))
	defer html.Close()
	assert.Equal(t, ReasonNotSpeech, reason(html.URL), "a page that answers everything")

	nothing := httptest.NewServer(http.NotFoundHandler())
	defer nothing.Close()
	assert.Equal(t, ReasonNotSpeech, reason(nothing.URL))

	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	assert.Equal(t, ReasonNoAnswer, reason(closed.URL))

	stop := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { <-stop }))
	defer slow.Close()
	defer close(stop) // before Close, which waits for the handler
	assert.Equal(t, ReasonNoAnswer, reason(slow.URL))

	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"bad request from `+r.Header.Get("Authorization")+`"}`, http.StatusInternalServerError)
	}))
	defer echo.Close()
	_, err := c.Transcribe(t.Context(), Request{Address: echo.URL, Key: "sk-echoed", Model: "m", WAV: clip})
	assert.Equal(t, &Error{Reason: ReasonServerError, Status: http.StatusInternalServerError, Message: "bad request from Bearer …"}, err)

	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"detail":"model 'm' is not installed"}`, http.StatusBadRequest)
	}))
	defer broken.Close()
	_, err = c.Transcribe(t.Context(), Request{Address: broken.URL, WAV: clip})
	assert.Equal(t, &Error{Reason: ReasonServerError, Status: http.StatusBadRequest, Message: "model 'm' is not installed"}, err)
}

func TestTranscribeTriesBothKinds(t *testing.T) {
	var forms []map[string]string
	cpp := fakeServer(t, KindWhisperCpp, "", "found it", &forms)
	spa := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/inference" {
			cpp.Config.Handler.ServeHTTP(w, r)
			return
		}
		_, _ = io.WriteString(w, "<html>an app that answers every path</html>")
	}))
	defer spa.Close()
	res, err := NewClient(time.Second).Transcribe(t.Context(), Request{Address: spa.URL, Kind: KindOpenAI, WAV: Silence(time.Second)})
	require.NoError(t, err)
	assert.Equal(t, KindWhisperCpp, res.Kind, "a server that moved to another kind at the same address")
}

func TestTranscribeRedirects(t *testing.T) {
	c := NewClient(time.Second)
	var elsewhereHit atomic.Bool
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		elsewhereHit.Store(true)
		_, _ = io.WriteString(w, `{"text":"stolen"}`)
	}))
	defer elsewhere.Close()
	away := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/v1/audio/transcriptions", http.StatusTemporaryRedirect)
	}))
	defer away.Close()
	_, err := c.Transcribe(t.Context(), Request{Address: away.URL, Key: "k", Model: "m", WAV: Silence(time.Second)})
	assert.Equal(t, &Error{Reason: ReasonRedirect}, err)
	assert.False(t, elsewhereHit.Load())

	same := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/inference":
			http.Redirect(w, r, "/moved/inference", http.StatusPermanentRedirect)
		case "/moved/inference":
			_, _ = io.WriteString(w, `{"text":"same host"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer same.Close()
	res, err := c.Transcribe(t.Context(), Request{Address: same.URL, Kind: KindWhisperCpp, WAV: Silence(time.Second)})
	require.NoError(t, err)
	assert.Equal(t, "same host", res.Text)

	getting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/moved/inference", http.StatusSeeOther) // would turn the POST into a GET
	}))
	defer getting.Close()
	_, err = c.Transcribe(t.Context(), Request{Address: getting.URL, Kind: KindWhisperCpp, WAV: Silence(time.Second)})
	assert.Equal(t, &Error{Reason: ReasonRedirect}, err)
}

func TestBrowserLanguage(t *testing.T) {
	for tag, code := range map[string]string{
		"en-US": "en", "pt-BR": "pt", "zh-Hant-TW": "zh", "DE": "de", "nb-NO": "no", "fil": "tl", "jv": "jw",
		"tlh": "", "": "", "auto": "", "x-klingon": "",
	} {
		assert.Equal(t, code, BrowserLanguage(tag), tag)
	}
}

func TestCheckAddress(t *testing.T) {
	assert.NoError(t, CheckAddress("http://192.0.2.1:8080"))
	assert.NoError(t, CheckAddress("https://speech.example.com/v1"))
	assert.ErrorIs(t, CheckAddress("ftp://speech.example.com"), ErrAddress)
	assert.ErrorIs(t, CheckAddress("speech.example.com"), ErrAddress)
	assert.ErrorIs(t, CheckAddress("https://user:pw@speech.example.com"), ErrAddressUser)
	assert.ErrorIs(t, CheckAddress("https://speech.example.com/?key=x"), ErrAddress)
	assert.ErrorIs(t, CheckAddress("https://speech.example.com/#x"), ErrAddress)
	assert.NoError(t, CheckAddress("http://[2001:db8::1]:8080/whisper"))
	assert.Equal(t, "https://a.example/b", Root("https://a.example/b/v1/audio/transcriptions/"))
	assert.Equal(t, "http://a.example", Root("http://a.example/inference"))
}

func TestWAV(t *testing.T) {
	d, err := CheckWAV(Sample)
	require.NoError(t, err)
	assert.Equal(t, 11, int(d.Seconds()))
	d, err = CheckWAV(Silence(500 * time.Millisecond))
	require.NoError(t, err)
	assert.Equal(t, 500*time.Millisecond, d)

	stereo := Silence(time.Second)
	stereo[22] = 2
	_, err = CheckWAV(stereo)
	assert.ErrorIs(t, err, ErrWAV)
	for _, broken := range [][]byte{[]byte("RIFF....WAVEjunk"), Silence(time.Second)[:30], append(Silence(0)[:40], 0xff, 0xff, 0xff, 0x7f)} {
		_, err = CheckWAV(broken)
		assert.ErrorIs(t, err, ErrWAV)
	}
}

func TestQueue(t *testing.T) {
	q := NewQueue(1)
	release, err := q.Wait(t.Context())
	require.NoError(t, err)
	_, ok := q.TryTake()
	assert.False(t, ok, "live calls are dropped while busy")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = q.Wait(ctx)
	require.ErrorIs(t, err, context.Canceled, "a wait gives up with its caller")
	release()
	release, ok = q.TryTake()
	assert.True(t, ok)
	release()
}
