// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/egress/policy"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	secret_module "gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/anorak/builtin"
	"gitea.dev/services/cron"

	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

// Personal MCP connections: a person signs in to an MCP server with their own account (MCP authorization, OAuth 2.1
// with PKCE), and Anorak keeps the tokens for nodes that run as them.
const (
	mcpOAuthTimeout    = 20 * time.Second
	mcpOAuthBodyCap    = 1024 * 1024
	mcpFlowTTL         = 10 * time.Minute
	MaxMCPPendingFlows = 5
	mcpRefreshEarly    = time.Minute
	mcpSweepIdle       = time.Hour // twice over a sign-in's life, so the sweep never takes a row one could still finish
	mcpCallbackPath    = "/user/settings/agents/mcp/callback/"
	mcpClientDocPath   = "/user/settings/agents/mcp/client/"
	maxMCPName         = 100
	maxMCPProviderText = 200
)

var (
	errMCPOAuthRedirect   = errors.New("it answered with a redirect, and Anorak doesn't follow sign-in redirects")
	mcpIssuerKeyPattern   = regexp.MustCompile(`^[a-z0-9._-]{1,255}-[0-9a-f]{12}$`)
	mcpIssuerKeyHostChars = regexp.MustCompile(`[^a-z0-9.-]+`)
	mcpOAuthErrorCode     = regexp.MustCompile(`^[a-z_]{1,64}$`)
)

// MCPSignInError is a sign-in failure worded for the person. It never holds a token, a secret or a provider's raw
// answer, so it can be shown and logged.
type MCPSignInError struct{ Message string }

func (e *MCPSignInError) Error() string { return e.Message }

func signInErr(format string, args ...any) error {
	return &MCPSignInError{Message: fmt.Sprintf(format, args...)}
}

// MCPNotConnectedError says why a person's connection can't be used: there's none, or it needs reconnecting.
type MCPNotConnectedError struct {
	URL, Reason string
}

func (e *MCPNotConnectedError) Error() string {
	if e.Reason == "" {
		return "no connection to " + e.URL
	}
	return "the connection to " + e.URL + " needs reconnecting: " + e.Reason
}

// CanonicalMCPURL is the form people's connections and server files' urls are matched in: https only, scheme and host
// in lower case, the default port dropped, an empty path as /, path and query kept exactly. Userinfo and fragments are
// refused.
func CanonicalMCPURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	switch {
	case err != nil || u.Host == "" || u.Opaque != "" || strings.ContainsAny(raw, " \t\r\n"):
		return "", errors.New("isn't an address like https://mcp.example.com/mcp")
	case !strings.EqualFold(u.Scheme, "https"):
		return "", errors.New("must be an https address")
	case u.User != nil:
		return "", errors.New("can't hold a user or password")
	case strings.Contains(raw, "#"):
		return "", errors.New("can't have a #fragment")
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port := u.Port(); port != "" && port != "443" {
		host = net.JoinHostPort(strings.Trim(host, "[]"), port)
	}
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	out := "https://" + host + p
	if u.RawQuery != "" || u.ForceQuery {
		out += "?" + u.RawQuery
	}
	return out, nil
}

// canonicalIssuer is an issuer as it's compared and hashed: canonical, without a trailing /, as RFC 8414 compares.
func canonicalIssuer(issuer string) string {
	c, err := CanonicalMCPURL(issuer)
	if err != nil {
		return issuer
	}
	return strings.TrimSuffix(c, "/")
}

func issuersEqual(a, b string) bool { return canonicalIssuer(a) == canonicalIssuer(b) }

// MCPIssuerKey names an issuer in its callback path: its host, readable, then 12 hex of its canonical form's hash, so
// two issuers on one host never share a callback.
func MCPIssuerKey(issuer string) string {
	c := canonicalIssuer(issuer)
	host := c
	if u, err := url.Parse(c); err == nil {
		host = u.Host
	}
	sum := sha256.Sum256([]byte(c))
	return mcpIssuerKeyHostChars.ReplaceAllString(strings.ToLower(host), "_") + "-" + hex.EncodeToString(sum[:])[:12]
}

// IsMCPIssuerKey reports whether s could be an issuer key, as a callback path names it.
func IsMCPIssuerKey(s string) bool { return mcpIssuerKeyPattern.MatchString(s) }

// MCPCallbackURL is the return address providers send a sign-in to, one per issuer.
func MCPCallbackURL(issuerKey string) string {
	return strings.TrimSuffix(setting.AppURL, "/") + mcpCallbackPath + issuerKey
}

// mcpClientDocURL is Anorak's client ID metadata document for an issuer, its client ID where the provider takes one.
func mcpClientDocURL(issuerKey string) string {
	return strings.TrimSuffix(setting.AppURL, "/") + mcpClientDocPath + issuerKey
}

// MCPClientDocument is Anorak's client ID metadata document for an issuer: an app with no secret whose only return
// address is that issuer's callback. Anorak only uses it when ROOT_URL is https, so nil otherwise.
func MCPClientDocument(issuerKey string) map[string]any {
	if !IsMCPIssuerKey(issuerKey) || !strings.HasPrefix(setting.AppURL, "https://") {
		return nil
	}
	return map[string]any{
		"client_id":                  mcpClientDocURL(issuerKey),
		"client_name":                setting.AppName,
		"client_uri":                 setting.AppURL,
		"redirect_uris":              []string{MCPCallbackURL(issuerKey)},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	}
}

// mcpOAuthClient makes every sign-in request: only to what ALLOWED_HOST_LIST and EGRESS_MODE allow, checked as each
// connection is made, with no redirects, a capped answer and a time limit.
func mcpOAuthClient() *http.Client {
	return &http.Client{
		Transport:     &mcpTransport{base: MCPBaseTransport(), maxBody: mcpOAuthBodyCap},
		Timeout:       mcpOAuthTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return errMCPOAuthRedirect },
	}
}

// reachText words why a sign-in request failed, without its URL's query or anything it carried.
func reachText(err error) string {
	var ue *url.Error
	switch {
	case errors.Is(err, errMCPOAuthRedirect):
		return errMCPOAuthRedirect.Error()
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ue) && ue.Timeout():
		return "it didn't answer in time"
	case errors.Is(err, policy.ErrDenied) && errors.As(err, &ue):
		return ue.Err.Error() + ": an admin can allow it under [security] ALLOWED_HOST_LIST in app.ini"
	case errors.As(err, &ue):
		return ue.Err.Error()
	}
	return "the request failed"
}

func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return raw
}

// providerText is a provider's error_description as Anorak shows it: one line, capped, with every value in play masked.
func providerText(s string, mask func(string) string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return util.EllipsisDisplayString(mask(strings.TrimSpace(s)), maxMCPProviderText)
}

// getMetadata reads a JSON metadata document; false when the address has none (a 4xx).
func getMetadata(ctx context.Context, client *http.Client, address string, v any) (bool, error) {
	if _, err := CanonicalMCPURL(address); err != nil {
		return false, signInErr("the metadata address %s %v", address, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return false, signInErr("the metadata address %s isn't valid", address)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return false, signInErr("Anorak couldn't read %s: %s", address, reachText(err))
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		return false, nil
	case resp.StatusCode != http.StatusOK:
		return false, signInErr("%s answered %d", address, resp.StatusCode)
	}
	if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt != "application/json" {
		return false, signInErr("%s isn't JSON metadata", address)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return false, signInErr("Anorak couldn't read %s: %s", address, reachText(err))
	}
	if err := json.Unmarshal(body, v); err != nil {
		return false, signInErr("%s isn't valid metadata", address)
	}
	return true, nil
}

// mcpAuthServer is what discovery found: the server's protected resource and the authorization server it trusts.
type mcpAuthServer struct {
	URL          string   // canonical server address
	Resource     string   // what the tokens are for, RFC 9728's resource and RFC 8707's resource parameter
	ResourceName string   // the server's own name for itself, if any
	Scopes       []string // asked for by the server's challenge, else listed by its metadata
	Issuer       string
	IssuerKey    string
	Meta         *oauthex.AuthServerMeta
}

// discoverMCPAuth finds a server's sign-in as the MCP authorization spec does: an unauthenticated initialize for the
// 401's WWW-Authenticate, protected resource metadata from it or the well-known addresses, then the authorization
// server's metadata, whose issuer, PKCE and endpoints are checked.
func discoverMCPAuth(ctx context.Context, serverURL string) (*mcpAuthServer, error) {
	client := mcpOAuthClient()
	challenges, status, err := mcpChallenge(ctx, client, serverURL)
	if err != nil {
		return nil, err
	}
	prm, err := mcpResourceMetadata(ctx, client, serverURL, challenges)
	if errors.Is(err, errNoResourceMetadata) {
		if status != http.StatusUnauthorized {
			return nil, signInErr("%s doesn't ask for a sign-in, so it needs no connection", serverURL)
		}
		// servers of the 2025-03-26 spec are their own authorization server
		root, _ := url.Parse(serverURL)
		root.Path, root.RawPath, root.RawQuery, root.ForceQuery = "", "", "", false
		prm = &oauthex.ProtectedResourceMetadata{Resource: serverURL, AuthorizationServers: []string{root.String()}}
	} else if err != nil {
		return nil, err
	}
	if len(prm.AuthorizationServers) == 0 {
		return nil, signInErr("%s names no sign-in server in its metadata", serverURL)
	}
	issuer := prm.AuthorizationServers[0]
	if _, err := CanonicalMCPURL(issuer); err != nil {
		return nil, signInErr("%s's sign-in server %s %v", serverURL, issuer, err)
	}
	meta, err := mcpAuthServerMeta(ctx, client, issuer)
	if err != nil {
		return nil, err
	}
	scopes := scopesOfChallenges(challenges)
	if len(scopes) == 0 {
		scopes = prm.ScopesSupported
	}
	return &mcpAuthServer{
		URL: serverURL, Resource: prm.Resource, ResourceName: prm.ResourceName, Scopes: scopes,
		Issuer: issuer, IssuerKey: MCPIssuerKey(issuer), Meta: meta,
	}, nil
}

// mcpChallenge asks the server to start a session without a sign-in, for its WWW-Authenticate challenges.
func mcpChallenge(ctx context.Context, client *http.Client, serverURL string) ([]oauthex.Challenge, int, error) {
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"anorak","version":%q}}}`, setting.AppVer)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL, strings.NewReader(body))
	if err != nil {
		return nil, 0, signInErr("%s isn't a valid address", serverURL)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, signInErr("Anorak couldn't reach %s: %s", serverURL, reachText(err))
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		return nil, resp.StatusCode, nil
	}
	challenges, err := oauthex.ParseWWWAuthenticate(resp.Header.Values("WWW-Authenticate"))
	if err != nil {
		return nil, resp.StatusCode, signInErr("%s answered with a WWW-Authenticate header Anorak can't read", serverURL)
	}
	return challenges, resp.StatusCode, nil
}

func scopesOfChallenges(cs []oauthex.Challenge) []string {
	for _, c := range cs {
		if c.Scheme == "bearer" && c.Params["scope"] != "" {
			return strings.Fields(c.Params["scope"])
		}
	}
	return nil
}

var errNoResourceMetadata = errors.New("no protected resource metadata")

// mcpResourceMetadata reads the server's protected resource metadata (RFC 9728) from the challenge's address, else at
// the server's path, else at its root, as the spec orders them. A document found for another resource is refused, not
// skipped. errNoResourceMetadata when the server publishes none.
func mcpResourceMetadata(ctx context.Context, client *http.Client, serverURL string, challenges []oauthex.Challenge) (*oauthex.ProtectedResourceMetadata, error) {
	u, _ := url.Parse(serverURL)
	type candidate struct{ address, resource string }
	var candidates []candidate
	for _, c := range challenges {
		if a := c.Params["resource_metadata"]; a != "" {
			candidates = append(candidates, candidate{a, serverURL})
			break
		}
	}
	at := *u
	at.RawQuery, at.ForceQuery, at.RawPath = "", false, ""
	at.Path = "/.well-known/oauth-protected-resource/" + strings.TrimLeft(u.Path, "/")
	root := at
	root.Path = "/.well-known/oauth-protected-resource"
	origin := *u
	origin.Path, origin.RawPath, origin.RawQuery, origin.ForceQuery = "/", "", "", false
	candidates = append(candidates, candidate{at.String(), serverURL}, candidate{root.String(), origin.String()})
	for _, c := range candidates {
		prm := &oauthex.ProtectedResourceMetadata{}
		found, err := getMetadata(ctx, client, c.address, prm)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		got, err := CanonicalMCPURL(prm.Resource)
		if err != nil || got != c.resource {
			return nil, signInErr("%s's metadata is for another resource (%s), so Anorak won't sign in with it", serverURL, util.EllipsisDisplayString(prm.Resource, 200))
		}
		prm.Resource = got
		return prm, nil
	}
	return nil, errNoResourceMetadata
}

// mcpAuthServerMeta reads an issuer's metadata at the RFC 8414 and OpenID Connect addresses, in the spec's order, and
// checks it: the same issuer, S256 PKCE, https endpoints.
func mcpAuthServerMeta(ctx context.Context, client *http.Client, issuer string) (*oauthex.AuthServerMeta, error) {
	u, _ := url.Parse(issuer)
	p := strings.Trim(u.EscapedPath(), "/")
	base := *u
	base.RawQuery, base.ForceQuery, base.RawPath = "", false, ""
	var addresses []string
	at := func(path string) {
		b := base
		b.Path = path
		addresses = append(addresses, b.String())
	}
	if p == "" {
		at("/.well-known/oauth-authorization-server")
		at("/.well-known/openid-configuration")
	} else {
		at("/.well-known/oauth-authorization-server/" + p)
		at("/.well-known/openid-configuration/" + p)
		at("/" + p + "/.well-known/openid-configuration")
	}
	host := hostOf(issuer)
	for _, a := range addresses {
		meta := &oauthex.AuthServerMeta{}
		found, err := getMetadata(ctx, client, a, meta)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		switch {
		case !issuersEqual(meta.Issuer, issuer):
			return nil, signInErr("%s's metadata names another issuer, so Anorak won't sign in with it", host)
		case !slices.Contains(meta.CodeChallengeMethodsSupported, "S256"):
			return nil, signInErr("%s doesn't support PKCE with S256, which MCP sign-in needs", host)
		case len(meta.ResponseTypesSupported) > 0 && !slices.Contains(meta.ResponseTypesSupported, "code"):
			return nil, signInErr("%s doesn't offer the authorization code sign-in", host)
		}
		for name, e := range map[string]string{"authorization_endpoint": meta.AuthorizationEndpoint, "token_endpoint": meta.TokenEndpoint} {
			if _, err := CanonicalMCPURL(e); err != nil {
				return nil, signInErr("%s's %s %v", host, name, err)
			}
		}
		for name, e := range map[string]string{"registration_endpoint": meta.RegistrationEndpoint, "revocation_endpoint": meta.RevocationEndpoint} {
			if _, err := CanonicalMCPURL(e); e != "" && err != nil {
				return nil, signInErr("%s's %s %v", host, name, err)
			}
		}
		return meta, nil
	}
	return nil, signInErr("%s publishes no sign-in metadata", host)
}

// MCPDiscovery is what the Add by address dialog shows once it knows the address: the return address to register an
// app with, and whether the server needs one.
type MCPDiscovery struct {
	URL         string `json:"url"`
	Name        string `json:"name"`
	Issuer      string `json:"issuer"`
	Callback    string `json:"callback"`
	NeedsClient bool   `json:"needs_client"`
}

// DiscoverMCPServer finds a server's sign-in for the Add by address dialog.
func DiscoverMCPServer(ctx context.Context, rawURL string) (*MCPDiscovery, error) {
	serverURL, err := CanonicalMCPURL(rawURL)
	if err != nil {
		return nil, signInErr("The address %v", err)
	}
	as, err := discoverMCPAuth(ctx, serverURL)
	if err != nil {
		return nil, err
	}
	return &MCPDiscovery{
		URL: serverURL, Name: defaultMCPName(as, ""), Issuer: canonicalIssuer(as.Issuer), Callback: MCPCallbackURL(as.IssuerKey),
		NeedsClient: as.Meta.RegistrationEndpoint == "" && !mayUseClientDocument(as.Meta),
	}, nil
}

func mayUseClientDocument(meta *oauthex.AuthServerMeta) bool {
	return meta.ClientIDMetadataDocumentSupported && strings.HasPrefix(setting.AppURL, "https://")
}

func defaultMCPName(as *mcpAuthServer, name string) string {
	if name = strings.TrimSpace(name); name != "" {
		return util.EllipsisDisplayString(name, maxMCPName)
	}
	if as.ResourceName != "" {
		return util.EllipsisDisplayString(as.ResourceName, maxMCPName)
	}
	return hostOf(as.URL)
}

// MCPConnectRequest starts a connection: an address typed in Settings, maybe with the person's own app, or a server
// file of a pipeline repo, maybe through a code repo's app.
type MCPConnectRequest struct {
	URL, Name              string
	ClientID, ClientSecret string // the person's own app, typed under Advanced
	CIRepoID               int64  // with Server: a pipeline repo's server file, read at its default branch
	Server                 string
	CodeRepoID             int64 // whose Actions secret holds the file's client secret
	ReturnTo               string
	Replace                string // the MCPReplaceError's Token the person agreed to: that connection, replaced through that app
}

// MCPReplaceError asks the person first: the sign-in would replace their connection to the address made through another
// app.
type MCPReplaceError struct{ Message, Token string }

func (e *MCPReplaceError) Error() string { return e.Message }

// MCPLogURL is an address as Anorak's log shows it: no query, which may carry a credential.
func MCPLogURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "an address that doesn't parse"
	}
	return u.Scheme + "://" + u.Host + u.EscapedPath()
}

// MCPFlow is a sign-in between Connect and the callback, kept in the person's session (server side) for mcpFlowTTL.
type MCPFlow struct {
	State              string   `json:"state"`
	Verifier           string   `json:"verifier"`
	IssuerKey          string   `json:"issuer_key"`
	ConnID             int64    `json:"conn"`
	Generation         int64    `json:"generation"`
	URL                string   `json:"url"`
	Name               string   `json:"name"`
	Resource           string   `json:"resource"`
	Issuer             string   `json:"issuer"`
	TokenEndpoint      string   `json:"token_endpoint"`
	RevocationEndpoint string   `json:"revocation_endpoint"`
	IssRequired        bool     `json:"iss_required"`
	ClientRef          int64    `json:"client"`
	Scopes             []string `json:"scopes"`
	ReturnTo           string   `json:"return_to"`
	Created            int64    `json:"created"`
}

// Expired reports whether the sign-in is past its time.
func (f *MCPFlow) Expired() bool {
	return time.Since(time.Unix(f.Created, 0)) > mcpFlowTTL
}

func flowHash(state string) string {
	sum := sha256.Sum256([]byte(state))
	return hex.EncodeToString(sum[:])
}

func randomState() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// SafeMCPReturnTo is where a finished sign-in goes back to: a path on this Anorak, else Settings → Agents.
func SafeMCPReturnTo(s string) string {
	fallback := setting.AppSubURL + "/user/settings/agents"
	decoded, err := url.PathUnescape(s)
	if s == "" || err != nil || !strings.HasPrefix(s, setting.AppSubURL+"/") || strings.HasPrefix(s, "//") ||
		strings.HasPrefix(decoded, "//") || strings.ContainsAny(decoded, "\\\r\n\x00") || !isRelativeLocal(s) {
		return fallback
	}
	return s
}

func isRelativeLocal(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "" && u.Host == "" && u.User == nil && strings.HasPrefix(u.Path, "/")
}

// accountActive reads the person again, so a sign-in finishing after their account was disabled writes nothing.
func accountActive(ctx context.Context, id int64) (*user_model.User, error) {
	u, err := user_model.GetUserByID(ctx, id)
	if user_model.IsErrUserNotExist(err) {
		return nil, signInErr("the account is gone")
	} else if err != nil {
		return nil, err
	}
	if !u.IsActive || u.ProhibitLogin {
		return nil, signInErr("%s can't sign in, so Anorak keeps no connection for them", u.Name)
	}
	return u, nil
}

// StartMCPConnect discovers the server's sign-in, picks the app, moves the person's connection to a new generation and
// returns the provider's sign-in page to send the browser to, and the flow to keep in the session.
func StartMCPConnect(ctx context.Context, doer *user_model.User, req MCPConnectRequest) (_ string, _ *MCPFlow, err error) {
	if _, err := accountActive(ctx, doer.ID); err != nil { // fail early; checked again under the lock
		return "", nil, err
	}
	serverURL, err := CanonicalMCPURL(req.URL)
	if err != nil {
		return "", nil, signInErr("The address %v", err)
	}
	var file *mcpFileServer
	if req.CIRepoID != 0 {
		if file, err = readMCPFileServer(ctx, doer, req.CIRepoID, req.Server); err != nil {
			return "", nil, err
		}
		if file.URL != serverURL {
			return "", nil, signInErr("%s's address is %s, not %s", pipeline.MCPServerPath(req.Server), file.URL, serverURL)
		}
		if req.Name == "" {
			req.Name = file.Server.Name
		}
	}
	as, err := discoverMCPAuth(ctx, serverURL)
	if err != nil {
		return "", nil, err
	}
	existing, err := anorak_model.GetMCPConnection(ctx, doer.ID, serverURL)
	if err != nil {
		return "", nil, err
	}
	state, err := randomState()
	if err != nil {
		return "", nil, err
	}
	client, err := chooseMCPClient(ctx, doer, as, req, file, existing, state)
	if err != nil {
		return "", nil, err
	}
	defer func() {
		if err != nil && client.Source == anorak_model.MCPClientPerson { // a staged app no sign-in will finish
			if delErr := anorak_model.DeleteUnusedMCPClient(ctx, client.ID); delErr != nil {
				log.Error("Unable to delete staged MCP client %d: %v", client.ID, delErr)
			}
		}
	}()
	scopes := as.Scopes
	if file != nil && file.Server.OAuth != nil && len(file.Server.OAuth.Scopes) > 0 {
		scopes = file.Server.OAuth.Scopes
	}
	scopes = slices.Clone(scopes)
	if slices.Contains(as.Meta.ScopesSupported, "offline_access") && !slices.Contains(scopes, "offline_access") {
		scopes = append(scopes, "offline_access") // so the provider gives a refresh token
	}
	flow := &MCPFlow{
		State: state, Verifier: oauth2.GenerateVerifier(), IssuerKey: as.IssuerKey, URL: serverURL, Name: defaultMCPName(as, req.Name),
		Resource: as.Resource, Issuer: canonicalIssuer(as.Issuer), TokenEndpoint: as.Meta.TokenEndpoint,
		RevocationEndpoint: as.Meta.RevocationEndpoint, IssRequired: as.Meta.AuthorizationResponseIssParameterSupported,
		ClientRef: client.ID, Scopes: scopes, ReturnTo: SafeMCPReturnTo(req.ReturnTo), Created: time.Now().Unix(),
	}
	err = globallock.LockAndDo(ctx, anorak_model.MCPOwnerLockKey(doer.ID), func(ctx context.Context) error {
		return globallock.LockAndDo(ctx, anorak_model.MCPConnectionLockKey(doer.ID, serverURL), func(ctx context.Context) error {
			if _, err := accountActive(ctx, doer.ID); err != nil {
				return err
			}
			// read again under the lock: another sign-in may have finished since, or removed the app picked above
			if c, err := anorak_model.GetMCPClient(ctx, client.ID); err != nil {
				return err
			} else if c == nil {
				return signInErr("the app this connection used is gone: connect again")
			}
			if cur, err := anorak_model.GetMCPConnection(ctx, doer.ID, serverURL); err != nil {
				return err
			} else if cur != nil && cur.Shown() {
				msg, err := mcpReplaceText(ctx, cur, client)
				if err != nil {
					return err
				} else if token := mcpReplaceToken(cur, client); msg != "" && req.Replace != token {
					return &MCPReplaceError{Message: msg, Token: token}
				}
			}
			conn, err := anorak_model.StartMCPConnection(ctx, doer.ID, serverURL, flow.Name, flowHash(state))
			if err != nil {
				return err
			}
			flow.ConnID, flow.Generation = conn.ID, conn.Generation
			return nil
		})
	})
	if err != nil {
		return "", nil, err
	}
	authorize, _ := url.Parse(as.Meta.AuthorizationEndpoint) // checked by discovery
	q := authorize.Query()
	q.Set("response_type", "code")
	q.Set("client_id", client.ClientID)
	q.Set("redirect_uri", MCPCallbackURL(as.IssuerKey))
	q.Set("code_challenge", oauth2.S256ChallengeFromVerifier(flow.Verifier))
	q.Set("code_challenge_method", "S256")
	q.Set("state", state)
	q.Set("resource", as.Resource)
	if len(scopes) > 0 {
		q.Set("scope", strings.Join(scopes, " "))
	} else {
		q.Del("scope")
	}
	authorize.RawQuery, authorize.Fragment, authorize.User = q.Encode(), "", nil
	return authorize.String(), flow, nil
}

// mcpFileServer is a pipeline repo's server file, read at its default branch.
type mcpFileServer struct {
	CIRepo *repo_model.Repository
	Server *pipeline.MCPServer
	URL    string // canonical
}

func readMCPFileServer(ctx context.Context, doer *user_model.User, ciRepoID int64, server string) (*mcpFileServer, error) {
	ci, err := repo_model.GetRepositoryByID(ctx, ciRepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return nil, signInErr("that pipeline repo is gone")
	} else if err != nil {
		return nil, err
	}
	if ok, err := readsCode(ctx, doer, ci); err != nil {
		return nil, err
	} else if !ok {
		return nil, signInErr("that pipeline repo is gone")
	}
	if !pipeline.IsMCPServerName(server) {
		return nil, signInErr("%q isn't a server name", server)
	}
	sha, err := defaultBranchSHA(ctx, ci)
	if err != nil {
		return nil, signInErr("Anorak couldn't read %s's default branch", ci.FullName())
	}
	read, done, err := CICommitReader(ctx, ci, sha)
	if err != nil {
		return nil, signInErr("Anorak couldn't read %s's default branch", ci.FullName())
	}
	defer done()
	p := pipeline.MCPServerPath(server)
	content, err := read(p)
	if err != nil {
		return nil, signInErr("%s has no %s on its default branch", ci.FullName(), p)
	}
	s, err := pipeline.ParseMCPServer(p, content)
	if err != nil {
		return nil, signInErr("%s", err.Error())
	}
	if s.SignIn != pipeline.SignInPerson {
		return nil, signInErr("%s in %s doesn't sign in with each person's own connection", p, ci.FullName())
	}
	canon, err := CanonicalMCPURL(s.URL)
	if err != nil {
		return nil, signInErr("%s's url %v", p, err)
	}
	return &mcpFileServer{CIRepo: ci, Server: s, URL: canon}, nil
}

func defaultBranchSHA(ctx context.Context, repo *repo_model.Repository) (string, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return "", err
	}
	defer closer.Close()
	return gitRepo.GetBranchCommitID(ctx, repo.DefaultBranch)
}

// MayUseMCPFileClient is who may connect through a pipeline repo's app, whose secret is a code repo's Actions secret:
// people with code write on that code repo, which links the pipeline repo. They could read its secrets through a
// workflow anyway, and never see the value here. The one place this rule lives (#668 Q9 may change it).
func MayUseMCPFileClient(ctx context.Context, u *user_model.User, codeRepo, ciRepo *repo_model.Repository) (bool, error) {
	if !u.IsActive || u.ProhibitLogin {
		return false, nil
	}
	if linked, err := anorak_model.IsCILinked(ctx, codeRepo.ID, ciRepo.ID); err != nil || !linked {
		return false, err
	}
	perm, err := access_model.GetIndividualUserRepoPermission(ctx, codeRepo, u)
	return err == nil && perm.CanWrite(unit_model.TypeCode), err
}

// chooseMCPClient picks the app a sign-in goes through: the person's typed one, else the server file's (through a
// code repo's secret), else the one this connection already used, else Anorak's registration at the provider (RFC
// 7591), else Anorak's client ID metadata document.
func chooseMCPClient(ctx context.Context, doer *user_model.User, as *mcpAuthServer, req MCPConnectRequest, file *mcpFileServer, existing *anorak_model.MCPConnection, state string) (*anorak_model.MCPClient, error) {
	issuer, redirect := canonicalIssuer(as.Issuer), MCPCallbackURL(as.IssuerKey)
	if id := strings.TrimSpace(req.ClientID); id != "" {
		if len(id) > 255 || strings.ContainsAny(id, "\r\n\x00") {
			return nil, signInErr("the client ID must be one line of at most 255 characters")
		}
		secret := strings.TrimSpace(req.ClientSecret)
		c := &anorak_model.MCPClient{
			Ident:  anorak_model.MCPClientIdent(anorak_model.MCPClientPerson, strconv.FormatInt(doer.ID, 10), issuer, id, flowHash(state)), // staged until the callback
			Source: anorak_model.MCPClientPerson, Issuer: issuer, RedirectURI: redirect, ClientID: id, OwnerID: doer.ID,
			AuthMethod: authMethodFor(as.Meta, secret != ""),
		}
		if secret != "" {
			enc, err := secret_module.EncryptSecret(setting.SecretKey, secret)
			if err != nil {
				return nil, err
			}
			c.ClientSecret = enc
		}
		return c, anorak_model.SaveMCPClient(ctx, c)
	}
	if file != nil && file.Server.OAuth != nil {
		return fileMCPClient(ctx, doer, as, req.CodeRepoID, file)
	}
	if existing != nil && existing.ClientRef != 0 && existing.Shown() {
		c, err := anorak_model.GetMCPClient(ctx, existing.ClientRef)
		if err != nil {
			return nil, err
		}
		if c != nil && issuersEqual(c.Issuer, issuer) && (c.Source == anorak_model.MCPClientPerson || c.Source == anorak_model.MCPClientFile) {
			if _, err := mcpClientSecret(ctx, doer, c); err != nil {
				return nil, err
			}
			return c, nil
		}
	}
	if as.Meta.RegistrationEndpoint != "" {
		return registeredMCPClient(ctx, as, issuer, redirect)
	}
	if mayUseClientDocument(as.Meta) {
		c := &anorak_model.MCPClient{
			Ident:  anorak_model.MCPClientIdent(anorak_model.MCPClientMetadata, issuer, redirect),
			Source: anorak_model.MCPClientMetadata, Issuer: issuer, RedirectURI: redirect, ClientID: mcpClientDocURL(as.IssuerKey), AuthMethod: "none",
		}
		return c, anorak_model.SaveMCPClient(ctx, c)
	}
	return nil, signInErr("%s doesn't let Anorak register itself: add your own app's client ID under Advanced, or ask your pipeline repo's writers to name one in its server file", hostOf(as.Issuer))
}

// mcpReplaceToken names the replace the person is asked about: the connection at its generation and app, and the app
// the sign-in goes through, so agreeing covers only that.
func mcpReplaceToken(existing *anorak_model.MCPConnection, client *anorak_model.MCPClient) string {
	return flowHash(fmt.Sprintf("%d\x00%d\x00%d\x00%s\x00%s\x00%d\x00%d\x00%s", existing.ID, existing.Generation, existing.ClientRef,
		client.Source, client.ClientID, client.CodeRepoID, client.CIRepoID, canonicalIssuer(client.Issuer)))
}

// mcpReplaceText says which connection a sign-in through client would replace, "" when it goes through the same app.
func mcpReplaceText(ctx context.Context, existing *anorak_model.MCPConnection, client *anorak_model.MCPClient) (string, error) {
	old, err := anorak_model.GetMCPClient(ctx, existing.ClientRef)
	if err != nil {
		return "", err
	}
	if old != nil && old.Source == client.Source && old.ClientID == client.ClientID && old.CodeRepoID == client.CodeRepoID &&
		old.CIRepoID == client.CIRepoID && issuersEqual(old.Issuer, client.Issuer) {
		return "", nil
	}
	through := "Anorak's automatic sign-up"
	switch {
	case old == nil:
		through = "an app that's gone"
	case old.Source == anorak_model.MCPClientPerson:
		through = "your own app"
	case old.Source == anorak_model.MCPClientFile:
		through = "a code repository's app"
		if repo, err := repo_model.GetRepositoryByID(ctx, old.CodeRepoID); err == nil {
			through = repo.FullName() + "'s app"
		}
	}
	return fmt.Sprintf("This replaces your %s connection, which signed in through %s.", existing.Name, through), nil
}

func authMethodFor(meta *oauthex.AuthServerMeta, hasSecret bool) string {
	switch {
	case !hasSecret:
		return "none"
	case slices.Contains(meta.TokenEndpointAuthMethodsSupported, "client_secret_post") && !slices.Contains(meta.TokenEndpointAuthMethodsSupported, "client_secret_basic"):
		return "client_secret_post"
	}
	return "client_secret_basic"
}

func fileMCPClient(ctx context.Context, doer *user_model.User, as *mcpAuthServer, codeRepoID int64, file *mcpFileServer) (*anorak_model.MCPClient, error) {
	issuer, o := canonicalIssuer(as.Issuer), file.Server.OAuth
	c := &anorak_model.MCPClient{
		Ident: anorak_model.MCPClientIdent(anorak_model.MCPClientFile, issuer, o.ClientID, strconv.FormatInt(codeRepoID, 10),
			strconv.FormatInt(file.CIRepo.ID, 10), o.ClientSecret),
		Source: anorak_model.MCPClientFile, Issuer: issuer, RedirectURI: MCPCallbackURL(as.IssuerKey), ClientID: o.ClientID,
		CodeRepoID: codeRepoID, CIRepoID: file.CIRepo.ID, SecretName: o.ClientSecret, AuthMethod: authMethodFor(as.Meta, o.ClientSecret != ""),
	}
	if _, err := mcpClientSecret(ctx, doer, c); err != nil {
		return nil, err
	}
	return c, anorak_model.SaveMCPClient(ctx, c)
}

// registeredMCPClient is Anorak's registration at the issuer, made once per issuer and return address under a lock,
// asking for refresh tokens too.
func registeredMCPClient(ctx context.Context, as *mcpAuthServer, issuer, redirect string) (*anorak_model.MCPClient, error) {
	ident := anorak_model.MCPClientIdent(anorak_model.MCPClientRegistered, issuer, redirect)
	var client *anorak_model.MCPClient
	err := globallock.LockAndDo(ctx, "anorak_mcp_client_"+ident, func(ctx context.Context) error {
		c, err := anorak_model.GetMCPClientByIdent(ctx, ident)
		if err != nil || c != nil {
			client = c
			return err
		}
		resp, err := oauthex.RegisterClient(ctx, as.Meta.RegistrationEndpoint, &oauthex.ClientRegistrationMetadata{
			RedirectURIs: []string{redirect}, TokenEndpointAuthMethod: "none", GrantTypes: []string{"authorization_code", "refresh_token"},
			ResponseTypes: []string{"code"}, ClientName: setting.AppName, ClientURI: setting.AppURL,
		}, mcpOAuthClient())
		if err != nil {
			var re *oauthex.ClientRegistrationError
			if errors.As(err, &re) && mcpOAuthErrorCode.MatchString(re.ErrorCode) {
				return signInErr("%s refused Anorak's registration: %s", hostOf(issuer), re.ErrorCode)
			}
			return signInErr("Anorak couldn't register itself at %s: %s", hostOf(issuer), reachText(err))
		}
		c = &anorak_model.MCPClient{Ident: ident, Source: anorak_model.MCPClientRegistered, Issuer: issuer, RedirectURI: redirect, ClientID: resp.ClientID, AuthMethod: "none"}
		if resp.ClientSecret != "" {
			if c.ClientSecret, err = secret_module.EncryptSecret(setting.SecretKey, resp.ClientSecret); err != nil {
				return err
			}
			c.AuthMethod = "client_secret_basic"
			if resp.TokenEndpointAuthMethod == "client_secret_post" {
				c.AuthMethod = "client_secret_post"
			}
		}
		client = c
		return anorak_model.SaveMCPClient(ctx, c)
	})
	return client, err
}

// mcpClientSecret is an app's secret: decrypted for registered and typed apps; for a file's app, read from the code
// repo's (then its owner's) Actions secrets after checking the person may still use it.
func mcpClientSecret(ctx context.Context, u *user_model.User, c *anorak_model.MCPClient) (string, error) {
	switch c.Source {
	case anorak_model.MCPClientRegistered, anorak_model.MCPClientPerson:
		if c.ClientSecret == "" {
			return "", nil
		}
		v, err := secret_module.DecryptSecret(setting.SecretKey, c.ClientSecret)
		if err != nil {
			return "", signInErr("Anorak can't read the app's kept secret any more, maybe because its SECRET_KEY changed")
		}
		return v, nil
	case anorak_model.MCPClientFile:
		codeRepo, err := repo_model.GetRepositoryByID(ctx, c.CodeRepoID)
		if repo_model.IsErrRepoNotExist(err) {
			return "", signInErr("the code repo whose app this connection uses is gone")
		} else if err != nil {
			return "", err
		}
		ciRepo, err := repo_model.GetRepositoryByID(ctx, c.CIRepoID)
		if repo_model.IsErrRepoNotExist(err) {
			return "", signInErr("the pipeline repo whose app this connection uses is gone")
		} else if err != nil {
			return "", err
		}
		if ok, err := MayUseMCPFileClient(ctx, u, codeRepo, ciRepo); err != nil {
			return "", err
		} else if !ok {
			return "", signInErr("connecting through %s's app needs code write access to %s: connect through your own app under Add by address instead", codeRepo.FullName(), codeRepo.FullName())
		}
		if c.SecretName == "" {
			return "", nil
		}
		secrets, err := codeRepoSecrets(ctx, codeRepo)
		if err != nil {
			return "", err
		}
		v, ok := secrets[c.SecretName]
		if !ok {
			v, ok = secrets[strings.ToUpper(c.SecretName)]
		}
		if !ok {
			return "", signInErr("secrets.%s isn't in %s's or its owner's Actions secrets", c.SecretName, codeRepo.FullName())
		}
		return v, nil
	}
	return "", nil
}

// mcpTokenAnswer is a token endpoint's answer.
type mcpTokenAnswer struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    any    `json:"expires_in"` // some providers send a string
	Scope        string `json:"scope"`
}

func (t *mcpTokenAnswer) expiry() timeutil.TimeStamp {
	var secs int64
	switch v := t.ExpiresIn.(type) {
	case float64:
		secs = int64(v)
	case string:
		secs, _ = strconv.ParseInt(v, 10, 64)
	}
	if secs <= 0 {
		return 0
	}
	return timeutil.TimeStamp(time.Now().Unix() + secs)
}

// mcpOAuthError is a provider's refusal, its code checked and its description masked and capped.
type mcpOAuthError struct {
	Host, Code, Description string
	Status                  int
}

func (e *mcpOAuthError) Error() string {
	msg := fmt.Sprintf("%s refused the sign-in: %s", e.Host, cmp.Or(e.Code, "error "+strconv.Itoa(e.Status)))
	if e.Description != "" {
		msg += " (" + e.Description + ")"
	}
	return msg
}

// permanent reports whether the refusal means the sign-in won't work again: the person has to reconnect.
func (e *mcpOAuthError) permanent() bool {
	return e.Status == http.StatusBadRequest || e.Status == http.StatusUnauthorized
}

// mcpTokenRequest posts form to the token endpoint recorded for the sign-in, the app authenticated as it registered.
func mcpTokenRequest(ctx context.Context, endpoint string, c *anorak_model.MCPClient, secret string, form url.Values, mask func(string) string) (*mcpTokenAnswer, error) {
	resp, err := postOAuthForm(ctx, endpoint, c, secret, form)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, signInErr("Anorak couldn't read %s's answer: %s", hostOf(endpoint), reachText(err))
	}
	if resp.StatusCode != http.StatusOK {
		var answer struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		_ = json.Unmarshal(body, &answer)
		e := &mcpOAuthError{Host: hostOf(endpoint), Status: resp.StatusCode, Description: providerText(answer.Description, mask)}
		if mcpOAuthErrorCode.MatchString(answer.Error) {
			e.Code = answer.Error
		}
		return nil, e
	}
	t := &mcpTokenAnswer{}
	if err := json.Unmarshal(body, t); err != nil || t.AccessToken == "" {
		return nil, signInErr("%s answered without a token", hostOf(endpoint))
	}
	if t.TokenType != "" && !strings.EqualFold(t.TokenType, "bearer") {
		return nil, signInErr("%s gave a %s token, and MCP servers take bearer tokens", hostOf(endpoint), util.EllipsisDisplayString(t.TokenType, 20))
	}
	return t, nil
}

func postOAuthForm(ctx context.Context, endpoint string, c *anorak_model.MCPClient, secret string, form url.Values) (*http.Response, error) {
	form = maps.Clone(form)
	if c.AuthMethod != "client_secret_basic" {
		form.Set("client_id", c.ClientID)
	}
	if c.AuthMethod == "client_secret_post" {
		form.Set("client_secret", secret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewBufferString(form.Encode()))
	if err != nil {
		return nil, signInErr("%s isn't a valid token address", hostOf(endpoint))
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if c.AuthMethod == "client_secret_basic" {
		req.SetBasicAuth(url.QueryEscape(c.ClientID), url.QueryEscape(secret)) // RFC 6749 2.3.1
	}
	resp, err := mcpOAuthClient().Do(req)
	if err != nil {
		return nil, signInErr("Anorak couldn't reach %s: %s", hostOf(endpoint), reachText(err))
	}
	return resp, nil
}

func encrypt(v string) (string, error) {
	if v == "" {
		return "", nil
	}
	return secret_module.EncryptSecret(setting.SecretKey, v)
}

// FinishMCPConnect handles the provider's callback for flow, already taken out of the session: the issuer's own path,
// iss when advertised or present, then the code exchanged and the connection written only while this sign-in is its
// latest.
func FinishMCPConnect(ctx context.Context, doer *user_model.User, flow *MCPFlow, issuerKey string, q url.Values) error {
	host := hostOf(flow.Issuer)
	switch {
	case flow.Expired():
		return signInErr("the sign-in took over %d minutes: connect again", int(mcpFlowTTL.Minutes()))
	case issuerKey != flow.IssuerKey:
		return signInErr("the sign-in came back on another provider's address, so Anorak didn't use it")
	case q.Has("iss") && !issuersEqual(q.Get("iss"), flow.Issuer), !q.Has("iss") && flow.IssRequired:
		return signInErr("the sign-in didn't come back from %s, so Anorak didn't use it", host)
	}
	if code := q.Get("error"); code != "" {
		if code == "access_denied" {
			return signInErr("You didn't allow %s", flow.Name)
		}
		if !mcpOAuthErrorCode.MatchString(code) {
			code = "an error"
		}
		return signInErr("%s refused the sign-in: %s", host, code)
	}
	code := q.Get("code")
	if code == "" {
		return signInErr("%s sent no sign-in code back", host)
	}
	return globallock.LockAndDo(ctx, anorak_model.MCPConnectionLockKey(doer.ID, flow.URL), func(ctx context.Context) error {
		conn, err := anorak_model.GetMCPConnectionByID(ctx, flow.ConnID)
		if err != nil {
			return err
		}
		if conn == nil || conn.OwnerID != doer.ID || conn.Generation != flow.Generation || conn.PendingFlow != flowHash(flow.State) {
			return signInErr("a newer sign-in or a disconnect replaced this one")
		}
		u, err := accountActive(ctx, doer.ID)
		if err != nil {
			return err
		}
		client, err := anorak_model.GetMCPClient(ctx, flow.ClientRef)
		if err != nil {
			return err
		}
		if client == nil {
			return signInErr("the app this sign-in went through is gone: connect again")
		}
		secret, err := mcpClientSecret(ctx, u, client)
		if err != nil {
			return err
		}
		mask := builtin.Mask(code, flow.Verifier, secret)
		answer, err := mcpTokenRequest(ctx, flow.TokenEndpoint, client, secret, url.Values{
			"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {MCPCallbackURL(flow.IssuerKey)},
			"code_verifier": {flow.Verifier}, "resource": {flow.Resource},
		}, mask)
		if err != nil {
			forgetRejectedClient(ctx, client, err)
			return err
		}
		oldClient := conn.ClientRef
		if err := setMCPTokens(conn, answer, ""); err != nil {
			return err
		}
		conn.Name, conn.Resource, conn.Issuer, conn.TokenEndpoint, conn.RevocationEndpoint = flow.Name, flow.Resource, flow.Issuer, flow.TokenEndpoint, flow.RevocationEndpoint
		conn.ClientRef, conn.Status, conn.BrokenReason, conn.PendingFlow = client.ID, anorak_model.MCPConnectionConnected, "", ""
		conn.ConnectedUnix = timeutil.TimeStampNow()
		if answer.Scope == "" {
			conn.Scopes = strings.Join(flow.Scopes, " ")
		}
		ok, err := anorak_model.UpdateMCPConnection(ctx, conn, flowHash(flow.State), "name", "resource", "issuer", "token_endpoint",
			"revocation_endpoint", "client_ref", "status", "broken_reason", "pending_flow", "connected_unix", "access_token",
			"refresh_token", "token_type", "expiry_unix", "scopes")
		if err != nil {
			return err
		}
		if !ok {
			return signInErr("a newer sign-in or a disconnect replaced this one")
		}
		if err := clearServedMCPNeeds(ctx, conn); err != nil {
			log.Error("Unable to clear the MCP connection needs of user %d: %v", doer.ID, err)
		}
		if oldClient != client.ID {
			return anorak_model.DeleteUnusedMCPClient(ctx, oldClient)
		}
		return nil
	})
}

// setMCPTokens puts a token answer on the connection, encrypted; a refresh that gives no new refresh token keeps
// keptRefresh.
func setMCPTokens(conn *anorak_model.MCPConnection, a *mcpTokenAnswer, keptRefresh string) error {
	access, err := encrypt(a.AccessToken)
	if err != nil {
		return err
	}
	refresh := keptRefresh
	if a.RefreshToken != "" {
		if refresh, err = encrypt(a.RefreshToken); err != nil {
			return err
		}
	}
	conn.AccessToken, conn.RefreshToken, conn.TokenType, conn.ExpiryUnix = access, refresh, "Bearer", a.expiry()
	if a.Scope != "" {
		conn.Scopes = strings.Join(strings.Fields(a.Scope), " ")
	}
	return nil
}

// forgetRejectedClient drops Anorak's own registration when the provider no longer knows it, so the next connect
// registers again.
func forgetRejectedClient(ctx context.Context, c *anorak_model.MCPClient, err error) {
	if oe, ok := errors.AsType[*mcpOAuthError](err); ok && oe.Code == "invalid_client" && c.Source == anorak_model.MCPClientRegistered {
		if err := anorak_model.DeleteMCPClient(ctx, c.ID); err != nil {
			log.Error("Unable to forget MCP client %d: %v", c.ID, err)
		}
	}
}

// markMCPBroken sets the connection to Needs reconnecting, unless something newer wrote it. Call under its lock.
func markMCPBroken(ctx context.Context, conn *anorak_model.MCPConnection, reason string) error {
	conn.Status, conn.BrokenReason = anorak_model.MCPConnectionBroken, util.EllipsisDisplayString(reason, 500)
	_, err := anorak_model.UpdateMCPConnection(ctx, conn, "", "status", "broken_reason")
	return err
}

// mcpPersonalCred is a person's token for one server, and the masker for anything a call to it logs or answers.
type mcpPersonalCred struct {
	Token string
	Mask  func(string) string
	Conn  *anorak_model.MCPConnection
}

// mcpPersonalToken is u's token for the server at serverURL, refreshed when it runs out within a minute. An
// MCPNotConnectedError when there's no connection, or it needs reconnecting.
func mcpPersonalToken(ctx context.Context, u *user_model.User, serverURL string) (*mcpPersonalCred, error) {
	canon, err := CanonicalMCPURL(serverURL)
	if err != nil {
		return nil, &MCPNotConnectedError{URL: serverURL, Reason: "the address " + err.Error()}
	}
	if err := CheckToolActor(u); err != nil {
		return nil, &MCPNotConnectedError{URL: canon, Reason: err.Error()}
	}
	conn, err := anorak_model.GetMCPConnection(ctx, u.ID, canon)
	if err != nil {
		return nil, err
	}
	if conn == nil || !conn.Shown() {
		return nil, &MCPNotConnectedError{URL: canon}
	}
	if conn.Status == anorak_model.MCPConnectionBroken {
		return nil, &MCPNotConnectedError{URL: canon, Reason: conn.BrokenReason}
	}
	if conn.ExpiryUnix != 0 && time.Until(conn.ExpiryUnix.AsTime()) < mcpRefreshEarly {
		if conn, err = refreshMCPConnection(ctx, u, conn, false); err != nil {
			return nil, err
		}
	}
	return mcpCredOf(ctx, u, conn)
}

// mcpPersonalTokenRefused renews a token the server refused (401), once: a token another refresher already renewed is
// used as is. A provider that gives no way to renew it, or refuses the renewal, leaves the connection Needs
// reconnecting.
func mcpPersonalTokenRefused(ctx context.Context, u *user_model.User, refused *mcpPersonalCred) (*mcpPersonalCred, error) {
	conn, err := refreshMCPConnection(ctx, u, refused.Conn, true)
	if err != nil {
		return nil, err
	}
	return mcpCredOf(ctx, u, conn)
}

// mcpCredOf decrypts the connection's token and marks it used.
func mcpCredOf(ctx context.Context, u *user_model.User, conn *anorak_model.MCPConnection) (*mcpPersonalCred, error) {
	canon := conn.URL
	access, err := secret_module.DecryptSecret(setting.SecretKey, conn.AccessToken)
	if err != nil {
		reason := "Anorak can't read the kept sign-in any more, maybe because its SECRET_KEY changed"
		lockErr := globallock.LockAndDo(ctx, anorak_model.MCPConnectionLockKey(u.ID, canon), func(ctx context.Context) error {
			return markMCPBroken(ctx, conn, reason)
		})
		return nil, errors.Join(&MCPNotConnectedError{URL: canon, Reason: reason}, lockErr)
	}
	conn.LastUsedUnix = timeutil.TimeStampNow()
	if _, err := anorak_model.UpdateMCPConnection(ctx, conn, "", "last_used_unix"); err != nil {
		return nil, err
	}
	return &mcpPersonalCred{Token: access, Mask: builtin.Mask(access), Conn: conn}, nil
}

// refreshMCPConnection renews the tokens under the connection's lock, reading it again there: refresh tokens rotate,
// so a second refresher would use a spent one. A permanent refusal marks it broken; a passing failure (5xx, a
// timeout) only fails this use. refused renews a token the server refused although it hasn't run out.
func refreshMCPConnection(ctx context.Context, u *user_model.User, conn *anorak_model.MCPConnection, refused bool) (*anorak_model.MCPConnection, error) {
	var out *anorak_model.MCPConnection
	var notConnected error
	err := globallock.LockAndDo(ctx, anorak_model.MCPConnectionLockKey(u.ID, conn.URL), func(ctx context.Context) error {
		cur, err := anorak_model.GetMCPConnectionByID(ctx, conn.ID)
		if err != nil {
			return err
		}
		if cur == nil || cur.Status != anorak_model.MCPConnectionConnected {
			reason := ""
			if cur != nil {
				reason = cur.BrokenReason
			}
			notConnected = &MCPNotConnectedError{URL: conn.URL, Reason: reason}
			return nil
		}
		fresh := cur.ExpiryUnix == 0 || time.Until(cur.ExpiryUnix.AsTime()) >= mcpRefreshEarly
		if refused {
			fresh = cur.AccessToken != conn.AccessToken
		}
		if fresh {
			out = cur // another refresher got here first
			return nil
		}
		broken := func(reason string) error {
			notConnected = &MCPNotConnectedError{URL: cur.URL, Reason: reason}
			return markMCPBroken(ctx, cur, reason)
		}
		if cur.RefreshToken == "" && refused {
			return broken("the server refused the sign-in, and " + hostOf(cur.Issuer) + " gave no way to renew it")
		} else if cur.RefreshToken == "" {
			return broken("the sign-in ran out, and " + hostOf(cur.Issuer) + " gave no way to renew it")
		}
		refresh, err := secret_module.DecryptSecret(setting.SecretKey, cur.RefreshToken)
		if err != nil {
			return broken("Anorak can't read the kept sign-in any more, maybe because its SECRET_KEY changed")
		}
		client, err := anorak_model.GetMCPClient(ctx, cur.ClientRef)
		if err != nil {
			return err
		}
		if client == nil {
			return broken("the app it signed in through is gone")
		}
		secret, err := mcpClientSecret(ctx, u, client)
		if se, ok := errors.AsType[*MCPSignInError](err); ok {
			return broken(se.Message)
		} else if err != nil {
			return err
		}
		form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}}
		if cur.Resource != "" {
			form.Set("resource", cur.Resource)
		}
		answer, err := mcpTokenRequest(ctx, cur.TokenEndpoint, client, secret, form, builtin.Mask(refresh, secret))
		if oe, ok := errors.AsType[*mcpOAuthError](err); ok && oe.permanent() {
			forgetRejectedClient(ctx, client, err)
			return broken(oe.Error())
		} else if err != nil {
			return err
		}
		if err := setMCPTokens(cur, answer, cur.RefreshToken); err != nil {
			return err
		}
		ok, err := anorak_model.UpdateMCPConnection(ctx, cur, "", "access_token", "refresh_token", "token_type", "expiry_unix", "scopes")
		if err != nil {
			return broken("Anorak couldn't keep the renewed sign-in")
		}
		if !ok {
			notConnected = &MCPNotConnectedError{URL: cur.URL}
			return nil
		}
		out = cur
		return nil
	})
	if err != nil {
		return nil, err
	}
	if notConnected != nil {
		return nil, notConnected
	}
	return out, nil
}

// DisconnectMCP revokes the sign-in at the provider when it offers that (RFC 7009), then wipes the tokens and leaves a
// tombstone, so a late callback or refresh writes nothing. A failed revoke is logged; the person asked to remove it.
func DisconnectMCP(ctx context.Context, doer *user_model.User, id int64) error {
	conn, err := anorak_model.GetMCPConnectionByID(ctx, id)
	if err != nil {
		return err
	}
	if conn == nil || conn.OwnerID != doer.ID || !conn.Shown() {
		return util.ErrNotExist
	}
	return globallock.LockAndDo(ctx, anorak_model.MCPConnectionLockKey(doer.ID, conn.URL), func(ctx context.Context) error {
		cur, err := anorak_model.GetMCPConnectionByID(ctx, id)
		if err != nil || cur == nil {
			return err
		}
		revokeMCPConnection(ctx, doer, cur)
		return anorak_model.TombstoneMCPConnection(ctx, cur)
	})
}

func revokeMCPConnection(ctx context.Context, u *user_model.User, conn *anorak_model.MCPConnection) {
	if conn.RevocationEndpoint == "" || conn.Status != anorak_model.MCPConnectionConnected {
		return
	}
	token, hint := conn.RefreshToken, "refresh_token"
	if token == "" {
		token, hint = conn.AccessToken, "access_token"
	}
	value, err := secret_module.DecryptSecret(setting.SecretKey, token)
	if err != nil {
		return
	}
	client, err := anorak_model.GetMCPClient(ctx, conn.ClientRef)
	if err != nil || client == nil {
		return
	}
	secret, err := mcpClientSecret(ctx, u, client)
	if err != nil {
		log.Warn("MCP connection %d: not revoked at %s: %v", conn.ID, hostOf(conn.RevocationEndpoint), err)
		return
	}
	resp, err := postOAuthForm(ctx, conn.RevocationEndpoint, client, secret, url.Values{"token": {value}, "token_type_hint": {hint}})
	if err != nil {
		log.Warn("MCP connection %d: not revoked: %v", conn.ID, err)
		return
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Warn("MCP connection %d: %s answered the revoke with %d", conn.ID, hostOf(conn.RevocationEndpoint), resp.StatusCode)
	}
}

// registerSweepMCPConnectionsTask is replaced in tests, which load no locale for the task's name.
var registerSweepMCPConnectionsTask = func() error {
	return cron.RegisterTask("anorak_sweep_mcp_connections", &cron.BaseConfig{Enabled: true, RunAtStart: true, Schedule: "@every 24h"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error {
			return SweepMCPConnections(ctx)
		})
}

// SweepMCPConnections is the daily repair: connections of disabled or deleted accounts go (the disable and delete paths
// remove them already), and so do tombstones and unfinished sign-ins no flow could still finish.
func SweepMCPConnections(ctx context.Context) error {
	cutoff := timeutil.TimeStamp(time.Now().Add(-mcpSweepIdle).Unix())
	err := anorak_model.IterateMCPConnections(ctx, func(ctx context.Context, c *anorak_model.MCPConnection) error {
		u, err := user_model.GetUserByID(ctx, c.OwnerID)
		if err != nil && !user_model.IsErrUserNotExist(err) {
			return err
		}
		if u == nil || !u.IsActive || u.ProhibitLogin {
			return anorak_model.DeleteMCPConnectionLocked(ctx, c, nil)
		}
		if c.Shown() || c.UpdatedUnix >= cutoff {
			return nil
		}
		return anorak_model.DeleteMCPConnectionLocked(ctx, c, func(cur *anorak_model.MCPConnection) bool {
			return cur.Shown() || cur.UpdatedUnix >= cutoff
		})
	})
	if err != nil {
		return err
	}
	return anorak_model.DeleteStaleMCPPersonClients(ctx, cutoff)
}
