// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package upgrade

import (
	"os"
	"path/filepath"
	"strings"
)

// Result is status/result: one upgrade's outcome, written by the helper as root.
type Result struct {
	ID           int64  `json:"id"` // the start's unix time, also the time on steps' first line
	Version      string `json:"version"`
	From         string `json:"from"`
	Outcome      string `json:"outcome"`
	Reason       string `json:"reason,omitempty"`
	Snapshot     string `json:"snapshot,omitempty"`
	Error        string `json:"error,omitempty"`
	RestoreError string `json:"restoreError,omitempty"`
	Started      int64  `json:"started"`
	Finished     int64  `json:"finished"`
}

// The outcomes in status/result.
const (
	OutcomeRunning       = "running"
	OutcomeUpgraded      = "upgraded"
	OutcomeFailedBefore  = "failed-before-change"
	OutcomeRestored      = "restored"
	OutcomeRestoreFailed = "restore-failed"
	OutcomeInterrupted   = "interrupted"
	OutcomeUnknown       = "unknown"
)

// Ended reports a result that is no longer running.
func (r *Result) Ended() bool { return r != nil && r.ID > 0 && r.Outcome != OutcomeRunning }

// Refusal is a line of status/refused.
type Refusal struct {
	At         int64  `json:"at"`
	Reason     string `json:"reason"`
	Version    string `json:"version,omitempty"`
	Newest     string `json:"newest,omitempty"`
	RetryAfter int64  `json:"retryAfter,omitempty"`
	line       string
}

// Step is a line of status/steps.
type Step struct {
	At   int64
	Name string
}

// Status is what the helper's status folder holds now.
type Status struct {
	Result  *Result
	Steps   []Step
	Refused []Refusal
	Hold    bool
}

const (
	maxStatusFile = 64 * 1024
	maxLog        = 128 * 1024 // the helper keeps 64 KiB; room for its last lines
)

// ReadStatus reads the helper's status folder; a missing or unsafe file reads as nothing.
func ReadStatus() *Status {
	st := &Status{}
	if data, err := readCapped(filepath.Join(statusDir(), "result"), maxStatusFile); err == nil {
		kv := keyValues(data)
		st.Result = &Result{
			ID: unix(kv["id"]), Version: kv["version"], From: kv["from"], Outcome: kv["outcome"], Reason: kv["reason"],
			Snapshot: kv["snapshot"], Error: kv["error"], RestoreError: kv["restore_error"],
			Started: unix(kv["started"]), Finished: unix(kv["finished"]),
		}
		if st.Result.ID == 0 {
			st.Result = nil
		}
	}
	if data, err := readCapped(filepath.Join(statusDir(), "steps"), maxStatusFile); err == nil {
		for line := range strings.Lines(string(data)) {
			at, name, ok := strings.Cut(strings.TrimSpace(line), " ")
			if ok && unix(at) > 0 {
				st.Steps = append(st.Steps, Step{At: unix(at), Name: name})
			}
		}
	}
	if data, err := readCapped(filepath.Join(statusDir(), "refused"), maxStatusFile); err == nil {
		for line := range strings.Lines(string(data)) {
			line = strings.TrimSpace(line)
			kv := map[string]string{}
			for field := range strings.FieldsSeq(line) {
				if k, v, ok := strings.Cut(field, "="); ok {
					kv[k] = v
				}
			}
			if r := (Refusal{At: unix(kv["at"]), Reason: kv["reason"], Version: kv["version"], Newest: kv["newest"], RetryAfter: unix(kv["retry_after"]), line: line}); r.At > 0 && r.Reason != "" {
				st.Refused = append(st.Refused, r)
			}
		}
	}
	_, err := os.Lstat(filepath.Join(Base, "hold"))
	st.Hold = err == nil
	return st
}

// StepsOf are the steps of the upgrade with that id: the steps file is the last upgrade's, which starts with its id.
func (st *Status) StepsOf(id int64) []string {
	if len(st.Steps) == 0 || st.Steps[0].At != id {
		return nil
	}
	names := make([]string, 0, len(st.Steps))
	for _, s := range st.Steps {
		names = append(names, s.Name)
	}
	return names
}

// ReadLog is the last of the helper's log, at most 64 KiB.
func ReadLog() string {
	data, err := readCapped(filepath.Join(statusDir(), "log"), maxLog)
	if err != nil {
		return ""
	}
	return string(data)
}
