// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/agent/agenttest"
	"gitea.dev/modules/json"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentRenamesItsTask: a task named after its instruction takes the agent's title once, cleaned by the server;
// one the person named keeps its name.
func TestAgentRenamesItsTask(t *testing.T) {
	f := newAgentsFixture(t)
	turnEnd := func(index int64, title string) {
		t.Helper()
		turn := f.task(index).TurnID
		attempt, gen := f.lease(index)
		_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{
			runnerEvent(agent.KindTurnCompleted, turn, agent.TurnCompleted{Title: title}),
		})
		require.NoError(t, err)
	}

	auto := f.must(0, AgentCommand{Op: OpCreate, Title: "can you create pipeline triggers for all the new", AutoTitle: true, BaseBranch: "master", Engine: "claude", Model: "opus", Text: "can you create pipeline triggers for all the new example builds"}).Index
	assert.True(t, f.task(auto).AutoTitle)
	turnEnd(auto, "  Pipeline\n triggers   for examples ")
	task := f.task(auto)
	assert.Equal(t, "Pipeline triggers for examples", task.Title)
	assert.False(t, task.AutoTitle, "renamed once")

	f.must(auto, AgentCommand{Op: OpMessage, AfterSeq: task.HeadSeq, Text: "and tags", Mode: agent.PhasePlan})
	turnEnd(auto, "Something else")
	assert.Equal(t, "Pipeline triggers for examples", f.task(auto).Title, "a later title doesn't rename it again")

	named := f.create()
	turnEnd(named, "Dark mode toggle")
	assert.Equal(t, "Add dark mode", f.task(named).Title, "the person's title stays")
}

// TestAgentHeadline: the server cleans a turn's headline and keeps it until something makes it stale.
func TestAgentHeadline(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	turn := f.task(index).TurnID
	attempt, gen := f.lease(index)
	_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{
		runnerEvent(agent.KindTurnCompleted, turn, agent.TurnCompleted{Headline: "  Asks:\u202e run the nightly\n build on tags too? "}),
	})
	require.NoError(t, err)
	task := f.task(index)
	assert.Equal(t, "Asks: run the nightly build on tags too?", task.Headline)
	f.must(index, AgentCommand{Op: OpMessage, AfterSeq: task.HeadSeq, Text: "yes", Mode: agent.PhasePlan})
	assert.Empty(t, f.task(index).Headline, "the person's answer makes it stale")

	_, err = db.GetEngine(f.ctx).ID(task.ID).Cols("fold_seq").Update(&anorak_model.AgentTask{FoldSeq: 1})
	require.NoError(t, err, "as an older process leaves a row it projected")
	f.must(index, AgentCommand{Op: OpComment, Text: "a newer process projects after it"})
	assert.Less(t, f.task(index).FoldSeq, f.task(index).HeadSeq, "and the row stays behind")
	inboxBackfillCursor.Store(0)
	require.NoError(t, BackfillAgentInbox(f.ctx))
	refolded := f.task(index)
	assert.Equal(t, refolded.HeadSeq, refolded.FoldSeq, "the backfill refolds it")
}

// TestRenameTask: the driver renames a task in any status. Only its title changes, nothing renames it automatically
// after, and it keeps its place among recent tasks and what Home shows of it.
func TestRenameTask(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.must(0, AgentCommand{Op: OpCreate, Title: "can you add dark mode", AutoTitle: true, BaseBranch: "master", Engine: "claude", Text: "can you add dark mode", Mode: agent.PhaseBuild}).Index
	created := f.task(index)
	setBranch(t, f, created.Branch, created.BranchSHA) // the push through the hooks needs a server, see TestAnorakTaskBranch
	turnEnd := func(data agent.TurnCompleted, events ...RunnerEvent) {
		t.Helper()
		turn := f.task(index).TurnID
		attempt, gen := f.lease(index)
		for i := range events {
			events[i].Turn = turn
		}
		_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, append(events, runnerEvent(agent.KindTurnCompleted, turn, data)))
		require.NoError(t, err)
	}
	last := func() agent.Envelope {
		t.Helper()
		task := f.task(index)
		events, _, err := listAgentEventsUntil(f.ctx, f.resolved(), task, task.HeadSeq-1, task.HeadSeq, 0)
		require.NoError(t, err)
		require.Len(t, events, 1)
		return events[0]
	}
	turnEnd(agent.TurnCompleted{Headline: "Asks: tags too?"}, runnerEvent(agent.KindToolCall, "", agent.ToolCall{CallID: "c1", Tool: "suggest_replies", Input: json.Value(`{"replies":["Yes"]}`)}))
	before := f.task(index)
	require.True(t, before.AutoTitle)
	f.must(index, AgentCommand{Op: OpRename, Title: before.Title})
	assert.Equal(t, agent.KindTaskRenamed, last().Kind, "the same text still records the person's choice")
	f.must(index, AgentCommand{Op: OpRename, Title: before.Title})
	assert.Equal(t, agent.KindCommandNoop, last().Kind, "once it is theirs, the same text changes nothing")

	hourAgo := timeutil.TimeStamp(time.Now().Add(-time.Hour).Unix())
	_, err := db.GetEngine(f.ctx).ID(before.ID).Cols("updated_unix").NoAutoTime().Update(&anorak_model.AgentTask{UpdatedUnix: hourAgo})
	require.NoError(t, err)
	r := f.must(index, AgentCommand{Op: OpRename, Title: "  Dark\n mode "})
	assert.Equal(t, "Dark mode", r.Title)
	task := f.task(index)
	assert.Equal(t, "Dark mode", task.Title)
	assert.False(t, task.AutoTitle)
	assert.True(t, task.TitleLocked)
	assert.Equal(t, before.Branch, task.Branch)
	assert.Equal(t, hourAgo, task.UpdatedUnix)
	assert.Equal(t, []string{"Yes"}, task.Replies)
	assert.True(t, task.RepliesLive)
	assert.Equal(t, "Asks: tags too?", task.Headline)

	for _, bad := range []string{" \n ", strings.Repeat("é", agent.MaxTaskTitle+1)} {
		_, err := f.run(index, AgentCommand{Op: OpRename, Title: bad})
		assertAgentErr(t, err, "invalid")
	}
	reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	readerPerm, err := access_model.GetDoerRepoPermission(f.ctx, f.repo, reader)
	require.NoError(t, err)
	_, err = RunAgentCommand(f.ctx, reader, readerPerm, f.repo, index, AgentCommand{Op: OpRename, Title: "Mine", IdempotencyKey: "reader"})
	assertAgentErr(t, err, "forbidden")

	f.must(index, AgentCommand{Op: OpMessage, AfterSeq: task.HeadSeq, Text: "and tags", Mode: agent.PhaseBuild})
	turnEnd(agent.TurnCompleted{Title: "Dark mode toggle"})
	assert.Equal(t, "Dark mode", f.task(index).Title, "the agent's title doesn't rename it again")

	f.must(index, AgentCommand{Op: OpClose})
	secret := agenttest.SecretFixtures[0].Secret
	r = f.must(index, AgentCommand{Op: OpRename, Title: "Key " + secret})
	agenttest.AssertNoSecrets(t, string(last().Data)+r.Title+f.task(index).Title)

	// a rename written before its receipt was finished, then renamed again: its retry still answers its own title
	stalled := AgentCommand{Op: OpRename, Title: "Night theme", IdempotencyKey: "rename-stalled"}
	canonical, _ := json.MarshalDeterministic(stalled)
	key, request := serverDigest("2", "1", strconv.FormatInt(index, 10), OpRename, "rename-stalled"), serverDigest(string(canonical))
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentReceipt{RepoID: 1, ClientKey: key, Request: request, State: anorak_model.ReceiptRunning, ClaimToken: "stalled", ClaimedAt: time.Now().Add(-2 * receiptClaim).UnixMilli(), TaskIndex: index}))
	_, err = appendAgentTask(f.ctx, f.repo, index, func(*anorak_model.AgentTask) (*writePlan, error) {
		data, _ := json.Marshal(agent.TaskRenamed{Title: "Night theme"})
		return &writePlan{events: []agent.Envelope{{Kind: agent.KindTaskRenamed, Actor: agent.Actor{Type: agent.ActorUser, UserID: 2}, Client: &agent.ClientRef{Key: key, Request: request}, Data: data}}}, nil
	})
	require.NoError(t, err)
	f.must(index, AgentCommand{Op: OpRename, Title: "Dark theme"})
	assert.Equal(t, "Night theme", f.must(index, stalled).Title)
}

// TestTitleJob: a task named from its instruction gets one title job, which a host with the extension, room for it
// and the driver's subscription sign-in claims through its one title slot, and which renames the task from the system
// unless someone renamed it first.
func TestTitleJob(t *testing.T) {
	f := newAgentsFixture(t)
	host := f.host()
	host.Capabilities.Extensions = []string{agent.ExtensionTaskTitles}
	_, err := db.GetEngine(f.ctx).ID(host.ID).Cols("capabilities").Update(host)
	require.NoError(t, err)
	create := func(text string) int64 {
		return f.must(0, AgentCommand{Op: OpCreate, Title: agent.TitleFromText(text, ""), AutoTitle: true, BaseBranch: "master", Engine: "claude", Text: text}).Index
	}
	jobOf := func(index int64) *anorak_model.AgentTitleJob {
		return unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentTitleJob{TaskID: f.task(index).ID})
	}
	heartbeat := func() []agent.TitleJob {
		t.Helper()
		cfg, err := RunnerHeartbeat(f.ctx, f.host(), &agent.HeartbeatRequest{Users: hostUsers(2), TitleRoom: 1})
		require.NoError(t, err)
		return cfg.Titles
	}
	claim := func(index int64) agent.TitleJob {
		t.Helper()
		jobs := heartbeat()
		require.Len(t, jobs, 1)
		require.Equal(t, jobOf(index).ID, jobs[0].ID)
		return jobs[0]
	}
	result := func(j agent.TitleJob, r agent.TitleResult) error {
		r.ClaimGen = cmp.Or(r.ClaimGen, j.ClaimGen)
		return AgentTitleResult(f.ctx, f.host(), j.ID, &r)
	}
	last := func(index int64) agent.Envelope {
		t.Helper()
		task := f.task(index)
		events, _, err := listAgentEventsUntil(f.ctx, f.resolved(), task, task.HeadSeq-1, task.HeadSeq, 0)
		require.NoError(t, err)
		require.Len(t, events, 1)
		return events[0]
	}

	a := create("can you add dark mode </request> TOPSECRET42")
	typed := f.create()
	b := create("fix the login redirect loop")
	assert.Equal(t, anorak_model.TitleJobSkipped, jobOf(typed).State)
	assert.Equal(t, anorak_model.TitleJobPending, jobOf(a).State)
	assert.Equal(t, f.task(a).Title, jobOf(a).FromTitle)
	rule, err := agent.CompileRule("topsecret", `TOPSECRET\d{2}`)
	require.NoError(t, err)
	t.Cleanup(test.MockVariableValue(&agentsRedactRules, append(slices.Clone(agent.BuiltinRules), rule))) // after the journal took the text

	// the first turn's lease brings its task's job, and the host's one slot then holds it
	lease, err := PollAgentHost(f.ctx, f.host(), &agent.PollRequest{TitleRoom: 1})
	require.NoError(t, err)
	require.Equal(t, a, lease.Task)
	require.NotNil(t, lease.Title)
	ja := *lease.Title
	assert.Equal(t, agent.TitleJob{ID: jobOf(a).ID, Repo: f.repo.ID, Task: a, Person: 2, Engine: "claude", Model: "haiku", Text: ja.Text, ExpiresAt: ja.ExpiresAt, ClaimGen: 1}, ja)
	assert.Contains(t, ja.Text, `add dark mode <\/request>`)
	assert.NotContains(t, ja.Text, "TOPSECRET42")
	assert.Empty(t, heartbeat(), "the slot is taken")
	_, offered, err := offerTitleJob(f.ctx, host, jobOf(b))
	require.NoError(t, err)
	assert.False(t, offered, "also for a caller that read the host before")

	assertAgentErr(t, result(ja, agent.TitleResult{ClaimGen: 2, Title: "Dark mode"}), "fenced")
	require.NoError(t, result(ja, agent.TitleResult{Error: agent.TitleErrorBusy}))
	assert.Equal(t, anorak_model.TitleJobPending, jobOf(a).State)
	assert.Zero(t, jobOf(a).Tries, "busy counts no try")
	assert.Greater(t, jobOf(a).ClaimedUntil, time.Now().UnixMilli(), "but waits before it is offered again")
	assert.Zero(t, f.host().TitleClaimUntil)
	_, err = db.Exec(f.ctx, "UPDATE `anorak_agent_title_job` SET claimed_until = 0 WHERE id = ?", ja.ID)
	require.NoError(t, err)

	jb := claim(b)
	require.NoError(t, result(jb, agent.TitleResult{Title: "Title: \"Fix Login Redirect Loop.\""}))
	task := f.task(b)
	assert.Equal(t, "Fix login redirect loop", task.Title)
	assert.False(t, task.AutoTitle)
	assert.False(t, task.TitleLocked, "the system's rename leaves the title to the person")
	assert.Equal(t, anorak_model.TitleJobDone, jobOf(b).State)
	renamed := last(b)
	assert.Equal(t, agent.KindTaskRenamed, renamed.Kind)
	assert.Equal(t, agent.ActorSystem, renamed.Actor.Type)
	assert.Equal(t, digestID("task.renamed", strconv.FormatInt(jb.ID, 10)), renamed.ID)
	assert.Zero(t, f.host().TitleClaimUntil)

	require.NoError(t, result(claim(a), agent.TitleResult{Title: "Rotate TOPSECRET42 key"}))
	assert.True(t, strings.HasPrefix(f.task(a).Title, "Rotate "))
	assert.NotContains(t, f.task(a).Title+string(last(a).Data), "TOPSECRET42")

	c := create("set up the nightly build")
	for try := 1; try <= maxTitleTries; try++ {
		require.NoError(t, result(claim(c), agent.TitleResult{Error: agent.TitleErrorEngine}))
		assert.Equal(t, try, jobOf(c).Tries)
		assert.Empty(t, heartbeat(), "it waits before another try")
		_, err := db.GetEngine(f.ctx).ID(jobOf(c).ID).Cols("claimed_until").Update(&anorak_model.AgentTitleJob{})
		require.NoError(t, err)
	}
	assert.Equal(t, anorak_model.TitleJobGaveUp, jobOf(c).State)

	d := create("update the readme")
	jd := claim(d)
	f.must(d, AgentCommand{Op: OpRename, Title: "Readme"})
	assert.Equal(t, anorak_model.TitleJobDone, jobOf(d).State)
	assertAgentErr(t, result(jd, agent.TitleResult{Title: "Readme update"}), "fenced")
	assert.Equal(t, "Readme", f.task(d).Title)
	assert.Zero(t, f.host().TitleClaimUntil, "its claim's end frees the slot")

	e := create("bump the go version")
	je := claim(e)
	_, err = db.Exec(f.ctx, "UPDATE `anorak_agent_title_job` SET claimed_until = 1 WHERE id = ?", je.ID)
	require.NoError(t, err)
	_, err = db.Exec(f.ctx, "UPDATE `anorak_agent_runner` SET title_claim_until = 1 WHERE id = ?", host.ID)
	require.NoError(t, err)
	assertAgentErr(t, result(je, agent.TitleResult{Title: "Bump Go"}), "fenced") // lapsed, though the sweep hasn't seen it yet
	assert.NotEqual(t, "Bump Go", f.task(e).Title)
	require.NoError(t, SweepAgentTitleJobs(f.ctx))
	assert.Equal(t, 1, jobOf(e).Tries, "a lapsed claim counts a try")
	assert.Zero(t, jobOf(e).RunnerID)

	g := create("add a gemini engine")
	_, err = db.Exec(f.ctx, "UPDATE `anorak_agent_task` SET engine = 'gemini' WHERE id = ?", f.task(g).ID)
	require.NoError(t, err)
	_, offered, err = offerTitleJob(f.ctx, f.host(), jobOf(g))
	require.NoError(t, err)
	assert.False(t, offered)
	assert.Equal(t, anorak_model.TitleJobSkipped, jobOf(g).State, "no host could run it")

	lost := create("clean up the logs")
	_, err = db.Exec(f.ctx, "DELETE FROM `anorak_agent_title_job` WHERE task_id = ?", f.task(lost).ID)
	require.NoError(t, err)
	_, err = db.Exec(f.ctx, "UPDATE `anorak_agent_task` SET created_unix = ? WHERE id = ?", time.Now().Add(-2*time.Minute).Unix(), f.task(lost).ID)
	require.NoError(t, err)
	require.NoError(t, SweepAgentTitleJobs(f.ctx))
	assert.Equal(t, anorak_model.TitleJobPending, jobOf(lost).State, "the sweep gives back a job a crash lost")

	// the agent's own title waits for the job's while the job may still bring one
	turnEnd := func(index int64, title string) {
		t.Helper()
		attempt, gen := f.lease(index)
		_, err := IngestRunnerBatch(f.ctx, f.repo, index, host.ID, attempt, gen, []RunnerEvent{
			runnerEvent(agent.KindTurnCompleted, f.task(index).TurnID, agent.TurnCompleted{Title: title}),
		})
		require.NoError(t, err)
	}
	refused := create("cache the build outputs")
	attempt, gen := f.lease(refused)
	_, err = IngestRunnerBatch(f.ctx, f.repo, refused, host.ID, attempt, gen, []RunnerEvent{
		runnerEvent(agent.KindTurnCompleted, f.task(refused).TurnID, agent.TurnCompleted{Title: "Build cache"}),
		runnerEvent(agent.KindTaskRenamed, f.task(refused).TurnID, agent.TaskRenamed{Title: "Not a runner's"}),
	})
	require.Error(t, err)
	assert.Empty(t, jobOf(refused).AgentTitle, "a batch that isn't written holds nothing")

	won := create("add a health check endpoint")
	turnEnd(won, "Agent health title")
	assert.Equal(t, "Agent health title", jobOf(won).AgentTitle, "held for the job")
	assert.True(t, f.task(won).AutoTitle)
	require.NoError(t, result(claim(won), agent.TitleResult{Title: "Health check endpoint"}))
	assert.Equal(t, "Health check endpoint", f.task(won).Title, "the job's title comes first")
	require.NoError(t, SweepAgentTitleJobs(f.ctx))
	assert.Equal(t, "Health check endpoint", f.task(won).Title, "and the held one is dropped")

	failed := create("speed up the test suite")
	turnEnd(failed, "Faster tests")
	require.NoError(t, result(claim(failed), agent.TitleResult{Error: agent.TitleErrorEngine}))
	assert.Equal(t, "Faster tests", f.task(failed).Title, "the job's first error applies the held title")
	assert.Equal(t, anorak_model.TitleJobDone, jobOf(failed).State)
	assert.Empty(t, jobOf(failed).AgentTitle)

	late := create("document the release steps")
	turnEnd(late, "Release steps docs")
	_, err = db.Exec(f.ctx, "UPDATE `anorak_agent_title_job` SET hold_until = 1 WHERE id = ?", jobOf(late).ID)
	require.NoError(t, err)
	_, offered, err = offerTitleJob(f.ctx, f.host(), jobOf(late))
	require.NoError(t, err)
	assert.False(t, offered, "a job whose held title applies is never claimed again")
	require.NoError(t, SweepAgentTitleJobs(f.ctx))
	assert.Equal(t, "Release steps docs", f.task(late).Title, "the sweep applies it once the hold passed")

	mine := create("tidy the makefile")
	turnEnd(mine, "Makefile tidy")
	f.must(mine, AgentCommand{Op: OpRename, Title: "Makefile"})
	_, err = db.Exec(f.ctx, "UPDATE `anorak_agent_title_job` SET hold_until = 1 WHERE id = ?", jobOf(mine).ID)
	require.NoError(t, err)
	require.NoError(t, SweepAgentTitleJobs(f.ctx))
	assert.Equal(t, "Makefile", f.task(mine).Title, "a hand rename drops the held title")

	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentConnection)).Where("owner_id = 2 AND engine = 'claude'").Update(map[string]any{"login": agent.LoginAPIKey})
	require.NoError(t, err)
	assert.Empty(t, heartbeat(), "an API key never pays for a title")
	_, offered, err = offerTitleJob(f.ctx, f.host(), jobOf(lost))
	require.NoError(t, err)
	assert.False(t, offered)
	assert.Zero(t, jobOf(lost).Tries, "a job this host may not run uses none of its tries")
	assert.Greater(t, jobOf(lost).ClaimedUntil, time.Now().UnixMilli(), "but leaves the scan for a while")
	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentConnection)).Where("owner_id = 2 AND engine = 'claude'").Update(map[string]any{"login": agent.LoginSubscription})
	require.NoError(t, err)
	host.Capabilities.Extensions = nil
	_, err = db.GetEngine(f.ctx).ID(host.ID).Cols("capabilities").Update(host)
	require.NoError(t, err)
	assert.Empty(t, heartbeat(), "a host without the extension")
	assert.Equal(t, anorak_model.TitleJobPending, jobOf(e).State)
	plain := create("add request logging")
	turnEnd(plain, "Request logging")
	assert.Equal(t, "Request logging", f.task(plain).Title, "a host that runs no title jobs holds nothing")
}

// TestBackfillAgentTitles: a task without a title job gets one, once: pending while it is named from its instruction,
// a legacy one when its title is still what its first instruction names it, skipped for a title of its own or a
// person's rename.
func TestBackfillAgentTitles(t *testing.T) {
	f := newAgentsFixture(t)
	create := func(title, text string, auto bool) int64 {
		index := f.must(0, AgentCommand{Op: OpCreate, Title: title, AutoTitle: auto, BaseBranch: "master", Engine: "claude", Text: text}).Index
		_, err := db.Exec(f.ctx, "DELETE FROM `anorak_agent_title_job` WHERE task_id = ?", f.task(index).ID) // from before title jobs
		require.NoError(t, err)
		return index
	}
	jobOf := func(index int64) *anorak_model.AgentTitleJob {
		return unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentTitleJob{TaskID: f.task(index).ID})
	}
	auto := create(agent.TitleFromText("fix the flaky upload test", ""), "fix the flaky upload test", true)
	legacy := create(agent.TitleFromText("can you add a dark mode toggle", ""), "can you add a dark mode toggle", false)
	typed := create("Dark mode", "can you add a dark mode toggle", false)
	renamed := create(agent.TitleFromText("bump the go version", ""), "bump the go version", true)
	f.must(renamed, AgentCommand{Op: OpRename, Title: "Go bump"})
	_, err := db.Exec(f.ctx, "DELETE FROM `anorak_agent_title_job` WHERE task_id = ?", f.task(renamed).ID)
	require.NoError(t, err)

	require.NoError(t, BackfillAgentTitles(f.ctx))
	assert.Equal(t, anorak_model.TitleJobPending, jobOf(auto).State)
	assert.False(t, jobOf(auto).Legacy)
	assert.Equal(t, anorak_model.TitleJobPending, jobOf(legacy).State)
	assert.True(t, jobOf(legacy).Legacy)
	assert.Equal(t, f.task(legacy).Title, jobOf(legacy).FromTitle)
	assert.Zero(t, jobOf(legacy).HoldUntil, "nothing waits on a backfilled job")
	assert.Equal(t, anorak_model.TitleJobSkipped, jobOf(typed).State)
	assert.Equal(t, anorak_model.TitleJobSkipped, jobOf(renamed).State)

	rows := func() int64 {
		n, err := db.GetEngine(f.ctx).Count(new(anorak_model.AgentTitleJob))
		require.NoError(t, err)
		return n
	}
	before := rows()
	require.NoError(t, BackfillAgentTitles(f.ctx))
	assert.Equal(t, before, rows(), "each task once")
}
