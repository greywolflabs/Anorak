// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package pipeline parses Anorak CI files and the pipeline file a trigger runs, and validates trigger params against them.
// It must not import any gitea.dev package, see TestNoGiteaImports.
package pipeline

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

type ParamType string

const (
	ParamString  ParamType = "string"
	ParamNumber  ParamType = "number"
	ParamBoolean ParamType = "boolean"
	ParamChoice  ParamType = "choice"
)

// Param is one entry of on.workflow_dispatch.inputs. Default is the YAML scalar text, meaningful only when HasDefault is set.
type Param struct {
	Name        string    `json:"name"`
	Type        ParamType `json:"type"`
	Description string    `json:"description"`
	Required    bool      `json:"required"`
	HasDefault  bool      `json:"has_default"`
	Default     string    `json:"default"`
	Choices     []string  `json:"choices"`
}

type Pipeline struct {
	Name        string
	Description string
	Params      []Param // in file order
	Dispatch    bool    // the file declares workflow_dispatch, the only event whose jobs get inputs.*
	Called      bool    // a pipeline file: its params are its workflow_call inputs, and a run calls it from a generated caller
	On          yaml.Node
}

// FieldError is a problem with one field, named like "inputs.env" in a pipeline file or like "env" in a params map.
type FieldError struct {
	Field   string
	Message string
}

func (e FieldError) Error() string {
	if e.Field == "" {
		return e.Message
	}
	return e.Field + ": " + e.Message
}

type FieldErrors []FieldError

func (e FieldErrors) Error() string {
	msgs := make([]string, len(e))
	for i, fe := range e {
		msgs[i] = fe.Error()
	}
	return strings.Join(msgs, "; ")
}

// ParseFile reads the CI file at path that a trigger runs. A pipeline file (IsPipelinePath) that declares workflow_call
// is Called: its params are its workflow_call inputs, and a bare workflow_dispatch beside it only means it can be run by
// hand. One whose workflow_dispatch declares inputs, and any other file, keeps its workflow_dispatch params.
func ParseFile(path string, content []byte) (*Pipeline, error) {
	if !IsPipelinePath(path) {
		return Parse(content)
	}
	p, err := parseHeader(content)
	if err != nil {
		return nil, err
	}
	if inputs := dispatchInputsNode(&p.On); !declaresEvent(&p.On, "workflow_call") || inputs != nil && inputs.ShortTag() != "!!null" {
		return Parse(content)
	}
	params, errs := parseCallInputs(&p.On)
	p.Params, p.Called = params, true
	if len(errs) > 0 {
		return nil, errs
	}
	return p, nil
}

func parseHeader(content []byte) (*Pipeline, error) {
	var doc struct {
		Name        string    `yaml:"name"`
		Description string    `yaml:"description"`
		On          yaml.Node `yaml:"on"`
	}
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil, fmt.Errorf("invalid yaml: %w", err)
	}
	return &Pipeline{Name: strings.TrimSpace(doc.Name), Description: strings.TrimSpace(doc.Description), On: doc.On}, nil
}

// Parse reads a CI file. A CI file is a Gitea Actions workflow; params are its workflow_dispatch inputs.
func Parse(content []byte) (*Pipeline, error) {
	var doc struct {
		Name        string    `yaml:"name"`
		Description string    `yaml:"description"`
		On          yaml.Node `yaml:"on"`
	}
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil, fmt.Errorf("invalid yaml: %w", err)
	}

	p := &Pipeline{Name: strings.TrimSpace(doc.Name), Description: strings.TrimSpace(doc.Description), On: doc.On}
	params, errs := parseDispatchInputs(&doc.On)
	p.Params = params
	p.Dispatch = declaresDispatch(&doc.On)
	if len(errs) > 0 {
		return nil, errs
	}
	return p, nil
}

// declaresDispatch reports whether on lists workflow_dispatch, in any of the forms `on: workflow_dispatch`, `on: [push, workflow_dispatch]` or a mapping.
func declaresDispatch(on *yaml.Node) bool {
	return declaresEvent(on, "workflow_dispatch")
}

func declaresEvent(on *yaml.Node, event string) bool {
	switch on.Kind {
	case yaml.ScalarNode:
		return on.Value == event
	case yaml.SequenceNode:
		return slices.ContainsFunc(on.Content, func(n *yaml.Node) bool { return n.Value == event })
	case yaml.MappingNode:
		for i := 0; i < len(on.Content); i += 2 {
			if on.Content[i].Value == event {
				return true
			}
		}
	}
	return false
}

// dispatchInputsNode returns the inputs mapping of workflow_dispatch, or nil if there is none.
func dispatchInputsNode(on *yaml.Node) *yaml.Node {
	if on.Kind != yaml.MappingNode {
		return nil // `on: push` and `on: [push]` carry no inputs
	}
	for i := 0; i+1 < len(on.Content); i += 2 {
		if on.Content[i].Value != "workflow_dispatch" {
			continue
		}
		dispatch := on.Content[i+1]
		if dispatch.Kind != yaml.MappingNode {
			return nil // `workflow_dispatch:` without a body
		}
		for j := 0; j+1 < len(dispatch.Content); j += 2 {
			if dispatch.Content[j].Value == "inputs" {
				return dispatch.Content[j+1]
			}
		}
	}
	return nil
}

func parseDispatchInputs(on *yaml.Node) ([]Param, FieldErrors) {
	inputs := dispatchInputsNode(on)
	if inputs == nil || inputs.Kind == yaml.ScalarNode && inputs.Tag == "!!null" {
		return nil, nil
	}
	if inputs.Kind != yaml.MappingNode {
		return nil, FieldErrors{{"on.workflow_dispatch.inputs", "must be a mapping"}}
	}
	var params []Param
	var errs FieldErrors
	for i := 0; i+1 < len(inputs.Content); i += 2 {
		name := inputs.Content[i].Value
		param, paramErrs := parseParam(name, inputs.Content[i+1])
		errs = append(errs, paramErrs...)
		if len(paramErrs) == 0 {
			params = append(params, param)
		}
	}
	return params, errs
}

func parseParam(name string, node *yaml.Node) (Param, FieldErrors) {
	field := "inputs." + name
	param := Param{Name: name, Type: ParamString}
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return param, nil // `name:` with no body is an optional string
	}
	var raw struct {
		Description string      `yaml:"description"`
		Required    bool        `yaml:"required"`
		Type        string      `yaml:"type"`
		Default     yaml.Node   `yaml:"default"`
		Options     []yaml.Node `yaml:"options"`
	}
	if err := node.Decode(&raw); err != nil {
		return param, FieldErrors{{field, "invalid definition: " + err.Error()}}
	}
	param.Description = raw.Description
	param.Required = raw.Required
	if raw.Type != "" {
		param.Type = ParamType(raw.Type)
	}

	var errs FieldErrors
	switch param.Type {
	case ParamString, ParamNumber, ParamBoolean, ParamChoice:
	default:
		return param, FieldErrors{{field + ".type", fmt.Sprintf("unsupported type %q, want string, number, boolean or choice", raw.Type)}}
	}

	if raw.Default.Kind != 0 && raw.Default.Tag != "!!null" {
		if raw.Default.Kind != yaml.ScalarNode {
			errs = append(errs, FieldError{field + ".default", "must be a scalar"})
		} else {
			param.HasDefault = true
			param.Default = raw.Default.Value
		}
	}

	if param.Type == ParamChoice {
		for _, opt := range raw.Options {
			if opt.Kind != yaml.ScalarNode {
				errs = append(errs, FieldError{field + ".options", "must be a list of scalars"})
				break
			}
			if slices.Contains(param.Choices, opt.Value) {
				errs = append(errs, FieldError{field + ".options", fmt.Sprintf("duplicate option %q", opt.Value)})
				continue
			}
			param.Choices = append(param.Choices, opt.Value)
		}
		if len(raw.Options) == 0 {
			errs = append(errs, FieldError{field + ".options", "is required for type choice"})
		}
	} else if len(raw.Options) > 0 {
		errs = append(errs, FieldError{field + ".options", "is only allowed for type choice"})
	}

	if param.HasDefault && len(errs) == 0 {
		if err := param.check(param.Default); err != nil {
			errs = append(errs, FieldError{field + ".default", err.Error()})
		}
	}
	return param, errs
}

// check validates one value against the param's type.
func (p *Param) check(v any) error {
	switch p.Type {
	case ParamBoolean:
		switch b := v.(type) {
		case bool:
			return nil
		case string:
			if b == "true" || b == "false" {
				return nil
			}
		}
		return errors.New("must be true or false")
	case ParamNumber:
		var s string
		switch n := v.(type) {
		case int, int64, float64:
			s = fmt.Sprint(n)
		case string:
			s = strings.TrimSpace(n)
		}
		if f, err := strconv.ParseFloat(s, 64); err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return errors.New("must be a number")
		}
		return nil
	}
	s, ok := v.(string)
	if !ok {
		return errors.New("must be a string")
	}
	if p.Type == ParamChoice && !slices.Contains(p.Choices, s) {
		return fmt.Errorf("%q is not one of %s", s, strings.Join(p.Choices, ", "))
	}
	return nil
}

// Validate checks a params map against the definitions. It reports every problem, as FieldErrors.
// Values may be typed (bool, int, float64) or strings, as posted by a form.
func (p *Pipeline) Validate(params map[string]any) error {
	var errs FieldErrors
	for _, def := range p.Params {
		v, ok := params[def.Name]
		if s, isStr := v.(string); ok && isStr && s == "" && def.Type != ParamString {
			ok = false // an empty form field counts as not provided
		}
		if !ok || v == nil {
			if def.Required && !def.HasDefault {
				errs = append(errs, FieldError{def.Name, "is required"})
			}
			continue
		}
		if err := def.check(v); err != nil {
			errs = append(errs, FieldError{def.Name, err.Error()})
		}
	}
	for _, name := range sortedKeys(params) {
		if !slices.ContainsFunc(p.Params, func(d Param) bool { return d.Name == name }) {
			errs = append(errs, FieldError{name, "is not a param of this pipeline"})
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return errs
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
