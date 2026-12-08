// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// RunAsOK is a person's OK for a pipeline node to run as them when no person starts its run, for one version of the
// node, on one branch or on the repository's tags
type RunAsOK struct {
	User string `json:"user"`
	// branch or tag
	RefType string `json:"ref_type"`
	// the branch's name, or the tag the OK was given at
	Ref     string    `json:"ref"`
	File    string    `json:"file"`
	Node    string    `json:"node"`
	Created time.Time `json:"created"`
}

// GiveRunAsOKOption gives your Run as OK for a node as a ref has it
type GiveRunAsOKOption struct {
	// branch, tag or commit (a commit's OK is for the default branch)
	// required: true
	RefType string `json:"ref_type"`
	// required: true
	Ref string `json:"ref"`
	// the commit you read; refused once the ref moved. Left out, the ref's commit now
	Commit string `json:"commit"`
	// required: true
	File string `json:"file"`
	// required: true
	Node string `json:"node"`
}

// MCPProgram is a program MCP server's command as its file writes it
type MCPProgram struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
	// the environment's names and values as written, secrets named, never their values
	Env [][2]string `json:"env"`
}

// MCPAllowance is your allowance of a program MCP server, which lets it start in your account on an agent host
type MCPAllowance struct {
	// none, allowed, or changed (you allowed another version)
	State   string     `json:"state"`
	Digest  string     `json:"digest"`
	Program MCPProgram `json:"program"`
	// what you allowed, when it changed since
	Allowed   *MCPProgram `json:"allowed,omitempty"`
	AllowedAt *time.Time  `json:"allowed_at,omitempty"`
}

// AllowMCPServerOption allows a program MCP server as a commit has it
type AllowMCPServerOption struct {
	// the commit you read; the default branch's commit now when left out
	Commit string `json:"commit"`
	// the program's digest, as a read of the allowance gave it: another one answers 409
	// required: true
	Digest string `json:"digest"`
}
