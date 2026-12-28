// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/migrations"
)

// GitLab, on gitlab.com or self-hosted: a person signs in with
// an access token, which only goes to the GitLab it was made on, and a self-hosted GitLab's address passes the same
// allow and block lists as imports and mirrors (rule 13).

// gitlabCom is gitlab.com's address, which a sign-in keeps as an empty base_url; tests point it at a fake.
var gitlabCom = "https://gitlab.com"

// What a GitLab token can't do, as codes the page and the API name.
const (
	MissingGitLabAPI     = "gitlab_api"     // no api scope: it can't make projects or list groups
	MissingGitLabWrite   = "gitlab_write"   // neither api nor write_repository: it can't push
	MissingGitLabUnknown = "gitlab_unknown" // GitLab didn't say what the token may do (before GitLab 15.5)
)

// gitlabPersonal is the kind of every GitLab token: personal, group and project access tokens work alike.
const gitlabPersonal = "personal"

var (
	errGitLabUnauthorized = agentErr(http.StatusUnprocessableEntity, "token_refused", "GitLab refused the token")
	errGitLabNotFound     = agentErr(http.StatusNotFound, "not_found", "GitLab can't find it, or the sign-in can't see it")
	errGitLabAddress      = agentErr(http.StatusUnprocessableEntity, "invalid", "a self-hosted GitLab's address is https:// and its host name, like https://git.example.com")
	errGitLabScope        = agentErr(http.StatusUnprocessableEntity, "token_refused", "the token's scopes don't let it do this on GitLab: give it api, or read_api and write_repository")
	gitlabPathRe          = regexp.MustCompile(`^(/[A-Za-z0-9_~-][A-Za-z0-9._~-]*)*$`)
)

// gitlabBaseURL is a self-hosted GitLab's address as Anorak keeps it: https (http only when the admin allows it), the
// host lowercased, without user info, query, a default port or a trailing slash; a path prefix stays (a GitLab served
// under /gitlab). gitlab.com itself is "". The address must pass the server's allow and block lists for doer (rule 13).
func gitlabBaseURL(raw string, doer *user_model.User) (string, error) {
	base, err := normalizeGitLabBaseURL(raw)
	if err != nil || base == "" {
		return base, err
	}
	if err := migrations.IsMigrateURLAllowed(base, doer); err != nil {
		return "", agentErr(http.StatusUnprocessableEntity, "not_allowed", "this server doesn't allow reaching %s: its admin allows it in the [migrations] settings", gitlabLabel(base))
	}
	return base, nil
}

func normalizeGitLabBaseURL(raw string) (string, error) {
	return normalizeGitLabAddress(raw, setting.AnorakAgents.GitHostsAllowHTTP)
}

// normalizeGitLabAddress is normalizeGitLabBaseURL with or without plain http.
func normalizeGitLabAddress(raw string, allowHTTP bool) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 255 {
		return "", errGitLabAddress
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errGitLabAddress
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && (scheme != "http" || !allowHTTP) || u.Opaque != "" || u.User != nil || u.Hostname() == "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errGitLabAddress
	}
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if host == "gitlab.com" || host == "www.gitlab.com" {
		return "", nil
	}
	defaultPort := map[string]string{"https": "443", "http": "80"}[scheme]
	path := strings.TrimRight(u.EscapedPath(), "/")
	path = strings.TrimRight(strings.TrimSuffix(path, "/api/v4"), "/")
	if !gitlabPathRe.MatchString(path) || slices.Contains(strings.Split(path, "/"), "..") {
		return "", errGitLabAddress
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" && port != defaultPort {
		host += ":" + port
	}
	return scheme + "://" + host + path, nil
}

// gitlabAddress is the address of a GitLab: gitlab.com's for "".
func gitlabAddress(base string) string {
	if base == "" {
		return gitlabCom
	}
	return base
}

// gitlabLabel names a GitLab for people: its host name and path, without https://.
func gitlabLabel(base string) string {
	return strings.TrimPrefix(gitlabAddress(base), "https://")
}

// gitlabRefusals are GitLab's words for a refusal Anorak can say in its own; anything else is said without GitLab's
// text, which a self-hosted GitLab writes and could fill with anything.
var gitlabRefusals = []struct{ match, say string }{
	{"has already been taken", "that path is already taken there"},
	{"is reserved", "that path is reserved on GitLab"},
	{"can contain only", "GitLab doesn't take that path"},
	{"must not start or end with", "GitLab doesn't take that path"},
	{"cannot end with", "GitLab doesn't take that path"},
	{"You cannot create projects", "the sign-in may not make projects there"},
	{"Namespace is not valid", "the sign-in may not make projects there"},
	{"protected branch", "the branch is protected on GitLab"},
}

// gitlabRefusal says a GitLab refusal in Anorak's words.
func gitlabRefusal(body []byte, status int) string {
	text := strings.ToLower(string(body))
	for _, r := range gitlabRefusals {
		if strings.Contains(text, strings.ToLower(r.match)) {
			return r.say
		}
	}
	return fmt.Sprintf("GitLab answered %d", status)
}

// gitlabClient calls a GitLab's API with a person's token: at most 1 MiB an answer, within 30 seconds, never following
// a redirect, and never using an answer that carries the token. The address is checked against the allow and block lists before every call, and again when
// each connection is made, so a name that changes where it points after the check can't reach the server's network.
type gitlabClient struct {
	base       string // "" for gitlab.com
	token      string
	doer       *user_model.User // whom the address is checked for: the signed-in person, or the publisher
	notFoundOK bool             // a GET GitLab can't find answers errGitLabNotFound, not a refusal of the token
}

func gitlabHTTP() *http.Client {
	transport := migrations.NewMigrationHTTPTransport()
	transport.DisableKeepAlives = true // a new transport each time: the lists may have changed
	return &http.Client{
		Timeout:   30 * time.Second,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse // its address could carry the token
		},
	}
}

func (c *gitlabClient) get(ctx context.Context, path string, v any) (http.Header, error) {
	return c.send(ctx, http.MethodGet, path, nil, v)
}

// send calls the API, with a JSON body when in isn't nil.
func (c *gitlabClient) send(ctx context.Context, method, path string, in, v any) (http.Header, error) {
	base := gitlabAddress(c.base)
	if c.base != "" {
		if err := migrations.IsMigrateURLAllowed(base, c.doer); err != nil {
			return nil, agentErr(http.StatusConflict, "not_allowed", "this server doesn't allow reaching %s", gitlabLabel(c.base))
		}
	}
	var payload io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+"/api/v4"+path, payload)
	if err != nil {
		return nil, err
	}
	if c.token != "" { // without one, public projects still answer
		req.Header.Set("PRIVATE-TOKEN", c.token)
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := gitlabHTTP().Do(req)
	if err != nil {
		return nil, agentErr(http.StatusBadGateway, "upstream_unreachable", "GitLab at %s didn't answer, or answered from somewhere this server may not reach", gitlabLabel(c.base))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	if err != nil {
		return nil, err
	}
	what, _, _ := strings.Cut(path, "?")
	switch {
	case c.token != "" && bytes.Contains(body, []byte(c.token)):
		return nil, agentErr(http.StatusBadGateway, "upstream_failed", "GitLab at %s sent the token back in its answer: Anorak didn't use it", gitlabLabel(c.base))
	case resp.StatusCode >= 300 && resp.StatusCode <= 399:
		return nil, agentErr(http.StatusBadGateway, "upstream_unreachable", "GitLab at %s answered with a redirect: sign in with the address it moved to", gitlabLabel(c.base))
	case resp.StatusCode == http.StatusUnauthorized:
		return nil, errGitLabUnauthorized
	case resp.StatusCode == http.StatusForbidden && gitlabError(body) == "insufficient_scope":
		return nil, errGitLabScope
	case resp.StatusCode == http.StatusNotFound && method == http.MethodGet && c.notFoundOK:
		return nil, errGitLabNotFound
	case resp.StatusCode == http.StatusNotFound && method == http.MethodGet:
		return nil, agentErr(http.StatusUnprocessableEntity, "token_refused", "the token can't read %s on GitLab", what)
	case resp.StatusCode == http.StatusTooManyRequests || resp.Header.Get("RateLimit-Remaining") == "0":
		return nil, agentErr(http.StatusServiceUnavailable, "rate_limited", "GitLab's rate limit is reached: try again in a few minutes")
	case resp.StatusCode == http.StatusForbidden:
		return nil, agentErr(http.StatusUnprocessableEntity, "token_refused", "GitLab refused the token (403): check what its account may do there")
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusConflict || resp.StatusCode == http.StatusUnprocessableEntity:
		return nil, agentErr(http.StatusConflict, "upstream_refused", "GitLab refused it: %s", gitlabRefusal(body, resp.StatusCode))
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return nil, agentErr(http.StatusBadGateway, "upstream_failed", "GitLab answered %d", resp.StatusCode)
	case v == nil || len(body) == 0:
		return resp.Header, nil
	}
	if err := json.Unmarshal(body, v); err != nil {
		return nil, agentErr(http.StatusBadGateway, "upstream_failed", "GitLab at %s gave an answer Anorak can't read: is it a GitLab?", gitlabLabel(c.base))
	}
	if decoded, err := json.Marshal(v); err != nil || c.token != "" && bytes.Contains(decoded, []byte(c.token)) { // escaped in the answer
		return nil, agentErr(http.StatusBadGateway, "upstream_failed", "GitLab at %s sent the token back in its answer: Anorak didn't use it", gitlabLabel(c.base))
	}
	return resp.Header, nil
}

// gitlabError is the error code of a GitLab error answer, such as insufficient_scope.
func gitlabError(body []byte) string {
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &e)
	return e.Error
}

var gitlabUsernameRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,254}$`)

// checkGitLabToken checks a person's GitLab token with the GitLab it was made on: GitLab must take it, and what it
// can't do is said rather than refused (rule 3).
func checkGitLabToken(ctx context.Context, base, token string, doer *user_model.User) (*accountToken, error) {
	if len(token) < 8 || len(token) > 255 || strings.ContainsAny(token, " \t\r\n") {
		return nil, refuseAuth("that isn't a GitLab token")
	}
	c := &gitlabClient{base: base, token: token, doer: doer}
	var user struct {
		Username string `json:"username"`
	}
	if _, err := c.get(ctx, "/user", &user); err != nil {
		return nil, err // errGitLabScope: no api, read_api or read_user
	}
	if !gitlabUsernameRe.MatchString(user.Username) {
		return nil, agentErr(http.StatusBadGateway, "upstream_failed", "GitLab at %s didn't say whose token it is: is it a GitLab?", gitlabLabel(base))
	}
	t := &accountToken{kind: gitlabPersonal, login: user.Username, missing: []string{}}
	var self struct {
		Scopes    []string `json:"scopes"`
		ExpiresAt string   `json:"expires_at"`
	}
	c.notFoundOK = true
	if _, err := c.get(ctx, "/personal_access_tokens/self", &self); errors.Is(err, errGitLabNotFound) || errors.Is(err, errGitLabScope) {
		t.missing = append(t.missing, MissingGitLabUnknown) // before GitLab 15.5, or a scope that can't read it
		return t, nil
	} else if err != nil {
		return nil, err
	}
	if !slices.Contains(self.Scopes, "api") {
		t.missing = append(t.missing, MissingGitLabAPI)
		if !slices.Contains(self.Scopes, "write_repository") {
			t.missing = append(t.missing, MissingGitLabWrite)
		}
	}
	if day, err := time.Parse(time.DateOnly, self.ExpiresAt); err == nil {
		t.expires = timeutil.TimeStamp(day.Unix())
	}
	return t, nil
}

// GitLabTokenLink is a GitLab's new-token page with Anorak's name and the api and write_repository scopes filled in.
func GitLabTokenLink(base string) string {
	name := util.TruncateRunes("Anorak "+setting.AppDomain, 40)
	return gitlabAddress(base) + "/-/user_settings/personal_access_tokens?" + url.Values{"name": {name}, "scopes": {"api,write_repository"}}.Encode()
}
