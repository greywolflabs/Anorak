// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package codex

import (
	"io"

	"gitea.dev/modules/anorak/runner/jsonrpc"
	"gitea.dev/modules/json"
)

// MaxLine is the longest line the server may write; a longer one ends the connection.
const MaxLine = jsonrpc.MaxLine

// Conn is a JSON-RPC connection to a running app-server.
type Conn = jsonrpc.Conn

// NewConn starts reading out, the app-server's standard output; in is its standard input.
func NewConn(in io.WriteCloser, out io.Reader, h jsonrpc.Handler) *Conn {
	return jsonrpc.NewConn(in, out, h, jsonrpc.Options{Name: Name, Resolved: resolved})
}

// resolved is the request a serverRequest/resolved notification says Codex resolved without the client's answer.
func resolved(method string, params json.Value) (json.Value, bool) {
	if method != NotifyRequestResolved {
		return nil, false
	}
	var r ResolvedNotification
	if json.Unmarshal(params, &r) != nil {
		return nil, false
	}
	return r.RequestID, true
}
