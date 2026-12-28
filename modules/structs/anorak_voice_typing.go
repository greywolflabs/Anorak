// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

// VoiceTypingSettings is the instance's voice typing setting: the speech server people's voice goes to. The key is
// never part of it.
type VoiceTypingSettings struct {
	// whether people get a mic in the prompt boxes
	Enabled bool `json:"enabled"`
	// the speech server's address, http:// or https://
	Address string `json:"address"`
	// whether a key is saved or set in app.ini
	KeySet bool `json:"key_set"`
	// the key's last four characters, empty for a key under eight
	KeyLastFour string `json:"key_last_four"`
	// a Whisper language code such as en, auto to detect it from the sound, or empty for each person's browser language
	Language string `json:"language"`
	// words it should know, comma separated
	Words string `json:"words"`
	// the model OpenAI-style servers are asked for, empty to pick one the server lists
	Model string `json:"model"`
	// the kind of server that answered at this address last: openai or whispercpp, empty before one did
	Kind string `json:"kind"`
	// the model Anorak picked for an OpenAI-style server when model is empty
	FoundModel string `json:"found_model"`
	// the fields app.ini's [anorak.voice_typing] sets, which only app.ini can change
	SetInINI []string `json:"set_in_ini"`
}

// EditVoiceTypingOption changes the voice typing setting. A field left out stays as it is.
type EditVoiceTypingOption struct {
	Enabled *bool `json:"enabled"`
	// http:// or https://, without a user or password; a new address drops the saved key unless key comes along
	Address *string `json:"address"`
	// sent only to the address, stored encrypted, never shown again; empty removes it
	Key      *string `json:"key"`
	Language *string `json:"language"`
	Words    *string `json:"words"`
	Model    *string `json:"model"`
}

// VoiceTypingSaved is the voice typing setting after a change, and what the speech server answered to a short
// silent clip
type VoiceTypingSaved struct {
	Settings VoiceTypingSettings `json:"settings"`
	// empty while no address is set
	Check *VoiceTypingTestResult `json:"check,omitempty"`
}

// VoiceTypingTestResult is what a speech server heard in a test clip
type VoiceTypingTestResult struct {
	// whether the speech server answered
	OK bool `json:"ok"`
	// what it heard
	Text string `json:"text"`
	// how long the call took
	TookMS int64 `json:"took_ms"`
	// openai or whispercpp
	Kind string `json:"kind"`
	// the model asked for, OpenAI-style servers only
	Model string `json:"model"`
	// why the call failed: no_answer, key_wrong, not_speech_server, redirect or server_error
	Reason string `json:"reason,omitempty"`
	// the failure in plain words
	Message string `json:"message,omitempty"`
}
