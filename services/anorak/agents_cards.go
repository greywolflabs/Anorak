// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// The server makes the card of every runner tool that asks (docs/anorak/agents.md, "Runner tools"): its words and the
// exact lease request the call sends, which the card pins and the server seals, so the write route uses up only an
// allowed card of the request it gets.

// cardMaker answers a tool's card for an input: its words and the request its call sends, reading the target as the
// write route will.
type cardMaker func(ctx context.Context, c *cardCall, input json.Value, content *agent.CardContent) (string, agent.LeaseRequest, error)

// cardCall is the lease a card is made for.
type cardCall struct {
	tool      string
	runner    *anorak_model.AgentRunner
	attemptID string
	gen       int64
	d         *leaseDriver
	edit      string // the maker's ToolCard.Edit
}

// cardMakers are the runner tools whose cards the server makes, by name; connected services' write tools have
// personalMCPCard.
var cardMakers = map[string]cardMaker{
	"docs_write": docsWriteCard, "docs_move": docsMoveCard, "docs_delete": docsDeleteCard, "docs_restore": docsRestoreCard,
	"artifact_copy": artifactCopyCard, "artifact_delete": artifactDeleteCard, "publish_artifact": publishArtifactCard,
	"add_pipeline_trigger": addTriggerCard, "update_pipeline_trigger": updateTriggerCard, "remove_pipeline_trigger": removeTriggerCard,
	"update_pipeline": updatePipelineCard, "run_pipeline": runPipelineCard, "create_pipeline": createPipelineCard,
	"start_pipeline_change": startCIChangeCard, "propose_pipeline_change": proposeCIChangeCard, "merge_pipeline_change": mergeCIChangeCard,
	"propose_runner_change": proposeRunnerChangeCard, "test_pipeline_node": testNodeCard, "test_mcp_server": testMCPServerCard,
	"link_pipeline_repo": linkPipelineRepoCard, agent.ToolAddRepo: addRepoCard, agent.ToolStartApp: startAppCard,
	"write_unsaved_pipeline_change": writeUnsavedCard, "discard_unsaved_pipeline_change": discardUnsavedCard,
	"try_unsaved_pipeline_changes": tryUnsavedCard, "save_unsaved_pipeline_changes": saveUnsavedCard,
	"ask_unsaved_pipeline_changes": askUnsavedCard, "undo_pipeline_save": undoSaveCard,
}

// alwaysAsks are the runner tools in no group, whose every call asks on a card whatever the driver's settings; the
// ones in a group that always ask are agent.AlwaysAsks.
var alwaysAsks = map[string]bool{agent.ToolAddRepo: true}

// AgentLeaseToolCard makes the card of a runner tool's call: what the driver reads, and the request the call sends,
// pinned and sealed.
func AgentLeaseToolCard(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, ask agent.ToolCardAsk) (*agent.ToolCard, error) {
	d, err := leaseTurnDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	maker, group := cardMakers[ask.Tool], agent.ToolGroups[ask.Tool]
	if _, _, ok := agent.SplitPersonalMCPName(ask.Tool); ok && maker == nil {
		maker, group = personalMCPCard, agent.GroupConnections
	}
	if maker == nil || group == "" && !alwaysAsks[ask.Tool] {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s has no card the server makes", ask.Tool)
	}
	if group != "" && d.task.Permissions.Resolve(false)[group] == agent.PermissionNever {
		e := agentErr(http.StatusForbidden, "refused", "%s", agent.PermissionNeverMessage(group))
		e.Group = group
		return nil, e
	}
	if ask.Content != nil && (!agent.ValidPermissionPin(ask.Content.SHA256) || ask.Content.Size < 0) {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "content is the file's sha256 (hex) and size")
	}
	c := &cardCall{tool: ask.Tool, runner: runner, attemptID: attemptID, gen: gen, d: d}
	summary, req, err := maker(ctx, c, ask.Input, ask.Content)
	if err != nil {
		return nil, err
	}
	if summary, _, err = redactCard(ctx, d.task, summary, nil); err != nil {
		return nil, err
	}
	if len(summary) > agent.MaxCardSummary || !utf8.ValidString(summary) {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "this change is too long to ask about: make a smaller one")
	}
	for k, v := range req.Query {
		if v == "" {
			delete(req.Query, k)
		}
	}
	canon, err := canonicalLeaseRequest(req.Method, req.Path, queryOf(req.Query), req.Body)
	if err != nil {
		return nil, err
	}
	pin := canon.pin(ask.Tool)
	granted := false
	if agent.ServerGranted[ask.Tool] {
		if granted, err = startAppGranted(ctx, d, pin); err != nil {
			return nil, err
		}
	}
	return &agent.ToolCard{Summary: summary, Request: req, Pin: pin, Seal: cardSeal(attemptID, ask.Tool, summary, pin, nil, c.edit), Edit: c.edit, Granted: granted}, nil
}

// redactCard is a card's words, and an ask_permission card's content, as the journal keeps them: redacted with the
// task's rules, which the host's include, so the host's own redaction leaves sealed words as they are.
func redactCard(ctx context.Context, task *anorak_model.AgentTask, summary string, permission *agent.PermissionCard) (string, *agent.PermissionCard, error) {
	san, err := newTaskSanitizer(ctx, task)
	if err != nil {
		return "", nil, err
	}
	type card struct {
		Summary    string                `json:"summary"`
		Permission *agent.PermissionCard `json:"permission,omitzero"`
	}
	b, err := json.Marshal(card{summary, permission})
	if err == nil {
		b, _, err = san.SanitizeData(b, true)
	}
	var out card
	if err == nil {
		err = json.Unmarshal(b, &out)
	}
	return out.Summary, out.Permission, err
}

// cardSeal is the server's seal of a card it made, which only it can make: of the attempt, the tool, the words, the pin,
// an ask_permission card's content and an add_repo card's name to edit, the last only when set, so other cards' seals
// stay as they were.
func cardSeal(attemptID, tool, summary, pin string, permission *agent.PermissionCard, edit string) string {
	card := ""
	if permission != nil { // canonical, as the card comes back through the host's JSON
		b, _ := json.Marshal(permission)
		b, _ = agent.CanonicalJSON(b)
		card = string(b)
	}
	parts := []string{"anorak card seal", attemptID, strings.TrimPrefix(tool, "mcp__anorak__"), summary, pin, card}
	if edit != "" {
		parts = append(parts, edit)
	}
	return serverDigest(parts...)
}

// checkCardSeal reports whether a card's seal is the server's for its words and pin.
func checkCardSeal(attemptID string, r *agent.ApprovalRequested) bool {
	pin := r.Pin
	if r.Permission != nil {
		pin = r.PermissionPin
	}
	want := cardSeal(attemptID, r.Tool, r.Summary, pin, r.Permission, r.Edit)
	return hmac.Equal([]byte(r.Seal), []byte(want))
}

// leaseCall is a lease request made canonical, as a card pins it.
type leaseCall struct {
	Method string     `json:"method"`
	Path   string     `json:"path"`
	Query  string     `json:"query"`
	Body   json.Value `json:"body,omitzero"`
}

func queryOf(m map[string]string) url.Values {
	q := url.Values{}
	for k, v := range m {
		q.Set(k, v)
	}
	return q
}

// canonicalLeaseRequest makes a lease request canonical: the method, the escaped path below the lease, the query sorted
// without gen and empty values, and the JSON body deterministic without its top-level key, a call's own idempotency key.
func canonicalLeaseRequest(method, path string, query url.Values, body json.Value) (*leaseCall, error) {
	q := url.Values{}
	for k, vs := range query {
		if k == "gen" || len(vs) == 1 && vs[0] == "" {
			continue
		}
		q[k] = vs
	}
	c := &leaseCall{Method: strings.ToUpper(method), Path: path, Query: q.Encode()}
	if len(body) == 0 {
		return c, nil
	}
	canon, err := agent.CanonicalJSON(body)
	if err != nil {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "the body must be JSON")
	}
	var fields map[string]json.Value
	if json.Unmarshal(canon, &fields) == nil {
		delete(fields, "key")
		if canon, err = json.MarshalDeterministic(fields); err != nil {
			return nil, err
		}
	}
	c.Body = canon
	return c, nil
}

// pin is the card's pin of the request, for tool.
func (c *leaseCall) pin(tool string) string {
	b, _ := json.MarshalDeterministic([]any{strings.TrimPrefix(tool, "mcp__anorak__"), c})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type leaseRequestKey struct{}

// fileRoutes are the lease routes whose body is a file: their query names its digest, which the write checks.
var fileRoutes = map[string]bool{"PUT /docs/file": true, "POST /artifacts": true}

// maxCardBody is the most of a body the pin reads.
const maxCardBody = 16 * 1024 * 1024

var errCardBody = agentErr(http.StatusUnprocessableEntity, "invalid", "a call under a card sends a JSON body within its size limit")

// WithLeaseRequest keeps, for a call that names a card, its request made canonical: path is the escaped path below
// /leases/<attempt>. A file route's body stays unread; any other body is read and put back.
func WithLeaseRequest(req *http.Request, path string) (*http.Request, error) {
	var body json.Value
	if !fileRoutes[req.Method+" "+path] && req.Body != nil {
		b, err := io.ReadAll(io.LimitReader(req.Body, maxCardBody+1))
		if err != nil || len(b) > maxCardBody {
			return nil, errCardBody
		}
		_ = req.Body.Close()
		req.Body = io.NopCloser(strings.NewReader(string(b)))
		body = b
	}
	c, err := canonicalLeaseRequest(req.Method, path, req.URL.Query(), body)
	if err != nil {
		return nil, errCardBody
	}
	return req.WithContext(context.WithValue(req.Context(), leaseRequestKey{}, c)), nil
}

// leaseRequestPin is the pin, for tool, of the request in ctx; "" without one.
func leaseRequestPin(ctx context.Context, tool string) string {
	c, _ := ctx.Value(leaseRequestKey{}).(*leaseCall)
	if c == nil {
		return ""
	}
	return c.pin(tool)
}
