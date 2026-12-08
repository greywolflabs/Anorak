// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/services/pubsub"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentTaskEpic: the task page's epic card shows the maker at step 1 and a step task at its step, with what the
// viewer may do; a Refs link shows none, nor an epic the viewer can't read or one made single, while a half done Make it
// single still shows the maker's card, at step 0; the cards worker tells the pages that show the card.
func TestAgentTaskEpic(t *testing.T) {
	f := newAgentsFixture(t)
	cleanEpics(t, f)
	maker, revision := plannedTask(t, f, epicSteps)
	f.must(maker, AgentCommand{Op: OpApprovePlan, RevisionID: revision})
	epic, steps := taskEpic(t, f, maker)
	card := func(viewer *user_model.User, index int64) *TaskEpicView {
		v, err := TaskEpic(f.ctx, viewer, f.task(index))
		require.NoError(t, err)
		return v
	}
	made := card(f.user, maker)
	require.NotNil(t, made)
	assert.Equal(t, 1, made.Step)
	assert.Len(t, made.Steps, 3)
	assert.True(t, made.MaySingle, "the maker's driver, while no other step started")

	index := f.create()
	link := func(closes bool) {
		_, err := writeLinks(t, f, index, agent.Actor{Type: agent.ActorUser, UserID: f.user.ID}, agent.KindIssueLinked, agent.IssueLink{IssueID: steps[1].IssueID, Closes: closes})
		require.NoError(t, err)
	}
	link(false)
	assert.Nil(t, card(f.user, index), "a Refs link isn't the task's step")
	link(true)
	pages, done := pubsub.DefaultBroker.Subscribe(AgentTaskTopic(f.repo.ID, index))
	defer done()
	require.NoError(t, syncEpicCards(f.ctx, epic.ID))
	select {
	case msg := <-pages:
		assert.Equal(t, stateHint, msg, "step 2 is in progress now")
	default:
		assert.Fail(t, "the step task's page reads its state again")
	}
	assert.Equal(t, 2, card(f.user, index).Step)
	assert.False(t, card(f.user, maker).MaySingle, "step 2 started")

	other := f.create()
	tasks, err := epicCardTasks(f.ctx, epic)
	require.NoError(t, err)
	indexes := make([]int64, len(tasks))
	for i, task := range tasks {
		indexes[i] = task.Index
	}
	assert.ElementsMatch(t, []int64{maker, index}, indexes, "not task %d", other)

	anonymous := card(nil, index)
	require.NotNil(t, anonymous, "a public repo's issues")
	assert.False(t, anonymous.MayPilotOn || anonymous.MayPilotOff || anonymous.MaySingle)
	_, err = db.GetEngine(f.ctx).ID(f.repo.ID).Cols("is_private").Update(&repo_model.Repository{IsPrivate: true})
	require.NoError(t, err)
	assert.Nil(t, card(nil, index), "who can't read the epic sees no card")

	setState := func(state string) {
		_, err := db.GetEngine(f.ctx).ID(epic.ID).Cols("state").Update(&anorak_model.AgentEpic{State: state})
		require.NoError(t, err)
	}
	setState(anorak_model.EpicUnmaking)
	assert.Equal(t, 0, card(f.user, maker).Step, "the maker finishes Make it single there")
	assert.Nil(t, card(f.user, index))
	setState(anorak_model.EpicSingle)
	assert.Nil(t, card(f.user, maker))
}
