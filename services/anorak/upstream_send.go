// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
)

// Sending a task's work upstream (docs/anorak/agents.md, "Upstream"): its owner sees the commits that would go, then
// Anorak pushes just that head to a branch of the upstream or the fork and opens the pull request there, or updates it.

// upstreamPreviewMax is how many commits a preview lists.
const upstreamPreviewMax = 30

// UpstreamCommit is one of the task's commits not upstream yet.
type UpstreamCommit = api.AgentUpstreamCommit

// UpstreamPreview is what sending a task upstream would do, or why it can't, as the task page and the API show it.
type UpstreamPreview = api.AgentUpstreamPreview

// mayTaskSendUpstream reports whether the doer may send the task's work upstream: its driver, or a repo admin, while
// they can run the repo's agents.
func mayTaskSendUpstream(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask) (bool, error) {
	if doer == nil || task.DriverID != doer.ID && !perm.IsAdmin() {
		return false, nil
	}
	return CanRunAgents(ctx, doer, perm, repo)
}

// PreviewUpstreamSend is what sending the task's work upstream would do, for its page; nothing leaves.
func PreviewUpstreamSend(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask) (*UpstreamPreview, error) {
	owner, name, ok := upstreamOf(repo)
	if !ok {
		return nil, errNoUpstream
	}
	p := &UpstreamPreview{Upstream: owner + "/" + name, Target: owner + "/" + name, BaseBranch: task.BaseBranch, HeadBranch: upstreamHeadBranch(task), Commits: []UpstreamCommit{}}
	may, err := mayTaskSendUpstream(ctx, doer, perm, repo, task)
	if err != nil {
		return nil, err
	}
	row, _, err := anorak_model.GetAgentUpstream(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	if row.ForkOwner != "" {
		p.Target = row.ForkOwner + "/" + row.ForkName
	}
	// only someone who may send it signs in with their own account, also to read the pull request
	var signer *upstreamSigner
	if may {
		if signer, err = upstreamSignIn(ctx, row, doer); err != nil {
			return nil, err
		}
		p.SignInLogin = signer.login
		switch {
		case signer.repo:
			p.SignIn = "repository"
		case signer.token != "":
			p.SignIn = "account"
		}
	}
	if sent, has, err := anorak_model.GetAgentUpstreamSend(ctx, repo.ID, task.Index); err != nil {
		return nil, err
	} else if has {
		accountToken := ""
		if signer != nil && !signer.repo {
			accountToken = signer.token
		}
		// at most 5 seconds, one at a time: what GitHub said last serves meanwhile
		refreshCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, err := globallock.TryLockAndDo(refreshCtx, fmt.Sprintf("anorak_upstream_pull_%d", sent.ID), func(ctx context.Context) error {
			return refreshUpstreamPull(ctx, repo, sent, accountToken)
		})
		cancel()
		if err != nil {
			log.Warn("read %s's pull request upstream for task %d: %v", repo.FullName(), task.Index, err)
		}
		p.PRNumber, p.PRURL, p.HeadBranch = sent.PullNumber, sent.PullURL, sent.HeadBranch
		p.PRState, p.PRChecks, p.PRApproved, p.PRChanges = sent.PullState, sent.ChecksState, sent.Approvals, sent.ChangesRequested
		if sent.HeadOwner != "" { // a send again goes where the first one went
			p.Target = sent.HeadOwner + "/" + sent.HeadName
		}
		if sent.PushedSHA != "" {
			if err := fillUpstreamSentWith(ctx, p, sent); err != nil {
				return nil, err
			}
		}
	}
	switch {
	case task.Status == agent.StatusDone:
		p.Blocker = "closed"
	case signer == nil || !signer.signedIn():
		p.Blocker = "no_sign_in"
	case task.WorkspaceMode == agent.WorkspaceSameFiles:
		p.Blocker = "same_files"
	case task.Branch == "":
		p.Blocker = "no_branch"
	}
	if !may { // what would go, where, and what holds it back is for those who may send it
		defer func() { p.Target, p.HeadSHA, p.Commits, p.More, p.Blocker = "", "", []UpstreamCommit{}, false, "" }()
		p.SignIn, p.SignInLogin = "", ""
	}
	if p.Blocker != "" {
		return p, nil
	}
	if p.HeadSHA, err = taskBranchHead(ctx, repo, task.Branch); err != nil {
		return nil, err
	} else if p.HeadSHA == "" {
		p.Blocker = "no_branch"
		return p, nil
	}
	base := agent.UpstreamRefPrefix + "heads/" + task.BaseBranch
	if _, _, err := gitcmd.NewCommand("rev-parse", "--verify", "--quiet").AddDynamicArguments(base + "^{commit}").WithRepo(repo).RunStdString(ctx); err != nil {
		p.Blocker = "no_upstream_base"
		return p, nil
	}
	out, _, err := gitcmd.NewCommand("log", "--no-merges", "--format=%H%x00%s%x00%an").AddOptionFormat("--max-count=%d", upstreamPreviewMax+1).
		AddDynamicArguments(base + ".." + p.HeadSHA).WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return nil, err
	}
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		if parts := strings.SplitN(line, "\x00", 3); len(parts) == 3 {
			p.Commits = append(p.Commits, UpstreamCommit{SHA: parts[0], Summary: parts[1], Author: parts[2]})
		}
	}
	if len(p.Commits) > upstreamPreviewMax {
		p.Commits, p.More = p.Commits[:upstreamPreviewMax], true
	}
	if len(p.Commits) == 0 {
		p.Blocker = "nothing_to_send"
	}
	p.MaySend = may && p.Blocker == ""
	return p, nil
}

// upstreamHeadBranch is the branch a task's work goes to upstream: anorak/<index>-<slug>.
func upstreamHeadBranch(task *anorak_model.AgentTask) string {
	return "anorak/" + strings.TrimPrefix(agent.TaskBranch(task.Index, task.Title), "task/")
}

// SendUpstream pushes the task's head, which must still be the previewed headSHA, to its branch upstream or on the
// fork, then opens the pull request on the upstream or finds the one it opened before, and notes it in the task.
func SendUpstream(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, index int64, headSHA string) (*UpstreamPreview, error) {
	task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
	if err != nil {
		return nil, err
	}
	if !has {
		return nil, errAgentsNotFound
	}
	p, err := PreviewUpstreamSend(ctx, doer, perm, repo, task)
	if err != nil {
		return nil, err
	}
	if may, err := mayTaskSendUpstream(ctx, doer, perm, repo, task); err != nil || !may {
		return nil, cmp.Or(err, error(agentErr(http.StatusForbidden, "forbidden", "only the task's driver or a repository admin sends it upstream")))
	}
	if p.Blocker != "" {
		return nil, agentErr(http.StatusConflict, p.Blocker, "nothing can be sent: %s", p.Blocker)
	}
	if headSHA != p.HeadSHA {
		e := agentErr(http.StatusConflict, "stale", "the task's branch moved since the preview")
		e.Current = map[string]any{"head_sha": p.HeadSHA}
		return nil, e
	}
	err = globallock.LockAndDo(ctx, fmt.Sprintf("anorak_upstream_send_%d_%d", repo.ID, index), func(ctx context.Context) error {
		return sendUpstreamLocked(ctx, doer, perm, repo, task, p)
	})
	return p, err
}

// sendUpstreamLocked is a send, one per task at a time, of the head previewed if it is still the branch's: a send that
// waited for another must not push an older head over a newer one.
func sendUpstreamLocked(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask, p *UpstreamPreview) error {
	fresh, has, err := anorak_model.GetAgentTask(ctx, repo.ID, task.Index)
	if err != nil || !has || fresh.Status == agent.StatusDone {
		return cmp.Or(err, error(agentErr(http.StatusConflict, "closed", "the task is closed")))
	}
	now, err := access_model.GetDoerRepoPermission(ctx, repo, doer) // access taken away while the send waited for the lock counts
	if err != nil {
		return err
	}
	for _, perm := range []access_model.Permission{perm, now} {
		if may, err := mayTaskSendUpstream(ctx, doer, perm, repo, fresh); err != nil || !may {
			return cmp.Or(err, error(agentErr(http.StatusForbidden, "forbidden", "only the task's driver or a repository admin sends it upstream")))
		}
	}
	if head, err := taskBranchHead(ctx, repo, task.Branch); err != nil || head != p.HeadSHA {
		e := agentErr(http.StatusConflict, "stale", "the task's branch moved since the preview")
		e.Current = map[string]any{"head_sha": head}
		return cmp.Or(err, error(e))
	}
	row, _, err := anorak_model.GetAgentUpstream(ctx, repo.ID)
	if err != nil {
		return err
	}
	sent, has, err := anorak_model.GetAgentUpstreamSend(ctx, repo.ID, task.Index)
	if err != nil {
		return err
	}
	if !has {
		targetOwner, targetName, _ := strings.Cut(p.Target, "/")
		sent = &anorak_model.AgentUpstreamSend{RepoID: repo.ID, TaskIndex: task.Index, HeadOwner: targetOwner, HeadName: targetName, HeadBranch: p.HeadBranch}
	}
	before := *sent
	signer, err := upstreamSignIn(ctx, row, doer)
	if err != nil {
		return err
	}
	if !signer.signedIn() {
		return agentErr(http.StatusConflict, "no_sign_in", "nothing can be sent: no_sign_in")
	}
	token, err := signer.Token(ctx)
	if err != nil {
		return err
	}
	sent.SignInUserID, sent.SignInLogin = signer.userID, signer.login
	upOwner, upName, _ := upstreamOf(repo)
	prToken := token
	if row.Kind == upstreamApp && (sent.HeadOwner != upOwner || sent.HeadName != upName) {
		if prToken, err = upstreamAppToken(ctx, row, upOwner, upName); err != nil {
			return err
		}
	}
	pulls := &githubClient{token: prToken}
	if err := forgetClosedPull(ctx, pulls, upOwner, upName, sent); err != nil {
		return err
	}
	if err := pushUpstream(ctx, repo, sent, token, p.HeadSHA); err != nil {
		return err
	}
	sent.PushedSHA = p.HeadSHA
	if err := saveUpstreamSend(ctx, sent); err != nil { // before the pull request, so a retry pushes over this one
		return err
	}
	if err := openUpstreamPull(ctx, pulls, upOwner, upName, task, sent); err != nil {
		return err
	}
	if err := saveUpstreamSend(ctx, sent); err != nil {
		return err
	}
	p.PRNumber, p.PRURL, p.HeadBranch = sent.PullNumber, sent.PullURL, sent.HeadBranch
	p.PRState, p.PRChecks, p.PRApproved, p.PRChanges = sent.PullState, sent.ChecksState, sent.Approvals, sent.ChangesRequested
	p.Target = sent.HeadOwner + "/" + sent.HeadName
	if err := fillUpstreamSentWith(ctx, p, sent); err != nil {
		return err
	}
	if before.PushedSHA == sent.PushedSHA && before.PullNumber == sent.PullNumber {
		return nil // a send that changed nothing, as a retry: the journal has it already
	}
	data, _ := json.Marshal(agent.UpstreamSent{Repo: upOwner + "/" + upName, Number: sent.PullNumber, URL: sent.PullURL, Branch: sent.HeadBranch, SHA: sent.PushedSHA})
	_, err = appendAgentTask(ctx, repo, task.Index, func(t *anorak_model.AgentTask) (*writePlan, error) {
		if t == nil {
			return nil, errAgentsNotFound
		}
		return &writePlan{events: []agent.Envelope{{Kind: agent.KindUpstreamSent, Actor: agent.Actor{Type: agent.ActorUser, UserID: doer.ID}, Data: data}}}, nil
	})
	return err
}

// pushUpstream pushes sha to the send's branch on GitHub: a fast-forward, or over what Anorak pushed there before
// when the task's history changed, never over anyone else's commits.
func pushUpstream(ctx context.Context, repo *repo_model.Repository, sent *anorak_model.AgentUpstreamSend, token, sha string) error {
	env := upstreamGitEnv(token)
	cmd := gitcmd.NewCommand("push", "--quiet", "--no-verify")
	ref := "refs/heads/" + sent.HeadBranch
	if sent.PushedSHA != "" {
		cmd.AddOptionFormat("--force-with-lease=%s:%s", ref, sent.PushedSHA)
	}
	remote := upstreamGit + sent.HeadOwner + "/" + sent.HeadName + ".git"
	_, stderr, err := cmd.AddDynamicArguments(remote, sha+":"+ref).WithRepo(repo).WithEnv(env).WithTimeout(10 * time.Minute).RunStdString(ctx)
	if err != nil && sent.PushedSHA != "" {
		// the branch may be gone, as GitHub deletes a merged pull request's: then a plain push makes it again
		if out, _, lsErr := gitcmd.NewCommand("ls-remote").AddDynamicArguments(remote, ref).WithRepo(repo).WithEnv(env).WithTimeout(time.Minute).RunStdString(ctx); lsErr == nil && strings.TrimSpace(out) == "" {
			_, stderr, err = gitcmd.NewCommand("push", "--quiet", "--no-verify").AddDynamicArguments(remote, sha+":"+ref).
				WithRepo(repo).WithEnv(env).WithTimeout(10 * time.Minute).RunStdString(ctx)
		}
	}
	if err != nil {
		return agentErr(http.StatusConflict, "push_failed", "pushing to %s/%s failed: %s", sent.HeadOwner, sent.HeadName,
			util.SanitizeCredentialURLs(redactUpstream(stderr, token)))
	}
	return nil
}

// upstreamGitEnv is a git command's environment for GitHub, signed in with token when there is one: the server's own
// git config and tracing stay out, and the token goes in an HTTP header, never on the command line or on disk.
func upstreamGitEnv(token string) []string {
	return upstreamGitEnvAs(githubGitUser, token)
}

// The user names git signs in to a host with, the token being the password: GitHub's for its tokens, and any name for
// GitLab's.
const (
	githubGitUser = "x-access-token"
	gitlabGitUser = "oauth2"
)

// upstreamGitEnvAs is upstreamGitEnv signing in as user.
func upstreamGitEnvAs(user, token string) []string {
	env := []string{"GIT_TERMINAL_PROMPT=0"}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_CONFIG_") && !strings.HasPrefix(kv, "GIT_TRACE") && !strings.HasPrefix(kv, "GIT_CURL_VERBOSE") {
			env = append(env, kv)
		}
	}
	if token != "" {
		env = append(env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic "+basicAuthAs(user, token))
	}
	return env
}

func basicAuth(token string) string {
	return basicAuthAs(githubGitUser, token)
}

func basicAuthAs(user, token string) string {
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + token))
}

// redactUpstream takes a token out of text, also in its basic auth forms.
func redactUpstream(s, token string) string {
	if token == "" {
		return s
	}
	for _, user := range []string{githubGitUser, gitlabGitUser, bitbucketGitUser} {
		s = redactToken(s, basicAuthAs(user, token))
	}
	return redactToken(s, token)
}

type githubPull struct {
	Number  int64  `json:"number"`
	HTMLURL string `json:"html_url"`
	State   string `json:"state"`
}

// forgetClosedPull lets go of the send's pull request once it is closed or merged upstream, so the next one opens anew.
func forgetClosedPull(ctx context.Context, c *githubClient, owner, name string, sent *anorak_model.AgentUpstreamSend) error {
	if sent.PullNumber == 0 {
		return nil
	}
	var pr githubPull
	if _, err := c.call(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/%s/pulls/%d", owner, name, sent.PullNumber), &pr); err != nil {
		return err
	}
	if pr.State != "open" {
		sent.PullNumber, sent.PullURL, sent.PullState, sent.ChecksState, sent.Approvals, sent.ChangesRequested, sent.PolledUnix = 0, "", "", "", 0, 0, 0
	}
	return nil
}

// openUpstreamPull finds the open pull request of the send's branch on the upstream, or opens one, so a retry never
// opens a second; one it has is updated by the push.
func openUpstreamPull(ctx context.Context, c *githubClient, owner, name string, task *anorak_model.AgentTask, sent *anorak_model.AgentUpstreamSend) error {
	if sent.PullNumber > 0 {
		return nil
	}
	var found []githubPull
	query := url.Values{"head": {sent.HeadOwner + ":" + sent.HeadBranch}, "state": {"open"}, "per_page": {"1"}}
	if _, err := c.call(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/%s/pulls?%s", owner, name, query.Encode()), &found); err != nil {
		return err
	}
	if len(found) > 0 {
		sent.PullNumber, sent.PullURL = found[0].Number, found[0].HTMLURL
		return nil
	}
	head := sent.HeadBranch
	if sent.HeadOwner != owner || sent.HeadName != name {
		head = sent.HeadOwner + ":" + sent.HeadBranch
	}
	var pr githubPull
	if _, err := c.send(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/%s/pulls", owner, name), map[string]any{
		"title": cutUTF8(task.Title, 256), "head": head, "base": task.BaseBranch, "body": "Sent from Anorak.",
	}, &pr); err != nil {
		return err
	}
	sent.PullNumber, sent.PullURL = pr.Number, pr.HTMLURL
	return nil
}

// upstreamAppToken is an installation token of the repo's app on owner/name, which a fork in another account has apart
// from the installation it pushes with.
func upstreamAppToken(ctx context.Context, row *anorak_model.AgentUpstream, owner, name string) (string, error) {
	key, err := secret.DecryptSecret(setting.SecretKey, row.AppKeyEnc)
	if err != nil {
		return "", err
	}
	jwtToken, err := appJWT(row.AppID, key)
	if err != nil {
		return "", err
	}
	c := &githubClient{token: jwtToken}
	var installation appInstallation
	if _, err := c.call(ctx, http.MethodGet, "/repos/"+owner+"/"+name+"/installation", &installation); err != nil {
		return "", err
	}
	var minted struct {
		Token string `json:"token"`
	}
	_, err = c.call(ctx, http.MethodPost, "/app/installations/"+strconv.FormatInt(installation.ID, 10)+"/access_tokens", &minted)
	return minted.Token, err
}

func saveUpstreamSend(ctx context.Context, sent *anorak_model.AgentUpstreamSend) error {
	if sent.ID > 0 {
		_, err := db.GetEngine(ctx).ID(sent.ID).Cols("pushed_sha", "sign_in_user_id", "sign_in_login", "pull_number", "pull_url", "pull_state", "checks_state", "approvals", "changes_requested", "polled_unix").Update(sent)
		return err
	}
	return db.Insert(ctx, sent)
}

// fillUpstreamSentWith says whose sign-in sent the task's work last: the repo's own, or a person's account sign-in.
func fillUpstreamSentWith(ctx context.Context, p *UpstreamPreview, sent *anorak_model.AgentUpstreamSend) error {
	p.SentAs = sent.SignInLogin
	if sent.SignInUserID == 0 {
		p.SentWith = "repository"
		return nil
	}
	p.SentWith = "account"
	_, u, err := user_model.GetPossibleUserByID(ctx, sent.SignInUserID) // the ghost once the account is gone
	if err != nil {
		return err
	}
	p.SentBy = u.Name
	return nil
}
