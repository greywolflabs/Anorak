// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"
)

// CodeUnavailable marks a finding about a node kind that isn't built yet, so a UI can show it apart from a broken file.
const CodeUnavailable = "unavailable"

// CodeNoRunner marks the warning about a runs-on label no runner has, whose Label a UI can offer to add a runner for.
const CodeNoRunner = "no_runner"

// CodeNoRunnerForAll marks the warning that each of a job's labels is on some runner but none has them all.
const CodeNoRunnerForAll = "no_runner_for_all"

type Finding struct {
	Field   string `json:"field"`
	Message string `json:"message"`
	Code    string `json:"code,omitempty"`
	Label   string `json:"label,omitempty"`
	Span    Span   `json:"span"`
}

// Reader reads another file at the same CI commit: a YAML file of the CI repo, never one in another repo.
type Reader func(path string) ([]byte, error)

// Labels are the runner labels that can take the pipeline's jobs. Known is false when they couldn't be listed.
type Labels struct {
	Known   bool
	Names   []string
	Runners [][]string // each runner's own labels, nil skips checking that one runner has all of a job's labels
}

type Options struct {
	Read       Reader // nil skips the checks of workflow nodes' callees
	Labels     Labels
	Kinds      map[Kind]KindSpec // nil means Kinds()
	Tools      []ToolSpec        // nil means Tools()
	CallsAbove int               // calls Actions makes before this file's jobs, 1 under a trigger's generated caller
}

// MaxNestedCalls is how many reusable workflow calls Actions nests: services/actions.MaxReusableCallLevels + 1.
const MaxNestedCalls = 9

type height struct {
	levels int
	msg    string
}

type validator struct {
	g         *Graph
	opts      Options
	byID      map[string]*Node
	outputs   map[string]map[string]bool // a node's declared outputs; absent when they can't be known
	callees   map[string]*Graph
	heights   map[string]height // calls' answer per file
	nodeFiles map[string]nodeFileResult
	mcp       map[string]string // a server file's problem, "" when it's fine
	errs      []Finding
	warns     []Finding
}

// Validate checks the graph against the node registry, the files it calls and the runners. It doesn't repeat ParseGraph's errors.
func (g *Graph) Validate(opts Options) (errs, warnings []Finding) {
	if opts.Kinds == nil {
		opts.Kinds = Kinds()
	}
	if opts.Tools == nil {
		opts.Tools = Tools()
	}
	v := &validator{g: g, opts: opts, byID: map[string]*Node{}, outputs: map[string]map[string]bool{}, callees: map[string]*Graph{}, heights: map[string]height{}}
	for i := range g.Nodes {
		n := &g.Nodes[i]
		if v.byID[n.ID] != nil {
			v.err("jobs."+n.ID, "is defined twice", n.Span)
		}
		v.byID[n.ID] = n
	}
	for i := range g.Nodes {
		v.needs(&g.Nodes[i])
		v.node(&g.Nodes[i])
		v.workflowDirFile(&g.Nodes[i])
	}
	v.cycles()
	for i := range g.Nodes {
		n := &g.Nodes[i]
		if n.raw != nil {
			v.walk(n, n.raw, "jobs."+n.ID, "", false)
		}
	}
	return v.errs, v.warns
}

// workflowDirNodes says why a file in a workflow folder holds no Anorak node.
const workflowDirNodes = "files in a workflow folder run on their own events, so agent, prompt, approval and tool nodes go in pipeline files"

// workflowDirFile refuses, in a file in a workflow folder, what only pipeline files may do: run Anorak nodes and call pipeline files.
func (v *validator) workflowDirFile(n *Node) {
	if !InWorkflowDir(v.g.Path) {
		return
	}
	if isAnorakNode(n) {
		v.err("jobs."+n.ID, workflowDirNodes, n.Span)
	}
	if q, ok := localPath(n.usesRaw); ok && n.Kind == KindWorkflow && IsPipelinePath(q) {
		v.err("jobs."+n.ID+".uses", "only pipeline files call pipeline files", n.Span)
	}
}

func isAnorakNode(n *Node) bool {
	return n.Kind != KindJob && n.Kind != KindWorkflow || isAnorakRunsOn(n.RunsOn)
}

func (v *validator) err(field, msg string, span Span) {
	v.errs = append(v.errs, Finding{Field: field, Message: msg, Span: span})
}

func (v *validator) warn(field, msg string, span Span) {
	v.warns = append(v.warns, Finding{Field: field, Message: msg, Span: span})
}

func (v *validator) needs(n *Node) {
	for _, need := range n.Needs {
		switch {
		case need == n.ID:
			v.err("jobs."+n.ID+".needs", "a job can't need itself", n.Span)
		case v.byID[need] == nil:
			v.err("jobs."+n.ID+".needs", fmt.Sprintf("unknown job %q", need), n.Span)
		}
	}
}

func (v *validator) cycles() {
	const (
		unseen = iota
		open
		done
	)
	state := map[string]int{}
	var visit func(id string) string // returns a node on the cycle it found
	visit = func(id string) string {
		state[id] = open
		for _, need := range v.byID[id].Needs {
			if v.byID[need] == nil || need == id {
				continue
			}
			switch state[need] {
			case open:
				return need
			case unseen:
				if c := visit(need); c != "" {
					return c
				}
			}
		}
		state[id] = done
		return ""
	}
	for _, n := range v.g.Nodes {
		if state[n.ID] != unseen {
			continue
		}
		if c := visit(n.ID); c != "" {
			v.err("jobs."+c+".needs", "needs form a cycle through "+c, v.byID[c].Span)
			return
		}
	}
}

func (v *validator) node(n *Node) {
	f := "jobs." + n.ID
	switch n.Kind {
	case KindJob:
		if n.RunsOn == nil {
			v.err(f+".runs-on", "is required", n.Span)
		}
		if isAnorakRunsOn(n.RunsOn) {
			v.err(f+".steps", "a runs-on: anorak job has exactly one step, a node: uses: anorak/<kind>@v1 or ./nodes/<name>.yaml", n.Span)
		}
		for i, s := range n.Steps {
			if isNodeStep(s.Uses) {
				v.err(fmt.Sprintf("%s.steps[%d].uses", f, i), "a node step runs only in a runs-on: anorak job", s.Span)
			}
		}
		v.outputs[n.ID] = keys(n.Outputs)
		v.labels(n)
	case KindWorkflow:
		v.workflow(n)
	default:
		if n.RunsOn.Kind == ValueList && len(n.RunsOn.List) > 1 {
			v.err(f+".runs-on", "runs-on: anorak can't be combined with other labels", n.RunsOn.Span)
		}
		if n.Kind == KindCustom {
			v.custom(n)
		} else {
			v.builtin(n, f+".steps[0]")
		}
	}
}

// builtin checks a built-in node's with:, f being the field of its step, or of a node file's runs.
func (v *validator) builtin(n *Node, f string) {
	spec, ok := v.opts.Kinds[n.Kind]
	if !ok || spec.Uses != n.Uses {
		v.err(f+".uses", fmt.Sprintf("unknown node %q", n.Uses), n.Span)
		return
	}
	if !spec.Implemented {
		v.errs = append(v.errs, Finding{Field: f + ".uses", Message: fmt.Sprintf("%s nodes aren't available yet", n.Kind), Code: CodeUnavailable, Span: n.Span})
	}
	switch {
	case n.Kind == KindAgent || n.Kind == KindPrompt:
		v.outputs[n.ID] = keys(n.Outputs)
	case n.Kind != KindTool: // a tool's outputs are its result fields, which v.tool records
		v.outputs[n.ID] = keys(nil)
		for _, o := range spec.Outputs {
			v.outputs[n.ID][o] = true
		}
	}
	for _, in := range spec.Inputs {
		if in.Required && entry(n.With, in.Name) == nil {
			v.err(f+".with."+in.Name, "is required", n.Span)
		}
	}
	tool, isTool := v.tool(n, f+".with.")
	for _, e := range n.With {
		in, ok := spec.input(e.Key)
		if ok && n.Kind == KindTool && e.Key == "tool" {
			in.Type, in.Choices = InputString, nil // v.tool checks the name, which may be an MCP tool's
		}
		if ok && n.Kind == KindAgent && e.Key == "tools" {
			v.agentTools(in, e, f+".with.tools")
			continue
		}
		if !ok && isTool {
			if fld, ok := tool.Field(e.Key); ok {
				in = InputSpec{Name: fld.Name, Type: fld.Type, Choices: fld.Choices}
			} else {
				v.err(f+".with."+e.Key, "isn't a field of "+tool.Name, e.Span)
				continue
			}
		} else if !ok {
			if !spec.OpenInputs {
				v.err(f+".with."+e.Key, "isn't an input of "+spec.Uses, e.Span)
			}
			continue
		}
		if msg := checkInput(in, e.Value); msg != "" {
			v.err(f+".with."+e.Key, msg, e.Span)
		}
	}
	if n.Kind == KindAgent || n.Kind == KindPrompt {
		v.returns(n, f)
	}
}

// returns checks an agent or prompt node's outputs as it returns them, with the reason explain: true adds.
func (v *validator) returns(n *Node, f string) {
	span := n.Span
	if e := entry(n.With, "outputs"); e != nil {
		span = e.Span
	}
	explain := strings.TrimSpace(scalarOf(n.With, "explain")) == "true"
	if explain {
		if i := slices.IndexFunc(n.Outputs, func(e Entry) bool { return e.Key == ExplainOutput }); i >= 0 && n.Outputs[i].Value.Scalar != "text" {
			v.err(f+".with.outputs", "explain returns reason as text: make your reason output text, or rename it", span)
		}
	}
	if len(n.Outputs) > MaxOutputs {
		msg := fmt.Sprintf("a node returns at most %d outputs", MaxOutputs)
		if explain {
			msg += ", counting the reason explain adds"
		}
		v.err(f+".with.outputs", msg, span)
	}
}

// tool checks a tool node's tool and its required fields, and records its outputs: the tool's result fields. ok is
// false when the tool isn't an Anorak tool, so its fields can't be checked: an MCP tool's come from its server.
func (v *validator) tool(n *Node, f string) (ToolSpec, bool) {
	if n.Kind != KindTool {
		return ToolSpec{}, false
	}
	e := entry(n.With, "tool")
	if e == nil || e.Value.Kind != ValueScalar || strings.Contains(e.Value.Scalar, "${{") {
		return ToolSpec{}, false // checkInput says so
	}
	if IsMCPToolName(e.Value.Scalar) {
		if msg := v.mcpTool(e.Value.Scalar); msg != "" {
			v.err(f+"tool", msg, e.Span)
		}
		return ToolSpec{}, false
	}
	i := slices.IndexFunc(v.opts.Tools, func(t ToolSpec) bool { return t.Name == e.Value.Scalar })
	if i < 0 {
		names := make([]string, len(v.opts.Tools))
		for i, t := range v.opts.Tools {
			names[i] = t.Name
		}
		v.err(f+"tool", fmt.Sprintf("%q is not one of %s, or an MCP tool named server.tool", e.Value.Scalar, strings.Join(names, ", ")), e.Span)
		return ToolSpec{}, false
	}
	t := v.opts.Tools[i]
	if !t.Implemented {
		v.errs = append(v.errs, Finding{Field: f + "tool", Message: fmt.Sprintf("the tool %s isn't available yet", t.Name), Code: CodeUnavailable, Span: e.Span})
	}
	for _, fld := range t.Fields {
		if fld.Required && entry(n.With, fld.Name) == nil {
			v.err(f+fld.Name, "is required by "+t.Name, n.Span)
		}
	}
	v.outputs[n.ID] = keys(nil)
	for _, o := range t.Outputs {
		v.outputs[n.ID][o] = true
	}
	return t, true
}

// mcpTool checks an MCP tool's name and, with a reader, its server file at the same commit.
func (v *validator) mcpTool(name string) string {
	if msg := CheckMCPToolName(name); msg != "" || v.opts.Read == nil {
		return msg
	}
	server, _, _ := SplitMCPToolName(name)
	p := MCPServerPath(server)
	if msg, ok := v.mcp[p]; ok {
		return msg
	}
	msg := ""
	if content, err := v.opts.Read(p); err != nil {
		msg = fmt.Sprintf("%s needs the server file %s, which doesn't exist", name, p)
	} else if _, err := ParseMCPServer(p, content); err != nil {
		msg = err.Error()
	}
	if v.mcp == nil {
		v.mcp = map[string]string{}
	}
	v.mcp[p] = msg
	return msg
}

// agentTools checks an agent node's tools: Anorak tools a node may list, and MCP tools named server.tool.
func (v *validator) agentTools(in InputSpec, e Entry, field string) {
	choices := in.Choices
	in.Choices = nil
	if msg := checkInput(in, e.Value); msg != "" || strings.Contains(e.Value.Scalar, "${{") {
		if msg != "" {
			v.err(field, msg, e.Span)
		}
		return
	}
	for _, item := range ListItems(e.Value.Scalar) {
		msg := ""
		if IsMCPToolName(item) {
			msg = v.mcpTool(item)
		} else if len(choices) > 0 && !slices.Contains(choices, item) {
			msg = fmt.Sprintf("%q is not one of %s, or an MCP tool named server.tool", item, strings.Join(choices, ", "))
		}
		if msg != "" {
			v.err(field, msg, e.Span)
			return
		}
	}
}

// checkOutputs needs fixed names, since later nodes and the graph read them before the run.
func checkOutputs(s string) string {
	if t := strings.TrimSpace(s); strings.HasPrefix(t, "${{") && strings.HasSuffix(t, "}}") {
		return "must name each output, not come from an expression"
	}
	outputs, bad := OutputLines(s)
	if len(bad) > 0 {
		return fmt.Sprintf("%q isn't name: type", bad[0])
	}
	seen := map[string]bool{}
	for _, o := range outputs {
		if seen[o[0]] {
			return o[0] + " is declared twice"
		}
		if !slices.Contains(OutputTypes, o[1]) {
			return fmt.Sprintf("%s: %q isn't one of %s", o[0], o[1], strings.Join(OutputTypes, ", "))
		}
		seen[o[0]] = true
	}
	return ""
}

func checkInput(in InputSpec, val Value) string {
	if val.Kind != ValueScalar { // Actions refuses anything else in with:, and so would the whole file
		switch in.Type {
		case InputList, InputPeople:
			return "Actions takes only strings here: write the list comma-separated, like a, b"
		case InputOutputs:
			return "Actions takes only strings here: write one name: type per line in a block string (outputs: |)"
		}
		return "must be a single value"
	}
	if in.Type == InputOutputs {
		return checkOutputs(val.Scalar)
	}
	if in.Type == InputUser && strings.Contains(val.Scalar, "${{") {
		return "must name a person, not come from an expression" // their Run as OK is for this name
	}
	if in.Type == InputPeople && strings.Contains(val.Scalar, "${{") {
		return "must name people and teams, not come from an expression" // params and earlier nodes mustn't pick who approves
	}
	if in.Literal && strings.Contains(val.Scalar, "${{") {
		return "must be written out, not come from an expression"
	}
	if strings.Contains(val.Scalar, "${{") {
		return ""
	}
	return checkScalar(in, val.Scalar)
}

// checkScalar checks a written-out value against its input's type.
func checkScalar(in InputSpec, s string) string {
	switch in.Type {
	case InputNumber:
		if _, err := strconv.ParseFloat(s, 64); err != nil {
			return "must be a number"
		}
	case InputBoolean:
		if s != "true" && s != "false" {
			return "must be true or false"
		}
	case InputDuration:
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			return "must be a duration like 20m or 24h"
		}
		if limit, err := time.ParseDuration(in.MaxDuration); err == nil && d > limit {
			return "can be at most " + in.MaxDuration
		}
	case InputPeople:
		entries, bad := ApproverEntries(s)
		if len(bad) > 0 {
			return fmt.Sprintf("%q isn't a user name or org/team", bad[0])
		}
		if len(entries) == 0 {
			return "needs at least one person or team"
		}
	case InputChoice:
		if !slices.Contains(in.Choices, s) {
			return fmt.Sprintf("%q is not one of %s", s, strings.Join(in.Choices, ", "))
		}
	case InputList:
		for _, item := range ListItems(s) {
			if len(in.Choices) > 0 && !slices.Contains(in.Choices, item) {
				return fmt.Sprintf("%q is not one of %s", item, strings.Join(in.Choices, ", "))
			}
		}
	}
	return ""
}

// ListItems reads a list input: comma-separated, blanks dropped.
func ListItems(s string) []string {
	var items []string
	for item := range strings.SplitSeq(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
}

func (v *validator) workflow(n *Node) {
	f := "jobs." + n.ID
	p, ok := localPath(n.usesRaw)
	if !ok || !isYAML(p) {
		v.err(f+".uses", "a workflow node calls a .yaml file in this repo, like ./team-a/build.yaml", n.Span)
		return
	}
	if !IsPipelinePath(p) && !InWorkflowDir(p) {
		v.err(f+".uses", p+" isn't a workflow file: "+NodesDir+"/ holds node files", n.Span)
		return
	}
	if p == v.g.Path {
		v.err(f+".uses", "a pipeline can't call itself", n.Span)
		return
	}
	if n.Secrets != nil && !(n.Secrets.Kind == ValueMap || n.Secrets.Kind == ValueScalar && n.Secrets.Scalar == "inherit") {
		v.err(f+".secrets", "must be a mapping or inherit", n.Secrets.Span)
	}
	if v.opts.Read == nil {
		return
	}
	callee, err := v.callee(p)
	if err != nil {
		v.err(f+".uses", err.Error(), n.Span)
		return
	}
	if !callee.Called {
		v.err(f+".uses", p+" has no on: workflow_call, so it can't be called", n.Span)
		return
	}
	if msg := v.callChain(p); msg != "" {
		v.err(f+".uses", msg, n.Span)
	}
	v.outputs[n.ID] = keys(callee.CallOutputs)
	v.secrets(n, callee, p)
	for _, in := range callee.CallInputs {
		if in.Required && !in.HasDefault && entry(n.With, in.Name) == nil {
			v.err(f+".with."+in.Name, "is required by "+p, n.Span)
		}
	}
	for _, e := range n.With {
		i := slices.IndexFunc(callee.CallInputs, func(in Param) bool { return in.Name == e.Key })
		if i < 0 {
			v.err(f+".with."+e.Key, "isn't an input of "+p, e.Span)
			continue
		}
		if e.Value.Kind != ValueScalar {
			v.err(f+".with."+e.Key, "must be a single value", e.Span)
		} else if !strings.Contains(e.Value.Scalar, "${{") {
			if err := callee.CallInputs[i].check(e.Value.Scalar); err != nil {
				v.err(f+".with."+e.Key, err.Error(), e.Span)
			}
		}
	}
}

// secrets checks a workflow node's secrets: against the callee's on.workflow_call.secrets, as Actions does.
func (v *validator) secrets(n *Node, callee *Graph, p string) {
	if n.Secrets != nil && n.Secrets.Kind == ValueScalar {
		return // inherit passes every secret
	}
	var passed []Entry
	if n.Secrets != nil {
		passed = n.Secrets.Map
	}
	for _, s := range callee.CallSecrets {
		if req := entry(s.Value.Map, "required"); req != nil && req.Value.Scalar == "true" && entry(passed, s.Key) == nil {
			v.err("jobs."+n.ID+".secrets."+s.Key, "is required by "+p, n.Span)
		}
	}
	for _, e := range passed {
		if entry(callee.CallSecrets, e.Key) == nil {
			v.err("jobs."+n.ID+".secrets."+e.Key, "isn't a secret of "+p, e.Span)
		}
	}
}

// callChain checks the calls below a callee of the graph: their files and how deep Actions nests them.
func (v *validator) callChain(p string) string {
	levels, msg := v.calls(p, map[string]bool{v.g.Path: true})
	if msg == "" && v.opts.CallsAbove+1+levels > MaxNestedCalls {
		msg = fmt.Sprintf("calling %s nests more than %d calls", p, MaxNestedCalls)
	}
	return msg
}

// calls walks a called file and every local file it calls. A file in a workflow folder holds plain CI jobs only and
// calls no pipeline file, since it also runs on its own events and Anorak's nodes act for the run's starter. It returns
// the levels of calls below p, measured once per file, and the first problem found.
func (v *validator) calls(p string, open map[string]bool) (int, string) {
	if h, ok := v.heights[p]; ok {
		return h.levels, h.msg
	}
	if open[p] {
		return 0, "a call cycle runs through " + p
	}
	g, err := v.callee(p)
	if err != nil {
		return 0, err.Error()
	}
	open[p] = true
	defer delete(open, p)
	inside, levels, msg := IsPipelinePath(p), 0, ""
	for i := range g.Nodes {
		n := &g.Nodes[i]
		if !inside && isAnorakNode(n) {
			msg = cmp.Or(msg, p+" runs an Anorak node; "+workflowDirNodes)
		}
		q, ok := localPath(n.usesRaw)
		if n.Kind != KindWorkflow || !ok || !isYAML(q) {
			continue // another repo's file: Actions decides
		}
		if !inside && IsPipelinePath(q) {
			msg = cmp.Or(msg, p+" calls "+q+"; only pipeline files call pipeline files")
			continue
		}
		if !IsPipelinePath(q) && !InWorkflowDir(q) {
			msg = cmp.Or(msg, p+" calls "+q+", which isn't a workflow file")
			continue
		}
		below, m := v.calls(q, open)
		levels, msg = max(levels, below+1), cmp.Or(msg, m)
	}
	v.heights[p] = height{levels, msg}
	return levels, msg
}

func (v *validator) callee(p string) (*Graph, error) {
	if g, ok := v.callees[p]; ok {
		if g == nil {
			return nil, fmt.Errorf("%s can't be read", p)
		}
		return g, nil
	}
	content, err := v.opts.Read(p)
	if err != nil {
		v.callees[p] = nil
		return nil, fmt.Errorf("%s doesn't exist", p)
	}
	g, _ := ParseGraph(p, content)
	v.callees[p] = g
	if g == nil {
		return nil, fmt.Errorf("%s isn't a valid pipeline file", p)
	}
	return g, nil
}

func (v *validator) labels(n *Node) {
	if !v.opts.Labels.Known || n.RunsOn == nil {
		return
	}
	var names []Value
	switch n.RunsOn.Kind {
	case ValueScalar:
		names = []Value{*n.RunsOn}
	case ValueList:
		names = n.RunsOn.List
	default:
		return // a group mapping
	}
	has := func(labels []string, l string) bool {
		return slices.ContainsFunc(labels, func(name string) bool { return strings.EqualFold(name, l) })
	}
	var literal []string
	missing := false
	for _, l := range names {
		if l.Kind != ValueScalar || strings.Contains(l.Scalar, "${{") {
			continue
		}
		literal = append(literal, l.Scalar)
		if !has(v.opts.Labels.Names, l.Scalar) {
			missing = true
			v.warns = append(v.warns, Finding{Field: "jobs." + n.ID + ".runs-on", Message: fmt.Sprintf("no runner has the label %q yet", l.Scalar), Code: CodeNoRunner, Label: l.Scalar, Span: l.Span})
		}
	}
	if missing || len(literal) < 2 || v.opts.Labels.Runners == nil {
		return
	}
	if !slices.ContainsFunc(v.opts.Labels.Runners, func(r []string) bool {
		return !slices.ContainsFunc(literal, func(l string) bool { return !has(r, l) })
	}) {
		v.warns = append(v.warns, Finding{Field: "jobs." + n.ID + ".runs-on", Message: "no runner has all of the labels " + strings.Join(literal, ", "), Code: CodeNoRunnerForAll, Span: n.RunsOn.Span})
	}
}

// walk checks every expression in a job: what it reads from needs, and what a fail-if reads from the node's outputs.
func (v *validator) walk(n *Node, y *yaml.Node, field, key string, inRun bool) {
	switch y.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(y.Content); i += 2 {
			k := y.Content[i].Value
			if k == "needs" && field == "jobs."+n.ID {
				continue
			}
			v.walk(n, y.Content[i+1], field+"."+k, k, inRun || k == "run")
		}
	case yaml.SequenceNode:
		for i, c := range y.Content {
			v.walk(n, c, fmt.Sprintf("%s[%d]", field, i), key, inRun)
		}
	case yaml.AliasNode:
		if y.Alias != nil {
			v.walk(n, y.Alias, field, key, inRun)
		}
	case yaml.ScalarNode:
		v.scalar(n, y, field, key, inRun)
	}
}

func (v *validator) scalar(n *Node, y *yaml.Node, field, key string, inRun bool) {
	bodies := exprBodies(y.Value)
	if len(bodies) == 0 && (key == "if" || key == "fail-if") {
		bodies = []string{y.Value}
	}
	span := Span{pos(y), pos(y)}
	for _, body := range bodies {
		for _, r := range refs(body, "needs") {
			if r.Node != "" && !slices.Contains(n.Needs, r.Node) {
				v.err(field, fmt.Sprintf("needs.%s: %s isn't in this job's needs", r.Node, r.Node), span)
				continue
			}
			if r.Dynamic {
				v.warn(field, "reads needs with a computed key, which can't be checked", span)
			} else if outs, known := v.outputs[r.Node]; r.Output != "" && known && !outs[r.Output] {
				v.err(field, fmt.Sprintf("needs.%s.outputs.%s: %s doesn't declare %s", r.Node, r.Output, r.Node, r.Output), span)
			}
			if inRun && (r.Output != "" || r.Dynamic) {
				v.warn(field, "pass needs outputs to a script through env:, not into run: directly", span)
			}
		}
		if key != "fail-if" {
			continue
		}
		for _, r := range refs(body, "outputs") {
			if r.Dynamic {
				v.warn(field, "reads outputs with a computed key, which can't be checked", span)
			} else if outs, known := v.outputs[n.ID]; known && !outs[r.Output] {
				v.err(field, fmt.Sprintf("outputs.%s: this node doesn't return %s", r.Output, r.Output), span)
			}
		}
		if name := FailIfQuotedBoolean(body, OutputTypesOf(n.Outputs)); name != "" {
			v.err(field, fmt.Sprintf("outputs.%s is a boolean, which never equals the text 'true' or 'false': write true or false without quotes", name), span)
		}
	}
}

func keys(es []Entry) map[string]bool {
	m := make(map[string]bool, len(es))
	for _, e := range es {
		m[e.Key] = true
	}
	return m
}
