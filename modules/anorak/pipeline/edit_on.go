// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

// OnEvents are the events of a workflow's on: that the Starts on page edits, in the order it shows them.
var OnEvents = []string{"push", "pull_request", "pull_request_review", "create", "delete", "workflow_dispatch", "schedule", "release", "registry_package", "issues", "issue_comment", "repository_dispatch"}

// onFields are each event's fields the page edits, in the order it writes them; workflow_dispatch has its inputs.
var onFields = map[string][]string{
	"push":                {"branches", "tags", "paths"},
	"pull_request":        {"types", "branches", "paths"},
	"pull_request_review": {"types"},
	"create":              {"branches", "tags"},
	"delete":              {"branches", "tags"},
	"schedule":            {"cron"},
	"release":             {"types"},
	"registry_package":    {"types"},
	"issues":              {"types"},
	"issue_comment":       {"types"},
	"repository_dispatch": {"types"},
}

// OnFields are an event's fields the Starts on page edits, in the order it writes them.
func OnFields(event string) []string { return onFields[event] }

// OnSpec is what a file's on: holds as the Starts on page edits it: a workflow's, in Actions' words, or a repository's
// own pipeline file's, whose on: is its start rule and also takes Anorak's events and filters by their API names.
type OnSpec struct {
	Events []string            // in the order the page shows and writes them
	Hidden []string            // events left as written without showing them: neither editable nor kept
	fields map[string][]string // each event's, in the order it writes them
	File   bool                // a pipeline file: its last event may go, as nothing then starts it
}

// WorkflowOn is a workflow file's on:.
var WorkflowOn = &OnSpec{Events: OnEvents, fields: onFields}

// PipelineOn is a pipeline file's on:, its start rule. ▶ Run now runs every pipeline, so workflow_dispatch isn't offered;
// a file's is never removed, since it may carry inputs.
var PipelineOn = &OnSpec{
	Events: []string{"push", "pull_request", "pull_request_review", "create", "delete", "schedule", "release", "registry_package", "drive", "issues", "issue_comment", "workflow_run", "repository_dispatch"},
	Hidden: []string{"workflow_dispatch"},
	fields: map[string][]string{
		"push":                {"branches", "tags", "paths"},
		"pull_request":        {"types", "labels", "branches", "paths"},
		"pull_request_review": {"types", "review_states", "branches", "paths"},
		"create":              {"branches", "tags"},
		"delete":              {"branches", "tags"},
		"schedule":            {"cron"},
		"release":             {"types"},
		"registry_package":    {"types", "package_types", "package_names", "package_versions"},
		"drive":               {"types", "paths", "media_types", "drive_kinds"},
		"issues":              {"types", "labels"},
		"issue_comment":       {"types", "commands"},
		"workflow_run":        {"triggers", "results"},
		"repository_dispatch": {"types", "branches"},
	},
	File: true,
}

// Fields are an event's fields the page edits, in the order it writes them.
func (s *OnSpec) Fields(event string) []string { return s.fields[event] }

// DispatchInputTypes are the types of a workflow_dispatch input.
var DispatchInputTypes = []string{"string", "boolean", "choice", "number", "environment"}

var dispatchInputKeys = []string{"description", "type", "required", "default", "options"}

// OnInput is a workflow_dispatch input as the page shows it.
type OnInput struct {
	Name        string   `json:"name"`
	Type        string   `json:"type,omitempty"`
	Description string   `json:"description,omitempty"`
	Required    bool     `json:"required,omitempty"`
	Default     string   `json:"default,omitempty"`
	Options     []string `json:"options,omitempty"`
	Locked      bool     `json:"locked,omitempty"` // has keys or values the page can't write back: edit it as text
}

// OnEvent is one event of on: as the page shows it.
type OnEvent struct {
	Name   string              `json:"name"`
	Fields map[string][]string `json:"fields,omitempty"`
	Locked []string            `json:"locked,omitempty"` // fields written as the page can't edit, or with their -ignore twin
	Inputs []OnInput           `json:"inputs,omitempty"`
	If     string              `json:"if,omitempty"`      // a pipeline file's condition on the event
	IfRows []EventCondRow      `json:"if_rows,omitempty"` // it as rows
	IfRaw  bool                `json:"if_raw,omitzero"`   // rows can't show it: edit it as text
	// Settings are what a pipeline file's event fills the pipeline's settings with
	Settings []OnSetting `json:"settings,omitempty"`
}

// OnSetting is one of the pipeline's settings an event fills, with a value that may read the event.
type OnSetting struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// OnView is a workflow's on: as the Starts on page shows it.
type OnView struct {
	Events []OnEvent `json:"events"`
	ByHand bool      `json:"by_hand,omitempty"` // a hidden workflow_dispatch: ▶ Run now runs it though no event shows
	Kept   []string  `json:"kept,omitempty"`    // what the page leaves as written: other events and fields
	Locked string    `json:"locked,omitempty"`  // why the page can't edit on: at all
	Text   string    `json:"text"`              // the on: entry's lines, as the file has them
	Params []Param   `json:"params,omitempty"`  // a pipeline file's settings, which its events may fill
}

// ReadOn reads a workflow's on: for the Starts on page.
func ReadOn(content []byte) OnView { return WorkflowOn.Read(content) }

// Read reads a file's on: for the Starts on page.
func (s *OnSpec) Read(content []byte) OnView {
	v := OnView{Events: []OnEvent{}}
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil || doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		v.Locked = "the file isn't a YAML mapping"
		return v
	}
	root := doc.Content[0]
	i := keyIndex(root, "on")
	if i < 0 {
		return v
	}
	v.Text = onText(content, root, i)
	on := root.Content[i+1]
	if s.File {
		if v.Params, _ = parseDispatchInputs(on); dispatchInputsNode(on) == nil {
			v.Params, _ = parseCallInputs(on) // as ParseFile takes them
		}
	}
	if holdsAlias(on) || holdsAnchor(on) {
		v.Locked = "on: uses YAML anchors or aliases"
		return v
	}
	named := func(n *yaml.Node) {
		if n.Kind != yaml.ScalarNode {
			v.Locked = "on: lists something that isn't an event name"
		} else if slices.Contains(s.Hidden, n.Value) {
			v.ByHand = true
		} else if slices.Contains(s.Events, n.Value) {
			v.Events = append(v.Events, OnEvent{Name: n.Value})
		} else {
			v.Kept = append(v.Kept, n.Value)
		}
	}
	switch on.Kind {
	case yaml.ScalarNode:
		named(on)
	case yaml.SequenceNode:
		for _, n := range on.Content {
			named(n)
		}
	case yaml.MappingNode:
		for j := 0; j+1 < len(on.Content); j += 2 {
			name := on.Content[j].Value
			if slices.Contains(s.Hidden, name) {
				v.ByHand = true
				continue
			}
			if !slices.Contains(s.Events, name) {
				v.Kept = append(v.Kept, name)
				continue
			}
			ev := s.readOnEvent(name, on.Content[j+1], &v.Kept)
			if name == "schedule" && (hasComments(on.Content[j]) || hasComments(on.Content[j+1])) {
				ev.Locked = []string{"cron"} // a cron edit rewrites the list, which would lose them
			}
			v.Events = append(v.Events, ev)
		}
	}
	slices.SortStableFunc(v.Events, func(a, b OnEvent) int { return slices.Index(s.Events, a.Name) - slices.Index(s.Events, b.Name) })
	return v
}

// onText is the lines of the root mapping's entry i.
func onText(content []byte, root *yaml.Node, i int) string {
	lines := strings.SplitAfter(string(content), "\n")
	first, last := root.Content[i].Line-1, len(lines)
	if i+2 < len(root.Content) {
		last = root.Content[i+2].Line - 1
	}
	if first < 0 || first >= last || last > len(lines) {
		return ""
	}
	return strings.TrimRight(strings.Join(lines[first:last], ""), "\n")
}

func (s *OnSpec) readOnEvent(name string, n *yaml.Node, kept *[]string) OnEvent {
	ev := OnEvent{Name: name, Fields: map[string][]string{}}
	switch {
	case isEmpty(n):
	case name == "schedule":
		var crons []string
		for _, item := range n.Content {
			c := mapGet(item, "cron")
			if n.Kind != yaml.SequenceNode || item.Kind != yaml.MappingNode || len(item.Content) != 2 || c == nil || c.Kind != yaml.ScalarNode {
				return OnEvent{Name: name, Locked: []string{"cron"}}
			}
			crons = append(crons, c.Value)
		}
		ev.Fields["cron"] = crons
	case n.Kind != yaml.MappingNode:
		ev.Locked = slices.Clone(s.fields[name])
		if name == "workflow_dispatch" {
			ev.Locked = []string{"inputs"}
		}
	default:
		for j := 0; j+1 < len(n.Content); j += 2 {
			key, val := n.Content[j].Value, n.Content[j+1]
			switch {
			case name == "workflow_dispatch" && key == "inputs":
				if ev.Inputs = readDispatchInputs(val); ev.Inputs == nil && !isEmpty(val) {
					ev.Locked = append(ev.Locked, "inputs")
				}
			case slices.Contains(s.fields[name], key):
				values, ok := scalarsOf(val)
				if !ok || keyIndex(n, key+"-ignore") >= 0 {
					ev.Locked = append(ev.Locked, key)
				} else {
					ev.Fields[key] = values
				}
			case s.File && key == "if" && val.Kind == yaml.ScalarNode:
				ev.If = strings.TrimSpace(val.Value)
				rows, ok := EventCondRows(name, ev.If)
				ev.IfRows, ev.IfRaw = rows, !ok
			case s.File && key == "inputs" && isEventSettings(val):
				for k := 0; k+1 < len(val.Content); k += 2 {
					ev.Settings = append(ev.Settings, OnSetting{val.Content[k].Value, val.Content[k+1].Value})
				}
			default:
				*kept = append(*kept, name+"."+key)
			}
		}
		for _, key := range s.fields[name] {
			if keyIndex(n, key+"-ignore") >= 0 && keyIndex(n, key) < 0 {
				ev.Locked = append(ev.Locked, key) // Actions refuses a field beside its -ignore twin
			}
		}
	}
	if len(ev.Fields) == 0 {
		ev.Fields = nil
	}
	return ev
}

// isEventSettings reports whether an event's inputs: maps names to scalars, as the page edits them.
func isEventSettings(n *yaml.Node) bool {
	for i := 1; i < len(n.Content); i += 2 {
		if n.Content[i].Kind != yaml.ScalarNode {
			return false
		}
	}
	return n.Kind == yaml.MappingNode
}

// hasComments reports whether n or anything in it carries a comment.
func hasComments(n *yaml.Node) bool {
	return n.HeadComment != "" || n.LineComment != "" || n.FootComment != "" || slices.ContainsFunc(n.Content, hasComments)
}

// scalarsOf reads a scalar or a list of scalars as strings.
func scalarsOf(n *yaml.Node) ([]string, bool) {
	switch n.Kind {
	case yaml.ScalarNode:
		if isEmpty(n) {
			return []string{}, true
		}
		return []string{n.Value}, true
	case yaml.SequenceNode:
		out := make([]string, 0, len(n.Content))
		for _, c := range n.Content {
			if c.Kind != yaml.ScalarNode {
				return nil, false
			}
			out = append(out, c.Value)
		}
		return out, true
	}
	return nil, false
}

func readDispatchInputs(n *yaml.Node) []OnInput {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	out := []OnInput{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		in := OnInput{Name: n.Content[i].Value}
		m := n.Content[i+1]
		if m.Kind != yaml.MappingNode {
			in.Locked = !isEmpty(m)
			out = append(out, in)
			continue
		}
		for j := 0; j+1 < len(m.Content); j += 2 {
			key, val := m.Content[j].Value, m.Content[j+1]
			if key == "options" {
				opts, ok := scalarsOf(val)
				in.Options, in.Locked = opts, in.Locked || !ok
				continue
			}
			if !slices.Contains(dispatchInputKeys, key) || val.Kind != yaml.ScalarNode || strings.Contains(val.Value, "\n") {
				in.Locked = true
				continue
			}
			switch key {
			case "description":
				in.Description = val.Value
			case "type":
				in.Type = val.Value
			case "required":
				in.Required = val.Value == "true"
				in.Locked = in.Locked || val.Value != "true" && val.Value != "false"
			case "default":
				in.Default = val.Value
			}
		}
		out = append(out, in)
	}
	return out
}

// openOn opens a workflow for an edit of on:, which it makes a block mapping first when it's an event name or a list
// of them; it returns the mapping and its decoded form. A missing on: is added before jobs: with no events.
func (s *OnSpec) openOn(content []byte, field string) (*editor, *yaml.Node, map[string]any, error) {
	e, err := openDoc(content, field, "a workflow file must be a block mapping")
	if err != nil {
		return nil, nil, nil, err
	}
	i := keyIndex(e.root, "on")
	if i >= 0 && e.root.Content[i+1].Kind == yaml.MappingNode {
		on := e.root.Content[i+1]
		if err := e.shared(on); err != nil {
			return nil, nil, nil, err
		}
		want, ok := e.want["on"].(map[string]any)
		if !ok || on.Style&yaml.FlowStyle != 0 {
			return nil, nil, nil, e.refuse("is written in flow style")
		}
		return e, on, want, nil
	}
	view := s.Read(content)
	if view.Locked != "" {
		return nil, nil, nil, e.refuse(view.Locked)
	}
	entries := []kv{}
	for _, ev := range view.Events {
		entries = append(entries, kv{ev.Name, nil})
	}
	for _, k := range view.Kept {
		entries = append(entries, kv{k, nil})
	}
	if i >= 0 {
		next := -1
		if i+2 < len(e.root.Content) {
			next = i + 2
		}
		if err := e.removeKey(e.root, e.want, "on"); err != nil {
			return nil, nil, nil, err
		}
		i = next
	} else {
		i = keyIndex(e.root, "jobs")
	}
	if len(entries) == 0 {
		return nil, nil, nil, nil // the caller adds its event as the whole on:
	}
	if err := e.insertEntry(e.root, i, "on", entries); err != nil {
		return nil, nil, nil, err
	}
	e.want["on"] = wantOf(entries)
	out, err := e.finish()
	if err != nil {
		return nil, nil, nil, err
	}
	return s.openOn(out, field)
}

func (s *OnSpec) checkOnEvent(event string) error {
	if !slices.Contains(s.Events, event) {
		return fmt.Errorf("%q isn't an event the Starts on page edits", event)
	}
	return nil
}

// newEventValue is what a new event starts with: a schedule needs a cron entry.
func newEventValue(event string) any {
	if event == "schedule" {
		return [][]kv{{{"cron", "0 3 * * *"}}}
	}
	return nil
}

// AddOnEvent adds an event to a workflow's on:.
func AddOnEvent(content []byte, event string) ([]byte, error) {
	return WorkflowOn.AddEvent(content, event)
}

// AddEvent adds an event to on:, adding on: when the file has none. An event already there is left as it is.
func (s *OnSpec) AddEvent(content []byte, event string) ([]byte, error) {
	if !slices.Contains(s.Hidden, event) { // a hidden one is added only by its own link, giving an event-less file ▶ Run now
		if err := s.checkOnEvent(event); err != nil {
			return nil, err
		}
	}
	e, on, want, err := s.openOn(content, "on."+event)
	if err != nil {
		return nil, err
	}
	if e == nil { // no events at all: on: with this one
		return addOn(content, event)
	}
	if keyIndex(on, event) >= 0 {
		return content, nil
	}
	at := -1
	for _, later := range s.Events[slices.Index(s.Events, event)+1:] {
		if j := keyIndex(on, later); j >= 0 && (at < 0 || j < at) {
			at = j
		}
	}
	if err := e.insertEntry(on, at, event, newEventValue(event)); err != nil {
		return nil, err
	}
	want[event] = wantOf(newEventValue(event))
	return e.finish()
}

// RemoveOnEvent removes an event from a workflow's on:.
func RemoveOnEvent(content []byte, event string) ([]byte, error) {
	return WorkflowOn.RemoveEvent(content, event)
}

// RemoveEvent removes an event from on:. A workflow's last one stays, as a workflow with no event never runs; a
// pipeline file's last one takes on: with it.
func (s *OnSpec) RemoveEvent(content []byte, event string) ([]byte, error) {
	if err := s.checkOnEvent(event); err != nil {
		return nil, err
	}
	e, on, want, err := s.openOn(content, "on."+event)
	if err != nil {
		return nil, err
	}
	if e == nil || keyIndex(on, event) < 0 {
		return content, nil
	}
	if len(on.Content) == 2 && s.File {
		if err := e.removeKey(e.root, e.want, "on"); err != nil {
			return nil, err
		}
		out, err := e.finish()
		if err != nil || !slices.Contains(s.Hidden, "workflow_dispatch") {
			return out, err
		}
		return addOn(out, "workflow_dispatch") // its trigger row stays, so ▶ Run now still runs it
	}
	if len(on.Content) == 2 {
		return nil, errors.New("a workflow needs an event to run on: add another one first")
	}
	if err := e.removeKey(on, want, event); err != nil {
		return nil, err
	}
	return e.finish()
}

// addOn adds on: with event to a file that has none.
func addOn(content []byte, event string) ([]byte, error) {
	e, err := openDoc(content, "on", "a workflow file must be a block mapping")
	if err != nil {
		return nil, err
	}
	entries := []kv{{event, newEventValue(event)}}
	if err := e.insertEntry(e.root, keyIndex(e.root, "jobs"), "on", entries); err != nil {
		return nil, err
	}
	e.want["on"] = wantOf(entries)
	return e.finish()
}

// eventMap is an event's value in on: and its decoded form, made a mapping when it was empty.
func (e *editor) eventMap(on *yaml.Node, want map[string]any, event string) (*yaml.Node, map[string]any, error) {
	i := keyIndex(on, event)
	if i < 0 {
		return nil, nil, fmt.Errorf("on: has no %s", event)
	}
	v := on.Content[i+1]
	if err := e.shared(v); err != nil {
		return nil, nil, err
	}
	if isEmpty(v) {
		return nil, nil, nil
	}
	m, ok := want[event].(map[string]any)
	if v.Kind != yaml.MappingNode || !ok || v.Style&yaml.FlowStyle != 0 {
		return nil, nil, e.refuse("isn't a block mapping")
	}
	return v, m, nil
}

// SetOnField sets one field of an event of a workflow's on:.
func SetOnField(content []byte, event, field string, values []string) ([]byte, error) {
	return WorkflowOn.SetField(content, event, field, values)
}

// SetField sets one field of an event: its branches, tags, paths or activity types, a schedule's crons, or one of
// Anorak's filters. No values removes the field; an event left with none is just its name. A field whose -ignore twin
// is set can't be set too.
func (s *OnSpec) SetField(content []byte, event, field string, values []string) ([]byte, error) {
	if err := s.checkOnEvent(event); err != nil {
		return nil, err
	}
	if !slices.Contains(s.fields[event], field) {
		return nil, fmt.Errorf("%s has no field %s the Starts on page edits", event, field)
	}
	values = slices.DeleteFunc(slices.Clone(values), func(s string) bool { return strings.TrimSpace(s) == "" })
	content, err := s.AddEvent(content, event)
	if err != nil {
		return nil, err
	}
	e, on, want, err := s.openOn(content, "on."+event+"."+field)
	if err != nil {
		return nil, err
	}
	if event == "schedule" {
		if len(values) == 0 {
			return nil, errors.New("a schedule needs a cron: remove the event instead")
		}
		if i := keyIndex(on, event); i >= 0 && (hasComments(on.Content[i]) || hasComments(on.Content[i+1])) {
			return nil, e.refuse("has comments a cron edit would lose")
		}
		crons := make([][]kv, len(values))
		for i, c := range values {
			if err := checkCron(c); err != nil {
				return nil, err
			}
			crons[i] = []kv{{"cron", c}}
		}
		i := keyIndex(on, event)
		next := -1
		if i+2 < len(on.Content) {
			next = i + 2
		}
		if err := e.removeKey(on, want, event); err != nil {
			return nil, err
		}
		if err := e.insertEntry(on, next, event, crons); err != nil {
			return nil, err
		}
		want[event] = wantOf(crons)
		return e.finish()
	}
	m, mWant, err := e.eventMap(on, want, event)
	if err != nil {
		return nil, err
	}
	switch {
	case m == nil && len(values) == 0:
		return content, nil
	case m == nil:
		i := keyIndex(on, event)
		if err := e.replaceScalarWithMap(on, on.Content[i+1], field, flowList(values)); err != nil {
			return nil, err
		}
		want[event] = map[string]any{field: wantOf(flowList(values))}
	case keyIndex(m, field+"-ignore") >= 0:
		return nil, e.refuse("is set with " + field + "-ignore, which Actions doesn't allow beside it")
	case len(values) == 0:
		if err := e.removeKey(m, mWant, field); err != nil {
			return nil, err
		}
		if len(mWant) == 0 {
			want[event] = nil
		}
	default:
		if err := e.setFlowList(m, mWant, field, values, orderedAt(m, s.fields[event], field)); err != nil {
			return nil, err
		}
	}
	return e.finish()
}

// SetEventIf sets the condition of a pipeline file's event; none removes it.
func SetEventIf(content []byte, event, cond string) ([]byte, error) {
	return setEventValue(content, event, "", cond)
}

// SetEventInput sets what a pipeline file's event fills one of the file's settings with; no value removes it.
func SetEventInput(content []byte, event, name, value string) ([]byte, error) {
	if name == "" {
		return nil, errors.New("give the setting's name")
	}
	return setEventValue(content, event, name, value)
}

// setEventValue sets an event's if:, or its inputs: entry input, which come after its filters.
func setEventValue(content []byte, event, input, value string) ([]byte, error) {
	field, key, written := "on."+event+".if", "if", any(value)
	if input != "" {
		field, key, written = "on."+event+".inputs."+input, "inputs", []kv{{input, value}}
	}
	e, on, want, err := PipelineOn.openOn(content, field)
	if err != nil {
		return nil, err
	}
	i := -1
	if e != nil {
		i = keyIndex(on, event)
	}
	if value == "" && (i < 0 || on.Content[i+1].Kind != yaml.MappingNode || keyIndex(on.Content[i+1], key) < 0) {
		return content, nil
	} else if i < 0 {
		return nil, fmt.Errorf("on: has no %s", event)
	}
	m, mWant, err := e.eventMap(on, want, event)
	if err != nil {
		return nil, err
	}
	if m == nil {
		if err := e.replaceScalarWithMap(on, on.Content[i+1], key, written); err != nil {
			return nil, err
		}
		want[event] = wantOf([]kv{{key, written}})
		return e.finish()
	}
	if input == "" && value != "" {
		if err := e.setKey(m, mWant, key, value, keyIndex(m, "inputs")); err != nil {
			return nil, err
		}
		return e.finish()
	}
	inputs := mapGet(m, "inputs")
	switch {
	case input == "":
	case inputs == nil:
		if err := e.insertEntry(m, -1, key, written); err != nil {
			return nil, err
		}
		mWant[key] = wantOf(written)
		return e.finish()
	case isEmpty(inputs):
		if value == "" {
			return content, nil
		}
		if err := e.replaceScalarWithMap(m, inputs, input, value); err != nil {
			return nil, err
		}
		mWant[key] = wantOf(written)
		return e.finish()
	default:
		inWant, ok := mWant[key].(map[string]any)
		if inputs.Kind != yaml.MappingNode || !ok || inputs.Style&yaml.FlowStyle != 0 {
			return nil, e.refuse("is in inputs: that isn't a block mapping")
		}
		if err := e.shared(inputs); err != nil {
			return nil, err
		}
		if value != "" {
			if err := e.setKey(inputs, inWant, input, value, -1); err != nil {
				return nil, err
			}
			return e.finish()
		}
		if keyIndex(inputs, input) < 0 {
			return content, nil
		}
		if len(inputs.Content) > 2 {
			if err := e.removeKey(inputs, inWant, input); err != nil {
				return nil, err
			}
			return e.finish()
		}
	}
	if err := e.removeKey(m, mWant, key); err != nil { // the condition, or the last input with its inputs:
		return nil, err
	}
	if len(mWant) == 0 {
		want[event] = nil
	}
	return e.finish()
}

// checkCron refuses a cron that isn't five fields, as Actions reads them.
func checkCron(c string) error {
	if len(strings.Fields(c)) != 5 {
		return fmt.Errorf("%q isn't a cron of five fields, like 0 3 * * *", c)
	}
	return nil
}

func checkDispatchInput(in OnInput) error {
	switch {
	case !IsNodeID(in.Name):
		return fmt.Errorf("%q isn't an input name: letters, digits, - and _, starting with a letter or _", in.Name)
	case in.Type != "" && !slices.Contains(DispatchInputTypes, in.Type):
		return fmt.Errorf("%q isn't one of %s", in.Type, strings.Join(DispatchInputTypes, ", "))
	case in.Type == "choice" && len(in.Options) == 0:
		return errors.New("a choice input needs options")
	case in.Type == "choice" && in.Default != "" && !slices.Contains(in.Options, in.Default):
		return fmt.Errorf("the default %q isn't one of the options", in.Default)
	case in.Type == "boolean" && in.Default != "" && in.Default != "true" && in.Default != "false":
		return errors.New("a boolean input's default is true or false")
	}
	return nil
}

// dispatchInputEntry is an input as written: its keys in Actions' order, only those set.
func dispatchInputEntry(in OnInput) []kv {
	var entry []kv
	if in.Description != "" {
		entry = append(entry, kv{"description", in.Description})
	}
	entry = append(entry, kv{"type", cmpOr(in.Type, "string")})
	if in.Required {
		entry = append(entry, kv{"required", "true"})
	}
	if in.Default != "" {
		entry = append(entry, kv{"default", in.Default})
	}
	if in.Type == "choice" {
		entry = append(entry, kv{"options", flowList(in.Options)})
	}
	return entry
}

func cmpOr(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// SetOnInput writes a workflow_dispatch input: an existing one key by key, a new one last; it adds workflow_dispatch
// when it's missing.
func SetOnInput(content []byte, in OnInput) ([]byte, error) {
	return setOnInput(content, in, false)
}

// AddOnInput adds a new workflow_dispatch input, refusing a name that's taken.
func AddOnInput(content []byte, in OnInput) ([]byte, error) {
	return setOnInput(content, in, true)
}

func setOnInput(content []byte, in OnInput, adding bool) ([]byte, error) {
	if err := checkDispatchInput(in); err != nil {
		return nil, err
	}
	content, err := AddOnEvent(content, "workflow_dispatch")
	if err != nil {
		return nil, err
	}
	e, on, want, err := WorkflowOn.openOn(content, "on.workflow_dispatch.inputs."+in.Name)
	if err != nil {
		return nil, err
	}
	entry := dispatchInputEntry(in)
	wd, wdWant, err := e.eventMap(on, want, "workflow_dispatch")
	if err != nil {
		return nil, err
	}
	if wd == nil {
		if err := e.replaceScalarWithMap(on, on.Content[keyIndex(on, "workflow_dispatch")+1], "inputs", []kv{{in.Name, entry}}); err != nil {
			return nil, err
		}
		want["workflow_dispatch"] = wantOf([]kv{{"inputs", []kv{{in.Name, entry}}}})
		return e.finish()
	}
	inputs := mapGet(wd, "inputs")
	switch {
	case inputs == nil:
		if err := e.insertEntry(wd, -1, "inputs", []kv{{in.Name, entry}}); err != nil {
			return nil, err
		}
		wdWant["inputs"] = wantOf([]kv{{in.Name, entry}})
		return e.finish()
	case isEmpty(inputs):
		if err := e.replaceScalarWithMap(wd, inputs, in.Name, entry); err != nil {
			return nil, err
		}
		wdWant["inputs"] = wantOf([]kv{{in.Name, entry}})
		return e.finish()
	}
	inWant, ok := wdWant["inputs"].(map[string]any)
	if inputs.Kind != yaml.MappingNode || !ok || inputs.Style&yaml.FlowStyle != 0 {
		return nil, e.refuse("is in inputs: that isn't a block mapping")
	}
	if err := e.shared(inputs); err != nil {
		return nil, err
	}
	i := keyIndex(inputs, in.Name)
	switch {
	case i < 0:
		if err := e.insertEntry(inputs, -1, in.Name, entry); err != nil {
			return nil, err
		}
		inWant[in.Name] = wantOf(entry)
		return e.finish()
	case adding:
		return nil, fmt.Errorf("an input %s already exists", in.Name)
	case isEmpty(inputs.Content[i+1]): // name: with nothing after it: its keys go under that line, which keeps its comments
		var b strings.Builder
		if err := e.render(&b, entry, e.m.blockIndent(inputs)+e.unit, ""); err != nil {
			return nil, err
		}
		e.insert(e.t.nextLine(e.m.ext[inputs.Content[i+1]].start), b.String())
		inWant[in.Name] = wantOf(entry)
		return e.finish()
	}
	if err := e.setInputKeys(inputs.Content[i+1], inWant, in); err != nil {
		return nil, err
	}
	return e.finish()
}

// setInputKeys rewrites an input's keys one by one, so its comments and order stay; an input the page shows locked,
// or written as anything but a block mapping, is refused.
func (e *editor) setInputKeys(m *yaml.Node, inWant map[string]any, in OnInput) error {
	if err := e.shared(m); err != nil {
		return err
	}
	read := readDispatchInputs(&yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{{Kind: yaml.ScalarNode, Value: in.Name}, m}})
	want, ok := inWant[in.Name].(map[string]any)
	if len(read) != 1 || read[0].Locked || m.Kind != yaml.MappingNode || m.Style&yaml.FlowStyle != 0 || !ok {
		return e.refuse("is written in a way this page can't edit")
	}
	at := func(key string) int { return orderedAt(m, dispatchInputKeys, key) }
	set := func(key, value string) error {
		if value == "" {
			return e.removeKey(m, want, key)
		}
		return e.setKey(m, want, key, value, at(key))
	}
	required := ""
	if in.Required {
		required = "true"
	} else if r := mapGet(m, "required"); r != nil && r.Value == "false" {
		required = "false" // written out, it stays
	}
	keys := [][2]string{{"description", in.Description}, {"required", required}, {"default", in.Default}}
	if in.Type != "" { // an input without type: is a string, and stays without one
		keys = append(keys, [2]string{"type", in.Type})
	}
	for _, f := range keys {
		if err := set(f[0], f[1]); err != nil {
			return err
		}
	}
	if in.Type == "choice" {
		return e.setFlowList(m, want, "options", in.Options, at("options"))
	}
	return e.removeKey(m, want, "options")
}

// RemoveOnInput removes a workflow_dispatch input; the last takes inputs: along.
func RemoveOnInput(content []byte, name string) ([]byte, error) {
	e, on, want, err := WorkflowOn.openOn(content, "on.workflow_dispatch.inputs."+name)
	if err != nil || e == nil || keyIndex(on, "workflow_dispatch") < 0 {
		return content, err
	}
	wd, wdWant, err := e.eventMap(on, want, "workflow_dispatch")
	if err != nil || wd == nil {
		return content, err
	}
	inputs := mapGet(wd, "inputs")
	inWant, _ := wdWant["inputs"].(map[string]any)
	if inputs == nil || keyIndex(inputs, name) < 0 || inWant == nil {
		return content, nil
	}
	if len(inputs.Content) == 2 {
		err = e.removeKey(wd, wdWant, "inputs")
		if err == nil && len(wdWant) == 0 {
			want["workflow_dispatch"] = nil
		}
	} else if err = e.shared(inputs); err == nil {
		err = e.removeKey(inputs, inWant, name)
	}
	if err != nil {
		return nil, err
	}
	return e.finish()
}
