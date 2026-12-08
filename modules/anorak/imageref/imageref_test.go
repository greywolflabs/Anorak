// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package imageref

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const dig = "sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f"

func TestParse(t *testing.T) {
	for in, want := range map[string]string{
		"golang:1.27":                      "docker.io/library/golang:1.27",
		"alpine":                           "docker.io/library/alpine:latest",
		"tj/tools":                         "docker.io/tj/tools:latest",
		"index.docker.io/library/alpine:3": "docker.io/library/alpine:3",
		"ghcr.io/o/a/b:v1.2":               "ghcr.io/o/a/b:v1.2",
		"localhost:5000/x":                 "localhost:5000/x:latest",
		"alpine@" + dig:                    "docker.io/library/alpine@" + dig,
		"alpine:3.22@" + dig:               "docker.io/library/alpine:3.22@" + dig,
	} {
		r, err := Parse(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, r.String(), in)
	}
	for _, bad := range []string{"", "Alpine", "alpine:", "alpine@sha256:12", "a b", "${BASE}", "ghcr.io/o/a:b:c"} {
		_, err := Parse(bad)
		assert.Error(t, err, bad)
	}
}

func TestResolve(t *testing.T) {
	var srv *httptest.Server
	var calls []string
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls = append(calls, req.Method+" "+req.URL.Path)
		switch {
		case req.URL.Path == "/token":
			assert.Equal(t, "repository:library/alpine:pull", req.URL.Query().Get("scope"))
			assert.Empty(t, req.Header.Get("Authorization"))
			_, _ = w.Write([]byte(`{"token":"anon"}`))
		case req.Header.Get("Authorization") != "Bearer anon":
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/token",service="reg",scope="repository:library/alpine:pull"`)
			w.WriteHeader(http.StatusUnauthorized)
		case strings.HasSuffix(req.URL.Path, "/manifests/3.22"):
			assert.Contains(t, req.Header.Get("Accept"), "application/vnd.oci.image.index.v1+json")
			w.Header().Set("Docker-Content-Digest", dig)
		case strings.HasSuffix(req.URL.Path, "/manifests/nohead"): // no digest header: the manifest is hashed
			_, _ = w.Write([]byte("{}"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "https://")

	r, err := Parse(host + "/library/alpine:3.22")
	require.NoError(t, err)
	got, err := Resolve(t.Context(), srv.Client(), r)
	require.NoError(t, err)
	assert.Equal(t, dig, got)
	assert.Equal(t, []string{"HEAD /v2/library/alpine/manifests/3.22", "GET /token", "HEAD /v2/library/alpine/manifests/3.22"}, calls)

	r.Tag = "nohead"
	got, err = Resolve(t.Context(), srv.Client(), r)
	require.NoError(t, err)
	assert.Equal(t, "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a", got)

	r.Tag = "gone"
	_, err = Resolve(t.Context(), srv.Client(), r)
	assert.ErrorContains(t, err, "404")

	calls = nil
	r.Digest = dig
	got, err = Resolve(t.Context(), srv.Client(), r)
	require.NoError(t, err)
	assert.Equal(t, dig, got)
	assert.Empty(t, calls)
}
