// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/organization"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
)

// The ask_permission card of docs/anorak/agents.md ("The `ask_permission` card"): the check answers the card for an
// Ask me request, and the approved call makes that one request through the API's own router as the driver.

// routeWords say what one route of a row does, for its card.
type routeWords struct {
	method string
	path   string // {x} is one segment, {x...} the rest of the path; {o}/{r} a repository
	text   string // {x} is a path value, {repo} the repository, {body.a.b} a body field
	say    func(names map[string]string, body map[string]any) string
	undo   string
}

func ws(method, path, text, undo string) routeWords {
	return routeWords{method: method, path: path, text: text, undo: undo}
}

func wf(method, path string, say func(map[string]string, map[string]any) string, undo string) routeWords {
	return routeWords{method: method, path: path, say: say, undo: undo}
}

// stateRoutes are the routes whose cards show their target's state, which the approved call pins too.
var stateRoutes = []string{"DELETE /repos/{o}/{r}", "PATCH /repos/{o}/{r} archived", "POST /repos/{o}/{r}/transfer", "DELETE /orgs/{org}", "DELETE /orgs/{org}/repos", "POST /repos/{o}/{r}/pulls/{index}/merge", "POST " + approvalDecisionPath, "POST /repos/{o}/{r}/pipelines/node-tests", "POST /repos/{o}/{r}/pipelines/run-as", "PUT /repos/{o}/{r}/pipelines/mcp-servers/{name}/allowance", "POST " + restoreBranchPath, "POST " + approveChecksPath}

// wordsMatch matches a words path against a request's segments, in their own case, answering its placeholders' values.
func wordsMatch(pattern string, segs []string) (map[string]string, int, bool) {
	want := strings.Split(strings.Trim(pattern, "/"), "/")
	vals, literal := map[string]string{}, 0
	for i, w := range want {
		if i >= len(segs) {
			return nil, 0, false
		}
		name, isVar := strings.CutPrefix(w, "{")
		if !isVar {
			if !strings.EqualFold(w, segs[i]) {
				return nil, 0, false
			}
			literal++
			continue
		}
		name = strings.TrimSuffix(name, "}")
		if rest, ok := strings.CutSuffix(name, "..."); ok {
			vals[rest] = strings.Join(segs[i:], "/")
			return vals, literal, i == len(want)-1
		}
		vals[name] = segs[i]
	}
	return vals, literal, len(segs) == len(want)
}

// findWords is the words of a row that match a request, the most literal first, with its placeholders' values.
func findWords(route *agentRoute, method string, segs []string) (*routeWords, map[string]string) {
	var best *routeWords
	var bestVals map[string]string
	most := -1
	for i := range route.words {
		w := &route.words[i]
		if !strings.EqualFold(w.method, method) {
			continue
		}
		if vals, literal, ok := wordsMatch(w.path, segs); ok && literal > most {
			best, bestVals, most = w, vals, literal
		}
	}
	return best, bestVals
}

// AgentRouteHasWords reports whether the route table has words for an API write, for the test of every route the
// router registers.
func AgentRouteHasWords(method, path string) bool {
	segs, ok := apiPathSegments(path, true)
	if !ok {
		return false
	}
	r := matchAgentRoute(method, segs, "", func() bool { return false })
	if r == nil || r.group == routeRead || r.group == routeRefused {
		return r != nil
	}
	w, _ := findWords(r, method, segs)
	return w != nil
}

// AgentWordsPlaceholders are the path placeholders the route table's words use, for the test that each one either
// resolves or is kept as written.
func AgentWordsPlaceholders() []string {
	seen := map[string]bool{}
	for _, r := range agentRoutes {
		for _, w := range r.words {
			for seg := range strings.SplitSeq(w.path, "/") {
				if name, ok := strings.CutPrefix(seg, "{"); ok {
					seen[strings.TrimSuffix(strings.TrimSuffix(name, "}"), "...")] = true
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// resolvedPlaceholders resolve to an ID or a commit; literalPlaceholders are IDs already, or names of things the
// request itself names, pinned as written by the canonical request.
var (
	resolvedPlaceholders = []string{"o", "r", "org", "user", "owner", "index", "branch", "tag", "team", "teamid", "ciowner", "cirepo"}
	literalPlaceholders  = []string{"id", "runner", "cron", "name", "name2", "type", "version", "secret", "variable", "artifact", "run", "job", "workflow", "sha", "rule", "topic", "page", "file", "attachment", "position", "column", "issue", "folder", "task", "oid", "invite"}
)

// AgentPlaceholderKnown reports whether the pin knows what a placeholder is.
func AgentPlaceholderKnown(name string) bool {
	return slices.Contains(resolvedPlaceholders, name) || slices.Contains(literalPlaceholders, name)
}

func renderWords(text string, names map[string]string, body map[string]any) string {
	var b strings.Builder
	for {
		open := strings.IndexByte(text, '{')
		if open < 0 {
			b.WriteString(text)
			break
		}
		end := strings.IndexByte(text[open:], '}')
		if end < 0 {
			b.WriteString(text)
			break
		}
		b.WriteString(text[:open])
		key := text[open+1 : open+end]
		if field, ok := strings.CutPrefix(key, "body."); ok {
			b.WriteString(bodyWord(body, field))
		} else {
			b.WriteString(names[key])
		}
		text = text[open+end+1:]
	}
	return b.String()
}

// bodyWord is a body field as a card says it: text as it is, a list joined, anything else as JSON, and "(not given)".
func bodyWord(body map[string]any, field string) string {
	var v any = body
	for part := range strings.SplitSeq(field, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return "(not given)"
		}
		if v, ok = m[part]; !ok {
			return "(not given)"
		}
	}
	switch t := v.(type) {
	case string:
		return strconv.Quote(cutWords(t, 120))
	case []any:
		parts := make([]string, 0, len(t))
		for _, e := range t {
			if s, ok := e.(string); ok {
				parts = append(parts, s)
			} else {
				b, _ := json.Marshal(e)
				parts = append(parts, string(b))
			}
		}
		return cutWords(strings.Join(parts, ", "), 200)
	default:
		b, _ := json.Marshal(t)
		return cutWords(string(b), 120)
	}
}

func cutWords(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// repoEditWords say what a repository edit sets, field by field.
func repoEditWords(names map[string]string, body map[string]any) string {
	return editWords("Change "+names["repo"], "Archive "+names["repo"], "Unarchive "+names["repo"], body, map[string]string{
		"name": "rename it to %s", "private": "", "default_branch": "default branch %s", "description": "description %s",
		"website": "website %s", "template": "template %s", "has_issues": "issues %s", "has_wiki": "wiki %s",
		"has_pull_requests": "pull requests %s", "has_actions": "Actions %s", "has_projects": "projects %s",
		"has_packages": "packages %s", "has_releases": "releases %s", "mirror_interval": "mirror interval %s",
	})
}

// orgEditWords say what an organization edit sets.
func orgEditWords(names map[string]string, body map[string]any) string {
	return editWords("Change organization "+names["org"], "", "", body, map[string]string{
		"visibility": "visibility %s", "full_name": "full name %s", "description": "description %s", "website": "website %s",
		"location": "location %s", "email": "email %s", "repo_admin_change_team_access": "repository admins change team access %s",
	})
}

func editWords(change, archive, unarchive string, body map[string]any, phrases map[string]string) string {
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(body)) {
		v := body[k]
		switch {
		case k == "archived" && v == true && archive != "":
			parts = append(parts, strings.ToLower(archive[:1])+archive[1:]+" (read-only, its agents stop)")
		case k == "archived" && archive != "":
			parts = append(parts, strings.ToLower(unarchive[:1])+unarchive[1:])
		case k == "private" && v == true:
			parts = append(parts, "make it private")
		case k == "private":
			parts = append(parts, "make it public")
		case phrases[k] != "":
			parts = append(parts, fmt.Sprintf(phrases[k], bodyWord(body, k)))
		default:
			parts = append(parts, k+" "+bodyWord(body, k))
		}
	}
	if len(parts) == 1 && strings.HasPrefix(parts[0], "archive") || len(parts) == 1 && strings.HasPrefix(parts[0], "unarchive") {
		return strings.ToUpper(parts[0][:1]) + parts[0][1:]
	}
	if len(parts) == 0 {
		return change + ": nothing"
	}
	return change + ": " + strings.Join(parts, ", ")
}

// askRequest is an asked request made canonical: the method, the escaped path under /api/v1 with its query, and the
// body as deterministic JSON.
type askRequest struct {
	Method string     `json:"method"`
	Path   string     `json:"path"`
	Body   json.Value `json:"body,omitzero"`
}

var errNeedsNoCard = agentErr(http.StatusUnprocessableEntity, "invalid", "this needs no card: send it directly")

// canonicalAsk checks an ask's input and makes its request canonical.
func canonicalAsk(in agent.PermissionAskInput) (*askRequest, error) {
	method := strings.ToUpper(in.Method)
	if !slices.Contains([]string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}, method) {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "method must be POST, PUT, PATCH or DELETE")
	}
	if n := utf8.RuneCountInString(strings.TrimSpace(in.Reason)); n < 1 || n > agent.MaxPermissionReason || !utf8.ValidString(in.Reason) {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "reason must be 1 to %d characters: why you want it, in your own words", agent.MaxPermissionReason)
	}
	u, err := url.Parse(in.Path)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Fragment != "" || !strings.HasPrefix(in.Path, "/") {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "path must be the API path as it was sent, such as /api/v1/repos/owner/name")
	}
	path := u.EscapedPath()
	if !strings.HasPrefix(strings.ToLower(path)+"/", "/api/v1/") {
		path = "/api/v1" + path
	}
	clean := strings.TrimSuffix(path, "/")
	if strings.Contains(clean, "//") || strings.Contains(clean+"/", "/./") || strings.Contains(clean+"/", "/../") {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "path must not hold empty, . or .. segments")
	}
	if escaped, ok := apiPathSegments(path, true); ok {
		decoded, _ := apiPathSegments(u.Path, false)
		if !strings.HasPrefix(strings.ToLower(u.Path)+"/", "/api/v1/") {
			decoded, _ = apiPathSegments("/api/v1"+u.Path, false)
		}
		if !slices.Equal(escaped, decoded) {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "path must not hold an escaped slash")
		}
	}
	if u.RawQuery != "" {
		path += "?" + u.RawQuery
	}
	r := &askRequest{Method: method, Path: path}
	if len(in.Body) > 0 && string(in.Body) != "null" {
		if len(in.Body) > agent.MaxPermissionBody {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "body must be at most %d KiB", agent.MaxPermissionBody/1024)
		}
		if r.Body, err = agent.CanonicalJSON(in.Body); err != nil {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "body must be JSON")
		}
	}
	return r, nil
}

func (r *askRequest) httpRequest(ctx context.Context) *http.Request {
	req, _ := http.NewRequestWithContext(ctx, r.Method, "http://anorak.internal"+r.Path, bytes.NewReader(r.Body)) // canonicalAsk checked the path
	if len(r.Body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	return req
}

func (r *askRequest) bodyDigest() [32]byte { return sha256.Sum256(r.Body) }

// askPin is what a card was read from: the canonical request, the IDs its names point at and what it shows.
type askPin struct {
	Request askRequest     `json:"request"`
	IDs     map[string]any `json:"ids"`
	Touches []string       `json:"touches"`
	card    *agent.PermissionCard
	group   string
}

// permissionCard runs an ask through the decision of the API's check with the task's settings and answers its card,
// or why it gets none.
func permissionCard(ctx context.Context, d *leaseDriver, in agent.PermissionAskInput) (*askPin, error) {
	if d.turn.Mode != agent.PhaseBuild {
		return nil, agentErr(http.StatusForbidden, "refused", "only a build turn asks on a card")
	}
	r, err := canonicalAsk(in)
	if err != nil {
		return nil, err
	}
	req := r.httpRequest(ctx)
	w, err := agentWriteAnswer(ctx, d.task, d.turn.Mode, d.driver, req)
	switch {
	case err != nil:
		return nil, err
	case w == nil || w.answer == agent.PermissionDo:
		return nil, errNeedsNoCard
	case w.answer == agent.PermissionNever || w.upload:
		return nil, groupRefusal(w, req)
	}
	var body map[string]any
	if len(r.Body) > 0 {
		_ = json.Unmarshal(r.Body, &body) // a body that isn't an object has no fields to name
	}
	shown := agent.MaskRequestBody(r.Path, r.Body)
	var shownBody map[string]any
	_ = json.Unmarshal(shown, &shownBody)
	pin := &askPin{Request: *r, IDs: map[string]any{}, Touches: []string{}, group: w.group}
	card := &agent.PermissionCard{Group: w.group, GroupName: agent.PermissionGroupName(w.group), Undo: agent.UndoUnknown, Reason: strings.TrimSpace(in.Reason)}
	var words *routeWords
	var vals map[string]string
	segs := originalSegments(r.Path)
	if w.route != nil {
		words, vals = findWords(w.route, r.Method, segs)
	}
	if words == nil {
		vals = map[string]string{}
	}
	names, err := pin.resolve(ctx, d.driver, vals, body)
	if err != nil {
		return nil, err
	}
	if words != nil && isStateRoute(words, r.Method, w.route) {
		if err := pin.showState(ctx, d.driver, words, vals, body); err != nil {
			return nil, err
		}
	}
	if words != nil {
		card.Known, card.Undo = true, words.undo
		if words.say != nil {
			card.Sentence = words.say(names, shownBody)
		} else {
			card.Sentence = renderWords(words.text, names, shownBody)
		}
	} else {
		card.Sentence = "Make a request Anorak has no words for: " + r.Method + " " + agent.MaskRequestPath(r.Path)
	}
	card.Sentence = cutWords(card.Sentence, 300)
	card.Touches = pin.Touches
	shownCut := shown
	if len(shownCut) > agent.MaxPermissionShownBody {
		shownCut, card.Request.BodyCut = nil, true
	}
	card.Request = agent.PermissionRequest{Method: r.Method, Path: agent.MaskRequestPath(r.Path), Body: shownCut, BodyCut: card.Request.BodyCut}
	if pin.Request.Body != nil && !slices.Equal(pin.Request.Body, r.Body) { // showState added a precondition
		card.Request.Body = agent.MaskRequestBody(r.Path, pin.Request.Body)
	}
	pin.card = card
	return pin, nil
}

func isStateRoute(w *routeWords, method string, route *agentRoute) bool {
	key := method + " " + w.path
	if route.archives {
		key += " archived"
	}
	return slices.Contains(stateRoutes, key)
}

// originalSegments are a canonical path's segments below /api/v1 in their own case, unescaped, without the query.
func originalSegments(path string) []string {
	path, _, _ = strings.Cut(path, "?")
	parts := strings.Split(strings.Trim(path, "/"), "/")[2:]
	for i, p := range parts {
		if s, err := url.PathUnescape(p); err == nil {
			parts[i] = s
		}
	}
	return parts
}

var errAskNotFound = func(what string) error {
	return agentErr(http.StatusUnprocessableEntity, "invalid", "%s doesn't exist, or the driver can't see it", what)
}

// resolve points every name the path holds at its ID, a branch or tag at its commit, and answers the names as the card
// says them. A renamed repository or account is refused rather than followed: the request must name it as it is now.
func (p *askPin) resolve(ctx context.Context, driver *user_model.User, vals map[string]string, body map[string]any) (map[string]string, error) {
	names := maps.Clone(vals)
	var repo *repo_model.Repository
	if o, r := vals["o"], vals["r"]; o != "" && r != "" {
		var err error
		if repo, err = resolveAskRepo(ctx, driver, o, r); err != nil {
			return nil, err
		}
		names["repo"] = repo.FullName()
		p.IDs["repo"] = repo.ID
		p.Touches = append(p.Touches, fmt.Sprintf("Repository %s (%s)", repo.FullName(), visibilityWord(repo)))
	}
	if o, r := vals["ciowner"], vals["cirepo"]; o != "" && r != "" {
		ci, err := resolveAskRepo(ctx, driver, o, r)
		if err != nil {
			return nil, err
		}
		names["ci"] = ci.FullName()
		p.IDs["ci_repo"] = ci.ID
		p.Touches = append(p.Touches, fmt.Sprintf("Pipeline repository %s (%s)", ci.FullName(), visibilityWord(ci)))
	}
	for _, key := range []string{"org", "user", "owner"} {
		if vals[key] == "" {
			continue
		}
		u, err := resolveAskUser(ctx, driver, vals[key])
		if err != nil {
			return nil, err
		}
		names[key] = u.Name
		p.IDs[key] = u.ID
		p.Touches = append(p.Touches, map[bool]string{true: "Organization ", false: "User "}[u.IsOrganization()]+u.Name)
	}
	if owner, ok := body["new_owner"].(string); ok {
		u, err := resolveAskUser(ctx, driver, owner)
		if err != nil {
			return nil, err
		}
		p.IDs["new_owner"] = u.ID
		p.Touches = append(p.Touches, "New owner "+u.Name)
	}
	if v := vals["index"]; v != "" && repo != nil {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return nil, errAskNotFound("#" + v)
		}
		issue, err := issues_model.GetIssueByIndex(ctx, repo.ID, n)
		if issues_model.IsErrIssueNotExist(err) {
			return nil, errAskNotFound(fmt.Sprintf("%s#%d", repo.FullName(), n))
		} else if err != nil {
			return nil, err
		}
		kind := map[bool]string{true: "pull request", false: "issue"}[issue.IsPull]
		names["index"] = fmt.Sprintf("%s #%d", kind, n)
		p.IDs["index"] = issue.ID
		p.Touches = append(p.Touches, fmt.Sprintf("%s #%d %s (%s)", strings.ToUpper(kind[:1])+kind[1:], n, strconv.Quote(cutWords(issue.Title, 80)), map[bool]string{true: "closed", false: "open"}[issue.IsClosed]))
	}
	for _, key := range []string{"branch", "tag"} {
		if vals[key] == "" || repo == nil {
			continue
		}
		gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
		if err != nil {
			return nil, err
		}
		var sha string
		if key == "branch" {
			sha, err = gitRepo.GetBranchCommitID(ctx, vals[key])
		} else {
			sha, err = gitRepo.GetTagCommitID(ctx, vals[key])
		}
		closer.Close()
		if err != nil {
			return nil, errAskNotFound(fmt.Sprintf("%s %s in %s", key, vals[key], repo.FullName()))
		}
		p.IDs[key] = sha
		p.Touches = append(p.Touches, fmt.Sprintf("%s %s at %s", strings.ToUpper(key[:1])+key[1:], vals[key], shortSHA(sha)))
	}
	if v := vals["team"]; v != "" && repo != nil {
		team, err := organization.GetTeam(ctx, repo.OwnerID, v)
		if err != nil {
			return nil, errAskNotFound("team " + v)
		}
		p.IDs["team"] = team.ID
	}
	if v := vals["teamid"]; v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return nil, errAskNotFound("team " + v)
		}
		team, err := organization.GetTeamByID(ctx, id)
		if err != nil {
			return nil, errAskNotFound("team " + v)
		}
		org, err := user_model.GetUserByID(ctx, team.OrgID)
		if err != nil {
			return nil, err
		}
		names["teamid"] = fmt.Sprintf("%s of %s", team.Name, org.Name)
		p.IDs["teamid"] = team.ID
		p.Touches = append(p.Touches, "Team "+names["teamid"])
	}
	return names, nil
}

func visibilityWord(repo *repo_model.Repository) string {
	if repo.IsPrivate {
		return "private"
	}
	return "public"
}

func shortSHA(sha string) string { return sha[:min(len(sha), 10)] }

func resolveAskRepo(ctx context.Context, driver *user_model.User, owner, name string) (*repo_model.Repository, error) {
	repo, err := repo_model.GetRepositoryByOwnerAndName(ctx, owner, name)
	if repo_model.IsErrRepoNotExist(err) {
		if u, uerr := user_model.GetUserByName(ctx, owner); uerr == nil {
			if id, rerr := repo_model.LookupRedirect(ctx, u.ID, name); rerr == nil {
				if moved, merr := repo_model.GetRepositoryByID(ctx, id); merr == nil {
					return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s/%s is now %s: send the request with its name", owner, name, moved.FullName())
				}
			}
		} else if id, rerr := user_model.LookupUserRedirect(ctx, owner); rerr == nil {
			if u, gerr := user_model.GetUserByID(ctx, id); gerr == nil {
				return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s is now %s: send the request with its name", owner, u.Name)
			}
		}
		return nil, errAskNotFound(owner + "/" + name)
	}
	if err != nil {
		return nil, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, driver)
	if err != nil {
		return nil, err
	}
	if !perm.HasAnyUnitAccessOrPublicAccess() {
		return nil, errAskNotFound(owner + "/" + name)
	}
	return repo, nil
}

func resolveAskUser(ctx context.Context, driver *user_model.User, name string) (*user_model.User, error) {
	u, err := user_model.GetUserByName(ctx, name)
	if user_model.IsErrUserNotExist(err) {
		if id, rerr := user_model.LookupUserRedirect(ctx, name); rerr == nil {
			if moved, gerr := user_model.GetUserByID(ctx, id); gerr == nil {
				return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s is now %s: send the request with its name", name, moved.Name)
			}
		}
		return nil, errAskNotFound(name)
	}
	if err != nil {
		return nil, err
	}
	if !user_model.IsUserVisibleToViewer(ctx, u, driver) {
		return nil, errAskNotFound(name)
	}
	return u, nil
}

// maxShownNames is how many of an organization's repositories and members a card names.
const maxShownNames = 20

// showState adds the target's state to the card and the pin: a repository's default branch, its head and commits and
// its open issues and pull requests; an organization's repositories and members; a pull request's head and base, which
// a merge also passes as its precondition.
func (p *askPin) showState(ctx context.Context, driver *user_model.User, w *routeWords, vals map[string]string, body map[string]any) error {
	switch {
	case w.path == approvalDecisionPath:
		repoID, _ := p.IDs["repo"].(int64)
		a, touches, err := approvalCardState(ctx, repoID, vals["run"], vals["job"])
		if err != nil {
			return err
		}
		p.IDs["approval"] = a.ID
		p.Touches = append(p.Touches, touches...)
		if given, ok := body["approval_id"]; ok && given != float64(a.ID) {
			return agentErr(http.StatusConflict, "conflict", "approval_id %v isn't the approval the job waits on, %d", given, a.ID)
		}
		if body == nil {
			body = map[string]any{}
		}
		body["approval_id"] = a.ID
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		p.Request.Body, err = agent.CanonicalJSON(b)
		return err
	case strings.HasSuffix(w.path, "/pipelines/node-tests"), strings.HasSuffix(w.path, "/pipelines/run-as"), strings.HasSuffix(w.path, "/allowance"):
		repoID, _ := p.IDs["repo"].(int64)
		repo, err := repo_model.GetRepositoryByID(ctx, repoID)
		if err != nil {
			return err
		}
		refType, _ := body["ref_type"].(string)
		refName, _ := body["ref"].(string)
		ref, err := ResolvePipelineRef(ctx, repo, refType, refName)
		if err != nil {
			return errAskNotFound(fmt.Sprintf("%s %s in %s", cmp.Or(refType, "branch"), refName, repo.FullName()))
		}
		p.Touches = append(p.Touches, fmt.Sprintf("At %s %s, commit %s", ref.Type, ref.Name, shortSHA(ref.Commit)))
		if given, ok := body["commit"].(string); ok && given != "" && given != ref.Commit {
			return agentErr(http.StatusConflict, "conflict", "commit %s isn't %s's commit %s", given, ref.Name, shortSHA(ref.Commit))
		}
		if body == nil {
			body = map[string]any{}
		}
		body["commit"] = ref.Commit
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		p.Request.Body, err = agent.CanonicalJSON(b)
		return err
	case w.path == restoreBranchPath:
		repoID, _ := p.IDs["repo"].(int64)
		touches, err := deletedBranchCardState(ctx, repoID, vals["id"])
		if err != nil {
			return err
		}
		p.Touches = append(p.Touches, touches...)
	case w.path == approveChecksPath:
		repoID, _ := p.IDs["repo"].(int64)
		touches, ids, err := approveChecksCardState(ctx, repoID, body)
		if err != nil {
			return err
		}
		p.Touches = append(p.Touches, touches...)
		if given, ok := body["run_ids"]; ok {
			var want []int64
			if b, err := json.Marshal(given); err != nil || json.Unmarshal(b, &want) != nil || !slices.Equal(ids, slices.Sorted(slices.Values(want))) {
				return agentErr(http.StatusConflict, "conflict", "run_ids %v aren't the runs waiting for approval now, %v", given, ids)
			}
		}
		body["run_ids"] = ids
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		p.Request.Body, err = agent.CanonicalJSON(b)
		return err
	case strings.HasSuffix(w.path, "/pulls/{index}/merge"):
		id, _ := p.IDs["index"].(int64)
		pr, err := issues_model.GetPullRequestByIssueID(ctx, id)
		if err != nil {
			return errAskNotFound("the pull request")
		}
		if err := pr.LoadBaseRepo(ctx); err != nil {
			return err
		}
		head, err := headSHA(ctx, pr)
		if err != nil {
			return err
		}
		p.IDs["head"] = head
		p.Touches = append(p.Touches, fmt.Sprintf("Head %s into %s", shortSHA(head), pr.BaseBranch))
		if given, ok := body["head_commit_id"].(string); ok && given != head {
			return agentErr(http.StatusConflict, "conflict", "head_commit_id %s isn't the pull request's head %s", given, shortSHA(head))
		}
		if body == nil {
			body = map[string]any{}
		}
		body["head_commit_id"] = head
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		p.Request.Body, err = agent.CanonicalJSON(b)
		return err
	case strings.HasPrefix(w.path, "/repos/"):
		id, _ := p.IDs["repo"].(int64)
		repo, err := repo_model.GetRepositoryByID(ctx, id)
		if err != nil {
			return err
		}
		if repo.IsEmpty {
			p.Touches = append(p.Touches, "Empty: no commits")
		} else if sha, err := git.GetBranchCommitID(ctx, repo, repo.DefaultBranch); err == nil {
			count, _ := git.CommitsCountOfCommit(ctx, repo, sha)
			p.Touches = append(p.Touches, fmt.Sprintf("Default branch %s at %s, %d commits", repo.DefaultBranch, shortSHA(sha), count))
		}
		p.Touches = append(p.Touches, fmt.Sprintf("%d open issues, %d open pull requests", repo.NumIssues-repo.NumClosedIssues, repo.NumPulls-repo.NumClosedPulls))
	case strings.HasPrefix(w.path, "/orgs/"):
		// a task's card may be public: name the public repositories and members, count the rest
		id, _ := p.IDs["org"].(int64)
		_, total, err := repo_model.GetUserRepositories(ctx, repo_model.SearchRepoOptions{Private: true, OwnerID: id, ListOptions: db.ListOptions{Page: 1, PageSize: 1}})
		if err != nil {
			return err
		}
		repos, _, err := repo_model.GetUserRepositories(ctx, repo_model.SearchRepoOptions{OwnerID: id, ListOptions: db.ListOptions{Page: 1, PageSize: maxShownNames}})
		if err != nil {
			return err
		}
		names := make([]string, 0, len(repos))
		for _, repo := range repos {
			names = append(names, repo.Name)
		}
		p.Touches = append(p.Touches, fmt.Sprintf("%d repositories%s", total, listedNames(names, total)))
		members, err := organization.GetOrgUsersByOrgID(ctx, &organization.FindOrgMembersOpts{OrgID: id, ListOptions: db.ListOptions{Page: 1, PageSize: maxShownNames}})
		if err != nil {
			return err
		}
		count, err := organization.CountOrgMembers(ctx, &organization.FindOrgMembersOpts{OrgID: id, Doer: driver, IsDoerMember: true})
		if err != nil {
			return err
		}
		names = names[:0]
		for _, m := range members {
			if u, err := user_model.GetUserByID(ctx, m.UID); err == nil {
				names = append(names, u.Name)
			}
		}
		p.Touches = append(p.Touches, fmt.Sprintf("%d members%s", count, listedNames(names, count)))
	}
	return nil
}

func listedNames(names []string, total int64) string {
	if len(names) == 0 {
		return ""
	}
	s := ": " + strings.Join(names, ", ")
	if total > int64(len(names)) {
		s += fmt.Sprintf(" and %d more", total-int64(len(names)))
	}
	return s
}

// expect is the pin as the approved call sends it back, and its digest, which the card's approval keeps.
func (p *askPin) expect() (string, string, error) {
	b, err := json.MarshalDeterministic(p)
	if err != nil {
		return "", "", err
	}
	return string(b), agent.PermissionPin(string(b)), nil
}

// AgentLeaseCheckPermissionAsk answers the card of an ask, or why it gets none.
func AgentLeaseCheckPermissionAsk(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, in agent.PermissionAskInput) (*agent.PermissionCheck, error) {
	d, err := leaseTurnDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	pin, err := permissionCard(ctx, d, in)
	if err != nil {
		return nil, err
	}
	expect, digest, err := pin.expect()
	if err != nil {
		return nil, err
	}
	sentence, card, err := redactCard(ctx, d.task, pin.card.Sentence, pin.card)
	if err != nil {
		return nil, err
	}
	return &agent.PermissionCheck{Card: *card, Expect: expect, Pin: digest, Seal: cardSeal(attemptID, agent.ToolAskPermission, sentence, digest, card)}, nil
}

// The limits of an allowed request: how long it may run, and when a claim still running counts as cut off.
var (
	askRequestTimeout = 5 * time.Minute
	askStaleAfter     = 10 * time.Minute
)

var (
	errAskInProgress = agentErr(http.StatusConflict, "in_progress", "the request is still running: call again for its answer")
	errAskUnknown    = agentErr(http.StatusConflict, "unknown", "the request may or may not have happened: check before asking again")
	errAskChanged    = agentErr(http.StatusConflict, "conflict", "what the card showed has changed since you allowed it: ask again")
	errAskNotAllowed = agentErr(http.StatusForbidden, "refused", "the driver hasn't allowed this card")
)

// apiDispatcher is the server's own router, which the approved call makes its request through.
var apiDispatcher http.Handler

// SetAPIDispatcher sets the router approved requests go through, from the routers, which this package can't import.
func SetAPIDispatcher(h http.Handler) { apiDispatcher = h }

// AgentLeasePermissionAsk makes the request an ask_permission card allowed, at most once: the card's approval claims
// it before it runs, and a repeat answers what the first call got.
func AgentLeasePermissionAsk(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, call agent.PermissionCall) (*agent.PermissionResult, error) {
	d, err := leaseTurnDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	if !agent.ValidID(call.RequestID) || call.Expect == "" {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "request_id and expect are the card's")
	}
	if d.turn.Mode != agent.PhaseBuild {
		return nil, agentErr(http.StatusForbidden, "refused", "only a build turn asks on a card")
	}
	if old, err := anorak_model.GetAgentPermissionAsk(ctx, call.RequestID); err != nil || old != nil {
		if err != nil {
			return nil, err
		}
		return askAnswer(ctx, old, attemptID)
	}
	if err := checkAskApproved(ctx, d, attemptID, call.RequestID, agent.PermissionPin(call.Expect)); err != nil {
		return nil, err
	}
	// one at a time per attempt, also across server processes; the lock outlives the runner's call
	lockCtx := context.WithoutCancel(ctx)
	ok, release, err := globallock.TryLock(lockCtx, "anorak_permission_ask:"+attemptID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errAskInProgress
	}
	defer release()
	pin, err := permissionCard(ctx, d, call.PermissionAskInput)
	if err != nil {
		return nil, err
	}
	expect, _, err := pin.expect()
	if err != nil {
		return nil, err
	}
	if expect != call.Expect {
		return nil, errAskChanged
	}
	claim, claimed, err := anorak_model.ClaimAgentPermissionAsk(ctx, &anorak_model.AgentPermissionAsk{RequestID: call.RequestID, TaskID: d.task.ID, Attempt: attemptID})
	if err != nil {
		return nil, err
	}
	if !claimed {
		return askAnswer(ctx, claim, attemptID)
	}
	runCtx, cancel := context.WithTimeout(lockCtx, askRequestTimeout) // a dropped connection never stops a write midway
	defer cancel()
	status, body, cut, err := dispatchAsk(runCtx, attemptID, &pin.Request, pin.group)
	if err != nil {
		log.Error("ask_permission request %s of task %d: %v", call.RequestID, d.task.ID, err)
		if eerr := anorak_model.ExpireAgentPermissionAsk(lockCtx, claim); eerr != nil {
			return nil, eerr
		}
		return nil, errAskUnknown
	}
	claim.State, claim.Status, claim.Body, claim.Cut = anorak_model.PermissionAskDone, status, body, cut
	if err := anorak_model.FinishAgentPermissionAsk(lockCtx, claim); err != nil {
		return nil, err
	}
	return &agent.PermissionResult{Status: status, Body: body, Cut: cut}, nil
}

// askAnswer is a claim's answer to a repeat of its call.
func askAnswer(ctx context.Context, a *anorak_model.AgentPermissionAsk, attemptID string) (*agent.PermissionResult, error) {
	switch {
	case a.Attempt != attemptID:
		return nil, errAskNotAllowed
	case a.State == anorak_model.PermissionAskDone:
		return &agent.PermissionResult{Status: a.Status, Body: a.Body, Cut: a.Cut}, nil
	case a.State == anorak_model.PermissionAskRunning && time.Since(a.CreatedUnix.AsTime()) < askStaleAfter:
		return nil, errAskInProgress
	case a.State == anorak_model.PermissionAskRunning:
		if err := anorak_model.ExpireAgentPermissionAsk(ctx, a); err != nil {
			return nil, err
		}
	}
	return nil, errAskUnknown
}

// checkAskApproved finds the card in the attempt's events, with the pin of what the call sends, and the driver's
// allow_once of it, not voided since.
func checkAskApproved(ctx context.Context, d *leaseDriver, attemptID, requestID, pin string) error {
	unsealed := false
	allowed, err := allowedCards(ctx, d, attemptID, func(r *agent.ApprovalRequested) bool {
		unsealed = unsealed || r.RequestID == requestID && r.Seal == ""
		return r.RequestID == requestID && r.Permission != nil && r.PermissionPin == pin && r.Seal != ""
	})
	if err != nil {
		return err
	}
	switch {
	case slices.Contains(allowed, requestID):
		return nil
	case unsealed:
		return errOlderHost
	}
	return errAskNotAllowed
}

type approvedAskKey struct{}

// approvedAsk is the one request an allowed card lets through its group's Ask me: only the dispatch sets it, and the
// first check of a request that matches it in every part uses it up.
type approvedAsk struct {
	attempt, method, path, group string
	body                         [32]byte
	used                         atomic.Bool
}

// approvedAskFor reports whether req is the request its context's allowed card names, for group, and uses the card up.
func approvedAskFor(req *http.Request, attemptID, group string) bool {
	a, ok := req.Context().Value(approvedAskKey{}).(*approvedAsk)
	if !ok || a.attempt != attemptID || a.group != group || !strings.EqualFold(a.method, req.Method) || a.path != requestPath(req) {
		return false
	}
	var body []byte
	if req.Body != nil && req.Body != http.NoBody {
		var err error
		if body, err = io.ReadAll(io.LimitReader(req.Body, agent.MaxPermissionBody*2)); err != nil {
			return false
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	return sha256.Sum256(body) == a.body && a.used.CompareAndSwap(false, true)
}

// dispatchAsk makes the request through the server's router with the attempt's push token, so every check of the API
// applies again, and the card's approval lifts its group's Ask me for it alone.
func dispatchAsk(ctx context.Context, attemptID string, r *askRequest, group string) (int, string, bool, error) {
	if apiDispatcher == nil {
		return 0, "", false, errors.New("no API router to dispatch through")
	}
	ctx = context.WithValue(ctx, approvedAskKey{}, &approvedAsk{attempt: attemptID, method: r.Method, path: r.Path, group: group, body: r.bodyDigest()})
	path := r.Path
	if setting.UseSubURLPath {
		path = setting.AppSubURL + path
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, "http://anorak.internal"+path, bytes.NewReader(r.Body))
	if err != nil {
		return 0, "", false, err
	}
	if len(r.Body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "token "+anorak_model.AgentPushToken(attemptID))
	req.RemoteAddr = "127.0.0.1:0"
	rec := &askRecorder{header: http.Header{}}
	apiDispatcher.ServeHTTP(rec, req)
	if ctx.Err() != nil {
		return 0, "", false, ctx.Err()
	}
	status := cmp.Or(rec.status, http.StatusOK)
	body := rec.body.String()
	if !utf8.ValidString(body) {
		body = strings.ToValidUTF8(body, "�")
	}
	return status, body, rec.cut, nil
}

// askRecorder keeps an answer's status and the first MaxPermissionAnswer bytes of its body.
type askRecorder struct {
	header http.Header
	status int
	body   bytes.Buffer
	cut    bool
}

func (r *askRecorder) Header() http.Header { return r.header }

func (r *askRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}

func (r *askRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if room := agent.MaxPermissionAnswer - r.body.Len(); room < len(b) {
		r.body.Write(b[:max(room, 0)])
		r.cut = true
	} else {
		r.body.Write(b)
	}
	return len(b), nil
}
