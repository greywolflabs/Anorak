// Copyright 2021 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package updatechecker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gitea.dev/modules/json"
	"gitea.dev/modules/proxy"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/system"
	"gitea.dev/modules/timeutil"

	"github.com/hashicorp/go-version"
)

// Endpoint names production's latest release, written by the promote workflows (build/versionfile).
const Endpoint = "https://anorak.sh/version.json"

const (
	maxBody            = 16 * 1024
	maxHighlights      = 5
	maxHighlightLength = 80
	checkEvery         = 24 * time.Hour
	notesHost          = "docs.anorak.sh"
)

var (
	fetchTimeout   = 10 * time.Second
	releaseVersion = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\.(0|[1-9][0-9]*))?$`)
	isoDate        = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
)

// Release is production's latest release as version.json gives it. Everything in it is plain text to escape.
type Release struct {
	Version    string   `json:"version"`
	Date       string   `json:"date"`
	Notes      string   `json:"notes"`
	Highlights []string `json:"highlights"`
}

// CheckerState is the last release a check found and when a check last tried.
type CheckerState struct {
	Release   *Release           `json:"release"`
	CheckedAt timeutil.TimeStamp `json:"checked_at"`
}

// Name is not Gitea's "update-checker", whose saved version is Gitea's.
func (r *CheckerState) Name() string {
	return "anorak-update-checker"
}

func loadState(ctx context.Context) *CheckerState {
	state := new(CheckerState)
	if err := system.AppState.Get(ctx, state); err != nil {
		return new(CheckerState)
	}
	return state
}

// Check asks endpoint for production's latest release and keeps the answer, at most once a day unless forced. A
// failed check keeps the last answer and is tried again a day later.
func Check(ctx context.Context, endpoint string, force bool) error {
	state := loadState(ctx)
	now := timeutil.TimeStampNow()
	if !force && state.CheckedAt.AsTime().Add(checkEvery).After(now.AsTime()) {
		return nil
	}
	state.CheckedAt = now
	rel, err := fetch(ctx, endpoint)
	if err == nil {
		state.Release = rel
	}
	if setErr := system.AppState.Set(ctx, state); setErr != nil {
		return errors.Join(err, setErr)
	}
	return err
}

// fetch is the check's one request: nothing but the request itself is sent.
func fetch(ctx context.Context, endpoint string) (*Release, error) {
	client := &http.Client{Timeout: fetchTimeout, Transport: &http.Transport{Proxy: proxy.Proxy()}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %s", endpoint, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxBody {
		return nil, fmt.Errorf("%s answered more than %d bytes", endpoint, maxBody)
	}
	var rel Release
	if err := json.Unmarshal(body, &rel); err != nil {
		return nil, err
	}
	return clean(rel)
}

func clean(rel Release) (*Release, error) {
	if !releaseVersion.MatchString(rel.Version) {
		return nil, fmt.Errorf("%q isn't a release version", rel.Version)
	}
	u, err := url.Parse(rel.Notes)
	if err != nil || u.Scheme != "https" || u.Host != notesHost || u.User != nil {
		return nil, fmt.Errorf("the notes address %q isn't on %s", rel.Notes, notesHost)
	}
	if !isoDate.MatchString(rel.Date) {
		rel.Date = ""
	}
	highlights := []string{}
	for _, h := range rel.Highlights {
		if h = plain(h); h != "" && len(highlights) < maxHighlights {
			highlights = append(highlights, h)
		}
	}
	rel.Highlights = highlights
	return &rel, nil
}

// plain makes a highlight one line of at most maxHighlightLength characters
func plain(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > maxHighlightLength {
		s = strings.TrimSpace(string([]rune(s)[:maxHighlightLength-1])) + "…"
	}
	return s
}

// NewerRelease is the release the last check found when it is newer than this server's, which must be a release
// itself: a dev build is never offered one.
func NewerRelease(ctx context.Context) *Release {
	rel := loadState(ctx).Release
	if rel == nil || !Newer(rel.Version, setting.AppVer) {
		return nil
	}
	return rel
}

// KeptRelease is the release the last check found, newer or not: its notes stay the link after upgrading to it.
func KeptRelease(ctx context.Context) *Release {
	return loadState(ctx).Release
}

// IsReleaseVersion reports a release version without its v, as release tags name them.
func IsReleaseVersion(v string) bool {
	return releaseVersion.MatchString(v)
}

// Newer reports whether release version found is newer than release version running, pre-releases ordered
// (1.0.0-beta.2 < 1.0.0-rc.1 < 1.0.0); anything else isn't.
func Newer(found, running string) bool {
	if !releaseVersion.MatchString(found) || !releaseVersion.MatchString(running) {
		return false
	}
	f, err1 := version.NewVersion(found)
	r, err2 := version.NewVersion(running)
	return err1 == nil && err2 == nil && f.GreaterThan(r)
}
