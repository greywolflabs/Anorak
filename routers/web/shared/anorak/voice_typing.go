// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode"

	"gitea.dev/modules/anorak/speech"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/translation"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// renderVoiceTyping fills the admin Agents page's Voice typing section.
func renderVoiceTyping(ctx *context.Context) error {
	setup, err := anorak_service.GetVoiceTypingSetup(ctx)
	if err != nil {
		return err
	}
	ctx.Data["VoiceTyping"] = setup
	ctx.Data["VoiceKeyPlaceholder"] = voiceKeyPlaceholder(ctx.Locale, setup)
	ctx.Data["VoiceLanguages"] = speech.Languages
	ctx.Data["VoiceTypingNeedsHTTPS"] = needsHTTPSForMic(setting.AppURL)
	return nil
}

// needsHTTPSForMic reports whether browsers refuse the microphone on Anorak's address: anything but https:// or
// localhost.
func needsHTTPSForMic(appURL string) bool {
	u, err := url.Parse(appURL)
	if err != nil || u.Scheme == "https" {
		return false
	}
	host := u.Hostname()
	return host != "localhost" && host != "127.0.0.1" && host != "::1" && !strings.HasSuffix(host, ".localhost")
}

// voiceTypingForm is the change the section's form asks for: the fields app.ini doesn't set, an empty key keeping
// the saved one.
func voiceTypingForm(ctx *context.Context, setup *anorak_service.VoiceTypingSetup) *anorak_service.VoiceTypingChange {
	change := &anorak_service.VoiceTypingChange{}
	field := func(name string) *string {
		if setup.Locked(name) || !ctx.Req.PostForm.Has(name) {
			return nil
		}
		v := ctx.Req.PostForm.Get(name)
		return &v
	}
	if !setup.Locked(anorak_service.VoiceFieldEnabled) {
		on := ctx.FormBool(anorak_service.VoiceFieldEnabled)
		change.Enabled = &on
	}
	change.Address = field(anorak_service.VoiceFieldAddress)
	change.Language = field(anorak_service.VoiceFieldLanguage)
	change.Words = field(anorak_service.VoiceFieldWords)
	change.Model = field(anorak_service.VoiceFieldModel)
	if key := field(anorak_service.VoiceFieldKey); key != nil && strings.TrimSpace(*key) != "" {
		change.Key = key
	} else if !setup.Locked(anorak_service.VoiceFieldKey) && ctx.FormBool("remove_key") {
		change.Key = new(string)
	}
	return change
}

// VoiceTypingPost saves the Voice typing section in place, then asks the speech server once so the answer says
// whether it answers. A server that doesn't answer still lets the setting save.
func VoiceTypingPost(ctx *context.Context) {
	if err := ctx.Req.ParseForm(); err != nil {
		ctx.ServerError("ParseForm", err)
		return
	}
	setup, err := anorak_service.GetVoiceTypingSetup(ctx)
	if err != nil {
		ctx.ServerError("GetVoiceTypingSetup", err)
		return
	}
	if err := anorak_service.SaveVoiceTyping(ctx, voiceTypingForm(ctx, setup)); err != nil {
		var invalid *anorak_service.VoiceTypingInvalid
		var locked *anorak_service.VoiceTypingLocked
		if errors.As(err, &invalid) || errors.As(err, &locked) {
			ctx.JSON(http.StatusOK, VoiceTypingAnswer{Message: err.Error()})
			return
		}
		ctx.ServerError("SaveVoiceTyping", err)
		return
	}
	if setup, err = anorak_service.GetVoiceTypingSetup(ctx); err != nil {
		ctx.ServerError("GetVoiceTypingSetup", err)
		return
	}
	answer := VoiceTypingAnswer{OK: true, Message: ctx.Locale.TrString("agents.voice_typing.saved"), KeySet: setup.KeySet, KeyPlaceholder: voiceKeyPlaceholder(ctx.Locale, setup)}
	if setup.Address != "" {
		if res, err := anorak_service.FindVoiceTypingKind(ctx, setup); err != nil {
			answer.Message = ctx.Locale.TrString("agents.voice_typing.saved_failed", VoiceTypingFailure(ctx.Locale, err))
			answer.Warning = true
		} else {
			answer.Message = ctx.Locale.TrString("agents.voice_typing.saved_found", VoiceTypingKind(ctx.Locale, res))
		}
	}
	ctx.JSON(http.StatusOK, answer)
}

// voiceKeyPlaceholder is what the empty Key field says: none needed, or that one is saved.
func voiceKeyPlaceholder(locale translation.Locale, setup *anorak_service.VoiceTypingSetup) string {
	switch {
	case !setup.KeySet:
		return locale.TrString("agents.voice_typing.key_none")
	case setup.KeyLastFour != "":
		return locale.TrString("agents.voice_typing.key_saved_ends", setup.KeyLastFour)
	}
	return locale.TrString("agents.voice_typing.key_saved")
}

// VoiceTypingAnswer is the answer of Save and of Test with a sample, shown under the buttons.
type VoiceTypingAnswer struct {
	OK      bool   `json:"ok"`
	Warning bool   `json:"warning,omitempty"` // saved, but the speech server didn't answer
	Message string `json:"message"`
	// after a save: whether a key is saved now, and what the emptied Key field says
	KeySet         bool   `json:"key_set,omitempty"`
	KeyPlaceholder string `json:"key_placeholder,omitempty"`
}

// VoiceTypingTestPost sends the bundled sample to the speech server as the form has it, saved or not, and answers
// what it heard.
func VoiceTypingTestPost(ctx *context.Context) {
	if err := ctx.Req.ParseForm(); err != nil {
		ctx.ServerError("ParseForm", err)
		return
	}
	setup, err := anorak_service.GetVoiceTypingSetup(ctx)
	if err != nil {
		ctx.ServerError("GetVoiceTypingSetup", err)
		return
	}
	form := setup.WithForm(voiceTypingForm(ctx, setup))
	form.Language = cmp.Or(form.Language, speech.SampleLanguage)
	res, err := anorak_service.Transcribe(ctx, form, speech.Sample, "")
	if err != nil {
		failure := []rune(VoiceTypingFailure(ctx.Locale, err))
		failure[0] = unicode.ToUpper(failure[0])
		ctx.JSON(http.StatusOK, VoiceTypingAnswer{Message: string(failure)})
		return
	}
	took := fmt.Sprintf("%.1f s", res.Took.Seconds())
	if res.Text == "" {
		ctx.JSON(http.StatusOK, VoiceTypingAnswer{Message: ctx.Locale.TrString("agents.voice_typing.test_nothing", took, VoiceTypingKind(ctx.Locale, res))})
		return
	}
	ctx.JSON(http.StatusOK, VoiceTypingAnswer{OK: true, Message: ctx.Locale.TrString("agents.voice_typing.test_works", res.Text, took, VoiceTypingKind(ctx.Locale, res))})
}

// VoiceTypingKind names the kind of server that answered, with the model asked for.
func VoiceTypingKind(locale translation.Locale, res *speech.Result) string {
	if res.Kind == speech.KindWhisperCpp {
		return locale.TrString("agents.voice_typing.kind_whispercpp")
	}
	return locale.TrString("agents.voice_typing.kind_openai", res.Model)
}

// VoiceTypingFailure says in plain words why the speech server call failed, and what to do.
func VoiceTypingFailure(locale translation.Locale, err error) string {
	var failed *speech.Error
	var invalid *anorak_service.VoiceTypingInvalid
	switch {
	case errors.Is(err, anorak_service.ErrVoiceTypingNoAddress):
		return locale.TrString("agents.voice_typing.no_address")
	case errors.As(err, &invalid):
		return invalid.Error()
	case errors.As(err, &failed) && failed.Reason == speech.ReasonServerError:
		return locale.TrString("agents.voice_typing.reason.server_error", failed.Status, failed.Message)
	case errors.As(err, &failed):
		return locale.TrString("agents.voice_typing.reason." + string(failed.Reason))
	}
	return locale.TrString("agents.voice_typing.reason.no_answer")
}
