// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

// IsNodeID reports whether s can name a node: a job ID as Actions allows it.
func IsNodeID(s string) bool {
	return jobIDPattern.MatchString(s)
}

// stepFields are the step keys SetStepField writes, besides with.<input>; the node page edits no others.
var stepFields = []string{"name", "run", "uses", "if"}

// errStepOff refuses a change to the condition of a step DisableStep turned off, which holds the switch too.
var errStepOff = errors.New("the step is switched off: switch it on to change its condition")

func stepOff(want map[string]any) bool {
	cond, ok := want["if"]
	return ok && Step{If: stripExpr(fmt.Sprint(cond))}.Disabled()
}

// step returns a job's step and its decoded form.
func (e *editor) step(id string, index int) (*yaml.Node, map[string]any, error) {
	_, steps, list, err := e.steps(id)
	if err != nil {
		return nil, nil, err
	}
	if err := e.stepIndex(steps, index); err != nil {
		return nil, nil, err
	}
	step := steps.Content[index]
	want, ok := list[index].(map[string]any)
	if step.Kind != yaml.MappingNode || !ok {
		return nil, nil, e.refuse("isn't a mapping")
	}
	if err := e.shared(step); err != nil {
		return nil, nil, err
	}
	return step, want, nil
}

// SetStepField sets a job step's name, run or uses, or one of its inputs as with.<name>. A missing with: is added with
// the input; a field holding a list or a mapping is refused.
func SetStepField(content []byte, id string, index int, field, value string) ([]byte, error) {
	e, err := open(content, fmt.Sprintf("jobs.%s.steps[%d].%s", id, index, field))
	if err != nil {
		return nil, err
	}
	step, want, err := e.step(id, index)
	if err != nil {
		return nil, err
	}
	input, isInput := strings.CutPrefix(field, "with.")
	switch {
	case isInput && input == "":
		return nil, errors.New("with. needs an input name")
	case !isInput && !slices.Contains(stepFields, field):
		return nil, fmt.Errorf("%s isn't a step field the editor sets", field)
	case field == "run" && keyIndex(step, "uses") >= 0, field == "uses" && keyIndex(step, "run") >= 0:
		return nil, errors.New("a step has either uses or run")
	case field == "if" && stepOff(want):
		return nil, errStepOff
	case !isInput:
		at := -1
		if field == "name" {
			at = 0
		}
		if err := e.setKey(step, want, field, value, at); err != nil {
			return nil, err
		}
		return e.finish()
	}
	i := keyIndex(step, "with")
	if i < 0 {
		if err := e.insertEntry(step, -1, "with", []kv{{input, value}}); err != nil {
			return nil, err
		}
		want["with"] = wantOf([]kv{{input, value}})
		return e.finish()
	}
	if isEmpty(step.Content[i+1]) {
		if err := e.replaceScalarWithMap(step, step.Content[i+1], input, value); err != nil {
			return nil, err
		}
		want["with"] = wantOf([]kv{{input, value}})
		return e.finish()
	}
	with, ok := want["with"].(map[string]any)
	if !ok || step.Content[i+1].Kind != yaml.MappingNode {
		return nil, e.refuse("isn't a mapping")
	}
	if err := e.setKey(step.Content[i+1], with, input, value, -1); err != nil {
		return nil, err
	}
	return e.finish()
}

// SetStepKind makes a job's step a command (field run) or an action (field uses) with value, in place: its name, id and
// condition stay. A command's shell and working-directory, and an action's with:, go with the kind they belong to.
func SetStepKind(content []byte, id string, index int, field, value string) ([]byte, error) {
	e, err := open(content, fmt.Sprintf("jobs.%s.steps[%d].%s", id, index, field))
	if err != nil {
		return nil, err
	}
	step, want, err := e.step(id, index)
	if err != nil {
		return nil, err
	}
	other, drop := "uses", []string{"with"}
	switch {
	case field == "uses":
		other, drop = "run", []string{"shell", "working-directory"}
	case field != "run":
		return nil, fmt.Errorf("%s isn't a step kind", field)
	}
	if strings.TrimSpace(value) == "" {
		return nil, fmt.Errorf("%s needs a value", field)
	}
	if err := e.block(step); err != nil {
		return nil, err
	}
	i := keyIndex(step, other)
	if i < 0 {
		if err := e.setKey(step, want, field, value, -1); err != nil {
			return nil, err
		}
		return e.finish()
	}
	if keyIndex(step, field) >= 0 {
		return nil, errors.New("a step has either uses or run")
	}
	if err := e.shared(step.Content[i+1]); err != nil {
		return nil, err
	}
	if err := e.replaceScalar(step, step.Content[i+1], value); err != nil {
		return nil, err
	}
	key := e.m.ext[step.Content[i]]
	e.splice(key.start, key.end, field)
	delete(want, other)
	if _, want[field] = scalarValue(value); strings.Contains(value, "\n") {
		want[field] = value
	}
	for _, k := range drop {
		if err := e.removeKey(step, want, k); err != nil {
			return nil, err
		}
	}
	return e.finish()
}

// RemoveStepField removes a job step's name, condition or one of its inputs; the only input takes with: along.
func RemoveStepField(content []byte, id string, index int, field string) ([]byte, error) {
	e, err := open(content, fmt.Sprintf("jobs.%s.steps[%d].%s", id, index, field))
	if err != nil {
		return nil, err
	}
	step, want, err := e.step(id, index)
	if err != nil {
		return nil, err
	}
	input, isInput := strings.CutPrefix(field, "with.")
	switch {
	case field == "if" && stepOff(want):
		return nil, errStepOff
	case field == "name", field == "if":
		if err := e.removeKey(step, want, field); err != nil {
			return nil, err
		}
		return e.finish()
	case !isInput || input == "":
		return nil, fmt.Errorf("%s isn't a step field the editor removes", field)
	}
	i := keyIndex(step, "with")
	if i < 0 || isEmpty(step.Content[i+1]) {
		return content, nil
	}
	with, ok := want["with"].(map[string]any)
	holder := step.Content[i+1]
	if !ok || holder.Kind != yaml.MappingNode {
		return nil, e.refuse("isn't a mapping")
	}
	if keyIndex(holder, input) < 0 {
		return content, nil
	}
	if len(holder.Content) == 2 {
		err = e.removeKey(step, want, "with")
	} else {
		err = e.removeKey(holder, with, input)
	}
	if err != nil {
		return nil, err
	}
	return e.finish()
}

// DuplicateStep copies a job's step, its lines and the comments above it, to just below it. A copied id: gets the first
// free -N suffix, since step ids are unique in a job.
func DuplicateStep(content []byte, id string, index int) ([]byte, error) {
	e, err := open(content, fmt.Sprintf("jobs.%s.steps[%d]", id, index))
	if err != nil {
		return nil, err
	}
	_, steps, list, err := e.steps(id)
	if err != nil {
		return nil, err
	}
	step, want, err := e.step(id, index)
	if err != nil {
		return nil, err
	}
	if err := e.block(steps); err != nil {
		return nil, err
	}
	if holdsAnchor(step) {
		return nil, e.refuse("holds an anchor, which can't be defined twice")
	}
	start, end, err := e.lines(step, step)
	if err != nil {
		return nil, err
	}
	text := string(e.t.src[start:end])
	copied := maps.Clone(want)
	if i := keyIndex(step, "id"); i >= 0 {
		v := step.Content[i+1]
		if v.Kind != yaml.ScalarNode || v.Style&(yaml.LiteralStyle|yaml.FoldedStyle|yaml.TaggedStyle) != 0 {
			return nil, e.refuse("has an id the editor can't rewrite")
		}
		used := map[string]bool{}
		for _, s := range list {
			if m, ok := s.(map[string]any); ok {
				used[fmt.Sprint(m["id"])] = true
			}
		}
		newID := ""
		for n := 2; newID == "" || used[newID]; n++ {
			newID = v.Value + "-" + strconv.Itoa(n)
		}
		x := e.m.ext[v]
		quoted, _ := scalarValue(newID)
		text = text[:x.start-start] + quoted + text[x.end-start:]
		copied["id"] = newID
	}
	if !strings.HasSuffix(text, "\n") {
		text += e.t.nl
	}
	e.insert(end, text)
	e.wantJob(id)["steps"] = slices.Insert(list, index+1, any(copied))
	return e.finish()
}

// nodeLines is the whole lines a node is written on, as the Edit in YAML pane shows and ReplaceNode replaces them.
func (e *editor) nodeLines(id string) (int, int, error) {
	if err := e.block(e.jobs); err != nil {
		return 0, 0, err
	}
	k, v, _, err := e.job(id)
	if err != nil {
		return 0, 0, err
	}
	if holdsAnchor(v) || k.Anchor != "" {
		return 0, 0, e.refuse("holds an anchor, which other parts of the file may read")
	}
	return e.lines(k, v)
}

// NodeText is a node's own text for the Edit in YAML pane, with the comment lines above it, in \n newlines.
func NodeText(content []byte, id string) (string, error) {
	e, err := open(content, "jobs."+id)
	if err != nil {
		return "", err
	}
	start, end, err := e.nodeLines(id)
	if err != nil {
		return "", err
	}
	return stripMarkers(strings.TrimRight(strings.ReplaceAll(string(e.t.src[start:end]), "\r\n", "\n"), "\n")), nil
}

// ReplaceNode puts text, a node's lines as NodeText gives them and the person edited them, in place of the node's lines.
// The text stays as written, at the node's own indentation, and must still be that one node: renaming it is RenameNode.
func ReplaceNode(content []byte, id, text string) ([]byte, error) {
	e, err := open(content, "jobs."+id)
	if err != nil {
		return nil, err
	}
	start, end, err := e.nodeLines(id)
	if err != nil {
		return nil, err
	}
	text = strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if _, _, n, err := e.job(id); err == nil && n.At != nil {
		text = keepMarker(text, n.At.marker()) // the pane leaves the canvas spot out
	}
	newline := end < len(e.t.src) || e.t.src[end-1] == '\n'
	if newline {
		text += "\n" // parsed as it will sit in the file, where a closing block scalar keeps its line break
	}
	var parsed yaml.Node
	if err := yaml.Unmarshal([]byte(text), &parsed); err != nil {
		return nil, fmt.Errorf("the YAML doesn't parse: %w", err)
	}
	if len(parsed.Content) == 0 || parsed.Content[0].Kind != yaml.MappingNode || len(parsed.Content[0].Content) != 2 {
		return nil, errors.New("the YAML must be this one node")
	}
	if key := parsed.Content[0].Content[0].Value; key != id {
		return nil, fmt.Errorf("the YAML names %q; rename %s on the canvas instead", key, id)
	}
	if holdsAnchor(&parsed) || holdsAlias(&parsed) {
		return nil, e.refuse("would hold an anchor or alias")
	}
	k := e.m.ext[e.jobs.Content[keyIndex(e.jobs, id)]].start
	col := k - e.t.lineStart(k)
	for line := range strings.SplitSeq(text, "\n") {
		if t := strings.TrimSpace(line); t != "" && len(line)-len(strings.TrimLeft(line, " ")) < col {
			return nil, fmt.Errorf("every line must stay indented at least %d spaces, as the node is", col)
		}
	}
	var decoded map[string]any
	if err := parsed.Decode(&decoded); err != nil {
		return nil, err
	}
	e.wantJobs()[id] = decoded[id]
	e.splice(start, end, strings.ReplaceAll(text, "\n", e.t.nl))
	return e.finish()
}

func holdsAlias(n *yaml.Node) bool {
	return n.Kind == yaml.AliasNode || slices.ContainsFunc(n.Content, holdsAlias)
}
