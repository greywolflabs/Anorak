// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"sync/atomic"
	"time"

	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/egress"
	"gitea.dev/modules/setting"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCP servers are called from the Anorak server over streamable HTTP.
const (
	mcpResponseCap = 4 * 1024 * 1024
	mcpListTimeout = 20 * time.Second
	mcpCallTimeout = 2 * time.Minute
	mcpMaxTools    = 1000
)

var (
	errMCPResponseTooLarge = fmt.Errorf("the MCP server's answer is over %d MiB", mcpResponseCap/1024/1024)
	errNoMCPTool           = errors.New("the server has no such tool")
)

// MCPBaseTransport reaches only what [security] ALLOWED_HOST_LIST and EGRESS_MODE allow, as OpenID and avatars do.
// Tests replace it to trust their TLS test servers.
var MCPBaseTransport = func() *http.Transport {
	return egress.NewSecurityPolicy("anorak-mcp").NewHTTPTransport()
}

// mcpTransport puts the server file's headers on every request and caps every answer, SSE streams included.
type mcpTransport struct {
	base         http.RoundTripper
	headers      http.Header
	maxBody      int64 // mcpResponseCap when 0
	unauthorized atomic.Bool
}

func (t *mcpTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	maps.Copy(req.Header, t.headers)
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		t.unauthorized.Store(true)
	}
	limit, tooLarge := int64(mcpResponseCap), errMCPResponseTooLarge
	if t.maxBody != 0 {
		limit, tooLarge = t.maxBody, fmt.Errorf("the answer is over %d KiB", t.maxBody/1024)
	}
	resp.Body = &cappedBody{rc: resp.Body, left: limit, tooLarge: tooLarge}
	return resp, nil
}

type cappedBody struct {
	rc       io.ReadCloser
	left     int64
	tooLarge error
}

func (b *cappedBody) Read(p []byte) (int, error) {
	if b.left <= 0 {
		return 0, b.tooLarge
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.rc.Read(p)
	b.left -= int64(n)
	return n, err
}

func (b *cappedBody) Close() error { return b.rc.Close() }

// openMCP starts a session with a server: no redirects, no retries, no stream beyond each request's own answer.
// headers hold the server file's headers with their secrets filled in. The caller closes the session.
func openMCP(ctx context.Context, server *pipeline.MCPServer, headers http.Header) (*mcp.ClientSession, error) {
	cs, _, err := openMCPSession(ctx, server, headers)
	return cs, err
}

// openMCPSession is openMCP, also saying whether the server answered 401, refusing the sign-in.
func openMCPSession(ctx context.Context, server *pipeline.MCPServer, headers http.Header) (*mcp.ClientSession, bool, error) {
	transport := &mcpTransport{base: MCPBaseTransport(), headers: headers}
	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, _ []*http.Request) error {
			return fmt.Errorf("the server redirected to %s, and Anorak doesn't follow an MCP server's redirects", req.URL.Redacted())
		},
	}
	stream := &mcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: client, MaxRetries: -1, DisableStandaloneSSE: true}
	c := mcp.NewClient(&mcp.Implementation{Name: "anorak", Version: setting.AppVer}, &mcp.ClientOptions{Capabilities: &mcp.ClientCapabilities{}})
	cs, err := c.Connect(ctx, stream, nil)
	return cs, err != nil && transport.unauthorized.Load(), err
}

// findMCPTool lists the server's tools, page by page, until it finds the named one: errNoMCPTool when it has none.
func findMCPTool(ctx context.Context, cs *mcp.ClientSession, name string) (*mcp.Tool, error) {
	seen := 0
	for t, err := range cs.Tools(ctx, nil) {
		if err != nil {
			return nil, err
		}
		if t.Name == name {
			return t, nil
		}
		if seen++; seen == mcpMaxTools {
			return nil, fmt.Errorf("the server lists over %d tools", mcpMaxTools)
		}
	}
	return nil, errNoMCPTool
}

// isMCPWrite reports whether a call may change something: every tool the server doesn't mark read-only.
func isMCPWrite(t *mcp.Tool) bool {
	return t.Annotations == nil || !t.Annotations.ReadOnlyHint
}

// mcpErrorText words a failed session or call for the node's log.
func mcpErrorText(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "the server didn't answer in time"
	case errors.Is(err, errMCPResponseTooLarge):
		return errMCPResponseTooLarge.Error()
	}
	return err.Error()
}
