// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/agent/agenttest"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/public"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	anorak_runner_router "gitea.dev/routers/api/anorak/runner"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/preview"

	gitea_ws "github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// previewApp stands in for a task's web app: "/" answers what reached it, "/redirect" sends to its own localhost
// address, "/cookies" sets cookies and headers a preview mustn't pass on, "/page" is an HTML page, "/ws" echoes over a
// WebSocket.
func previewApp(t *testing.T) int {
	mux := http.NewServeMux()
	srv := httptest.NewUnstartedServer(mux)
	port := int(netip.MustParseAddrPort(srv.Listener.Addr().String()).Port())
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		c, err := gitea_ws.Accept(w, r, nil) // the app's own origin check: Origin has to be its localhost address
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			typ, b, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if c.Write(r.Context(), typ, b) != nil {
				return
			}
		}
	})
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://localhost:"+strconv.Itoa(port)+"/landed", http.StatusFound)
	})
	mux.HandleFunc("/cookies", func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Add("Set-Cookie", setting.SessionConfig.CookieName+"=planted; Path=/")
		h.Add("Set-Cookie", "app=1; Domain=localhost; Path=/")
		h.Set("Clear-Site-Data", `"cookies"`)
		h.Set("Strict-Transport-Security", "max-age=1")
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
	})
	mux.HandleFunc("/page", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Security-Policy", "default-src 'self' 'unsafe-inline'")
		_, _ = io.WriteString(w, "<!doctype html><title>"+html.EscapeString(r.Header.Get("Accept-Encoding"))+"</title>")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"method": r.Method, "path": r.URL.RequestURI(), "host": r.Host, "origin": r.Header.Get("Origin"), "cookie": r.Header.Get("Cookie"),
			"authorization": r.Header.Get("Authorization"), "xff": r.Header.Get("X-Forwarded-For"), "xfh": r.Header.Get("X-Forwarded-Host"),
		})
	})
	srv.Start()
	t.Cleanup(srv.Close)
	return port
}

// webAppSandbox is a mappingSandbox whose host runs user2's app for one task, on one port, or in the terminal window of
// windows' keys instead, whose kind is the folder's.
type webAppSandbox struct {
	mappingSandbox
	run   string
	task  int64
	port  int
	dials atomic.Int32

	windows map[string]agent.WorkspaceKind
}

func (*webAppSandbox) PreviewsAvailable() bool                                      { return true }
func (*webAppSandbox) StartApps(context.Context)                                    {}
func (*webAppSandbox) StopApps()                                                    {}
func (*webAppSandbox) SetAppsChanged(func())                                        {}
func (*webAppSandbox) SetReservedPorts([]int)                                       {}
func (*webAppSandbox) AppReports(context.Context) ([]agent.AppReport, error)        { return nil, nil }
func (*webAppSandbox) StopAppRuns(context.Context, []agent.AppStop, []string) error { return nil }

func (s *webAppSandbox) AppOutput(_ context.Context, run string) ([]byte, error) {
	if run != s.run {
		return nil, runner.ErrAppNotFound
	}
	return []byte(strings.Repeat("ready\n", 50) + "\x1b[31mError: token " + agenttest.SecretFixtures[0].Secret + "\x1b[0m\n"), nil
}

func (s *webAppSandbox) DialApp(_ context.Context, d runner.AppDial) (*net.TCPConn, error) {
	s.dials.Add(1)
	known := d.Run == s.run && d.Window == "" && d.Task == s.task
	if kind, ok := s.windows[d.Window]; ok { // as the real host: a window's app has no run, a project folder's no task
		known = d.Run == "" && d.Kind == kind && (d.Task == 0) == (kind == agent.WorkspaceProjectFolder)
	}
	if d.Person != 2 || !known || d.Repo != 1 || d.Port != s.port {
		return nil, runner.ErrAppNotFound
	}
	return net.DialTCP("tcp4", nil, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: d.Port})
}

// previewReply is what a test request to a preview got back, its body read and closed.
type previewReply struct {
	StatusCode int
	Header     http.Header
	cookies    []*http.Cookie
}

func (r *previewReply) Cookies() []*http.Cookie { return r.cookies }

// freePorts finds n ports in a row nothing listens on.
func freePorts(t *testing.T, n int) int {
	for range 50 {
		ln, err := net.Listen("tcp", net.JoinHostPort(setting.HTTPAddr, "0"))
		require.NoError(t, err)
		first, free := int(netip.MustParseAddrPort(ln.Addr().String()).Port()), true
		_ = ln.Close()
		for p := first; p < first+n && free; p++ {
			ln, err := net.Listen("tcp", net.JoinHostPort(setting.HTTPAddr, strconv.Itoa(p)))
			if free = err == nil; free {
				_ = ln.Close()
			}
		}
		if free {
			return first
		}
	}
	t.Fatal("no free ports")
	return 0
}

// TestAnorakPreviewProxy serves a task's app to its driver on a preview port and refuses everyone and everything
// else: the pass, the cookie, only the preview's own pages, the app's headers and cookies, a WebSocket, checks that
// end a preview, the switch, a preview domain, and the Preview tab's state, Stop and heartbeat.
func TestAnorakPreviewProxy(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		defer test.MockVariableValue(&setting.AnorakAgents.TerminalRelayURL, u.String())()
		defer test.MockVariableValue(&anorak_runner_router.TerminalControlCheck, 200*time.Millisecond)()
		defer test.MockVariableValue(&runner.TerminalReconnectMax, time.Hour)()
		defer test.MockVariableValue(&anorak_model.PreviewsINI, optional.Some(true))()
		first := freePorts(t, 2)
		defer test.MockVariableValue(&setting.AnorakAgents.PreviewPortFirst, first)()
		defer test.MockVariableValue(&setting.AnorakAgents.PreviewPortLast, first+1)()
		defer test.MockVariableValue(&preview.ClaimRenew, 200*time.Millisecond)()
		defer test.MockVariableValue(&preview.RecheckOpen, 300*time.Millisecond)()
		defer test.MockVariableValue(&preview.CheckCache, time.Duration(0))()

		task := &anorak_model.AgentTask{OwnerID: 2, RepoID: 1, Index: 51, DriverID: 2, Title: "Preview", Phase: agent.PhaseBuild, Status: agent.StatusIdle, WorkspaceMode: agent.WorkspaceWorktree}
		require.NoError(t, db.Insert(ctx, task))
		appPort := previewApp(t)
		people := mappingSandbox{{ID: 2, OSUser: "anorak-user2", UID: 1002}}
		sandbox := &webAppSandbox{mappingSandbox: people, run: uuid.Must(uuid.NewV7()).String(), task: task.Index, port: appPort, windows: map[string]agent.WorkspaceKind{
			strings.Repeat("a", 32): agent.WorkspaceBuild, strings.Repeat("b", 32): agent.WorkspaceProjectFolder,
		}}
		cfg := runPreviewHost(t, u, "laptop", sandbox, people, &syncBuffer{})
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		require.NoError(t, anorak_service.SetRepoAgentHost(ctx, repo, cfg.ID))
		require.Eventually(t, func() bool {
			host, err := anorak_service.RepoAgentHostFor(ctx, repo, 2)
			if err != nil || host == nil || !anorak_service.AgentHostOnline(host) {
				return false
			}
			maps, err := anorak_service.AgentHostMaps(ctx, host, 2)
			return err == nil && maps
		}, 10*time.Second, 20*time.Millisecond)
		require.NoError(t, db.Insert(ctx, &anorak_model.AgentApp{
			ID: sandbox.run, OwnerID: 2, RepoID: 1, TaskID: task.ID, TaskIndex: task.Index, DriverID: 2, HostID: cfg.ID,
			Source: agent.AppSourceAgent, State: agent.AppRunning, Ports: []int{appPort}, StartedUnix: timeutil.TimeStampNow(),
		}))

		const askPath = "/user2/repo1/agents/51/preview"
		appURL, err := url.Parse(setting.AppURL)
		require.NoError(t, err)
		anorakOrigin := appURL.Scheme + "://" + appURL.Host
		driver, reader := loginUser(t, "user2"), loginUser(t, "user4")
		ask := func(t *testing.T, s *TestSession, port, status int) map[string]string {
			req := NewRequestWithValues(t, "POST", askPath, map[string]string{"port": strconv.Itoa(port), "path": "/hello?x=1"})
			return DecodeJSON(t, s.MakeRequest(t, req, status), map[string]string{})
		}
		jar, err := cookiejar.New(nil)
		require.NoError(t, err)
		jar.SetCookies(appURL, []*http.Cookie{driver.GetRawCookie(setting.SessionConfig.CookieName)}) // a browser's jar: TestSession's keeps attributes as cookies
		browser := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		pass := func(t *testing.T, port, status int) map[string]string { // the driver's browser asks
			res, err := browser.PostForm(appURL.String()+strings.TrimPrefix(askPath, "/"), url.Values{"port": {strconv.Itoa(port)}, "path": {"/hello?x=1"}})
			require.NoError(t, err)
			defer res.Body.Close()
			if status != NoExpectedStatus {
				require.Equal(t, status, res.StatusCode)
			}
			got := map[string]string{}
			require.NoError(t, json.NewDecoder(res.Body).Decode(&got))
			return got
		}
		do := func(t *testing.T, c *http.Client, method, target string, header map[string]string) (*previewReply, string) {
			req, err := http.NewRequestWithContext(ctx, method, target, nil)
			require.NoError(t, err)
			for k, v := range header {
				if k == "Host" {
					req.Host = v
				} else {
					req.Header.Set(k, v)
				}
			}
			res, err := c.Do(req)
			require.NoError(t, err)
			defer res.Body.Close()
			b, err := io.ReadAll(res.Body)
			require.NoError(t, err)
			return &previewReply{StatusCode: res.StatusCode, Header: res.Header, cookies: res.Cookies()}, string(b)
		}
		enter := func(t *testing.T) string { // a fresh pass, redeemed: the preview's origin
			passURL := pass(t, appPort, http.StatusOK)["url"]
			res, body := do(t, browser, "GET", passURL, nil)
			require.Equal(t, http.StatusOK, res.StatusCode, body)
			return strings.SplitN(passURL, "/__anorak/", 2)[0]
		}

		t.Run("Pass", func(t *testing.T) {
			assert.Equal(t, preview.CodeNotAllowed, ask(t, reader, appPort, http.StatusForbidden)["error"])
			assert.Equal(t, preview.CodeNotAllowed, ask(t, reader, appPort+1, http.StatusForbidden)["error"], "the same answer whether the app runs or not")
			MakeRequest(t, NewRequestWithValues(t, "POST", askPath, map[string]string{"port": strconv.Itoa(appPort)}), http.StatusSeeOther)
			assert.Equal(t, preview.CodeNoApp, ask(t, driver, appPort+1, http.StatusNotFound)["error"])
			httpPort, _ := strconv.Atoi(setting.HTTPPort)
			assert.Equal(t, preview.CodeNoApp, ask(t, driver, httpPort, http.StatusNotFound)["error"])
			driver.MakeRequest(t, NewRequestWithValues(t, "POST", askPath, map[string]string{"port": strconv.Itoa(appPort), "path": "//evil.example"}), http.StatusBadRequest)

			passURL := pass(t, appPort, http.StatusOK)["url"]
			require.True(t, strings.HasPrefix(passURL, "http://localhost:"+strconv.Itoa(first)) || strings.HasPrefix(passURL, "http://localhost:"+strconv.Itoa(first+1)), passURL)
			res, body := do(t, http.DefaultClient, "GET", passURL, nil)
			assert.Equal(t, http.StatusForbidden, res.StatusCode, "another browser hasn't the pass's cookie")
			assert.Equal(t, preview.CodeNotAllowed, res.Header.Get("X-Anorak-Preview-Error"))
			assert.Contains(t, body, `data-preview-error="not_allowed"`)

			var wins atomic.Int32
			var wg sync.WaitGroup
			for range 4 { // redeemed once, however many ask at the same moment
				wg.Go(func() {
					req, _ := http.NewRequestWithContext(ctx, http.MethodGet, passURL, nil)
					for _, c := range jar.Cookies(appURL) {
						req.AddCookie(c)
					}
					if res, err := http.DefaultClient.Do(req); err == nil {
						if res.StatusCode == http.StatusOK {
							wins.Add(1)
						}
						res.Body.Close()
					}
				})
			}
			wg.Wait()
			assert.EqualValues(t, 1, wins.Load())

			passURL = pass(t, appPort, http.StatusOK)["url"]
			_, err := db.GetEngine(ctx).Table("anorak_agent_preview_pass").Where("redeemed_unix = 0").Update(map[string]any{"expires_unix": time.Now().Unix() - 1})
			require.NoError(t, err)
			res, _ = do(t, browser, "GET", passURL, nil)
			assert.Equal(t, http.StatusForbidden, res.StatusCode, "a pass lasts a minute")

			passURL = pass(t, appPort, http.StatusOK)["url"]
			res, body = do(t, browser, "GET", passURL, nil)
			require.Equal(t, http.StatusOK, res.StatusCode, body)
			assert.Contains(t, body, `location.replace("/hello?x=1")`)
			assert.Equal(t, "no-store", res.Header.Get("Cache-Control"))
			assert.Equal(t, "no-referrer", res.Header.Get("Referrer-Policy"))
			assert.Contains(t, res.Header.Get("Content-Security-Policy"), "frame-ancestors "+anorakOrigin)
			res, _ = do(t, browser, "GET", passURL, nil)
			assert.Equal(t, http.StatusForbidden, res.StatusCode, "a pass is good once")
		})

		origin := enter(t)
		previewPort := strings.TrimPrefix(origin, "http://localhost:")

		t.Run("Proxy", func(t *testing.T) {
			res, body := do(t, browser, "GET", origin+"/hello?x=1", map[string]string{"Authorization": "Basic dXNlcjI6cGFzc3dvcmQ=", "X-Forwarded-For": "10.0.0.1"})
			require.Equal(t, http.StatusOK, res.StatusCode, body)
			var seen map[string]string
			require.NoError(t, json.Unmarshal([]byte(body), &seen))
			assert.Equal(t, "/hello?x=1", seen["path"])
			assert.Equal(t, "localhost:"+strconv.Itoa(appPort), seen["host"])
			assert.Empty(t, seen["cookie"], "neither Anorak's cookies nor the preview's reach the app")
			assert.Empty(t, seen["authorization"])
			assert.Empty(t, seen["xff"])
			assert.Equal(t, "localhost:"+previewPort, seen["xfh"])
			assert.Equal(t, "no-store", res.Header.Get("Cache-Control"))
			assert.Equal(t, "same-origin", res.Header.Get("Referrer-Policy"))
			assert.Equal(t, "frame-ancestors "+anorakOrigin, res.Header.Get("Content-Security-Policy"))
			assert.NotZero(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentApp{ID: sandbox.run}).LookedUnix)

			res, _ = do(t, browser, "POST", origin+"/form", map[string]string{"Origin": origin})
			require.Equal(t, http.StatusOK, res.StatusCode)

			res, _ = do(t, browser, "GET", origin+"/redirect", nil)
			assert.Equal(t, origin+"/landed", res.Header.Get("Location"))

			res, _ = do(t, browser, "GET", origin+"/cookies", nil)
			assert.Equal(t, []string{"app=1; Path=/"}, res.Header.Values("Set-Cookie"))
			assert.Empty(t, res.Header.Get("Clear-Site-Data"))
			assert.Empty(t, res.Header.Get("Strict-Transport-Security"))
			assert.Equal(t, []string{"default-src 'self'", "frame-ancestors " + anorakOrigin}, res.Header.Values("Content-Security-Policy"))

			// a page the browser opens gets the helper, one the app fetches doesn't
			res, body = do(t, browser, "GET", origin+"/page", map[string]string{"Sec-Fetch-Mode": "navigate", "Accept-Encoding": "gzip, br"})
			assert.Regexp(t, `^<!doctype html><script src="/__anorak/helper\.js" data-anorak="`+regexp.QuoteMeta(anorakOrigin)+`" nonce="\w+"></script><title>identity</title>$`, body)
			assert.Equal(t, []string{"default-src 'self' 'unsafe-inline'; script-src-elem 'self' 'unsafe-inline' " + origin + "/__anorak/helper.js", "frame-ancestors " + anorakOrigin}, res.Header.Values("Content-Security-Policy"))
			_, body = do(t, browser, "GET", origin+"/page", map[string]string{"Sec-Fetch-Mode": "cors", "Accept-Encoding": "gzip, br"})
			assert.Equal(t, "<!doctype html><title>gzip, br</title>", body)
		})

		t.Run("OnlyItsOwnPages", func(t *testing.T) {
			for name, h := range map[string]map[string]string{
				"cross-site":     {"Sec-Fetch-Site": "cross-site"},
				"same-site":      {"Sec-Fetch-Site": "same-site"},
				"service worker": {"Service-Worker": "script"},
			} {
				res, _ := do(t, browser, "GET", origin+"/", h)
				assert.Equal(t, http.StatusForbidden, res.StatusCode, name)
			}
			for _, o := range []string{"http://evil.example", "null", anorakOrigin, "http://localhost:" + strconv.Itoa(appPort)} {
				res, _ := do(t, browser, "POST", origin+"/form", map[string]string{"Origin": o})
				assert.Equal(t, http.StatusForbidden, res.StatusCode, o)
			}
			res, _ := do(t, browser, "POST", origin+"/form", nil)
			assert.Equal(t, http.StatusForbidden, res.StatusCode, "no Origin")
			res, _ = do(t, browser, "GET", origin+"/", map[string]string{"Host": "attacker.example:" + previewPort})
			assert.Equal(t, http.StatusMisdirectedRequest, res.StatusCode)
			res, body := do(t, browser, "GET", origin+"/__anorak/helper.js", nil) // Anorak's own answer, never the app's
			if public.AssetFile("web_src/js/preview-helper.ts") == "" {           // no frontend was built
				assert.Equal(t, http.StatusNotFound, res.StatusCode)
			} else {
				assert.Equal(t, "text/javascript; charset=utf-8", res.Header.Get("Content-Type"))
				assert.Contains(t, body, "anorakPreview")
			}
			res, _ = do(t, browser, "GET", origin+"/__anorak/other", nil)
			assert.Equal(t, http.StatusNotFound, res.StatusCode)
			res, _ = do(t, http.DefaultClient, "GET", origin+"/", nil)
			assert.Equal(t, http.StatusForbidden, res.StatusCode, "no cookie")
			var cookie *http.Cookie
			for _, c := range jar.Cookies(appURL) {
				if strings.HasPrefix(c.Name, "anorak_preview_") {
					cookie = c
				}
			}
			require.NotNil(t, cookie)
			res, _ = do(t, http.DefaultClient, "GET", origin+"/", map[string]string{"Cookie": cookie.Name + "=" + cookie.Value + "; " + cookie.Name + "=x"})
			assert.Equal(t, http.StatusForbidden, res.StatusCode, "a cookie planted beside the preview's")

			// a page of the preview's can't act in Anorak, signed in as the driver
			res, _ = do(t, browser, "POST", appURL.String()+"user2/repo1/action/star", map[string]string{"Origin": origin})
			assert.Equal(t, http.StatusForbidden, res.StatusCode)
		})

		wsDial := func(t *testing.T, header http.Header) (*gitea_ws.Conn, error) {
			c, res, err := gitea_ws.Dial(ctx, strings.Replace(origin, "http", "ws", 1)+"/ws", &gitea_ws.DialOptions{HTTPClient: browser, HTTPHeader: header})
			if res != nil && res.Body != nil {
				_ = res.Body.Close()
			}
			return c, err
		}
		echo := func(t *testing.T, c *gitea_ws.Conn) error {
			if err := c.Write(ctx, gitea_ws.MessageText, []byte("reload")); err != nil {
				return err
			}
			rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			_, b, err := c.Read(rctx)
			if err == nil && string(b) != "reload" {
				return fmt.Errorf("echoed %q", b)
			}
			return err
		}

		t.Run("WebSocket", func(t *testing.T) {
			_, err := wsDial(t, nil)
			require.Error(t, err, "an upgrade has to come from the preview's own page")
			_, err = wsDial(t, http.Header{"Origin": {"http://evil.example"}})
			require.Error(t, err)
			c, err := wsDial(t, http.Header{"Origin": {origin}})
			require.NoError(t, err)
			defer c.CloseNow()
			require.NoError(t, echo(t, c))
		})

		t.Run("Ended", func(t *testing.T) {
			c, err := wsDial(t, http.Header{"Origin": {origin}})
			require.NoError(t, err)
			defer c.CloseNow()
			require.NoError(t, echo(t, c))
			restore := test.MockVariableValue(&preview.SessionExists, func(string) (bool, error) { return false, nil }) // signed out
			require.Eventually(t, func() bool { return echo(t, c) != nil }, 5*time.Second, 50*time.Millisecond)
			res, body := do(t, browser, "GET", origin+"/", nil)
			assert.Equal(t, http.StatusGone, res.StatusCode)
			assert.Contains(t, body, `href="/user2/repo1/agents/51"`)
			restore()

			origin = enter(t)
			c, err = wsDial(t, http.Header{"Origin": {origin}})
			require.NoError(t, err)
			defer c.CloseNow()
			_, err = db.GetEngine(ctx).ID(task.ID).Cols("driver_id").Update(&anorak_model.AgentTask{DriverID: 1}) // a takeover
			require.NoError(t, err)
			require.Eventually(t, func() bool { return echo(t, c) != nil }, 5*time.Second, 50*time.Millisecond)
			res, _ = do(t, browser, "GET", origin+"/", nil)
			assert.Equal(t, http.StatusGone, res.StatusCode)
			_, err = db.GetEngine(ctx).ID(task.ID).Cols("driver_id").Update(&anorak_model.AgentTask{DriverID: 2})
			require.NoError(t, err)
		})

		t.Run("Off", func(t *testing.T) {
			origin = enter(t)
			defer test.MockVariableValue(&anorak_model.PreviewsINI, optional.Some(false))()
			driver.MakeRequest(t, NewRequestWithValues(t, "POST", askPath, map[string]string{"port": strconv.Itoa(appPort)}), http.StatusNotFound)
			require.Eventually(t, func() bool {
				res, _ := do(t, browser, "GET", origin+"/", nil)
				return res.StatusCode == http.StatusNotFound
			}, 5*time.Second, 50*time.Millisecond)
		})

		t.Run("Busy", func(t *testing.T) {
			_, err := db.GetEngine(ctx).Where("app_id <> ''").Cols("app_id", "app_port", "claim_process", "claim_expires_unix").Update(&anorak_model.AgentPreviewAddress{})
			require.NoError(t, err)
			var held []net.Listener
			defer func() {
				for _, ln := range held {
					_ = ln.Close()
				}
			}()
			require.Eventually(t, func() bool { // something else holds every port, once this process let its own go
				for p := first; p <= first+1; p++ {
					if ln, err := net.Listen("tcp", net.JoinHostPort(setting.HTTPAddr, strconv.Itoa(p))); err == nil {
						held = append(held, ln)
					}
				}
				return len(held) == 2 && pass(t, appPort, NoExpectedStatus)["error"] == preview.CodeBusy
			}, 5*time.Second, 100*time.Millisecond)
		})

		t.Run("Domain", func(t *testing.T) {
			defer test.MockVariableValue(&setting.AnorakAgents.PreviewDomain, "preview.test")()
			passURL := pass(t, appPort, http.StatusOK)["url"]
			p, err := url.Parse(passURL)
			require.NoError(t, err)
			assert.True(t, strings.HasSuffix(p.Hostname(), ".preview.test"), passURL)
			assert.Equal(t, appURL.Port(), p.Port())
			viaAnorak := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, u.Host)
			}}, CheckRedirect: browser.CheckRedirect}
			res, body := do(t, viaAnorak, "GET", passURL, nil)
			require.Equal(t, http.StatusOK, res.StatusCode, body)
			set := res.Cookies()
			require.Len(t, set, 1)
			assert.True(t, set[0].Secure)
			assert.True(t, set[0].Partitioned)
			assert.Equal(t, http.SameSiteNoneMode, set[0].SameSite)
			origin := p.Scheme + "://" + p.Host
			res, body = do(t, viaAnorak, "GET", origin+"/hello", map[string]string{"Cookie": set[0].Name + "=" + set[0].Value})
			require.Equal(t, http.StatusOK, res.StatusCode, body)
			assert.Contains(t, body, `"host":"localhost:`+strconv.Itoa(appPort)+`"`)
			res, _ = do(t, viaAnorak, "GET", origin+"/user/login", nil)
			assert.Equal(t, http.StatusForbidden, res.StatusCode, "a preview's name never reaches Anorak's pages")
			assert.Equal(t, preview.CodeNotAllowed, res.Header.Get("X-Anorak-Preview-Error"))
		})

		t.Run("Terminal", func(t *testing.T) { // the host knows a terminal's app by its window
			defer test.MockVariableValue(&setting.AnorakAgents.PreviewDomain, "preview.test")() // an address for each
			viaAnorak := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, u.Host)
			}}, CheckRedirect: browser.CheckRedirect}
			index := int64(52)
			for window, kind := range sandbox.windows {
				mode := agent.WorkspaceWorktree
				if kind == agent.WorkspaceProjectFolder {
					mode = agent.WorkspaceProject
				}
				its := &anorak_model.AgentTask{OwnerID: 2, RepoID: 1, Index: index, DriverID: 2, Title: "Terminal", Phase: agent.PhaseBuild, Status: agent.StatusIdle, WorkspaceMode: mode}
				require.NoError(t, db.Insert(ctx, its))
				require.NoError(t, db.Insert(ctx, &anorak_model.AgentApp{
					ID: uuid.Must(uuid.NewV7()).String(), OwnerID: 2, RepoID: 1, TaskID: its.ID, TaskIndex: index, DriverID: 2, HostID: cfg.ID, Kind: kind,
					Source: agent.AppSourceTerminal, Window: window, State: agent.AppRunning, Ports: []int{appPort}, StartedUnix: timeutil.TimeStampNow(),
				}))
				reply := driver.MakeRequest(t, NewRequestWithValues(t, "POST", fmt.Sprintf("/user2/repo1/agents/%d/preview", index), map[string]string{"port": strconv.Itoa(appPort), "path": "/"}), http.StatusOK)
				passURL := DecodeJSON(t, reply, map[string]string{})["url"]
				res, body := do(t, viaAnorak, "GET", passURL, nil)
				require.Equal(t, http.StatusOK, res.StatusCode, body)
				require.Len(t, res.Cookies(), 1)
				p, err := url.Parse(passURL)
				require.NoError(t, err)
				res, body = do(t, viaAnorak, "GET", p.Scheme+"://"+p.Host+"/hello", map[string]string{"Cookie": res.Cookies()[0].Name + "=" + res.Cookies()[0].Value})
				assert.Equal(t, http.StatusOK, res.StatusCode, body)
				assert.Contains(t, body, `"path":"/hello"`, kind)
				index++
			}
		})

		t.Run("StopAndLook", func(t *testing.T) {
			const base = "/user2/repo1/agents/51"
			act := func(t *testing.T, s *TestSession, name, run string, status int) string {
				res := s.MakeRequest(t, NewRequestWithValues(t, "POST", base+"/preview/"+name, map[string]string{"run": run}), status)
				if status == http.StatusNoContent {
					return ""
				}
				return DecodeJSON(t, res, map[string]string{})["error"]
			}
			tab := func(t *testing.T) *preview.TaskPreview { // the task page's state carries it
				p, err := preview.PageState(ctx, nil, repo, task)
				require.NoError(t, err)
				return p
			}
			assert.Equal(t, &preview.TaskPreview{Idle: 120}, tab(t))
			require.NoError(t, anorak_model.SetAgentRepoPreviews(ctx, 1, false))
			assert.Equal(t, &preview.TaskPreview{Off: "repo"}, tab(t))
			act(t, driver, "look", "", http.StatusNotFound)
			require.NoError(t, anorak_model.SetAgentRepoPreviews(ctx, 1, true))
			restore := test.MockVariableValue(&anorak_model.PreviewsINI, optional.Some(false))
			assert.Nil(t, tab(t), "no tab while the instance is off")
			restore()
			old := &anorak_model.AgentRunner{Level: anorak_model.HostLevelInstance, UUID: uuid.NewString(), TokenHash: uuid.NewString()}
			require.NoError(t, db.Insert(ctx, old))
			require.NoError(t, anorak_model.SetAgentRepoHost(ctx, 1, old.ID))
			assert.Equal(t, &preview.TaskPreview{Off: "host"}, tab(t), "a host that doesn't run apps")
			_, err := db.GetEngine(ctx).ID(old.ID).Cols("state").Update(&anorak_model.AgentRunner{State: anorak_model.HostRetiring})
			require.NoError(t, err)
			assert.Equal(t, &preview.TaskPreview{Idle: 120}, tab(t), "no host the driver may use isn't one known not to run apps")
			require.NoError(t, anorak_model.SetAgentRepoHost(ctx, 1, cfg.ID))

			// a fresh run, which this process hasn't noted as looked at yet
			_, err = db.GetEngine(ctx).ID(sandbox.run).Cols("state").Update(&anorak_model.AgentApp{State: agent.AppStopped})
			require.NoError(t, err)
			run := uuid.Must(uuid.NewV7()).String()
			require.NoError(t, db.Insert(ctx, &anorak_model.AgentApp{
				ID: run, OwnerID: 2, RepoID: 1, TaskID: task.ID, TaskIndex: task.Index, DriverID: 2, HostID: cfg.ID,
				Source: agent.AppSourceAgent, State: agent.AppRunning, Ports: []int{appPort}, StartedUnix: timeutil.TimeStampNow(),
			}))
			looked := func() timeutil.TimeStamp {
				return unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentApp{ID: run}).LookedUnix
			}
			assert.Equal(t, preview.CodeNotAllowed, act(t, reader, "look", "", http.StatusForbidden))
			driver.MakeRequest(t, NewRequest(t, "POST", base+"/preview/look").SetHeader("Sec-Fetch-Site", "cross-site"), http.StatusForbidden)
			driver.MakeRequest(t, NewRequest(t, "POST", base+"/preview/stop").SetHeader("Sec-Fetch-Site", "cross-site"), http.StatusForbidden)
			assert.Zero(t, looked())
			refused := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentApp{ID: run})
			assert.Equal(t, agent.AppRunning, refused.State)
			assert.Empty(t, refused.StopReason)
			act(t, driver, "look", "", http.StatusNoContent)
			assert.NotZero(t, looked())

			output := func(t *testing.T, s *TestSession, run, lines string, status int) map[string]string {
				res := s.MakeRequest(t, NewRequest(t, "GET", base+"/preview/output?run="+run+"&lines="+lines), status)
				return DecodeJSON(t, res, map[string]string{})
			}
			got := output(t, driver, sandbox.run, "2", http.StatusOK)["output"] // a run that ended
			assert.True(t, strings.HasPrefix(got, "ready\nError: token "), got)
			agenttest.AssertNoSecrets(t, got)
			assert.Equal(t, 50, strings.Count(output(t, driver, sandbox.run, "", http.StatusOK)["output"], "ready\n"))
			assert.Equal(t, preview.CodeNotAllowed, output(t, reader, sandbox.run, "", http.StatusForbidden)["error"])
			assert.Equal(t, preview.CodeNoApp, output(t, driver, run, "", http.StatusNotFound)["error"], "the host kept none")
			_, err = db.GetEngine(ctx).ID(sandbox.run).Cols("driver_id").Update(&anorak_model.AgentApp{DriverID: 4})
			require.NoError(t, err)
			assert.Equal(t, preview.CodeNoApp, output(t, driver, sandbox.run, "", http.StatusNotFound)["error"], "it ran as the driver before a takeover")

			terminal := uuid.Must(uuid.NewV7()).String()
			require.NoError(t, db.Insert(ctx, &anorak_model.AgentApp{
				ID: terminal, OwnerID: 2, RepoID: 1, TaskID: task.ID, TaskIndex: task.Index, DriverID: 2, HostID: cfg.ID,
				Source: agent.AppSourceTerminal, State: agent.AppRunning, Ports: []int{appPort + 1}, StartedUnix: timeutil.TimeStampNow(),
			}))
			assert.Equal(t, preview.CodeNoApp, act(t, driver, "stop", terminal, http.StatusNotFound), "a terminal's app stops in the terminal")
			assert.Empty(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentApp{ID: terminal}).StopReason)
			assert.Equal(t, preview.CodeNotAllowed, act(t, reader, "stop", run, http.StatusForbidden))
			act(t, driver, "stop", run, http.StatusNoContent)
			row := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentApp{ID: run})
			assert.Equal(t, agent.AppStopping, row.State)
			assert.Equal(t, agent.AppStopDriver, row.StopReason)
			assert.Equal(t, preview.CodeNoApp, act(t, driver, "stop", run, http.StatusNotFound), "stopped once")

			tabOf := func(t *testing.T, id int64) *preview.TaskPreview {
				p, err := preview.PageState(ctx, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: id}), repo, task)
				require.NoError(t, err)
				return p
			}
			_, err = db.GetEngine(ctx).ID(run).Cols("state").Update(&anorak_model.AgentApp{State: agent.AppStopped})
			require.NoError(t, err)
			assert.Equal(t, preview.CodeNoApp, act(t, driver, "reopen", "", http.StatusNotFound), "it runs")
			_, err = db.GetEngine(ctx).ID(terminal).Cols("state", "listens", "stop_reason").Update(&anorak_model.AgentApp{State: agent.AppStopped, Listens: true, StopReason: agent.AppStopIdle})
			require.NoError(t, err)
			assert.Equal(t, &preview.TaskPreview{Idle: 120, Reopen: appPort + 1}, tabOf(t, 2))
			assert.Equal(t, &preview.TaskPreview{Idle: 120}, tabOf(t, 4), "for its driver alone")
			assert.Equal(t, preview.CodeNotAllowed, act(t, reader, "reopen", "", http.StatusForbidden))
			act(t, driver, "reopen", "", http.StatusNoContent)
			live, err := anorak_model.LiveAgentAppOfTask(ctx, task.ID)
			require.NoError(t, err)
			assert.Equal(t, []int{appPort + 1}, live.Ports)

			_, err = db.GetEngine(ctx).Where("host_id = ?", cfg.ID).Delete(new(anorak_model.AgentTerminalControl)) // its host lost its connection
			require.NoError(t, err)
			assert.Equal(t, preview.CodeHostUnreachable, act(t, driver, "look", "", http.StatusServiceUnavailable))
			assert.Equal(t, preview.CodeHostUnreachable, ask(t, driver, appPort+1, http.StatusServiceUnavailable)["error"])
		})
	})
}
