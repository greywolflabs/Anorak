// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package previewbrowser

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gateFixture is a Gate whose app, names and dials are the test's: the app answers on appPort, every other dial
// lands on a listener that records where the gate dialed.
type gateFixture struct {
	gate    *Gate
	addr    string
	mu      sync.Mutex
	dialed  []string
	refused []string
	apps    []int
}

func newGateFixture(t *testing.T, appPorts ...int) *gateFixture {
	t.Helper()
	app := echoServer(t)
	other := echoServer(t)
	f := &gateFixture{apps: appPorts}
	f.gate = &Gate{
		AppPorts: func() []int { return f.apps },
		DialApp: func(ctx context.Context, port int) (net.Conn, error) {
			f.record("app:" + strconv.Itoa(port))
			return (&net.Dialer{}).DialContext(ctx, "tcp", app)
		},
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			switch host {
			case "lan.test":
				return []netip.Addr{netip.MustParseAddr("10.255.255.1")}, nil
			case "rebind.test":
				return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
			case "self.test":
				return []netip.Addr{netip.MustParseAddr("192.0.2.10")}, nil
			case "meta.test":
				return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
			}
			return nil, errors.New("no such host")
		},
		Dial: func(ctx context.Context, a netip.AddrPort) (net.Conn, error) {
			f.record("dial:" + a.String())
			return (&net.Dialer{}).DialContext(ctx, "tcp", other)
		},
		Own:     func() []netip.Addr { return []netip.Addr{netip.MustParseAddr("192.0.2.10")} },
		Server:  func() []netip.AddrPort { return []netip.AddrPort{netip.MustParseAddrPort("10.0.0.5:3000")} },
		Acquire: func() (func(), bool) { return func() {}, true },
		Refused: func(code string) { f.mu.Lock(); f.refused = append(f.refused, code); f.mu.Unlock() },
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	f.addr = l.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = f.gate.Serve(ctx, l); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return f
}

func (f *gateFixture) record(s string) {
	f.mu.Lock()
	f.dialed = append(f.dialed, s)
	f.mu.Unlock()
}

func (f *gateFixture) seen() ([]string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.dialed...), append([]string(nil), f.refused...)
}

// echoServer answers HTTP with 200 and echoes anything after a CONNECT's tunnel opens.
func echoServer(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				br := bufio.NewReader(c)
				line, err := br.ReadString('\n')
				if err != nil {
					return
				}
				if strings.HasPrefix(line, "GET ") {
					for {
						h, err := br.ReadString('\n')
						if err != nil || h == "\r\n" {
							break
						}
					}
					_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
					return
				}
				_, _ = io.WriteString(c, line)
				_, _ = io.Copy(c, br)
			}()
		}
	}()
	return l.Addr().String()
}

// ask sends one raw proxy request and answers the status line.
func (f *gateFixture) ask(t *testing.T, req string) string {
	t.Helper()
	c, err := net.DialTimeout("tcp", f.addr, time.Second)
	require.NoError(t, err)
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	_, err = io.WriteString(c, req)
	require.NoError(t, err)
	line, _ := bufio.NewReader(c).ReadString('\n')
	return strings.TrimSpace(line)
}

func TestGateRules(t *testing.T) {
	f := newGateFixture(t, 5173, 5174)
	for _, c := range []struct {
		target, status, dialed, refused string
	}{
		{"localhost:5173", "200", "app:5173", ""},
		{"localhost:5174", "200", "app:5174", ""},
		{"app.localhost:5173", "200", "app:5173", ""},
		{"127.0.0.1:5173", "200", "app:5173", ""},
		{"[::1]:5174", "200", "app:5174", ""},
		{"0.0.0.0:5173", "200", "app:5173", ""},
		{"[::ffff:127.0.0.1]:5173", "200", "app:5173", ""},
		{"localhost:3000", "403", "", CodeNotTheApp},           // another loopback port: Anorak's, say
		{"127.0.0.2:22", "403", "", CodeNotTheApp},             // the rest of loopback
		{"rebind.test:6379", "403", "", CodeNotTheApp},         // a name for loopback
		{"192.0.2.10:8080", "403", "", CodeNotTheApp},          // the host's own address
		{"self.test:8080", "403", "", CodeNotTheApp},           // a name for it
		{"rebind.test:5173", "200", "app:5173", ""},            // still the app, by any name for the host
		{"169.254.169.254:80", "403", "", CodeForbidden},       // cloud metadata
		{"meta.test:80", "403", "", CodeForbidden},             // by name
		{"[fd00:ec2::254]:80", "403", "", CodeForbidden},       // AWS's IPv6 one
		{"[fe80::1]:80", "403", "", CodeForbidden},             // link-local
		{"224.0.0.1:80", "403", "", CodeForbidden},             // multicast
		{"10.0.0.5:3000", "403", "", CodeForbidden},            // the Anorak server
		{"lan.test:8080", "200", "dial:10.255.255.1:8080", ""}, // the host's network, decision 1c
		{"10.0.0.5:8080", "200", "dial:10.0.0.5:8080", ""},     // the server's machine on another port
		{"nowhere.test:80", "502", "", CodeUnresolved},
	} {
		t.Run(c.target, func(t *testing.T) {
			before, beforeRefused := f.seen()
			assert.Contains(t, f.ask(t, "CONNECT "+c.target+" HTTP/1.1\r\nHost: "+c.target+"\r\n\r\n"), c.status)
			dialed, refused := f.seen()
			if c.dialed == "" {
				assert.Len(t, dialed, len(before), "nothing dialed")
			} else {
				assert.Equal(t, c.dialed, dialed[len(dialed)-1])
			}
			if c.refused != "" {
				assert.Equal(t, c.refused, refused[len(refused)-1])
			} else {
				assert.Len(t, refused, len(beforeRefused))
			}
		})
	}

	t.Run("absolute form", func(t *testing.T) {
		assert.Contains(t, f.ask(t, "GET http://localhost:5173/x HTTP/1.1\r\nHost: localhost:5173\r\n\r\n"), "200")
		assert.Contains(t, f.ask(t, "GET http://localhost:9999/x HTTP/1.1\r\nHost: localhost:9999\r\n\r\n"), "403")
		assert.Contains(t, f.ask(t, "GET /x HTTP/1.1\r\nHost: localhost:5173\r\n\r\n"), "400")                 // not a proxy request
		assert.Contains(t, f.ask(t, "GET https://localhost:5173/ HTTP/1.1\r\nHost: localhost\r\n\r\n"), "400") // only CONNECT tunnels
	})

	t.Run("ports move with the scan", func(t *testing.T) {
		f.mu.Lock()
		f.apps = []int{5174}
		f.mu.Unlock()
		assert.Contains(t, f.ask(t, "CONNECT localhost:5173 HTTP/1.1\r\n\r\n"), "403")
	})
}

func TestGateBadRequests(t *testing.T) {
	f := newGateFixture(t, 5173)
	assert.Contains(t, f.ask(t, "CONNECT localhost HTTP/1.1\r\n\r\n"), "403")
	assert.Contains(t, f.ask(t, "CONNECT localhost:0 HTTP/1.1\r\n\r\n"), "403")
	assert.Contains(t, f.ask(t, "CONNECT localhost:5173 HTTP/1.1\r\nX: "+strings.Repeat("a", 16*1024)+"\r\n\r\n"), "431")
	assert.Contains(t, f.ask(t, "hello\r\n\r\n"), "400")

	// a request that never ends is closed after requestWithin, with nothing dialed
	c, err := net.Dial("tcp", f.addr)
	require.NoError(t, err)
	defer c.Close()
	_, _ = io.WriteString(c, "CONNECT localhost:5173 HTTP/1.1\r\n")
	_ = c.SetReadDeadline(time.Now().Add(requestWithin + 5*time.Second))
	_, err = c.Read(make([]byte, 1))
	assert.Error(t, err)
	dialed, _ := f.seen()
	assert.Empty(t, dialed)
}

func TestGateCaps(t *testing.T) {
	f := newGateFixture(t, 5173)
	f.gate.Acquire = func() (func(), bool) { return nil, false }
	assert.Contains(t, f.ask(t, "CONNECT localhost:5173 HTTP/1.1\r\n\r\n"), "403")
	_, refused := f.seen()
	assert.Equal(t, []string{CodeBusy}, refused)
}

func TestGateTunnel(t *testing.T) {
	f := newGateFixture(t, 5173)
	c, err := net.Dial("tcp", f.addr)
	require.NoError(t, err)
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	_, err = io.WriteString(c, "CONNECT localhost:5173 HTTP/1.1\r\n\r\n")
	require.NoError(t, err)
	br := bufio.NewReader(c)
	line, err := br.ReadString('\n')
	require.NoError(t, err)
	assert.Contains(t, line, "200")
	_, _ = br.ReadString('\n') // the empty line
	_, err = io.WriteString(c, "ping\n")
	require.NoError(t, err)
	echo, err := br.ReadString('\n')
	require.NoError(t, err)
	assert.Equal(t, "ping\n", echo)
}
