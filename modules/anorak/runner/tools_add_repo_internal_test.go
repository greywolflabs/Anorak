// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var addedUTF8 = agent.LeaseAddedRepo{ID: 7, Owner: "user2", Name: "utf8", Folder: ".anorak-repos/user2/utf8", BaseBranch: "master", Branch: "repo1/task/3-add-dark-mode", BaseSHA: strings.Repeat("a", 40), AddedSeq: 20}

// TestAddRepoTool: add_repo comes only in build turns of a lease that offers it, always asks, and joins the repo the
// server answers; a server it can't reach is asked again, a refusal gives the server's words.
func TestAddRepoTool(t *testing.T) {
	defer test.MockVariableValue(&addRepoRetry, 0)()
	var fail []error
	cards := &fakeCards{answer: func(agent.LeaseRequest) (any, error) {
		if len(fail) > 0 {
			err := fail[0]
			fail = fail[1:]
			return nil, err
		}
		return addedUTF8, nil
	}}
	var joined []agent.LeaseAddedRepo
	join := func(_ context.Context, r agent.LeaseAddedRepo) (string, error) {
		joined = append(joined, r)
		return addedRepoAnswer(r), nil
	}
	assert.Nil(t, addRepoTool(&agent.Lease{Mode: agent.PhaseBuild}, cards.calls(), join))
	assert.Nil(t, addRepoTool(&agent.Lease{Mode: agent.PhasePlan, AddRepo: true}, cards.calls(), join))
	tools := addRepoTool(&agent.Lease{Mode: agent.PhaseBuild, AddRepo: true}, cards.calls(), join)
	require.Len(t, tools, 1)
	tool := tools[0]
	assert.True(t, tool.Asks)
	assert.Empty(t, agent.ToolGroups[agent.ToolAddRepo], "no group: no setting lets it through without a card")

	input := json.Value(`{"repo":"user2/utf8","why":"the API lives there"}`)
	asked, _, err := tool.Card(t.Context(), input)
	require.NoError(t, err)
	assert.Equal(t, "Card of add_repo", asked.Summary)
	approved := approvedCtx(t.Context(), jsonText(cards.request(agent.ToolAddRepo)))

	fail = []error{&APIError{Status: http.StatusBadGateway, ProtocolError: agent.ProtocolError{Code: "http"}}}
	out, err := tool.Call(approved, input)
	require.NoError(t, err)
	assert.Contains(t, out, "Its folder is .anorak-repos/user2/utf8")
	assert.Len(t, cards.sent, 2, "asked again")
	assert.Equal(t, []agent.LeaseAddedRepo{addedUTF8}, joined)

	fail = []error{&APIError{Status: http.StatusConflict, ProtocolError: agent.ProtocolError{Code: "removed", Message: "the repository was removed from the task since it was added"}}}
	_, err = tool.Call(approved, input)
	assert.EqualError(t, err, "the repository was removed from the task since it was added")
	fail = []error{&APIError{Status: http.StatusConflict, ProtocolError: agent.ProtocolError{Code: "fenced"}}}
	_, err = tool.Call(approved, input)
	assert.EqualError(t, err, "the turn's lease has ended")
	bad := &APIError{Status: http.StatusServiceUnavailable, ProtocolError: agent.ProtocolError{Code: "http"}}
	fail = []error{bad, bad, bad}
	_, err = tool.Call(approved, input)
	assert.ErrorContains(t, err, "may or may not be added")
	assert.Len(t, joined, 1)
}

// fakeAddedWS is a workspace that keeps the folders made and the push list.
type fakeAddedWS struct {
	Workspace
	folders []string
	push    []string
}

func (w *fakeAddedWS) AddRepo(_ context.Context, r agent.LeaseAddedRepo) error {
	w.folders = append(w.folders, r.Folder)
	w.push = append(w.push, r.Owner+"/"+r.Name)
	return nil
}

func (w *fakeAddedWS) DropPushRepo(_ context.Context, fullName string) error {
	for i, n := range w.push {
		if n == fullName {
			w.push = append(w.push[:i], w.push[i+1:]...)
			break
		}
	}
	return nil
}

// TestAddedReposJoinLeave: a joined repo is in the lease with the host's clone URL; a removal stops its pushes unless
// the add is newer, and an add older than a removal seen joins nothing.
func TestAddedReposJoinLeave(t *testing.T) {
	ws := &fakeAddedWS{}
	w := &Worktree{ws: ws}
	a := &attempt{
		r:     &Runner{cfg: &Config{URL: "https://anorak.example/"}, spool: &spool{dir: t.TempDir()}},
		lease: &agent.Lease{Attempt: "0190c7a2-1b2c-7d3e-8f40-5a6b7c8d9e0f", Mode: agent.PhaseBuild, AddRepo: true},
		log:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		ctx:   t.Context(),
		done:  map[string]bool{},
	}
	_, err := a.join(t.Context(), w, addedUTF8)
	require.NoError(t, err)
	require.Len(t, a.leaseRepos(), 1)
	assert.Equal(t, "https://anorak.example/user2/utf8.git", a.leaseRepos()[0].CloneURL)
	assert.Equal(t, []string{"user2/utf8"}, ws.push)

	require.NoError(t, a.leftTask(w, addedUTF8.ID, addedUTF8.AddedSeq-1), "a removal from before this add")
	assert.Len(t, a.leaseRepos(), 1)
	assert.Equal(t, []string{"user2/utf8"}, ws.push)
	require.NoError(t, a.leftTask(w, addedUTF8.ID, addedUTF8.AddedSeq+1))
	assert.Empty(t, a.leaseRepos())
	assert.Empty(t, ws.push)

	_, err = a.join(t.Context(), w, addedUTF8)
	assert.ErrorContains(t, err, "removed from the task since it was added", "an answer that crossed the removal")
	again := addedUTF8
	again.AddedSeq += 5
	_, err = a.join(t.Context(), w, again)
	require.NoError(t, err, "added again after the removal")
	assert.Equal(t, []string{"user2/utf8"}, ws.push)
}

// TestRereadRepos: a resumed attempt takes its repos from the server, asking again while it can't be reached, and
// stops once the lease ended; it never prepares from the spool's list.
func TestRereadRepos(t *testing.T) {
	defer test.MockVariableValue(&addRepoRetry, 0)()
	var calls atomic.Int32
	var fenced atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case fenced.Load():
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"fenced","message":"the lease ended"}`))
		case calls.Add(1) == 1:
			w.WriteHeader(http.StatusBadGateway)
		default:
			b, _ := json.Marshal([]agent.LeaseAddedRepo{addedUTF8})
			_, _ = w.Write(b)
		}
	}))
	defer srv.Close()
	newAttempt := func() *attempt {
		ctx, cancel := context.WithCancel(t.Context())
		return &attempt{
			r:      &Runner{cfg: &Config{URL: "https://anorak.example/"}, client: NewClient(srv.URL, "uuid", "token"), spool: &spool{dir: t.TempDir()}},
			lease:  &agent.Lease{Attempt: "0190c7a2-1b2c-7d3e-8f40-5a6b7c8d9e0f", Gen: 1, Mode: agent.PhaseBuild, AddRepo: true, Repos: []agent.LeaseAddedRepo{{ID: 9, Folder: ".anorak-repos/o/gone"}}},
			log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
			ctx:    ctx,
			cancel: cancel,
			parent: t.Context(),
			done:   map[string]bool{},
		}
	}
	a := newAttempt()
	require.True(t, a.rereadRepos())
	assert.GreaterOrEqual(t, calls.Load(), int32(2), "asked again")
	require.Len(t, a.leaseRepos(), 1)
	assert.Equal(t, addedUTF8.ID, a.leaseRepos()[0].ID, "the server's list, not the spool's")
	assert.Equal(t, "https://anorak.example/user2/utf8.git", a.leaseRepos()[0].CloneURL)

	fenced.Store(true)
	a = newAttempt()
	assert.False(t, a.rereadRepos())
	assert.Error(t, a.ctx.Err(), "stopped")
}
