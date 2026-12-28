// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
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

// TestPublishGitLab: an admin publishes repo1 to a group on a self-hosted GitLab with their own sign-in: the owners are
// the person and the groups the sign-in may make projects in; the project is made, pushed to and its default branch
// set; a move on GitLab is followed by its id; an internal project counts as public, one the sign-in can't push to or
// that GitLab says lives at another address is refused; and a push mirror can't point at it.
func TestPublishGitLab(t *testing.T) {
	f := newAgentsFixture(t)
	drivePublishes(t)
	ctx, repo, admin := f.ctx, f.repo, f.user
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.Publish), new(anorak_model.GitHostSignIn), new(repo_model.PushMirror)))
	const token = "glpat-publishtoken5678"

	dir := t.TempDir()
	t.Cleanup(test.MockVariableValue(&gitlabGitURL, func(_, owner, name string) string {
		return "file://" + filepath.Join(dir, owner, name+".git")
	}))
	g := func(gitDir string, args ...string) string {
		t.Helper()
		out, _, err := gitcmd.NewCommand(gitcmd.ToTrustedCmdArgs(args)...).WithDir(gitDir).RunStdString(ctx)
		require.NoError(t, err, args)
		return strings.TrimSpace(out)
	}
	local := gitrepo.RepoLocalPath(repo)
	master := g(local, "rev-parse", "refs/heads/master")

	var mu sync.Mutex
	var base string
	projects := map[int64]*gitlabProject{}
	nextID := int64(500)
	namespaces := map[string]int64{"acme": 7, "acme/web": 8}
	project := func(ns, path, visibility string, level int) *gitlabProject {
		nextID++
		p := &gitlabProject{ID: nextID, Path: path, WebURL: base + "/" + ns + "/" + path, Visibility: visibility}
		p.Namespace.FullPath = ns
		p.Permissions.Project = &struct {
			AccessLevel int `json:"access_level"`
		}{level}
		projects[p.ID] = p
		g(dir, "init", "--bare", "--quiet", filepath.Join(ns, path+".git"))
		return p
	}
	byPath := func(full string) *gitlabProject {
		for _, p := range projects {
			if strings.EqualFold(p.Namespace.FullPath+"/"+p.Path, full) {
				return p
			}
		}
		return nil
	}
	// the sign-in's role in each group, and who may make projects there
	groups := []struct {
		path, creation string
		level          int
	}{{"acme", "developer", 30}, {"acme/web", "maintainer", 40}, {"big", "owner", 40}, {"zeta", "developer", 30}}
	base = fakeGitLab(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, token, r.Header.Get("PRIVATE-TOKEN"))
		reply := func(v any) {
			if v == nil || v == (*gitlabProject)(nil) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"404 Project Not Found"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(v)
		}
		path := strings.TrimPrefix(r.URL.Path, "/api/v4")
		switch {
		case path == "/user":
			reply(map[string]string{"username": "tj"})
		case path == "/groups":
			level, _ := strconv.Atoi(r.URL.Query().Get("min_access_level"))
			page := r.URL.Query().Get("page")
			var out []map[string]string
			for i, gr := range groups {
				if gr.level >= level && (i < 3) == (page == "1") {
					out = append(out, map[string]string{"full_path": gr.path, "project_creation_level": gr.creation})
				}
			}
			if page == "1" {
				w.Header().Set("X-Next-Page", "2")
			}
			reply(out)
		case strings.HasPrefix(path, "/namespaces/"):
			if id, ok := namespaces[strings.TrimPrefix(path, "/namespaces/")]; ok {
				reply(map[string]int64{"id": id})
			} else {
				reply(nil)
			}
		case path == "/projects" && r.Method == http.MethodPost:
			var in struct {
				Path        string `json:"path"`
				Visibility  string `json:"visibility"`
				NamespaceID int64  `json:"namespace_id"`
			}
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&in))
			ns := "tj"
			for name, id := range namespaces {
				if id == in.NamespaceID {
					ns = name
				}
			}
			w.WriteHeader(http.StatusCreated)
			reply(project(ns, in.Path, in.Visibility, 50))
		case strings.HasPrefix(path, "/projects/"):
			key := strings.TrimPrefix(path, "/projects/")
			p := byPath(key)
			if id, err := strconv.ParseInt(key, 10, 64); err == nil {
				p = projects[id]
			}
			if r.Method == http.MethodPut && p != nil {
				var in struct {
					DefaultBranch string `json:"default_branch"`
				}
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&in))
				p.DefaultBranch = in.DefaultBranch
			}
			reply(p)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	enc, err := secret.EncryptSecret(setting.SecretKey, token)
	require.NoError(t, err)
	require.NoError(t, anorak_model.SaveGitHostSignIn(ctx, &anorak_model.GitHostSignIn{UserID: admin.ID, Host: GitHostGitLab, BaseURL: base, Kind: "personal", TokenEnc: enc, TokenHint: "5678", Login: "tj"}))

	owners, err := PublishOwners(ctx, admin, repo, "", "")
	require.NoError(t, err)
	assert.Equal(t, []api.PublishHost{{Host: GitHostGitLab, BaseURL: base, Name: "GitLab", Address: gitlabLabel(base), Login: "tj"}}, owners.Hosts)
	assert.Equal(t, []any{GitHostGitLab, base, "account", []string{"tj", "acme", "acme/web", "zeta"}}, []any{owners.Host, owners.BaseURL, owners.SignIn, owners.Owners})

	target, err := CheckPublishTarget(ctx, admin, repo, GitHostGitLab, base, "acme/web", "app")
	require.NoError(t, err)
	assert.Equal(t, []any{"new", true}, []any{target.Status, target.OK})

	s, err := Publish(ctx, admin, repo, api.PublishOption{Host: GitHostGitLab, BaseURL: base, Owner: "acme/web", Name: "app", Private: true, Sync: PublishSyncDefault})
	require.NoError(t, err)
	assert.Equal(t, []any{GitHostGitLab, base, "GitLab", base + "/acme/web/app"}, []any{s.Host, s.BaseURL, s.HostName, s.URL})
	require.NoError(t, runPublish(ctx, repo.ID))
	s, err = GetPublishState(ctx, admin, repo)
	require.NoError(t, err)
	require.Equal(t, publishPublished, s.State, s.Message)
	assert.Equal(t, master, g(filepath.Join(dir, "acme", "web", "app.git"), "rev-parse", "refs/heads/master"))
	assert.Equal(t, "master", byPath("acme/web/app").DefaultBranch)

	// moved to another group on GitLab: the next push follows it by its id
	mu.Lock()
	moved := byPath("acme/web/app")
	moved.Namespace.FullPath, moved.WebURL = "acme", base+"/acme/app"
	require.NoError(t, os.Rename(filepath.Join(dir, "acme", "web", "app.git"), filepath.Join(dir, "acme", "app.git")))
	mu.Unlock()
	_, err = PushNow(ctx, admin, repo, false)
	require.NoError(t, err)
	require.NoError(t, runPublish(ctx, repo.ID))
	s, err = GetPublishState(ctx, admin, repo)
	require.NoError(t, err)
	assert.Equal(t, []any{"acme", "app", publishPublished}, []any{s.Owner, s.Name, s.State}, s.Message)

	err = AddPushMirrorChecked(ctx, admin, "ssh://git@"+gitlabLabel(base)+"/acme/app.git", func(context.Context) error { return nil })
	assertAgentErr(t, err, "published_there")

	// another project: internal counts as public, no push or another address is refused
	mu.Lock()
	project("tj", "shared", "internal", 30)
	project("tj", "readonly", "private", 20)
	project("tj", "elsewhere", "private", 40).WebURL = "https://gitlab.example.com/tj/elsewhere"
	project("tj", "nowhere", "private", 40).WebURL = ""
	project("tj", "leaky", "private", 40).WebURL = "https://" + token + ".example.com/tj/leaky"
	project("tj", "broken", "private", 40).WebURL = "%zz.example"
	mu.Unlock()
	h, err := newPublishHost(GitHostGitLab, base, token, admin)
	require.NoError(t, err)
	shared, err := h.repoByPath(ctx, "tj", "shared")
	require.NoError(t, err)
	assert.Equal(t, []any{false, true}, []any{shared.Private, shared.CanPush})
	for name, reason := range map[string]string{"readonly": "no_push", "elsewhere": "other_address", "nowhere": "other_address", "broken": "other_address", "-x": "invalid"} {
		target, err = CheckPublishTarget(ctx, admin, repo, GitHostGitLab, base, "tj", name)
		require.NoError(t, err, name)
		assert.Equal(t, []any{false, reason}, []any{target.OK, target.Reason}, name)
		assert.NotContains(t, target.Message, "example", name) // the address GitLab gives isn't repeated
	}
	_, err = CheckPublishTarget(ctx, admin, repo, GitHostGitLab, base, "tj", "leaky")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), token)
}

// TestGitLabGitText: what git prints about a GitLab shows only as a reason Anorak knows, never in the GitLab's words.
func TestGitLabGitText(t *testing.T) {
	token := "glpat-" + strings.Repeat("x", 10)
	h := &gitlabHost{c: gitlabClient{base: "https://git.example.com", token: token}}
	for said, want := range map[string]string{
		"remote: GitLab: You are not allowed to push code to protected branches on this project.":                     "a protected branch on GitLab doesn't let the sign-in push there",
		"fatal: unable to access 'https://git.example.com/a/b.git/': Received HTTP code 403 from proxy after CONNECT": "this server's rules don't let it reach that GitLab",
		"remote: " + base64.StdEncoding.EncodeToString([]byte(token)) + " " + strings.Replace(token, "-", "- ", 1):    "GitLab gave a reason Anorak doesn't show",
	} {
		assert.Equal(t, want, h.gitText(said), said)
	}
}
