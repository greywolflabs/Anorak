// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentPushToken(t *testing.T) {
	id := newAgentID()
	token := anorak_model.AgentPushToken(id)
	got, ok := anorak_model.AgentPushTokenAttempt(token)
	require.True(t, ok)
	assert.Equal(t, id, got)
	flipped := token[:len(token)-1] + map[bool]string{true: "1", false: "0"}[strings.HasSuffix(token, "0")]
	for _, bad := range []string{flipped, token[:len(token)-40] + strings.ToUpper(token[len(token)-40:]), anorak_model.AgentPushTokenPrefix + strings.ToUpper(strings.TrimPrefix(token, anorak_model.AgentPushTokenPrefix)), token + "0", strings.TrimPrefix(token, anorak_model.AgentPushTokenPrefix), anorak_model.AgentPushTokenPrefix + strings.Repeat("0", 72), ""} {
		_, ok := anorak_model.AgentPushTokenAttempt(bad)
		assert.False(t, ok, bad)
	}
	defer test.MockVariableValue(&setting.SecretKey, "another")()
	assert.NotEqual(t, token, anorak_model.AgentPushToken(id), "the MAC is under the server's secret")
}

func TestAgentFleetWriteRefused(t *testing.T) {
	for _, c := range []struct {
		method, path string
		refused      bool
	}{
		{"POST", "/api/v1/admin/actions/fleet/apply", true},
		{"PUT", "/api/v1/admin/actions/fleet/draft", true},
		{"POST", "/api/v1/admin/actions/fleet/promote", true},
		{"POST", "/api/v1/admin/actions/fleet/restore", true},
		{"POST", "/api/v1/repos/Alex/CI/pulls", false},
		{"PATCH", "/api/v1/repos/alex/ci/pulls/3", false},
		{"POST", "/api/v1/repos/alex/ci/issues/3/comments", false},
		{"PATCH", "/api/v1/repos/alex/ci/issues/3", false},
		{"POST", "/api/v1/repos/alex/ci/pulls/3/merge", true},
		{"DELETE", "/api/v1/repos/alex/ci/pulls/3/merge", true},
		{"POST", "/api/v1/repos/alex/ci/pulls/3/update", true},
		{"POST", "/api/v1/repos/alex/ci/pulls/3/reviews", true},
		{"PUT", "/api/v1/repos/alex/ci/contents/runners/fleet.yaml", true},
		{"POST", "/api/v1/repos/alex/ci/merge-upstream", true},
		{"POST", "/api/v1/repos/alex/ci/git/refs", true},
		{"PATCH", "/api/v1/repos/alex/ci/", true},
		{"DELETE", "/api/v1/repos/alex/ci", true},
		{"PUT", "/api/v1/repos/alex/ci2/contents/a", false},
		{"PUT", "/api/v1/repos/alex/webapp/contents/a", false},
	} {
		assert.Equal(t, c.refused, agentFleetWriteRefused(c.method, c.path, "alex/ci"), c.method+" "+c.path)
	}
	assert.False(t, agentFleetWriteRefused(http.MethodPut, "/api/v1/repos/alex/ci/contents/a", ""), "no fleet repository")
}

func TestAgentsWrite(t *testing.T) {
	for path, refused := range map[string]bool{
		"/api/v1/repos/alex/webapp/agents/tasks/3/approvals/r1": true,
		"/api/v1/repos/Alex/WebApp/agents/tasks/3/plan/approve": true,
		"/api/v1/repos/alex/webapp/agents/host":                 true,
		"/api/v1/repos/alex/webapp/agents/tasks/3/pin":          true,
		"/api/v1/repos/alex/webapp/agents/tasks/3/attachments":  true,
		"/api/v1/repos/alex/webapp/agents/tasks/3/upstream":     true,
		"/api/v1/repos/alex/webapp/agents/attachments/u1":       true,
		"/api/v1/user/agents/lists":                             true,
		"/api/v1/user/agents/memory/user":                       true,
		"/api/v1/user/agents/repos/alex/webapp":                 true,
		"/api/v1/repos/alex/webapp/agents/upstream/fetch":       true,
		"/api/v1/repos/alex/webapp/agents/workspace":            true,
		"/api/v1/orgs/acme/agents/hosts/2/forget":               true,
		"/api/v1/admin/agents/hosts/2":                          true,
		"/api/v1/repos/agents/agents/pulls":                     false,
		"/api/v1/repos/alex/webapp/issues/3/comments":           false,
		"/api/v1/user/repos":                                    false,
		"/api/v1/orgs/agents/repos":                             false,
	} {
		segs, _ := apiPathSegments(path, true)
		r := matchAgentRoute(http.MethodPost, segs, "alex", func() bool { return false })
		assert.Equal(t, refused, r != nil && r.err == errAgentsWrite, path)
	}
}

func TestFixTaskOpensNoPull(t *testing.T) {
	fix := &anorak_model.AgentTask{FixCommentID: 5}
	for _, path := range []string{"/api/v1/repos/alex/webapp/pulls", "/api/v1/repos/Alex/WebApp/Pulls/", "/api/v1/repos/alex/other/pulls"} {
		_, err := agentWriteAnswer(t.Context(), fix, agent.PhaseBuild, &user_model.User{Name: "alex"}, httptest.NewRequest(http.MethodPost, path, nil))
		assert.ErrorIs(t, err, errFixOpensNoPull, path)
	}
}

func TestAgentMemoryPath(t *testing.T) {
	for path, refused := range map[string]bool{
		"/api/v1/user/agents/memory":                       true,
		"/api/v1/user/agents/memory/review":                true,
		"/api/v1/user/agents/memory/user/undo":             true,
		"/api/v1/repos/Alex/WebApp/agents/memory":          true,
		"/api/v1/repos/alex/webapp/agents/memory/restore":  true,
		"/api/v1/repos/alex/webapp/agents/memories/undo":   true,
		"/api/v1/user/agents/lists":                        false,
		"/api/v1/repos/alex/webapp/agents/tasks/3":         false,
		"/api/v1/repos/alex/memory/agents/tasks":           false,
		"/api/v1/repos/alex/webapp/contents/agents/memory": false,
	} {
		assert.Equal(t, refused, agentMemoryPath(path), path)
	}
}

func TestAgentGitAccess(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	attempt, gen := f.lease(index)
	task := f.task(index)

	// a planning attempt fetches its own repository, as its driver, and pushes nothing
	_, err := CheckAgentGitAccess(f.ctx, f.repo, f.user, attempt, false)
	require.NoError(t, err)
	_, err = CheckAgentGitAccess(f.ctx, f.repo, f.user, attempt, true)
	assertAgentErr(t, err, "push_refused")
	other := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	for name, check := range map[string]func() error{
		"another repository": func() error { _, err := CheckAgentGitAccess(f.ctx, other, f.user, attempt, false); return err },
		"another user":       func() error { _, err := CheckAgentGitAccess(f.ctx, f.repo, user4, attempt, false); return err },
		"no attempt":         func() error { _, err := CheckAgentGitAccess(f.ctx, f.repo, f.user, newAgentID(), false); return err },
	} {
		t.Run(name, func(t *testing.T) { assertAgentErr(t, check(), "push_refused") })
	}

	// the conversation holds no push token: not the attempt's, which the task registers, nor one of an attempt it
	// doesn't, such as one older than the attempts it registers
	token, older := anorak_model.AgentPushToken(attempt), anorak_model.AgentPushToken(newAgentID())
	secrets, err := agentTaskSecrets(f.ctx, task)
	require.NoError(t, err)
	assert.Equal(t, []string{token, anorak_model.AgentReadToken(attempt)}, secrets, "its push and read tokens")
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{
		runnerEvent(agent.KindMessageAgent, task.TurnID, agent.MessageAgent{Text: "pushing with " + token + " after " + older}),
		runnerEvent(agent.KindTurnCompleted, task.TurnID, agent.TurnCompleted{}),
	})
	require.NoError(t, err)
	events, _, err := ListAgentEvents(f.ctx, f.repo, index, 0, 100)
	require.NoError(t, err)
	b, err := json.Marshal(events)
	require.NoError(t, err)
	assert.NotContains(t, string(b), token)
	assert.NotContains(t, string(b), older)
	assert.Contains(t, string(b), "[REDACTED:anorak_push_token]")
	_, err = CheckAgentGitAccess(f.ctx, f.repo, f.user, attempt, false)
	assertAgentErr(t, err, "fenced") // the turn's end ends the token with its lease

	// a build attempt pushes until it loses its driver's permission, or is stopped
	build := approvedTask(t, f)
	attempt, _, _, err = GrantLease(f.ctx, f.repo, build.Index, 1, 1)
	require.NoError(t, err)
	_, err = CheckAgentGitAccess(f.ctx, f.repo, f.user, attempt, true)
	require.NoError(t, err)
	restore := test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))
	_, err = CheckAgentGitAccess(f.ctx, f.repo, f.user, attempt, true)
	assertAgentErr(t, err, "fenced")
	restore()
	f.must(build.Index, AgentCommand{Op: OpStop})
	_, err = CheckAgentGitAccess(f.ctx, f.repo, f.user, attempt, true)
	assertAgentErr(t, err, "fenced")
}
