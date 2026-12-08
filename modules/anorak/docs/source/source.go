// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package source fetches the outside sources of Drive search:
// one adapter per kind. Indexed kinds (a website, a git repository) are crawled into pages the server keeps and indexes; live kinds
// (a Kiwix library) answer searches and reads themselves.
package source

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"unicode"

	"golang.org/x/net/http/httpguts"
)

const (
	KindWebsite = "website"

	LoginBasic  = "basic"
	LoginHeader = "header"

	MaxAddressLen = 2048
)

// Source is what every kind does: Test checks that its address answers, with its login.
type Source interface {
	Test(ctx context.Context) (*TestResult, error)
}

// TestResult is how the address answered a test: a library's with how many books its catalog lists, a git
// repository's with its branch and head commit.
type TestResult struct {
	Status    int
	MediaType string
	Library   bool
	Books     int
	Branch    string
	Commit    string
}

// Crawler is an indexed kind: Crawl hands each page it fetches to yield, breadth first, up to the page cap. Live kinds
// add Search and Read in their own interface.
type Crawler interface {
	Source
	Crawl(ctx context.Context, opts CrawlOptions, yield func(*Page) error) (*CrawlResult, error)
}

// Known is what the server kept of a page, for a conditional request and to tell an unchanged body.
type Known struct {
	ETag, LastModified, SHA256 string
}

// CrawlOptions bound a crawl. Known pages that no link reaches are fetched again at the end, so a page whose links
// weren't read (not modified) doesn't lose the pages under it.
type CrawlOptions struct {
	Cap    int
	Known  map[string]Known // by Page.Path
	Commit string           // a git repository's commit the known pages were read at: unchanged, nothing is read
}

// Page is one page a crawl reached. Unchanged pages and pages that failed on their own carry only Path and URL (and
// Err), so the server keeps what it has.
type Page struct {
	Path               string // the URL's path and query, unique within the source
	URL                string
	Title              string
	MediaType          string
	Body               []byte
	SHA256             string
	ETag, LastModified string
	Unchanged          bool
	Err                string
	Reason             string // a page kept without text, and why (Reason*)
}

// CrawlResult is how a crawl ended. Complete is set when it reached every page it could, or the cap: pages it didn't
// reach can go. Unchanged is a git repository whose head is still the commit its pages were read at.
type CrawlResult struct {
	Pages     int
	Complete  bool
	Capped    bool
	Commit    string
	Unchanged bool
}

// AddressError is a failure of the address itself, so the crawl keeps nothing new and removes nothing. Its text never
// holds the login.
type AddressError struct{ Msg string }

func (e *AddressError) Error() string { return e.Msg }

// Login is what a source sends to its address's host and nowhere else: HTTP Basic, or one header.
type Login struct {
	Kind     string `json:"kind"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	Header   string `json:"header,omitempty"`
	Value    string `json:"value,omitempty"`
}

var (
	errLoginKind   = errors.New("the login is HTTP Basic or one header")
	errLoginUser   = errors.New("give a user name without a colon")
	errLoginHeader = errors.New("the login header is Authorization or a name starting with X-")
	errLoginValue  = errors.New("give the header's value on one line")
	errLoginToken  = errors.New("give the token on one line")
)

// Check checks a login before it is saved.
func (l *Login) Check() error {
	switch l.Kind {
	case LoginBasic:
		if l.Username == "" || strings.ContainsAny(l.Username, ":\r\n") || strings.ContainsAny(l.Password, "\r\n") {
			return errLoginUser
		}
	case LoginHeader:
		name := strings.TrimSpace(l.Header)
		if !httpguts.ValidHeaderFieldName(name) || !strings.EqualFold(name, "Authorization") && (len(name) < 3 || !strings.EqualFold(name[:2], "X-")) {
			return errLoginHeader
		}
		if l.Value == "" || !httpguts.ValidHeaderFieldValue(l.Value) || strings.ContainsAny(l.Value, "\r\n") {
			return errLoginValue
		}
	case LoginToken:
		if l.Value == "" || len(l.Value) > gitTokenMaxLen || strings.ContainsFunc(l.Value, unicode.IsControl) {
			return errLoginToken
		}
	default:
		return errLoginKind
	}
	return nil
}

// ParseAddress checks a website's address: http or https with a host, no login in it. The fragment is dropped.
func ParseAddress(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if len(raw) > MaxAddressLen {
		return nil, fmt.Errorf("the address is longer than %d characters", MaxAddressLen)
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil || u.Opaque != "":
		return nil, errors.New("give an address such as https://wiki.example.com/docs/")
	case u.Scheme != "http" && u.Scheme != "https":
		return nil, errors.New("the address starts with https:// or http://")
	case u.User != nil:
		return nil, errors.New("put the login in the login fields, not in the address")
	case u.Hostname() == "":
		return nil, errors.New("the address has no host")
	}
	if n := normalize(u); n != nil {
		return n, nil
	}
	return nil, errors.New("give an address such as https://wiki.example.com/docs/")
}

// normalize is the form a URL is compared and kept in: lowercase scheme and host, no default port, no fragment.
// Nil for one a source never fetches.
func normalize(u *url.URL) *url.URL {
	if u == nil || u.User != nil || u.Opaque != "" || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil
	}
	n := *u
	n.Scheme, n.Fragment, n.RawFragment, n.ForceQuery = strings.ToLower(u.Scheme), "", "", false
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if port == defaultPort(n.Scheme) {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	n.Host = host
	if port != "" {
		n.Host = net.JoinHostPort(strings.Trim(host, "[]"), port)
	}
	if n.Path == "" {
		n.Path, n.RawPath = "/", ""
	}
	return &n
}

func defaultPort(scheme string) string {
	if scheme == "https" {
		return "443"
	}
	return "80"
}
