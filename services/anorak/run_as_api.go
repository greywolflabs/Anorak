// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"net/http"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
)

// pipelineRepoNode checks ciRepo is a pipeline repository and the file and node are ones its pages show.
func pipelineRepoNode(ctx context.Context, ciRepo *repo_model.Repository, file, node string) error {
	isCI, err := anorak_model.IsPipelineRepo(ctx, ciRepo.ID)
	if err != nil {
		return err
	}
	if !isCI || !CanonicalPipelinePath(file) || !pipeline.IsNodeID(node) {
		return agentErr(http.StatusNotFound, "not_found", "no such pipeline file or node in %s", ciRepo.FullName())
	}
	return nil
}

// RunAsOKsAt lists a node's Run as OKs on the branch, or the tags, a ref of the pipeline repository gives them, as
// the node page lists them.
func RunAsOKsAt(ctx context.Context, ciRepo *repo_model.Repository, refType, ref, file, node string) ([]*api.RunAsOK, error) {
	if err := pipelineRepoNode(ctx, ciRepo, file, node); err != nil {
		return nil, err
	}
	resolved, err := ResolvePipelineRef(ctx, ciRepo, refType, ref)
	if errors.Is(err, util.ErrNotExist) {
		return nil, agentErr(http.StatusNotFound, "not_found", "%s has no %s %s", ciRepo.FullName(), refType, ref)
	} else if err != nil {
		return nil, err
	}
	onType, on := RunAsRef(ciRepo, resolved)
	oks, err := anorak_model.ListNodeRunAsOKs(ctx, ciRepo.ID, onType, on, file, node)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(oks))
	for _, ok := range oks {
		ids = append(ids, ok.UserID)
	}
	users, err := user_model.GetPossibleUserByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]*api.RunAsOK, 0, len(oks))
	for _, ok := range oks {
		name := "Ghost"
		if i := slices.IndexFunc(users, func(u *user_model.User) bool { return u.ID == ok.UserID }); i >= 0 {
			name = users[i].Name
		}
		out = append(out, &api.RunAsOK{User: name, RefType: ok.RefType, Ref: ok.Ref, File: ok.File, Node: ok.Node, Created: ok.CreatedUnix.AsTime().UTC()})
	}
	return out, nil
}

// GiveRunAsOKAPI records doer's Run as OK for the node as the ref has it at commit (the ref's commit now when ""),
// as the node page's Run as does: only for a node that takes Run as, by someone who writes the pipeline repository.
func GiveRunAsOKAPI(ctx context.Context, doer *user_model.User, ciRepo *repo_model.Repository, opt api.GiveRunAsOKOption) error {
	if err := pipelineRepoNode(ctx, ciRepo, opt.File, opt.Node); err != nil {
		return err
	}
	resolved, err := ResolvePipelineRef(ctx, ciRepo, opt.RefType, opt.Ref)
	if errors.Is(err, util.ErrNotExist) {
		return agentErr(http.StatusNotFound, "not_found", "%s has no %s %s", ciRepo.FullName(), opt.RefType, opt.Ref)
	} else if err != nil {
		return err
	}
	commit := opt.Commit
	if commit == "" {
		commit = resolved.Commit
	}
	g, _, _, err := ReadPipelineGraph(ctx, ciRepo, commit, opt.File)
	if err != nil && !errors.Is(err, util.ErrNotExist) {
		return err
	}
	if g == nil || !slices.ContainsFunc(g.Nodes, func(n pipeline.Node) bool { return n.ID == opt.Node && pipeline.TakesRunAs(n.RunKind()) }) {
		return agentErr(http.StatusNotFound, "not_found", "%s has no node %s that runs as someone at %s", opt.File, opt.Node, shortSHA(commit))
	}
	err = OKNodeRunAs(ctx, doer, ciRepo, resolved.Type, resolved.Name, commit, opt.File, opt.Node)
	switch {
	case errors.Is(err, ErrRunAsRefMoved):
		return agentErr(http.StatusConflict, "conflict", "%s moved since: read it again", resolved.Name)
	case errors.Is(err, util.ErrPermissionDenied):
		return agentErr(http.StatusForbidden, "refused", "only those who write %s may give a Run as OK", ciRepo.FullName())
	case errors.Is(err, util.ErrNotExist), errors.Is(err, pipeline.ErrBadDefinition):
		return agentErr(http.StatusUnprocessableEntity, "invalid", "the node can't be read: %v", err)
	}
	return err
}

// RemoveRunAsOKAPI removes holder's Run as OK for the node on the ref's branch or tags: doer's own, or anyone's for
// those who may push there, as on the node page.
func RemoveRunAsOKAPI(ctx context.Context, doer *user_model.User, perm access_model.Permission, ciRepo *repo_model.Repository, holder *user_model.User, refType, ref, file, node string) error {
	if err := pipelineRepoNode(ctx, ciRepo, file, node); err != nil {
		return err
	}
	resolved, err := ResolvePipelineRef(ctx, ciRepo, refType, ref)
	if errors.Is(err, util.ErrNotExist) {
		return agentErr(http.StatusNotFound, "not_found", "%s has no %s %s", ciRepo.FullName(), refType, ref)
	} else if err != nil {
		return err
	}
	onType, on := RunAsRef(ciRepo, resolved)
	if holder.ID != doer.ID {
		gitRef := git.RefNameFromTag(on)
		if onType == anorak_model.RunAsOnBranch {
			gitRef = git.RefNameFromBranch(on)
		}
		may, err := perm.CanWriteRef(ctx, ciRepo.ID, doer, gitRef)
		if err != nil {
			return err
		} else if !may {
			return agentErr(http.StatusForbidden, "refused", "removing someone else's Run as OK takes pushing to %s", on)
		}
	}
	ok, err := anorak_model.GetNodeRunAsOK(ctx, ciRepo.ID, onType, on, file, node, holder.ID)
	if err != nil || ok == nil {
		return err
	}
	return anorak_model.DeleteNodeRunAsOK(ctx, ok.ID)
}

// MCPAllowanceAt is doer's allowance of a pipeline repository's program server as a ref has it.
func MCPAllowanceAt(ctx context.Context, doer *user_model.User, ciRepo *repo_model.Repository, name, refType, ref string) (*api.MCPAllowance, error) {
	isCI, err := anorak_model.IsPipelineRepo(ctx, ciRepo.ID)
	if err != nil {
		return nil, err
	}
	file := pipeline.MCPServerPath(name)
	if !isCI || !pipeline.IsMCPServerPath(file) {
		return nil, agentErr(http.StatusNotFound, "not_found", "no such MCP server in %s", ciRepo.FullName())
	}
	resolved, err := ResolvePipelineRef(ctx, ciRepo, refType, ref)
	if errors.Is(err, util.ErrNotExist) {
		return nil, agentErr(http.StatusNotFound, "not_found", "%s has no %s %s", ciRepo.FullName(), refType, ref)
	} else if err != nil {
		return nil, err
	}
	content, err := ReadPipelineSource(ctx, ciRepo, resolved.Commit, file)
	if errors.Is(err, util.ErrNotExist) {
		return nil, agentErr(http.StatusNotFound, "not_found", "%s has no %s at %s", ciRepo.FullName(), file, resolved.Name)
	} else if err != nil {
		return nil, err
	}
	s, ok := ProgramServerOf(file, content)
	if !ok {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s isn't a program server at %s: only a program is allowed", file, resolved.Name)
	}
	v, err := MCPAllowanceOf(ctx, doer, ciRepo, s)
	if err != nil {
		return nil, err
	}
	program := func(p pipeline.MCPProgram) api.MCPProgram {
		return api.MCPProgram{Command: p.Command, Args: append([]string{}, p.Args...), Env: append([][2]string{}, p.Env...)}
	}
	out := &api.MCPAllowance{State: v.State, Digest: v.Digest, Program: program(v.Program)}
	if v.Allowed != nil {
		before := program(*v.Allowed)
		out.Allowed = &before
	}
	if v.AllowedAt != 0 {
		at := v.AllowedAt.AsTime().UTC()
		out.AllowedAt = &at
	}
	return out, nil
}

// AllowMCPServerAPI allows doer's program server as the commit (the default branch's now when "") has it, only with
// the digest they read.
func AllowMCPServerAPI(ctx context.Context, doer *user_model.User, ciRepo *repo_model.Repository, name, commit, digest string) (*api.MCPAllowance, error) {
	if err := pipelineMCPServer(ctx, ciRepo, name); err != nil {
		return nil, err
	}
	if digest == "" {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "give the program's digest, as a read of the allowance gave it")
	}
	resolved, err := ResolvePipelineRef(ctx, ciRepo, "commit", commit)
	if commit == "" {
		resolved, err = ResolvePipelineRef(ctx, ciRepo, "", "")
	}
	if errors.Is(err, util.ErrNotExist) {
		return nil, agentErr(http.StatusNotFound, "not_found", "%s has no commit %s", ciRepo.FullName(), commit)
	} else if err != nil {
		return nil, err
	}
	err = AllowMCPProgramAt(ctx, doer, ciRepo, resolved.Commit, pipeline.MCPServerPath(name), digest, false)
	switch {
	case errors.Is(err, ErrMCPDefinitionMoved):
		return nil, agentErr(http.StatusConflict, "conflict", "the server's program isn't the one you read: read it again")
	case errors.Is(err, util.ErrNotExist):
		return nil, agentErr(http.StatusNotFound, "not_found", "%s has no MCP server %s at %s", ciRepo.FullName(), name, shortSHA(resolved.Commit))
	case err != nil:
		return nil, err
	}
	return MCPAllowanceAt(ctx, doer, ciRepo, name, "commit", resolved.Commit)
}

// RemoveMCPAllowanceAPI drops doer's allowance of a pipeline repository's program server, whatever it reads now.
func RemoveMCPAllowanceAPI(ctx context.Context, doer *user_model.User, ciRepo *repo_model.Repository, name string) error {
	if err := pipelineMCPServer(ctx, ciRepo, name); err != nil {
		return err
	}
	return AllowMCPProgramAt(ctx, doer, ciRepo, "", pipeline.MCPServerPath(name), "", true)
}

// pipelineMCPServer checks ciRepo is a pipeline repository and name a server name its files may have.
func pipelineMCPServer(ctx context.Context, ciRepo *repo_model.Repository, name string) error {
	if isCI, err := anorak_model.IsPipelineRepo(ctx, ciRepo.ID); err != nil {
		return err
	} else if !isCI || !pipeline.IsMCPServerPath(pipeline.MCPServerPath(name)) {
		return agentErr(http.StatusNotFound, "not_found", "no such MCP server in %s", ciRepo.FullName())
	}
	return nil
}
