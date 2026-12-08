// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/git"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScheduleNext(t *testing.T) {
	at := func(s string) time.Time {
		v, _ := time.Parse(time.RFC3339, s)
		return v
	}
	schedule := func(crons ...string) []*anorak_model.EventConfig {
		return []*anorak_model.EventConfig{{Type: "push"}, {Type: "schedule", Cron: crons}}
	}
	base := at("2026-12-04T04:00:00-05:00") // the base's zone doesn't matter, the cron's does
	cases := []struct {
		events []*anorak_model.EventConfig
		want   time.Time
	}{
		{schedule("0 3 * * *"), at("2026-12-05T03:00:00Z")},
		{schedule("0 3 * * *", "30 9 * * *"), at("2026-12-04T09:30:00Z")},
		{schedule("CRON_TZ=America/New_York 0 3 * * *"), at("2026-12-05T08:00:00Z")},
		{schedule("@every 10m"), base.Add(10 * time.Minute)},
		{[]*anorak_model.EventConfig{{Type: "push"}}, time.Time{}},
	}
	for _, c := range cases {
		want := timeutil.TimeStamp(0)
		if !c.want.IsZero() {
			want = timeutil.TimeStamp(c.want.Unix())
		}
		assert.Equal(t, want, scheduleNext(c.events, base), "%v", c.events[len(c.events)-1].Cron)
	}

	for specs, want := range map[string]bool{
		"* * * * *": true, "*/5 * * * *": false, "@every 4m": true, "@every 5m": false, "@daily": false,
	} {
		assert.Equal(t, want, cronTooOften([]string{specs}, base), specs)
	}
	assert.True(t, cronTooOften([]string{"0 3 * * *", "2 3 * * *"}, base), "entries count together")
}

// TestStartScheduledTriggers: a due schedule trigger runs once on its repo's default branch head, started by nobody, and
// its next run moves past the floor; a disabled one, or one in an archived repo, starts nothing.
func TestStartScheduledTriggers(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	var got []*RunRequest
	defer test.MockVariableValue(&startScheduled, func(_ context.Context, req *RunRequest) error {
		got = append(got, req)
		return nil
	})()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // user2/repo1 on master
	require.NoError(t, anorak_model.MarkPipelineRepo(t.Context(), unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})))
	due := timeutil.TimeStampNow() - 60
	add := func(repoID int64, name string, enabled bool, crons ...string) *anorak_model.Trigger {
		tr := &anorak_model.Trigger{
			OwnerID: 2, RepoID: repoID, Name: name, CIRepoID: 2, CIRefType: anorak_model.CIRefBranch, CIRef: "master", Enabled: enabled, CreatedBy: 2,
			Events: []*anorak_model.EventConfig{{Type: "schedule", Cron: crons}}, ScheduleNextUnix: due,
		}
		require.NoError(t, anorak_model.InsertTrigger(t.Context(), tr))
		return tr
	}
	next := func(tr *anorak_model.Trigger) timeutil.TimeStamp {
		return unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: tr.ID}).ScheduleNextUnix
	}

	inactive := test.MockVariableValue(&GetEventType("schedule").Active, false)
	dark := add(repo.ID, "dark", true, "@every 10m")
	require.NoError(t, StartScheduledTriggers(t.Context()))
	inactive()
	assert.Empty(t, got, "schedule isn't active")
	assert.Greater(t, next(dark), timeutil.TimeStampNow(), "the slot passes anyway, so switching on runs no old ones")

	defer test.MockVariableValue(&GetEventType("schedule").Active, true)()
	nightly := add(repo.ID, "nightly", true, "@every 10m", "0 3 * * *")
	off := add(repo.ID, "off", false, "@every 10m")
	archived := add(51, "archived", true, "@every 10m")
	require.NoError(t, StartScheduledTriggers(t.Context()))
	require.Len(t, got, 1)
	req := got[0]
	assert.Equal(t, "nightly", req.TriggerName)
	assert.Equal(t, git.RefName("refs/heads/master"), req.Ref)
	assert.Nil(t, req.Doer)
	require.NoError(t, req.Err)
	assert.NotEmpty(t, req.CommitSHA)
	assert.NotEmpty(t, req.CICommitSHA)
	payload, err := req.Payload()
	require.NoError(t, err)
	assert.Equal(t, "schedule", payload.TriggerEvent)
	assert.Contains(t, payload.JSON, `"schedule":"@every 10m"`)
	assert.GreaterOrEqual(t, next(nightly), timeutil.TimeStampNow()+timeutil.TimeStamp(scheduleFloor/time.Second)-1)
	assert.Equal(t, due, next(off))
	assert.Greater(t, next(archived), due, "its slot is used up")

	got = nil
	require.NoError(t, StartScheduledTriggers(t.Context()))
	assert.Empty(t, got, "nothing is due any more")

	require.NoError(t, anorak_model.InsertRun(t.Context(), &anorak_model.Run{
		OwnerID: 2, TriggerID: nightly.ID, RepoID: repo.ID, Ref: "refs/heads/old", Status: anorak_model.RunRunning, TriggerEvent: "schedule",
	}))
	nightly = unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: nightly.ID})
	_, err = anorak_model.MoveScheduleNext(t.Context(), nightly, due)
	require.NoError(t, err)
	require.NoError(t, StartScheduledTriggers(t.Context()))
	assert.Empty(t, got, "its last scheduled run still runs")
	assert.Greater(t, next(nightly), due, "and the slot is used up")
}

func TestScheduleEntry(t *testing.T) {
	slot, _ := time.Parse(time.RFC3339, "2026-12-04T03:00:00Z")
	events := []*anorak_model.EventConfig{{Type: "schedule", Cron: []string{"@every 1h", "0 4 * * *", "0 3 * * *", "0 */3 * * *"}}}
	assert.Equal(t, "0 3 * * *", scheduleEntry(events, slot), "the first entry that fires then")
	assert.Equal(t, "@every 1h", scheduleEntry(events, slot.Add(time.Minute)), "else the first @every")
}
