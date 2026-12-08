// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The MCP jobs of docs/anorak/agents.md ("MCP jobs"): the host starts a pipeline repository's program MCP server as a
// person, in an empty folder of the sandbox's, and calls one of its tools once the server says go, one job at a time,
// outside the turns' slots.

// MCPStart is a program MCP server to start: its command, a program name found on the sandbox's path or an absolute
// path, and its environment, secrets included, which the sandbox hands over without writing it anywhere.
type MCPStart struct {
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Turn    bool              `json:"turn,omitempty"` // for a node turn, which stops it when it ends: no time limit of its own
}

// MCPSandbox starts program MCP servers as a person's OS user; Stop ends the program with whatever it started.
type MCPSandbox interface {
	StartMCP(ctx context.Context, person int64, stderr io.Writer, start *MCPStart) (*Process, error)
}

// Tests shorten these.
var (
	mcpAliveEvery  = 10 * time.Second
	mcpSendRetry   = 2 * time.Second
	mcpStopWaiting = 5 * time.Second
)

const mcpSends = 3

func (r *Runner) mcpJobs() bool {
	_, ok := r.sandbox.(MCPSandbox)
	return ok
}

// mcpRoom is 1 while the host could start an MCP job now, which it tells the server when it asks for work.
func (r *Runner) mcpRoom() int {
	if !r.mcpJobs() || r.isRetiring() || len(r.mcpSlot) > 0 {
		return 0
	}
	return 1
}

// startMCPJobs runs the MCP jobs the server handed out; one that finds a job running, or the host retiring, goes back
// as busy. The host being retired, the server fencing the job or its claim running out ends a running one.
func (r *Runner) startMCPJobs(ctx context.Context, jobs ...agent.MCPJob) {
	for _, job := range jobs {
		if r.isRetiring() {
			r.wg.Go(func() { r.sendMCPResult(ctx, &job, agent.MCPResult{Busy: true}) })
			continue
		}
		select {
		case r.mcpSlot <- struct{}{}:
			r.wg.Go(func() {
				defer func() { <-r.mcpSlot }()
				jctx, cancel := context.WithDeadline(ctx, job.ExpiresAt)
				defer cancel()
				go func() {
					select {
					case <-r.retired:
						cancel()
					case <-jctx.Done():
					}
				}()
				if res, send := r.runMCPJob(jctx, cancel, &job); send {
					r.sendMCPResult(ctx, &job, res)
				}
			})
		default:
			r.wg.Go(func() { r.sendMCPResult(ctx, &job, agent.MCPResult{Busy: true}) })
		}
	}
}

// rawArgs is the server's arguments as it wrote them, so numbers reach the program as written.
type rawArgs []byte

func (a rawArgs) MarshalJSON() ([]byte, error) { return a, nil }

// runMCPJob runs the job: the program's environment from the server, the program started with it, its tools listed,
// and the call once the server says go. send is false when there is nothing to tell the server: it fenced the job, or
// ended it at the go.
func (r *Runner) runMCPJob(ctx context.Context, cancel context.CancelFunc, job *agent.MCPJob) (res agent.MCPResult, send bool) {
	log := r.log.With("repo", job.Repo, "server", job.Server, "job", strconv.FormatInt(job.ID, 10))
	sb, ok := r.sandbox.(MCPSandbox)
	if !ok {
		return agent.MCPResult{Busy: true}, true
	}
	claim := &agent.MCPClaimRequest{ClaimGen: job.ClaimGen}
	env, err := r.client.MCPJobEnv(ctx, job.ID, claim)
	if err != nil {
		if !IsFenced(err) {
			log.Warn("fetch an MCP program's environment", "err", err) // the claim lapses, and the server gives the job back
		}
		return agent.MCPResult{}, false
	}
	mask := maskValues(env.Secrets)
	stderr := &tailBuffer{n: agent.MCPStderrTail}
	defer func() { // after the program ended, when its standard error is all in
		if res.Error != "" {
			res.Stderr = mask(stderr.String())
		}
	}()
	failed := func(format string, args ...any) (agent.MCPResult, bool) {
		return agent.MCPResult{Error: mask(fmt.Sprintf(format, args...))}, true
	}
	p, err := sb.StartMCP(ctx, job.Person, stderr, &MCPStart{Command: job.Command, Args: job.Args, Env: env.Env})
	if err != nil {
		return failed("it couldn't start: %v", err)
	}
	defer func() {
		_ = p.Stop()
		exited := make(chan struct{})
		go func() {
			_ = p.Wait()
			close(exited)
		}()
		select {
		case <-exited:
		case <-time.After(mcpStopWaiting):
		}
	}()
	go r.watchMCPJob(ctx, cancel, job, claim)

	sctx, scancel := context.WithTimeout(ctx, agent.MCPStartTimeout)
	defer scancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "anorak", Version: Version}, &mcp.ClientOptions{Capabilities: &mcp.ClientCapabilities{}})
	cs, err := client.Connect(sctx, &mcp.IOTransport{Reader: p.Stdout, Writer: p.Stdin, MaxLineLength: agent.MCPAnswerCap}, nil)
	if err != nil {
		return failed("it didn't start an MCP session: %s", mcpError(ctx, err))
	}
	defer cs.Close()
	if job.Op == agent.MCPOpList {
		r.listMCPJob(ctx, cs, job, mask, log)
		return agent.MCPResult{}, false
	}
	_, toolName, _ := strings.Cut(job.Tool, ".")
	lctx, lcancel := context.WithTimeout(ctx, agent.MCPListTimeout)
	tool, err := findTool(lctx, cs, toolName)
	lcancel()
	if err != nil {
		return failed("Anorak couldn't list its tools: %s", mcpError(ctx, err))
	}
	ready := &agent.MCPReady{ClaimGen: job.ClaimGen}
	if tool != nil {
		schema, err := json.Marshal(tool.InputSchema)
		if err != nil {
			return failed("its input schema can't be read: %v", err)
		}
		if len(schema) > agent.MCPAnswerCap-1024 {
			return failed("its input schema is over %d MiB", agent.MCPAnswerCap/1024/1024)
		}
		ready.Tool = &agent.MCPToolInfo{InputSchema: schema, ReadOnly: tool.Annotations != nil && tool.Annotations.ReadOnlyHint}
	}
	g, err := r.client.MCPJobReady(ctx, job.ID, ready)
	if err != nil {
		if !IsFenced(err) {
			log.Warn("tell the server an MCP program is ready", "err", err)
		}
		return agent.MCPResult{}, false
	}
	if !g.Go {
		return agent.MCPResult{}, false
	}
	cctx, ccancel := context.WithTimeout(ctx, agent.MCPCallTimeout)
	defer ccancel()
	result, err := cs.CallTool(cctx, &mcp.CallToolParams{Name: toolName, Arguments: rawArgs(g.Arguments)})
	if err != nil {
		return failed("%s", mcpError(cctx, err))
	}
	b, err := json.Marshal(result)
	if err != nil {
		return failed("its answer can't be read: %v", err)
	}
	masked := mask(string(b))
	if len(masked) > agent.MCPAnswerCap || !json.Valid([]byte(masked)) {
		return failed("its answer is over %d MiB, or a secret in it couldn't be hidden", agent.MCPAnswerCap/1024/1024)
	}
	return agent.MCPResult{Result: json.Value(masked)}, true
}

// listMCPJob tells the server the tools the program lists, the job's or all, its secrets hidden, which ends the job;
// a list that fails or is too large goes as an empty one with the reason in the program's stead.
func (r *Runner) listMCPJob(ctx context.Context, cs *mcp.ClientSession, job *agent.MCPJob, mask func(string) string, log *slog.Logger) {
	lctx, lcancel := context.WithTimeout(ctx, agent.MCPListTimeout)
	tools, err := listTools(lctx, cs)
	lcancel()
	ready := &agent.MCPReady{ClaimGen: job.ClaimGen}
	if err != nil {
		r.sendMCPResult(ctx, job, agent.MCPResult{Error: mask("Anorak couldn't list its tools: " + mcpError(ctx, err))})
		return
	}
	var listed []*mcp.Tool
	for _, t := range tools {
		if len(job.Tools) == 0 || slices.Contains(job.Tools, t.Name) {
			listed = append(listed, t)
		}
	}
	b, err := json.Marshal(listed)
	if err == nil {
		masked := mask(string(b))
		if len(masked) > agent.MCPAnswerCap-1024 || !json.Valid([]byte(masked)) {
			err = fmt.Errorf("its tools come to over %d MiB, or a secret in them couldn't be hidden", agent.MCPAnswerCap/1024/1024)
		}
		ready.Tools = json.Value(masked)
	}
	if err != nil {
		r.sendMCPResult(ctx, job, agent.MCPResult{Error: mask(err.Error())})
		return
	}
	if _, err := r.client.MCPJobReady(ctx, job.ID, ready); err != nil && !IsFenced(err) {
		log.Warn("tell the server an MCP program's tools", "err", err)
	}
}

// listTools lists all the server's tools, at most agent.MCPMaxTools.
func listTools(ctx context.Context, cs *mcp.ClientSession) ([]*mcp.Tool, error) {
	var tools []*mcp.Tool
	for t, err := range cs.Tools(ctx, nil) {
		if err != nil {
			return nil, err
		}
		if len(tools) == agent.MCPMaxTools {
			return nil, fmt.Errorf("the server lists over %d tools", agent.MCPMaxTools)
		}
		tools = append(tools, t)
	}
	return tools, nil
}

// watchMCPJob asks the server now and then whether the job is still the host's, and ends it when it isn't: the node
// was cancelled, or the claim lapsed.
func (r *Runner) watchMCPJob(ctx context.Context, cancel context.CancelFunc, job *agent.MCPJob, claim *agent.MCPClaimRequest) {
	tick := time.NewTicker(mcpAliveEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := r.client.MCPJobAlive(ctx, job.ID, claim); IsFenced(err) {
				cancel()
				return
			}
		}
	}
}

// findTool lists the server's tools until it finds the named one, nil when it has none.
func findTool(ctx context.Context, cs *mcp.ClientSession, name string) (*mcp.Tool, error) {
	seen := 0
	for t, err := range cs.Tools(ctx, nil) {
		if err != nil {
			return nil, err
		}
		if t.Name == name {
			return t, nil
		}
		if seen++; seen == 1000 {
			return nil, errors.New("the server lists over 1000 tools")
		}
	}
	return nil, nil //nolint:nilnil // no such tool
}

// mcpError words a failed session, listing or call.
func mcpError(ctx context.Context, err error) string {
	if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
		return "it didn't answer in time"
	}
	return err.Error()
}

// maskValues hides each value, also as it reads inside a JSON string.
func maskValues(values []string) func(string) string {
	var all []string
	for _, v := range values {
		if v == "" {
			continue
		}
		all = append(all, v)
		if b, err := json.Marshal(v); err == nil && len(b) > 2 && string(b[1:len(b)-1]) != v {
			all = append(all, string(b[1:len(b)-1]))
		}
	}
	slices.SortFunc(all, func(a, b string) int { return cmp.Compare(len(b), len(a)) }) // longest first, so a shorter one never leaves the rest showing
	return func(s string) string {
		for _, v := range all {
			s = strings.ReplaceAll(s, v, "***")
		}
		return s
	}
}

// tailBuffer keeps the last n bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	n   int
	buf []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.n {
		b.buf = append([]byte{}, b.buf[len(b.buf)-b.n:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.ToValidUTF8(string(b.buf), "")
}

// sendMCPResult ends the job, trying again after a failure the server may get over; a job that is no longer the host's
// is let go.
func (r *Runner) sendMCPResult(ctx context.Context, job *agent.MCPJob, res agent.MCPResult) {
	res.ClaimGen = job.ClaimGen
	err := sendRetrying(ctx, 30*time.Second, mcpSends, mcpSendRetry, func(ctx context.Context) error { return r.client.MCPJobResult(ctx, job.ID, &res) })
	if err != nil {
		r.log.Warn("send an MCP job's result", "repo", job.Repo, "server", job.Server, "job", strconv.FormatInt(job.ID, 10), "err", err)
	}
}
