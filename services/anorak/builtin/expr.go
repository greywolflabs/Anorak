// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package builtin

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"gitea.dev/actionslib/pkg/expreval"
	"gitea.dev/actionslib/pkg/exprparser"
	"gitea.dev/actionslib/pkg/model"
	runnerv1 "gitea.dev/actionslib/runner/v1"
	actions_model "gitea.dev/models/actions"
	"gitea.dev/modules/actions/jobparser"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	actions_service "gitea.dev/services/actions"

	"go.yaml.in/yaml/v4"
)

var (
	exprBody = regexp.MustCompile(`(?s)\$\{\{(.*?)\}\}`)
	// these contexts exist only on a machine that runs steps
	serverless = regexp.MustCompile(`\b(steps|runner)\s*\.|\bhashFiles\s*\(`)
)

// credentials are the payload context values that are tokens, never shown to an expression or a log.
var credentials = []string{"token", "gitea_runtime_token"}

// evaluator evaluates a built-in job's step inputs with the contexts an ordinary job's step sees, built from the same task payload.
type evaluator struct {
	eval expreval.Evaluator
	ee   *exprparser.EvaluationEnvironment
	env  map[string]string
}

func newEvaluator(ctx context.Context, task *actions_model.ActionTask, payload *runnerv1.Task, swf *jobparser.SingleWorkflow, job *jobparser.Job) (*evaluator, error) {
	gitCtx := payload.GetContext().AsMap()
	for _, k := range credentials {
		delete(gitCtx, k)
	}
	github := &model.GithubContext{}
	raw, err := json.Marshal(gitCtx)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, github); err != nil {
		return nil, err
	}
	inputs, err := actions_service.InputsForTask(ctx, task)
	if err != nil {
		return nil, err
	}
	strategy, matrix, err := job.StrategyAndMatrix()
	if err != nil {
		return nil, err
	}
	needs := make(map[string]exprparser.Needs, len(payload.GetNeeds()))
	for id, need := range payload.GetNeeds() {
		needs[id] = exprparser.Needs{Outputs: need.GetOutputs(), Result: actions_model.StatusFromResult(need.GetResult()).String()}
	}
	e := &evaluator{env: map[string]string{}}
	ee := &exprparser.EvaluationEnvironment{
		Github:   github,
		Env:      e.env,
		Job:      &model.JobContext{},
		Secrets:  payload.GetSecrets(),
		Vars:     payload.GetVars(),
		Strategy: strategy,
		Matrix:   matrix,
		Needs:    needs,
		Inputs:   inputs,
	}
	e.ee = ee
	e.eval = expreval.New(exprparser.NewInterpeter(ee, exprparser.Config{Context: "step"}).Evaluate)
	for _, node := range []yaml.Node{swf.Env, job.Env, job.Steps[0].Env} {
		values, err := e.mapping(node, "env", nil)
		if err != nil {
			return nil, err
		}
		maps.Copy(e.env, values) // later levels see the earlier ones, as in Actions
	}
	return e, nil
}

// mapping interpolates each value of a mapping of strings, like a step's with: or env:, but those of the keys in raw.
func (e *evaluator) mapping(node yaml.Node, field string, raw []string) (map[string]string, error) {
	values := map[string]string{}
	if node.Kind == 0 {
		return values, nil
	}
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", field)
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, val := node.Content[i].Value, node.Content[i+1]
		if val.Kind != yaml.ScalarNode {
			return nil, fmt.Errorf("%s.%s: Actions takes only strings here", field, key)
		}
		if slices.Contains(raw, key) {
			values[key] = val.Value
			continue
		}
		for _, m := range exprBody.FindAllStringSubmatch(val.Value, -1) {
			if found := serverless.FindString(m[1]); found != "" {
				return nil, fmt.Errorf("%s.%s: %q only exists where steps run on a machine, not in an anorak node", field, key, found)
			}
		}
		out, err := e.eval.Interpolate(val.Value)
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", field, key, err)
		}
		values[key] = out
	}
	return values, nil
}

// condition evaluates a condition input, written bare or as one ${{ }}, to a boolean. It reads outputs as its outputs
// context, through runner, the one context a node never has.
func (e *evaluator) condition(expr string, outputs map[string]any) (bool, error) {
	body := strings.TrimSpace(expr)
	if m := exprBody.FindAllStringSubmatchIndex(body, -1); len(m) == 1 && m[0][0] == 0 && m[0][1] == len(body) {
		body = body[m[0][2]:m[0][3]]
	} else if len(m) > 0 {
		return false, errors.New("write it as one expression, like outputs.verdict == 'fail'")
	}
	if found := serverless.FindString(body); found != "" {
		return false, fmt.Errorf("%q only exists where steps run on a machine, not in an anorak node", found)
	}
	env := *e.ee
	env.Runner = outputs
	v, err := exprparser.NewInterpeter(&env, exprparser.Config{Context: "step"}).Evaluate(pipeline.RenameContext(body, "outputs", "runner"), exprparser.DefaultStatusCheckNone)
	if err != nil {
		return false, err
	}
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("it gave %v, not true or false", v)
	}
	return b, nil
}
