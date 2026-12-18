// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEditNodePage(t *testing.T) {
	const btd = "build-test-deploy.yaml"
	runEditCases(t, []editCase{
		{
			"set a step input", btd, func(c []byte) ([]byte, error) { return SetStepField(c, "build", 1, "with.go-version", "1.25") },
			[]string{"        uses: actions/setup-go@v5\n      - name: Build", "        uses: actions/setup-go@v5\n        with:\n          go-version: '1.25'\n      - name: Build"},
		},
		{
			"rename a step", btd, func(c []byte) ([]byte, error) { return SetStepField(c, "build", 2, "name", "Build it") },
			[]string{"- name: Build\n", "- name: Build it\n"},
		},
		{
			"change a run line", btd, func(c []byte) ([]byte, error) { return SetStepField(c, "lint", 1, "run", "make lint-go") },
			[]string{"run: make lint\n", "run: make lint-go\n"},
		},
		{
			"duplicate a step with an id", btd, func(c []byte) ([]byte, error) { return DuplicateStep(c, "test", 3) },
			[]string{"tail -1)\" >> \"$GITHUB_OUTPUT\"\n", "tail -1)\" >> \"$GITHUB_OUTPUT\"\n      - name: Report coverage\n        id: report-2\n        run: echo \"coverage=$(go tool cover -func=c.out | tail -1)\" >> \"$GITHUB_OUTPUT\"\n"},
		},
		{
			"replace a node", btd, func(c []byte) ([]byte, error) {
				return ReplaceNode(c, "lint", "  lint:\n    needs: build\n    runs-on: pmox-runner\n    timeout-minutes: 45 # kept\n    steps:\n      - name: Lint\n        run: |\n          make lint\n          make vet\n")
			},
			[]string{"    runs-on: pmox-runner\n    steps:\n      - name: Check out\n        uses: actions/checkout@v4\n      - name: Lint\n        run: make lint\n", "    runs-on: pmox-runner\n    timeout-minutes: 45 # kept\n    steps:\n      - name: Lint\n        run: |\n          make lint\n          make vet\n"},
		},
	}, true)
}

func TestEditNodeSteps(t *testing.T) {
	src := "jobs:\n  a:\n    runs-on: x\n    steps:\n      # first\n      - uses: o/a@v1\n        id: s\n        with:\n          one: 1\n          two: 2\n      - id: s-2\n        run: b\n"
	got, err := SetStepField([]byte(src), "a", 0, "with.one", "3")
	require.NoError(t, err)
	assert.Contains(t, string(got), "          one: 3\n")
	got, err = RemoveStepField([]byte(src), "a", 0, "with.one")
	require.NoError(t, err)
	assert.NotContains(t, string(got), "one:")
	got, err = RemoveStepField(got, "a", 0, "with.two")
	require.NoError(t, err, "the only input takes with: along")
	assert.NotContains(t, string(got), "with:")
	got, err = DuplicateStep([]byte(src), "a", 0)
	require.NoError(t, err)
	assert.Contains(t, string(got), "        run: b\n", "the copy goes below the original")
	assert.Equal(t, "jobs:\n  a:\n    runs-on: x\n    steps:\n      # first\n      - uses: o/a@v1\n        id: s\n        with:\n          one: 1\n          two: 2\n      # first\n      - uses: o/a@v1\n        id: s-3\n        with:\n          one: 1\n          two: 2\n      - id: s-2\n        run: b\n", string(got), "s-2 is taken")

	_, err = SetStepField([]byte(src), "a", 0, "run", "x")
	require.EqualError(t, err, "a step has either uses or run")
	_, err = SetStepField([]byte(src), "a", 0, "env", "x")
	require.Error(t, err)
	_, err = RemoveStepField([]byte(src), "a", 0, "uses")
	require.Error(t, err)
}

func TestEditStepCondAndKind(t *testing.T) {
	src := "jobs:\n  a:\n    runs-on: x\n    steps:\n      - name: one\n        run: |\n          make a\n          make b\n        shell: bash\n        working-directory: w\n      - uses: o/a@v1 # pinned\n        id: s\n        if: ${{ false && (github.ref == 'r') }}\n        with:\n          one: 1\n      - {run: c}\n"
	got, err := SetStepField([]byte(src), "a", 0, "if", "github.ref == 'r'")
	require.NoError(t, err)
	assert.Contains(t, string(got), "        if: github.ref == 'r'\n")
	got, err = RemoveStepField(got, "a", 0, "if")
	require.NoError(t, err)
	assert.Equal(t, src, string(got))
	_, err = SetStepField([]byte(src), "a", 1, "if", "true")
	require.ErrorIs(t, err, errStepOff, "its if: holds the switch too")
	_, err = RemoveStepField([]byte(src), "a", 1, "if")
	require.ErrorIs(t, err, errStepOff)
	g, err := ParseGraph("p.yaml", []byte(src))
	require.NoError(t, err)
	assert.Equal(t, "github.ref == 'r'", g.Nodes[0].Steps[1].Cond())

	got, err = SetStepKind([]byte(src), "a", 0, "uses", "o/b@v2")
	require.NoError(t, err)
	assert.Contains(t, string(got), "      - name: one\n        uses: o/b@v2\n      - uses: o/a@v1 # pinned\n", "shell and working-directory go with the command")
	got, err = SetStepKind([]byte(src), "a", 1, "run", "make a\nmake b")
	require.NoError(t, err)
	assert.Contains(t, string(got), "      - run: |- # pinned\n          make a\n          make b\n        id: s\n        if: ${{ false && (github.ref == 'r') }}\n      - {run: c}\n", "with: goes with the action")
	_, err = SetStepKind([]byte(src), "a", 0, "uses", " ")
	require.Error(t, err)
	_, err = SetStepKind([]byte(src), "a", 2, "uses", "o/b@v2")
	require.Error(t, err, "a flow-style step is left to YAML")
}

func TestNodeTextRoundTrip(t *testing.T) {
	_, btd := readMockup(t, "build-test-deploy.yaml")
	for _, id := range []string{"test", "review", "deploy"} {
		text, err := NodeText(btd, id)
		require.NoError(t, err)
		got, err := ReplaceNode(btd, id, text)
		require.NoError(t, err, id)
		assert.Equal(t, string(btd), string(got), id)
	}
	text, err := NodeText(btd, "test")
	require.NoError(t, err)
	assert.Contains(t, text, "    outputs: # read by later nodes\n")

	noFinalNewline := []byte("jobs:\n  a:\n    runs-on: x\n    steps: [{run: a}]")
	got, err := ReplaceNode(noFinalNewline, "a", "  a:\n    runs-on: y\n    steps: [{run: a}]\n")
	require.NoError(t, err)
	assert.Equal(t, "jobs:\n  a:\n    runs-on: y\n    steps: [{run: a}]", string(got))
}

func TestReplaceNodeRefusals(t *testing.T) {
	layouts, err := os.ReadFile("testdata/edit/layouts.yaml")
	require.NoError(t, err)
	_, btd := readMockup(t, "build-test-deploy.yaml")
	for _, c := range []struct {
		name, id, text, want string
		content              []byte
	}{
		{"renamed", "lint", "  linter:\n    runs-on: x\n    steps: [{run: a}]", `the YAML names "linter"; rename lint on the canvas instead`, btd},
		{"two nodes", "lint", "  lint:\n    runs-on: x\n  more:\n    runs-on: x", "the YAML must be this one node", btd},
		{"bad yaml", "lint", "  lint:\n    runs-on: [x", "", btd},
		{"outdented", "lint", "  lint:\n    runs-on: x\n    steps:\n    - run: |\n x", "", btd},
		{"anchor", "lint", "  lint:\n    runs-on: &r x\n    steps: [{run: a}]", "jobs.lint would hold an anchor or alias; edit this part in YAML", btd},
		{"anchored node", "test", "  test:\n    runs-on: x", "jobs.test holds an anchor, which other parts of the file may read; edit this part in YAML", layouts},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := ReplaceNode(c.content, c.id, c.text)
			require.Error(t, err)
			if c.want != "" {
				assert.EqualError(t, err, c.want)
			}
		})
	}
}
