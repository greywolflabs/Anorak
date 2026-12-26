// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/util"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSuggestTool takes one to three non-empty replies of at most 120 characters, and asks again for anything else.
func TestSuggestTool(t *testing.T) {
	call := func(input string) error {
		_, err := suggestTool().Call(t.Context(), json.Value(input))
		return err
	}
	assert.NoError(t, call(`{"replies":["Yes, close it","No"]}`))
	assert.NoError(t, call(`{"replies":["`+strings.Repeat("é", 120)+`"]}`))
	for _, bad := range []string{`{}`, `{"replies":[]}`, `{"replies":["a","b","c","d"]}`, `{"replies":[" "]}`, `{"replies":["` + strings.Repeat("x", 121) + `"]}`, `{"replies":[1]}`} {
		assert.ErrorIs(t, call(bad), errBadReplies, bad)
	}
}

// TestSubmitReviewTool recovers findings a model's malformed call left inside the summary, and asks again when they
// can't be recovered.
func TestSubmitReviewTool(t *testing.T) {
	var got []agent.ReviewCompleted
	call := func(input string) error {
		_, err := submitReviewTool(nil, false, func(r agent.ReviewCompleted) { got = append(got, r) }).Call(t.Context(), json.Value(input))
		return err
	}
	leaked := `{"verdict":"changes_needed","summary":"Two problems.</summary>\n<parameter name=\"findings\">[{\"severity\":\"medium\",\"file\":\"runners/templates/go.yaml\",\"line\":4,\"text\":\"pin the version\"},{\"severity\":\"low\",\"text\":\"typo\"}]"}`
	require.NoError(t, call(leaked))
	assert.Equal(t, []agent.ReviewCompleted{{Verdict: agent.VerdictChangesNeeded, Summary: "Two problems.", Findings: []agent.ReviewFinding{
		{Severity: "medium", File: "runners/templates/go.yaml", Line: 4, Text: "pin the version"}, {Severity: "low", Text: "typo"},
	}}}, got)
	assert.ErrorIs(t, call(`{"verdict":"changes_needed","summary":"Bad.</summary>\n<parameter name=\"findings\">[{\"severity\":\"critical\",\"text\":\"x\"}]"}`), errLeakedMarkup)
	assert.Len(t, got, 1)
	require.NoError(t, call(`{"verdict":"sign_off","summary":"The parser now handles <parameter name=\"findings\"> in a summary."}`))
	assert.Len(t, got, 2)
}

// TestSubmitReviewToolPull keeps a pull request review's ranges, suggestions and open findings, and checks the open ones
// as the server does; a task's review still drops them.
func TestSubmitReviewToolPull(t *testing.T) {
	turn := "01890a5d-ac96-774b-bcce-b302099a8057"
	pull := &agent.PullReview{Open: []agent.OpenFinding{{Ref: turn + "#1", Severity: "high", Text: "nil map"}, {Ref: turn + "#2", Severity: "low", Text: "typo"}}}
	var got []agent.ReviewCompleted
	call := func(p *agent.PullReview, input string) error {
		_, err := submitReviewTool(p, false, func(r agent.ReviewCompleted) { got = append(got, r) }).Call(t.Context(), json.Value(input))
		return err
	}
	ranged := `{"severity":"medium","file":"a.go","line":3,"end_line":5,"suggestion":"x := 1\n","text":"t"}`
	assert.ErrorContains(t, call(pull, `{"verdict":"changes_needed","summary":"s","findings":[`+ranged+`]}`), "still_open")
	assert.ErrorContains(t, call(pull, `{"verdict":"changes_needed","summary":"s","still_open":["`+turn+`#3"]}`), "isn't one of your open findings")
	assert.ErrorContains(t, call(pull, `{"verdict":"sign_off","summary":"s","still_open":["`+turn+`#1"]}`), "High")
	require.NoError(t, call(pull, `{"verdict":"changes_needed","summary":"s","findings":[`+ranged+`],"still_open":["`+turn+`#2"]}`))
	require.Len(t, got, 1)
	assert.Equal(t, 5, got[0].Findings[0].EndLine)
	assert.Equal(t, "x := 1\n", *got[0].Findings[0].Suggestion)
	assert.Equal(t, []string{turn + "#2"}, got[0].StillOpen)

	require.NoError(t, call(nil, `{"verdict":"changes_needed","summary":"s","findings":[`+ranged+`],"still_open":[]}`))
	assert.Zero(t, got[1].Findings[0].EndLine)
	assert.Nil(t, got[1].Findings[0].Suggestion)
	assert.Nil(t, got[1].StillOpen)

	tool := submitReviewTool(pull, false, nil)
	assert.Contains(t, string(tool.InputSchema), `"required":["verdict","summary","still_open"]`)
	assert.Contains(t, string(tool.InputSchema), `"enum":["`+turn+`#1","`+turn+`#2"]`)
	assert.NotContains(t, string(submitReviewTool(&agent.PullReview{Full: true}, false, nil).InputSchema), "still_open")
	assert.NotContains(t, string(submitReviewTool(nil, false, nil).InputSchema), "end_line")
}

// TestSubmitReplyTool takes one reply of at most 4 KiB, and none after an earlier attempt's.
func TestSubmitReplyTool(t *testing.T) {
	var got []agent.PullReplied
	tool := submitReplyTool(false, func(r agent.PullReplied) { got = append(got, r) })
	for _, bad := range []string{`{}`, `{"text":" "}`, `{"text":"` + strings.Repeat("x", 4*1024+1) + `"}`} {
		_, err := tool.Call(t.Context(), json.Value(bad))
		assert.Error(t, err, bad)
	}
	_, err := tool.Call(t.Context(), json.Value(`{"text":"You're right, it is checked above."}`))
	require.NoError(t, err)
	_, err = tool.Call(t.Context(), json.Value(`{"text":"again"}`))
	assert.ErrorIs(t, err, errReplyGiven)
	assert.Equal(t, []agent.PullReplied{{Text: "You're right, it is checked above."}}, got)
	_, err = submitReplyTool(true, nil).Call(t.Context(), json.Value(`{"text":"x"}`))
	assert.ErrorIs(t, err, errReplyGiven)
}

func TestTitleTool(t *testing.T) {
	var got string
	call := func(input string) error {
		_, err := titleTool(func(s string) { got = s }).Call(t.Context(), json.Value(input))
		return err
	}
	require.NoError(t, call(`{"title":"  Pipeline\n triggers  "}`))
	assert.Equal(t, "Pipeline triggers", got)
	for _, bad := range []string{`{}`, `{"title":" "}`, `{"title":1}`} {
		assert.ErrorIs(t, call(bad), errBadTitle, bad)
	}
	require.NoError(t, call(`{"title":"`+strings.Repeat("x", 61)+`"}`), "a long one is cut, not refused")
	assert.Equal(t, strings.Repeat("x", 60), got)

	ev := func(kind agent.Kind, data string) agent.Envelope {
		return agent.Envelope{Kind: kind, Data: json.Value(data)}
	}
	auto := ev(agent.KindTaskCreated, `{"title":"can you create","auto_title":true}`)
	assert.True(t, mayRetitle([]agent.Envelope{auto, ev(agent.KindTurnCompleted, `{}`)}))
	assert.False(t, mayRetitle([]agent.Envelope{auto, ev(agent.KindTurnCompleted, `{"title":"Triggers"}`)}), "renamed once")
	assert.False(t, mayRetitle([]agent.Envelope{auto, ev(agent.KindTaskRenamed, `{"title":"Triggers"}`)}), "renamed by hand")
	assert.True(t, mayRetitle([]agent.Envelope{auto, ev(agent.KindTurnCompleted, `{"title":"[anorak: omitted 40 bytes]"}`)}), "an omitted title renamed nothing")
	assert.False(t, mayRetitle([]agent.Envelope{ev(agent.KindTaskCreated, `{"title":"Add dark mode"}`)}), "a title the person gave")
}

// TestHeadlineSpool: the spool keeps the agent's headline, so a restarted runner sends it with the turn's end.
func TestHeadlineSpool(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool") // made private by save, as the spool requires
	lease := agent.Lease{Attempt: "01a1eb52-d2a5-71c2-82d5-86848515dcf9", Gen: 1, Task: 1, Engine: "claude"}
	require.NoError(t, (&spool{dir: dir}).save(&spoolFile{Lease: lease, Headline: "Added the retry"}))
	files, err := (&spool{dir: dir}).load()
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.Equal(t, "Added the retry", files[0].Headline)
}

func TestHeadlineTool(t *testing.T) {
	var got string
	call := func(input string) error {
		_, err := headlineTool(func(s string) { got = s }).Call(t.Context(), json.Value(input))
		return err
	}
	require.NoError(t, call(`{"headline":" Asks: run the\n nightly build on tags too? "}`))
	assert.Equal(t, "Asks: run the nightly build on tags too?", got)
	for _, bad := range []string{`{}`, `{"headline":" "}`, `{"headline":1}`} {
		assert.ErrorIs(t, call(bad), errBadHeadline, bad)
	}
	require.NoError(t, call(`{"headline":"`+strings.Repeat("x", 81)+`"}`), "a long one is cut, not refused")
	assert.Equal(t, strings.Repeat("x", 80), got)
}

// TestTaskTools pass the model's paging through, label what they answer as reference and cut a long one, and answer a
// refusal by its message, never a failure's details.
func TestTaskTools(t *testing.T) {
	var got [4]int64
	pad := ""
	var fail error
	var recorded []agent.ContextItem
	tools := taskTools(taskLookups{
		list: func(_ context.Context, after int64, limit int) (*agent.TaskPage, error) {
			got = [4]int64{after, int64(limit)}
			return &agent.TaskPage{Tasks: []agent.TaskSummary{{Index: 2, Title: pad + strings.Repeat("é", 100*1024)}}, Next: 2}, fail
		},
		read: func(_ context.Context, index, head, after int64, limit int) (*agent.TaskConversationPage, error) {
			got = [4]int64{index, head, after, int64(limit)}
			return &agent.TaskConversationPage{Head: head, Events: []agent.Envelope{{Seq: 3}, {Seq: 5}}}, fail
		},
		record: func(item agent.ContextItem) { recorded = append(recorded, item) },
	})
	call := func(i int, input string) (string, error) { return tools[i].Call(t.Context(), json.Value(input)) }

	out, err := call(0, `{"after":9,"limit":5}`)
	assert.NoError(t, err)
	assert.Equal(t, [4]int64{9, 5}, got)
	assert.True(t, strings.HasPrefix(out, taskReference))
	assert.True(t, strings.HasSuffix(out, "smaller limit]"), "a long answer is cut, and says how to get the rest")
	assert.True(t, utf8.ValidString(out), "cut on a character's boundary")
	assert.Less(t, len(out), taskAnswerMax+256)
	pad = "x" // the cap then lands on the other byte of a two-byte character
	out, err = call(0, `{}`)
	assert.NoError(t, err)
	assert.True(t, utf8.ValidString(out))
	out, err = call(1, `{"task":3,"head":7}`)
	assert.NoError(t, err)
	assert.Equal(t, [4]int64{3, 7, 0, 64}, got)
	assert.Contains(t, out, `"head":7`)
	assert.Equal(t, []agent.ContextItem{
		{Kind: agent.ContextTasksList},
		{Kind: agent.ContextTasksList},
		{Kind: agent.ContextTaskConversation, Task: 3, FromSeq: 3, ToSeq: 5},
	}, recorded, "each answered page, for context.loaded")
	recorded = nil
	for _, bad := range []string{`{}`, `{"task":0}`, `{"task":3,"limit":257}`, `{"task":"3"}`} {
		_, err = call(1, bad)
		assert.Error(t, err, bad)
	}
	_, err = call(0, `{"limit":65}`)
	assert.Error(t, err)

	for _, c := range []struct {
		fail error
		want string
	}{
		{&APIError{Status: http.StatusNotFound, ProtocolError: agent.ProtocolError{Code: "http"}}, "can't look up other tasks"},
		{&APIError{Status: http.StatusNotFound, ProtocolError: agent.ProtocolError{Code: "not_found", Message: "no such task"}}, "no such task"},
		{&APIError{Status: http.StatusConflict, ProtocolError: agent.ProtocolError{Code: "fenced", Message: "x"}}, "lease has ended"},
		{&APIError{Status: http.StatusUnprocessableEntity, ProtocolError: agent.ProtocolError{Code: "invalid"}}, "refused the lookup"},
		{&APIError{Status: http.StatusInternalServerError, ProtocolError: agent.ProtocolError{Code: "internal", Message: "db at 10.0.0.1 down"}}, "try again later"},
		{errors.New(`Get "http://10.0.0.1/leases/a?gen=1": refused`), "try again later"},
	} {
		fail = c.fail
		_, err = call(1, `{"task":3}`)
		assert.ErrorContains(t, err, c.want)
		assert.NotContains(t, err.Error(), "10.0.0.1")
	}
	assert.Empty(t, recorded, "a refused lookup isn't recorded")
}

// doneWatch tells when a call began waiting on its context.
type doneWatch struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (d *doneWatch) Done() <-chan struct{} {
	d.once.Do(func() { close(d.waiting) })
	return d.Context.Done()
}

// TestApprovals: a call of a tool that asks runs only once allowed, once, for the input asked about, and one call is
// asked about at a time; a deny, a drop, the call's end, the allow running out or an answer after a drop approves
// nothing, and a summary over the card's cap isn't asked about.
func TestApprovals(t *testing.T) {
	type harness struct {
		t     *testing.T
		g     *approvals
		tool  Tool
		ran   int
		asked int
		from  string // what the last call's card was read from
	}
	// ask asks about input with a call id of its own, and answers allow, or what answer says.
	ask := func(ctx context.Context, h *harness, id, input string, allow bool, answer func() (bool, error)) error {
		_, err := h.tool.Ask(ctx, id, json.Value(input), func(Asked) (string, bool, error) {
			h.asked++
			if answer != nil {
				ok, err := answer()
				return "", ok, err
			}
			return "", allow, nil
		})
		return err
	}
	call := func(h *harness, input string) error {
		_, err := h.tool.Call(h.t.Context(), json.Value(input))
		return err
	}
	// queued starts an allowed ask of input behind the one that holds the turn: asked closes once it is asked about,
	// and done answers its error.
	queued := func(h *harness, input string) (asked chan struct{}, done chan error) {
		ctx := &doneWatch{Context: h.t.Context(), waiting: make(chan struct{})}
		asked, done = make(chan struct{}), make(chan error, 1)
		go func() {
			_, err := h.tool.Ask(ctx, "c2", json.Value(input), func(Asked) (string, bool, error) {
				close(asked)
				return "", true, nil
			})
			done <- err
		}()
		<-ctx.waiting
		return asked, done
	}
	approved := func(h *harness) bool {
		h.g.mu.Lock()
		defer h.g.mu.Unlock()
		return h.g.key != ""
	}
	cases := []struct {
		name string
		ran  int
		run  func(h *harness)
	}{
		{"never asked", 0, func(h *harness) {
			assert.ErrorIs(h.t, call(h, `{"a":1}`), errNotApproved)
		}},
		{"a card redaction changed", 0, func(h *harness) {
			_, err := h.tool.Ask(h.t.Context(), "c1", json.Value(`{"a":1}`), func(Asked) (string, bool, error) {
				h.asked++
				h.g.hidden("r1")
				return "r1", true, nil
			})
			assert.ErrorIs(h.t, err, errHiddenCard)
			assert.ErrorIs(h.t, call(h, `{"a":1}`), errNotApproved)
		}},
		{"another input", 0, func(h *harness) {
			require.NoError(h.t, ask(h.t.Context(), h, "c1", `{"a":1,"b":2}`, true, nil))
			assert.ErrorIs(h.t, call(h, `{"a":2}`), errNotApproved)
		}},
		{"the same input written another way, once", 1, func(h *harness) {
			require.NoError(h.t, ask(h.t.Context(), h, "c1", `{"a":1,"b":2}`, true, nil))
			require.NoError(h.t, call(h, "{ \"b\": 2,\n \"a\":1}"))
			assert.Equal(h.t, `read {"a":1,"b":2}`, h.from, "the call gets what its card was read from")
			assert.ErrorIs(h.t, call(h, `{"a":1,"b":2}`), errNotApproved)
		}},
		{"denied", 0, func(h *harness) {
			require.NoError(h.t, ask(h.t.Context(), h, "c1", `{"a":1}`, false, nil))
			assert.ErrorIs(h.t, call(h, `{"a":1}`), errNotApproved)
		}},
		{"dropped", 0, func(h *harness) {
			require.NoError(h.t, ask(h.t.Context(), h, "c1", `{"a":1}`, true, nil))
			h.g.drop()
			assert.ErrorIs(h.t, call(h, `{"a":1}`), errNotApproved)
		}},
		{"allowed after a drop", 0, func(h *harness) {
			err := ask(h.t.Context(), h, "c1", `{"a":1}`, false, func() (bool, error) {
				h.g.drop()
				return true, nil
			})
			assert.ErrorIs(h.t, err, errGivenUp)
			assert.ErrorIs(h.t, call(h, `{"a":1}`), errNotApproved)
		}},
		{"allowed after the engine gave it up", 0, func(h *harness) {
			ctx, cancel := context.WithCancel(h.t.Context())
			err := ask(ctx, h, "c1", `{"a":1}`, false, func() (bool, error) {
				cancel()
				return true, nil
			})
			assert.ErrorIs(h.t, err, errGivenUp)
			assert.ErrorIs(h.t, call(h, `{"a":1}`), errNotApproved)
		}},
		{"asks wait their turn", 2, func(h *harness) {
			require.NoError(h.t, ask(h.t.Context(), h, "c1", `{"a":1}`, true, nil))
			asked, second := queued(h, `{"a":2}`)
			select {
			case <-asked:
				assert.Fail(h.t, "the second is asked about while the first is approved")
			default:
			}
			require.NoError(h.t, call(h, `{"a":1}`))
			require.NoError(h.t, <-second)
			require.NoError(h.t, call(h, `{"a":2}`))
		}},
		{"an ask from before a drop", 0, func(h *harness) {
			require.NoError(h.t, ask(h.t.Context(), h, "c1", `{"a":1}`, true, nil))
			asked, second := queued(h, `{"a":2}`)
			h.g.drop()
			assert.ErrorIs(h.t, <-second, errGivenUp)
			select {
			case <-asked:
				assert.Fail(h.t, "asked about after the drop")
			default:
			}
			assert.ErrorIs(h.t, call(h, `{"a":2}`), errNotApproved)
		}},
		{"an allowed call that ended without running", 1, func(h *harness) {
			require.NoError(h.t, ask(h.t.Context(), h, "c1", `{"a":1}`, true, nil))
			h.tool.Ended("c9")
			assert.True(h.t, approved(h), "another call's end")
			_, second := queued(h, `{"a":2}`)
			h.tool.Ended("c1")
			require.NoError(h.t, <-second)
			assert.ErrorIs(h.t, call(h, `{"a":1}`), errNotApproved, "the late call")
			require.NoError(h.t, call(h, `{"a":2}`))
		}},
		{"an ask pending at an interrupt or the turn's end", 1, func(h *harness) {
			ctx, cancel := context.WithCancel(h.t.Context())
			asked, pending := make(chan struct{}), make(chan error, 1)
			go func() {
				pending <- ask(ctx, h, "c1", `{"a":1}`, false, func() (bool, error) {
					close(asked)
					<-ctx.Done() // as both engines give the request up then
					return false, context.Cause(ctx)
				})
			}()
			<-asked
			h.g.drop()
			cancel()
			assert.ErrorIs(h.t, <-pending, context.Canceled)
			require.NoError(h.t, ask(h.t.Context(), h, "c2", `{"a":2}`, true, nil), "the next ask takes the turn")
			require.NoError(h.t, call(h, `{"a":2}`))
		}},
		{"an allow that runs out", 0, func(h *harness) {
			defer func(old time.Duration) { approvalTTL = old }(approvalTTL)
			approvalTTL = 10 * time.Millisecond
			require.NoError(h.t, ask(h.t.Context(), h, "c1", `{"a":1}`, true, nil))
			_, second := queued(h, `{"a":2}`)
			require.NoError(h.t, <-second, "the next ask proceeds once the first allow runs out")
			assert.ErrorIs(h.t, call(h, `{"a":1}`), errNotApproved, "the late call")
			h.g.drop()
		}},
		{"too long to ask about", 0, func(h *harness) {
			err := ask(h.t.Context(), h, "c1", `{"a":"`+strings.Repeat("x", 1024)+`"}`, true, nil)
			assert.ErrorContains(h.t, err, "too long")
			assert.Zero(h.t, h.asked)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			x := &harness{t: t, g: newApprovals()}
			x.tool = x.g.guard([]Tool{{
				Name: "change", Asks: true,
				Card: func(_ context.Context, input json.Value) (Asked, string, error) {
					return Asked{Summary: string(input)}, "read " + string(input), nil
				},
				Call: func(ctx context.Context, _ json.Value) (string, error) {
					x.ran++
					x.from, _ = approvedFrom(ctx)
					return "done", nil
				},
			}})[0]
			c.run(x)
			assert.Equal(t, c.ran, x.ran)
		})
	}
}

// TestPipelineTools offer the reads in plan and review turns of a lease that has them, the run reads only when it also
// has those, and the changes and runs in build turns, each on the server's card; check the ids, head what they answer
// as configuration, a run's also as untrusted output, and pass a refusal's message on.
func TestPipelineTools(t *testing.T) {
	var asked int64
	var askedLimit int
	var fail error
	cards := &fakeCards{}
	calls := pipelineCalls{
		cardCalls: cards.calls(),
		list: func(context.Context) (*agent.PipelineList, error) {
			return &agent.PipelineList{Pipelines: []agent.PipelineSummary{{ID: 3, Name: "build"}}}, fail
		},
		read: func(_ context.Context, id int64) (*agent.Pipeline, error) {
			asked = id
			return &agent.Pipeline{PipelineSummary: agent.PipelineSummary{ID: id, Name: "build"}, Version: 7, CanRun: true}, fail
		},
		runs: func(_ context.Context, id int64, limit int) (*agent.PipelineRunList, error) {
			asked, askedLimit = id, limit
			return &agent.PipelineRunList{Runs: []agent.PipelineRun{{ID: 9, Status: "failure"}}}, fail
		},
		run: func(_ context.Context, runID int64) (*agent.PipelineRunDetail, error) {
			asked = runID
			return &agent.PipelineRunDetail{PipelineRun: agent.PipelineRun{ID: runID}, Jobs: []agent.PipelineRunJob{{Name: "test", LogExcerpt: "FAIL"}}}, fail
		},
	}
	assert.Empty(t, pipelineTools(&agent.Lease{Mode: agent.PhaseBuild}, calls), "not from a server without the calls")
	for _, mode := range []agent.Phase{agent.PhasePlan, agent.PhaseReview, agent.PhaseBuild} {
		tools := pipelineTools(&agent.Lease{Mode: mode, PipelineTools: true}, calls)
		require.Len(t, tools, util.Iif(mode == agent.PhaseBuild, 7, 2), mode)
		assert.Equal(t, "list_pipelines", tools[0].Name)
		assert.Equal(t, "read_pipeline", tools[1].Name)
		tools = pipelineTools(&agent.Lease{Mode: mode, PipelineTools: true, PipelineRuns: true}, calls)
		require.Len(t, tools, util.Iif(mode == agent.PhaseBuild, 9, 4), mode)
		assert.Equal(t, []string{"list_pipeline_runs", "read_pipeline_run"}, []string{tools[2].Name, tools[3].Name})
	}
	writes := pipelineTools(&agent.Lease{Mode: agent.PhaseBuild, PipelineTools: true}, calls)[2:]
	names := make([]string, len(writes))
	for i, w := range writes {
		names[i] = w.Name
		assert.True(t, w.Asks, w.Name)
		assert.NotNil(t, w.Card, w.Name)
	}
	assert.Equal(t, []string{"add_pipeline_trigger", "update_pipeline_trigger", "remove_pipeline_trigger", "update_pipeline", "run_pipeline"}, names)
	remove, run := writes[2], writes[4]
	approved := approvedCtx(t.Context(), jsonText(cards.request("any")))
	var sendFail error
	cards.answer = func(agent.LeaseRequest) (any, error) {
		return agent.Pipeline{Warnings: []string{"push (tags is not supported)"}}, sendFail
	}
	out, err := remove.Call(approved, json.Value(`{"pipeline_id":3,"trigger_id":"push"}`))
	require.NoError(t, err)
	assert.Contains(t, out, `"warnings":["push (tags is not supported)"]`)
	for _, c := range []struct {
		fail error
		want string
	}{
		{errors.New("connection reset"), "may or may not have happened: check read_pipeline"},
		{&APIError{Status: http.StatusUnprocessableEntity, ProtocolError: agent.ProtocolError{Code: "invalid", Message: "events: at least one event is required; trigger_id: x"}}, "at least one event is required; trigger_id"},
		{&APIError{Status: http.StatusConflict, ProtocolError: agent.ProtocolError{Code: "conflict", Message: "the pipeline changed since you approved: ask again"}}, "the pipeline changed since you approved"},
	} {
		sendFail = c.fail
		_, err = remove.Call(approved, json.Value(`{"pipeline_id":3,"trigger_id":"push"}`))
		assert.ErrorContains(t, err, c.want)
	}
	cards.answer = func(agent.LeaseRequest) (any, error) {
		return agent.PipelineRunStarted{RunID: 12, Status: "running"}, sendFail
	}
	for _, c := range []struct {
		fail error
		want string
	}{
		{errors.New("connection reset"), "the run may or may not have happened: check list_pipeline_runs"},
		{&APIError{Status: http.StatusInternalServerError, ProtocolError: agent.ProtocolError{Code: "not_recorded", Message: "the run could not be recorded, so nothing started"}}, "nothing started"},
		{&APIError{Status: http.StatusConflict, ProtocolError: agent.ProtocolError{Code: "conflict", Message: "the branch moved since you approved: ask again"}}, "the branch moved since you approved"},
	} {
		sendFail = c.fail
		_, err = run.Call(approved, json.Value(`{"id":3}`))
		assert.ErrorContains(t, err, c.want)
	}
	sendFail = nil
	out, err = run.Call(approved, json.Value(`{"id":3}`))
	require.NoError(t, err)
	assert.Contains(t, out, `"run_id":12`)

	tools := pipelineTools(&agent.Lease{PipelineTools: true, PipelineRuns: true}, calls)
	call := func(i int, input string) (string, error) { return tools[i].Call(t.Context(), json.Value(input)) }
	out, err = call(0, `{}`)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(out, pipelineReference))
	assert.NotContains(t, out, taskReference)
	assert.Contains(t, out, `"name":"build"`)
	out, err = call(1, `{"id":3}`)
	require.NoError(t, err)
	assert.Equal(t, int64(3), asked)
	assert.Contains(t, out, `"can_run":true`)
	for _, bad := range []string{`{}`, `{"id":0}`, `{"id":"3"}`} {
		_, err = call(1, bad)
		assert.Error(t, err, bad)
	}
	out, err = call(2, `{"id":3,"limit":50}`)
	require.NoError(t, err)
	assert.Equal(t, int64(3), asked)
	assert.Equal(t, 50, askedLimit)
	assert.True(t, strings.HasPrefix(out, pipelineReference))
	assert.Contains(t, out, `"status":"failure"`)
	for _, bad := range []string{`{}`, `{"id":3,"limit":51}`, `{"id":3,"limit":-1}`} {
		_, err = call(2, bad)
		assert.Error(t, err, bad)
	}
	out, err = call(3, `{"run_id":9}`)
	require.NoError(t, err)
	assert.Equal(t, int64(9), asked)
	assert.True(t, strings.HasPrefix(out, runReference+pipelineReference))
	assert.Contains(t, out, `"log_excerpt":"FAIL"`)
	_, err = call(3, `{"id":9}`)
	assert.Error(t, err)

	for _, c := range []struct {
		fail error
		want string
	}{
		{&APIError{Status: http.StatusNotFound, ProtocolError: agent.ProtocolError{Code: "not_found", Message: "no such pipeline"}}, "no such pipeline"},
		{&APIError{Status: http.StatusForbidden, ProtocolError: agent.ProtocolError{Code: "refused", Message: "this repository is a pipeline repository"}}, "pipeline repository"},
		{&APIError{Status: http.StatusConflict, ProtocolError: agent.ProtocolError{Code: "fenced", Message: "x"}}, "lease has ended"},
		{&APIError{Status: http.StatusInternalServerError, ProtocolError: agent.ProtocolError{Code: "internal", Message: "db at 10.0.0.1 down"}}, "try again later"},
	} {
		fail = c.fail
		_, err = call(1, `{"id":3}`)
		assert.ErrorContains(t, err, c.want)
		assert.NotContains(t, err.Error(), "10.0.0.1")
	}
}

// TestCreatePipelineTool: only in build turns of a server that creates pipelines; a create that failed otherwise than
// by a refusal may still have gone through.
func TestCreatePipelineTool(t *testing.T) {
	cards := &fakeCards{}
	calls := pipelineCalls{cardCalls: cards.calls()}
	names := func(lease *agent.Lease) []string {
		var names []string
		for _, tool := range pipelineTools(lease, calls) {
			names = append(names, tool.Name)
		}
		return names
	}
	assert.NotContains(t, names(&agent.Lease{Mode: agent.PhaseBuild, PipelineTools: true}), "create_pipeline", "not from a server without the call")
	assert.NotContains(t, names(&agent.Lease{Mode: agent.PhasePlan, PipelineTools: true, PipelineCreate: true}), "create_pipeline")
	tools := pipelineTools(&agent.Lease{Mode: agent.PhaseBuild, PipelineTools: true, PipelineCreate: true}, calls)
	create := tools[len(tools)-1]
	require.Equal(t, "create_pipeline", create.Name)
	assert.True(t, create.Asks)
	approved := approvedCtx(t.Context(), jsonText(cards.request("create_pipeline")))
	for _, c := range []struct {
		fail error
		want string
	}{
		{errors.New("connection reset"), "may or may not have been created: check list_pipelines"},
		{&APIError{Status: http.StatusConflict, ProtocolError: agent.ProtocolError{Code: "conflict", Message: "the pipeline repositories changed"}}, "the pipeline repositories changed"},
	} {
		cards.answer = func(agent.LeaseRequest) (any, error) { return nil, c.fail }
		_, err := create.Call(approved, json.Value(`{"name":"lint","source":{"pipelines":"ci/build.yml"}}`))
		assert.ErrorContains(t, err, c.want)
	}
}

func TestFleetTools(t *testing.T) {
	var proposeFail, draftFail error
	var gotDraft bool
	var wrote *agent.RunnerDraftWrite
	cards := &fakeCards{answer: func(agent.LeaseRequest) (any, error) {
		return agent.RunnerChangeReady{Repo: "admin/fleet", Branch: "tasks/7", Head: "abc"}, proposeFail
	}}
	calls := fleetCalls{
		cardCalls: cards.calls(),
		list: func(_ context.Context, _ string, draft bool) (*agent.RunnerFleet, error) {
			gotDraft = draft
			return &agent.RunnerFleet{Repository: "admin/fleet"}, nil
		},
		draft: func(_ context.Context, in *agent.RunnerDraftWrite) (*agent.RunnerDraft, error) {
			wrote = in
			return &agent.RunnerDraft{Repository: "admin/fleet", Branch: "tasks/7"}, draftFail
		},
	}
	names := func(lease *agent.Lease) []string {
		var names []string
		for _, tool := range fleetTools(lease, calls) {
			names = append(names, tool.Name)
		}
		return names
	}
	assert.Empty(t, names(&agent.Lease{Mode: agent.PhaseBuild}))
	assert.Empty(t, names(&agent.Lease{Mode: agent.PhaseNode, RunnerTemplates: true, FleetDrafts: true}))
	assert.Equal(t, []string{"list_runner_templates"}, names(&agent.Lease{Mode: agent.PhasePlan, RunnerTemplates: true, FleetDrafts: true}))
	assert.Equal(t, []string{"list_runner_templates"}, names(&agent.Lease{Mode: agent.PhaseBuild, RunnerTemplates: true}), "not from a server without task drafts")
	tools := fleetTools(&agent.Lease{Mode: agent.PhaseBuild, RunnerTemplates: true, FleetDrafts: true}, calls)
	require.Len(t, tools, 3)
	out, err := tools[0].Call(t.Context(), json.Value(`{"draft":true}`))
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(out, pipelineReference), out)
	assert.True(t, gotDraft)

	draft := tools[1]
	assert.False(t, draft.Asks)
	out, err = draft.Call(t.Context(), json.Value(`{"templates":{"maven":"labels: [maven]\n","old":null},"counts":{"go":5},"head":"abc","update":{"runners/fleet.yaml":"mine"}}`))
	require.NoError(t, err)
	assert.Contains(t, out, `"branch":"tasks/7"`)
	require.Contains(t, wrote.Templates, "old")
	assert.Nil(t, wrote.Templates["old"])
	assert.Equal(t, map[string]int{"go": 5}, wrote.Counts)
	assert.Equal(t, "mine", wrote.Update["runners/fleet.yaml"])
	assert.Equal(t, "abc", wrote.Head)
	draftFail = errors.New("connection reset")
	_, err = draft.Call(t.Context(), json.Value(`{"counts":{"go":5}}`))
	assert.ErrorContains(t, err, "may or may not have happened: list the draft")

	propose := tools[2]
	assert.True(t, propose.Asks)
	input := json.Value(`{"title":"maven runners"}`)
	approved := approvedCtx(t.Context(), jsonText(cards.request("propose_runner_change")))
	out, err = propose.Call(approved, input)
	require.NoError(t, err)
	assert.Contains(t, out, `"head":"abc"`)
	assert.Contains(t, out, "You never promote or apply it.")
	proposeFail = &APIError{Status: http.StatusConflict, ProtocolError: agent.ProtocolError{Code: "conflict", Message: "the draft changed since you approved: ask again"}}
	_, err = propose.Call(approved, input)
	assert.ErrorContains(t, err, "ask again")
}

func TestSavedTools(t *testing.T) {
	var gotBefore, gotLimit, downloads int
	var fail error
	tools := savedTools(savedLookups{
		list: func(_ context.Context, before int64, limit int) (*agent.SavedWorkPage, error) {
			gotBefore, gotLimit = int(before), limit
			return &agent.SavedWorkPage{Saves: []agent.SavedWork{{ID: 7, Person: 42, Kind: agent.WorkspaceBuild, Reason: agent.SaveMoved, Tasks: []int64{3}, Branch: "task/3-x", Checksum: "secret-sum", Saved: 1700000000}}, Next: 7}, fail
		},
		fetch: func(_ context.Context, id int64) ([]agent.SavedRef, error) {
			downloads++
			if fail != nil {
				return nil, fail
			}
			return []agent.SavedRef{{Name: fmt.Sprintf("refs/anorak/saved/server/%d/heads/task/3-x", id), SHA: strings.Repeat("a", 40)}}, nil
		},
	})
	call := func(i int, input string) (string, error) { return tools[i].Call(t.Context(), json.Value(input)) }

	out, err := call(0, `{"before":9,"limit":5}`)
	assert.NoError(t, err)
	assert.Equal(t, []int{9, 5}, []int{gotBefore, gotLimit})
	assert.True(t, strings.HasPrefix(out, taskReference))
	assert.Contains(t, out, `"saved":"2023-11-14T22:13:20Z"`)
	assert.NotContains(t, out, "42", "never whose it is")
	assert.NotContains(t, out, "secret-sum")
	for _, tool := range tools {
		assert.Contains(t, string(tool.InputSchema), `"additionalProperties":false`, "the model names no attempt, repo or person")
	}
	for _, bad := range []string{`{"limit":51}`, `{"before":-1}`} {
		_, err = call(0, bad)
		assert.Error(t, err, bad)
	}

	out, err = call(1, `{"id":7}`)
	assert.NoError(t, err)
	assert.Contains(t, out, strings.Repeat("a", 40)+" refs/anorak/saved/server/7/heads/task/3-x")
	assert.Contains(t, out, "git for-each-ref 'refs/anorak/saved/server/7/'")
	_, err = call(1, `{"id":7}`)
	assert.NoError(t, err)
	assert.Equal(t, 1, downloads, "a save fetched once is answered again without a download")
	for id := 8; id < 8+savedFetchesMax-1; id++ {
		_, err = call(1, fmt.Sprintf(`{"id":%d}`, id))
		require.NoError(t, err)
	}
	_, err = call(1, `{"id":99}`)
	assert.ErrorContains(t, err, "at most 5")

	// fetches of one save at once share its download; one that downloaded nothing gives its place back
	release, started := make(chan struct{}), make(chan struct{})
	downloads = 0
	tools = savedTools(savedLookups{fetch: func(_ context.Context, id int64) ([]agent.SavedRef, error) {
		downloads++
		if id == 1 {
			close(started)
			<-release
			return []agent.SavedRef{{Name: "refs/anorak/saved/server/1/heads/x", SHA: strings.Repeat("b", 40)}}, nil
		}
		return nil, errNoSuchAttempt
	}})
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			out, err := call(1, `{"id":1}`)
			assert.NoError(t, err)
			assert.Contains(t, out, strings.Repeat("b", 40))
		})
	}
	<-started // the other ask waits for this download, or finds it done
	close(release)
	wg.Wait()
	assert.Equal(t, 1, downloads)
	for range savedFetchesMax + 1 {
		_, err = call(1, `{"id":2}`)
		assert.ErrorContains(t, err, "lease has ended")
	}
	for id := 3; id < 3+savedFetchesMax-1; id++ {
		_, err = call(1, fmt.Sprintf(`{"id":%d}`, id))
		assert.ErrorContains(t, err, "lease has ended", "the failed ones didn't use up the cap")
	}
	for _, bad := range []string{`{}`, `{"id":0}`, `{"id":"7"}`} {
		_, err = call(1, bad)
		assert.Error(t, err, bad)
	}

	for _, c := range []struct {
		fail error
		want string
	}{
		{&APIError{Status: http.StatusNotFound, ProtocolError: agent.ProtocolError{Code: "http"}}, "can't list saved work"},
		{&APIError{Status: http.StatusNotFound, ProtocolError: agent.ProtocolError{Code: "not_found", Message: "no such save"}}, "no such save"},
		{errNoSuchAttempt, "lease has ended"},
		{errRetiringHost, "retiring"},
		{errors.New("sandbox import: fatal: /home/anorak-u2/.anorak/mirrors/x: permission denied"), "try again later"},
		{ErrSavedWorkIntegrity, "try again later"},
		{context.DeadlineExceeded, "took over 10m0s"},
	} {
		fail = c.fail
		tools = savedTools(savedLookups{fetch: func(context.Context, int64) ([]agent.SavedRef, error) { return nil, fail }})
		_, err = call(1, `{"id":100}`)
		assert.ErrorContains(t, err, c.want)
		assert.NotContains(t, err.Error(), "anorak-u2", "a program's own error output never reaches the model")
	}
}

// approvedCtx is the context of a call approved on a card read from from.
func approvedCtx(ctx context.Context, from string) context.Context {
	return context.WithValue(ctx, approvedFromKey{}, approvedCall{from: from})
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
