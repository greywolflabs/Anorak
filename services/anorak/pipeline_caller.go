// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"maps"
	"strconv"
	"strings"

	"gitea.dev/modules/anorak/pipeline"

	"go.yaml.in/yaml/v4"
)

const pipelineCallerJob = "pipeline"

// pipelineCaller is the workflow a pipeline file's run executes: one job that calls the file, so Actions types its
// inputs from its workflow_call and every job keeps the trigger's own event and payload.
func pipelineCaller(path, event string, inputs map[string]any) ([]byte, error) {
	job := map[string]any{"uses": "./" + path, "secrets": "inherit"}
	if len(inputs) > 0 {
		with := maps.Clone(inputs)
		for name, v := range with {
			if s, ok := v.(string); ok && strings.Contains(s, "${{") { // Actions evaluates with:, and a comment or title isn't code
				with[name] = "${{ '" + strings.ReplaceAll(s, "'", "''") + "' }}"
			}
		}
		job["with"] = with
	}
	return yaml.Marshal(map[string]any{"on": event, "jobs": map[string]any{pipelineCallerJob: job}})
}

// callInputs gives number params as numbers, as a called workflow's number input refuses a string.
func callInputs(params []pipeline.Param, inputs map[string]any) map[string]any {
	for _, p := range params {
		s, ok := inputs[p.Name].(string)
		if !ok || p.Type != pipeline.ParamNumber {
			continue
		}
		s = strings.TrimSpace(s) // as the params check reads it
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			inputs[p.Name] = n
		} else if f, err := strconv.ParseFloat(s, 64); err == nil {
			inputs[p.Name] = f
		}
	}
	return inputs
}
