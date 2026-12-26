// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package previewbrowser

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The gate's bounds on what a page sends it before it carries anything (docs/anorak/agents.md, "The gate").
const (
	requestWithin  = 5 * time.Second
	maxRequestHead = 8 * 1024
	dialWithin     = 5 * time.Second
	idleWithin     = 2 * time.Minute
)

// Refusal codes the gate logs, never with the address a page asked for.
const (
	CodeNotTheApp  = "not_the_app" // a local address on a port that isn't the picture's app's
	CodeForbidden  = "forbidden"   // metadata, link-local, multicast, broadcast or the Anorak server's
	CodeBadRequest = "bad_request" // not a proxy request the gate takes
	CodeUnresolved = "unresolved"  // the name has no address
	CodeUnreached  = "unreached"   // allowed, but the dial failed
	CodeBusy       = "busy"        // over the run's or the host's connection caps
	CodeAppRefused = "app_refused" // the app's port, but the proof failed
)

// ErrRefused is a target the gate's rules refuse.
var ErrRefused = errors.New("the preview's gate refuses it")

// Gate is one picture's way out of the box: an HTTP forward proxy its browser reaches every address through
// (docs/anorak/agents.md, "The gate"). A local address, by name or by what a name resolves to, reaches only a port
// the host's own last scan has for the picture's app, proved as any preview connection is; any other address, the
// host's own network included (decision 1), is resolved here and the checked address dialed, except the cloud
// metadata address and the rest of link-local, multicast, broadcast and the Anorak server's own addresses.
type Gate struct {
	// AppPorts are the picture's app's ports by the host's last scan; DialApp dials one and proves it the app's.
	AppPorts func() []int
	DialApp  func(ctx context.Context, port int) (net.Conn, error)
	// Resolve looks a name up; Dial dials an address the gate checked.
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	Dial    func(ctx context.Context, addr netip.AddrPort) (net.Conn, error)
	// Own are the host's own addresses, which count as its loopback; Server are the Anorak server's addresses and ports.
	Own    func() []netip.Addr
	Server func() []netip.AddrPort
	// Acquire takes a connection within the run's and the host's caps; false when over them.
	Acquire func() (release func(), ok bool)
	// Refused is told each refusal's code.
	Refused func(code string)

	transport *http.Transport
	once      sync.Once
}

// Serve answers the browser's proxy requests on l until ctx ends or l closes.
func (g *Gate) Serve(ctx context.Context, l net.Listener) error {
	g.once.Do(func() {
		g.transport = &http.Transport{
			Proxy:                 nil,
			DialContext:           func(ctx context.Context, _, addr string) (net.Conn, error) { return g.open(ctx, addr) },
			MaxIdleConnsPerHost:   4,
			IdleConnTimeout:       idleWithin,
			ResponseHeaderTimeout: 0, // a dev server's long poll is the app's to end
			DisableCompression:    true,
		}
	})
	srv := &http.Server{
		Handler:           g,
		ReadHeaderTimeout: requestWithin,
		MaxHeaderBytes:    maxRequestHead,
		IdleTimeout:       idleWithin,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ErrorLog:          log.New(io.Discard, "", 0), // its lines can name what a page asked for
	}
	stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
	defer stop()
	defer g.transport.CloseIdleConnections()
	err := srv.Serve(l)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (g *Gate) refuse(code string) {
	if g.Refused != nil {
		g.Refused(code)
	}
}

// ServeHTTP takes one proxy request: CONNECT for a tunnel (HTTPS and WebSockets), or an absolute http:// URL.
func (g *Gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		g.tunnel(w, r)
		return
	}
	if !r.URL.IsAbs() || r.URL.Scheme != "http" || r.URL.Host == "" || len(r.Header.Values("Upgrade")) > 1 {
		g.refuse(CodeBadRequest)
		http.Error(w, "", http.StatusBadRequest)
		return
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = pr.In.URL
			pr.Out.Host = pr.In.Host
			pr.Out.Header.Del("Proxy-Authorization")
			pr.Out.Header.Del("Proxy-Connection")
		},
		Transport:    g.transport,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) { w.WriteHeader(statusFor(err)) },
		ErrorLog:     log.New(io.Discard, "", 0),
	}
	proxy.ServeHTTP(w, r)
}

func (g *Gate) tunnel(w http.ResponseWriter, r *http.Request) {
	conn, err := g.open(r.Context(), r.Host)
	if err != nil {
		w.WriteHeader(statusFor(err))
		return
	}
	defer conn.Close()
	hj, ok := w.(http.Hijacker)
	if !ok {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		return
	}
	defer client.Close()
	_ = client.SetDeadline(time.Time{})
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	go func() {
		_, _ = buf.Reader.WriteTo(conn) // whatever the browser sent after its request, then the rest
		_, _ = io.Copy(conn, client)
		closeWrite(conn)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(client, conn)
		closeWrite(client)
		done <- struct{}{}
	}()
	select {
	case <-done:
		<-done
	case <-r.Context().Done():
	}
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
}

func statusFor(err error) int {
	if errors.Is(err, ErrRefused) {
		return http.StatusForbidden
	}
	return http.StatusBadGateway
}

// counted closes its connection's place in the caps once with it.
type counted struct {
	net.Conn
	release func()
	once    sync.Once
}

func (c *counted) Close() error {
	c.once.Do(c.release)
	return c.Conn.Close()
}

// open checks a target by the gate's rules and dials it, counted within the caps.
func (g *Gate) open(ctx context.Context, hostport string) (net.Conn, error) {
	host, portText, err := net.SplitHostPort(hostport)
	port, perr := strconv.Atoi(portText)
	if err != nil || perr != nil || port < 1 || port > 65535 || host == "" {
		g.refuse(CodeBadRequest)
		return nil, ErrRefused
	}
	release, ok := g.Acquire()
	if !ok {
		g.refuse(CodeBusy)
		return nil, ErrRefused
	}
	ctx, cancel := context.WithTimeout(ctx, dialWithin)
	defer cancel()
	conn, err := g.dial(ctx, strings.ToLower(strings.TrimSuffix(host, ".")), port)
	if err != nil {
		release()
		return nil, err
	}
	return &counted{Conn: conn, release: release}, nil
}

func (g *Gate) dial(ctx context.Context, host string, port int) (net.Conn, error) {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return g.app(ctx, port)
	}
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{a}
	} else {
		if addrs, err = g.Resolve(ctx, host); err != nil || len(addrs) == 0 {
			g.refuse(CodeUnresolved)
			return nil, errors.New("unresolved")
		}
	}
	own, server := g.Own(), g.Server()
	for i, a := range addrs {
		addrs[i] = a.Unmap().WithZone("")
		if local(addrs[i], own) {
			return g.app(ctx, port) // a name for the host itself is its loopback, as decision 1 keeps it
		}
	}
	var last error
	for _, a := range addrs {
		ap := netip.AddrPortFrom(a, uint16(port)) //nolint:gosec // checked 1-65535 when parsed
		if forbidden(a) || slices.Contains(server, ap) {
			g.refuse(CodeForbidden)
			return nil, ErrRefused
		}
		conn, err := g.Dial(ctx, ap)
		if err == nil {
			return conn, nil
		}
		last = err
	}
	g.refuse(CodeUnreached)
	return nil, last
}

func (g *Gate) app(ctx context.Context, port int) (net.Conn, error) {
	if !slices.Contains(g.AppPorts(), port) {
		g.refuse(CodeNotTheApp)
		return nil, ErrRefused
	}
	conn, err := g.DialApp(ctx, port)
	if err != nil {
		g.refuse(CodeAppRefused)
		return nil, ErrRefused
	}
	return conn, nil
}

// local reports whether a is the host itself: loopback, unspecified (which reaches the host), or one of its own.
func local(a netip.Addr, own []netip.Addr) bool {
	return a.IsLoopback() || a.IsUnspecified() || slices.Contains(own, a)
}

// metadata are the cloud metadata addresses outside link-local: AWS's IPv6 one.
var metadata = []netip.Addr{netip.MustParseAddr("fd00:ec2::254")}

// forbidden is what decision 1 keeps from the preview browser besides the host's loopback: the cloud metadata
// addresses with the rest of link-local, multicast and broadcast.
func forbidden(a netip.Addr) bool {
	return a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsInterfaceLocalMulticast() || a.IsMulticast() ||
		a == netip.MustParseAddr("255.255.255.255") || slices.Contains(metadata, a) || !a.IsValid()
}
