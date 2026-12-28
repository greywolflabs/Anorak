// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"math"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

func (f *agentsFixture) usage(turnID string) *anorak_model.AgentTokenUsage {
	row, has, err := db.Get[anorak_model.AgentTokenUsage](f.ctx, builder.Eq{"turn_id": turnID})
	require.NoError(f.t, err)
	if !has {
		return nil
	}
	return row
}

func completedEvent(turn, model string, usage *agent.Usage) RunnerEvent {
	return runnerEvent(agent.KindTurnCompleted, turn, agent.TurnCompleted{Claims: &agent.RunnerClaims{ModelReported: model, Usage: usage}})
}

// TestAgentTokenUsageRows: a finished turn's row is written as it is projected, for its credential owner, once however
// often it is sent; Codex adds its sub-agents' tokens and Claude doesn't, also for one that answers later; the fill gives
// an earlier turn the same row, never replaces a live one, and counts a turn whose completion the journal lost as zero.
func TestAgentTokenUsageRows(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentTokenUsage)))

	claudeIndex := f.create()
	attempt, gen := f.lease(claudeIndex)
	claudeTurn := f.task(claudeIndex).TurnID
	done := completedEvent(claudeTurn, "claude-opus", &agent.Usage{InputTokens: 100, OutputTokens: 20, CacheReadTokens: 300})
	f.ingest(claudeIndex, attempt, gen, subAgentCallEvent(claudeTurn, "c1", "", "Reader"),
		runnerEvent(agent.KindToolResult, claudeTurn, agent.ToolResult{CallID: "c1", Status: agent.ToolOK, SubAgent: &agent.SubAgentResult{Tokens: 500}}), done)
	f.ingest(claudeIndex, attempt, gen, done)
	row := f.usage(claudeTurn)
	require.NotNil(t, row)
	assert.Equal(t, int64(2), row.UserID)
	assert.Equal(t, f.task(claudeIndex).ID, row.TaskID)
	assert.Equal(t, [5]any{"claude", "claude-opus", int64(100), int64(20), int64(300)}, [5]any{row.Engine, row.Model, row.InputTokens, row.OutputTokens, row.CacheReadTokens})
	assert.Zero(t, row.SubAgentTokens, "Claude's turn total holds its sub-agents already")
	n, err := db.GetEngine(f.ctx).Count(new(anorak_model.AgentTokenUsage))
	require.NoError(t, err)
	assert.Equal(t, int64(1), n, "the completion sent again counts once")
	now, err := UsageTokens(f.ctx, f.user, false, TokensToday, time.UTC, time.Now())
	require.NoError(t, err)
	assert.Equal(t, int64(420), now.Total.Tokens, "in the totals at once")

	codexIndex := f.create()
	attempt, gen = f.lease(codexIndex)
	codexTask := f.task(codexIndex)
	turn, _, err := anorak_model.GetAgentTurn(f.ctx, codexTask.TurnID)
	require.NoError(t, err)
	turn.Identity.Engine = agent.EngineCodex
	_, err = db.GetEngine(f.ctx).ID(turn.ID).Cols("identity").Update(turn)
	require.NoError(t, err)
	f.ingest(codexIndex, attempt, gen, subAgentCallEvent(codexTask.TurnID, "c1", "", "Reader"),
		runnerEvent(agent.KindToolResult, codexTask.TurnID, agent.ToolResult{CallID: "c1", Status: agent.ToolOK, SubAgent: &agent.SubAgentResult{Tokens: 700}}),
		completedEvent(codexTask.TurnID, "", &agent.Usage{InputTokens: 50, OutputTokens: 5}))
	row = f.usage(codexTask.TurnID)
	require.NotNil(t, row)
	assert.Empty(t, row.Model, "the engine didn't say")
	assert.Equal(t, int64(700), row.SubAgentTokens, "Codex counts its sub-agents apart")

	// a sub-agent that answers after its turn ended, as a rebuild replays it: summed again, never added twice
	late := func(task *anorak_model.AgentTask) {
		require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentSubAgent{OwnerID: 2, RepoID: f.repo.ID, TaskID: task.ID, Seq: 999, TurnID: task.TurnID, CallID: "late", Status: anorak_model.SubAgentRunning}))
		data, err := json.Marshal(agent.ToolResult{CallID: "late", Status: agent.ToolOK, SubAgent: &agent.SubAgentResult{Tokens: 300}})
		require.NoError(t, err)
		for range 2 {
			require.NoError(t, projectSubAgents(f.ctx, f.repo, task, &agent.Envelope{Kind: agent.KindToolResult, Turn: task.TurnID, Seq: 1000, Time: time.Now(), Data: data}))
		}
	}
	late(f.task(codexIndex))
	assert.Equal(t, int64(1000), f.usage(codexTask.TurnID).SubAgentTokens)
	late(f.task(claudeIndex))
	assert.Zero(t, f.usage(claudeTurn).SubAgentTokens, "never for Claude")

	// the fill gives an earlier turn what the live write gave it
	live := f.usage(codexTask.TurnID)
	_, err = db.GetEngine(f.ctx).Where("turn_id = ?", codexTask.TurnID).Delete(new(anorak_model.AgentTokenUsage))
	require.NoError(t, err)
	tokenFillCursor.Store(0)
	require.NoError(t, FillAgentTokenUsage(f.ctx, time.Now()))
	filled := f.usage(codexTask.TurnID)
	require.NotNil(t, filled)
	filled.ID = live.ID
	assert.Equal(t, live, filled)

	// a fill that read before a live write took the lock leaves the live row as it is
	_, err = db.GetEngine(f.ctx).Where("turn_id = ?", claudeTurn).Cols("input_tokens").Update(&anorak_model.AgentTokenUsage{InputTokens: 999})
	require.NoError(t, err)
	var completedSeq int64
	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentEvent)).Where("turn_id = ? AND kind = ?", claudeTurn, agent.KindTurnCompleted).Cols("seq").Get(&completedSeq)
	require.NoError(t, err)
	claude := &tokenFillTurn{TurnID: claudeTurn, TaskID: f.task(claudeIndex).ID, EndedUnix: 1700000000, Seq: completedSeq}
	require.NoError(t, fillTurnUsage(f.ctx, map[int64]journalRead{}, claude))
	assert.Equal(t, int64(999), f.usage(claudeTurn).InputTokens)

	// a completion the journal doesn't hold counts as zero, dated by its turn's end
	_, err = db.GetEngine(f.ctx).Where("turn_id = ?", claudeTurn).Delete(new(anorak_model.AgentTokenUsage))
	require.NoError(t, err)
	claude.Seq = 1 // its task.created
	require.NoError(t, fillTurnUsage(f.ctx, map[int64]journalRead{}, claude))
	row = f.usage(claudeTurn)
	require.NotNil(t, row)
	assert.Equal(t, [3]int64{1700000000, 0, 0}, [3]int64{row.EndedUnix, row.InputTokens, row.CacheReadTokens})

	// so does one whose repo's journals are missing
	_, err = db.GetEngine(f.ctx).Where("turn_id = ?", claudeTurn).Delete(new(anorak_model.AgentTokenUsage))
	require.NoError(t, err)
	require.NoError(t, fillTurnUsage(f.ctx, map[int64]journalRead{f.repo.ID: {err: errJournalMissing}}, claude))
	require.NotNil(t, f.usage(claudeTurn))

	// a claim far past any turn is bounded, so sums can't overflow
	require.NoError(t, recordTurnUsage(f.ctx, f.task(claudeIndex), claudeTurn, time.Now(), &agent.TurnCompleted{Claims: &agent.RunnerClaims{Usage: &agent.Usage{InputTokens: math.MaxInt64, OutputTokens: -5}}}))
	row = f.usage(claudeTurn)
	assert.Equal(t, [2]int64{maxTurnTokens, 0}, [2]int64{row.InputTokens, row.OutputTokens})

	// a task deleted after the fill picked its turn gets no row
	_, err = db.GetEngine(f.ctx).Where("turn_id = ?", claudeTurn).Delete(new(anorak_model.AgentTokenUsage))
	require.NoError(t, err)
	claude.TaskID = 999_999_999
	require.NoError(t, fillTurnUsage(f.ctx, map[int64]journalRead{}, claude))
	assert.Nil(t, f.usage(claudeTurn))
}

// TestUsageTokens sums a person's own rows at read time, by day in the time zone asked, with a task named only while
// they can see it.
func TestUsageTokens(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentTokenUsage)))
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, 2))
	t.Cleanup(func() { require.NoError(t, anorak_model.DeleteAgentRowsByRepo(context.Background(), 2)) })
	visible := f.task(f.create())
	private := &anorak_model.AgentTask{OwnerID: 2, RepoID: 2, Index: 1, Title: "in user2's private repo2"}
	require.NoError(t, db.Insert(f.ctx, private))
	at := func(s string) int64 {
		tm, err := time.Parse(time.RFC3339, s)
		require.NoError(t, err)
		return tm.Unix()
	}
	rows := []*anorak_model.AgentTokenUsage{
		{UserID: 2, EndedUnix: at("2026-12-20T10:00:00Z"), TaskID: visible.ID, Engine: "claude", Model: "claude-opus", InputTokens: 100, OutputTokens: 20, CacheReadTokens: 300},
		{UserID: 2, EndedUnix: at("2026-12-19T23:30:00Z"), TaskID: visible.ID, Engine: "codex", InputTokens: 50, OutputTokens: 5, SubAgentTokens: 700},
		{UserID: 2, EndedUnix: at("2026-12-20T11:00:00Z"), TaskID: 999_999_999, Engine: "claude", Model: "claude-opus", OutputTokens: 1}, // its task deleted
		{UserID: 2, EndedUnix: at("2026-12-20T11:30:00Z"), TaskID: visible.ID, Engine: "claude", Model: "claude-opus"},                   // reported nothing
		{UserID: 2, EndedUnix: at("2026-12-21T00:30:00Z"), TaskID: visible.ID, Engine: "claude", OutputTokens: 5000},                     // after today in UTC
		{UserID: 2, EndedUnix: at("2026-12-13T12:00:00Z"), TaskID: visible.ID, Engine: "claude", OutputTokens: 4000},                     // before the 7 days
		{UserID: 4, EndedUnix: at("2026-12-20T10:00:00Z"), TaskID: private.ID, Engine: "claude", OutputTokens: 30},
		{UserID: 2, EndedUnix: at("2026-11-02T04:30:00Z"), TaskID: visible.ID, Engine: "claude", OutputTokens: 7},
	}
	for i, r := range rows {
		r.TurnID, r.RepoID = newAgentID(), 1
		require.NoError(t, db.Insert(f.ctx, r), i)
	}
	now, _ := time.Parse(time.RFC3339, "2026-12-20T12:00:00Z")
	get := func(u *user_model.User, rng, tz string) *api.AgentUsageTokens {
		loc, err := time.LoadLocation(tz)
		require.NoError(t, err)
		got, err := UsageTokens(f.ctx, u, false, rng, loc, now)
		require.NoError(t, err)
		return got
	}

	week := get(f.user, Tokens7d, "UTC")
	assert.Equal(t, api.AgentTokenCounts{Input: 150, Output: 26, CacheRead: 300, SubAgents: 700, Tokens: 1176}, *week.Total)
	require.Len(t, week.Days, 7)
	assert.Equal(t, "2026-12-14", week.Days[0].Day)
	assert.Equal(t, []*api.AgentTokenDayEngine{{Engine: "codex", Tokens: 755}}, week.Days[5].Engines)
	assert.Equal(t, []*api.AgentTokenDayEngine{{Engine: "claude", Tokens: 421}}, week.Days[6].Engines)
	assert.Empty(t, week.Days[0].Engines)
	assert.Equal(t, []*api.AgentTokenModel{
		{Engine: "codex", Input: 50, Output: 5, Tokens: 55, SubAgents: 700},
		{Engine: "claude", Model: "claude-opus", Input: 100, Output: 21, CacheRead: 300, Tokens: 421, CachedPercent: 71},
	}, week.Models)
	require.Len(t, week.Tasks, 2)
	assert.Equal(t, int64(1175), week.Tasks[0].Tokens)
	require.NotNil(t, week.Tasks[0].Task)
	assert.Equal(t, "Add dark mode", week.Tasks[0].Task.Title)
	assert.Equal(t, "user2/repo1", week.Tasks[0].Task.Repository)
	assert.Nil(t, week.Tasks[1].Task, "a deleted task is counted, not named")

	tokyo := get(f.user, Tokens7d, "Asia/Tokyo") // 21:00 there: Saturday's 23:30 UTC was Sunday morning, and 00:30 UTC Monday is tomorrow
	assert.Equal(t, int64(1176), tokyo.Total.Tokens)
	assert.Equal(t, int64(1176), tokyo.Days[6].Tokens)
	assert.Equal(t, "Asia/Tokyo", tokyo.TimeZone)

	today := get(f.user, TokensToday, "UTC")
	require.Len(t, today.Days, 1)
	assert.Equal(t, int64(421), today.Total.Tokens)

	month := get(f.user, Tokens30d, "UTC")
	assert.Equal(t, int64(5176), month.Total.Tokens)
	assert.Len(t, month.Days, 30)

	other, err := user_model.GetUserByID(f.ctx, 4)
	require.NoError(t, err)
	theirs := get(other, Tokens7d, "UTC")
	assert.Equal(t, int64(30), theirs.Total.Tokens, "only their own")
	require.Len(t, theirs.Tasks, 1)
	assert.Nil(t, theirs.Tasks[0].Task, "a task in a repo they can't read is counted, not named")

	now, _ = time.Parse(time.RFC3339, "2026-11-01T18:00:00Z")
	ny := get(f.user, TokensToday, "America/New_York")
	assert.Equal(t, "2026-11-01", ny.Days[0].Day)
	assert.Equal(t, int64(7), ny.Total.Tokens, "its 25th hour, as clocks went back that day")
}
