// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package speech

import (
	"encoding/binary"
	"errors"
	"time"

	_ "embed"
)

// The sound every server is sent: 16 kHz mono 16-bit PCM, which whisper.cpp's server and OpenAI-style ones both take.
const (
	SampleRate     = 16000
	BytesPerSecond = SampleRate * 2
)

// Sample is the clip Test with a sample sends: 11 seconds of John F. Kennedy's 1961 inaugural address, a work of the
// US government in the public domain, as whisper.cpp ships it in samples/jfk.wav.
//
//go:embed sample.wav
var Sample []byte

// SampleLanguage is Sample's, sent with it while the setting is each person's browser language, which a sample has none of.
const SampleLanguage = "en"

// SampleText is what Sample says.
const SampleText = "And so, my fellow Americans, ask not what your country can do for you, ask what you can do for your country."

// ErrWAV is a clip that isn't 16 kHz mono 16-bit PCM WAV.
var ErrWAV = errors.New("the clip must be a WAV file of 16 kHz mono 16-bit sound")

// CheckWAV reports whether b is a WAV file of 16 kHz mono 16-bit PCM sound with some sound in it, and how long it is.
func CheckWAV(b []byte) (time.Duration, error) {
	if len(b) < 12 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return 0, ErrWAV
	}
	pcm := false
	for rest := b[12:]; len(rest) >= 8; {
		id, size := string(rest[0:4]), int(binary.LittleEndian.Uint32(rest[4:8]))
		rest = rest[8:]
		if size > len(rest) {
			if id == "data" && pcm && len(rest) > 0 { // a recorder that never wrote the final size
				size = len(rest)
			} else {
				return 0, ErrWAV
			}
		}
		switch id {
		case "fmt ":
			if size < 16 {
				return 0, ErrWAV
			}
			pcm = binary.LittleEndian.Uint16(rest[0:2]) == 1 && binary.LittleEndian.Uint16(rest[2:4]) == 1 &&
				binary.LittleEndian.Uint32(rest[4:8]) == SampleRate && binary.LittleEndian.Uint16(rest[14:16]) == 16
		case "data":
			if !pcm || size < 2 {
				return 0, ErrWAV
			}
			return time.Duration(size) * time.Second / BytesPerSecond, nil
		}
		rest = rest[min(len(rest), size+size%2):]
	}
	return 0, ErrWAV
}

// WAV wraps 16 kHz mono 16-bit little-endian PCM in a WAV header.
func WAV(pcm []byte) []byte {
	b := make([]byte, 44, 44+len(pcm))
	copy(b[0:], "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(36+len(pcm))) //nolint:gosec // clips are minutes long, far below 4 GiB
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1) // PCM
	binary.LittleEndian.PutUint16(b[22:], 1) // mono
	binary.LittleEndian.PutUint32(b[24:], SampleRate)
	binary.LittleEndian.PutUint32(b[28:], BytesPerSecond)
	binary.LittleEndian.PutUint16(b[32:], 2)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], uint32(len(pcm))) //nolint:gosec // as above
	return append(b, pcm...)
}

// Silence is a WAV clip of d of silence, which finds the kind of a server without sending anyone's voice.
func Silence(d time.Duration) []byte {
	return WAV(make([]byte, int(d*BytesPerSecond/time.Second)&^1))
}
