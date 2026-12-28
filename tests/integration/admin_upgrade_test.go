// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/system"
	"gitea.dev/modules/test"
	"gitea.dev/modules/updatechecker"
	"gitea.dev/routers/web/admin"
	"gitea.dev/services/upgrade"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAnorakAdminUpgrade(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&setting.AppVer, "0.3.0-beta.4")()
	dir := t.TempDir()
	base, source := filepath.Join(dir, "helper"), filepath.Join(dir, "install-source")
	requests, status := filepath.Join(base, "requests"), filepath.Join(base, "status")
	require.NoError(t, os.MkdirAll(requests, 0o700))
	require.NoError(t, os.MkdirAll(status, 0o750))
	require.NoError(t, os.Chmod(base, 0o755))
	defer test.MockVariableValue(&upgrade.Base, base)()
	defer test.MockVariableValue(&upgrade.SourceFile, source)()
	defer test.MockVariableValue(&upgrade.BaseOwner, os.Getuid())()
	defer func() { require.NoError(t, upgrade.Forget(t.Context())) }()
	setSource := func(word string) { require.NoError(t, os.WriteFile(source, []byte(word+"\n"), 0o600)) }
	setSource("release")
	rel := &updatechecker.Release{Version: "0.3.0-beta.5", Date: "2026-12-30", Notes: "https://docs.anorak.sh/changelog/"}
	require.NoError(t, system.AppState.Set(t.Context(), &updatechecker.CheckerState{Release: rel}))

	u2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{Name: "user2"})
	u2.IsAdmin = true
	require.NoError(t, user_model.UpdateUserCols(t.Context(), u2, "is_admin"))
	admin1, admin2, user4 := loginUser(t, "user1"), loginUser(t, "user2"), loginUser(t, "user4")
	page := func(s *TestSession, url string) *HTMLDoc {
		if s == nil {
			return NewHTMLParser(t, MakeRequest(t, NewRequest(t, "GET", url), http.StatusOK).Body)
		}
		return NewHTMLParser(t, s.MakeRequest(t, NewRequest(t, "GET", url), http.StatusOK).Body)
	}
	how := func() string {
		return DecodeJSON(t, admin1.MakeRequest(t, NewRequest(t, "GET", "/-/admin/panel"), http.StatusOK), &admin.PanelCounts{}).Release.How
	}
	statusOf := func() *admin.UpgradeStatusJSON {
		return DecodeJSON(t, admin1.MakeRequest(t, NewRequest(t, "GET", "/-/admin/update/status"), http.StatusOK), &admin.UpgradeStatusJSON{})
	}
	start := func(s *TestSession, version string, code int) {
		s.MakeRequest(t, NewRequestWithValues(t, "POST", "/-/admin/update/start", map[string]string{"version": version}), code)
	}
	text := func(html string) string { return NewHTMLParser(t, strings.NewReader(html)).Find("body").Text() }
	write := func(name, content string) {
		require.NoError(t, os.WriteFile(filepath.Join(status, name), []byte(content), 0o600))
	}
	requested := func() []string {
		entries, err := os.ReadDir(requests)
		require.NoError(t, err)
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return names
	}
	line := func() string { return strings.TrimSpace(page(nil, "/explore/repos").Find(".upgrade-line").Text()) }

	// rule 4: the button where the helper can upgrade a release install, the command everywhere else
	card := page(admin1, "/-/admin")
	assert.Equal(t, 1, card.Find(`#admin-update [data-upgrade-version="0.3.0-beta.5"]`).Length())
	assert.Equal(t, 0, card.Find("#admin-update .update-offer-cmd").Length())
	assert.Equal(t, "button", how())
	setSource("token")
	assert.Equal(t, "token", how())
	assert.Contains(t, page(admin1, "/-/admin").Find("#admin-update .update-offer-cmd code").Text(), "--token-file TOKEN_FILE")
	for _, word := range []string{"local", "unknown"} {
		setSource(word)
		assert.Equal(t, "command", how(), word)
	}
	setSource("release")
	require.NoError(t, os.Chmod(requests, 0o770))
	assert.Equal(t, "command", how(), "a request folder others can write to")
	require.NoError(t, os.Chmod(requests, 0o700))
	assert.Equal(t, 0, page(admin1, "/-/admin").Find("#admin-update .update-offer-cmd").Length())

	// rule 7: the question names the version shown
	assert.Contains(t, admin1.MakeRequest(t, NewRequest(t, "GET", "/-/admin/update/question?version=0.3.0-beta.5"), http.StatusOK).Body.String(), "Upgrade to v0.3.0-beta.5?")
	admin1.MakeRequest(t, NewRequest(t, "GET", "/-/admin/update/question?version=0.3.0-beta.6"), http.StatusBadRequest)

	// rule 6: only a site admin, through the admin forms' cross-origin check, and only for the version shown
	user4.MakeRequest(t, NewRequestWithValues(t, "POST", "/-/admin/update/start", map[string]string{"version": "0.3.0-beta.5"}), http.StatusForbidden)
	MakeRequest(t, NewRequestWithValues(t, "POST", "/-/admin/update/start", map[string]string{"version": "0.3.0-beta.5"}), http.StatusSeeOther)
	admin1.MakeRequest(t, NewRequestWithValues(t, "POST", "/-/admin/update/start", map[string]string{"version": "0.3.0-beta.5"}).SetHeader("Sec-Fetch-Site", "cross-site"), http.StatusForbidden)
	start(admin1, "0.3.0-beta.6", http.StatusBadRequest)
	start(admin1, "../../x", http.StatusBadRequest)
	assert.Empty(t, requested())
	assert.Empty(t, line())
	start(admin1, "0.3.0-beta.5", http.StatusOK)
	assert.Equal(t, []string{"upgrade-v0.3.0-beta.5"}, requested())
	start(admin2, "0.3.0-beta.5", http.StatusOK)
	assert.Equal(t, []string{"upgrade-v0.3.0-beta.5"}, requested(), "one request while one is under way")
	assert.Equal(t, "waiting", statusOf().State)
	assert.Eventually(t, func() bool { return strings.Contains(line(), "upgrading to v0.3.0-beta.5") }, 10*time.Second, 100*time.Millisecond, "every page, signed in or not")

	// the helper takes it, runs, and the line goes as Anorak stops
	require.NoError(t, os.Remove(filepath.Join(requests, "upgrade-v0.3.0-beta.5")))
	id := time.Now().Unix() + 1
	write("result", fmt.Sprintf("id=%d\nversion=0.3.0-beta.5\nfrom=0.3.0-beta.4\noutcome=running\nstarted=%d\n", id, id))
	write("steps", fmt.Sprintf("%d accepted\n%d downloaded\n%d upgrading\n", id, id, id))
	st := statusOf()
	assert.Equal(t, "running", st.State)
	assert.Equal(t, []string{"accepted", "downloaded", "upgrading"}, st.Steps)
	assert.Equal(t, http.StatusOK, admin1.MakeRequest(t, NewRequest(t, "POST", "/-/admin/update/withdraw"), http.StatusOK).Code, "too late to withdraw")
	assert.Equal(t, "running", statusOf().State)
	write("steps", fmt.Sprintf("%d accepted\n%d downloaded\n%d upgrading\n%d stopping\n", id, id, id, id))
	assert.Eventually(t, func() bool { return line() == "" }, 10*time.Second, 100*time.Millisecond)

	// rule 9: the restarted server reads the result; each admin sees it once, the one watching on the progress page
	write("result", fmt.Sprintf("id=%d\nversion=0.3.0-beta.5\nfrom=0.3.0-beta.4\noutcome=upgraded\nsnapshot=/var/backups/anorak/upgrades/2026.tar\nstarted=%d\nfinished=%d\n", id, id, id+52))
	st = statusOf()
	assert.Equal(t, "ended", st.State)
	assert.Contains(t, text(st.HTML), "You're on v0.3.0-beta.5")
	assert.Contains(t, text(st.HTML), "Took 52 seconds. Backup kept in /var/backups/anorak/upgrades.")
	assert.Equal(t, 0, page(admin1, "/explore/repos").Find(".upgrade-results").Length(), "seen on the progress page")
	assert.Equal(t, 1, page(admin2, "/explore/repos").Find(".upgrade-results .upgrade-result.good").Length())
	assert.Equal(t, 0, page(admin2, "/explore/repos").Find(".upgrade-results").Length(), "once")
	assert.Equal(t, 0, page(user4, "/explore/repos").Find(".upgrade-results").Length())

	// an admin away for days sees each result of the last 7 days once, oldest first; older ones never
	now := time.Now().Unix()
	require.NoError(t, upgrade.Keep(t.Context(), &upgrade.Result{ID: now - 9*86400, Version: "0.2.0", Outcome: upgrade.OutcomeUpgraded, Finished: now - 8*86400}))
	require.NoError(t, upgrade.Keep(t.Context(), &upgrade.Result{ID: now - 5*86400, Version: "0.3.0-beta.1", From: "0.2.0", Outcome: upgrade.OutcomeRestored, Finished: now - 5*86400}))
	require.NoError(t, user_model.DeleteUserSetting(t.Context(), u2.ID, user_model.SettingsKeyUpgradeSeen))
	admin2.MakeRequest(t, NewRequest(t, "GET", "/-/admin/update/status"), http.StatusOK) // the latest on the progress page first
	results := page(admin2, "/explore/repos").Find(".upgrade-results .upgrade-result")
	require.Equal(t, 2, results.Length())
	assert.Contains(t, results.First().Text(), "went back to v0.2.0")
	assert.Contains(t, results.Last().Text(), "You're on v0.3.0-beta.5")

	// a refusal shows its reason; "not the newest" lets the admin ask for the newest it names
	setting.AppVer = "0.3.0-beta.4"
	start(admin1, "0.3.0-beta.5", http.StatusOK)
	require.NoError(t, os.Remove(filepath.Join(requests, "upgrade-v0.3.0-beta.5")))
	write("refused", fmt.Sprintf("at=%d reason=not-newest version=0.3.0-beta.5 newest=0.3.0-beta.6 retry_after=\n", time.Now().Unix()))
	st = statusOf()
	assert.Equal(t, "refused", st.State)
	assert.Contains(t, text(st.HTML), "v0.3.0-beta.6 is the newest release now.")
	assert.Contains(t, st.HTML, `data-upgrade-version="0.3.0-beta.6"`)
	start(admin1, "0.3.0-beta.7", http.StatusBadRequest)
	start(admin1, "0.3.0-beta.6", http.StatusOK)
	assert.Equal(t, []string{"upgrade-v0.3.0-beta.6"}, requested())

	// a request the helper hasn't taken can be withdrawn, only by a site admin
	user4.MakeRequest(t, NewRequest(t, "POST", "/-/admin/update/withdraw"), http.StatusForbidden)
	admin1.MakeRequest(t, NewRequest(t, "POST", "/-/admin/update/withdraw").SetHeader("Sec-Fetch-Site", "cross-site"), http.StatusForbidden)
	admin1.MakeRequest(t, NewRequest(t, "POST", "/-/admin/update/withdraw"), http.StatusOK)
	assert.Empty(t, requested())
	assert.Equal(t, "withdrawn", statusOf().State)
	assert.Eventually(t, func() bool { return line() == "" }, 10*time.Second, 100*time.Millisecond)

	// what the helper wrote is text: the log page and the result escape it, a snapshot that isn't a plain path is no command
	write("result", fmt.Sprintf("id=%d\nversion=0.3.0-beta.6\nfrom=0.3.0-beta.4\noutcome=restore-failed\nsnapshot=/x;<b>y</b>\nerror=<script>alert(1)</script>\nfinished=%d\n", now+5, now+9))
	write("log", "<img src=x onerror=alert(1)>\n")
	logPage := page(admin1, "/-/admin/update/log")
	assert.Equal(t, 0, logPage.Find(".admin-setting-content script, .admin-setting-content img").Length())
	assert.Contains(t, logPage.Find(".upgrade-log").Text(), "<img src=x")
	assert.Equal(t, 0, logPage.Find(".upgrade-result .update-offer-cmd").Length())

	// nobody else gets the progress, the question or the log
	for _, url := range []string{"/-/admin/update", "/-/admin/update/status", "/-/admin/update/question?version=0.3.0-beta.5", "/-/admin/update/log"} {
		user4.MakeRequest(t, NewRequest(t, "GET", url), http.StatusForbidden)
	}
}
