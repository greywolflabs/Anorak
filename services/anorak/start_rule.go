// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/pipeline"

	"go.yaml.in/yaml/v4"
)

// StartRule is what a repository's own pipeline file says starts it: the events of its on: and its anorak: block.
type StartRule struct {
	Name        string // the status it posts as anorak/<name>: anorak.status, else the file's name
	Events      []*anorak_model.EventConfig
	CancelOlder bool
	RunsHere    bool     // anorak.runs-here: in a shared pipeline repository, its events also start it there
	Notes       []string // events of on: that can't start a pipeline, left out
	Problems    []string // why the rule can't be used as written: the pipeline keeps the rule it had
}

// Starts reports whether the rule has events, so the pipeline has a trigger row.
func (r *StartRule) Starts() bool {
	return len(r.Events) > 0 && len(r.Problems) == 0
}

// anorakBlockKeys are the keys of a pipeline file's top-level anorak: block.
var anorakBlockKeys = []string{"status", "cancel-older", "runs-here"}

// StartRuleOf reads a pipeline file's start rule. It never fails: what can't be read is a problem of the rule.
func StartRuleOf(path string, content []byte) *StartRule {
	r := &StartRule{Name: fileStem(path)}
	var doc struct {
		On     yaml.Node `yaml:"on"`
		Anorak yaml.Node `yaml:"anorak"`
	}
	if err := yaml.Unmarshal(content, &doc); err != nil {
		r.Problems = append(r.Problems, "the file isn't valid YAML: "+err.Error())
		return r
	}
	r.Problems = append(r.Problems, r.readAnorakBlock(&doc.Anorak)...)
	if !triggerNameRegexp.MatchString(r.Name) {
		r.Problems = append(r.Problems, fmt.Sprintf("%q can't be a status name (1 to 64 letters, digits, dots, dashes or underscores): set anorak.status", r.Name))
	}

	events, notes := readOn(&doc.On, true)
	for _, n := range notes {
		if n.Blocking {
			r.Problems = append(r.Problems, "on: "+n.Text)
		} else {
			r.Notes = append(r.Notes, n.Text)
		}
	}
	if len(events) == 0 {
		return r
	}
	for _, e := range normalizeEvents(events) {
		r.Problems = append(r.Problems, "on: "+eventFieldName(e.Field, events)+": "+e.Message)
	}
	r.Events = events

	p, err := pipeline.ParseFile(path, content)
	if errs, ok := errors.AsType[pipeline.FieldErrors](err); ok {
		for _, e := range errs {
			r.Problems = append(r.Problems, e.Error())
		}
	} else if err != nil {
		r.Problems = append(r.Problems, err.Error())
	} else if errs, ok := errors.AsType[pipeline.FieldErrors](pipeline.ValidateParams(p.Params, map[string]any{})); ok {
		for _, e := range errs { // a start rule runs with the settings' defaults
			r.Problems = append(r.Problems, fmt.Sprintf("setting %s: %s, and a start rule runs with the defaults: give it a default", e.Field, e.Message))
		}
	}
	return r
}

func (r *StartRule) readAnorakBlock(n *yaml.Node) []string {
	switch {
	case n.Kind == 0 || n.ShortTag() == "!!null":
		return nil
	case n.Kind != yaml.MappingNode:
		return []string{"anorak: must be a mapping of " + strings.Join(anorakBlockKeys, ", ")}
	}
	var problems []string
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, value := n.Content[i].Value, n.Content[i+1]
		switch {
		case key == "status" && value.Kind == yaml.ScalarNode && value.ShortTag() == "!!str" && value.Value != "":
			r.Name = strings.TrimPrefix(value.Value, "anorak/")
		case key == "status":
			problems = append(problems, "anorak.status: must be a name, like build")
		case key == "cancel-older" && value.Kind == yaml.ScalarNode && value.ShortTag() == "!!bool":
			r.CancelOlder, _ = strconv.ParseBool(value.Value)
		case key == "cancel-older":
			problems = append(problems, "anorak.cancel-older: must be true or false")
		case key == "runs-here" && value.Kind == yaml.ScalarNode && value.ShortTag() == "!!bool":
			r.RunsHere, _ = strconv.ParseBool(value.Value)
		case key == "runs-here":
			problems = append(problems, "anorak.runs-here: must be true or false")
		default:
			problems = append(problems, fmt.Sprintf("anorak.%s: unknown key, the block has %s", key, strings.Join(anorakBlockKeys, ", ")))
		}
	}
	return problems
}

// eventFieldName turns normalizeEvents' "events[1].activity_types[0]" into the file's words, "pull_request.types[0]".
func eventFieldName(field string, events []*anorak_model.EventConfig) string {
	var i int
	if _, err := fmt.Sscanf(field, "events[%d]", &i); err != nil || i < 0 || i >= len(events) {
		return field
	}
	_, rest, _ := strings.Cut(field, "]")
	return events[i].Type + strings.Replace(rest, ".activity_types", ".types", 1)
}
