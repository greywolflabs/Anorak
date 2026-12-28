// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

// A person's Git hosts (issue 1598, rules 3 and 17): they sign in to a
// host once on their account, and Send upstream and Publish use that sign-in when a repo has none of its own.

// The Git hosts, in the order the page lists them.
const (
	GitHostGitHub    = "github"
	GitHostGitLab    = "gitlab"
	GitHostBitbucket = "bitbucket"
)

var gitHostNames = []struct{ host, name string }{{GitHostGitHub, "GitHub"}, {GitHostGitLab, "GitLab"}, {GitHostBitbucket, "Bitbucket"}}

// What an account token can't do, as codes the page and the API name.
const (
	MissingPush         = "push"          // a classic token without repo or public_repo
	MissingPrivate      = "private"       // a classic token with public_repo only
	MissingWorkflow     = "workflow"      // a classic token without workflow
	MissingUnknownPerms = "unknown_perms" // a fine-grained token: GitHub doesn't show its account or permissions
)

var (
	errGitHostUnknown  = agentErr(http.StatusNotFound, "not_found", "no such Git host: github, gitlab or bitbucket")
	errGitHostBaseURL  = agentErr(http.StatusUnprocessableEntity, "invalid", "only GitLab takes an address (base_url) of its own")
	errGitHostNoSignIn = agentErr(http.StatusNotFound, "not_found", "you aren't signed in to this host")
	errGitHostChanged  = agentErr(http.StatusConflict, "changed", "the sign-in changed while it was checked: check it again")
)

// GitHost is a Git host as a person's Git hosts page shows it, with their sign-in to it.
type GitHost struct {
	Host, Name string
	BaseURL    string // a self-hosted GitLab's address; empty for github.com and gitlab.com
	Address    string // the host's name and path as people read it: github.com, gitlab.com, git.example.com
	Available  bool   // it can be signed in to: every host now
	SignedIn   bool
	Kind       string // fine_grained or classic on GitHub, personal on GitLab, api_token on Bitbucket
	TokenHint  string
	Login      string
	Missing    []string
	ExpiresAt  timeutil.TimeStamp
	CheckedAt  timeutil.TimeStamp
	CheckError string
}

// ListGitHosts is every Git host, with the person's sign-ins: GitHub, GitLab, each self-hosted GitLab they are signed in
// to, then Bitbucket.
func ListGitHosts(ctx context.Context, user *user_model.User) ([]*GitHost, error) {
	rows, err := anorak_model.ListGitHostSignIns(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	hosts := make([]*GitHost, 0, len(gitHostNames)+len(rows))
	for _, h := range gitHostNames {
		gh := &GitHost{Host: h.host, Name: h.name, Address: gitHostAddress(h.host, ""), Available: true}
		for _, row := range rows {
			if row.Host == h.host && row.BaseURL == "" {
				fillGitHost(gh, row)
			}
		}
		hosts = append(hosts, gh)
		if h.host != GitHostGitLab {
			continue
		}
		for _, row := range rows { // ordered by address
			if row.Host == GitHostGitLab && row.BaseURL != "" {
				self := &GitHost{Host: GitHostGitLab, Name: h.name, BaseURL: row.BaseURL, Address: gitlabLabel(row.BaseURL), Available: true}
				fillGitHost(self, row)
				hosts = append(hosts, self)
			}
		}
	}
	return hosts, nil
}

// GitLabAddress checks a self-hosted GitLab's address for doer and gives it as Anorak keeps it; "" is gitlab.com.
func GitLabAddress(raw string, doer *user_model.User) (string, error) {
	return gitlabBaseURL(raw, doer)
}

// PendingGitLab is a self-hosted GitLab the person is adding: its sign-in, before a token is kept.
func PendingGitLab(baseURL string) *GitHost {
	return &GitHost{Host: GitHostGitLab, Name: "GitLab", BaseURL: baseURL, Address: gitlabLabel(baseURL), Available: true}
}

// TokenLink is the host's new-token page, with Anorak's boxes ticked where the host lets a link tick them; GitHub has
// two (GitHubTokenLinks).
func (h *GitHost) TokenLink() string {
	switch h.Host {
	case GitHostGitLab:
		return GitLabTokenLink(h.BaseURL)
	case GitHostBitbucket:
		return BitbucketTokenLink()
	}
	return ""
}

// gitHostAddress is a host's address as people read it.
func gitHostAddress(host, baseURL string) string {
	switch host {
	case GitHostGitHub:
		return "github.com"
	case GitHostGitLab:
		return gitlabLabel(baseURL)
	}
	return "bitbucket.org"
}

// GetGitHost is one Git host at an address, with the person's sign-in to it; a self-hosted GitLab only once they are
// signed in to it.
func GetGitHost(ctx context.Context, user *user_model.User, host, baseURL string) (*GitHost, error) {
	hosts, err := ListGitHosts(ctx, user)
	if err != nil {
		return nil, err
	}
	for _, h := range hosts {
		if h.Host == host && h.BaseURL == baseURL {
			return h, nil
		}
	}
	if baseURL != "" && host == GitHostGitLab {
		return nil, errGitHostNoSignIn
	}
	return nil, errGitHostUnknown
}

// errGitHostTokenInAddress refuses an address that holds the token, before it goes anywhere.
var errGitHostTokenInAddress = agentErr(http.StatusUnprocessableEntity, "invalid", "the address has the token in it: give the GitLab's address alone")

// signInBaseURL is the kept address a sign-in is named by: "" for github.com and gitlab.com.
func signInBaseURL(host, raw string) (string, error) {
	switch {
	case strings.TrimSpace(raw) == "":
		return "", nil
	case host != GitHostGitLab:
		return "", errGitHostBaseURL
	}
	return normalizeGitLabBaseURL(raw)
}

// GitHostBaseURL is the address a sign-in to host is kept under for the base_url a person gave.
func GitHostBaseURL(host, raw string) (string, error) {
	return signInBaseURL(host, raw)
}

func fillGitHost(gh *GitHost, row *anorak_model.GitHostSignIn) {
	gh.SignedIn, gh.Kind, gh.TokenHint, gh.Login = true, row.Kind, row.TokenHint, row.Login
	gh.ExpiresAt, gh.CheckedAt, gh.CheckError = row.ExpiresUnix, row.CheckedUnix, row.CheckError
	gh.Missing = []string{}
	if row.Missing != "" {
		gh.Missing = strings.Split(row.Missing, ",")
	}
}

// availableHost refuses a host Anorak doesn't know.
func availableHost(host string) error {
	switch host {
	case GitHostGitHub, GitHostGitLab, GitHostBitbucket:
		return nil
	}
	return errGitHostUnknown
}

// checkHostToken checks a token with the host at baseURL for user.
func checkHostToken(ctx context.Context, user *user_model.User, host, baseURL, token string) (*accountToken, error) {
	switch host {
	case GitHostGitLab:
		return checkGitLabToken(ctx, baseURL, token, user)
	case GitHostBitbucket:
		return checkBitbucketToken(ctx, token, user)
	}
	return checkAccountToken(ctx, token)
}

// SetGitHostSignIn checks the person's token with the host and keeps it, encrypted, replacing any before it. A
// self-hosted GitLab is named by its address (rule 13), which is checked first.
func SetGitHostSignIn(ctx context.Context, user *user_model.User, host, baseURL, token string) error {
	if err := availableHost(host); err != nil {
		return err
	}
	if t := strings.TrimSpace(token); t != "" && strings.Contains(strings.ToLower(baseURL), strings.ToLower(t)) {
		return errGitHostTokenInAddress
	}
	if strings.TrimSpace(baseURL) != "" {
		if host != GitHostGitLab {
			return errGitHostBaseURL
		}
		var err error
		if baseURL, err = gitlabBaseURL(baseURL, user); err != nil {
			return err
		}
	}
	if host != GitHostGitLab {
		baseURL = ""
	}
	token = strings.TrimSpace(token)
	checked, err := checkHostToken(ctx, user, host, baseURL, token)
	if err != nil {
		return err
	}
	enc, err := secret.EncryptSecret(setting.SecretKey, token)
	if err != nil {
		return err
	}
	row := &anorak_model.GitHostSignIn{UserID: user.ID, Host: host, BaseURL: baseURL, TokenEnc: enc, TokenHint: token[len(token)-4:]}
	checked.fill(row)
	return anorak_model.SaveGitHostSignIn(ctx, row)
}

// CheckGitHostSignIn checks the person's kept token with the host again. The host refusing it is answered and also
// kept on the sign-in for the page to show; an outage or a rate limit is answered and changes nothing.
func CheckGitHostSignIn(ctx context.Context, user *user_model.User, host, baseURL string) error {
	if err := availableHost(host); err != nil {
		return err
	}
	baseURL, err := signInBaseURL(host, baseURL)
	if err != nil {
		return err
	}
	row, has, err := anorak_model.GetGitHostSignIn(ctx, user.ID, host, baseURL)
	if err != nil {
		return err
	} else if !has {
		return errGitHostNoSignIn
	}
	token, err := secret.DecryptSecret(setting.SecretKey, row.TokenEnc)
	if err != nil {
		return err
	}
	// only onto the token it checked, which a sign-in meanwhile replaces
	save := func(cols ...string) error {
		if n, err := db.GetEngine(ctx).ID(row.ID).Where("token_enc = ?", row.TokenEnc).Cols(cols...).Update(row); err != nil || n > 0 {
			return err
		}
		return errGitHostChanged
	}
	checked, err := checkHostToken(ctx, user, host, baseURL, token)
	refused, _ := errors.AsType[*AgentError](err)
	switch {
	case errors.Is(err, errGitHubUnauthorized) || errors.Is(err, errGitLabUnauthorized) || errors.Is(err, errBitbucketUnauthorized):
		row.CheckError = refused.Msg
		return cmp.Or(save("check_error"), err)
	case err != nil:
		return err
	}
	checked.fill(row)
	return save("kind", "login", "missing", "expires_unix", "checked_unix", "check_error")
}

// RemoveGitHostSignIn forgets the person's sign-in to the host; a self-hosted GitLab's address goes with it.
func RemoveGitHostSignIn(ctx context.Context, user *user_model.User, host, raw string) error {
	baseURL, err := signInBaseURL(host, raw)
	if errors.Is(err, errGitLabAddress) && host == GitHostGitLab {
		baseURL, err = normalizeGitLabAddress(raw, true) // kept while http was allowed: still removable
	}
	if err != nil {
		return err
	}
	if _, err := GetGitHost(ctx, user, host, baseURL); err != nil {
		return err
	}
	return anorak_model.DeleteGitHostSignIn(ctx, user.ID, host, baseURL)
}

// accountGitHubSignIn is the person's GitHub sign-in on their account, only while they can sign in to Anorak.
func accountGitHubSignIn(ctx context.Context, user *user_model.User) (token, login string, err error) {
	return accountSignIn(ctx, user, GitHostGitHub, "")
}

// accountSignIn is the person's sign-in to the host at baseURL on their account, only while they can sign in to Anorak.
func accountSignIn(ctx context.Context, user *user_model.User, host, baseURL string) (token, login string, err error) {
	if user == nil || !user.IsActive || user.ProhibitLogin || !user.IsIndividual() {
		return "", "", nil
	}
	row, has, err := anorak_model.GetGitHostSignIn(ctx, user.ID, host, baseURL)
	if err != nil || !has {
		return "", "", err
	}
	token, err = secret.DecryptSecret(setting.SecretKey, row.TokenEnc)
	return token, row.Login, err
}

// accountToken is what checking an account token found.
type accountToken struct {
	kind, login string
	missing     []string
	expires     timeutil.TimeStamp
}

func (t *accountToken) fill(row *anorak_model.GitHostSignIn) {
	row.Kind, row.Login, row.Missing, row.ExpiresUnix = t.kind, t.login, strings.Join(t.missing, ","), t.expires
	row.CheckedUnix, row.CheckError = timeutil.TimeStampNow(), ""
}

// checkAccountToken checks a GitHub personal access token for a person's account: GitHub must take it, and what it
// can't do is said rather than refused (rule 3). A classic token's scopes say it; a fine-grained token's account and
// permissions GitHub doesn't show. Unlike a repo's own token, it may reach any repositories.
func checkAccountToken(ctx context.Context, token string) (*accountToken, error) {
	if len(token) < 8 || len(token) > 255 || strings.ContainsAny(token, " \t\r\n") {
		return nil, refuseAuth("that isn't a GitHub token")
	}
	t := &accountToken{kind: upstreamFineGrained, missing: []string{}}
	switch {
	case strings.HasPrefix(token, "github_pat_"):
	case strings.HasPrefix(token, "ghp_"):
		t.kind = upstreamClassic
	default:
		return nil, refuseAuth("use a personal access token: classic (ghp_…) or fine-grained (github_pat_…)")
	}
	var user struct {
		Login string `json:"login"`
	}
	header, err := (&githubClient{token: token}).call(ctx, http.MethodGet, "/user", &user)
	if err != nil {
		return nil, err
	}
	t.login = user.Login
	t.expires = githubTokenExpiry(header.Get("github-authentication-token-expiration"))
	if t.kind == upstreamFineGrained {
		t.missing = append(t.missing, MissingUnknownPerms)
		return t, nil
	}
	scopes := strings.Split(strings.ReplaceAll(header.Get("X-OAuth-Scopes"), " ", ""), ",")
	switch {
	case !slices.Contains(scopes, "repo") && !slices.Contains(scopes, "public_repo"):
		t.missing = append(t.missing, MissingPush)
	case !slices.Contains(scopes, "repo"):
		t.missing = append(t.missing, MissingPrivate)
	}
	if !slices.Contains(scopes, "workflow") {
		t.missing = append(t.missing, MissingWorkflow)
	}
	return t, nil
}

// githubTokenExpiry reads GitHub's github-authentication-token-expiration header; 0 without one.
func githubTokenExpiry(v string) timeutil.TimeStamp {
	for _, layout := range []string{"2006-01-02 15:04:05 MST", "2006-01-02 15:04:05 -0700"} {
		if t, err := time.Parse(layout, strings.TrimSpace(v)); err == nil {
			return timeutil.TimeStamp(t.Unix())
		}
	}
	return 0
}

// GitHubTokenLinks are GitHub's new-token pages with the boxes Anorak needs ticked: a classic token with repo and
// workflow, and a fine-grained one with Contents, Administration and Workflows read and write, and Metadata read.
func GitHubTokenLinks() (classic, fineGrained string) {
	name := util.TruncateRunes("Anorak "+setting.AppDomain, 40)
	classic = "https://github.com/settings/tokens/new?" + url.Values{"scopes": {"repo,workflow"}, "description": {name}}.Encode()
	fineGrained = "https://github.com/settings/personal-access-tokens/new?" + url.Values{
		"name": {name}, "description": {"Lets Anorak at " + setting.AppURL + " send work to GitHub and publish repositories there."},
		"contents": {"write"}, "administration": {"write"}, "workflows": {"write"}, "metadata": {"read"},
	}.Encode()
	return classic, fineGrained
}
