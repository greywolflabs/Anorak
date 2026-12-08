// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package builtin

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"gitea.dev/actionslib/pkg/expreval"
	"gitea.dev/actionslib/pkg/exprparser"
	"gitea.dev/actionslib/pkg/model"
	actions_model "gitea.dev/models/actions"
	"gitea.dev/modules/anorak/pipeline"

	"go.yaml.in/yaml/v4"
)

// ReadNodeFile reads a node file of the run's CI repo at the run's CI commit, through the Pipelines tab's checks: services/anorak sets it.
var ReadNodeFile func(ctx context.Context, run *actions_model.ActionRun, path string) ([]byte, error)

// customNode is a ./nodes/<name>.yaml step resolved to the built-in node it runs.
type customNode struct {
	kind      pipeline.Kind
	inputs    map[string]string
	condition func(expr string, outputs map[string]any) (bool, error)
}

// resolveNodeFile reads the step's node file at the run's CI commit and gives the built-in node's inputs: the file's
// runs.with, evaluated with the file's own inputs (the step's with: over the defaults) and github, nothing else.
func resolveNodeFile(ctx context.Context, run *actions_model.ActionRun, p string, ev *evaluator, with yaml.Node) (*customNode, error) {
	if !pipeline.IsNodeFilePath(p) {
		return nil, fmt.Errorf("%s isn't a node file: node files sit directly in nodes/, named like a job", p)
	}
	if ReadNodeFile == nil {
		return nil, errors.New("Anorak can't read node files")
	}
	content, err := ReadNodeFile(ctx, run, p)
	if err != nil {
		return nil, fmt.Errorf("Anorak couldn't read %s at the pipeline repo's commit %.10s: %w", p, run.WorkflowCommitSHA, err)
	}
	nf, err := pipeline.ParseNodeFile(p, content)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	if errs, _ := nf.Validate(pipeline.Options{}); len(errs) > 0 {
		msg := fmt.Sprintf("%s: %s %s", p, errs[0].Field, errs[0].Message)
		if len(errs) > 1 {
			msg += fmt.Sprintf(" (and %d more)", len(errs)-1)
		}
		return nil, errors.New(msg)
	}
	if v := withValue(with, "when-no-starter"); strings.Contains(v, "${{") {
		return nil, errors.New("with.when-no-starter must name a person, not come from an expression")
	}
	step, err := ev.mapping(with, "with", nil)
	if err != nil {
		return nil, err
	}
	runAs := map[string]string{}
	for _, k := range []string{"runs-as", "when-no-starter"} {
		if v, ok := step[k]; ok {
			runAs[k] = v
			delete(step, k)
		}
	}
	defaults := newNodeFileEvaluator(ev, nil)
	inputs, err := nf.MergeInputs(step, defaults.eval.Interpolate)
	if err != nil {
		return nil, err
	}
	fe := newNodeFileEvaluator(ev, inputs)
	fields := map[string]string{}
	for _, e := range nf.With {
		if isConditionInput(nf.Kind, e.Key) {
			fields[e.Key] = e.Value.Scalar // the executor evaluates it with the node's outputs
			continue
		}
		for _, m := range exprBody.FindAllStringSubmatch(e.Value.Scalar, -1) {
			if found := serverless.FindString(m[1]); found != "" {
				return nil, fmt.Errorf("%s: runs.with.%s: %q only exists where steps run on a machine, not in an anorak node", p, e.Key, found)
			}
		}
		out, err := fe.eval.Interpolate(e.Value.Scalar)
		if err != nil {
			return nil, fmt.Errorf("%s: runs.with.%s: %w", p, e.Key, err)
		}
		fields[e.Key] = out
	}
	if err := pipeline.CheckResolved(nf.Kind, fields); err != nil {
		return nil, fmt.Errorf("%s: runs.%w", p, err)
	}
	maps.Copy(fields, runAs)
	return &customNode{kind: nf.Kind, inputs: fields, condition: fe.condition}, nil
}

// newNodeFileEvaluator evaluates a node file's expressions: its inputs and the job's github, as a composite action sees
// them. Every other context is empty, so the file reads nothing the step didn't pass in.
func newNodeFileEvaluator(ev *evaluator, inputs map[string]string) *evaluator {
	in := make(map[string]any, len(inputs))
	for k, v := range inputs {
		in[k] = v
	}
	ee := &exprparser.EvaluationEnvironment{
		Github:   ev.ee.Github,
		Env:      map[string]string{},
		Job:      &model.JobContext{},
		Secrets:  map[string]string{},
		Vars:     map[string]string{},
		Strategy: map[string]any{},
		Matrix:   map[string]any{},
		Needs:    map[string]exprparser.Needs{},
		Inputs:   in,
	}
	e := &evaluator{ee: ee, env: ee.Env}
	e.eval = expreval.New(exprparser.NewInterpeter(ee, exprparser.Config{Context: "step"}).Evaluate)
	return e
}

// isConditionInput reports whether the kind's input name is evaluated by the executor.
func isConditionInput(kind pipeline.Kind, name string) bool {
	return slices.ContainsFunc(pipeline.Kinds()[kind].Inputs, func(in pipeline.InputSpec) bool {
		return in.Name == name && in.Type == pipeline.InputCondition
	})
}
