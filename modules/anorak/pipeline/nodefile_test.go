// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNodeFileExamples(t *testing.T) {
	for name, kind := range map[string]Kind{"security-review": KindAgent, "release-notes": KindPrompt, "comment-findings": KindTool, "post-to-slack": KindTool} {
		p := "nodes/" + name + ".yaml"
		content, err := readTestdata(p)
		require.NoError(t, err)
		nf, err := ParseNodeFile(p, content)
		require.NoError(t, err)
		assert.Equal(t, kind, nf.Kind, name)
		assert.Equal(t, name, nf.Name)
		errs, warns := nf.Validate(Options{})
		assert.Empty(t, errs, name)
		assert.Empty(t, warns, name)
	}

	g := parseMockup(t, "own-nodes.yaml")
	errs, warns := g.Validate(Options{Read: readTestdata})
	assert.Empty(t, errs)
	assert.Empty(t, warns)
	g.ResolveNodeFiles(readTestdata)
	runKinds, engines := map[string]Kind{}, map[string]string{}
	for _, n := range g.Nodes {
		runKinds[n.ID], engines[n.ID] = n.RunKind(), n.Engine
	}
	assert.Equal(t, map[string]Kind{"security": KindAgent, "notes": KindPrompt, "comment": KindTool, "slack": KindTool, "thread": KindTool}, runKinds)
	assert.Equal(t, map[string]string{"security": "claude", "notes": "claude", "comment": "", "slack": "", "thread": ""}, engines)

	noServer := func(p string) ([]byte, error) {
		if p == "mcp/slack.yaml" {
			return nil, os.ErrNotExist
		}
		return readTestdata(p)
	}
	errs, _ = g.Validate(Options{Read: noServer})
	assert.True(t, hasFinding(errs, "jobs.slack.steps[0].uses", "slack.post_message needs the server file mcp/slack.yaml, which doesn't exist"), "%v", errs)
}

func TestNodeFileRules(t *testing.T) {
	const runs = "runs:\n  using: anorak/prompt@v1\n  with:\n    engine: claude\n    prompt: hi ${{ inputs.a }}\n"
	const input = "inputs:\n  a: {type: string}\n"
	cases := []struct {
		name, path, src, field, msg string
		warning                     bool
	}{
		{name: "nested", path: "nodes/team/a.yaml", src: input + runs, msg: "sit directly in nodes/"},
		{name: "unknown key", src: "colour: red\n" + input + runs, field: "colour", msg: "isn't a node file key"},
		{name: "no runs", src: input, field: "runs", msg: "is required"},
		{name: "no using", src: input + "runs:\n  with: {prompt: hi}\n", field: "runs.using", msg: "is required"},
		{name: "unknown runs key", src: input + runs + "  steps: []\n", field: "runs.steps", msg: "isn't a runs key"},
		{name: "approval", src: "runs:\n  using: anorak/approval@v1\n  with: {approvers: tj}\n", field: "runs.using", msg: "approval nodes can't be node files"},
		{name: "unknown node", src: "runs:\n  using: anorak/agent@v2\n", field: "runs.using", msg: `unknown node "anorak/agent@v2"`},
		{name: "unknown kind field", src: input + runs + "    colour: red\n", field: "runs.with.colour", msg: "isn't an input of anorak/prompt@v1"},
		{name: "kind field required", src: input + "runs:\n  using: anorak/prompt@v1\n  with: {engine: claude}\n", field: "runs.with.prompt", msg: "is required"},
		{name: "kind field value", src: input + runs + "    timeout: 1h\n", field: "runs.with.timeout", msg: "can be at most 15m"},
		{name: "run as in the file", src: input + runs + "    when-no-starter: tj\n", field: "runs.with.when-no-starter", msg: "set it on the step"},
		{name: "secrets in the file", src: "runs:\n  using: anorak/agent@v1\n  with: {engine: claude, prompt: hi, secrets: TOKEN}\n", field: "runs.with.secrets", msg: "node files can't read secrets"},
		{name: "tool from an input", src: "inputs:\n  t: {type: string}\nruns:\n  using: anorak/tool@v1\n  with: {tool: '${{ inputs.t }}'}\n", field: "runs.with.tool", msg: "must be written out"},
		{name: "bad input name", src: "inputs:\n  9a: {type: string}\n" + runs, field: "inputs.9a", msg: "an input name has letters"},
		{name: "reserved input", src: "inputs:\n  when-no-starter: {type: string}\n" + runs, field: "inputs.when-no-starter", msg: "is set on the step"},
		{name: "unknown type", src: "inputs:\n  a: {type: int}\n" + runs, field: "inputs.a.type", msg: `"int" isn't one of`},
		{name: "choice without options", src: "inputs:\n  a: {type: choice}\n" + runs, field: "inputs.a.options", msg: "needs options"},
		{name: "options on a string", src: "inputs:\n  a: {type: string, options: [x]}\n" + runs, field: "inputs.a.options", msg: "only a choice input"},
		{name: "required with a default", src: "inputs:\n  a: {required: true, default: x}\n" + runs, field: "inputs.a.required", msg: "has no default"},
		{name: "default of the wrong type", src: "inputs:\n  a: {type: number, default: lots}\n" + runs, field: "inputs.a.default", msg: "must be a number"},
		{name: "default not an option", src: "inputs:\n  a: {type: choice, options: 'x, y', default: z}\n" + runs, field: "inputs.a.default", msg: `"z" is not one of x, y`},
		{name: "default reads an input", src: "inputs:\n  a: {default: '${{ inputs.b }}'}\n" + runs, field: "inputs.a.default", msg: "can't read other inputs"},
		{name: "default reads vars", src: "inputs:\n  a: {default: '${{ vars.X }}'}\n" + runs, field: "inputs.a.default", msg: "reads vars"},
		{name: "unknown input key", src: "inputs:\n  a: {kind: x}\n" + runs, field: "inputs.a.kind", msg: "isn't an input key"},
		{name: "undeclared input", src: runs, field: "runs.with.prompt", msg: "reads inputs.a, which isn't declared"},
		{name: "computed input", src: input + "runs:\n  using: anorak/prompt@v1\n  with: {engine: claude, prompt: '${{ inputs[github.ref] }} ${{ inputs.a }}'}\n", field: "runs.with.prompt", msg: "computed key"},
		{name: "needs", src: input + runs + "    model: ${{ needs.a.outputs.m }}\n", field: "runs.with.model", msg: "reads needs"},
		{name: "secrets context", src: input + runs + "    model: ${{ secrets.M }}\n", field: "runs.with.model", msg: "reads secrets"},
		{name: "outputs outside fail-if", src: input + runs + "    model: ${{ outputs.m }}\n", field: "runs.with.model", msg: "reads outputs"},
		{name: "fail-if output not returned", src: input + runs + "    outputs: 'v: text'\n    fail-if: outputs.w == 'x'\n", field: "runs.with.fail-if", msg: "doesn't return w"},
		{name: "fail-if quoted boolean", src: input + runs + "    outputs: 'ok: boolean'\n    fail-if: outputs.ok != 'true'\n", field: "runs.with.fail-if", msg: "outputs.ok is a boolean"},
		{name: "fail-if reads vars", src: input + runs + "    outputs: 'v: text'\n    fail-if: outputs.v == vars.x\n", field: "runs.with.fail-if", msg: "reads vars"},
		{name: "unused input", src: "inputs:\n  a: {}\n  b: {}\n" + runs, field: "inputs.b", msg: "isn't read by runs.with", warning: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := c.path
			if p == "" {
				p = "nodes/n.yaml"
			}
			nf, err := ParseNodeFile(p, []byte(c.src))
			require.NoError(t, err)
			errs, warns := nf.Validate(Options{})
			got := errs
			if c.warning {
				got = warns
			}
			assert.True(t, hasFinding(got, c.field, c.msg), "want %s: %s, got errs %v warns %v", c.field, c.msg, errs, warns)
		})
	}

	nf, err := ParseNodeFile("nodes/n.yaml", []byte(input+runs+"    outputs: 'v: text'\n    fail-if: ${{ outputs.v == inputs.a }}\n"))
	require.NoError(t, err)
	errs, _ := nf.Validate(Options{})
	assert.Empty(t, errs, "a fail-if reads the node's outputs and inputs")
	_, err = ParseNodeFile("nodes/n.yaml", []byte("[a]"))
	require.Error(t, err)
}

func hasFinding(fs []Finding, field, msg string) bool {
	for _, f := range fs {
		if f.Field == field && strings.Contains(f.Message, msg) {
			return true
		}
	}
	return false
}

func TestNodeFileSteps(t *testing.T) {
	files := map[string]string{
		"nodes/notes.yaml":  "inputs:\n  changes: {type: text, required: true}\n  n: {type: number, default: '1'}\nruns:\n  using: anorak/prompt@v1\n  with:\n    engine: claude\n    prompt: ${{ inputs.changes }} ${{ inputs.n }}\n    outputs: 'notes: text'\n",
		"nodes/broken.yaml": "runs:\n  using: anorak/prompt@v1\n",
	}
	read := func(p string) ([]byte, error) {
		if s, ok := files[p]; ok {
			return []byte(s), nil
		}
		return nil, os.ErrNotExist
	}
	step := func(uses, with string) string {
		return "  a:\n    runs-on: anorak\n    steps:\n      - uses: " + uses + "\n        with: " + with + "\n"
	}
	cases := []struct{ name, src, field, msg string }{
		{name: "missing file", src: step("./nodes/gone.yaml", "{}"), field: "jobs.a.steps[0].uses", msg: "nodes/gone.yaml doesn't exist"},
		{name: "nested file", src: step("./nodes/x/y.yaml", "{}"), field: "jobs.a.steps[0].uses", msg: "sit directly in nodes/"},
		{name: "broken file", src: step("./nodes/broken.yaml", "{}"), field: "jobs.a.steps[0].uses", msg: "nodes/broken.yaml has problems: runs.with.engine is required (and 1 more)"},
		{name: "required input", src: step("./nodes/notes.yaml", "{n: '2'}"), field: "jobs.a.steps[0].with.changes", msg: "is required by nodes/notes.yaml"},
		{name: "unknown input", src: step("./nodes/notes.yaml", "{changes: x, engine: codex}"), field: "jobs.a.steps[0].with.engine", msg: "isn't an input of nodes/notes.yaml"},
		{name: "input type", src: step("./nodes/notes.yaml", "{changes: x, n: many}"), field: "jobs.a.steps[0].with.n", msg: "must be a number"},
		{name: "when-no-starter from an expression", src: step("./nodes/notes.yaml", "{changes: x, when-no-starter: '${{ github.actor }}'}"), field: "jobs.a.steps[0].with.when-no-starter", msg: "must name a person"},
		{name: "output not returned", src: step("./nodes/notes.yaml", "{changes: x}") + "  b:\n    needs: a\n    if: needs.a.outputs.colour == 'red'\n    runs-on: pmox-runner\n    steps: [{run: make}]\n", field: "jobs.b.if", msg: "a doesn't declare colour"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g, err := ParseGraph("pipelines/p.yaml", []byte("jobs:\n"+c.src))
			require.NoError(t, err)
			errs, _ := g.Validate(Options{Read: read})
			assert.True(t, hasFinding(errs, c.field, c.msg), "want %s: %s, got %v", c.field, c.msg, errs)
		})
	}
	g, err := ParseGraph("pipelines/p.yaml", []byte("jobs:\n"+step("./nodes/notes.yaml", "{changes: x, when-no-starter: tj}")))
	require.NoError(t, err)
	errs, _ := g.Validate(Options{Read: read})
	assert.Empty(t, errs)
}

func TestNodeFileMergeInputs(t *testing.T) {
	nf, err := ParseNodeFile("nodes/n.yaml", []byte("inputs:\n  pr: {type: number, default: '${{ github.pr }}'}\n  level: {type: choice, options: [low, high], default: high}\n  note: {default: hello}\n  changes: {type: text, required: true}\n  flag: {type: boolean}\nruns: {using: anorak/prompt@v1}\n"))
	require.NoError(t, err)
	eval := func(s string) (string, error) {
		if s == "${{ github.pr }}" {
			return "7", nil
		}
		return s, nil
	}
	got, err := nf.MergeInputs(map[string]string{"changes": "fixed it", "note": ""}, eval)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"pr": "7", "level": "high", "note": "", "changes": "fixed it", "flag": ""}, got, "a step's empty value replaces the default; an absent optional input is empty")

	for _, c := range []struct {
		step map[string]string
		msg  string
	}{
		{map[string]string{"changes": ""}, "with.changes is required by nodes/n.yaml"},
		{map[string]string{"changes": "x", "pr": "abc"}, "with.pr must be a number (nodes/n.yaml)"},
		{map[string]string{"changes": "x", "level": "mid"}, `with.level "mid" is not one of low, high (nodes/n.yaml)`},
		{map[string]string{"changes": "x", "flag": "yes"}, "with.flag must be true or false (nodes/n.yaml)"},
		{map[string]string{"changes": "x", "engine": "c"}, "with.engine isn't an input of nodes/n.yaml"},
	} {
		_, err := nf.MergeInputs(c.step, eval)
		assert.EqualError(t, err, c.msg)
	}
	_, err = nf.MergeInputs(map[string]string{"changes": "x"}, func(string) (string, error) { return "", errors.New("no such context") })
	assert.EqualError(t, err, "nodes/n.yaml: inputs.pr.default: no such context")
}

func TestCheckResolved(t *testing.T) {
	require.NoError(t, CheckResolved(KindPrompt, map[string]string{"engine": "claude", "prompt": "x", "timeout": "10m", "fail-if": "outputs.v == 'x'", "outputs": "v: text"}))
	assert.EqualError(t, CheckResolved(KindPrompt, map[string]string{"engine": "gpt"}), `with.engine "gpt" is not one of claude, codex, opencode, gemini, antigravity`)
	assert.EqualError(t, CheckResolved(KindPrompt, map[string]string{"timeout": "1h"}), "with.timeout can be at most 15m")
	assert.EqualError(t, CheckResolved(KindAgent, map[string]string{"tools": "read_diff, delete_repo"}), `with.tools "delete_repo" is not one of `+strings.Join(NodeToolChoices(), ", "))
	assert.ErrorContains(t, CheckResolved(KindAgent, map[string]string{"tools": "post_pull_review"}), "is not one of", "hidden while pull request reviews are off")
	was := PullReviewsOn
	PullReviewsOn = func() bool { return true }
	defer func() { PullReviewsOn = was }()
	assert.NoError(t, CheckResolved(KindAgent, map[string]string{"tools": "read_diff, post_pull_review, reply_to_review_comment"}))
	assert.EqualError(t, CheckResolved(KindTool, map[string]string{"tool": "post_pull_review", "verdict": "approve"}), `with.verdict "approve" is not one of sign_off, changes_needed`)
	PullReviewsOn = was
	assert.NoError(t, CheckResolved(KindAgent, map[string]string{"tools": "read_diff, slack.post_message"}))
	assert.ErrorContains(t, CheckResolved(KindAgent, map[string]string{"tools": "slack.post.message"}), "with.tools \"slack.post.message\": the tool part")
	assert.EqualError(t, CheckResolved(KindTool, map[string]string{"tool": "comment_on_pull_request", "number": "seven"}), "with.number must be a number")
	require.NoError(t, CheckResolved(KindTool, map[string]string{"tool": "slack.post_message", "number": "seven"}), "an MCP tool's fields are its server's")
	assert.ErrorContains(t, CheckResolved(KindTool, map[string]string{"tool": "Slack.post"}), "with.tool \"Slack.post\": an MCP tool is named server.tool")
}

func TestContextRoots(t *testing.T) {
	assert.Equal(t, []string{"inputs", "github"}, contextRoots(" format('{0} {1}', inputs.a, GitHub.sha) && true "))
	assert.Equal(t, []string{"outputs"}, contextRoots("outputs.verdict == 'needs.x' || !cancelled() || 1.5 > 0"))
	assert.Equal(t, []string{"inputs", "secrets"}, contextRoots("inputs[secrets.k]"))
}

func TestBlankNodeFile(t *testing.T) {
	for _, kind := range []Kind{KindAgent, KindPrompt, KindTool} {
		content, err := BlankNodeFile("nodes/my-"+string(kind)+".yml", kind)
		require.NoError(t, err)
		nf, err := ParseNodeFile("nodes/my-"+string(kind)+".yml", content)
		require.NoError(t, err)
		assert.Equal(t, kind, nf.Kind)
		assert.Equal(t, "my-"+string(kind), nf.Title)
		errs, _ := nf.Validate(Options{})
		assert.Empty(t, errs, kind)
	}
	_, err := BlankNodeFile("nodes/a.yaml", KindApproval)
	assert.Error(t, err)
}

func TestNodeFileEdits(t *testing.T) {
	src := "name: Review\ninputs:\n  pr:\n    description: The pull request\n    type: number\n  fail-on:\n    type: choice\n    options:\n      - low\n      - high\n" +
		"runs:\n  using: anorak/agent@v1\n  with:\n    engine: claude\n    prompt: Review PR ${{ inputs.pr }}, failing on ${{ inputs.fail-on }}.\n    fail-if: outputs.verdict == inputs.fail-on\n"
	type edit func([]byte) ([]byte, error)
	chain := func(edits ...edit) edit {
		return func(c []byte) (out []byte, err error) {
			for _, e := range edits {
				if c, err = e(c); err != nil {
					return nil, err
				}
			}
			return c, nil
		}
	}
	setInput := func(id, key, value string, options ...string) edit {
		return func(c []byte) ([]byte, error) { return SetNodeFileInput(c, id, key, value, options) }
	}
	cases := []struct {
		name string
		src  string
		edit edit
		repl []string // old, new pairs that turn src into the result
	}{
		{"description goes after name", src, func(c []byte) ([]byte, error) { return SetNodeFileMeta(c, "description", "Reviews a PR") }, []string{"name: Review\n", "name: Review\ndescription: Reviews a PR\n"}},
		{"an empty name is removed", src, func(c []byte) ([]byte, error) { return SetNodeFileMeta(c, "name", "") }, []string{"name: Review\n", ""}},
		{"a field", src, func(c []byte) ([]byte, error) { return SetNodeFileField(c, "runs.with.model", "opus") }, []string{"== inputs.fail-on\n", "== inputs.fail-on\n    model: opus\n"}},
		{"a field without runs", "name: x\n", func(c []byte) ([]byte, error) { return SetNodeFileField(c, "runs.with.engine", "claude") }, []string{"name: x\n", "name: x\nruns:\n  with:\n    engine: claude\n"}},
		{"remove a field", src, func(c []byte) ([]byte, error) { return RemoveNodeFileField(c, "runs.with.engine") }, []string{"    engine: claude\n", ""}},
		{"add an input last", src, func(c []byte) ([]byte, error) { return AddNodeFileInput(c, "focus", InputText) }, []string{"      - high\n", "      - high\n  focus:\n    type: text\n"}},
		{"the first input adds inputs before runs", "name: x\nruns:\n  using: anorak/agent@v1\n", func(c []byte) ([]byte, error) { return AddNodeFileInput(c, "a", InputString) }, []string{"name: x\n", "name: x\ninputs:\n  a:\n    type: string\n"}},
		{"required drops the default", src, chain(setInput("pr", "default", "${{ github.event.pull_request.number }}"), setInput("pr", "required", "true")), []string{"    type: number\n", "    type: number\n    required: true\n"}},
		{"leaving choice drops the options", src, setInput("fail-on", "type", "string"), []string{"    type: choice\n    options:\n      - low\n      - high\n", "    type: string\n"}},
		{"options are written as a flow list", src, setInput("fail-on", "options", "", "low", "medium", "high"), []string{"    options:\n      - low\n      - high\n", "    options: [low, medium, high]\n"}},
		{"remove an input", src, func(c []byte) ([]byte, error) { return RemoveNodeFileInput(c, "pr") }, []string{"  pr:\n    description: The pull request\n    type: number\n", ""}},
		{"the last input takes inputs along", "inputs:\n  a:\n    type: string\nruns:\n  using: anorak/agent@v1\n", func(c []byte) ([]byte, error) { return RemoveNodeFileInput(c, "a") }, []string{"inputs:\n  a:\n    type: string\n", ""}},
		{"rename an input and what reads it", src, func(c []byte) ([]byte, error) { return RenameNodeFileInput(c, "fail-on", "severity") }, []string{"  fail-on:", "  severity:", "${{ inputs.fail-on }}", "${{ inputs.severity }}", "== inputs.fail-on", "== inputs.severity"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			want := c.src
			for i := 0; i < len(c.repl); i += 2 {
				require.Contains(t, want, c.repl[i])
				want = strings.Replace(want, c.repl[i], c.repl[i+1], 1)
			}
			got, err := c.edit([]byte(c.src))
			require.NoError(t, err)
			assert.Equal(t, want, string(got))
		})
	}

	_, err := AddNodeFileInput([]byte(src), "pr", InputString)
	assert.EqualError(t, err, "an input pr already exists")
	_, err = AddNodeFileInput([]byte(src), "runs-as", InputString)
	assert.EqualError(t, err, "runs-as is set on each step that uses the node, so no node file declares it")
	_, err = RenameNodeFileInput([]byte(src), "pr", "fail-on")
	assert.EqualError(t, err, "an input fail-on already exists")
	computed := strings.Replace(src, "${{ inputs.pr }}", "${{ inputs[format('{0}', 'pr')] }}", 1)
	_, err = RenameNodeFileInput([]byte(computed), "pr", "number")
	assert.EqualError(t, err, "inputs.pr may be read by a computed key at line 15; edit this part in YAML")
}
