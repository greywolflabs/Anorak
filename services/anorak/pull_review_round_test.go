// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pullRoundTest is a pull request whose reviews run on two reviewers of user 2: a on Claude, b on Codex, which the
// person hasn't connected, on a host that reviews pull requests.
type pullRoundTest struct {
	*agentsFixture
	pr   *issues_model.PullRequest
	host *anorak_model.AgentRunner
	a, b *anorak_model.AgentProfile
}

func newPullRoundTest(t *testing.T) *pullRoundTest {
	f := newAgentsFixture(t)
	a := pullReviewsOn(t, f)
	t.Cleanup(agent.MockPullReviewVersions("codex", []string{"2."}))
	b := f.agentProfile(f.user.ID, "Second", "codex", "", "", "")
	require.NoError(t, writeAgentLists(f.ctx, f.user.ID, &AgentLists{Reviewers: []int64{a.ID, b.ID}}))
	setRepoReviews(t, f, map[string]any{"review_reviewers": fmt.Sprintf("[%d,%d]", a.ID, b.ID)})
	p := &pullRoundTest{agentsFixture: f, a: a, b: b, host: fixtureRunner(t, f)}
	p.setHost("2.1.0", agent.ExtensionReviewTurns, agent.ExtensionPullReviews)
	p.pr = unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	return p
}

func (p *pullRoundTest) setHost(version string, ext ...string) {
	p.host.Capabilities.Extensions = ext
	p.host.Capabilities.Engines = []agent.EngineInfo{
		{Name: "claude", Version: version, Logins: []agent.Login{agent.LoginSubscription}},
		{Name: "codex", Version: version, Logins: []agent.Login{agent.LoginSubscription}},
	}
	_, err := db.GetEngine(p.ctx).ID(p.host.ID).Cols("capabilities").Update(p.host)
	require.NoError(p.t, err)
}

func (p *pullRoundTest) start(id string, full bool, why anorak_model.PullReviewWhy) bool {
	p.t.Helper()
	queued, err := StartPullReview(p.ctx, p.repo, p.pr, PullReviewAsk{ID: id, Full: full, Why: why})
	require.NoError(p.t, err)
	return queued
}

func (p *pullRoundTest) row() *anorak_model.PullReview {
	row, _, err := anorak_model.GetPullReview(p.ctx, p.pr.ID)
	require.NoError(p.t, err)
	return row
}

func (p *pullRoundTest) pullTask() *anorak_model.AgentTask { return p.task(p.row().TaskIndex) }

// requests are the task's review.requested, oldest first; skips and stops likewise.
func (p *pullRoundTest) requests() (out []agent.ReviewRequested) {
	for _, e := range p.events(agent.KindReviewRequested) {
		var d agent.ReviewRequested
		require.NoError(p.t, json.Unmarshal(e.Data, &d))
		out = append(out, d)
	}
	return out
}

func (p *pullRoundTest) skips() (out []agent.ReviewSkipped) {
	for _, e := range p.events(agent.KindReviewSkipped) {
		var d agent.ReviewSkipped
		require.NoError(p.t, json.Unmarshal(e.Data, &d))
		out = append(out, d)
	}
	return out
}

func (p *pullRoundTest) events(kind agent.Kind) (out []agent.Envelope) {
	task := p.pullTask()
	events, _, err := listAgentEventsUntil(p.ctx, p.resolved(), task, 0, task.HeadSeq, 0)
	require.NoError(p.t, err)
	for _, e := range events {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// answer runs the queued review turn on the host to its end with the answer, if any, and posts it and settles the
// round as the queue would; it gives the turn and its lease.
func (p *pullRoundTest) answer(answer *agent.ReviewCompleted) (string, *agent.Lease) {
	p.t.Helper()
	turn, lease := p.answerOnly(answer)
	require.NoError(p.t, settlePullReview(p.ctx, p.pr.ID))
	return turn, lease
}

// answerOnly is answer without the queue's settling, as when the queue lost it.
func (p *pullRoundTest) answerOnly(answer *agent.ReviewCompleted) (string, *agent.Lease) {
	p.t.Helper()
	lease, err := DispatchAgentTurn(p.ctx, p.host)
	require.NoError(p.t, err)
	require.NotNil(p.t, lease)
	var batch []RunnerEvent
	if answer != nil {
		batch = append(batch, runnerEvent(agent.KindReviewCompleted, lease.Turn, *answer))
	}
	_, err = IngestRunnerBatch(p.ctx, p.repo, p.pullTask().Index, p.host.ID, lease.Attempt, lease.Gen, append(batch, runnerEvent(agent.KindTurnCompleted, lease.Turn, agent.TurnCompleted{})))
	require.NoError(p.t, err)
	return lease.Turn, lease
}

// push moves the pull request's head; commit makes a commit on parent.
func (p *pullRoundTest) push(head string) {
	require.NoError(p.t, gitcmd.NewCommand("update-ref").AddDynamicArguments(p.pr.GetGitHeadRefName(), head).WithRepo(p.repo).Run(p.ctx))
}

func (p *pullRoundTest) commit(parent, msg string) string {
	out, _, err := gitcmd.NewCommand("commit-tree").AddOptionValues("-m", msg).AddOptionValues("-p", parent).AddDynamicArguments(parent+"^{tree}").
		AddConfig("user.name", "t").AddConfig("user.email", "t@t").WithRepo(p.repo).RunStdString(p.ctx)
	require.NoError(p.t, err)
	return strings.TrimSpace(out)
}

var (
	pullChanges = &agent.ReviewCompleted{Verdict: agent.VerdictChangesNeeded, Summary: "Not yet.", Findings: []agent.ReviewFinding{{Severity: "high", File: "README.md", Line: 1, Text: "Wrong."}}}
	pullFine    = &agent.ReviewCompleted{Verdict: agent.VerdictSignOff, Summary: "Fine.", StillOpen: []string{}}
)

// TestPullReviewRound: a round runs each ticked reviewer at its own range, skips one that can't run, never fixes or
// stalls, and ends with the row's state; a request ID writes its round once, requests during a round merge into one,
// and a newer head stops the running round.
func TestPullReviewRound(t *testing.T) {
	p := newPullRoundTest(t)
	h0, _ := revParseCommit(p.ctx, p.repo, p.pr.GetGitHeadRefName())
	base, err := pullMergeBase(p.ctx, p.repo, p.pr.BaseBranch, h0)
	require.NoError(t, err)

	assert.False(t, p.start("comment:1", false, anorak_model.PullReviewCommand))
	assert.Equal(t, anorak_model.PullReviewRunning, p.row().State)
	r := p.requests()
	require.Len(t, r, 1)
	assert.Equal(t, p.a.ID, r[0].Reviewer.ID)
	assert.Equal(t, []string{"comment:1"}, r[0].RequestIDs)
	assert.Equal(t, base, r[0].BaseSHA, "a first review reads the whole pull request")
	assert.Equal(t, h0, r[0].HeadSHA)
	assert.Equal(t, int64(3), r[0].Pull.Number)
	assert.Equal(t, "refs/pull/3/head", r[0].Pull.PullRef)

	turnA, lease := p.answer(pullChanges)
	assert.Equal(t, h0, lease.BaseSHA, "the host checks out the head it reviews")
	assert.Empty(t, lease.ReadToken, "no other task to read")
	assert.Equal(t, []agent.ReviewSkipped{{Reviewer: copyOf(p.b).Named(), Reason: agent.ReviewNotConnected, RequestIDs: []string{"comment:1"}}}, p.skips())
	assert.Empty(t, p.events(agent.KindReviewFixes), "a pull request's round never fixes")
	assert.Empty(t, p.events(agent.KindReviewStalled))
	assert.Equal(t, agent.StatusIdle, p.pullTask().Status)
	row := p.row()
	assert.Equal(t, anorak_model.PullReviewFailed, row.State)
	assert.Equal(t, &anorak_model.PullReviewDetail{Reviewer: p.b.ID, Reason: agent.ReviewNotConnected}, row.StateDetail)
	assert.Len(t, row.Rounds, 1, "a round of two reviewers counts once")

	seq := p.pullTask().HeadSeq
	assert.True(t, p.start("comment:1", false, anorak_model.PullReviewCommand), "a retry")
	row = p.row() // a crash after the round's write, before the row's
	row.Request, row.State = &anorak_model.PullReviewRequest{IDs: []string{"comment:1"}, Head: h0, Why: anorak_model.PullReviewCommand}, anorak_model.PullReviewDue
	require.NoError(t, anorak_model.SavePullReview(p.ctx, row, "request", "state"))
	assert.True(t, p.start("comment:1", false, anorak_model.PullReviewCommand))
	assert.Equal(t, seq, p.pullTask().HeadSeq, "written once")
	assert.Nil(t, p.row().Request)
	assert.Equal(t, anorak_model.PullReviewFailed, p.row().State, "the state from the journal")

	// a's answer was posted at h0; b can run now; a push to h1
	assert.Equal(t, []anorak_model.PullReviewer{{ID: p.a.ID, Head: h0, Turn: turnA}}, p.row().Reviewers)
	require.NoError(t, db.Insert(p.ctx, &anorak_model.AgentConnection{OwnerID: 2, RunnerID: p.host.ID, Engine: "codex", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
	h1 := p.commit(h0, "one")
	p.push(h1)
	assert.False(t, p.start("auto:"+h1+":1", false, anorak_model.PullReviewPushed))
	r = p.requests()
	assert.Equal(t, h0, r[1].BaseSHA, "a reads what came since its posted answer")
	require.Len(t, r[1].Pull.Open, 1)
	assert.Equal(t, turnA+"#1", r[1].Pull.Open[0].Ref, "with its findings still open")
	p.answer(pullFine)
	r = p.requests()
	assert.Equal(t, p.b.ID, r[2].Reviewer.ID)
	assert.Equal(t, base, r[2].BaseSHA, "b has no posted answer: the whole pull request")

	// while b runs: a /review at the same head waits, a full one changes it, a push stops b's turn
	assert.False(t, p.start("comment:2", false, anorak_model.PullReviewCommand), "queued after the round")
	assert.True(t, p.start("comment:7", false, anorak_model.PullReviewCommand), "already queued")
	assert.False(t, p.start("comment:3", true, anorak_model.PullReviewCommand))
	assert.Len(t, p.requests(), 3, "nothing starts while the round runs at this head")
	h2 := p.commit(h1, "two")
	p.push(h2)
	assert.False(t, p.start("auto:"+h2+":2", false, anorak_model.PullReviewPushed))
	stops := p.events(agent.KindTaskStopped)
	require.Len(t, stops, 1)
	assert.JSONEq(t, `{"reason":"superseded"}`, string(stops[0].Data))
	r = p.requests()
	require.Len(t, r, 4)
	assert.Equal(t, []string{"comment:2", "comment:7", "comment:3", "auto:" + h2 + ":2"}, r[3].RequestIDs, "one round for every request")
	assert.True(t, r[3].Pull.Full)
	assert.Equal(t, base, r[3].BaseSHA, "full: the whole pull request")
	assert.Equal(t, h2, r[3].HeadSHA)
	assert.Nil(t, p.row().Request)

	p.answer(pullFine)
	p.answer(pullFine)
	assert.Equal(t, anorak_model.PullReviewIdle, p.row().State, "every reviewer answered")
	assert.Len(t, p.row().Rounds, 3, "a superseded round counts once")
	seq = p.pullTask().HeadSeq
	assert.True(t, p.start("comment:3", false, anorak_model.PullReviewCommand), "a retry of a merged request")
	assert.True(t, p.start("auto:"+h2+":2", false, anorak_model.PullReviewPushed), "a retry of the same transition")
	assert.Equal(t, seq, p.pullTask().HeadSeq)

	// a deliberate repeat at the same head, then a force-push
	assert.False(t, p.start("comment:4", false, anorak_model.PullReviewCommand))
	assert.Equal(t, base, p.requests()[5].BaseSHA, "the same head again: read it all")
	forced := p.commit(h0, "rewritten")
	p.push(forced)
	assert.False(t, p.start("auto:"+forced+":3", false, anorak_model.PullReviewPushed))
	assert.Equal(t, base, p.requests()[6].BaseSHA, "a force-push: the whole pull request")

	// a person's Stop ends the round; what was asked meanwhile starts after it
	assert.False(t, p.start("comment:5", false, anorak_model.PullReviewCommand))
	p.must(p.pullTask().Index, AgentCommand{Op: OpStop})
	task := p.pullTask()
	state, detail := pullRoundEnd(task)
	assert.Equal(t, anorak_model.PullReviewStopped, state)
	assert.Equal(t, &anorak_model.PullReviewDetail{UserID: 2}, detail)
	require.NoError(t, settlePullReview(p.ctx, p.pr.ID))
	assert.Equal(t, []string{"comment:5"}, p.requests()[7].RequestIDs)

	// closed, then reopened at the same head: a new transition starts a round
	require.NoError(t, StopPullReview(p.ctx, p.pr, "pull_closed"))
	assert.Equal(t, anorak_model.PullReviewClosed, p.row().State)
	assert.Equal(t, "pull_closed", p.pullTask().FailReason)
	assert.True(t, p.start("auto:"+forced+":3", false, anorak_model.PullReviewReopened), "the earlier transition")
	assert.False(t, p.start("auto:"+forced+":4", false, anorak_model.PullReviewReopened))
	assert.Len(t, p.requests(), 9)
	assert.Equal(t, anorak_model.PullReviewRunning, p.row().State)
	assert.Len(t, p.row().Rounds, 7)

	t.Cleanup(test.MockVariableValue(&setting.AnorakAgents.PullReviews, false))
	seq = p.pullTask().HeadSeq
	assert.False(t, p.start("comment:6", false, anorak_model.PullReviewCommand))
	assert.Equal(t, seq, p.pullTask().HeadSeq, "the feature off writes nothing")
	assert.Nil(t, p.row().Request)
}

// TestPullReviewRoundGate: a gate that stops writes nothing to the journal, keeps a person's request and drops an
// automatic one; a round whose reviewers all can't run is in the journal once and counts once.
func TestPullReviewRoundGate(t *testing.T) {
	p := newPullRoundTest(t)
	h0, _ := revParseCommit(p.ctx, p.repo, p.pr.GetGitHeadRefName())
	setRepoReviews(t, p.agentsFixture, map[string]any{"pull_reviews": false})
	assert.False(t, p.start("auto:"+h0+":1", false, anorak_model.PullReviewOpened))
	assert.Equal(t, anorak_model.PullReviewOff, p.row().State)
	assert.Nil(t, p.row().Request, "the pass asks for an automatic round again")
	assert.False(t, p.start("comment:1", false, anorak_model.PullReviewCommand))
	assert.Equal(t, []string{"comment:1"}, p.row().Request.IDs, "a person's request waits")
	assert.Zero(t, p.row().TaskIndex, "no task, no journal")

	setRepoReviews(t, p.agentsFixture, map[string]any{"pull_reviews": true})
	p.setHost("1.0.0", agent.ExtensionReviewTurns, agent.ExtensionPullReviews) // a version not checked: both skipped
	assert.True(t, p.start("comment:2", false, anorak_model.PullReviewCommand), "nothing new beyond comment:1, which starts now")
	assert.Empty(t, p.requests())
	skips := p.skips()
	require.Len(t, skips, 2)
	assert.Equal(t, []string{"comment:1", "comment:2"}, skips[1].RequestIDs)
	assert.Equal(t, agent.ReviewNoReviews, skips[0].Reason)
	row := p.row()
	assert.Equal(t, anorak_model.PullReviewFailed, row.State)
	assert.Len(t, row.Rounds, 1)
	seq := p.pullTask().HeadSeq
	assert.True(t, p.start("comment:2", false, anorak_model.PullReviewCommand))
	assert.Equal(t, seq, p.pullTask().HeadSeq)

	p.setHost("2.1.0", agent.ExtensionReviewTurns) // an older host: the gate holds it
	assert.False(t, p.start("comment:3", false, anorak_model.PullReviewCommand))
	assert.Equal(t, anorak_model.PullReviewHostUpdate, p.row().State)
	assert.Equal(t, seq, p.pullTask().HeadSeq)
}

// TestMergePullAsk: requests merge at the newest head, full when any was, a person's why kept, the first ask's time,
// at most 50 IDs; a known ID changes nothing.
func TestMergePullAsk(t *testing.T) {
	row := &anorak_model.PullReview{}
	assert.True(t, mergePullAsk(row, PullReviewAsk{ID: "comment:1", Why: anorak_model.PullReviewCommand}, "a", false, 10))
	assert.False(t, mergePullAsk(row, PullReviewAsk{ID: "comment:1"}, "b", false, 11), "a known ID")
	assert.False(t, mergePullAsk(row, PullReviewAsk{ID: "comment:2", Why: anorak_model.PullReviewAgain}, "a", false, 11), "nothing new")
	assert.True(t, mergePullAsk(row, PullReviewAsk{ID: "auto:b:1", Why: anorak_model.PullReviewPushed}, "b", false, 12))
	assert.Equal(t, &anorak_model.PullReviewRequest{IDs: []string{"comment:1", "comment:2", "auto:b:1"}, Head: "b", Why: anorak_model.PullReviewAgain, Unix: 10}, row.Request)
	assert.True(t, mergePullAsk(row, PullReviewAsk{ID: "comment:3", Full: true, Why: anorak_model.PullReviewCommand}, "b", false, 13))
	assert.True(t, row.Request.Full)
	assert.False(t, mergePullAsk(&anorak_model.PullReview{}, PullReviewAsk{ID: "comment:4"}, "b", true, 13), "in the journal")
	for i := len(row.Request.IDs); i < agent.MaxRequestIDs; i++ {
		row.Request.IDs = append(row.Request.IDs, fmt.Sprintf("comment:%d", 100+i))
	}
	assert.False(t, mergePullAsk(row, PullReviewAsk{ID: "comment:99", Full: true}, "c", false, 14), "past 50: the queued round covers it")
	assert.Len(t, row.Request.IDs, agent.MaxRequestIDs)
	assert.Equal(t, timeutil.TimeStamp(10), row.Request.Unix)
}
