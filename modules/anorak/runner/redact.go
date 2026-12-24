// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"maps"
	"slices"
	"sync"

	"gitea.dev/modules/anorak/agent"
)

// redactor holds what every sanitizer of the runner redacts: the built-in rules, the admin's, which the server sends
// on registration and every heartbeat, and the exact secrets of the attempts running now, such as their git tokens.
// Nothing leaves the runner unsanitized: not what it sends, not its log, not the errors it returns.
type redactor struct {
	mu      sync.RWMutex
	rules   []agent.Rule
	admin   []agent.RedactRule
	gen     int // counts rule changes, so attempts take new rules up at once
	secrets map[string]int
}

func newRedactor() *redactor {
	return &redactor{rules: slices.Clone(agent.BuiltinRules), secrets: map[string]int{}}
}

// setAdminRules replaces the admin's rules. The server checked them, so one that doesn't compile here means the
// builds differ; it keeps the rules it had rather than redact less.
func (r *redactor) setAdminRules(admin []agent.RedactRule) error {
	rules := slices.Clone(agent.BuiltinRules)
	for _, a := range admin {
		rule, err := agent.CompileRule(a.Name, a.Pattern)
		if err != nil {
			return err
		}
		rules = append(rules, rule)
	}
	r.mu.Lock()
	if !slices.Equal(r.admin, admin) {
		r.rules, r.admin = rules, slices.Clone(admin)
		r.gen++
	}
	r.mu.Unlock()
	return nil
}

func (r *redactor) generation() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.gen
}

func (r *redactor) register(secret string) {
	r.mu.Lock()
	r.secrets[secret]++
	r.mu.Unlock()
}

func (r *redactor) unregister(secret string) {
	r.mu.Lock()
	if r.secrets[secret]--; r.secrets[secret] <= 0 {
		delete(r.secrets, secret)
	}
	r.mu.Unlock()
}

// forget drops an ended turn's secrets, but for its model server's key when the turn may have started an app: that app
// may print the key while no turn uses it, and the key stays good. A lease's own tokens have a built-in rule.
func (r *redactor) forget(lease *agent.Lease) {
	for _, s := range leaseSecrets(lease) {
		if s != "" && !(lease.AppTools && lease.ModelServer != nil && s == lease.ModelServer.Key) {
			r.unregister(s)
		}
	}
}

func (r *redactor) sanitizer() (*agent.Sanitizer, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return agent.NewSanitizer(r.rules, slices.Collect(maps.Keys(r.secrets))...)
}

func (r *redactor) string(s string) string {
	san, err := r.sanitizer()
	if err != nil {
		return "[anorak: redaction failed]"
	}
	return san.String(s)
}

// sanitizeError returns err with its text redacted. It keeps no wrapped error, so nothing unsanitized can be reached
// through it.
func (r *redactor) sanitizeError(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(r.string(err.Error()))
}

// SanitizeError redacts an error with the built-in rules, for what the runner reports before it has the admin's.
func SanitizeError(err error) error {
	return newRedactor().sanitizeError(err)
}

// logWriter redacts each write before it reaches out. The runner's logger writes one record per call.
type logWriter struct {
	r   *redactor
	mu  sync.Mutex
	out io.Writer
}

func (w *logWriter) Write(p []byte) (int, error) {
	s := w.r.string(string(p))
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := io.WriteString(w.out, s); err != nil {
		return 0, err
	}
	return len(p), nil
}

// maxStderrLine is how much of a line without an end the log of a program's standard error holds.
const maxStderrLine = 16 * 1024

// stderrLog logs a program's standard error a line at a time. It redacts the output as one stream, so a secret split
// across writes or lines is redacted all the same, and takes up new rules at once, as attempts do.
type stderrLog struct {
	mu   sync.Mutex
	r    *redactor
	gen  int
	st   *agent.Stream // nil once closed
	line []byte
	log  *slog.Logger
}

func newStderrLog(r *redactor, log *slog.Logger) *stderrLog {
	w := &stderrLog{r: r, gen: r.generation(), log: log} // before the sanitizer, so a change in between is taken up later
	san, err := r.sanitizer()
	if err != nil {
		log.Error("standard error dropped: redaction failed", "err", err)
		return w
	}
	w.st = san.Stream()
	return w
}

// refresh drops what the old stream held back, which the old rules judged, and redacts what waits for its line end
// with the new rules, before the log escapes it into another form.
func (w *stderrLog) refresh() {
	gen := w.r.generation()
	if gen == w.gen {
		return
	}
	san, err := w.r.sanitizer()
	if err != nil {
		w.log.Error("new redaction rules", "err", err)
		return
	}
	w.st, w.gen, w.line = san.Stream(), gen, []byte(san.String(string(w.line)))
}

func (w *stderrLog) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.st != nil {
		w.refresh()
		w.emit(w.st.Write(p), false)
	}
	return len(p), nil
}

// Close logs what was held back. Later writes are dropped.
func (w *stderrLog) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.st != nil {
		w.refresh()
		w.emit(w.st.Flush(), true)
		w.st = nil
	}
}

func (w *stderrLog) emit(b []byte, end bool) {
	w.line = append(w.line, b...)
	for len(w.line) > 0 {
		n := bytes.IndexByte(w.line, '\n')
		next := n + 1
		if n < 0 {
			if !end && len(w.line) < maxStderrLine {
				return
			}
			n, next = len(w.line), len(w.line)
		}
		w.log.Info("engine stderr", "line", string(bytes.TrimSuffix(w.line[:n], []byte("\r"))))
		w.line = w.line[next:]
	}
}
