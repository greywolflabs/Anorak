// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package mcpfake is an MCP server that signs people in with OAuth, and its authorization server, for tests.
package mcpfake

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"gitea.dev/modules/json"
)

// Server is the fake, over TLS on loopback. Change its fields through Set.
type Server struct {
	*httptest.Server
	IssuerPath        string // the issuer's path, "" for the origin
	ChallengeMetadata bool   // the 401 names resource_metadata
	PathMetadata      bool   // resource metadata at the MCP endpoint's path
	RootMetadata      bool   // resource metadata at the root, for the origin
	Resource          string // the resource metadata's resource, the MCP endpoint when ""
	Registration      bool   // offers RFC 7591 registration
	Revocation        bool   // offers RFC 7009 revocation
	IssParam          bool   // sends iss back (RFC 9207)
	ClientSecret      string // a client must authenticate with this, when set
	AuthorizeURL      string // the authorization endpoint it names, its own when ""
	FailRefresh       bool   // refreshes get invalid_grant
	ExpiresIn         int
	MCP               http.Handler // serves /mcp to a valid token, when set; else every call answers an empty result

	mu      sync.Mutex
	stats   Stats
	grants  map[string]grant
	refresh map[string]bool
	access  map[string]bool
	issued  int
}

// Stats counts what the fake was asked.
type Stats struct {
	Registrations, TokenCalls, Refreshes int
	Revoked                              []string
	AccessTokens                         []string // every access token it gave, in order
}

func (s *Server) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.stats
	st.Revoked = append([]string{}, s.stats.Revoked...)
	st.AccessTokens = append([]string{}, s.stats.AccessTokens...)
	return st
}

type grant struct{ clientID, redirect, challenge, resource string }

// New starts a fake that registers clients, revokes, sends iss and names its resource metadata in its 401.
func New(t testing.TB) *Server {
	s := NewUnstarted()
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

// NewUnstarted is New's fake before it starts: set its TLS certificate, then StartTLS and Close it.
func NewUnstarted() *Server {
	s := &Server{
		ChallengeMetadata: true, PathMetadata: true, Registration: true, Revocation: true, IssParam: true, ExpiresIn: 3600,
		grants: map[string]grant{}, refresh: map[string]bool{}, access: map[string]bool{},
	}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	return s
}

// Set changes the fake's fields while no request reads them.
func (s *Server) Set(f func(s *Server)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(s)
}

// MCPURL is the MCP endpoint.
func (s *Server) MCPURL() string { return s.URL + "/mcp" }

// Issuer is the authorization server's issuer.
func (s *Server) Issuer() string { return s.URL + s.IssuerPath }

// TLSConfig trusts the fake's certificate, which every httptest TLS server shares.
func (s *Server) TLSConfig() *tls.Config {
	tr, _ := s.Client().Transport.(*http.Transport)
	return &tls.Config{RootCAs: tr.TLSClientConfig.RootCAs}
}

// Approve plays the provider's sign-in page for an authorization URL: it answers the callback query the browser
// would bring back.
func (s *Server) Approve(authorizeURL string) url.Values {
	u, _ := url.Parse(authorizeURL)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.approve(u.Query())
}

func (s *Server) approve(q url.Values) url.Values {
	s.issued++
	code := fmt.Sprintf("code-%d", s.issued)
	s.grants[code] = grant{q.Get("client_id"), q.Get("redirect_uri"), q.Get("code_challenge"), q.Get("resource")}
	back := url.Values{"code": {code}, "state": {q.Get("state")}}
	if s.IssParam {
		back.Set("iss", s.Issuer())
	}
	return back
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// DropAccess makes the server refuse every access token it gave so far, as a provider that revoked them; their
// refresh tokens still work.
func (s *Server) DropAccess() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.access)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && r.URL.Path == "/mcp" && s.access[tok] && s.MCP != nil {
		h := s.MCP
		s.mu.Unlock() // its tools may take a while
		h.ServeHTTP(w, r)
		return
	}
	defer s.mu.Unlock()
	switch {
	case r.URL.Path == "/mcp":
		if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && s.access[tok] {
			writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{}})
			return
		}
		challenge := `Bearer scope="read"`
		if s.ChallengeMetadata {
			challenge += `, resource_metadata="` + s.URL + `/.well-known/oauth-protected-resource/mcp"`
		}
		w.Header().Set("WWW-Authenticate", challenge)
		w.WriteHeader(http.StatusUnauthorized)
	case r.URL.Path == "/.well-known/oauth-protected-resource/mcp" && s.PathMetadata,
		r.URL.Path == "/.well-known/oauth-protected-resource" && s.RootMetadata:
		resource := s.Resource
		if resource == "" {
			resource = s.MCPURL()
			if !s.PathMetadata {
				resource = s.URL + "/"
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"resource": resource, "authorization_servers": []string{s.Issuer()}, "scopes_supported": []string{"read", "write"}})
	case r.URL.Path == "/.well-known/oauth-authorization-server"+s.IssuerPath:
		meta := map[string]any{
			"issuer": s.Issuer(), "authorization_endpoint": s.URL + "/authorize", "token_endpoint": s.URL + "/token",
			"code_challenge_methods_supported": []string{"S256"}, "response_types_supported": []string{"code"},
			"scopes_supported": []string{"read", "write", "offline_access"}, "authorization_response_iss_parameter_supported": s.IssParam,
		}
		if s.AuthorizeURL != "" {
			meta["authorization_endpoint"] = s.AuthorizeURL
		}
		if s.Registration {
			meta["registration_endpoint"] = s.URL + "/register"
		}
		if s.Revocation {
			meta["revocation_endpoint"] = s.URL + "/revoke"
		}
		writeJSON(w, http.StatusOK, meta)
	case r.URL.Path == "/authorize": // signs in whoever asks, as Approve does
		back, err := url.Parse(r.URL.Query().Get("redirect_uri"))
		if err != nil || back.Scheme == "" {
			http.Error(w, "no redirect_uri", http.StatusBadRequest)
			return
		}
		back.RawQuery = s.approve(r.URL.Query()).Encode()
		http.Redirect(w, r, back.String(), http.StatusFound)
	case r.URL.Path == "/register" && r.Method == http.MethodPost && s.Registration:
		s.stats.Registrations++
		writeJSON(w, http.StatusCreated, map[string]any{"client_id": fmt.Sprintf("dcr-%d", s.stats.Registrations), "redirect_uris": []string{}})
	case r.URL.Path == "/token" && r.Method == http.MethodPost:
		s.stats.TokenCalls++
		s.token(w, r)
	case r.URL.Path == "/revoke" && r.Method == http.MethodPost && s.Revocation:
		_ = r.ParseForm()
		s.stats.Revoked = append(s.stats.Revoked, r.PostForm.Get("token"))
		w.WriteHeader(http.StatusOK)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
		return
	}
	f := r.PostForm
	clientID, secret, basic := r.BasicAuth()
	if basic {
		clientID, _ = url.QueryUnescape(clientID)
		secret, _ = url.QueryUnescape(secret)
	} else {
		clientID, secret = f.Get("client_id"), f.Get("client_secret")
	}
	if s.ClientSecret != "" && secret != s.ClientSecret {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_client"})
		return
	}
	switch f.Get("grant_type") {
	case "authorization_code":
		g, ok := s.grants[f.Get("code")]
		delete(s.grants, f.Get("code"))
		sum := sha256.Sum256([]byte(f.Get("code_verifier")))
		if !ok || g.clientID != clientID || g.redirect != f.Get("redirect_uri") || g.resource != f.Get("resource") ||
			base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant", "error_description": "code " + f.Get("code") + " doesn't match"})
			return
		}
	case "refresh_token":
		s.stats.Refreshes++
		if s.FailRefresh || !s.refresh[f.Get("refresh_token")] {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant", "error_description": "refresh token " + f.Get("refresh_token") + " is spent"})
			return
		}
		delete(s.refresh, f.Get("refresh_token"))
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported_grant_type"})
		return
	}
	s.issued++
	access, refresh := fmt.Sprintf("at-%d", s.issued), fmt.Sprintf("rt-%d", s.issued)
	s.access[access], s.refresh[refresh] = true, true
	s.stats.AccessTokens = append(s.stats.AccessTokens, access)
	writeJSON(w, http.StatusOK, map[string]any{"access_token": access, "token_type": "Bearer", "refresh_token": refresh, "expires_in": s.ExpiresIn, "scope": "read"})
}
