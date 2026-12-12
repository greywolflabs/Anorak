// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package jsonrpc_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"gitea.dev/modules/anorak/runner/jsonrpc"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestConn: a server's request with ID 0 or a string ID is answered under that ID, a stray line is skipped, a resolved
// request's answer is dropped, and an error answer names the server.
func TestConn(t *testing.T) {
	inR, inW := io.Pipe()   // what the client writes
	outR, outW := io.Pipe() // what the server writes
	resolved := make(chan struct{})
	conn := jsonrpc.NewConn(inW, outR, func(ctx context.Context, method string, params json.Value) (any, error) {
		if method == "wait" {
			<-ctx.Done()
			close(resolved)
			return "late", nil
		}
		return map[string]string{"echo": string(params)}, nil
	}, jsonrpc.Options{Name: "fake", Resolved: func(method string, params json.Value) (json.Value, bool) {
		return params, method == "resolved"
	}})
	t.Cleanup(func() { _ = conn.Close() })
	lines := bufio.NewScanner(inR)
	read := func() map[string]json.Value {
		require.True(t, lines.Scan())
		var m map[string]json.Value
		require.NoError(t, json.Unmarshal(lines.Bytes(), &m))
		return m
	}
	write := func(s string) {
		_, err := outW.Write([]byte(s + "\n"))
		require.NoError(t, err)
	}

	write(`not a message`)
	write(`{"jsonrpc":"2.0","id":0,"method":"echo","params":1}`)
	m := read()
	assert.JSONEq(t, `0`, string(m["id"]))
	assert.JSONEq(t, `{"echo":"1"}`, string(m["result"]))
	write(`{"jsonrpc":"2.0","id":"a","method":"echo","params":2}`)
	assert.JSONEq(t, `"a"`, string(read()["id"]))

	write(`{"jsonrpc":"2.0","id":"w","method":"wait"}`)
	write(`{"jsonrpc":"2.0","method":"resolved","params":"w"}`)
	select {
	case <-resolved:
	case <-time.After(5 * time.Second):
		t.Fatal("the resolved request's handler kept waiting")
	}
	n := <-conn.Notifications()
	assert.Equal(t, "resolved", n.Method)

	write(`{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"parse error"}}`) // answers no request
	errs := make(chan error, 1)
	go func() { errs <- conn.Call(t.Context(), "go", map[string]int{"n": 1}, nil) }()
	m = read()
	assert.JSONEq(t, `"go"`, string(m["method"]), "the resolved request got no answer")
	write(`{"jsonrpc":"2.0","id":` + string(m["id"]) + `,"error":{"code":-32602,"message":"bad","data":{"x":1}}}`)
	err := <-errs
	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	require.True(t, ok, err)
	assert.Equal(t, "fake refused the request: bad", err.Error())
	assert.JSONEq(t, `{"x":1}`, string(rpcErr.Data))
}
