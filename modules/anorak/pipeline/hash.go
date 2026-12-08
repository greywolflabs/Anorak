// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"go.yaml.in/yaml/v4"
)

// NodeDefinition is a node as one commit of its CI repo has it.
type NodeDefinition struct {
	Hash          string // hex SHA-256 of the file, the node and the commit
	WhenNoStarter string // the node's with: when-no-starter, as written
}

var (
	ErrNoSuchNode    = errors.New("the node isn't in the file")
	ErrBadDefinition = errors.New("the node's file doesn't read")
)

// ResolveNodeDefinition reads node of the pipeline file at filePath, with content its text, at commitID. The hash covers
// the whole commit, as a node can run, read or be called with anything in the CI repo: its upstream jobs' scripts and
// actions, its callers, the files it uses, even the commit's message and history.
func ResolveNodeDefinition(filePath string, content []byte, node, commitID string) (*NodeDefinition, error) {
	var doc map[string]any
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrBadDefinition, filePath, err)
	}
	jobs, _ := doc["jobs"].(map[string]any)
	job, ok := jobs[node].(map[string]any)
	if !ok {
		return nil, ErrNoSuchNode
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{"v1", filePath, node, commitID}, "\x00")))
	return &NodeDefinition{Hash: hex.EncodeToString(sum[:]), WhenNoStarter: whenNoStarter(job)}, nil
}

// whenNoStarter reads with: when-no-starter of the job's one node step.
func whenNoStarter(job map[string]any) string {
	steps, _ := job["steps"].([]any)
	if len(steps) != 1 {
		return ""
	}
	step, _ := steps[0].(map[string]any)
	with, _ := step["with"].(map[string]any)
	s, _ := with["when-no-starter"].(string)
	return strings.TrimSpace(s)
}
