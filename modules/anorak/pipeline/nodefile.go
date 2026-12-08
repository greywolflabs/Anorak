// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

// NodeFileInputTypes are the types a node file's input may have.
var NodeFileInputTypes = []InputType{InputString, InputText, InputNumber, InputBoolean, InputChoice, InputList}

// reservedInputs are the step keys that say who a node runs as: a Run as OK is per use, so no node file sets or declares them.
var reservedInputs = []string{"runs-as", "when-no-starter"}

// NodeFileInput is one input a node file declares.
type NodeFileInput struct {
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	Type        InputType `json:"type"`
	Required    bool      `json:"required,omitempty"`
	Default     string    `json:"default,omitempty"`
	HasDefault  bool      `json:"has_default,omitempty"`
	Options     []string  `json:"options,omitempty"`
	Span        Span      `json:"span"`

	value Value
}

func (in NodeFileInput) spec() InputSpec {
	return InputSpec{Name: in.Name, Type: in.Type, Choices: in.Options}
}

// NodeFile is a node file of a CI repo's nodes/: a node with its own inputs, which a step uses as ./nodes/<name>.yaml.
type NodeFile struct {
	Path        string          `json:"path"`
	Name        string          `json:"name"`  // the file's stem, as uses: and + Add node name it
	Title       string          `json:"title"` // name:, else the stem
	Description string          `json:"description,omitempty"`
	Inputs      []NodeFileInput `json:"inputs"`
	Using       string          `json:"using"`
	Kind        Kind            `json:"kind,omitempty"` // the built-in node runs.using names; empty when it names none
	With        []Entry         `json:"with,omitempty"`

	top []Entry
}

// IsNodeFilePath reports whether a cleaned repo path is a node file: nodes/<name>.yaml or .yml, its name like a job's.
func IsNodeFilePath(p string) bool {
	dir, file := path.Split(p)
	if dir != NodesDir+"/" || !isYAML(file) {
		return false
	}
	return IsNodeID(strings.TrimSuffix(strings.TrimSuffix(file, ".yaml"), ".yml"))
}

// NodeFileUses returns the node file a step's uses: ./nodes/<name>.yaml names, and false for any other uses.
func NodeFileUses(uses string) (string, bool) {
	p, ok := localPath(uses)
	if !ok || !strings.HasPrefix(p, NodesDir+"/") {
		return "", false
	}
	return p, true
}

const nodeFilePlace = "node files sit directly in nodes/, named like a job: nodes/security-review.yaml"

// ParseNodeFile reads a node file. Only content that isn't a YAML mapping fails; Validate reports the rest.
func ParseNodeFile(filePath string, content []byte) (*NodeFile, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil, fmt.Errorf("invalid yaml: %w", err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("a node file must be a mapping")
	}
	budget := maxNodes
	if err := checkAliases(&doc, map[*yaml.Node]bool{}, &budget); err != nil {
		return nil, err
	}
	base := path.Base(filePath)
	nf := &NodeFile{Path: filePath, Name: strings.TrimSuffix(strings.TrimSuffix(base, ".yaml"), ".yml"), Inputs: []NodeFileInput{}}
	nf.top = entries(doc.Content[0], endPos(string(content)))
	for _, e := range nf.top {
		switch e.Key {
		case "name":
			nf.Title = strings.TrimSpace(e.Value.Scalar)
		case "description":
			nf.Description = strings.TrimSpace(e.Value.Scalar)
		case "inputs":
			for _, ie := range e.Value.Map {
				nf.Inputs = append(nf.Inputs, parseNodeFileInput(ie))
			}
		case "runs":
			if u := entry(e.Value.Map, "using"); u != nil {
				nf.Using = strings.TrimSpace(u.Value.Scalar)
				if k, ok := BuiltinKind(nf.Using); ok && k != KindUnknown {
					nf.Kind = k
				}
			}
			if w := entry(e.Value.Map, "with"); w != nil {
				nf.With = w.Value.Map
			}
		}
	}
	if nf.Title == "" {
		nf.Title = nf.Name
	}
	return nf, nil
}

func parseNodeFileInput(e Entry) NodeFileInput {
	in := NodeFileInput{Name: e.Key, Type: InputString, Span: e.Span, value: e.Value}
	for _, f := range e.Value.Map {
		switch f.Key {
		case "description":
			in.Description = strings.TrimSpace(f.Value.Scalar)
		case "type":
			in.Type = InputType(strings.TrimSpace(f.Value.Scalar))
		case "required":
			in.Required = f.Value.Scalar == "true"
		case "default":
			in.Default, in.HasDefault = f.Value.Scalar, true
		case "options":
			if f.Value.Kind == ValueList {
				for _, o := range f.Value.List {
					in.Options = append(in.Options, strings.TrimSpace(o.Scalar))
				}
			} else {
				in.Options = ListItems(f.Value.Scalar)
			}
		}
	}
	return in
}

// Top is a top-level entry of the file as written, nil when it's missing.
func (nf *NodeFile) Top(key string) *Entry {
	return entry(nf.top, key)
}

// Input is the declared input named name.
func (nf *NodeFile) Input(name string) (NodeFileInput, bool) {
	i := slices.IndexFunc(nf.Inputs, func(in NodeFileInput) bool { return in.Name == name })
	if i < 0 {
		return NodeFileInput{}, false
	}
	return nf.Inputs[i], true
}

// Outputs are what a node using the file returns: an agent or prompt node's outputs lines, a tool's result fields.
func (nf *NodeFile) Outputs(tools []ToolSpec) []string {
	var out []string
	switch nf.Kind {
	case KindAgent, KindPrompt:
		for _, l := range nf.outputLines() {
			out = append(out, l[0])
		}
	case KindTool:
		if e := entry(nf.With, "tool"); e != nil {
			if i := slices.IndexFunc(tools, func(t ToolSpec) bool { return t.Name == e.Value.Scalar }); i >= 0 {
				out = slices.Clone(tools[i].Outputs)
			}
		}
	}
	return out
}

// OutputsKnown reports whether Outputs are all the node returns: not for an MCP tool, whose result fields only its
// server knows.
func (nf *NodeFile) OutputsKnown() bool {
	e := entry(nf.With, "tool")
	return nf.Kind != KindTool || e == nil || !IsMCPToolName(e.Value.Scalar)
}

// OutputTypes are an agent or prompt node file's outputs lines as name to type.
func (nf *NodeFile) OutputTypes() map[string]string {
	types := map[string]string{}
	if nf.Kind == KindAgent || nf.Kind == KindPrompt {
		for _, l := range nf.outputLines() {
			types[l[0]] = l[1]
		}
	}
	return types
}

// outputLines are an agent or prompt node file's outputs lines as the node returns them.
func (nf *NodeFile) outputLines() [][2]string {
	var lines [][2]string
	if e := entry(nf.With, "outputs"); e != nil {
		lines, _ = OutputLines(e.Value.Scalar)
	}
	return WithExplain(lines, scalarOf(nf.With, "explain"))
}

// Validate checks a node file on its own: its keys, inputs and runs, as a step's with: is checked, and what its expressions read.
func (nf *NodeFile) Validate(opts Options) (errs, warnings []Finding) {
	if opts.Kinds == nil {
		opts.Kinds = Kinds()
	}
	if opts.Tools == nil {
		opts.Tools = Tools()
	}
	v := &validator{opts: opts, outputs: map[string]map[string]bool{}}
	if !IsNodeFilePath(nf.Path) {
		v.err("", nodeFilePlace, Span{})
	}
	for _, e := range nf.top {
		switch e.Key {
		case "name", "description":
			if e.Value.Kind != ValueScalar {
				v.err(e.Key, "must be text", e.Span)
			}
		case "inputs":
			if e.Value.Kind != ValueMap && !(e.Value.Kind == ValueScalar && e.Value.Scalar == "") {
				v.err("inputs", "must be a mapping of inputs", e.Span)
			}
		case "runs":
		default:
			v.err(e.Key, "isn't a node file key: name, description, inputs, runs", e.Span)
		}
	}
	for _, in := range nf.Inputs {
		v.nodeFileInput(in)
	}
	runs := entry(nf.top, "runs")
	if runs == nil {
		v.err("runs", "is required", Span{})
		return v.errs, v.warns
	}
	if runs.Value.Kind != ValueMap {
		v.err("runs", "must be a mapping with using: and with:", runs.Span)
		return v.errs, v.warns
	}
	for _, e := range runs.Value.Map {
		if e.Key != "using" && e.Key != "with" {
			v.err("runs."+e.Key, "isn't a runs key: using, with", e.Span)
		}
	}
	if w := entry(runs.Value.Map, "with"); w != nil && w.Value.Kind != ValueMap {
		v.err("runs.with", "must be a mapping", w.Span)
		return v.errs, v.warns
	}
	if !v.nodeFileUsing(nf, runs) {
		return v.errs, v.warns
	}
	n := &Node{ID: nf.Name, Kind: nf.Kind, Uses: nf.Using, With: nf.With, Span: runs.Span}
	for _, e := range nf.With {
		switch {
		case slices.Contains(reservedInputs, e.Key):
			v.err("runs.with."+e.Key, "set it on the step that uses the node: a Run as OK is per use", e.Span)
		case e.Key == "secrets":
			v.err("runs.with.secrets", "node files can't read secrets", e.Span)
		}
	}
	n.With = slices.DeleteFunc(slices.Clone(n.With), func(e Entry) bool {
		return slices.Contains(reservedInputs, e.Key) || e.Key == "secrets"
	})
	if nf.Kind == KindAgent || nf.Kind == KindPrompt {
		for _, l := range nf.outputLines() {
			n.Outputs = append(n.Outputs, Entry{Key: l[0], Value: Value{Kind: ValueScalar, Scalar: l[1]}})
		}
	}
	v.builtin(n, "runs")
	read := map[string]bool{}
	for _, e := range nf.With {
		if e.Value.Kind == ValueScalar {
			v.nodeFileExpr(nf, n, "runs.with."+e.Key, e.Key, e.Value.Scalar, e.Span, read)
		}
	}
	for _, in := range nf.Inputs {
		if !read[in.Name] {
			v.warn("inputs."+in.Name, "isn't read by runs.with", in.Span)
		}
	}
	return v.errs, v.warns
}

func (v *validator) nodeFileUsing(nf *NodeFile, runs *Entry) bool {
	u := entry(runs.Value.Map, "using")
	if u == nil || nf.Using == "" {
		v.err("runs.using", "is required: anorak/agent@v1, anorak/prompt@v1 or anorak/tool@v1", runs.Span)
		return false
	}
	spec, ok := v.opts.Kinds[nf.Kind]
	switch {
	case nf.Kind == KindApproval:
		v.err("runs.using", "approval nodes can't be node files: put the approval in the pipeline", u.Span)
		return false
	case !ok || spec.Uses != nf.Using:
		v.err("runs.using", fmt.Sprintf("unknown node %q", nf.Using), u.Span)
		return false
	case !spec.Implemented:
		v.errs = append(v.errs, Finding{Field: "runs.using", Message: fmt.Sprintf("%s nodes aren't available yet", nf.Kind), Code: CodeUnavailable, Span: u.Span})
		return false
	}
	return true
}

func (v *validator) nodeFileInput(in NodeFileInput) {
	f := "inputs." + in.Name
	switch {
	case !IsNodeID(in.Name):
		v.err(f, "an input name has letters, digits, - and _, and starts with a letter or _", in.Span)
	case slices.Contains(reservedInputs, in.Name):
		v.err(f, "is set on the step that uses the node, so no node file declares it", in.Span)
	}
	if in.value.Kind != ValueMap {
		v.err(f, "must be a mapping, like type: string", in.Span)
		return
	}
	for _, e := range in.value.Map {
		switch e.Key {
		case "description", "type", "required", "default":
			if e.Value.Kind != ValueScalar {
				v.err(f+"."+e.Key, "must be a single value", e.Span)
			}
		case "options":
		default:
			v.err(f+"."+e.Key, "isn't an input key: description, type, required, default, options", e.Span)
		}
	}
	if !slices.Contains(NodeFileInputTypes, in.Type) {
		v.err(f+".type", fmt.Sprintf("%q isn't one of string, text, number, boolean, choice, list", in.Type), in.Span)
		return
	}
	if r := entry(in.value.Map, "required"); r != nil && r.Value.Scalar != "true" && r.Value.Scalar != "false" {
		v.err(f+".required", "must be true or false", r.Span)
	}
	hasOptions := entry(in.value.Map, "options") != nil
	switch {
	case in.Type == InputChoice && len(in.Options) == 0:
		v.err(f+".options", "a choice input needs options", in.Span)
	case in.Type != InputChoice && hasOptions:
		v.err(f+".options", "only a choice input has options", in.Span)
	}
	if in.Required && in.HasDefault {
		v.err(f+".required", "a required input has no default", in.Span)
	}
	if !in.HasDefault {
		return
	}
	for _, body := range exprBodies(in.Default) {
		for _, root := range contextRoots(body) {
			if root == "inputs" {
				v.err(f+".default", "a default can't read other inputs", in.Span)
			} else if root != "github" {
				v.err(f+".default", fmt.Sprintf("reads %s: a default reads only github", root), in.Span)
			}
		}
	}
	if !strings.Contains(in.Default, "${{") && in.Default != "" {
		if msg := checkScalar(in.spec(), in.Default); msg != "" {
			v.err(f+".default", msg, in.Span)
		}
	}
}

// nodeFileExpr checks what one runs.with value reads: declared inputs and github, and in a fail-if the node's outputs too.
func (v *validator) nodeFileExpr(nf *NodeFile, n *Node, field, key, val string, span Span, read map[string]bool) {
	bodies := exprBodies(val)
	if len(bodies) == 0 && key == "fail-if" {
		bodies = []string{val}
	}
	allowed := []string{"inputs", "github"}
	if key == "fail-if" {
		allowed = append(allowed, "outputs")
	}
	for _, body := range bodies {
		for _, root := range contextRoots(body) {
			if !slices.Contains(allowed, root) {
				v.err(field, fmt.Sprintf("reads %s: a node file reads only inputs and github, so pass anything else in as an input", root), span)
			}
		}
		for _, r := range refs(body, "inputs") {
			switch _, ok := nf.Input(r.Output); {
			case r.Dynamic:
				v.err(field, "reads inputs with a computed key: name the input, like inputs.pr", span)
			case !ok:
				v.err(field, fmt.Sprintf("reads inputs.%s, which isn't declared", r.Output), span)
			default:
				read[r.Output] = true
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

// contextRoots lists the contexts an expression body reads: the names that start a property chain, lowercased, not
// functions, literals or properties.
func contextRoots(expr string) []string {
	var roots []string
	for i := 0; i < len(expr); {
		c := expr[i]
		switch {
		case c == '\'':
			i = skipString(expr, i)
		case c >= '0' && c <= '9':
			for i < len(expr) && (isIdent(expr[i]) || expr[i] == '.') {
				i++ // a number, like 1.5 or 0xff
			}
		case isIdentStart(c):
			j := i
			for j < len(expr) && isIdent(expr[j]) {
				j++
			}
			k := j
			for k < len(expr) && expr[k] == ' ' {
				k++
			}
			word := strings.ToLower(expr[i:j])
			isCall := k < len(expr) && expr[k] == '('
			if !afterDot(expr, i) && !isCall && !slices.Contains([]string{"true", "false", "null", "nan", "infinity"}, word) && !slices.Contains(roots, word) {
				roots = append(roots, word)
			}
			i = j
		default:
			i++
		}
	}
	return roots
}

// custom checks a ./nodes/<name>.yaml step: that its node file is valid, and its with: against the file's inputs.
func (v *validator) custom(n *Node) {
	f := "jobs." + n.ID + ".steps[0]"
	if !IsNodeFilePath(n.Uses) {
		v.err(f+".uses", nodeFilePlace, n.Span)
		return
	}
	if v.opts.Read == nil {
		return
	}
	nf, msg := v.nodeFile(n.Uses)
	if nf == nil {
		v.err(f+".uses", msg, n.Span)
		return
	}
	if msg != "" {
		v.err(f+".uses", msg, n.Span)
	}
	if nf.OutputsKnown() {
		v.outputs[n.ID] = map[string]bool{}
		for _, o := range nf.Outputs(v.opts.Tools) {
			v.outputs[n.ID][o] = true
		}
	}
	for _, in := range nf.Inputs {
		if in.Required && entry(n.With, in.Name) == nil {
			v.err(f+".with."+in.Name, "is required by "+n.Uses, n.Span)
		}
	}
	runsAs := v.opts.Kinds[nf.Kind]
	for _, e := range n.With {
		if in, ok := nf.Input(e.Key); ok {
			if msg := checkInput(in.spec(), e.Value); msg != "" {
				v.err(f+".with."+e.Key, msg, e.Span)
			}
			continue
		}
		if spec, ok := runsAs.input(e.Key); ok && slices.Contains(reservedInputs, e.Key) {
			if msg := checkInput(spec, e.Value); msg != "" {
				v.err(f+".with."+e.Key, msg, e.Span)
			}
			continue
		}
		v.err(f+".with."+e.Key, "isn't an input of "+n.Uses, e.Span)
	}
}

// nodeFile reads a node file once per validation. msg says what's wrong with it; nf is nil when it can't be read at all.
func (v *validator) nodeFile(p string) (nf *NodeFile, msg string) {
	if v.nodeFiles == nil {
		v.nodeFiles = map[string]nodeFileResult{}
	}
	if r, ok := v.nodeFiles[p]; ok {
		return r.nf, r.msg
	}
	defer func() { v.nodeFiles[p] = nodeFileResult{nf, msg} }()
	content, err := v.opts.Read(p)
	if err != nil {
		return nil, p + " doesn't exist"
	}
	nf, err = ParseNodeFile(p, content)
	if err != nil {
		return nil, fmt.Sprintf("%s isn't a valid node file: %v", p, err)
	}
	errs, _ := nf.Validate(Options{Kinds: v.opts.Kinds, Tools: v.opts.Tools, Read: v.opts.Read})
	if len(errs) == 0 {
		return nf, ""
	}
	msg = fmt.Sprintf("%s has problems: %s", p, errs[0].Message)
	if errs[0].Field != "" {
		msg = fmt.Sprintf("%s has problems: %s %s", p, errs[0].Field, errs[0].Message)
	}
	if len(errs) > 1 {
		msg += fmt.Sprintf(" (and %d more)", len(errs)-1)
	}
	return nf, msg
}

type nodeFileResult struct {
	nf  *NodeFile
	msg string
}

// ResolveNodeFiles sets Base on the graph's custom nodes whose node file names a built-in node, for the canvas and Run as.
func (g *Graph) ResolveNodeFiles(read Reader) {
	if read == nil {
		return
	}
	for i := range g.Nodes {
		n := &g.Nodes[i]
		if n.Kind != KindCustom || !IsNodeFilePath(n.Uses) {
			continue
		}
		if content, err := read(n.Uses); err == nil {
			if nf, err := ParseNodeFile(n.Uses, content); err == nil {
				n.Base = nf.Kind
				if e := entry(nf.With, "engine"); e != nil && (nf.Kind == KindAgent || nf.Kind == KindPrompt) && !strings.Contains(e.Value.Scalar, "${{") {
					n.Engine = strings.TrimSpace(e.Value.Scalar)
				}
			}
		}
	}
}

// RunKind is the built-in node a node runs as: its kind, or a custom node's base.
func (n *Node) RunKind() Kind {
	if n.Kind == KindCustom {
		return n.Base
	}
	return n.Kind
}

// MergeInputs gives each declared input its value: the step's when it sets the key, even to "", else the default (through
// evalDefault), else "". step holds the step's with:, evaluated, without runs-as and when-no-starter.
func (nf *NodeFile) MergeInputs(step map[string]string, evalDefault func(string) (string, error)) (map[string]string, error) {
	for k := range step {
		if _, ok := nf.Input(k); !ok {
			return nil, fmt.Errorf("with.%s isn't an input of %s", k, nf.Path)
		}
	}
	out := make(map[string]string, len(nf.Inputs))
	for _, in := range nf.Inputs {
		val, set := step[in.Name]
		if !set && in.HasDefault {
			var err error
			if val, err = evalDefault(in.Default); err != nil {
				return nil, fmt.Errorf("%s: inputs.%s.default: %w", nf.Path, in.Name, err)
			}
		}
		if in.Required && strings.TrimSpace(val) == "" {
			return nil, fmt.Errorf("with.%s is required by %s", in.Name, nf.Path)
		}
		if val != "" {
			if msg := checkScalar(in.spec(), val); msg != "" {
				return nil, fmt.Errorf("with.%s %s (%s)", in.Name, msg, nf.Path)
			}
		}
		out[in.Name] = val
	}
	return out, nil
}

// CheckResolved checks a node's inputs once their expressions are evaluated, against the kind's inputs and its tool's
// fields, as the editor checks written-out values. Conditions and outputs lines stay as written, so it skips those.
func CheckResolved(kind Kind, values map[string]string) error {
	spec := Kinds()[kind]
	var tool ToolSpec
	if kind == KindTool {
		i := slices.IndexFunc(Tools(), func(t ToolSpec) bool { return t.Name == values["tool"] })
		if i >= 0 {
			tool = Tools()[i]
		}
	}
	names := make([]string, 0, len(values))
	for k := range values {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		val := values[k]
		in, ok := spec.input(k)
		if kind == KindTool && k == "tool" && IsMCPToolName(val) {
			if msg := CheckMCPToolName(val); msg != "" {
				return fmt.Errorf("with.tool %s", msg)
			}
			continue
		}
		if kind == KindAgent && k == "tools" {
			for _, item := range ListItems(val) {
				if IsMCPToolName(item) {
					if msg := CheckMCPToolName(item); msg != "" {
						return fmt.Errorf("with.tools %s", msg)
					}
				} else if len(in.Choices) > 0 && !slices.Contains(in.Choices, item) {
					return fmt.Errorf("with.tools %q is not one of %s", item, strings.Join(in.Choices, ", "))
				}
			}
			continue
		}
		if !ok {
			fld, ok := tool.Field(k)
			if !ok {
				continue // the executor refuses what it doesn't take
			}
			in = InputSpec{Name: fld.Name, Type: fld.Type, Choices: fld.Choices}
		}
		if val == "" || in.Type == InputCondition || in.Type == InputOutputs {
			continue
		}
		if msg := checkScalar(in, val); msg != "" {
			return fmt.Errorf("with.%s %s", k, msg)
		}
	}
	return nil
}

// SetNodeFileUses points a custom node at another node file, as renaming that file does. The path is written clean.
func SetNodeFileUses(content []byte, id, nodeFile string) ([]byte, error) {
	e, err := open(content, "jobs."+id+".steps[0].uses")
	if err != nil {
		return nil, err
	}
	_, job, n, err := e.job(id)
	if err != nil {
		return nil, err
	}
	i := keyIndex(job, "steps")
	if n.Kind != KindCustom || !IsNodeFilePath(nodeFile) || i < 0 || len(job.Content[i+1].Content) == 0 {
		return nil, fmt.Errorf("%s doesn't use a node file", id)
	}
	step := job.Content[i+1].Content[0]
	prefix := "./"
	if strings.HasPrefix(n.Steps[0].Uses, "$/") { // keep the step's own way of naming the repo's root
		prefix = "$/"
	}
	if err := e.setKey(step, wantStep(e.wantJob(id)), "uses", prefix+nodeFile, -1); err != nil {
		return nil, err
	}
	return e.finish()
}

// BlankNodeFile is a new node file of an agent, prompt or tool node that validates as it is: its name and the kind's
// required fields.
func BlankNodeFile(p string, kind Kind) ([]byte, error) {
	var with string
	switch kind {
	case KindAgent:
		with = "    engine: claude\n    prompt: Say what this node does.\n"
	case KindPrompt:
		with = "    engine: claude\n    prompt: Say what this node returns.\n    outputs: |\n      result: text\n"
	case KindTool:
		with = "    tool: comment_on_pull_request\n    number: ${{ github.event.pull_request.number }}\n    body: Hello from Anorak\n"
	default:
		return nil, fmt.Errorf("a node file is an agent, prompt or tool node, not %q", kind)
	}
	name, _ := yaml.Marshal(map[string]string{"name": strings.TrimSuffix(strings.TrimSuffix(path.Base(p), ".yaml"), ".yml")})
	return fmt.Appendf(name, "runs:\n  using: anorak/%s@v1\n  with:\n%s", kind, with), nil
}
