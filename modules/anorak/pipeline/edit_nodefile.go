// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

// The orders the node file form writes new keys in, as the examples are written.
var (
	nodeFileKeys      = []string{"name", "description", "inputs", "runs"}
	nodeFileInputKeys = []string{"description", "type", "required", "options", "default"}
)

func openNodeFile(content []byte, field string) (*editor, error) {
	return openDoc(content, field, "a node file must be a block mapping")
}

// orderedAt is the key index a new key goes before in m, to keep the keys in order, or -1 for last.
func orderedAt(m *yaml.Node, order []string, key string) int {
	pos := slices.Index(order, key)
	for i := 0; i+1 < len(m.Content); i += 2 {
		if slices.Index(order, m.Content[i].Value) > pos {
			return i
		}
	}
	return -1
}

func wantMap(want map[string]any, key string) map[string]any {
	m, _ := want[key].(map[string]any)
	return m
}

// SetNodeFileMeta sets a node file's name or description; empty removes it.
func SetNodeFileMeta(content []byte, field, value string) ([]byte, error) {
	if field != "name" && field != "description" {
		return nil, fmt.Errorf("%s isn't name or description", field)
	}
	e, err := openNodeFile(content, field)
	if err != nil {
		return nil, err
	}
	if value == "" {
		err = e.removeKey(e.root, e.want, field)
	} else {
		err = e.setKey(e.root, e.want, field, value, orderedAt(e.root, nodeFileKeys, field))
	}
	if err != nil {
		return nil, err
	}
	return e.finish()
}

// runsWith finds runs.with and its decoded form; nil when runs: or with: is missing or empty.
func (e *editor) runsWith() (*yaml.Node, map[string]any, error) {
	runs := mapGet(e.root, "runs")
	if runs == nil || isEmpty(runs) {
		return nil, nil, nil
	}
	wantRuns := wantMap(e.want, "runs")
	if runs.Kind != yaml.MappingNode || wantRuns == nil {
		return nil, nil, e.refuse("is in a runs: that isn't a mapping")
	}
	with := mapGet(runs, "with")
	if with == nil || isEmpty(with) {
		return nil, nil, nil
	}
	if err := e.shared(with); err != nil {
		return nil, nil, err
	}
	wantWith := wantMap(wantRuns, "with")
	if with.Kind != yaml.MappingNode || wantWith == nil {
		return nil, nil, e.refuse("is in a runs.with that isn't a mapping")
	}
	return with, wantWith, nil
}

// SetNodeFileField sets one of the kind's fields, runs.with.<key>, adding runs: and with: when they're missing.
func SetNodeFileField(content []byte, field, value string) ([]byte, error) {
	key, ok := strings.CutPrefix(field, "runs.with.")
	if !ok || key == "" {
		return nil, fmt.Errorf("%s isn't a field of runs.with", field)
	}
	e, err := openNodeFile(content, field)
	if err != nil {
		return nil, err
	}
	with, want, err := e.runsWith()
	if err != nil {
		return nil, err
	}
	if with != nil {
		if err := e.setKey(with, want, key, value, -1); err != nil {
			return nil, err
		}
		return e.finish()
	}
	entry := []kv{{key, value}}
	runs := mapGet(e.root, "runs")
	switch {
	case runs == nil:
		err = e.insertEntry(e.root, orderedAt(e.root, nodeFileKeys, "runs"), "runs", []kv{{"with", entry}})
		e.want["runs"] = wantOf([]kv{{"with", entry}})
	case isEmpty(runs):
		err = e.replaceScalarWithMap(e.root, runs, "with", entry)
		e.want["runs"] = wantOf([]kv{{"with", entry}})
	case keyIndex(runs, "with") < 0:
		err = e.insertEntry(runs, -1, "with", entry)
		wantMap(e.want, "runs")["with"] = wantOf(entry)
	default:
		err = e.replaceScalarWithMap(runs, mapGet(runs, "with"), key, value)
		wantMap(e.want, "runs")["with"] = wantOf(entry)
	}
	if err != nil {
		return nil, err
	}
	return e.finish()
}

// RemoveNodeFileField removes runs.with.<key>; the only field takes with: along.
func RemoveNodeFileField(content []byte, field string) ([]byte, error) {
	key, ok := strings.CutPrefix(field, "runs.with.")
	if !ok || key == "" {
		return nil, fmt.Errorf("%s isn't a field of runs.with", field)
	}
	e, err := openNodeFile(content, field)
	if err != nil {
		return nil, err
	}
	with, want, err := e.runsWith()
	if err != nil || with == nil || keyIndex(with, key) < 0 {
		return content, err
	}
	if len(with.Content) == 2 {
		err = e.removeKey(mapGet(e.root, "runs"), wantMap(e.want, "runs"), "with")
	} else {
		err = e.removeKey(with, want, key)
	}
	if err != nil {
		return nil, err
	}
	return e.finish()
}

// checkInputName refuses a name a node file can't declare.
func checkInputName(id string) error {
	switch {
	case !IsNodeID(id):
		return fmt.Errorf("%q isn't an input name: letters, digits, - and _, starting with a letter or _", id)
	case slices.Contains(reservedInputs, id):
		return fmt.Errorf("%s is set on each step that uses the node, so no node file declares it", id)
	}
	return nil
}

// AddNodeFileInput declares a new input of a type, last in inputs:.
func AddNodeFileInput(content []byte, id string, typ InputType) ([]byte, error) {
	if err := checkInputName(id); err != nil {
		return nil, err
	}
	if !slices.Contains(NodeFileInputTypes, typ) {
		return nil, fmt.Errorf("%q isn't one of string, text, number, boolean, choice, list", typ)
	}
	e, err := openNodeFile(content, "inputs."+id)
	if err != nil {
		return nil, err
	}
	entry := []kv{{id, []kv{{"type", string(typ)}}}}
	inputs := mapGet(e.root, "inputs")
	switch {
	case inputs == nil:
		err = e.insertEntry(e.root, orderedAt(e.root, nodeFileKeys, "inputs"), "inputs", entry)
		e.want["inputs"] = wantOf(entry)
	case isEmpty(inputs):
		err = e.replaceScalarWithMap(e.root, inputs, id, entry[0].value)
		e.want["inputs"] = wantOf(entry)
	case inputs.Kind != yaml.MappingNode || wantMap(e.want, "inputs") == nil:
		return nil, e.refuse("is in an inputs: that isn't a mapping")
	case keyIndex(inputs, id) >= 0:
		return nil, fmt.Errorf("an input %s already exists", id)
	default:
		if err = e.shared(inputs); err == nil {
			err = e.insertEntry(inputs, -1, id, entry[0].value)
			wantMap(e.want, "inputs")[id] = wantOf(entry[0].value)
		}
	}
	if err != nil {
		return nil, err
	}
	return e.finish()
}

// nodeFileInput finds inputs.<id>, its mapping and decoded form, and the inputs: mapping that holds it.
func (e *editor) nodeFileInput(id string) (inputs, in *yaml.Node, want map[string]any, err error) {
	inputs = mapGet(e.root, "inputs")
	i := keyIndex(inputs, id)
	if i < 0 {
		return nil, nil, nil, fmt.Errorf("no input %q", id)
	}
	in = inputs.Content[i+1]
	if err := e.shared(in); err != nil {
		return nil, nil, nil, err
	}
	want, ok := wantMap(e.want, "inputs")[id].(map[string]any)
	if in.Kind != yaml.MappingNode || !ok {
		return nil, nil, nil, e.refuse("isn't a mapping")
	}
	return inputs, in, want, nil
}

// SetNodeFileInput sets one key of a declared input: description, type, required, default ("" removes those), or its
// options (none removes them). Leaving choice drops the options; required drops the default, which it can't have.
func SetNodeFileInput(content []byte, id, key, value string, options []string) ([]byte, error) {
	e, err := openNodeFile(content, "inputs."+id+"."+key)
	if err != nil {
		return nil, err
	}
	_, in, want, err := e.nodeFileInput(id)
	if err != nil {
		return nil, err
	}
	set := func(k, v string) error { return e.setKey(in, want, k, v, orderedAt(in, nodeFileInputKeys, k)) }
	switch key {
	case "description", "default":
		if value == "" {
			err = e.removeKey(in, want, key)
		} else {
			err = set(key, value)
		}
	case "type":
		if !slices.Contains(NodeFileInputTypes, InputType(value)) {
			return nil, fmt.Errorf("%q isn't one of string, text, number, boolean, choice, list", value)
		}
		if err = set("type", value); err == nil && InputType(value) != InputChoice {
			err = e.removeKey(in, want, "options")
		}
	case "required":
		switch value {
		case "true":
			if err = set("required", "true"); err == nil {
				err = e.removeKey(in, want, "default")
			}
		case "false", "":
			err = e.removeKey(in, want, "required")
		default:
			return nil, errors.New("required is true or false")
		}
	case "options":
		items := slices.DeleteFunc(slices.Clone(options), func(s string) bool { return strings.TrimSpace(s) == "" })
		if len(items) == 0 {
			err = e.removeKey(in, want, "options")
		} else {
			err = e.setFlowList(in, want, "options", items, orderedAt(in, nodeFileInputKeys, "options"))
		}
	default:
		return nil, fmt.Errorf("%s isn't an input key: description, type, required, default, options", key)
	}
	if err != nil {
		return nil, err
	}
	return e.finish()
}

// setFlowList writes key: [a, b] in mapping m, in place of a scalar or flow list, or of a block list's lines.
func (e *editor) setFlowList(m *yaml.Node, want map[string]any, key string, items []string, at int) error {
	list := make([]any, len(items))
	for i, s := range items {
		_, list[i] = scalarValue(s)
	}
	i := keyIndex(m, key)
	switch {
	case i < 0:
		if err := e.insertEntry(m, at, key, flowList(items)); err != nil {
			return err
		}
	case m.Content[i+1].Kind == yaml.SequenceNode && m.Content[i+1].Style&yaml.FlowStyle == 0:
		if err := e.removeKey(m, want, key); err != nil {
			return err
		}
		next := -1
		if i+2 < len(m.Content) {
			next = i + 2
		}
		if err := e.insertEntry(m, next, key, flowList(items)); err != nil {
			return err
		}
	default:
		v := m.Content[i+1]
		if err := e.shared(v); err != nil {
			return err
		}
		if v.Style&yaml.TaggedStyle != 0 || v.Kind == yaml.MappingNode {
			return e.refuse("is a mapping or has a YAML tag")
		}
		x := e.m.ext[v]
		text := flowText(items)
		if x.start == x.end {
			text = " " + text
		}
		e.splice(x.start, x.end, text)
	}
	want[key] = list
	return nil
}

// RemoveNodeFileInput drops a declared input; the only one takes inputs: along.
func RemoveNodeFileInput(content []byte, id string) ([]byte, error) {
	e, err := openNodeFile(content, "inputs."+id)
	if err != nil {
		return nil, err
	}
	inputs := mapGet(e.root, "inputs")
	if keyIndex(inputs, id) < 0 {
		return content, nil
	}
	if len(inputs.Content) == 2 {
		err = e.removeKey(e.root, e.want, "inputs")
	} else if err = e.shared(inputs); err == nil {
		err = e.removeKey(inputs, wantMap(e.want, "inputs"), id)
	}
	if err != nil {
		return nil, err
	}
	return e.finish()
}

// RenameNodeFileInput renames a declared input and every ${{ inputs.<id> }} in runs.with that reads it. It refuses when a
// read can't be pinned down or rewritten: a computed key, an alias, or text whose escapes hide the name.
func RenameNodeFileInput(content []byte, id, to string) ([]byte, error) {
	if err := checkInputName(to); err != nil {
		return nil, err
	}
	if to == id {
		return content, nil
	}
	e, err := openNodeFile(content, "inputs."+id)
	if err != nil {
		return nil, err
	}
	inputs, _, _, err := e.nodeFileInput(id)
	if err != nil {
		return nil, err
	}
	if keyIndex(inputs, to) >= 0 {
		return nil, fmt.Errorf("an input %s already exists", to)
	}
	k := inputs.Content[keyIndex(inputs, id)]
	if k.Style&yaml.TaggedStyle != 0 || k.Anchor != "" {
		return nil, e.refuse("has a YAML tag or anchor on its name")
	}
	x := e.m.ext[k]
	key, _ := scalarValue(to)
	e.splice(x.start, x.end, key)
	wantInputs := wantMap(e.want, "inputs")
	wantInputs[to] = wantInputs[id]
	delete(wantInputs, id)

	with := mapGet(mapOrEmpty(mapGet(e.root, "runs")), "with")
	if with == nil {
		return e.finish()
	}
	var bad error
	e.scalars(with, []any{"runs", "with"}, "", func(n *yaml.Node, path []any, key string) {
		if bad != nil {
			return
		}
		if n.Kind == yaml.AliasNode {
			found := false
			e.scalars(n.Alias, nil, key, func(t *yaml.Node, _ []any, k string) {
				spans, dynamic := idSpans(t.Value, k == "fail-if", "inputs", id)
				found = found || len(spans) > 0 || dynamic
			})
			if found {
				bad = e.refuse(fmt.Sprintf("is read through an alias (*%s) at line %d", n.Value, n.Line))
			}
			return
		}
		spans, dynamic := idSpans(n.Value, key == "fail-if", "inputs", id)
		switch {
		case dynamic:
			bad = e.refuse(fmt.Sprintf("may be read by a computed key at line %d", n.Line))
		case len(spans) > 0:
			if bad = e.shared(n); bad == nil {
				bad = e.rewriteID(exprUse{n, path, spans}, id, to)
			}
			value := n.Value
			for _, span := range slices.Backward(spans) {
				value = value[:span] + to + value[span+len(id):]
			}
			setAt(e.want, path, value)
		}
	})
	if bad != nil {
		return nil, bad
	}
	return e.finish()
}

func mapOrEmpty(n *yaml.Node) *yaml.Node {
	if n == nil {
		return &yaml.Node{}
	}
	return n
}
