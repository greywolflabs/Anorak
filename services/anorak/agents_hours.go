// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/modules/anorak/agent"

	"xorm.io/builder"
)

// The phases agent hours are split into, in the order the pages draw them.
const (
	HoursPlan = iota
	HoursBuild
	HoursReview
	HoursFix
	HoursNode
	hoursPhases
)

const hoursTopTasks = 5

// HoursScope is what an agent hours report reads: one repository as a viewer with Perm sees it, or the whole site.
type HoursScope struct {
	Repo *repo_model.Repository
	Perm access_model.Permission
}

// HoursReport is how agents spent their time over the last 7, 30 or 90 days, all times in seconds.
type HoursReport struct {
	Range   int                `json:"range"`
	Weekly  bool               `json:"weekly"` // a bucket per week, from Monday
	Buckets []HoursBucket      `json:"buckets"`
	Seconds [hoursPhases]int64 `json:"seconds"`
	Tasks   int                `json:"tasks"`
	// BusyPerDay is the average time a day with at least one turn running, over the range's days before today
	BusyPerDay int64       `json:"busy_per_day"`
	Pulls      *HoursPulls `json:"pulls,omitempty"` // nil when the viewer can't read pull requests
	TopTasks   []HoursTask `json:"top_tasks,omitempty"`
	Repos      []HoursRepo `json:"repos,omitempty"`
}

type HoursBucket struct {
	Day     string             `json:"day"` // its first day, in the viewer's time zone
	Seconds [hoursPhases]int64 `json:"seconds"`
	Busy    int64              `json:"busy"` // a week's is the average of its days before today, or today's alone
	Pulls   *HoursPulls        `json:"pulls,omitempty"`
}

type HoursPulls struct {
	ByAgents int `json:"by_agents"`
	ByPeople int `json:"by_people"`
}

type HoursTask struct {
	Index   int64              `json:"index"`
	Title   string             `json:"title"`
	Link    string             `json:"link"`
	Seconds [hoursPhases]int64 `json:"seconds"`
	Reviews int                `json:"reviews"` // its review turns in the range
	Pull    *HoursTaskPull     `json:"pull,omitempty"`
}

type HoursTaskPull struct {
	Index int64  `json:"index"`
	Link  string `json:"link"`
	State string `json:"state"` // open, merged or closed
}

type HoursRepo struct {
	FullName   string             `json:"full_name"`
	Link       string             `json:"link"` // its Agents page
	Seconds    [hoursPhases]int64 `json:"seconds"`
	BusyPerDay int64              `json:"busy_per_day"`
	Pulls      HoursPulls         `json:"pulls"`
	Tasks      int                `json:"tasks"`
}

type span struct{ from, to int64 }

// hoursDays are the range's days in loc, oldest first, each with its start; the last one is today.
func hoursDays(days int, loc *time.Location, now time.Time) []time.Time {
	y, m, d := now.In(loc).Date()
	out := make([]time.Time, days)
	for i := range out {
		out[i] = time.Date(y, m, d-(days-1-i), 0, 0, 0, 0, loc)
	}
	return out
}

// HoursRange is the range a page asks for: 7, 30 or 90 days, 7 for anything else.
func HoursRange(s string) int {
	switch s {
	case "30":
		return 30
	case "90":
		return 90
	}
	return 7
}

// AgentHours reports where agent time went in scope over the last rng days (HoursRange), with days in loc. A repo
// counts only the tasks the viewer could open: pipeline steps need Actions read, and unlisted ones are never listed.
func AgentHours(ctx context.Context, scope HoursScope, rng int, loc *time.Location, now time.Time) (*HoursReport, error) {
	rep := &HoursReport{Range: rng, Weekly: rng == 90}
	ndays := rng
	if rep.Weekly { // 13 weeks, the last the current one
		wd := (int(now.In(loc).Weekday()) + 6) % 7
		ndays = 12*7 + wd + 1
	}
	days := hoursDays(ndays, loc, now)
	start, end := days[0].Unix(), now.Unix()
	dayEnd := func(i int) int64 {
		if i+1 < len(days) {
			return days[i+1].Unix()
		}
		return end
	}

	if scope.Repo != nil {
		j, err := resolveAgentJournal(ctx, scope.Repo)
		if err != nil {
			return nil, err
		}
		if err := j.stably(ctx, func() error { return catchUpChangedTasksIn(ctx, scope.Repo, j) }); err != nil {
			return nil, err
		}
	}

	cond := builder.Gt{"anorak_agent_turn.started_unix": 0}.And(builder.Lt{"anorak_agent_turn.started_unix": end},
		builder.Or(builder.Eq{"anorak_agent_turn.ended_unix": 0}, builder.Gt{"anorak_agent_turn.ended_unix": start}))
	if scope.Repo != nil {
		cond = cond.And(builder.Eq{"anorak_agent_turn.repo_id": scope.Repo.ID})
		if !scope.Perm.CanRead(unit_model.TypeActions) {
			cond = cond.And(builder.Eq{"anorak_agent_task.node_run_id": 0})
		}
		if !scope.Perm.CanRead(unit_model.TypePullRequests) {
			cond = cond.And(builder.Eq{"anorak_agent_task.pull_id": 0})
		}
	}
	var turns []*anorak_model.AgentTurn
	if err := db.GetEngine(ctx).Table("anorak_agent_turn").Select("anorak_agent_turn.*").
		Join("INNER", "anorak_agent_task", "anorak_agent_task.id = anorak_agent_turn.task_id").Where(cond).Find(&turns); err != nil {
		return nil, err
	}

	firstReview, err := firstReviews(ctx, turns)
	if err != nil {
		return nil, err
	}

	daySeconds := make([][hoursPhases]int64, len(days))
	taskSeconds := map[int64]*[hoursPhases]int64{}
	taskReviews := map[int64]int{}
	taskRepo := map[int64]int64{}
	repoSeconds := map[int64]*[hoursPhases]int64{}
	repoSpans := map[int64][]span{}
	var all []span
	for _, t := range turns {
		phase := turnPhase(t, firstReview[t.TaskID])
		spans := activeSpans(t, start, end)
		var counted int64
		for _, s := range spans {
			for i := range days {
				if o := overlap(s, span{days[i].Unix(), dayEnd(i)}); o > 0 {
					daySeconds[i][phase] += o
					counted += o
				}
			}
		}
		if counted == 0 {
			continue
		}
		all = append(all, spans...)
		repoSpans[t.RepoID] = append(repoSpans[t.RepoID], spans...)
		if taskSeconds[t.TaskID] == nil {
			taskSeconds[t.TaskID] = new([hoursPhases]int64)
		}
		if repoSeconds[t.RepoID] == nil {
			repoSeconds[t.RepoID] = new([hoursPhases]int64)
		}
		taskSeconds[t.TaskID][phase] += counted
		repoSeconds[t.RepoID][phase] += counted
		rep.Seconds[phase] += counted
		taskRepo[t.TaskID] = t.RepoID
		if t.Mode == agent.PhaseReview {
			taskReviews[t.TaskID]++
		}
	}
	rep.Tasks = len(taskSeconds)

	dayBusy := busyPerDay(all, days, dayEnd)
	rep.BusyPerDay = averageBusy(dayBusy)

	var pulls []mergedPull
	canPulls := scope.Repo == nil || scope.Perm.CanRead(unit_model.TypePullRequests)
	if canPulls {
		if pulls, err = mergedPulls(ctx, scope.Repo, start, end); err != nil {
			return nil, err
		}
		rep.Pulls = &HoursPulls{}
	}
	dayPulls := make([]HoursPulls, len(days))
	repoPulls := map[int64]*HoursPulls{}
	for _, p := range pulls {
		i, _ := slices.BinarySearchFunc(days, p.MergedUnix, func(d time.Time, t int64) int { return cmp.Compare(d.Unix(), t) })
		if i == len(days) || days[i].Unix() > p.MergedUnix {
			i--
		}
		if repoPulls[p.BaseRepoID] == nil {
			repoPulls[p.BaseRepoID] = &HoursPulls{}
		}
		for _, c := range []*HoursPulls{&dayPulls[i], rep.Pulls, repoPulls[p.BaseRepoID]} {
			if p.ByAgents {
				c.ByAgents++
			} else {
				c.ByPeople++
			}
		}
	}

	// buckets: a day each, or a week each from Monday
	step := 1
	if rep.Weekly {
		step = 7
	}
	for i := 0; i < len(days); i += step {
		b := HoursBucket{Day: days[i].Format(time.DateOnly)}
		var full, fullBusy int64
		for k := i; k < min(i+step, len(days)); k++ {
			for p := range hoursPhases {
				b.Seconds[p] += daySeconds[k][p]
			}
			if k < len(days)-1 {
				full++
				fullBusy += dayBusy[k]
			}
			if canPulls {
				if b.Pulls == nil {
					b.Pulls = &HoursPulls{}
				}
				b.Pulls.ByAgents += dayPulls[k].ByAgents
				b.Pulls.ByPeople += dayPulls[k].ByPeople
			}
		}
		if full > 0 {
			b.Busy = fullBusy / full
		} else {
			b.Busy = dayBusy[len(days)-1]
		}
		rep.Buckets = append(rep.Buckets, b)
	}

	if scope.Repo != nil {
		if rep.TopTasks, err = topTasks(ctx, scope, taskSeconds, taskReviews, canPulls); err != nil {
			return nil, err
		}
		return rep, nil
	}
	if rep.Repos, err = topRepos(ctx, repoSeconds, repoSpans, repoPulls, taskRepo, days, dayEnd); err != nil {
		return nil, err
	}
	return rep, nil
}

// firstReviews gives the seq of each task's first review turn, over all its turns.
func firstReviews(ctx context.Context, turns []*anorak_model.AgentTurn) (map[int64]int64, error) {
	ids := make([]int64, 0, len(turns))
	for _, t := range turns {
		if t.Mode == agent.PhaseBuild {
			ids = append(ids, t.TaskID)
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	out := map[int64]int64{}
	for chunk := range slices.Chunk(ids, 500) {
		var rows []struct {
			TaskID int64
			Seq    int64
		}
		if err := db.GetEngine(ctx).Table("anorak_agent_turn").Select("task_id, MIN(seq) AS seq").
			Where(builder.In("task_id", chunk).And(builder.Eq{"mode": agent.PhaseReview})).GroupBy("task_id").Find(&rows); err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[r.TaskID] = r.Seq
		}
	}
	return out, nil
}

// turnPhase sorts a turn: a build turn after its task's first review is fixing, as a fix turn is.
func turnPhase(t *anorak_model.AgentTurn, firstReview int64) int {
	switch t.Mode {
	case agent.PhasePlan:
		return HoursPlan
	case agent.PhaseReview:
		return HoursReview
	case agent.PhaseNode:
		return HoursNode
	}
	if t.Fix != nil || firstReview > 0 && t.Seq > firstReview {
		return HoursFix
	}
	return HoursBuild
}

// TurnSeconds is how long the turn ran up to now, less the time it waited on an answer, as agent hours count it.
func TurnSeconds(t *anorak_model.AgentTurn, now int64) int64 {
	if t.StartedUnix == 0 { // from before turns kept their times, which agent hours leave out too
		return 0
	}
	var n int64
	for _, s := range activeSpans(t, t.StartedUnix, now) {
		n += s.to - s.from
	}
	return n
}

// activeSpans is the time the turn ran within [start, end): from its start to its end, or end while it runs, less
// its waits.
func activeSpans(t *anorak_model.AgentTurn, start, end int64) []span {
	to := end
	if t.EndedUnix > 0 {
		to = min(t.EndedUnix, end)
	}
	cur := max(t.StartedUnix, start)
	var out []span
	for _, w := range t.Waits {
		wto := w.To
		if wto == 0 {
			wto = to
		}
		if w.From > cur {
			out = append(out, span{cur, min(w.From, to)})
		}
		cur = max(cur, wto)
	}
	if cur < to {
		out = append(out, span{cur, to})
	}
	return slices.DeleteFunc(out, func(s span) bool { return s.to <= s.from })
}

func overlap(a, b span) int64 {
	return max(0, min(a.to, b.to)-max(a.from, b.from))
}

// busyPerDay is, for each day, the time at least one of spans ran: two at once count once.
func busyPerDay(spans []span, days []time.Time, dayEnd func(int) int64) []int64 {
	merged := mergeSpans(spans)
	out := make([]int64, len(days))
	for i := range days {
		d := span{days[i].Unix(), dayEnd(i)}
		for _, s := range merged {
			out[i] += overlap(s, d)
		}
	}
	return out
}

func mergeSpans(spans []span) []span {
	s := slices.Clone(spans)
	slices.SortFunc(s, func(a, b span) int { return cmp.Compare(a.from, b.from) })
	var out []span
	for _, x := range s {
		if n := len(out); n > 0 && x.from <= out[n-1].to {
			out[n-1].to = max(out[n-1].to, x.to)
		} else {
			out = append(out, x)
		}
	}
	return out
}

// averageBusy averages the days before today, today alone when there are none.
func averageBusy(dayBusy []int64) int64 {
	if len(dayBusy) == 1 {
		return dayBusy[0]
	}
	var sum int64
	for _, b := range dayBusy[:len(dayBusy)-1] {
		sum += b
	}
	return sum / int64(len(dayBusy)-1)
}

type mergedPull struct {
	BaseRepoID int64
	MergedUnix int64
	ByAgents   bool
}

// mergedPulls lists the pull requests merged into repo (nil: any) in [start, end). By agents: one from an agent task's
// branch, one a pipeline step's open_pull_request made, or one from a task's branch in a CI repo.
func mergedPulls(ctx context.Context, repo *repo_model.Repository, start, end int64) ([]mergedPull, error) {
	byAgents := "CASE WHEN EXISTS (SELECT 1 FROM anorak_agent_task t WHERE t.repo_id = pull_request.head_repo_id AND t.branch = pull_request.head_branch AND t.branch <> '')" +
		" OR EXISTS (SELECT 1 FROM anorak_node_tool_call c WHERE c.tool = 'open_pull_request' AND c.written_id = pull_request.issue_id)" +
		" OR EXISTS (SELECT 1 FROM anorak_agent_ci_branch b WHERE b.pull_id = pull_request.id) THEN 1 ELSE 0 END"
	cond := builder.Eq{"has_merged": true}.And(builder.Gte{"merged_unix": start}, builder.Lt{"merged_unix": end})
	if repo != nil {
		cond = cond.And(builder.Eq{"base_repo_id": repo.ID})
	}
	var rows []struct {
		BaseRepoID int64
		MergedUnix int64
		ByAgents   int
	}
	if err := db.GetEngine(ctx).Table("pull_request").Select("base_repo_id, merged_unix, " + byAgents + " AS by_agents").Where(cond).Find(&rows); err != nil {
		return nil, err
	}
	out := make([]mergedPull, len(rows))
	for i, r := range rows {
		out[i] = mergedPull{BaseRepoID: r.BaseRepoID, MergedUnix: r.MergedUnix, ByAgents: r.ByAgents == 1}
	}
	return out, nil
}

// topTasks lists the listed tasks with the most agent time, never their chat.
func topTasks(ctx context.Context, scope HoursScope, seconds map[int64]*[hoursPhases]int64, reviews map[int64]int, withPulls bool) ([]HoursTask, error) {
	ids := make([]int64, 0, len(seconds))
	for id := range seconds {
		ids = append(ids, id)
	}
	var tasks []*anorak_model.AgentTask
	if err := db.GetEngine(ctx).In("id", ids).And("unlisted = ?", false).Find(&tasks); err != nil {
		return nil, err
	}
	slices.SortFunc(tasks, func(a, b *anorak_model.AgentTask) int {
		return cmp.Or(cmp.Compare(total(seconds[b.ID]), total(seconds[a.ID])), cmp.Compare(b.Index, a.Index))
	})
	tasks = tasks[:min(len(tasks), hoursTopTasks)]
	out := make([]HoursTask, 0, len(tasks))
	for _, task := range tasks {
		row := HoursTask{
			Index: task.Index, Title: task.Title, Seconds: *seconds[task.ID], Reviews: reviews[task.ID],
			Link: scope.Repo.Link() + "/agents/" + strconv.FormatInt(task.Index, 10),
		}
		if withPulls && task.PRIndex > 0 {
			pr, err := issues_model.GetPullRequestByIndex(ctx, scope.Repo.ID, task.PRIndex)
			if err != nil && !issues_model.IsErrPullRequestNotExist(err) {
				return nil, err
			}
			if err == nil {
				state := "open"
				if pr.HasMerged {
					state = "merged"
				} else if pr.Issue.IsClosed {
					state = "closed"
				}
				row.Pull = &HoursTaskPull{Index: task.PRIndex, Link: scope.Repo.Link() + "/pulls/" + strconv.FormatInt(task.PRIndex, 10), State: state}
			}
		}
		out = append(out, row)
	}
	return out, nil
}

// topRepos lists every repository with agent time, the most first.
func topRepos(ctx context.Context, seconds map[int64]*[hoursPhases]int64, spans map[int64][]span, pulls map[int64]*HoursPulls,
	taskRepo map[int64]int64, days []time.Time, dayEnd func(int) int64,
) ([]HoursRepo, error) {
	ids := make([]int64, 0, len(seconds))
	for id := range seconds {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b int64) int {
		return cmp.Or(cmp.Compare(total(seconds[b]), total(seconds[a])), cmp.Compare(a, b))
	})
	repos, err := repo_model.GetRepositoriesMapByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	tasks := map[int64]int{}
	for _, r := range taskRepo {
		tasks[r]++
	}
	out := make([]HoursRepo, 0, len(ids))
	for _, id := range ids {
		repo := repos[id]
		if repo == nil {
			continue
		}
		row := HoursRepo{
			FullName: repo.FullName(), Link: repo.Link() + "/activity/agents", Seconds: *seconds[id], Tasks: tasks[id],
			BusyPerDay: averageBusy(busyPerDay(spans[id], days, dayEnd)),
		}
		if p := pulls[id]; p != nil {
			row.Pulls = *p
		}
		out = append(out, row)
	}
	return out, nil
}

func total(s *[hoursPhases]int64) (n int64) {
	for _, x := range s {
		n += x
	}
	return n
}
