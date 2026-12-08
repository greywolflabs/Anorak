// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package imageref reads container image references as Docker does and looks up the digest a tag points at, with no
// credentials
package imageref

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"gitea.dev/modules/json"
)

// Ref is an image reference with Docker's defaults filled in
type Ref struct {
	Registry string // docker.io, ghcr.io, localhost:5000
	Repo     string // library/golang
	Tag      string // "" when the reference names only a digest
	Digest   string // sha256:<hex>, "" for none
}

var (
	registryRE = regexp.MustCompile(`^(?:localhost|[a-z0-9-]+(?:\.[a-z0-9-]+)+|[a-z0-9.-]+:[0-9]+)$`)
	repoRE     = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*$`)
	tagRE      = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	DigestRE   = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
)

// Parse reads ref: golang:1.27 is docker.io/library/golang:1.27, and a reference without tag or digest is :latest
func Parse(ref string) (Ref, error) {
	var r Ref
	rest := ref
	if name, digest, ok := strings.Cut(rest, "@"); ok {
		if !DigestRE.MatchString(digest) {
			return Ref{}, fmt.Errorf("%q: the digest must be sha256:<64 hex>", ref)
		}
		rest, r.Digest = name, digest
	}
	if i := strings.LastIndex(rest, ":"); i > strings.LastIndex(rest, "/") {
		rest, r.Tag = rest[:i], rest[i+1:]
		if !tagRE.MatchString(r.Tag) {
			return Ref{}, fmt.Errorf("%q: %q isn't a tag", ref, r.Tag)
		}
	}
	if first, after, ok := strings.Cut(rest, "/"); ok && (strings.ContainsAny(first, ".:") || first == "localhost") {
		r.Registry, rest = first, after
	} else {
		r.Registry = "docker.io"
	}
	if r.Registry == "index.docker.io" {
		r.Registry = "docker.io"
	}
	if r.Registry == "docker.io" && !strings.Contains(rest, "/") {
		rest = "library/" + rest
	}
	r.Repo = rest
	if !registryRE.MatchString(r.Registry) || !repoRE.MatchString(r.Repo) {
		return Ref{}, fmt.Errorf("%q isn't an image reference like golang:1.27", ref)
	}
	if r.Tag == "" && r.Digest == "" {
		r.Tag = "latest"
	}
	return r, nil
}

// Name is the image without tag or digest, as registry/repo
func (r Ref) Name() string { return r.Registry + "/" + r.Repo }

func (r Ref) String() string {
	s := r.Name()
	if r.Tag != "" {
		s += ":" + r.Tag
	}
	if r.Digest != "" {
		s += "@" + r.Digest
	}
	return s
}

// Pinned is the reference held to digest, keeping its tag for the reader
func (r Ref) Pinned(digest string) string {
	pinned := r
	pinned.Digest = digest
	return pinned.String()
}

func (r Ref) host() string {
	if r.Registry == "docker.io" {
		return "registry-1.docker.io"
	}
	return r.Registry
}

// manifestTypes are what a tag may point at: a multi-platform index, which the builder picks its platform from, or one
// image's manifest
var manifestTypes = strings.Join([]string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}, ", ")

const maxManifest = 4 * 1024 * 1024

// Resolve gives the digest r's tag points at, asking its registry over HTTPS as an anonymous client; a reference that
// names a digest already needs no request
func Resolve(ctx context.Context, client *http.Client, r Ref) (string, error) {
	if r.Digest != "" {
		return r.Digest, nil
	}
	u := "https://" + r.host() + "/v2/" + r.Repo + "/manifests/" + r.Tag
	digest, err := lookup(ctx, client, u, r)
	if err != nil {
		return "", fmt.Errorf("looking up %s: %w", r, err)
	}
	return digest, nil
}

func lookup(ctx context.Context, client *http.Client, u string, r Ref) (string, error) {
	resp, err := fetch(ctx, client, http.MethodHead, u, "")
	if err != nil {
		return "", err
	}
	token := ""
	if resp.status == http.StatusUnauthorized {
		if token, err = anonymousToken(ctx, client, resp.header.Get("WWW-Authenticate"), r); err != nil {
			return "", err
		}
		if resp, err = fetch(ctx, client, http.MethodHead, u, token); err != nil {
			return "", err
		}
	}
	if resp.status == http.StatusOK && !DigestRE.MatchString(resp.header.Get("Docker-Content-Digest")) {
		if resp, err = fetch(ctx, client, http.MethodGet, u, token); err != nil { // no digest header: hash the manifest
			return "", err
		}
	}
	switch {
	case resp.status == http.StatusUnauthorized:
		return "", errLogin
	case resp.status != http.StatusOK:
		return "", fmt.Errorf("the registry answered %s", resp.statusText)
	case DigestRE.MatchString(resp.header.Get("Docker-Content-Digest")):
		return resp.header.Get("Docker-Content-Digest"), nil
	case len(resp.body) > maxManifest:
		return "", errors.New("the manifest is over 4 MiB")
	}
	sum := sha256.Sum256(resp.body)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

var errLogin = errors.New("the registry wants a login, and image builds use none")

type answer struct {
	status     int
	statusText string
	header     http.Header
	body       []byte
}

func fetch(ctx context.Context, client *http.Client, method, u, token string) (*answer, error) {
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", manifestTypes)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxManifest+1))
	return &answer{status: resp.StatusCode, statusText: resp.Status, header: resp.Header, body: body}, err
}

// anonymousToken answers a Bearer challenge as a client without credentials, which public images need on most
// registries; any other challenge is a login the build doesn't have
func anonymousToken(ctx context.Context, client *http.Client, challenge string, r Ref) (string, error) {
	scheme, params, _ := strings.Cut(challenge, " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "", errLogin
	}
	p := challengeParams(params)
	realm, err := url.Parse(p["realm"])
	if err != nil || realm.Scheme != "https" {
		return "", fmt.Errorf("the registry's token service %q isn't HTTPS", p["realm"])
	}
	q := realm.Query()
	if p["service"] != "" {
		q.Set("service", p["service"])
	}
	q.Set("scope", "repository:"+r.Repo+":pull")
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the registry's token service answered %s", resp.Status)
	}
	var t struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&t); err != nil {
		return "", err
	}
	if t.Token == "" {
		t.Token = t.AccessToken
	}
	if t.Token == "" {
		return "", errors.New("the registry's token service gave no token")
	}
	return t.Token, nil
}

// challengeParams reads key="value" pairs, whose values may hold commas
func challengeParams(s string) map[string]string {
	p := map[string]string{}
	for s = strings.TrimSpace(s); s != ""; {
		key, rest, ok := strings.Cut(s, "=")
		if !ok {
			break
		}
		key = strings.ToLower(strings.TrimSpace(key))
		var val string
		if strings.HasPrefix(rest, `"`) {
			end := strings.Index(rest[1:], `"`)
			if end < 0 {
				break
			}
			val, rest = rest[1:end+1], rest[end+2:]
		} else {
			val, rest, _ = strings.Cut(rest, ",")
			rest = "," + rest
		}
		p[key] = val
		s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(rest), ","))
	}
	return p
}
