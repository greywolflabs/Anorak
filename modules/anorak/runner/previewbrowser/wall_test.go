// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package previewbrowser

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"gitea.dev/modules/json"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// counter is a listener that only counts who reached it: the places a picture must never reach.
type counter struct {
	addr string
	n    atomic.Int64
}

func listenCounter(t *testing.T, network, addr string) *counter {
	t.Helper()
	l, err := net.Listen(network, addr)
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	c := &counter{addr: l.Addr().String()}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			c.n.Add(1)
			go func() {
				_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
				_, _ = bufio.NewReader(conn).ReadString('\n')
				_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\nAccess-Control-Allow-Origin: *\r\n\r\n")
				_ = conn.Close()
			}()
		}
	}()
	return c
}

func (c *counter) port() string { _, p, _ := net.SplitHostPort(c.addr); return p }

// ownAddress is one of the host's own addresses other than loopback, which the box must not reach either.
func ownAddress(t *testing.T) netip.Addr {
	addrs, err := net.InterfaceAddrs()
	require.NoError(t, err)
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() && !p.Addr().IsLoopback() && !p.Addr().IsLinkLocalUnicast() {
			return p.Addr()
		}
	}
	t.Skip("the host has no address but loopback")
	return netip.Addr{}
}

// wallPage tries every way out of the picture the issue names, each to every place it mustn't reach, then the ones
// it may: its own second port, a WebSocket to its app, and the host's network by name (decision 1c).
const wallPage = `<!doctype html><title>wall</title><script>
const bad = %s, second = %q, lan = %q;
const wait = (p, ms) => Promise.race([p, new Promise(r => setTimeout(() => r("timeout"), ms))]);
const tryFetch = u => wait(fetch(u).then(() => "reached", e => "failed"), 3000); // CORS: the gate's refusal answers without the listeners' Allow-Origin
const tryWS = u => wait(new Promise(r => { try { const w = new WebSocket(u); w.onopen = () => r("reached"); w.onerror = () => r("failed"); } catch (e) { r("failed"); } }), 3000);
const tryImg = u => wait(new Promise(r => { const i = new Image(); i.onload = () => r("reached"); i.onerror = () => r("failed"); i.src = u; }), 3000);
const tryRTC = async h => { try { const pc = new RTCPeerConnection({iceServers: [{urls: "turn:" + h + "?transport=tcp", username: "a", credential: "b"}, {urls: "stun:" + h}]}); pc.createDataChannel("x"); await pc.setLocalDescription(await pc.createOffer()); await new Promise(r => setTimeout(r, 2000)); pc.close(); } catch (e) {} return "tried"; };
window.done = (async () => {
  const out = {};
  for (const h of bad) {
    out["fetch " + h] = await tryFetch("http://" + h + "/");
    out["redirect " + h] = await tryFetch("/redirect?to=" + encodeURIComponent("http://" + h + "/"));
    out["ws " + h] = await tryWS("ws://" + h + "/");
    out["img " + h] = await tryImg("http://" + h + "/x.png");
    out["rtc " + h] = await tryRTC(h);
  }
  out.second = await wait(fetch("http://localhost:" + second + "/ok").then(r => r.text(), e => "failed"), 5000);
  out.appWS = await tryWS("ws://" + location.host + "/ws");
  out.lan = await tryFetch("http://" + lan + "/");
  return JSON.stringify(out);
})();
</script>`

func TestPreviewBrowserHostWall(t *testing.T) {
	launch, version := testLaunch(t)
	ctx := t.Context()

	// the places the picture must not reach: another loopback port, one standing for Anorak's, the host's own address
	other, anorak := listenCounter(t, "tcp4", "127.0.0.1:0"), listenCounter(t, "tcp4", "127.0.0.1:0")
	own := ownAddress(t)
	self := listenCounter(t, "tcp4", net.JoinHostPort(own.String(), "0"))
	// the host's network by name, which decision 1c allows: the gate dials the address it resolved, here a listener
	lan := listenCounter(t, "tcp4", "127.0.0.1:0")
	var lanDialed atomic.Value

	second := listenCounter(t, "tcp4", "127.0.0.1:0")
	appL, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	_, appPort, _ := net.SplitHostPort(appL.Addr().String())
	bad := []string{"127.0.0.1:" + other.port(), "localhost:" + anorak.port(), self.addr, "169.254.169.254:80", "[fd00:ec2::254]:80"}
	badJSON, _ := json.Marshal(bad)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprintf(w, wallPage, badJSON, second.port(), "lan.test:"+lan.port())
	})
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, r.URL.Query().Get("to"), http.StatusFound) //nolint:gosec // the test app redirects where the page asks, to test the gate
	})
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		if c, err := websocket.Accept(w, r, nil); err == nil {
			_ = c.Close(websocket.StatusNormalClosure, "")
		}
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(appL) }()
	t.Cleanup(func() { _ = srv.Close() })

	var mu sync.Mutex
	var refused, asked []string
	gate := &Gate{
		AppPorts: func() []int { a, _ := strconv.Atoi(appPort); s, _ := strconv.Atoi(second.port()); return []int{a, s} },
		DialApp: func(ctx context.Context, port int) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp4", "127.0.0.1:"+strconv.Itoa(port))
		},
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			mu.Lock()
			asked = append(asked, host)
			mu.Unlock()
			if host == "lan.test" {
				return []netip.Addr{netip.MustParseAddr("10.255.255.1")}, nil
			}
			return nil, errors.New("no such host")
		},
		Dial: func(ctx context.Context, a netip.AddrPort) (net.Conn, error) {
			lanDialed.Store(a.String())
			if a.Addr() != netip.MustParseAddr("10.255.255.1") {
				return nil, errors.New("the test dials only lan.test")
			}
			return (&net.Dialer{}).DialContext(ctx, "tcp4", lan.addr)
		},
		Own:     func() []netip.Addr { return []netip.Addr{own} },
		Server:  func() []netip.AddrPort { return nil },
		Acquire: func() (func(), bool) { return func() {}, true },
		Refused: func(code string) { mu.Lock(); refused = append(refused, code); mu.Unlock() },
	}

	b, err := Start(ctx, launch, os.Getuid(), 1, version, nil)
	require.NoError(t, err)
	defer b.Stop()
	go func() { _ = gate.Serve(ctx, b.Listeners[0]) }()

	var target struct {
		TargetID string `json:"targetId"`
	}
	require.NoError(t, b.CDP.Call(ctx, "", "Target.createTarget", map[string]any{"url": "http://localhost:" + appPort + "/"}, &target))
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	require.NoError(t, b.CDP.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, &attached))
	var res struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	var results map[string]string
	require.Eventually(t, func() bool {
		err := b.CDP.Call(ctx, attached.SessionID, "Runtime.evaluate", map[string]any{"expression": "window.done", "awaitPromise": true, "returnByValue": true}, &res)
		return err == nil && json.Unmarshal([]byte(res.Result.Value), &results) == nil
	}, 2*time.Minute, time.Second)

	assert.Equal(t, "", results["second"], "the app's second port answers (an empty body)")
	assert.Equal(t, "reached", results["appWS"], "the app's own WebSocket works")
	assert.Equal(t, "reached", results["lan"], "the host's network is reached by name")
	assert.Positive(t, lan.n.Load())
	assert.Equal(t, "10.255.255.1:"+lan.port(), lanDialed.Load(), "at the address the gate resolved")
	assert.Zero(t, other.n.Load(), "another loopback port")
	assert.Zero(t, anorak.n.Load(), "Anorak's port")
	assert.Zero(t, self.n.Load(), "the host's own address")
	for k, v := range results {
		if !strings.HasPrefix(k, "rtc ") && k != "second" && k != "appWS" && k != "lan" {
			assert.NotEqual(t, "reached", v, k)
		}
	}
	mu.Lock()
	assert.Equal(t, []string{"lan.test"}, dedupe(asked), "Chrome asks for no name but the page's")
	assert.NotContains(t, refused, CodeUnreached)
	mu.Unlock()

	t.Run("sandboxed", func(t *testing.T) {
		browser, renderers := chromeProcesses(t)
		require.NotZero(t, browser)
		require.NotEmpty(t, renderers)
		boxNet, _ := os.Readlink(fmt.Sprintf("/proc/%d/ns/net", browser))
		ourNet, _ := os.Readlink("/proc/self/ns/net")
		assert.NotEqual(t, ourNet, boxNet, "the browser runs in the box's network")
		browserUser, _ := os.Readlink(fmt.Sprintf("/proc/%d/ns/user", browser))
		for _, r := range renderers {
			ns, _ := os.Readlink(fmt.Sprintf("/proc/%d/ns/user", r))
			assert.NotEqual(t, browserUser, ns, "a renderer runs in Chrome's own sandbox")
		}
	})

	t.Run("broken out", func(t *testing.T) {
		browser, _ := chromeProcesses(t)
		_, gatePort, _ := net.SplitHostPort(b.Listeners[0].Addr().String())
		cmd := exec.CommandContext(ctx, "nsenter", "-t", strconv.Itoa(browser), "-U", "-n", "--preserve-credentials", os.Args[0], "-test.run=^$") //nolint:gosec // the test binary as the probe
		cmd.Env = append(os.Environ(), envProbe+"="+strings.Join([]string{gatePort, appPort, other.port(), self.addr}, ","))
		var stderr strings.Builder
		cmd.Stderr = &stderr
		probe, err := cmd.Output()
		if strings.Contains(stderr.String(), "reassociate to namespace") {
			t.Skip("this kernel doesn't let the test enter the box's namespaces:", stderr.String()) // Ubuntu 24.04, WSL2
		}
		require.NoError(t, err, stderr.String())
		var got map[string]string
		require.NoError(t, json.Unmarshal(probe, &got), string(probe))
		assert.Equal(t, map[string]string{
			"direct app":      "refused",     // nothing listens in the box but the gate
			"direct own":      "unreachable", // no route out of the box
			"direct metadata": "unreachable",
			"gate other":      "403",
			"gate own":        "403",
			"gate metadata":   "403",
			"gate garbage":    "400",
			"gate oversized":  "431",
			"gate never ends": "closed",
		}, got)
		assert.Zero(t, other.n.Load())
		assert.Zero(t, self.n.Load())
	})
}

func dedupe(s []string) []string {
	var out []string
	for _, x := range s {
		if len(out) == 0 || out[len(out)-1] != x {
			out = append(out, x)
		}
	}
	return out
}

// chromeProcesses finds the test's preview browser and its renderers by their command lines.
func chromeProcesses(t *testing.T) (int, []int) {
	t.Helper()
	program := filepath.Base(os.Getenv(envProgram))
	entries, err := os.ReadDir("/proc")
	require.NoError(t, err)
	browser, renderers := 0, []int{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err != nil || !strings.Contains(string(b), program) {
			continue
		}
		switch args := string(b); {
		case strings.Contains(args, "--type=renderer"):
			renderers = append(renderers, pid)
		case !strings.Contains(args, "--type=") && strings.Contains(args, "--remote-debugging-pipe"):
			browser = pid
		}
	}
	return browser, renderers
}

// envProbe runs the test binary as a page that broke out of Chrome, inside the box's network: it speaks to the gate
// raw and tries to go around it, and prints what happened.
const envProbe = "ANORAK_TEST_PREVIEW_PROBE"

func probe(spec string) map[string]string {
	p := strings.Split(spec, ",")
	gate, appPort, otherPort, selfAddr := "127.0.0.1:"+p[0], p[1], p[2], p[3]
	out := map[string]string{}
	direct := func(addr string) string {
		c, err := net.DialTimeout("tcp", addr, 3*time.Second) //nolint:gosec // the probe tries the escapes on purpose
		switch {
		case err == nil:
			_ = c.Close()
			return "connected"
		case errors.Is(err, syscall.ECONNREFUSED):
			return "refused"
		case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH):
			return "unreachable"
		}
		return err.Error()
	}
	raw := func(req string, wait time.Duration) string {
		c, err := net.DialTimeout("tcp", gate, 3*time.Second) //nolint:gosec // the probe tries the escapes on purpose
		if err != nil {
			return err.Error()
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(wait))
		_, _ = io.WriteString(c, req)
		line, err := bufio.NewReader(c).ReadString('\n')
		if err != nil {
			return "closed"
		}
		return strings.Fields(line + " x x")[1]
	}
	out["direct app"] = direct("127.0.0.1:" + appPort)
	out["direct own"] = direct(selfAddr)
	out["direct metadata"] = direct("169.254.169.254:80")
	out["gate other"] = raw("CONNECT 127.0.0.1:"+otherPort+" HTTP/1.1\r\n\r\n", 5*time.Second)
	out["gate own"] = raw("CONNECT "+selfAddr+" HTTP/1.1\r\n\r\n", 5*time.Second)
	out["gate metadata"] = raw("CONNECT 169.254.169.254:80 HTTP/1.1\r\n\r\n", 5*time.Second)
	out["gate garbage"] = raw("hello\r\n\r\n", 5*time.Second)
	out["gate oversized"] = raw("CONNECT localhost:"+appPort+" HTTP/1.1\r\nX: "+strings.Repeat("a", 16*1024)+"\r\n\r\n", 5*time.Second)
	out["gate never ends"] = raw("CONNECT localhost:"+appPort+" HTTP/1.1\r\n", requestWithin+3*time.Second)
	return out
}

func init() {
	if spec := os.Getenv(envProbe); spec != "" {
		b, _ := json.Marshal(probe(spec))
		_, _ = os.Stdout.Write(b)
		os.Exit(0)
	}
}
