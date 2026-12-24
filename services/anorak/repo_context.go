// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/cache"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/json"
)

// The files on a repo's default branch that Claude Code and Codex read as their context, as the AI → Tasks page lists
// them: present in the repo, which says nothing of whether a turn
// loaded them, as the task page's Context used card does.

const (
	maxRepoContextFiles = 50
	maxRepoTreePaths    = 200_000 // a tree past it is read in part
	maxMCPConfigBytes   = 64 * 1024
	maxMCPServerNames   = 20
)

// RepoContextFile is one of them.
type RepoContextFile struct {
	Path    string   // a skill's folder, for a skill
	Kind    string   // instructions, skill, mcp or settings
	Engine  string   // claude, codex or both
	Servers []string `json:",omitempty"` // .mcp.json's server names
}

// RepoContext is what the default branch holds of them.
type RepoContext struct {
	Branch  string
	Files   []RepoContextFile
	More    int  // past the files listed
	Partial bool // the tree was too large to read whole
}

// RepoAgentContext reads the repo's default branch for its agent context, once per commit; without a Branch for a repo
// without one.
func RepoAgentContext(ctx context.Context, repo *repo_model.Repository) (*RepoContext, error) {
	if repo.IsEmpty || repo.DefaultBranch == "" {
		return &RepoContext{}, nil
	}
	sha, _, runErr := gitcmd.NewCommand("rev-parse", "--verify", "--quiet").AddDynamicArguments("refs/heads/" + repo.DefaultBranch + "^{commit}").WithRepo(repo).RunStdString(ctx)
	if sha = strings.TrimSpace(sha); runErr != nil || sha == "" {
		return &RepoContext{}, nil //nolint:nilerr // the default branch isn't there yet
	}
	cached, err := cache.GetString(fmt.Sprintf("anorak_repo_context:%d:%s", repo.ID, sha), func() (string, error) {
		rc, err := readRepoContext(ctx, repo, sha)
		if err != nil {
			return "", err
		}
		b, err := json.Marshal(rc)
		return string(b), err
	})
	if err != nil && cached == "" { // a cache that failed to keep it still answers
		return nil, err
	}
	rc := &RepoContext{}
	if uerr := json.Unmarshal([]byte(cached), rc); uerr != nil {
		return nil, uerr
	}
	rc.Branch = repo.DefaultBranch // not cached: renaming the branch keeps its commit
	return rc, nil
}

func readRepoContext(ctx context.Context, repo *repo_model.Repository, sha string) (*RepoContext, error) {
	rc := &RepoContext{}
	cmd := gitcmd.NewCommand("ls-tree", "-r", "-z", "--name-only").AddDynamicArguments(sha)
	stdout, closeStdout := cmd.MakeStdoutPipe()
	defer closeStdout()
	err := cmd.WithRepo(repo).WithPipelineFunc(func(gctx gitcmd.Context) error {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64*1024), 1024*1024)
		scanner.Split(splitNUL)
		for n := 0; scanner.Scan(); n++ {
			if n == maxRepoTreePaths {
				rc.Partial = true
				return gctx.CancelPipeline(nil) // git stops listing
			}
			f, ok := repoContextFile(scanner.Text())
			switch {
			case !ok:
			case len(rc.Files) == maxRepoContextFiles:
				rc.More++
			default:
				rc.Files = append(rc.Files, f)
			}
		}
		return scanner.Err()
	}).Run(ctx)
	if err != nil {
		return nil, err
	}
	for i := range rc.Files {
		if rc.Files[i].Kind == "mcp" {
			rc.Files[i].Servers = mcpServerNames(ctx, repo, sha+":"+rc.Files[i].Path)
		}
	}
	slices.SortStableFunc(rc.Files, func(a, b RepoContextFile) int { return repoContextRank[a.Kind] - repoContextRank[b.Kind] })
	return rc, nil
}

func splitNUL(data []byte, atEOF bool) (int, []byte, error) {
	if i := bytes.IndexByte(data, 0); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

var repoContextRank = map[string]int{"instructions": 0, "skill": 1, "mcp": 2, "settings": 3}

// repoContextFile is the file at the path, when it is one of the engines' context files.
func repoContextFile(p string) (RepoContextFile, bool) {
	base, parts := path.Base(p), strings.Split(p, "/")
	for _, e := range agent.Engines() {
		f := e.RepoFiles
		switch {
		case len(parts) == 4 && base == "SKILL.md" && slices.Contains(f.SkillDirs, parts[0]) && parts[1] == "skills":
			return RepoContextFile{Path: path.Dir(p), Kind: "skill", Engine: e.Name}, true
		case p == f.MCP:
			return RepoContextFile{Path: p, Kind: "mcp", Engine: e.Name}, true
		case p == f.Settings:
			return RepoContextFile{Path: p, Kind: "settings", Engine: e.Name}, true
		case f.Instructions != "" && base == f.Instructions, f.RulesDir != "" && strings.HasPrefix(p, f.RulesDir) && strings.HasSuffix(p, ".md"):
			return RepoContextFile{Path: p, Kind: "instructions", Engine: e.Name}, true
		}
	}
	if base == "AGENTS.md" || base == "AGENTS.override.md" {
		return RepoContextFile{Path: p, Kind: "instructions", Engine: "both"}, true // Claude Code reads it where no CLAUDE.md is
	}
	return RepoContextFile{}, false
}

// mcpServerNames are the servers an .mcp.json names, without their commands, arguments or environment; none for one
// too large or not JSON.
func mcpServerNames(ctx context.Context, repo *repo_model.Repository, object string) []string {
	size, _, err := gitcmd.NewCommand("cat-file", "-s").AddDynamicArguments(object).WithRepo(repo).RunStdString(ctx)
	if n, perr := strconv.Atoi(strings.TrimSpace(size)); err != nil || perr != nil || n > maxMCPConfigBytes {
		return nil
	}
	content, _, err := gitcmd.NewCommand("cat-file", "blob").AddDynamicArguments(object).WithRepo(repo).RunStdBytes(ctx)
	var cfg struct {
		MCPServers map[string]json.Value `json:"mcpServers"`
	}
	if err != nil || json.Unmarshal(content, &cfg) != nil {
		return nil
	}
	var names []string
	for name := range cfg.MCPServers {
		if agent.ValidContextName(name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names[:min(len(names), maxMCPServerNames)]
}

var taskRepoMCP = TaskRepoMCP // a test's

// TaskRepoMCP is what the repo's .mcp.json names where the task's next turn starts: its branch's head, else its base
// branch's, the project's main branch now for a same-files chat; no servers without one, or for one too large or not
// JSON, which the host never starts.
func TaskRepoMCP(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask) (*agent.RepoMCP, error) {
	base := task.BaseBranch
	if task.WorkspaceMode == agent.WorkspaceSameFiles {
		base = repo.DefaultBranch
	}
	for _, branch := range []string{task.Branch, base} {
		if branch == "" {
			continue
		}
		sha, _, runErr := gitcmd.NewCommand("rev-parse", "--verify", "--quiet").AddDynamicArguments("refs/heads/" + branch + "^{commit}").WithRepo(repo).RunStdString(ctx)
		if sha = strings.TrimSpace(sha); runErr != nil || sha == "" {
			continue // the task's branch isn't made yet, or is gone
		}
		object := sha + ":" + agent.MCPConfigFile
		size, _, runErr := gitcmd.NewCommand("cat-file", "-s").AddDynamicArguments(object).WithRepo(repo).RunStdString(ctx)
		if runErr != nil {
			return &agent.RepoMCP{}, nil //nolint:nilerr // the commit has no .mcp.json
		}
		if n, err := strconv.Atoi(strings.TrimSpace(size)); err != nil || n > agent.MaxMCPConfigBytes {
			return &agent.RepoMCP{Invalid: true}, nil
		}
		content, _, runErr := gitcmd.NewCommand("cat-file", "blob").AddDynamicArguments(object).WithRepo(repo).RunStdBytes(ctx)
		if runErr != nil {
			return nil, runErr
		}
		mcp, err := agent.ParseMCPConfig(content)
		if err != nil {
			return &agent.RepoMCP{Invalid: true}, nil //nolint:nilerr // the host starts none of it
		}
		return mcp, nil
	}
	return &agent.RepoMCP{}, nil
}
