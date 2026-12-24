# Upstream sync

`develop` is a fork of [go-gitea/gitea](https://github.com/go-gitea/gitea), based on release tag `v28.1.0`. This document is the process for merging newer upstream releases. Design context is in [docs/anorak/design.md](docs/anorak/design.md).

Last merged upstream tag: `v28.4.0`. Update this line in every upstream merge PR.

## Rules

1. Merge upstream **release tags** (`vX.Y.Z`) into `develop`. Do not track upstream `main`.
2. Never push anything from upstream to `origin`: not `main`, not upstream tags, not upstream branches.
3. Never run `git push --tags`, `--all` or `--mirror`. Push one named branch.
4. Merge the PR with a **merge commit**. Squash or rebase drops the upstream tag from `develop`'s history and the next merge re-conflicts every file.

## One-time setup (per clone)

A fresh clone has only `origin`. Check, then add Gitea as the remote `gitea` with pushing disabled. Never name it `upstream`: T3 Code and `gh` take a remote named `upstream` as the project's own repository, so `#123` links and lookups would go to Gitea's issues and pull requests.

```sh
git remote -v
git remote add gitea https://github.com/go-gitea/gitea.git
git config remote.gitea.tagOpt --no-tags
git config remote.gitea.pushurl DISABLE
```

If `git remote add` says `gitea` already exists, only run the two `git config` lines. A clone that still has a remote named `upstream`: `git remote rename upstream gitea`.

Check the safeguard:

```sh
git remote -v                          # gitea ... DISABLE (push), no remote named upstream
git config --get-regexp '^remote\.gitea\.'   # tagOpt --no-tags, pushurl DISABLE
git push --dry-run gitea HEAD:refs/heads/x   # must fail: 'DISABLE' is not a repository
git tag -l                             # must list no upstream tags
git ls-remote --tags origin            # must list no upstream tags
```

`remote.*.pushurl` is local git config, so every clone and every agent session must repeat this setup.

Upstream tags are fetched into `refs/upstream/`, not `refs/tags/`, so a stray `git push --tags` has nothing from upstream to send. `refs/upstream/*` is also not pushed by `git push origin <branch>`.

`.github/workflows/ci.yml` runs on pull requests, pushes to `develop` and manual dispatch. `.github/workflows/release.yml` runs on every pushed `v*` tag and publishes a release when the tag passes its checks (a release tag on `develop`, pushed by an admin, whose push CI passed; docs/anorak/releases.md). So a stray `git push --tags` of an upstream tag like `v1.26.0` would start it: keeping upstream tags out of `refs/tags/` is what keeps that from happening.

## Merge a release

Replace `vX.Y.Z` with the next upstream release (see `git ls-remote --tags gitea 'v*'`).

```sh
git fetch gitea --no-tags "refs/tags/vX.Y.Z:refs/upstream/vX.Y.Z"
git switch develop && git pull --ff-only origin develop
git switch -c upstream-merge/vX.Y.Z
git merge --no-ff -m "chore: merge upstream Gitea vX.Y.Z" refs/upstream/vX.Y.Z
```

If the merge stops on conflicts, resolve them with the policies below, then `git add` the files and `git commit`.

Then, in this order:

1. Update "Last merged upstream tag" above and re-derive the file tables below.
2. Run the checks in [After each merge](#after-each-merge).
3. Push only the branch: `git push -u origin upstream-merge/vX.Y.Z`.
4. Open a PR to `develop`. CI runs `release-build`, `lint-go`, `lint-go-windows-macos`, `test` and `test-integration` on it. Merge it with a merge commit.

## Conflict policy

- Anorak packages win: `services/anorak`, `models/anorak`, `modules/anorak`. They contain only Anorak files, so merges do not conflict there. If an upstream API change breaks them, fix the Anorak code. Do not patch upstream code to suit Anorak.
- Upstream files keep upstream behavior plus Anorak's wiring lines. On a conflict in a file listed below, take upstream's version and re-apply only the Anorak lines listed for that file.
- Do not add Anorak logic to upstream files. If a new wiring line is unavoidable, add it to the table in the same PR.
- `go.mod` or `go.sum` conflicts: take upstream's, then `make tidy`. Keep Anorak's `replace` of `github.com/cloudsoda/go-smb2` and `./third_party` in the `ignore` block: `third_party/go-smb2` is a copy Anorak carries (its README.md).

## Upstream files Anorak edits

Derived with `git diff` against `v28.1.0` on the branch for #15: 10 files, 96 insertions and 1 deletion.

| File | Anorak change |
| --- | --- |
| `models/user/user.go` | `NewGunterUser` added to the `userFuncs` list, and its name `gunter` to `reservedUsernames`. |
| `models/user/user_system.go` | `GunterUserID = -6` and `NewGunterUser()`. |
| `models/audit/action.go` | A block of `repository:anorak:*` audit actions at the end of the file, since `define` is private to the package, with the `system:anorak:*` ones such as the fleet repository's. |
| `options/locale/locale_en-US.json` | Strings for the pipelines settings page, the Triggers tab, the trigger event registry, the Agents unit, the agent host pages and the agents cron tasks, in one block; the runner container strings (`actions.runners.add_container*`, `actions.runners.container*`) after `actions.runners.delete_runner_notice`; `actions.workflow.self_only` after `actions.workflow.disabled`; `actions.runs.no_workflows.anorak_*` after `actions.runs.no_workflows.documentation`. Branding: `based_on` after `powered_by`, the `startpage.*` texts, and "Gitea" changed to "Anorak" in about 40 strings where it means this app. Gitea's issue boards, its "Projects", are named "Boards" in about 50 strings (issue 1385: `repo.projects*`, `repo.issues.*project*`, `repo.settings.projects_*`, `projects.*display_name`, `user.projects` and a few more), with "Unknown Board" in `templates/repo/issue/view_content/comments.tmpl`, the "read boards" error in `routers/web/repo/issue_new.go` and "Create Board" in `tests/e2e/utils.ts` and `tests/e2e/issue-project.test.ts`; "project" in any other sense stays. On a conflict, take upstream's line and re-apply the name. |
| `assets/logo.svg`, `assets/favicon.svg`, `public/assets/img/{logo,favicon}.{svg,png}`, `public/assets/img/{avatar_default,apple-touch-icon,loading}.png` | Anorak artwork. Keep ours. `web_src/js/modules/favicon-status.test.ts` checks the favicon's own viewBox and markup rather than Gitea's. |
| `README.md` | Anorak's own README. Keep ours. |
| `SECURITY.md` | Anorak's own security policy and contact. Keep ours. |
| `CONTRIBUTING.md` | Anorak's own contributing guide: how the public repository's pull requests are carried over, the CLA, `AGENTS.md`. Keep ours. |
| `.github/pull_request_template.md` | Anorak's own PR form with the CLA box. Keep ours. |
| `LICENSE` | The first line names GreyWolf Labs, before the Gitea and Gogs lines. |
| `CODE_OF_CONDUCT.md` | The Contributor Covenant with Anorak's contact. Keep ours. |
| `.github/ISSUE_TEMPLATE/config.yml`, `bug-report.yaml`, `feature-request.yaml` | Anorak's links, version and labels. Keep ours. |
| `.github/ISSUE_TEMPLATE/release.yaml`, `.github/FUNDING.yml`, `MAINTAINERS`, `DCO`, `docs/community-governance.md`, `docs/release-management.md`, `README.zh-cn.md`, `README.zh-tw.md` | Removed: Gitea's own release checklist, funding, maintainers, sign-off, governance and READMEs. On a conflict, keep them removed. |
| `Dockerfile`, `Dockerfile.rootless`, `.dockerignore`, `docker/` (all but `docker/agent-host/`), `.github/actions/docker-dryrun/`, the `Dockerfile.*` line in `.gitattributes` | Removed: Gitea's container images, which Anorak doesn't build or ship. On a conflict, keep them removed. |
| `tools/lint-go-all.go` | The header check accepts `GreyWolf Labs` for Anorak files instead of `The Anorak Authors`. |
| `docs/build-setup.md`, `docs/build-source.md`, `docs/development.md`, `docs/testing.md` | Clone and fork Anorak's public repository, its `main` and tags, CI in the development repository, help through issues; no local run of Gitea's `pull-db-tests.yml`. |
| `modules/setting/server.go`, `custom/conf/app.example.ini` | `APP_NAME` defaults to `Anorak`. |
| `modules/setting/ui.go`, `custom/conf/app.example.ini` | `[ui.meta]` author, description and keywords defaults. `DEFAULT_THEME` defaults to `gitea-dark`. |
| `tests/integration/markup_external_test.go` | The external render page's stylesheet is the default theme's, not `theme-gitea-auto.css`. |
| `modules/setting/security.go` | `loadPasswordRulesFrom`, the password rules moved out of `loadSecurityFrom`, and `LoadPasswordRules`, which `anorak check-new-user` uses without a config. |
| `templates/base/footer_content.tmpl` | "Powered by Anorak · based on Gitea". |
| `templates/base/head_navbar.tmpl` | Both Help links open Anorak's user docs (`AnorakUtils.DocsURL`) instead of docs.gitea.com. |
| `templates/repo/actions/no_workflows.tmpl` | A line after the documentation line pointing to the Pipelines page of Anorak's user docs, worded for a CI repository or a code repository. |
| `templates/home.tmpl`, `web_src/css/home.css` | Anorak's own start page: the wordmark (`public/assets/img/wordmark.svg`), sign-in and docs buttons, the task flow and four cards that link to the user docs. Keep ours; in `home.css` only the `.page-footer` rules are upstream's. |
| `templates/post-install.tmpl` | No offset for the teacup's handle around `loading.png`. |
| `templates/swagger/openapi-viewer.tmpl`, `templates/repo/empty.tmpl`, `templates/repo/settings/webhook/{discord,packagist,slack}.tmpl` | "Anorak" in the page title, one sentence and the webhook username placeholders. |
| `cmd/main.go` | `newAgentRunnerCommand()`, `newCheckNewUserCommand()` and `newDocsExtractCommand()` at the end of `subCmdStandalone`, since the agent runner needs no config file, the install's owner check runs as root before there is one and the Drive's text extraction child reads only its arguments. `app.Name` is `anorak`, with Anorak's usage and description, so `--version` says `anorak version …`. |
| `cmd/admin.go` | `newAgentsCommand()` and `newAdminDocsCommand()` in the admin command's `Commands`. |
| `cmd/admin_user_create.go`, `cmd/admin_user_create_test.go` | `--password-file` (a file, or standard input for `-`) and `--if-missing` for `admin user create`, which the install script uses. |
| `cmd/cmdtest/cmd_test.go` | `TestCliVersion`: the version output names `anorak`. |
| `services/cron/tasks_extended.go`, `routers/install/install.go` | The update checker is off by default (it asks Gitea's feed), in the installer's form too; `custom/conf/app.example.ini` says so. |
| `custom/conf/app.example.ini` | An `[anorak.docs]` section with `MAX_SOURCE_PAGES` and `MAX_SOURCES`, the outside sources of Drive search, before `[packages]`. |
| `services/cron/tasks.go`, `routers/web/admin/admin.go`, `routers/web/admin/admin_test.go` | `cron.TaskEnabled`; the admin dashboard shows a version an update check saved only while the checker is on. |
| `routers/init.go` | Import of `services/anorak` and `mustInitCtx(ctx, anorak_service.Init)`. Imports of `modules/anorak/agent` and `routers/api/anorak/runner`, and the runner API's `r.Mount(agent.RunnerAPIPrefix, ...)` in `NormalRoutes`, after `/api/internal`. |
| `routers/web/web.go` | Routes for the pipelines settings page, the Triggers tab, a trigger's Run form, the run list, the run page and its Approve, Re-run and Cancel. The agents live socket route, after the repo tags group, and the terminal socket's (`/agents/terminal`) after it. The saved work and Terminal (`/agents/shell`) pages, before the Triggers tab's group. The chat page's routes (`/{username}/{reponame}/agents`: create, and per task its state, events, git, attachments, messages and the other commands). The user settings' Agents page (`/agents`, its connections and the tool approvals post) and Memory page. `addAgentHostRoutes`, used for `/agents` in the admin group (with `/settings`, the agents switch and policy), the org settings group and the repo settings group (with the repo's `/host` picker and `/workspace` setting); their registration token and remove posts, the picker and the workspace setting are behind `shared_anorak.AgentsOn`, while the pages, forgetting a host and the settings stay open. `AllowAnorakPush` in `AuthMiddleware`, which adds `auth_service.AnorakPushToken`, `AnorakReadToken` and `AnorakTerminalToken` to the group, and passed only to `addOwnerRepoGitHTTPRouters`. `/add` (`shared_actions.RunnerAddPost`, site admins only) at the end of `addSettingsRunnersRoutes`, so every runners page has it. `/invite/{token}` (`auth.Invite`, and `auth.InvitePost` behind `crossOriginProtect`, which sign-out routes otherwise skip) after `/sign_up`, and `/invites`, `/invites/new` and `/invites/{id}/revoke` after `/new` in the admin `/users` group. The user settings `ci-repo-notice` route, which dismisses the CI repo notice. The Fleet page (`/fleet`, `admin.Fleet` and `admin.FleetPost`) after `/runners/bulk` in the admin `/actions` group, then its Apply (`/fleet/apply`), the Fleet editor's page and edit post (`/fleet/edit`, `admin.FleetEdit` and `admin.FleetEditPost`) and its propose post (`/fleet/propose`). The Drive tab's group (`/drive`, `/drive/-/search`, `/drive/*` and the writes under `/drive/-/`), before the saved work group. The Actions run's `/graph` (`repo.ActionRunGraph`) after `/workflow`. The Drive's WebDAV routes (`/-/drive`, `/-/drive/*`, and `OPTIONS`/`PROPFIND` on `/` and `/-`) before `addOwnerRepoGitHTTPRouters`. |
| `services/actions/commit_status.go` | An early return in `createCommitStatus` for runs of an Anorak CI repo (`IsScopedRun` and `IsPipelineRepo(WorkflowRepoID)`), which report one `anorak/<trigger name>` status instead of per-job ones. |
| `routers/web/repo/actions/view.go` | `GetRunFileByActionRun` checks: the workflow file link of an Anorak run's file opens it at its path in the CI repo, and `CanRerun` is false for one. |
| `services/actions/rerun.go` | An early error in `validateRerun` for an Anorak run's file, which is re-run from the Anorak run page, and for a non-`self-` workflow of a CI repo's own run. |
| `modules/actions/workflows.go`, `modules/actions/workflows_test.go` | `IsSelfWorkflow` and its test: a workflow whose file name starts with `self-` is the only kind a CI repo runs itself. |
| `services/actions/notifier_helper.go` | `keepSelfWorkflows` after both `DetectWorkflows` calls in `notify` when the repo is a CI repo. `DetectAndHandleSchedules` wraps `detectAndHandleSchedules`, which keeps only `self-` schedules of a CI repo and replaces its stored ones even when none are left; `ReconcileSchedules` does that for any repo, for marking and unmarking a CI repo. |
| `services/actions/schedule_tasks.go` | `startTask` skips a non-`self-` schedule of a CI repo. |
| `services/actions/workflow.go` | `DispatchActionWorkflow` refuses a non-`self-` workflow of a CI repo's own (`actions.workflow.self_only`). |
| `services/pull/merge.go` | `Merge` calls the new `MergeChecked`, which runs an optional check on the pull request under the merge's own lock, after loading it and before merging (Merge all, issue 1161). |
| `services/convert/convert.go`, `routers/web/repo/actions/actions.go` | `ListRepoWorkflows`, which leaves a CI repo's non-`self-` files out of the workflow API and the Actions tab. |
| `routers/web/repo/repo.go` | `prepareCreateRepoType` and two `finishCreateRepoType` calls in `CreatePost`, for the repo type picked on the create page. `SearchRepo` sets `AnorakCIRepo` for the dashboard list and repo switcher. |
| `services/context/repo.go` | Import of `models/anorak` and `IsAnorakPipelineRepo` in `repoAssignmentPrepareTemplateData`, so the header can hide the tab, then `HasVisibleAgentSaves` and `CanRunAgents` for the Saved work and Terminal tabs. |
| `templates/repo/header.tmpl` | The Drive tab after Code; Wiki stays in More, shown only where the Wiki unit is on, as new repos get none. The Triggers tab after Actions; Packages, Projects, Releases and Activity in a More dropdown. A "CI repository" label next to Template. |
| `templates/repo/icon.tmpl` | `octicon-workflow` for a CI repo, after the avatar and before mirror and fork. |
| `web_src/js/webcomponents/overflow-menu.ts` | `data-overflow-keep` items stay in the bar, and a dropdown's own entries aren't measured or rewritten as tabs (`ownItems`). |
| `web_src/css/base.css` | Styles for a dropdown inside `overflow-menu`: its entries aren't tabs, and `page-active` marks the page it holds. |
| `templates/repo/create.tmpl` | One include of `repo/pipelines/create_type` after Description. |
| `templates/repo/settings/navbar.tmpl` | Link to the pipelines settings page, and to the Agents settings page while agents are on. |
| `templates/admin/navbar.tmpl` | The Agents link (the agents switch, who uses agents and the instance's hosts), before Actions. The Fleet link after Runners in the Actions menu. |
| `templates/org/settings/navbar.tmpl` | The Agent hosts link while agents are on, before Actions. |
| `web_src/js/svg.ts` | `octicon-arrow-up` (the chat's send button) and `octicon-alert` (a check with warnings) in the icon registry. `octicon-workflow` (a CI repo in the repo pickers). |
| `web_src/js/components/DashboardRepoList.vue` | `octicon-workflow` for a CI repo, from `anorak_ci_repo`. |
| `web_src/js/components/ActionRunSummaryView.vue` | The Summary draws `ActionRunPipelineGraph` (the run's pipeline or workflow file with its trace, from the run's `/graph`), falling back to `WorkflowGraph` when it can't draw the run. |
| `web_src/js/features/repo-switcher.ts` | `octicon-workflow` for a CI repo, from `anorak_ci_repo`. |
| `web_src/js/index.ts` | Import and init of `initRepoPipelineTriggerForm`, `initRepoPipelineRunView` and `initRepoAgentTerminal`. |
| `package.json`, `pnpm-lock.yaml` | `@xterm/xterm` and `@xterm/addon-fit`, for the terminal page. |
| `Makefile` | The `release-anorak` target, which builds the release assets (docs/anorak/releases.md). |
| `Makefile`, `.golangci.yml` | `security-check` also looks up the base version of the go-smb2 copy in `third_party/go-smb2` by name, since govulncheck can't tell a module replaced by a folder; the formatters skip `third_party/`. |
| `Makefile`, `modules/setting/testenv.go`, `.gitignore`, `.air.toml`, `contrib/development/vscode/tasks.json`, `docs/build-source.md` | The built binary is `anorak` (`anorak.exe` on Windows): `EXECUTABLE` and `generate-manpage` in the Makefile, the tests' `AppPath`, the ignore lines (keeping `/gitea`), air's and VS Code's build and run, and the commands in the build docs. `clean` and the source tarball also drop a `gitea` binary left from before the rename. |
| `tests/gitea-repositories-meta/*/*.git/hooks/*.d/gitea` | The fixture repos' hooks run `$GITEA_ROOT/anorak`. Fixture repos added by an upstream merge need the same change. |
| `Makefile`, `tools/test-e2e.sh`, `.gitignore` | The `anorak-e2e-host` target, a prerequisite of `test-e2e` on Linux, which passes its path as `ANORAK_E2E_TERMINAL_HOST`; `test-e2e.sh` then adds `[anorak.agents] ENABLED = true` to the server's config. The binary is ignored. |
| `docs/testing.md` | `ANORAK_E2E_TERMINAL_REQUIRED` and the terminal test's host, under end-to-end tests; the end-to-end tests CI runs, under continuous integration. |
| `models/repo/repo.go`, `models/repo/repo_location.go`, `modules/git/gitrepo/dbrepo.go` | `*.agents` in the reserved repo name patterns, second, so `IsValidSSHAccessRepoName` skips the first two and repos named so before keep their SSH access. `AgentsStorageRepo()` and the `<owner>/<name>.agents.git` path helpers for the hidden agents store. |
| `modules/repository/create.go` | Import of `modules/anorak/journal`; `UpdateRepoSize` adds the repo's own agents store to the git size. |
| `services/migrations/dump.go` | In `DumpRepository`, `NoLocal: true` on the code repo's mirror clone, and `dropAgentConversations` on it before the commit graph, so a per-repo export carries no conversations. |
| `routers/private/internal.go` | The terminal relay's internal routes, `/anorak/terminal/open` and `/anorak/terminal/stream/{attachment}`, after `/actions/generate_actions_runner_token`. |
| `AGENTS.md` | Lines on running Go tests as root, CI on the self-hosted runners only, Anorak's copyright header for new `.go` files, and keeping the user docs in `docs/site` current. |
| `renovate.json5` | Package rules holding `@astrojs/compiler-rs` and `@astrojs/compiler-binding` at 0.5.2 and `pagefind` at 1.5.2 for the docs site, as their next versions need AVX. |
| `eslint.json.config.ts` | `docs/site/dist` and `docs/site/.astro`, the docs site's build output, in the global ignores. |
| `models/unit/unit.go` | `TypeAgents = 101` with `UnitAgents`, in `AllRepoUnitTypes` and `Units`. The value is set apart from upstream's sequence; check that upstream has not used 101. |
| `services/context/context.go` | `RepoUnitTypeAgents` in the template constants. `AnorakUtils` in the template context. |
| `services/repository/repository.go` | `AnorakCIRepo` on `WebSearchRepository`. |
| `services/forms/repo_form.go` | `EnableAgents` in `RepoSettingForm`. |
| `routers/web/repo/setting/setting.go` | Import of `models/anorak`. Adding or removing the Agents unit in `handleSettingsPostAdvanced`, after Packages, only while agents are on and the form showed the checkbox (`agents_shown`); `AgentsOn` for the template in `SettingsCtxData`. |
| `templates/repo/settings/options.tmpl` | The Agents checkbox after Packages, with the hidden `agents_shown`, shown while agents are on (`AgentsOn`) and the repo is not a mirror. |
| `services/repository/delete.go` | Import of `models/anorak` and `DeleteAgentRowsByRepo` in `DeleteRepositoryDirectly`, before the issue index. After the wiki, the agents store is removed when it is the repo's own (checked before the code repo goes), with a notice on failure. `DeleteRepositoryDirectly` takes `lockAgentMigration` before the agent lock, so a journal migration never fills a store being removed. |
| `services/repository/transfer.go` | Import of `models/anorak`. `AcceptTransferOwnership` and `StartRepositoryTransfer` take `anorak_model.LockAgentRepoForFence` before their transaction and release it after, before the notifier. `transferOwnership` calls `MoveAgentRowsToOwner` inside the transaction, which also marks active tasks to stop. `ChangeRepositoryName` also takes `AgentRepoLockKey` (through `lockAgentRepo`) and checks the saved repo hasn't moved. `changeRepositoryName` moves the repo's own agents store first, saves `name` and `lower_name` with the redirect, and moves the store, code repo and wiki back if any step fails; `transferOwnership` moves it after the wiki, with `agentsRenamed` in its rollback. Both refuse a destination a repo or anything on disk holds (`agentsStoreToMove`). `AcceptTransferOwnership`, `StartRepositoryTransfer` and `ChangeRepositoryName` take `lockAgentMigration` before the agent lock and release it with it. |
| `routers/private/hook_pre_receive.go` | Import of `modules/anorak/agent`, and a first case in `HookPreReceive` that refuses every push to `refs/anorak/*`. The call to `preReceiveAgentPush` before the ref loop, for a push made with an agent push token. |
| `routers/web/repo/githttp.go` | Import of `modules/anorak/agent`. In `httpBase`, a `<name>.agents` that no repo has naming the repo's agents store (`isAgents`), before the redirect lookup; a 404 for a store while agents are off to a visitor the sign-in rules let through; the archived and mirror push refusals skipped for a store, which refuses pushes itself after the agents-off 404; no anonymous pull of a store for a signed-in request, so its token's scope is checked; the `agentsStoreGitAccess` and `agentGitAccess` calls after upstream's `IsBeingCreated` refusal, before the `!repoExist` block; and `agent.PushAttemptEnv` added to a push's environment. `serviceHandler.isAgents` and its case in `getStorageRepo`. `serviceRPC` and `GetInfoRefs` run git through `serviceHandler.runGit` (in `agents_git.go`), `GetInfoRefs` collecting the refs in a buffer. |
| `modules/private/hook.go` | `AnorakAttempt` at the end of `HookOptions`. |
| `services/user/user.go` | Imports of `models/anorak` and `modules/globallock`. `RenameUser` holds `anorak_model.AgentOwnerLockKey` from before its transaction until it returns, so git starting in an agents store by path never sees another owner's directory there. `deleteUserUnlinkedAttachments` skips a file `repo_model.AttachmentHeld` says an agent task holds. `DeleteUser` holds the person's `HostScopeLockKey` (level `person`) from before its transaction, so no host on the server is made for them meanwhile. |
| `models/repo/attachment.go`, `models/repo/release.go`, `models/issues/issue_update.go`, `routers/web/repo/attachment.go` | `AttachmentHeld`, a hook `models/anorak` sets to whether an agent task's message sent an attachment, before `GetUnlinkedAttachmentsByUserID`; `AddReleaseAttachments` (right after upstream's linked check) and `validateAttachmentForIssue` refuse such a file, and `DeletePendingAttachment` answers 403 for it after upstream's `canDelete`, 500 when the lookup fails. |
| `cmd/hook.go` | Import of `modules/anorak/agent`, and `AnorakAttempt` read from `agent.PushAttemptEnv` in `runHookPreReceive`'s options. |
| `modules/git/repo.go` | `CloneRepoOptions.NoLocal` (`--no-local`), and `PushOptions.Prune`, `Refspecs` and `Config` in `Push`. |
| `services/repository/fork.go` | `NoLocal: true` in the fork's clone options. |
| `services/mirror/mirror_push.go` | Import of `modules/anorak/journal`, and `journal.MirrorPushOptions` instead of the `Mirror: true` push options. |
| `routers/web/repo/setting/setting.go`, `routers/api/v1/repo/repo.go` | Archive and unarchive call `repo_service.SetArchiveRepoState` instead of `repo_model.SetArchiveRepoState`, so archiving marks active agent tasks to stop in the same transaction. |
| `routers/api/v1/api.go` | The `/agents` (host assignment and repository hosts) and `/agents/tasks` route groups in the repo group, before `/branches`. The `/agents/hosts` group in the `/orgs/{org}` group, after `/rename`, and in the `/admin` group, before `/actions`, each with `shared.AgentsOn`; in the `/admin` group also `/agents/containers` (people's containers), before the second `/agents/hosts` group. `auth.AnorakAPIToken` in `buildAuthGroup` before `Basic`, and in `apiAuth` the `anorak_service.CheckAgentAPIAccess` call (with the request's method and path, for the fleet guard) for a request it authenticated. `POST /containers` (`admin.AddRunnerContainer`) in the admin `/actions/runners` group, after `/registration-token`. `GET /fleet` (`admin.GetFleet`) and `POST /fleet/apply` (`admin.ApplyFleet`) in the admin `/actions` group, after `/jobs`. The `/agents` group (profiles and lists) in the `/user` group, before `/blocks`, with `rejectPublicOnly`, `shared.AgentsOn` and `user.MayConnectAgents`. |
| `routers/web/shared/actions/runners.go`, `routers/api/v1/shared/runners.go`, `templates/shared/actions/runner_list.tmpl`, `templates/shared/actions/runner_edit.tmpl` | Runner containers (`services/anorak/runners`): deletes, single, bulk and by API, go through `anorak_runners.Delete`, which takes a runner container apart (in bulk before the transaction, rows deleted only where it succeeded); `RunnerAddPost` and the list's Add runner button, both for site admins on every runners page; the list's container label, and for site admins its "fleet: <template>" label on runner fleet rows (`anorak_model.FleetRunnerIDs`), which links to the Fleet page; the edit page's unit state and delete note; the list's "How to start a runner" link opens the Runners section of Anorak's user docs. |
| `models/actions/runner.go`, `models/actions/task_list.go`, `services/actions/clear_tasks.go`, `routers/api/actions/runner/interceptor.go` | Anorak's own runner (`runner_builtin.go`, issue 400). `EditableInContext` returns false for it, so every runner page and REST route gives 404. `CanMatchLabels` matches it only to `runs-on: anorak`, and refuses the reserved `anorak` label for every other runner. `FindRunnerOptions.WithBuiltin` leaves it out of every list unless asked for. `DeleteRunner` refuses it. `FindTaskOptions.NotBuiltin` makes `stopTasksByStatuses` skip its tasks. The runner API interceptor refuses its UUID. |
| `routers/api/actions/runner/runner.go`, `modules/setting/actions.go` | Register and Declare refuse the `anorak` label and, under the fleet labels' lock, labels the runner fleet holds (`anorak_model.CheckFleetLabels`); Declare lets a fleet slot's runner declare exactly its slot's labels (`CheckRunnerFleetLabels`). `[actions]` workflow dirs can't be or hold Anorak's `nodes/` or `runners/`. |
| `models/actions/task.go`, `modules/actions/jobparser/anorak.go` | For Anorak's own runner. `UpdateTaskByState` wraps `updateTaskByState`, which takes an in-transaction hook that `SettleTask` (`task_settle.go`) uses to store outputs with the final state. Its final task write and `StopTask`'s task write go through `updateTaskIfStatus`, conditional on the status each read, and `StopTask` writes the task before the job, so a stop and a runner's final report never both win. `jobparser/anorak.go` is Anorak's own file: `Job.StrategyAndMatrix`. `claimJobForRunner` re-reads its runner's row in its transaction (`runnerEnabledForWrite`, a row lock on MySQL and PostgreSQL) and claims nothing for a disabled or deleted runner, so the runner fleet can retire a runner without a claim slipping past. In the same transaction it asks `ClaimRule`, which Anorak's runner fleet sets, whether the runner may take the job, and lets it keep the task's policy. |
| `models/secret/secret.go`, `models/secret/secret_test.go`, `services/actions/task.go`, `routers/web/repo/actions/view.go`, `routers/web/repo/actions/actions.go` | The runner fleet's job rules. `GetSecretsOfTask` takes an `allowed` filter on store secret names, applied before caller mappings; `buildRunnerTask` passes the claimed task's `anorak_model.TaskPolicy`. `describePendingJobDetail` and the run list's `RunErrors` show `fleetWaitingReasonOf` (`anorak.go`) when the matching runners are fleet runners whose template refuses the job. |
| `routers/web/auth/auth.go` | `checkNewPassword` (the password checks) and `renderCreateUserError` (the `CreateUser` error messages), moved out of `SignUpPost` and `createUserInContext` unchanged, so the invite page (`anorak_invite.go`) uses them too. |
| `modules/web/routing/logger.go`, `services/context/access_log.go` | Request URIs go through `httplib.RedactURI`, which hides an invite link's token; the access log gets a copy of the request with its path and Referer redacted. |
| `templates/admin/user/list.tmpl` | An Invite links button beside Create User Account. |
| `modules/session/virtual.go` | `VirtualSession` is registered with `RegisterFn`, which records the newest provider, and `Exists` asks it whether a session ID still exists, for the agents live socket. `VirtualStore` also wraps every stored session but memory's: `Release` saves only the keys the request changed, into the session as it is by then, and never brings back a session removed meanwhile; the provider locks by session ID instead of all sessions at once. |
| `modules/session/db.go`, `modules/session/redis.go`, `models/auth/session.go` | `Touch` and `TouchSession`, which push out a session's expiry without writing its data, for a request that changed nothing. Redis saves with `XX`, so another process's sign-out isn't undone. |
| `services/pubsub/broker.go`, `services/pubsub/memory.go`, `services/pubsub/redis.go`, their tests | `SubscribeStrict` on `Broker` and both backends: a strict subscriber is closed instead of dropping a message, through `removeLocked`; the Redis `subscribe` serves both, after upstream's SUBSCRIBE acknowledgement wait, and returns its error, which `SubscribeStrict` passes on. The memory backend keeps subscribers as `memorySub` with a close guard. |
| `templates/swagger/v1-swagger.generated.json`, `templates/swagger/v1-openapi3.generated.json` | Generated from the agents API's annotations; regenerate with `make generate-swagger` after a merge. |
| `services/user/delete.go` | Import of `models/anorak`. `anorak_model.FenceAgentUser`, `DeleteAgentHosts` for the user's retired personal hosts and `RetireAgentHostsInTx` for their host on the server before `DeleteBeans`, and the user's `AgentConnection`, `AgentRunnerToken`, `AgentHostUser` and `AgentProfile` rows in its list. |
| `services/org/org.go` | Imports of `models/anorak` and `xorm.io/builder`. In `deleteOrganization`, the org's `AgentRunnerToken` rows in `DeleteBeans`, then `DeleteAgentHosts` for its hosts. |
| `modules/setting/setting.go`, `modules/storage/storage.go` | The docs and artifacts store: `loadAnorakDocsFrom` after `loadAnorakAgentsFrom`; the `AnorakDocs` storage, and `initAnorakDocs` last in `Init`. |
| `services/repository/delete.go`, `services/repository/delete_test.go`, `services/repository/transfer.go` | `DeleteDocRowsByRepo` after `DeletePipelineRowsByRepo` in `DeleteRepositoryDirectly`, and `RemoveDocBlobsByRepo` after the agent memory note, before the archives. `MoveDocRowsToOwner` after `MovePipelineRowsToOwner` in `transferOwnership`. The delete test's doc rows and blobs. |
| `cmd/dump.go` | `--skip-anorak-docs`; `setting.AnorakDocs.Storage.Path` in the data folder's excludes; `setting.AnorakDocs.IndexerPath` in `--skip-index`'s; `storage.AnorakDocs`, without its `tmp/`, into `data/anorak_docs` after the packages. |
| `cmd/migrate_storage.go` | `anorak-docs` in the `--type` usage and in `migratedMethods`, with `migrateAnorakDocs`. |
| `services/doctor/storage.go` | `commonStorageCheckOptions.deleteFile`, used instead of `storer.Delete` when set. `checkStorageOptions.AnorakDocs` and its check (`anorakDocsCheckOptions`) after attachments, before LFS, and the `storage-anorak-docs` check. |

The go/no-go comment also listed `modelmigration/migrations.go`, which #14 restored to upstream's version. `AGENTS.md` was not on that list.

Files Anorak added outside the Anorak packages. Upstream cannot conflict with an add unless it creates the same path, but check these:

| File | Note |
| --- | --- |
| `cmd/admin_docs.go`, `cmd/admin_docs_test.go` | `anorak admin docs convert-wikis`: copies wikis into their repos' Drives. |
| `cmd/admin_agents.go` | `anorak admin agents owner`: the instance's owner and who uses agents; `enable` and `disable`: the agents switch; `builtin-host`: records the built-in agent host. |
| `build/anorak-release.go`, `build/release/` | Builds and checks the release assets. |
| `tools/release-smoke.sh`, `tools/release-check.sh`, `tools/release-publish.sh`, `.github/actions/release-smoke/action.yml` | Tries release binaries out, gates a release tag, publishes a release. |
| `tools/install.sh`, `tools/deploy-test.sh`, `tools/deploy-node.sh` | The install script and the test node's deploys (docs/anorak/install.md). |
| `.github/workflows/ci.yml` | Anorak's CI. Keep. |
| `.github/workflows/release.yml`, `actions-cleanup.yml`, `container-check.yml`, `real-cli-check.yml`, `shared-login-check.yml` | Anorak's release, runner cleanup and manual check workflows. Keep. |
| `services/websocket/agent_events.go`, `agent_connections_publisher.go`, `agent_tasks_publisher.go` | The `agent-connections` and `agent-tasks` user events, published with upstream's `publishUserEvent` and `makeEventMessage`; `EventTypeFor` and `IsLogoutFor` read a broker payload for one session, for the agents live socket (`routers/web/repo/agents_socket.go`) and tests. |
| `docs/anorak/design.md`, `UPSTREAM.md` | Anorak docs. |
| `routers/web/repo/pipelines.go`, `routers/web/repo/pipelines_test.go` | Triggers tab handlers and their unit tests. |
| `routers/web/repo/pipelines_create.go` | Makes a repo created as a CI repository one. |
| `routers/web/repo/pipelines_run.go` | The Run form of a trigger. |
| `routers/web/repo/pipelines_runs.go`, `routers/web/repo/pipelines_runview.go` | The run list, and the run page with its Approve, Re-run and Cancel. |
| `routers/web/repo/setting/pipelines.go` | Settings page handler. |
| `templates/repo/pipelines/*.tmpl` | Triggers tab templates, and `create_type.tmpl` for the create page's repo type. |
| `templates/repo/settings/pipelines.tmpl` | Settings page template. |
| `services/repository/agents_store.go`, `services/repository/agents_store_test.go` | Whether a repo owns its agents store, and whether a rename or transfer may move it. |
| `services/migrations/anorak_dump.go`, `services/migrations/anorak_dump_test.go` | Rebuilds a per-repo export's clone without an Anorak repo's conversations. |
| `web_src/js/features/repo-pipelines.ts` | Adds and removes rows and events in the trigger form. |
| `tests/integration/repo_settings_pipelines_test.go` | Integration test for the settings page. |
| `tests/integration/repo_pipelines_test.go` | Integration test for the Triggers tab. |
| `tests/integration/repo_settings_agents_test.go` | Integration test for the Agents unit toggle. |
| `services/repository/archive.go` | `SetArchiveRepoState`, the one archive path for the web and the API, which also marks the repo's active agent tasks to stop. |
| `tests/integration/anorak_task_branch_test.go` | Integration test that approving a plan creates the task branch through the hooks, and the create-only push never moves an existing branch. |
| `routers/api/v1/repo/agents.go`, `routers/api/v1/swagger/anorak_agents.go`, `modules/structs/anorak_agents.go` | The agents API, its swagger responses and its structs. |
| `tests/integration/api_anorak_agents_test.go` | Integration test of the agents API. |
| `routers/web/repo/agents_live.go` | The agents live socket. |
| `tests/integration/anorak_agents_live_test.go` | Integration test of the agents live socket. |
| `tests/integration/anorak_journal_test.go` | Integration test that conversations cannot be pushed and stay out of forks and push mirrors. |
| `routers/api/packages/container/anorak_fleet.go` | Writes the runner fleet's built images through the registry's own blob and manifest code (`FleetImages` in `services/anorak`, set in `init`), issue 533. Uses the package's private `saveAsPackageBlob`, `processOciImageManifest` and `containerGlobalLockKey`: a merge that renames them breaks only this file. |
| `routers/api/anorak/runner/runner.go` | The agent runner API. |
| `routers/api/v1/user/anorak_agent_runners.go` | The owner's agent runner and registration token routes. |
| `tests/integration/api_anorak_agent_runners_test.go` | Integration test of runner registration and authentication. |
| `services/auth/anorak_push_token.go`, `services/auth/anorak_read_token.go`, `services/auth/anorak_api_token.go` | The auth methods for agent push and read tokens, on git and on the API. |
| `routers/web/repo/agents_git.go` | The limits of agent push, read and terminal tokens on git HTTP requests. |
| `routers/private/hook_pre_receive_agents.go` | The pre-receive check of a push made with an agent push token. |
| `tests/integration/anorak_agent_push_test.go` | Integration test of pushes with agent push tokens. |
| `tests/integration/anorak_agent_read_token_test.go` | Integration test of fetches with agent read tokens. |
| `cmd/agent_runner.go`, `cmd/agent_runner_test.go` | The `agent-runner` command and its test; the runner itself is in `modules/anorak/runner`. |
| `modules/structs/anorak_runners.go`, `routers/api/v1/admin/anorak_runners.go`, `tests/integration/anorak_runner_container_test.go` | Runner containers: the API's add option and handler, and their integration test; the rest is in `services/anorak/runners`. |
| `routers/api/v1/admin/anorak_fleet.go`, `routers/api/v1/swagger/anorak_fleet.go`, `tests/integration/api_anorak_fleet_test.go` | The runner fleet's admin API (status and apply), its swagger responses and its integration test; its structs are in `modules/structs/anorak_runners.go`. |
| `cmd/check_new_user.go`, `cmd/check_new_user_test.go` | `anorak check-new-user`, the install's check of the owner account, and its test. |
| `models/user/anorak_username.go`, `models/user/anorak_username_test.go` | `SuggestUsername` and `CheckNewUsername`, and their tests. |
| `tests/integration/anorak_agent_runner_test.go` | Integration test of the agent runner against the server, with a scripted engine. |
| `services/doctor/storage_anorak_docs.go`, `services/doctor/storage_anorak_docs_test.go` | The doctor's check for doc blobs no revision records. |
| `modules/setting/anorak_docs.go`, `modules/setting/anorak_docs_test.go` | The `[anorak.docs]` settings and the `[storage.anorak_docs]` storage. |
| `cmd/anorak_docs_extract.go` | The hidden `docs-extract` command, the child process that reads a Drive file's text; the extractors are in `modules/anorak/docs/text`. |
| `modules/indexer/docs/` | The Drive search index: its interface, bleve backend and snippets. |

Also deleted: the 18 files that were in `.github/workflows/` at `v28.1.0` (see [Workflow policy](#workflow-policy)).

### Re-derive these tables

Set `BASE` to the last merged tag, then run from `develop`. After a merge PR, `BASE` is the tag just merged.

```sh
BASE=refs/upstream/v28.4.0
EXCL=(':(exclude)services/anorak' ':(exclude)models/anorak' ':(exclude)modules/anorak')
git diff --no-renames --name-status --diff-filter=M $BASE HEAD -- . "${EXCL[@]}"   # upstream files edited
git diff --no-renames --name-status --diff-filter=A $BASE HEAD -- . "${EXCL[@]}"   # files added outside Anorak packages
git diff --no-renames --name-only   --diff-filter=D $BASE HEAD | grep -v '^.github/workflows/'   # must print nothing
git diff --stat $BASE HEAD -- <files from the first command>
```

Reconcile any difference with the tables, and describe new wiring lines in the table.

## Workflow policy

Upstream's `.github/workflows/*` are deleted on `develop`. Anorak's own workflows are `actions-cleanup.yml`, `ci.yml`, `container-check.yml`, `real-cli-check.yml`, `release.yml` and `shared-login-check.yml`, and no other workflow should exist. Every job runs on `pmox-runner`.

- Any upstream change to a workflow Anorak deleted is a modify/delete conflict (`DU` in `git status`). Dry-running `v28.2.0` against `develop` produced three: `giteabot.yml`, `release-nightly-snapcraft.yml`, `release-tag-version.yml`. Delete them:

  ```sh
  git diff --name-only --diff-filter=U -- .github/workflows | xargs git rm -q
  ```

- A workflow that upstream adds is not a conflict, because `develop` has no such file. It lands silently. After every merge:

  ```sh
  ls .github/workflows        # must print only Anorak's six
  ```

  `git rm` anything else. `v28.4.0` added `merge-group.yml` (`runs-on: ubuntu-latest`) this way.
- If upstream ever adds `.github/workflows/ci.yml`, that is an add/add conflict. Keep Anorak's.
- `ci.yml` uses the composite action `./.github/actions/node-setup`, which is upstream's. Confirm it still exists after a merge.

## Migration policy

Anorak adds no entries to `modelmigration/migrations.go`. Its tables are registered with `db.RegisterModel` and created by table sync (see "Schema changes" in the design doc).

After every merge, check for ID collisions:

```sh
grep -o 'newMigration([0-9]*' modelmigration/migrations.go | sort | uniq -d   # must print nothing
git status --short modelmigration                                             # no unmerged (UU, AA) files
```

Since #14, `modelmigration/migrations.go` and `modelmigration/v29/` have no Anorak entries, so an upstream migration numbered 358 no longer collides with one of Anorak's.

## After each merge

Run from the merge branch. CI runs the same checks on the PR (`release-build`, `lint-go`, `lint-go-windows-macos`, `test`, `test-integration` in `.github/workflows/ci.yml`).

```sh
make deps-frontend
TAGS="bindata" make build                      # CI job: release-build builds the same binary
make deps-backend
CI=1 TAGS="bindata" make generate-go lint-go   # CI jobs: lint-go, lint-go-windows-macos
GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 golangci-lint run --build-tags=darwin,bindata   # CI job: lint-go-windows-macos
go test -tags 'sqlite sqlite_unlock_notify' ./services/anorak/... ./models/anorak/... ./modules/anorak/...   # CI job: test
```

- Go tests refuse to run as root. If you are root, follow the test instructions in [AGENTS.md](AGENTS.md).
- CI runs only the integration tests `TestAnorakPushStatus`, `TestAnorakRunStages` and `TestAnorakManualRun`. Run the others with `make test-integration#TestRepoSettingsPipelines` and `make test-integration#TestRepoPipelines` (see `make help`).
- Run `make fmt` if you edited any `.go` file while resolving conflicts.
- After merging a new Gitea major, check that the docs site's `https://docs.gitea.com/<major>/` links (`docs/site/src/content/docs`) still answer, then move them and the pages' "Gitea <major>" to the new major.

## Open items

Not verified in this repo. Resolve and remove from this list.

- Origin's GitHub settings: whether tag rulesets block pushes of upstream tags, and whether merge commits are allowed on PRs to `develop`. The process above depends on both.
- Whether the full `make test-backend` suite passes on `develop`. CI only runs the Anorak packages, so nothing checks upstream's tests after a merge.
- Whether upstream publishes pre-release tags that must be skipped. This document says to merge `vX.Y.Z` releases only.
