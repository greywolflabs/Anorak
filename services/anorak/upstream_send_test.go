// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSendUpstream: a task's previewed head goes to its branch on the upstream, and one pull request opens there, which
// later sends update; a moved branch, a closed pull request and a repo without a sign-in are refused.
func TestSendUpstream(t *testing.T) {
	f := newAgentsFixture(t)
	repo := f.repo
	service, original := repo.OriginalServiceType, repo.OriginalURL
	setOriginal := func(s api.GitServiceType, u string) {
		repo.OriginalServiceType, repo.OriginalURL = s, u
		_, err := db.GetEngine(f.ctx).ID(repo.ID).Cols("original_service_type", "original_url").Update(repo)
		require.NoError(t, err)
	}
	setOriginal(api.GithubService, "https://github.com/acme/app")
	defer setOriginal(service, original)

	dir := t.TempDir()
	upstream := filepath.Join(dir, "acme", "app.git")
	git := func(gitDir string, args ...string) string {
		t.Helper()
		out, _, err := gitcmd.NewCommand(gitcmd.ToTrustedCmdArgs(args)...).WithDir(gitDir).RunStdString(f.ctx)
		require.NoError(t, err, args)
		return strings.TrimSpace(out)
	}
	local := gitrepo.RepoLocalPath(repo)
	_, _, cloneErr := gitcmd.NewCommand("clone", "--bare", "--quiet").AddDynamicArguments(local, upstream).RunStdString(f.ctx)
	require.NoError(t, cloneErr)
	t.Cleanup(test.MockVariableValue(&upstreamGit, "file://"+dir+"/"))
	defer func() {
		for ref := range strings.FieldsSeq(git(local, "for-each-ref", "--format=%(refname)", agent.UpstreamRefPrefix)) {
			git(local, "update-ref", "-d", ref)
		}
	}()

	var mu sync.Mutex
	type pull struct {
		Number  int64  `json:"number"`
		HTMLURL string `json:"html_url"`
		State   string `json:"state"`
		Merged  bool   `json:"merged"`
		Head    struct {
			SHA string `json:"sha"`
		} `json:"head"`
		head string
	}
	var pulls []*pull
	var created []map[string]any
	var pullAuth, readAuth []string // how the pull requests were opened, and read
	last := func(auths *[]string) string {
		mu.Lock()
		defer mu.Unlock()
		return (*auths)[len(*auths)-1]
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/user":
			_ = json.NewEncoder(w).Encode(map[string]string{"login": "tj"})
		case r.URL.Path == "/user/repos" && strings.Contains(r.Header.Get("Authorization"), "forky"):
			_ = json.NewEncoder(w).Encode([]map[string]string{{"full_name": "acme/app"}, {"full_name": "tj/app"}})
		case r.URL.Path == "/user/repos":
			_ = json.NewEncoder(w).Encode([]map[string]string{{"full_name": "acme/app"}})
		case r.URL.Path == "/repos/acme/app" || r.URL.Path == "/repos/tj/app":
			_ = json.NewEncoder(w).Encode(map[string]any{"permissions": map[string]bool{"push": true}})
		case r.URL.Path == "/repos/acme/app/pulls" && r.Method == http.MethodGet:
			found := []*pull{}
			for _, p := range pulls {
				if p.State == "open" && (p.head == r.URL.Query().Get("head") || "acme:"+p.head == r.URL.Query().Get("head")) {
					found = append(found, p)
				}
			}
			_ = json.NewEncoder(w).Encode(found)
		case r.URL.Path == "/repos/acme/app/pulls" && r.Method == http.MethodPost:
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			created = append(created, in)
			pullAuth = append(pullAuth, r.Header.Get("Authorization"))
			head, _ := in["head"].(string)
			n := int64(7 + len(pulls))
			p := &pull{Number: n, HTMLURL: fmt.Sprintf("https://github.com/acme/app/pull/%d", n), State: "open", head: head}
			pulls = append(pulls, p)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(p)
		case strings.HasSuffix(r.URL.Path, "/status"):
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 1})
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			_ = json.NewEncoder(w).Encode(map[string]any{"check_runs": []map[string]string{{"status": "completed", "conclusion": "success"}, {"status": "in_progress"}}})
		case strings.HasSuffix(r.URL.Path, "/reviews"):
			_ = json.NewEncoder(w).Encode([]map[string]any{{"user": map[string]int{"id": 1}, "state": "CHANGES_REQUESTED"}, {"user": map[string]int{"id": 1}, "state": "APPROVED"}, {"user": map[string]int{"id": 2}, "state": "COMMENTED"}})
		case strings.HasPrefix(r.URL.Path, "/repos/acme/app/pulls/"):
			for _, p := range pulls {
				if r.URL.Path == fmt.Sprintf("/repos/acme/app/pulls/%d", p.Number) {
					readAuth = append(readAuth, r.Header.Get("Authorization"))
					_ = json.NewEncoder(w).Encode(p)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	t.Cleanup(test.MockVariableValue(&githubAPI, srv.URL))

	index := f.must(0, AgentCommand{Op: OpCreate, Title: "Dark mode", BaseBranch: "master", Engine: "claude", Model: "opus", Text: "build", Mode: agent.PhaseBuild}).Index
	task := f.task(index)
	defer setBranch(t, f, task.Branch, "")
	master := git(local, "rev-parse", "refs/heads/master")
	first := git(local, "commit-tree", master+"^{tree}", "-p", master, "-m", "Add dark mode")
	setBranch(t, f, task.Branch, first)

	preview, err := PreviewUpstreamSend(f.ctx, f.user, f.perm, repo, task)
	require.NoError(t, err)
	assert.Equal(t, "no_sign_in", preview.Blocker)
	assert.False(t, preview.MaySend)
	require.NoError(t, SetRepoUpstreamAuth(f.ctx, repo, UpstreamAuth{Token: "github_pat_direct12"}))
	require.NoError(t, FetchRepoUpstream(f.ctx, nil, repo, time.Minute))

	preview, err = PreviewUpstreamSend(f.ctx, f.user, f.perm, repo, task)
	require.NoError(t, err)
	assert.Empty(t, preview.Blocker)
	assert.True(t, preview.MaySend)
	assert.Equal(t, "acme/app", preview.Target)
	assert.Equal(t, "anorak/"+strings.TrimPrefix(task.Branch, "task/"), preview.HeadBranch)
	assert.Equal(t, first, preview.HeadSHA)
	require.Len(t, preview.Commits, 1)
	assert.Equal(t, "Add dark mode", preview.Commits[0].Summary)

	_, err = SendUpstream(f.ctx, f.user, f.perm, repo, index, master)
	assertAgentErr(t, err, "stale")
	sent, err := SendUpstream(f.ctx, f.user, f.perm, repo, index, first)
	require.NoError(t, err)
	assert.Equal(t, int64(7), sent.PRNumber)
	assert.Equal(t, first, git(upstream, "rev-parse", "refs/heads/"+preview.HeadBranch), "the previewed head, pushed")
	require.Len(t, created, 1)
	assert.Equal(t, map[string]any{"title": "Dark mode", "head": preview.HeadBranch, "base": "master", "body": "Sent from Anorak."}, created[0])

	_, err = SendUpstream(f.ctx, f.user, f.perm, repo, index, first)
	require.NoError(t, err, "a retry")
	second := git(local, "commit-tree", master+"^{tree}", "-p", master, "-m", "Add dark mode, rewritten")
	setBranch(t, f, task.Branch, second) // the task's history changed
	_, err = SendUpstream(f.ctx, f.user, f.perm, repo, index, second)
	require.NoError(t, err)
	assert.Equal(t, second, git(upstream, "rev-parse", "refs/heads/"+preview.HeadBranch), "over what Anorak pushed before")
	assert.Len(t, created, 1, "one pull request, updated")
	row, has, err := anorak_model.GetAgentUpstreamSend(f.ctx, repo.ID, index)
	require.NoError(t, err)
	require.True(t, has)
	assert.Equal(t, second, row.PushedSHA)
	age := func() {
		_, err := db.GetEngine(f.ctx).Where("repo_id = ?", repo.ID).Cols("polled_unix").Update(&anorak_model.AgentUpstreamSend{PolledUnix: 1})
		require.NoError(t, err)
	}
	age()
	preview, err = PreviewUpstreamSend(f.ctx, f.user, f.perm, repo, f.task(index))
	require.NoError(t, err)
	assert.Equal(t, "open", preview.PRState)
	assert.Equal(t, "pending", preview.PRChecks, "a check still running")
	assert.Equal(t, 1, preview.PRApproved, "each reviewer's last verdict")
	assert.Zero(t, preview.PRChanges)

	task = f.task(index)
	events, _, err := listAgentEventsUntil(f.ctx, f.resolved(), task, 0, task.HeadSeq, 0)
	require.NoError(t, err)
	var sends []agent.UpstreamSent
	for _, e := range events {
		if e.Kind == agent.KindUpstreamSent {
			var d agent.UpstreamSent
			require.NoError(t, json.Unmarshal(e.Data, &d))
			sends = append(sends, d)
		}
	}
	require.Len(t, sends, 2, "the retry that changed nothing isn't noted again")
	assert.Equal(t, agent.UpstreamSent{Repo: "acme/app", Number: 7, URL: "https://github.com/acme/app/pull/7", Branch: preview.HeadBranch, SHA: second}, sends[1])

	git(upstream, "update-ref", "refs/heads/"+preview.HeadBranch, master) // someone else pushed there
	third := git(local, "commit-tree", master+"^{tree}", "-p", second, "-m", "More")
	setBranch(t, f, task.Branch, third)
	_, err = SendUpstream(f.ctx, f.user, f.perm, repo, index, third)
	assertAgentErr(t, err, "push_failed")

	git(upstream, "update-ref", "-d", "refs/heads/"+preview.HeadBranch) // merged, and GitHub deleted the branch
	mu.Lock()
	pulls[0].State, pulls[0].Merged = "closed", true
	mu.Unlock()
	age()
	require.NoError(t, syncUpstreamPulls(f.ctx))
	row, _, err = anorak_model.GetAgentUpstreamSend(f.ctx, repo.ID, index)
	require.NoError(t, err)
	assert.Equal(t, "merged", row.PullState, "read in the background")
	sent, err = SendUpstream(f.ctx, f.user, f.perm, repo, index, third)
	require.NoError(t, err)
	assert.Equal(t, third, git(upstream, "rev-parse", "refs/heads/"+preview.HeadBranch), "the branch made again")
	assert.Equal(t, int64(8), sent.PRNumber, "a new pull request after the old one closed")
	assert.NotEqual(t, "merged", sent.PRState, "the new one's state")
	row, _, err = anorak_model.GetAgentUpstreamSend(f.ctx, repo.ID, index)
	require.NoError(t, err)
	late := *row // a refresh that read the old pull request while the send opened the new one
	late.PullNumber, late.PolledUnix = 7, 0
	require.NoError(t, refreshUpstreamPull(f.ctx, repo, &late, ""))
	row, _, err = anorak_model.GetAgentUpstreamSend(f.ctx, repo.ID, index)
	require.NoError(t, err)
	assert.NotEqual(t, "merged", row.PullState, "never written onto the new pull request")
	require.Len(t, created, 2)

	outdated := *sent // previewed before the branch moved, sent after another send of the newer head
	outdated.HeadSHA = second
	assertAgentErr(t, sendUpstreamLocked(f.ctx, f.user, f.perm, repo, f.task(index), &outdated), "stale")
	assert.Equal(t, third, git(upstream, "rev-parse", "refs/heads/"+preview.HeadBranch), "never pushed back")

	other := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	otherPerm, err := access_model.GetDoerRepoPermission(f.ctx, repo, other)
	require.NoError(t, err)
	readerView, err := PreviewUpstreamSend(f.ctx, other, otherPerm, repo, f.task(index))
	require.NoError(t, err)
	assert.False(t, readerView.MaySend)
	assert.Empty(t, readerView.Target, "a reader doesn't see where it would go")
	assert.Empty(t, readerView.Commits)
	_, err = SendUpstream(f.ctx, other, otherPerm, repo, index, third)
	assertAgentErr(t, err, "forbidden")

	_, _, cloneErr = gitcmd.NewCommand("clone", "--bare", "--quiet").AddDynamicArguments(local, filepath.Join(dir, "tj", "app.git")).RunStdString(f.ctx)
	require.NoError(t, cloneErr)
	require.NoError(t, SetRepoUpstreamAuth(f.ctx, repo, UpstreamAuth{Token: "github_pat_forky123", Fork: "tj/app"}))
	forked := f.must(0, AgentCommand{Op: OpCreate, Title: "Forked", BaseBranch: "master", Engine: "claude", Model: "opus", Text: "build", Mode: agent.PhaseBuild}).Index
	forkTask := f.task(forked)
	defer setBranch(t, f, forkTask.Branch, "")
	setBranch(t, f, forkTask.Branch, first)
	preview, err = PreviewUpstreamSend(f.ctx, f.user, f.perm, repo, forkTask)
	require.NoError(t, err)
	assert.Equal(t, "tj/app", preview.Target)
	_, err = SendUpstream(f.ctx, f.user, f.perm, repo, forked, first)
	require.NoError(t, err)
	assert.Equal(t, first, git(filepath.Join(dir, "tj", "app.git"), "rev-parse", "refs/heads/"+preview.HeadBranch), "pushed to the fork")
	require.Len(t, created, 3)
	assert.Equal(t, "tj:"+preview.HeadBranch, created[2]["head"], "the pull request opens upstream from the fork")
	assert.Equal(t, "repository", preview.SignIn)

	// without the repo's sign-in, the account sign-in of the person sending (rule 17)
	require.NoError(t, RemoveRepoUpstreamAuth(f.ctx, repo))
	preview, err = PreviewUpstreamSend(f.ctx, f.user, f.perm, repo, f.task(forked))
	require.NoError(t, err)
	assert.Equal(t, []string{"no_sign_in", "repository"}, []string{preview.Blocker, preview.SentWith})
	const account = "ghp_account1"
	require.NoError(t, SetGitHostSignIn(f.ctx, f.user, GitHostGitHub, "", account))
	preview, err = PreviewUpstreamSend(f.ctx, f.user, f.perm, repo, f.task(forked))
	require.NoError(t, err)
	assert.Equal(t, []string{"", "account", "tj"}, []string{preview.Blocker, preview.SignIn, preview.SignInLogin})
	assert.Equal(t, "tj/app", preview.Target, "a send again goes where the first send went")
	readerView, err = PreviewUpstreamSend(f.ctx, other, otherPerm, repo, f.task(forked))
	require.NoError(t, err)
	assert.Empty(t, readerView.SignIn+readerView.SignInLogin, "a reader doesn't see whose sign-in would send")
	_, err = FetchTaskUpstream(f.ctx, other, otherPerm, repo, forked)
	assertAgentErr(t, err, "forbidden")
	preview, err = FetchTaskUpstream(f.ctx, f.user, f.perm, repo, forked)
	require.NoError(t, err, "fetched with the sender's sign-in")
	assert.Equal(t, "account", preview.SignIn)

	viaAccount := f.must(0, AgentCommand{Op: OpCreate, Title: "Via account", BaseBranch: "master", Engine: "claude", Model: "opus", Text: "build", Mode: agent.PhaseBuild}).Index
	accountTask := f.task(viaAccount)
	defer setBranch(t, f, accountTask.Branch, "")
	setBranch(t, f, accountTask.Branch, first)
	preview, err = PreviewUpstreamSend(f.ctx, f.user, f.perm, repo, accountTask)
	require.NoError(t, err)
	assert.Equal(t, "acme/app", preview.Target, "an account sign-in has no fork")
	sent, err = SendUpstream(f.ctx, f.user, f.perm, repo, viaAccount, first)
	require.NoError(t, err)
	assert.Equal(t, "Bearer "+account, last(&pullAuth), "opened with the sender's own sign-in")
	assert.Equal(t, []string{"account", f.user.Name, "tj"}, []string{sent.SentWith, sent.SentBy, sent.SentAs})
	row, _, err = anorak_model.GetAgentUpstreamSend(f.ctx, repo.ID, viaAccount)
	require.NoError(t, err)
	assert.Equal(t, f.user.ID, row.SignInUserID)

	age()
	require.NoError(t, syncUpstreamPulls(f.ctx))
	assert.Empty(t, last(&readAuth), "the background never reads with a person's sign-in")
	age()
	readerView, err = PreviewUpstreamSend(f.ctx, other, otherPerm, repo, f.task(viaAccount))
	require.NoError(t, err)
	assert.Empty(t, last(&readAuth), "nor a reader's page")
	assert.Equal(t, []string{"account", f.user.Name}, []string{readerView.SentWith, readerView.SentBy}, "everyone sees whose sign-in sent it")
	_, err = PreviewUpstreamSend(f.ctx, f.user, f.perm, repo, f.task(viaAccount))
	require.NoError(t, err)
	assert.Equal(t, "Bearer "+account, last(&readAuth), "the page of someone who may send reads with their own, at once after an anonymous read")
	reads := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(readAuth)
	}
	before := reads()
	_, err = PreviewUpstreamSend(f.ctx, f.user, f.perm, repo, f.task(viaAccount))
	require.NoError(t, err)
	assert.Equal(t, before, reads(), "and then waits its turn")

	setBranch(t, f, forkTask.Branch, "")
	f.must(forked, AgentCommand{Op: OpClose})
	preview, err = PreviewUpstreamSend(f.ctx, f.user, f.perm, repo, f.task(forked))
	require.NoError(t, err)
	assert.Equal(t, "closed", preview.Blocker)
}
