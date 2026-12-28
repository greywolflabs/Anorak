// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/secretscan"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/json"
	"gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// drivePublishes keeps off a publish queue and sweep another test's Init started: the test pushes and sweeps by itself.
func drivePublishes(t *testing.T) {
	t.Cleanup(test.MockVariableValue(&publishQueue, nil))
	publishSweepPaused.Store(true)
	t.Cleanup(func() { publishSweepPaused.Store(false) })
}

// TestPublish: an admin publishes repo1 to a new GitHub repository; the default branch and tags go, nothing else; a
// change pushes; the public check stops a key until it's marked not a secret, and an admin can skip a check that
// couldn't run; commits GitHub has that Anorak doesn't pause it, a moved tag is named; a rename follows, a deleted
// repository pauses until Publish again; never two writers, and the token never shows.
func TestPublish(t *testing.T) {
	f := newAgentsFixture(t)
	drivePublishes(t)
	ctx, repo, admin := f.ctx, f.repo, f.user
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.Publish), new(anorak_model.PublishException), new(anorak_model.GitHostSignIn), new(repo_model.PushMirror)))
	const token = "ghp_publishtoken1234"
	enc, err := secret.EncryptSecret(setting.SecretKey, token)
	require.NoError(t, err)
	require.NoError(t, anorak_model.SaveGitHostSignIn(ctx, &anorak_model.GitHostSignIn{UserID: admin.ID, Host: GitHostGitHub, Kind: "classic", TokenEnc: enc, TokenHint: "1234", Login: "tj"}))

	dir := t.TempDir()
	t.Cleanup(test.MockVariableValue(&upstreamGit, "file://"+dir+"/"))
	gitIn := func(gitDir, stdin string, args ...string) string {
		t.Helper()
		out, _, err := gitcmd.NewCommand(gitcmd.ToTrustedCmdArgs(args)...).WithDir(gitDir).WithStdinBytes([]byte(stdin)).RunStdString(ctx)
		require.NoError(t, err, args)
		return strings.TrimSpace(out)
	}
	g := func(gitDir string, args ...string) string { t.Helper(); return gitIn(gitDir, "", args...) }
	local := gitrepo.RepoLocalPath(repo)
	master := g(local, "rev-parse", "refs/heads/master")
	t.Cleanup(func() { // the test's context is done by now
		_, _, err := gitcmd.NewCommand("update-ref", "refs/heads/master").AddDynamicArguments(master).WithDir(local).RunStdString(context.Background())
		assert.NoError(t, err)
		_, _, _ = gitcmd.NewCommand("update-ref", "-d", "refs/tags/moved").WithDir(local).RunStdString(context.Background())
	})
	// commit makes a commit on parent holding one file, without moving any ref
	commit := func(parent, file, content string) string {
		blob := gitIn(local, content, "hash-object", "-w", "--stdin")
		tree := gitIn(local, "100644 blob "+blob+"\t"+file+"\n", "mktree")
		return g(local, "commit-tree", tree, "-p", parent, "-m", "change "+file)
	}
	setMaster := func(sha string) {
		g(local, "update-ref", "refs/heads/master", sha)
		queuePublishRef(ctx, repo, git.RefNameFromBranch("master"), sha)
	}

	var mu sync.Mutex
	hosted := map[string]*githubRepo{} // by lower-case owner/name
	var urls []string
	nextID := int64(100)
	host := func(owner, name string, private bool) *githubRepo {
		nextID++
		gr := &githubRepo{ID: nextID, Name: name, Private: private, DefaultBranch: "main"}
		gr.Owner.Login, gr.Permissions.Push = owner, true
		hosted[strings.ToLower(owner+"/"+name)] = gr
		g(dir, "init", "--bare", "--quiet", filepath.Join(owner, name+".git"))
		return gr
	}
	byID := func(id int64) *githubRepo {
		for _, gr := range hosted {
			if gr.ID == id {
				return gr
			}
		}
		return nil
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		urls = append(urls, r.URL.String())
		reply := func(v any) {
			if v == nil || v == (*githubRepo)(nil) {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(v)
		}
		var in struct {
			Name          string `json:"name"`
			Private       bool   `json:"private"`
			DefaultBranch string `json:"default_branch"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		path := r.URL.Path
		switch {
		case path == "/user":
			reply(map[string]string{"login": "tj"})
		case path == "/user/orgs":
			reply([]map[string]string{{"login": "acme"}})
		case path == "/user/repos" && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			reply(host("tj", in.Name, in.Private))
		case strings.HasPrefix(path, "/orgs/") && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			reply(host(strings.Split(path, "/")[2], in.Name, in.Private))
		case strings.HasPrefix(path, "/repositories/"):
			id, _ := strconv.ParseInt(strings.TrimPrefix(path, "/repositories/"), 10, 64)
			reply(byID(id))
		case strings.HasPrefix(path, "/repos/") && r.Method == http.MethodPatch:
			gr := hosted[strings.ToLower(strings.TrimPrefix(path, "/repos/"))]
			gr.DefaultBranch = in.DefaultBranch
			reply(gr)
		case strings.HasPrefix(path, "/repos/"):
			reply(hosted[strings.ToLower(strings.TrimPrefix(path, "/repos/"))])
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(test.MockVariableValue(&githubAPI, srv.URL))

	state := func() *api.PublishState {
		t.Helper()
		s, err := GetPublishState(ctx, admin, repo)
		require.NoError(t, err)
		assert.NotContains(t, s.Message, token)
		return s
	}
	run := func() *api.PublishState { t.Helper(); require.NoError(t, runPublish(ctx, repo.ID)); return state() }
	theirs := func(owner, name, ref string) string {
		out, _, _ := gitcmd.NewCommand("rev-parse", "--verify", "--quiet").AddDynamicArguments(ref).WithDir(filepath.Join(dir, owner, name+".git")).RunStdString(ctx)
		return strings.TrimSpace(out)
	}
	pushNow := func(skipCheck bool) {
		t.Helper()
		_, err := PushNow(ctx, admin, repo, skipCheck)
		require.NoError(t, err)
	}

	// who may publish, and where
	other := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	_, err = PublishOwners(ctx, other, repo, "", "")
	assertAgentErr(t, err, "forbidden")
	owners, err := PublishOwners(ctx, admin, repo, "", "")
	require.NoError(t, err)
	assert.Equal(t, []any{"account", "tj", []string{"tj", "acme"}}, []any{owners.SignIn, owners.Login, owners.Owners})
	target, err := CheckPublishTarget(ctx, admin, repo, GitHostGitHub, "", "tj", "app")
	require.NoError(t, err)
	assert.Equal(t, []any{"new", true}, []any{target.Status, target.OK})

	host("acme", "theirs", false)
	g(local, "push", "--quiet", "file://"+filepath.Join(dir, "acme", "theirs.git"), commit(master, "x.txt", "theirs")+":refs/heads/main")
	target, err = CheckPublishTarget(ctx, admin, repo, GitHostGitHub, "", "acme", "theirs")
	require.NoError(t, err)
	assert.Equal(t, []any{false, "not_empty"}, []any{target.OK, target.Reason})

	host("acme", "shared", false)
	require.NoError(t, db.Insert(ctx, &anorak_model.Publish{RepoID: 2, Host: GitHostGitHub, HostRepoID: hosted["acme/shared"].ID, Owner: "acme", Name: "shared", Sync: PublishSyncDefault, State: publishPublished}))
	target, err = CheckPublishTarget(ctx, admin, repo, GitHostGitHub, "", "acme", "shared")
	require.NoError(t, err)
	assert.Equal(t, []any{false, "two_writers"}, []any{target.OK, target.Reason})
	assert.Contains(t, target.Message, "user2/repo2")

	host("tj", "mirrored", false)
	require.NoError(t, db.Insert(ctx, &repo_model.PushMirror{RepoID: repo.ID, RemoteName: "remote_mirror_x", RemoteAddress: "git@GitHub.com:tj/mirrored.git"}))
	target, err = CheckPublishTarget(ctx, admin, repo, GitHostGitHub, "", "tj", "mirrored")
	require.NoError(t, err)
	assert.Equal(t, []any{false, "push_mirror"}, []any{target.OK, target.Reason})
	require.NoError(t, db.TruncateBeans(ctx, new(repo_model.PushMirror)))
	require.NoError(t, db.Insert(ctx, &repo_model.PushMirror{RepoID: 2, RemoteName: "remote_mirror_y", RemoteAddress: "https://github.com/tj/old-mirrored"}))
	hosted["tj/old-mirrored"] = hosted["tj/mirrored"] // renamed since the mirror was added
	target, err = CheckPublishTarget(ctx, admin, repo, GitHostGitHub, "", "tj", "mirrored")
	require.NoError(t, err)
	assert.Equal(t, []any{false, "push_mirror"}, []any{target.OK, target.Reason})
	assert.Contains(t, target.Message, "another Anorak repository")
	delete(hosted, "tj/old-mirrored")
	require.NoError(t, db.TruncateBeans(ctx, new(repo_model.PushMirror)))

	repo.IsArchived = true
	_, err = Publish(ctx, admin, repo, api.PublishOption{Owner: "tj", Name: "app"})
	assertAgentErr(t, err, "archived")
	repo.IsArchived, repo.IsMirror = false, true
	_, err = Publish(ctx, admin, repo, api.PublishOption{Owner: "tj", Name: "app"})
	assertAgentErr(t, err, "pull_mirror")
	repo.IsMirror = false

	// the first push: the default branch and tags, never pull request refs, notes or other branches
	s, err := Publish(ctx, admin, repo, api.PublishOption{Owner: "tj", Name: "app"})
	require.NoError(t, err)
	assert.Equal(t, []any{true, "tj", "app", false, PublishSyncDefault, publishQueued}, []any{s.Published, s.Owner, s.Name, s.Private, s.Sync, s.State})
	_, err = Publish(ctx, admin, repo, api.PublishOption{Owner: "tj", Name: "again"})
	assertAgentErr(t, err, "already_published")
	s = run()
	assert.Equal(t, publishPublished, s.State, s.Message)
	assert.Equal(t, []any{"tj", "account", "user2", "user2"}, []any{s.PushesAs, s.PushesWith, s.PushesFor, s.Publisher})
	assert.NotNil(t, s.LastPush)
	assert.Equal(t, master, theirs("tj", "app", "refs/heads/master"))
	assert.Equal(t, master, theirs("tj", "app", "refs/tags/v1.1"))
	for _, ref := range []string{"refs/heads/branch2", "refs/pull/2/head", "refs/notes/commits"} {
		assert.Empty(t, theirs("tj", "app", ref), ref)
	}
	assert.Equal(t, "master", hosted["tj/app"].DefaultBranch)

	// a change to the default branch pushes; one to another branch waits for nothing
	queuePublishRef(ctx, repo, git.RefNameFromBranch("branch2"), master)
	row, _, err := anorak_model.GetPublish(ctx, repo.ID)
	require.NoError(t, err)
	assert.False(t, row.PushWanted)
	clean := commit(master, "notes.txt", "nothing to see\n")
	setMaster(clean)
	assert.Equal(t, publishPublished, run().State)
	assert.Equal(t, clean, theirs("tj", "app", "refs/heads/master"))

	// the public check holds a key until it's marked not a secret
	key := "aws_key = " + strings.Join([]string{"AKIA", "Z7Q2W4E6R8T0Y1U3"}, "")
	keyed := commit(clean, "config.env", key+"\n")
	setMaster(keyed)
	s = run()
	require.Equal(t, []any{publishPaused, publishSecrets}, []any{s.State, s.Reason})
	require.Len(t, s.Findings, 1)
	assert.Equal(t, api.PublishFinding{Rule: "aws-access-key", RuleName: "an AWS access key", Path: "config.env", Line: 1, Commit: keyed}, s.Findings[0])
	assert.Equal(t, clean, theirs("tj", "app", "refs/heads/master"))
	_, err = PushNow(ctx, admin, repo, true)
	assertAgentErr(t, err, "check_ran")
	_, err = MarkNotSecret(ctx, admin, repo, secretscan.Finding{Rule: "aws-access-key", Path: "config.env", Line: 1, Commit: clean})
	assertAgentErr(t, err, "not_found")
	_, err = MarkNotSecret(ctx, admin, repo, secretscan.Finding{Rule: "aws-access-key", Path: "config.env", Line: 1, Commit: keyed})
	require.NoError(t, err)
	pushNow(false)
	assert.Equal(t, publishPublished, run().State)
	assert.Equal(t, keyed, theirs("tj", "app", "refs/heads/master"))

	// a check that can't run pauses; an admin lets one push go without it
	restore := test.MockVariableValue(&publishScanOptions, secretscan.Options{MaxDuration: time.Nanosecond, MaxFileBytes: 1024, MaxFindings: 10})
	unchecked := commit(keyed, "more.txt", "more\n")
	setMaster(unchecked)
	s = run()
	restore()
	require.Equal(t, []any{publishPaused, publishCheckFailed}, []any{s.State, s.Reason})
	pushNow(true)
	assert.True(t, state().SkipCheckPending)
	s = run()
	assert.Equal(t, []any{publishPublished, "user2", false}, []any{s.State, s.SkippedCheckBy, s.SkipCheckPending})
	assert.Equal(t, unchecked, theirs("tj", "app", "refs/heads/master"))

	// commits on GitHub Anorak doesn't have pause it, nothing is pushed, the card lists them, and taking them in ends
	// it; a moved tag is named
	foreign := commit(unchecked, "github.txt", "made on GitHub\n")
	g(local, "push", "--quiet", "file://"+filepath.Join(dir, "tj", "app.git"), foreign+":refs/heads/master", unchecked+":refs/tags/moved")
	mine := commit(unchecked, "github.txt", "made in Anorak\n") // the same new file: they conflict
	setMaster(mine)
	g(local, "update-ref", "refs/tags/moved", mine)
	s = run()
	require.Equal(t, []any{publishPaused, publishDiverged}, []any{s.State, s.Reason})
	require.Len(t, s.Branches, 1)
	b := s.Branches[0]
	assert.Equal(t, []any{"master", mine, foreign, 1, false}, []any{b.Name, b.Ours, b.Theirs, b.CommitCount, b.FetchFailed})
	require.Len(t, b.Commits, 1)
	assert.Equal(t, []string{foreign, "change github.txt"}, []string{b.Commits[0].SHA, b.Commits[0].Summary})
	assert.Equal(t, "https://github.com/tj/app/compare/"+unchecked+"..."+foreign, b.CompareURL)
	assert.Empty(t, g(local, "for-each-ref", "--contains", foreign), "no ref of Anorak's holds GitHub's commits until they're brought in")
	assert.Equal(t, foreign, theirs("tj", "app", "refs/heads/master"))

	// Bring them in: only an admin, only for a branch that differs, only for what the card shows; a conflict or branch
	// protection leaves Anorak as it was and the card says why
	_, err = BringInPublished(ctx, other, repo, "master", "")
	assertAgentErr(t, err, "forbidden")
	_, err = BringInPublished(ctx, admin, repo, "branch2", "")
	assertAgentErr(t, err, "not_diverged")
	_, err = BringInPublished(ctx, admin, repo, "master", unchecked)
	assertAgentErr(t, err, "stale")
	s, err = BringInPublished(ctx, admin, repo, "master", foreign)
	require.NoError(t, err)
	assert.Equal(t, []any{publishPaused, notMergedConflict, []string{"github.txt"}}, []any{s.State, s.Branches[0].NotMerged, s.Branches[0].Conflicts})
	assert.Equal(t, mine, g(local, "rev-parse", "refs/heads/master"))
	setMaster(commit(unchecked, "anorak.txt", "made in Anorak\n")) // a change that merges cleanly
	s = run()
	require.Equal(t, publishDiverged, s.Reason)
	assert.Empty(t, s.Branches[0].NotMerged, "a new pause starts afresh")
	protected := &git_model.ProtectedBranch{RepoID: repo.ID, RuleName: "master"}
	require.NoError(t, db.Insert(ctx, protected))
	s, err = BringInPublished(ctx, admin, repo, "master", "")
	require.NoError(t, err)
	assert.Equal(t, notMergedProtected, s.Branches[0].NotMerged)
	assert.Contains(t, s.Branches[0].NotMergedMessage, "branch protection")
	_, err = db.DeleteByID[git_model.ProtectedBranch](ctx, protected.ID)
	require.NoError(t, err)

	setMaster(foreign) // as after `git pull` and a push to Anorak
	s = run()
	assert.Equal(t, []any{publishPublished, []string{"moved"}}, []any{s.State, s.TagsNotMoved})
	assert.Equal(t, unchecked, theirs("tj", "app", "refs/tags/moved"))

	// a push mirror never writes where Anorak publishes, also by another name
	added := 0
	addMirror := func(address string) error {
		return AddPushMirrorChecked(ctx, admin, address, func(_ context.Context) error { added++; return nil })
	}
	assertAgentErr(t, addMirror("https://github.com/TJ/app.git"), "published_there")
	hosted["tj/old-name"] = hosted["tj/app"]
	assertAgentErr(t, addMirror("git@github.com:tj/old-name"), "published_there")
	assertAgentErr(t, addMirror("https://github.com/tj/nowhere"), "published_unknown")
	require.NoError(t, addMirror("https://github.com/tj/mirrored"))
	require.NoError(t, addMirror("https://example.com/tj/app.git"))
	assert.Equal(t, 2, added)
	delete(hosted, "tj/old-name")

	// a rename on GitHub moves the address with it; a deleted repository pauses until Publish again
	gr := hosted["tj/app"]
	delete(hosted, "tj/app")
	gr.Name = "renamed"
	hosted["tj/renamed"] = gr
	require.NoError(t, os.Rename(filepath.Join(dir, "tj", "app.git"), filepath.Join(dir, "tj", "renamed.git")))
	renamed := commit(foreign, "after.txt", "after the rename\n")
	setMaster(renamed)
	s = run()
	assert.Equal(t, []any{publishPublished, "renamed"}, []any{s.State, s.Name})
	assert.Equal(t, renamed, theirs("tj", "renamed", "refs/heads/master"))
	delete(hosted, "tj/renamed")
	pushNow(false)
	s = run()
	assert.Equal(t, []any{publishPaused, publishHostGone, true}, []any{s.State, s.Reason, s.PublishAgainAllowed})
	_, err = PushNow(ctx, admin, repo, false)
	assertAgentErr(t, err, publishHostGone)
	s, err = Publish(ctx, admin, repo, api.PublishOption{Owner: "acme", Name: "private", Private: true, Sync: PublishSyncAll})
	require.NoError(t, err)
	assert.Equal(t, []any{"acme", "private", true, PublishSyncAll}, []any{s.Owner, s.Name, s.Private, s.Sync})
	assert.Equal(t, publishPublished, run().State)
	assert.Equal(t, renamed, theirs("acme", "private", "refs/heads/master"))
	assert.Equal(t, "master", hosted["acme/private"].DefaultBranch)
	assert.NotEmpty(t, theirs("acme", "private", "refs/heads/branch2"), "all branches")
	assert.Empty(t, theirs("acme", "private", "refs/pull/2/head"))

	// the person who published it is no longer an admin: it pauses
	_, err = db.GetEngine(ctx).Where("repo_id = ?", repo.ID).Cols("publisher_id").Update(&anorak_model.Publish{PublisherID: other.ID})
	require.NoError(t, err)
	pushNow(false)
	assert.Equal(t, []any{publishPaused, publishNoAdmin, true}, []any{run().State, state().Reason, state().TakeOverAllowed})

	// another admin takes it over with their own sign-in in one press, and becomes the publisher
	_, err = TakeOverPublish(ctx, other, repo)
	assertAgentErr(t, err, "forbidden")
	s, err = TakeOverPublish(ctx, admin, repo)
	require.NoError(t, err)
	assert.Equal(t, []any{publishQueued, "user2", "tj", "account", false}, []any{s.State, s.Publisher, s.PushesAs, s.PushesWith, s.TakeOverAllowed})
	assert.Equal(t, publishPublished, run().State)
	_, err = TakeOverPublish(ctx, admin, repo)
	assertAgentErr(t, err, "not_needed")
	_, err = ChangePublish(ctx, admin, repo, "sometimes", nil)
	assertAgentErr(t, err, "invalid")

	// a push the sweep took back can't save over what came after it
	row, _, err = anorak_model.GetPublish(ctx, repo.ID)
	require.NoError(t, err)
	claim := func() {
		_, err := db.GetEngine(ctx).ID(row.ID).Cols("state", "claimed_unix").Update(&anorak_model.Publish{State: publishPushing, ClaimedUnix: 1000})
		require.NoError(t, err)
	}
	claim()
	require.NoError(t, saveOutcome(ctx, &anorak_model.Publish{ID: row.ID, ClaimedUnix: 999}, &publishOutcome{state: publishPublished}))
	assert.Equal(t, publishPushing, state().State)
	require.NoError(t, sweepPublish(ctx))
	assert.Equal(t, publishQueued, state().State)

	// Stop publishing while a push runs cancels it and keeps the place on GitHub until it has ended
	claim()
	cancelled := false
	stale := registerPublishRun(row.ID, func() {})
	defer registerPublishRun(row.ID, func() { cancelled = true })()
	stale() // an earlier claimant ending leaves the current one's registration
	require.NoError(t, StopPublishing(ctx, admin, repo))
	assert.True(t, cancelled)
	assert.Equal(t, publishStopping, state().State)
	assertAgentErr(t, StopPublishing(ctx, admin, repo), "stopping")
	_, err = PushNow(ctx, admin, repo, false)
	assertAgentErr(t, err, "stopping")
	_, err = Publish(ctx, admin, repo, api.PublishOption{Owner: "tj", Name: "elsewhere"})
	assertAgentErr(t, err, "stopping")
	assertAgentErr(t, addMirror("https://github.com/acme/private.git"), "published_there")
	require.NoError(t, runPublish(ctx, repo.ID), "a stopping row isn't claimed")
	assert.Equal(t, publishStopping, state().State)

	// when it has ended (here: a server that stopped, taken back by the sweep) it is forgotten, with its not-a-secret marks
	require.NoError(t, sweepPublish(ctx))
	assert.False(t, state().Published)
	exceptions, err := anorak_model.ListPublishExceptions(ctx, repo.ID)
	require.NoError(t, err)
	assert.Empty(t, exceptions)
	assertAgentErr(t, StopPublishing(ctx, admin, repo), "not_published")

	// with no push running, Stop publishing forgets it at once
	_, err = Publish(ctx, admin, repo, api.PublishOption{Owner: "acme", Name: "private"})
	require.NoError(t, err)
	require.NoError(t, StopPublishing(ctx, admin, repo))
	assert.False(t, state().Published)

	for _, u := range urls {
		assert.NotContains(t, u, token)
	}
}

// TestGitHubAddress: a push mirror's address on github.com is read in every form git takes.
func TestHostMirrorPath(t *testing.T) {
	gitlabCom, selfHosted := &gitlabHost{}, &gitlabHost{c: gitlabClient{base: "https://git.example.com/gitlab"}}
	for _, c := range []struct {
		h          publishHost
		addr, want string
	}{
		{&githubHost{}, "https://github.com/tj/app", "tj/app"},
		{&githubHost{}, "https://user:pw@www.GitHub.com/tj/app.git/", "tj/app"},
		{&githubHost{}, "ssh://git@github.com/tj/app.GIT", "tj/app"},
		{&githubHost{}, "git@github.com:tj/app.git", "tj/app"},
		{&githubHost{}, "git://github.com/tj/app", "tj/app"},
		{&githubHost{}, "https://gitlab.com/tj/app", ""},
		{&githubHost{}, "https://github.com/tj", ""},
		{&githubHost{}, "file:///srv/tj/app.git", ""},
		{&githubHost{}, "github.com/tj/app", ""},
		{gitlabCom, "https://gitlab.com/acme/web/app.git", "acme/web/app"},
		{gitlabCom, "git@GitLab.com:tj/app.git", "tj/app"},
		{gitlabCom, "https://github.com/tj/app", ""},
		{gitlabCom, "https://gitlab.com/tj/app.atom", ""},
		{selfHosted, "https://git.example.com/gitlab/tj/app", "tj/app"},
		{selfHosted, "ssh://git@git.example.com/tj/app.git", "tj/app"},
		{selfHosted, "https://gitlab.com/tj/app", ""},
	} {
		owner, name, ok := hostMirrorPath(c.h, c.addr)
		assert.Equal(t, c.want != "", ok, c.addr)
		if ok {
			assert.Equal(t, c.want, owner+"/"+name, c.addr)
		}
	}
}
