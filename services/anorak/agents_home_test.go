// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/test"
	"gitea.dev/services/pubsub"
	websocket_service "gitea.dev/services/websocket"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentTasksUserEvent: a task's change of state tells its driver's pages once, so the agents home asks again, and a
// takeover tells the previous driver too; an event that changes no state, such as a comment, tells nobody.
func TestAgentTasksUserEvent(t *testing.T) {
	f := newAgentsFixture(t)
	broker := pubsub.NewMemoryBroker()
	defer test.MockVariableValue[pubsub.Broker](&pubsub.DefaultBroker, broker)()
	told, cancel := broker.Subscribe(pubsub.UserTopic(f.user.ID))
	defer cancel()
	events := func() (n int) {
		for {
			select {
			case msg := <-told:
				assert.Equal(t, "agent-tasks", websocket_service.EventTypeFor(msg, ""))
				n++
			default:
				return n
			}
		}
	}

	index := f.create()
	assert.Equal(t, 1, events(), "created, by its driver, in their own repo: one event, not one per role")
	f.must(index, AgentCommand{Op: OpComment, Text: "for the people reading"})
	assert.Zero(t, events())
	f.must(index, AgentCommand{Op: OpStop})
	assert.Equal(t, 1, events())

	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	connectUser(t, f, 4)
	other, cancelOther := broker.Subscribe(pubsub.UserTopic(4))
	defer cancelOther()
	require.NoError(t, db.Insert(f.ctx, &repo_model.Collaboration{RepoID: 1, UserID: 4, Mode: 2}))
	require.NoError(t, access_model.RecalculateUserAccess(f.ctx, f.repo, 4))
	perm4, err := access_model.GetDoerRepoPermission(f.ctx, f.repo, user4)
	require.NoError(t, err)
	_, err = RunAgentCommand(f.ctx, user4, perm4, f.repo, index, AgentCommand{Op: OpTakeover, IdempotencyKey: newAgentID(), DriverID: 2})
	require.NoError(t, err)
	select {
	case <-other:
	default:
		assert.Fail(t, "the new driver hears of it")
	}
	assert.Equal(t, 1, events(), "and so does the previous one")

	f.must(index, AgentCommand{Op: OpComment, Text: "a word from user2"})
	select {
	case <-other:
	default:
		assert.Fail(t, "someone else's comment marks the task unread for its driver")
	}
}
