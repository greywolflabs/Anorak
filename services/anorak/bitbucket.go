// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	"gitea.dev/services/migrations"
)

// Bitbucket Cloud: a person signs in with an Atlassian API token
// with scopes for the Bitbucket app (app passwords stopped working in 2026). The API takes it as a bearer token and git
// as the password of a fixed user. Bitbucket's own words never reach a page, an error or a log: Anorak says known
// refusals in its own.

// bitbucketAPI is Bitbucket's API; tests point it at a fake.
var bitbucketAPI = "https://api.bitbucket.org/2.0"

// bitbucketGitUser is the user git signs in to Bitbucket as with an API token.
const bitbucketGitUser = "x-bitbucket-api-token-auth"

// bitbucketAPIToken is the kind of every Bitbucket sign-in.
const bitbucketAPIToken = "api_token"

// What a Bitbucket token can't do, as codes the page and the API name.
const (
	MissingBitbucketWorkspaces = "bitbucket_workspaces" // no read:workspace: its workspaces aren't listed, the owner is typed
	MissingBitbucketUnknown    = "bitbucket_unknown"    // Bitbucket doesn't say whether it may make repositories and push
)

var (
	errBitbucketUnauthorized = agentErr(http.StatusUnprocessableEntity, "token_refused", "Bitbucket refused the token")
	errBitbucketNotFound     = agentErr(http.StatusNotFound, "not_found", "Bitbucket can't find it, or the sign-in can't see it")
	errBitbucketForbidden    = agentErr(http.StatusUnprocessableEntity, "token_refused", "Bitbucket didn't let the sign-in do that: the token's scopes, or the account's rights there, don't allow it")
)

// bitbucketRefusals are Bitbucket's words for a refusal Anorak can say in its own; anything else is said without them.
var bitbucketRefusals = []struct{ match, say string }{
	{"already exists", "a repository with that name is already there"},
	{"privacy", "the workspace or project only takes private repositories"},
	{"private project", "the workspace or project only takes private repositories"},
	{"permission", "the sign-in may not make repositories there"},
	{"not allowed", "the sign-in may not make repositories there"},
	{"invalid slug", "Bitbucket doesn't take that name"},
	{"project", "Bitbucket can't use that project"},
}

// bitbucketRefusal says a Bitbucket refusal in Anorak's words.
func bitbucketRefusal(body []byte, status int) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &e)
	text := strings.ToLower(e.Error.Message)
	for _, r := range bitbucketRefusals {
		if text != "" && strings.Contains(text, r.match) {
			return r.say
		}
	}
	return fmt.Sprintf("Bitbucket answered %d", status)
}

// bitbucketClient calls Bitbucket's API with a person's token: at most 1 MiB an answer, within 30 seconds, never
// following a redirect, never using an answer that carries the token, and only where the server's lists let it (rule 13),
// checked before every call and again when each connection is made.
type bitbucketClient struct {
	token      string
	doer       *user_model.User // whom the lists are checked for: the signed-in person, or the publisher
	notFoundOK bool             // a GET Bitbucket can't find answers errBitbucketNotFound, not a refusal of the token
}

func (c *bitbucketClient) get(ctx context.Context, path string, v any) error {
	return c.send(ctx, http.MethodGet, path, nil, v)
}

// bitbucketNextPage is a next page's address Bitbucket gave, when it is on the API itself.
func bitbucketNextPage(next string) (string, bool) {
	u, err := url.Parse(next)
	api, apiErr := url.Parse(bitbucketAPI)
	if err != nil || apiErr != nil || u.Scheme != api.Scheme || u.Host != api.Host || u.User != nil || u.Fragment != "" || u.Opaque != "" ||
		!strings.HasPrefix(u.EscapedPath(), strings.TrimSuffix(api.EscapedPath(), "/")+"/") || strings.Contains(u.EscapedPath(), "/..") {
		return "", false
	}
	return strings.TrimPrefix(u.String(), bitbucketAPI), true
}

// send calls the API at path (under it), with a JSON body when in isn't nil.
func (c *bitbucketClient) send(ctx context.Context, method, path string, in, v any) error {
	address := bitbucketAPI + path
	if err := migrations.IsMigrateURLAllowed(bitbucketAPI+"/", c.doer); err != nil {
		return agentErr(http.StatusConflict, publishNotAllowed, "this server doesn't allow reaching bitbucket.org")
	}
	var payload io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, address, payload)
	if err != nil {
		return err
	}
	if c.token != "" { // without one, public repositories still answer
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	transport := migrations.NewMigrationHTTPTransport()
	transport.DisableKeepAlives = true // a new transport each time: the lists may have changed
	client := &http.Client{Timeout: 30 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse // its address could carry the token
	}}
	resp, err := client.Do(req)
	if err != nil {
		return agentErr(http.StatusBadGateway, "upstream_unreachable", "Bitbucket didn't answer, or answered from somewhere this server may not reach")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	if err != nil {
		return agentErr(http.StatusBadGateway, "upstream_unreachable", "Bitbucket's answer broke off")
	}
	switch {
	case bitbucketEchoes(body, c.token):
		return agentErr(http.StatusBadGateway, "upstream_failed", "Bitbucket sent the token back in its answer: Anorak didn't use it")
	case resp.StatusCode >= 300 && resp.StatusCode <= 399:
		return agentErr(http.StatusBadGateway, "upstream_failed", "Bitbucket answered with a redirect, which Anorak doesn't follow")
	case resp.StatusCode == http.StatusUnauthorized:
		return errBitbucketUnauthorized
	case resp.StatusCode == http.StatusNotFound && method == http.MethodGet && c.notFoundOK:
		return errBitbucketNotFound
	case resp.StatusCode == http.StatusTooManyRequests:
		return agentErr(http.StatusServiceUnavailable, "rate_limited", "Bitbucket's rate limit is reached: try again in a few minutes")
	case resp.StatusCode == http.StatusForbidden:
		return errBitbucketForbidden
	case resp.StatusCode == http.StatusNotFound && method == http.MethodGet:
		return agentErr(http.StatusUnprocessableEntity, "token_refused", "the sign-in can't see that on Bitbucket")
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusConflict || resp.StatusCode == http.StatusUnprocessableEntity:
		return agentErr(http.StatusConflict, "upstream_refused", "Bitbucket refused it: %s", bitbucketRefusal(body, resp.StatusCode))
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return agentErr(http.StatusBadGateway, "upstream_failed", "Bitbucket answered %d", resp.StatusCode)
	case v == nil || len(body) == 0:
		return nil
	}
	if err := json.Unmarshal(body, v); err != nil {
		return agentErr(http.StatusBadGateway, "upstream_failed", "Bitbucket gave an answer Anorak can't read")
	}
	return nil
}

// bitbucketLinkEchoes reports whether a link carries the token once its percent-encoding is undone, however many
// times over (up to a bound: a link still encoded after that counts as carrying it).
func bitbucketLinkEchoes(link, token string) bool {
	for _, unescape := range []func(string) (string, error){url.PathUnescape, url.QueryUnescape} {
		s := link
		for i := 0; ; i++ {
			if bitbucketEchoes([]byte(s), token) || i == 8 {
				return true
			}
			next, err := unescape(s)
			if err != nil {
				return true
			} else if next == s {
				break
			}
			s = next
		}
	}
	return false
}

// bitbucketPages bounds how many pages of a list Anorak reads.
const bitbucketPages = 10

// bitbucketList reads every page of a Bitbucket list, up to bitbucketPages; complete says whether it got to the end.
func bitbucketList[T any](ctx context.Context, c *bitbucketClient, path string) (all []T, complete bool, err error) {
	for range bitbucketPages {
		var page struct {
			Values []T    `json:"values"`
			Next   string `json:"next"`
		}
		if err := c.get(ctx, path, &page); err != nil {
			return nil, false, err
		}
		all = append(all, page.Values...)
		if page.Next == "" {
			return all, true, nil
		}
		next, ok := bitbucketNextPage(page.Next)
		if !ok || bitbucketLinkEchoes(page.Next, c.token) {
			return nil, false, agentErr(http.StatusBadGateway, "upstream_failed", "Bitbucket named a next page somewhere else: Anorak didn't follow it")
		}
		path = next
	}
	return all, false, nil
}

// bitbucketEchoes reports whether an answer carries the token anywhere: as sent, escaped in a JSON string, or base64
// or hex encoded.
func bitbucketEchoes(body []byte, token string) bool {
	if token == "" {
		return false
	}
	t := []byte(token)
	forms := [][]byte{t, []byte(base64.RawStdEncoding.EncodeToString(t)), []byte(base64.RawURLEncoding.EncodeToString(t))}
	texts := [][]byte{body}
	var answer any
	if json.Unmarshal(body, &answer) == nil {
		texts = append(texts, []byte(strings.Join(jsonStrings(answer, nil), "\n")))
	}
	for _, text := range texts {
		for _, form := range forms {
			if bytes.Contains(text, form) {
				return true
			}
		}
		if bytes.Contains(bytes.ToLower(text), []byte(hex.EncodeToString(t))) {
			return true
		}
	}
	return false
}

// jsonStrings is every key and string in a decoded JSON value.
func jsonStrings(v any, out []string) []string {
	switch v := v.(type) {
	case string:
		out = append(out, v)
	case []any:
		for _, e := range v {
			out = jsonStrings(e, out)
		}
	case map[string]any:
		for k, e := range v {
			out = jsonStrings(e, append(out, k))
		}
	}
	return out
}

var bitbucketLoginRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,254}$`)

// bitbucketName is a name Bitbucket gave that Anorak may show: some text, at most 100 characters, nothing unprintable.
func bitbucketName(s string) (string, bool) {
	s = strings.TrimSpace(s)
	return s, s != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= 100 && !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) })
}

// checkBitbucketToken checks a person's Bitbucket API token with Bitbucket: it must take it, and what it can't do is
// said rather than refused (rule 3). Bitbucket doesn't show a token's scopes, so only listing workspaces is checked.
func checkBitbucketToken(ctx context.Context, token string, doer *user_model.User) (*accountToken, error) {
	if len(token) < 8 || len(token) > 512 || strings.ContainsAny(token, " \t\r\n") {
		return nil, refuseAuth("that isn't a Bitbucket API token")
	}
	c := &bitbucketClient{token: token, doer: doer}
	var user struct {
		Username    string `json:"username"`
		Nickname    string `json:"nickname"`
		DisplayName string `json:"display_name"`
	}
	if err := c.get(ctx, "/user", &user); errors.Is(err, errBitbucketUnauthorized) && strings.HasPrefix(token, "ATCTT") {
		return nil, refuseAuth("use an API token from your Atlassian account: a workspace, project or repository access token can't list your workspaces or make repositories")
	} else if errors.Is(err, errBitbucketForbidden) {
		return nil, refuseAuth("the token needs the read:user:bitbucket scope for Anorak to see whose it is")
	} else if err != nil {
		return nil, err
	}
	login, ok := user.Username, bitbucketLoginRe.MatchString(user.Username) // the username, else the names people see
	for _, name := range []string{user.Nickname, user.DisplayName} {
		if !ok {
			login, ok = bitbucketName(name)
		}
	}
	if !ok {
		return nil, agentErr(http.StatusBadGateway, "upstream_failed", "Bitbucket didn't say whose token it is")
	}
	t := &accountToken{kind: bitbucketAPIToken, login: login, missing: []string{}}
	var workspaces struct{}
	if err := c.get(ctx, "/user/workspaces?pagelen=1", &workspaces); errors.Is(err, errBitbucketForbidden) {
		t.missing = append(t.missing, MissingBitbucketWorkspaces)
	} else if err != nil {
		return nil, err
	}
	t.missing = append(t.missing, MissingBitbucketUnknown)
	return t, nil
}

// BitbucketTokenLink is where a person makes the API token: Atlassian's page, where they pick the Bitbucket app and
// the scopes the Git hosts page names, since it can't tick them for Anorak.
func BitbucketTokenLink() string {
	return "https://id.atlassian.com/manage-profile/security/api-tokens"
}

// MockBitbucketAPI points Bitbucket's API at a fake, for tests in other packages; it gives back the undo.
func MockBitbucketAPI(apiURL string) func() {
	was := bitbucketAPI
	bitbucketAPI = apiURL
	return func() { bitbucketAPI = was }
}

// bitbucketHost is Bitbucket Cloud, as a place to publish to. Its repositories have no number: their UUID, which a
// rename or a move to another workspace keeps, says which one it is.
type bitbucketHost struct {
	c bitbucketClient
}

// bitbucketRepo is a repository as Bitbucket's API gives it.
type bitbucketRepo struct {
	UUID       string `json:"uuid"`
	FullName   string `json:"full_name"`
	IsPrivate  bool   `json:"is_private"`
	Mainbranch *struct {
		Name string `json:"name"`
	} `json:"mainbranch"`
	Workspace struct {
		UUID string `json:"uuid"`
	} `json:"workspace"`
}

var (
	bitbucketUUIDRe      = regexp.MustCompile(`^\{[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\}$`)
	bitbucketWorkspaceRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,99}$`)
	bitbucketSlugRe      = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)
	bitbucketProjectRe   = regexp.MustCompile(`^[A-Za-z0-9_]{1,128}$`)
	errBitbucketAnswer   = agentErr(http.StatusBadGateway, "upstream_failed", "Bitbucket gave an answer Anorak can't use")
)

// BitbucketRepoID is the number Anorak keeps for a Bitbucket repository: from its UUID, so one repository has one
// number, which the publish table's unique index holds to one Anorak repository; the UUID itself is compared too.
func BitbucketRepoID(uuid string) int64 {
	sum := sha256.Sum256([]byte(strings.ToLower(uuid)))
	return int64(binary.BigEndian.Uint64(sum[:8]) >> 1)
}

func (h *bitbucketHost) kind() string     { return GitHostBitbucket }
func (h *bitbucketHost) baseURL() string  { return "" }
func (h *bitbucketHost) name() string     { return "Bitbucket" }
func (h *bitbucketHost) label() string    { return "bitbucket.org" }
func (h *bitbucketHost) repoWord() string { return "repository" }

func (h *bitbucketHost) validPath(owner, name string) bool {
	return bitbucketWorkspaceRe.MatchString(owner) && bitbucketSlugRe.MatchString(name) && name != "." && name != ".."
}

// sameHost holds by the answer having been read: every Bitbucket repository lives on bitbucket.org.
func (h *bitbucketHost) sameHost(*hostRepo) error { return nil }

func (h *bitbucketHost) allowed() error {
	for _, address := range []string{bitbucketWeb + "/", bitbucketAPI + "/"} {
		if err := migrations.IsMigrateURLAllowed(address, h.c.doer); err != nil {
			return agentErr(http.StatusConflict, publishNotAllowed, "this server doesn't allow reaching bitbucket.org")
		}
	}
	return nil
}

func (h *bitbucketHost) gitURL(owner, name string) string { return bitbucketGitURL(owner, name) }

// bitbucketWeb is where Bitbucket's pages and git live; bitbucketGitURL is a repository's git address. Tests point them
// at a fake and a folder.
var (
	bitbucketWeb    = "https://bitbucket.org"
	bitbucketGitURL = func(owner, name string) string { return bitbucketWeb + "/" + owner + "/" + name + ".git" }
)

// MockBitbucket points Bitbucket at a fake whose git repositories are folders under gitDir, for tests in other
// packages; it gives back the undo.
func MockBitbucket(webURL, gitDir string) func() {
	wasWeb, wasAPI, wasGit := bitbucketWeb, bitbucketAPI, bitbucketGitURL
	bitbucketWeb, bitbucketAPI = webURL, webURL+"/2.0"
	bitbucketGitURL = func(owner, name string) string { return "file://" + gitDir + "/" + owner + "/" + name + ".git" }
	return func() { bitbucketWeb, bitbucketAPI, bitbucketGitURL = wasWeb, wasAPI, wasGit }
}

func (h *bitbucketHost) webURL(owner, name string) string {
	return bitbucketWeb + "/" + owner + "/" + name
}

func (h *bitbucketHost) compareURL(owner, name, base, theirs string) string {
	if base == "" {
		return h.webURL(owner, name) + "/commits/" + theirs
	}
	return h.webURL(owner, name) + "/branches/compare/" + theirs + "%0D" + base // what theirs has that base doesn't
}

func (h *bitbucketHost) lfsURL(owner, name string) string {
	return h.webURL(owner, name) + ".git/info/lfs"
}

// lfsTransport checks every LFS request against the server's lists when it connects: Bitbucket names where the
// objects go.
func (h *bitbucketHost) lfsTransport() *http.Transport { return migrations.NewMigrationHTTPTransport() }

func (h *bitbucketHost) gitEnv() []string { return upstreamGitEnvAs(bitbucketGitUser, h.c.token) }

func (h *bitbucketHost) authHeader() string {
	return "Basic " + basicAuthAs(bitbucketGitUser, h.c.token)
}
func (h *bitbucketHost) redact(s string) string { return redactUpstream(s, h.c.token) }

// gitText is only a reason Anorak knows, as for a GitLab.
func (h *bitbucketHost) gitText(s string) string {
	lower := strings.ToLower(s)
	for _, r := range bitbucketGitReasons {
		if strings.Contains(lower, r.match) {
			return r.say
		}
	}
	return "Bitbucket gave a reason Anorak doesn't show"
}

// bitbucketBranchRestricted is what gitText says for a push a branch restriction refused.
const bitbucketBranchRestricted = "a branch restriction on Bitbucket doesn't let the sign-in push there"

var bitbucketGitReasons = []struct{ match, say string }{
	{"branch restriction", bitbucketBranchRestricted},
	{"permission denied to update branch", bitbucketBranchRestricted},
	{"restricted", bitbucketBranchRestricted},
	{"non-fast-forward", "Bitbucket has commits Anorak doesn't"},
	{"fetch first", "Bitbucket has commits Anorak doesn't"},
	{"from proxy", "this server's rules don't let it reach Bitbucket"},
	{"authentication failed", "Bitbucket refused the sign-in"},
	{"returned error: 401", "Bitbucket refused the sign-in"},
	{"returned error: 403", "Bitbucket refused the sign-in, or it may not push there"},
	{"permission", "the sign-in may not push there"},
	{"not found", "Bitbucket can't find the repository, or the sign-in can't see it"},
	{"returned error: 404", "Bitbucket can't find the repository, or the sign-in can't see it"},
	{"could not resolve host", "Bitbucket didn't answer"},
	{"connection refused", "Bitbucket didn't answer"},
	{"timed out", "Bitbucket didn't answer"},
	{"ssl", "Bitbucket's certificate wasn't accepted"},
	{"certificate", "Bitbucket's certificate wasn't accepted"},
}

// host reads a repository's answer: its workspace and slug must be ones Anorak takes, since they go into addresses
// and pages, and a main branch it can't name is none.
func (h *bitbucketHost) host(ctx context.Context, r *bitbucketRepo) (*hostRepo, error) {
	owner, name, ok := strings.Cut(r.FullName, "/")
	if !ok || !h.validPath(owner, name) || !bitbucketUUIDRe.MatchString(r.UUID) || !bitbucketUUIDRe.MatchString(r.Workspace.UUID) {
		return nil, errBitbucketAnswer
	}
	hr := &hostRepo{ID: BitbucketRepoID(r.UUID), Key: r.Workspace.UUID + "/" + r.UUID, Owner: owner, Name: name, Private: r.IsPrivate, WebURL: h.webURL(owner, name)}
	if r.Mainbranch != nil && git.IsValidRefPattern(r.Mainbranch.Name) && !strings.HasPrefix(r.Mainbranch.Name, "-") {
		hr.DefaultBranch = r.Mainbranch.Name
	}
	var err error
	hr.CanPush, hr.PushUnknown, err = h.canPush(ctx, owner, r.UUID)
	return hr, err
}

// canPush asks Bitbucket what the sign-in may do in the repository: write or admin can push. When Bitbucket doesn't let
// the token read it, Anorak doesn't know, and the first push tells.
func (h *bitbucketHost) canPush(ctx context.Context, workspace, uuid string) (can, unknown bool, err error) {
	type permission struct {
		Permission string `json:"permission"`
		Repository struct {
			UUID string `json:"uuid"`
		} `json:"repository"`
	}
	q := url.Values{"q": {`repository.uuid="` + uuid + `"`}}.Encode()
	list, complete, err := bitbucketList[permission](ctx, &h.c, "/user/workspaces/"+url.PathEscape(workspace)+"/permissions/repositories?"+q)
	switch {
	case errors.Is(err, errBitbucketForbidden):
		return true, true, nil
	case err != nil:
		return false, false, err
	}
	for _, p := range list {
		if strings.EqualFold(p.Repository.UUID, uuid) {
			return p.Permission == "write" || p.Permission == "admin", false, nil
		}
	}
	return !complete, !complete, nil // a list cut short may hold it further on
}

func (h *bitbucketHost) get(ctx context.Context, path string) (*hostRepo, error) {
	r := &bitbucketRepo{}
	c := h.c
	c.notFoundOK = true
	if err := c.get(ctx, path, r); errors.Is(err, errBitbucketNotFound) {
		return nil, errHostRepoNotFound
	} else if err != nil {
		return nil, err
	}
	return h.host(ctx, r)
}

// repoByKey finds the repository by its workspace's and its own UUID, which renames keep.
func (h *bitbucketHost) repoByKey(ctx context.Context, key string) (*hostRepo, error) {
	workspace, uuid, ok := strings.Cut(key, "/")
	if !ok || !bitbucketUUIDRe.MatchString(workspace) || !bitbucketUUIDRe.MatchString(uuid) {
		return nil, errHostRepoNotFound
	}
	hr, err := h.get(ctx, "/repositories/"+url.PathEscape(workspace)+"/"+url.PathEscape(uuid))
	if err == nil && !strings.EqualFold(hostRepoIdentity(hr.Key), uuid) {
		return nil, errBitbucketAnswer
	}
	return hr, err
}

func (h *bitbucketHost) repoByPath(ctx context.Context, owner, name string) (*hostRepo, error) {
	return h.get(ctx, "/repositories/"+url.PathEscape(strings.ToLower(owner))+"/"+url.PathEscape(strings.ToLower(name)))
}

// owners is the workspaces the sign-in belongs to, those it administers first; without read:workspace, none, and the
// workspace is typed.
func (h *bitbucketHost) owners(ctx context.Context, _ string) ([]string, error) {
	type access struct {
		Administrator bool `json:"administrator"`
		Workspace     struct {
			Slug string `json:"slug"`
		} `json:"workspace"`
	}
	list, _, err := bitbucketList[access](ctx, &h.c, "/user/workspaces?pagelen=100") // past the bound, the workspace is typed
	if errors.Is(err, errBitbucketForbidden) {
		return []string{}, nil
	} else if err != nil {
		return nil, err
	}
	list = slices.DeleteFunc(list, func(a access) bool { return !bitbucketWorkspaceRe.MatchString(a.Workspace.Slug) })
	slices.SortStableFunc(list, func(a, b access) int {
		if a.Administrator != b.Administrator {
			return util.Iif(a.Administrator, -1, 1)
		}
		return strings.Compare(a.Workspace.Slug, b.Workspace.Slug)
	})
	out := make([]string, 0, len(list))
	for _, a := range list {
		out = append(out, a.Workspace.Slug)
	}
	return slices.Compact(out), nil
}

// projects is the workspace's projects a new repository can go in, and whether Bitbucket let the sign-in read them.
func (h *bitbucketHost) projects(ctx context.Context, workspace string) ([]api.PublishProject, bool, error) {
	type project struct {
		Key  string `json:"key"`
		Name string `json:"name"`
	}
	list, _, err := bitbucketList[project](ctx, &h.c, "/workspaces/"+url.PathEscape(strings.ToLower(workspace))+"/projects?pagelen=100") // past the bound, the key is typed
	if errors.Is(err, errBitbucketForbidden) || errors.Is(err, errBitbucketNotFound) {
		return []api.PublishProject{}, false, nil
	} else if err != nil {
		var ae *AgentError
		if errors.As(err, &ae) && ae.Code == "token_refused" { // a workspace the sign-in can't see: the place check says so
			return []api.PublishProject{}, false, nil
		}
		return nil, false, err
	}
	out := make([]api.PublishProject, 0, len(list))
	for _, p := range list {
		name, ok := bitbucketName(p.Name)
		if bitbucketProjectRe.MatchString(p.Key) && ok {
			out = append(out, api.PublishProject{Key: p.Key, Name: name})
		}
	}
	return out, true, nil
}

func (h *bitbucketHost) create(ctx context.Context, _, owner, name string, private bool, description, project string) (*hostRepo, error) {
	body := map[string]any{"scm": "git", "name": name, "is_private": private, "description": cutUTF8(description, 2000)}
	if project != "" {
		body["project"] = map[string]string{"key": project}
	}
	r := &bitbucketRepo{}
	err := h.c.send(ctx, http.MethodPost, "/repositories/"+url.PathEscape(strings.ToLower(owner))+"/"+url.PathEscape(strings.ToLower(name)), body, r)
	if ae, ok := errors.AsType[*AgentError](err); ok && ae.Code == "upstream_refused" {
		return nil, agentErr(http.StatusConflict, "create_refused", "Bitbucket didn't make %s/%s: %s", owner, name, strings.TrimPrefix(ae.Msg, "Bitbucket refused it: "))
	} else if ok && ae.Code == "token_refused" {
		return nil, agentErr(http.StatusConflict, "create_refused", "Bitbucket didn't let the sign-in make %s/%s: it needs the admin:repository:bitbucket scope and the right to make repositories there", owner, name)
	} else if err != nil {
		return nil, err
	}
	return h.host(ctx, r)
}

func (h *bitbucketHost) setDefaultBranch(ctx context.Context, r *hostRepo, branch string) error {
	workspace, uuid, _ := strings.Cut(r.Key, "/")
	return h.c.send(ctx, http.MethodPut, "/repositories/"+url.PathEscape(workspace)+"/"+url.PathEscape(uuid), map[string]any{"mainbranch": map[string]string{"name": branch}}, nil)
}
