// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/anorak/putlive"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/util"
)

// linkedCIRepo is the pipeline repository code links or uses that doer reads, by full name; the first one they read
// when name is "".
func linkedCIRepo(ctx context.Context, doer *user_model.User, code *repo_model.Repository, name string) (*repo_model.Repository, error) {
	links, err := anorak_model.ListReachableCIRepos(ctx, code.ID)
	if err != nil {
		return nil, err
	}
	for _, ci := range links {
		if name != "" && !strings.EqualFold(ci.FullName(), name) {
			continue
		}
		perm, err := access_model.GetDoerRepoPermission(ctx, ci, doer)
		if err != nil {
			return nil, err
		}
		if perm.CanRead(unit_model.TypeCode) {
			return ci, nil
		}
	}
	if name == "" {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s links no pipeline repository you can read", code.FullName())
	}
	return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s isn't a pipeline repository %s links, or you can't read it", name, code.FullName())
}

// CheckMCPServerAPI is a server page's Test connection on the code repository's tab, as the API's caller: it lists
// the server's tools, signed in with the code repository's Actions secrets, for those who may use them (code and
// Actions write, not archived). Nothing is cached, saved or called.
func CheckMCPServerAPI(ctx context.Context, doer *user_model.User, perm access_model.Permission, code *repo_model.Repository, req agent.MCPTestRequest) (*agent.MCPCheck, error) {
	if isCI, err := anorak_model.IsPipelineRepo(ctx, code.ID); err != nil {
		return nil, err
	} else if isCI {
		return nil, agentErr(http.StatusNotFound, "not_found", "test a server from a code repository that links %s", code.FullName())
	}
	switch {
	case code.IsArchived:
		return nil, agentErr(http.StatusForbidden, "refused", "%s is archived", code.FullName())
	case !perm.CanWrite(unit_model.TypeCode) || !perm.CanWrite(unit_model.TypeActions):
		return nil, agentErr(http.StatusForbidden, "refused", "testing an MCP server uses %s's Actions secrets: it needs write access to its code and Actions", code.FullName())
	case !pipeline.IsMCPServerPath(req.File):
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "file must be a server file in the pipeline repository's mcp folder, such as mcp/github.yaml")
	}
	ci, err := linkedCIRepo(ctx, doer, code, req.CIRepo)
	if err != nil {
		return nil, err
	}
	var content []byte
	if req.Content != nil {
		if len(*req.Content) > pipeline.MaxMCPServerFileSize {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "content is larger than a server file may be")
		}
		content = []byte(*req.Content)
	} else {
		ref, err := ResolvePipelineRef(ctx, ci, req.RefType, req.Ref)
		if errors.Is(err, util.ErrNotExist) {
			return nil, agentErr(http.StatusNotFound, "not_found", "%s has no %s %s", ci.FullName(), req.RefType, req.Ref)
		} else if err != nil {
			return nil, err
		}
		if content, err = ReadPipelineSource(ctx, ci, ref.Commit, req.File); errors.Is(err, util.ErrNotExist) {
			return nil, agentErr(http.StatusNotFound, "not_found", "%s has no %s at %s", ci.FullName(), req.File, ref.Name)
		} else if err != nil {
			return nil, err
		}
	}
	return CheckMCPConnection(ctx, doer, code, ci, req.File, content)
}

// ListPipelineLinks answers a code repository's links as doer may see them: the linked
// pipeline repositories doer reads, and the ones they may link.
func ListPipelineLinks(ctx context.Context, doer *user_model.User, code *repo_model.Repository) (*agent.PipelineLinks, error) {
	if isCI, err := anorak_model.IsPipelineRepo(ctx, code.ID); err != nil {
		return nil, err
	} else if isCI {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s is a pipeline repository: code repositories link to it", code.FullName())
	}
	links, err := anorak_model.ListCILinks(ctx, code.ID)
	if err != nil {
		return nil, err
	}
	out := &agent.PipelineLinks{Linked: []agent.PipelineLink{}, Linkable: []string{}}
	for _, ci := range links {
		perm, err := access_model.GetDoerRepoPermission(ctx, ci, doer)
		if err != nil {
			return nil, err
		}
		if perm.CanRead(unit_model.TypeCode) {
			out.Linked = append(out.Linked, agent.PipelineLink{FullName: ci.FullName()})
		}
	}
	linkable, err := LinkableCIRepos(ctx, doer, code)
	if err != nil {
		return nil, err
	}
	for _, ci := range linkable {
		if !slices.ContainsFunc(links, func(l *repo_model.Repository) bool { return l.ID == ci.ID }) {
			out.Linkable = append(out.Linkable, ci.FullName())
		}
	}
	return out, nil
}

func pipelineRepoOnly(ctx context.Context, repo *repo_model.Repository) error {
	is, err := anorak_model.IsPipelineRepo(ctx, repo.ID)
	if err == nil && !is {
		return agentErr(http.StatusNotFound, "not_found", "%s is not a pipeline repository", repo.FullName())
	}
	return err
}

// ReadPipelineRepoSettings answers repo's settings, as its Settings › Pipelines shows them.
func ReadPipelineRepoSettings(ctx context.Context, repo *repo_model.Repository) (*agent.PipelineRepoSettings, error) {
	if err := pipelineRepoOnly(ctx, repo); err != nil {
		return nil, err
	}
	out := &agent.PipelineRepoSettings{}
	var err error
	if out.AdminsPutLive, err = putlive.AdminsPutLive(ctx, repo.ID); err != nil {
		return nil, err
	}
	rule, err := ReadReviewRule(ctx, repo)
	if err != nil {
		return nil, err
	}
	if out.ReviewCustom = rule.Custom; !rule.Custom {
		out.ReviewApprovals = new(rule.Approvals)
	}
	if err := repo.LoadOwner(ctx); err != nil {
		return nil, err
	}
	if repo.Owner.IsOrganization() {
		setting, err := anorak_model.GetPipelineSetting(ctx, repo.ID)
		if err != nil {
			return nil, err
		}
		out.MembersOwnRepos = new(setting.MembersOwnRepos)
	}
	return out, nil
}

// EditPipelineRepoSettings changes repo's settings as Settings › Pipelines does, checking every value before saving any.
// Members' sharing goes last: turning it off can still fail after it's saved, while it turns the members' uses off.
func EditPipelineRepoSettings(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, opt agent.EditPipelineRepoSettingsOption) (*agent.PipelineRepoSettings, error) {
	if err := pipelineRepoOnly(ctx, repo); err != nil {
		return nil, err
	}
	if n := opt.ReviewApprovals; n != nil && (*n < 0 || *n > maxReviewApprovals) {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "review_approvals is 0, 1 or 2")
	}
	if err := repo.LoadOwner(ctx); err != nil {
		return nil, err
	}
	if opt.MembersOwnRepos != nil && !repo.Owner.IsOrganization() {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "only an organization's pipeline repository can share with members' own repositories")
	}
	if opt.AdminsPutLive != nil {
		if err := SetAdminsPutLive(ctx, doer, repo, *opt.AdminsPutLive); err != nil {
			return nil, err
		}
	}
	if opt.ReviewApprovals != nil {
		if err := SetReviewRule(ctx, doer, repo, *opt.ReviewApprovals); err != nil {
			return nil, err
		}
	}
	if opt.MembersOwnRepos != nil {
		if err := SetMembersOwnRepos(ctx, doer, repo, *opt.MembersOwnRepos); err != nil {
			return nil, err
		}
	}
	return ReadPipelineRepoSettings(ctx, repo)
}
