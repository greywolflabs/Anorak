// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	api "gitea.dev/modules/structs"
)

// subAgentsApart are the engines whose turn total leaves the turn's sub-agents out, so their own totals are added:
// Codex counts each sub-agent's thread apart, while Claude Code's session totals already hold its sub-agents'
//.
var subAgentsApart = []string{agent.EngineCodex}

// Usage token ranges.
const (
	TokensToday = "today"
	Tokens7d    = "7d"
	Tokens30d   = "30d"
)

const topTokenTasks = 10

// maxTurnTokens bounds a claim, far above any turn, so sums of every row a person has never overflow.
const maxTurnTokens = 1_000_000_000_000

func tokenClaim(n int64) int64 { return min(max(n, 0), maxTurnTokens) }

// recordTurnUsage writes a finished turn's usage row for the person whose sign-in ran it, live and for earlier turns
// alike: what the turn's turn.completed claims, zero when done or its claims are missing. The caller holds the task's
// row lock.
func recordTurnUsage(ctx context.Context, task *anorak_model.AgentTask, turnID string, ended time.Time, done *agent.TurnCompleted) error {
	turn, has, err := anorak_model.GetAgentTurn(ctx, turnID)
	if err != nil || !has {
		return err
	}
	row := &anorak_model.AgentTokenUsage{
		TurnID: turnID, UserID: turn.Identity.CredentialOwnerID, EndedUnix: ended.Unix(), RepoID: task.RepoID, TaskID: task.ID, Engine: turn.Identity.Engine,
	}
	if done != nil && done.Claims != nil {
		if agent.ValidModel(done.Claims.ModelReported) {
			row.Model = done.Claims.ModelReported
		}
		if u := done.Claims.Usage; u != nil {
			row.InputTokens, row.OutputTokens, row.CacheReadTokens = tokenClaim(u.InputTokens), tokenClaim(u.OutputTokens), tokenClaim(u.CacheReadTokens)
		}
	}
	if err := anorak_model.SetAgentTokenUsage(ctx, row); err != nil {
		return err
	}
	return anorak_model.SumAgentTokenUsageSubAgents(ctx, task.ID, turnID, subAgentsApart)
}

// UsageTokensRange checks a range a request names, 7d when it names none.
func UsageTokensRange(s string) (string, bool) {
	switch s {
	case "":
		return Tokens7d, true
	case TokensToday, Tokens7d, Tokens30d:
		return s, true
	}
	return "", false
}

// UsageTokensQuery checks the range and the IANA time zone a request names: 7d and UTC when it names none.
func UsageTokensQuery(rangeName, tz string) (string, *time.Location, string) {
	rng, ok := UsageTokensRange(rangeName)
	if !ok {
		return "", nil, "range is today, 7d or 30d"
	}
	if tz == "" {
		return rng, time.UTC, ""
	}
	loc, err := time.LoadLocation(tz)
	if err != nil || tz == "Local" {
		return "", nil, "tz is not an IANA time zone"
	}
	return rng, loc, ""
}

// UsageTokens sums the doer's usage rows over rng (UsageTokensRange) by day in loc, engine, model and task, as of now.
// Only the doer's own rows are read, and a task is named only while the doer can see it.
func UsageTokens(ctx context.Context, doer *user_model.User, publicOnly bool, rng string, loc *time.Location, now time.Time) (*api.AgentUsageTokens, error) {
	days := map[string]int{TokensToday: 1, Tokens7d: 7, Tokens30d: 30}[rng]
	y, m, d := now.In(loc).Date()
	from, to := time.Date(y, m, d-(days-1), 0, 0, 0, 0, loc), time.Date(y, m, d+1, 0, 0, 0, 0, loc)
	rows, err := anorak_model.AgentTokenUsageBetween(ctx, doer.ID, from.Unix(), to.Unix())
	if err != nil {
		return nil, err
	}
	out := &api.AgentUsageTokens{Range: rng, TimeZone: loc.String(), From: from, Total: &api.AgentTokenCounts{}, Days: make([]*api.AgentTokenDay, days), Models: []*api.AgentTokenModel{}, Tasks: []*api.AgentTokenTask{}}
	dayIndex := map[string]int{}
	for i := range out.Days {
		day := time.Date(y, m, d-(days-1)+i, 0, 0, 0, 0, loc).Format(time.DateOnly)
		out.Days[i], dayIndex[day] = &api.AgentTokenDay{Day: day, Engines: []*api.AgentTokenDayEngine{}}, i
	}
	type modelKey struct{ engine, model string }
	models := map[modelKey]*api.AgentTokenModel{}
	taskTokens := map[int64]int64{}
	for _, r := range rows {
		own := r.InputTokens + r.OutputTokens + r.CacheReadTokens
		all := own + r.SubAgentTokens
		t := out.Total
		t.Input, t.Output, t.CacheRead, t.SubAgents, t.Tokens = t.Input+r.InputTokens, t.Output+r.OutputTokens, t.CacheRead+r.CacheReadTokens, t.SubAgents+r.SubAgentTokens, t.Tokens+all
		day := out.Days[dayIndex[time.Unix(r.EndedUnix, 0).In(loc).Format(time.DateOnly)]]
		day.Tokens += all
		if i := slices.IndexFunc(day.Engines, func(e *api.AgentTokenDayEngine) bool { return e.Engine == r.Engine }); i >= 0 {
			day.Engines[i].Tokens += all
		} else {
			day.Engines = append(day.Engines, &api.AgentTokenDayEngine{Engine: r.Engine, Tokens: all})
		}
		mod := models[modelKey{r.Engine, r.Model}]
		if mod == nil {
			mod = &api.AgentTokenModel{Engine: r.Engine, Model: r.Model}
			models[modelKey{r.Engine, r.Model}] = mod
		}
		mod.Input, mod.Output, mod.CacheRead, mod.Tokens, mod.SubAgents = mod.Input+r.InputTokens, mod.Output+r.OutputTokens, mod.CacheRead+r.CacheReadTokens, mod.Tokens+own, mod.SubAgents+r.SubAgentTokens
		taskTokens[r.TaskID] += all
	}
	for _, day := range out.Days {
		slices.SortFunc(day.Engines, func(a, b *api.AgentTokenDayEngine) int { return strings.Compare(a.Engine, b.Engine) })
	}
	for _, mod := range models {
		if mod.Tokens > 0 {
			mod.CachedPercent = int(math.Round(float64(mod.CacheRead) * 100 / float64(mod.Tokens)))
		}
		out.Models = append(out.Models, mod)
	}
	slices.SortFunc(out.Models, func(a, b *api.AgentTokenModel) int {
		return cmp.Or(cmp.Compare(b.Tokens+b.SubAgents, a.Tokens+a.SubAgents), strings.Compare(a.Engine, b.Engine), strings.Compare(a.Model, b.Model))
	})
	if out.Tasks, err = topUsageTasks(ctx, doer, publicOnly, taskTokens); err != nil {
		return nil, err
	}
	return out, nil
}

// topUsageTasks are the tasks that used the most, each named only when it still exists and the doer can see it now.
func topUsageTasks(ctx context.Context, doer *user_model.User, publicOnly bool, tokens map[int64]int64) ([]*api.AgentTokenTask, error) {
	ids := make([]int64, 0, len(tokens))
	for id := range tokens {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b int64) int { return cmp.Or(cmp.Compare(tokens[b], tokens[a]), cmp.Compare(a, b)) })
	ids = ids[:min(len(ids), topTokenTasks)]
	tasks, repos, err := tasksWithRepos(ctx, ids)
	if err != nil {
		return nil, err
	}
	perms := newViewerPerms(doer, publicOnly)
	out := make([]*api.AgentTokenTask, 0, len(ids))
	for _, id := range ids {
		entry := &api.AgentTokenTask{Tokens: tokens[id]}
		out = append(out, entry)
		task := tasks[id]
		if task == nil || repos[task.RepoID] == nil {
			continue
		}
		repo := repos[task.RepoID]
		perm, err := perms.of(ctx, repo)
		if err != nil {
			return nil, err
		}
		if !CanReadAgents(ctx, perm) || TaskHidden(perm, task) {
			continue
		}
		entry.Task = &api.AgentTokenTaskRef{Index: task.Index, Title: task.Title, Repository: repo.FullName(), HTMLURL: repo.HTMLURL() + "/agents/" + strconv.FormatInt(task.Index, 10)}
	}
	return out, nil
}

// sumTurnSubAgents brings a turn's usage row up to its sub-agents' tokens after one of them answered, which may be
// after the turn ended.
func sumTurnSubAgents(ctx context.Context, taskID int64, turnID string) error {
	return anorak_model.SumAgentTokenUsageSubAgents(ctx, taskID, turnID, subAgentsApart)
}
