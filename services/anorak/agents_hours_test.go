// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentHours counts a repo's week in New York across the spring clock change: phases, waits, parallel turns, a
// running turn, a hidden pipeline step and who opened each merged pull request.
func TestAgentHours(t *testing.T) {
	f := newAgentsFixture(t)
	ny, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	at := func(day, hour, minute int) int64 { return time.Date(2026, 3, day, hour, minute, 0, 0, ny).Unix() }
	now := time.Unix(at(9, 15, 0), 0) // Monday; Sunday the 8th had 23 hours

	task := &anorak_model.AgentTask{OwnerID: f.repo.OwnerID, RepoID: f.repo.ID, Index: 1, Title: "Dark mode", Phase: agent.PhaseBuild, Status: agent.StatusRunning, CreatorID: 2, DriverID: 2, Branch: "task/1-dark-mode", PRIndex: 100}
	step := &anorak_model.AgentTask{OwnerID: f.repo.OwnerID, RepoID: f.repo.ID, Index: 2, Title: "Nightly check", Phase: agent.PhaseBuild, Status: agent.StatusDone, CreatorID: 2, DriverID: 2, NodeRunID: 5, Unlisted: true}
	require.NoError(t, db.Insert(f.ctx, task, step))
	turn := func(task *anorak_model.AgentTask, seq int64, mode agent.Phase, from, to int64, waits ...anorak_model.TurnWait) *anorak_model.AgentTurn {
		return &anorak_model.AgentTurn{OwnerID: task.OwnerID, RepoID: task.RepoID, TaskID: task.ID, TurnID: newAgentID(), Mode: mode, Seq: seq, StartedUnix: from, EndedUnix: to, Waits: waits}
	}
	fix := turn(task, 5, agent.PhaseBuild, at(9, 14, 0), 0)
	fix.Fix = &agent.ReviewFix{}
	require.NoError(t, db.Insert(f.ctx,
		turn(task, 1, agent.PhasePlan, at(8, 23, 0), at(9, 1, 0)),                                                             // 1 h each side of midnight
		turn(task, 2, agent.PhaseBuild, at(9, 2, 0), at(9, 4, 0), anorak_model.TurnWait{From: at(9, 2, 30), To: at(9, 3, 0)}), // 1.5 h
		turn(task, 3, agent.PhaseReview, at(9, 4, 0), at(9, 4, 30)),
		turn(task, 4, agent.PhaseBuild, at(9, 5, 0), at(9, 6, 0)), // after the first review: fixing
		fix, // still running: counts to now
		turn(step, 1, agent.PhaseNode, at(9, 5, 30), at(9, 6, 30)),
		turn(task, 0, agent.PhaseBuild, 0, 0),                     // from before turns kept their times
		turn(task, 0, agent.PhasePlan, at(1, 9, 0), at(1, 10, 0)), // before the range
	))

	pull := func(index int64, head string, merged int64) *issues_model.PullRequest {
		issue := &issues_model.Issue{RepoID: f.repo.ID, Index: index, PosterID: 2, Title: "pull", IsPull: true, IsClosed: true}
		require.NoError(t, db.Insert(f.ctx, issue))
		pr := &issues_model.PullRequest{IssueID: issue.ID, Index: index, BaseRepoID: f.repo.ID, HeadRepoID: f.repo.ID, HeadBranch: head, BaseBranch: "master", HasMerged: true}
		require.NoError(t, db.Insert(f.ctx, pr))
		_, err := db.GetEngine(f.ctx).Exec("UPDATE pull_request SET merged_unix = ? WHERE id = ?", merged, pr.ID) // the column sets itself on update
		require.NoError(t, err)
		return pr
	}
	pull(100, task.Branch, at(9, 10, 0)) // the task's
	pull(101, "someones-branch", at(8, 10, 0))
	stepPull := pull(102, "nightly-fix", at(9, 11, 0)) // a pipeline step's open_pull_request
	require.NoError(t, db.Insert(f.ctx, &anorak_model.NodeToolCall{ActionsTaskID: 1, CallKey: "k", RepoID: f.repo.ID, ActorID: 2, Tool: "open_pull_request", WrittenID: stepPull.IssueID}))

	const h = int64(3600)
	rep, err := AgentHours(f.ctx, HoursScope{Repo: f.repo, Perm: f.perm}, 7, ny, now)
	require.NoError(t, err)
	assert.Equal(t, [hoursPhases]int64{2 * h, 3 * h / 2, h / 2, 2 * h, h}, rep.Seconds)
	assert.Equal(t, 2, rep.Tasks)
	require.Len(t, rep.Buckets, 7)
	assert.Equal(t, "2026-03-03", rep.Buckets[0].Day)
	sunday, monday := rep.Buckets[5], rep.Buckets[6]
	assert.Equal(t, [hoursPhases]int64{h, 0, 0, 0, 0}, sunday.Seconds, "the 23-hour day ends at its own midnight")
	assert.Equal(t, [hoursPhases]int64{h, 3 * h / 2, h / 2, 2 * h, h}, monday.Seconds)
	assert.Equal(t, h, sunday.Busy)
	assert.Equal(t, h+h/2+3*h/2+3*h/2+h, monday.Busy, "0-1, 2-2:30 and 3-4:30, 5-6:30 with two at once, 14-15")
	assert.Equal(t, h/6, rep.BusyPerDay, "today left out")
	assert.Equal(t, &HoursPulls{ByAgents: 2, ByPeople: 1}, rep.Pulls)
	assert.Equal(t, &HoursPulls{ByPeople: 1}, sunday.Pulls)
	require.Len(t, rep.TopTasks, 1, "an unlisted pipeline step is never listed")
	assert.Equal(t, HoursTask{
		Index: 1, Title: "Dark mode", Link: f.repo.Link() + "/agents/1", Seconds: [hoursPhases]int64{2 * h, 3 * h / 2, h / 2, 2 * h, 0}, Reviews: 1,
		Pull: &HoursTaskPull{Index: 100, Link: f.repo.Link() + "/pulls/100", State: "merged"},
	}, rep.TopTasks[0])
	used, err := TaskAgentsUsed(f.ctx, task, 1, SubAgentsFirstPage, now.Unix())
	require.NoError(t, err)
	var worked, counted int64
	for _, a := range used.Agents {
		worked += a.Worked
	}
	for _, s := range rep.TopTasks[0].Seconds {
		counted += s
	}
	assert.Equal(t, counted+h, worked, "the task's agents count as agent hours do, also the turn before the report's range")

	// a reader without Actions or pull requests sees neither the pipeline step nor the merges
	require.NoError(t, f.repo.LoadUnits(f.ctx))
	var units []*repo_model.RepoUnit
	for _, u := range f.repo.Units {
		if u.Type != unit.TypeActions && u.Type != unit.TypePullRequests {
			units = append(units, u)
		}
	}
	reader := access_model.Permission{AccessMode: perm.AccessModeRead}
	reader.SetUnitsWithDefaultAccessMode(units, perm.AccessModeRead)
	rep, err = AgentHours(f.ctx, HoursScope{Repo: f.repo, Perm: reader}, 7, ny, now)
	require.NoError(t, err)
	assert.Zero(t, rep.Seconds[HoursNode])
	assert.Equal(t, 1, rep.Tasks)
	assert.Nil(t, rep.Pulls)
	assert.Nil(t, rep.TopTasks[0].Pull)

	// the site: every repo, a row each
	rep, err = AgentHours(f.ctx, HoursScope{}, 7, ny, now)
	require.NoError(t, err)
	assert.Equal(t, h, rep.Seconds[HoursNode])
	require.Len(t, rep.Repos, 1)
	assert.Equal(t, HoursRepo{
		FullName: f.repo.FullName(), Link: f.repo.Link() + "/activity/agents", Seconds: rep.Seconds, BusyPerDay: h / 6, Tasks: 2,
		Pulls: HoursPulls{ByAgents: 2, ByPeople: 1},
	}, rep.Repos[0])

	// 90 days: 13 weeks from Monday, the last this week
	rep, err = AgentHours(f.ctx, HoursScope{Repo: f.repo, Perm: f.perm}, 90, ny, now)
	require.NoError(t, err)
	assert.True(t, rep.Weekly)
	require.Len(t, rep.Buckets, 13)
	assert.Equal(t, "2025-12-15", rep.Buckets[0].Day)
	assert.Equal(t, "2026-03-09", rep.Buckets[12].Day)
	assert.Equal(t, h/7, rep.Buckets[11].Busy, "a week's average a day")
	assert.Equal(t, monday.Busy, rep.Buckets[12].Busy, "a week of only today shows today")
}
