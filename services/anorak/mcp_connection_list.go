// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/log"

	"github.com/hashicorp/golang-lru/v2/expirable"
)

// Settings → Agents → MCP connections.
const (
	MaxMCPRepoServersShown = 50
	maxMCPReposScanned     = 100
)

var mcpRepoServerCache = expirable.NewLRU[int64, []MCPRepoServer](64, nil, 5*time.Minute)

// MCPConnectionView is a connection as the person's list shows it: never a token.
type MCPConnectionView struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	URL       string `json:"url"`
	Broken    bool   `json:"broken"`
	Reason    string `json:"reason,omitempty"`
	Through   string `json:"through,omitempty"` // a pipeline repo's code repo whose app it signed in through
	OwnApp    bool   `json:"own_app,omitempty"`
	Connected int64  `json:"connected"`
	LastUsed  int64  `json:"last_used,omitempty"`
	ChatOff   bool   `json:"chat_off,omitempty"` // their chat tasks don't use it
}

// ListMCPConnectionViews lists the person's connections.
func ListMCPConnectionViews(ctx context.Context, doer *user_model.User) ([]MCPConnectionView, error) {
	conns, err := anorak_model.ListMCPConnections(ctx, doer.ID)
	if err != nil {
		return nil, err
	}
	views := make([]MCPConnectionView, 0, len(conns))
	for _, c := range conns {
		v := MCPConnectionView{
			ID: c.ID, Name: c.Name, URL: c.URL, Broken: c.Status == anorak_model.MCPConnectionBroken, Reason: c.BrokenReason,
			Connected: int64(c.ConnectedUnix), LastUsed: int64(c.LastUsedUnix), ChatOff: c.ChatOff,
		}
		if client, err := anorak_model.GetMCPClient(ctx, c.ClientRef); err != nil {
			return nil, err
		} else if client != nil {
			switch client.Source {
			case anorak_model.MCPClientPerson:
				v.OwnApp = true
			case anorak_model.MCPClientFile:
				if repo, err := repo_model.GetRepositoryByID(ctx, client.CodeRepoID); err == nil {
					v.Through = repo.FullName()
				}
			}
		}
		views = append(views, v)
	}
	return views, nil
}

// MCPRepoServer is a sign-in: person server of a pipeline repo the person reads. CodeRepo names the code repo whose
// app a connection goes through when the file names one; NeedsApp says the person may use none of them.
type MCPRepoServer struct {
	CIRepo      string `json:"ci_repo"`
	CIRepoID    int64  `json:"ci_repo_id"`
	Server      string `json:"server"`
	URL         string `json:"url"`
	Description string `json:"description,omitempty"`
	CodeRepo    string `json:"code_repo,omitempty"`
	CodeRepoID  int64  `json:"code_repo_id,omitempty"`
	NeedsApp    bool   `json:"needs_app,omitempty"`
	UsedBy      int    `json:"used_by"`                // nodes and node files naming its tools at the default branch
	UsedUnknown bool   `json:"used_unknown,omitempty"` // a file that may name them couldn't be checked
}

// ListMCPRepoServers lists the servers of the person's pipeline repos (default branches) they haven't connected,
// those matching q, at most limit, with how many match.
func ListMCPRepoServers(ctx context.Context, doer *user_model.User, q string, limit int) ([]MCPRepoServer, int, error) {
	all, ok := mcpRepoServerCache.Get(doer.ID)
	if !ok {
		var err error
		if all, err = scanMCPRepoServers(ctx, doer); err != nil {
			return nil, 0, err
		}
		mcpRepoServerCache.Add(doer.ID, all)
	}
	conns, err := anorak_model.ListMCPConnections(ctx, doer.ID)
	if err != nil {
		return nil, 0, err
	}
	q = strings.ToLower(strings.TrimSpace(q))
	matched := make([]MCPRepoServer, 0, min(limit, len(all)))
	total := 0
	for _, s := range all {
		if slices.ContainsFunc(conns, func(c *anorak_model.MCPConnection) bool { return c.URL == s.URL }) {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(s.Server+" "+s.URL+" "+s.CIRepo+" "+s.CodeRepo), q) {
			continue
		}
		if total++; len(matched) < limit {
			matched = append(matched, s)
		}
	}
	return matched, total, nil
}

// ForgetMCPRepoServers drops the person's cached list, as after a connect.
func ForgetMCPRepoServers(userID int64) { mcpRepoServerCache.Remove(userID) }

func scanMCPRepoServers(ctx context.Context, doer *user_model.User) ([]MCPRepoServer, error) {
	repos := make([]*repo_model.Repository, 0, 8)
	err := db.GetEngine(ctx).
		Join("INNER", "branci_pipeline_repo", "branci_pipeline_repo.repo_id = repository.id AND branci_pipeline_repo.owner_id = repository.owner_id").
		Where(repo_model.AccessibleRepositoryCondition(doer, unit_model.TypeCode)).
		And("repository.is_empty = ?", false).
		OrderBy("repository.owner_name, repository.lower_name").Limit(maxMCPReposScanned).Find(&repos)
	if err != nil {
		return nil, err
	}
	var out []MCPRepoServer
	for _, ci := range repos {
		servers, err := mcpPersonServersOf(ctx, ci)
		if err != nil {
			log.Warn("Unable to list the MCP servers of %s: %v", ci.FullName(), err)
			continue
		}
		var users []*repo_model.Repository
		var scan *mcpScan
		if len(servers) > 0 {
			scan = mcpRepoScan(ctx, ci)
		}
		for _, s := range servers {
			e := MCPRepoServer{CIRepo: ci.FullName(), CIRepoID: ci.ID, Server: s.Server.Name, URL: s.URL, Description: s.Server.Description, UsedUnknown: scan == nil}
			if scan != nil {
				refs, unknown := scan.users(s.Server.Name)
				e.UsedBy, e.UsedUnknown = len(mcpCallers(refs)), len(unknown) > 0
			}
			if s.Server.OAuth == nil {
				out = append(out, e)
				continue
			}
			if users == nil {
				if users, err = anorak_model.ListCILinkUsers(ctx, ci.ID); err != nil {
					return nil, err
				}
			}
			usable := false
			for _, code := range users {
				if ok, err := MayUseMCPFileClient(ctx, doer, code, ci); err != nil {
					return nil, err
				} else if ok {
					e.CodeRepo, e.CodeRepoID, usable = code.FullName(), code.ID, true
					out = append(out, e)
				}
			}
			if !usable {
				e.NeedsApp = true
				out = append(out, e)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b MCPRepoServer) int { return strings.Compare(a.Server, b.Server) })
	return out, nil
}

// mcpRepoScan reads the MCP tool names of a pipeline repo's default branch; nil when it can't be read whole.
func mcpRepoScan(ctx context.Context, ci *repo_model.Repository) *mcpScan {
	sha, err := defaultBranchSHA(ctx, ci)
	if err != nil {
		return nil
	}
	files, tooLarge, err := effectiveFiles(ctx, ci, sha, nil)
	if err != nil {
		return nil
	}
	return scanMCPRefs(files, tooLarge, func(string) bool { return false })
}

// mcpPersonServersOf reads the sign-in: person servers of a pipeline repo's default branch.
func mcpPersonServersOf(ctx context.Context, ci *repo_model.Repository) ([]*mcpFileServer, error) {
	sha, err := defaultBranchSHA(ctx, ci)
	if err != nil {
		return nil, err
	}
	entries, err := ListMCPServers(ctx, ci, sha)
	if err != nil || len(entries) == 0 {
		return nil, err
	}
	read, done, err := CICommitReader(ctx, ci, sha)
	if err != nil {
		return nil, err
	}
	defer done()
	var out []*mcpFileServer
	for _, e := range entries {
		if e.Problem != "" {
			continue
		}
		p := pipeline.MCPServerPath(e.Name)
		content, err := read(p)
		if err != nil {
			continue
		}
		s, err := pipeline.ParseMCPServer(p, content)
		if err != nil || s.SignIn != pipeline.SignInPerson {
			continue
		}
		canon, err := CanonicalMCPURL(s.URL)
		if err != nil {
			continue
		}
		out = append(out, &mcpFileServer{CIRepo: ci, Server: s, URL: canon})
	}
	return out, nil
}
