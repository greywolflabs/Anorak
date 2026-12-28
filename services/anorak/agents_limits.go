// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"maps"
	"math"
	"slices"
	"time"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"
)

// Two hosts' windows match when they reset within a minute of each other and their use is within matchPercent;
// paceMargin is how far from an even use still reads as on pace.
const (
	matchPercent = 2
	paceMargin   = 5
)

// hostLimits are a person's plan limit windows on an engine on one host, by window.
type hostLimits struct {
	host    *anorak_model.AgentRunner
	windows map[string]*anorak_model.AgentPlanLimit
}

// UsageLimits are the doer's plan limits on the hosts they may sign in on, one card per engine and group of hosts whose
// windows all match, as of now.
func UsageLimits(ctx context.Context, doer *user_model.User, now time.Time) (*api.AgentUsageLimits, error) {
	hosts, err := signInHosts(ctx, doer)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(hosts))
	for _, h := range hosts {
		ids = append(ids, h.ID)
	}
	rows, err := anorak_model.AgentPlanLimits(ctx, doer.ID, ids)
	if err != nil {
		return nil, err
	}
	byEngine := map[string][]*hostLimits{}
	for _, h := range hosts { // in the sign-ins page's order
		for _, r := range rows {
			if r.RunnerID != h.ID {
				continue
			}
			list := byEngine[r.Engine]
			if len(list) == 0 || list[len(list)-1].host != h {
				list = append(list, &hostLimits{host: h, windows: map[string]*anorak_model.AgentPlanLimit{}})
				byEngine[r.Engine] = list
			}
			list[len(list)-1].windows[r.Name] = r
		}
	}
	answer := &api.AgentUsageLimits{Engines: []*api.AgentLimitCard{}}
	for _, engine := range slices.Sorted(maps.Keys(byEngine)) {
		for _, group := range groupLimits(byEngine[engine]) {
			card := limitCard(engine, group, now)
			answer.Engines = append(answer.Engines, card)
			for _, w := range card.Windows {
				if answer.Checked == nil || w.Checked.Before(*answer.Checked) {
					answer.Checked = &w.Checked
				}
			}
		}
	}
	return answer, nil
}

// groupLimits puts each host in the first group whose every host's windows match its own, else in a new one.
func groupLimits(hosts []*hostLimits) [][]*hostLimits {
	var groups [][]*hostLimits
	for _, h := range hosts {
		i := slices.IndexFunc(groups, func(g []*hostLimits) bool {
			return !slices.ContainsFunc(g, func(o *hostLimits) bool { return !limitsMatch(h, o) })
		})
		if i < 0 {
			groups = append(groups, []*hostLimits{h})
		} else {
			groups[i] = append(groups[i], h)
		}
	}
	return groups
}

func limitsMatch(a, b *hostLimits) bool {
	if len(a.windows) != len(b.windows) {
		return false
	}
	for name, wa := range a.windows {
		wb := b.windows[name]
		if wb == nil || abs(int64(wa.ResetsUnix-wb.ResetsUnix)) >= 60 || abs(int64(wa.UsedPercent-wb.UsedPercent)) > matchPercent {
			return false
		}
	}
	return true
}

func abs(n int64) int64 { return max(n, -n) }

// limitCard shows each window as its latest check among the group's hosts said it.
func limitCard(engine string, group []*hostLimits, now time.Time) *api.AgentLimitCard {
	card := &api.AgentLimitCard{Engine: engine, Hosts: make([]*api.AgentLimitHost, 0, len(group)), Windows: []*api.AgentLimitWindow{}}
	for _, h := range group {
		card.Hosts = append(card.Hosts, &api.AgentLimitHost{ID: h.host.ID, Name: h.host.Name})
	}
	var latest *anorak_model.AgentPlanLimit
	live := false
	for name := range group[0].windows {
		var shown *anorak_model.AgentPlanLimit
		for _, h := range group {
			if w := h.windows[name]; shown == nil || w.CheckedUnix > shown.CheckedUnix {
				shown = w
			}
		}
		if latest == nil || shown.CheckedUnix > latest.CheckedUnix {
			latest = shown
		}
		w := limitWindow(shown, now)
		live = live || !w.ResetSinceCheck
		card.Windows = append(card.Windows, w)
	}
	slices.SortFunc(card.Windows, func(a, b *api.AgentLimitWindow) int {
		return cmp.Or(cmp.Compare(lengthOrder(a.Minutes), lengthOrder(b.Minutes)), cmp.Compare(a.Name, b.Name))
	})
	card.Limited = latest.PlanLimited && live
	return card
}

// util0 sorts a window of unknown length last.
func lengthOrder(minutes int) int {
	if minutes == 0 {
		return math.MaxInt
	}
	return minutes
}

// limitWindow is a window as of now: past its reset since its check, it says nothing of what is left.
func limitWindow(l *anorak_model.AgentPlanLimit, now time.Time) *api.AgentLimitWindow {
	resets := l.ResetsUnix.AsTime()
	w := &api.AgentLimitWindow{Name: l.Name, Label: l.Label, Minutes: l.Minutes, ResetsAt: resets, Checked: l.CheckedUnix.AsTime()}
	if !now.Before(resets) {
		w.ResetSinceCheck = true
		return w
	}
	used, left := l.UsedPercent, max(0, 100-l.UsedPercent)
	w.UsedPercent, w.LeftPercent, w.Limited = &used, &left, l.Limited
	if l.Minutes > 0 {
		length := time.Duration(l.Minutes) * time.Minute
		pace := int(math.Round(min(max(1-float64(resets.Sub(now))/float64(length), 0), 1) * 100))
		w.PacePercent = &pace
		switch {
		case abs(int64(used-pace)) <= paceMargin:
			w.Pace = "on_pace"
		case used < pace:
			w.Pace = "under_pace"
		default:
			w.Pace = "ahead_of_pace"
		}
	}
	return w
}
