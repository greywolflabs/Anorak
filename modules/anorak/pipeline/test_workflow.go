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

// testTopKeys are the top-level keys a test keeps; run-name would replace the test's title, concurrency would queue it
// behind real runs.
var testTopKeys = []string{"name", "on", "env", "defaults", "permissions", "jobs"}

// testNeedsKeys are the job keys Actions evaluates from needs before the job runs, which a test can't pin.
var testNeedsKeys = []string{"strategy", "runs-on", "environment", "container"}

// TestWorkflow cuts a pipeline file down to the one job a node test runs: the job without needs, if and concurrency,
// cut after step upToStep (0-based) unless it is negative. Its needs and inputs are pinned by the caller.
func TestWorkflow(content []byte, nodeID string, upToStep int) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil, fmt.Errorf("invalid yaml: %w", err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("a pipeline file must be a mapping")
	}
	if hasAnchors(&doc) {
		return nil, errors.New("anchors and aliases aren't supported in a test")
	}
	root := doc.Content[0]
	out := &yaml.Node{Kind: yaml.MappingNode}
	var job *yaml.Node
	for i := 0; i+1 < len(root.Content); i += 2 {
		k, v := root.Content[i], root.Content[i+1]
		if !slices.Contains(testTopKeys, k.Value) {
			continue
		}
		switch k.Value {
		case "on":
			dropCallOutputs(v)
		case "jobs":
			if v.Kind != yaml.MappingNode {
				return nil, errors.New("jobs must be a mapping")
			}
			for j := 0; j+1 < len(v.Content); j += 2 {
				if v.Content[j].Value == nodeID {
					job = v.Content[j+1]
					v.Content = []*yaml.Node{v.Content[j], job}
					break
				}
			}
		}
		out.Content = append(out.Content, k, v)
	}
	if job == nil {
		return nil, fmt.Errorf("%s isn't in this file any more", nodeID)
	}
	if err := cutTestJob(job, nodeID, upToStep); err != nil {
		return nil, err
	}
	return yaml.Marshal(&yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{out}})
}

func cutTestJob(job *yaml.Node, nodeID string, upToStep int) error {
	if job.Kind != yaml.MappingNode {
		return fmt.Errorf("%s must be a mapping", nodeID)
	}
	kept := job.Content[:0]
	var steps *yaml.Node
	for i := 0; i+1 < len(job.Content); i += 2 {
		k, v := job.Content[i], job.Content[i+1]
		switch {
		case k.Value == "uses":
			return fmt.Errorf("%s calls another file: test the nodes of that file on its own page", nodeID)
		case k.Value == "needs" || k.Value == "if" || k.Value == "concurrency":
			continue
		case slices.Contains(testNeedsKeys, k.Value) && readsNeeds(v):
			return fmt.Errorf("%s's %s comes from needs: it can't be tested yet", nodeID, k.Value)
		case k.Value == "steps":
			steps = v
		}
		kept = append(kept, k, v)
	}
	job.Content = kept
	if upToStep < 0 {
		return nil
	}
	if steps == nil || steps.Kind != yaml.SequenceNode || upToStep >= len(steps.Content) {
		return fmt.Errorf("step %d isn't in %s", upToStep+1, nodeID)
	}
	steps.Content = steps.Content[:upToStep+1]
	return nil
}

// dropCallOutputs removes on.workflow_call.outputs, which name jobs the test doesn't have.
func dropCallOutputs(on *yaml.Node) {
	if on.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(on.Content); i += 2 {
		call := on.Content[i+1]
		if on.Content[i].Value != "workflow_call" || call.Kind != yaml.MappingNode {
			continue
		}
		for j := 0; j+1 < len(call.Content); j += 2 {
			if call.Content[j].Value == "outputs" {
				call.Content = slices.Delete(call.Content, j, j+2)
				break
			}
		}
	}
}

func hasAnchors(n *yaml.Node) bool {
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return true
	}
	return slices.ContainsFunc(n.Content, hasAnchors)
}

func readsNeeds(n *yaml.Node) bool {
	if n.Kind == yaml.ScalarNode && strings.Contains(n.Value, "${{") && (strings.Contains(n.Value, "needs.") || strings.Contains(n.Value, "needs[")) {
		return true
	}
	return slices.ContainsFunc(n.Content, readsNeeds)
}
