// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"gitea.dev/modules/anorak/speech"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/web"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const maxVoiceTestClip = 2 * 1024 * 1024 // about a minute of 16 kHz mono 16-bit sound

func toVoiceTypingSettings(s *anorak_service.VoiceTypingSetup) api.VoiceTypingSettings {
	return api.VoiceTypingSettings{
		Enabled: s.Enabled, Address: s.Address, KeySet: s.KeySet, KeyLastFour: s.KeyLastFour, Language: s.Language,
		Words: s.Words, Model: s.Model, Kind: s.Kind, FoundModel: s.FoundModel, SetInINI: append([]string{}, s.SetInINI...),
	}
}

func toVoiceTypingTestResult(res *speech.Result, err error) *api.VoiceTypingTestResult {
	if err != nil {
		out := &api.VoiceTypingTestResult{Reason: string(speech.ReasonNoAnswer), Message: err.Error()}
		if failed, ok := errors.AsType[*speech.Error](err); ok {
			out.Reason = string(failed.Reason)
		}
		return out
	}
	return &api.VoiceTypingTestResult{OK: true, Text: res.Text, TookMS: res.Took.Milliseconds(), Kind: res.Kind, Model: res.Model}
}

// GetVoiceTyping answers the voice typing setting
func GetVoiceTyping(ctx *context.APIContext) {
	// swagger:operation GET /admin/agents/voice-typing admin adminGetVoiceTyping
	// ---
	// summary: Get the voice typing setting
	// description: The speech server people's voice goes to when they talk instead of typing in a prompt box, as Site Administration › Agents › Voice typing shows it. The key is never part of the answer.
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/VoiceTypingSettings"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	setup, err := anorak_service.GetVoiceTypingSetup(ctx)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, toVoiceTypingSettings(setup))
}

// EditVoiceTyping changes the voice typing setting
func EditVoiceTyping(ctx *context.APIContext) {
	// swagger:operation PATCH /admin/agents/voice-typing admin adminEditVoiceTyping
	// ---
	// summary: Change the voice typing setting
	// description: Saves the fields given, then, with an address set, sends the speech server a short silent clip to find which kind it is (OpenAI-style or whisper.cpp); check says what it answered. A server that doesn't answer still lets the setting save. A field app.ini sets can't be changed here.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/EditVoiceTypingOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/VoiceTypingSaved"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	form := web.GetForm[*api.EditVoiceTypingOption](ctx)
	err := anorak_service.SaveVoiceTyping(ctx, &anorak_service.VoiceTypingChange{
		Enabled: form.Enabled, Address: form.Address, Key: form.Key, Language: form.Language, Words: form.Words, Model: form.Model,
	})
	var invalid *anorak_service.VoiceTypingInvalid
	var locked *anorak_service.VoiceTypingLocked
	switch {
	case errors.As(err, &invalid):
		ctx.JSON(http.StatusUnprocessableEntity, api.AgentError{Error: "invalid", Message: invalid.Error()})
		return
	case errors.As(err, &locked):
		ctx.JSON(http.StatusConflict, api.AgentError{Error: "set_in_ini", Message: locked.Error()})
		return
	case err != nil:
		ctx.APIErrorInternal(err)
		return
	}
	setup, err := anorak_service.GetVoiceTypingSetup(ctx)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	out := api.VoiceTypingSaved{}
	if setup.Address != "" {
		out.Check = toVoiceTypingTestResult(anorak_service.FindVoiceTypingKind(ctx, setup))
		if setup, err = anorak_service.GetVoiceTypingSetup(ctx); err != nil {
			ctx.APIErrorInternal(err)
			return
		}
	}
	out.Settings = toVoiceTypingSettings(setup)
	ctx.JSON(http.StatusOK, out)
}

// TestVoiceTyping sends a clip to the saved speech server
func TestVoiceTyping(ctx *context.APIContext) {
	// swagger:operation POST /admin/agents/voice-typing/test admin adminTestVoiceTyping
	// ---
	// summary: Test the saved speech server with a clip
	// description: Sends the clip, uploaded as multipart form data, or without one a short public-domain English sample bundled with Anorak, to the saved speech server, and answers what it heard. A server that fails answers ok false with the reason, not an error.
	// consumes:
	// - multipart/form-data
	// produces:
	// - application/json
	// parameters:
	// - name: file
	//   in: formData
	//   description: a WAV clip of 16 kHz mono 16-bit sound, at most 2 MiB
	//   type: file
	//   required: false
	// responses:
	//   "200":
	//     "$ref": "#/responses/VoiceTypingTestResult"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "413":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	setup, err := anorak_service.GetVoiceTypingSetup(ctx)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	if setup.Address == "" {
		ctx.JSON(http.StatusConflict, api.AgentError{Error: "no_address", Message: anorak_service.ErrVoiceTypingNoAddress.Error()})
		return
	}
	clip := speech.Sample
	sample := setup.Language == ""
	if strings.HasPrefix(ctx.Req.Header.Get("Content-Type"), "multipart/form-data") {
		ctx.Req.Body = http.MaxBytesReader(ctx.Resp, ctx.Req.Body, maxVoiceTestClip+64*1024)
		file, _, err := ctx.Req.FormFile("file")
		var tooLarge *http.MaxBytesError
		switch {
		case errors.As(err, &tooLarge):
			ctx.JSON(http.StatusRequestEntityTooLarge, api.AgentError{Error: "too_large", Message: "the clip is at most 2 MiB"})
			return
		case errors.Is(err, http.ErrMissingFile):
		case err != nil:
			ctx.JSON(http.StatusUnprocessableEntity, api.AgentError{Error: "invalid", Message: "send the clip as a multipart form field named file"})
			return
		default:
			defer file.Close()
			sample = false
			if clip, err = io.ReadAll(io.LimitReader(file, maxVoiceTestClip+1)); err != nil {
				ctx.APIErrorInternal(err)
				return
			}
			if len(clip) > maxVoiceTestClip {
				ctx.JSON(http.StatusRequestEntityTooLarge, api.AgentError{Error: "too_large", Message: "the clip is at most 2 MiB"})
				return
			}
			if _, err := speech.CheckWAV(clip); err != nil {
				ctx.JSON(http.StatusUnprocessableEntity, api.AgentError{Error: "invalid", Message: err.Error()})
				return
			}
		}
	}
	if sample {
		setup.Language = speech.SampleLanguage
	}
	ctx.JSON(http.StatusOK, toVoiceTypingTestResult(anorak_service.Transcribe(ctx, setup, clip, "")))
}
