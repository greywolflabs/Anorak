// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"bytes"
	"net/http"
	"strconv"
	"testing"

	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func personalDocRead(t *testing.T, userID int64, path string) (int64, int64, string) {
	u := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: userID})
	doc, err := anorak_service.GetDocByPath(t.Context(), anorak_service.PersonalDrive(u), docs.KindDoc, 0, path)
	require.NoError(t, err)
	_, obj, err := anorak_service.OpenDocRevision(t.Context(), doc, doc.LatestRevisionID)
	require.NoError(t, err)
	defer obj.Close()
	var b bytes.Buffer
	_, err = b.ReadFrom(obj)
	require.NoError(t, err)
	return doc.ID, doc.LatestRevisionID, b.String()
}

// TestAnorakPersonalDrive: Settings → AI → Drive is the signed-in person's own Drive, the Drive's pages in the settings
// frame, and no other account's IDs or paths reach it.
func TestAnorakPersonalDrive(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	prepareAnorakDocs(t)
	alice, bob := loginUser(t, "user2"), loginUser(t, "user4")
	page := func(sess *TestSession, link string, status int) *HTMLDoc {
		return NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", link), status).Body)
	}

	empty := page(alice, "/user/settings/drive", http.StatusOK)
	assert.Equal(t, 1, empty.Find(`#settings-nav-menu a.active.item[href="/user/settings/drive"]`).Length())
	assert.Equal(t, 1, empty.Find(".docs-empty").Length())
	docsUpload(t, alice, "/user/settings", "notes", "plan.md", []byte("# Plan\n\nSee [b](b.md)."), 0, http.StatusOK)
	docsUpload(t, alice, "/user/settings", "notes", "b.md", []byte("bee"), 0, http.StatusOK)
	id, rev, _ := personalDocRead(t, 2, "notes/plan.md")
	view := page(alice, "/user/settings/drive/notes/plan.md", http.StatusOK)
	assert.Equal(t, 1, view.Find(`.markup a[href="/user/settings/drive/notes/b.md"]`).Length(), "links resolve in the person's own Drive")
	page(alice, "/user/settings/drive/notes/plan.md?history", http.StatusOK)
	page(alice, "/user/settings/drive/notes/plan.md?edit", http.StatusOK)
	page(alice, "/user/settings/drive/-/new?folder=notes", http.StatusOK)
	page(alice, "/user/settings/drive/-/search?q=plan", http.StatusOK)
	alice.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/drive/-/save", map[string]string{
		"id": strconv.FormatInt(id, 10), "base_revision": strconv.FormatInt(rev, 10), "content": "# Plan\n\nRevised.",
	}), http.StatusSeeOther)
	_, _, content := personalDocRead(t, 2, "notes/plan.md")
	assert.Equal(t, "# Plan\n\nRevised.", content)
	page(alice, "/user2/repo1/drive/notes/plan.md", http.StatusNotFound) // no repo's Drive holds it

	t.Run("another account", func(t *testing.T) {
		page(bob, "/user/settings/drive/notes/plan.md", http.StatusNotFound)
		page(bob, "/user/settings/drive/notes/plan.md?rev="+strconv.FormatInt(rev, 10), http.StatusNotFound)
		form := map[string]string{"id": strconv.FormatInt(id, 10)}
		bob.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/drive/-/delete", form), http.StatusNotFound)
		bob.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/drive/-/move", map[string]string{"id": form["id"], "path": "mine.md"}), http.StatusNotFound)
		bob.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/drive/-/restore", map[string]string{"id": form["id"], "revision": strconv.FormatInt(rev, 10)}), http.StatusNotFound)
		recovered := NewHTMLParser(t, bob.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/drive/-/save", map[string]string{
			"id": form["id"], "base_revision": strconv.FormatInt(rev, 10), "doc_path": "notes/plan.md", "content": "bob's",
		}), http.StatusOK).Body)
		assert.Equal(t, "bob's", recovered.Find(`textarea[name="content"]`).Text(), "an ID not in bob's Drive is a doc gone: his text comes back as a new doc's")
		docsUpload(t, bob, "/user/settings", "notes", "plan.md", []byte("bob's"), rev, http.StatusBadRequest)

		// with a doc of his own at the same path, alice's revisions are still none of his
		docsUpload(t, bob, "/user/settings", "notes", "plan.md", []byte("bob's own"), 0, http.StatusOK)
		bobID, bobRev, _ := personalDocRead(t, 4, "notes/plan.md")
		_, aliceRev, _ := personalDocRead(t, 2, "notes/plan.md")
		page(bob, "/user/settings/drive/notes/plan.md", http.StatusOK)
		for _, r := range []int64{rev, aliceRev} {
			page(bob, "/user/settings/drive/notes/plan.md?rev="+strconv.FormatInt(r, 10), http.StatusNotFound)
			bob.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/drive/-/restore", map[string]string{
				"id": strconv.FormatInt(bobID, 10), "revision": strconv.FormatInt(r, 10), "base": strconv.FormatInt(bobRev, 10),
			}), http.StatusBadRequest)
		}
		conflict := NewHTMLParser(t, bob.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/drive/-/save", map[string]string{
			"id": strconv.FormatInt(bobID, 10), "base_revision": strconv.FormatInt(aliceRev, 10), "content": "bob's edit",
		}), http.StatusOK).Body)
		assert.Equal(t, "bob's edit", conflict.Find(`textarea[name="content"]`).Text(), "a base that isn't his doc's latest is a conflict")
		docsUpload(t, bob, "/user/settings", "notes", "plan.md", []byte("bob's"), aliceRev, http.StatusConflict)
		_, latest, content := personalDocRead(t, 4, "notes/plan.md")
		assert.Equal(t, "bob's own", content)
		assert.Equal(t, bobRev, latest)
		_, latest, content = personalDocRead(t, 2, "notes/plan.md")
		assert.Equal(t, "# Plan\n\nRevised.", content, "untouched")
		assert.Equal(t, aliceRev, latest)
	})

	emptyTestSession(t).MakeRequest(t, NewRequest(t, "GET", "/user/settings/drive"), http.StatusSeeOther)

	defer test.MockVariableValue(&setting.AnorakDocs.MaxPersonalSize, 0)()
	page(alice, "/user/settings/drive", http.StatusNotFound)
	settings := page(alice, "/user/settings", http.StatusOK)
	assert.Zero(t, settings.Find(`a[href="/user/settings/drive"]`).Length(), "MAX_PERSONAL_SIZE = 0 turns personal Drives off")
}
