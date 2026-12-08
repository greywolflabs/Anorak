// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type editCase struct {
	name string
	file string // a mockup, edit/<name> or inline YAML (it has a newline)
	edit func([]byte) ([]byte, error)
	repl []string // old, new pairs: the expected file is the original with each replaced once, in order
}

func editSource(t *testing.T, file string) (string, []byte) {
	t.Helper()
	if strings.Contains(file, "\n") {
		return "pipelines/inline.yaml", []byte(file)
	}
	if rest, ok := strings.CutPrefix(file, "edit/"); ok {
		content, err := os.ReadFile("testdata/edit/" + rest)
		require.NoError(t, err)
		return "pipelines/" + rest, content
	}
	return readMockup(t, file)
}

func expected(t *testing.T, src string, repl []string) string {
	t.Helper()
	want := src
	for i := 0; i+1 < len(repl); i += 2 {
		require.Contains(t, want, repl[i])
		want = strings.Replace(want, repl[i], repl[i+1], 1)
	}
	return want
}

// assertValid checks the result reads as a pipeline file with no finding the original didn't have.
func assertValid(t *testing.T, path string, before, after []byte) {
	t.Helper()
	findings := func(content []byte) []string {
		g, err := ParseGraph(path, content)
		require.NotNil(t, g, err)
		errs, _ := g.Validate(Options{Read: readTestdata, Kinds: futureKinds()})
		var out []string
		if fes, ok := err.(FieldErrors); ok {
			for _, fe := range fes {
				out = append(out, fe.Error())
			}
		}
		for _, e := range errs {
			out = append(out, e.Field+": "+e.Message)
		}
		return out
	}
	old := findings(before)
	for _, f := range findings(after) {
		assert.Contains(t, old, f, "a new finding")
	}
}

func runEditCases(t *testing.T, cases []editCase, crlf bool) {
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path, src := editSource(t, c.file)
			want := expected(t, string(src), c.repl)
			got, err := c.edit(src)
			require.NoError(t, err)
			assert.Equal(t, want, string(got))
			assertValid(t, path, src, got)
			if crlf {
				got, err = c.edit([]byte(strings.ReplaceAll(string(src), "\n", "\r\n")))
				require.NoError(t, err, "CRLF")
				assert.Equal(t, strings.ReplaceAll(want, "\n", "\r\n"), string(got), "CRLF")
			}
		})
	}
}

const twoJobs = "jobs:\n  a:\n    runs-on: x\n    steps:\n      - run: a\n  b:\n    name: B\n    runs-on: x\n    steps:\n      - run: b\n"

func TestEditMockups(t *testing.T) {
	const btd = "build-test-deploy.yaml"
	reviewPrompt := "            Review the diff for ${{ github.sha }}.\n            Test coverage is ${{ needs.test.outputs.coverage }}%.\n            Fail the review on anything that breaks the public API.\n"
	lint := "  lint:\n    needs: build\n    runs-on: pmox-runner\n    steps:\n      - name: Check out\n        uses: actions/checkout@v4\n      - name: Lint\n        run: make lint\n"
	buildSteps := "      - name: Check out\n        uses: actions/checkout@v4\n      - name: Set up Go\n        uses: actions/setup-go@v5\n      - name: Build\n        run: make build\n  test:"
	runEditCases(t, []editCase{
		{
			"set an input", btd, func(c []byte) ([]byte, error) { return SetField(c, "review", "with.model", "claude-sonnet-5-5") },
			[]string{"model: claude-opus-5-5", "model: claude-sonnet-5-5"},
		},
		{"set a multi-line input", btd, func(c []byte) ([]byte, error) {
			return SetField(c, "review", "with.prompt", "Review ${{ github.sha }}.\nKeep it short.\n")
		}, []string{reviewPrompt, "            Review ${{ github.sha }}.\n            Keep it short.\n"}},
		{
			"a new input goes last", btd, func(c []byte) ([]byte, error) { return SetField(c, "review", "with.max-turns", "10") },
			[]string{"OK\n  comment:", "OK\n          max-turns: 10\n  comment:"},
		},
		{
			"remove an input", btd, func(c []byte) ([]byte, error) { return RemoveField(c, "review", "with.effort") },
			[]string{"          effort: high\n", ""},
		},
		{
			"a new name goes first", btd, func(c []byte) ([]byte, error) { return SetField(c, "build", "name", "Build it") },
			[]string{"  build:\n    runs-on", "  build:\n    name: Build it\n    runs-on"},
		},
		{
			"set a workflow node's input", btd, func(c []byte) ([]byte, error) { return SetField(c, "deploy", "with.environment", "staging") },
			[]string{"environment: production", "environment: staging"},
		},
		{
			"set fail-if", btd, func(c []byte) ([]byte, error) { return SetFailIf(c, "review", "outputs.verdict != 'pass'") },
			[]string{"fail-if: outputs.verdict == 'fail'", "fail-if: outputs.verdict != 'pass'"},
		},
		{
			"remove fail-if", btd, func(c []byte) ([]byte, error) { return SetFailIf(c, "review", "") },
			[]string{"          fail-if: outputs.verdict == 'fail'\n", ""},
		},
		{
			"needs keep their flow style", btd, func(c []byte) ([]byte, error) { return SetNeeds(c, "review", []string{"test"}) },
			[]string{"needs: [test, lint]", "needs: [test]"},
		},
		{
			"one need becomes two", btd, func(c []byte) ([]byte, error) { return SetNeeds(c, "lint", []string{"build", "test"}) },
			[]string{"  lint:\n    needs: build", "  lint:\n    needs: [build, test]"},
		},
		{
			"remove needs", btd, func(c []byte) ([]byte, error) { return SetNeeds(c, "approve", nil) },
			[]string{"  approve:\n    needs: review\n", "  approve:\n"},
		},
		{
			"new needs follow the name", twoJobs, func(c []byte) ([]byte, error) { return SetNeeds(c, "b", []string{"a"}) },
			[]string{"    name: B\n", "    name: B\n    needs: a\n"},
		},
		{
			"set if", btd, func(c []byte) ([]byte, error) { return SetIf(c, "approve", "needs.review.outputs.verdict == 'pass'") },
			[]string{"  approve:\n    needs: review\n", "  approve:\n    needs: review\n    if: needs.review.outputs.verdict == 'pass'\n"},
		},
		{
			"remove if", btd, func(c []byte) ([]byte, error) { return SetIf(c, "comment", "") },
			[]string{"    if: failure() # runs when review failed\n", ""},
		},
		{"add a node", btd, func(c []byte) ([]byte, error) {
			return AddNode(c, NewNode{ID: "notify", Needs: []string{"deploy"}, Uses: "anorak/tool@v1", With: []Input{{"tool", "comment_on_pull_request"}, {"body", "Deployed"}, {"runs-as", "starter"}}})
		}, []string{"      environment: production\n", "      environment: production\n  notify:\n    needs: deploy\n    runs-on: anorak\n    steps:\n      - uses: anorak/tool@v1\n        with:\n          tool: comment_on_pull_request\n          body: Deployed\n          runs-as: starter\n"}},
		{"add a job", btd, func(c []byte) ([]byte, error) {
			return AddNode(c, NewNode{ID: "docs", Needs: []string{"build", "test"}, RunsOn: "pmox-runner", Steps: []NewStep{
				{Name: "Docs", Run: "make docs\nmake site\n"}, {Uses: "actions/upload-artifact@v4", With: []Input{{"name", "site"}}},
			}})
		}, []string{"      environment: production\n", "      environment: production\n  docs:\n    needs: [build, test]\n    runs-on: pmox-runner\n    steps:\n      - name: Docs\n        run: |\n          make docs\n          make site\n      - uses: actions/upload-artifact@v4\n        with:\n          name: site\n"}},
		{"add a workflow node", btd, func(c []byte) ([]byte, error) {
			return AddNode(c, NewNode{ID: "redeploy", Needs: []string{"approve"}, Uses: "./pipelines/deploy.yaml", With: []Input{{"environment", "staging"}}})
		}, []string{"      environment: production\n", "      environment: production\n  redeploy:\n    needs: approve\n    uses: ./pipelines/deploy.yaml\n    with:\n      environment: staging\n"}},
		{
			"remove a node", btd, func(c []byte) ([]byte, error) { return RemoveNode(c, "lint") },
			[]string{lint, "", "needs: [test, lint]", "needs: [test]"},
		},
		{
			"rename a node", btd, func(c []byte) ([]byte, error) { return RenameNode(c, "test", "unit") },
			[]string{"  test:\n", "  unit:\n", "needs: [test, lint]", "needs: [unit, lint]", "needs.test.outputs.coverage", "needs.unit.outputs.coverage"},
		},
		{
			"rename keeps an output of the same name", "dev-flow.yaml", func(c []byte) ([]byte, error) { return RenameNode(c, "plan", "planning") },
			[]string{"  plan:\n", "  planning:\n", "  plan-review:\n    needs: plan\n", "  plan-review:\n    needs: planning\n", "${{ needs.plan.outputs.plan }}", "${{ needs.planning.outputs.plan }}"},
		},
		{
			"add a step", btd, func(c []byte) ([]byte, error) {
				return AddStep(c, "build", 2, NewStep{Name: "Vet", Run: "go vet ./..."})
			},
			[]string{"      - name: Build\n", "      - name: Vet\n        run: go vet ./...\n      - name: Build\n"},
		},
		{
			"move a step", btd, func(c []byte) ([]byte, error) { return MoveStep(c, "build", 2, 0) },
			[]string{buildSteps, "      - name: Build\n        run: make build\n      - name: Check out\n        uses: actions/checkout@v4\n      - name: Set up Go\n        uses: actions/setup-go@v5\n  test:"},
		},
		{
			"remove a step", btd, func(c []byte) ([]byte, error) { return RemoveStep(c, "build", 1) },
			[]string{"      - name: Set up Go\n        uses: actions/setup-go@v5\n", ""},
		},
		{
			"disable a step", btd, func(c []byte) ([]byte, error) { return DisableStep(c, "build", 2, true) },
			[]string{"        run: make build\n", "        run: make build\n        if: false\n"},
		},
	}, false)
}

func TestEditComments(t *testing.T) {
	const f = "edit/comments.yaml"
	runEditCases(t, []editCase{
		{
			"set a value before a comment", f, func(c []byte) ([]byte, error) { return SetField(c, "build", "runs-on", "big") },
			[]string{"runs-on: pmox-runner   # the big runner", "runs-on: big   # the big runner"},
		},
		{
			"a folded input becomes literal", f, func(c []byte) ([]byte, error) { return SetField(c, "review", "with.prompt", "Review the diff.\n") },
			[]string{"          prompt: >\n            Review ${{ needs.build.result }} and the diff.\n", "          prompt: |\n            Review the diff.\n"},
		},
		{"extend a block input", f, func(c []byte) ([]byte, error) {
			return SetField(c, "review", "with.outputs", "verdict: pass | fail\nnotes: text\n")
		}, []string{"            verdict: pass | fail\n", "            verdict: pass | fail\n            notes: text\n"}},
		{
			"needs keep their block style", f, func(c []byte) ([]byte, error) { return SetNeeds(c, "ship", []string{"review"}) },
			[]string{"      - build\n      - review\n", "      - review\n"},
		},
		{
			"remove if", f, func(c []byte) ([]byte, error) { return SetIf(c, "ship", "") },
			[]string{"    if: needs.review.outputs.verdict == 'pass'\n", ""},
		},
		{
			"rename everywhere", f, func(c []byte) ([]byte, error) { return RenameNode(c, "build", "compile") },
			[]string{"  build:\n", "  compile:\n", "needs: [build]", "needs: [compile]", "${{ needs.build.result }}", "${{ needs.compile.result }}", "      - build\n", "      - compile\n"},
		},
		{
			"remove the last node and its blank line", f, func(c []byte) ([]byte, error) { return RemoveNode(c, "ship") },
			[]string{"\n  # ships it\n  ship:\n    needs:\n      - build\n      - review\n    if: needs.review.outputs.verdict == 'pass'\n    runs-on: pmox-runner\n    steps:\n      - run: ./ship.sh\n", ""},
		},
		{"a new node keeps the blank line between jobs", f, func(c []byte) ([]byte, error) {
			return AddNode(c, NewNode{ID: "notify", Needs: []string{"ship"}, RunsOn: "pmox-runner", Steps: []NewStep{{Run: "./notify.sh"}}})
		}, []string{"      - run: ./ship.sh\n", "      - run: ./ship.sh\n\n  notify:\n    needs: ship\n    runs-on: pmox-runner\n    steps:\n      - run: ./notify.sh\n"}},
		{
			"a step moves with its comments", f, func(c []byte) ([]byte, error) { return MoveStep(c, "build", 1, 0) },
			[]string{
				"    steps:\n      # check out first\n      - uses: actions/checkout@v4\n\n      - name: Build\n        run: |\n          make build\n          make dist\n        # dist is optional\n\n  review:",
				"    steps:\n      - name: Build\n        run: |\n          make build\n          make dist\n        # dist is optional\n      # check out first\n      - uses: actions/checkout@v4\n\n  review:",
			},
		},
		{
			"a first step takes its comment along", f, func(c []byte) ([]byte, error) { return RemoveStep(c, "build", 0) },
			[]string{"      # check out first\n      - uses: actions/checkout@v4\n", ""},
		},
		{
			"disable a one-line step", f, func(c []byte) ([]byte, error) { return DisableStep(c, "build", 0, true) },
			[]string{"      - uses: actions/checkout@v4\n", "      - uses: actions/checkout@v4\n        if: false\n"},
		},
	}, true)
}

func TestEditNoFinalNewline(t *testing.T) {
	const f = "jobs:\n  a:\n    runs-on: x\n    steps:\n      - run: a\n      - run: b"
	runEditCases(t, []editCase{
		{
			"move the last step", f, func(c []byte) ([]byte, error) { return MoveStep(c, "a", 1, 0) },
			[]string{"      - run: a\n      - run: b", "      - run: b\n      - run: a"},
		},
		{
			"move a step last", f, func(c []byte) ([]byte, error) { return MoveStep(c, "a", 0, 1) },
			[]string{"      - run: a\n      - run: b", "      - run: b\n      - run: a"},
		},
		{
			"add a last step", f, func(c []byte) ([]byte, error) { return AddStep(c, "a", 2, NewStep{Run: "c"}) },
			[]string{"      - run: b", "      - run: b\n      - run: c"},
		},
		{
			"remove the last step", f, func(c []byte) ([]byte, error) { return RemoveStep(c, "a", 1) },
			[]string{"\n      - run: b", ""},
		},
	}, true)
}

func TestEditLayouts(t *testing.T) {
	runEditCases(t, []editCase{
		{
			"a key next to a merge", "edit/layouts.yaml", func(c []byte) ([]byte, error) { return SetField(c, "build", "timeout-minutes", "5") },
			[]string{"    <<: *defaults\n    steps:", "    <<: *defaults\n    timeout-minutes: 5\n    steps:"},
		},
		{
			"a flow list is rewritten whole", "edit/layouts.yaml", func(c []byte) ([]byte, error) { return SetNeeds(c, "test", []string{"build", "keep"}) },
			[]string{"needs: [build]", "needs: [build, keep]"},
		},
	}, false)
}

func TestDisableStepRoundTrip(t *testing.T) {
	src := []byte("jobs:\n  a:\n    runs-on: x\n    steps:\n      - run: a\n        if: success()\n      - run: b\n")
	off, err := DisableStep(src, "a", 0, true)
	require.NoError(t, err)
	assert.Contains(t, string(off), "        if: false && (success())\n")
	g, _ := ParseGraph("pipelines/x.yaml", off)
	assert.True(t, g.Nodes[0].Steps[0].Disabled())
	assert.False(t, g.Nodes[0].Steps[1].Disabled())
	on, err := DisableStep(off, "a", 0, false)
	require.NoError(t, err)
	assert.Equal(t, string(src), string(on))

	off, err = DisableStep(src, "a", 1, true)
	require.NoError(t, err)
	on, err = DisableStep(off, "a", 1, false)
	require.NoError(t, err)
	assert.Equal(t, string(src), string(on))
	same, err := DisableStep(src, "a", 1, false)
	require.NoError(t, err)
	assert.Equal(t, string(src), string(same), "an enabled step stays as it is")
}

func TestEditRefusals(t *testing.T) {
	layouts, err := os.ReadFile("testdata/edit/layouts.yaml")
	require.NoError(t, err)
	_, btd := readMockup(t, "build-test-deploy.yaml")
	for _, c := range []struct {
		name    string
		content []byte
		edit    func([]byte) ([]byte, error)
		want    string
	}{
		{
			"merged key", layouts, func(c []byte) ([]byte, error) { return RemoveField(c, "build", "runs-on") },
			"jobs.build.runs-on merges keys from an alias (<<), which could bring the key back; edit this part in YAML",
		},
		{
			"anchored value", layouts, func(c []byte) ([]byte, error) { return SetField(c, "test", "runs-on", "x") },
			"jobs.test.runs-on is anchored (&label), so its aliases would change too; edit this part in YAML",
		},
		{
			"alias", layouts, func(c []byte) ([]byte, error) { return SetField(c, "lint", "runs-on", "x") },
			"jobs.lint.runs-on comes from an alias (*label); edit this part in YAML",
		},
		{
			"flow list", layouts, func(c []byte) ([]byte, error) { return AddStep(c, "lint", 0, NewStep{Run: "x"}) },
			"jobs.lint.steps is written in flow style ({…} or […]); edit this part in YAML",
		},
		{
			"flow mapping", layouts, func(c []byte) ([]byte, error) { return DisableStep(c, "build", 3, true) },
			"jobs.build.steps[3].if is written in flow style ({…} or […]); edit this part in YAML",
		},
		{
			"tag", []byte("jobs:\n  a:\n    runs-on: !!str x\n    steps:\n      - run: a\n"), func(c []byte) ([]byte, error) { return SetField(c, "a", "runs-on", "y") },
			"jobs.a.runs-on has a YAML tag (!!str); edit this part in YAML",
		},
		{
			"kept blank lines", []byte("jobs:\n  a:\n    uses: ./b.yaml\n    with:\n      notes: |+\n        x\n\n"), func(c []byte) ([]byte, error) { return SetField(c, "a", "with.notes", "y") },
			"jobs.a.with.notes keeps its trailing blank lines (|+); edit this part in YAML",
		},
		{
			"escaped id", []byte("jobs:\n  a:\n    runs-on: x\n    steps:\n      - run: a\n  b:\n    needs: a\n    if: \"needs.\\x61.result == 'success'\"\n    runs-on: x\n    steps:\n      - run: b\n"),
			func(c []byte) ([]byte, error) { return RenameNode(c, "a", "c") },
			"jobs.a reads a in a way the editor can't rewrite at line 8; edit this part in YAML",
		},
		{
			"computed key", []byte("jobs:\n  a:\n    runs-on: x\n    steps: [{run: a}]\n  b:\n    needs: a\n    runs-on: x\n    steps:\n      - run: echo ${{ needs[inputs.job].result }}\n"),
			func(c []byte) ([]byte, error) { return RemoveNode(c, "a") },
			"jobs.a may be read by a computed key at line 9; edit this part in YAML",
		},
		{
			"read through an alias", []byte("x-cond: &c needs.a.result == 'success'\njobs:\n  a:\n    runs-on: x\n    steps: [{run: a}]\n  b:\n    needs: a\n    if: *c\n    runs-on: x\n    steps: [{run: b}]\n"),
			func(c []byte) ([]byte, error) { return RenameNode(c, "a", "z") },
			"jobs.a is read through an alias (*c) at line 8; edit this part in YAML",
		},
		{
			"need inherited through a merge", []byte("x-d: &d\n  needs: a\n  runs-on: x\njobs:\n  a:\n    runs-on: x\n    steps: [{run: a}]\n  b:\n    <<: *d\n    steps: [{run: b}]\n"),
			func(c []byte) ([]byte, error) { return RemoveNode(c, "a") },
			"jobs.a is needed by b through a merge (<<) or an alias; edit this part in YAML",
		},
		{
			"needs through an alias", []byte("x-n: &n [a]\njobs:\n  a:\n    runs-on: x\n    steps: [{run: a}]\n  b:\n    needs: *n\n    runs-on: x\n    steps: [{run: b}]\n"),
			func(c []byte) ([]byte, error) { return RenameNode(c, "a", "z") },
			"jobs.a is needed by b through a merge (<<) or an alias; edit this part in YAML",
		},
		{
			"output read through a merge", []byte("x-call: &call\n  outputs:\n    url: {value: '${{ jobs.a.outputs.url }}'}\non:\n  workflow_call:\n    <<: *call\njobs:\n  a:\n    runs-on: x\n    steps: [{run: a}]\n"),
			func(c []byte) ([]byte, error) { return RemoveNode(c, "a") },
			"jobs.a is read by workflow_call outputs written through an alias or a merge; edit this part in YAML",
		},
		{
			"output read through an alias", []byte("x-on: &on\n  workflow_call:\n    outputs:\n      url: {value: '${{ jobs.a.outputs.url }}'}\non: *on\njobs:\n  a:\n    runs-on: x\n    steps: [{run: a}]\n"),
			func(c []byte) ([]byte, error) { return RenameNode(c, "a", "z") },
			"jobs.a is read by workflow_call outputs written through an alias or a merge; edit this part in YAML",
		},
		{
			"reordered needs with comments", []byte("jobs:\n  a:\n    runs-on: x\n    steps: [{run: a}]\n  b:\n    runs-on: x\n    steps: [{run: b}]\n  c:\n    needs:\n      - a # first\n      - b\n    runs-on: x\n    steps: [{run: c}]\n"),
			func(c []byte) ([]byte, error) { return SetNeeds(c, "c", []string{"b", "a"}) },
			"jobs.c.needs has comments between its items, which a reordered list can't keep; edit this part in YAML",
		},
		{
			"node still read", btd, func(c []byte) ([]byte, error) { return RemoveNode(c, "test") },
			"test is still read at line 47 (needs.test or jobs.test); change that first",
		},
		{
			"fail-if on an approval", btd, func(c []byte) ([]byte, error) { return SetFailIf(c, "approve", "x") },
			"approval nodes have no fail-if; only agent and prompt nodes do",
		},
		{
			"steps of a node", btd, func(c []byte) ([]byte, error) { return AddStep(c, "review", 0, NewStep{Run: "x"}) },
			"review runs one node step; edit its inputs instead",
		},
		{
			"own function", btd, func(c []byte) ([]byte, error) { return SetField(c, "review", "needs", "x") },
			"needs has its own function: SetNeeds",
		},
		{
			"taken id", btd, func(c []byte) ([]byte, error) { return RenameNode(c, "test", "lint") },
			"a node lint already exists",
		},
		{
			"bad id", btd, func(c []byte) ([]byte, error) {
				return AddNode(c, NewNode{ID: "1x", RunsOn: "x", Steps: []NewStep{{Run: "x"}}})
			},
			`"1x" isn't a valid node id: letters, digits, - and _, starting with a letter or _`,
		},
		{
			"unknown node", btd, func(c []byte) ([]byte, error) { return SetIf(c, "nope", "x") },
			`no node "nope"`,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := c.edit(c.content)
			assert.Nil(t, got)
			assert.EqualError(t, err, c.want)
		})
	}
}

func TestEditShapes(t *testing.T) {
	const indentless = "jobs:\n  a:\n    runs-on: x\n    steps:\n    - run: a\n"
	const needsList = "jobs:\n  a:\n    runs-on: x\n    steps: [{run: a}]\n  b:\n    runs-on: x\n    steps: [{run: b}]\n  c:\n    needs:\n      - a # first\n      # then\n      - b\n    runs-on: x\n    steps: [{run: c}]\n"
	const kept = "jobs:\n  a:\n    runs-on: x\n    steps:\n      - run: |+\n          kept\n\n      - run: b\n"
	runEditCases(t, []editCase{
		{"a node in empty jobs", "on: push\njobs:\n", func(c []byte) ([]byte, error) {
			return AddNode(c, NewNode{ID: "a", RunsOn: "x", Steps: []NewStep{{Run: "a"}}})
		}, []string{"jobs:\n", "jobs:\n  a:\n    runs-on: x\n    steps:\n      - run: a\n"}},
		{
			"a first step", "jobs:\n  a:\n    uses: ./b.yaml\n  c:\n    runs-on: x\n", func(c []byte) ([]byte, error) { return AddStep(c, "c", 0, NewStep{Run: "c"}) },
			[]string{"    runs-on: x\n", "    runs-on: x\n    steps:\n      - run: c\n"},
		},
		{"an indentless file keeps its style", indentless, func(c []byte) ([]byte, error) {
			return AddNode(c, NewNode{ID: "b", RunsOn: "x", Steps: []NewStep{{Run: "b"}}})
		}, []string{"    - run: a\n", "    - run: a\n  b:\n    runs-on: x\n    steps:\n    - run: b\n"}},
		{
			"an indentless step", indentless, func(c []byte) ([]byte, error) { return AddStep(c, "a", 1, NewStep{Run: "b"}) },
			[]string{"    - run: a\n", "    - run: a\n    - run: b\n"},
		},
		{
			"a dropped need keeps the comments", needsList, func(c []byte) ([]byte, error) { return SetNeeds(c, "c", []string{"b"}) },
			[]string{"      - a # first\n", ""},
		},
		{
			"an added need goes last", strings.Replace(needsList, "      # then\n      - b\n", "", 1), func(c []byte) ([]byte, error) { return SetNeeds(c, "c", []string{"a", "b"}) },
			[]string{"      - a # first\n", "      - a # first\n      - b\n"},
		},
		{
			"a kept blank line moves with its step", kept, func(c []byte) ([]byte, error) { return MoveStep(c, "a", 0, 1) },
			[]string{"      - run: |+\n          kept\n\n      - run: b\n", "      - run: b\n      - run: |+\n          kept\n\n"},
		},
		{
			"remove matches needs without case", "jobs:\n  a:\n    runs-on: x\n    steps: [{run: a}]\n  b:\n    needs: [A, c]\n    runs-on: x\n    steps: [{run: b}]\n  c:\n    needs: a\n    runs-on: x\n    steps: [{run: c}]\n",
			func(c []byte) ([]byte, error) { return RemoveNode(c, "a") },
			[]string{"  a:\n    runs-on: x\n    steps: [{run: a}]\n", "", "needs: [A, c]", "needs: [c]", "  c:\n    needs: a\n", "  c:\n"},
		},
		{
			"rename matches ids without case and leaves literals", "jobs:\n  a:\n    runs-on: x\n    steps: [{run: a}]\n  b:\n    needs: A\n    if: needs.A.result == 'a'\n    runs-on: x\n    steps: [{run: b}]\n",
			func(c []byte) ([]byte, error) { return RenameNode(c, "a", "c") },
			[]string{"  a:\n", "  c:\n", "needs: A\n", "needs: c\n", "needs.A.result == 'a'", "needs.c.result == 'a'"},
		},
	}, false)
}

func TestEditScalarTypes(t *testing.T) {
	for value, want := range map[string]string{
		"10": "10", "true": "true", "it's": "it's", "1.5": "'1.5'", "null": "'null'", "~": "'~'", "": "''",
		"a: b": "'a: b'", "#x": "'#x'", " pad": "' pad'",
	} {
		got, err := SetField([]byte(twoJobs), "a", "timeout-minutes", value)
		require.NoError(t, err, value)
		assert.Contains(t, string(got), "    timeout-minutes: "+want+"\n", value)
	}
}

func TestDisableWrappedCondition(t *testing.T) {
	src := []byte("jobs:\n  a:\n    runs-on: x\n    steps:\n      - run: a\n        if: ${{ success() }}\n      - run: b\n        if: false\n")
	off, err := DisableStep(src, "a", 0, true)
	require.NoError(t, err)
	assert.Contains(t, string(off), "        if: ${{ false && (success()) }}\n")
	on, err := DisableStep(off, "a", 0, false)
	require.NoError(t, err)
	assert.Equal(t, string(src), string(on))

	g, _ := ParseGraph("pipelines/x.yaml", src)
	assert.True(t, g.Nodes[0].Steps[1].Disabled(), "a hand-written if: false is disabled")
	on, err = DisableStep(src, "a", 1, false)
	require.NoError(t, err)
	assert.Equal(t, strings.Replace(string(src), "        if: false\n", "", 1), string(on))
}
