// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package codex

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
)

// limitsTimeout bounds a turn's read of the limits, which goes on beside the turn.
const limitsTimeout = 10 * time.Second

// RateLimitsResult is what the runner reads of account/rateLimits/read: never the account's id.
type RateLimitsResult struct {
	RateLimits           RateLimitSnapshot            `json:"rateLimits"`
	RateLimitsByLimitID  map[string]RateLimitSnapshot `json:"rateLimitsByLimitId"`
	OrdinaryUsageAllowed *bool                        `json:"ordinaryUsageAllowed"`
}

// RateLimitsUpdated is account/rateLimits/updated: one bucket, with only what changed.
type RateLimitsUpdated struct {
	RateLimits RateLimitSnapshot `json:"rateLimits"`
}

type RateLimitSnapshot struct {
	LimitID   string           `json:"limitId"`
	LimitName string           `json:"limitName"`
	Primary   *RateLimitWindow `json:"primary"`
	Secondary *RateLimitWindow `json:"secondary"`
	// RateLimitReachedType is set while the bucket refuses work, such as rate_limit_reached.
	RateLimitReachedType *string `json:"rateLimitReachedType"`
}

type RateLimitWindow struct {
	UsedPercent        int    `json:"usedPercent"`
	WindowDurationMins int    `json:"windowDurationMins"`
	ResetsAt           *int64 `json:"resetsAt"`
}

// windows are a bucket's windows that name their reset.
func (b RateLimitSnapshot) windows() []agent.LimitWindow {
	var out []agent.LimitWindow
	for part, w := range map[string]*RateLimitWindow{"primary": b.Primary, "secondary": b.Secondary} {
		name := agent.LimitName(cmp.Or(b.LimitID, "codex"), part)
		if w == nil || w.ResetsAt == nil || *w.ResetsAt <= 0 || name == "" {
			continue
		}
		out = append(out, agent.LimitWindow{
			Name: name, Label: agent.LimitLabel(b.LimitName), UsedPercent: min(max(w.UsedPercent, 0), 1000),
			Minutes: max(w.WindowDurationMins, 0), Resets: *w.ResetsAt, Limited: w.UsedPercent >= 100,
		})
	}
	// a bucket of one model carries its refusal on a window, not the plan's: the fullest, which Codex doesn't name
	if agent.LimitLabel(b.LimitName) != "" && b.RateLimitReachedType != nil && len(out) > 0 && !slices.ContainsFunc(out, func(w agent.LimitWindow) bool { return w.Limited }) {
		fullest := slices.MinFunc(out, func(x, y agent.LimitWindow) int {
			return cmp.Or(cmp.Compare(y.UsedPercent, x.UsedPercent), cmp.Compare(x.Resets, y.Resets))
		})
		out[slices.Index(out, fullest)].Limited = true
	}
	return out
}

// refuses says the bucket refuses all work: one with a name is of one model, whose limit leaves the others running.
func (b RateLimitSnapshot) refuses() bool {
	return b.RateLimitReachedType != nil && agent.LimitLabel(b.LimitName) == ""
}

// limits are a read's windows, nil when it has none; Limited is Codex saying the plan refuses work now.
func (r *RateLimitsResult) limits() *runner.Limits {
	buckets := r.RateLimitsByLimitID
	if len(buckets) == 0 {
		buckets = map[string]RateLimitSnapshot{r.RateLimits.LimitID: r.RateLimits}
	}
	l := &runner.Limits{}
	limited := r.OrdinaryUsageAllowed != nil && !*r.OrdinaryUsageAllowed
	for _, id := range slices.Sorted(maps.Keys(buckets)) {
		b := buckets[id]
		b.LimitID = cmp.Or(b.LimitID, id)
		l.Windows = append(l.Windows, b.windows()...)
		limited = limited || b.refuses()
	}
	if len(l.Windows) == 0 {
		return nil
	}
	if r.OrdinaryUsageAllowed != nil || limited {
		l.Limited = &limited
	}
	return l
}

// limits are an update's windows. Its account fields may be missing from it, so only a bucket said to refuse work says
// whether the plan does.
func (u *RateLimitsUpdated) limits() *runner.Limits {
	l := &runner.Limits{Windows: u.RateLimits.windows()}
	if len(l.Windows) == 0 {
		return nil
	}
	if u.RateLimits.refuses() {
		limited := true
		l.Limited = &limited
	}
	return l
}

// noLimits is a read Codex refuses as the sign-in has no plan limits, as when signed out or with an API key.
func noLimits(err error) bool {
	rpc, ok := errors.AsType[*RPCError](err)
	return ok && rpc.Code == rpcInvalidRequest
}

// readLimits asks the app-server the plan's limits: none for a sign-in that isn't on a plan.
func readLimits(ctx context.Context, conn *Conn) (*runner.Limits, error) {
	var res RateLimitsResult
	if err := conn.Call(ctx, MethodRateLimitsRead, nil, &res); err != nil {
		if noLimits(err) {
			return &runner.Limits{}, nil
		}
		return nil, fmt.Errorf("ask codex the plan's limits: %w", err)
	}
	return res.limits(), nil
}

// ReadLimits asks the app-server, run as the person start runs it for, their plan's limits.
func (e *Engine) ReadLimits(ctx context.Context, start runner.ProbeStart) (*runner.Limits, error) {
	proc, err := start(ctx, "app-server")
	if err != nil {
		return nil, err
	}
	conn := NewConn(proc.Stdin, proc.Stdout, nil)
	defer func() {
		_ = conn.Close()
		_ = proc.Stop()
		_ = proc.Wait()
	}()
	go func() {
		for range conn.Notifications() {
		}
	}()
	if err := conn.Call(ctx, MethodInitialize, &InitializeParams{
		ClientInfo: ClientInfo{Name: "Anorak", Title: "Anorak", Version: e.ClientVersion},
	}, &InitializeResult{}); err != nil {
		return nil, fmt.Errorf("ask codex the plan's limits: %w", err)
	}
	if err := conn.Notify(ctx, MethodInitialized, nil); err != nil {
		return nil, fmt.Errorf("ask codex the plan's limits: %w", err)
	}
	return readLimits(ctx, conn)
}

// sessionLimits reads the plan's limits as the session opens, beside the turn, and hands them to the runner on the
// session's loop, but for the windows an update named first, which is newer.
func (s *session) sessionLimits(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limitsTimeout)
	defer cancel()
	l, err := readLimits(ctx, s.conn)
	if err != nil || l == nil || len(l.Windows) == 0 {
		return
	}
	_ = s.inOrder(ctx, func() {
		if l = notUpdated(l, s.limitsUpdated); s.exit == nil && l != nil {
			s.send(runner.Output{Limits: l})
		}
	})
}

func (s *session) rateLimitsUpdated(n *Notification) {
	var u RateLimitsUpdated
	if json.Unmarshal(n.Params, &u) != nil {
		return
	}
	if l := u.limits(); l != nil {
		if s.limitsUpdated == nil {
			s.limitsUpdated = map[string]bool{}
		}
		for _, w := range l.Windows {
			s.limitsUpdated[w.Name] = true
		}
		if l.Limited != nil {
			s.limitsUpdated[limitedKey] = true
		}
		s.send(runner.Output{Limits: l})
	}
}

// limitedKey marks an update that said whether the account is limited; no window is named so.
const limitedKey = ""

// notUpdated is a read without what updates already said, nil when no window is left.
func notUpdated(l *runner.Limits, updated map[string]bool) *runner.Limits {
	out := &runner.Limits{Limited: l.Limited}
	if updated[limitedKey] {
		out.Limited = nil
	}
	for _, w := range l.Windows {
		if !updated[w.Name] {
			out.Windows = append(out.Windows, w)
		}
	}
	if len(out.Windows) == 0 {
		return nil
	}
	return out
}
