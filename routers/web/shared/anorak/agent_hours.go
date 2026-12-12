// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"gitea.dev/modules/templates"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplAgentHours templates.TplName = "shared/agent_hours"

// The chart heights the mockup draws (docs/anorak/design/activity/agent-activity.html), less the value line and padding.
const (
	hoursRoomPhaseRepo = (270 - 18 - 22) * 0.62
	hoursRoomPhaseSite = 230 - 18 - 22
	hoursRoomBusy      = 150 - 18 - 22
	hoursRoomPulls     = 124 - 18 - 22
)

var hoursPhaseKeys = [...]string{"plan", "build", "review", "fix", "node"}

type hoursView struct {
	Repo       bool
	Range      int
	Empty      bool
	Columns    int
	Density    string // weekly or dense, for the bars' gaps
	Values     bool   // 30 one-day bars leave their values to the tooltip
	TotalHours int64
	Tasks      int
	Pct        [len(hoursPhaseKeys)]int
	BusyDay    string
	BusyPct    int
	Pulls      *anorak_service.HoursPulls
	PullsTotal int
	Labels     []string
	Legend     []hoursSeg
	Phase      []hoursCol
	Busy       []hoursCol
	PullCols   []hoursCol
	TaskRows   []hoursRow
	Repos      []hoursRow
}

type hoursCol struct {
	Value  string
	Title  string // the tooltip's heading
	Left   bool   // the tooltip opens to the left, near the right edge
	Segs   []hoursSeg
	Track  float64 // a busy bar's height out of 24 hours
	Height float64
}

type hoursSeg struct {
	Key    string
	Name   string
	Height float64
	Value  string
}

type hoursRow struct {
	Name    string
	Link    string
	Split   []hoursSeg // widths in percent
	Hours   string
	Reviews int
	Pull    *anorak_service.HoursTaskPull
	Busy    string
	Pulls   anorak_service.HoursPulls
	Tasks   int
}

// AgentHours serves an agent activity page: the frame first, then, asked again with the viewer's time zone (which only
// the browser knows), its numbers as a fragment.
func AgentHours(ctx *context.Context, scope anorak_service.HoursScope, page templates.TplName) {
	rng := anorak_service.HoursRange(ctx.FormString("range"))
	ctx.Data["HoursRange"] = rng
	if !ctx.FormBool("fragment") {
		ctx.HTML(http.StatusOK, page)
		return
	}
	loc := time.UTC
	if tz := ctx.FormString("tz"); tz != "" && tz != "Local" {
		if l, err := time.LoadLocation(tz); err == nil {
			loc = l
		}
	}
	now := time.Now()
	rep, err := anorak_service.AgentHours(ctx, scope, rng, loc, now)
	if err != nil {
		ctx.ServerError("AgentHours", err)
		return
	}
	ctx.Data["Hours"] = buildHoursView(ctx, rep, scope.Repo != nil, loc)
	ctx.Data["HoursRanges"] = []int{7, 30, 90}
	ctx.HTML(http.StatusOK, tplAgentHours)
}

// nonZero is a bar's value, left out for an empty bar
func nonZero(some bool, value string) string {
	if some {
		return value
	}
	return ""
}

func hoursText(seconds int64) string { return fmt.Sprintf("%.1f h", float64(seconds)/3600) }

func sum(s [len(hoursPhaseKeys)]int64) (n int64) {
	for _, x := range s {
		n += x
	}
	return n
}

func percents(s [len(hoursPhaseKeys)]int64) (out [len(hoursPhaseKeys)]int) {
	if t := sum(s); t > 0 {
		for i, x := range s {
			out[i] = int(math.Round(float64(x) / float64(t) * 100))
		}
	}
	return out
}

func buildHoursView(ctx *context.Context, rep *anorak_service.HoursReport, repo bool, loc *time.Location) *hoursView {
	total := sum(rep.Seconds)
	v := &hoursView{
		Repo: repo, Range: rep.Range, Empty: total == 0, Columns: len(rep.Buckets), Values: rep.Range != 30,
		TotalHours: int64(math.Round(float64(total) / 3600)), Tasks: rep.Tasks, Pct: percents(rep.Seconds),
		BusyDay: fmt.Sprintf("%.1f", float64(rep.BusyPerDay)/3600), BusyPct: int(math.Round(float64(rep.BusyPerDay) / 86400 * 100)),
		Pulls: rep.Pulls,
	}
	if v.Empty {
		return v
	}
	switch rep.Range {
	case 30:
		v.Density = "dense"
	case 90:
		v.Density = "weekly"
	}
	if rep.Pulls != nil {
		v.PullsTotal = rep.Pulls.ByAgents + rep.Pulls.ByPeople
	}
	names := make([]string, len(hoursPhaseKeys))
	for i, k := range hoursPhaseKeys {
		names[i] = ctx.Locale.TrString("agents.hours.phase." + k)
		v.Legend = append(v.Legend, hoursSeg{Key: k, Name: names[i]})
	}

	room := float64(hoursRoomPhaseSite)
	if repo {
		room = hoursRoomPhaseRepo
	}
	var maxPhase int64
	maxPulls := 0
	for _, b := range rep.Buckets {
		maxPhase = max(maxPhase, sum(b.Seconds))
		if b.Pulls != nil {
			maxPulls = max(maxPulls, b.Pulls.ByAgents+b.Pulls.ByPeople)
		}
	}
	for i, b := range rep.Buckets {
		day, _ := time.ParseInLocation(time.DateOnly, b.Day, loc)
		last := i == len(rep.Buckets)-1
		left := i >= len(rep.Buckets)/2 // the right half's tooltips open leftwards, inside the chart
		var label, title string
		switch {
		case rep.Weekly: // the month only where it changes, so 13 labels fit half a page
			label = day.Format("2")
			if i == 0 || day.AddDate(0, 0, -7).Month() != day.Month() {
				label = day.Format("Jan 2")
			}
			title = ctx.Locale.TrString("agents.hours.week_of", day.Format("2 Jan"))
		case last:
			label = ctx.Locale.TrString("agents.hours.today")
			title = label
		case rep.Range == 30:
			label = day.Format("2")
			title = day.Format("Mon 2 Jan")
		default:
			label = day.Format("Mon 2")
			title = day.Format("Mon 2 Jan")
		}
		v.Labels = append(v.Labels, label)

		t := sum(b.Seconds)
		col := hoursCol{Value: nonZero(t > 0, hoursText(t)), Title: title + " · " + hoursText(t), Left: left}
		for p, s := range b.Seconds {
			col.Segs = append(col.Segs, hoursSeg{Key: hoursPhaseKeys[p], Name: names[p], Height: float64(s) / float64(maxPhase) * room, Value: hoursText(s)})
		}
		v.Phase = append(v.Phase, col)

		v.Busy = append(v.Busy, hoursCol{Value: nonZero(b.Busy > 0, hoursText(b.Busy)), Title: title, Left: left, Track: hoursRoomBusy, Height: float64(b.Busy) / 86400 * hoursRoomBusy})

		if b.Pulls != nil {
			n := b.Pulls.ByAgents + b.Pulls.ByPeople
			col := hoursCol{Value: nonZero(n > 0, strconv.Itoa(n)), Title: title, Left: left}
			if maxPulls > 0 {
				col.Segs = []hoursSeg{
					{Key: "byagent", Height: float64(b.Pulls.ByAgents) / float64(maxPulls) * hoursRoomPulls, Value: strconv.Itoa(b.Pulls.ByAgents)},
					{Key: "bypeople", Height: float64(b.Pulls.ByPeople) / float64(maxPulls) * hoursRoomPulls, Value: strconv.Itoa(b.Pulls.ByPeople)},
				}
			}
			v.PullCols = append(v.PullCols, col)
		}
	}

	split := func(s [len(hoursPhaseKeys)]int64) []hoursSeg {
		out := make([]hoursSeg, len(hoursPhaseKeys))
		t := float64(sum(s))
		for p, x := range s {
			out[p] = hoursSeg{Key: hoursPhaseKeys[p], Name: names[p], Height: float64(x) / t * 100, Value: hoursText(x)}
		}
		return out
	}
	for _, t := range rep.TopTasks {
		v.TaskRows = append(v.TaskRows, hoursRow{Name: t.Title, Link: t.Link, Split: split(t.Seconds), Hours: hoursText(sum(t.Seconds)), Reviews: t.Reviews, Pull: t.Pull})
	}
	for _, r := range rep.Repos {
		v.Repos = append(v.Repos, hoursRow{
			Name: r.FullName, Link: r.Link, Split: split(r.Seconds), Hours: hoursText(sum(r.Seconds)),
			Busy: hoursText(r.BusyPerDay), Pulls: r.Pulls, Tasks: r.Tasks,
		})
	}
	return v
}
