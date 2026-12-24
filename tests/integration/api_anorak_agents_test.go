// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/organization"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/agent/agenttest"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/queue"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/forms"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func enableAnorakAgents(t *testing.T, repoID int64) {
	t.Cleanup(test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(true)))
	require.NoError(t, db.Insert(t.Context(), &repo_model.RepoUnit{RepoID: repoID, Type: unit_model.TypeAgents}))
}

// connectAnorakEngine gives the user an agent on the repo's host, an instance host made on first use: the host maps
// them, and they have Claude connected on it.
func connectAnorakEngine(t *testing.T, repoID, ownerID int64) *anorak_model.AgentConnection {
	ctx := t.Context()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: repoID})
	host, err := anorak_service.RepoAgentHost(ctx, repo)
	require.NoError(t, err)
	if host == nil {
		host = &anorak_model.AgentRunner{Level: anorak_model.HostLevelInstance, UUID: uuid.Must(uuid.NewV7()).String(), TokenHash: uuid.NewString(), Capabilities: agent.Capabilities{Engines: []agent.EngineInfo{{Name: "claude", Logins: []agent.Login{agent.LoginSubscription}}}}}
		require.NoError(t, db.Insert(ctx, host))
		require.NoError(t, anorak_service.SetRepoAgentHost(ctx, repo, host.ID))
	}
	var rows []*anorak_model.AgentHostUser
	require.NoError(t, db.GetEngine(ctx).Where("host_id = ?", host.ID).Find(&rows))
	users := []agent.HostUser{{ID: ownerID, OSUser: fmt.Sprintf("anorak-u%d", ownerID)}}
	for _, r := range rows {
		users = append(users, agent.HostUser{ID: r.UserID, OSUser: r.OSUser})
	}
	require.NoError(t, anorak_model.SetAgentHostUsers(ctx, host, users, agent.ReportFormat2))
	conn := &anorak_model.AgentConnection{OwnerID: ownerID, RunnerID: host.ID, Engine: "claude", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}
	require.NoError(t, db.Insert(ctx, conn))
	return conn
}

// checkLogsHoldNone watches the default and router logs until the returned check, which fails on any of secrets.
func checkLogsHoldNone(t *testing.T, secrets []string) func() {
	const mark = "anorak-agents-log-check-done"
	loggers := []string{log.DEFAULT, "router"}
	checkers := make([]*test.LogChecker, 0, len(loggers))
	for _, name := range loggers {
		lc, cancel := test.NewLogChecker(name)
		t.Cleanup(cancel)
		checkers = append(checkers, lc.Filter(secrets...).StopMark(mark))
	}
	return func() {
		for i, name := range loggers {
			log.GetLogger(name).Info(mark)
			found, stopped := checkers[i].Check(10 * time.Second)
			require.True(t, stopped, name)
			assert.NotContains(t, found, true, "the %s log holds no request content", name)
		}
	}
}

func TestAPIAnorakAgents(t *testing.T) {
	// a running server, since approving a plan pushes the task branch through the hooks
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		enableAnorakAgents(t, 1)
		conn := connectAnorakEngine(t, 1, 2)
		secrets := make([]string, 0, len(agenttest.SecretFixtures))
		for _, f := range agenttest.SecretFixtures {
			secrets = append(secrets, f.Secret)
		}
		checkLogs := checkLogsHoldNone(t, secrets)
		token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)
		base := "/api/v1/repos/user2/repo1/agents/tasks"
		post := func(path, key string, body any, status int) *api.AgentCommandResult {
			t.Helper()
			req := NewRequestWithJSON(t, "POST", base+path, body).AddTokenAuth(token)
			if key != "" {
				req.SetHeader("Idempotency-Key", key)
			}
			resp := MakeRequest(t, req, status)
			if status >= 300 {
				return nil
			}
			return DecodeJSON(t, resp, &api.AgentCommandResult{})
		}
		errorOf := func(path, key string, body any, status int) map[string]any {
			t.Helper()
			req := NewRequestWithJSON(t, "POST", base+path, body).AddTokenAuth(token)
			if key != "" {
				req.SetHeader("Idempotency-Key", key)
			}
			return DecodeJSON(t, MakeRequest(t, req, status), map[string]any{})
		}
		create := api.CreateAgentTaskOption{Title: "Add dark mode", BaseBranch: "master", Engine: "claude", Text: "plan it"}

		t.Run("Create", func(t *testing.T) {
			first := post("", "create-1", create, http.StatusCreated)
			assert.EqualValues(t, 1, first.Index)
			assert.Equal(t, "queued", first.Status)
			again := post("", "create-1", create, http.StatusOK)
			assert.True(t, again.Replayed)
			assert.Equal(t, first.Seq, again.Seq)
			other := create
			other.Title = "Other"
			assert.Equal(t, "idempotency_key_reused", errorOf("", "create-1", other, http.StatusConflict)["error"])
			assert.Equal(t, "invalid", errorOf("", "", create, http.StatusUnprocessableEntity)["error"], "the key is required")
			noEngine := create
			noEngine.Engine = "codex"
			refused := errorOf("", "refused", noEngine, http.StatusConflict)
			assert.Equal(t, "not_connected", refused["error"])
			assert.Equal(t, setting.AppURL+"user/settings/agents", refused["connect_url"], "where the person connects it")
			assert.Equal(t, "not_connected", errorOf("", "refused", noEngine, http.StatusConflict)["error"], "a refusal releases its key, so a retry is checked again")
		})

		t.Run("Malformed and oversized", func(t *testing.T) {
			secret := agenttest.SecretFixtures[0].Secret
			req := NewRequestWithBody(t, "POST", base, strings.NewReader(`{"title": "`+secret+`", `)).AddTokenAuth(token).SetHeader("Idempotency-Key", "bad")
			resp := MakeRequest(t, req, http.StatusUnprocessableEntity)
			agenttest.AssertNoSecrets(t, resp.Body.String())
			big := create
			big.Text = secret + strings.Repeat("a", agent.MaxFieldBytes)
			got := errorOf("", "big", big, http.StatusRequestEntityTooLarge)
			assert.Equal(t, "too_large", got["error"])
			agenttest.AssertNoSecrets(t, fmt.Sprint(got))
		})

		t.Run("Read", func(t *testing.T) {
			task := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", base+"/1").AddTokenAuth(token), http.StatusOK), &api.AgentTask{})
			assert.Equal(t, "Add dark mode", task.Title)
			assert.EqualValues(t, 2, task.HeadSeq)
			page := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", base+"/1/events?after=0&limit=1"), http.StatusOK), &api.AgentEventPage{})
			require.Len(t, page.Events, 1, "anonymous visitors read a public repo's conversations")
			assert.Equal(t, "task.created", page.Events[0]["kind"])
			assert.EqualValues(t, 1, page.Next)
			page = DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/1/events?after=%d", base, page.Next)), http.StatusOK), &api.AgentEventPage{})
			require.Len(t, page.Events, 1)
			assert.Equal(t, "turn.started", page.Events[0]["kind"])
			assert.Zero(t, page.Next)
			second := post("", "create-2", create, http.StatusCreated)
			list := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", base+"?limit=1"), http.StatusOK), []api.AgentTask{})
			require.Len(t, list, 1)
			assert.Equal(t, second.Index, list[0].Index, "newest first")
			list = DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s?before=%d", base, second.Index)), http.StatusOK), []api.AgentTask{})
			require.Len(t, list, 1)
			assert.EqualValues(t, 1, list[0].Index)
			MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo2/agents/tasks"), http.StatusNotFound) // private
		})

		t.Run("Create in build mode", func(t *testing.T) {
			build := create
			build.Mode = "review"
			assert.Equal(t, "invalid", errorOf("", "mode", build, http.StatusUnprocessableEntity)["error"])
			build.Mode = "build"
			index := post("", "build", build, http.StatusCreated).Index
			task := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/%d", base, index)).AddTokenAuth(token), http.StatusOK), &api.AgentTask{})
			assert.Equal(t, "build", task.Phase)
			assert.Contains(t, task.Branch, "add-dark-mode", "the first turn builds on the task branch")
		})

		t.Run("Operations", func(t *testing.T) {
			stale := errorOf("/1/messages", "m-1", api.AgentMessageOption{Text: "go", Mode: "plan", AfterSeq: 99}, http.StatusConflict)
			assert.Equal(t, "stale", stale["error"])
			assert.Equal(t, map[string]any{"after_seq": float64(2)}, stale["current"], "a stale refusal names the current value")
			assert.Equal(t, "invalid_transition", errorOf("/1/messages", "m-2", api.AgentMessageOption{Text: "go", Mode: "plan", AfterSeq: 2}, http.StatusConflict)["error"])

			var all strings.Builder
			for _, f := range agenttest.SecretFixtures {
				if f.Name != "secret" { // a task's registered secrets arrive with its push token, issue 82
					all.WriteString(f.Text + "\n")
				}
			}
			post("/1/comments", "c-1", api.AgentCommentOption{Text: all.String()}, http.StatusOK)
			assert.Equal(t, "Dark mode", post("/1/title", "n-1", api.AgentTitleOption{Title: "  Dark\n mode "}, http.StatusOK).Title)
			stopped := post("/1/stop", "s-1", nil, http.StatusOK)
			assert.Equal(t, "stopped", stopped.Status)
			resumed := post("/1/resume", "r-1", api.AgentResumeOption{AfterSeq: stopped.Seq}, http.StatusOK)
			assert.Equal(t, "queued", resumed.Status)
			assert.Equal(t, "no_plan", errorOf("/1/plan/approve", "a-1", api.AgentApprovePlanOption{RevisionID: "x"}, http.StatusConflict)["error"])
			assert.Equal(t, "stale", errorOf("/1/approvals/nope", "q-1", api.AgentAnswerOption{Decision: "allow_once"}, http.StatusConflict)["error"])
			assert.Equal(t, "already_driver", errorOf("/1/takeover", "t-1", api.AgentTakeoverOption{DriverID: 2}, http.StatusConflict)["error"])
			assert.Equal(t, "not_ready", errorOf("/1/pull", "p-1", api.AgentOpenPROption{PRIndex: 1}, http.StatusConflict)["error"])
			closed := post("/1/close", "x-1", nil, http.StatusOK)
			assert.Equal(t, "done", closed.Status)

			var seqs []int64
			for after := int64(0); ; {
				page := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/1/events?after=%d&limit=3", base, after)), http.StatusOK), &api.AgentEventPage{})
				for _, e := range page.Events {
					seq, _ := e["seq"].(float64)
					seqs = append(seqs, int64(seq))
				}
				if page.Next == 0 {
					break
				}
				after = page.Next
			}
			require.Len(t, seqs, int(closed.Seq))
			for i, seq := range seqs {
				assert.EqualValues(t, i+1, seq, "pages that split batches neither skip nor repeat events")
			}
			assert.Equal(t, "done", post("/1/archive", "ar-1", nil, http.StatusOK).Status)
			assert.True(t, DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", base+"/1"), http.StatusOK), &api.AgentTask{}).Archived, "a completed task archives")

			events := MakeRequest(t, NewRequest(t, "GET", base+"/1/events"), http.StatusOK).Body.String()
			agenttest.AssertNoSecrets(t, events) // a user's text is redacted before it is saved
			assert.Contains(t, events, "[REDACTED:")
		})

		t.Run("Refused", func(t *testing.T) {
			MakeRequest(t, NewRequestWithJSON(t, "POST", base+"/1/comments", api.AgentCommentOption{Text: "x"}).SetHeader("Idempotency-Key", "anon"), http.StatusUnauthorized)
			readToken := getUserToken(t, "user2", auth_model.AccessTokenScopeReadRepository)
			MakeRequest(t, NewRequestWithJSON(t, "POST", base+"/1/comments", api.AgentCommentOption{Text: "x"}).AddTokenAuth(readToken).SetHeader("Idempotency-Key", "ro"), http.StatusForbidden)
			require.NoError(t, db.Insert(t.Context(), &repo_model.RepoUnit{RepoID: 2, Type: unit_model.TypeAgents}))
			private := "/api/v1/repos/user2/repo2/agents/tasks"
			MakeRequest(t, NewRequest(t, "GET", private).AddTokenAuth(token), http.StatusOK)
			publicOnly := getUserToken(t, "user2", auth_model.AccessTokenScopePublicOnly, auth_model.AccessTokenScopeReadRepository)
			MakeRequest(t, NewRequest(t, "GET", private).AddTokenAuth(publicOnly), http.StatusNotFound)
			user4 := getUserToken(t, "user4", auth_model.AccessTokenScopeWriteRepository)
			req := NewRequestWithJSON(t, "POST", base, create).AddTokenAuth(user4).SetHeader("Idempotency-Key", "u4")
			assert.Equal(t, "forbidden", DecodeJSON(t, MakeRequest(t, req, http.StatusForbidden), map[string]any{})["error"], "Code read alone does not run agents")

			defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
			MakeRequest(t, NewRequest(t, "GET", base+"/1"), http.StatusNotFound)
			MakeRequest(t, NewRequestWithJSON(t, "POST", base+"/1/comments", api.AgentCommentOption{Text: "x"}).AddTokenAuth(token).SetHeader("Idempotency-Key", "off"), http.StatusNotFound)
			MakeRequest(t, NewRequestWithJSON(t, "POST", base+"/1/comments", api.AgentCommentOption{Text: "x"}).SetHeader("Idempotency-Key", "off"), http.StatusNotFound)
		})

		t.Run("Issue links", func(t *testing.T) {
			issueToken := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteIssue)
			publicOnly := getUserToken(t, "user2", auth_model.AccessTokenScopePublicOnly, auth_model.AccessTokenScopeReadRepository, auth_model.AccessTokenScopeReadIssue)
			newIssue := func() int64 {
				req := NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/issues", &api.CreateIssueOption{Title: "linked"}).AddTokenAuth(issueToken)
				return DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &api.Issue{}).ID
			}
			lastEvent := func(index int64) map[string]any {
				page := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/%d/events", base, index)), http.StatusOK), &api.AgentEventPage{})
				return page.Events[len(page.Events)-1]
			}
			links := func(index int64, token string) (ids []int64) {
				req := NewRequest(t, "GET", fmt.Sprintf("%s/%d/issues", base, index))
				if token != "" {
					req.AddTokenAuth(token)
				}
				for _, l := range DecodeJSON(t, MakeRequest(t, req, http.StatusOK), []api.AgentIssueLink{}) {
					ids = append(ids, l.IssueID)
				}
				return ids
			}
			unlink := func(index, issueID int64, key string) *api.AgentCommandResult {
				req := NewRequest(t, "DELETE", fmt.Sprintf("%s/%d/issues/%d", base, index, issueID)).AddTokenAuth(token).SetHeader("Idempotency-Key", key)
				return DecodeJSON(t, MakeRequest(t, req, http.StatusOK), &api.AgentCommandResult{})
			}
			no := false

			withIssues := create
			withIssues.Issues = []api.AgentLinkIssueOption{{IssueID: 1}, {IssueID: 4, Closes: &no}} // repo1's, and private repo2's
			index := post("", "links", withIssues, http.StatusCreated).Index
			created := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/%d/events?limit=1", base, index)), http.StatusOK), &struct {
				Events []struct{ Data agent.TaskCreated }
			}{})
			assert.Equal(t, []agent.IssueLink{{IssueID: 1, Closes: true}, {IssueID: 4}}, created.Events[0].Data.Issues)
			tooMany := create
			for range agent.MaxIssueLinks + 1 {
				tooMany.Issues = append(tooMany.Issues, api.AgentLinkIssueOption{IssueID: 1})
			}
			assert.Equal(t, "invalid", errorOf("", "links-11", tooMany, http.StatusUnprocessableEntity)["error"])
			tooMany.Issues = tooMany.Issues[:2]
			assert.Equal(t, "invalid", errorOf("", "links-twice", tooMany, http.StatusUnprocessableEntity)["error"], "each issue once")
			tooMany.Issues = []api.AgentLinkIssueOption{{IssueID: 2}}
			assert.Equal(t, "invalid", errorOf("", "links-pull", tooMany, http.StatusUnprocessableEntity)["error"], "a pull request")

			got := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/%d/issues", base, index)).AddTokenAuth(token), http.StatusOK), []api.AgentIssueLink{})
			require.Len(t, got, 2)
			assert.Equal(t, api.AgentIssueLink{IssueID: 4, Repository: "user2/repo2", Number: 1, Title: got[1].Title, State: api.StateClosed, HTMLURL: setting.AppURL + "user2/repo2/issues/1"}, got[1])
			assert.Equal(t, []int64{1}, links(index, ""), "a private repo's issue is hidden from those who can't read it")
			assert.Equal(t, []int64{1}, links(index, publicOnly), "and from a public-only token")

			op := fmt.Sprintf("/%d/issues", index)
			first := post(op, "l-1", api.AgentLinkIssueOption{IssueID: 5}, http.StatusOK)
			assert.Equal(t, []any{"issue.linked", map[string]any{"issue_id": float64(5), "closes": true}}, []any{lastEvent(index)["kind"], lastEvent(index)["data"]})
			assert.True(t, post(op, "l-1", api.AgentLinkIssueOption{IssueID: 5, Closes: new(true)}, http.StatusOK).Replayed, "closes left out is on")
			assert.Equal(t, "idempotency_key_reused", errorOf(op, "l-1", api.AgentLinkIssueOption{IssueID: 5, Closes: &no}, http.StatusConflict)["error"])
			assert.Equal(t, first.Seq+1, post(op, "l-2", api.AgentLinkIssueOption{IssueID: 5, Closes: new(true)}, http.StatusOK).Seq)
			assert.Equal(t, "command.noop", lastEvent(index)["kind"], "the same link again")
			post(op, "l-3", api.AgentLinkIssueOption{IssueID: 5, Closes: &no}, http.StatusOK)
			assert.Equal(t, map[string]any{"issue_id": float64(5), "closes": false}, lastEvent(index)["data"], "a change of closes")

			private := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 50})
			private.IsPrivate = true
			require.NoError(t, repo_model.UpdateRepositoryColsNoAutoTime(t.Context(), private, "is_private"))
			for name, id := range map[string]int64{"pull request": 2, "missing": 999999, "unreadable": 13} {
				assert.Equal(t, "invalid", errorOf(op, "bad-"+name, api.AgentLinkIssueOption{IssueID: id}, http.StatusUnprocessableEntity)["error"], name)
			}
			req := NewRequest(t, "DELETE", fmt.Sprintf("%s/%d/issues/13", base, index)).AddTokenAuth(token).SetHeader("Idempotency-Key", "bad-unlink")
			assert.Equal(t, "invalid", DecodeJSON(t, MakeRequest(t, req, http.StatusUnprocessableEntity), map[string]any{})["error"], "unlinking needs the issue read too")
			private.IsPrivate = false
			require.NoError(t, repo_model.UpdateRepositoryColsNoAutoTime(t.Context(), private, "is_private"))
			user4 := getUserToken(t, "user4", auth_model.AccessTokenScopeWriteRepository)
			req = NewRequestWithJSON(t, "POST", base+op, api.AgentLinkIssueOption{IssueID: 1}).AddTokenAuth(user4).SetHeader("Idempotency-Key", "u4")
			MakeRequest(t, req, http.StatusForbidden)
			publicWrite := getUserToken(t, "user2", auth_model.AccessTokenScopePublicOnly, auth_model.AccessTokenScopeWriteRepository)
			req = NewRequestWithJSON(t, "POST", base+op, api.AgentLinkIssueOption{IssueID: 7}).AddTokenAuth(publicWrite).SetHeader("Idempotency-Key", "public")
			assert.Equal(t, "invalid", DecodeJSON(t, MakeRequest(t, req, http.StatusUnprocessableEntity), map[string]any{})["error"], "a public-only token links no private repo's issue")

			for i := 3; i < agent.MaxIssueLinks; i++ {
				post(op, fmt.Sprint("fill-", i), api.AgentLinkIssueOption{IssueID: newIssue()}, http.StatusOK)
			}
			eleventh := newIssue()
			assert.Equal(t, "too_many", errorOf(op, "eleventh", api.AgentLinkIssueOption{IssueID: eleventh}, http.StatusConflict)["error"])
			unlink(index, 5, "u-1")
			assert.Equal(t, []any{"issue.unlinked", map[string]any{"issue_id": float64(5)}}, []any{lastEvent(index)["kind"], lastEvent(index)["data"]})
			unlink(index, 5, "u-2")
			assert.Equal(t, "command.noop", lastEvent(index)["kind"], "unlinking an issue the task isn't linked to")
			post(op, "eleventh-2", api.AgentLinkIssueOption{IssueID: eleventh}, http.StatusOK)
			post(fmt.Sprintf("/%d/close", index), "links-close", nil, http.StatusOK)
			unlink(index, eleventh, "u-3")
			assert.Equal(t, "issue.unlinked", lastEvent(index)["kind"], "in every status")

			// a task in private repo2 linked to the same public issue shows only to its readers
			connectAnorakEngine(t, 2, 2)
			req = NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo2/agents/tasks", api.CreateAgentTaskOption{
				Title: "Private", BaseBranch: "master", Engine: "claude", Text: "plan it", Issues: []api.AgentLinkIssueOption{{IssueID: 1}},
			}).AddTokenAuth(token).SetHeader("Idempotency-Key", "links-private")
			privateIndex := DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &api.AgentCommandResult{}).Index
			tasks := func(token, query string) (names []string, next int64) {
				req := NewRequest(t, "GET", "/api/v1/repos/user2/repo1/issues/1/agent-tasks"+query)
				if token != "" {
					req.AddTokenAuth(token)
				}
				page := DecodeJSON(t, MakeRequest(t, req, http.StatusOK), &api.AgentLinkedTaskPage{})
				for _, l := range page.Tasks {
					names = append(names, fmt.Sprintf("%s#%d", l.Repository, l.Index))
				}
				return names, page.Next
			}
			mine, theirs := fmt.Sprintf("user2/repo1#%d", index), fmt.Sprintf("user2/repo2#%d", privateIndex)
			names, next := tasks(issueToken, "")
			assert.Equal(t, []any{[]string{theirs, mine}, int64(0)}, []any{names, next}, "newest first")
			names, next = tasks(issueToken, "?limit=1")
			require.Equal(t, []string{theirs}, names)
			names, _ = tasks(issueToken, fmt.Sprintf("?limit=1&before=%d", next))
			assert.Equal(t, []string{mine}, names)
			names, _ = tasks("", "?limit=1")
			assert.Equal(t, []string{mine}, names, "a page goes on past the tasks the viewer can't read")
			names, _ = tasks(publicOnly, "")
			assert.Equal(t, []string{mine}, names)
			MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/issues/2/agent-tasks"), http.StatusNotFound) // a pull request

			// the issue page's Agent tasks section and its web routes
			type section struct {
				Tasks []struct {
					ID   int64  `json:"id"`
					Repo string `json:"repo"`
				} `json:"tasks"`
				Next     int64  `json:"next"`
				CanLink  bool   `json:"canLink"`
				StartURL string `json:"startUrl"`
			}
			sectionOf := func(session *TestSession, link string) *section {
				req := NewRequest(t, "GET", link)
				var resp *httptest.ResponseRecorder
				if session != nil {
					resp = session.MakeRequest(t, req, http.StatusOK)
				} else {
					resp = MakeRequest(t, req, http.StatusOK)
				}
				props, ok := NewHTMLParser(t, resp.Body).Find("#issue-agent-tasks").Attr("data-props")
				if !ok {
					return nil
				}
				s := &section{}
				require.NoError(t, json.Unmarshal([]byte(props), s))
				return s
			}
			repos := func(s *section) (out []string) {
				for _, task := range s.Tasks {
					out = append(out, task.Repo)
				}
				return out
			}
			user2Web, user4Web := loginUser(t, "user2"), loginUser(t, "user4")
			got2 := sectionOf(user2Web, "/user2/repo1/issues/1")
			assert.Equal(t, []string{"user2/repo2", ""}, repos(got2), "another repo's task names its repo")
			assert.Equal(t, []any{true, "/?issue=user2/repo1%231"}, []any{got2.CanLink, got2.StartURL}, "Home's box, which picks the issue's repo")
			anon := sectionOf(nil, "/user2/repo1/issues/1")
			require.NotNil(t, anon, "a reader of a linked task sees the section")
			assert.Equal(t, []any{[]string{""}, false, ""}, []any{repos(anon), anon.CanLink, anon.StartURL}, "the private repo's task is hidden")
			got4 := sectionOf(user4Web, "/user2/repo1/issues/1")
			assert.Equal(t, "/?issue=user2/repo1%231", got4.StartURL, "the same for whom can't run agents here")
			assert.Nil(t, sectionOf(user2Web, "/user2/repo1/pulls/2"), "no section on a pull request")

			page := DecodeJSON(t, user2Web.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/issues/1/agent-tasks?limit=1"), http.StatusOK), &section{})
			require.Equal(t, []string{"user2/repo2"}, repos(page))
			page = DecodeJSON(t, user2Web.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/user2/repo1/issues/1/agent-tasks?limit=1&before=%d", page.Next)), http.StatusOK), &section{})
			assert.Equal(t, []string{""}, repos(page))
			page = DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/issues/1/agent-tasks"), http.StatusOK), &section{})
			assert.Equal(t, []string{""}, repos(page), "per viewer")
			user2Web.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/pulls/2/agent-tasks"), http.StatusNotFound)

			pickable := create
			pickable.Title = "Pick me"
			open := post("", "links-open", pickable, http.StatusCreated).Index
			pickable.Title = "Pick me, done"
			post(fmt.Sprintf("/%d/close", post("", "links-done", pickable, http.StatusCreated).Index), "links-done-close", nil, http.StatusOK)
			linkable := func(session *TestSession, q string) (ids []int64) {
				for _, task := range DecodeJSON(t, session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/issues/1/agent-tasks/linkable?q="+url.QueryEscape(q)), http.StatusOK), &section{}).Tasks {
					ids = append(ids, task.ID)
				}
				return ids
			}
			openTask, _, err := anorak_model.GetAgentTask(t.Context(), 1, open)
			require.NoError(t, err)
			assert.Equal(t, []int64{openTask.ID}, linkable(user2Web, "Pick me"), "open ones only")
			assert.Empty(t, linkable(user2Web, "Private"), "not one linked already")
			assert.Empty(t, linkable(user4Web, "Pick me"), "none where they can't run agents")
			MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/issues/1/agent-tasks/linkable"), http.StatusSeeOther)

			privateTask, _, err := anorak_model.GetAgentTask(t.Context(), 2, privateIndex)
			require.NoError(t, err)
			setPending := func(pending bool) {
				_, err := db.GetEngine(t.Context()).Where("task_id = ? AND issue_id = 1", privateTask.ID).Cols("pending_unlink").Update(&anorak_model.AgentIssueLink{PendingUnlink: pending})
				require.NoError(t, err)
			}
			setPending(true)
			assert.Equal(t, []string{""}, repos(sectionOf(user2Web, "/user2/repo1/issues/1")), "a pending unlink is hidden")
			assert.Equal(t, []int64{privateTask.ID}, linkable(user2Web, "Private"), "and can be linked again")
			setPending(false)

			// node tasks show only where the viewer reads Actions, which no one does with the unit off
			actions := unittest.AssertExistsAndLoadBean(t, &repo_model.RepoUnit{RepoID: 1, Type: unit_model.TypeActions})
			_, err = db.DeleteByID[repo_model.RepoUnit](t.Context(), actions.ID)
			require.NoError(t, err)
			linkedTask, _, err := anorak_model.GetAgentTask(t.Context(), 1, index)
			require.NoError(t, err)
			for _, task := range []*anorak_model.AgentTask{linkedTask, openTask} {
				task.NodeRunID = 1
				require.NoError(t, anorak_model.UpdateAgentTaskCols(t.Context(), task, "node_run_id"))
			}
			assert.Equal(t, []string{"user2/repo2"}, repos(sectionOf(user2Web, "/user2/repo1/issues/1")), "a node task is hidden")
			assert.Empty(t, linkable(user2Web, "Pick me"), "and not offered")
			for _, task := range []*anorak_model.AgentTask{linkedTask, openTask} {
				task.NodeRunID = 0
				require.NoError(t, anorak_model.UpdateAgentTaskCols(t.Context(), task, "node_run_id"))
			}
			actions.ID = 0
			require.NoError(t, db.Insert(t.Context(), actions))
		})

		t.Run("Lifecycle", func(t *testing.T) {
			ctx := t.Context()
			repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
			require.NoError(t, anorak_model.SetAgentRepoAutoIssues(ctx, repo.ID, false)) // its pull lines name only the issues it links
			t.Cleanup(func() { require.NoError(t, anorak_model.SetAgentRepoAutoIssues(context.Background(), repo.ID, true)) })
			index := post("", "life", create, http.StatusCreated).Index
			op := func(name string) string { return fmt.Sprintf("/%d/%s", index, name) }
			get := func() *api.AgentTask {
				return DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/%d", base, index)), http.StatusOK), &api.AgentTask{})
			}
			turnID := func() string {
				task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
				require.NoError(t, err)
				require.True(t, has)
				return task.TurnID
			}
			event := func(kind agent.Kind, data any) anorak_service.RunnerEvent {
				b, err := json.Marshal(data)
				require.NoError(t, err)
				return anorak_service.RunnerEvent{ID: uuid.Must(uuid.NewV7()).String(), Kind: kind, Turn: turnID(), Data: b}
			}

			// a fake runner plans, asks for a tool approval and proposes a plan holding every pattern fixture
			attempt, gen, _, err := anorak_service.GrantLease(ctx, repo, index, conn.RunnerID, conn.ID)
			require.NoError(t, err)
			requestID := uuid.Must(uuid.NewV7()).String()
			_, err = anorak_service.IngestRunnerBatch(ctx, repo, index, conn.RunnerID, attempt, gen, []anorak_service.RunnerEvent{
				event(agent.KindApprovalRequested, agent.ApprovalRequested{RequestID: requestID, CallID: "c1", Tool: "bash", Summary: "run the tests", Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}}),
			})
			require.NoError(t, err)
			assert.Equal(t, "needs_you", get().Status)
			post(op("approvals/"+requestID), "answer", api.AgentAnswerOption{Decision: "allow_once"}, http.StatusOK)
			assert.Equal(t, "running", get().Status)
			var plan strings.Builder
			for _, f := range agenttest.SecretFixtures {
				if f.Name != "secret" {
					plan.WriteString(f.Text + "\n")
				}
			}
			revision := uuid.Must(uuid.NewV7()).String()
			_, err = anorak_service.IngestRunnerBatch(ctx, repo, index, conn.RunnerID, attempt, gen, []anorak_service.RunnerEvent{
				event(agent.KindPlanRevised, agent.PlanRevised{RevisionID: revision, Number: 1, Text: plan.String()}),
				event(agent.KindTurnCompleted, agent.TurnCompleted{PlanRevision: revision}),
			})
			require.NoError(t, err)
			assert.Equal(t, "plan_ready", get().Status)
			planned := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", base+op("git")).AddTokenAuth(token), http.StatusOK), &api.AgentTaskGit{})
			master := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/branches/master").AddTokenAuth(token), http.StatusOK), &api.Branch{})
			assert.Nil(t, planned.Branch)
			require.NotNil(t, planned.Files)
			assert.Equal(t, [3]string{"base", "master", master.Commit.ID}, [3]string{planned.Files.Of, planned.Files.Name, planned.Files.SHA}, "Files shows where the first build turn will start")
			start := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/user2/repo1/agents/%d/git/files/rows?sha=%s&path=README.md", index, planned.Files.SHA)), http.StatusOK), &anorak_service.AgentTaskFile{})
			assert.Equal(t, "text", start.Kind, "a task that has only planned opens the start branch's files")
			events := MakeRequest(t, NewRequest(t, "GET", base+op("events")), http.StatusOK).Body.String()
			assert.Contains(t, events, "plan.revised")
			agenttest.AssertNoSecrets(t, events)

			// the driver edits the plan, and approving the old revision names the new one
			post(op("plan"), "edit", api.AgentPlanOption{RevisionID: revision, Text: "1. add a toggle"}, http.StatusOK)
			stale := errorOf(op("plan/approve"), "approve-old", api.AgentApprovePlanOption{RevisionID: revision}, http.StatusConflict)
			current, _ := stale["current"].(map[string]any)
			edited, _ := current["revision_id"].(string)
			require.NotEmpty(t, edited)
			post(op("plan/approve"), "approve", api.AgentApprovePlanOption{RevisionID: edited}, http.StatusOK)
			task := get()
			assert.Equal(t, "build", task.Phase)
			require.NotEmpty(t, task.Branch)
			gitOf := func(path, token string) *api.AgentTaskGit {
				req := NewRequest(t, "GET", path)
				if token != "" {
					req.AddTokenAuth(token)
				}
				return DecodeJSON(t, MakeRequest(t, req, http.StatusOK), &api.AgentTaskGit{})
			}
			g := gitOf(base+op("git"), token)
			assert.Equal(t, task.Branch, g.Branch.Name)
			assert.Equal(t, "ok", g.Branch.State)
			assert.Zero(t, g.Branch.Ahead)
			assert.Empty(t, g.Commits)
			assert.Equal(t, "no_checkpoint", g.Blocker)

			// the build turn checkpoints a commit on the task branch, and a pull request from it is recorded
			attempt, gen, _, err = anorak_service.GrantLease(ctx, repo, index, conn.RunnerID, conn.ID)
			require.NoError(t, err)
			file := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/contents/dark-mode.txt", api.CreateFileOptions{
				FileOptions: api.FileOptions{BranchName: task.Branch, Message: "add dark mode"}, ContentBase64: "ZGFyaw==",
			}).AddTokenAuth(token), http.StatusCreated), &api.FileResponse{})
			_, err = anorak_service.IngestRunnerBatch(ctx, repo, index, conn.RunnerID, attempt, gen, []anorak_service.RunnerEvent{
				event(agent.KindCheckpoint, agent.Checkpoint{SHA: file.Commit.SHA, Branch: task.Branch}),
				event(agent.KindTurnCompleted, agent.TurnCompleted{}),
			})
			require.NoError(t, err)
			g = gitOf(base+op("git"), token)
			require.Len(t, g.Commits, 1)
			assert.Equal(t, api.AgentGitCommit{SHA: file.Commit.SHA, Summary: "add dark mode", Time: g.Commits[0].Time, URL: "/user2/repo1/commit/" + file.Commit.SHA, Build: 1, Checkpoint: true}, *g.Commits[0])
			assert.Empty(t, g.CommitChecks)
			MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/statuses/"+file.Commit.SHA, api.CreateStatusOption{
				State: commitstatus.CommitStatusSuccess, Context: "anorak/build",
			}).AddTokenAuth(token), http.StatusCreated)
			g = gitOf(base+op("git"), token)
			assert.Equal(t, map[string]*api.AgentGitCommitChecks{file.Commit.SHA: {State: "success", Context: "anorak/build"}}, g.CommitChecks, "for the chat's checkpoint line")
			for _, s := range []struct {
				context string
				state   commitstatus.CommitStatusState
			}{{"anorak/test", commitstatus.CommitStatusPending}, {"anorak/test", commitstatus.CommitStatusSuccess}, {"anorak/lint", commitstatus.CommitStatusPending}} {
				MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/statuses/"+file.Commit.SHA, api.CreateStatusOption{
					State: s.state, Context: s.context,
				}).AddTokenAuth(token), http.StatusCreated)
			}
			times := map[string][2]bool{}
			for _, s := range gitOf(base+op("git"), token).Checks.Statuses {
				times[s.Context] = [2]bool{s.StartedAt != nil, s.FinishedAt != nil}
			}
			assert.Equal(t, map[string][2]bool{"anorak/build": {false, false}, "anorak/test": {true, true}, "anorak/lint": {true, false}}, times, "started and finished, still running, or no pending status first")
			assert.Equal(t, 1, g.Branch.Ahead)
			assert.Equal(t, "clean", g.Merge.State)
			assert.Empty(t, g.Blocker, "the driver may record a pull request now")
			diff := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", base+op("git/diff")+"?sha="+g.Branch.HeadSHA), http.StatusOK), &api.AgentTaskDiff{})
			assert.Equal(t, []*api.AgentDiffFile{{Path: "dark-mode.txt", Status: "added", Additions: 1}}, diff.Files, "the branch's change since its base, to anyone who reads the code")
			assert.Equal(t, g.Branch.HeadSHA, diff.HeadSHA)
			assert.Equal(t, "/user2/repo1/compare/"+diff.BaseSHA+"..."+diff.HeadSHA, diff.CompareURL, "the same range, by commit ID")
			moved := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", base+op("git/diff")+"?sha=0000"), http.StatusConflict), &api.AgentError{})
			assert.Equal(t, "stale", moved.Error)
			assert.Equal(t, g.Branch.HeadSHA, moved.Current["head_sha"])
			patch := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", base+op("git/diff/file")+"?sha="+g.Branch.HeadSHA+"&path=dark-mode.txt"), http.StatusOK), &api.AgentTaskDiffFile{})
			assert.Contains(t, patch.Patch, "+dark")
			assert.False(t, patch.Truncated)
			MakeRequest(t, NewRequest(t, "GET", base+op("git/diff/file")+"?sha="+g.Branch.HeadSHA+"&path=README.md"), http.StatusNotFound) // only a listed file
			require.NotNil(t, g.Files)
			assert.NotNil(t, g.Files.PushedAt)
			assert.Equal(t, api.AgentGitFiles{Of: "branch", Name: task.Branch, SHA: g.Branch.HeadSHA, PushedAt: g.Files.PushedAt, EditURL: "/user2/repo1/_edit/" + task.Branch + "/"}, *g.Files, "Files shows the head Changes does; its driver may edit the branch")
			pageFiles := fmt.Sprintf("/user2/repo1/agents/%d/git/files", index)
			fileNames := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", pageFiles+"/list?sha="+g.Files.SHA), http.StatusOK), &anorak_service.AgentTaskFileList{})
			assert.Equal(t, []string{"dark-mode.txt", "README.md"}, fileNames.Files, "the commit's files alone: the agent's journals are in the agents store")
			assert.Zero(t, fileNames.More)
			folder := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", pageFiles+"?sha="+g.Files.SHA), http.StatusOK), &anorak_service.AgentTaskFolder{})
			require.Len(t, folder.Nodes, 2)
			assert.Equal(t, [2]string{"dark-mode.txt", "blob"}, [2]string{folder.Nodes[0].FullPath, folder.Nodes[0].EntryMode})
			assert.NotEmpty(t, folder.Nodes[0].EntryIcon)
			for _, query := range []string{"/list?sha=0000", "?sha=0000"} {
				moved := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", pageFiles+query), http.StatusConflict), &api.AgentError{})
				assert.Equal(t, [2]any{"stale", g.Files.SHA}, [2]any{moved.Error, moved.Current["sha"]}, query)
			}
			for _, dir := range []string{"README.md", "nope", "../x"} { // a file, nothing, outside the tree
				MakeRequest(t, NewRequest(t, "GET", pageFiles+"?sha="+g.Files.SHA+"&path="+url.QueryEscape(dir)), http.StatusNotFound)
			}
			fileRows := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", pageFiles+"/rows?sha="+g.Files.SHA+"&path=dark-mode.txt"), http.StatusOK), &anorak_service.AgentTaskFile{})
			assert.Equal(t, [3]any{"text", 1, int64(4)}, [3]any{fileRows.Kind, fileRows.Lines, fileRows.Size}, "the file the task added, opened in Files")
			require.Len(t, fileRows.Rows, 1)
			assert.Contains(t, string(fileRows.Rows[0]), "dark")
			assert.Equal(t, "/user2/repo1/raw/commit/"+g.Files.SHA+"/dark-mode.txt", fileRows.RawURL)
			anonymous := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/user2/repo1/agents/%d/git", index)), http.StatusOK), &api.AgentTaskGit{})
			assert.Empty(t, anonymous.Files.EditURL, "an anonymous reader can't edit the branch")
			moved = DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", pageFiles+"/rows?sha=0000&path=dark-mode.txt"), http.StatusConflict), &api.AgentError{})
			assert.Equal(t, [2]any{"stale", g.Files.SHA}, [2]any{moved.Error, moved.Current["sha"]})
			for _, p := range []string{"nope.txt", "", "../README.md"} { // nothing, no path, outside the tree
				assert.Equal(t, "not_found", DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", pageFiles+"/rows?sha="+g.Files.SHA+"&path="+url.QueryEscape(p)), http.StatusNotFound), &api.AgentError{}).Error, p)
			}
			code := unittest.AssertExistsAndLoadBean(t, &repo_model.RepoUnit{RepoID: repo.ID, Type: unit_model.TypeCode})
			_, err = db.DeleteByID[repo_model.RepoUnit](ctx, code.ID)
			require.NoError(t, err)
			restored := false
			restoreCode := func() {
				if !restored {
					restored = true
					require.NoError(t, db.Insert(context.Background(), code))
				}
			}
			t.Cleanup(restoreCode) // also when a request below fails
			reads := []string{"?sha=", "/list?sha=", "/rows?path=dark-mode.txt&sha="}
			for _, query := range reads { // a reader who may not read the code, as for /git/diff
				MakeRequest(t, NewRequest(t, "GET", pageFiles+query+g.Files.SHA), http.StatusNotFound)
			}
			MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/user2/repo1/agents/%d/git/diff/changed?path=dark-mode.txt&sha=%s", index, g.Branch.HeadSHA)), http.StatusNotFound)
			restoreCode()
			addFile := func(branch, path, content string) {
				MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/contents/"+path, api.CreateFileOptions{
					FileOptions: api.FileOptions{BranchName: branch, Message: "add " + path}, ContentBase64: base64.StdEncoding.EncodeToString([]byte(content)),
				}).AddTokenAuth(token), http.StatusCreated)
			}
			addFile("master", "base-only.txt", "base") // the base moves on after the branch left it
			addFile(task.Branch, "a*b.txt", "star\n")  // a name that would be a pattern
			g = gitOf(base+op("git"), token)
			diff = DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", base+op("git/diff")+"?sha="+g.Branch.HeadSHA), http.StatusOK), &api.AgentTaskDiff{})
			names := make([]string, 0, len(diff.Files))
			for _, f := range diff.Files {
				names = append(names, f.Path)
			}
			assert.Equal(t, []string{"a*b.txt", "dark-mode.txt"}, names, "only the branch's changes, from where it left the base")
			patch = DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", base+op("git/diff/file")+"?sha="+g.Branch.HeadSHA+"&path="+url.QueryEscape("a*b.txt")), http.StatusOK), &api.AgentTaskDiffFile{})
			assert.Contains(t, patch.Patch, "+star")
			assert.NotContains(t, patch.Patch, "dark", "that file alone")
			pageDiff := fmt.Sprintf("/user2/repo1/agents/%d/git/diff", index)
			rows := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", pageDiff+"/rows?sha="+g.Branch.HeadSHA+"&path="+url.QueryEscape("a*b.txt")), http.StatusOK), &anorak_service.AgentTaskDiffRows{})
			require.Len(t, rows.Rows, 2, "the page reads the file as rendered rows")
			assert.Equal(t, [2]any{"add", 1}, [2]any{rows.Rows[1].Kind, rows.Rows[1].New})
			assert.Contains(t, string(rows.Rows[1].HTML), "star")
			changed := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", pageDiff+"/changed?sha="+g.Branch.HeadSHA+"&path="+url.QueryEscape("a*b.txt")), http.StatusOK), &anorak_service.AgentTaskChangedLines{})
			assert.Equal(t, [][2]int{{1, 1}}, changed.Lines, "the lines the rows add")
			MakeRequest(t, NewRequest(t, "GET", pageDiff+"/changed?sha="+g.Branch.HeadSHA+"&path=README.md"), http.StatusNotFound) // only a listed file
			MakeRequest(t, NewRequest(t, "GET", pageDiff+"/changed?sha=0000&path="+url.QueryEscape("a*b.txt")), http.StatusConflict)
			MakeRequest(t, NewRequest(t, "GET", pageDiff+"?sha="+g.Branch.HeadSHA+"&whitespace=ignore"), http.StatusOK)
			MakeRequest(t, NewRequest(t, "GET", pageDiff+"/lines?sha="+g.Branch.HeadSHA+"&path="+url.QueryEscape("a*b.txt")+"&last_left=0&last_right=0&left=2&right=2&direction=up"), http.StatusBadRequest) // an added file has no gaps
			web := gitOf(fmt.Sprintf("/user2/repo1/agents/%d/git", index), "")
			assert.Equal(t, "driver_only", web.Blocker, "the page's route answers as the API does, here to an anonymous reader")
			assert.Equal(t, g.Commits, web.Commits)
			// every kind of file the Files tab tells apart, opened through its route
			png := "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89"
			add := func(path, content string) *api.ChangeFileOperation {
				return &api.ChangeFileOperation{Operation: "create", Path: path, ContentBase64: base64.StdEncoding.EncodeToString([]byte(content))}
			}
			MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/contents", &api.ChangeFilesOptions{
				FileOptions: api.FileOptions{BranchName: task.Branch, Message: "add files of each kind"},
				Files:       []*api.ChangeFileOperation{add("logo.png", png), add("data.bin", "\x00\x01\x02"), add("dir/a b#c.txt", "<script>x</script>\n")},
			}).AddTokenAuth(token), http.StatusCreated)
			g = gitOf(base+op("git"), token)
			openFile := func(path string) *anorak_service.AgentTaskFile {
				t.Helper()
				return DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", pageFiles+"/rows?sha="+g.Files.SHA+"&path="+url.QueryEscape(path)), http.StatusOK), &anorak_service.AgentTaskFile{})
			}
			escaped := openFile("dir/a b#c.txt")
			assert.NotContains(t, string(escaped.Rows[0]), "<script>", "escaped")
			assert.Equal(t, "/user2/repo1/raw/commit/"+g.Files.SHA+"/dir/a%20b%23c.txt", escaped.RawURL)
			assert.Equal(t, [2]string{"image", "binary"}, [2]string{openFile("logo.png").Kind, openFile("data.bin").Kind})
			restoreSize := test.MockVariableValue(&setting.UI.MaxDisplayFileSize, 2)
			assert.Equal(t, "too_large", openFile("dir/a b#c.txt").Kind)
			restoreSize()
			assert.Equal(t, "invalid", errorOf(op("pull"), "pull-other", api.AgentOpenPROption{PRIndex: 2}, http.StatusUnprocessableEntity)["error"], "a pull request from another branch")
			// the linked issues go into the task's pull request as lines the driver can write
			no := false
			post(op("issues"), "link-1", api.AgentLinkIssueOption{IssueID: 1}, http.StatusOK)              // repo1's own
			post(op("issues"), "link-glob", api.AgentLinkIssueOption{IssueID: 10}, http.StatusOK)          // user2/glob's, public
			post(op("issues"), "link-4", api.AgentLinkIssueOption{IssueID: 4, Closes: &no}, http.StatusOK) // private repo2's
			pullBody := func(index int64) string {
				return DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/user2/repo1/pulls/%d", index)).AddTokenAuth(token), http.StatusOK), &api.PullRequest{}).Body
			}
			const linesStart, linesEnd = "<!-- anorak:issues -->\n", "\n<!-- /anorak:issues -->"
			type cardIssue struct {
				Ref      string `json:"ref"`
				PullNote string `json:"pull_note"`
			}
			web2 := loginUser(t, "user2")
			card := func() (notes map[string]string, stale bool) {
				st := DecodeJSON(t, web2.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/user2/repo1/agents/%d/state", index)), http.StatusOK), &struct {
					Issues []cardIssue `json:"issues"`
					Stale  bool        `json:"issue_lines_stale"`
				}{})
				notes = map[string]string{}
				for _, i := range st.Issues {
					notes[i.Ref] = i.PullNote
				}
				return notes, st.Stale
			}
			pr := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/pulls", api.CreatePullRequestOption{
				Head: task.Branch, Base: "master", Title: "Add dark mode",
			}).AddTokenAuth(token), http.StatusCreated), &api.PullRequest{})
			assert.Equal(t, pr.Index, get().PRIndex, "recorded as it opens, as when an agent's tea opens one")
			assert.Equal(t, linesStart+"Close #1\nClose user2/glob#1"+linesEnd, pullBody(pr.Index), "written as it's recorded; not the private repo's")
			MakeRequest(t, NewRequestWithJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/repos/user2/repo1/pulls/%d", pr.Index), &api.EditPullRequestOption{Body: new("Mine.\n\n" + pullBody(pr.Index))}).AddTokenAuth(token), http.StatusCreated)
			MakeRequest(t, NewRequest(t, "DELETE", base+op("issues/1")).AddTokenAuth(token).SetHeader("Idempotency-Key", "unlink-1"), http.StatusOK)
			assert.Equal(t, "Mine.\n\n"+linesStart+"Close user2/glob#1"+linesEnd, pullBody(pr.Index), "only the lines change")
			notes, linesStale := card()
			assert.Equal(t, map[string]string{"user2/glob#1": "", "user2/repo2#1": "private"}, notes)
			assert.False(t, linesStale)
			before := get().HeadSeq
			post(op("pull"), "pull", api.AgentOpenPROption{PRIndex: pr.Index}, http.StatusOK)
			again := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s?after=%d", base+op("events"), before)), http.StatusOK), &api.AgentEventPage{})
			require.Len(t, again.Events, 1)
			assert.Equal(t, "command.noop", again.Events[0]["kind"], "recording it again changes nothing")
			elsewhere := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/pulls", api.CreatePullRequestOption{
				Head: task.Branch, Base: "branch2", Title: "Elsewhere",
			}).AddTokenAuth(token), http.StatusCreated), &api.PullRequest{})
			assert.Equal(t, pr.Index, get().PRIndex, "a pull request to another base isn't the task's")
			MakeRequest(t, NewRequestWithJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/repos/user2/repo1/pulls/%d", elsewhere.Index), &api.EditPullRequestOption{State: new("closed")}).AddTokenAuth(token), http.StatusCreated)
			g = gitOf(base+op("git"), token)
			require.NotNil(t, g.Pull)
			assert.Equal(t, api.AgentGitPull{Index: pr.Index, Title: "Add dark mode", State: "open", URL: "/user2/repo1/pulls/" + strconv.FormatInt(pr.Index, 10), Checks: g.Pull.Checks}, *g.Pull)
			assert.Equal(t, "pull_exists", g.Blocker)
			row, _, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
			require.NoError(t, err)
			hidden, err := anorak_service.AgentTaskGit(ctx, nil, access_model.Permission{}, repo, row)
			require.NoError(t, err)
			assert.Nil(t, hidden.Pull, "nothing of the pull request without Pull requests read")
			assert.Equal(t, g.Commits, hidden.Commits)
			post(op("settings"), "settings", api.AgentSettingsOption{Engine: "claude", Model: "sonnet"}, http.StatusOK)
			assert.Equal(t, "sonnet", get().Model, "the next turns' model")
			coder := &anorak_model.AgentProfile{Name: "Coder", Engine: "claude", Model: "opus", Instructions: "Be brief."}
			security := &anorak_model.AgentProfile{Name: "Security", Engine: "claude", Model: "sonnet", Instructions: "Injection."}
			docs := &anorak_model.AgentProfile{Name: "Docs", Engine: "claude", Model: "sonnet"}
			theirs := &anorak_model.AgentProfile{Name: "Theirs", Engine: "claude"}
			for p, owner := range map[*anorak_model.AgentProfile]int64{coder: 2, security: 2, docs: 2, theirs: 4} {
				require.NoError(t, anorak_service.CreateAgentProfile(ctx, owner, p))
			}
			post(op("settings"), "settings-agent", api.AgentSettingsOption{Agent: coder.ID, Reviewers: []int64{security.ID, docs.ID}}, http.StatusOK)
			got := get()
			assert.Equal(t, &api.AgentTaskAgent{ID: coder.ID, Name: "Coder", Engine: "claude", Model: "opus"}, got.Agent)
			assert.Equal(t, []*api.AgentTaskAgent{
				{ID: security.ID, Name: "Security", Engine: "claude", Model: "sonnet"},
				{ID: docs.ID, Name: "Docs", Engine: "claude", Model: "sonnet"},
			}, got.Reviewers, "two reviewers on one model")
			assert.Equal(t, "stale", errorOf(op("settings"), "settings-mcp", api.AgentSettingsOption{MCPAllowed: new("not-the-digest")}, http.StatusConflict)["error"], "mcp_allowed reaches the command")
			assert.Equal(t, "invalid", errorOf(op("settings"), "settings-theirs", api.AgentSettingsOption{Agent: theirs.ID}, http.StatusUnprocessableEntity)["error"])
			assert.Equal(t, "invalid", errorOf(op("settings"), "settings-theirs-r", api.AgentSettingsOption{Reviewers: []int64{theirs.ID}}, http.StatusUnprocessableEntity)["error"])
			_, err = anorak_service.DeleteAgentProfile(ctx, 2, docs.ID)
			require.NoError(t, err)
			assert.True(t, get().Reviewers[1].Deleted, "a deleted agent's copy stays, shown as deleted")

			// whoever can write to the code can run agents, whatever team grant it comes from
			enableAnorakAgents(t, 3)
			user4 := getUserToken(t, "user4", auth_model.AccessTokenScopeWriteRepository)
			setTeamUnit := func(tp unit_model.Type, mode perm_model.AccessMode) {
				_, err := db.GetEngine(ctx).Where("team_id = 2 AND type = ?", tp).Delete(&organization.TeamUnit{})
				require.NoError(t, err)
				require.NoError(t, db.Insert(ctx, &organization.TeamUnit{OrgID: 3, TeamID: 2, Type: tp, AccessMode: mode}))
			}
			createIn3 := func(key string, status int) map[string]any {
				req := NewRequestWithJSON(t, "POST", "/api/v1/repos/org3/repo3/agents/tasks", create).AddTokenAuth(user4).SetHeader("Idempotency-Key", key)
				return DecodeJSON(t, MakeRequest(t, req, status), map[string]any{})
			}
			assert.Equal(t, "no_host", createIn3("g-1", http.StatusConflict)["error"], "Code write passes, and repo3 has no agent host yet")
			_, err = db.GetEngine(ctx).ID(2).Cols("authorize").Update(&organization.Team{AccessMode: perm_model.AccessModeNone}) // per-unit access, as the UI makes teams
			require.NoError(t, err)
			setTeamUnit(unit_model.TypeAgents, perm_model.AccessModeWrite)
			setTeamUnit(unit_model.TypeCode, perm_model.AccessModeRead)
			assert.Equal(t, "forbidden", createIn3("g-2", http.StatusForbidden)["error"], "an Agents grant with Code read")
			setTeamUnit(unit_model.TypeCode, perm_model.AccessModeWrite)
			connectAnorakEngine(t, 3, 2)
			assert.Equal(t, "not_mapped", createIn3("g-3", http.StatusConflict)["error"], "the host doesn't map user4")

			// a collaborator with write takes over the waiting task
			MakeRequest(t, NewRequestWithJSON(t, "PUT", "/api/v1/repos/user2/repo1/collaborators/user4", api.AddCollaboratorOption{Permission: new(api.RepoWritePermission("write"))}).AddTokenAuth(token), http.StatusNoContent)
			connectAnorakEngine(t, 1, 4)
			req := NewRequestWithJSON(t, "POST", base+op("takeover"), api.AgentTakeoverOption{DriverID: 2}).AddTokenAuth(user4).SetHeader("Idempotency-Key", "takeover")
			MakeRequest(t, req, http.StatusOK)
			task = get()
			assert.EqualValues(t, 4, task.DriverID)
			assert.Equal(t, "Mine.\n\n"+linesStart+"Refs user2/glob#1"+linesEnd, pullBody(pr.Index), "user4 can't close user2/glob's issues")
			notes, _ = card()
			assert.Equal(t, "cant_close", notes["user2/glob#1"])

			// reads catch the projection up from the journal first
			require.NoError(t, anorak_model.DeleteAgentRowsByRepo(ctx, repo.ID))
			rebuilt := get()
			assert.Equal(t, []any{task.HeadSeq, task.Status, task.DriverID, task.PRIndex, task.Branch, task.ApprovedRevision},
				[]any{rebuilt.HeadSeq, rebuilt.Status, rebuilt.DriverID, rebuilt.PRIndex, rebuilt.Branch, rebuilt.ApprovedRevision})
			list := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", base+"?limit=1"), http.StatusOK), []api.AgentTask{})
			require.Len(t, list, 1)
			assert.Equal(t, index, list[0].Index, "the list catches up too")

			// deleting the task may take its branch too, but never from under an open pull request
			withBranch := fmt.Sprintf("%s/%d?branch=true", base, index)
			refused := DecodeJSON(t, MakeRequest(t, NewRequest(t, "DELETE", withBranch).AddTokenAuth(user4), http.StatusConflict), map[string]any{})
			assert.Equal(t, "pull_open", refused["error"])
			get() // nothing went
			MakeRequest(t, NewRequestWithJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/repos/user2/repo1/pulls/%d", pr.Index), &api.EditPullRequestOption{State: new("closed")}).AddTokenAuth(token), http.StatusCreated)
			assert.Equal(t, "driver_only", gitOf(base+op("git"), token).Blocker, "a pull request closed unmerged leaves room for another")
			linkAs4 := NewRequestWithJSON(t, "POST", base+op("issues"), api.AgentLinkIssueOption{IssueID: 10, Closes: &no}).AddTokenAuth(user4).SetHeader("Idempotency-Key", "glob-off")
			MakeRequest(t, linkAs4, http.StatusOK)
			_, linesStale = card()
			assert.True(t, linesStale, "a closed pull request takes no edit")
			assert.Contains(t, pullBody(pr.Index), "Refs user2/glob#1")
			closedPull := NewRequestWithJSON(t, "POST", base+op("pull"), api.AgentOpenPROption{PRIndex: pr.Index}).AddTokenAuth(user4).SetHeader("Idempotency-Key", "pull-closed")
			assert.Equal(t, "invalid", DecodeJSON(t, MakeRequest(t, closedPull, http.StatusUnprocessableEntity), map[string]any{})["error"], "nor is one closed unmerged recorded")
			openPull := func(key string) *api.AgentCommandResult {
				req := NewRequestWithJSON(t, "POST", base+op("pull"), api.AgentOpenPROption{}).AddTokenAuth(user4).SetHeader("Idempotency-Key", key)
				return DecodeJSON(t, MakeRequest(t, req, http.StatusOK), &api.AgentCommandResult{})
			}
			pulls := func() int64 {
				n, err := db.GetEngine(ctx).Where("base_repo_id = ?", repo.ID).Count(new(issues_model.PullRequest))
				require.NoError(t, err)
				return n
			}
			count := pulls()
			MakeRequest(t, NewRequestWithJSON(t, "POST", base+op("pull"), api.AgentOpenPROption{}).AddTokenAuth(user4), http.StatusUnprocessableEntity) // no Idempotency-Key
			MakeRequest(t, NewRequestWithJSON(t, "POST", base+op("pull"), api.AgentOpenPROption{}).AddTokenAuth(token).SetHeader("Idempotency-Key", "open-not-driver"), http.StatusForbidden)
			assert.Equal(t, count, pulls(), "a refused request opens nothing")
			opened := openPull("open")
			assert.NotZero(t, opened.PRIndex)
			assert.NotEqual(t, pr.Index, opened.PRIndex, "the server opens another")
			created := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/user2/repo1/pulls/%d", opened.PRIndex)).AddTokenAuth(token), http.StatusOK), &api.PullRequest{})
			assert.Equal(t, []string{"user4", "Add dark mode"}, []string{created.Poster.UserName, created.Title}, "as the driver, titled as the task")
			assert.Equal(t, fmt.Sprintf("Opened from Anorak task %s/user2/repo1/agents/%d\n\n", strings.TrimSuffix(setting.AppURL, "/"), index)+linesStart+"Refs user2/glob#1"+linesEnd, created.Body)
			_, linesStale = card()
			assert.False(t, linesStale, "the next change writes them")
			assert.Equal(t, opened.PRIndex, openPull("open-again").PRIndex, "and never a second")
			assert.Equal(t, opened.PRIndex, get().PRIndex)
			MakeRequest(t, NewRequestWithJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/repos/user2/repo1/pulls/%d", opened.PRIndex), &api.EditPullRequestOption{State: new("closed")}).AddTokenAuth(token), http.StatusCreated)
			assert.Equal(t, opened.PRIndex, openPull("open").PRIndex, "the same key replays the first answer")
			assert.Equal(t, count+1, pulls(), "and opens nothing more")

			// work after a merged pull request shows, and the pull request that carries it becomes the task's
			newPull := func(title string) *api.PullRequest {
				req := NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/pulls", api.CreatePullRequestOption{Head: task.Branch, Base: "master", Title: title}).AddTokenAuth(token)
				return DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &api.PullRequest{})
			}
			first := newPull("Merge dark mode")
			require.NoError(t, queue.GetManager().FlushAll(ctx, 5*time.Second))
			MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/user2/repo1/pulls/%d/merge", first.Index),
				&forms.MergePullRequestForm{Do: string(repo_model.MergeStyleMerge)}).AddTokenAuth(token), http.StatusOK)
			g = gitOf(base+op("git"), token)
			require.NotNil(t, g.Pull)
			assert.Equal(t, []any{first.Index, "merged", "merged", "pull_exists"}, []any{g.Pull.Index, g.Pull.State, g.Branch.State, g.Blocker})
			assert.Equal(t, g.Branch.HeadSHA, g.Files.SHA, "a merged branch's Files show what it held")
			diff = DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", base+op("git/diff")+"?sha="+g.Branch.HeadSHA), http.StatusOK), &api.AgentTaskDiff{})
			compare := loginUser(t, "user2").MakeRequest(t, NewRequest(t, "GET", diff.CompareURL), http.StatusOK)
			inspectCompare(t, NewHTMLParser(t, compare.Body), 5, []string{"a*b.txt", "dark-mode.txt", "logo.png"}) // with the files of each kind Files opened
			addFile(task.Branch, "dispatch.txt", "manual\n")
			g = gitOf(base+op("git"), token)
			assert.Equal(t, []any{"ok", 1, "driver_only"}, []any{g.Branch.State, g.Branch.Ahead, g.Blocker}, "the new work, with room for its pull request")
			require.Len(t, g.Commits, 1)
			assert.Equal(t, "add dispatch.txt", g.Commits[0].Summary)
			diff = DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", base+op("git/diff")+"?sha="+g.Branch.HeadSHA), http.StatusOK), &api.AgentTaskDiff{})
			require.Len(t, diff.Files, 1)
			assert.Equal(t, "dispatch.txt", diff.Files[0].Path)
			second := newPull("Manual runs")
			assert.Equal(t, second.Index, get().PRIndex, "recorded as it opens, after the merged one")
			g = gitOf(base+op("git"), token)
			require.NotNil(t, g.Pull)
			assert.Equal(t, []any{second.Index, "open", "pull_exists"}, []any{g.Pull.Index, g.Pull.State, g.Blocker})
			require.NoError(t, anorak_model.DeleteAgentRowsByRepo(ctx, repo.ID))
			assert.Equal(t, second.Index, get().PRIndex, "rebuilt from the journal")
			MakeRequest(t, NewRequestWithJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/repos/user2/repo1/pulls/%d", second.Index), &api.EditPullRequestOption{State: new("closed")}).AddTokenAuth(token), http.StatusCreated)
			MakeRequest(t, NewRequest(t, "DELETE", withBranch).AddTokenAuth(user4), http.StatusNoContent)
			MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/branches/"+task.Branch).AddTokenAuth(token), http.StatusNotFound)
		})

		checkLogs()
	})
}

// TestAPIAnorakAgentsUsed reads who worked on a task: its agents, a sub-agent with the one it started, and that
// sub-agent's events page by page, as each reader may see them.
func TestAPIAnorakAgentsUsed(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentRunner), new(anorak_model.AgentRunnerToken), new(anorak_model.AgentConnection), new(anorak_model.AgentHostUser), new(anorak_model.AgentRepoSetting)))
		_, asRunner := registerAnorakHost(t, "user2/repo1", 2)
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, user2)
		require.NoError(t, err)
		created, err := anorak_service.RunAgentCommand(ctx, user2, perm, repo, 0, anorak_service.AgentCommand{Op: anorak_service.OpCreate, IdempotencyKey: "used", Title: "Look around", BaseBranch: "master", Engine: "claude", Text: "read the code", Mode: agent.PhaseBuild})
		require.NoError(t, err)
		lease := DecodeJSON(t, MakeRequest(t, asRunner(NewRequest(t, "POST", agent.RunnerAPIPrefix+"/poll")), http.StatusOK), &agent.Lease{})
		send := func(events ...agent.RunnerEvent) []int64 {
			t.Helper()
			var seqs []int64
			for len(events) > 0 {
				n := min(len(events), 100)
				batch := agent.EventBatch{Gen: lease.Gen, Events: events[:n]}
				acks := DecodeJSON(t, MakeRequest(t, asRunner(NewRequestWithJSON(t, "POST", fmt.Sprintf("%s/leases/%s/events", agent.RunnerAPIPrefix, lease.Attempt), batch)), http.StatusOK), &agent.EventAcks{})
				for _, a := range acks.Acks {
					seqs = append(seqs, a.Seq)
				}
				events = events[n:]
			}
			return seqs
		}
		event := func(kind agent.Kind, data any) agent.RunnerEvent {
			b, err := json.Marshal(data)
			require.NoError(t, err)
			return agent.RunnerEvent{ID: uuid.Must(uuid.NewV7()).String(), Kind: kind, Turn: lease.Turn, Data: b}
		}
		prompt := func(p string) json.Value {
			b, err := json.Marshal(map[string]string{"prompt": p})
			require.NoError(t, err)
			return b
		}
		token := getUserToken(t, "user2", auth_model.AccessTokenScopeReadRepository)
		base := fmt.Sprintf("/api/v1/repos/user2/repo1/agents/tasks/%d", created.Index)

		started := send(
			event(agent.KindToolCall, agent.ToolCall{CallID: "a", Tool: "Agent", Title: "Agent · Reader", Input: prompt("read it"), SubAgent: &agent.SubAgentCall{Name: "Reader", Type: "Explore"}}),
			event(agent.KindToolCall, agent.ToolCall{CallID: "n", Tool: "Agent", Title: "Agent · Inner", Input: prompt("look closer"), Parent: "a", SubAgent: &agent.SubAgentCall{Name: "Inner"}}),
			event(agent.KindToolCall, agent.ToolCall{CallID: "m", Tool: "Read", Title: "Read go.mod"}), // the main agent's
			event(agent.KindToolCall, agent.ToolCall{CallID: "mem", Tool: agent.MemoryTool, Title: "Read the note about keys", Input: json.Value(`{"action":"view","note":"keys"}`), Parent: "a"}),
		)
		aSeq, mainSeq, memSeq := started[0], started[2], started[3]
		task := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", base).AddTokenAuth(token), http.StatusOK), &api.AgentTask{})
		assert.Equal(t, 2, task.SubAgentsRunning)

		var steps []agent.RunnerEvent
		for i := range 210 {
			id := fmt.Sprintf("s%d", i)
			steps = append(steps, event(agent.KindToolCall, agent.ToolCall{CallID: id, Tool: "Read", Title: fmt.Sprintf("Read file %d", i), Parent: "a"}))
			if i < 209 {
				steps = append(steps, event(agent.KindToolResult, agent.ToolResult{CallID: id, Status: agent.ToolOK, Output: "x"}))
			}
		}
		stepSeqs := send(steps...)
		ended := send(
			event(agent.KindToolResult, agent.ToolResult{CallID: "mem", Status: agent.ToolOK, Output: "the note"}),
			event(agent.KindToolResult, agent.ToolResult{CallID: "n", Status: agent.ToolOK, Output: "it's **fine** <script>x()</script> ![shot](https://outside.example/x.png)"}),
			event(agent.KindToolResult, agent.ToolResult{CallID: "a", Status: agent.ToolOK, Output: "it is small", SubAgent: &agent.SubAgentResult{Model: "claude-haiku", Tokens: 900}}),
			event(agent.KindToolResult, agent.ToolResult{CallID: "s209", Status: agent.ToolOK, Output: "late"}), // after its sub-agent's result
		)
		want := append(append(append([]int64{}, started[0], started[1], started[3]), stepSeqs...), ended...)

		used := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", base+"/agents").AddTokenAuth(token), http.StatusOK), &api.AgentTaskAgents{})
		assert.Empty(t, used.SubAgents.Running)
		assert.EqualValues(t, 2, used.SubAgents.Total)
		assert.EqualValues(t, 1, used.SubAgents.PreviousTotal)
		require.Len(t, used.SubAgents.Previous, 1)
		reader := used.SubAgents.Previous[0]
		assert.Equal(t, aSeq, reader.Seq)
		assert.Equal(t, "Reader", reader.Name)
		assert.Equal(t, "claude-haiku", reader.Model)
		assert.Equal(t, "ran", reader.ModelSource)
		assert.Equal(t, 1, reader.Turn)
		assert.Equal(t, "build", reader.TurnMode)
		assert.Equal(t, "Read file 209", reader.LastStep, "never the memory call's title")
		require.Len(t, reader.Children, 1)
		assert.Equal(t, "Inner", reader.Children[0].Name)
		require.Len(t, used.Agents, 1)
		assert.Equal(t, []string{"coding"}, used.Agents[0].Roles)
		assert.True(t, used.Agents[0].Running)
		var shape struct {
			SubAgents struct {
				Previous []map[string]json.Value `json:"previous"`
			} `json:"sub_agents"`
		}
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", base+"/agents").AddTokenAuth(token), http.StatusOK), &shape)
		require.Len(t, shape.SubAgents.Previous, 1)
		first := shape.SubAgents.Previous[0]
		for _, key := range []string{"seq", "parent_seq", "turn_agent", "model_source", "failed_steps", "last_step", "children", "tokens"} {
			assert.Contains(t, first, key)
		}

		// its events, page by page, as the API and the page give them
		var seen []int64
		var detail api.AgentSubAgentDetail
		for after := int64(0); ; {
			detail = api.AgentSubAgentDetail{}
			DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/sub-agents/%d?after=%d", base, aSeq, after)).AddTokenAuth(token), http.StatusOK), &detail)
			for _, e := range detail.Events {
				seq, _ := e["seq"].(float64)
				seen = append(seen, int64(seq))
			}
			if detail.Next == 0 {
				break
			}
			assert.Len(t, detail.Events, 200)
			after = detail.Next
		}
		assert.Equal(t, want, seen, "every event of it and the one it started, once, in order")
		assert.Equal(t, &api.AgentSubAgentAsked{Prompt: "read it", State: "given"}, detail.Asked)
		assert.Equal(t, "build", detail.SubAgent.TurnMode)
		assert.Equal(t, &api.AgentSubAgentAnswered{Status: "ok", Output: "it is small"}, detail.Answered)
		MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/sub-agents/%d", base, mainSeq)).AddTokenAuth(token), http.StatusNotFound)

		titleOf := func(req *RequestWrapper) string {
			var page api.AgentSubAgentDetail
			DecodeJSON(t, MakeRequest(t, req, http.StatusOK), &page)
			for _, e := range page.Events {
				if seq, _ := e["seq"].(float64); int64(seq) == memSeq {
					data, _ := e["data"].(map[string]any)
					title, _ := data["title"].(string)
					return title
				}
			}
			return ""
		}
		path := fmt.Sprintf("%s/sub-agents/%d", base, aSeq)
		assert.Equal(t, "Read the note about keys", titleOf(NewRequest(t, "GET", path).AddTokenAuth(token)), "the turn's own person reads its memory call")
		assert.Equal(t, agent.MemoryTool, titleOf(NewRequest(t, "GET", path)), "anyone else gets it hidden, as in the chat")

		session := loginUser(t, "user2")
		var state struct {
			Agents *api.AgentTaskAgents `json:"agents"`
		}
		DecodeJSON(t, session.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/user2/repo1/agents/%d/state", created.Index)), http.StatusOK), &state)
		require.NotNil(t, state.Agents)
		assert.Equal(t, used.SubAgents.Previous[0].Seq, state.Agents.SubAgents.Previous[0].Seq)
		var page struct {
			api.AgentSubAgentDetail
			Users      map[int64]any `json:"users"`
			AnswerHTML string        `json:"answer_html"`
		}
		DecodeJSON(t, session.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/user2/repo1/agents/%d/sub-agents/%d", created.Index, started[1])), http.StatusOK), &page)
		assert.Equal(t, "look closer", page.Asked.Prompt)
		assert.NotNil(t, page.Users)
		assert.Contains(t, page.AnswerHTML, "<strong>fine</strong>")
		assert.NotContains(t, page.AnswerHTML, "<script")
		assert.NotContains(t, page.AnswerHTML, "<img", "an outside image is a link")

		// the task's agents: one changed between turns, a deleted one, two one-off picks apart by effort, a node's
		live := &anorak_model.AgentProfile{OwnerID: 2, Name: "Coder", LowerName: "coder", Engine: "claude"}
		require.NoError(t, db.Insert(ctx, live))
		dbTask, _, err := anorak_model.GetAgentTask(ctx, repo.ID, created.Index)
		require.NoError(t, err)
		turn := func(seq int64, mode agent.Phase, as *agent.Copy, from, to int64) *anorak_model.AgentTurn {
			return &anorak_model.AgentTurn{
				OwnerID: repo.OwnerID, RepoID: repo.ID, TaskID: dbTask.ID, TurnID: uuid.NewString(), Mode: mode, Seq: seq, StartedUnix: from, EndedUnix: to,
				Identity: agent.TurnIdentity{Engine: "claude", Agent: as},
			}
		}
		coder := func(model string) *agent.Copy {
			return &agent.Copy{ID: live.ID, Name: "Coder", AIModel: agent.AIModel{Engine: "claude", Model: model}, Instructions: "secret instructions"}
		}
		gone := turn(10002, agent.PhaseReview, &agent.Copy{ID: live.ID + 1000, Name: "Gone", AIModel: agent.AIModel{Engine: "codex"}}, 300, 330)
		gone.Answer = &agent.ReviewCompleted{Verdict: agent.VerdictChangesNeeded, Summary: "fix it", Findings: []agent.ReviewFinding{{Severity: "high", Text: "x"}}}
		node := turn(10005, agent.PhaseNode, nil, 500, 520)
		node.Identity = agent.TurnIdentity{Engine: "codex", ModelRequested: "gpt-node"}
		require.NoError(t, db.Insert(ctx,
			turn(10000, agent.PhaseBuild, coder("sonnet"), 100, 200),
			turn(10001, agent.PhaseBuild, coder("opus"), 200, 260),
			gone,
			turn(10003, agent.PhaseBuild, &agent.Copy{AIModel: agent.AIModel{Engine: "codex", Model: "gpt", Effort: "high"}}, 400, 410),
			turn(10004, agent.PhaseBuild, &agent.Copy{AIModel: agent.AIModel{Engine: "codex", Model: "gpt", Effort: "low"}}, 410, 420),
			node,
		))
		resp := MakeRequest(t, NewRequest(t, "GET", base+"/agents").AddTokenAuth(token), http.StatusOK)
		assert.NotContains(t, resp.Body.String(), "secret instructions")
		used = DecodeJSON(t, resp, &api.AgentTaskAgents{})
		require.Len(t, used.Agents, 6)
		named := used.Agents[1]
		assert.Equal(t, "opus", named.Model, "its latest copy")
		assert.Equal(t, 2, named.Turns)
		assert.EqualValues(t, 160, named.WorkedSeconds)
		assert.False(t, named.Deleted)
		assert.Equal(t, []string{"high", "low"}, []string{used.Agents[2].Effort, used.Agents[3].Effort})
		reviewer := used.Agents[4]
		assert.Equal(t, "Gone", reviewer.Name)
		assert.True(t, reviewer.Deleted)
		assert.Equal(t, []string{"reviewer"}, reviewer.Roles)
		assert.Equal(t, "changes_needed", reviewer.Verdict)
		assert.Equal(t, new(1), reviewer.Findings)
		assert.Equal(t, []string{"node"}, used.Agents[5].Roles)

		// who may read: no Code read is no task; a node task needs Actions read
		MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo2/agents/tasks/1/agents").AddTokenAuth(getUserToken(t, "user4", auth_model.AccessTokenScopeReadRepository)), http.StatusNotFound)
		actions := unittest.AssertExistsAndLoadBean(t, &repo_model.RepoUnit{RepoID: 1, Type: unit_model.TypeActions})
		_, err = db.DeleteByID[repo_model.RepoUnit](ctx, actions.ID)
		require.NoError(t, err)
		dbTask.NodeRunID = 1
		require.NoError(t, anorak_model.UpdateAgentTaskCols(ctx, dbTask, "node_run_id"))
		MakeRequest(t, NewRequest(t, "GET", base+"/agents").AddTokenAuth(token), http.StatusNotFound)
		MakeRequest(t, NewRequest(t, "GET", path).AddTokenAuth(token), http.StatusNotFound)
		dbTask.NodeRunID = 0
		require.NoError(t, anorak_model.UpdateAgentTaskCols(ctx, dbTask, "node_run_id"))
		actions.ID = 0
		require.NoError(t, db.Insert(ctx, actions))
	})
}
