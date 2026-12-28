// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/proxy"
	"gitea.dev/modules/util"
	"gitea.dev/services/migrations"
)

// The Git hosts a repository publishes to: GitHub, GitLab on
// gitlab.com or self-hosted, and Bitbucket. A publish talks to
// its host only through publishHost.

// errHostRepoNotFound is the host not finding a repository, or the sign-in not seeing it.
var errHostRepoNotFound = errors.New("the host can't find the repository")

// hostRepo is a repository on a Git host as its API gives it.
type hostRepo struct {
	ID            int64
	Key           string // how the host finds it when its number doesn't: Bitbucket's {workspace uuid}/{repository uuid}
	Owner, Name   string // a GitLab owner is a namespace's full path: a person, or group/subgroup; a Bitbucket one a workspace
	Private       bool   // a GitLab internal project isn't: everyone signed in there sees it
	Archived      bool
	DefaultBranch string
	CanPush       bool
	PushUnknown   bool // the host didn't say whether the sign-in may push: the first push tells
	WebURL        string
}

// lookupKey is what repoByKey takes for the repository.
func (r *hostRepo) lookupKey() string {
	if r.Key != "" {
		return r.Key
	}
	return strconv.FormatInt(r.ID, 10)
}

// hostRepoIdentity is what makes a host repository the one it is: its number, or the UUID ending a Bitbucket key.
func hostRepoIdentity(key string) string {
	_, id, found := strings.Cut(key, "/")
	if !found {
		return strings.ToLower(key)
	}
	return strings.ToLower(id)
}

// publishRepoKey is the key a publish finds its host repository by.
func publishRepoKey(row *anorak_model.Publish) string {
	if row.HostRepoKey != "" {
		return row.HostRepoKey
	}
	return strconv.FormatInt(row.HostRepoID, 10)
}

// publishedThere reports whether the publish row is the host repository r.
func publishedThere(row *anorak_model.Publish, r *hostRepo) bool {
	return row.HostRepoID == r.ID && hostRepoIdentity(publishRepoKey(row)) == hostRepoIdentity(r.lookupKey())
}

// sameHostRepo reports whether two answers are the same host repository.
func sameHostRepo(a, b *hostRepo) bool {
	return a.ID == b.ID && hostRepoIdentity(a.lookupKey()) == hostRepoIdentity(b.lookupKey())
}

// publishHost is one Git host at one address, signed in with token (empty for none) and checked for doer (rule 13).
type publishHost interface {
	kind() string    // github, gitlab or bitbucket
	baseURL() string // a self-hosted GitLab's address; "" for github.com, gitlab.com and bitbucket.org
	name() string    // GitHub, GitLab or Bitbucket
	label() string   // github.com, gitlab.com, git.example.com, bitbucket.org
	repoWord() string
	validPath(owner, name string) bool
	repoByKey(ctx context.Context, key string) (*hostRepo, error) // by hostRepo.lookupKey, which renames keep
	repoByPath(ctx context.Context, owner, name string) (*hostRepo, error)
	owners(ctx context.Context, login string) ([]string, error)
	// project is a Bitbucket project's key, "" for the workspace's default; other hosts have none
	create(ctx context.Context, login, owner, name string, private bool, description, project string) (*hostRepo, error)
	setDefaultBranch(ctx context.Context, r *hostRepo, branch string) error
	sameHost(r *hostRepo) error // the repository is on this host as it calls itself (one GitLab under two addresses)
	allowed() error             // the server's lists let Anorak reach the host
	gitURL(owner, name string) string
	webURL(owner, name string) string
	compareURL(owner, name, base, theirs string) string
	lfsURL(owner, name string) string
	lfsTransport() *http.Transport
	gitEnv() []string   // signs git in with the token, as a header
	authHeader() string // the same header for Git LFS's batch call
	redact(s string) string
	gitText(s string) string // what git said about the host, as Anorak may show it
}

// newPublishHost is the host a publish row or a dialog names.
func newPublishHost(kind, base, token string, doer *user_model.User) (publishHost, error) {
	switch {
	case kind == GitHostGitHub && base == "":
		return &githubHost{token: token, doer: doer}, nil
	case kind == GitHostGitLab:
		return &gitlabHost{c: gitlabClient{base: base, token: token, doer: doer}}, nil
	case kind == GitHostBitbucket && base == "":
		return &bitbucketHost{c: bitbucketClient{token: token, doer: doer}}, nil
	}
	return nil, errGitHostUnknown
}

// hostDomain is the host name a host's addresses carry: github.com, gitlab.com, git.example.com, bitbucket.org (which
// altssh.bitbucket.org ends in).
func hostDomain(h publishHost) string {
	switch h.kind() {
	case GitHostGitHub:
		return "github.com"
	case GitHostBitbucket:
		return "bitbucket.org"
	}
	u, err := url.Parse(gitlabAddress(h.baseURL()))
	if err != nil {
		return h.label()
	}
	return u.Hostname()
}

// hostWord is what a host kind is called in messages.
func hostWord(kind string) string {
	switch kind {
	case GitHostGitLab:
		return "GitLab"
	case GitHostBitbucket:
		return "Bitbucket"
	}
	return "GitHub"
}

// mirrorAddress reads a git address in any form (https, http, ssh, git, scp-like git@host:o/n, with or without .git):
// its host name, lowercased, and its path.
func mirrorAddress(addr string) (host, path string, ok bool) {
	addr = strings.TrimSpace(addr)
	if !strings.Contains(addr, "://") {
		userHost, p, found := strings.Cut(addr, ":")
		if !found {
			return "", "", false
		}
		_, host, _ = strings.Cut(userHost, "@")
		if host == "" {
			host = userHost
		}
		path = p
	} else {
		u, err := url.Parse(addr)
		if err != nil || !slices.Contains([]string{"https", "http", "ssh", "git"}, strings.ToLower(u.Scheme)) {
			return "", "", false
		}
		host, path = u.Hostname(), u.Path
	}
	path = strings.Trim(path, "/")
	if strings.HasSuffix(strings.ToLower(path), ".git") {
		path = path[:len(path)-4]
	}
	return strings.ToLower(host), path, host != ""
}

// hostMirrorPath is owner/name of a push mirror's address on a host, when it points there.
func hostMirrorPath(h publishHost, addr string) (owner, name string, ok bool) {
	host, path, ok := mirrorAddress(addr)
	if !ok {
		return "", "", false
	}
	switch h.kind() {
	case GitHostGitHub:
		if host != "github.com" && host != "www.github.com" {
			return "", "", false
		}
	case GitHostBitbucket:
		if host != "bitbucket.org" && host != "www.bitbucket.org" && host != "altssh.bitbucket.org" {
			return "", "", false
		}
	default:
		u, err := url.Parse(gitlabAddress(h.baseURL()))
		if err != nil || host != strings.ToLower(u.Hostname()) && !(h.baseURL() == "" && host == "www.gitlab.com") {
			return "", "", false
		}
		if prefix := strings.Trim(u.Path, "/"); prefix != "" { // ssh addresses have no prefix; web ones do
			path = strings.TrimPrefix(path, prefix+"/")
		}
	}
	i := strings.LastIndex(path, "/")
	if i <= 0 || !h.validPath(path[:i], path[i+1:]) {
		return "", "", false
	}
	return path[:i], path[i+1:], true
}

// githubHost is github.com.
type githubHost struct {
	token string
	doer  *user_model.User
}

// githubRepo is a repository as GitHub's API gives it.
type githubRepo struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	HTMLURL       string `json:"html_url"`
	Private       bool   `json:"private"`
	Archived      bool   `json:"archived"`
	DefaultBranch string `json:"default_branch"`
	Owner         struct {
		Login string `json:"login"`
	} `json:"owner"`
	Permissions struct {
		Push bool `json:"push"`
	} `json:"permissions"`
}

func (r *githubRepo) host() *hostRepo {
	return &hostRepo{ID: r.ID, Owner: r.Owner.Login, Name: r.Name, Private: r.Private, Archived: r.Archived, DefaultBranch: r.DefaultBranch, CanPush: r.Permissions.Push, WebURL: r.HTMLURL}
}

func (h *githubHost) kind() string     { return GitHostGitHub }
func (h *githubHost) baseURL() string  { return "" }
func (h *githubHost) name() string     { return "GitHub" }
func (h *githubHost) label() string    { return "github.com" }
func (h *githubHost) repoWord() string { return "repository" }
func (h *githubHost) validPath(owner, name string) bool {
	return ownerNameRe.MatchString(owner) && ownerNameRe.MatchString(name)
}
func (h *githubHost) sameHost(*hostRepo) error { return nil }
func (h *githubHost) gitURL(owner, name string) string {
	return upstreamGit + owner + "/" + name + ".git"
}

func (h *githubHost) webURL(owner, name string) string {
	return "https://github.com/" + owner + "/" + name
}
func (h *githubHost) lfsURL(owner, name string) string { return publishLFSURL(owner, name) }
func (h *githubHost) lfsTransport() *http.Transport    { return &http.Transport{Proxy: proxy.Proxy()} }
func (h *githubHost) gitEnv() []string                 { return upstreamGitEnv(h.token) }
func (h *githubHost) authHeader() string               { return "Basic " + basicAuth(h.token) }
func (h *githubHost) redact(s string) string           { return redactUpstream(s, h.token) }
func (h *githubHost) gitText(s string) string          { return util.SanitizeCredentialURLs(h.redact(s)) }

func (h *githubHost) compareURL(owner, name, base, theirs string) string {
	return publishCompareURL(owner, name, base, theirs)
}

func (h *githubHost) allowed() error {
	if err := migrations.IsMigrateURLAllowed("https://github.com/", h.doer); err != nil {
		return agentErr(http.StatusConflict, publishNotAllowed, "this server doesn't allow reaching github.com")
	}
	return nil
}

func (h *githubHost) get(ctx context.Context, path string) (*hostRepo, error) {
	gr := &githubRepo{}
	_, err := (&githubClient{token: h.token, notFoundOK: true}).call(ctx, http.MethodGet, path, gr)
	if errors.Is(err, errGitHubNotFound) {
		return nil, errHostRepoNotFound
	} else if err != nil {
		return nil, err
	}
	return gr.host(), nil
}

func (h *githubHost) repoByKey(ctx context.Context, key string) (*hostRepo, error) {
	id, err := strconv.ParseInt(key, 10, 64)
	if err != nil {
		return nil, errHostRepoNotFound
	}
	return h.get(ctx, "/repositories/"+strconv.FormatInt(id, 10))
}

func (h *githubHost) repoByPath(ctx context.Context, owner, name string) (*hostRepo, error) {
	return h.get(ctx, "/repos/"+owner+"/"+name)
}

func (h *githubHost) owners(ctx context.Context, login string) ([]string, error) {
	out := []string{login}
	var orgs []struct {
		Login string `json:"login"`
	}
	if _, err := (&githubClient{token: h.token}).call(ctx, http.MethodGet, "/user/orgs?per_page=100", &orgs); err != nil {
		if ae, ok := errors.AsType[*AgentError](err); !ok || ae.Code != "token_refused" { // a fine-grained token may not list them: the owner is typed
			return nil, err
		}
	}
	for _, o := range orgs {
		out = append(out, o.Login)
	}
	return out, nil
}

func (h *githubHost) create(ctx context.Context, login, owner, name string, private bool, description, _ string) (*hostRepo, error) {
	path := "/user/repos"
	if !strings.EqualFold(owner, login) {
		path = "/orgs/" + owner + "/repos"
	}
	gr := &githubRepo{}
	_, err := (&githubClient{token: h.token}).send(ctx, http.MethodPost, path, map[string]any{
		"name": name, "private": private, "description": cutUTF8(description, 350), "auto_init": false,
	}, gr)
	if ae, ok := errors.AsType[*AgentError](err); ok && ae.Code == "upstream_refused" {
		return nil, agentErr(http.StatusConflict, "create_refused", "GitHub didn't make %s/%s (a repository with that name may exist that this sign-in can't use): %s", owner, name, ae.Msg)
	} else if err != nil {
		return nil, err
	}
	return gr.host(), nil
}

func (h *githubHost) setDefaultBranch(ctx context.Context, r *hostRepo, branch string) error {
	var updated githubRepo
	_, err := (&githubClient{token: h.token}).send(ctx, http.MethodPatch, "/repos/"+r.Owner+"/"+r.Name, map[string]string{"default_branch": branch}, &updated)
	return err
}

// gitlabHost is a GitLab, gitlab.com or self-hosted.
type gitlabHost struct {
	c gitlabClient
}

// gitlabProject is a project as GitLab's API gives it.
type gitlabProject struct {
	ID            int64  `json:"id"`
	Path          string `json:"path"`
	WebURL        string `json:"web_url"`
	Visibility    string `json:"visibility"`
	Archived      bool   `json:"archived"`
	DefaultBranch string `json:"default_branch"`
	Namespace     struct {
		FullPath string `json:"full_path"`
	} `json:"namespace"`
	Permissions struct {
		Project *struct {
			AccessLevel int `json:"access_level"`
		} `json:"project_access"`
		Group *struct {
			AccessLevel int `json:"access_level"`
		} `json:"group_access"`
	} `json:"permissions"`
}

// GitLab's access levels.
const (
	gitlabDeveloper  = 30
	gitlabMaintainer = 40
	gitlabOwner      = 50
)

func (p *gitlabProject) host() *hostRepo {
	level := 0
	if p.Permissions.Project != nil {
		level = p.Permissions.Project.AccessLevel
	}
	if p.Permissions.Group != nil {
		level = max(level, p.Permissions.Group.AccessLevel)
	}
	return &hostRepo{
		ID: p.ID, Owner: p.Namespace.FullPath, Name: p.Path, Private: p.Visibility == "private", Archived: p.Archived,
		DefaultBranch: p.DefaultBranch, CanPush: level >= gitlabDeveloper, WebURL: p.WebURL,
	}
}

// gitlabPartRe is one part of a GitLab path: a person, a group, a subgroup or a project.
var gitlabPartRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,254}$`)

func gitlabPart(s string) bool {
	lower := strings.ToLower(s)
	return gitlabPartRe.MatchString(s) && !strings.HasSuffix(lower, ".git") && !strings.HasSuffix(lower, ".atom") && !strings.HasSuffix(s, ".")
}

func (h *gitlabHost) kind() string     { return GitHostGitLab }
func (h *gitlabHost) baseURL() string  { return h.c.base }
func (h *gitlabHost) name() string     { return "GitLab" }
func (h *gitlabHost) label() string    { return gitlabLabel(h.c.base) }
func (h *gitlabHost) repoWord() string { return "project" }

func (h *gitlabHost) validPath(owner, name string) bool {
	parts := strings.Split(owner, "/")
	return len(parts) <= 20 && len(owner) <= 255 && !slices.ContainsFunc(parts, func(p string) bool { return !gitlabPart(p) }) && gitlabPart(name)
}

func (h *gitlabHost) gitURL(owner, name string) string {
	return gitlabGitURL(gitlabAddress(h.c.base), owner, name)
}

// gitlabGitURL is a project's git address; tests point it at a folder.
var gitlabGitURL = func(base, owner, name string) string { return base + "/" + owner + "/" + name + ".git" }

func (h *gitlabHost) webURL(owner, name string) string {
	return gitlabAddress(h.c.base) + "/" + owner + "/" + name
}

func (h *gitlabHost) compareURL(owner, name, base, theirs string) string {
	if base == "" {
		return h.webURL(owner, name) + "/-/commits/" + theirs
	}
	return h.webURL(owner, name) + "/-/compare/" + base + "..." + theirs
}

func (h *gitlabHost) lfsURL(owner, name string) string {
	return gitlabAddress(h.c.base) + "/" + owner + "/" + name + ".git/info/lfs"
}

// lfsTransport checks every LFS request against the server's lists when it connects: GitLab names where the objects go,
// and a self-hosted GitLab could name the server's own network.
func (h *gitlabHost) lfsTransport() *http.Transport { return migrations.NewMigrationHTTPTransport() }

func (h *gitlabHost) gitEnv() []string       { return upstreamGitEnvAs(gitlabGitUser, h.c.token) }
func (h *gitlabHost) authHeader() string     { return "Basic " + basicAuthAs(gitlabGitUser, h.c.token) }
func (h *gitlabHost) redact(s string) string { return redactUpstream(s, h.c.token) }

// gitText is only a reason Anorak knows: a GitLab writes what git prints, and could put the token there in any form.
func (h *gitlabHost) gitText(s string) string {
	lower := strings.ToLower(s)
	for _, r := range gitlabGitReasons {
		if strings.Contains(lower, r.match) {
			return r.say
		}
	}
	return "GitLab gave a reason Anorak doesn't show"
}

var gitlabGitReasons = []struct{ match, say string }{
	{"protected branch", "a protected branch on GitLab doesn't let the sign-in push there"},
	{"not allowed to push", "the sign-in may not push there"},
	{"pre-receive hook declined", "GitLab's pre-receive hook declined it"},
	{"non-fast-forward", "GitLab has commits Anorak doesn't"},
	{"fetch first", "GitLab has commits Anorak doesn't"},
	{"from proxy", "this server's rules don't let it reach that GitLab"},
	{"authentication failed", "GitLab refused the sign-in"},
	{"access denied", "GitLab refused the sign-in"},
	{"returned error: 401", "GitLab refused the sign-in"},
	{"returned error: 403", "GitLab refused the sign-in"},
	{"not found", "GitLab can't find the project, or the sign-in can't see it"},
	{"returned error: 404", "GitLab can't find the project, or the sign-in can't see it"},
	{"could not resolve host", "GitLab didn't answer"},
	{"connection refused", "GitLab didn't answer"},
	{"timed out", "GitLab didn't answer"},
	{"ssl", "GitLab's certificate wasn't accepted"},
	{"certificate", "GitLab's certificate wasn't accepted"},
}

func (h *gitlabHost) allowed() error {
	if err := migrations.IsMigrateURLAllowed(gitlabAddress(h.c.base), h.c.doer); err != nil {
		return agentErr(http.StatusConflict, publishNotAllowed, "this server doesn't allow reaching %s", h.label())
	}
	return nil
}

func (h *gitlabHost) sameHost(r *hostRepo) error {
	want := strings.ToLower(gitlabAddress(h.c.base)) + "/"
	if r.WebURL == "" {
		return agentErr(http.StatusConflict, "other_address", "%s didn't say where the project lives, so Anorak can't tell it's this GitLab", h.label())
	}
	if !strings.HasPrefix(strings.ToLower(r.WebURL), want) {
		return agentErr(http.StatusConflict, "other_address", "%s says the project lives at another address: sign in to that GitLab under the address it uses in Settings → AI → Git hosts and publish with that", h.label()) // its address isn't shown, it can carry anything
	}
	return nil
}

func (h *gitlabHost) get(ctx context.Context, path string) (*hostRepo, error) {
	p := &gitlabProject{}
	c := h.c
	c.notFoundOK = true
	_, err := c.get(ctx, path, p)
	if errors.Is(err, errGitLabNotFound) {
		return nil, errHostRepoNotFound
	} else if err != nil {
		return nil, err
	}
	return p.host(), nil
}

func (h *gitlabHost) repoByKey(ctx context.Context, key string) (*hostRepo, error) {
	id, err := strconv.ParseInt(key, 10, 64)
	if err != nil {
		return nil, errHostRepoNotFound
	}
	return h.get(ctx, "/projects/"+strconv.FormatInt(id, 10))
}

func (h *gitlabHost) repoByPath(ctx context.Context, owner, name string) (*hostRepo, error) {
	return h.get(ctx, "/projects/"+url.PathEscape(owner+"/"+name))
}

// gitlabGroupPages bounds how many pages of groups the owners list reads.
const gitlabGroupPages = 10

// owners is the person and the groups they may make projects in: GitLab lets a group say who may (its project
// creation level), so the groups are listed once for each access level that may matter.
func (h *gitlabHost) owners(ctx context.Context, login string) ([]string, error) {
	type group struct {
		FullPath             string `json:"full_path"`
		ProjectCreationLevel string `json:"project_creation_level"`
	}
	levels := map[int]map[string]group{}
	for _, level := range []int{gitlabDeveloper, gitlabMaintainer, gitlabOwner} {
		levels[level] = map[string]group{}
		for page := 1; page <= gitlabGroupPages; page++ {
			var groups []group
			header, err := h.c.get(ctx, fmt.Sprintf("/groups?min_access_level=%d&per_page=100&page=%d&order_by=path", level, page), &groups)
			if err != nil {
				if ae, ok := errors.AsType[*AgentError](err); ok && ae.Code == "token_refused" { // without api: the owner is typed
					return []string{login}, nil
				}
				return nil, err
			}
			for _, g := range groups {
				levels[level][g.FullPath] = g
			}
			if header.Get("X-Next-Page") == "" {
				break
			}
		}
	}
	need := map[string]int{"developer": gitlabDeveloper, "maintainer": gitlabMaintainer, "owner": gitlabOwner, "administrator": gitlabOwner + 1, "noone": gitlabOwner + 1}
	var paths []string
	for path, g := range levels[gitlabDeveloper] {
		level := need[g.ProjectCreationLevel]
		if level == 0 {
			level = gitlabMaintainer
		}
		if _, ok := levels[min(level, gitlabOwner)][path]; ok && level <= gitlabOwner {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	return append([]string{login}, paths...), nil
}

func (h *gitlabHost) create(ctx context.Context, login, owner, name string, private bool, description, _ string) (*hostRepo, error) {
	body := map[string]any{
		"name": name, "path": name, "visibility": map[bool]string{true: "private", false: "public"}[private],
		"description": cutUTF8(description, 2000), "initialize_with_readme": false,
	}
	if !strings.EqualFold(owner, login) {
		var ns struct {
			ID int64 `json:"id"`
		}
		c := h.c
		c.notFoundOK = true
		if _, err := c.get(ctx, "/namespaces/"+url.PathEscape(owner), &ns); errors.Is(err, errGitLabNotFound) {
			return nil, agentErr(http.StatusConflict, "create_refused", "GitLab has no group %s that the sign-in can see", owner)
		} else if err != nil {
			return nil, err
		}
		body["namespace_id"] = ns.ID
	}
	p := &gitlabProject{}
	_, err := h.c.send(ctx, http.MethodPost, "/projects", body, p)
	if ae, ok := errors.AsType[*AgentError](err); ok && ae.Code == "upstream_refused" {
		return nil, agentErr(http.StatusConflict, "create_refused", "GitLab didn't make %s/%s: %s", owner, name, strings.TrimPrefix(ae.Msg, "GitLab refused it: "))
	} else if err != nil {
		return nil, err
	}
	return p.host(), nil
}

func (h *gitlabHost) setDefaultBranch(ctx context.Context, r *hostRepo, branch string) error {
	_, err := h.c.send(ctx, http.MethodPut, "/projects/"+strconv.FormatInt(r.ID, 10), map[string]string{"default_branch": branch}, nil)
	return err
}
