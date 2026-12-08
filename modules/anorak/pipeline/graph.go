// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"
)

// WorkflowDirs lists Gitea's workflow folders, whose files run on their own events and are no pipeline files: the
// settings make it read [actions] WORKFLOW_DIRS and SCOPED_WORKFLOW_DIRS, this package can't import them.
var WorkflowDirs = func() []string { return []string{".gitea/workflows", ".github/workflows", ".gitea/scoped_workflows"} }

// NodesDir holds a CI repo's node files.
const NodesDir = "nodes"

// AnorakLabel is the runs-on label of the jobs Anorak runs itself. No runner may register it.
const AnorakLabel = "anorak"

type Kind string

const (
	KindJob      Kind = "job"
	KindWorkflow Kind = "workflow"
	KindAgent    Kind = "agent"
	KindPrompt   Kind = "prompt"
	KindApproval Kind = "approval"
	KindTool     Kind = "tool"
	KindCustom   Kind = "custom"  // a ./nodes/<name>.yaml step
	KindUnknown  Kind = "unknown" // an anorak/ step naming no built-in node
)

var builtinKinds = map[string]Kind{"agent": KindAgent, "prompt": KindPrompt, "approval": KindApproval, "tool": KindTool}

// maxNodes bounds the YAML nodes a file may expand to through aliases.
const maxNodes = 100_000

// Pos is a 1-based line and column in the file.
type Pos struct {
	Line int `json:"line"`
	Col  int `json:"col"`
}

// Span runs from Start up to End, where the next sibling (or the parent's end) starts.
type Span struct {
	Start Pos `json:"start"`
	End   Pos `json:"end"`
}

type ValueKind string

const (
	ValueScalar ValueKind = "scalar"
	ValueList   ValueKind = "list"
	ValueMap    ValueKind = "map"
)

// Value is a YAML value as written, in file order.
type Value struct {
	Kind   ValueKind `json:"kind"`
	Scalar string    `json:"scalar,omitempty"`
	List   []Value   `json:"list,omitempty"`
	Map    []Entry   `json:"map,omitempty"`
	Span   Span      `json:"span"`
}

type Entry struct {
	Key   string `json:"key"`
	Value Value  `json:"value"`
	Span  Span   `json:"span"`
}

type Step struct {
	ID   string  `json:"id,omitempty"`
	Name string  `json:"name,omitempty"`
	Uses string  `json:"uses,omitempty"`
	Run  string  `json:"run,omitempty"`
	If   string  `json:"if,omitempty"`
	With []Entry `json:"with,omitempty"`
	Span Span    `json:"span"`
}

// Node is one job of a pipeline file.
type Node struct {
	ID      string   `json:"id"`
	Name    string   `json:"name,omitempty"`
	Kind    Kind     `json:"kind"`
	Base    Kind     `json:"base,omitempty"`   // a custom node's built-in node, from its node file
	Engine  string   `json:"engine,omitempty"` // a custom agent or prompt node's engine, when its node file writes one out
	Needs   []string `json:"needs,omitempty"`
	If      string   `json:"if,omitempty"`
	RunsOn  *Value   `json:"runs_on,omitempty"`
	Uses    string   `json:"uses,omitempty"` // a cleaned repo path for workflow and custom nodes, anorak/<kind>@v1 for built-in nodes
	With    []Entry  `json:"with,omitempty"` // job-level with: of a workflow node, the node step's with: of the others
	Secrets *Value   `json:"secrets,omitempty"`
	Outputs []Entry  `json:"outputs,omitempty"` // job-level outputs:, or with.outputs of agent and prompt nodes
	Steps   []Step   `json:"steps,omitempty"`
	At      *Point   `json:"at,omitempty"` // the canvas spot its marker comment gives
	Span    Span     `json:"span"`

	raw     *yaml.Node
	usesRaw string
	inFlow  bool // a job of a flow-style jobs: {…} mapping, whose span runs to the parent's closing brace
	cut     *ext // a flow-style job's measured text
}

// Source is the node's own text in content, the file it was parsed from.
func (n *Node) Source(content []byte) string {
	if n.cut != nil {
		return flowSource(newText(content), *n.cut)
	}
	return source(content, n.Span, n.inFlow)
}

type Wire struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Label  string `json:"label,omitempty"`
	Dashed bool   `json:"dashed,omitempty"` // the To node has an if
}

// Graph is a pipeline file read as nodes and wires.
type Graph struct {
	Path           string  `json:"path"`
	Name           string  `json:"name"`
	Description    string  `json:"description,omitempty"`
	Called         bool    `json:"called"` // declares on.workflow_call, so a workflow node can call it
	DispatchInputs []Param `json:"dispatch_inputs,omitempty"`
	CallInputs     []Param `json:"call_inputs,omitempty"`
	CallOutputs    []Entry `json:"call_outputs,omitempty"`
	CallSecrets    []Entry `json:"call_secrets,omitempty"`
	Nodes          []Node  `json:"nodes"`
	Wires          []Wire  `json:"wires"`
}

// ParseGraph reads a pipeline file. It returns the graph along with any FieldErrors, so a broken file can still be drawn.
func ParseGraph(filePath string, content []byte) (*Graph, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil, fmt.Errorf("invalid yaml: %w", err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("a pipeline file must be a mapping")
	}
	budget := maxNodes
	if err := checkAliases(&doc, map[*yaml.Node]bool{}, &budget); err != nil {
		return nil, err
	}
	root := doc.Content[0]
	end := endPos(string(content))
	t := newText(content)
	m, _ := measure(t, &doc) // nil when a layout can't be measured, and flow jobs' Source falls back
	g := &Graph{Path: filePath, Nodes: []Node{}, Wires: []Wire{}}
	var errs FieldErrors

	top := entries(root, end)
	for i, e := range top {
		val := root.Content[2*i+1]
		switch e.Key {
		case "name":
			g.Name = strings.TrimSpace(e.Value.Scalar)
		case "description":
			g.Description = strings.TrimSpace(e.Value.Scalar)
		case "on":
			g.Called = declares(val, "workflow_call")
			params, perrs := parseDispatchInputs(val)
			g.DispatchInputs = params
			errs = append(errs, perrs...)
			var cerrs FieldErrors
			g.CallInputs, cerrs = parseCallInputs(val)
			errs = append(errs, cerrs...)
			if call := entry(e.Value.Map, "workflow_call"); call != nil {
				if out := entry(call.Value.Map, "outputs"); out != nil {
					g.CallOutputs = out.Value.Map
				}
				if sec := entry(call.Value.Map, "secrets"); sec != nil {
					g.CallSecrets = sec.Value.Map
				}
			}
		case "jobs":
			if val.Kind == yaml.ScalarNode && val.ShortTag() == "!!null" { // a blank file's jobs: has no nodes yet
				continue
			}
			if val.Kind != yaml.MappingNode {
				errs = append(errs, FieldError{"jobs", "must be a mapping"})
				continue
			}
			for j, job := range entries(val, e.Value.Span.End) {
				n, nerrs := parseJob(job, val.Content[2*j+1])
				n.inFlow = val.Style&yaml.FlowStyle != 0
				if !n.inFlow {
					n.At = t.position(t.keyStart(val.Content[2*j]))
				}
				if n.inFlow && m != nil {
					n.cut = &ext{m.ext[val.Content[2*j]].start, m.ext[val.Content[2*j+1]].end}
				}
				g.Nodes = append(g.Nodes, n)
				errs = append(errs, nerrs...)
			}
		}
	}
	if g.Description == "" {
		g.Description = leadingComment(&doc, root, filePath)
	}
	g.Wires = wires(g.Nodes)
	if len(errs) > 0 {
		return g, errs
	}
	return g, nil
}

func parseJob(e Entry, raw *yaml.Node) (Node, FieldErrors) {
	n := Node{ID: e.Key, Kind: KindJob, Span: e.Span, raw: raw}
	if e.Value.Kind != ValueMap {
		return n, FieldErrors{{"jobs." + e.Key, "must be a mapping"}}
	}
	for _, f := range e.Value.Map {
		switch f.Key {
		case "name":
			n.Name = f.Value.Scalar
		case "needs":
			if f.Value.Kind == ValueScalar {
				n.Needs = []string{f.Value.Scalar}
			}
			for _, item := range f.Value.List {
				n.Needs = append(n.Needs, item.Scalar)
			}
		case "if":
			n.If = stripExpr(f.Value.Scalar)
		case "runs-on":
			n.RunsOn = &f.Value
		case "uses":
			n.usesRaw = f.Value.Scalar
		case "with":
			n.With = f.Value.Map
		case "secrets":
			n.Secrets = &f.Value
		case "outputs":
			n.Outputs = f.Value.Map
		case "steps":
			for _, item := range f.Value.List {
				n.Steps = append(n.Steps, parseStep(item))
			}
		}
	}

	switch {
	case n.usesRaw != "":
		n.Kind, n.Uses = KindWorkflow, n.usesRaw
		if p, ok := localPath(n.usesRaw); ok {
			n.Uses = p
		}
	case isAnorakRunsOn(n.RunsOn) && len(n.Steps) == 1:
		if kind, uses, ok := nodeKind(n.Steps[0].Uses); ok {
			n.Kind, n.Uses, n.With = kind, uses, n.Steps[0].With
			n.Outputs = nil
			if kind == KindAgent || kind == KindPrompt {
				var outputs [][2]string
				span := n.Span
				if out := entry(n.With, "outputs"); out != nil && out.Value.Kind == ValueScalar {
					outputs, _ = OutputLines(out.Value.Scalar)
					span = out.Value.Span
				}
				for _, o := range WithExplain(outputs, scalarOf(n.With, "explain")) {
					n.Outputs = append(n.Outputs, Entry{Key: o[0], Value: Value{Kind: ValueScalar, Scalar: o[1], Span: span}, Span: span})
				}
			}
		}
	}
	return n, nil
}

func parseStep(v Value) Step {
	s := Step{Span: v.Span}
	for _, f := range v.Map {
		switch f.Key {
		case "id":
			s.ID = f.Value.Scalar
		case "name":
			s.Name = f.Value.Scalar
		case "uses":
			s.Uses = f.Value.Scalar
		case "run":
			s.Run = f.Value.Scalar
		case "if":
			s.If = stripExpr(f.Value.Scalar)
		case "with":
			s.With = f.Value.Map
		}
	}
	return s
}

// nodeKind reads a node step's uses: anorak/<kind>@<version>, or a ./nodes/ file.
func nodeKind(uses string) (Kind, string, bool) {
	if rest, ok := strings.CutPrefix(uses, "anorak/"); ok {
		name, _, _ := strings.Cut(rest, "@")
		if kind, ok := builtinKinds[name]; ok {
			return kind, uses, true
		}
		return KindUnknown, uses, true
	}
	if p, ok := localPath(uses); ok && strings.HasPrefix(p, NodesDir+"/") && isYAML(p) {
		return KindCustom, p, true
	}
	return "", "", false
}

// BuiltinKind returns the node a step's `uses: anorak/<kind>@v1` names, KindUnknown for an unknown name, and false for any other uses.
func BuiltinKind(uses string) (Kind, bool) {
	rest, ok := strings.CutPrefix(uses, "anorak/")
	name, version, _ := strings.Cut(rest, "@")
	if !ok || version != "v1" {
		return "", false
	}
	if kind, ok := builtinKinds[name]; ok {
		return kind, true
	}
	return KindUnknown, true
}

// isNodeStep reports whether a step's uses: is reserved for runs-on: anorak jobs, valid or not.
func isNodeStep(uses string) bool {
	p, local := localPath(uses)
	return strings.HasPrefix(uses, "anorak/") || local && strings.HasPrefix(p, NodesDir+"/")
}

func isYAML(p string) bool {
	return strings.HasSuffix(p, ".yaml") || strings.HasSuffix(p, ".yml")
}

// checkAliases refuses aliases that contain themselves or expand past maxNodes, since following them would never end.
func checkAliases(n *yaml.Node, path map[*yaml.Node]bool, budget *int) error {
	if *budget--; *budget < 0 {
		return errors.New("too many aliases")
	}
	if n.Kind == yaml.AliasNode {
		if n.Alias == nil {
			return nil
		}
		if path[n.Alias] {
			return errors.New("an alias refers to itself")
		}
		path[n.Alias] = true
		defer delete(path, n.Alias)
		return checkAliases(n.Alias, path, budget)
	}
	for _, c := range n.Content {
		if err := checkAliases(c, path, budget); err != nil {
			return err
		}
	}
	return nil
}

// source is the text of content that span covers. A span on one line, like a flow-style job, is cut by column; a longer one
// starts at its first line's start, so indentation stays, and keeps its end line only when text comes before the end. In a
// flow mapping the cut also drops the closing brackets it never opened, since yaml gives start positions only.
func source(content []byte, span Span, flow bool) string {
	lines := strings.Split(string(content), "\n")
	col := func(line string, c int) int { // a 1-based column in characters to a byte offset
		runes := []rune(line)
		return len(string(runes[:min(max(c-1, 0), len(runes))]))
	}
	if span.Start.Line < 1 || span.Start.Line > len(lines) {
		return ""
	}
	if span.End.Line == span.Start.Line {
		line := lines[span.Start.Line-1]
		cut := line[col(line, span.Start.Col):col(line, span.End.Col)]
		if flow {
			return trimUnopened(cut)
		}
		return strings.TrimRight(cut, " \t")
	}
	end := min(span.End.Line, len(lines)+1)
	picked := slices.Clone(lines[span.Start.Line-1 : end-1])
	if first := picked[0]; strings.TrimSpace(first[:col(first, span.Start.Col)]) != "" {
		picked[0] = first[col(first, span.Start.Col):] // starts mid-line, after a flow mapping's brace
	}
	if end <= len(lines) {
		if head := lines[end-1][:col(lines[end-1], span.End.Col)]; strings.TrimSpace(head) != "" {
			picked = append(picked, head)
		}
	}
	if flow {
		return trimUnopened(strings.Join(picked, "\n"))
	}
	return strings.TrimRight(strings.Join(picked, "\n"), " \t\n") // a block job's brackets are its own scalars'
}

// flowSource is a flow-style job's text from its key to its value's end: from the line start when the key starts the
// line, and on to the line end when only a comment follows.
func flowSource(t *text, cut ext) string {
	start, end := cut.start, cut.end
	if t.onlySpaceBefore(start) {
		start = t.lineStart(start)
	}
	if rest := strings.TrimSpace(string(t.src[end:t.lineEnd(end)])); rest == "" || strings.HasPrefix(rest, "#") {
		end = t.lineEnd(end)
	}
	return strings.TrimRight(string(t.src[start:end]), " \t")
}

// trimUnopened drops the closing brackets a cut ends with but never opened: a flow mapping's last entry runs to the
// parent's end, since yaml gives start positions only.
func trimUnopened(s string) string {
	s = strings.TrimRight(s, ", \t\n")
	for s != "" {
		closer := s[len(s)-1:]
		opener, ok := map[string]string{"}": "{", "]": "["}[closer]
		if !ok {
			return s
		}
		if n := flowDelimiters(s); n[closer[0]] <= n[opener[0]] {
			return s
		}
		s = strings.TrimRight(s[:len(s)-1], ", \t\n")
	}
	return s
}

// flowDelimiters counts the brackets that are YAML syntax, skipping quoted scalars and comments.
func flowDelimiters(s string) map[byte]int {
	n := map[byte]int{}
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote == '"' && c == '\\':
			i++ // the escaped character
		case quote != 0:
			if c == quote {
				if quote == '\'' && i+1 < len(s) && s[i+1] == '\'' {
					i++ // '' is a quote inside a single-quoted scalar
				} else {
					quote = 0
				}
			}
		case (c == '"' || c == '\'') && startsScalar(s, i):
			quote = c
		case c == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t'):
			for i < len(s) && s[i] != '\n' {
				i++
			}
		case strings.IndexByte("{}[]", c) >= 0:
			n[c]++
		}
	}
	return n
}

// startsScalar reports whether s[i] begins a scalar, so a quote there opens a quoted one; in "don't" it's text.
func startsScalar(s string, i int) bool {
	j := i - 1
	for j >= 0 && (s[j] == ' ' || s[j] == '\t') {
		j--
	}
	return j < 0 || strings.IndexByte("{[,:-\n", s[j]) >= 0
}

// endPos is where the file ends: the start of the line after a trailing newline, else after the last character.
func endPos(s string) Pos {
	lines := strings.Count(s, "\n")
	last := strings.LastIndex(s, "\n")
	if last == len(s)-1 {
		return Pos{Line: lines + 1, Col: 1}
	}
	return Pos{Line: lines + 1, Col: utf8.RuneCountInString(s[last+1:]) + 1} // columns count characters, as yaml's do
}

// localPath returns the cleaned repo path of a local call (./x or $/x), or false for a call into another repo or out of this one.
func localPath(uses string) (string, bool) {
	rest, ok := strings.CutPrefix(uses, "./")
	if !ok {
		rest, ok = strings.CutPrefix(uses, "$/")
	}
	if !ok || strings.Contains(rest, "@") {
		return "", false
	}
	p := path.Clean(rest)
	if p == "." || p == ".." || strings.HasPrefix(p, "../") || path.IsAbs(p) {
		return "", false
	}
	return p, true
}

// IsLocalCall reports whether a workflow node's uses: is a local call (./ or $/), so Uses is a path in this repo.
func (n *Node) IsLocalCall() bool {
	_, ok := localPath(n.usesRaw)
	return ok
}

// IsPipelinePath reports whether a cleaned repo path is a pipeline file: YAML in any folder but a workflow folder,
// nodes/, runners/ or mcp/.
func IsPipelinePath(p string) bool {
	return isYAML(p) && !path.IsAbs(p) && p != ".." && !strings.HasPrefix(p, "../") && !InWorkflowDir(p) &&
		!slices.ContainsFunc([]string{NodesDir, "runners", MCPDir}, func(dir string) bool { return strings.HasPrefix(p, dir+"/") })
}

// HasJobs reports whether YAML is a mapping with a jobs: key, as every workflow is; the error says it isn't YAML at all.
func HasJobs(content []byte) (bool, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return false, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return false, nil
	}
	root := doc.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "jobs" {
			return true, nil
		}
	}
	return false, nil
}

// InWorkflowDir reports whether a cleaned repo path is under one of Gitea's workflow folders.
func InWorkflowDir(p string) bool {
	return slices.ContainsFunc(WorkflowDirs(), func(dir string) bool { return strings.HasPrefix(p, path.Clean(dir)+"/") })
}

// RunsOnLabels are a job's runs-on labels as written, nil when one is an expression or runs-on is a group
func (n *Node) RunsOnLabels() []string {
	if n.RunsOn == nil {
		return nil
	}
	items := n.RunsOn.List
	if n.RunsOn.Kind == ValueScalar {
		items = []Value{*n.RunsOn}
	} else if n.RunsOn.Kind != ValueList {
		return nil
	}
	labels := make([]string, 0, len(items))
	for _, l := range items {
		if l.Kind != ValueScalar || strings.Contains(l.Scalar, "${{") {
			return nil
		}
		labels = append(labels, l.Scalar)
	}
	return labels
}

func isAnorakRunsOn(v *Value) bool {
	if v == nil {
		return false
	}
	if v.Kind == ValueScalar {
		return strings.EqualFold(strings.TrimSpace(v.Scalar), AnorakLabel) // as the built-in runner matches it
	}
	for _, item := range v.List {
		if strings.EqualFold(strings.TrimSpace(item.Scalar), AnorakLabel) {
			return true
		}
	}
	return false
}

var outputEquals = regexp.MustCompile(`^needs\.([A-Za-z0-9_-]+)\.outputs\.([A-Za-z0-9_-]+)\s*==\s*'([^']*)'$`)

// wires draws each node's needs; unknown and repeated needs get no wire, validation reports them.
func wires(nodes []Node) []Wire {
	ids := map[string]bool{}
	for _, n := range nodes {
		ids[n.ID] = true
	}
	ws := []Wire{}
	for _, n := range nodes {
		cond := strings.TrimSpace(n.If)
		onFailure := cond == "failure()" || strings.HasPrefix(cond, "failure() &&")
		seen := map[string]bool{}
		for _, need := range n.Needs {
			if !ids[need] || need == n.ID || seen[need] {
				continue
			}
			seen[need] = true
			w := Wire{From: need, To: n.ID, Dashed: cond != ""}
			if m := outputEquals.FindStringSubmatch(cond); m != nil && m[1] == need {
				w.Label = m[2] + " = " + m[3]
			} else if onFailure {
				w.Label = "if " + need + " failed"
			}
			ws = append(ws, w)
		}
	}
	return ws
}

// stripExpr removes a ${{ }} around a whole if: expression, which Actions allows.
func stripExpr(s string) string {
	t := strings.TrimSpace(s)
	if strings.HasPrefix(t, "${{") && strings.HasSuffix(t, "}}") && strings.Count(t, "${{") == 1 {
		return strings.TrimSpace(t[3 : len(t)-2])
	}
	return t
}

// leadingComment is the text of a first comment line like "# team-a/<file>: <description>"; other comments, like a
// license header or a schema directive, aren't descriptions.
func leadingComment(doc, root *yaml.Node, filePath string) string {
	c := doc.HeadComment
	if c == "" {
		c = root.HeadComment
	}
	if c == "" && len(root.Content) > 0 {
		c = root.Content[0].HeadComment
	}
	line, _, _ := strings.Cut(strings.TrimSpace(c), "\n")
	line = strings.TrimSpace(strings.TrimLeft(line, "#"))
	if prefix, rest, ok := strings.Cut(line, ": "); ok && (prefix == filePath || prefix == path.Base(filePath)) {
		return strings.TrimSpace(rest)
	}
	return ""
}

// declares reports whether on lists event, as `on: event`, `on: [a, event]` or a mapping key.
func declares(on *yaml.Node, event string) bool {
	switch on.Kind {
	case yaml.ScalarNode:
		return on.Value == event
	case yaml.SequenceNode:
		for _, n := range on.Content {
			if n.Value == event {
				return true
			}
		}
	case yaml.MappingNode:
		return mapGet(on, event) != nil
	}
	return false
}

func parseCallInputs(on *yaml.Node) ([]Param, FieldErrors) {
	call := mapGet(on, "workflow_call")
	if call == nil || call.Kind != yaml.MappingNode {
		return nil, nil
	}
	var params []Param
	var errs FieldErrors
	if in := mapGet(call, "inputs"); in != nil && !isNull(in) {
		if in.Kind != yaml.MappingNode {
			errs = append(errs, FieldError{"on.workflow_call.inputs", "must be a mapping"})
		} else {
			for i := 0; i+1 < len(in.Content); i += 2 {
				name := in.Content[i].Value
				p, perrs := parseParam(name, in.Content[i+1])
				for _, e := range perrs {
					errs = append(errs, FieldError{"on.workflow_call." + e.Field, e.Message})
				}
				switch {
				case len(perrs) > 0:
				case p.Type == ParamChoice:
					errs = append(errs, FieldError{"on.workflow_call.inputs." + name + ".type", "a workflow_call input is boolean, number or string"})
				default:
					params = append(params, p)
				}
			}
		}
	}
	return params, errs
}

func mapGet(m *yaml.Node, key string) *yaml.Node {
	if m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func isNull(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.Tag == "!!null"
}

func pos(n *yaml.Node) Pos {
	return Pos{Line: n.Line, Col: n.Column}
}

// entries reads a mapping; each entry's span ends where the next key starts, the last one at end.
func entries(m *yaml.Node, end Pos) []Entry {
	var es []Entry
	for i := 0; i+1 < len(m.Content); i += 2 {
		next := end
		if i+2 < len(m.Content) {
			next = pos(m.Content[i+2])
		}
		k, v := m.Content[i], m.Content[i+1]
		es = append(es, Entry{Key: k.Value, Value: toValue(v, Span{pos(v), next}), Span: Span{pos(k), next}})
	}
	return es
}

func toValue(n *yaml.Node, span Span) Value {
	if n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	switch n.Kind {
	case yaml.SequenceNode:
		v := Value{Kind: ValueList, Span: span}
		for i, item := range n.Content {
			next := span.End
			if i+1 < len(n.Content) {
				next = pos(n.Content[i+1])
			}
			v.List = append(v.List, toValue(item, Span{pos(item), next}))
		}
		return v
	case yaml.MappingNode:
		return Value{Kind: ValueMap, Map: entries(n, span.End), Span: span}
	}
	return Value{Kind: ValueScalar, Scalar: n.Value, Span: span}
}

// scalarOf is the key's written-out value, else "".
func scalarOf(es []Entry, key string) string {
	if e := entry(es, key); e != nil && e.Value.Kind == ValueScalar {
		return e.Value.Scalar
	}
	return ""
}

func entry(es []Entry, key string) *Entry {
	for i := range es {
		if es[i].Key == key {
			return &es[i]
		}
	}
	return nil
}
