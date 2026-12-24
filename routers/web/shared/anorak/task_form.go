// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	gocontext "context"
	"regexp"
	"slices"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// TaskFormTexts are the texts of a composer that starts a task (web_src/js/features/repo-agents-new.ts), for the page
// to add its own to.
func TaskFormTexts(ctx *context.Context) map[string]string {
	texts := map[string]string{}
	for key, name := range map[string]string{
		"not_connected": "error_not_connected", "no_server": "error_no_server", "connect": "error_connect", "no_host": "no_host", "no_own_host": "no_own_host", "not_mapped": "error_not_mapped",
		"invalid": "error_invalid", "no_base": "error_no_base",
		"too_large": "error_too_large", "forbidden": "error_forbidden", "failed": "error_failed",
	} {
		texts[key] = ctx.Locale.TrString("agents.new." + name)
	}
	texts["agent"] = ctx.Locale.TrString("agents.new.agent") // the agent chip's (web_src/js/features/agents/agent-chip.ts)
	texts["sign_in_to"] = ctx.Locale.TrString("agents.new.sign_in_to")
	texts["server_down"] = ctx.Locale.TrString("agents.new.server_down")
	texts["no_agent"] = ctx.Locale.TrString("agents.new.no_agent")
	texts["default_for"] = ctx.Locale.TrString("agents.new.default_for")
	texts["default_failed"] = ctx.Locale.TrString("agents.new.default_failed")
	texts["no_plan"] = ctx.Locale.TrString("agents.new.no_plan")
	texts["signed_in"] = ctx.Locale.TrString("agents.home.start_signed_in")
	texts["not_signed_in"] = ctx.Locale.TrString("agents.home.start_not_signed_in")
	texts["default_model"] = ctx.Locale.TrString("agents.chat.ai_default_model")
	for _, name := range []string{"search", "no_results", "closes", "full", "state_open", "state_closed"} {
		texts["issues_"+name] = ctx.Locale.TrString("agents.chat.issues_" + name)
	}
	for _, name := range []string{"link", "remove", "suggest", "dismiss", "invalid", "chip_closes", "chip_refs"} {
		texts["issues_"+name] = ctx.Locale.TrString("agents.composer.issues_" + name)
	}
	AddRepoTexts(ctx, texts)
	return texts
}

// ComposerIssue is an issue a composer links the task it starts to (web_src/js/components/AgentComposerIssues.vue).
type ComposerIssue struct {
	ID     int64  `json:"id"`
	Number int64  `json:"number"`
	Repo   string `json:"repo"`
	RepoID int64  `json:"repo_id"`
	Title  string `json:"title"`
	State  string `json:"state"`
	Closes bool   `json:"closes"`
}

var issueParam = regexp.MustCompile(`^(?:([\w.-]+)/([\w.-]+))?#(\d+)$`)

// PrefillIssues are the issues ?issue=owner/repo%23N names (#N alone in here, when the page has a repo), at most 10,
// closing on merge, and the composer's issues field for them: those the doer may link, since the others are left out
// unsaid.
func PrefillIssues(ctx *context.Context, here *repo_model.Repository) ([]ComposerIssue, string, bool) {
	var issues []ComposerIssue
	for _, ref := range ctx.FormStrings("issue") {
		m := issueParam.FindStringSubmatch(strings.TrimSpace(ref))
		if m == nil || len(issues) == agent.MaxIssueLinks {
			continue
		}
		owner, name := m[1], m[2]
		if owner == "" && here == nil {
			continue
		} else if owner == "" {
			owner, name = here.OwnerName, here.Name
		}
		index, err := strconv.ParseInt(m[3], 10, 64)
		if err != nil {
			continue
		}
		issue, ok, err := anorak_service.PrefillIssue(ctx, ctx.Doer, owner, name, index)
		if err != nil {
			ctx.ServerError("PrefillIssue", err)
			return nil, "", false
		}
		if !ok || slices.ContainsFunc(issues, func(i ComposerIssue) bool { return i.ID == issue.ID }) {
			continue
		}
		issues = append(issues, ComposerIssue{
			ID: issue.ID, Number: issue.Index, Repo: issue.Repo.FullName(), RepoID: issue.RepoID, Title: issue.Title,
			State: string(issue.State()), Closes: true,
		})
	}
	if len(issues) == 0 {
		return nil, "", true
	}
	value, err := json.Marshal(issues)
	if err != nil {
		ctx.ServerError("Marshal", err)
		return nil, "", false
	}
	return issues, string(value), true
}

// startBranchesListed is how many of a repo's branches a composer's branch chip lists; any other is taken by name.
const startBranchesListed = 500

// StartBranch is the branch a composer in the repo starts on, named when it's one of the repo's, else its default
// branch, with the branches its chip lists: the first startBranchesListed and that one.
func StartBranch(ctx gocontext.Context, repo *repo_model.Repository, named string) (string, []string, error) {
	opts := git_model.FindBranchOptions{RepoID: repo.ID, IsDeletedBranch: optional.Some(false)}
	var branches []string // not FindBranchNames, whose pages stop at the API's MaxResponseItems
	if err := db.GetEngine(ctx).Table("branch").Select("name").Where(opts.ToConds()).OrderBy(opts.ToOrders()).Limit(startBranchesListed).Find(&branches); err != nil {
		return "", nil, err
	}
	branch := repo.DefaultBranch
	if slices.Contains(branches, named) {
		branch = named
	} else if named != "" {
		if exists, err := git_model.IsBranchExist(ctx, repo.ID, named); err != nil {
			return "", nil, err
		} else if exists { // past the list's first startBranchesListed
			branch = named
		}
	}
	if !slices.Contains(branches, branch) {
		branches = append(branches, branch)
	}
	return branch, branches, nil
}

// StartPrefill is the instruction a composer in the repo opens with: a question about ?path=, or for ?pipeline=1 or
// ?ci_repo= (a linked pipeline repo) the pipeline to write; "" for none. Pages that fill one in send nothing themselves.
func StartPrefill(ctx *context.Context, repo *repo_model.Repository) (string, bool) {
	prefill := ""
	if path := ctx.FormTrim("path"); path != "" {
		prefill = ctx.Locale.TrString("agents.workspace.about_path", path)
	}
	if ctx.FormString("pipeline") == "1" {
		prefill = ctx.Locale.TrString("agents.workspace.write_first_pipeline")
	}
	if name := ctx.FormTrim("ci_repo"); name != "" {
		links, err := anorak_model.ListReachableCIRepos(ctx, repo.ID)
		if err != nil {
			ctx.ServerError("ListReachableCIRepos", err)
			return "", false
		}
		if slices.ContainsFunc(links, func(r *repo_model.Repository) bool { return r.FullName() == name }) {
			prefill = ctx.Locale.TrString("agents.workspace.write_pipeline", name)
		}
	}
	return prefill, true
}

// StartAnswer is what Home's prompt box needs to start a task in a repo (GET {repo}/agents/start).
type StartAnswer struct {
	Engines      []StartEngine         `json:"engines"`
	Agents       []*api.AgentTaskAgent `json:"agents"` // the doer's Coding agents, which the agent chip offers, after their default for the repo when it isn't one
	Repo         string                `json:"repo"`
	DefaultAgent int64                 `json:"default_agent"` // the doer's coding agent for the repo, 0 for none
	BaseBranch   string                `json:"base_branch"`
	Branches     []string              `json:"branches"`       // what the branch chip lists, BaseBranch among them
	Suggestions  []StartSuggestion     `json:"suggestions"`    // none while no engine can take a task
	Error        string                `json:"error"`          // why no task can start there, "" when one can
	Link         string                `json:"link,omitempty"` // where the doer fixes that, when they can
	Attach       *StartAttach          `json:"attach,omitempty"`
	// WorkspaceMode is how the doer's next chat in a project works, same_files or own_branch; empty for a code repo
	WorkspaceMode string `json:"workspace_mode,omitempty"`
}

// StartAttach is what a composer that starts a task may attach, when the repo's agent host takes files with a task's
// first instruction.
type StartAttach struct {
	Accept   string `json:"accept"`
	MaxFiles int    `json:"max_files"`
}

// StartAttachOf is the repo's StartAttach for the doer, nil when the instance has no attachments or the host of their
// tasks there can't take them.
func StartAttachOf(ctx gocontext.Context, repo *repo_model.Repository, doer *user_model.User) (*StartAttach, error) {
	var attach *StartAttach
	if !setting.Attachment.Enabled {
		return attach, nil
	}
	host, err := anorak_service.RepoAgentHostFor(ctx, repo, doer.ID)
	if err == nil && host != nil && slices.Contains(host.Capabilities.Extensions, agent.ExtensionFirstTurnAttachments) {
		attach = &StartAttach{Accept: setting.Attachment.AllowedTypes, MaxFiles: setting.Attachment.MaxFiles}
	}
	return attach, err
}

// StartEngine is an engine of the repo's agent host with its models, which name the agents' models, and the doer's
// sign-in to it.
type StartEngine struct {
	anorak_service.EngineChoices
	Connected bool `json:"connected"`
	SignedIn  bool `json:"signed_in"`
}

// StartEngines are the repo's engines as the agent chip takes them.
func StartEngines(engines []anorak_service.RepoEngine) []StartEngine {
	out := make([]StartEngine, 0, len(engines))
	for _, e := range engines {
		out = append(out, StartEngine{EngineChoices: e.EngineChoices, Connected: e.Connected, SignedIn: e.SignedIn})
	}
	return out
}

// TaskAgents are agents as the task page and composers offer them, without their instructions.
func TaskAgents(list []*anorak_model.AgentProfile) []*api.AgentTaskAgent {
	out := make([]*api.AgentTaskAgent, 0, len(list))
	for _, p := range list {
		out = append(out, &api.AgentTaskAgent{ID: p.ID, Name: p.Name, Engine: p.Engine, Model: p.Model, Effort: p.Effort, ModelServer: p.ModelServer, ModelServerSource: p.ModelServerSource})
	}
	return out
}

// RepoStartAgents are the agents a composer in the repo offers: the doer's Coding agents, after giving starter agents
// to someone who has none, with their coding agent for the repo first when it isn't one of them, and that agent's ID.
func RepoStartAgents(ctx gocontext.Context, doer *user_model.User, repo *repo_model.Repository) ([]*api.AgentTaskAgent, int64, error) {
	if err := anorak_service.EnsureStarterAgents(ctx, doer); err != nil {
		return nil, 0, err
	}
	coding, _, err := anorak_service.ListedAgents(ctx, doer.ID)
	if err != nil {
		return nil, 0, err
	}
	id, err := anorak_service.RepoDefaultAgent(ctx, doer.ID, repo.ID)
	if err != nil || id == 0 || slices.ContainsFunc(coding, func(p *anorak_model.AgentProfile) bool { return p.ID == id }) {
		return TaskAgents(coding), id, err
	}
	p, err := anorak_model.GetAgentProfile(ctx, doer.ID, id)
	if err != nil || p == nil {
		return TaskAgents(coding), 0, err
	}
	return TaskAgents(append([]*anorak_model.AgentProfile{p}, coding...)), id, nil
}

// StartAnswerOf reads the repo's StartAnswer for the doer, who may run its agents with perm, on the branch named when
// the repo has it (StartBranch).
func StartAnswerOf(ctx *context.Context, repo *repo_model.Repository, perm access_model.Permission, branch string) (*StartAnswer, error) {
	doer := ctx.Doer
	state, err := anorak_service.RepoStartState(ctx, repo, doer)
	if err != nil {
		return nil, err
	}
	agents, defaultAgent, err := RepoStartAgents(ctx, doer, repo)
	if err != nil {
		return nil, err
	}
	attach, err := StartAttachOf(ctx, repo, doer)
	if err != nil {
		return nil, err
	}
	branch, branches, err := StartBranch(ctx, repo, branch)
	if err != nil {
		return nil, err
	}
	start := &StartAnswer{
		Engines: StartEngines(state.Engines), Agents: agents, Repo: repo.FullName(), DefaultAgent: defaultAgent,
		BaseBranch: branch, Branches: branches, Suggestions: []StartSuggestion{}, Error: state.Code, Attach: attach,
	}
	project, err := anorak_model.IsProject(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	if len(state.Engines) > 0 && !project { // they are about a repo's code, issues and pull requests
		start.Suggestions = StartSuggestions(ctx, repo, perm)
	}
	if project {
		if start.WorkspaceMode, err = anorak_service.ProjectPick(ctx, doer.ID, repo); err != nil {
			return nil, err
		}
	}
	switch state.Code {
	case anorak_service.StartNoHost:
		if perm.IsAdmin() {
			start.Link = repo.Link() + "/settings/agents"
		}
	case anorak_service.StartNoOwnHost, anorak_service.StartNotConnected:
		start.Link = setting.AppSubURL + "/user/settings/agents"
	}
	return start, nil
}
