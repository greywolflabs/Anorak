// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"errors"
	"fmt"
	"strings"

	"gitea.dev/modules/anorak/pipeline"
)

// OnEditOp is one edit of the Starts on page: add_event, remove_event, set_field (an event's field to values), set_input
// (a workflow_dispatch input, key by key), add_input (a new one), remove_input, or a pipeline file's set_if (an event's
// condition as rows, or as value), set_setting (the setting name an event fills with value, none to stop) and set_anorak (its anorak:
// block's status and cancel-older, and runs-here when given).
type OnEditOp struct {
	Op          string            `json:"op"`
	Event       string            `json:"event,omitempty"`
	Field       string            `json:"field,omitempty"`
	Values      []string          `json:"values,omitempty"`
	Input       *pipeline.OnInput `json:"input,omitempty"`
	Name        string            `json:"name,omitempty"`
	Status      string            `json:"status,omitempty"`
	CancelOlder bool              `json:"cancel_older,omitempty"`
	RunsHere    *bool             `json:"runs_here,omitempty"` // nil keeps what the file says

	Rows  []pipeline.EventCondRow `json:"rows,omitempty"`
	Value string                  `json:"value,omitempty"`
}

// maxOnEditOps bounds one request's edits, as the node page's.
const maxOnEditOps = 20

// ApplyOnEdits applies the Starts on page's edits to a workflow file in order.
func ApplyOnEdits(content []byte, ops []OnEditOp) ([]byte, error) {
	return ApplyOnEditsTo(pipeline.WorkflowOn, content, ops)
}

// ApplyOnEditsTo applies the Starts on page's edits to a file whose on: spec says, in order. Inputs are a workflow's.
func ApplyOnEditsTo(spec *pipeline.OnSpec, content []byte, ops []OnEditOp) ([]byte, error) {
	if len(ops) > maxOnEditOps {
		return nil, fmt.Errorf("at most %d edits at once", maxOnEditOps)
	}
	var err error
	for _, op := range ops {
		if spec.File && strings.HasSuffix(op.Op, "_input") {
			return nil, errors.New("a pipeline file's settings are its workflow_call inputs: change them on its Details")
		}
		if !spec.File && (op.Op == "set_if" || op.Op == "set_setting") {
			return nil, errors.New("only a pipeline file's events take a condition and settings")
		}
		switch op.Op {
		case "add_event":
			content, err = spec.AddEvent(content, op.Event)
		case "remove_event":
			content, err = spec.RemoveEvent(content, op.Event)
		case "set_field":
			content, err = spec.SetField(content, op.Event, op.Field, op.Values)
		case "set_if":
			cond := strings.TrimSpace(op.Value) // one the rows can't show
			if cond == "" {
				cond, err = pipeline.EventCondText(op.Event, op.Rows)
			}
			if err == nil {
				content, err = pipeline.SetEventIf(content, op.Event, cond)
			}
		case "set_setting":
			content, err = pipeline.SetEventInput(content, op.Event, op.Name, strings.TrimSpace(op.Value))
		case "set_anorak":
			if !spec.File {
				return nil, errors.New("only a pipeline file has an anorak: block")
			}
			b := pipeline.AnorakBlock{
				Status: strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(op.Status), "anorak/")), CancelOlder: op.CancelOlder,
				RunsHere: *cmp.Or(op.RunsHere, new(pipeline.RunsHereOf(content))),
			}
			content, err = pipeline.SetAnorakBlock(content, b)
		case "set_input":
			if op.Input == nil {
				return nil, errors.New("set_input needs an input")
			}
			content, err = pipeline.SetOnInput(content, *op.Input)
		case "add_input":
			if op.Input == nil {
				return nil, errors.New("add_input needs an input")
			}
			content, err = pipeline.AddOnInput(content, *op.Input)
		case "remove_input":
			content, err = pipeline.RemoveOnInput(content, op.Name)
		default:
			return nil, fmt.Errorf("unknown edit %q", op.Op)
		}
		if err != nil {
			return nil, err
		}
		if len(content) > MaxPipelineFileSize {
			return nil, ErrPipelineFileTooLarge
		}
	}
	return content, nil
}
