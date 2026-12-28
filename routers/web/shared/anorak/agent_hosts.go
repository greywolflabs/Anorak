// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	gocontext "context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/httplib"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	shared_user "gitea.dev/routers/web/shared/user"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const (
	tplAdminAgentHosts templates.TplName = "admin/agents"
	tplOrgAgentHosts   templates.TplName = "org/settings/agents"
	tplRepoAgents      templates.TplName = "repo/settings/agents"
	tplAdminAgentHost  templates.TplName = "admin/agent_host"
	tplOrgAgentHost    templates.TplName = "org/settings/agent_host"
	tplRepoAgentHost   templates.TplName = "repo/settings/agent_host"
)

// AgentsOn answers 404 while agents are off.
func AgentsOn(ctx *context.Context) {
	if !anorak_service.AgentsOn(ctx) {
		ctx.NotFound(nil)
	}
}

type hostsPage struct {
	scope       anorak_model.HostScope
	tpl         templates.TplName
	link        string
	title, desc string
	hostTpl     templates.TplName
}

func getHostsPage(ctx *context.Context) (*hostsPage, error) {
	switch {
	case ctx.Data["PageIsRepoSettings"] == true:
		return &hostsPage{
			anorak_model.HostScope{Level: anorak_model.HostLevelRepo, RepoID: ctx.Repo.Repository.ID},
			tplRepoAgents, ctx.Repo.RepoLink + "/settings/agents",
			ctx.Locale.TrString("agents.hosts.repo"), ctx.Locale.TrString("agents.hosts.repo_desc"), tplRepoAgentHost,
		}, nil
	case ctx.Data["PageIsOrgSettings"] == true:
		if _, err := shared_user.RenderUserOrgHeader(ctx); err != nil {
			return nil, err
		}
		return &hostsPage{
			anorak_model.HostScope{Level: anorak_model.HostLevelOrg, OwnerID: ctx.Org.Organization.ID},
			tplOrgAgentHosts, ctx.Org.OrgLink + "/settings/agents",
			ctx.Locale.TrString("agents.hosts.org"), ctx.Locale.TrString("agents.hosts.org_desc"), tplOrgAgentHost,
		}, nil
	case ctx.Data["PageIsAdmin"] == true:
		return &hostsPage{
			anorak_model.HostScope{Level: anorak_model.HostLevelInstance},
			tplAdminAgentHosts, setting.AppSubURL + "/-/admin/agents",
			ctx.Locale.TrString("agents.hosts.instance"), ctx.Locale.TrString("agents.hosts.instance_desc"), tplAdminAgentHost,
		}, nil
	}
	return nil, errors.New("this page has no agent host level")
}

// AgentHostRow is a host as the settings pages show it, with where its retirement stands while it retires.
type AgentHostRow struct {
	*anorak_model.AgentRunner
	Online     bool
	People     int
	Engines    string
	LevelName  string
	Link       string
	Retirement *anorak_service.AgentHostRetirementStatus
	// NoPicture is a host that runs apps but can't show their picture, with its reason as the host reported it.
	NoPicture *anorak_service.PreviewBrowserCard
}

func levelName(ctx *context.Context, level anorak_model.HostLevel) string {
	switch level {
	case anorak_model.HostLevelInstance:
		return ctx.Locale.TrString("agents.level.instance")
	case anorak_model.HostLevelOrg:
		return ctx.Locale.TrString("agents.level.org")
	case anorak_model.HostLevelPerson:
		return ctx.Locale.TrString("agents.level.person")
	}
	return ctx.Locale.TrString("agents.level.repo")
}

func hostRows(ctx *context.Context, hosts []*anorak_model.AgentRunner, people map[int64]int, link string) ([]*AgentHostRow, error) {
	rows := make([]*AgentHostRow, 0, len(hosts))
	for _, h := range hosts {
		engines := make([]string, 0, len(h.Capabilities.Engines))
		for _, e := range h.Capabilities.Engines {
			engines = append(engines, e.Name)
		}
		row := &AgentHostRow{
			AgentRunner: h, Online: anorak_service.AgentHostOnline(h), People: people[h.ID], Engines: strings.Join(engines, ", "), LevelName: levelName(ctx, h.Level),
			Link: fmt.Sprintf("%s/hosts/%d", link, h.ID),
		}
		if card, ok := anorak_service.AgentHostPreviewBrowser(h); ok && !anorak_service.PreviewBrowserReady(h) {
			row.NoPicture = card
		}
		st, has, err := anorak_service.GetAgentHostRetirementStatus(ctx, h)
		if err != nil {
			return nil, err
		}
		if has {
			row.Retirement = st
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// renderPersonHosts lists, on a multi-user instance, every person's own agent host on the server with their container,
// for Site Administration. Podman's or the install's trouble shows in the table's place rather than failing the page.
func renderPersonHosts(ctx *context.Context) error {
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil || !instance.Multi() {
		return err
	}
	people, err := anorak_service.ListPeopleHosts(ctx)
	if err != nil {
		return err
	}
	if err := people.Unread; err != nil {
		log.Warn("Listing people's containers: %v", err)
		msg := err.Error()
		if ae, ok := errors.AsType[*anorak_service.AgentError](err); ok {
			msg = ae.Msg
		}
		ctx.Data["PeopleHostsError"] = msg
	}
	ctx.Data["PeopleHosts"] = people
	ctx.Data["PeopleLimits"] = ctx.Locale.TrString("agents.people.limits", memoryText(people.Limits.Memory), strconv.FormatFloat(people.Limits.CPUs, 'f', -1, 64), people.Limits.Pids)
	return nil
}

// memoryText is a container's memory cap as people read it: 4g is 4 GB.
func memoryText(s string) string {
	if n, ok := strings.CutSuffix(s, "g"); ok {
		return n + " GB"
	}
	if n, ok := strings.CutSuffix(s, "m"); ok {
		return n + " MB"
	}
	return s
}

// PersonContainerDeletePost deletes the files of a person without an agent host, their volume, which frees their place.
// It is checked again under the person's lock: one who signed in again since the page showed keeps everything.
func PersonContainerDeletePost(ctx *context.Context) {
	link := setting.AppSubURL + "/-/admin/agents"
	userID := ctx.PathParamInt64("user_id")
	name := "#" + strconv.FormatInt(userID, 10)
	if u, err := user_model.GetUserByID(ctx, userID); err == nil {
		name = u.Name
	} else if !user_model.IsErrUserNotExist(err) {
		ctx.ServerError("GetUserByID", err)
		return
	}
	if err := anorak_service.RemovePersonContainer(ctx, ctx.Doer, userID, true); err != nil {
		if ae, ok := errors.AsType[*anorak_service.AgentError](err); ok {
			ctx.Flash.Error(ae.Msg)
			ctx.JSONRedirect(link)
			return
		}
		ctx.ServerError("RemovePersonContainer", err)
		return
	}
	ctx.Flash.Success(ctx.Tr("agents.people.deleted", name))
	ctx.JSONRedirect(link)
}

func renderHosts(ctx *context.Context, page *hostsPage, newToken string) {
	ctx.Data["Title"] = page.title
	ctx.Data["PageIsAgentHosts"] = true
	ctx.Data["AgentHostsTitle"], ctx.Data["AgentHostsDesc"] = page.title, page.desc
	ctx.Data["AgentHostsLink"] = page.link
	if newToken != "" {
		ctx.Data["AgentHostRegisterCommand"] = "anorak agent-runner register --url " + httplib.GuessCurrentAppURL(ctx) + " --token " + newToken
	}
	hosts, err := anorak_service.ListAgentRunners(ctx, page.scope)
	if err != nil {
		ctx.ServerError("ListAgentRunners", err)
		return
	}
	tokens, err := anorak_service.ListRunnerRegistrationTokens(ctx, page.scope)
	if err != nil {
		ctx.ServerError("ListRunnerRegistrationTokens", err)
		return
	}
	ctx.Data["AgentHostTokens"] = tokens
	listed := hosts
	var usable []*anorak_model.AgentRunner
	if page.scope.Level == anorak_model.HostLevelRepo {
		if usable, err = anorak_service.UsableAgentHosts(ctx, ctx.Repo.Repository); err != nil {
			ctx.ServerError("UsableAgentHosts", err)
			return
		}
		listed = usable
	}
	people, err := anorak_service.AgentHostPeople(ctx, listed)
	if err != nil {
		ctx.ServerError("AgentHostPeople", err)
		return
	}
	if ctx.Data["AgentHosts"], err = hostRows(ctx, hosts, people, page.link); err != nil {
		ctx.ServerError("hostRows", err)
		return
	}
	ctx.Data["AgentsEnabled"] = anorak_service.AgentsOn(ctx)
	if page.scope.Level == anorak_model.HostLevelInstance {
		if err := renderAgentSettings(ctx); err != nil {
			ctx.ServerError("renderAgentSettings", err)
			return
		}
		orphans, err := anorak_service.OrphanedAgentHosts(ctx)
		if err != nil {
			ctx.ServerError("OrphanedAgentHosts", err)
			return
		}
		if ctx.Data["OrphanedAgentHosts"], err = hostRows(ctx, orphans, nil, page.link); err != nil {
			ctx.ServerError("hostRows", err)
			return
		}
		if err := renderPersonHosts(ctx); err != nil {
			ctx.ServerError("renderPersonHosts", err)
			return
		}
		if ctx.Data["AgentsEnabled"] == true {
			ctx.Data["ACPAgentsURL"], ctx.Data["ACPTexts"] = ACPAgentsURL(), ACPTexts(ctx)
		}
	}
	if page.scope.Level == anorak_model.HostLevelRepo {
		ctx.Data["Title"] = ctx.Tr("repo.agents")
		current, err := anorak_service.RepoAgentHost(ctx, ctx.Repo.Repository)
		if err != nil {
			ctx.ServerError("RepoAgentHost", err)
			return
		}
		rows, err := hostRows(ctx, usable, people, page.link)
		if err != nil {
			ctx.ServerError("hostRows", err)
			return
		}
		ctx.Data["UsableAgentHosts"] = rows
		for _, r := range rows {
			if current != nil && r.ID == current.ID {
				ctx.Data["RepoAgentHost"] = r
			}
		}
		ctx.Data["AgentsUnitEnabled"] = ctx.Repo.Repository.UnitEnabled(ctx, unit_model.TypeAgents)
		if err := repoDocSourcesData(ctx); err != nil {
			ctx.ServerError("repoDocSourcesData", err)
			return
		}
		if err := pullReviewsData(ctx); err != nil {
			ctx.ServerError("pullReviewsData", err)
			return
		}
		setting, err := anorak_model.GetAgentRepoSetting(ctx, ctx.Repo.Repository.ID)
		if err != nil {
			ctx.ServerError("GetAgentRepoSetting", err)
			return
		}
		ctx.Data["RepoWorkspaceMode"] = string(setting.WorkspaceMode.OrDefault())
		ctx.Data["RepoAutoIssues"] = !setting.AutoIssuesOff
		ctx.Data["RepoPreviews"] = !setting.PreviewsOff
		switch {
		case ctx.Repo.Repository.UnitEnabled(ctx, unit_model.TypeExternalTracker):
			ctx.Data["RepoIssuesOff"] = "external"
		case !ctx.Repo.Repository.UnitEnabled(ctx, unit_model.TypeIssues):
			ctx.Data["RepoIssuesOff"] = "off"
		}
		upstream, has, err := anorak_service.GetRepoUpstream(ctx, ctx.Repo.Repository)
		if err != nil {
			ctx.ServerError("GetRepoUpstream", err)
			return
		}
		if has {
			ctx.Data["RepoUpstream"] = upstream
		}
		instance, err := anorak_model.GetAgentInstance(ctx)
		if err != nil {
			ctx.ServerError("GetAgentInstance", err)
			return
		}
		ctx.Data["AgentsMulti"] = instance.Multi()
		ctx.Data["RepoRunsPersonal"] = setting.RunsPersonal(instance)
		if hostID := setting.EffectiveHostID(instance); hostID != 0 && !setting.RunsPersonal(instance) { // the repo still has a retiring host, which it no longer uses
			if host, err := anorak_service.GetAgentRunner(ctx, hostID); err == nil && !host.Active() {
				ctx.Data["RepoRetiringHost"] = host
			} else if err != nil && !isAgentErr(err) {
				ctx.ServerError("GetAgentRunner", err)
				return
			}
		}
	}
	ctx.HTML(http.StatusOK, page.tpl)
}

// getHost finds one of the page's hosts; site admins see any host, including one whose organization or repo is gone.
func getHost(ctx *context.Context, page *hostsPage) (*anorak_model.AgentRunner, error) {
	id := ctx.PathParamInt64("host_id")
	if page.scope.Level == anorak_model.HostLevelInstance {
		return anorak_service.GetAgentRunner(ctx, id)
	}
	return anorak_service.GetScopedAgentRunner(ctx, page.scope, id)
}

// AgentHost shows one host, what it last listed as needing its admin, and for a retiring one where its retirement
// stands, what is left of it and why, and the way to forget it.
func AgentHost(ctx *context.Context) {
	page, err := getHostsPage(ctx)
	if err != nil {
		ctx.ServerError("getHostsPage", err)
		return
	}
	host, err := getHost(ctx, page)
	if isAgentErr(err) {
		ctx.NotFound(nil)
		return
	}
	if err != nil {
		ctx.ServerError("getHost", err)
		return
	}
	people, err := anorak_service.AgentHostPeople(ctx, []*anorak_model.AgentRunner{host})
	if err != nil {
		ctx.ServerError("AgentHostPeople", err)
		return
	}
	rows, err := hostRows(ctx, []*anorak_model.AgentRunner{host}, people, page.link)
	if err != nil {
		ctx.ServerError("hostRows", err)
		return
	}
	opts := db.ListOptions{Page: max(ctx.FormInt("page"), 1), PageSize: 50}
	records, n, err := anorak_service.ListAgentHostRetirementRecords(ctx, host, opts)
	if err != nil {
		ctx.ServerError("ListAgentHostRetirementRecords", err)
		return
	}
	if len(records) == 0 && n > 0 { // a page past the end, as records resolved since
		ctx.Redirect(fmt.Sprintf("%s/hosts/%d?page=%d", page.link, host.ID, (n+int64(opts.PageSize)-1)/int64(opts.PageSize)))
		return
	}
	var personIDs, repoIDs []int64
	for _, r := range records {
		personIDs, repoIDs = append(personIDs, r.Current().Person), append(repoIDs, r.Current().Repo)
	}
	persons, repos, err := anorak_service.AgentHostNames(ctx, host, ctx.Doer.IsAdmin, personIDs, repoIDs)
	if err != nil {
		ctx.ServerError("AgentHostNames", err)
		return
	}
	if ctx.Data["AgentHostBlockers"], err = anorak_service.AgentHostBlockers(ctx, host, ctx.Doer.IsAdmin); err != nil {
		ctx.ServerError("AgentHostBlockers", err)
		return
	}
	ctx.Data["Title"] = host.Name
	ctx.Data["PageIsAgentHosts"] = true
	ctx.Data["AgentHostsLink"] = page.link
	ctx.Data["AgentHost"] = rows[0]
	ctx.Data["AgentHostRecords"] = records
	ctx.Data["AgentHostPersons"], ctx.Data["AgentHostRepos"] = persons, repos
	ctx.Data["AgentHostDetails"] = ctx.Doer.IsAdmin // a blocker's own words may hold paths and other people's IDs
	if st := rows[0].Retirement; st != nil {
		ctx.Data["AgentHostLeft"] = st.Records - st.Resolved
	}
	if err := renderAdminModelServer(ctx, page, host); err != nil {
		ctx.ServerError("renderAdminModelServer", err)
		return
	}
	renderKeepSessions(ctx, page, host)
	if card, ok := anorak_service.AgentHostPreviewBrowser(host); ok {
		ctx.Data["AgentHostPreviewBrowser"] = card
	}
	ctx.Data["Page"] = context.NewPagerBuilder(ctx).TotalCount(n).PerPageLimit(opts.PageSize).CurPage(opts.Page).Build()
	ctx.HTML(http.StatusOK, page.hostTpl)
}

// AgentHostForgetPost forgets a retiring host under the retirement the page showed, giving up what it still holds.
func AgentHostForgetPost(ctx *context.Context) {
	page, err := getHostsPage(ctx)
	if err != nil {
		ctx.ServerError("getHostsPage", err)
		return
	}
	host, err := getHost(ctx, page)
	if err == nil {
		err = anorak_service.ForgetAgentHost(ctx, host, ctx.FormString("retirement_id"))
	}
	if agentErr, ok := errors.AsType[*anorak_service.AgentError](err); ok {
		ctx.Flash.Error(agentErr.Msg)
		ctx.JSONRedirect(page.link)
		return
	}
	if err != nil {
		ctx.ServerError("ForgetAgentHost", err)
		return
	}
	ctx.Flash.Success(ctx.Tr("agents.hosts.forgotten", host.Name))
	ctx.JSONRedirect(page.link)
}

// AgentHosts shows a level's agent hosts and their registration tokens, and on a repo, the host picker.
func AgentHosts(ctx *context.Context) {
	page, err := getHostsPage(ctx)
	if err != nil {
		ctx.ServerError("getHostsPage", err)
		return
	}
	renderHosts(ctx, page, "")
}

// AgentHostTokenPost creates a registration token and shows it on the page it answers, never in a redirect, a cookie
// or a URL, since it is shown only once.
func AgentHostTokenPost(ctx *context.Context) {
	page, err := getHostsPage(ctx)
	if err != nil {
		ctx.ServerError("getHostsPage", err)
		return
	}
	_, token, err := anorak_service.CreateRunnerRegistrationToken(ctx, page.scope)
	if agentErr, ok := errors.AsType[*anorak_service.AgentError](err); ok {
		ctx.Flash.Error(agentErr.Msg, true)
		renderHosts(ctx, page, "")
		return
	}
	if err != nil {
		ctx.ServerError("CreateRunnerRegistrationToken", err)
		return
	}
	renderHosts(ctx, page, token)
}

// AgentHostTokenDeletePost revokes an unused registration token of the level.
func AgentHostTokenDeletePost(ctx *context.Context) {
	page, err := getHostsPage(ctx)
	if err != nil {
		ctx.ServerError("getHostsPage", err)
		return
	}
	if err := anorak_service.RevokeRunnerRegistrationToken(ctx, page.scope, ctx.PathParamInt64("token_id")); err != nil && !isAgentErr(err) {
		ctx.ServerError("RevokeRunnerRegistrationToken", err)
		return
	}
	ctx.JSONRedirect(page.link)
}

// AgentHostDeletePost removes a host of the level, which retires it, and shows its retirement.
func AgentHostDeletePost(ctx *context.Context) {
	page, err := getHostsPage(ctx)
	if err != nil {
		ctx.ServerError("getHostsPage", err)
		return
	}
	host, err := anorak_service.GetRemovableAgentRunner(ctx, page.scope, ctx.PathParamInt64("host_id"))
	if err == nil {
		_, err = anorak_service.RetireAgentHost(ctx, host)
	}
	if agentErr, ok := errors.AsType[*anorak_service.AgentError](err); ok {
		ctx.Flash.Error(agentErr.Msg)
		ctx.JSONRedirect(page.link)
		return
	}
	if err != nil {
		ctx.ServerError("RetireAgentHost", err)
		return
	}
	ctx.Flash.Success(ctx.Tr("agents.hosts.removed", host.Name))
	ctx.JSONRedirect(fmt.Sprintf("%s/hosts/%d", page.link, host.ID))
}

// RepoAgentHostPost picks the repo's host from the ones it may use, none, or each person's own.
func RepoAgentHostPost(ctx *context.Context) {
	link := ctx.Repo.RepoLink + "/settings/agents"
	var err error
	if ctx.FormString("host_id") == anorak_model.RunsInPersonal {
		err = anorak_service.SetRepoRunsPersonal(ctx, ctx.Repo.Repository)
	} else {
		err = anorak_service.SetRepoAgentHost(ctx, ctx.Repo.Repository, ctx.FormInt64("host_id"))
	}
	if agentErr, ok := errors.AsType[*anorak_service.AgentError](err); ok {
		ctx.Flash.Error(agentErr.Msg)
		ctx.JSONRedirect(link)
		return
	}
	if err != nil {
		ctx.ServerError("SetRepoAgentHost", err)
		return
	}
	ctx.Flash.Success(ctx.Tr("repo.settings.update_settings_success"))
	ctx.JSONRedirect(link)
}

// RepoAgentWorkspacePost sets where the repo's new tasks write code.
func RepoAgentWorkspacePost(ctx *context.Context) {
	link := ctx.Repo.RepoLink + "/settings/agents"
	err := anorak_service.SetRepoWorkspaceMode(ctx, ctx.Repo.Repository, agent.WorkspaceMode(ctx.FormString("workspace_mode")))
	if agentErr, ok := errors.AsType[*anorak_service.AgentError](err); ok {
		ctx.Flash.Error(agentErr.Msg)
		ctx.JSONRedirect(link)
		return
	}
	if err != nil {
		ctx.ServerError("SetRepoWorkspaceMode", err)
		return
	}
	ctx.Flash.Success(ctx.Tr("repo.settings.update_settings_success"))
	ctx.JSONRedirect(link)
}

// RepoAgentIssuesPost turns the repo's Create issues for tasks on or off.
func RepoAgentIssuesPost(ctx *context.Context) {
	if err := anorak_model.SetAgentRepoAutoIssues(ctx, ctx.Repo.Repository.ID, ctx.FormBool("auto_issues")); err != nil {
		ctx.ServerError("SetAgentRepoAutoIssues", err)
		return
	}
	ctx.Flash.Success(ctx.Tr("repo.settings.update_settings_success"))
	ctx.JSONRedirect(ctx.Repo.RepoLink + "/settings/agents")
}

// RepoAgentPreviewsPost turns the repo's Previews on or off.
func RepoAgentPreviewsPost(ctx *context.Context) {
	if err := anorak_model.SetAgentRepoPreviews(ctx, ctx.Repo.Repository.ID, ctx.FormBool("previews")); err != nil {
		ctx.ServerError("SetAgentRepoPreviews", err)
		return
	}
	anorak_service.PublishPreviewSwitch()
	ctx.Flash.Success(ctx.Tr("repo.settings.update_settings_success"))
	ctx.JSONRedirect(ctx.Repo.RepoLink + "/settings/agents")
}

// RepoAgentUpstreamPost checks and keeps how Anorak signs in to send the repo's work upstream.
func RepoAgentUpstreamPost(ctx *context.Context) {
	link := ctx.Repo.RepoLink + "/settings/agents"
	err := anorak_service.SetRepoUpstreamAuth(ctx, ctx.Repo.Repository, anorak_service.UpstreamAuth{
		Token: ctx.FormString("token"), AppID: ctx.FormInt64("app_id"), AppKey: ctx.FormString("app_key"), Fork: ctx.FormString("fork"),
	})
	if agentErr, ok := errors.AsType[*anorak_service.AgentError](err); ok {
		ctx.Flash.Error(agentErr.Msg)
		ctx.JSONRedirect(link)
		return
	}
	if err != nil {
		ctx.ServerError("SetRepoUpstreamAuth", err)
		return
	}
	ctx.Flash.Success(ctx.Tr("agents.upstream.saved"))
	ctx.JSONRedirect(link)
}

// RepoAgentUpstreamFetchPost fetches the repo's upstream's branches now.
func RepoAgentUpstreamFetchPost(ctx *context.Context) {
	link := ctx.Repo.RepoLink + "/settings/agents"
	// to its end even when the browser goes, so what it fetched is recorded
	if err := anorak_service.FetchRepoUpstream(gocontext.WithoutCancel(ctx), ctx.Doer, ctx.Repo.Repository, 10*time.Minute); isAgentErr(err) {
		agentErr, _ := errors.AsType[*anorak_service.AgentError](err)
		ctx.Flash.Error(ctx.Tr("agents.upstream.fetch_failed", agentErr.Msg))
	} else if err != nil {
		ctx.Flash.Error(ctx.Tr("agents.upstream.fetch_failed", err.Error()))
	} else {
		ctx.Flash.Success(ctx.Tr("agents.upstream.fetched"))
	}
	ctx.JSONRedirect(link)
}

// RepoAgentUpstreamDeletePost forgets how Anorak signs in to the repo's upstream.
func RepoAgentUpstreamDeletePost(ctx *context.Context) {
	if err := anorak_service.RemoveRepoUpstreamAuth(ctx, ctx.Repo.Repository); err != nil {
		ctx.ServerError("RemoveRepoUpstreamAuth", err)
		return
	}
	ctx.Flash.Success(ctx.Tr("agents.upstream.removed"))
	ctx.JSONRedirect(ctx.Repo.RepoLink + "/settings/agents")
}

func isAgentErr(err error) bool {
	_, ok := errors.AsType[*anorak_service.AgentError](err)
	return ok
}
