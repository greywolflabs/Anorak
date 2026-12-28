// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/speech"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
)

// Voice typing: the admin's speech server, set on Site
// Administration › Agents or in app.ini's [anorak.voice_typing], which wins for each value it sets.

const (
	speechCallTimeout = 60 * time.Second
	maxVoiceWords     = 1000 // characters of words it should know
	maxVoiceKey       = 512
	maxVoiceModel     = 128
	detectClip        = 500 * time.Millisecond
)

// The fields, as app.ini, the page and the API name them.
const (
	VoiceFieldEnabled  = "enabled"
	VoiceFieldAddress  = "address"
	VoiceFieldKey      = "key"
	VoiceFieldLanguage = "language"
	VoiceFieldWords    = "words"
	VoiceFieldModel    = "model"
)

var voiceTypingINI struct {
	enabled                              optional.Option[bool]
	address, key, language, words, model optional.Option[string]
}

var (
	// SpeechCalls is every call to the speech server, at most MAX_SPEECH_CALLS at a time.
	SpeechCalls  = speech.NewQueue(2)
	speechClient = speech.NewClient(speechCallTimeout)
)

// LoadVoiceTypingINI reads [anorak.voice_typing], at start and in tests that change it.
func LoadVoiceTypingINI() error {
	sec := setting.CfgProvider.Section("anorak.voice_typing")
	str := func(name string) optional.Option[string] {
		if !sec.HasKey(name) {
			return optional.None[string]()
		}
		return optional.Some(strings.TrimSpace(sec.Key(name).String()))
	}
	voiceTypingINI.enabled = optional.None[bool]()
	if sec.HasKey("ENABLED") {
		voiceTypingINI.enabled = optional.Some(sec.Key("ENABLED").MustBool(false))
	}
	voiceTypingINI.address, voiceTypingINI.key, voiceTypingINI.model = str("ADDRESS"), str("KEY"), str("MODEL")
	voiceTypingINI.language, voiceTypingINI.words = str("LANGUAGE"), str("WORDS")
	if voiceTypingINI.key.Value() != "" && voiceTypingINI.address.Value() == "" {
		return errors.New("[anorak.voice_typing] KEY needs ADDRESS set beside it, as the key is sent only to that address")
	}
	if a := voiceTypingINI.address.Value(); a != "" {
		if err := speech.CheckAddress(a); err != nil {
			return fmt.Errorf("[anorak.voice_typing] ADDRESS: %w", err)
		}
	}
	if l := voiceTypingINI.language.Value(); !speech.KnownLanguage(l) {
		return fmt.Errorf("[anorak.voice_typing] LANGUAGE must be a Whisper language code such as en, auto to detect it from the sound, or empty for each person's browser language, found %q", l)
	}
	if voiceTypingINI.words.Has() {
		voiceTypingINI.words = optional.Some(cleanWords(voiceTypingINI.words.Value()))
	}
	calls := sec.Key("MAX_SPEECH_CALLS").MustInt(2)
	if calls < 1 || calls > 16 {
		return fmt.Errorf("[anorak.voice_typing] MAX_SPEECH_CALLS must be from 1 to 16, found %d", calls)
	}
	SpeechCalls = speech.NewQueue(calls)
	recordings := sec.Key("MAX_RECORDINGS").MustInt(8)
	if recordings < 1 || recordings > 1000 {
		return fmt.Errorf("[anorak.voice_typing] MAX_RECORDINGS must be from 1 to 1000, found %d", recordings)
	}
	voiceRecordings.Lock()
	voiceRecordings.max = recordings
	voiceRecordings.Unlock()
	return nil
}

// VoiceTypingSetup is the voice typing setting in use: what is saved, with what app.ini sets laid over it.
type VoiceTypingSetup struct {
	Enabled     bool
	Address     string
	Language    string
	Words       string
	Model       string
	KeySet      bool
	KeyLastFour string
	Kind        string // which kind of server answered at Address last time, empty before one did
	FoundModel  string
	SetInINI    []string // the fields app.ini sets, which the page and the API can't change

	key    string // only what app.ini or a form sets; a saved one stays encrypted in keyEnc
	keyEnc string
}

// Locked reports whether app.ini sets the field.
func (s *VoiceTypingSetup) Locked(field string) bool { return slices.Contains(s.SetInINI, field) }

// On reports whether people get the mic: switched on, with an address.
func (s *VoiceTypingSetup) On() bool { return s.Enabled && s.Address != "" }

// GetVoiceTypingSetup reads the setting in use.
func GetVoiceTypingSetup(ctx context.Context) (*VoiceTypingSetup, error) {
	row, err := anorak_model.GetVoiceTyping(ctx)
	if err != nil {
		return nil, err
	}
	s := &VoiceTypingSetup{
		Enabled: row.Enabled, Address: row.URL, Language: row.Language, Words: row.Words, Model: row.Model,
		KeySet: row.KeyEnc != "", KeyLastFour: row.KeyLastFour, keyEnc: row.KeyEnc,
	}
	ini := &voiceTypingINI
	if ini.enabled.Has() {
		s.Enabled, s.SetInINI = ini.enabled.Value(), append(s.SetInINI, VoiceFieldEnabled)
	}
	for _, f := range []struct {
		name string
		ini  optional.Option[string]
		to   *string
	}{
		{VoiceFieldAddress, ini.address, &s.Address},
		{VoiceFieldLanguage, ini.language, &s.Language},
		{VoiceFieldWords, ini.words, &s.Words},
		{VoiceFieldModel, ini.model, &s.Model},
	} {
		if f.ini.Has() {
			*f.to, s.SetInINI = f.ini.Value(), append(s.SetInINI, f.name)
		}
	}
	if ini.key.Has() {
		k := ini.key.Value()
		s.key, s.keyEnc, s.KeySet, s.KeyLastFour = k, "", k != "", lastFour(k)
		s.SetInINI = append(s.SetInINI, VoiceFieldKey)
	} else if speech.Root(s.Address) != speech.Root(row.KeyFor) { // the key goes only to the server it was saved for
		s.keyEnc, s.KeySet, s.KeyLastFour = "", false, ""
	}
	if row.FoundAt == s.Address {
		s.Kind, s.FoundModel = row.Kind, row.FoundModel
	}
	return s, nil
}

func lastFour(key string) string {
	if utf8.RuneCountInString(key) < 8 { // too short to show any of it
		return ""
	}
	r := []rune(key)
	return string(r[len(r)-4:])
}

// VoiceTypingChange is a change to the setting: nil leaves a value as it is. Key "" removes the key.
type VoiceTypingChange struct {
	Enabled  *bool
	Address  *string
	Key      *string
	Language *string
	Words    *string
	Model    *string
}

// VoiceTypingInvalid is a value the setting can't take.
type VoiceTypingInvalid struct {
	Field string
	Err   error
}

func (e *VoiceTypingInvalid) Error() string { return e.Field + ": " + e.Err.Error() }

// VoiceTypingLocked is a change to a value app.ini sets.
type VoiceTypingLocked struct{ Field string }

func (e *VoiceTypingLocked) Error() string {
	return fmt.Sprintf("%s is set in app.ini ([anorak.voice_typing] %s), so it can only be changed there", e.Field, strings.ToUpper(e.Field))
}

// SaveVoiceTyping saves a change. A new address without a new key drops the saved key, which is sent only to the
// address it was saved for.
func SaveVoiceTyping(ctx context.Context, change *VoiceTypingChange) error {
	setup, err := GetVoiceTypingSetup(ctx)
	if err != nil {
		return err
	}
	for field, changed := range map[string]bool{
		VoiceFieldEnabled: change.Enabled != nil, VoiceFieldAddress: change.Address != nil, VoiceFieldKey: change.Key != nil,
		VoiceFieldLanguage: change.Language != nil, VoiceFieldWords: change.Words != nil, VoiceFieldModel: change.Model != nil,
	} {
		if changed && setup.Locked(field) {
			return &VoiceTypingLocked{Field: field}
		}
	}
	row, err := anorak_model.GetVoiceTyping(ctx)
	if err != nil {
		return err
	}
	if change.Enabled != nil {
		row.Enabled = *change.Enabled
	}
	if change.Address != nil {
		address := strings.TrimSpace(*change.Address)
		if address != "" {
			if err := speech.CheckAddress(address); err != nil {
				return &VoiceTypingInvalid{Field: VoiceFieldAddress, Err: err}
			}
		}
		if speech.Root(address) != speech.Root(row.URL) && change.Key == nil {
			row.KeyEnc, row.KeyLastFour, row.KeyFor = "", "", ""
		}
		row.URL = address
	}
	if change.Key != nil {
		key := strings.TrimSpace(*change.Key)
		if len(key) > maxVoiceKey || strings.ContainsFunc(key, unicode.IsControl) {
			return &VoiceTypingInvalid{Field: VoiceFieldKey, Err: errors.New("the key is at most 512 characters on one line")}
		}
		if row.KeyEnc, err = encryptKey(key); err != nil {
			return err
		}
		row.KeyLastFour, row.KeyFor = lastFour(key), row.URL
		if setup.Locked(VoiceFieldAddress) {
			row.KeyFor = setup.Address
		}
	}
	if change.Language != nil {
		if !speech.KnownLanguage(*change.Language) {
			return &VoiceTypingInvalid{Field: VoiceFieldLanguage, Err: errors.New("use a Whisper language code such as en, auto to detect it from the sound, or empty for each person's browser language")}
		}
		row.Language = *change.Language
	}
	if change.Words != nil {
		if row.Words = cleanWords(*change.Words); len(row.Words) > maxVoiceWords {
			return &VoiceTypingInvalid{Field: VoiceFieldWords, Err: errors.New("the words are at most 1000 characters together")}
		}
	}
	if change.Model != nil {
		model := strings.TrimSpace(*change.Model)
		if len(model) > maxVoiceModel || strings.ContainsFunc(model, func(r rune) bool { return !unicode.IsPrint(r) }) {
			return &VoiceTypingInvalid{Field: VoiceFieldModel, Err: errors.New("the model is at most 128 printable characters")}
		}
		row.Model = model
	}
	return anorak_model.SaveVoiceTyping(ctx, row)
}

// cleanWords is the words, trimmed, one comma and space between them.
func cleanWords(words string) string {
	var out []string
	for w := range strings.SplitSeq(words, ",") {
		if w = strings.Join(strings.Fields(w), " "); w != "" {
			out = append(out, w)
		}
	}
	return strings.Join(out, ", ")
}

// WithForm is the setup as an admin's form has it before saving: the typed values for the fields app.ini doesn't
// set. The saved key comes along only while the address is the saved one.
func (s *VoiceTypingSetup) WithForm(change *VoiceTypingChange) *VoiceTypingSetup {
	f := *s
	f.SetInINI = slices.Clone(s.SetInINI)
	if change.Address != nil && !s.Locked(VoiceFieldAddress) {
		f.Address = strings.TrimSpace(*change.Address)
	}
	if change.Key != nil && !s.Locked(VoiceFieldKey) {
		f.key, f.keyEnc = strings.TrimSpace(*change.Key), ""
	} else if speech.Root(f.Address) != speech.Root(s.Address) && !s.Locked(VoiceFieldKey) {
		f.key, f.keyEnc = "", ""
	}
	if change.Language != nil && !s.Locked(VoiceFieldLanguage) {
		f.Language = *change.Language
	}
	if change.Words != nil && !s.Locked(VoiceFieldWords) {
		f.Words = cleanWords(*change.Words)
	}
	if change.Model != nil && !s.Locked(VoiceFieldModel) {
		f.Model = strings.TrimSpace(*change.Model)
	}
	if f.Address != s.Address {
		f.Kind, f.FoundModel = "", ""
	}
	return &f
}

// ErrVoiceTypingNoAddress is a test or a call with no speech server address.
var ErrVoiceTypingNoAddress = errors.New("no speech server address is set")

// Transcribe writes a clip out through the speech server, waiting its turn in SpeechCalls, and remembers which kind
// of server answered. A failure is logged without the key or the sound.
func Transcribe(ctx context.Context, s *VoiceTypingSetup, wav []byte, prompt string) (*speech.Result, error) {
	return transcribe(ctx, s, wav, prompt, false)
}

// errSpeechBusy is a live call dropped because the speech server's queue is full.
var errSpeechBusy = errors.New("the speech server is busy")

// transcribe is Transcribe, or for a live call one that is dropped at once when SpeechCalls is full.
func transcribe(ctx context.Context, s *VoiceTypingSetup, wav []byte, prompt string, live bool) (*speech.Result, error) {
	if s.Address == "" {
		return nil, ErrVoiceTypingNoAddress
	}
	if err := speech.CheckAddress(s.Address); err != nil {
		return nil, &VoiceTypingInvalid{Field: VoiceFieldAddress, Err: err}
	}
	key, err := s.keyValue()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*speechCallTimeout) // the wait for a turn and the call
	defer cancel()
	var release func()
	if live {
		var ok bool
		if release, ok = SpeechCalls.TryTake(); !ok {
			return nil, errSpeechBusy
		}
	} else if release, err = SpeechCalls.Wait(ctx); err != nil {
		return nil, &speech.Error{Reason: speech.ReasonNoAnswer}
	}
	defer release()
	res, err := speechClient.Transcribe(ctx, speech.Request{
		Address: s.Address, Key: key, Kind: s.Kind, Model: s.Model, Language: s.Language, WAV: wav,
		Prompt: strings.TrimSpace(s.Words + " " + prompt),
	})
	if err != nil {
		if failed, ok := errors.AsType[*speech.Error](err); ok { // the reason only: a server's own words may repeat what it was sent
			log.Info("Voice typing: the speech server call failed: %s (%d)", failed.Reason, failed.Status)
		}
		return nil, err
	}
	if res.Kind != s.Kind || s.Model == "" && res.Model != s.FoundModel {
		found := res.Model
		if s.Model != "" {
			found = ""
		}
		// only for the address in use now, not a form's unsaved one or one changed since the call started
		if now, err := GetVoiceTypingSetup(ctx); err != nil || now.Address != s.Address {
			return res, nil
		}
		if err := anorak_model.SetVoiceTypingFound(ctx, s.Address, res.Kind, found); err != nil {
			log.Error("Voice typing: saving which kind of speech server answered: %v", err)
		}
	}
	return res, nil
}

// FindVoiceTypingKind asks the speech server once with a short silent clip, as a save does, so the next call goes
// to the right kind at once and the admin hears about a wrong address before anyone talks.
func FindVoiceTypingKind(ctx context.Context, s *VoiceTypingSetup) (*speech.Result, error) {
	return Transcribe(ctx, s, speech.Silence(detectClip), "")
}

func (s *VoiceTypingSetup) keyValue() (string, error) {
	if s.keyEnc == "" {
		return s.key, nil
	}
	key, err := decryptKey(s.keyEnc)
	if err != nil {
		return "", &VoiceTypingInvalid{Field: VoiceFieldKey, Err: errors.New("the saved key can't be read; type it again")}
	}
	return key, nil
}
