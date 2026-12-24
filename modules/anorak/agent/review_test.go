// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"strings"
	"testing"

	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFindingRange(t *testing.T) {
	answer := func(f ReviewFinding) error {
		return (&ReviewCompleted{Verdict: VerdictChangesNeeded, Summary: "s", Findings: []ReviewFinding{f}}).Check()
	}
	f := ReviewFinding{Severity: "high", File: "a.go", Line: 10, Text: "t"}
	assert.Equal(t, 10, f.LastLine(), "no end_line is the line")
	require.NoError(t, answer(f))

	f.EndLine = 59
	assert.Equal(t, 59, f.LastLine())
	require.NoError(t, answer(f), "50 lines, both ends counted")
	f.EndLine = 60
	assert.Error(t, answer(f), "51 lines")
	f.EndLine = 9
	assert.Error(t, answer(f), "ends before it starts")

	empty, big := "", strings.Repeat("x", MaxSuggestion+1)
	f.EndLine, f.Suggestion = 0, &empty
	require.NoError(t, answer(f), "an empty suggestion removes the lines")
	f.Suggestion = &big
	assert.Error(t, answer(f), "over 4 KiB")
	nul := "a\x00b"
	f.Suggestion = &nul
	assert.Error(t, answer(f))
	f.Suggestion, f.Line = &empty, 0
	assert.Error(t, answer(f), "a suggestion needs a line")
	f.Suggestion, f.EndLine, f.File, f.Line = nil, 12, "", 10
	assert.Error(t, answer(f), "a range needs a file")

	data, err := json.Marshal(ReviewFinding{Severity: "low", Text: "t", Suggestion: &empty})
	require.NoError(t, err)
	assert.JSONEq(t, `{"severity":"low","text":"t","suggestion":""}`, string(data), "present and empty is told apart from missing")
}

func TestRecoverFindingsKeepsRanges(t *testing.T) {
	r := ReviewCompleted{Verdict: VerdictChangesNeeded, Summary: `Two issues.</summary>
<parameter name="findings">[{"severity":"high","file":"a.go","line":3,"end_line":5,"suggestion":"b()\n","text":"use b"}]`, StillOpen: []string{}}
	task := r
	task.StillOpen = []string{"not a ref"}
	task.RecoverFindings(false)
	require.Len(t, task.Findings, 1, "a task's review recovers without the fields it never keeps")
	assert.Nil(t, task.Findings[0].Suggestion)
	r.RecoverFindings(true)
	require.Len(t, r.Findings, 1)
	assert.NotNil(t, r.StillOpen, "present and empty stays so")
	assert.Equal(t, "Two issues.", r.Summary)
	assert.Equal(t, 5, r.Findings[0].LastLine())
	assert.Equal(t, "b()\n", *r.Findings[0].Suggestion)
}

func TestPullReviewCheck(t *testing.T) {
	p := PullReview{Number: 7, PullRef: "refs/pull/7/head", Title: "Add b", Author: "sam", Base: "main"}
	require.NoError(t, p.Check())
	p.PullRef = "refs/pull/8/head"
	assert.Error(t, p.Check(), "the ref is the number's")
	p.PullRef, p.Full = "refs/pull/7/head", true
	p.Open = []OpenFinding{{Ref: id1 + "#1", Severity: "high", Text: "t"}}
	assert.Error(t, p.Check(), "a whole review has no open findings")
	p.Full = false
	require.NoError(t, p.Check())
	p.Open[0].Ref = id1 + "#0"
	assert.Error(t, p.Check())

	answer := ReviewCompleted{Verdict: VerdictSignOff, Summary: "s"}
	require.NoError(t, answer.CheckOpen(nil), "nothing to settle")
	p.Open[0].Ref = id1 + "#1"
	assert.Error(t, answer.CheckOpen(p.Open), "still_open is missing")
	answer.StillOpen = []string{}
	require.NoError(t, answer.CheckOpen(p.Open), "all fixed")
	answer.StillOpen = []string{id1 + "#1"}
	assert.Error(t, answer.CheckOpen(p.Open), "Looks good over an open High one")
	answer.StillOpen = []string{id1 + "#2"}
	assert.Error(t, answer.CheckOpen(p.Open), "an unknown ref")
}

func TestReviewShapesUnchanged(t *testing.T) {
	for _, c := range []struct {
		v    any
		want string
	}{
		{ReviewRequested{ReviewRange: ReviewRange{BaseSHA: "a", HeadSHA: "b", Index: 1}}, `{"reviewer":{"engine":""},"base_sha":"a","head_sha":"b","index":1}`},
		{NodeOrigin{RunID: 1, JobID: 2}, `{"run_id":1,"job_id":2}`},
		{ReviewCompleted{Verdict: VerdictSignOff, Summary: "s"}, `{"verdict":"sign_off","summary":"s"}`},
		{ReviewCompleted{Verdict: VerdictSignOff, Summary: "s", StillOpen: []string{}}, `{"verdict":"sign_off","summary":"s","still_open":[]}`},
	} {
		data, err := json.Marshal(c.v)
		require.NoError(t, err)
		assert.JSONEq(t, c.want, string(data), "%T", c.v)
	}
}
