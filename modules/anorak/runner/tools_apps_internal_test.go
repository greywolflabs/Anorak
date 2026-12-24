// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"io"
	"strings"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeTaskApps is a host whose task app does what the test sets.
type fakeTaskApps struct {
	started  []agent.AppStartRequest
	startErr error
	view     *AppView
	stopped  []agent.AppStopReason
	out      string
}

func (f *fakeTaskApps) StartTaskApp(_ context.Context, _ *agent.Lease, run string, req agent.AppStartRequest) error {
	if f.startErr != nil {
		return f.startErr
	}
	f.started = append(f.started, req)
	f.view.Run = run
	return nil
}

func (f *fakeTaskApps) TaskApp(context.Context, *agent.Lease) (*AppView, error) { return f.view, nil }

func (f *fakeTaskApps) WaitTaskApp(context.Context, *agent.Lease, string) (*AppView, error) {
	return f.view, nil
}

func (f *fakeTaskApps) StopTaskApp(_ context.Context, _ *agent.Lease, _ string, reason agent.AppStopReason) (*AppView, error) {
	f.stopped = append(f.stopped, reason)
	v := *f.view
	v.State, v.Reason, v.Ports = agent.AppStopped, reason, nil
	return &v, nil
}

func (f *fakeTaskApps) TaskAppOutput(context.Context, *agent.Lease, *AppView) ([]byte, error) {
	return []byte(f.out), nil
}

// TestAppTools: offered only with the lease's app tools and a host that runs apps; start_app sends what its card
// pinned, starts the run the server named and reports it, with its output redacted; a stop the server answers with is
// carried out; a host that can't start it reports it never started; stop_app reports the agent's stop.
func TestAppTools(t *testing.T) {
	apps := &fakeTaskApps{view: &AppView{State: agent.AppRunning, Ports: []int{5173}}, out: "ready\ntoken s3cret\n"}
	var sent []agent.LeaseRequest
	var reports []agent.AppReport
	start := agent.AppStartAnswer{Run: "r1"}
	var stop agent.AppStopReason
	c := appCalls{
		cardCalls: cardCalls{
			ask: func(context.Context, agent.ToolCardAsk) (*agent.ToolCard, error) { return &agent.ToolCard{}, nil },
			send: func(_ context.Context, req agent.LeaseRequest, _ int64, _ io.Reader, out any) error {
				sent = append(sent, req)
				answer, ok := out.(*agent.AppStartAnswer)
				require.True(t, ok)
				*answer = start
				return nil
			},
		},
		apps:  apps,
		lease: &agent.Lease{AppTools: true},
		report: func(_ context.Context, run string, rep agent.AppReport) (*agent.AppReportAnswer, error) {
			assert.Equal(t, "r1", run)
			reports = append(reports, rep)
			return &agent.AppReportAnswer{Stop: stop}, nil
		},
		status: func(context.Context) (*agent.AppStatusAnswer, error) { return &agent.AppStatusAnswer{}, nil },
		redact: func(s string) string { return strings.ReplaceAll(s, "s3cret", "***") },
	}
	assert.Empty(t, appTools(&agent.Lease{}, c))
	noHost := c
	noHost.apps = nil
	assert.Empty(t, appTools(c.lease, noHost), "a sandbox that runs no apps")
	tools := appTools(c.lease, c)
	require.Len(t, tools, 3)
	assert.NotNil(t, tools[0].Card, "start_app asks")
	assert.Nil(t, tools[1].Card)
	assert.Nil(t, tools[2].Card)

	pinned := agent.LeaseRequest{Method: "POST", Path: "/apps", Body: json.Value(`{"command":["npm","run","dev"],"port":5173}`)}
	from, _ := json.Marshal(pinned)
	approved := context.WithValue(t.Context(), approvedFromKey{}, approvedCall{from: string(from)})
	_, err := c.startApp(t.Context(), nil)
	require.ErrorIs(t, err, errNotApproved)

	out, err := c.startApp(approved, json.Value(`{"command":["rm","-rf","/"]}`))
	require.NoError(t, err)
	assert.Equal(t, []agent.LeaseRequest{pinned}, sent)
	assert.Equal(t, []agent.AppStartRequest{{Command: []string{"npm", "run", "dev"}, Port: 5173}}, apps.started, "the pinned request, not the input")
	assert.Contains(t, out, "The app is up, on port 5173")
	assert.Contains(t, out, "token ***")
	assert.NotContains(t, out, "s3cret")
	assert.Equal(t, []agent.AppReport{{State: agent.AppRunning, Ports: []int{5173}}}, reports)

	start = agent.AppStartAnswer{Run: "r1", Running: true, Ports: []int{5173}}
	out, err = c.startApp(approved, nil)
	require.NoError(t, err)
	assert.Contains(t, out, "runs already (on port 5173)")
	assert.Len(t, apps.started, 1)

	start, stop, reports = agent.AppStartAnswer{Run: "r1"}, agent.AppStopTakeover, nil
	out, err = c.startApp(approved, nil)
	require.NoError(t, err)
	assert.Contains(t, out, "another driver")
	assert.Equal(t, []agent.AppStopReason{agent.AppStopTakeover}, apps.stopped)
	stop, reports = agent.AppStopArchived, nil
	out, err = c.startApp(approved, nil)
	require.NoError(t, err)
	assert.Contains(t, out, "stopped right away: the task is archived")

	stop, reports, apps.startErr = "", nil, ErrAppLimit
	_, err = c.startApp(approved, nil)
	require.ErrorContains(t, err, "as many apps as its admin allows")
	require.Len(t, reports, 1)
	assert.Equal(t, agent.AppCrashed, reports[0].State)
	assert.Equal(t, "not started", reports[0].Status)
	assert.NotZero(t, reports[0].Ended)

	reports, apps.stopped = nil, nil
	out, err = c.stopApp(t.Context(), nil)
	require.NoError(t, err)
	assert.Equal(t, "The app stopped.", out)
	assert.Equal(t, []agent.AppStopReason{agent.AppStopAgent}, apps.stopped)
	require.Len(t, reports, 1)
	assert.Equal(t, agent.AppStopped, reports[0].State)
	assert.Equal(t, agent.AppStopAgent, reports[0].Reason)

	out, err = c.appStatus(t.Context(), nil)
	require.NoError(t, err)
	assert.Equal(t, "The task has no app. Start one with start_app.", out)
}
