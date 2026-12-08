// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/util"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentLeaseAttachment: a message's attachments are linked to its task, which a live lease of the task may read
// for its engine; nothing else, and no issue or release can take them.
func TestAgentLeaseAttachment(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	index := f.create()
	f.must(index, AgentCommand{Op: OpStop})
	a := &repo_model.Attachment{UUID: uuid.NewString(), RepoID: f.repo.ID, UploaderID: f.user.ID, Name: "mockup.png", Size: 3}
	require.NoError(t, db.Insert(f.ctx, a))
	f.must(index, AgentCommand{Op: OpMessage, AfterSeq: f.task(index).HeadSeq, Text: "match it", Mode: "plan", Attachments: []string{a.UUID}})
	attempt, gen := f.lease(index)

	got, err := AgentLeaseAttachment(f.ctx, runner, attempt, gen, a.UUID)
	require.NoError(t, err)
	assert.Equal(t, a.ID, got.ID)
	_, err = AgentLeaseAttachment(f.ctx, runner, attempt, gen, uuid.NewString())
	assertAgentErr(t, err, "not_found")
	_, err = AgentLeaseAttachment(f.ctx, runner, attempt, gen+1, a.UUID)
	assertAgentErr(t, err, "fenced")
	_, err = f.run(index, AgentCommand{Op: OpMessage, AfterSeq: f.task(index).HeadSeq, Text: "again", Mode: "plan", Attachments: []string{a.UUID}})
	assertAgentErr(t, err, "invalid_attachment") // sent once
	assert.ErrorIs(t, issues_model.UpdateIssueAttachments(f.ctx, 1, []string{a.UUID}), util.ErrPermissionDenied, "an issue can't take it")
	assert.ErrorIs(t, repo_model.AddReleaseAttachments(f.ctx, 1, []string{a.UUID}), util.ErrPermissionDenied, "nor a release")
}

// TestAgentCreateAttachments: a create sends the doer's unheld uploads with its first instruction, linked to the task at
// task.created, once its host gives them to the first turn; a refused create leaves them the doer's to send again.
func TestAgentCreateAttachments(t *testing.T) {
	f := newAgentsFixture(t)
	upload := func(repoID, uploaderID int64) *repo_model.Attachment {
		a := &repo_model.Attachment{UUID: uuid.NewString(), RepoID: repoID, UploaderID: uploaderID, Name: "mockup.png", Size: 3}
		require.NoError(t, db.Insert(f.ctx, a))
		return a
	}
	mine := upload(f.repo.ID, f.user.ID)
	create := AgentCommand{Op: OpCreate, Title: "Match the mockup", BaseBranch: "master", Engine: "claude", Text: "match it", Attachments: []string{mine.UUID}, IdempotencyKey: "c1"}
	_, err := f.run(0, create)
	assertAgentErr(t, err, "host_too_old")
	runner := fixtureRunner(t, f)
	runner.Capabilities.Extensions = []string{agent.ExtensionFirstTurnAttachments}
	_, err = db.GetEngine(f.ctx).ID(runner.ID).Cols("capabilities").Update(runner)
	require.NoError(t, err)

	for _, a := range []*repo_model.Attachment{upload(f.repo.ID, 4), upload(2, f.user.ID)} { // someone else's, another repo's
		_, err := f.run(0, AgentCommand{Op: OpCreate, Title: "x", BaseBranch: "master", Engine: "claude", Text: "x", Attachments: []string{a.UUID}})
		assertAgentErr(t, err, "invalid_attachment")
	}
	created := f.must(0, create) // the refused one held nothing
	link, linked, err := anorak_model.GetAgentAttachment(f.ctx, mine.ID)
	require.NoError(t, err)
	require.True(t, linked)
	assert.Equal(t, int64(1), link.Seq, "at task.created")
	assert.Equal(t, f.task(created.Index).ID, link.TaskID)
	again, err := f.run(0, create)
	require.NoError(t, err)
	assert.True(t, again.Replayed)
	_, err = f.run(0, AgentCommand{Op: OpCreate, Title: "Match the mockup", BaseBranch: "master", Engine: "claude", Text: "match it", IdempotencyKey: "c1"})
	assertAgentErr(t, err, "idempotency_key_reused")
	_, err = f.run(0, AgentCommand{Op: OpCreate, Title: "x", BaseBranch: "master", Engine: "claude", Text: "x", Attachments: []string{mine.UUID}})
	assertAgentErr(t, err, "invalid_attachment") // sent once

	removed, err := RemoveUnsentAttachment(f.ctx, f.repo, f.user, mine.UUID)
	require.NoError(t, err)
	assert.False(t, removed, "the task's now")
	other := upload(f.repo.ID, 4)
	removed, err = RemoveUnsentAttachment(f.ctx, f.repo, f.user, other.UUID)
	require.NoError(t, err)
	assert.False(t, removed, "someone else's")
	draft := upload(f.repo.ID, f.user.ID)
	removed, err = RemoveUnsentAttachment(f.ctx, f.repo, f.user, draft.UUID)
	require.NoError(t, err)
	assert.True(t, removed)
	unittest.AssertNotExistsBean(t, &repo_model.Attachment{ID: draft.ID})
}
