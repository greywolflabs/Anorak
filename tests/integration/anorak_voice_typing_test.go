// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/speech"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakVoiceTyping: the admin's speech server setting, over the API and the admin page
//.
func TestAnorakVoiceTyping(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	require.NoError(t, db.TruncateBeans(t.Context(), new(anorak_model.VoiceTyping)))
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.VoiceTyping))) })

	const key = "sk-voice-secret-1234"
	var calls atomic.Int32
	var lastAuth, lastLanguage atomic.Value
	whisper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path != "/inference":
			http.NotFound(w, r)
		case r.Header.Get("Authorization") != "" && r.Header.Get("Authorization") != "Bearer "+key:
			http.Error(w, "bad key", http.StatusUnauthorized)
		default:
			calls.Add(1)
			lastAuth.Store(r.Header.Get("Authorization"))
			lastLanguage.Store(r.FormValue("language"))
			_, _ = io.WriteString(w, `{"text":"ask not what your country can do for you"}`)
		}
	}))
	defer whisper.Close()

	admin := loginUser(t, "user1")
	adminToken := getTokenForLoggedInUser(t, admin, auth_model.AccessTokenScopeWriteAdmin)
	person := loginUser(t, "user2")
	personToken := getTokenForLoggedInUser(t, person, auth_model.AccessTokenScopeWriteAdmin)
	call := func(token, method, path string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		return MakeRequest(t, NewRequestWithJSON(t, method, "/api/v1/admin/agents/voice-typing"+path, body).AddTokenAuth(token), status)
	}

	t.Run("only admins", func(t *testing.T) {
		call(personToken, "GET", "", nil, http.StatusForbidden)
		call(personToken, "PATCH", "", api.EditVoiceTypingOption{}, http.StatusForbidden)
		call(personToken, "POST", "/test", nil, http.StatusForbidden)
		person.MakeRequest(t, NewRequestWithValues(t, "POST", "/-/admin/agents/voice-typing", map[string]string{"address": whisper.URL}), http.StatusForbidden)
		person.MakeRequest(t, NewRequestWithValues(t, "POST", "/-/admin/agents/voice-typing/test", map[string]string{"address": whisper.URL}), http.StatusForbidden)
	})

	t.Run("the key stays hidden", func(t *testing.T) {
		logs, stopLogs := test.NewLogCheckerAt(log.DEFAULT, log.TRACE)
		defer stopLogs()
		logs.Filter(key)

		var saved api.VoiceTypingSaved
		resp := call(adminToken, "PATCH", "", api.EditVoiceTypingOption{Enabled: new(true), Address: new(whisper.URL), Key: new(key)}, http.StatusOK)
		assert.NotContains(t, resp.Body.String(), key)
		DecodeJSON(t, resp, &saved)
		assert.True(t, saved.Check.OK)
		assert.Equal(t, speech.KindWhisperCpp, saved.Check.Kind)
		assert.Equal(t, api.VoiceTypingSettings{
			Enabled: true, Address: whisper.URL, KeySet: true, KeyLastFour: "1234", Kind: speech.KindWhisperCpp, SetInINI: []string{},
		}, saved.Settings)
		resp = call(adminToken, "GET", "", nil, http.StatusOK)
		assert.NotContains(t, resp.Body.String(), key)

		row, err := anorak_model.GetVoiceTyping(t.Context())
		require.NoError(t, err)
		assert.NotEmpty(t, row.KeyEnc)
		assert.NotContains(t, row.KeyEnc, key)

		page := admin.MakeRequest(t, NewRequest(t, "GET", "/-/admin/agents"), http.StatusOK).Body.String()
		assert.NotContains(t, page, key)
		assert.Contains(t, page, "Saved, ends in 1234")

		var tested api.VoiceTypingTestResult
		DecodeJSON(t, call(adminToken, "POST", "/test", nil, http.StatusOK), &tested)
		assert.Equal(t, "ask not what your country can do for you", tested.Text)
		assert.Equal(t, "en", lastLanguage.Load(), "the sample's own language, as it has no browser")

		// a failing call is logged, without the key
		call(adminToken, "PATCH", "", api.EditVoiceTypingOption{Key: new("sk-wrong-key-0000")}, http.StatusOK)
		DecodeJSON(t, call(adminToken, "POST", "/test", nil, http.StatusOK), &tested)
		assert.Equal(t, api.VoiceTypingTestResult{Reason: "key_wrong", Message: "the speech server says the key is wrong"}, tested)
		filtered, _ := logs.Check(100 * time.Millisecond)
		assert.False(t, filtered[0], "the key reached a log line")
		call(adminToken, "PATCH", "", api.EditVoiceTypingOption{Key: new(key)}, http.StatusOK)
	})

	t.Run("a clip of one's own", func(t *testing.T) {
		upload := func(clip []byte, status int) *httptest.ResponseRecorder {
			var body bytes.Buffer
			w := multipart.NewWriter(&body)
			part, err := w.CreateFormFile("file", "clip.wav")
			require.NoError(t, err)
			_, _ = part.Write(clip)
			require.NoError(t, w.Close())
			req := NewRequestWithBody(t, "POST", "/api/v1/admin/agents/voice-typing/test", &body).AddTokenAuth(adminToken).SetHeader("Content-Type", w.FormDataContentType())
			return MakeRequest(t, req, status)
		}
		var tested api.VoiceTypingTestResult
		DecodeJSON(t, upload(speech.Silence(time.Second), http.StatusOK), &tested)
		assert.True(t, tested.OK)
		assert.Equal(t, "auto", lastLanguage.Load(), "a clip of one's own may be any language")
		upload([]byte("not a wav file"), http.StatusUnprocessableEntity)
	})

	t.Run("the page's form", func(t *testing.T) {
		var answer struct {
			OK      bool   `json:"ok"`
			Message string `json:"message"`
		}
		form := map[string]string{"enabled": "on", "address": whisper.URL + "/inference?key=x"}
		DecodeJSON(t, admin.MakeRequest(t, NewRequestWithValues(t, "POST", "/-/admin/agents/voice-typing", form), http.StatusOK), &answer)
		assert.False(t, answer.OK)
		assert.Contains(t, answer.Message, "without a ? or #")
		form["address"], form["key"] = whisper.URL+"/inference", "sk-typed-not-saved-5678"
		DecodeJSON(t, admin.MakeRequest(t, NewRequestWithValues(t, "POST", "/-/admin/agents/voice-typing/test", form), http.StatusOK), &answer)
		assert.Equal(t, "The speech server says the key is wrong.", answer.Message, "the typed key, not the saved one")
		delete(form, "key")
		DecodeJSON(t, admin.MakeRequest(t, NewRequestWithValues(t, "POST", "/-/admin/agents/voice-typing/test", form), http.StatusOK), &answer)
		assert.True(t, answer.OK)
		assert.Equal(t, "Bearer "+key, lastAuth.Load(), "the saved key goes along to the saved address, written out in full")
		assert.Equal(t, "en", lastLanguage.Load())
		form["language"] = speech.DetectFromSound
		DecodeJSON(t, admin.MakeRequest(t, NewRequestWithValues(t, "POST", "/-/admin/agents/voice-typing/test", form), http.StatusOK), &answer)
		assert.True(t, answer.OK)
		assert.Equal(t, "auto", lastLanguage.Load(), "the admin's choice stays")
	})

	t.Run("addresses", func(t *testing.T) {
		resp := call(adminToken, "PATCH", "", api.EditVoiceTypingOption{Address: new("ftp://speech.example.com")}, http.StatusUnprocessableEntity)
		assert.Equal(t, "invalid", DecodeJSON(t, resp, &api.AgentError{}).Error)

		before := calls.Load()
		away := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, whisper.URL+"/inference", http.StatusTemporaryRedirect)
		}))
		defer away.Close()
		var saved api.VoiceTypingSaved
		DecodeJSON(t, call(adminToken, "PATCH", "", api.EditVoiceTypingOption{Address: new(away.URL)}, http.StatusOK), &saved)
		assert.Equal(t, "redirect", saved.Check.Reason)
		assert.False(t, saved.Settings.KeySet, "a new address drops the saved key")
		assert.Equal(t, before, calls.Load(), "the redirect to another host wasn't followed")
	})

	t.Run("app.ini decides", func(t *testing.T) {
		gone := httptest.NewServer(http.NotFoundHandler())
		gone.Close()
		call(adminToken, "PATCH", "", api.EditVoiceTypingOption{Address: new(gone.URL), Key: new(key)}, http.StatusOK)
		sec := setting.CfgProvider.Section("anorak.voice_typing")
		_, err := sec.NewKey("ADDRESS", whisper.URL)
		require.NoError(t, err)
		require.NoError(t, anorak_service.LoadVoiceTypingINI())
		defer func() {
			sec.DeleteKey("ADDRESS")
			require.NoError(t, anorak_service.LoadVoiceTypingINI())
		}()

		resp := call(adminToken, "PATCH", "", api.EditVoiceTypingOption{Address: new("http://other.example.com")}, http.StatusConflict)
		assert.Equal(t, "set_in_ini", DecodeJSON(t, resp, &api.AgentError{}).Error)
		var got api.VoiceTypingSettings
		DecodeJSON(t, call(adminToken, "GET", "", nil, http.StatusOK), &got)
		assert.Equal(t, whisper.URL, got.Address)
		assert.Equal(t, []string{"address"}, got.SetInINI)
		assert.False(t, got.KeySet, "the key saved for another address stays behind")
		var tested api.VoiceTypingTestResult
		DecodeJSON(t, call(adminToken, "POST", "/test", nil, http.StatusOK), &tested)
		assert.True(t, tested.OK)
		assert.Empty(t, lastAuth.Load(), "the saved key wasn't sent to app.ini's address")

		DecodeJSON(t, call(adminToken, "PATCH", "", api.EditVoiceTypingOption{Key: new(key)}, http.StatusOK), &api.VoiceTypingSaved{})
		DecodeJSON(t, call(adminToken, "POST", "/test", nil, http.StatusOK), &tested)
		assert.True(t, tested.OK)
		assert.Equal(t, "Bearer "+key, lastAuth.Load(), "a key typed for app.ini's address goes to it")

		page := NewHTMLParser(t, admin.MakeRequest(t, NewRequest(t, "GET", "/-/admin/agents"), http.StatusOK).Body)
		_, disabled := page.Find("#voice-typing-address").Attr("disabled")
		assert.True(t, disabled)
		var answer struct {
			OK      bool   `json:"ok"`
			Message string `json:"message"`
		}
		DecodeJSON(t, admin.MakeRequest(t, NewRequestWithValues(t, "POST", "/-/admin/agents/voice-typing", map[string]string{"enabled": "on", "address": "http://other.example.com"}), http.StatusOK), &answer)
		assert.Equal(t, "Saved. The speech server answers: whisper.cpp.", answer.Message)
		DecodeJSON(t, call(adminToken, "GET", "", nil, http.StatusOK), &got)
		assert.Equal(t, whisper.URL, got.Address, "the page's form can't change it either")

		// the page's Test tries what the form has, here the address app.ini sets
		DecodeJSON(t, admin.MakeRequest(t, NewRequestWithValues(t, "POST", "/-/admin/agents/voice-typing/test", map[string]string{}), http.StatusOK), &answer)
		assert.True(t, answer.OK)
		assert.Contains(t, answer.Message, "ask not what your country can do for you")

		sec.DeleteKey("ADDRESS")
		require.NoError(t, anorak_service.LoadVoiceTypingINI())
		DecodeJSON(t, call(adminToken, "GET", "", nil, http.StatusOK), &got)
		assert.Equal(t, gone.URL, got.Address)
		assert.False(t, got.KeySet, "the key saved for app.ini's address doesn't go to the saved one")
	})
}
