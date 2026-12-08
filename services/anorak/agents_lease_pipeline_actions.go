// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/util"
)

// The pipeline tools that act as people do on the pipeline pages:
// test_pipeline_node, read_pipeline_node_test, test_mcp_server and link_pipeline_repo, in a code repository's build
// turns. Each card's read is a GET here; the write checks the tool's group and writes at what the card read.

var errNotBuildTurn = agentErr(http.StatusForbidden, "refused", "only a build turn tests nodes, tests MCP servers or links pipeline repositories")

// leaseActionDriver is the pipeline driver of a build turn.
func leaseActionDriver(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64) (*pipelineDriver, error) {
	d, err := leasePipelineDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	if d.mode != agent.PhaseBuild {
		return nil, errNotBuildTurn
	}
	return d, nil
}

// nodeTestTarget is the file's repository, the file and the ref a test would read, from a run of the task's repository.
type nodeTestTarget struct {
	ciRepo  *repo_model.Repository
	file    string
	refType string
	ref     string
	commit  string
	run     int64 // the run it's pinned from: a pipeline run, or for a workflow file its Actions run
}

func (d *pipelineDriver) nodeTestTarget(ctx context.Context, in agent.NodeTestStart) (*nodeTestTarget, error) {
	t := &nodeTestTarget{}
	switch {
	case in.Run != 0 && in.ActionsRun == 0:
		run, err := anorak_model.GetRunByRepo(ctx, d.repo.ID, in.Run)
		if errors.Is(err, util.ErrNotExist) {
			return nil, errNoSuchRun
		} else if err != nil {
			return nil, err
		}
		if run.PipelinePath == "" {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "run %d ran no single pipeline file, so none of its nodes can be tested", run.ID)
		}
		if t.ciRepo, err = repo_model.GetRepositoryByID(ctx, run.CIRepoID); err != nil {
			return nil, err
		}
		t.file, t.commit, t.run = run.PipelinePath, run.CICommitSHA, run.ID
	case in.ActionsRun != 0 && in.Run == 0:
		if !IsWorkflowFilePath(in.File) {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "give file, the workflow file the Actions run ran, such as .gitea/workflows/ci.yml")
		}
		run, err := WorkflowFileRun(ctx, d.repo, in.File, in.ActionsRun)
		if errors.Is(err, util.ErrNotExist) {
			return nil, agentErr(http.StatusNotFound, "not_found", "Actions run %d of %s didn't run %s", in.ActionsRun, d.repo.FullName(), in.File)
		} else if err != nil {
			return nil, err
		}
		t.ciRepo, t.file, t.commit, t.run = d.repo, in.File, run.CommitSHA, run.ID
	default:
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "give run, a pipeline run's id, or actions_run and file for one of this repository's workflow files")
	}
	t.refType, t.ref = "commit", t.commit
	if in.CIRef != "" {
		ref, err := ResolvePipelineRef(ctx, t.ciRepo, "branch", in.CIRef)
		if errors.Is(err, util.ErrNotExist) {
			ref, err = ResolvePipelineRef(ctx, t.ciRepo, "tag", in.CIRef)
		}
		if errors.Is(err, util.ErrNotExist) {
			return nil, agentErr(http.StatusNotFound, "not_found", "%s has no branch or tag %s", t.ciRepo.FullName(), in.CIRef)
		} else if err != nil {
			return nil, err
		}
		t.refType, t.ref, t.commit = ref.Type, ref.Name, ref.Commit
	}
	return t, nil
}

// AgentLeaseNodeTestPreview reads what a test_pipeline_node card shows: the node at the commit it would test.
func AgentLeaseNodeTestPreview(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, in agent.NodeTestStart) (*agent.NodeTestPreview, error) {
	d, err := leaseActionDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	t, err := d.nodeTestTarget(ctx, in)
	if err != nil {
		return nil, err
	}
	g, _, _, err := ReadPipelineGraph(ctx, t.ciRepo, t.commit, t.file)
	if errors.Is(err, util.ErrNotExist) || err == nil && g == nil {
		return nil, agentErr(http.StatusNotFound, "not_found", "%s has no %s at %s", t.ciRepo.FullName(), t.file, shortSHA(t.commit))
	} else if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(g.Nodes, func(n pipeline.Node) bool { return n.ID == in.Node })
	if i < 0 {
		return nil, agentErr(http.StatusNotFound, "not_found", "%s has no node %s at %s", t.file, in.Node, shortSHA(t.commit))
	}
	if off := nodeTestOff(&g.Nodes[i]); off != "" {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s can't be tested: %s", in.Node, map[string]string{
			NodeTestOffApproval: "an approval waits for people", NodeTestOffWorkflow: "test the nodes of its file instead",
			NodeTestOffUnknown: "it names no node Anorak runs",
		}[off])
	}
	p := &agent.NodeTestPreview{Node: in.Node, File: t.file, CIRepo: t.ciRepo.FullName(), RefType: t.refType, Ref: t.ref, CISHA: t.commit, Repo: d.repo.FullName()}
	if in.ActionsRun != 0 {
		p.SourceActionRun = t.run
	} else {
		p.SourceRun = t.run
	}
	return p, nil
}

// AgentLeaseStartNodeTest starts the test a test_pipeline_node card read, at its commit.
func AgentLeaseStartNodeTest(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, in agent.NodeTestStart) (*agent.NodeTest, error) {
	if in.CISHA == "" {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "give the commit the approval card read")
	}
	d, err := leaseActionDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	t, err := d.nodeTestTarget(ctx, in)
	if err != nil {
		return nil, err
	}
	if t.commit != in.CISHA {
		return nil, agentErr(http.StatusConflict, "conflict", "%s moved since the card read it: ask again", t.ref)
	}
	if err := checkLeaseTool(ctx, d.lease, attemptID, "test_pipeline_node"); err != nil {
		return nil, err
	}
	test, err := StartNodeTestAPI(ctx, d.driver, t.ciRepo, agent.NodeTestRequest{
		RefType: t.refType, Ref: t.ref, Commit: in.CISHA, File: t.file, Node: in.Node, Run: t.run, Kind: in.Kind, Step: in.Step,
	})
	return test, NodeTestAPIError(err)
}

// AgentLeaseNodeTest reads one of the driver's tests that ran in the task's repository.
func AgentLeaseNodeTest(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen, id int64) (*agent.NodeTest, error) {
	d, err := leaseActionDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	test, err := anorak_model.GetNodeTest(ctx, id)
	if err == nil && test.RepoID != d.repo.ID {
		err = util.ErrNotExist
	}
	var ciRepo *repo_model.Repository
	if err == nil {
		ciRepo, err = repo_model.GetRepositoryByID(ctx, test.CIRepoID)
	}
	if err != nil {
		return nil, NodeTestAPIError(err)
	}
	out, err := NodeTestAnswer(ctx, d.driver, ciRepo, id)
	return out, NodeTestAPIError(err)
}

// mcpTestTarget is the linked pipeline repository and the server file at the ref test_mcp_server reads.
// mcpTestTarget is mcpTestTargetAt for a branch or tag, a branch first.
func (d *pipelineDriver) mcpTestTarget(ctx context.Context, ciName, file, ciRef string) (*repo_model.Repository, PipelineRef, []byte, error) {
	return d.mcpTestTargetAt(ctx, ciName, file, "", ciRef)
}

// mcpTestTargetAt checks the driver may test a server file of a linked pipeline repository and reads it at the ref:
// refType "" tries ref as a branch, then as a tag.
func (d *pipelineDriver) mcpTestTargetAt(ctx context.Context, ciName, file, refType, ciRef string) (*repo_model.Repository, PipelineRef, []byte, error) {
	if !d.perm.CanWrite(unit_model.TypeCode) || !d.perm.CanWrite(unit_model.TypeActions) || d.repo.IsArchived {
		return nil, PipelineRef{}, nil, agentErr(http.StatusForbidden, "refused", "testing an MCP server uses %s's Actions secrets: it needs write access to its code and Actions, and not archived", d.repo.FullName())
	}
	if !pipeline.IsMCPServerPath(file) {
		return nil, PipelineRef{}, nil, agentErr(http.StatusUnprocessableEntity, "invalid", "give file, a server file in the pipeline repository's mcp folder, such as mcp/github.yaml")
	}
	ci, err := linkedCIRepo(ctx, d.driver, d.repo, ciName)
	if err != nil {
		return nil, PipelineRef{}, nil, err
	}
	ref, err := ResolvePipelineRef(ctx, ci, cmp.Or(refType, "branch"), ciRef)
	if errors.Is(err, util.ErrNotExist) && refType == "" && ciRef != "" {
		ref, err = ResolvePipelineRef(ctx, ci, "tag", ciRef)
	}
	if errors.Is(err, util.ErrNotExist) {
		return nil, PipelineRef{}, nil, agentErr(http.StatusNotFound, "not_found", "%s has no branch or tag %s", ci.FullName(), ciRef)
	} else if err != nil {
		return nil, PipelineRef{}, nil, err
	}
	content, err := ReadPipelineSource(ctx, ci, ref.Commit, file)
	if errors.Is(err, util.ErrNotExist) {
		return nil, PipelineRef{}, nil, agentErr(http.StatusNotFound, "not_found", "%s has no %s at %s", ci.FullName(), file, ref.Name)
	}
	return ci, ref, content, err
}

// AgentLeaseMCPTestPreview reads what a test_mcp_server card shows: the server file at the commit and what it reaches.
func AgentLeaseMCPTestPreview(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, ciName, file, ciRef string) (*agent.MCPTestPreview, error) {
	d, err := leaseActionDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	ci, ref, content, err := d.mcpTestTarget(ctx, ciName, file, ciRef)
	if err != nil {
		return nil, err
	}
	server, err := pipeline.ParseMCPServer(file, content)
	if err != nil {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s at %s: %v", file, ref.Name, err)
	}
	p := &agent.MCPTestPreview{CIRepo: ci.FullName(), File: file, Ref: ref.Name, CISHA: ref.Commit, AsYou: server.SignIn == pipeline.SignInPerson}
	if server.IsProgram() {
		p.Program, p.Host = true, strings.Join(append([]string{server.Command}, server.Args...), " ")
		if p.Allowed, err = anorak_model.MCPProgramAllowed(ctx, d.driver.ID, ci.ID, server.Name, server.ProgramDigest()); err != nil {
			return nil, err
		}
	} else if u, err := url.Parse(server.URL); err == nil {
		p.Host = u.Host
	}
	for _, h := range append(append([]pipeline.MCPHeader{}, server.Headers...), server.Env...) {
		for _, n := range pipeline.MCPSecrets(h.Value) {
			if !slices.Contains(p.Secrets, n) {
				p.Secrets = append(p.Secrets, n)
			}
		}
	}
	return p, nil
}

// AgentLeaseTestMCPServer runs the Test connection a test_mcp_server card read, on the file at its commit, once the
// driver may test it there.
func AgentLeaseTestMCPServer(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, ciName, file, commit string) (*agent.MCPCheck, error) {
	d, err := leaseActionDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	if commit == "" {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "give the commit the approval card read")
	}
	if _, _, _, err := d.mcpTestTargetAt(ctx, ciName, file, "commit", commit); err != nil {
		return nil, err
	}
	if err := checkLeaseTool(ctx, d.lease, attemptID, "test_mcp_server"); err != nil {
		return nil, err
	}
	return CheckMCPServerAPI(ctx, d.driver, d.perm, d.repo, agent.MCPTestRequest{CIRepo: ciName, File: file, RefType: "commit", Ref: commit})
}

// AgentLeasePipelineLinks answers the task's repository's links as its driver sees them, and one pipeline repository
// as link_pipeline_repo's card reads it when name is given.
func AgentLeasePipelineLinks(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, name string) (*agent.PipelineLinks, *agent.PipelineLinkState, error) {
	d, err := leaseActionDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, nil, err
	}
	links, err := ListPipelineLinks(ctx, d.driver, d.repo)
	if err != nil || name == "" {
		return links, nil, err
	}
	state, err := d.linkState(ctx, name)
	return links, state, err
}

func (d *pipelineDriver) linkState(ctx context.Context, name string) (*agent.PipelineLinkState, error) {
	if !d.perm.IsAdmin() {
		return nil, agentErr(http.StatusForbidden, "refused", "linking pipeline repositories is a setting of %s: it needs a repository admin", d.repo.FullName())
	}
	owner, repoName, ok := strings.Cut(name, "/")
	if !ok {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "give the pipeline repository's full name, owner/name")
	}
	ci, err := resolveAskRepo(ctx, d.driver, owner, repoName)
	if err != nil {
		return nil, err
	}
	links, err := anorak_model.ListCILinks(ctx, d.repo.ID)
	if err != nil {
		return nil, err
	}
	store, err := anorak_model.OwnStoreOf(ctx, d.repo.ID)
	if err != nil {
		return nil, err
	}
	return &agent.PipelineLinkState{
		Repo: ci.FullName(), RepoID: ci.ID, Private: ci.IsPrivate, OwnStore: store != nil && store.ID == ci.ID,
		Linked: slices.ContainsFunc(links, func(r *repo_model.Repository) bool { return r.ID == ci.ID }),
	}, nil
}

// AgentLeaseLinkPipelineRepo links or unlinks the pipeline repository a link_pipeline_repo card read, while it is
// still that repository and linked as the card read.
func AgentLeaseLinkPipelineRepo(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, c agent.PipelineLinkChange) (*agent.PipelineLinks, error) {
	d, err := leaseActionDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	state, err := d.linkState(ctx, c.Repo)
	if err != nil {
		return nil, err
	}
	if state.RepoID != c.RepoID || state.Linked != c.Linked {
		return nil, agentErr(http.StatusConflict, "conflict", "%s changed since the card read it: ask again", c.Repo)
	}
	if err := checkLeaseTool(ctx, d.lease, attemptID, "link_pipeline_repo"); err != nil {
		return nil, err
	}
	ci, err := repo_model.GetRepositoryByID(ctx, c.RepoID)
	if err != nil {
		return nil, err
	}
	if c.Unlink {
		err = UnlinkCIRepo(ctx, d.driver, d.repo, ci.ID)
	} else {
		err = LinkCIRepo(ctx, d.driver, d.repo, ci)
	}
	if errors.Is(err, util.ErrInvalidArgument) {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s", err.Error())
	} else if err != nil {
		return nil, err
	}
	return ListPipelineLinks(ctx, d.driver, d.repo)
}
