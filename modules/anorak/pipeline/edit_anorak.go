// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"errors"
	"strings"

	"go.yaml.in/yaml/v4"
)

// AnorakBlock is a pipeline file's top-level anorak: block: Status, the commit status it posts ("" for the file's name),
// CancelOlder, and RunsHere, a shared pipeline repository's pipeline that also runs there on its on: events.
type AnorakBlock struct {
	Status      string
	CancelOlder bool
	RunsHere    bool
}

// RunsHereOf reads a pipeline file's anorak.runs-here, false when it isn't true or the file can't be read.
func RunsHereOf(content []byte) bool {
	var doc struct {
		Anorak struct {
			RunsHere bool `yaml:"runs-here"`
		} `yaml:"anorak"`
	}
	_ = yaml.Unmarshal(content, &doc) // a file that can't be read runs nowhere
	return doc.Anorak.RunsHere
}

// SetAnorakBlock writes a pipeline file's anorak: block; false values are left out, and a block left with nothing goes.
// A new block goes after on:.
func SetAnorakBlock(content []byte, b AnorakBlock) ([]byte, error) {
	status := b.Status
	if strings.ContainsAny(status, "\r\n") {
		return nil, errors.New("a status is one line")
	}
	e, err := openDoc(content, "anorak", "a pipeline file must be a block mapping")
	if err != nil {
		return nil, err
	}
	var entries []kv
	if status != "" {
		entries = append(entries, kv{"status", status})
	}
	if b.CancelOlder {
		entries = append(entries, kv{"cancel-older", "true"})
	}
	if b.RunsHere {
		entries = append(entries, kv{"runs-here", "true"})
	}
	at := keyIndex(e.root, "jobs")
	if i := keyIndex(e.root, "anorak"); i >= 0 {
		at = -1
		if i+2 < len(e.root.Content) {
			at = i + 2
		}
		if err := e.removeKey(e.root, e.want, "anorak"); err != nil {
			return nil, err
		}
	} else if len(entries) == 0 {
		return content, nil
	} else if j := keyIndex(e.root, "on"); j >= 0 && j+2 < len(e.root.Content) {
		at = j + 2
	}
	if len(entries) > 0 {
		if err := e.insertEntry(e.root, at, "anorak", entries); err != nil {
			return nil, err
		}
		e.want["anorak"] = wantOf(entries)
	}
	return e.finish()
}
