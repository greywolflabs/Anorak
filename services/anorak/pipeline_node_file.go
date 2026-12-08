// Copyright 2026 The Anorak Authors. All rights reserved.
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
)

// NodeFileView is a node file as its page shows it: its header, inputs and the kind's fields for the form, and what's
// wrong with it. YAMLError says why the file doesn't parse, and then the page opens on its YAML.
type NodeFileView struct {
	Title       string                   `json:"title"`
	Name        string                   `json:"name"` // name: as written, "" when the stem stands in
	Description string                   `json:"description"`
	Kind        pipeline.Kind            `json:"kind,omitempty"`
	Inputs      []pipeline.NodeFileInput `json:"inputs"`
	Fields      []NodeInput              `json:"fields"` // runs.with as the kind's inputs and its tool's fields, then the keys neither lists
	FailIfRows  []pipeline.CondRow       `json:"fail_if_rows,omitempty"`
	FailIfRaw   bool                     `json:"fail_if_raw,omitempty"`
	Values      []NodeValue              `json:"values"` // what Insert value offers: the inputs, then github.*
	YAMLError   string                   `json:"yaml_error,omitempty"`
	Findings    []NodeFinding            `json:"findings"`
}

// BuildNodeFileView reads and validates a node file's content as its page shows it.
func BuildNodeFileView(p string, content []byte) *NodeFileView {
	v := &NodeFileView{Title: fileStem(p), Inputs: []pipeline.NodeFileInput{}, Fields: []NodeInput{}, Values: []NodeValue{}, Findings: []NodeFinding{}}
	nf, err := pipeline.ParseNodeFile(p, content)
	if err != nil {
		v.YAMLError = err.Error()
		v.Findings = append(v.Findings, NodeFinding{Finding: pipeline.Finding{Message: err.Error()}})
		return v
	}
	v.Title, v.Description, v.Kind, v.Inputs = nf.Title, nf.Description, nf.Kind, nf.Inputs
	if e := nf.Top("name"); e != nil {
		v.Name = strings.TrimSpace(e.Value.Scalar)
	}
	for _, in := range nf.Inputs {
		if pipeline.IsNodeID(in.Name) {
			v.Values = append(v.Values, NodeValue{Expr: "inputs." + in.Name})
		}
	}
	for _, e := range githubValues {
		v.Values = append(v.Values, NodeValue{Expr: e})
	}
	if nf.Kind != "" {
		var extra []string
		fields, _ := builtinInputs(&pipeline.Node{Kind: nf.Kind, Uses: nf.Using, With: nf.With}, &extra)
		v.Fields = slices.DeleteFunc(fields, func(in NodeInput) bool { // a node file doesn't set who it runs as or secrets
			return !in.Set && (in.Name == "runs-as" || in.Name == "when-no-starter" || in.Name == "secrets")
		})
		if e, ok := findEntry(nf.With, "fail-if"); ok {
			var rowsOK bool
			v.FailIfRows, rowsOK = pipeline.FailIfRows(e.Value.Scalar, nf.OutputTypes())
			v.FailIfRaw = !rowsOK || e.Value.Kind != pipeline.ValueScalar
		}
	}
	errs, warns := nf.Validate(pipeline.Options{})
	for _, e := range errs {
		v.Findings = append(v.Findings, NodeFinding{Finding: e})
	}
	for _, w := range warns {
		v.Findings = append(v.Findings, NodeFinding{Finding: w, Warning: true})
	}
	return v
}

// NodeFileEditOp is one edit of the node file page's form.
type NodeFileEditOp struct {
	Op      string             `json:"op"`
	Field   string             `json:"field,omitempty"` // set_meta: name or description; set_field, remove_field: runs.with.<key>
	ID      string             `json:"id,omitempty"`    // the input of add_input, set_input, remove_input, rename_input
	Key     string             `json:"key,omitempty"`   // set_input: description, type, required, default or options
	Value   string             `json:"value,omitempty"`
	Options []string           `json:"options,omitempty"`
	To      string             `json:"to,omitempty"`
	Rows    []pipeline.CondRow `json:"rows,omitempty"` // set_fail_if; none removes it
}

// ApplyNodeFileEdits applies the form's edits to a node file in order, each spliced into the text so the rest stays as
// written. A refused edit returns its error as it is, for the page to show on the field.
func ApplyNodeFileEdits(content []byte, ops []NodeFileEditOp) ([]byte, error) {
	if len(ops) > MaxNodeEditOps {
		return nil, fmt.Errorf("at most %d edits at once", MaxNodeEditOps)
	}
	for _, op := range ops {
		var err error
		switch op.Op {
		case "set_meta":
			content, err = pipeline.SetNodeFileMeta(content, op.Field, op.Value)
		case "set_field":
			content, err = pipeline.SetNodeFileField(content, op.Field, op.Value)
		case "remove_field":
			content, err = pipeline.RemoveNodeFileField(content, op.Field)
		case "set_fail_if":
			var cond string
			var types map[string]string
			if nf, _ := pipeline.ParseNodeFile("", content); nf != nil {
				types = nf.OutputTypes()
			}
			switch cond, err = pipeline.FailIfText(op.Rows, types); {
			case err != nil:
			case cond == "":
				content, err = pipeline.RemoveNodeFileField(content, "runs.with.fail-if")
			default:
				content, err = pipeline.SetNodeFileField(content, "runs.with.fail-if", cond)
			}
		case "add_input":
			content, err = pipeline.AddNodeFileInput(content, op.ID, pipeline.InputType(op.Value))
		case "set_input":
			content, err = pipeline.SetNodeFileInput(content, op.ID, op.Key, op.Value, op.Options)
		case "remove_input":
			content, err = pipeline.RemoveNodeFileInput(content, op.ID)
		case "rename_input":
			content, err = pipeline.RenameNodeFileInput(content, op.ID, op.To)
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

// NodeFileMeta is what + Add node and the file list need of a node file in the changeset, as the server reads it.
type NodeFileMeta struct {
	Kind  pipeline.Kind `json:"kind,omitempty"`
	Title string        `json:"title"`
	Valid bool          `json:"valid"` // parses and validates as a node + Add node offers
}

// NodeFileMetaOf reads a node file draft's meta.
func NodeFileMetaOf(p string, content []byte) *NodeFileMeta {
	m := &NodeFileMeta{Title: fileStem(p)}
	nf, err := pipeline.ParseNodeFile(p, content)
	if err != nil {
		return m
	}
	m.Kind, m.Title = nf.Kind, nf.Title
	errs, _ := nf.Validate(pipeline.Options{})
	m.Valid = len(errs) == 0 && slices.Contains(nodeKindOrder, nf.Kind)
	return m
}

// NodeFileUse is a custom node using a node file, with the inputs its step sets.
type NodeFileUse struct {
	File string   `json:"file"`
	Node string   `json:"node"`
	Kind string   `json:"kind"` // the node file's kind, which colours the row
	Sets []string `json:"sets"`
}

// ListNodeFileUsers lists the custom nodes of the pipeline files at a commit, with a changeset's other files on top, that
// use a node file. unknown says why the
// list may be short: a pipeline file that can't be read but may use it.
// Sets lists only the node file's own inputs; nf is nil when the file doesn't read, and then Runs as keys are left out.
func ListNodeFileUsers(ctx context.Context, ciRepo *repo_model.Repository, commitSHA, p string, nf *pipeline.NodeFile, overlay map[string]FileDraft) (uses []NodeFileUse, unknown string, err error) {
	kind := pipeline.Kind("")
	if nf != nil {
		kind = nf.Kind
	}
	own := func(key string) bool {
		if nf == nil {
			return key != "runs-as" && key != "when-no-starter"
		}
		_, ok := nf.Input(key)
		return ok
	}
	files, tooLarge, err := effectiveFiles(ctx, ciRepo, commitSHA, overlay)
	if refused, ok := errors.AsType[*ChangesetError](err); ok {
		return []NodeFileUse{}, refused.Message, nil
	} else if err != nil {
		return nil, "", err
	}
	callers, unknowns := scanNodeFileUsers(files, tooLarge, p, func(string) bool { return false })
	if len(unknowns) > 0 {
		unknown = unknowns[0].Message
	}
	uses = []NodeFileUse{}
	for _, c := range callers {
		u := NodeFileUse{File: c.File, Node: c.Node, Kind: string(kind), Sets: []string{}}
		if g, _ := pipeline.ParseGraph(c.File, files[c.File]); g != nil {
			for _, n := range g.Nodes {
				if n.ID == c.Node {
					for _, e := range n.With {
						if own(e.Key) {
							u.Sets = append(u.Sets, e.Key)
						}
					}
				}
			}
		}
		uses = append(uses, u)
	}
	return uses, unknown, nil
}
