// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	gocontext "context"
	"fmt"
	"sync/atomic"
	"time"
	"unicode"

	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/speech"
	"gitea.dev/modules/json"
	"gitea.dev/modules/translation"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"

	gitea_ws "github.com/coder/websocket"
)

const (
	voiceControlMax   = 4 * 1024
	voiceStartTimeout = 10 * time.Second
	voiceFinishWait   = 3 * time.Minute // the open part's last settle and the whole-recording pass, each waiting their turn
	useTest           = "test"
)

// voiceStart is the browser's first message. Form is the admin section as typed, for Test with my voice.
type voiceStart struct {
	Type     string `json:"type"`
	Use      string `json:"use"`
	Language string `json:"language"`
	Form     *struct {
		Address   *string `json:"address"`
		Key       *string `json:"key"`
		RemoveKey bool    `json:"remove_key"`
		Language  *string `json:"language"`
		Words     *string `json:"words"`
		Model     *string `json:"model"`
	} `json:"form"`
}

type voiceUpdate struct {
	Type    string `json:"type"`
	Settled string `json:"settled"`
	Live    string `json:"live"`
	Problem string `json:"problem,omitempty"`
}

type voiceFinished struct {
	Type    string `json:"type"`
	Text    string `json:"text"`
	Whole   bool   `json:"whole"`
	Message string `json:"message,omitempty"`
	Works   bool   `json:"works,omitzero"` // Test with my voice heard words
}

// voiceError refuses a recording, or ends one at a limit with its text kept.
type voiceError struct {
	Type    string `json:"type"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
	Text    string `json:"text,omitempty"`
	Whole   bool   `json:"whole,omitzero"`
}

// voiceMay is who may keep a voice socket open: anyone signed in while voice typing is on, and a site admin while it is
// off, until the recording turns out not to be Test with my voice.
func voiceMay(ordinary *atomic.Bool) agentsSocketMay {
	return func(ctx gocontext.Context, doer *user_model.User, _ *repo_model.Repository, _ access_model.Permission) (gitea_ws.StatusCode, string) {
		if doer.IsAdmin && !ordinary.Load() {
			return 0, ""
		}
		setup, err := anorak_service.GetVoiceTypingSetup(ctx)
		if err != nil {
			return closeAgentsResync, "resync"
		}
		if !setup.On() {
			return closeAgentsNotFound, "not found"
		}
		return 0, ""
	}
}

// AgentsVoice carries one recording: the browser sends start,
// pieces of 16 kHz mono 16-bit sound and stop; Anorak answers ready, the words as they settle and finished, or error.
// The sound stays in memory and goes only to the admin's speech server.
func AgentsVoice(ctx *context.Context) {
	var ordinary atomic.Bool
	s := openAgentsSocket(ctx, voiceMay(&ordinary), agentsSocketOptions{ownReads: true, sameOrigin: true, repoless: true, anyAgents: true})
	if s == nil {
		return
	}
	defer s.done()
	s.guard()
	s.conn.SetReadLimit(2 * anorak_service.VoicePieceMax) // a piece over VoicePieceMax still gets its plain answer
	locale := ctx.Locale
	fail := func(why anorak_service.VoiceStop) {
		s.writeJSON(voiceError{Type: "error", Reason: string(why), Message: voiceStopMessage(locale, why)})
		s.close(gitea_ws.StatusNormalClosure, "")
	}

	start, ok := readVoiceStart(s)
	if !ok {
		fail(anorak_service.VoiceStopBadPiece)
		return
	}
	setup, err := anorak_service.GetVoiceTypingSetup(ctx)
	if err != nil {
		fail(anorak_service.VoiceRefusedFailed)
		return
	}
	test := start.Use == useTest
	ordinary.Store(!test)
	if test && !ctx.Doer.IsAdmin || start.Form != nil && !test { // only an admin tests, and only a test sends a form
		fail(anorak_service.VoiceStopBadPiece)
		return
	}
	if start.Form != nil {
		f := start.Form
		if f.Language != nil && !speech.KnownLanguage(*f.Language) {
			fail(anorak_service.VoiceStopBadPiece)
			return
		}
		change := &anorak_service.VoiceTypingChange{Address: f.Address, Language: f.Language, Words: f.Words, Model: f.Model}
		if f.Key != nil && *f.Key != "" {
			change.Key = f.Key
		} else if f.RemoveKey {
			change.Key = new(string)
		}
		setup = setup.WithForm(change)
	}
	switch {
	case !setup.On() && !(test && setup.Address != ""):
		fail(anorak_service.VoiceRefusedOff)
		return
	case setup.Language == "":
		setup.Language = speech.BrowserLanguage(start.Language)
	}

	rec, refused := anorak_service.StartVoiceRecording(s.ctx, ctx.Doer.ID, start.Use, setup, func(u speech.LiveUpdate) {
		msg := voiceUpdate{Type: "update", Settled: u.Settled, Live: u.Live}
		if u.Problem {
			msg.Problem = locale.TrString("agents.voice_typing.problem")
		}
		s.writeJSON(msg)
	})
	if refused != "" {
		fail(refused)
		return
	}
	if !s.writeJSON(map[string]string{"type": "ready"}) {
		rec.Abort()
		return
	}

	gone := make(chan struct{})
	go func() {
		defer close(gone)
		readVoice(s, rec)
	}()
	select {
	case <-rec.Stopped():
	case <-gone:
		if rec.Why() == "" {
			rec.Abort()
			return
		}
	case <-s.ctx.Done():
		rec.Abort()
		return
	}
	finishCtx, cancel := gocontext.WithTimeout(s.ctx, voiceFinishWait)
	defer cancel()
	go func() {
		select {
		case <-gone: // nobody left to tell: the last calls stop and give their place back
			cancel()
		case <-finishCtx.Done():
		}
	}()
	final := rec.Finish(finishCtx)
	select {
	case <-gone:
		return
	case <-s.ctx.Done():
		return
	default:
	}
	why := rec.Why()
	switch {
	case test:
		msg := voiceFinished{Type: "finished", Text: final.Text, Whole: final.Whole}
		msg.Message, msg.Works = voiceTestMessage(locale, final)
		s.writeJSON(msg)
	case why == anorak_service.VoiceStopAsked:
		msg := voiceFinished{Type: "finished", Text: final.Text, Whole: final.Whole}
		if final.Unwritten {
			msg.Message = locale.TrString("agents.voice_typing.unwritten")
		}
		s.writeJSON(msg)
	default: // a limit, or another recording, ended it
		s.writeJSON(voiceError{Type: "error", Reason: string(why), Message: voiceStopMessage(locale, why), Text: final.Text, Whole: final.Whole})
	}
	s.close(gitea_ws.StatusNormalClosure, "")
}

// readVoiceStart reads the first message, which must be start.
func readVoiceStart(s *agentsSocket) (*voiceStart, bool) {
	readCtx, cancel := gocontext.WithTimeout(s.connCtx, voiceStartTimeout)
	defer cancel()
	typ, msg, err := s.conn.Read(readCtx)
	if err != nil || typ != gitea_ws.MessageText || len(msg) > voiceControlMax {
		return nil, false
	}
	var start voiceStart
	if json.Unmarshal(msg, &start) != nil || start.Type != "start" || len(start.Use) > 16 {
		return nil, false
	}
	return &start, true
}

// readVoice hands the sound on until stop, a limit, a broken message or the socket's end.
func readVoice(s *agentsSocket, rec *anorak_service.VoiceRecording) {
	for {
		typ, msg, err := s.conn.Read(s.connCtx)
		if err != nil {
			return
		}
		select {
		case <-rec.Stopped():
			continue // the last words are on their way; later sound is dropped
		default:
		}
		if typ == gitea_ws.MessageBinary {
			if len(msg) == 0 || len(msg)%2 != 0 || len(msg) > anorak_service.VoicePieceMax {
				rec.Stop(anorak_service.VoiceStopBadPiece)
				continue
			}
			rec.Add(msg)
			continue
		}
		var control struct {
			Type string `json:"type"`
		}
		if len(msg) > voiceControlMax || json.Unmarshal(msg, &control) != nil || control.Type != "stop" {
			rec.Stop(anorak_service.VoiceStopBadPiece)
			continue
		}
		rec.Stop(anorak_service.VoiceStopAsked)
	}
}

func voiceStopMessage(locale translation.Locale, why anorak_service.VoiceStop) string {
	return locale.TrString("agents.voice_typing.stop." + string(why))
}

// voiceTestMessage is Test with my voice's answer: what was heard, how long the last call took and which kind of server
// answered, as Test with a sample says it, or why the speech server couldn't be used.
func voiceTestMessage(locale translation.Locale, final anorak_service.VoiceFinal) (string, bool) {
	switch {
	case final.Last == nil && final.LastErr != nil:
		failure := []rune(shared_anorak.VoiceTypingFailure(locale, final.LastErr))
		failure[0] = unicode.ToUpper(failure[0])
		return string(failure), false
	case final.Last == nil || final.Text == "":
		return locale.TrString("agents.voice_typing.test_voice_nothing"), false
	}
	took := fmt.Sprintf("%.1f s", final.Last.Took.Seconds())
	return locale.TrString("agents.voice_typing.test_works", final.Text, took, shared_anorak.VoiceTypingKind(locale, final.Last)), true
}
