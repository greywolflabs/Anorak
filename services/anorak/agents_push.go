// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
)

// pushTokenSecrets is how many of a task's newest attempts have their push tokens registered with its sanitizer. An
// older attempt's lease ended long ago, so nothing it sends is taken any more.
const pushTokenSecrets = 64

var errPushRefused = agentErr(http.StatusForbidden, "push_refused", "an agent push token works only for its task's repository while its attempt holds the lease")

// agentTaskSecrets are the exact secrets a task injects, registered with its sanitizer: its newest attempts' push
// tokens. The anorak_push_token rule redacts every other one.
var agentTaskSecrets = func(ctx context.Context, task *anorak_model.AgentTask) ([]string, error) {
	ids, err := anorak_model.RecentAgentAttemptIDs(ctx, task.ID, pushTokenSecrets)
	secrets := make([]string, 0, len(ids))
	for _, id := range ids {
		secrets = append(secrets, anorak_model.AgentPushToken(id), anorak_model.AgentReadToken(id))
	}
	return secrets, err
}

// CheckAgentGitAccess is the check of every git request made with an attempt's push token, and of the pre-receive
// hook on its pushes: the repo is the task's and eligible, the attempt holds the lease, the doer is still the task's
// driver and can still run agents there, and a push comes from a build attempt. It returns the task.
func CheckAgentGitAccess(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, attemptID string, push bool) (*anorak_model.AgentTask, error) {
	task, _, err := CheckAgentGitAccessBranch(ctx, repo, doer, attemptID, push)
	return task, err
}

// CheckAgentGitAccessBranch is CheckAgentGitAccess for the task's repo or one of its linked CI repos, and answers the
// one branch a push may update there: the task's branch, or its branch in that CI repo, which the driver can still
// write to while the repo stays linked. Every check of the task runs against the task's own repo.
func CheckAgentGitAccessBranch(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, attemptID string, push bool) (*anorak_model.AgentTask, string, error) {
	attempt, has, err := anorak_model.GetAgentAttempt(ctx, attemptID)
	if err != nil {
		return nil, "", err
	}
	if !has || repo == nil || doer == nil {
		return nil, "", errPushRefused
	}
	taskRepo := repo
	if attempt.RepoID != repo.ID {
		if taskRepo, err = repo_model.GetRepositoryByID(ctx, attempt.RepoID); repo_model.IsErrRepoNotExist(err) {
			return nil, "", errPushRefused
		} else if err != nil {
			return nil, "", err
		}
	}
	row, has, err := db.GetByID[anorak_model.AgentTask](ctx, attempt.TaskID)
	if err != nil || !has {
		return nil, "", cmp.Or[error](err, errPushRefused)
	}
	task, err := catchUpTaskOf(ctx, taskRepo, row.Index)
	if err != nil {
		return nil, "", err
	}
	if err := checkLease(ctx, task, attempt.RunnerID, attempt.AttemptID, attempt.Gen); err != nil {
		return nil, "", err
	}
	turn, has, err := anorak_model.GetAgentTurn(ctx, attempt.TurnID)
	if err != nil || !has {
		return nil, "", cmp.Or[error](err, errPushRefused)
	}
	if task.DriverID != doer.ID || turn.Identity.DriverID != doer.ID {
		return nil, "", errPushRefused
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, taskRepo, doer)
	if err != nil {
		return nil, "", err
	}
	if ok, err := CanRunAgents(ctx, doer, perm, taskRepo); err != nil || !ok {
		return nil, "", cmp.Or[error](err, errPushRefused)
	}
	if push && task.WorkspaceMode == agent.WorkspaceSameFiles {
		return nil, "", errSameFilesNoPush
	}
	if push && (turn.Mode != agent.PhaseBuild || task.Branch == "") {
		return nil, "", agentErr(http.StatusForbidden, "push_refused", "a planning attempt can fetch but not push")
	}
	if taskRepo.ID == repo.ID {
		return task, task.Branch, nil
	}
	if addedReposOn() {
		row, has, err := anorak_model.GetAgentTaskRepo(ctx, task.ID, repo.ID)
		if err != nil {
			return nil, "", err
		}
		if has && !row.Removed {
			branch, err := checkAgentAddedRepoAccess(ctx, taskRepo, repo, doer, row, push)
			return task, branch, err
		}
	}
	branch, err := checkAgentCIRepoAccess(ctx, taskRepo, repo, doer, task, push)
	return task, branch, err
}

// checkAgentAddedRepoAccess is the rest of the check for a request to one of the task's added repos: every rule of
// who may add it again, its branch made and not the repo's default branch, on every fetch and push.
func checkAgentAddedRepoAccess(ctx context.Context, home, added *repo_model.Repository, doer *user_model.User, row *anorak_model.AgentTaskRepo, push bool) (string, error) {
	refusal, err := addedRepoRefusal(ctx, doer, home, added)
	if err != nil {
		return "", err
	}
	if refusal != nil {
		return "", agentErr(http.StatusForbidden, "push_refused", "%s", refusal.Msg)
	}
	if row.State != anorak_model.TaskRepoReady || row.Branch == "" {
		return "", agentErr(http.StatusForbidden, "push_refused", "the task's branch in %s isn't ready", added.FullName())
	}
	if row.Branch == added.DefaultBranch { // made the default since: changes reach it only through a pull request
		return "", agentErr(http.StatusForbidden, "push_refused", "%s is now %s's default branch", row.Branch, added.FullName())
	}
	if !push {
		return "", nil
	}
	return row.Branch, nil
}

// checkAgentCIRepoAccess is the rest of the check for a request to one of the task repo's linked CI repos: a fetch needs
// the link and the driver's read access, a push also the task's ready branch there and write access.
func checkAgentCIRepoAccess(ctx context.Context, taskRepo, ci *repo_model.Repository, doer *user_model.User, task *anorak_model.AgentTask, push bool) (string, error) {
	linked, err := anorak_model.IsCIReachable(ctx, taskRepo.ID, ci.ID)
	if err != nil {
		return "", err
	}
	if !linked {
		return "", agentErr(http.StatusForbidden, "push_refused", "%s is not a pipeline repository this task's repository links to or uses", ci.FullName())
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, ci, doer)
	if err != nil {
		return "", err
	}
	if !perm.CanRead(unit_model.TypeCode) {
		return "", errPushRefused
	}
	if !push {
		return "", nil
	}
	if !perm.CanWrite(unit_model.TypeCode) {
		return "", agentErr(http.StatusForbidden, "push_refused", "%s can't push to %s", doer.Name, ci.FullName())
	}
	b, has, err := anorak_model.GetAgentCIBranch(ctx, task.ID, ci.ID)
	if err != nil {
		return "", err
	}
	if !has || b.State != anorak_model.CIBranchReady {
		return "", agentErr(http.StatusForbidden, "push_refused", "the task has no branch in %s: call start_pipeline_change first", ci.FullName())
	}
	if b.Branch == ci.DefaultBranch { // made the default since: changes reach it only through a pull request
		return "", agentErr(http.StatusForbidden, "push_refused", "%s is now %s's default branch", b.Branch, ci.FullName())
	}
	return b.Branch, nil
}

// CheckAgentAPIAccess is the check of every API request made with an attempt's push token: the checks of
// CheckAgentGitAccess for a fetch of the task's repository, then, for a write, what agents may do (docs/anorak/agents.md,
// "The API"), as agentWriteAnswer says. An Ask me write passes only as the one request an ask_permission card allowed.
func CheckAgentAPIAccess(ctx context.Context, doer *user_model.User, attemptID string, req *http.Request) error {
	attempt, has, err := anorak_model.GetAgentAttempt(ctx, attemptID)
	if err != nil || !has {
		return cmp.Or[error](err, errPushRefused)
	}
	repo, err := repo_model.GetRepositoryByID(ctx, attempt.RepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return errPushRefused
	}
	if err != nil {
		return err
	}
	task, err := CheckAgentGitAccess(ctx, repo, doer, attemptID, false)
	if err != nil {
		return err
	}
	turn, has, err := anorak_model.GetAgentTurn(ctx, attempt.TurnID)
	if err != nil || !has {
		return cmp.Or[error](err, errPushRefused)
	}
	if pullTurn(turn) { // the pull request's author wrote what it reads: like a node turn, no API at all
		return agentErr(http.StatusForbidden, "push_refused", "a pull request's review turn has no API access")
	}
	w, err := agentWriteAnswer(ctx, task, turn.Mode, doer, req)
	if err != nil || w == nil {
		return err
	}
	if w.answer == agent.PermissionAsk && approvedAskFor(req, attemptID, w.group) {
		return nil
	}
	return groupRefusal(w, req)
}

// apiWrite is the answer a task holds for an API write: the strictest of its path's readings.
type apiWrite struct {
	group  string
	answer agent.PermissionAnswer
	route  *agentRoute // the row that named the group, nil for the fallback
	segs   []string    // the reading it matched
	upload bool        // a file upload, which no card can carry
}

// agentWriteAnswer is what agents may do about an API request with the task's settings: a review turn only reads and a
// node turn has no API access; the fleet repository, the agents API and the never-list refuse it, and memory is out
// of reach, reads included (agentMemoryPath); every other write meets the answer the task holds for its group in the
// route table. A read answers nil.
func agentWriteAnswer(ctx context.Context, task *anorak_model.AgentTask, mode agent.Phase, doer *user_model.User, req *http.Request) (*apiWrite, error) {
	type reading struct {
		route *agentRoute // nil where no row matches
		segs  []string
	}
	var readings []reading
	if isAPIWrite(req.Method) {
		archives := sync.OnceValue(func() bool { return bodyArchives(req) })
		for _, segs := range agentPathReadings(req) {
			readings = append(readings, reading{matchAgentRoute(req.Method, segs, doer.Name, archives), segs})
		}
		if len(readings) == 0 {
			readings = []reading{{}}
		}
	}
	write := slices.ContainsFunc(readings, func(r reading) bool { return r.route == nil || r.route.group != routeRead })
	switch {
	case mode == agent.PhaseNode:
		return nil, agentErr(http.StatusForbidden, "push_refused", "a node turn has no API access")
	case write && mode == agent.PhaseReview:
		return nil, agentErr(http.StatusForbidden, "push_refused", "a review turn only reads")
	case agentMemoryPath(req.URL.Path):
		return nil, errAgentMemory
	case !write:
		return nil, nil //nolint:nilnil // a read meets no group
	case task.FixCommentID != 0 && req.Method == http.MethodPost && slices.ContainsFunc(readings, func(r reading) bool { return routePathMatches("/repos/{o}/{r}/pulls", r.segs, "") }):
		return nil, errFixOpensNoPull
	}
	fleet, gone, err := FleetRepo(ctx)
	if err != nil {
		return nil, err
	}
	name := ""
	if fleet != nil && !gone {
		name = fleet.FullName()
	}
	if agentFleetWriteRefused(req.Method, req.URL.Path, name) {
		return nil, errAgentFleetWrite
	}
	for _, r := range readings {
		if err := agentApprovalRefusal(ctx, task, req.Method, r.segs); err != nil {
			return nil, err
		}
	}
	perms := task.Permissions.Resolve(false) // a row projected before the groups has the starting settings
	var strictest *apiWrite
	rank := func(a agent.PermissionAnswer) int {
		return slices.Index([]agent.PermissionAnswer{agent.PermissionDo, agent.PermissionAsk, agent.PermissionNever}, a)
	}
	for _, r := range readings {
		w := &apiWrite{group: agent.GroupDelete, segs: r.segs}
		switch {
		case r.route != nil && r.route.group == routeRefused:
			return nil, r.route.err
		case r.route != nil && r.route.group == routeRead:
			continue
		case r.route != nil:
			w.group, w.route = r.route.group, r.route
		}
		w.answer = perms[w.group]
		if w.group == agent.GroupSiteAdmin && !doer.IsAdmin {
			w.answer = agent.PermissionNever
		}
		w.upload = isUploadRoute(req.Method, r.segs)
		if strictest == nil || rank(w.answer) > rank(strictest.answer) {
			strictest = w
		}
	}
	return strictest, nil
}

// uploadRoutes take a file, not JSON, so no card can carry them (docs/anorak/agents.md, "Uploads can't be asked about").
var uploadRoutes = []struct{ method, path string }{
	{http.MethodPost, "/repos/{o}/{r}/issues/{index}/assets"},
	{http.MethodPost, "/repos/{o}/{r}/issues/comments/{id}/assets"},
	{http.MethodPost, "/repos/{o}/{r}/releases/{id}/assets"},
	{http.MethodPut, "/repos/{o}/{r}/drive/files..."},
	{http.MethodPut, "/user/drive/files..."},
}

func isUploadRoute(method string, segs []string) bool {
	return slices.ContainsFunc(uploadRoutes, func(u struct{ method, path string }) bool {
		return strings.EqualFold(method, u.method) && routePathMatches(u.path, segs, "")
	})
}

// groupRefusal is the answer to a write the task answers with Ask me or Never: nil for Do it. Ask me names the request,
// as tea doesn't show it, so the agent can send it with ask_permission.
func groupRefusal(w *apiWrite, req *http.Request) error {
	name := agent.PermissionGroupName(w.group)
	var e *AgentError
	switch {
	case w.answer == agent.PermissionDo:
		return nil
	case w.answer == agent.PermissionNever:
		e = agentErr(http.StatusForbidden, "refused", "%s", agent.PermissionNeverMessage(w.group))
	case w.upload && w.group == agent.GroupDrive:
		e = agentErr(http.StatusForbidden, "needs_approval", "needs your OK: %q is set to Ask me, and a file upload can't go through a card: publish the file as an artifact and ask your driver to copy it into the Drive.", name)
	case w.upload:
		e = agentErr(http.StatusForbidden, "needs_approval", "needs your OK: %q is set to Ask me, and a file upload can't go through a card: leave the file in the task (an artifact or the branch) and ask your driver to attach it.", name)
	default:
		e = agentErr(http.StatusForbidden, "needs_approval", "needs your OK: %q is set to Ask me. Send the same request with ask_permission: %s %s.", name, strings.ToUpper(req.Method), agent.MaskRequestPath(requestPath(req)))
	}
	e.Group = w.group
	return e
}

// requestPath is a request's path as sent, with its query.
func requestPath(req *http.Request) string {
	if req.URL.RawQuery == "" {
		return req.URL.EscapedPath()
	}
	return req.URL.EscapedPath() + "?" + req.URL.RawQuery
}

var errAgentsWrite = agentErr(http.StatusForbidden, "refused", "an agent only reads agents through the API: its driver answers its cards, approves its plans and changes its tasks, profiles and hosts")

var errAgentMemory = agentErr(http.StatusForbidden, "push_refused", "an agent reads and changes memory only with its memory tool")

// agentMemoryPath reports whether an API path is one of the memory routes', which an agent never calls, reads
// included: a note's history shows what its owner removed from it.
func agentMemoryPath(path string) bool {
	parts := strings.Split(strings.Trim(strings.ToLower(path), "/"), "/") // api, v1, ...
	switch {
	case len(parts) > 4 && parts[2] == "user":
		return parts[3] == "agents" && parts[4] == "memory"
	case len(parts) > 6 && parts[2] == "repos":
		return parts[5] == "agents" && (parts[6] == "memory" || parts[6] == "memories")
	}
	return false
}

var errFixOpensNoPull = agentErr(http.StatusForbidden, "refused", "a fix task opens no pull request: Anorak puts its commits on the pull request it fixes")

var errAgentFleetWrite = agentErr(http.StatusForbidden, "refused", "an agent changes the fleet only in its task's draft, with draft_runner_template, and never merges, approves or applies it")

// agentFleetWriteRefused reports whether an API write is one an agent never makes: any fleet write of the admin API,
// and in the fleet repo fleet ("" for none) anything but opening a pull request, editing one and issue writes, so its
// pull requests are merged, approved and applied only by people.
func agentFleetWriteRefused(method, path, fleet string) bool {
	path = strings.ToLower(strings.TrimSuffix(path, "/"))
	if path == "/api/v1/admin/actions/fleet" || strings.HasPrefix(path, "/api/v1/admin/actions/fleet/") {
		return true
	}
	if fleet == "" {
		return false
	}
	rest, ok := strings.CutPrefix(path, "/api/v1/repos/"+strings.ToLower(fleet))
	if !ok || rest != "" && rest[0] != '/' {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(rest, "/"), "/")
	switch {
	case parts[0] == "issues":
		return false
	case rest == "/pulls":
		return method != http.MethodPost
	case len(parts) == 2 && parts[0] == "pulls":
		_, err := strconv.ParseInt(parts[1], 10, 64)
		return err != nil || method != http.MethodPatch
	}
	return true
}

var errReadRefused = agentErr(http.StatusForbidden, "read_refused", "an agent read token fetches only repositories its turn's account can read, while its attempt holds the lease")

// CheckAgentReadAccess is the check of every git request made with an attempt's read token: its attempt holds its
// task's lease, which also checks its host still serves the task and its driver may still run the task repo's agents,
// and the token's account, the turn's credential owner, can read the code of the repository it fetches, any on the
// instance, public ones too. The caller allows a fetch over smart HTTP only.
func CheckAgentReadAccess(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, attemptID string) error {
	attempt, has, err := anorak_model.GetAgentAttempt(ctx, attemptID)
	if err != nil {
		return err
	}
	if !has || repo == nil || doer == nil {
		return errReadRefused
	}
	row, has, err := db.GetByID[anorak_model.AgentTask](ctx, attempt.TaskID)
	if err != nil || !has {
		return cmp.Or[error](err, errReadRefused)
	}
	taskRepo, err := repo_model.GetRepositoryByID(ctx, row.RepoID)
	if err != nil {
		return err
	}
	task, err := catchUpTaskOf(ctx, taskRepo, row.Index)
	if err != nil {
		return err
	}
	if err := checkLease(ctx, task, attempt.RunnerID, attempt.AttemptID, attempt.Gen); err != nil {
		return err
	}
	turn, has, err := anorak_model.GetAgentTurn(ctx, attempt.TurnID)
	if err != nil || !has {
		return cmp.Or[error](err, errReadRefused)
	}
	if turn.Identity.CredentialOwnerID != doer.ID || turn.Mode == agent.PhaseNode || pullTurn(turn) {
		return errReadRefused
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return err
	}
	if !perm.CanRead(unit_model.TypeCode) {
		return errReadRefused
	}
	return nil
}
