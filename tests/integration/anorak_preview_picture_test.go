// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	anorak_runner_router "gitea.dev/routers/api/anorak/runner"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/preview"
	"gitea.dev/services/pubsub"

	gitea_ws "github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pictureSandbox is a webAppSandbox whose host shows pictures: a tab is the app's page at a path, a click anywhere
// goes to /next, and every change sends a new frame and where it is.
type pictureSandbox struct {
	webAppSandbox
	mu     sync.Mutex
	tabs   map[string]*fakeTab
	closes chan string // the pictures the server closed
}

type fakeTab struct {
	port int
	mu   sync.Mutex
	path string
	seq  uint32
	done chan struct{}
	why  string
}

func (*pictureSandbox) PreviewBrowserReport() *agent.PreviewBrowserReport {
	return &agent.PreviewBrowserReport{State: agent.PreviewBrowserReady, Version: "159.0.8154.112"}
}
func (*pictureSandbox) CheckPreviewBrowsers(context.Context)                     {}
func (*pictureSandbox) StartPictures(context.Context, string, func(_, _ string)) {}
func (*pictureSandbox) StopPictures()                                            {}

func (s *pictureSandbox) OpenPicture(_ context.Context, o runner.PictureOpen) (runner.PictureViewing, error) {
	d := o.App
	if d.Person != 2 || d.Run != s.run || d.Repo != 1 || d.Task != s.task || d.Port != s.port {
		return nil, runner.ErrAppNotFound
	}
	s.mu.Lock()
	tab := s.tabs[o.Pic]
	if tab == nil {
		tab = &fakeTab{port: d.Port, path: o.Path, done: make(chan struct{})}
		s.tabs[o.Pic] = tab
	}
	s.mu.Unlock()
	if tab.port != d.Port {
		return nil, runner.ErrNotTheApp
	}
	v := &fakeViewing{tab: tab, out: make(chan agent.PictureMsg, 16), closed: make(chan struct{})}
	v.show()
	return v, nil
}

func (s *pictureSandbox) ClosePicture(pic, code string) {
	s.mu.Lock()
	tab := s.tabs[pic]
	delete(s.tabs, pic)
	s.mu.Unlock()
	if tab != nil {
		tab.why = code
		close(tab.done)
		s.closes <- pic
	}
}

// The fake host's one download and file picker, and what it took for the picker.
var (
	fakeDownload = strings.Repeat("d", 32)
	fakeChooser  = strings.Repeat("c", 32)
	fakeUpload   = strings.Repeat("e", 32)
)

func (s *pictureSandbox) PictureDownload(pic string, person int64, file string) (io.ReadCloser, string, int64, error) {
	s.mu.Lock()
	open := s.tabs[pic] != nil
	s.mu.Unlock()
	if !open || person != 2 || file != fakeDownload {
		return nil, "", 0, runner.ErrPictureNoFile
	}
	return io.NopCloser(strings.NewReader("a,b\n")), "users.csv", 4, nil
}

func (s *pictureSandbox) PictureUpload(pic string, person int64, chooser, name string, size int64, r io.Reader) (string, error) {
	s.mu.Lock()
	open := s.tabs[pic] != nil
	s.mu.Unlock()
	if !open || person != 2 || chooser != fakeChooser {
		return "", runner.ErrPictureNoChooser
	}
	b, err := io.ReadAll(io.LimitReader(r, size))
	if err != nil || int64(len(b)) != size || name+":"+string(b) != "a.txt:abc" {
		return "", errors.New("not the file sent")
	}
	return fakeUpload, nil
}

type fakeViewing struct {
	tab       *fakeTab
	out       chan agent.PictureMsg
	closed    chan struct{}
	closeOnce sync.Once
}

// show sends a new frame of the tab and where it is.
func (v *fakeViewing) show() {
	v.tab.mu.Lock()
	v.tab.seq++
	img := agent.PictureImage{Kind: agent.PictureKindFrame, Seq: v.tab.seq, Width: 800, Height: 600, Data: []byte{0xff, 0xd8, 0xff, 0xe0}}
	at, _ := json.Marshal(agent.PictureMessage{T: agent.PictureMsgAt, Path: v.tab.path, Title: "at " + v.tab.path})
	v.tab.mu.Unlock()
	v.out <- agent.PictureMsg{Data: img.Encode()}
	v.out <- agent.PictureMsg{Text: true, Data: at}
}

func (v *fakeViewing) ReadMsg(ctx context.Context) (agent.PictureMsg, error) {
	select {
	case m := <-v.out:
		return m, nil
	case <-v.tab.done:
		return agent.PictureMsg{}, &agent.PictureEndError{Reason: v.tab.why}
	case <-v.closed:
		return agent.PictureMsg{}, agent.ErrPictureLeft
	case <-ctx.Done():
		return agent.PictureMsg{}, ctx.Err()
	}
}

func (v *fakeViewing) WriteMsg(_ context.Context, m agent.PictureMsg) error {
	var pm agent.PictureMessage
	if err := json.Unmarshal(m.Data, &pm); err != nil {
		return err
	}
	switch {
	case pm.T == agent.PictureMsgPointer && pm.A == "down":
		v.tab.mu.Lock()
		v.tab.path = "/next"
		v.tab.mu.Unlock()
		v.show()
	case pm.T == agent.PictureMsgGo:
		v.tab.mu.Lock()
		v.tab.path = pm.Path
		v.tab.mu.Unlock()
		v.show()
	}
	return nil
}

func (v *fakeViewing) Close() { v.closeOnce.Do(func() { close(v.closed) }) }

// TestAnorakPreviewPicture streams a picture of a task's app to its driver's panel, through the process holding the
// host's control socket and through the internal routes as another process would, and refuses or closes it for
// everyone and everything else: another person, a used, old or other session's ticket, another origin, Preview
// switched off, a stopped app, a takeover, a sign-out and a person's cap.
func TestAnorakPreviewPicture(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		defer test.MockVariableValue(&setting.AnorakAgents.TerminalRelayURL, u.String())()
		defer test.MockVariableValue(&anorak_runner_router.TerminalControlCheck, 200*time.Millisecond)()
		defer test.MockVariableValue(&runner.TerminalReconnectMax, time.Hour)()
		defer test.MockVariableValue(&anorak_model.PreviewsINI, optional.Some(true))()
		defer test.MockVariableValue(&preview.CheckCache, time.Duration(0))()
		defer test.MockVariableValue(&preview.RecheckOpen, time.Minute)() // what closes a picture here closes it at once

		task := &anorak_model.AgentTask{OwnerID: 2, RepoID: 1, Index: 52, DriverID: 2, Title: "Picture", Phase: agent.PhaseBuild, Status: agent.StatusIdle, WorkspaceMode: agent.WorkspaceWorktree}
		require.NoError(t, db.Insert(ctx, task))
		appPort := previewApp(t)
		people := mappingSandbox{{ID: 2, OSUser: "anorak-user2", UID: 1002}}
		sandbox := &pictureSandbox{
			webAppSandbox: webAppSandbox{mappingSandbox: people, run: uuid.Must(uuid.NewV7()).String(), task: task.Index, port: appPort},
			tabs:          map[string]*fakeTab{}, closes: make(chan string, 16),
		}
		cfg := runPreviewHost(t, u, "laptop", sandbox, people, &syncBuffer{})
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		require.NoError(t, anorak_service.SetRepoAgentHost(ctx, repo, cfg.ID))
		require.Eventually(t, func() bool {
			host, err := anorak_service.RepoAgentHostFor(ctx, repo, 2)
			if err != nil || host == nil || !anorak_service.AgentHostOnline(host) || !anorak_service.PreviewBrowserReady(host) {
				return false
			}
			maps, err := anorak_service.AgentHostMaps(ctx, host, 2)
			return err == nil && maps
		}, 10*time.Second, 20*time.Millisecond)
		app := &anorak_model.AgentApp{
			ID: sandbox.run, OwnerID: 2, RepoID: 1, TaskID: task.ID, TaskIndex: task.Index, DriverID: 2, HostID: cfg.ID,
			Source: agent.AppSourceAgent, State: agent.AppRunning, Ports: []int{appPort}, StartedUnix: timeutil.TimeStampNow(),
		}
		require.NoError(t, db.Insert(ctx, app))

		const base = "/user2/repo1/agents/52/preview"
		appURL, err := url.Parse(setting.AppURL)
		require.NoError(t, err)
		anorakOrigin := appURL.Scheme + "://" + appURL.Host
		driver, reader := loginUser(t, "user2"), loginUser(t, "user4")

		ticket := func(t *testing.T, s *TestSession, values map[string]string, status int) map[string]string {
			form := map[string]string{"port": strconv.Itoa(appPort), "width": "800", "height": "600", "ratio": "1", "path": "/start"}
			maps.Copy(form, values)
			res := s.MakeRequest(t, NewRequestWithValues(t, "POST", base+"/ticket", form), status)
			assert.Equal(t, "no-store", res.Header().Get("Cache-Control"))
			got := map[string]any{}
			DecodeJSON(t, res, &got)
			out := map[string]string{}
			for k, v := range got {
				if s, ok := v.(string); ok {
					out[k] = s
				}
			}
			return out
		}
		dial := func(t *testing.T, s *TestSession, tk, origin string) (*gitea_ws.Conn, int, error) {
			header := http.Header{}
			if origin != "" {
				header.Set("Origin", origin)
			}
			c := s.GetRawCookie(setting.SessionConfig.CookieName)
			header.Set("Cookie", c.Name+"="+c.Value)
			conn, res, err := gitea_ws.Dial(ctx, fmt.Sprintf("ws://%s%s/picture?ticket=%s", u.Host, base, url.QueryEscape(tk)), &gitea_ws.DialOptions{HTTPHeader: header})
			status := 0
			if res != nil {
				status = res.StatusCode
				if res.Body != nil {
					_ = res.Body.Close()
				}
			}
			if conn != nil {
				t.Cleanup(func() { _ = conn.CloseNow() })
			}
			return conn, status, err
		}
		open := func(t *testing.T, s *TestSession, tk string) *gitea_ws.Conn {
			c, _, err := dial(t, s, tk, anorakOrigin)
			require.NoError(t, err)
			return c
		}
		// read is the panel's next message: an image, or a text message
		read := func(t *testing.T, c *gitea_ws.Conn) (*agent.PictureImage, *agent.PictureMessage, error) {
			rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			typ, b, err := c.Read(rctx)
			if err != nil {
				return nil, nil, err
			}
			if typ == gitea_ws.MessageBinary {
				img, err := agent.DecodePictureImage(b)
				require.NoError(t, err)
				return img, nil, nil
			}
			m, err := agent.ParsePictureMessage(b, false)
			require.NoError(t, err)
			return nil, m, nil
		}
		// until reads until a frame past after and where it is at path have both come, answering that frame
		until := func(t *testing.T, c *gitea_ws.Conn, after uint32, path string) uint32 {
			var seq uint32
			at := false
			for seq == 0 || !at {
				img, m, err := read(t, c)
				require.NoError(t, err)
				switch {
				case img != nil && img.Seq > after:
					assert.Equal(t, agent.PictureKindFrame, img.Kind)
					assert.Equal(t, 800, img.Width)
					seq = img.Seq
				case m != nil && m.T == agent.PictureMsgAt && m.Path == path:
					assert.Equal(t, "at "+path, m.Title)
					at = true
				}
			}
			sendPicture(t, c, agent.PictureMessage{T: agent.PictureMsgAck, Seq: seq})
			return seq
		}
		closedWith := func(t *testing.T, c *gitea_ws.Conn) (gitea_ws.StatusCode, string) {
			rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			for {
				if _, _, err := c.Read(rctx); err != nil {
					if ce, ok := errors.AsType[gitea_ws.CloseError](err); ok {
						return ce.Code, ce.Reason
					}
					return gitea_ws.CloseStatus(err), err.Error()
				}
			}
		}
		click := agent.PictureMessage{T: agent.PictureMsgPointer, A: "down", X: 10, Y: 10, Button: "left", Buttons: 1, Clicks: 1}

		for _, viaInternal := range []bool{false, true} {
			t.Run(fmt.Sprintf("Stream/ViaInternal=%v", viaInternal), func(t *testing.T) {
				defer test.MockVariableValue(&anorak_service.PictureRelayViaInternal, viaInternal)()
				tk := ticket(t, driver, nil, http.StatusOK)
				require.Len(t, tk["pic"], 64)
				c := open(t, driver, tk["ticket"])
				seq := until(t, c, 0, "/start")
				sendPicture(t, c, click) // the app changes: a new frame, and a new address
				seq = until(t, c, seq, "/next")

				// leaving keeps the tab, which the next ticket for the picture shows again
				require.NoError(t, c.Close(gitea_ws.StatusNormalClosure, ""))
				again := ticket(t, driver, map[string]string{"pic": tk["pic"]}, http.StatusOK)
				assert.Equal(t, tk["pic"], again["pic"])
				c = open(t, driver, again["ticket"])
				until(t, c, seq, "/next")
				sendPicture(t, c, agent.PictureMessage{T: agent.PictureMsgGo, Path: "/third"})
				seq = until(t, c, seq, "/third")

				// one panel a picture: another one for it takes over, and the first closes as if it left
				other := open(t, driver, ticket(t, driver, map[string]string{"pic": tk["pic"]}, http.StatusOK)["ticket"])
				until(t, other, seq, "/third")
				code, reason := closedWith(t, c)
				assert.Equal(t, gitea_ws.StatusNormalClosure, code, reason)
				assert.Empty(t, sandbox.closes)
				require.NoError(t, other.Close(gitea_ws.StatusNormalClosure, ""))
			})
		}

		t.Run("Refused", func(t *testing.T) {
			assert.Equal(t, preview.CodeNotAllowed, ticket(t, reader, nil, NoExpectedStatus)["error"])
			assert.Equal(t, "bad_view", ticket(t, driver, map[string]string{"width": "0"}, http.StatusBadRequest)["error"])
			assert.Equal(t, "bad_path", ticket(t, driver, map[string]string{"path": "//evil.example"}, http.StatusBadRequest)["error"])
			assert.Equal(t, preview.CodeNoApp, ticket(t, driver, map[string]string{"port": strconv.Itoa(appPort + 1)}, http.StatusNotFound)["error"])

			tk := ticket(t, driver, nil, http.StatusOK)["ticket"]
			for name, origin := range map[string]string{"another origin": "http://evil.example", "no origin": ""} {
				_, status, err := dial(t, driver, tk, origin)
				require.Error(t, err, name)
				assert.Equal(t, http.StatusForbidden, status, name)
			}
			for name, s := range map[string]*TestSession{"another person": reader, "the driver's other session": loginUser(t, "user2")} {
				code, reason := closedWith(t, open(t, s, tk))
				assert.Equal(t, agent.PictureCloseCode, code, name)
				assert.Equal(t, preview.CodeNotAllowed, reason, name)
			}

			tk = ticket(t, driver, nil, http.StatusOK)["ticket"]
			c := open(t, driver, tk)
			until(t, c, 0, "/start")
			code, reason := closedWith(t, open(t, driver, tk))
			assert.Equal(t, agent.PictureCloseCode, code, "a ticket is good once")
			assert.Equal(t, preview.CodeNotAllowed, reason)
			require.NoError(t, c.Close(gitea_ws.StatusNormalClosure, ""))

			tk = ticket(t, driver, nil, http.StatusOK)["ticket"]
			_, err := db.GetEngine(ctx).Table("anorak_agent_preview_pass").Where("redeemed_unix = 0").Update(map[string]any{"expires_unix": time.Now().Unix() - 1})
			require.NoError(t, err)
			code, reason = closedWith(t, open(t, driver, tk))
			assert.Equal(t, agent.PictureCloseCode, code, "a ticket lasts a minute")
			assert.Equal(t, preview.CodeNotAllowed, reason)

			now := timeutil.TimeStampNow()
			for i := range agent.MaxPicturesPerPerson {
				require.NoError(t, db.Insert(ctx, &anorak_model.AgentPreviewPass{
					ID: fmt.Sprintf("held%d", i), AppID: app.ID, AppPort: appPort, UserID: 2, SessionID: "s", Path: "/", CreatedUnix: now,
					ExpiresUnix: now + 60, RedeemedUnix: now, PassFor: anorak_model.PassForPicture, Pic: strings.Repeat(strconv.Itoa(i), 64),
				}))
			}
			assert.Equal(t, preview.CodeBusy, ticket(t, driver, nil, NoExpectedStatus)["error"], "four pictures a person")
			_, err = db.GetEngine(ctx).Where("id LIKE 'held%'").Delete(new(anorak_model.AgentPreviewPass))
			require.NoError(t, err)
		})

		// opened is an open picture's socket, past its first frame, and its picture
		opened := func(t *testing.T, s *TestSession) (*gitea_ws.Conn, string) {
			tk := ticket(t, s, nil, http.StatusOK)
			c := open(t, s, tk["ticket"])
			until(t, c, 0, "/start")
			return c, tk["pic"]
		}
		hostClosed := func(t *testing.T, pic string) {
			select {
			case got := <-sandbox.closes:
				assert.Equal(t, pic, got)
			case <-time.After(5 * time.Second):
				t.Fatal("the host didn't close the picture")
			}
		}
		event := func(kind agent.Kind) {
			b, err := json.Marshal(map[string]any{"kind": kind})
			require.NoError(t, err)
			pubsub.DefaultBroker.Publish(anorak_service.AgentTaskTopic(1, task.Index), b)
		}

		for _, viaInternal := range []bool{false, true} {
			t.Run(fmt.Sprintf("Files/ViaInternal=%v", viaInternal), func(t *testing.T) {
				defer test.MockVariableValue(&anorak_service.PreviewRelayViaInternal, viaInternal)()
				c, pic := opened(t, driver)
				files := base + "/picture/" + pic
				download := files + "/download/" + fakeDownload
				res := driver.MakeRequest(t, NewRequest(t, "GET", download), http.StatusOK)
				assert.Equal(t, "a,b\n", res.Body.String())
				assert.Equal(t, "attachment; filename*=UTF-8''users.csv", res.Header().Get("Content-Disposition"))
				assert.Equal(t, "application/octet-stream", res.Header().Get("Content-Type"))
				assert.Equal(t, "no-store", res.Header().Get("Cache-Control"))
				assert.Equal(t, "nosniff", res.Header().Get("X-Content-Type-Options"))
				assert.Equal(t, "sandbox; default-src 'none'", res.Header().Get("Content-Security-Policy"))
				// another site's request: signed out by Anorak's origin gate, and refused here when it is a link followed
				req := NewRequest(t, "GET", download)
				req.Header.Set("Sec-Fetch-Site", "cross-site")
				assert.NotEqual(t, http.StatusOK, driver.MakeRequest(t, req, NoExpectedStatus).Code)
				req = NewRequest(t, "GET", download)
				req.Header.Set("Sec-Fetch-Site", "cross-site")
				req.Header.Set("Sec-Fetch-Mode", "navigate")
				req.Header.Set("Sec-Fetch-Dest", "document")
				driver.MakeRequest(t, req, http.StatusForbidden)
				driver.MakeRequest(t, NewRequest(t, "GET", files+"/download/"+fakeChooser), http.StatusNotFound)

				upload := func(s *TestSession, chooser, body string, status int) map[string]string {
					req := NewRequestWithBody(t, "POST", files+"/upload?chooser="+chooser+"&name=a.txt", strings.NewReader(body))
					got := map[string]string{}
					DecodeJSON(t, s.MakeRequest(t, req, status), &got)
					return got
				}
				assert.Equal(t, fakeUpload, upload(driver, fakeChooser, "abc", http.StatusOK)["id"])
				assert.Equal(t, "no_chooser", upload(driver, fakeDownload, "abc", http.StatusConflict)["error"])
				req = NewRequestWithBody(t, "POST", files+"/upload?chooser="+fakeChooser+"&name=a.txt", strings.NewReader("abc"))
				req.ContentLength = agent.MaxPictureFile + 1
				driver.MakeRequest(t, req, http.StatusRequestEntityTooLarge)

				// only the picture's person, in the session its socket is open in, while it is
				for name, s := range map[string]*TestSession{"another person": reader, "the driver's other session": loginUser(t, "user2")} {
					assert.NotEqual(t, http.StatusOK, s.MakeRequest(t, NewRequest(t, "GET", download), NoExpectedStatus).Code, name)
					assert.Empty(t, upload(s, fakeChooser, "abc", NoExpectedStatus)["id"], name)
				}
				require.NoError(t, c.Close(gitea_ws.StatusNormalClosure, ""))
				require.Eventually(t, func() bool {
					return driver.MakeRequest(t, NewRequest(t, "GET", download), NoExpectedStatus).Code == preview.CodeStatus(preview.CodeEnded)
				}, 5*time.Second, 20*time.Millisecond)
			})
		}

		t.Run("Takeover", func(t *testing.T) {
			c, pic := opened(t, driver)
			_, err := db.GetEngine(ctx).ID(task.ID).Cols("driver_id").Update(&anorak_model.AgentTask{DriverID: 1})
			require.NoError(t, err)
			defer func() {
				_, err := db.GetEngine(ctx).ID(task.ID).Cols("driver_id").Update(&anorak_model.AgentTask{DriverID: 2})
				require.NoError(t, err)
			}()
			event(agent.KindTaskTakeover)
			code, reason := closedWith(t, c)
			assert.Equal(t, agent.PictureCloseCode, code)
			assert.Equal(t, preview.CodeNotAllowed, reason)
			hostClosed(t, pic)
		})

		t.Run("AppStopped", func(t *testing.T) {
			c, pic := opened(t, driver)
			_, err := db.GetEngine(ctx).ID(app.ID).Cols("state").Update(&anorak_model.AgentApp{State: agent.AppStopped})
			require.NoError(t, err)
			defer func() {
				_, err := db.GetEngine(ctx).ID(app.ID).Cols("state").Update(&anorak_model.AgentApp{State: agent.AppRunning})
				require.NoError(t, err)
			}()
			event(agent.KindPreviewStopped)
			code, reason := closedWith(t, c)
			assert.Equal(t, agent.PictureCloseCode, code)
			assert.Equal(t, preview.CodeEnded, reason)
			hostClosed(t, pic)
			assert.Equal(t, preview.CodeNoApp, ticket(t, driver, nil, http.StatusNotFound)["error"])
		})

		t.Run("PreviewOff", func(t *testing.T) {
			c, pic := opened(t, driver)
			restore := test.MockVariableValue(&anorak_model.PreviewsINI, optional.Some(false))
			defer restore()
			anorak_service.PublishPreviewSwitch()
			code, reason := closedWith(t, c)
			assert.Equal(t, agent.PictureCloseCode, code)
			assert.Equal(t, preview.CodeEnded, reason)
			hostClosed(t, pic)
			driver.MakeRequest(t, NewRequestWithValues(t, "POST", base+"/ticket", map[string]string{"port": strconv.Itoa(appPort), "width": "800", "height": "600"}), http.StatusNotFound)
		})

		t.Run("SignOut", func(t *testing.T) {
			s := loginUser(t, "user2")
			c, _ := opened(t, s)
			s.MakeRequest(t, NewRequest(t, "GET", "/user/logout"), http.StatusSeeOther)
			code, _ := closedWith(t, c)
			assert.Equal(t, gitea_ws.StatusCode(3000), code)
		})
	})
}

func sendPicture(t *testing.T, c *gitea_ws.Conn, m agent.PictureMessage) {
	t.Helper()
	b, err := json.Marshal(m)
	require.NoError(t, err)
	require.NoError(t, c.Write(t.Context(), gitea_ws.MessageText, b))
}
