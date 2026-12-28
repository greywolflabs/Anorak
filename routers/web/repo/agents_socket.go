// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	gocontext "context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/session"
	"gitea.dev/modules/setting"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
	"gitea.dev/services/pubsub"
	websocket_service "gitea.dev/services/websocket"

	gitea_ws "github.com/coder/websocket"
)

// agentsSocketMay answers whether the doer may keep a socket of the agents to the repo open, from the doer, the repo and
// the doer's permission as they stand: 0 while they may, or the code and reason to close it with.
type agentsSocketMay func(ctx gocontext.Context, doer *user_model.User, repo *repo_model.Repository, perm access_model.Permission) (gitea_ws.StatusCode, string)

// agentsSocketOptions are how a socket differs: a terminal reads its peer's messages itself, and takes a handshake
// only from the site's own origin.
type agentsSocketOptions struct {
	ownReads   bool
	sameOrigin bool
	repoless   bool // a socket of the doer's own, such as signing in to an engine, whose may gets no repo
	anyAgents  bool // open whether agents are on or not, as voice typing, which has its own switch
}

// agentsSocket is what the agents' sockets share: the session alone authenticates one, a logout or the session's end
// closes it, and every AgentsLiveCheckInterval it checks again, apart from its reads and writes, that the session holds
// and the doer still may, so a lost access closes it within 30 seconds.
type agentsSocket struct {
	conn *gitea_ws.Conn
	// ctx ends once the socket closes, so no write starts after; connCtx is the connection's, which pings and writes
	// take, since cancelling one in progress drops the connection, close frame and all
	ctx, connCtx     gocontext.Context
	stop, cancelRead gocontext.CancelFunc
	closeOnce        sync.Once
	closing, closed  chan struct{}
	repoID, userID   int64
	sessionID        string
	may              agentsSocketMay
	userEvents       <-chan []byte
	cancelUserEvents func()
	sessionLifetime  *time.Timer
	shutdown         <-chan struct{}
	anyAgents        bool
}

// originHost is a URL's host as a browser's Origin names it: lower case, without its scheme's default port
func originHost(u *url.URL) string {
	host := strings.ToLower(u.Host)
	if port := u.Port(); u.Scheme == "https" && port == "443" || u.Scheme == "http" && port == "80" {
		return strings.TrimSuffix(host, ":"+port)
	}
	return host
}

// originPattern is originHost as a coder/websocket origin pattern, which path.Match reads: IPv6 brackets are literal
func originPattern(u *url.URL) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`, `]`, `\]`).Replace(originHost(u))
}

var refusedOriginLoggedAt atomic.Int64

// logRefusedOrigin says why a handshake was refused, which a browser shows only as a dropped connection, at most once a
// minute and naming only the Origin's scheme and host
func logRefusedOrigin(origin *url.URL, err error) {
	now, last := time.Now().Unix(), refusedOriginLoggedAt.Load()
	if now-last < 60 || !refusedOriginLoggedAt.CompareAndSwap(last, now) {
		return
	}
	from := "no origin"
	if err == nil && origin.Host != "" {
		from = origin.Scheme + "://" + origin.Host
	}
	log.Warn("agents socket: refused a handshake from %q, which isn't ROOT_URL %s", from, setting.AppURL)
}

// openAgentsSocket upgrades the request and authenticates the socket by its session. It answers nil when the request
// isn't an upgrade or accepting it fails, and after closing the socket when it can't authenticate it: with
// closeAgentsUnauthenticated, with closeAgentsNotFound or may's code when agents are off or the doer may not, or with
// StatusTryAgainLater when the session or the subscription to its logout fails. The caller defers done.
func openAgentsSocket(ctx *context.Context, may agentsSocketMay, opts agentsSocketOptions) *agentsSocket {
	if ctx.Req.Header.Get("Upgrade") == "" {
		ctx.Resp.Header().Set("Connection", "Upgrade")
		ctx.Resp.Header().Set("Upgrade", "websocket")
		ctx.Resp.WriteHeader(http.StatusUpgradeRequired)
		return nil
	}
	var accept *gitea_ws.AcceptOptions
	if opts.sameOrigin {
		app, err := url.Parse(setting.AppURL)
		origin, oerr := url.Parse(ctx.Req.Header.Get("Origin"))
		if err != nil || oerr != nil || origin.Scheme != app.Scheme || originHost(origin) != originHost(app) {
			logRefusedOrigin(origin, oerr)
			ctx.Resp.WriteHeader(http.StatusForbidden)
			return nil
		}
		accept = &gitea_ws.AcceptOptions{OriginPatterns: []string{originPattern(app)}} // a proxy may hand on another Host
	}
	conn, err := gitea_ws.Accept(ctx.Resp, ctx.Req, accept)
	if err != nil {
		log.Error("agents socket: accept failed: %v", err)
		return nil
	}
	refuse := func(code gitea_ws.StatusCode, reason string) *agentsSocket {
		_ = conn.Close(code, reason)
		_ = conn.CloseNow()
		return nil
	}
	// only a session the doer signed in with, not another method that names them on this request
	if uid, _ := ctx.Session.Get(session.KeyUID).(int64); !ctx.IsSigned || uid != ctx.Doer.ID {
		return refuse(closeAgentsUnauthenticated, "unauthenticated")
	}
	// The session middleware leaves a socket's session to its handler. Releasing it counts the handshake as a use of
	// the session, so the session outlasts the socket, which closes after one session lifetime without use.
	if err := ctx.Session.Release(); err != nil {
		return refuse(gitea_ws.StatusTryAgainLater, "try again")
	}
	if !opts.anyAgents && !anorak_service.AgentsOn(ctx) {
		return refuse(closeAgentsNotFound, "not found")
	}
	var repo *repo_model.Repository
	var perm access_model.Permission
	if !opts.repoless {
		if ctx.Repo == nil || ctx.Repo.Repository == nil {
			return refuse(closeAgentsNotFound, "not found") // a repo's socket on a route that assigned no repo
		}
		repo, perm = ctx.Repo.Repository, ctx.Repo.Permission
	}
	if code, reason := may(ctx, ctx.Doer, repo, perm); code != 0 {
		return refuse(code, reason)
	}
	subCtx, cancelSub := gocontext.WithTimeout(ctx, agentsLiveTimeout)
	userEvents, cancelUserEvents, err := pubsub.DefaultBroker.SubscribeStrict(subCtx, pubsub.UserTopic(ctx.Doer.ID))
	cancelSub()
	if err != nil {
		return refuse(gitea_ws.StatusTryAgainLater, "try again")
	}
	s := &agentsSocket{
		conn: conn, closing: make(chan struct{}), closed: make(chan struct{}),
		userID: ctx.Doer.ID, sessionID: ctx.Session.ID(), may: may,
		userEvents: userEvents, cancelUserEvents: cancelUserEvents,
		sessionLifetime: time.NewTimer(time.Duration(setting.SessionConfig.Maxlifetime) * time.Second),
		shutdown:        graceful.GetManager().ShutdownContext().Done(),
		anyAgents:       opts.anyAgents,
	}
	readCtx, cancelRead := gocontext.WithCancel(ctx.Req.Context()) // cancelling it drops the connection, even mid-close
	s.cancelRead = cancelRead
	s.connCtx = readCtx
	if !opts.ownReads {
		s.connCtx = conn.CloseRead(readCtx)
	}
	s.ctx, s.stop = gocontext.WithCancel(s.connCtx)
	if repo != nil {
		s.repoID = repo.ID
	}
	return s
}

// guard keeps the socket's access checked until it closes: the session's lifetime, a logout, the host's shutdown and
// every AgentsLiveCheckInterval the stores, each closing it with its code. Start it once the socket is ready.
func (s *agentsSocket) guard() {
	go func() {
		ticker := time.NewTicker(AgentsLiveCheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-s.shutdown:
				s.close(gitea_ws.StatusGoingAway, "shutting down")
				return
			case <-s.sessionLifetime.C:
				s.close(closeAgentsResync, "session lifetime") // the reconnect signs in again
				return
			case payload, ok := <-s.userEvents:
				if !ok {
					s.close(closeAgentsResync, "resync") // a logout may be lost: the reconnect signs in again
					return
				}
				if isLogoutOf(payload, s.sessionID) {
					s.close(closeAgentsUnauthenticated, "logged out")
					return
				}
			case <-ticker.C:
				// the check runs apart too, since a session store may not honor the deadline
				checkCtx, cancel := gocontext.WithTimeout(s.ctx, AgentsLiveCheckTimeout)
				result := make(chan agentsSocketVerdict, 1)
				go func() {
					code, reason := agentsSocketCheck(checkCtx, s.repoID, s.userID, s.sessionID, s.anyAgents, s.may)
					result <- agentsSocketVerdict{code, reason}
				}()
				var verdict agentsSocketVerdict
				select {
				case verdict = <-result:
				case <-checkCtx.Done():
					verdict = agentsSocketVerdict{closeAgentsResync, "resync"}
				}
				cancel()
				if verdict.code != 0 && s.ctx.Err() == nil {
					s.close(verdict.code, verdict.reason)
					return
				}
			}
		}
	}()
}

// write sends a text message, unless the socket closed, giving up after agentsLiveTimeout.
func (s *agentsSocket) write(msg []byte) bool {
	writeCtx, cancel := gocontext.WithTimeout(s.ctx, agentsLiveTimeout)
	defer cancel()
	return s.send(writeCtx, gitea_ws.MessageText, msg) == nil
}

// send writes a message unless ctx ended, giving up at ctx's deadline. ctx ending once it started doesn't stop it, since
// that would drop the connection before a close could say why: a blocked one ends as close drops the connection.
func (s *agentsSocket) send(ctx gocontext.Context, typ gitea_ws.MessageType, msg []byte) error {
	if ctx.Err() != nil {
		return gocontext.Cause(ctx)
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return s.conn.Write(s.connCtx, typ, msg)
	}
	writeCtx, cancel := gocontext.WithDeadline(s.connCtx, deadline)
	defer cancel()
	return s.conn.Write(writeCtx, typ, msg)
}

// writeJSON sends v as a text message.
func (s *agentsSocket) writeJSON(v any) bool {
	b, err := json.Marshal(v)
	return err == nil && s.write(b)
}

// ping pings the peer, which answers within agentsLiveTimeout.
func (s *agentsSocket) ping() bool {
	pingCtx, cancel := gocontext.WithTimeout(s.connCtx, agentsLiveTimeout)
	defer cancel()
	return s.conn.Ping(pingCtx) == nil
}

// close stops new writes first, then closes without waiting on the peer, or a blocked write, for long. A second caller
// waits for the first close.
func (s *agentsSocket) close(code gitea_ws.StatusCode, reason string) {
	s.closeOnce.Do(func() {
		close(s.closing)
		s.stop()
		done := make(chan struct{})
		go func() {
			_ = s.conn.Close(code, reason)
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(agentsLiveCloseTimeout):
			s.cancelRead() // CloseNow would wait for the close in progress
			select {
			case <-done:
			case <-time.After(agentsLiveCloseTimeout):
			}
		}
		close(s.closed)
	})
}

// done waits for a close in progress, then lets the socket go.
func (s *agentsSocket) done() {
	select {
	case <-s.closing:
		<-s.closed
	default:
	}
	s.stop()
	s.cancelRead()
	s.cancelUserEvents()
	s.sessionLifetime.Stop()
	_ = s.conn.CloseNow()
}

type agentsSocketVerdict struct {
	code   gitea_ws.StatusCode
	reason string
}

// agentsSocketCheck re-checks a socket from its stores: the session and the account, which close it as signed out,
// then the feature, the repo and the doer's permission on it. It answers the close code and reason, or 0 while all
// hold. An error closes it too, asking the client to reconnect, which signs in again.
func agentsSocketCheck(ctx gocontext.Context, repoID, userID int64, sessionID string, anyAgents bool, may agentsSocketMay) (gitea_ws.StatusCode, string) {
	exists, err := AgentsLiveSessionExists(sessionID)
	if err != nil {
		return closeAgentsResync, "resync"
	}
	if !exists {
		return closeAgentsUnauthenticated, "signed out"
	}
	user, err := user_model.GetUserByID(ctx, userID)
	if user_model.IsErrUserNotExist(err) || err == nil && (!user.IsActive || user.ProhibitLogin) {
		return closeAgentsUnauthenticated, "signed out"
	}
	if err != nil {
		return closeAgentsResync, "resync"
	}
	if !anyAgents {
		if on, err := anorak_model.AgentsOnErr(ctx); err != nil {
			return closeAgentsResync, "resync"
		} else if !on {
			return closeAgentsNotFound, "not found"
		}
	}

	if repoID == 0 {
		return may(ctx, user, nil, access_model.Permission{})
	}
	repo, err := repo_model.GetRepositoryByID(ctx, repoID)
	if repo_model.IsErrRepoNotExist(err) {
		return closeAgentsNotFound, "not found"
	}
	if err != nil {
		return closeAgentsResync, "resync"
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, user)
	if err != nil {
		return closeAgentsResync, "resync"
	}
	return may(ctx, user, repo, perm)
}

func isLogoutOf(payload []byte, sessionID string) bool {
	return websocket_service.IsLogoutFor(payload, sessionID)
}
