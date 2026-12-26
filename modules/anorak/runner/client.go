// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/coder/websocket"
)

// APIError is a call the server refused.
type APIError struct {
	Status int
	agent.ProtocolError
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%d %s: %s", e.Status, e.Code, e.Message)
}

// IsFenced reports whether the server refused a call because the attempt no longer holds its lease, which is the
// runner's stop.
func IsFenced(err error) bool {
	e, ok := errors.AsType[*APIError](err)
	return ok && e.Status == http.StatusConflict && e.Code == "fenced"
}

// Client calls the runner API. It never logs or returns its token.
type Client struct {
	base        string
	uuid, token string
	http        *http.Client
	// saves sends the save calls: without an overall timeout, since an upload streams up to the largest bundle the
	// server takes and each call has its own bound, and without redirects, which would carry the save token along.
	saves *http.Client
}

func NewClient(serverURL, uuid, token string) *Client {
	return &Client{
		base: strings.TrimSuffix(serverURL, "/") + agent.RunnerAPIPrefix, uuid: uuid, token: token,
		http:  &http.Client{Timeout: 30 * time.Second},
		saves: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
}

// exchange is how a call goes and which answers it takes.
type exchange struct {
	hc     *http.Client
	header http.Header
	want   int   // the status of a success, or 0 for any 2xx
	limit  int64 // the largest answer
}

// ErrUnexpectedAnswer is an answer the protocol doesn't give: another success status, a body that doesn't decode, or
// one larger than any answer.
var ErrUnexpectedAnswer = errors.New("the server's answer isn't one the protocol gives")

// do sends in as JSON and decodes a 2xx answer into out. It returns false for a 204.
func (c *Client) do(ctx context.Context, method, path string, in, out any) (bool, error) {
	return c.call(ctx, exchange{hc: c.http, limit: 64 * 1024 * 1024}, method, path, in, out)
}

func (c *Client) call(ctx context.Context, x exchange, method, path string, in, out any) (bool, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return false, err
		}
		body = bytes.NewReader(b)
	}
	return c.send(ctx, x, method, path, "application/json", body, out)
}

// request sends body with the host's credentials and the exchange's header; the caller closes the answer's body.
func (c *Client) request(ctx context.Context, x exchange, method, path, contentType string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, err
	}
	maps.Copy(req.Header, x.header)
	req.Header.Set("Content-Type", contentType)
	if id := approvedRequest(ctx); id != "" { // the lease route checks the card the driver allowed
		req.Header.Set(agent.ApprovalHeader, id)
	}
	if c.uuid != "" {
		req.Header.Set(agent.RunnerUUIDHeader, c.uuid)
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	return x.hc.Do(req)
}

func refusal(status int, body []byte) *APIError {
	e := &APIError{Status: status}
	if json.Unmarshal(body, &e.ProtocolError) != nil || e.Code == "" {
		e.Code, e.Message = "http", http.StatusText(status)
	}
	return e
}

// send sends body with the host's credentials and the exchange's header, and decodes a success into out.
func (c *Client) send(ctx context.Context, x exchange, method, path, contentType string, body io.Reader, out any) (bool, error) {
	resp, err := c.request(ctx, x, method, path, contentType, body)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, x.limit+1))
	if err != nil {
		return false, err
	}
	if int64(len(b)) > x.limit {
		return false, fmt.Errorf("%w: larger than %d bytes", ErrUnexpectedAnswer, x.limit)
	}
	if resp.StatusCode >= 300 {
		return false, refusal(resp.StatusCode, b)
	}
	if x.want != 0 && resp.StatusCode != x.want {
		return false, fmt.Errorf("%w: status %d", ErrUnexpectedAnswer, resp.StatusCode)
	}
	if resp.StatusCode == http.StatusNoContent || out == nil {
		return resp.StatusCode != http.StatusNoContent, nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return true, fmt.Errorf("%w: %w", ErrUnexpectedAnswer, err)
	}
	return true, nil
}

// DialTerminalControl opens the host's terminal control socket with its credentials.
func (c *Client) DialTerminalControl(ctx context.Context) (*websocket.Conn, error) {
	return c.dialTerminal(ctx, agent.TerminalControlPath)
}

// dialTerminal opens a terminal socket with the host's credentials, following no redirect, which would carry them
// along.
func (c *Client) dialTerminal(ctx context.Context, path string) (*websocket.Conn, error) {
	header := http.Header{}
	header.Set(agent.RunnerUUIDHeader, c.uuid)
	header.Set("Authorization", "Bearer "+c.token)
	conn, resp, err := websocket.Dial(ctx, c.base+path, &websocket.DialOptions{HTTPClient: c.saves, HTTPHeader: header})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		if resp != nil && resp.StatusCode >= 400 {
			return nil, &APIError{Status: resp.StatusCode, ProtocolError: agent.ProtocolError{Code: "refused", Message: "the server refused the terminal socket"}}
		}
		return nil, err
	}
	return conn, nil
}

// DialTerminalStream opens the stream of the attachment the server asked for, with the host's credentials.
func (c *Client) DialTerminalStream(ctx context.Context, attachment string) (*websocket.Conn, error) {
	if !agent.ValidTerminalAttachment(attachment) {
		return nil, errors.New("not an attachment")
	}
	return c.dialTerminal(ctx, agent.TerminalStreamPath+attachment)
}

// DialPreviewStream opens the stream of a preview's connection the server asked for, with the host's credentials.
func (c *Client) DialPreviewStream(ctx context.Context, conn string) (*websocket.Conn, error) {
	if !agent.ValidTerminalAttachment(conn) {
		return nil, errors.New("not a connection")
	}
	return c.dialTerminal(ctx, agent.PreviewStreamPath+conn)
}

// DialPictureStream opens the stream of a picture's viewing the server asked for, with the host's credentials.
func (c *Client) DialPictureStream(ctx context.Context, conn string) (*websocket.Conn, error) {
	if !agent.ValidTerminalAttachment(conn) {
		return nil, errors.New("not a viewing")
	}
	return c.dialTerminal(ctx, agent.PictureStreamPath+conn)
}

// DialAppOutput opens the stream of an app's output the server asked to read, with the host's credentials.
func (c *Client) DialAppOutput(ctx context.Context, read string) (*websocket.Conn, error) {
	if !agent.ValidTerminalAttachment(read) {
		return nil, errors.New("not a read")
	}
	return c.dialTerminal(ctx, agent.PreviewOutputPath+read)
}

// Register registers a new runner with a single-use registration token.
func Register(ctx context.Context, serverURL string, req *agent.RegisterRequest) (*agent.RegisterResponse, error) {
	var resp agent.RegisterResponse
	_, err := NewClient(serverURL, "", "").do(ctx, http.MethodPost, "/register", req, &resp)
	return &resp, err
}

func (c *Client) Heartbeat(ctx context.Context, req *agent.HeartbeatRequest) (*agent.RunnerConfig, error) {
	var cfg agent.RunnerConfig
	_, err := c.do(ctx, http.MethodPost, "/heartbeat", req, &cfg)
	return &cfg, err
}

// RetirementPage sends one page of a retiring host's inventory.
func (c *Client) RetirementPage(ctx context.Context, page *agent.RetirementPage) (*agent.RetirementProgress, error) {
	var progress agent.RetirementProgress
	_, err := c.do(ctx, http.MethodPost, "/retirement", page, &progress)
	return &progress, err
}

// RetirementRemoved says records of a retiring host are gone.
func (c *Client) RetirementRemoved(ctx context.Context, batch *agent.RetirementRemovals) (*agent.RetirementProgress, error) {
	var progress agent.RetirementProgress
	_, err := c.do(ctx, http.MethodPost, "/retirement/removed", batch, &progress)
	return &progress, err
}

// Poll asks for a turn to run. It returns nil when there is none.
func (c *Client) Poll(ctx context.Context, req *agent.PollRequest) (*agent.Lease, error) {
	var lease agent.Lease
	got, err := c.do(ctx, http.MethodPost, "/poll", req, &lease)
	if err != nil || !got {
		return nil, err
	}
	return &lease, nil
}

// TitleResult answers a title job the host was handed.
func (c *Client) TitleResult(ctx context.Context, id int64, res *agent.TitleResult) error {
	_, err := c.do(ctx, http.MethodPost, "/titles/"+strconv.FormatInt(id, 10), res, nil)
	return err
}

// MCPJobEnv fetches the environment of an MCP job's program, just before the host starts it.
func (c *Client) MCPJobEnv(ctx context.Context, id int64, req *agent.MCPClaimRequest) (*agent.MCPEnvResponse, error) {
	var resp agent.MCPEnvResponse
	_, err := c.do(ctx, http.MethodPost, "/mcp-jobs/"+strconv.FormatInt(id, 10)+"/env", req, &resp)
	return &resp, err
}

// MCPJobReady tells the server what the program said of the job's tool, and answers whether to call it.
func (c *Client) MCPJobReady(ctx context.Context, id int64, req *agent.MCPReady) (*agent.MCPGo, error) {
	var resp agent.MCPGo
	_, err := c.do(ctx, http.MethodPost, "/mcp-jobs/"+strconv.FormatInt(id, 10)+"/ready", req, &resp)
	return &resp, err
}

// MCPJobAlive asks whether the job is still the host's: fenced when it isn't.
func (c *Client) MCPJobAlive(ctx context.Context, id int64, req *agent.MCPClaimRequest) error {
	_, err := c.do(ctx, http.MethodPost, "/mcp-jobs/"+strconv.FormatInt(id, 10)+"/alive", req, nil)
	return err
}

// MCPJobResult ends an MCP job the host was handed.
func (c *Client) MCPJobResult(ctx context.Context, id int64, res *agent.MCPResult) error {
	_, err := c.do(ctx, http.MethodPost, "/mcp-jobs/"+strconv.FormatInt(id, 10), res, nil)
	return err
}

// ModelServerCheckResult ends a model server check the host was handed.
func (c *Client) ModelServerCheckResult(ctx context.Context, id int64, res *agent.ModelServerCheckResult) error {
	_, err := c.do(ctx, http.MethodPost, "/model-servers/checks/"+strconv.FormatInt(id, 10), res, nil)
	return err
}

func (c *Client) ACPCheckResult(ctx context.Context, id int64, res *agent.ACPCheckResult) error {
	_, err := c.do(ctx, http.MethodPost, "/acp-agents/checks/"+strconv.FormatInt(id, 10), res, nil)
	return err
}

func (c *Client) Renew(ctx context.Context, attempt string, req *agent.RenewRequest) (*agent.RenewResponse, error) {
	var resp agent.RenewResponse
	_, err := c.do(ctx, http.MethodPost, "/leases/"+url.PathEscape(attempt)+"/renew", req, &resp)
	return &resp, err
}

func (c *Client) Events(ctx context.Context, attempt string, batch *agent.EventBatch) (*agent.EventAcks, error) {
	var acks agent.EventAcks
	_, err := c.do(ctx, http.MethodPost, "/leases/"+url.PathEscape(attempt)+"/events", batch, &acks)
	return &acks, err
}

func (c *Client) Deltas(ctx context.Context, attempt string, batch *agent.DeltaBatch) error {
	_, err := c.do(ctx, http.MethodPost, "/leases/"+url.PathEscape(attempt)+"/deltas", batch, nil)
	return err
}

func (c *Client) Conversation(ctx context.Context, attempt string, gen, after int64, public bool) (*agent.ConversationPage, error) {
	var page agent.ConversationPage
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}, "after": {strconv.FormatInt(after, 10)}}
	if public { // as the journal keeps it, for a history summary
		q.Set("view", "public")
	}
	_, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/conversation?"+q.Encode(), nil, &page)
	return &page, err
}

// ErrNoMemory is a turn that gets no memory: one of a person without memory, or a server without memory.
var ErrNoMemory = errors.New("the turn has no memory")

// Memory is the notes of the turn's person as the attempt's turn starts, or ErrNoMemory.
func (c *Client) Memory(ctx context.Context, attempt string, gen int64) (*agent.MemorySnapshot, error) {
	var s agent.MemorySnapshot
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}}
	if _, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/memory?"+q.Encode(), nil, &s); err != nil {
		if e, ok := errors.AsType[*APIError](err); ok && (e.Status == http.StatusForbidden || e.Status == http.StatusNotFound) {
			return nil, ErrNoMemory
		}
		return nil, err
	}
	return &s, nil
}

// ErrNoBranchCall says the server can't tell where the task branch stands, as an older one can't.
var ErrNoBranchCall = errors.New("the server has no branch call")

// Branch is where the attempt's task branch stands on the server.
func (c *Client) Branch(ctx context.Context, attempt string, gen int64) (*agent.LeaseBranch, error) {
	var b agent.LeaseBranch
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}}
	if _, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/branch?"+q.Encode(), nil, &b); err != nil {
		if e, ok := errors.AsType[*APIError](err); ok && e.Status == http.StatusNotFound {
			return nil, ErrNoBranchCall
		}
		return nil, err
	}
	return &b, nil
}

// Tasks pages through the repo's other tasks, newest first, after an index (0 for the first page).
func (c *Client) Tasks(ctx context.Context, attempt string, gen, after int64, limit int) (*agent.TaskPage, error) {
	var page agent.TaskPage
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}, "after": {strconv.FormatInt(after, 10)}, "limit": {strconv.Itoa(limit)}}
	_, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/tasks?"+q.Encode(), nil, &page)
	return &page, err
}

// TaskConversation pages through another task's conversation as of head (0 for the first page).
func (c *Client) TaskConversation(ctx context.Context, attempt string, gen, index, head, after int64, limit int) (*agent.TaskConversationPage, error) {
	var page agent.TaskConversationPage
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}, "head": {strconv.FormatInt(head, 10)}, "after": {strconv.FormatInt(after, 10)}, "limit": {strconv.Itoa(limit)}}
	_, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/tasks/"+strconv.FormatInt(index, 10)+"/conversation?"+q.Encode(), nil, &page)
	return &page, err
}

// Pipelines lists the repo's pipelines as the turn's driver sees them.
func (c *Client) Pipelines(ctx context.Context, attempt string, gen int64) (*agent.PipelineList, error) {
	var list agent.PipelineList
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}}
	_, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/pipelines?"+q.Encode(), nil, &list)
	return &list, err
}

// driveScopeQuery asks for the own Drive of the person whose turn it is, which only a lease saying DocsMine offers, so an
// older server, which would answer the repo's, is never asked.
func driveScopeQuery(q url.Values, mine bool) {
	if mine {
		q.Set("scope", agent.DriveScopeMine)
	}
}

// driveSourceQuery names an outside source, which only a lease saying DocsSources offers, and with sources asks for
// sources' pages and names, which an older server would not know to leave out.
func driveSourceQuery(q url.Values, source int64, sources bool) {
	if source != 0 {
		q.Set("source", strconv.FormatInt(source, 10))
	}
	if sources {
		q.Set("sources", "1")
	}
}

// DriveList lists a page of one of the repo's Drive folders, "" for the top, with task among that task's artifacts, or with source that source's pages, from
// after, a cursor a page gave.
func (c *Client) DriveList(ctx context.Context, attempt string, gen int64, mine bool, task, source int64, sources bool, folder, after string) (*agent.DriveList, error) {
	var list agent.DriveList
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}, "folder": {folder}, "after": {after}}
	driveScopeQuery(q, mine)
	driveSourceQuery(q, source, sources)
	if task != 0 {
		q.Set("task", strconv.FormatInt(task, 10))
	}
	_, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/docs?"+q.Encode(), nil, &list)
	return &list, err
}

// DriveText reads a stretch of a Drive file's text, or with task (an index) that task's artifact's, or with source that
// source's page's, or with task and no path that task's conversation, or with issue that issue or pull request (past
// work, which only a runner offering it reads), from next, a cursor a stretch gave, only pages when given.
func (c *Client) DriveText(ctx context.Context, attempt string, gen int64, mine bool, task, source, issue int64, path, pages, next string) (*agent.DriveText, error) {
	var t agent.DriveText
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}, "path": {path}, "pages": {pages}, "next": {next}}
	driveScopeQuery(q, mine)
	driveSourceQuery(q, source, source != 0)
	if task != 0 {
		q.Set("task", strconv.FormatInt(task, 10))
	}
	if issue != 0 || task != 0 && path == "" {
		q.Set("history", "1")
		if issue != 0 {
			q.Set("issue", strconv.FormatInt(issue, 10))
		}
	}
	_, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/docs/text?"+q.Encode(), nil, &t)
	return &t, err
}

// DriveSearch searches the repo's Drive, with artifacts people's tasks' artifacts, and with sources the outside
// sources the search covers, or with source that one alone, and with history the repo's past tasks, issues and pull
// requests, or with in one kind alone, a page at a time from after, a cursor a page gave.
func (c *Client) DriveSearch(ctx context.Context, attempt string, gen int64, mine bool, source int64, in, query string, after int, artifacts, sources, history bool) (*agent.DriveSearch, error) {
	var res agent.DriveSearch
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}, "q": {query}, "after": {strconv.Itoa(after)}}
	driveScopeQuery(q, mine)
	driveSourceQuery(q, source, sources)
	if artifacts {
		q.Set("artifacts", "1") // a runner that reads them by task asks; an older one gets the Drive only
	}
	if history {
		q.Set("history", "1") // a runner that reads them asks, so an older one never gets a hit it can't read
	}
	if in != "" {
		q.Set("in", in)
	}
	_, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/docs/search?"+q.Encode(), nil, &res)
	return &res, err
}

// DriveSearchRepos searches past tasks of the driver's other repos, or of the one repo names (owner/name), a page at a
// time from after.
func (c *Client) DriveSearchRepos(ctx context.Context, attempt string, gen int64, repo, in, query string, after int) (*agent.DriveSearch, error) {
	var res agent.DriveSearch
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}, "q": {query}, "after": {strconv.Itoa(after)}, "scope": {agent.DriveScopeRepos}, "history": {"1"}}
	if repo != "" {
		q.Set("repo", repo)
	}
	if in != "" {
		q.Set("in", in)
	}
	_, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/docs/search?"+q.Encode(), nil, &res)
	return &res, err
}

// DriveTextRepos reads a stretch of a past task's conversation in another repo of the driver's, as DriveText reads one
// of the turn's repo.
func (c *Client) DriveTextRepos(ctx context.Context, attempt string, gen int64, repo string, task int64, pages, next string) (*agent.DriveText, error) {
	var t agent.DriveText
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}, "scope": {agent.DriveScopeRepos}, "history": {"1"}, "repo": {repo}, "task": {strconv.FormatInt(task, 10)}, "pages": {pages}, "next": {next}}
	_, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/docs/text?"+q.Encode(), nil, &t)
	return &t, err
}

// Pipeline reads one of the repo's pipelines as the turn's driver sees it.
func (c *Client) Pipeline(ctx context.Context, attempt string, gen, id int64) (*agent.Pipeline, error) {
	var p agent.Pipeline
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}}
	_, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/pipelines/"+strconv.FormatInt(id, 10)+"?"+q.Encode(), nil, &p)
	return &p, err
}

// PipelineRuns lists one of the repo's pipelines' latest runs, at most limit (0 for the server's default).
func (c *Client) PipelineRuns(ctx context.Context, attempt string, gen, id int64, limit int) (*agent.PipelineRunList, error) {
	var list agent.PipelineRunList
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}, "limit": {strconv.Itoa(limit)}}
	_, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/pipelines/"+strconv.FormatInt(id, 10)+"/runs?"+q.Encode(), nil, &list)
	return &list, err
}

// PipelineRun reads one of the repo's runs with its jobs as the turn's driver sees them.
func (c *Client) PipelineRun(ctx context.Context, attempt string, gen, runID int64) (*agent.PipelineRunDetail, error) {
	var run agent.PipelineRunDetail
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}}
	_, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/pipelines/runs/"+strconv.FormatInt(runID, 10)+"?"+q.Encode(), nil, &run)
	return &run, err
}

// NodeTool makes one call of a node turn's Anorak tool, as the node's person.
func (c *Client) NodeTool(ctx context.Context, attempt string, gen int64, name string, call agent.NodeToolCall) (*agent.NodeToolAnswer, error) {
	var answer agent.NodeToolAnswer
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}}
	_, err := c.do(ctx, http.MethodPost, "/leases/"+url.PathEscape(attempt)+"/node-tools/"+url.PathEscape(name)+"?"+q.Encode(), call, &answer)
	return &answer, err
}

// PersonalMCP lists the tools of the attempt's driver's own MCP connections.
func (c *Client) PersonalMCP(ctx context.Context, attempt string, gen int64) (*agent.PersonalMCPListing, error) {
	var listing agent.PersonalMCPListing
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}}
	_, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/personal-mcp?"+q.Encode(), nil, &listing)
	return &listing, err
}

// PersonalMCPCall sends a call of one of those tools to the server, which calls it as the driver.
func (c *Client) PersonalMCPCall(ctx context.Context, attempt string, gen int64, name string, call agent.PersonalMCPCall) (*agent.NodeToolAnswer, error) {
	var answer agent.NodeToolAnswer
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}}
	_, err := c.do(ctx, http.MethodPost, "/leases/"+url.PathEscape(attempt)+"/personal-mcp/"+url.PathEscape(name)+"?"+q.Encode(), call, &answer)
	return &answer, err
}

// NodeMCPEnv is the environment of a node turn's program server, which the host starts now, with its secrets.
func (c *Client) NodeMCPEnv(ctx context.Context, attempt string, gen int64, server string) (*agent.MCPEnvResponse, error) {
	var env agent.MCPEnvResponse
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}}
	_, err := c.do(ctx, http.MethodPost, "/leases/"+url.PathEscape(attempt)+"/mcp-env/"+url.PathEscape(server)+"?"+q.Encode(), struct{}{}, &env)
	return &env, err
}

// CheckPermissionAsk answers the card of an ask_permission request, or why it gets none.
func (c *Client) CheckPermissionAsk(ctx context.Context, attempt string, gen int64, in agent.PermissionAskInput) (*agent.PermissionCheck, error) {
	var check agent.PermissionCheck
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}, "check": {"1"}}
	_, err := c.do(ctx, http.MethodPost, "/leases/"+url.PathEscape(attempt)+"/permission-asks?"+q.Encode(), in, &check)
	return &check, err
}

// PermissionAsk makes the request an ask_permission card allowed, or answers what an earlier call for it got.
func (c *Client) PermissionAsk(ctx context.Context, attempt string, gen int64, call agent.PermissionCall) (*agent.PermissionResult, error) {
	var res agent.PermissionResult
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}}
	_, err := c.do(ctx, http.MethodPost, "/leases/"+url.PathEscape(attempt)+"/permission-asks?"+q.Encode(), call, &res)
	return &res, err
}

// RunnerTemplates lists the fleet's runner templates, in production or the task's draft, one with its text when
// template names it.
func (c *Client) RunnerTemplates(ctx context.Context, attempt string, gen int64, template string, draft bool) (*agent.RunnerFleet, error) {
	var f agent.RunnerFleet
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}}
	if template != "" {
		q.Set("template", template)
	}
	if draft {
		q.Set("draft", "1")
	}
	_, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/runner-templates?"+q.Encode(), nil, &f)
	return &f, err
}

// WriteRunnerDraft writes into the task's own draft of the fleet.
func (c *Client) WriteRunnerDraft(ctx context.Context, attempt string, gen int64, in *agent.RunnerDraftWrite) (*agent.RunnerDraft, error) {
	var d agent.RunnerDraft
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}}
	_, err := c.do(ctx, http.MethodPost, "/leases/"+url.PathEscape(attempt)+"/runner-templates/draft?"+q.Encode(), in, &d)
	return &d, err
}

// Attachment reads one of the task's attachments, at most limit bytes of it, and whether that was all of it.
func (c *Client) Attachment(ctx context.Context, attempt string, gen int64, id string, limit int64) ([]byte, bool, error) {
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}}
	resp, err := c.request(ctx, exchange{hc: c.http}, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/attachments/"+url.PathEscape(id)+"?"+q.Encode(), "", nil)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, false, err
	}
	if resp.StatusCode >= 300 {
		return nil, false, refusal(resp.StatusCode, b)
	}
	if int64(len(b)) > limit {
		return b[:limit], false, nil
	}
	return b, true, nil
}

// FetchAttachment streams the whole of one of the task's attachments into dst and answers its checksum once dst holds
// exactly size bytes, the size its message recorded.
func (c *Client) FetchAttachment(ctx context.Context, attempt string, gen int64, id string, size int64, dst io.Writer) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, driveFetchTimeout)
	defer cancel()
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}}
	resp, err := c.request(ctx, exchange{hc: c.saves}, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/attachments/"+url.PathEscape(id)+"?"+q.Encode(), "", nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		if err != nil {
			return "", err
		}
		return "", refusal(resp.StatusCode, b)
	}
	sum := sha256.New()
	n, err := io.CopyN(io.MultiWriter(dst, sum), resp.Body, size)
	if errors.Is(err, io.EOF) {
		return "", fmt.Errorf("%w: an attachment of %d bytes, %d recorded", ErrUnexpectedAnswer, n, size)
	} else if err != nil {
		return "", err
	}
	if more, err := io.CopyN(io.Discard, resp.Body, 1); more > 0 {
		return "", fmt.Errorf("%w: an attachment longer than the %d bytes recorded", ErrUnexpectedAnswer, size)
	} else if !errors.Is(err, io.EOF) {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// MemoryCall answers the memory tool through the server, see agent.MemoryRequest.
func (c *Client) MemoryCall(ctx context.Context, attempt string, req *agent.MemoryRequest) (*agent.MemoryAnswer, error) {
	var a agent.MemoryAnswer
	_, err := c.do(ctx, http.MethodPost, "/leases/"+url.PathEscape(attempt)+"/memory", req, &a)
	return &a, err
}

// ReviewConversation pages through the turn an attempt's background memory review looks over.
func (c *Client) ReviewConversation(ctx context.Context, attempt string, after int64) (*agent.ConversationPage, error) {
	var page agent.ConversationPage
	q := url.Values{"after": {strconv.FormatInt(after, 10)}}
	_, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/review/conversation?"+q.Encode(), nil, &page)
	return &page, err
}

// ReviewMemory is the owner's notes as they stand, for an attempt's review.
func (c *Client) ReviewMemory(ctx context.Context, attempt string) (*agent.MemorySnapshot, error) {
	var s agent.MemorySnapshot
	_, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/review/memory", nil, &s)
	return &s, err
}

// ReviewMemoryCall answers a review's memory tool through the server.
func (c *Client) ReviewMemoryCall(ctx context.Context, attempt string, req *agent.MemoryRequest) (*agent.MemoryAnswer, error) {
	var a agent.MemoryAnswer
	_, err := c.do(ctx, http.MethodPost, "/leases/"+url.PathEscape(attempt)+"/review/memory", req, &a)
	return &a, err
}

// ReviewDone ends an attempt's review.
func (c *Client) ReviewDone(ctx context.Context, attempt string) error {
	_, err := c.do(ctx, http.MethodPost, "/leases/"+url.PathEscape(attempt)+"/review/done", nil, nil)
	return err
}

// Unregister asks the server to remove the host. A server that retires hosts answers with the retirement, which the
// host then finishes before the server deletes it; nil is an older server's answer, which deleted it at once.
func (c *Client) Unregister(ctx context.Context) (*agent.RetirementProgress, error) {
	var progress agent.RetirementProgress
	answered, err := c.do(ctx, http.MethodDelete, "/runner", nil, &progress)
	if err != nil || !answered {
		return nil, err // an older server deleted the host at once, and answers nothing
	}
	if !agent.ValidID(progress.Retirement) {
		return nil, fmt.Errorf("%w: no retirement", ErrUnexpectedAnswer)
	}
	return &progress, nil
}

var (
	// saveCallTimeout bounds a save's tasks and empty calls.
	saveCallTimeout = 30 * time.Second
	// saveUploadTimeout bounds an upload, streamed from the spool at whatever pace the network allows.
	saveUploadTimeout = time.Hour
)

// saveExchange carries a save's token, never follows a redirect and takes only want and a receipt-sized answer.
func (c *Client) saveExchange(token string, want int) exchange {
	return exchange{hc: c.saves, header: http.Header{agent.SaveTokenHeader: {token}}, want: want, limit: 64 * 1024}
}

func savePath(operation string) string {
	return "/saves/" + url.PathEscape(operation)
}

// FreezeSaveTasks sends a save's frozen tasks, an empty list too. The same list again is acknowledged again.
func (c *Client) FreezeSaveTasks(ctx context.Context, operation, token string, tasks []int64) error {
	ctx, cancel := context.WithTimeout(ctx, saveCallTimeout)
	defer cancel()
	if tasks == nil {
		tasks = []int64{}
	}
	_, err := c.call(ctx, c.saveExchange(token, http.StatusNoContent), http.MethodPut, savePath(operation)+"/tasks", agent.SaveTasks{Tasks: tasks}, nil)
	return err
}

// EmptySave resolves a save as having nothing to save, and answers the server's receipt.
func (c *Client) EmptySave(ctx context.Context, operation, token string) (*agent.SaveReceipt, error) {
	ctx, cancel := context.WithTimeout(ctx, saveCallTimeout)
	defer cancel()
	var receipt agent.SaveReceipt
	if _, err := c.call(ctx, c.saveExchange(token, http.StatusOK), http.MethodPost, savePath(operation)+"/empty", nil, &receipt); err != nil {
		return nil, err
	}
	return &receipt, nil
}

var (
	// savedListTimeout and savedFetchTimeout bound a list of saved work and the fetch of one.
	savedListTimeout  = 30 * time.Second
	savedFetchTimeout = time.Hour
)

// ErrSavedWorkIntegrity is a fetched bundle whose bytes aren't the ones its answer declares.
var ErrSavedWorkIntegrity = errors.New("the fetched bundle isn't the one the server declared")

func savedPath(attempt string) string {
	return "/leases/" + url.PathEscape(attempt) + "/saved"
}

// ListSavedWork lists a page of the repo's saved work the attempt's credential owner may see, older than before when
// it isn't 0, at most limit, or the server's page for 0.
func (c *Client) ListSavedWork(ctx context.Context, attempt string, gen, before int64, limit int) (*agent.SavedWorkPage, error) {
	ctx, cancel := context.WithTimeout(ctx, savedListTimeout)
	defer cancel()
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}}
	if before > 0 {
		q.Set("before", strconv.FormatInt(before, 10))
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var page agent.SavedWorkPage
	if _, err := c.call(ctx, exchange{hc: c.saves, want: http.StatusOK, limit: 8 * 1024 * 1024}, http.MethodGet, savedPath(attempt)+"?"+q.Encode(), nil, &page); err != nil {
		return nil, err
	}
	return &page, nil
}

// SizeDeclared is a FetchSavedWork destination told the bundle's declared size before any of it, which may refuse it.
type SizeDeclared interface {
	Declared(size int64) error
}

// FetchSavedWork streams one saved work's bundle into dst, and answers its metadata once the bundle is whole: every
// byte declared, with the declared SHA-256, and the answer's closing boundary. After an error, what dst got is not the
// save; write it to a temporary file. A dst that is a SizeDeclared hears the size first.
func (c *Client) FetchSavedWork(ctx context.Context, attempt string, gen, id int64, dst io.Writer) (*agent.SavedWorkMetadata, error) {
	ctx, cancel := context.WithTimeout(ctx, savedFetchTimeout)
	defer cancel()
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}}
	resp, err := c.request(ctx, exchange{hc: c.saves}, http.MethodGet, savedPath(attempt)+"/"+strconv.FormatInt(id, 10)+"?"+q.Encode(), "application/json", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		if err != nil {
			return nil, err
		}
		return nil, refusal(resp.StatusCode, b)
	}
	unexpected := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrUnexpectedAnswer, fmt.Sprintf(format, args...))
	}
	size, err := strconv.ParseInt(resp.Header.Get(agent.SaveSizeHeader), 10, 64)
	checksum := resp.Header.Get(agent.SaveChecksumHeader)
	if resp.StatusCode != http.StatusOK || err != nil || size < 0 || !validChecksum(checksum) {
		return nil, unexpected("status %d, size %q, checksum %q", resp.StatusCode, resp.Header.Get(agent.SaveSizeHeader), checksum)
	}
	mediaType, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return nil, unexpected("not multipart/form-data")
	}
	mr := multipart.NewReader(resp.Body, params["boundary"])
	part, err := mr.NextPart()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnexpectedAnswer, err)
	}
	if part.FormName() != agent.SavePartMetadata {
		return nil, unexpected("the first part isn't the metadata")
	}
	b, err := io.ReadAll(io.LimitReader(part, agent.MaxSavedWorkMetadataBytes+1))
	if err != nil {
		return nil, savedReadErr(err)
	}
	var meta agent.SavedWorkMetadata
	if len(b) > agent.MaxSavedWorkMetadataBytes || json.Unmarshal(b, &meta) != nil || meta.Manifest == nil ||
		meta.ID != id || meta.Size != size || meta.Checksum != checksum {
		return nil, unexpected("the metadata isn't the declared save's")
	}
	if part, err = mr.NextPart(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnexpectedAnswer, err)
	}
	if part.FormName() != agent.SavePartBundle {
		return nil, unexpected("the second part isn't the bundle")
	}
	if d, ok := dst.(SizeDeclared); ok {
		if err := d.Declared(size); err != nil {
			return nil, err
		}
	}
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, sum), io.LimitReader(part, size+1))
	if err != nil {
		return nil, savedReadErr(err)
	}
	if n != size || hex.EncodeToString(sum.Sum(nil)) != checksum {
		return nil, fmt.Errorf("%w: %d bytes, %d declared", ErrSavedWorkIntegrity, n, size)
	}
	switch _, err := mr.NextPart(); {
	case err == nil:
		return nil, unexpected("a part after the bundle")
	case err != io.EOF: // only the closing boundary is the bare io.EOF, a cut one wraps it
		return nil, fmt.Errorf("%w: %w", ErrUnexpectedAnswer, err)
	}
	return &meta, nil
}

// driveFetchTimeout bounds a Drive file's download, at most [anorak.docs] MAX_FILE_SIZE.
const driveFetchTimeout = 30 * time.Minute

// FetchDriveFile streams the latest revision of one of the repo's Drive files, or with task (an index) of that task's
// artifact, into dst, telling a SizeDeclared dst its size first, and answers what it is once dst holds exactly its
// declared bytes and checksum.
func (c *Client) FetchDriveFile(ctx context.Context, attempt string, gen, task int64, path string, dst io.Writer) (*agent.DriveFileMeta, error) {
	ctx, cancel := context.WithTimeout(ctx, driveFetchTimeout)
	defer cancel()
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}, "path": {path}}
	if task != 0 {
		q.Set("task", strconv.FormatInt(task, 10))
	}
	resp, err := c.request(ctx, exchange{hc: c.saves}, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/docs/file?"+q.Encode(), "application/json", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		if err != nil {
			return nil, err
		}
		return nil, refusal(resp.StatusCode, b)
	}
	h := resp.Header
	meta := &agent.DriveFileMeta{MediaType: h.Get(agent.DriveFileTypeHeader), SHA256: h.Get(agent.DriveFileSHA256Header)}
	var errs [3]error
	meta.Size, errs[0] = strconv.ParseInt(h.Get(agent.DriveFileSizeHeader), 10, 64)
	meta.Revision, errs[1] = strconv.ParseInt(h.Get(agent.DriveFileRevisionHeader), 10, 64)
	meta.Path, errs[2] = url.PathUnescape(h.Get(agent.DriveFilePathHeader))
	if resp.StatusCode != http.StatusOK || errors.Join(errs[:]...) != nil || meta.Size < 0 || meta.Revision <= 0 || meta.Path == "" || !validChecksum(meta.SHA256) {
		return nil, fmt.Errorf("%w: status %d, a Drive file without its size, revision, path or checksum", ErrUnexpectedAnswer, resp.StatusCode)
	}
	if d, ok := dst.(SizeDeclared); ok {
		if err := d.Declared(meta.Size); err != nil {
			return nil, err
		}
	}
	sum := sha256.New()
	n, err := io.CopyN(io.MultiWriter(dst, sum), resp.Body, meta.Size)
	if errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: a Drive file of %d bytes, %d declared", ErrUnexpectedAnswer, n, meta.Size)
	} else if err != nil {
		return nil, err
	}
	if hex.EncodeToString(sum.Sum(nil)) != meta.SHA256 {
		return nil, fmt.Errorf("%w: a Drive file with another checksum than declared", ErrUnexpectedAnswer)
	}
	end, err := io.ReadAll(io.LimitReader(resp.Body, int64(len(agent.DriveFileEnd))+1))
	if err != nil {
		return nil, err
	}
	if string(end) != agent.DriveFileEnd { // the server's check after the bytes didn't pass, or the body was cut or longer
		return nil, fmt.Errorf("%w: a Drive file without its end", ErrUnexpectedAnswer)
	}
	return meta, nil
}

// artifactPublishTimeout bounds a publish or Drive write, its body up to the server's file size limit.
var artifactPublishTimeout = 30 * time.Minute

// ToolCard asks the server for the card of a runner tool's call: its words and the request the call sends.
func (c *Client) ToolCard(ctx context.Context, attempt string, gen int64, ask agent.ToolCardAsk) (*agent.ToolCard, error) {
	var card agent.ToolCard
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}}
	_, err := c.do(ctx, http.MethodPost, "/leases/"+url.PathEscape(attempt)+"/cards?"+q.Encode(), ask, &card)
	return &card, err
}

// SendCard sends the lease request a card pinned and decodes its answer into out: its JSON body, or for a route whose
// body is a file size bytes of body, never following a redirect.
func (c *Client) SendCard(ctx context.Context, attempt string, gen int64, req agent.LeaseRequest, size int64, body io.Reader, out any) error {
	if !strings.HasPrefix(req.Path, "/") || strings.ContainsAny(req.Path, "?#") {
		return fmt.Errorf("%w: a card's path %q", ErrUnexpectedAnswer, req.Path)
	}
	q := url.Values{}
	for k, v := range req.Query {
		q.Set(k, v)
	}
	q.Set("gen", strconv.FormatInt(gen, 10))
	path := "/leases/" + url.PathEscape(attempt) + req.Path + "?" + q.Encode()
	if body == nil {
		var in io.Reader
		if len(req.Body) > 0 {
			in = bytes.NewReader(req.Body)
		}
		_, err := c.send(ctx, exchange{hc: c.http, limit: 64 * 1024 * 1024}, req.Method, path, "application/json", in, out)
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, artifactPublishTimeout)
	defer cancel()
	sizeHeader := agent.ArtifactSizeHeader
	if req.Path == "/docs/file" {
		sizeHeader = agent.DriveFileSizeHeader
	}
	x := exchange{hc: c.saves, header: http.Header{sizeHeader: {strconv.FormatInt(size, 10)}}, want: http.StatusOK, limit: 64 * 1024}
	_, err := c.send(ctx, x, req.Method, path, "application/octet-stream", body, out)
	return err
}

// PublishArtifact sends size bytes of body as a revision of the task's artifact name, with a title or "" to keep its
// own, and answers the artifact as it now is.
func (c *Client) PublishArtifact(ctx context.Context, attempt string, gen int64, name, title string, size int64, body io.Reader) (*agent.ArtifactAnswer, error) {
	var answer agent.ArtifactAnswer
	req := agent.LeaseRequest{Method: http.MethodPost, Path: "/artifacts", Query: map[string]string{"name": name, "title": title}}
	if err := c.SendCard(ctx, attempt, gen, req, size, body, &answer); err != nil {
		return nil, err
	}
	return &answer, nil
}

// DriveDeleted lists the Drive's Deleted files, newest delete first.
func (c *Client) DriveDeleted(ctx context.Context, attempt string, gen int64, mine bool) ([]agent.DriveDeletedFile, error) {
	var list []agent.DriveDeletedFile
	q := url.Values{"gen": {strconv.FormatInt(gen, 10)}}
	driveScopeQuery(q, mine)
	_, err := c.do(ctx, http.MethodGet, "/leases/"+url.PathEscape(attempt)+"/docs/deleted?"+q.Encode(), nil, &list)
	return list, err
}

// savedReadErr is a fetch's read error: the body ending without its closing boundary is a cut answer, anything else
// the transport's, the caller's or dst's own error.
func savedReadErr(err error) error {
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%w: cut before its end: %w", ErrUnexpectedAnswer, err)
	}
	return err
}

func validChecksum(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil && len(s) == sha256.Size*2 && strings.ToLower(s) == s
}

// errUploadOver stops the parts' writer, and the transport's read of them, once the server answered or the upload
// was cancelled or ran out of time, so neither waits on the other.
var errUploadOver = errors.New("the upload is over")

// UploadSave streams a published bundle with its manifest, the manifest's part first as the server reads them, and
// answers the server's receipt. A bundle that can't be read, or whose bytes aren't the published ones, fails the
// upload with that error rather than the server's answer to the body cut short. It closes the bundle once its last
// read returns, and never waits for that read past the upload's bound or cancellation.
func (c *Client) UploadSave(ctx context.Context, operation, token string, up *SaveUpload) (*agent.SaveReceipt, error) {
	manifest, err := json.Marshal(up.Manifest)
	if err != nil {
		up.Bundle.Close()
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, saveUploadTimeout)
	defer cancel()
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	written := make(chan error, 1)
	go func() {
		defer up.Bundle.Close()
		err := writeSaveParts(mw, manifest, up.Bundle)
		_ = pw.CloseWithError(err)
		written <- err
	}()
	// the transport waits for its read of the body even when cancelled
	defer context.AfterFunc(ctx, func() { _ = pr.CloseWithError(errUploadOver) })()
	x := c.saveExchange(token, http.StatusOK)
	x.header.Set(agent.SaveChecksumHeader, up.Checksum)
	x.header.Set(agent.SaveSizeHeader, strconv.FormatInt(up.Size, 10))
	var receipt agent.SaveReceipt
	_, err = c.send(ctx, x, http.MethodPut, savePath(operation), mw.FormDataContentType(), pr, &receipt)
	_ = pr.CloseWithError(errUploadOver)
	select {
	case werr := <-written:
		// a writer stopped by the answer, or by the transport closing the body, isn't the cause
		if werr != nil && !errors.Is(werr, errUploadOver) && !errors.Is(werr, io.ErrClosedPipe) {
			return nil, werr
		}
	case <-ctx.Done(): // a bundle read that doesn't return
		return nil, ctx.Err()
	}
	if err != nil && ctx.Err() != nil {
		return nil, ctx.Err() // the cause, not the closed pipe the transport may report first
	}
	if err != nil {
		return nil, err
	}
	return &receipt, nil
}

func writeSaveParts(mw *multipart.Writer, manifest []byte, bundle io.Reader) error {
	part, err := mw.CreateFormFile(agent.SavePartManifest, agent.SavePartManifest)
	if err != nil {
		return err
	}
	if _, err := part.Write(manifest); err != nil {
		return err
	}
	if part, err = mw.CreateFormFile(agent.SavePartBundle, agent.SavePartBundle); err != nil {
		return err
	}
	if _, err := io.Copy(part, bundle); err != nil {
		return err
	}
	return mw.Close()
}

// SaveTurn sends a same-files Work turn's save: its commit's metadata, the turn's held turn.completed, and size bytes
// of its bundle with their SHA-256. A save the server takes ends the turn.
func (c *Client) SaveTurn(ctx context.Context, attempt string, gen int64, meta *agent.TurnSaveMetadata, completed *agent.RunnerEvent, size int64, checksum string, bundle io.Reader) (*agent.TurnSaveResult, error) {
	var head bytes.Buffer
	mw := multipart.NewWriter(&head)
	for _, p := range []struct {
		name string
		v    any
	}{{agent.SavePartMetadata, meta}, {agent.SavePartCompleted, completed}} {
		b, err := json.Marshal(p.v)
		if err != nil {
			return nil, err
		}
		part, err := mw.CreateFormFile(p.name, p.name)
		if err != nil {
			return nil, err
		}
		if _, err := part.Write(b); err != nil {
			return nil, err
		}
	}
	if _, err := mw.CreateFormFile(agent.SavePartBundle, agent.SavePartBundle); err != nil {
		return nil, err
	}
	tail := "\r\n--" + mw.Boundary() + "--\r\n" // what mw.Close writes after the bundle
	ctx, cancel := context.WithTimeout(ctx, saveUploadTimeout)
	defer cancel()
	x := exchange{hc: c.saves, header: http.Header{}, want: http.StatusOK, limit: 64 * 1024}
	x.header.Set(agent.SaveChecksumHeader, checksum)
	x.header.Set(agent.SaveSizeHeader, strconv.FormatInt(size, 10))
	path := "/leases/" + url.PathEscape(attempt) + agent.LeaseSavePath + "?gen=" + strconv.FormatInt(gen, 10)
	var result agent.TurnSaveResult
	if _, err := c.send(ctx, x, http.MethodPost, path, mw.FormDataContentType(), io.MultiReader(&head, io.LimitReader(bundle, size), strings.NewReader(tail)), &result); err != nil {
		return nil, err
	}
	return &result, nil
}
