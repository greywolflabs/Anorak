// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"
	"time"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentLeaseIssues: a lease carries the task's linked issues the driver reads, in the order linked, the text of
// only those every reader of the task reads, and the pull request block; the attempt keeps them, and its
// context.loaded names only its own.
func TestAgentLeaseIssues(t *testing.T) {
	f := newAgentsFixture(t)
	host := fixtureRunner(t, f)
	limited := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 39}) // limited_org's private repo, which user2 can't read
	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	secret := &issues_model.Issue{RepoID: limited.ID, Repo: limited, Title: "secret", PosterID: admin.ID, Poster: admin}
	require.NoError(t, issues_model.NewIssue(f.ctx, limited, secret, nil, nil))
	_, err := db.GetEngine(f.ctx).NoAutoTime().Insert(&issues_model.Comment{Type: issues_model.CommentTypeComment, PosterID: 2, IssueID: 1, Content: "on it", CreatedUnix: 946684813})
	require.NoError(t, err)

	index := f.create()
	user := agent.Actor{Type: agent.ActorUser, UserID: f.user.ID}
	for _, link := range []agent.IssueLink{{IssueID: 1, Closes: true}, {IssueID: 4}, {IssueID: secret.ID}, {IssueID: 10}} {
		_, err = writeLinks(t, f, index, user, agent.KindIssueLinked, link)
		require.NoError(t, err)
	}

	lease, err := DispatchAgentTurn(f.ctx, host)
	require.NoError(t, err)
	require.Equal(t, index, lease.Task)
	assert.True(t, lease.IssueReferences)
	assert.True(t, lease.KeptSessions)
	at := func(sec int64) time.Time { return time.Unix(sec, 0).UTC() }
	assert.Equal(t, []agent.LinkedIssue{
		{IssueID: 1, Repo: "user2/repo1", Number: 1, Title: "issue1", State: "open", Body: "content for the first issue", Comments: []agent.IssueComment{
			{Author: "org3", Created: at(946684811), Body: "good work!"},
			{Author: "user5", Created: at(946684812), Body: "meh..."},
			{Author: "user2", Writer: true, Created: at(946684813), Body: "on it"},
		}},
		{IssueID: 4, Private: true}, // private repo2's, which the driver reads
		{IssueID: 10, Repo: "user2/glob", Number: 1, Title: "issue from deleted account", State: "open", Body: "content from deleted account"},
	}, lease.Issues, "not the issue the driver can't read")
	assert.Equal(t, pullBlock([]string{"Close #1", "Refs user2/glob#1"}), lease.PullLines)

	again, err := leaseOf(f.ctx, f.repo, lease.Attempt, lease.Gen, lease.ExpiresAt, lease.Author)
	require.NoError(t, err)
	assert.Equal(t, lease.Issues, again.Issues, "the attempt keeps what it was granted with")
	assert.Equal(t, lease.PullLines, again.PullLines)

	turn := f.task(index).TurnID
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, host.ID, lease.Attempt, lease.Gen, []RunnerEvent{runnerEvent(agent.KindContextLoaded, turn, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: agent.ContextIssue, Issue: secret.ID}}})})
	assertAgentErr(t, err, "invalid")
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, host.ID, lease.Attempt, lease.Gen, []RunnerEvent{runnerEvent(agent.KindContextLoaded, turn, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: agent.ContextIssue, Issue: 1}, {Kind: agent.ContextIssue, Issue: 4, Reason: agent.ContextKept}}})})
	require.NoError(t, err)
}
