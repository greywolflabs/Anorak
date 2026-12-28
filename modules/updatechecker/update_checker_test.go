// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package updatechecker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/system"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type memStore map[string][]byte

func (m memStore) Get(_ context.Context, item system.StateItem) error {
	if b, ok := m[item.Name()]; ok {
		return json.Unmarshal(b, item)
	}
	return nil
}

func (m memStore) Set(_ context.Context, item system.StateItem) error {
	b, err := json.Marshal(item)
	m[item.Name()] = b
	return err
}

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		found, running string
		newer          bool
	}{
		{"1.0.1", "1.0.0", true},
		{"1.0.0", "1.0.0", false},
		{"0.9.9", "1.0.0", false},
		{"0.3.0-beta.5", "0.3.0-beta.4", true},
		{"0.3.0-beta.10", "0.3.0-beta.9", true},
		{"0.3.0-rc.1", "0.3.0-beta.9", true},
		{"0.3.0", "0.3.0-rc.1", true},
		{"0.3.0-rc.1", "0.3.0", false},
		{"0.3.0-beta.5", "0.3.0+beta.4-514-g7dcd1cf527", false}, // a dev build
		{"0.3.0-beta.5", "development", false},
		{"v0.3.0-beta.5", "0.3.0-beta.4", false},
		{"0.3.0-beta.5<b>", "0.3.0-beta.4", false},
		{"", "0.3.0-beta.4", false},
		{"01.2.3", "0.3.0", false},
		{"0.3.0-beta.05", "0.3.0-beta.4", false},
	} {
		assert.Equal(t, c.newer, Newer(c.found, c.running), "%s over %s", c.found, c.running)
	}
}

func TestCheck(t *testing.T) {
	store := memStore{}
	defer test.MockVariableValue(&system.AppState, system.StateStore(store))()
	defer test.MockVariableValue(&setting.AppVer, "0.3.0-beta.4")()
	defer test.MockVariableValue(&fetchTimeout, 200*time.Millisecond)()
	defer timeutil.MockSet(time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC))()

	answer := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.URL.RawQuery)
		assert.Empty(t, r.Header.Get("Cookie"))
		if answer == "slow" {
			time.Sleep(time.Second)
		}
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	ctx := t.Context()

	answer = `{"version":"0.3.0-beta.5","date":"2026-12-30","notes":"https://docs.anorak.sh/changelog/#030-beta5",
		"highlights":["<script>alert(1)</script>","` + strings.Repeat("x", 100) + `","a\nb","","3","4","5"]}`
	require.NoError(t, Check(ctx, srv.URL, false))
	found := NewerRelease(ctx)
	require.NotNil(t, found)
	assert.Equal(t, "0.3.0-beta.5", found.Version)
	assert.Equal(t, "2026-12-30", found.Date)
	assert.Equal(t, []string{"<script>alert(1)</script>", strings.Repeat("x", 79) + "…", "a b", "3", "4"}, found.Highlights, "kept as text, cut to five")

	answer = `{"version":"0.3.0-beta.6","notes":"https://docs.anorak.sh/changelog/"}`
	require.NoError(t, Check(ctx, srv.URL, false))
	assert.Equal(t, "0.3.0-beta.5", NewerRelease(ctx).Version, "once a day")

	for name, bad := range map[string]string{
		"oversized":     `{"version":"0.3.0-beta.6","notes":"https://docs.anorak.sh/","highlights":["` + strings.Repeat("x", 16*1024) + `"]}`,
		"slow":          "slow",
		"notes off":     `{"version":"0.3.0-beta.6","notes":"https://example.com/changelog/"}`,
		"notes as http": `{"version":"0.3.0-beta.6","notes":"http://docs.anorak.sh/changelog/"}`,
		"not a release": `{"version":"0.3.0-dev","notes":"https://docs.anorak.sh/changelog/"}`,
		"not json":      `<html>`,
	} {
		answer = bad
		assert.Error(t, Check(ctx, srv.URL, true), name)
		assert.Equal(t, "0.3.0-beta.5", NewerRelease(ctx).Version, "%s keeps the last answer", name)
	}

	defer timeutil.MockSet(time.Date(2027, 1, 2, 12, 0, 1, 0, time.UTC))()
	answer = `{"version":"0.3.0-beta.4","notes":"https://docs.anorak.sh/changelog/"}`
	require.NoError(t, Check(ctx, srv.URL, false), "a day later")
	assert.Nil(t, NewerRelease(ctx), "the version running")

	answer = `{"version":"0.3.0-beta.5","notes":"https://docs.anorak.sh/changelog/"}`
	require.NoError(t, Check(ctx, srv.URL, true))
	defer test.MockVariableValue(&setting.AppVer, "0.3.0+beta.4-514-g7dcd1cf527")()
	assert.Nil(t, NewerRelease(ctx), "a dev build")
}
