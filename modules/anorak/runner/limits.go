// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"io"
	"maps"
	"slices"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// limitsEvery is how often the host asks an engine that says them between turns a signed-in person's plan limits,
// counted from the last ask or turn report, and limitsTimeout how long one ask may take.
var (
	limitsEvery   = 10 * time.Minute
	limitsTimeout = 30 * time.Second
)

// limitState is a sign-in's plan limits as the engine last said each window.
type limitState struct {
	limited   bool
	limitedAt time.Time // the read that said limited
	windows   map[string]limitWindow
	asked     time.Time // the last ask or report, whatever it found
}

type limitWindow struct {
	agent.LimitWindow
	read time.Time
}

// signedInLocked reports whether the host's last check found k signed in on a plan, the only sign-in with limits. The
// caller holds r.mu.
func (r *Runner) signedInLocked(k connKey) bool {
	c, ok := r.connections[k]
	return ok && c.Connected && c.Login == agent.LoginSubscription
}

// setLimits keeps what an engine said of k's plan limits in a read that began at read, each window unless a later read
// said it, as a turn's report while an ask was under way; and nothing once k is no longer signed in on a plan, as for a
// turn or an ask that ended after a sign-out.
func (r *Runner) setLimits(k connKey, l *Limits, read time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.signedInLocked(k) {
		return
	}
	st := r.limits[k]
	if st == nil {
		st = &limitState{windows: map[string]limitWindow{}}
		r.limits[k] = st
	}
	if read.After(st.asked) {
		st.asked = read
	}
	if l == nil {
		return
	}
	if l.Limited != nil && !read.Before(st.limitedAt) {
		st.limited, st.limitedAt = *l.Limited, read
	}
	wholeRefused := func() bool {
		return slices.ContainsFunc(slices.Collect(maps.Values(st.windows)), func(w limitWindow) bool {
			return w.Limited && w.Label == "" && !w.read.Before(st.limitedAt) // a window as old as the plan's refusal or newer
		})
	}
	refused := wholeRefused()
	for _, w := range l.Windows {
		had, ok := st.windows[w.Name]
		switch {
		case ok && read.Before(had.read):
			continue
		case !ok && len(st.windows) >= agent.MaxLimitWindows:
			r.log.Warn("an engine's limit window past the most a sign-in keeps, not reported", "engine", k.engine, "window", w.Name)
			continue
		}
		if l.NoRefusals && ok && had.Limited && read.Unix() < had.Resets {
			w.Limited, w.Resets = true, had.Resets // the turn's reset time is to the second
		}
		st.windows[w.Name] = limitWindow{LimitWindow: w, read: read}
	}
	if l.NoRefusals && st.limited && refused && !read.Before(st.limitedAt) && !wholeRefused() {
		st.limited, st.limitedAt = false, read
	}
}

// dropLimitsLocked forgets the plan limits of the sign-ins keep refuses. The caller holds r.mu.
func (r *Runner) dropLimitsLocked(keep func(connKey) bool) {
	maps.DeleteFunc(r.limits, func(k connKey, _ *limitState) bool { return !keep(k) })
}

// limitPageLocked is a heartbeat's page of the plan limits within room bytes: all of them, or in turns going on from the
// sign-in after the last one sent. The caller holds r.mu.
func (r *Runner) limitPageLocked(now time.Time, room int) []agent.LimitReport {
	keys := slices.SortedFunc(maps.Keys(r.limits), cmpConnKey)
	if len(keys) == 0 {
		return nil
	}
	start, _ := slices.BinarySearchFunc(keys, r.limitsNext, cmpConnKey)
	var page []agent.LimitReport
	used := 2 // the list's brackets
	for i := range min(len(keys), agent.MaxLimitReports) {
		k := keys[(start+i)%len(keys)]
		report, ok := r.limitReportLocked(k, now)
		if !ok {
			continue
		}
		b, _ := json.Marshal(report)
		if used+len(b)+1 > room {
			r.limitsNext = k
			return page
		}
		used += len(b) + 1
		page = append(page, report)
	}
	r.limitsNext = keys[(start+min(len(keys), agent.MaxLimitReports))%len(keys)]
	return page
}

func (r *Runner) limitReportLocked(k connKey, now time.Time) (agent.LimitReport, bool) {
	st := r.limits[k]
	report := agent.LimitReport{Person: k.person, Engine: k.engine, Limited: st.limited}
	for _, name := range slices.Sorted(maps.Keys(st.windows)) {
		w := st.windows[name]
		w.Age = int64(now.Sub(w.read) / time.Second)
		if w.Age > agent.MaxLimitAge {
			continue
		}
		report.Windows = append(report.Windows, w.LimitWindow)
	}
	if len(report.Windows) == 0 {
		return report, false
	}
	if err := agent.ValidateLimitReport(report); err != nil {
		r.log.Warn("plan limits the server wouldn't take, not reported", "person", k.person, "engine", k.engine, "err", err)
		return report, false
	}
	return report, true
}

// askLimits asks each engine that says them between turns the plan limits of each person signed in to it on a plan
// whose last ask or turn report is limitsEvery old, a few at a time, as each person, in the folder probes run in.
func (r *Runner) askLimits(ctx context.Context) {
	sb, ok := r.sandbox.(ProbeSandbox)
	if !ok {
		return
	}
	now := time.Now()
	due := map[connKey]LimitsReader{}
	r.mu.Lock()
	for k := range r.connections {
		reader, ok := r.engineMap()[k.engine].(LimitsReader)
		if !ok || !r.signedInLocked(k) {
			continue
		}
		if st := r.limits[k]; st == nil || now.Sub(st.asked) >= limitsEvery {
			due[k] = reader
		}
	}
	r.mu.Unlock()
	slots := make(chan struct{}, connectionChecksAtOnce)
	var wg sync.WaitGroup
	defer wg.Wait()
	for _, k := range slices.SortedFunc(maps.Keys(due), cmpConnKey) {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		wg.Go(func() {
			defer func() { <-slots }()
			askCtx, cancel := context.WithTimeout(ctx, limitsTimeout)
			defer cancel()
			began := time.Now()
			l, err := due[k].ReadLimits(askCtx, func(ctx context.Context, args ...string) (*Process, error) {
				return sb.StartProbe(ctx, k.person, io.Discard, k.engine, args...)
			})
			if err != nil {
				if ctx.Err() == nil {
					r.log.Warn("ask an engine a plan's limits", "person", k.person, "engine", k.engine, "err", err)
				}
				r.setLimits(k, nil, began) // the windows keep their own read times
				return
			}
			r.setLimits(k, l, began)
		})
	}
}
