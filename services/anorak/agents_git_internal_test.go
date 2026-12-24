// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git/gitcmd"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnnotateCommits: a build turn owns what it pushed after its start through its checkpoint, a push between turns
// is nobody's, and what follows the last checkpoint belongs to the turn still running, or to none.
func TestAnnotateCommits(t *testing.T) {
	commits := []gitCommit{{sha: "c6"}, {sha: "c5"}, {sha: "c4"}, {sha: "c3"}, {sha: "c2"}, {sha: "c1"}}
	turns := []buildTurn{
		{number: 1, start: "base", end: "c2"},
		{number: 2, start: "c3", end: "c5"},   // someone pushed c3 between the turns
		{number: 3, start: "c5", end: "gone"}, // its checkpoint isn't listed, so it isn't guessed
	}
	derived := annotateCommits(commits[2:], []buildTurn{{number: 1, start: "base", end: "c3", derived: true}}, false)
	assert.Equal(t, 1, derived[1].Build, "a turn that ended where the next began owns its pushes")
	assert.False(t, derived[1].Checkpoint, "but recorded no checkpoint there")
	got := func(running bool) (builds []int, checkpoints []bool, notes []string) {
		for _, c := range annotateCommits(commits, turns, running) {
			builds, checkpoints, notes = append(builds, c.Build), append(checkpoints, c.Checkpoint), append(notes, c.Note)
		}
		return builds, checkpoints, notes
	}
	builds, checkpoints, notes := got(true)
	assert.Equal(t, []int{0, 2, 2, 0, 1, 1}, builds)
	assert.Equal(t, []bool{false, true, false, false, true, false}, checkpoints)
	assert.Equal(t, []string{"running", "", "", "between_turns", "", ""}, notes)
	_, _, notes = got(false)
	assert.Equal(t, "unsaved", notes[0])
	assert.Equal(t, "unsaved", annotateCommits(commits[:1], nil, false)[0].Note, "no checkpoint at all")
}

func TestSafeStatusURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://ci.example.com/run/1":  "https://ci.example.com/run/1",
		"http://ci.example.com":         "http://ci.example.com",
		"/user2/repo1/pipelines/runs/3": "/user2/repo1/pipelines/runs/3",
		"javascript:alert(1)":           "",
		"JavaScript:alert(1)":           "",
		"HTTPS://CI.example.com/x":      "https://CI.example.com/x",
		"http:///evil.example.com":      "",
		"https:runs/3":                  "",
		"/%2Fevil.example.com":          "", // decodes to //evil.example.com
		"/runs/\t3":                     "",
		"data:text/html,x":              "",
		"//evil.example.com/x":          "",
		"/\\evil.example.com":           "",
		"runs/3":                        "",
		"":                              "",
	} {
		assert.Equal(t, want, safeStatusURL(in), in)
	}
}

// TestTaskBuildTurns: a build turn starts where its first attempt did and ends at its recorded checkpoint; one that
// recorded none ends where the next began, or, last and over, at the task's last checkpoint, and the running one is
// open.
func TestTaskBuildTurns(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	id := uuid.NewString
	plan, t1, t2, t3 := id(), id(), id(), id()
	task := &anorak_model.AgentTask{ID: 90001, TurnID: t3, Status: agent.StatusRunning, LastCheckpoint: "c2"}
	for _, row := range []any{
		&anorak_model.AgentTurn{TaskID: task.ID, TurnID: plan, Mode: agent.PhasePlan, Seq: 1},
		&anorak_model.AgentTurn{TaskID: task.ID, TurnID: t1, Mode: agent.PhaseBuild, Seq: 5, Checkpoint: "c2"},
		&anorak_model.AgentTurn{TaskID: task.ID, TurnID: t2, Mode: agent.PhaseBuild, Seq: 9}, // its attempts crashed
		&anorak_model.AgentTurn{TaskID: task.ID, TurnID: t3, Mode: agent.PhaseBuild, Seq: 14},
		&anorak_model.AgentAttempt{TaskID: task.ID, TurnID: t1, AttemptID: id(), BaseSHA: "base", Seq: 6},
		&anorak_model.AgentAttempt{TaskID: task.ID, TurnID: t2, AttemptID: id(), BaseSHA: "c2", Seq: 10},
		&anorak_model.AgentAttempt{TaskID: task.ID, TurnID: t2, AttemptID: id(), BaseSHA: "c3", Seq: 12}, // a retry: the first start counts
		&anorak_model.AgentAttempt{TaskID: task.ID, TurnID: t3, AttemptID: id(), BaseSHA: "c4", Seq: 15},
	} {
		require.NoError(t, db.Insert(ctx, row))
	}
	turns, err := taskBuildTurns(ctx, task)
	require.NoError(t, err)
	assert.Equal(t, []buildTurn{
		{number: 1, start: "base", end: "c2"},
		{number: 2, start: "c2", end: "c4", derived: true},
		{number: 3, start: "c4"},
	}, turns)
	task.Status = agent.StatusFailed
	turns, err = taskBuildTurns(ctx, task)
	require.NoError(t, err)
	assert.Equal(t, buildTurn{number: 3, start: "c4", end: "c2", derived: true}, turns[2], "over without a checkpoint of its own")
}

// TestCommitChecksOf: a checkpoint line names the status behind the state it shows.
func TestCommitChecksOf(t *testing.T) {
	st := func(context string, state commitstatus.CommitStatusState) *git_model.CommitStatus {
		return &git_model.CommitStatus{Context: context, State: state}
	}
	assert.Nil(t, commitChecksOf(nil))
	for name, tc := range map[string]struct {
		statuses []*git_model.CommitStatus
		want     api.AgentGitCommitChecks
	}{
		"the only one":         {[]*git_model.CommitStatus{st("anorak/build", "success")}, api.AgentGitCommitChecks{State: "success", Context: "anorak/build"}},
		"all passing":          {[]*git_model.CommitStatus{st("b", "success"), st("a", "success")}, api.AgentGitCommitChecks{State: "success"}},
		"the failing, by name": {[]*git_model.CommitStatus{st("c", "failure"), st("a", "pending"), st("b", "failure")}, api.AgentGitCommitChecks{State: "failure", Context: "b"}},
		"a warning fails too":  {[]*git_model.CommitStatus{st("a", "success"), st("b", "warning")}, api.AgentGitCommitChecks{State: "failure", Context: "b"}},
		"the pending":          {[]*git_model.CommitStatus{st("a", "success"), st("b", "pending")}, api.AgentGitCommitChecks{State: "pending", Context: "b"}},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, &tc.want, commitChecksOf(tc.statuses))
		})
	}
}

func TestCheckTimes(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	sha := "0123456789abcdef0123456789abcdef01234567"
	index := int64(0)
	row := func(context string, state commitstatus.CommitStatusState, at int64) {
		index++
		_, err := db.GetEngine(ctx).NoAutoTime().Insert(&git_model.CommitStatus{RepoID: 1, SHA: sha, Index: index, Context: context, State: state, CreatedUnix: timeutil.TimeStamp(at)})
		require.NoError(t, err)
	}
	row("build", commitstatus.CommitStatusPending, 100)
	row("test", commitstatus.CommitStatusPending, 100)
	row("build", commitstatus.CommitStatusPending, 120) // still the same run
	row("build", commitstatus.CommitStatusSuccess, 148)
	row("test", commitstatus.CommitStatusFailure, 110)
	row("test", commitstatus.CommitStatusPending, 200) // a rerun
	row("lint", commitstatus.CommitStatusSuccess, 150)
	times, err := checkTimes(ctx, 1, sha)
	require.NoError(t, err)
	assert.Equal(t, map[string]checkTime{"build": {started: 100, finished: 148}, "test": {started: 200}}, times)

	sha, index = "1123456789abcdef0123456789abcdef01234567", 0
	row("cut", commitstatus.CommitStatusPending, 10) // the run's first row, past the rows read
	row("cut", commitstatus.CommitStatusPending, 20)
	for range maxCheckRows - 2 {
		row("other", commitstatus.CommitStatusSuccess, 30)
	}
	row("cut", commitstatus.CommitStatusSuccess, 300)
	times, err = checkTimes(ctx, 1, sha)
	require.NoError(t, err)
	assert.NotContains(t, times, "cut", "no times rather than a start that came later")
}

func TestPullStands(t *testing.T) {
	pull := func(merged, closed bool) *issues_model.PullRequest {
		return &issues_model.PullRequest{HasMerged: merged, Issue: &issues_model.Issue{IsClosed: closed}}
	}
	assert.True(t, pullStands(pull(false, false)), "open")
	assert.True(t, pullStands(pull(true, true)), "merged")
	assert.False(t, pullStands(pull(false, true)), "closed unmerged")

	recorded := func(merged, closed bool) *issues_model.PullRequest {
		pr := pull(merged, closed)
		pr.Index = 4
		return pr
	}
	assert.True(t, keepsTask(recorded(false, false), 5), "open")
	assert.False(t, keepsTask(recorded(true, true), 5), "merged, to one opened after it")
	assert.True(t, keepsTask(recorded(true, true), 3), "merged, from an older one")
	assert.False(t, keepsTask(recorded(false, true), 3), "closed unmerged")
}

func TestIsAncestor(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	ctx := t.Context()
	parent, _, err := gitcmd.NewCommand("rev-parse", "branch2~1").WithRepo(repo).RunStdString(ctx)
	require.NoError(t, err)
	parent = strings.TrimSpace(parent)
	assert.True(t, isAncestor(ctx, repo, parent, "branch2"))
	assert.True(t, isAncestor(ctx, repo, "branch2", "branch2"), "itself")
	assert.False(t, isAncestor(ctx, repo, "branch2", parent))
	assert.False(t, isAncestor(ctx, repo, "0123456789abcdef0123456789abcdef01234567", "branch2"), "git can't tell")
	assert.False(t, isAncestor(ctx, repo, "", "branch2"))

	assert.True(t, movedPast(ctx, repo, "branch2", parent, parent), "work after the merged pull request's head")
	assert.False(t, movedPast(ctx, repo, parent, "branch2", "branch2"), "a branch recreated from the base, nothing new")
	assert.False(t, movedPast(ctx, repo, "branch2", "branch2", parent), "still at its head")
	assert.False(t, movedPast(ctx, repo, "", parent, parent), "the branch is gone")
	assert.False(t, movedPast(ctx, repo, "branch2", "", parent), "no head ref")
	assert.False(t, movedPast(ctx, repo, "branch2", parent, ""), "no base")
	assert.False(t, movedPast(ctx, repo, "0123456789abcdef0123456789abcdef01234567", parent, parent), "git can't tell")
}

func TestParseRawNumstat(t *testing.T) {
	out := strings.Join([]string{
		":100644 100644 aaa bbb M", "a.go",
		":000000 100644 000 ccc A", "new file.txt",
		":100644 000000 ddd 000 D", "old.txt",
		":100644 100644 eee eee R100", "from.go", "to.go",
		":100644 100644 fff ggg M", "img.png",
		":160000 160000 hhh iii M", "vendor/lib",
		":100644 100644 jjj kkk M", "tab\there",
		":100644 100644 lll mmm M", "new\nline",
		":100644 100644 nnn ooo M", ":colon",
		":100644 120000 ppp qqq T", "link",
		":100644 100755 rrr rrr M", "run.sh",
		":000000 100644 000 e69 A", "empty",
		":000000 120000 000 sss A", "new link",
		":120000 100644 ttt uuu T", "was link",
		":120000 000000 vvv 000 D", "gone link",
		"3\t1\ta.go", "5\t0\tnew file.txt", "0\t2\told.txt", "0\t0\t", "from.go", "to.go", "-\t-\timg.png", "1\t1\tvendor/lib",
		"1\t0\ttab\there", "1\t0\tnew\nline", "1\t0\t:colon", "1\t1\tlink", "0\t0\trun.sh", "0\t0\tempty",
		"1\t0\tnew link", "1\t1\twas link", "0\t1\tgone link", "",
	}, "\x00")
	assert.Equal(t, []*api.AgentDiffFile{
		{Path: "a.go", Status: "modified", Additions: 3, Deletions: 1},
		{Path: "new file.txt", Status: "added", Additions: 5},
		{Path: "old.txt", Status: "deleted", Deletions: 2},
		{Path: "to.go", OldPath: "from.go", Status: "renamed"},
		{Path: "img.png", Status: "modified", Binary: true},
		{Path: "vendor/lib", Status: "modified", Additions: 1, Deletions: 1, Submodule: true},
		{Path: "tab\there", Status: "modified", Additions: 1},
		{Path: "new\nline", Status: "modified", Additions: 1},
		{Path: ":colon", Status: "modified", Additions: 1},
		{Path: "link", Status: "typechanged", Additions: 1, Deletions: 1, Link: true},
		{Path: "run.sh", Status: "modified"},
		{Path: "empty", Status: "added"},
		{Path: "new link", Status: "added", Additions: 1, Link: true},
		{Path: "was link", Status: "typechanged", Additions: 1, Deletions: 1},
		{Path: "gone link", Status: "deleted", Deletions: 1},
	}, parseRawNumstat(out))
	assert.Empty(t, parseRawNumstat(""))
}

func TestCutPatch(t *testing.T) {
	long := strings.Repeat("+x\n", maxPatchLines+5)
	patch, truncated := cutPatch([]byte(long), false)
	assert.True(t, truncated)
	assert.Equal(t, maxPatchLines, strings.Count(patch, "\n"))
	patch, truncated = cutPatch([]byte("+a\n+partial li"), true)
	assert.True(t, truncated, "the bytes were cut")
	assert.Equal(t, "+a\n", patch, "never half a line")
	patch, truncated = cutPatch([]byte("+one very long line"), true)
	assert.True(t, truncated)
	assert.Equal(t, "+one very long line", patch, "a single line cut short is all there is to show")
	patch, truncated = cutPatch([]byte("+a\n-b\n"), false)
	assert.False(t, truncated)
	assert.Equal(t, "+a\n-b\n", patch)
}
