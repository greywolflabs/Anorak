// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	"gitea.dev/modules/timeutil"
)

// A program MCP server starts in a person's account only with their allowance of its definition as it reads at the
// run's CI commit (issue 669, TJ's answer 3.2).

// ErrMCPDefinitionMoved is an allowance asked for a definition that no longer reads as the page showed it.
var ErrMCPDefinitionMoved = errors.New("the program changed since the page showed it")

// MCPAllowanceView is the viewer's allowance of a program server as its page shows it.
type MCPAllowanceView struct {
	State     string               `json:"state"` // none, allowed or changed
	Digest    string               `json:"digest"`
	Program   pipeline.MCPProgram  `json:"program"`
	Allowed   *pipeline.MCPProgram `json:"allowed,omitempty"` // what they allowed before it changed
	AllowedAt timeutil.TimeStamp   `json:"allowed_at,omitempty"`
}

// ProgramServerOf is the server file's server when it's a program a person can allow.
func ProgramServerOf(file string, content []byte) (*pipeline.MCPServer, bool) {
	s, err := pipeline.ParseMCPServer(file, content)
	return s, err == nil && s.IsProgram()
}

// MCPAllowanceOf is the viewer's allowance of a program server.
func MCPAllowanceOf(ctx context.Context, doer *user_model.User, ciRepo *repo_model.Repository, s *pipeline.MCPServer) (*MCPAllowanceView, error) {
	v := &MCPAllowanceView{State: "none", Digest: s.ProgramDigest(), Program: s.Program()}
	a, err := anorak_model.GetMCPAllowance(ctx, doer.ID, ciRepo.ID, s.Name)
	switch {
	case err != nil:
		return nil, err
	case a == nil:
	case a.Digest == v.Digest:
		v.State, v.AllowedAt = "allowed", a.CreatedUnix
	default:
		v.State, v.AllowedAt = "changed", a.CreatedUnix
		var before pipeline.MCPProgram
		if json.Unmarshal([]byte(a.Program), &before) == nil {
			v.Allowed = &before
		}
	}
	return v, nil
}

// AllowMCPProgramAt records the doer's allowance of the server as it reads at the commit, only when its digest is the
// one their page showed; remove drops their allowance of the server whatever it reads.
func AllowMCPProgramAt(ctx context.Context, doer *user_model.User, ciRepo *repo_model.Repository, commit, file, digest string, remove bool) error {
	if remove {
		return anorak_model.RemoveMCPAllowance(ctx, doer.ID, ciRepo.ID, pipeline.MCPServerName(file))
	}
	content, err := ReadPipelineSource(ctx, ciRepo, commit, file)
	if err != nil {
		return err
	}
	s, err := pipeline.ParseMCPServer(file, content)
	if err != nil || !s.IsProgram() || s.ProgramDigest() != digest {
		return ErrMCPDefinitionMoved
	}
	program, err := json.Marshal(s.Program())
	if err != nil {
		return err
	}
	return anorak_model.AllowMCPProgram(ctx, doer.ID, ciRepo.ID, s.Name, digest, string(program))
}
