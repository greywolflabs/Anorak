// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"

	"go.yaml.in/yaml/v4"
)

// MaxNodeEditOps is how many edits one request to the node editor may carry.
const MaxNodeEditOps = 20

// MaxPipelineFileSize is the largest pipeline file the builder reads or the node editor writes.
const MaxPipelineFileSize = maxPipelineFileSize

// ErrNodeGone is a node editor request for a node the draft no longer has.
var ErrNodeGone = errors.New("the node isn't in the file any more")

// NodeEditOp is one edit of the node page, applied with the pipeline package's edit functions.
type NodeEditOp struct {
	Op       string             `json:"op"`
	Field    string             `json:"field,omitempty"`
	Value    string             `json:"value,omitempty"`
	Needs    []string           `json:"needs,omitempty"`
	Rows     []pipeline.CondRow `json:"rows,omitempty"`
	Index    int                `json:"index,omitempty"`
	To       int                `json:"to,omitempty"`
	Disabled bool               `json:"disabled,omitempty"`
	Step     *NodeNewStep       `json:"step,omitempty"`
	Text     string             `json:"text,omitempty"`
}

type NodeNewStep struct {
	Name string `json:"name,omitempty"`
	Uses string `json:"uses,omitempty"`
	Run  string `json:"run,omitempty"`
}

// nodeOutputTypes is the node's outputs as name to type, for its fail-if row.
func nodeOutputTypes(content []byte, id string) map[string]string {
	g, _ := pipeline.ParseGraph("", content) // a file with field errors still has its nodes
	if g == nil {
		return nil
	}
	for _, n := range g.Nodes {
		if n.ID == id {
			return pipeline.OutputTypesOf(n.Outputs)
		}
	}
	return nil
}

// ApplyNodeEdits applies the page's edits to the node in order. A refused edit returns its *pipeline.EditError or error
// as it is, for the page to show on the field; the result is checked against the file size limit after every edit.
func ApplyNodeEdits(content []byte, node string, ops []NodeEditOp) ([]byte, error) {
	if len(ops) > MaxNodeEditOps {
		return nil, fmt.Errorf("at most %d edits at once", MaxNodeEditOps)
	}
	for _, op := range ops {
		var err error
		switch op.Op {
		case "set_field":
			content, err = pipeline.SetField(content, node, op.Field, op.Value)
		case "remove_field":
			content, err = pipeline.RemoveField(content, node, op.Field)
		case "set_needs":
			content, err = pipeline.SetNeeds(content, node, op.Needs)
		case "set_if":
			var cond string
			if cond, err = pipeline.CondText(op.Rows); err == nil {
				content, err = pipeline.SetIf(content, node, cond)
			}
		case "set_fail_if":
			cond := op.Value
			if op.Rows != nil {
				cond, err = pipeline.FailIfText(op.Rows, nodeOutputTypes(content, node))
			}
			if err == nil {
				content, err = pipeline.SetFailIf(content, node, cond)
			}
		case "add_step":
			if op.Step == nil {
				return nil, errors.New("add_step needs a step")
			}
			content, err = pipeline.AddStep(content, node, op.Index, pipeline.NewStep{Name: op.Step.Name, Uses: op.Step.Uses, Run: op.Step.Run})
		case "move_step":
			content, err = pipeline.MoveStep(content, node, op.Index, op.To)
		case "remove_step":
			content, err = pipeline.RemoveStep(content, node, op.Index)
		case "disable_step":
			content, err = pipeline.DisableStep(content, node, op.Index, op.Disabled)
		case "duplicate_step":
			content, err = pipeline.DuplicateStep(content, node, op.Index)
		case "set_step_field":
			content, err = pipeline.SetStepField(content, node, op.Index, op.Field, op.Value)
		case "set_step_kind":
			content, err = pipeline.SetStepKind(content, node, op.Index, op.Field, op.Value)
		case "remove_step_field":
			content, err = pipeline.RemoveStepField(content, node, op.Index, op.Field)
		case "replace_node":
			content, err = pipeline.ReplaceNode(content, node, op.Text)
		default:
			return nil, fmt.Errorf("unknown edit %q", op.Op)
		}
		if err != nil {
			return nil, err
		}
		if len(content) > maxPipelineFileSize {
			return nil, ErrPipelineFileTooLarge
		}
	}
	return content, nil
}

// NodeView is one node of a pipeline file as the node page's form shows it.
type NodeView struct {
	ID       string             `json:"id"`
	Kind     pipeline.Kind      `json:"kind"`
	Uses     string             `json:"uses,omitempty"`
	Engine   string             `json:"engine,omitempty"`
	Needs    []string           `json:"needs"`
	If       string             `json:"if,omitempty"`
	IfRows   []pipeline.CondRow `json:"if_rows"`
	IfRaw    bool               `json:"if_raw,omitempty"` // the rows can't show the if, so it stays YAML
	MayNeed  []string           `json:"may_need"`         // nodes Runs after may add without a cycle
	Values   []NodeValue        `json:"values"`
	Job      *NodeJobView       `json:"job,omitempty"`
	Workflow *NodeWorkflowView  `json:"workflow,omitempty"`
	Inputs   []NodeInput        `json:"inputs,omitempty"` // a built-in kind's inputs from the registry, a tool's fields, then the ones neither lists
	NodeFile *NodeFileRef       `json:"node_file,omitempty"`
	// FailIfRows is an agent or prompt node's fail-if as the page's row; FailIfRaw when the row can't show it
	FailIfRows []pipeline.CondRow `json:"fail_if_rows,omitempty"`
	FailIfRaw  bool               `json:"fail_if_raw,omitempty"`
	ExtraKeys  []string           `json:"extra_keys,omitempty"` // keys the form doesn't show, kept as YAML
	YAML       string             `json:"yaml"`
	YAMLError  string             `json:"yaml_error,omitempty"` // why the YAML pane can't be edited
	Findings   []NodeFinding      `json:"findings"`
}

// NodeFileRef is the node file a custom node uses. Problem says why it doesn't read or validate.
type NodeFileRef struct {
	Path        string        `json:"path"`
	Title       string        `json:"title,omitempty"`
	Description string        `json:"description,omitempty"`
	Kind        pipeline.Kind `json:"kind,omitempty"`
	Outputs     []string      `json:"outputs,omitempty"`
	Problem     string        `json:"problem,omitempty"`
}

// NodeValue is a value Insert value offers: github.*, an output of a direct need, or of a node further up, which joins
// Runs after when picked.
type NodeValue struct {
	Expr   string `json:"expr"`
	Node   string `json:"node,omitempty"`
	Output string `json:"output,omitempty"`
	Direct bool   `json:"direct,omitempty"`
}

type NodeJobView struct {
	RunsOn    string `json:"runs_on"`
	RunsOnRaw bool   `json:"runs_on_raw,omitempty"` // a list, group or expression the select can't show
	// RunsOnLabels are runs-on's labels, none when one is an expression or it's a group: what a runner template matches
	RunsOnLabels []string       `json:"runs_on_labels,omitempty"`
	Labels       []string       `json:"labels"`
	Timeout      string         `json:"timeout"` // timeout-minutes as written
	Steps        []NodeStepView `json:"steps"`
}

type NodeStepView struct {
	Name     string      `json:"name,omitempty"`
	ID       string      `json:"id,omitempty"`
	Uses     string      `json:"uses,omitempty"`
	Run      string      `json:"run,omitempty"`
	If       string      `json:"if,omitempty"` // its own condition, without what switching it off adds
	Disabled bool        `json:"disabled,omitempty"`
	With     []NodeInput `json:"with,omitempty"` // the action's inputs in its order, then with: keys it doesn't list
	// InputsNote says why an action step shows only its with: keys: none (it declares no inputs) or unreadable
	InputsNote string `json:"inputs_note,omitempty"`
}

type NodeWorkflowView struct {
	Uses   string      `json:"uses"`
	Files  []string    `json:"files"` // the CI repo's other pipeline files it may call
	Inputs []NodeInput `json:"inputs"`
}

// NodeInput is one field of the form: a registry input, a workflow_call input or a step's with: entry, with its value.
type NodeInput struct {
	pipeline.InputSpec
	Value string `json:"value"`
	Set   bool   `json:"set,omitempty"`
	Raw   bool   `json:"raw,omitempty"` // a list or mapping, kept as YAML
	// FromAction marks an input the step's action declares in its action.yml
	FromAction bool `json:"from_action,omitempty"`
	ToolField  bool `json:"tool_field,omitempty"` // a field of the tool node's tool
	Extra      bool `json:"extra,omitempty"`      // a built-in node's with: entry that neither its kind nor its tool lists
}

type NodeFinding struct {
	pipeline.Finding
	Warning bool `json:"warning,omitempty"`
}

// githubValues are the github.* values Insert value lists first.
var githubValues = []string{"github.sha", "github.ref_name", "github.event_name", "github.actor", "github.repository", "github.event.pull_request.number"}

// shownJobKeys are the job keys the form shows; others are listed as kept in YAML.
var shownJobKeys = []string{"name", "needs", "if", "runs-on", "timeout-minutes", "steps", "uses", "with"}

// NodeViewInput is what BuildNodeView reads: the (draft) file, the reader and labels at the ref's commit, and the CI
// repo's pipeline files for the workflow card.
type NodeViewInput struct {
	File    string
	Content []byte
	Node    string
	Read    pipeline.Reader
	Labels  pipeline.Labels
	Files   []string
	// ActionInputs looks up the inputs of the actions a job's steps use; nil leaves steps with their with: keys only
	ActionInputs func(uses []string) map[string]ActionInputs
}

// BuildNodeView reads one node of a file for the form, with this node's findings. ErrNodeGone when it isn't there.
func BuildNodeView(in NodeViewInput) (*NodeView, error) {
	g, parseErr := pipeline.ParseGraph(in.File, in.Content)
	if g == nil {
		return nil, parseErr
	}
	i := slices.IndexFunc(g.Nodes, func(n pipeline.Node) bool { return n.ID == in.Node })
	if i < 0 {
		return nil, ErrNodeGone
	}
	n := &g.Nodes[i]
	var decoded struct {
		Jobs map[string]map[string]any `yaml:"jobs"`
	}
	_ = yaml.Unmarshal(in.Content, &decoded)
	raw := decoded.Jobs[n.ID]

	v := &NodeView{ID: n.ID, Kind: n.Kind, Uses: n.Uses, Needs: n.Needs, If: n.If, IfRows: []pipeline.CondRow{}}
	if v.Needs == nil {
		v.Needs = []string{}
	}
	rows, ok := pipeline.CondRows(n.If)
	v.IfRows, v.IfRaw = rows, !ok
	if v.IfRows == nil {
		v.IfRows = []pipeline.CondRow{}
	}
	v.MayNeed, v.Values = relatives(g, n, in.Read)
	for k := range raw {
		if !slices.Contains(shownJobKeys, k) {
			v.ExtraKeys = append(v.ExtraKeys, k)
		}
	}
	slices.Sort(v.ExtraKeys)

	switch n.Kind {
	case pipeline.KindJob:
		v.Job = jobView(n, raw, in.Labels, in.ActionInputs)
	case pipeline.KindWorkflow:
		v.Workflow = workflowView(n, in)
	case pipeline.KindCustom:
		v.Inputs, v.NodeFile = customInputs(n, in.Read, &v.ExtraKeys)
	default:
		v.Inputs, v.Engine = builtinInputs(n, &v.ExtraKeys)
		if n.Kind == pipeline.KindAgent || n.Kind == pipeline.KindPrompt {
			if e, ok := findEntry(n.With, "fail-if"); ok {
				v.FailIfRows, ok = pipeline.FailIfRows(e.Value.Scalar, pipeline.OutputTypesOf(n.Outputs))
				v.FailIfRaw = !ok || e.Value.Kind != pipeline.ValueScalar
			}
		}
	}

	if text, err := pipeline.NodeText(in.Content, n.ID); err != nil {
		v.YAML, v.YAMLError = n.Source(in.Content), err.Error()
	} else {
		v.YAML = text
	}

	var errs, warns []pipeline.Finding
	if fieldErrs, ok := errors.AsType[pipeline.FieldErrors](parseErr); ok {
		for _, fe := range fieldErrs {
			errs = append(errs, pipeline.Finding{Field: fe.Field, Message: fe.Message})
		}
	}
	verrs, warns := g.Validate(pipeline.Options{Read: in.Read, Labels: in.Labels, CallsAbove: 1})
	errs = append(errs, verrs...)
	v.Findings = []NodeFinding{}
	mine := func(f pipeline.Finding) bool {
		return f.Field == "jobs."+n.ID || strings.HasPrefix(f.Field, "jobs."+n.ID+".")
	}
	for _, f := range errs {
		if mine(f) {
			v.Findings = append(v.Findings, NodeFinding{Finding: f})
		}
	}
	for _, f := range warns {
		if mine(f) {
			v.Findings = append(v.Findings, NodeFinding{Finding: f, Warning: true})
		}
	}
	return v, nil
}

// relatives lists the nodes Runs after may add (not this one, not one that needs it, directly or not), and the values
// Insert value offers: github.*, the direct needs' outputs, then the outputs of the nodes further up.
func relatives(g *pipeline.Graph, n *pipeline.Node, read pipeline.Reader) ([]string, []NodeValue) {
	byID := map[string]*pipeline.Node{}
	for i := range g.Nodes {
		byID[g.Nodes[i].ID] = &g.Nodes[i]
	}
	descendant := map[string]bool{}
	var down func(id string)
	down = func(id string) {
		for _, m := range g.Nodes {
			if slices.Contains(m.Needs, id) && !descendant[m.ID] {
				descendant[m.ID] = true
				down(m.ID)
			}
		}
	}
	down(n.ID)
	mayNeed := []string{}
	for _, m := range g.Nodes {
		if m.ID != n.ID && !descendant[m.ID] && !slices.Contains(n.Needs, m.ID) {
			mayNeed = append(mayNeed, m.ID)
		}
	}

	values := make([]NodeValue, 0, len(githubValues))
	for _, e := range githubValues {
		values = append(values, NodeValue{Expr: e})
	}
	ancestor := map[string]bool{n.ID: true}
	var order []string
	var up func(id string)
	up = func(id string) {
		m := byID[id]
		if m == nil {
			return
		}
		for _, need := range m.Needs {
			if !ancestor[need] && byID[need] != nil {
				ancestor[need] = true
				order = append(order, need)
				up(need)
			}
		}
	}
	up(n.ID)
	add := func(id string, direct bool) {
		for _, o := range declaredOutputs(byID[id], read) {
			values = append(values, NodeValue{Expr: "needs." + id + ".outputs." + o, Node: id, Output: o, Direct: direct})
		}
	}
	for _, id := range order {
		if slices.Contains(n.Needs, id) {
			add(id, true)
		}
	}
	for _, id := range order {
		if !slices.Contains(n.Needs, id) {
			add(id, false)
		}
	}
	return mayNeed, values
}

// declaredOutputs are the outputs a node declares: a job's outputs:, an agent or prompt node's outputs input, a built-in
// kind's fixed ones, or a workflow node's callee's.
func declaredOutputs(n *pipeline.Node, read pipeline.Reader) []string {
	var outs []string
	switch n.Kind {
	case pipeline.KindJob, pipeline.KindAgent, pipeline.KindPrompt:
		for _, e := range n.Outputs {
			outs = append(outs, e.Key)
		}
	case pipeline.KindWorkflow:
		if callee := readCallee(n.Uses, read); callee != nil {
			for _, e := range callee.CallOutputs {
				outs = append(outs, e.Key)
			}
		}
	case pipeline.KindTool:
		if e, ok := findEntry(n.With, "tool"); ok {
			t, _ := pipeline.LookupTool(e.Value.Scalar)
			outs = t.Outputs
		}
	default:
		outs = pipeline.Kinds()[n.Kind].Outputs
	}
	return outs
}

// readCallee parses a workflow node's callee, a file of the CI repo; Uses holds its cleaned path.
func readCallee(uses string, read pipeline.Reader) *pipeline.Graph {
	if read == nil || strings.Contains(uses, "@") {
		return nil
	}
	content, err := read(uses)
	if err != nil {
		return nil
	}
	g, _ := pipeline.ParseGraph(uses, content)
	return g
}

func scalar(v *pipeline.Value) (string, bool) {
	if v == nil {
		return "", true
	}
	return v.Scalar, v.Kind == pipeline.ValueScalar
}

func jobView(n *pipeline.Node, raw map[string]any, labels pipeline.Labels, lookup func([]string) map[string]ActionInputs) *NodeJobView {
	j := &NodeJobView{Labels: append([]string{}, labels.Names...), Steps: []NodeStepView{}}
	var ok bool
	j.RunsOn, ok = scalar(n.RunsOn)
	j.RunsOnRaw = !ok || strings.Contains(j.RunsOn, "${{")
	j.RunsOnLabels = n.RunsOnLabels()
	slices.Sort(j.Labels)
	j.Labels = slices.Compact(j.Labels)
	if t, ok := raw["timeout-minutes"]; ok {
		j.Timeout = fmt.Sprint(t)
	}
	var actions map[string]ActionInputs
	if lookup != nil {
		var uses []string
		for _, s := range n.Steps {
			if s.Uses != "" {
				uses = append(uses, s.Uses)
			}
		}
		actions = lookup(uses)
	}
	for _, s := range n.Steps {
		sv := NodeStepView{Name: s.Name, ID: s.ID, Uses: s.Uses, Run: s.Run, If: s.Cond(), Disabled: s.Disabled()}
		a := actions[s.Uses]
		if a.Status == "none" || a.Status == "unreadable" {
			sv.InputsNote = a.Status
		}
		set := map[string]pipeline.Entry{}
		for _, e := range s.With {
			set[e.Key] = e
		}
		for _, spec := range a.Inputs {
			in := NodeInput{InputSpec: spec, FromAction: true}
			if e, ok := set[spec.Name]; ok {
				in.Value, in.Set = e.Value.Scalar, true
				in.Raw = e.Value.Kind != pipeline.ValueScalar
				delete(set, spec.Name)
			}
			sv.With = append(sv.With, in)
		}
		for _, e := range s.With {
			if _, left := set[e.Key]; left {
				sv.With = append(sv.With, entryInput(e))
			}
		}
		j.Steps = append(j.Steps, sv)
	}
	return j
}

func entryInput(e pipeline.Entry) NodeInput {
	val, ok := scalar(&e.Value)
	return NodeInput{InputSpec: pipeline.InputSpec{Name: e.Key, Type: pipeline.InputString}, Value: val, Set: true, Raw: !ok}
}

func workflowView(n *pipeline.Node, in NodeViewInput) *NodeWorkflowView {
	w := &NodeWorkflowView{Uses: n.Uses, Files: []string{}, Inputs: []NodeInput{}}
	if !strings.Contains(n.Uses, "@") {
		w.Uses = "./" + n.Uses
	}
	for _, f := range in.Files {
		if f != in.File {
			w.Files = append(w.Files, "./"+f)
		}
	}
	set := map[string]pipeline.Entry{}
	for _, e := range n.With {
		set[e.Key] = e
	}
	if callee := readCallee(n.Uses, in.Read); callee != nil {
		for _, p := range callee.CallInputs {
			in := NodeInput{InputSpec: pipeline.InputSpec{Name: p.Name, Description: p.Description, Type: paramInput(p.Type), Required: p.Required, Default: p.Default, Choices: p.Choices}}
			if e, ok := set[p.Name]; ok {
				in.Value, in.Set = e.Value.Scalar, true
				in.Raw = e.Value.Kind != pipeline.ValueScalar
				delete(set, p.Name)
			}
			w.Inputs = append(w.Inputs, in)
		}
	}
	for _, e := range n.With {
		if _, left := set[e.Key]; left {
			w.Inputs = append(w.Inputs, entryInput(e))
		}
	}
	return w
}

func paramInput(t pipeline.ParamType) pipeline.InputType {
	switch t {
	case pipeline.ParamBoolean:
		return pipeline.InputBoolean
	case pipeline.ParamNumber:
		return pipeline.InputNumber
	}
	return pipeline.InputString
}

// customInputs are a custom node's node file inputs with the step's values, then its Run as inputs, then the with:
// entries the file doesn't declare. An unreadable node file leaves every entry as an extra one.
func customInputs(n *pipeline.Node, read pipeline.Reader, extra *[]string) ([]NodeInput, *NodeFileRef) {
	ref := &NodeFileRef{Path: n.Uses}
	set := map[string]pipeline.Entry{}
	for _, e := range n.With {
		set[e.Key] = e
	}
	var inputs []NodeInput
	var nf *pipeline.NodeFile
	content, err := []byte(nil), errors.New("no reader")
	if read != nil {
		content, err = read(n.Uses)
	}
	if err != nil {
		ref.Problem = n.Uses + " isn't in this branch"
	} else if nf, err = pipeline.ParseNodeFile(n.Uses, content); err != nil {
		ref.Problem = err.Error()
	} else {
		ref.Title, ref.Description, ref.Kind, ref.Outputs = nf.Title, nf.Description, nf.Kind, nf.Outputs(pipeline.Tools())
		if errs, _ := nf.Validate(pipeline.Options{}); len(errs) > 0 {
			ref.Problem = strings.TrimSpace(errs[0].Field + " " + errs[0].Message)
		}
		for _, fi := range nf.Inputs {
			spec := pipeline.InputSpec{Name: fi.Name, Description: fi.Description, Type: fi.Type, Required: fi.Required, Default: fi.Default, Choices: fi.Options}
			inputs = append(inputs, withValue(NodeInput{InputSpec: spec}, set))
		}
		if pipeline.TakesRunAs(nf.Kind) {
			for _, s := range pipeline.Kinds()[nf.Kind].Inputs {
				if s.Name == "runs-as" || s.Name == "when-no-starter" {
					inputs = append(inputs, withValue(NodeInput{InputSpec: s}, set))
				}
			}
		}
	}
	for _, e := range n.With {
		if _, left := set[e.Key]; left {
			in := entryInput(e)
			in.Extra = nf != nil
			inputs = append(inputs, in)
		}
	}
	if len(n.Steps) == 1 {
		for _, k := range stepExtraKeys(n.Steps[0]) {
			*extra = append(*extra, "steps[0]."+k)
		}
	}
	return inputs, ref
}

// builtinInputs are a built-in node's registry inputs with their values, a tool node's tool's fields, then the with:
// entries neither lists.
func builtinInputs(n *pipeline.Node, extra *[]string) ([]NodeInput, string) {
	set := map[string]pipeline.Entry{}
	for _, e := range n.With {
		set[e.Key] = e
	}
	var inputs []NodeInput
	spec, known := pipeline.Kinds()[n.Kind]
	if known && n.Uses == spec.Uses {
		for _, s := range spec.Inputs {
			inputs = append(inputs, withValue(NodeInput{InputSpec: s}, set))
		}
	}
	if e, ok := findEntry(n.With, "tool"); ok && n.Kind == pipeline.KindTool && known && n.Uses == spec.Uses {
		tool, _ := pipeline.LookupTool(e.Value.Scalar)
		for _, f := range tool.Fields {
			spec := pipeline.InputSpec{Name: f.Name, Description: f.Description, Type: f.Type, Required: f.Required, Choices: f.Choices}
			inputs = append(inputs, withValue(NodeInput{InputSpec: spec, ToolField: true}, set))
		}
	}
	for _, e := range n.With {
		if _, left := set[e.Key]; left {
			in := entryInput(e)
			in.Extra = known
			inputs = append(inputs, in)
		}
	}
	engine := ""
	if e, ok := findEntry(n.With, "engine"); ok {
		engine = e.Value.Scalar
	}
	if len(n.Steps) == 1 {
		for _, k := range stepExtraKeys(n.Steps[0]) {
			*extra = append(*extra, "steps[0]."+k)
		}
	}
	return inputs, engine
}

// withValue gives an input its with: value, taking the entry out of set.
func withValue(in NodeInput, set map[string]pipeline.Entry) NodeInput {
	if e, ok := set[in.Name]; ok {
		in.Value, in.Set = e.Value.Scalar, true
		in.Raw = e.Value.Kind != pipeline.ValueScalar
		delete(set, in.Name)
	}
	return in
}

func findEntry(es []pipeline.Entry, key string) (pipeline.Entry, bool) {
	i := slices.IndexFunc(es, func(e pipeline.Entry) bool { return e.Key == key })
	if i < 0 {
		return pipeline.Entry{}, false
	}
	return es[i], true
}

// stepExtraKeys are a node step's keys besides uses and with:, which the form leaves to YAML.
func stepExtraKeys(s pipeline.Step) []string {
	var keys []string
	for k, v := range map[string]string{"name": s.Name, "id": s.ID, "if": s.If} {
		if v != "" {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

// ReadNodeEditorInput reads what BuildNodeView needs at a commit: the reader, the runner labels and the files a workflow
// node of file may call: pipeline files, or for a workflow file the repo's workflow files.
func ReadNodeEditorInput(ctx context.Context, ciRepo *repo_model.Repository, commitSHA, file string) (pipeline.Reader, pipeline.Labels, []string, func(), error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, ciRepo)
	if err != nil {
		return nil, pipeline.Labels{}, nil, nil, err
	}
	commit, err := gitRepo.GetCommit(ctx, commitSHA)
	if err != nil {
		closer.Close()
		return nil, pipeline.Labels{}, nil, nil, err
	}
	labels, err := runnerLabels(ctx, ciRepo.OwnerID)
	if err != nil {
		closer.Close()
		return nil, pipeline.Labels{}, nil, nil, err
	}
	var listed []PipelineFile
	if fileKind(file) == kindWorkflow {
		wf, err := ListWorkflowFiles(ctx, ciRepo, commitSHA)
		if err != nil {
			closer.Close()
			return nil, pipeline.Labels{}, nil, nil, err
		}
		listed = wf.Files
	} else {
		files, err := ListPipelineFiles(ctx, ciRepo, commitSHA)
		if err != nil {
			closer.Close()
			return nil, pipeline.Labels{}, nil, nil, err
		}
		listed = files.Files
	}
	paths := make([]string, 0, len(listed))
	for _, f := range listed {
		if !f.Broken {
			paths = append(paths, f.Path)
		}
	}
	return pipelineFileReader(ctx, gitRepo, commit), labels, paths, func() { closer.Close() }, nil
}

// PipelineFileBlobID is a pipeline file's blob at a commit, which Propose changes checks is still the one a draft
// started from.
func PipelineFileBlobID(ctx context.Context, ciRepo *repo_model.Repository, commitSHA, file string) (string, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, ciRepo)
	if err != nil {
		return "", err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, commitSHA)
	if err != nil {
		return "", err
	}
	entry, err := commit.GetTreeEntryByPath(ctx, gitRepo, file)
	if err != nil {
		return "", err
	}
	return entry.ID.String(), nil
}
