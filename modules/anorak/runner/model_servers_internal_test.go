// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
)

// answers resolves every name to its addresses in turn, counting its lookups.
type answers struct {
	lookups atomic.Int32
	ips     [][]string
}

func (a *answers) LookupIPAddr(_ context.Context, _ string) ([]net.IPAddr, error) {
	n := int(a.lookups.Add(1)) - 1
	var out []net.IPAddr
	for _, ip := range a.ips[min(n, len(a.ips)-1)] {
		out = append(out, net.IPAddr{IP: net.ParseIP(ip)})
	}
	return out, nil
}

func TestCheckModelServer(t *testing.T) {
	const key = "sk-local-0123456789"
	var models strings.Builder
	models.WriteString(`{"data":[`)
	for i := range 40 {
		fmt.Fprintf(&models, `{"id":"m%d"},`, i)
	}
	models.WriteString(`{"id":"bad id"}]}`)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get("X-Api-Key") != key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			_, _ = io.WriteString(w, models.String())
		case "/v1/messages":
			assert.Equal(t, "2023-06-01", r.Header.Get("Anthropic-Version"))
			_, _ = io.WriteString(w, "{}")
		case "/v1/chat/completions":
			w.WriteHeader(http.StatusForbidden)
		case "/big/v1/models":
			_, _ = io.WriteString(w, strings.Repeat(" ", agent.ModelCheckListCap+1))
		case "/moved/v1/models":
			http.Redirect(w, r, "http://169.254.169.254/latest", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	})
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	port := strings.TrimPrefix(srv.URL, "http://127.0.0.1:")
	check := func(rawURL, k string, full bool, r Resolver) agent.ModelServerCheckResult {
		res := CheckModelServer(t.Context(), &ModelCheckRequest{URL: rawURL, Key: k, Full: full, Model: "m3"}, ModelCheckOptions{Resolver: r})
		res.Millis = 0
		return res
	}
	local := &answers{ips: [][]string{{"127.0.0.1"}}}

	res := check("http://models.lan:"+port+"/v1", key, true, local)
	assert.True(t, res.Answered)
	assert.Empty(t, res.Problem)
	assert.Len(t, res.Models, agent.MaxModelServerModels, "cut to the most a host lists, the invalid ID left out")
	assert.Equal(t, "m0", res.Models[0].ID)
	assert.Equal(t, map[agent.ModelServerKind]string{agent.KindAnthropic: agent.KindWorks, agent.KindResponses: agent.KindMissing, agent.KindChat: agent.KindKeyRefused}, res.Kinds)

	assert.Equal(t, agent.ModelServerCheckResult{Answered: true, Problem: agent.ProblemKeyRefused}, check(srv.URL, "wrong", false, nil))
	assert.Equal(t, agent.ModelServerCheckResult{Answered: true, Problem: agent.ProblemBadAnswer}, check(srv.URL+"/big", key, false, nil))
	assert.Equal(t, agent.ModelServerCheckResult{Problem: agent.ProblemRedirect}, check(srv.URL+"/moved", key, false, nil), "never followed")
	assert.Equal(t, agent.ModelServerCheckResult{Answered: true, Problem: agent.ProblemBadAnswer}, check(srv.URL+"/none", key, false, nil))
	closed := httptest.NewServer(handler)
	closed.Close()
	assert.Equal(t, agent.ModelServerCheckResult{Problem: agent.ProblemNoAnswer}, check(closed.URL, key, false, nil))
	assert.Equal(t, agent.ModelServerCheckResult{Problem: agent.ProblemNotHTTP}, check("ftp://models.lan", key, false, nil))

	// the name is looked up once, and only that answer is dialled: a second answer pointing at cloud metadata is never
	// asked for, and a name with any blocked address is refused
	rebinding := &answers{ips: [][]string{{"127.0.0.1"}, {"169.254.169.254"}}}
	res = check("http://models.lan:"+port, key, true, rebinding)
	assert.Empty(t, res.Problem)
	assert.Equal(t, int32(1), rebinding.lookups.Load())
	for _, ips := range [][]string{{"127.0.0.1", "169.254.169.254"}, {"0.0.0.0"}, {"fe80::1"}} {
		assert.Equal(t, agent.ModelServerCheckResult{Problem: agent.ProblemBlockedAddress}, check("http://models.lan:"+port, key, false, &answers{ips: [][]string{ips}}), ips)
	}
	assert.Equal(t, agent.ModelServerCheckResult{Problem: agent.ProblemBlockedAddress}, check("http://169.254.169.254/v1", key, false, local))

	// https dialled by address keeps the name for the certificate
	tlsSrv := httptest.NewTLSServer(handler)
	t.Cleanup(tlsSrv.Close)
	u, _ := url.Parse(tlsSrv.URL)
	pool := x509.NewCertPool()
	pool.AddCert(tlsSrv.Certificate())
	tlsCheck := func(host string) agent.ModelServerCheckResult {
		res := CheckModelServer(t.Context(), &ModelCheckRequest{URL: "https://" + host + ":" + u.Port(), Key: key}, ModelCheckOptions{Resolver: local, RootCAs: pool})
		return agent.ModelServerCheckResult{Answered: res.Answered, Problem: res.Problem}
	}
	assert.Equal(t, agent.ModelServerCheckResult{Answered: true}, tlsCheck("example.com"), "httptest's certificate names example.com")
	assert.Equal(t, agent.ModelServerCheckResult{Problem: agent.ProblemTLS}, tlsCheck("models.lan"))
}
