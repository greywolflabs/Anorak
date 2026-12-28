// Copyright 2026 The Gitea Authors. All rights reserved.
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
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/proxy"
	"gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"

	"github.com/golang-jwt/jwt/v5"
)

// Send upstream: a repo imported from GitHub keeps its
// upstream, and how its admin lets Anorak sign in there, which only the server uses.

// githubAPI is GitHub's API, the only one an upstream token is sent to; tests point it at a fake.
var githubAPI = "https://api.github.com"

var (
	ownerNameRe   = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._-]{0,99})$`)
	errNoUpstream = agentErr(http.StatusConflict, "no_upstream", "this repository wasn't imported from GitHub")
	// errGitHubUnauthorized is GitHub answering 401: the token itself is refused, not rate limited or out of reach
	errGitHubUnauthorized = agentErr(http.StatusUnprocessableEntity, "token_refused", "GitHub refused the token")
	errGitHubNotFound     = agentErr(http.StatusNotFound, "not_found", "GitHub can't find it, or the sign-in can't see it")
)

// RepoUpstream is a repo's upstream as its settings show it.
type RepoUpstream struct {
	Owner, Name string // on github.com
	Kind        string // fine_grained, classic or app; empty without a way to sign in
	TokenHint   string
	TokenLogin  string // or the app's slug
	AppID       int64
	CheckedAt   timeutil.TimeStamp
	Fork        string // owner/name, when work goes to the owner's fork
	FetchedAt   timeutil.TimeStamp
	FetchError  string
}

// upstreamOf is the GitHub repo a repo was imported from, from its original URL: https://github.com/<owner>/<name>.
func upstreamOf(repo *repo_model.Repository) (owner, name string, ok bool) {
	if repo.OriginalServiceType != api.GithubService {
		return "", "", false
	}
	u, err := url.Parse(repo.OriginalURL)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") || u.User != nil {
		return "", "", false
	}
	parts := strings.Split(strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git"), "/")
	if len(parts) != 2 || !ownerNameRe.MatchString(parts[0]) || !ownerNameRe.MatchString(parts[1]) {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// GetRepoUpstream is the repo's upstream, which only a repo imported from GitHub has.
func GetRepoUpstream(ctx context.Context, repo *repo_model.Repository) (*RepoUpstream, bool, error) {
	owner, name, ok := upstreamOf(repo)
	if !ok {
		return nil, false, nil
	}
	u := &RepoUpstream{Owner: owner, Name: name}
	row, has, err := anorak_model.GetAgentUpstream(ctx, repo.ID)
	if err != nil {
		return nil, false, err
	}
	if !has {
		return u, true, nil
	}
	u.Kind, u.TokenHint, u.TokenLogin, u.CheckedAt, u.AppID = row.Kind, row.TokenHint, row.TokenLogin, row.TokenCheckedUnix, row.AppID
	u.FetchedAt, u.FetchError = row.FetchedUnix, row.FetchError
	if row.ForkOwner != "" {
		u.Fork = row.ForkOwner + "/" + row.ForkName
	}
	return u, true, nil
}

// UpstreamAuth is how a repo's admin lets Anorak sign in to its upstream: a personal access token, fine-grained or
// classic, or a GitHub App's ID and private key; and their fork (owner/name) when work goes there, not upstream.
type UpstreamAuth struct {
	Token  string
	AppID  int64
	AppKey string
	Fork   string
}

// SetRepoUpstreamAuth checks how Anorak is to sign in to the repo's upstream with GitHub and keeps it, secrets
// encrypted: it must be able to push to the target, the fork or else the upstream.
func SetRepoUpstreamAuth(ctx context.Context, repo *repo_model.Repository, auth UpstreamAuth) error {
	owner, name, ok := upstreamOf(repo)
	if !ok {
		return errNoUpstream
	}
	t := upstreamTarget{owner: owner, name: name, pushOwner: owner, pushName: name}
	if fork := strings.TrimSpace(auth.Fork); fork != "" {
		forkOwner, forkName, found := strings.Cut(fork, "/")
		if !found || !ownerNameRe.MatchString(forkOwner) || !ownerNameRe.MatchString(forkName) {
			return agentErr(http.StatusUnprocessableEntity, "invalid", "a fork is owner/name on GitHub")
		}
		t.pushOwner, t.pushName = forkOwner, forkName
	}
	row := &anorak_model.AgentUpstream{RepoID: repo.ID, TokenCheckedUnix: timeutil.TimeStampNow()}
	if t.pushOwner != owner || t.pushName != name {
		row.ForkOwner, row.ForkName = t.pushOwner, t.pushName
	}
	var secretText string
	switch token, key := strings.TrimSpace(auth.Token), strings.TrimSpace(auth.AppKey); {
	case token != "" && (auth.AppID > 0 || key != ""):
		return agentErr(http.StatusUnprocessableEntity, "invalid", "give a token or a GitHub App, not both")
	case token != "":
		kind, login, err := checkUpstreamToken(ctx, token, t)
		if err != nil {
			return err
		}
		row.Kind, row.TokenLogin, row.TokenHint, secretText = kind, login, token[len(token)-4:], token
	case auth.AppID > 0 && key != "":
		slug, installation, err := checkUpstreamApp(ctx, auth.AppID, key, t)
		if err != nil {
			return err
		}
		row.Kind, row.TokenLogin, row.AppID, row.InstallationID, secretText = upstreamApp, slug, auth.AppID, installation, key
	default:
		return agentErr(http.StatusUnprocessableEntity, "invalid", "give a token, or a GitHub App's ID and private key")
	}
	enc, err := secret.EncryptSecret(setting.SecretKey, secretText)
	if err != nil {
		return err
	}
	if row.Kind == upstreamApp {
		row.AppKeyEnc = enc
	} else {
		row.TokenEnc = enc
	}
	return saveUpstreamRow(ctx, row, upstreamAuthCols...) // the encrypted secret always differs, so an update finds the row
}

// RemoveRepoUpstreamAuth forgets how Anorak signs in to the repo's upstream.
func RemoveRepoUpstreamAuth(ctx context.Context, repo *repo_model.Repository) error {
	_, err := db.GetEngine(ctx).Where("repo_id = ?", repo.ID).Cols(upstreamAuthCols...).Update(&anorak_model.AgentUpstream{})
	return err
}

var upstreamAuthCols = []string{"kind", "token_enc", "token_hint", "token_login", "token_checked_unix", "app_id", "app_key_enc", "installation_id", "fork_owner", "fork_name"}

// saveUpstreamRow writes cols of the repo's upstream row, making it first if need be.
func saveUpstreamRow(ctx context.Context, row *anorak_model.AgentUpstream, cols ...string) error {
	if n, err := db.GetEngine(ctx).Where("repo_id = ?", row.RepoID).Cols(cols...).Update(row); err != nil || n > 0 {
		return err
	}
	if err := db.Insert(ctx, row); err != nil {
		if _, has, getErr := anorak_model.GetAgentUpstream(ctx, row.RepoID); getErr != nil || !has {
			return err
		}
		// another write inserted it meanwhile: this one wins
		_, err = db.GetEngine(ctx).Where("repo_id = ?", row.RepoID).Cols(cols...).Update(row)
		return err
	}
	return nil
}

// upstreamToken is the token Anorak signs in to GitHub with for the repo: its personal access token, or a new
// installation token of its app on the repo work is pushed to; empty without a sign-in.
func upstreamToken(ctx context.Context, row *anorak_model.AgentUpstream) (string, error) {
	switch {
	case row.Kind == "":
		return "", nil
	case row.Kind != upstreamApp:
		return secret.DecryptSecret(setting.SecretKey, row.TokenEnc)
	}
	key, err := secret.DecryptSecret(setting.SecretKey, row.AppKeyEnc)
	if err != nil {
		return "", err
	}
	jwtToken, err := appJWT(row.AppID, key)
	if err != nil {
		return "", err
	}
	var minted struct {
		Token string `json:"token"`
	}
	_, err = (&githubClient{token: jwtToken}).call(ctx, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", row.InstallationID), &minted)
	return minted.Token, err
}

// upstreamSigner is the sign-in an action uses with GitHub (rule 17): the repo's own, or a person's account sign-in.
type upstreamSigner struct {
	row    *anorak_model.AgentUpstream
	token  string // an account sign-in's; the repo's own comes from Token
	userID int64  // the person whose account sign-in it is; 0 for the repo's own, or none
	login  string // whom it signs in as, or the app's slug
	repo   bool   // the repo's own
}

// upstreamSignIn is how an action signs in to GitHub for the repo: the repo's own sign-in, which wins, else the
// account sign-in of doer, the person pressing it, never anyone else's; Anorak acting by itself passes no doer.
func upstreamSignIn(ctx context.Context, row *anorak_model.AgentUpstream, doer *user_model.User) (*upstreamSigner, error) {
	if row.Kind != "" {
		return &upstreamSigner{row: row, login: row.TokenLogin, repo: true}, nil
	}
	token, login, err := accountGitHubSignIn(ctx, doer)
	if err != nil || token == "" {
		return &upstreamSigner{}, err
	}
	return &upstreamSigner{token: token, userID: doer.ID, login: login}, nil
}

// signedIn reports whether there is a sign-in at all.
func (s *upstreamSigner) signedIn() bool { return s.repo || s.token != "" }

// Token is the token git and the API sign in with: an app's is made anew each time; empty signs in as nobody.
func (s *upstreamSigner) Token(ctx context.Context) (string, error) {
	if s.repo {
		return upstreamToken(ctx, s.row)
	}
	return s.token, nil
}

// How Anorak signs in to an upstream.
const (
	upstreamFineGrained = "fine_grained"
	upstreamClassic     = "classic"
	upstreamApp         = "app"
)

// upstreamTarget is a repo's upstream, and the repo work is pushed to: the upstream itself or a fork.
type upstreamTarget struct {
	owner, name         string
	pushOwner, pushName string
}

func refuseAuth(format string, args ...any) error {
	return agentErr(http.StatusUnprocessableEntity, "token_refused", format, args...)
}

// checkUpstreamToken checks a personal access token: a fine-grained one must reach no repo but the upstream and the
// fork, a classic one needs the repo or public_repo scope; either must be able to push to the target. It gives the
// token's kind and the login it signs in as.
func checkUpstreamToken(ctx context.Context, token string, t upstreamTarget) (string, string, error) {
	if len(token) > 255 || strings.ContainsAny(token, " \t\r\n") {
		return "", "", refuseAuth("that isn't a GitHub token")
	}
	kind := upstreamFineGrained
	switch {
	case strings.HasPrefix(token, "github_pat_"):
	case strings.HasPrefix(token, "ghp_"):
		kind = upstreamClassic
	default:
		return "", "", refuseAuth("use a personal access token: fine-grained (github_pat_…) or classic (ghp_…)")
	}
	c := &githubClient{token: token}
	var user struct {
		Login string `json:"login"`
	}
	header, err := c.call(ctx, http.MethodGet, "/user", &user)
	if err != nil {
		return "", "", err
	}
	scopes := strings.Split(strings.ReplaceAll(header.Get("X-OAuth-Scopes"), " ", ""), ",")
	if kind == upstreamClassic && !slices.Contains(scopes, "repo") && !slices.Contains(scopes, "public_repo") {
		return "", "", refuseAuth("the classic token needs the repo scope (public_repo for a public repository)")
	}
	var target struct {
		Permissions struct {
			Push bool `json:"push"`
		} `json:"permissions"`
	}
	if _, err := c.call(ctx, http.MethodGet, "/repos/"+t.pushOwner+"/"+t.pushName, &target); err != nil {
		return "", "", err
	}
	if !target.Permissions.Push {
		return "", "", refuseAuth("the token can't push to %s/%s", t.pushOwner, t.pushName)
	}
	if kind == upstreamFineGrained {
		var repos []struct {
			FullName string `json:"full_name"`
		}
		if _, err := c.call(ctx, http.MethodGet, "/user/repos?per_page=100&affiliation=owner,collaborator,organization_member", &repos); err != nil {
			return "", "", err
		}
		for _, r := range repos {
			if !strings.EqualFold(r.FullName, t.owner+"/"+t.name) && !strings.EqualFold(r.FullName, t.pushOwner+"/"+t.pushName) {
				return "", "", refuseAuth("the fine-grained token reaches other repositories too: give it access to this one only, or use a classic token")
			}
		}
	}
	return kind, user.Login, nil
}

// appInstallation is a GitHub App's installation on a repo, with what it may do there.
type appInstallation struct {
	ID          int64             `json:"id"`
	Permissions map[string]string `json:"permissions"`
}

// checkUpstreamApp checks a GitHub App: installed on the target with Contents write, and on the upstream with Pull
// requests write, and able to make an installation token. It gives the app's slug and its installation on the target;
// sending looks the upstream's installation up again, which a fork in another account has apart.
func checkUpstreamApp(ctx context.Context, appID int64, key string, t upstreamTarget) (string, int64, error) {
	jwtToken, err := appJWT(appID, key)
	if err != nil {
		return "", 0, err
	}
	c := &githubClient{token: jwtToken}
	var app struct {
		Slug string `json:"slug"`
	}
	// GitHub refusing is the app's doing; an outage is reported as it is
	refused := func(err error) bool {
		ae, ok := errors.AsType[*AgentError](err)
		return ok && ae.Code == "token_refused"
	}
	if _, err := c.call(ctx, http.MethodGet, "/app", &app); refused(err) {
		return "", 0, refuseAuth("GitHub didn't take the app's ID and key: check both, and this server's clock")
	} else if err != nil {
		return "", 0, err
	}
	installation := func(owner, name string, into *appInstallation) error {
		_, err := c.call(ctx, http.MethodGet, "/repos/"+owner+"/"+name+"/installation", into)
		if refused(err) {
			return refuseAuth("the app isn't installed on %s/%s", owner, name)
		}
		return err
	}
	var push, pulls appInstallation
	if err := installation(t.pushOwner, t.pushName, &push); err != nil {
		return "", 0, err
	}
	if push.Permissions["contents"] != "write" {
		return "", 0, refuseAuth("the app needs Contents read and write on %s/%s", t.pushOwner, t.pushName)
	}
	pulls = push
	if t.pushOwner != t.owner || t.pushName != t.name {
		if err := installation(t.owner, t.name, &pulls); err != nil {
			return "", 0, err
		}
	}
	if pulls.Permissions["pull_requests"] != "write" {
		return "", 0, refuseAuth("the app needs Pull requests read and write on %s/%s", t.owner, t.name)
	}
	var minted struct {
		Token string `json:"token"`
	}
	if _, err := c.call(ctx, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", push.ID), &minted); err != nil {
		return "", 0, err
	}
	if minted.Token == "" {
		return "", 0, refuseAuth("GitHub made no installation token for the app")
	}
	return app.Slug, push.ID, nil
}

// appJWT is the short-lived token a GitHub App signs with its private key to call GitHub as itself.
func appJWT(appID int64, key string) (string, error) {
	private, err := jwt.ParseRSAPrivateKeyFromPEM([]byte(key))
	if err != nil {
		return "", refuseAuth("the app's private key isn't a PEM RSA key")
	}
	now := time.Now()
	return jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.RegisteredClaims{
		IssuedAt:  jwt.NewNumericDate(now.Add(-time.Minute)), // GitHub's clock may be behind
		ExpiresAt: jwt.NewNumericDate(now.Add(9 * time.Minute)),
		Issuer:    strconv.FormatInt(appID, 10),
	}).SignedString(private)
}

// githubClient calls GitHub's API with an upstream token: at most 1 MiB an answer, within 30 seconds, never following a
// redirect elsewhere.
type githubClient struct {
	token      string
	notFoundOK bool // a GET GitHub can't find answers errGitHubNotFound, not a refusal of the token
}

var githubHTTP = &http.Client{
	Timeout:   30 * time.Second,
	Transport: &http.Transport{Proxy: proxy.Proxy()},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Host != via[0].URL.Host || req.URL.Scheme != via[0].URL.Scheme {
			return errors.New("GitHub redirected elsewhere")
		}
		return nil
	},
}

func (c *githubClient) call(ctx context.Context, method, path string, v any) (http.Header, error) {
	return c.send(ctx, method, path, nil, v)
}

// send is call with a JSON body.
func (c *githubClient) send(ctx context.Context, method, path string, in, v any) (http.Header, error) {
	var payload io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, githubAPI+path, payload)
	if err != nil {
		return nil, err
	}
	if c.token != "" { // without one, as anyone reads a public repo
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := githubHTTP.Do(req)
	if err != nil {
		return nil, agentErr(http.StatusBadGateway, "upstream_unreachable", "GitHub didn't answer: %v", redactUpstream(err.Error(), c.token))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	if err != nil {
		return nil, err
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return nil, errGitHubUnauthorized
	case resp.StatusCode == http.StatusNotFound && method == http.MethodGet && c.notFoundOK:
		return nil, errGitHubNotFound
	case resp.StatusCode == http.StatusNotFound && method == http.MethodGet:
		return nil, agentErr(http.StatusUnprocessableEntity, "token_refused", "the token can't read %s on GitHub", strings.SplitN(path, "?", 2)[0])
	case resp.StatusCode == http.StatusNotFound:
		return nil, agentErr(http.StatusUnprocessableEntity, "token_refused", "the sign-in may not write %s on GitHub: give it Pull requests read and write", strings.SplitN(path, "?", 2)[0])
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusForbidden && (resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != ""):
		return nil, agentErr(http.StatusServiceUnavailable, "rate_limited", "GitHub's rate limit is reached: try again in a few minutes")
	case resp.StatusCode == http.StatusForbidden:
		return nil, agentErr(http.StatusUnprocessableEntity, "token_refused", "GitHub refused the token (403): check its repository access and single sign-on authorization")
	case resp.StatusCode == http.StatusUnprocessableEntity:
		return nil, agentErr(http.StatusConflict, "upstream_refused", "GitHub refused it: %s", redactUpstream(githubMessage(body), c.token))
	case resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated:
		return nil, agentErr(http.StatusBadGateway, "upstream_failed", "GitHub answered %d", resp.StatusCode)
	}
	return resp.Header, json.Unmarshal(body, v)
}

// githubMessage is the message of a GitHub error answer, cut short.
func githubMessage(body []byte) string {
	var e struct {
		Message string `json:"message"`
		Errors  []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	_ = json.Unmarshal(body, &e)
	parts := []string{e.Message}
	for _, sub := range e.Errors {
		if sub.Message != "" {
			parts = append(parts, sub.Message)
		}
	}
	return cutUTF8(strings.Join(parts, ": "), 300)
}

func redactToken(s, token string) string {
	if token == "" {
		return s
	}
	return strings.ReplaceAll(s, token, "[REDACTED]")
}
