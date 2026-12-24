// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	repo_router "gitea.dev/routers/web/repo"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/pubsub"

	gitea_ws "github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAnorakAgentsLive(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		enableAnorakAgents(t, 1)
		conn := connectAnorakEngine(t, 1, 2)
		t.Cleanup(test.MockVariableValue(&repo_router.AgentsLiveInterval, time.Second)) // a head check resyncs an event not delivered within one interval: leave a busy CI room
		t.Cleanup(test.MockVariableValue(&repo_router.AgentsLiveCheckInterval, 200*time.Millisecond))
		token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)
		base := "/api/v1/repos/user2/repo1/agents/tasks"
		create := api.CreateAgentTaskOption{Title: "Add dark mode", BaseBranch: "master", Engine: "claude", Text: "plan it"}
		created := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", base, create).AddTokenAuth(token).SetHeader("Idempotency-Key", "live"), http.StatusCreated), &api.AgentCommandResult{})
		live := fmt.Sprintf("ws://%s/user2/repo1/agents/%d/live", u.Host, created.Index)

		// dial answers the HTTP status when the upgrade is refused
		dial := func(t *testing.T, target string, session *TestSession) (*gitea_ws.Conn, int, error) {
			header := http.Header{}
			if session != nil {
				c := session.GetRawCookie(setting.SessionConfig.CookieName)
				header.Set("Cookie", c.Name+"="+c.Value)
			}
			c, resp, err := gitea_ws.Dial(t.Context(), target, &gitea_ws.DialOptions{HTTPHeader: header})
			if resp == nil {
				return c, 0, err
			}
			if resp.Body != nil {
				_ = resp.Body.Close()
			}
			return c, resp.StatusCode, err
		}
		open := func(t *testing.T, session *TestSession) *gitea_ws.Conn {
			c, _, err := dial(t, live, session)
			require.NoError(t, err)
			t.Cleanup(func() { _ = c.CloseNow() })
			return c
		}
		// next returns the next message that is not a head check or a state hint
		next := func(t *testing.T, c *gitea_ws.Conn) map[string]any {
			for {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				_, b, err := c.Read(ctx)
				cancel()
				require.NoError(t, err)
				var m map[string]any
				require.NoError(t, json.Unmarshal(b, &m))
				if m["type"] != "head" && m["type"] != "state" {
					return m
				}
			}
		}
		closedWith := func(t *testing.T, c *gitea_ws.Conn) gitea_ws.StatusCode {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			for {
				if _, _, err := c.Read(ctx); err != nil {
					return gitea_ws.CloseStatus(err)
				}
			}
		}

		t.Run("Events", func(t *testing.T) {
			c := open(t, loginUser(t, "user2"))
			ready := next(t, c)
			assert.Equal(t, "ready", ready["type"])
			assert.EqualValues(t, created.Seq, ready["head"])

			req := NewRequestWithJSON(t, "POST", fmt.Sprintf("%s/%d/comments", base, created.Index), api.AgentCommentOption{Text: "looks good"})
			MakeRequest(t, req.AddTokenAuth(token).SetHeader("Idempotency-Key", "live-comment"), http.StatusOK)
			comment := next(t, c)
			assert.Equal(t, "comment", comment["kind"])
			assert.EqualValues(t, created.Seq+1, comment["seq"])

			repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
			attempt, gen, _, err := anorak_service.GrantLease(t.Context(), repo, created.Index, conn.RunnerID, conn.ID)
			require.NoError(t, err)
			assert.Equal(t, "attempt.started", next(t, c)["kind"])
			task, _, err := anorak_model.GetAgentTask(t.Context(), 1, created.Index)
			require.NoError(t, err)
			require.NoError(t, anorak_service.PublishAgentDeltas(t.Context(), repo, created.Index, conn.RunnerID, attempt, gen, []anorak_service.RunnerDelta{
				{Kind: agent.KindDeltaMessage, Turn: task.TurnID, Start: true, Text: strings.Repeat("thinking out loud ", 500)},
			}))
			delta := next(t, c)
			assert.Equal(t, "delta.message", delta["kind"])
			assert.Equal(t, attempt, delta["stream"])
			assert.Nil(t, delta["seq"])
		})

		comment := func(t *testing.T, key, text string) {
			req := NewRequestWithJSON(t, "POST", fmt.Sprintf("%s/%d/comments", base, created.Index), api.AgentCommentOption{Text: text})
			MakeRequest(t, req.AddTokenAuth(token).SetHeader("Idempotency-Key", key), http.StatusOK)
		}
		numberOf := func(m map[string]any, key string) int64 {
			n, _ := m[key].(float64)
			return int64(n)
		}

		t.Run("ReconnectReplays", func(t *testing.T) {
			c := open(t, loginUser(t, "user2"))
			last := numberOf(next(t, c), "head")
			_ = c.CloseNow()
			comment(t, "away-1", "while away")
			comment(t, "away-2", "still away")

			c = open(t, loginUser(t, "user2"))
			head := numberOf(next(t, c), "head")
			assert.Equal(t, last+2, head)
			page := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/%d/events?after=%d", base, created.Index, last)), http.StatusOK), &api.AgentEventPage{})
			require.Len(t, page.Events, 2, "the API replays what the socket missed, up to its head")
			comment(t, "back", "back again")
			assert.Equal(t, head+1, numberOf(next(t, c), "seq"), "then the socket carries on above the head")
		})

		t.Run("JoinRace", func(t *testing.T) {
			// a comment written and published after the socket subscribed but before it read the head
			user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
			repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
			perm, err := access_model.GetDoerRepoPermission(t.Context(), repo, user2)
			require.NoError(t, err)
			var raceErr error
			t.Cleanup(test.MockVariableValue(&repo_router.AgentsLiveAfterSubscribe, func() {
				_, raceErr = anorak_service.RunAgentCommand(t.Context(), user2, perm, repo, created.Index, anorak_service.AgentCommand{Op: anorak_service.OpComment, Text: "racing", IdempotencyKey: "race"})
			}))
			c := open(t, loginUser(t, "user2"))
			head := numberOf(next(t, c), "head")
			require.NoError(t, raceErr)
			repo_router.AgentsLiveAfterSubscribe = nil
			comment(t, "after-race", "after the race")
			assert.Equal(t, head+1, numberOf(next(t, c), "seq"), "the racing comment is in the head, so the socket does not send it")
		})

		t.Run("Refused", func(t *testing.T) {
			assert.Equal(t, gitea_ws.StatusCode(3000), closedWith(t, open(t, nil)), "signed out")
			_, status, err := dial(t, fmt.Sprintf("ws://%s/user2/repo2/agents/1/live", u.Host), loginUser(t, "user4"))
			require.Error(t, err)
			assert.Equal(t, http.StatusNotFound, status, "a private repo the user cannot read")

			defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
			assert.Equal(t, gitea_ws.StatusCode(4404), closedWith(t, open(t, loginUser(t, "user2"))), "agents are off")
		})

		t.Run("Revoked", func(t *testing.T) {
			c := open(t, loginUser(t, "user4"))
			assert.Equal(t, "ready", next(t, c)["type"])
			_, err := db.GetEngine(t.Context()).ID(1).Cols("is_private").Update(&repo_model.Repository{IsPrivate: true})
			require.NoError(t, err)
			defer func() {
				_, err := db.GetEngine(t.Context()).ID(1).Cols("is_private").Update(&repo_model.Repository{IsPrivate: false})
				require.NoError(t, err)
			}()
			assert.Equal(t, gitea_ws.StatusCode(4404), closedWith(t, c), "losing read access closes the socket at the next check")
		})

		t.Run("LogoutEventLost", func(t *testing.T) {
			t.Cleanup(test.MockVariableValue[pubsub.Broker](&pubsub.DefaultBroker, &userEventDropper{Broker: pubsub.DefaultBroker}))
			session := loginUser(t, "user2")
			c := open(t, session)
			assert.Equal(t, "ready", next(t, c)["type"])
			session.MakeRequest(t, NewRequest(t, "GET", "/user/logout"), http.StatusSeeOther)
			assert.Equal(t, gitea_ws.StatusCode(3000), closedWith(t, c), "the session check closes it without the logout event")
		})

		// released reports, without reading from the client, whether the user4 socket's handler let go of it
		released := func() bool { return !pubsub.DefaultBroker.HasTopicSubscribers(pubsub.UserTopic(4)) }

		t.Run("BlockedWriter", func(t *testing.T) {
			// user4 stops reading while deltas fill every buffer, so the socket's write blocks; losing access still closes it
			index := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", base, create).AddTokenAuth(token).SetHeader("Idempotency-Key", "flood"), http.StatusCreated), &api.AgentCommandResult{}).Index
			paced := &pacedBroker{Broker: pubsub.DefaultBroker, topic: anorak_service.AgentTaskTopic(1, index), taken: make(chan struct{}, 1)}
			t.Cleanup(test.MockVariableValue[pubsub.Broker](&pubsub.DefaultBroker, paced))
			t.Cleanup(test.MockVariableValue(&repo_router.AgentsLiveInterval, time.Minute)) // no ping waits on the silent client: only a write can block
			c, _, err := dial(t, fmt.Sprintf("ws://%s/user2/repo1/agents/%d/live", u.Host, index), loginUser(t, "user4"))
			require.NoError(t, err)
			defer c.CloseNow()
			assert.Equal(t, "ready", next(t, c)["type"])
			repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
			attempt, gen, _, err := anorak_service.GrantLease(t.Context(), repo, index, conn.RunnerID, conn.ID)
			require.NoError(t, err)
			<-paced.taken // attempt.started
			task, _, err := anorak_model.GetAgentTask(t.Context(), 1, index)
			require.NoError(t, err)

			// the next delta only once the socket took the last one, until it takes none: it is stuck writing
			text := strings.Repeat("x", agent.MaxFieldBytes)
			for offset := int64(0); ; offset++ {
				require.Less(t, offset, int64(2000), "the socket never blocked")
				require.NoError(t, anorak_service.PublishAgentDeltas(t.Context(), repo, index, conn.RunnerID, attempt, gen, []anorak_service.RunnerDelta{
					{Kind: agent.KindDeltaMessage, Turn: task.TurnID, Offset: offset, Start: offset == 0, Text: text},
				}))
				select {
				case <-paced.taken:
					continue
				case <-time.After(time.Second):
				}
				break
			}

			revoked := time.Now()
			_, err = db.GetEngine(t.Context()).ID(1).Cols("is_private").Update(&repo_model.Repository{IsPrivate: true})
			require.NoError(t, err)
			defer func() {
				_, err := db.GetEngine(t.Context()).ID(1).Cols("is_private").Update(&repo_model.Repository{IsPrivate: false})
				require.NoError(t, err)
			}()
			// the handler lets go of the socket, whose client still reads nothing, well within the 5 seconds a close frame
			// would wait behind the blocked write
			assert.Eventually(t, released, 3*time.Second, 10*time.Millisecond)
			assert.Less(t, time.Since(revoked), 3*time.Second)
		})

		t.Run("SilentClient", func(t *testing.T) {
			// a client that neither reads nor answers the close handshake
			c := open(t, loginUser(t, "user4"))
			assert.Equal(t, "ready", next(t, c)["type"])
			revoked := time.Now()
			_, err := db.GetEngine(t.Context()).ID(1).Cols("is_private").Update(&repo_model.Repository{IsPrivate: true})
			require.NoError(t, err)
			defer func() {
				_, err := db.GetEngine(t.Context()).ID(1).Cols("is_private").Update(&repo_model.Repository{IsPrivate: false})
				require.NoError(t, err)
			}()
			assert.Eventually(t, released, 3*time.Second, 10*time.Millisecond)
			assert.Less(t, time.Since(revoked), 3*time.Second, "well within the 5 seconds the handshake would wait")
		})

		t.Run("SlowSessionStore", func(t *testing.T) {
			stuck := make(chan struct{})
			defer close(stuck)
			t.Cleanup(test.MockVariableValue(&repo_router.AgentsLiveSessionExists, func(string) (bool, error) {
				<-stuck
				return true, nil
			}))
			t.Cleanup(test.MockVariableValue(&repo_router.AgentsLiveCheckTimeout, 300*time.Millisecond))
			c := open(t, loginUser(t, "user2"))
			assert.Equal(t, "ready", next(t, c)["type"])
			assert.Equal(t, gitea_ws.StatusCode(4409), closedWith(t, c), "a check that cannot finish closes the socket for a reconnect")
		})

		t.Run("SessionLifetime", func(t *testing.T) {
			t.Cleanup(test.MockVariableValue(&setting.SessionConfig.Maxlifetime, 1))
			c := open(t, loginUser(t, "user2"))
			assert.Equal(t, "ready", next(t, c)["type"])
			assert.Equal(t, gitea_ws.StatusCode(4409), closedWith(t, c), "a socket outlives no session: it reconnects after one session lifetime")
		})

		t.Run("Logout", func(t *testing.T) {
			session := loginUser(t, "user2")
			c := open(t, session)
			assert.Equal(t, "ready", next(t, c)["type"])
			session.MakeRequest(t, NewRequest(t, "GET", "/user/logout"), http.StatusSeeOther)
			assert.Equal(t, gitea_ws.StatusCode(3000), closedWith(t, c))
		})
	})
}

// userEventDropper loses every user event, such as a logout.
type userEventDropper struct {
	pubsub.Broker
}

func (b *userEventDropper) Publish(topic string, msg []byte) {
	if !strings.HasPrefix(topic, "user-") {
		b.Broker.Publish(topic, msg)
	}
}

// pacedBroker hands a topic's strict subscriber one message at a time and reports each one it takes.
type pacedBroker struct {
	pubsub.Broker
	topic string
	taken chan struct{}
}

func (b *pacedBroker) SubscribeStrict(ctx context.Context, topic string) (<-chan []byte, func(), error) {
	ch, cancel, err := b.Broker.SubscribeStrict(ctx, topic)
	if err != nil || topic != b.topic {
		return ch, cancel, err
	}
	out, done := make(chan []byte), make(chan struct{})
	go func() {
		defer close(out)
		for msg := range ch {
			select {
			case out <- msg:
			case <-done:
				return
			}
			select {
			case b.taken <- struct{}{}:
			case <-done:
				return
			}
		}
	}()
	return out, func() {
		cancel()
		close(done)
	}, nil
}
