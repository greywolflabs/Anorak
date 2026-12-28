// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// The route table of docs/anorak/agents.md ("The route table"): which group each API write of an agent's push token
// belongs to. Rows are tried in order and the first match wins; a write no row names is Delete and move.

const (
	routeRead    = "read"    // a read sent as POST
	routeRefused = "refused" // refused whatever the driver picks
)

type agentRoute struct {
	methods  []string // none: every write method
	paths    []string // under /api/v1; {x} is one segment, {driver} the task's driver, a trailing ... the path and below
	group    string
	err      *AgentError  // a refused row's answer
	archives bool         // matches only a body that archives the repository
	words    []routeWords // what each of its routes does, for the ask_permission card
}

var errPublishWrite = agentErr(http.StatusForbidden, "refused", "agents can only read a repository's publish state: a person publishes it, pushes it, changes or stops it")

var errDriveStorageWrite = agentErr(http.StatusForbidden, "refused", "agents never change where a Drive's files live or the login of its share")

// errLinkByTool keeps linking on link_pipeline_repo's card, which asks even under Do it: a link runs the pipeline
// repository's pipelines with this repository's secrets.
var errLinkByTool = agentErr(http.StatusForbidden, "refused", "link or unlink a pipeline repository with the link_pipeline_repo tool, which asks the driver on a card")

var errNeverList = agentErr(http.StatusForbidden, "refused", "agents never change their driver's sign-in: access tokens, OAuth2 applications, SSH and GPG keys, email addresses, Git host sign-ins and the account itself")

var agentRoutes = []agentRoute{
	{methods: []string{"POST"}, paths: []string{"/markdown...", "/markup", "/repos/{o}/{r}/markdown...", "/repos/{o}/{r}/markup", "/repos/{o}/{r}/file-contents", "/repos/{o}/{r}/releases/generate-notes"}, group: routeRead},
	{methods: []string{"POST"}, paths: []string{"/user/agents/projects"}, group: agent.GroupEveryday, words: []routeWords{
		ws("POST", "/user/agents/projects", "Make project {body.name}", agent.UndoYes),
	}},
	{methods: []string{"PATCH"}, paths: []string{"/repos/{o}/{r}/agents/project"}, group: agent.GroupRepoSettings, words: []routeWords{
		ws("PATCH", "/repos/{o}/{r}/agents/project", "Rename project {o}/{r} to {body.name}", agent.UndoYes),
	}},
	{methods: []string{"POST"}, paths: []string{"/repos/{o}/{r}/agents/project/code"}, group: agent.GroupRepoSettings, words: []routeWords{
		ws("POST", "/repos/{o}/{r}/agents/project/code", "Add code pages to project {o}/{r}", agent.UndoNo),
	}},
	{methods: []string{"PUT"}, paths: []string{"/repos/{o}/{r}/agents/pull-reviews"}, group: agent.GroupRepoSettings, words: []routeWords{ // its handler refuses what only a person decides
		ws("PUT", "/repos/{o}/{r}/agents/pull-reviews", "Change the pull request reviews of {o}/{r}", agent.UndoYes),
	}},
	{paths: []string{"/user/agents...", "/orgs/{org}/agents...", "/repos/{o}/{r}/agents...", "/admin/agents..."}, group: routeRefused, err: errAgentsWrite},
	{methods: []string{"POST"}, paths: []string{"/repos/{o}/{r}/pulls/comments/{id}/fix"}, group: routeRefused, err: errAgentsWrite}, // it starts a task
	{paths: []string{"/user/emails...", "/user/git-hosts...", "/user/keys...", "/user/gpg_keys...", "/user/gpg_key_verify", "/user/applications...", "/users/{username}/tokens...", "/token", "/admin/users/{driver}..."}, group: routeRefused, err: errNeverList},
	{paths: []string{"/repos/{o}/{r}/publish..."}, group: routeRefused, err: errPublishWrite},
	{paths: []string{"/admin/actions/fleet..."}, group: routeRefused, err: errAgentFleetWrite}, // the fleet repository's own rule is agentFleetWriteRefused
	{paths: []string{"/repos/{o}/{r}/drive/storage...", "/user/drive/storage..."}, group: routeRefused, err: errDriveStorageWrite},
	{paths: []string{"/admin..."}, group: agent.GroupSiteAdmin, words: []routeWords{
		ws("POST", "/admin/actions/runners/containers", "Start site runner containers", agent.UndoUnknown),
		ws("POST", "/admin/actions/runners/registration-token", "Make a registration token for site runners", agent.UndoNo),
		ws("DELETE", "/admin/actions/runners/{runner}", "Remove site runner {runner}", agent.UndoNo),
		ws("PATCH", "/admin/actions/runners/{runner}", "Change site runner {runner}", agent.UndoYes),
		ws("POST", "/admin/cron/{cron}", "Run the site's cron task {cron}", agent.UndoNo),
		ws("POST", "/admin/hooks", "Add a system webhook to {body.config.url}", agent.UndoYes),
		ws("DELETE", "/admin/hooks/{id}", "Delete system webhook {id}", agent.UndoNo),
		ws("PATCH", "/admin/hooks/{id}", "Change system webhook {id}", agent.UndoYes),
		ws("POST", "/admin/unadopted/{owner}/{name}", "Adopt the unadopted repository files {owner}/{name}", agent.UndoNo),
		ws("DELETE", "/admin/unadopted/{owner}/{name}", "Delete the unadopted repository files {owner}/{name}", agent.UndoNo),
		ws("POST", "/admin/users", "Create user {body.username}", agent.UndoYes),
		ws("DELETE", "/admin/users/{user}", "Delete user {user}", agent.UndoNo),
		ws("PATCH", "/admin/users/{user}", "Change user {user}'s account", agent.UndoYes),
		ws("POST", "/admin/users/{user}/badges", "Give {user} badges", agent.UndoYes),
		ws("DELETE", "/admin/users/{user}/badges", "Take badges from {user}", agent.UndoYes),
		ws("POST", "/admin/users/{user}/keys", "Add an SSH key to {user}", agent.UndoYes),
		ws("DELETE", "/admin/users/{user}/keys/{id}", "Delete {user}'s SSH key {id}", agent.UndoNo),
		ws("POST", "/admin/users/{user}/orgs", "Create organization {body.username} for {user}", agent.UndoYes),
		ws("POST", "/admin/users/{user}/rename", "Rename user {user} to {body.new_username}", agent.UndoYes),
		ws("POST", "/admin/users/{user}/repos", "Create repository {body.name} for {user}", agent.UndoYes),
	}},
	{methods: []string{"PATCH"}, paths: []string{"/repos/{o}/{r}"}, group: agent.GroupDelete, archives: true, words: []routeWords{
		wf("PATCH", "/repos/{o}/{r}", repoEditWords, agent.UndoYes),
	}},
	{methods: []string{"PATCH"}, paths: []string{"/repos/{o}/{r}"}, group: agent.GroupRepoSettings, words: []routeWords{
		wf("PATCH", "/repos/{o}/{r}", repoEditWords, agent.UndoYes),
	}},
	{methods: []string{"DELETE"}, paths: []string{"/repos/{o}/{r}", "/orgs/{org}", "/orgs/{org}/repos"}, group: agent.GroupDelete, words: []routeWords{
		ws("DELETE", "/repos/{o}/{r}", "Delete repository {repo}", agent.UndoNo),
		ws("DELETE", "/orgs/{org}", "Delete organization {org}", agent.UndoNo),
		ws("DELETE", "/orgs/{org}/repos", "Delete every repository of {org}", agent.UndoNo),
	}},
	{paths: []string{"/repos/{o}/{r}/transfer..."}, group: agent.GroupDelete, words: []routeWords{
		ws("POST", "/repos/{o}/{r}/transfer", "Transfer {repo} to {body.new_owner}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/transfer/accept", "Accept the transfer of {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/transfer/reject", "Reject the transfer of {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/transfer/cancel", "Cancel the pending transfer of {repo}", agent.UndoNo),
	}},
	{paths: []string{"/repos/{o}/{r}/lfs..."}, group: agent.GroupDelete, words: []routeWords{
		ws("DELETE", "/repos/{o}/{r}/lfs/objects/{oid}", "Delete LFS object {oid} of {repo} for good: files in its history that point to it stop downloading", agent.UndoNo),
	}},
	{methods: []string{"DELETE"}, paths: []string{"/packages/{owner}/{type}/{name}..."}, group: agent.GroupDelete, words: []routeWords{
		ws("DELETE", "/packages/{owner}/{type}/{name}", "Delete {owner}'s {type} package {name}, every version", agent.UndoNo),
		ws("DELETE", "/packages/{owner}/{type}/{name}/{version}", "Delete version {version} of {owner}'s {type} package {name}", agent.UndoNo),
	}},
	{methods: []string{"POST"}, paths: []string{"/packages/{owner}/{type}/{name}/-/link/{repo}", "/packages/{owner}/{type}/{name}/-/unlink"}, group: agent.GroupRepoSettings, words: []routeWords{
		ws("POST", "/packages/{owner}/{type}/{name}/-/link/{name2}", "Show {owner}'s {type} package {name} on repository {name2}", agent.UndoYes),
		ws("POST", "/packages/{owner}/{type}/{name}/-/unlink", "Stop showing {owner}'s {type} package {name} on its repository", agent.UndoYes),
	}},
	{paths: []string{"/repos/{o}/{r}/actions/secrets...", "/repos/{o}/{r}/actions/variables...", "/orgs/{org}/actions/secrets...", "/orgs/{org}/actions/variables...", "/user/actions/secrets...", "/user/actions/variables..."}, group: agent.GroupSecrets, words: []routeWords{
		ws("PUT", "/repos/{o}/{r}/actions/secrets/{secret}", "Set secret {secret} in {repo}", agent.UndoNo),
		ws("DELETE", "/repos/{o}/{r}/actions/secrets/{secret}", "Delete secret {secret} from {repo}", agent.UndoNo),
		ws("PUT", "/repos/{o}/{r}/actions/variables/{variable}", "Change variable {variable} in {repo} to {body.value}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/actions/variables/{variable}", "Add variable {variable} to {repo}: {body.value}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/actions/variables/{variable}", "Delete variable {variable} from {repo}", agent.UndoNo),
		ws("PUT", "/orgs/{org}/actions/secrets/{secret}", "Set secret {secret} in organization {org}", agent.UndoNo),
		ws("DELETE", "/orgs/{org}/actions/secrets/{secret}", "Delete secret {secret} from organization {org}", agent.UndoNo),
		ws("PUT", "/orgs/{org}/actions/variables/{variable}", "Change variable {variable} in organization {org} to {body.value}", agent.UndoYes),
		ws("POST", "/orgs/{org}/actions/variables/{variable}", "Add variable {variable} to organization {org}: {body.value}", agent.UndoYes),
		ws("DELETE", "/orgs/{org}/actions/variables/{variable}", "Delete variable {variable} from organization {org}", agent.UndoNo),
		ws("PUT", "/user/actions/secrets/{secret}", "Set your secret {secret}", agent.UndoNo),
		ws("DELETE", "/user/actions/secrets/{secret}", "Delete your secret {secret}", agent.UndoNo),
		ws("PUT", "/user/actions/variables/{variable}", "Change your variable {variable} to {body.value}", agent.UndoYes),
		ws("POST", "/user/actions/variables/{variable}", "Add your variable {variable}: {body.value}", agent.UndoYes),
		ws("DELETE", "/user/actions/variables/{variable}", "Delete your variable {variable}", agent.UndoNo),
	}},
	{paths: []string{"/repos/{o}/{r}/actions/permissions", "/orgs/{org}/actions/permissions", "/user/actions/permissions"}, group: agent.GroupRepoSettings, words: []routeWords{
		wf("PATCH", "/repos/{o}/{r}/actions/permissions", actionsTokenWords("repo"), agent.UndoYes),
		wf("PATCH", "/orgs/{org}/actions/permissions", actionsTokenWords("org"), agent.UndoYes),
		wf("PATCH", "/user/actions/permissions", actionsTokenWords(""), agent.UndoYes),
	}},
	{paths: []string{"/repos/{o}/{r}/actions/collaborative_owners..."}, group: agent.GroupAccess, words: []routeWords{
		ws("PUT", "/repos/{o}/{r}/actions/collaborative_owners/{user}", "Let the workflows of {user}'s private repositories use the private repository {repo} through Actions", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/actions/collaborative_owners/{user}", "Stop the workflows of {user}'s private repositories from using {repo} through Actions", agent.UndoYes),
	}},
	{paths: []string{"/repos/{o}/{r}/actions/runners...", "/orgs/{org}/actions/runners...", "/user/actions/runners..."}, group: agent.GroupRepoSettings, words: []routeWords{
		ws("POST", "/repos/{o}/{r}/actions/runners/registration-token", "Make a runner registration token for {repo}: a machine holding it takes its jobs and their secrets", agent.UndoNo),
		ws("DELETE", "/repos/{o}/{r}/actions/runners/{runner}", "Remove runner {runner} from {repo}", agent.UndoNo),
		ws("PATCH", "/repos/{o}/{r}/actions/runners/{runner}", "Change runner {runner} of {repo}", agent.UndoYes),
		ws("POST", "/orgs/{org}/actions/runners/registration-token", "Make a runner registration token for organization {org}: a machine holding it takes its jobs and their secrets", agent.UndoNo),
		ws("DELETE", "/orgs/{org}/actions/runners/{runner}", "Remove runner {runner} from organization {org}", agent.UndoNo),
		ws("PATCH", "/orgs/{org}/actions/runners/{runner}", "Change runner {runner} of organization {org}", agent.UndoYes),
		ws("POST", "/user/actions/runners/registration-token", "Make a runner registration token for your repositories: a machine holding it takes their jobs and secrets", agent.UndoNo),
		ws("DELETE", "/user/actions/runners/{runner}", "Remove your runner {runner}", agent.UndoNo),
		ws("PATCH", "/user/actions/runners/{runner}", "Change your runner {runner}", agent.UndoYes),
	}},
	{paths: []string{"/repos/{o}/{r}/actions..."}, group: agent.GroupPipelines, words: []routeWords{
		ws("DELETE", "/repos/{o}/{r}/actions/artifacts/{artifact}", "Delete Actions artifact {artifact} of {repo}", agent.UndoNo),
		ws("DELETE", "/repos/{o}/{r}/actions/runs/{run}", "Delete Actions run {run} of {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/actions/runs/{run}/approve", "Approve Actions run {run} of {repo}, so its workflow runs", agent.UndoNo),
		ws("POST", approveChecksPath, "Approve every Actions run of commit {body.commit_sha} in {repo} that waits for approval, so their workflows run", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/actions/runs/{run}/cancel", "Cancel Actions run {run} of {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/actions/runs/{run}/force-cancel", "Force-cancel Actions run {run} of {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/actions/runs/{run}/jobs/{job}/rerun", "Re-run job {job} of Actions run {run} in {repo}", agent.UndoNo),
		wf("POST", approvalDecisionPath, approvalDecisionWords, agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/actions/runs/{run}/rerun", "Re-run Actions run {run} of {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/actions/runs/{run}/rerun-failed-jobs", "Re-run the failed jobs of Actions run {run} in {repo}", agent.UndoNo),
		ws("PUT", "/repos/{o}/{r}/actions/workflows/{workflow}/disable", "Turn off workflow {workflow} in {repo}", agent.UndoYes),
		ws("PUT", "/repos/{o}/{r}/actions/workflows/{workflow}/enable", "Turn on workflow {workflow} in {repo}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/actions/workflows/{workflow}/dispatches", "Run workflow {workflow} in {repo} on {body.ref}", agent.UndoNo),
	}},
	{paths: []string{"/repos/{o}/{r}/pipelines/run-as...", "/repos/{o}/{r}/pipelines/mcp-servers/{name}/allowance"}, group: agent.GroupAccess, words: []routeWords{
		ws("POST", "/repos/{o}/{r}/pipelines/run-as", "Let node {body.node} of {body.file} in {repo} run as you when no person starts its run, as {body.ref_type} {body.ref} has it", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/pipelines/run-as/{user}", "Remove {user}'s Run as OK for a node of {repo}: only they can give it again", agent.UndoNo),
		ws("PUT", "/repos/{o}/{r}/pipelines/mcp-servers/{name}/allowance", "Allow MCP server {name} of {repo} to start its program on agent hosts in your account, as it reads now", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/pipelines/mcp-servers/{name}/allowance", "Remove your allowance of MCP server {name} of {repo}: its program no longer starts in your account", agent.UndoYes),
	}},
	{paths: []string{"/repos/{o}/{r}/pipelines/links..."}, group: routeRefused, err: errLinkByTool},
	{paths: []string{"/repos/{o}/{r}/pipelines..."}, group: agent.GroupPipelines, words: []routeWords{
		ws("POST", "/repos/{o}/{r}/pipelines", "Create pipeline {body.name} in {repo}", agent.UndoYes),
		ws("PATCH", "/repos/{o}/{r}/pipelines/{id}", "Change pipeline {id} of {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/pipelines/{id}", "Delete pipeline {id} of {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/pipelines/{id}/runs", "Run pipeline {id} of {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/pipelines/{id}/triggers", "Add a {body.type} trigger to pipeline {id} of {repo}", agent.UndoYes),
		ws("PATCH", "/repos/{o}/{r}/pipelines/{id}/triggers/{type}", "Change the {type} trigger of pipeline {id} in {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/pipelines/{id}/triggers/{type}", "Remove the {type} trigger of pipeline {id} in {repo}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/pipelines/runs/{run}/approve", "Approve pipeline run {run} of {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/pipelines/runs/{run}/cancel", "Cancel pipeline run {run} of {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/pipelines/runs/{run}/rerun", "Re-run pipeline run {run} of {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/pipelines/node-tests", "Test node {body.node} of {body.file} in {repo}, given the needs and inputs it had in run {body.run}: it runs as you in that run's repository, with its Actions secrets", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/pipelines/mcp-test", "Test MCP server {body.file} of {body.ci_repo} with {repo}'s Actions secrets: it signs in and lists the server's tools, and a program server starts on the agent host in your account if you allowed it; nothing is saved", agent.UndoYes),
		ws("PUT", "/repos/{o}/{r}/pipelines/unsaved/files/{file...}", "Write your unsaved changes to {file} in {repo}: nothing goes live", agent.UndoUnknown),
		ws("DELETE", "/repos/{o}/{r}/pipelines/unsaved/files/{file...}", "Discard your unsaved changes to {file} in {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/pipelines/unsaved/old-draft", "Take your draft from before in {repo} into your unsaved changes", agent.UndoNo),
		ws("DELETE", "/repos/{o}/{r}/pipelines/unsaved/old-draft", "Delete your draft from before in {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/pipelines/unsaved/check", "Check what saving some of your unsaved changes in {repo} would do: nothing is written", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/pipelines/unsaved/save", "Save some of your unsaved changes in {repo}: they go live as one new version", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/pipelines/unsaved/try", "Try some of your unsaved changes in {repo}: one pipeline runs once with them, as Try draft does, and they stay unsaved", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/pipelines/unsaved/ask", "Send some of your unsaved changes in {repo} out as a pull request into production, asking the people picked", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/pipelines/unsaved/take-back", "Take back Save and ask pull request #{body.pull} in {repo}: it closes, and its changes are your unsaved changes again", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/pipelines/undo", "Undo save {body.commit} in {repo}: production goes back to the version before it", agent.UndoYes),
	}},
	{methods: []string{"POST"}, paths: []string{"/repos/{o}/{r}/statuses/{sha}"}, group: agent.GroupPipelines, words: []routeWords{
		ws("POST", "/repos/{o}/{r}/statuses/{sha}", "Set commit status {body.context} of {sha} in {repo} to {body.state}", agent.UndoYes),
	}},
	{paths: []string{"/repos/{o}/{r}/public_access"}, group: agent.GroupRepoSettings, words: []routeWords{
		wf("PUT", "/repos/{o}/{r}/public_access", publicAccessWords, agent.UndoYes),
	}},
	{paths: []string{"/repos/{o}/{r}/hooks/git..."}, group: agent.GroupSiteAdmin, words: []routeWords{
		ws("PATCH", "/repos/{o}/{r}/hooks/git/{name}", "Change git hook {name} of {repo}: it runs code on the server", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/hooks/git/{name}", "Delete git hook {name} of {repo}", agent.UndoNo),
	}},
	{paths: []string{"/repos/{o}/{r}/hooks...", "/orgs/{org}/hooks...", "/user/hooks..."}, group: agent.GroupRepoSettings, words: []routeWords{
		ws("POST", "/repos/{o}/{r}/hooks", "Add a webhook to {repo} sending its events to {body.config.url}", agent.UndoYes),
		ws("PATCH", "/repos/{o}/{r}/hooks/{id}", "Change webhook {id} of {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/hooks/{id}", "Delete webhook {id} of {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/hooks/{id}/tests", "Send a test delivery of webhook {id} of {repo}", agent.UndoNo),
		ws("POST", "/orgs/{org}/hooks", "Add a webhook to organization {org} sending its events to {body.config.url}", agent.UndoYes),
		ws("PATCH", "/orgs/{org}/hooks/{id}", "Change webhook {id} of organization {org}", agent.UndoYes),
		ws("DELETE", "/orgs/{org}/hooks/{id}", "Delete webhook {id} of organization {org}", agent.UndoNo),
		ws("POST", "/user/hooks", "Add a webhook to your account sending its events to {body.config.url}", agent.UndoYes),
		ws("PATCH", "/user/hooks/{id}", "Change your webhook {id}", agent.UndoYes),
		ws("DELETE", "/user/hooks/{id}", "Delete your webhook {id}", agent.UndoNo),
	}},
	{paths: []string{"/repos/{o}/{r}/keys..."}, group: agent.GroupRepoSettings, words: []routeWords{
		ws("POST", "/repos/{o}/{r}/keys", "Add deploy key {body.title} to {repo}, read-only {body.read_only}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/keys/{id}", "Delete deploy key {id} of {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/keys/tokens", "Make a deploy token {body.title} for {repo}: git access for whoever holds it", agent.UndoNo),
	}},
	{paths: []string{"/repos/{o}/{r}/branch_protections...", "/repos/{o}/{r}/tag_protections..."}, group: agent.GroupRepoSettings, words: []routeWords{
		ws("POST", "/repos/{o}/{r}/branch_protections", "Add branch rule {body.rule_name} to {repo}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/branch_protections/priority", "Reorder the branch rules of {repo}", agent.UndoYes),
		ws("PATCH", "/repos/{o}/{r}/branch_protections/{rule...}", "Change branch rule {rule} of {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/branch_protections/{rule...}", "Delete branch rule {rule} of {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/tag_protections", "Add tag rule {body.name_pattern} to {repo}", agent.UndoYes),
		ws("PATCH", "/repos/{o}/{r}/tag_protections/{id}", "Change tag rule {id} of {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/tag_protections/{id}", "Delete tag rule {id} of {repo}", agent.UndoNo),
	}},
	{methods: []string{"POST", "DELETE"}, paths: []string{"/repos/{o}/{r}/push_mirrors", "/repos/{o}/{r}/push_mirrors/{name}"}, group: agent.GroupRepoSettings, words: []routeWords{
		ws("POST", "/repos/{o}/{r}/push_mirrors", "Add a push mirror copying {repo} to {body.remote_address}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/push_mirrors/{name}", "Delete push mirror {name} of {repo}", agent.UndoYes),
	}},
	{paths: []string{"/repos/{o}/{r}/avatar", "/repos/{o}/{r}/topics...", "/orgs/{org}/avatar", "/orgs/{org}/rename"}, group: agent.GroupRepoSettings, words: []routeWords{
		ws("POST", "/repos/{o}/{r}/avatar", "Change the avatar of {repo}", agent.UndoNo),
		ws("DELETE", "/repos/{o}/{r}/avatar", "Remove the avatar of {repo}", agent.UndoNo),
		ws("PUT", "/repos/{o}/{r}/topics", "Set the topics of {repo} to {body.topics}", agent.UndoYes),
		ws("PUT", "/repos/{o}/{r}/topics/{topic}", "Add topic {topic} to {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/topics/{topic}", "Remove topic {topic} from {repo}", agent.UndoYes),
		ws("POST", "/orgs/{org}/avatar", "Change the avatar of organization {org}", agent.UndoNo),
		ws("DELETE", "/orgs/{org}/avatar", "Remove the avatar of organization {org}", agent.UndoNo),
		ws("POST", "/orgs/{org}/rename", "Rename organization {org} to {body.new_name}", agent.UndoYes),
	}},
	{methods: []string{"PATCH"}, paths: []string{"/orgs/{org}"}, group: agent.GroupRepoSettings, words: []routeWords{
		wf("PATCH", "/orgs/{org}", orgEditWords, agent.UndoYes),
	}},
	{methods: []string{"PATCH", "POST", "DELETE"}, paths: []string{"/user/settings", "/user/avatar"}, group: agent.GroupRepoSettings, words: []routeWords{
		ws("PATCH", "/user/settings", "Change your profile settings", agent.UndoYes),
		ws("POST", "/user/avatar", "Change your avatar", agent.UndoNo),
		ws("DELETE", "/user/avatar", "Remove your avatar", agent.UndoNo),
	}},
	{paths: []string{"/repos/{o}/{r}/collaborators...", "/repos/{o}/{r}/teams...", "/teams/{id}...", "/orgs/{org}/teams", "/orgs/{org}/members...", "/orgs/{org}/public_members..."}, group: agent.GroupAccess, words: []routeWords{
		ws("PUT", "/repos/{o}/{r}/collaborators/{user}", "Give {user} {body.permission} access to {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/collaborators/{user}", "Remove {user}'s access to {repo}", agent.UndoYes),
		ws("PUT", "/repos/{o}/{r}/teams/{team}", "Give team {team} access to {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/teams/{team}", "Remove team {team}'s access to {repo}", agent.UndoYes),
		ws("PATCH", "/teams/{teamid}", "Change team {teamid}: {body.permission} access", agent.UndoYes),
		ws("DELETE", "/teams/{teamid}", "Delete team {teamid}", agent.UndoNo),
		ws("PUT", "/teams/{teamid}/members/{user}", "Add {user} to team {teamid}", agent.UndoYes),
		ws("DELETE", "/teams/{teamid}/members/{user}", "Remove {user} from team {teamid}", agent.UndoYes),
		ws("POST", "/teams/{teamid}/leave", "Leave team {teamid}", agent.UndoUnknown),
		ws("POST", "/teams/{teamid}/invites", "Email an invite to team {teamid} to {body.email}: whoever opens its link while signed in joins the team", agent.UndoYes),
		ws("DELETE", "/teams/{teamid}/invites/{invite}", "Withdraw invite {invite} to team {teamid}, so its link stops working", agent.UndoNo),
		ws("PUT", "/teams/{teamid}/repos/{o}/{r}", "Give team {teamid} access to {repo}", agent.UndoYes),
		ws("DELETE", "/teams/{teamid}/repos/{o}/{r}", "Remove team {teamid}'s access to {repo}", agent.UndoYes),
		ws("POST", "/orgs/{org}/teams", "Create team {body.name} in {org} with {body.permission} access", agent.UndoYes),
		ws("DELETE", "/orgs/{org}/members/{user}", "Remove {user} from organization {org}", agent.UndoNo),
		ws("PUT", "/orgs/{org}/public_members/{user}", "Show {user} as a public member of {org}", agent.UndoYes),
		ws("DELETE", "/orgs/{org}/public_members/{user}", "Hide {user} as a member of {org}", agent.UndoYes),
	}},
	{paths: []string{"/user/blocks...", "/orgs/{org}/blocks..."}, group: agent.GroupAccess, words: []routeWords{
		ws("PUT", "/user/blocks/{user}", "Block {user}", agent.UndoYes),
		ws("DELETE", "/user/blocks/{user}", "Unblock {user}", agent.UndoYes),
		ws("PUT", "/orgs/{org}/blocks/{user}", "Block {user} from organization {org}", agent.UndoYes),
		ws("DELETE", "/orgs/{org}/blocks/{user}", "Unblock {user} from organization {org}", agent.UndoYes),
	}},
	{paths: []string{"/repos/{o}/{r}/wiki..."}, group: agent.GroupDrive, words: []routeWords{
		ws("POST", "/repos/{o}/{r}/wiki/new", "Add wiki page {body.title} to {repo}", agent.UndoYes),
		ws("PATCH", "/repos/{o}/{r}/wiki/page/{page}", "Change wiki page {page} of {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/wiki/page/{page}", "Delete wiki page {page} of {repo}", agent.UndoYes),
	}},
	// for good: an artifact belongs to its task and skips Deleted files
	{methods: []string{"DELETE"}, paths: []string{"/repos/{o}/{r}/drive/bin...", "/repos/{o}/{r}/drive/artifacts/{task}/files...", "/user/drive/bin..."}, group: agent.GroupDelete, words: []routeWords{
		ws("DELETE", "/repos/{o}/{r}/drive/bin", "Empty Deleted files of {repo}'s Drive: every file in it is deleted for good", agent.UndoNo),
		ws("DELETE", "/repos/{o}/{r}/drive/bin/{id}", "Delete file {id} in Deleted files of {repo}'s Drive for good", agent.UndoNo),
		ws("DELETE", "/repos/{o}/{r}/drive/artifacts/{task}/files/{file...}", "Delete artifact {file} of task {task} in {repo}", agent.UndoNo),
		ws("DELETE", "/user/drive/bin", "Empty Deleted files of your own Drive: every file in it is deleted for good", agent.UndoNo),
		ws("DELETE", "/user/drive/bin/{id}", "Delete file {id} in Deleted files of your own Drive for good", agent.UndoNo),
	}},
	{paths: []string{"/repos/{o}/{r}/drive...", "/user/drive..."}, group: agent.GroupDrive, words: []routeWords{
		ws("PUT", "/repos/{o}/{r}/drive/files/{file...}", "Write Drive file {file} of {repo}", agent.UndoUnknown),
		ws("PATCH", "/repos/{o}/{r}/drive/files/{file...}", "Move Drive file {file} of {repo} to {body.to}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/drive/restore/{file...}", "Restore revision {body.revision} of Drive file {file} in {repo}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/drive/folders/{folder...}", "Make Drive folder {folder} in {repo}", agent.UndoYes),
		ws("PATCH", "/repos/{o}/{r}/drive/folders/{folder...}", "Move Drive folder {folder} of {repo} to {body.to}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/drive/files/{file...}", "Move Drive file {file} of {repo} to Deleted files, where it can be restored", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/drive/folders/{folder...}", "Move Drive folder {folder} of {repo} with every file in it to Deleted files, where it can be restored", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/drive/bin/{id}/restore", "Put file {id} in Deleted files of {repo}'s Drive back", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/drive/artifacts/{task}/copy/{file...}", "Copy artifact {file} of task {task} in {repo} to the Drive as {body.to}", agent.UndoYes),
		ws("PUT", "/user/drive/files/{file...}", "Write file {file} of your own Drive", agent.UndoUnknown),
		ws("PATCH", "/user/drive/files/{file...}", "Move file {file} of your own Drive to {body.to}", agent.UndoYes),
		ws("POST", "/user/drive/restore/{file...}", "Restore revision {body.revision} of file {file} in your own Drive", agent.UndoYes),
		ws("POST", "/user/drive/folders/{folder...}", "Make folder {folder} in your own Drive", agent.UndoYes),
		ws("PATCH", "/user/drive/folders/{folder...}", "Move folder {folder} of your own Drive to {body.to}", agent.UndoYes),
		ws("DELETE", "/user/drive/files/{file...}", "Move file {file} of your own Drive to Deleted files, where it can be restored", agent.UndoYes),
		ws("DELETE", "/user/drive/folders/{folder...}", "Move folder {folder} of your own Drive with every file in it to Deleted files, where it can be restored", agent.UndoYes),
		ws("POST", "/user/drive/bin/{id}/restore", "Put file {id} in Deleted files of your own Drive back", agent.UndoYes),
	}},
	{paths: []string{"/repos/{o}/{r}/pulls/{index}/merge"}, group: agent.GroupEveryday, words: []routeWords{
		ws("POST", "/repos/{o}/{r}/pulls/{index}/merge", "Merge {index} of {repo} ({body.Do})", agent.UndoNo),
		ws("DELETE", "/repos/{o}/{r}/pulls/{index}/merge", "Cancel the scheduled merge of {index} in {repo}", agent.UndoYes),
	}},
	{paths: []string{"/repos/{o}/{r}/issues...", "/repos/{o}/{r}/pulls...", "/repos/{o}/{r}/labels...", "/repos/{o}/{r}/milestones...", "/repos/{o}/{r}/projects...", "/orgs/{org}/labels...", "/orgs/{org}/projects...", "/user/projects..."}, group: agent.GroupEveryday, words: everydayWords},
	{paths: []string{"/repos/{o}/{r}/contents...", "/repos/{o}/{r}/diffpatch", "/repos/{o}/{r}/branches...", "/repos/{o}/{r}/deleted_branches...", "/repos/{o}/{r}/tags...", "/repos/{o}/{r}/releases...", "/repos/{o}/{r}/merge-upstream", "/repos/{o}/{r}/mirror-sync", "/repos/{o}/{r}/push_mirrors-sync"}, group: agent.GroupEveryday, words: []routeWords{
		ws("POST", "/repos/{o}/{r}/contents", "Change files in {repo} on {body.branch}: {body.message}", agent.UndoYes),
		ws("PUT", "/repos/{o}/{r}/contents/{file...}", "Change file {file} in {repo} on {body.branch}: {body.message}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/contents/{file...}", "Add file {file} to {repo} on {body.branch}: {body.message}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/contents/{file...}", "Delete file {file} from {repo} on {body.branch}: {body.message}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/diffpatch", "Apply a patch to {repo} on {body.branch}: {body.message}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/branches", "Create branch {body.new_branch_name} in {repo}", agent.UndoYes),
		ws("PUT", "/repos/{o}/{r}/branches/{branch...}", "Move branch {branch} of {repo} to {body.new_commit_id}", agent.UndoUnknown),
		ws("PATCH", "/repos/{o}/{r}/branches/{branch...}", "Rename branch {branch} of {repo} to {body.name}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/branches/{branch...}", "Delete branch {branch} of {repo}", agent.UndoYes),
		ws("POST", restoreBranchPath, "Restore deleted branch {id} of {repo} at the commit it had", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/tags", "Create tag {body.tag_name} in {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/tags/{tag...}", "Delete tag {tag} of {repo}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/releases", "Create release {body.tag_name} in {repo}", agent.UndoYes),
		ws("PATCH", "/repos/{o}/{r}/releases/{id}", "Change release {id} of {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/releases/{id}", "Delete release {id} of {repo}", agent.UndoNo),
		ws("DELETE", "/repos/{o}/{r}/releases/tags/{tag...}", "Delete the release of tag {tag} in {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/releases/{id}/assets", "Attach a file to release {id} of {repo}", agent.UndoYes),
		ws("PATCH", "/repos/{o}/{r}/releases/{id}/assets/{attachment}", "Rename file {attachment} of release {id} in {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/releases/{id}/assets/{attachment}", "Delete file {attachment} of release {id} in {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/merge-upstream", "Update {repo} from its upstream on {body.branch}", agent.UndoUnknown),
		ws("POST", "/repos/{o}/{r}/mirror-sync", "Sync mirror {repo} now", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/push_mirrors-sync", "Push {repo} to its push mirrors now", agent.UndoNo),
	}},
	{methods: []string{"POST"}, paths: []string{"/user/repos", "/org/{org}/repos", "/orgs/{org}/repos", "/orgs", "/repos/migrate", "/repos/{o}/{r}/forks", "/repos/{o}/{r}/generate"}, group: agent.GroupEveryday, words: []routeWords{
		ws("POST", "/user/repos", "Create repository {body.name} (private {body.private})", agent.UndoYes),
		ws("POST", "/org/{org}/repos", "Create repository {body.name} in {org} (private {body.private})", agent.UndoYes),
		ws("POST", "/orgs/{org}/repos", "Create repository {body.name} in {org} (private {body.private})", agent.UndoYes),
		ws("POST", "/orgs", "Create organization {body.username}", agent.UndoYes),
		ws("POST", "/repos/migrate", "Copy {body.clone_addr} into repository {body.repo_name}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/forks", "Fork {repo}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/generate", "Create repository {body.owner}/{body.name} from template {repo}", agent.UndoYes),
	}},
	{paths: []string{"/repos/{o}/{r}/subscription...", "/repos/{o}/{r}/notifications", "/notifications...", "/user/starred...", "/user/following..."}, group: agent.GroupEveryday, words: []routeWords{
		ws("PUT", "/repos/{o}/{r}/subscription", "Watch {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/subscription", "Stop watching {repo}", agent.UndoYes),
		ws("PUT", "/repos/{o}/{r}/subscription/options", "Change how you watch {repo} to {body.mode} (issues {body.issues}, pull requests {body.pull_requests}, releases {body.releases})", agent.UndoYes),
		ws("PUT", "/repos/{o}/{r}/notifications", "Mark your notifications of {repo} read", agent.UndoUnknown),
		ws("PUT", "/notifications", "Mark your notifications read", agent.UndoUnknown),
		ws("PATCH", "/notifications/threads/{id}", "Mark notification {id} read", agent.UndoYes),
		ws("PUT", "/user/starred/{o}/{r}", "Star {repo}", agent.UndoYes),
		ws("DELETE", "/user/starred/{o}/{r}", "Unstar {repo}", agent.UndoYes),
		ws("PUT", "/user/following/{user}", "Follow {user}", agent.UndoYes),
		ws("DELETE", "/user/following/{user}", "Unfollow {user}", agent.UndoYes),
	}},
}

// everydayWords are the issue, pull request, label, milestone and project routes', which share one row.
var everydayWords = func() []routeWords {
	words := []routeWords{
		ws("POST", "/repos/{o}/{r}/issues", "Open issue {body.title} in {repo}", agent.UndoYes),
		ws("PATCH", "/repos/{o}/{r}/issues/{index}", "Change {index} of {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/issues/{index}", "Delete {index} of {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/issues/{index}/comments", "Comment on {index} in {repo}", agent.UndoYes),
		ws("PATCH", "/repos/{o}/{r}/issues/{index}/comments/{id}", "Change comment {id} on {index} in {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/issues/{index}/comments/{id}", "Delete comment {id} on {index} in {repo}", agent.UndoNo),
		ws("PATCH", "/repos/{o}/{r}/issues/comments/{id}", "Change comment {id} in {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/issues/comments/{id}", "Delete comment {id} in {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/issues/comments/{id}/assets", "Attach a file to comment {id} in {repo}", agent.UndoYes),
		ws("PATCH", "/repos/{o}/{r}/issues/comments/{id}/assets/{attachment}", "Rename file {attachment} of comment {id} in {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/issues/comments/{id}/assets/{attachment}", "Delete file {attachment} of comment {id} in {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/issues/comments/{id}/reactions", "React {body.content} to comment {id} in {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/issues/comments/{id}/reactions", "Remove reaction {body.content} from comment {id} in {repo}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/issues/{index}/assets", "Attach a file to {index} in {repo}", agent.UndoYes),
		ws("PATCH", "/repos/{o}/{r}/issues/{index}/assets/{attachment}", "Rename file {attachment} of {index} in {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/issues/{index}/assets/{attachment}", "Delete file {attachment} of {index} in {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/issues/{index}/assignees", "Assign {body.assignees} to {index} in {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/issues/{index}/assignees", "Unassign {body.assignees} from {index} in {repo}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/issues/{index}/blocks", "Mark {index} in {repo} as blocking another issue", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/issues/{index}/blocks", "Remove a blocking link of {index} in {repo}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/issues/{index}/dependencies", "Make {index} in {repo} depend on another issue", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/issues/{index}/dependencies", "Remove a dependency of {index} in {repo}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/issues/{index}/deadline", "Set the due date of {index} in {repo} to {body.due_date}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/issues/{index}/time_estimate", "Set the time estimate of {index} in {repo} to {body.seconds} seconds", agent.UndoYes),
		ws("PUT", "/repos/{o}/{r}/issues/{index}/labels", "Set the labels of {index} in {repo} to {body.labels}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/issues/{index}/labels", "Add labels {body.labels} to {index} in {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/issues/{index}/labels", "Remove every label from {index} in {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/issues/{index}/labels/{id}", "Remove label {id} from {index} in {repo}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/issues/{index}/epic/single", "Make epic {index} in {repo} a single issue again: delete its untouched step issues, close the others and drop its board", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/issues/{index}/epic/board", "Move the board of epic {index} in {repo} to the repository's owner", agent.UndoNo),
		ws("PUT", "/repos/{o}/{r}/issues/{index}/epic/autopilot", "Switch auto pilot of epic {index} in {repo} on ({body.on}): with it on, each step's pull request merges as you once its checks are green", agent.UndoYes),
		ws("PUT", "/repos/{o}/{r}/issues/{index}/lock", "Lock the conversation of {index} in {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/issues/{index}/lock", "Unlock the conversation of {index} in {repo}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/issues/{index}/pin", "Pin {index} in {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/issues/{index}/pin", "Unpin {index} in {repo}", agent.UndoYes),
		ws("PATCH", "/repos/{o}/{r}/issues/{index}/pin/{position}", "Move pinned {index} in {repo} to place {position}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/issues/{index}/reactions", "React {body.content} to {index} in {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/issues/{index}/reactions", "Remove reaction {body.content} from {index} in {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/issues/{index}/stopwatch/delete", "Discard the stopwatch of {index} in {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/issues/{index}/stopwatch/start", "Start the stopwatch of {index} in {repo}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/issues/{index}/stopwatch/stop", "Stop the stopwatch of {index} in {repo}", agent.UndoYes),
		ws("PUT", "/repos/{o}/{r}/issues/{index}/subscriptions/{user}", "Subscribe {user} to {index} in {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/issues/{index}/subscriptions/{user}", "Unsubscribe {user} from {index} in {repo}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/issues/{index}/times", "Add {body.time} seconds of time spent to {index} in {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/issues/{index}/times", "Delete every time entry of {index} in {repo}", agent.UndoNo),
		ws("DELETE", "/repos/{o}/{r}/issues/{index}/times/{id}", "Delete time entry {id} of {index} in {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/pulls", "Open pull request {body.title} in {repo}: {body.head} into {body.base}", agent.UndoYes),
		ws("PATCH", "/repos/{o}/{r}/pulls/{index}", "Change {index} of {repo}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/pulls/{index}/update", "Update {index} of {repo} from its base", agent.UndoUnknown),
		ws("POST", "/repos/{o}/{r}/pulls/{index}/agent-review", "Ask Anorak's reviewer to review {index} of {repo} ({body.action}: review again, or yes to a pull request from a fork)", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/pulls/comments/{id}/resolve", "Resolve review conversation {id} in {repo}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/pulls/comments/{id}/unresolve", "Reopen review conversation {id} in {repo}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/pulls/comments/{id}/apply", "Apply the suggested change of review comment {id} in {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/pulls/{index}/comments/{id}/replies", "Reply to review comment {id} on {index} in {repo}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/pulls/{index}/requested_reviewers", "Ask {body.reviewers} to review {index} in {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/pulls/{index}/requested_reviewers", "Withdraw the review requests of {body.reviewers} on {index} in {repo}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/pulls/{index}/reviews", "Review {index} of {repo}: {body.event}", agent.UndoUnknown),
		ws("POST", "/repos/{o}/{r}/pulls/{index}/reviews/{id}", "Submit review {id} of {index} in {repo}: {body.event}", agent.UndoUnknown),
		ws("DELETE", "/repos/{o}/{r}/pulls/{index}/reviews/{id}", "Delete review {id} of {index} in {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/pulls/{index}/reviews/{id}/dismissals", "Dismiss review {id} of {index} in {repo}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/pulls/{index}/reviews/{id}/undismissals", "Restore review {id} of {index} in {repo}", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/labels", "Create label {body.name} in {repo}", agent.UndoYes),
		ws("PATCH", "/repos/{o}/{r}/labels/{id}", "Change label {id} of {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/labels/{id}", "Delete label {id} of {repo}", agent.UndoNo),
		ws("POST", "/repos/{o}/{r}/labels/templates/{name}", "Add the labels of template {name} to {repo} that it doesn't have yet", agent.UndoYes),
		ws("POST", "/repos/{o}/{r}/milestones", "Create milestone {body.title} in {repo}", agent.UndoYes),
		ws("PATCH", "/repos/{o}/{r}/milestones/{id}", "Change milestone {id} of {repo}", agent.UndoYes),
		ws("DELETE", "/repos/{o}/{r}/milestones/{id}", "Delete milestone {id} of {repo}", agent.UndoNo),
		ws("POST", "/orgs/{org}/labels", "Create label {body.name} in organization {org}", agent.UndoYes),
		ws("PATCH", "/orgs/{org}/labels/{id}", "Change label {id} of organization {org}", agent.UndoYes),
		ws("DELETE", "/orgs/{org}/labels/{id}", "Delete label {id} of organization {org}", agent.UndoNo),
		ws("POST", "/orgs/{org}/labels/templates/{name}", "Add the labels of template {name} to organization {org} that it doesn't have yet", agent.UndoYes),
	}
	for _, scope := range []struct{ prefix, of string }{{"/repos/{o}/{r}", "{repo}"}, {"/orgs/{org}", "organization {org}"}, {"/user", "your account"}} {
		p, of := scope.prefix+"/projects", scope.of
		words = append(words,
			ws("POST", p, "Create board {body.title} in "+of, agent.UndoYes),
			ws("PATCH", p+"/{id}", "Change board {id} of "+of, agent.UndoYes),
			ws("DELETE", p+"/{id}", "Delete board {id} of "+of, agent.UndoNo),
			ws("POST", p+"/{id}/columns", "Add column {body.title} to board {id} of "+of, agent.UndoYes),
			ws("POST", p+"/{id}/columns/move", "Reorder the columns of board {id} of "+of, agent.UndoYes),
			ws("PATCH", p+"/{id}/columns/{column}", "Change column {column} of board {id} of "+of, agent.UndoYes),
			ws("DELETE", p+"/{id}/columns/{column}", "Delete column {column} of board {id} of "+of, agent.UndoNo),
			ws("POST", p+"/{id}/columns/{column}/default", "Make column {column} the default of board {id} of "+of, agent.UndoYes),
			ws("POST", p+"/{id}/columns/{column}/issues/{issue}", "Add issue {issue} to column {column} of board {id} of "+of, agent.UndoYes),
			ws("DELETE", p+"/{id}/columns/{column}/issues/{issue}", "Remove issue {issue} from column {column} of board {id} of "+of, agent.UndoYes),
			ws("POST", p+"/{id}/issues/{issue}/move", "Move issue {issue} in board {id} of "+of, agent.UndoYes),
		)
	}
	return words
}()

// isAPIWrite is whether a method writes, before the table's reads sent as POST.
func isAPIWrite(method string) bool {
	return method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions
}

// apiPathSegments are the segments of a request's path below /api/v1, lower-cased. The escaped path is split as the
// router splits it, so an escaped slash stays inside its segment, and each segment is then unescaped; a decoded path
// is split as it is. ok is false for a path outside /api/v1 or one that doesn't unescape.
func apiPathSegments(path string, escaped bool) (segs []string, ok bool) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 2 || !strings.EqualFold(parts[0], "api") || !strings.EqualFold(parts[1], "v1") {
		return nil, false
	}
	segs = parts[2:]
	for i, p := range segs {
		if escaped {
			var err error
			if p, err = url.PathUnescape(p); err != nil {
				return nil, false
			}
		}
		segs[i] = strings.ToLower(p)
	}
	return segs, true
}

// agentPathReadings are the ways a request's path can be split: as the router reads it and, when it differs, its
// decoded path, so a write takes the stricter answer of the two whichever one serves it.
func agentPathReadings(req *http.Request) [][]string {
	var readings [][]string
	if segs, ok := apiPathSegments(req.URL.EscapedPath(), true); ok {
		readings = append(readings, segs)
	}
	if segs, ok := apiPathSegments(req.URL.Path, false); ok && (len(readings) == 0 || !slices.Equal(segs, readings[0])) {
		readings = append(readings, segs)
	}
	return readings
}

func routePathMatches(pattern string, segs []string, driver string) bool {
	pattern, below := strings.CutSuffix(pattern, "...")
	want := strings.Split(strings.Trim(pattern, "/"), "/")
	if len(segs) < len(want) || !below && len(segs) != len(want) {
		return false
	}
	for i, w := range want {
		switch {
		case w == "{driver}":
			if !strings.EqualFold(segs[i], driver) {
				return false
			}
		case strings.HasPrefix(w, "{"):
		case segs[i] != w:
			return false
		}
	}
	return true
}

// matchAgentRoute is the first row matching a write, or nil when none does. archives reports whether the request's
// body archives the repository; it is asked only for the row that needs it.
func matchAgentRoute(method string, segs []string, driver string, archives func() bool) *agentRoute {
	method = strings.ToUpper(method)
	for i := range agentRoutes {
		r := &agentRoutes[i]
		if len(r.methods) > 0 && !slices.Contains(r.methods, method) {
			continue
		}
		for _, p := range r.paths {
			if routePathMatches(p, segs, driver) && (!r.archives || archives()) {
				return r
			}
		}
	}
	return nil
}

// AgentRouteGroup is the group of an API write as the route table names it, and false when no row names it (the
// fallback, Delete and move), for the test of every route the router registers. Refused rows answer "refused" and
// reads sent as POST "read". The body is taken as not archiving.
func AgentRouteGroup(method, path string) (string, bool) {
	segs, ok := apiPathSegments(path, true)
	if !ok {
		return agent.GroupDelete, false
	}
	r := matchAgentRoute(method, segs, "", func() bool { return false })
	if r == nil {
		return agent.GroupDelete, false
	}
	return r.group, true
}

// maxArchiveBody is how much of a repository edit's body is read to find `archived`; a longer one counts as archiving.
const maxArchiveBody = 1024 * 1024

// bodyArchives reports whether a repository edit's body may archive or unarchive it: a JSON object with a key
// `archived` in any case, as Go's JSON decoding matches fields, or anything else, which the check can't read. The body
// stays readable for the handler.
func bodyArchives(req *http.Request) bool {
	if req.Body == nil || req.Body == http.NoBody {
		return false
	}
	buf, err := io.ReadAll(io.LimitReader(req.Body, maxArchiveBody+1))
	req.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(buf), req.Body), req.Body}
	if err != nil || len(buf) > maxArchiveBody {
		return true
	}
	if len(bytes.TrimSpace(buf)) == 0 {
		return false
	}
	var fields map[string]any
	if json.Unmarshal(buf, &fields) != nil || fields == nil {
		return true
	}
	for k := range fields {
		if strings.EqualFold(k, "archived") {
			return true
		}
	}
	return false
}
