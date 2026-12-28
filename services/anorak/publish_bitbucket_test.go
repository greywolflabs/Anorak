// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeBitbucketRepo is a repository on the fake Bitbucket.
type fakeBitbucketRepo struct {
	uuid, workspace, slug, project, mainbranch, permission string
	private                                                bool
}

// TestPublishBitbucket: an admin publishes repo1 to a workspace on Bitbucket with their own sign-in, into a project
// they pick: the owners are the workspaces the sign-in belongs to, the project list comes with the place check, the
// repository is made, pushed to and its main branch set; a rename on Bitbucket is followed by its UUID; read access is
// refused, a workspace that doesn't say lets it try; a branch restriction pauses it in Anorak's words; and a push
// mirror can't point at it by any of Bitbucket's addresses.
func TestPublishBitbucket(t *testing.T) {
	f := newAgentsFixture(t)
	drivePublishes(t)
	ctx, repo, admin := f.ctx, f.repo, f.user
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.Publish), new(anorak_model.GitHostSignIn), new(repo_model.PushMirror)))
	const token = "ATATTpublishtoken5678"

	dir := t.TempDir()
	g := func(gitDir string, args ...string) string {
		t.Helper()
		out, _, err := gitcmd.NewCommand(gitcmd.ToTrustedCmdArgs(args)...).WithDir(gitDir).RunStdString(ctx)
		require.NoError(t, err, args)
		return strings.TrimSpace(out)
	}
	local := gitrepo.RepoLocalPath(repo)
	master := g(local, "rev-parse", "refs/heads/master")

	var mu sync.Mutex
	workspaces := map[string]string{"acme": "{00000000-0000-4000-8000-00000000000a}", "tj": "{00000000-0000-4000-8000-00000000000b}", "locked": "{00000000-0000-4000-8000-00000000000c}"}
	repos := []*fakeBitbucketRepo{}
	n := 0
	add := func(ws, slug, permission string, private bool) *fakeBitbucketRepo {
		n++
		r := &fakeBitbucketRepo{uuid: fmt.Sprintf("{10000000-0000-4000-8000-%012d}", n), workspace: ws, slug: slug, permission: permission, private: private}
		repos = append(repos, r)
		g(dir, "init", "--bare", "--quiet", filepath.Join(ws, slug+".git"))
		return r
	}
	find := func(ws, key string) *fakeBitbucketRepo {
		for _, r := range repos {
			if ws == workspaces[r.workspace] && key == r.uuid || ws == r.workspace && key == r.slug {
				return r
			}
		}
		return nil
	}
	answer := func(r *fakeBitbucketRepo) map[string]any {
		out := map[string]any{"uuid": r.uuid, "full_name": r.workspace + "/" + r.slug, "is_private": r.private, "workspace": map[string]string{"uuid": workspaces[r.workspace]}}
		if r.mainbranch != "" {
			out["mainbranch"] = map[string]string{"name": r.mainbranch}
		}
		return out
	}
	var web string
	fakeBitbucket(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, "Bearer "+token, r.Header.Get("Authorization"))
		reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/2.0/"), "/")
		switch {
		case r.URL.Path == "/2.0/user":
			reply(map[string]string{"username": "tj"})
		case r.URL.Path == "/2.0/user/workspaces" && r.URL.Query().Get("page") == "":
			reply(map[string]any{"values": []any{
				map[string]any{"administrator": false, "workspace": map[string]string{"slug": "zeta"}},
				map[string]any{"administrator": true, "workspace": map[string]string{"slug": "tj"}},
			}, "next": web + "/2.0/user/workspaces?pagelen=100&page=2"})
		case r.URL.Path == "/2.0/user/workspaces":
			reply(map[string]any{"values": []any{map[string]any{"administrator": true, "workspace": map[string]string{"slug": "acme"}}}})
		case len(parts) == 5 && parts[0] == "user" && parts[3] == "permissions":
			if parts[2] == "locked" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			var values []any
			for _, rr := range repos {
				if rr.workspace == parts[2] && strings.Contains(r.URL.Query().Get("q"), rr.uuid) {
					values = append(values, map[string]any{"permission": rr.permission, "repository": map[string]string{"uuid": rr.uuid}})
				}
			}
			reply(map[string]any{"values": values})
		case len(parts) == 3 && parts[0] == "workspaces" && parts[2] == "projects":
			if parts[1] == "locked" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			reply(map[string]any{"values": []any{map[string]string{"key": "WEB", "name": "Web"}, map[string]string{"key": "OPS", "name": "Ops"}}})
		case len(parts) == 3 && parts[0] == "repositories":
			rr := find(parts[1], parts[2])
			switch r.Method {
			case http.MethodPost:
				var in struct {
					Name      string `json:"name"`
					IsPrivate bool   `json:"is_private"`
					Project   struct {
						Key string `json:"key"`
					} `json:"project"`
				}
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&in))
				if rr != nil {
					w.WriteHeader(http.StatusBadRequest)
					reply(map[string]any{"type": "error", "error": map[string]string{"message": "Repository with this Slug and Owner already exists."}})
					return
				}
				rr = add(parts[1], parts[2], "admin", in.IsPrivate)
				rr.project = in.Project.Key
			case http.MethodPut:
				var in struct {
					Mainbranch struct {
						Name string `json:"name"`
					} `json:"mainbranch"`
				}
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&in))
				if rr != nil {
					rr.mainbranch = in.Mainbranch.Name
				}
			}
			if rr == nil {
				w.WriteHeader(http.StatusNotFound)
				reply(map[string]any{"type": "error", "error": map[string]string{"message": "Repository " + parts[1] + "/" + parts[2] + " not found"}})
				return
			}
			reply(answer(rr))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	web = strings.TrimSuffix(bitbucketAPI, "/2.0")
	t.Cleanup(MockBitbucket(web, dir))
	enc, err := secret.EncryptSecret(setting.SecretKey, token)
	require.NoError(t, err)
	require.NoError(t, anorak_model.SaveGitHostSignIn(ctx, &anorak_model.GitHostSignIn{UserID: admin.ID, Host: GitHostBitbucket, Kind: bitbucketAPIToken, TokenEnc: enc, TokenHint: "5678", Login: "tj"}))

	owners, err := PublishOwners(ctx, admin, repo, "", "")
	require.NoError(t, err)
	assert.Equal(t, []api.PublishHost{{Host: GitHostBitbucket, Name: "Bitbucket", Address: "bitbucket.org", Login: "tj"}}, owners.Hosts)
	assert.Equal(t, []any{GitHostBitbucket, "account", []string{"acme", "tj", "zeta"}}, []any{owners.Host, owners.SignIn, owners.Owners})

	target, err := CheckPublishTarget(ctx, admin, repo, GitHostBitbucket, "", "acme", "app")
	require.NoError(t, err)
	assert.Equal(t, []any{"new", true, []api.PublishProject{{Key: "WEB", Name: "Web"}, {Key: "OPS", Name: "Ops"}}, false}, []any{target.Status, target.OK, target.Projects, target.ProjectsUnread})
	target, err = CheckPublishTarget(ctx, admin, repo, GitHostBitbucket, "", "locked", "app")
	require.NoError(t, err)
	assert.Equal(t, []any{"new", []api.PublishProject{}, true}, []any{target.Status, target.Projects, target.ProjectsUnread})

	for project, code := range map[string]string{"web key": "invalid"} {
		_, err = Publish(ctx, admin, repo, api.PublishOption{Host: GitHostBitbucket, Owner: "acme", Name: "app", Sync: PublishSyncDefault, Project: project})
		assertAgentErr(t, err, code)
	}
	s, err := Publish(ctx, admin, repo, api.PublishOption{Host: GitHostBitbucket, Owner: "acme", Name: "app", Private: true, Sync: PublishSyncDefault, Project: "WEB"})
	require.NoError(t, err)
	assert.Equal(t, []any{GitHostBitbucket, "Bitbucket"}, []any{s.Host, s.HostName})
	require.NoError(t, runPublish(ctx, repo.ID))
	s, err = GetPublishState(ctx, admin, repo)
	require.NoError(t, err)
	require.Equal(t, publishPublished, s.State, s.Message)
	assert.Equal(t, master, g(filepath.Join(dir, "acme", "app.git"), "rev-parse", "refs/heads/master"))
	made := find("acme", "app")
	assert.Equal(t, []any{"WEB", "master", true}, []any{made.project, made.mainbranch, made.private})
	row, _, err := anorak_model.GetPublish(ctx, repo.ID)
	require.NoError(t, err)
	assert.Equal(t, []any{workspaces["acme"] + "/" + made.uuid, BitbucketRepoID(made.uuid)}, []any{row.HostRepoKey, row.HostRepoID})

	// renamed on Bitbucket: the next push follows it by its UUID
	mu.Lock()
	made.slug = "app2"
	require.NoError(t, os.Rename(filepath.Join(dir, "acme", "app.git"), filepath.Join(dir, "acme", "app2.git")))
	mu.Unlock()
	_, err = PushNow(ctx, admin, repo, false)
	require.NoError(t, err)
	require.NoError(t, runPublish(ctx, repo.ID))
	s, err = GetPublishState(ctx, admin, repo)
	require.NoError(t, err)
	assert.Equal(t, []any{"acme", "app2", publishPublished}, []any{s.Owner, s.Name, s.State}, s.Message)

	for _, address := range []string{"https://bitbucket.org/acme/app2.git", "git@bitbucket.org:acme/app2.git", "ssh://git@altssh.bitbucket.org:443/ACME/app2.git"} {
		err = AddPushMirrorChecked(ctx, admin, address, func(context.Context) error { return nil })
		assertAgentErr(t, err, "published_there")
	}

	// a branch restriction refuses a new tag: paused, in Anorak's words
	hook := filepath.Join(dir, "acme", "app2.git", "hooks", "pre-receive")
	require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\necho 'Permission denied to update branch master.' >&2\nexit 1\n"), 0o700)) //nolint:gosec // a git hook must be executable
	g(local, "update-ref", "refs/tags/restricted", master)
	t.Cleanup(func() { _ = os.Remove(hook) })
	_, err = PushNow(ctx, admin, repo, false)
	require.NoError(t, err)
	require.NoError(t, runPublish(ctx, repo.ID))
	s, err = GetPublishState(ctx, admin, repo)
	require.NoError(t, err)
	assert.Equal(t, []string{"paused", publishPushRefused}, []string{s.State, s.Reason}, s.Message)
	assert.Contains(t, s.Message, "Branch restrictions")
	g(local, "update-ref", "-d", "refs/tags/restricted")

	// other repositories: read access can't push; a workspace that doesn't say lets it try; a project only for new ones
	mu.Lock()
	add("tj", "readonly", "read", true)
	add("tj", "shared", "write", false)
	add("locked", "unknown", "", true)
	mu.Unlock()
	target, err = CheckPublishTarget(ctx, admin, repo, GitHostBitbucket, "", "tj", "readonly")
	require.NoError(t, err)
	assert.Equal(t, []any{false, "no_push"}, []any{target.OK, target.Reason})
	target, err = CheckPublishTarget(ctx, admin, repo, GitHostBitbucket, "", "locked", "unknown")
	require.NoError(t, err)
	assert.Equal(t, []any{"existing_empty", true, true, []api.PublishProject(nil)}, []any{target.Status, target.OK, target.PushUnknown, target.Projects})
	target, err = CheckPublishTarget(ctx, admin, repo, GitHostBitbucket, "", "tj", "a b")
	require.NoError(t, err)
	assert.Equal(t, []any{false, "invalid"}, []any{target.OK, target.Reason})
	h, err := newPublishHost(GitHostBitbucket, "", token, admin)
	require.NoError(t, err)
	shared, err := h.repoByPath(ctx, "TJ", "Shared")
	require.NoError(t, err)
	assert.Equal(t, []any{false, true, false}, []any{shared.Private, shared.CanPush, shared.PushUnknown})
}

// TestBitbucketGitText: what git prints about Bitbucket shows only as a reason Anorak knows; compare links name the
// newer commits first.
func TestBitbucketGitText(t *testing.T) {
	token := "ATATT" + strings.Repeat("x", 10)
	h := &bitbucketHost{c: bitbucketClient{token: token}}
	for said, want := range map[string]string{
		"[remote rejected] (pre-receive hook declined)\nremote: Permission denied to update branch master.":         bitbucketBranchRestricted,
		"fatal: unable to access 'https://bitbucket.org/a/b.git/': Received HTTP code 403 from proxy after CONNECT": "this server's rules don't let it reach Bitbucket",
		"remote: " + token + " is not a thing": "Bitbucket gave a reason Anorak doesn't show",
	} {
		assert.Equal(t, want, h.gitText(said), said)
	}
	assert.Equal(t, "https://bitbucket.org/a/b/branches/compare/abc%0Ddef", h.compareURL("a", "b", "def", "abc"))
	assert.Equal(t, "https://bitbucket.org/a/b/commits/abc", h.compareURL("a", "b", "", "abc"))
	assert.NotContains(t, h.redact("https://"+bitbucketGitUser+":"+token+"@bitbucket.org/a/b.git"), token)
}
