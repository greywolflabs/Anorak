// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func allKinds() map[Kind]KindSpec {
	kinds := Kinds()
	for k, s := range kinds {
		s.Implemented = true
		kinds[k] = s
	}
	return kinds
}

// futureKinds are allKinds with the tools still to come (#408), as the mockup uses them.
func futureKinds() map[Kind]KindSpec {
	kinds := allKinds()
	for k, s := range kinds {
		s.Inputs = slices.Clone(s.Inputs)
		for i := range s.Inputs {
			if s.Inputs[i].Name == "tools" {
				s.Inputs[i].Choices = nil
			}
		}
		kinds[k] = s
	}
	return kinds
}

// comingTool is the tool set with the named tool still to come.
func comingTool(name string) []ToolSpec {
	tools := Tools()
	for i := range tools {
		tools[i].Implemented = tools[i].Name != name
	}
	return tools
}

func readTestdata(p string) ([]byte, error) {
	return os.ReadFile("testdata/" + p)
}

func TestValidateMockup(t *testing.T) {
	for _, name := range []string{"build-test-deploy.yaml", "dev-flow.yaml", "nightly-deps.yaml", "deploy.yaml"} {
		g := parseMockup(t, name)
		errs, warns := g.Validate(Options{Read: readTestdata, Kinds: futureKinds()})
		assert.Empty(t, errs, name)
		assert.Empty(t, warns, name)
	}

	errs, _ := parseMockup(t, "build-test-deploy.yaml").Validate(Options{Read: readTestdata})
	assert.Empty(t, errs, "its comment tool node runs now")
	errs, _ = parseMockup(t, "nightly-deps.yaml").Validate(Options{Read: readTestdata})
	assert.Empty(t, errs, "its prompt node runs now")
	errs, _ = parseMockup(t, "deploy.yaml").Validate(Options{Read: readTestdata})
	assert.Empty(t, errs)
}

func TestValidateRules(t *testing.T) {
	files := map[string]string{
		"pipelines/push.yaml":         "on: push\njobs: {}\n",
		"pipelines/req.yaml":          "on:\n  workflow_call:\n    inputs:\n      env: { type: string, required: true }\n      n: { type: number }\njobs: {}\n",
		"pipelines/out.yaml":          "on:\n  workflow_call:\n    outputs:\n      url: {value: x}\njobs: {}\n",
		"pipelines/sec.yaml":          "on:\n  workflow_call:\n    secrets:\n      token: {required: true}\njobs: {}\n",
		"ci/build.yaml":               "on: { workflow_call: {}, push: {} }\njobs:\n  b:\n    runs-on: pmox-runner\n    steps: [{run: make}]\n  c:\n    uses: ./ci/test.yml\n",
		"ci/test.yml":                 "on: { workflow_call: {} }\njobs:\n  t:\n    runs-on: pmox-runner\n    steps: [{run: make test}]\n",
		".gitea/workflows/agent.yaml": "on: { workflow_call: {} }\njobs:\n  r:\n    runs-on: ' Anorak '\n    steps:\n      - uses: anorak/agent@v1\n",
		".gitea/workflows/via.yaml":   "on: { workflow_call: {} }\njobs:\n  v:\n    uses: ./.gitea/workflows/agent.yaml\n",
		".gitea/workflows/pipe.yaml":  "on: { workflow_call: {} }\njobs:\n  p:\n    uses: ./pipelines/out.yaml\n",
		"java/agent.yaml":             "on: { workflow_call: {} }\njobs:\n  r:\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n        with: {engine: claude, prompt: hi}\n  t:\n    uses: ./team-a/test.yaml\n",
		"team-a/test.yaml":            "on: { workflow_call: {} }\njobs:\n  t:\n    uses: ./.gitea/workflows/lint.yml\n",
		".gitea/workflows/lint.yml":   "on: { workflow_call: {}, push: {} }\njobs:\n  l:\n    runs-on: pmox-runner\n    steps: [{run: make lint}]\n",
		"nodes/review.yaml":           "name: review\n",
		"ci/loop-a.yaml":              "on: { workflow_call: {} }\njobs:\n  l:\n    uses: ./ci/loop-b.yaml\n",
		"ci/loop-b.yaml":              "on: { workflow_call: {} }\njobs:\n  l:\n    uses: ./ci/loop-a.yaml\n",
		"pipelines/loops.yaml":        "on: { workflow_call: {} }\njobs:\n  l:\n    uses: ./ci/loop-a.yaml\n",
		"pipelines/back.yaml":         "on: { workflow_call: {} }\njobs:\n  b:\n    uses: ./pipelines/x.yaml\n",
		"mcp/slack.yaml":              "url: https://mcp.example.com/mcp\n",
		"mcp/broken.yaml":             "url: ftp://mcp.example.com\n",
	}
	for i := range MaxNestedCalls + 1 { // a call to ci/d0.yaml, then d0 calls d1 …: one call too many
		call := fmt.Sprintf("  d:\n    uses: ./ci/d%d.yaml\n", i+1)
		if i == MaxNestedCalls {
			call = "  d:\n    runs-on: pmox-runner\n    steps: [{run: make}]\n"
		}
		files[fmt.Sprintf("ci/d%d.yaml", i)] = "on: { workflow_call: {} }\njobs:\n" + call
	}
	files["ci/short.yaml"] = "on: { workflow_call: {} }\njobs:\n  s:\n    uses: ./ci/d" + strconv.Itoa(MaxNestedCalls-2) + ".yaml\n" // within the limit this way, shared with d0's longer path
	read := func(p string) ([]byte, error) {
		if s, ok := files[p]; ok {
			return []byte(s), nil
		}
		return nil, os.ErrNotExist
	}
	job := "    runs-on: pmox-runner\n    steps: [{run: make}]\n"
	var many []string
	for i := range MaxOutputs {
		many = append(many, fmt.Sprintf("o%d: text", i))
	}
	manyOutputs := strings.Join(many, `\n`) // escaped, inside a YAML double-quoted string
	approval := func(with string) string {
		return "    runs-on: anorak\n    steps:\n      - uses: anorak/approval@v1\n        with: " + with + "\n"
	}
	tool := func(with string) string {
		return "    runs-on: anorak\n    steps:\n      - uses: anorak/tool@v1\n        with: " + with + "\n"
	}

	cases := []struct {
		name, src, field, msg string
		label                 string // the finding's Label, which also needs Code no_runner
		code                  string
		warning               bool
		labels                Labels
		tools                 []ToolSpec
	}{
		{name: "unknown need", src: "  a:\n    needs: nope\n" + job, field: "jobs.a.needs", msg: `unknown job "nope"`},
		{name: "cycle", src: "  a:\n    needs: b\n" + job + "  b:\n    needs: a\n" + job, field: "jobs.a.needs", msg: "needs form a cycle"},
		{name: "anorak with two steps", src: "  a:\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n      - run: make\n", field: "jobs.a.steps", msg: "exactly one step"},
		{name: "node file step in a runner job", src: "  a:\n    runs-on: pmox-runner\n    steps:\n      - uses: ./nodes/notes.txt\n", field: "jobs.a.steps[0].uses", msg: "runs only in a runs-on: anorak job"},
		{name: "node step in a runner job", src: "  a:\n    runs-on: pmox-runner\n    steps:\n      - uses: anorak/agent@v1\n", field: "jobs.a.steps[0].uses", msg: "runs only in a runs-on: anorak job"},
		{name: "anorak with other labels", src: "  a:\n    runs-on: [anorak, linux]\n    steps:\n      - uses: anorak/approval@v1\n        with: {approvers: tj}\n", field: "jobs.a.runs-on", msg: "can't be combined"},
		{name: "unknown node", src: "  a:\n    runs-on: anorak\n    steps:\n      - uses: anorak/foo@v1\n", field: "jobs.a.steps[0].uses", msg: `unknown node "anorak/foo@v1"`},
		{name: "anorak step naming no built-in node", src: "  a:\n    runs-on: anorak\n    steps:\n      - uses: anorak/custom@v1\n", field: "jobs.a.steps[0].uses", msg: `unknown node "anorak/custom@v1"`},
		{name: "anorak workflow step", src: "  a:\n    runs-on: anorak\n    steps:\n      - uses: anorak/workflow@v1\n", field: "jobs.a.steps[0].uses", msg: `unknown node "anorak/workflow@v1"`},
		{name: "custom node that isn't YAML", src: "  a:\n    runs-on: anorak\n    steps:\n      - uses: ./nodes/readme.txt\n", field: "jobs.a.steps", msg: "exactly one step"},
		{name: "missing runs-on", src: "  a:\n    steps: [{run: make}]\n", field: "jobs.a.runs-on", msg: "is required"},
		{name: "cycle names a node on it", src: "  a:\n    needs: b\n" + job + "  b:\n    needs: c\n" + job + "  c:\n    needs: b\n" + job, field: "jobs.b.needs", msg: "cycle through b"},
		{name: "missing required input", src: "  a:\n" + approval("{timeout: 1h}"), field: "jobs.a.steps[0].with.approvers", msg: "is required"},
		{name: "unknown tool", src: "  a:\n" + tool("{tool: delete_repo}"), field: "jobs.a.steps[0].with.tool", msg: `"delete_repo" is not one of read_issue`},
		{name: "MCP tool without a server file", src: "  a:\n" + tool("{tool: jira.create_issue}"), field: "jobs.a.steps[0].with.tool", msg: "needs the server file mcp/jira.yaml, which doesn't exist"},
		{name: "MCP tool of a broken server file", src: "  a:\n" + tool("{tool: broken.x}"), field: "jobs.a.steps[0].with.tool", msg: "mcp/broken.yaml: url must be an http or https address"},
		{name: "MCP tool name", src: "  a:\n" + tool("{tool: slack.post.message}"), field: "jobs.a.steps[0].with.tool", msg: "the tool part has letters, digits"},
		{name: "MCP tool from an expression", src: "  a:\n" + tool(`{tool: "slack.${{ inputs.t }}"}`), field: "jobs.a.steps[0].with.tool", msg: "must be written out"},
		{
			name: "MCP tool in an agent node", field: "jobs.a.steps[0].with.tools", msg: "jira.create_issue needs the server file mcp/jira.yaml",
			src: "  a:\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n        with: {engine: claude, prompt: hi, tools: 'read_diff, slack.post_message, jira.create_issue'}\n",
		},
		{name: "tool from an expression", src: "  a:\n" + tool(`{tool: "${{ inputs.tool }}"}`), field: "jobs.a.steps[0].with.tool", msg: "must be written out"},
		{name: "tool field missing", src: "  a:\n" + tool("{tool: comment_on_issue, body: hi}"), field: "jobs.a.steps[0].with.number", msg: "is required by comment_on_issue"},
		{name: "unknown tool field", src: "  a:\n" + tool("{tool: read_pull_request, repo: other/x}"), field: "jobs.a.steps[0].with.repo", msg: "isn't a field of read_pull_request"},
		{name: "tool field of the wrong type", src: "  a:\n" + tool("{tool: read_issue, number: first}"), field: "jobs.a.steps[0].with.number", msg: "must be a number"},
		{name: "tool field choice", src: "  a:\n" + tool("{tool: merge_pull_request, style: octopus}"), field: "jobs.a.steps[0].with.style", msg: `"octopus" is not one of merge`},
		{name: "tool still to come", src: "  a:\n" + tool("{tool: add_label, number: 1, labels: bug}"), field: "jobs.a.steps[0].with.tool", msg: "the tool add_label isn't available yet", tools: comingTool("add_label")},
		{name: "tool output it doesn't return", src: "  a:\n" + tool("{tool: read_issue, number: 1}") + "  b:\n    needs: a\n    if: needs.a.outputs.colour == 'red'\n" + job, field: "jobs.b.if", msg: "a doesn't declare colour"},
		{name: "unknown input", src: "  a:\n" + approval("{approvers: tj, colour: red}"), field: "jobs.a.steps[0].with.colour", msg: "isn't an input of anorak/approval@v1"},
		{name: "bad choice", src: "  a:\n" + approval("{approvers: tj, then: maybe}"), field: "jobs.a.steps[0].with.then", msg: `"maybe" is not one of fail, skip`},
		{name: "bad duration", src: "  a:\n" + approval("{approvers: tj, timeout: soon}"), field: "jobs.a.steps[0].with.timeout", msg: "must be a duration"},
		{name: "wait past the limit", src: "  a:\n" + approval("{approvers: tj, timeout: 721h}"), field: "jobs.a.steps[0].with.timeout", msg: "can be at most 720h"},
		{name: "approvers from an expression", src: "  a:\n" + approval(`{approvers: "${{ inputs.who }}"}`), field: "jobs.a.steps[0].with.approvers", msg: "must name people and teams"},
		{name: "approver that names no one", src: "  a:\n" + approval(`{approvers: "tj, acme/ops/x"}`), field: "jobs.a.steps[0].with.approvers", msg: `"acme/ops/x" isn't a user name or org/team`},
		{name: "starter-may-approve from an expression", src: "  a:\n" + approval(`{approvers: tj, starter-may-approve: "${{ inputs.self }}"}`), field: "jobs.a.steps[0].with.starter-may-approve", msg: "must be written out"},
		{name: "list input given a YAML list", src: "  a:\n" + approval("{approvers: [tj, sam]}"), field: "jobs.a.steps[0].with.approvers", msg: "Actions takes only strings here"},
		{
			name: "outputs given a YAML mapping", field: "jobs.a.steps[0].with.outputs", msg: "Actions takes only strings here",
			src: "  a:\n    runs-on: anorak\n    steps:\n      - uses: anorak/prompt@v1\n        with: {engine: claude, prompt: hi, outputs: {verdict: text}}\n",
		},
		{
			name: "outputs line that isn't name: type", field: "jobs.a.steps[0].with.outputs", msg: `"just words" isn't name: type`,
			src: "  a:\n    runs-on: anorak\n    steps:\n      - uses: anorak/prompt@v1\n        with: {engine: claude, prompt: hi, outputs: \"verdict: text\\njust words\"}\n",
		},
		{
			name: "outputs line beside an expression", field: "jobs.a.steps[0].with.outputs", msg: `"just words" isn't name: type`,
			src: "  a:\n    runs-on: anorak\n    steps:\n      - uses: anorak/prompt@v1\n        with: {engine: claude, prompt: hi, outputs: \"verdict: ${{ inputs.t }}\\njust words\"}\n",
		},
		{
			name: "when-no-starter from an expression", field: "jobs.a.steps[0].with.when-no-starter", msg: "must name a person",
			src: "  a:\n    runs-on: anorak\n    steps:\n      - uses: anorak/prompt@v1\n        with: {engine: claude, prompt: hi, when-no-starter: \"${{ inputs.who }}\"}\n",
		},
		{
			name: "outputs from an expression", field: "jobs.a.steps[0].with.outputs", msg: "must name each output, not come from an expression",
			src: "  a:\n    runs-on: anorak\n    steps:\n      - uses: anorak/prompt@v1\n        with: {engine: claude, prompt: hi, outputs: \"${{ inputs.outputs }}\"}\n",
		},
		{
			name: "output declared twice", field: "jobs.a.steps[0].with.outputs", msg: "verdict is declared twice",
			src: "  a:\n    runs-on: anorak\n    steps:\n      - uses: anorak/prompt@v1\n        with: {engine: claude, prompt: hi, outputs: \"verdict: text\\nverdict: number\"}\n",
		},
		{
			name: "output of no type", field: "jobs.a.steps[0].with.outputs", msg: `verdict: "pass | fail" isn't one of text, number, boolean, list`,
			src: "  a:\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n        with: {engine: claude, prompt: hi, outputs: \"verdict: pass | fail\"}\n",
		},
		{
			name: "tool a node can't use", field: "jobs.a.steps[0].with.tools", msg: `"edit_files" is not one of list_pipelines`,
			src: "  a:\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n        with: {engine: claude, prompt: hi, outputs: 'v: text', tools: 'read_pipeline, edit_files'}\n",
		},
		{
			name: "need that isn't direct", field: "jobs.c.if", msg: "needs.a: a isn't in this job's needs",
			src: "  a:\n" + job + "  b:\n    needs: a\n" + job + "  c:\n    needs: b\n    if: needs.a.result == 'success'\n" + job,
		},
		{
			name: "undeclared output", field: "jobs.b.steps[0].with.message", msg: "needs.a.outputs.nope: a doesn't declare nope",
			src: "  a:\n    outputs: {x: '1'}\n" + job + "  b:\n    needs: a\n" + approval("{approvers: tj, message: \"${{ needs.a.outputs.nope }}\"}"),
		},
		{
			name: "fail-if on an undeclared output", field: "jobs.a.steps[0].with.fail-if", msg: "outputs.score: this node doesn't return score",
			src: "  a:\n    runs-on: anorak\n    steps:\n      - uses: anorak/prompt@v1\n        with: {engine: claude, prompt: hi, outputs: 'verdict: text', fail-if: outputs.score > 1}\n",
		},
		{
			name: "fail-if comparing a boolean with text", field: "jobs.a.steps[0].with.fail-if", msg: "outputs.passed is a boolean",
			src: "  a:\n    runs-on: anorak\n    steps:\n      - uses: anorak/prompt@v1\n        with: {engine: claude, prompt: hi, outputs: 'passed: boolean', fail-if: outputs.passed == 'false'}\n",
		},
		{
			name: "explain beside a reason that isn't text", field: "jobs.a.steps[0].with.outputs", msg: "explain returns reason as text",
			src: "  a:\n    runs-on: anorak\n    steps:\n      - uses: anorak/prompt@v1\n        with: {engine: claude, prompt: hi, outputs: 'reason: number', explain: true}\n",
		},
		{
			name: "explain's reason over the outputs limit", field: "jobs.a.steps[0].with.outputs", msg: "Returns: at most 20 values, counting the reason explain adds",
			src: "  a:\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n        with: {engine: claude, prompt: hi, explain: true, outputs: \"" + manyOutputs + "\"}\n",
		},
		{
			name: "reason without explain", field: "jobs.b.if", msg: "a doesn't declare reason",
			src: "  a:\n    runs-on: anorak\n    steps:\n      - uses: anorak/prompt@v1\n        with: {engine: claude, prompt: hi, outputs: 'passed: boolean'}\n  b:\n    needs: a\n    if: needs.a.outputs.reason != ''\n" + job,
		},
		{name: "missing callee", src: "  a:\n    uses: ./pipelines/missing.yaml\n", field: "jobs.a.uses", msg: "pipelines/missing.yaml doesn't exist"},
		{name: "callee that isn't YAML", src: "  a:\n    uses: ./scripts/x.sh\n", field: "jobs.a.uses", msg: "calls a .yaml file in this repo"},
		{name: "missing callee in another folder", src: "  a:\n    uses: ./scripts/x.yaml\n", field: "jobs.a.uses", msg: "scripts/x.yaml doesn't exist"},
		{name: "Anorak node in a workflow folder", src: "  a:\n    uses: ./.gitea/workflows/agent.yaml\n", field: "jobs.a.uses", msg: ".gitea/workflows/agent.yaml runs an Anorak node"},
		{name: "Anorak node two calls down", src: "  a:\n    uses: ./.gitea/workflows/via.yaml\n", field: "jobs.a.uses", msg: ".gitea/workflows/agent.yaml runs an Anorak node"},
		{name: "pipeline file called from a workflow folder", src: "  a:\n    uses: ./.gitea/workflows/pipe.yaml\n", field: "jobs.a.uses", msg: "only pipeline files call pipeline files"},
		{name: "node file called as a workflow", src: "  a:\n    uses: ./nodes/review.yaml\n", field: "jobs.a.uses", msg: "nodes/ holds node files"},
		{name: "call cycle in another folder", src: "  a:\n    uses: ./ci/loop-a.yaml\n", field: "jobs.a.uses", msg: "a call cycle runs through ci/loop-a.yaml"},
		{name: "calls too deep", src: "  a:\n    uses: ./ci/d0.yaml\n", field: "jobs.a.uses", msg: "nests more than 9 calls"},
		{name: "call cycle under a pipeline file", src: "  a:\n    uses: ./pipelines/loops.yaml\n", field: "jobs.a.uses", msg: "a call cycle runs through ci/loop-a.yaml"},
		{name: "call cycle back to this file", src: "  a:\n    uses: ./pipelines/back.yaml\n", field: "jobs.a.uses", msg: "a call cycle runs through pipelines/x.yaml"},
		{name: "calls too deep through a shared file", src: "  b:\n    uses: ./ci/short.yaml\n  a:\n    uses: ./ci/d0.yaml\n", field: "jobs.a.uses", msg: "nests more than 9 calls"},
		{name: "self-call", src: "  a:\n    uses: $/pipelines/x.yaml\n", field: "jobs.a.uses", msg: "can't call itself"},
		{name: "callee without workflow_call", src: "  a:\n    uses: ./pipelines/push.yaml\n", field: "jobs.a.uses", msg: "has no on: workflow_call"},
		{name: "required call input", src: "  a:\n    uses: ./pipelines/req.yaml\n", field: "jobs.a.with.env", msg: "is required by pipelines/req.yaml"},
		{name: "unknown call input", src: "  a:\n    uses: ./pipelines/req.yaml\n    with: {env: x, other: 1}\n", field: "jobs.a.with.other", msg: "isn't an input of pipelines/req.yaml"},
		{name: "call input type", src: "  a:\n    uses: ./pipelines/req.yaml\n    with: {env: x, n: abc}\n", field: "jobs.a.with.n", msg: "must be a number"},
		{
			name: "callee output not declared", field: "jobs.b.if", msg: "needs.a.outputs.nope: a doesn't declare nope",
			src: "  a:\n    uses: ./pipelines/out.yaml\n  b:\n    needs: a\n    if: needs.a.outputs.nope == 'x'\n" + job,
		},
		{name: "required call secret", src: "  a:\n    uses: ./pipelines/sec.yaml\n    secrets: {other: x}\n", field: "jobs.a.secrets.token", msg: "is required by pipelines/sec.yaml"},
		{name: "unknown call secret", src: "  a:\n    uses: ./pipelines/sec.yaml\n    secrets: {other: x}\n", field: "jobs.a.secrets.other", msg: "isn't a secret of pipelines/sec.yaml"},
		{name: "bad secrets", src: "  a:\n    uses: ./pipelines/req.yaml\n    with: {env: x}\n    secrets: 3\n", field: "jobs.a.secrets", msg: "must be a mapping or inherit"},
		{
			name: "label no runner has", warning: true, labels: Labels{Known: true, Names: []string{"pmox-runner"}},
			src: "  a:\n    runs-on: ubuntu-latest\n    steps: [{run: make}]\n", field: "jobs.a.runs-on", msg: `no runner has the label "ubuntu-latest" yet`, label: "ubuntu-latest",
		},
		{
			name: "labels no single runner has", warning: true, labels: Labels{Known: true, Names: []string{"gpu", "go"}, Runners: [][]string{{"gpu"}, {"go"}}},
			src: "  a:\n    runs-on: [gpu, go]\n    steps: [{run: make}]\n", field: "jobs.a.runs-on", msg: "no runner has all of the labels gpu, go", code: CodeNoRunnerForAll,
		},
		{
			name: "needs output in a script", warning: true, field: "jobs.b.steps[0].run", msg: "through env:",
			src: "  a:\n    outputs: {x: '1'}\n" + job + "  b:\n    needs: a\n    runs-on: pmox-runner\n    steps:\n      - run: echo ${{ needs.a.outputs.x }}\n",
		},
		{
			name: "computed output key in a script", warning: true, field: "jobs.b.steps[0].run", msg: "through env:",
			src: "  a:\n    outputs: {x: '1'}\n" + job + "  b:\n    needs: a\n    runs-on: pmox-runner\n    steps:\n      - run: echo ${{ needs[matrix.job].outputs.x }}\n",
		},
		{
			name: "computed needs key", warning: true, field: "jobs.b.if", msg: "computed key",
			src: "  a:\n" + job + "  b:\n    needs: a\n    if: contains(needs.*.result, 'failure')\n" + job,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g, err := ParseGraph("pipelines/x.yaml", []byte("on: { workflow_call: {} }\njobs:\n"+c.src))
			require.NoError(t, err)
			errs, warns := g.Validate(Options{Read: read, Labels: c.labels, Kinds: allKinds(), Tools: c.tools})
			got := errs
			if c.warning {
				got = warns
			}
			assert.True(t, slices.ContainsFunc(got, func(f Finding) bool {
				return f.Field == c.field && strings.Contains(f.Message, c.msg) && (c.label == "" || f.Code == CodeNoRunner && f.Label == c.label) && (c.code == "" || f.Code == c.code)
			}), "want %s: %s, got errors %v, warnings %v", c.field, c.msg, errs, warns)
		})
	}

	t.Run("MCP tool", func(t *testing.T) {
		src := "on: { workflow_call: {} }\njobs:\n  a:\n" + tool("{tool: slack.post_message, channel: C1, text: hi}") + "  b:\n    needs: a\n    if: needs.a.outputs.ts != ''\n" + job
		g, err := ParseGraph("pipelines/x.yaml", []byte(src))
		require.NoError(t, err)
		errs, _ := g.Validate(Options{Read: read, Kinds: allKinds()})
		assert.Empty(t, errs, "its fields and outputs are the server's")
		errs, _ = g.Validate(Options{Kinds: allKinds()})
		assert.Empty(t, errs, "with no reader the server file isn't checked")

		agentNode := "on: { workflow_call: {} }\njobs:\n  a:\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n        with: {engine: claude, prompt: hi, outputs: 'v: text', tools: 'read_diff, slack.post_message'}\n"
		g, err = ParseGraph("pipelines/x.yaml", []byte(agentNode))
		require.NoError(t, err)
		errs, _ = g.Validate(Options{Read: read, Kinds: allKinds()})
		assert.Empty(t, errs, "an agent node lists MCP tools")
	})

	t.Run("pipeline files in any folder", func(t *testing.T) {
		g, err := ParseGraph("team-b/x.yaml", []byte("on: { workflow_call: {} }\njobs:\n  a:\n    uses: ./java/agent.yaml\n"))
		require.NoError(t, err)
		errs, _ := g.Validate(Options{Read: read, Kinds: allKinds()})
		assert.Empty(t, errs, "an agent node in java/, calling team-a/ and a workflow folder's file")
	})

	t.Run("a workflow folder's own file", func(t *testing.T) {
		g, err := ParseGraph(".gitea/workflows/x.yaml", []byte("on: push\njobs:\n  r:\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n        with: {engine: claude, prompt: hi}\n  p:\n    uses: ./pipelines/out.yaml\n  l:\n    uses: ./.gitea/workflows/lint.yml\n"))
		require.NoError(t, err)
		errs, _ := g.Validate(Options{Read: read, Kinds: allKinds()})
		fields := map[string]string{}
		for _, e := range errs {
			fields[e.Field] = e.Message
		}
		assert.Contains(t, fields["jobs.r"], "agent, prompt, approval and tool nodes go in pipeline files")
		assert.Contains(t, fields["jobs.p.uses"], "only pipeline files call pipeline files")
		assert.NotContains(t, fields, "jobs.l.uses")
	})

	t.Run("calls above count toward the nesting limit", func(t *testing.T) {
		g, err := ParseGraph("pipelines/x.yaml", []byte("on: { workflow_call: {} }\njobs:\n  a:\n    uses: ./ci/d1.yaml\n"))
		require.NoError(t, err)
		errs, _ := g.Validate(Options{Read: read, Kinds: allKinds()})
		assert.Empty(t, errs, "nine nested calls")
		errs, _ = g.Validate(Options{Read: read, Kinds: allKinds(), CallsAbove: 1})
		require.Len(t, errs, 1, "ten, under a generated caller")
		assert.Contains(t, errs[0].Message, "nests more than 9 calls")
	})

	t.Run("open inputs, known labels and expressions pass", func(t *testing.T) {
		g, err := ParseGraph("pipelines/x.yaml", []byte(`on: { workflow_call: {} }
jobs:
  a:
    runs-on: anorak
    steps:
      - uses: anorak/tool@v1
        with: {tool: comment_on_pull_request, body: hello}
  b:
    runs-on: [PMOX-runner, BIG]
    steps: [{run: make}]
  c:
    strategy: { matrix: { os: [x] } }
    runs-on: ${{ matrix.os }}
    steps: [{run: make}]
  d:
    uses: ./pipelines/out.yaml
  e:
    needs: d
    if: needs.d.outputs.url != ''
    runs-on: pmox-runner
    steps: [{run: make}]
  f:
    uses: ./pipelines/sec.yaml
    secrets: inherit
  g:
    uses: ./ci/build.yaml
  h:
    uses: ./ci/short.yaml
`))
		require.NoError(t, err)
		errs, warns := g.Validate(Options{Read: read, Labels: Labels{Known: true, Names: []string{"pmox-runner", "big", "pmox-runner"}, Runners: [][]string{{"pmox-runner"}, {"pmox-runner", "big"}}}, Kinds: allKinds()})
		assert.Empty(t, errs)
		assert.Empty(t, warns)
	})

	t.Run("a label no runner has isn't also reported as no runner having all", func(t *testing.T) {
		g, err := ParseGraph("pipelines/x.yaml", []byte("on: { workflow_call: {} }\njobs:\n  a:\n    runs-on: [gpu, go, arm]\n    steps: [{run: make}]\n"))
		require.NoError(t, err)
		_, warns := g.Validate(Options{Labels: Labels{Known: true, Names: []string{"gpu", "go"}, Runners: [][]string{{"gpu"}, {"go"}}}, Kinds: allKinds()})
		require.Len(t, warns, 1)
		assert.Equal(t, CodeNoRunner, warns[0].Code)
	})
}

func TestApproverEntries(t *testing.T) {
	entries, bad := ApproverEntries("tj, @sam, acme/release-team, , /x, a/b/c")
	assert.Equal(t, []ApproverEntry{{User: "tj"}, {User: "sam"}, {Org: "acme", Team: "release-team"}}, entries)
	assert.Equal(t, []string{"/x", "a/b/c"}, bad)
}
