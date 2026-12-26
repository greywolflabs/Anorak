// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

type InputType string

const (
	InputString    InputType = "string"
	InputText      InputType = "text"
	InputNumber    InputType = "number"
	InputBoolean   InputType = "boolean"
	InputChoice    InputType = "choice"
	InputList      InputType = "list"      // comma-separated in one string, since Actions takes only strings in with:
	InputOutputs   InputType = "outputs"   // one "name: type" per line of a block string
	InputCondition InputType = "condition" // an expression over the node's own outputs
	InputUser      InputType = "user"
	InputPeople    InputType = "people" // comma-separated people and org/team names, never from an expression
	InputDuration  InputType = "duration"
)

// NodeEngines are agent.NodeEngines, which this package can't import; agent's tests check they match.
var NodeEngines = []string{"claude", "codex", "opencode", "gemini", "antigravity"}

// NodeTools are the Anorak tools an agent node may list in its tools: the reads of the run's pipelines, then the tool
// set's, all on the run's code repo.
var NodeTools = []string{
	"list_pipelines", "read_pipeline", "list_pipeline_runs", "read_pipeline_run",
	"read_issue", "read_pull_request", "read_diff",
	"comment_on_pull_request", "comment_on_issue", "merge_pull_request", "add_label", "open_issue", "open_pull_request", "push",
	"post_pull_review", "reply_to_review_comment",
}

// NodeToolChoices are the NodeTools an agent node may list now: those of pull request reviews only while they are on.
func NodeToolChoices() []string {
	return slices.DeleteFunc(slices.Clone(NodeTools), func(name string) bool {
		return !PullReviewsOn() && slices.ContainsFunc(tools, func(t ToolSpec) bool { return t.Name == name && t.PullReviews })
	})
}

// OutputTypes are the types an outputs line may give.
var OutputTypes = []string{"text", "number", "boolean", "list"}

type InputSpec struct {
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Type        InputType `json:"type"`
	Required    bool      `json:"required,omitempty"`
	Default     string    `json:"default,omitempty"`
	Choices     []string  `json:"choices,omitempty"`
	Dynamic     string    `json:"dynamic,omitempty"` // models or efforts: the server fills these choices once the kind ships
	Literal     bool      `json:"literal,omitempty"` // written out, never from an expression
	MaxDuration string    `json:"max_duration,omitempty"`
}

// MaxPromptTimeout is the longest a prompt node may take: one short session.
const MaxPromptTimeout = 15 * time.Minute

// MaxApprovalWait is the longest an approval node waits, as for GitHub's environment approvals.
const MaxApprovalWait = 720 * time.Hour // 30 days

// KindSpec describes one node a pipeline step can use as `uses: anorak/<kind>@v1`.
type KindSpec struct {
	Kind        Kind        `json:"kind"`
	Uses        string      `json:"uses"`
	Inputs      []InputSpec `json:"inputs"`
	Outputs     []string    `json:"outputs,omitempty"`     // fixed outputs; agent and prompt nodes declare theirs in the outputs input
	OpenInputs  bool        `json:"open_inputs,omitempty"` // takes inputs beyond these, like a tool's own fields
	Implemented bool        `json:"implemented"`
}

// Kinds returns a fresh copy of the built-in node registry, for a caller to change without touching anyone else's.
func Kinds() map[Kind]KindSpec {
	runsAs := []InputSpec{
		{Name: "runs-as", Description: "Whose login and permissions the node uses", Type: InputChoice, Default: "starter", Choices: []string{"starter"}},
		{Name: "when-no-starter", Description: "Who it runs as when no person started the run; empty fails the node", Type: InputUser},
	}
	model := []InputSpec{
		{Name: "engine", Description: "The engine that runs it", Type: InputChoice, Required: true, Choices: slices.Clone(NodeEngines)},
		{Name: "model", Description: "Empty uses the engine's default", Type: InputString, Dynamic: "models"},
		{Name: "effort", Description: "Reasoning effort", Type: InputString, Dynamic: "efforts"},
		{Name: "model-server", Description: "Runs the model on this model server of the agent host instead of the engine's sign-in", Type: InputString},
		{Name: "model-server-source", Description: "Whose model server it is: your own, or the host admin's", Type: InputChoice, Default: "own", Choices: []string{"own", "admin"}},
		{Name: "prompt", Description: "What to do, with ${{ }} values from earlier nodes", Type: InputText, Required: true},
	}
	returns := []InputSpec{
		{Name: "outputs", Description: "What it returns, for later nodes", Type: InputOutputs},
		{Name: "fail-if", Description: "Fails the node on a returned value, like outputs.verdict == 'fail'", Type: InputCondition},
		{Name: "explain", Description: "Also returns reason, why it answered so, which the log prints when the node fails", Type: InputBoolean, Default: "false", Literal: true},
	}
	agent := slices.Concat(model, []InputSpec{
		{Name: "tools", Description: "The only tools it may use", Type: InputList, Choices: NodeToolChoices()},
		{Name: "max-turns", Description: "Turns before it stops", Type: InputNumber, Default: "30"},
		{Name: "timeout", Description: "Time before it stops", Type: InputDuration, Default: "20m"},
		{Name: "secrets", Description: "Secrets it may read; none by default", Type: InputList},
	}, returns, runsAs)

	specs := []KindSpec{
		{Kind: KindAgent, Uses: "anorak/agent@v1", Inputs: agent, Implemented: true},
		{Kind: KindPrompt, Uses: "anorak/prompt@v1", Implemented: true, Inputs: slices.Concat(model, []InputSpec{
			{Name: "timeout", Description: "Time before it stops", Type: InputDuration, Default: "5m", MaxDuration: "15m"},
			{Name: "chat", Description: "Lists its task among the repository's tasks; otherwise only its run links to it", Type: InputBoolean, Default: "false", Literal: true},
		}, returns, runsAs)},
		{Kind: KindApproval, Uses: "anorak/approval@v1", Outputs: []string{"decision", "approved_by", "comment"}, Implemented: true, Inputs: []InputSpec{
			{Name: "approvers", Description: "People and teams (org/team) with write access who may approve", Type: InputPeople, Required: true},
			{Name: "timeout", Description: "How long to wait", Type: InputDuration, Default: "24h", MaxDuration: "720h"},
			{Name: "then", Description: "What a timeout does", Type: InputChoice, Default: "fail", Choices: []string{"fail", "skip"}},
			{Name: "message", Description: "Shown on the approval card", Type: InputText},
			{Name: "starter-may-approve", Description: "Whether the person who started the run may approve it", Type: InputBoolean, Default: "true", Literal: true},
		}},
		{Kind: KindTool, Uses: "anorak/tool@v1", OpenInputs: true, Implemented: true, Inputs: slices.Concat([]InputSpec{
			{Name: "tool", Description: "The Anorak tool, or an MCP tool as server.tool, to call; its own fields follow", Type: InputChoice, Required: true, Choices: ToolNames(), Literal: true}, // the tool is the node's scope
		}, runsAs)},
	}
	kinds := make(map[Kind]KindSpec, len(specs))
	for _, s := range specs {
		kinds[s.Kind] = s
	}
	return kinds
}

// MaxOutputs is how many outputs an agent or prompt node may return, as agent.MaxNodeOutputs.
const MaxOutputs = 20

// ReturnsLimit says an agent or prompt node returns too many outputs.
func ReturnsLimit(explain bool) string {
	msg := fmt.Sprintf("Returns: at most %d values", MaxOutputs)
	if explain {
		msg += ", counting the reason explain adds"
	}
	return msg
}

// ExplainOutput is the output explain: true adds to an agent or prompt node.
const ExplainOutput = "reason"

// SummaryOutput is what an agent or prompt node returns when its outputs list none.
const SummaryOutput = "summary"

// Returned is an agent or prompt node's outputs lines as the node returns them: summary as text when they list none,
// and with explain "true" also reason as text, unless the lines declare it.
func Returned(lines [][2]string, explain string) [][2]string {
	if len(lines) == 0 {
		lines = [][2]string{{SummaryOutput, "text"}}
	}
	if strings.TrimSpace(explain) != "true" || slices.ContainsFunc(lines, func(l [2]string) bool { return l[0] == ExplainOutput }) {
		return lines
	}
	return append(slices.Clip(lines), [2]string{ExplainOutput, "text"})
}

var outputLine = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_-]*)\s*:\s*(\S.*)$`)

// OutputLines reads an outputs input, one "name: type" per line; bad holds the lines that aren't.
func OutputLines(s string) (outputs [][2]string, bad []string) {
	for line := range strings.SplitSeq(s, "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		if m := outputLine.FindStringSubmatch(line); m != nil {
			outputs = append(outputs, [2]string{m[1], strings.TrimSpace(m[2])})
		} else {
			bad = append(bad, line)
		}
	}
	return outputs, bad
}

var accountName = regexp.MustCompile(`^[A-Za-z0-9_][\w.-]*$`) // user, org and team names; the server looks them up

// ApproverEntry is one entry of an approval node's approvers: a person, or a team as org/team.
type ApproverEntry struct {
	User, Org, Team string
}

// ApproverEntries reads an approvers input; bad holds the entries that name no person or team.
func ApproverEntries(s string) (entries []ApproverEntry, bad []string) {
	for _, item := range ListItems(s) {
		name := strings.TrimPrefix(item, "@")
		org, team, isTeam := strings.Cut(name, "/")
		switch {
		case isTeam && accountName.MatchString(org) && accountName.MatchString(team):
			entries = append(entries, ApproverEntry{Org: org, Team: team})
		case !isTeam && accountName.MatchString(name):
			entries = append(entries, ApproverEntry{User: name})
		default:
			bad = append(bad, item)
		}
	}
	return entries, bad
}

// TakesRunAs reports whether a node of the kind runs as a person, so its when-no-starter applies.
func TakesRunAs(k Kind) bool {
	_, ok := Kinds()[k].input("when-no-starter")
	return ok
}

func (s KindSpec) input(name string) (InputSpec, bool) {
	i := slices.IndexFunc(s.Inputs, func(in InputSpec) bool { return in.Name == name })
	if i < 0 {
		return InputSpec{}, false
	}
	return s.Inputs[i], true
}
