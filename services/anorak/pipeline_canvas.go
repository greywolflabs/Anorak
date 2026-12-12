// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
)

// FileEditOp is one edit of the file page's canvas: adding, removing, renaming or moving nodes, or adding or removing a
// wire.
type FileEditOp struct {
	Op    string   `json:"op"`
	Node  string   `json:"node,omitempty"`
	Kind  string   `json:"kind,omitempty"`
	After []string `json:"after,omitempty"` // a new node's needs
	Uses  string   `json:"uses,omitempty"`  // the file a new workflow node calls, or the node file a custom node uses, ./<path>
	To    string   `json:"to,omitempty"`    // a renamed node's new ID
	Need  string   `json:"need,omitempty"`  // the node a wire comes from

	At        *pipeline.Point           `json:"at,omitempty"`        // a new node's canvas spot
	Positions map[string]pipeline.Point `json:"positions,omitempty"` // moved nodes' canvas spots, also on add_node
}

const maxMovedNodes = 1000

// NewNodeDefaults is what a node added on the canvas starts with.
type NewNodeDefaults struct {
	Label    string   // a job's runner label, "" when no runner has one
	Engine   string   // an agent or prompt node's engine
	Login    string   // the person adding it, who approves an approval node
	Callable []string // the files a workflow node may call, ./<path>
	// Read reads the branch's files with the changeset on top, where a custom node's node file must be
	Read pipeline.Reader
}

// ApplyFileEdits applies the canvas's edits in order and answers the new content and the ID of the last node added.
// Nothing is answered unless every edit applied, as for the node page.
func ApplyFileEdits(file string, content []byte, ops []FileEditOp, defaults NewNodeDefaults) ([]byte, string, error) {
	if len(ops) > MaxNodeEditOps {
		return nil, "", fmt.Errorf("at most %d edits at once", MaxNodeEditOps)
	}
	added := ""
	for _, op := range ops {
		var err error
		if len(op.Positions) > maxMovedNodes {
			return nil, "", fmt.Errorf("at most %d nodes move at once", maxMovedNodes)
		}
		switch op.Op {
		case "add_node":
			if len(op.Positions) > 0 { // the layout as shown, saved with the first node added to a file without spots
				if content, err = pipeline.SetPositions(content, op.Positions); err != nil {
					return nil, "", err
				}
			}
			content, added, err = addCanvasNode(file, content, op, defaults)
		case "remove_node":
			content, err = removeCanvasNode(file, content, op.Node)
		case "rename_node":
			content, err = pipeline.RenameNode(content, op.Node, op.To)
		case "add_need":
			content, err = addCanvasNeed(file, content, op.Node, op.Need)
		case "remove_need":
			content, err = removeCanvasNeed(file, content, op.Node, op.Need)
		case "move_nodes":
			content, err = pipeline.SetPositions(content, op.Positions)
		case "clear_positions":
			content, err = pipeline.ClearPositions(content)
		default:
			return nil, "", fmt.Errorf("unknown edit %q", op.Op)
		}
		if err != nil {
			return nil, "", err
		}
		if len(content) > maxPipelineFileSize {
			return nil, "", ErrPipelineFileTooLarge
		}
	}
	return content, added, nil
}

func parseForEdit(file string, content []byte) (*pipeline.Graph, error) {
	g, err := pipeline.ParseGraph(file, content)
	if g == nil {
		return nil, err
	}
	return g, nil
}

// freeNodeID is base, or base-2, base-3… when a node has it already; IDs are compared as Actions does, ignoring case.
func freeNodeID(g *pipeline.Graph, base string) string {
	taken := func(id string) bool {
		return slices.ContainsFunc(g.Nodes, func(n pipeline.Node) bool { return strings.EqualFold(n.ID, id) })
	}
	id := base
	for i := 2; taken(id); i++ {
		id = base + "-" + strconv.Itoa(i)
	}
	return id
}

func addCanvasNode(file string, content []byte, op FileEditOp, d NewNodeDefaults) ([]byte, string, error) {
	g, err := parseForEdit(file, content)
	if err != nil {
		return nil, "", err
	}
	for _, need := range op.After {
		if !slices.ContainsFunc(g.Nodes, func(n pipeline.Node) bool { return n.ID == need }) {
			return nil, "", fmt.Errorf("there is no node %s", need)
		}
	}
	n := pipeline.NewNode{ID: freeNodeID(g, op.Kind), Needs: op.After, At: op.At}
	switch kind := pipeline.Kind(op.Kind); kind {
	case pipeline.KindCustom:
		p, ok := pipeline.NodeFileUses(op.Uses)
		if !ok || !pipeline.IsNodeFilePath(p) || "./"+p != op.Uses {
			return nil, "", errors.New("pick a node file of nodes/")
		}
		if err := usableNodeFile(d.Read, p); err != nil {
			return nil, "", err
		}
		n.ID, n.Uses = freeNodeID(g, fileStem(p)), op.Uses
	case pipeline.KindJob:
		if d.Label == "" {
			return nil, "", errors.New("no runner has a label a job could run on: add a runner first")
		}
		n.RunsOn = d.Label
		n.Steps = []pipeline.NewStep{{Name: "Run", Run: `echo "Hello"`}}
	case pipeline.KindWorkflow:
		if !slices.Contains(d.Callable, op.Uses) || op.Uses == "./"+file {
			return nil, "", errors.New("pick a pipeline file that declares on: workflow_call")
		}
		n.Uses = op.Uses
	default:
		spec, ok := pipeline.Kinds()[kind]
		if !ok || !spec.Implemented {
			return nil, "", fmt.Errorf("there is no node kind %q", op.Kind)
		}
		n.Uses = spec.Uses
		switch kind {
		case pipeline.KindAgent, pipeline.KindPrompt:
			n.With = []pipeline.Input{{Name: "engine", Value: cmp.Or(d.Engine, agent.NodeEngines()[0])}}
		case pipeline.KindApproval:
			if d.Login != "" {
				n.With = []pipeline.Input{{Name: "approvers", Value: d.Login}}
			}
		}
	}
	out, err := pipeline.AddNode(content, n)
	if err != nil {
		return nil, "", err
	}
	return out, n.ID, nil
}

// usableNodeFile refuses a node file + Add node wouldn't offer: missing, unreadable, invalid, or of a kind not built.
func usableNodeFile(read pipeline.Reader, p string) error {
	if read == nil {
		return errors.New(p + " isn't in this branch")
	}
	content, err := read(p)
	if err != nil {
		return errors.New(p + " isn't in this branch")
	}
	nf, err := pipeline.ParseNodeFile(p, content)
	if err != nil {
		return fmt.Errorf("%s isn't a valid node file: %w", p, err)
	}
	if errs, _ := nf.Validate(pipeline.Options{}); len(errs) > 0 {
		return fmt.Errorf("%s has problems: %s %s", p, errs[0].Field, errs[0].Message)
	}
	return nil
}

// removeCanvasNode removes a node, giving each node that needs it the removed node's needs in its place.
func removeCanvasNode(file string, content []byte, id string) ([]byte, error) {
	g, err := parseForEdit(file, content)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(g.Nodes, func(n pipeline.Node) bool { return n.ID == id })
	if i < 0 {
		return nil, ErrNodeGone
	}
	inherited := g.Nodes[i].Needs
	for _, n := range g.Nodes {
		at := slices.Index(n.Needs, id)
		if at < 0 {
			continue
		}
		needs := slices.Concat(n.Needs[:at], inherited, n.Needs[at+1:])
		needs = slices.DeleteFunc(slices.Clone(needs), func(x string) bool { return x == id })
		if content, err = pipeline.SetNeeds(content, n.ID, uniqueNeeds(needs)); err != nil {
			return nil, err
		}
	}
	return pipeline.RemoveNode(content, id)
}

// uniqueNeeds keeps each need's first place.
func uniqueNeeds(needs []string) []string {
	out := make([]string, 0, len(needs))
	for _, n := range needs {
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// RunnerLabel is the label most of the owner's runners carry, the first by name on a tie; "" when none has one.
func RunnerLabel(labels pipeline.Labels) string {
	counts := map[string]int{}
	for _, l := range labels.Names {
		if l != pipeline.AnorakLabel {
			counts[l]++
		}
	}
	best := ""
	for l, c := range counts {
		if best == "" || c > counts[best] || c == counts[best] && l < best {
			best = l
		}
	}
	return best
}

// RunnerLabelsOf are the labels of the runners a CI repo's jobs may run on.
func RunnerLabelsOf(ctx context.Context, ciRepo *repo_model.Repository) (pipeline.Labels, error) {
	return runnerLabels(ctx, ciRepo.OwnerID)
}

func canvasNode(g *pipeline.Graph, id string) (*pipeline.Node, error) {
	i := slices.IndexFunc(g.Nodes, func(n pipeline.Node) bool { return n.ID == id })
	if i < 0 {
		return nil, ErrNodeGone
	}
	return &g.Nodes[i], nil
}

// addCanvasNeed makes node run after need, refusing a wire that would close a loop.
func addCanvasNeed(file string, content []byte, node, need string) ([]byte, error) {
	g, err := parseForEdit(file, content)
	if err != nil {
		return nil, err
	}
	n, err := canvasNode(g, node)
	if err != nil {
		return nil, err
	}
	if _, err := canvasNode(g, need); err != nil {
		return nil, fmt.Errorf("there is no node %s", need)
	}
	if slices.Contains(n.Needs, need) {
		return content, nil
	}
	if path := needPath(g, need, node); path != nil {
		slices.Reverse(path)
		return nil, fmt.Errorf("this would make a loop: %s", strings.Join(append(path, node), " → "))
	}
	return pipeline.SetNeeds(content, node, append(slices.Clone(n.Needs), need))
}

// needPath is from, then the needs it follows up to to, when from runs after to (or is to); nil when it doesn't.
func needPath(g *pipeline.Graph, from, to string) []string {
	seen := map[string]bool{}
	var walk func(id string) []string
	walk = func(id string) []string {
		if id == to {
			return []string{id}
		}
		if seen[id] {
			return nil
		}
		seen[id] = true
		n, err := canvasNode(g, id)
		if err != nil {
			return nil
		}
		for _, need := range n.Needs {
			if p := walk(need); p != nil {
				return append([]string{id}, p...)
			}
		}
		return nil
	}
	return walk(from)
}

func removeCanvasNeed(file string, content []byte, node, need string) ([]byte, error) {
	g, err := parseForEdit(file, content)
	if err != nil {
		return nil, err
	}
	n, err := canvasNode(g, node)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(n.Needs, need) {
		return content, nil
	}
	return pipeline.SetNeeds(content, node, slices.DeleteFunc(slices.Clone(n.Needs), func(x string) bool { return x == need }))
}
