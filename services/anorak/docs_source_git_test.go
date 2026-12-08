// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/docs/source"
	"gitea.dev/modules/anorak/docs/source/gittest"
	"gitea.dev/modules/util"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDocsSourceGit: a git repository's folder is read into pages searched in the repos it is linked to; a fetch with
// the head unchanged reads nothing, a new commit is followed, a new folder empties the source, a missing branch fails.
func TestDocsSourceGit(t *testing.T) {
	f := newSourcesFixture(t)
	alice := f.owner.Doer
	srv := gittest.Serve(t)
	head, cloneURL := srv.Commit(t, "handbook", "main", map[string]*gittest.File{
		"docs/runbook.md": {Content: "# Runbook\n\nrestart the walrus service\n"},
		"docs/notes.rst":  {Content: "Notes\n=====\n\na walrus in the notes\n"},
		"README.md":       {Content: "# Readme\n\nthe walrus outside the folder\n"},
	})

	for _, bad := range []DocSourceForm{
		{Kind: source.KindGit, Name: "x", Address: "ssh://git@example.com/a.git"},
		{Kind: source.KindGit, Name: "x", Address: cloneURL, Folder: "../etc"},
		{Kind: source.KindGit, Name: "x", Address: cloneURL, Branch: "-x"},
		{Kind: source.KindGit, Name: "x", Address: cloneURL, Login: &source.Login{Kind: source.LoginBasic, Username: "u", Password: "p"}},
		{Kind: source.KindWebsite, Name: "x", Address: cloneURL, Login: &source.Login{Kind: source.LoginToken, Value: "t"}},
	} {
		_, err := CreateDocSource(f.ctx, alice, bad)
		require.ErrorIs(t, err, util.ErrInvalidArgument, bad.Address)
	}

	form := DocSourceForm{Kind: source.KindGit, Name: "Handbook", Address: cloneURL, Folder: "/docs/", Login: &source.Login{Kind: source.LoginToken, Value: "read-token"}}
	tested, err := TestDocSource(f.ctx, alice, 0, form)
	require.NoError(t, err)
	assert.Equal(t, "main", tested.Branch)
	assert.Equal(t, head, tested.Commit)

	created, err := CreateDocSource(f.ctx, alice, form)
	require.NoError(t, err)
	assert.Equal(t, "docs", created.Folder)
	assert.Equal(t, source.LoginToken, created.LoginKind)
	assert.NotContains(t, created.LoginEnc, "read-token")
	hb := f.crawlSource(created.ID)
	require.Equal(t, anorak_model.DocSourceOK, hb.State, hb.Error)
	assert.Equal(t, 2, hb.Pages)
	assert.Equal(t, head, hb.HeadCommit)
	assert.Contains(t, srv.Auth(), "Basic eC1hY2Nlc3MtdG9rZW46cmVhZC10b2tlbg==", "x-access-token:read-token")

	repo, all := RepoDrive(f.repo), DriveReader{Sources: true}
	require.NoError(t, LinkDocSource(f.ctx, alice, f.repo, hb.ID))
	res := f.searchIn(repo, all, DriveIn{}, "walrus")
	assert.ElementsMatch(t, []string{"Handbook: Runbook", "Handbook: Notes"}, sourceTitles(res), "nothing outside the folder")
	for _, file := range res.Files {
		if file.Page.Title == "Runbook" {
			assert.Equal(t, cloneURL[:len(cloneURL)-len(".git")]+"/src/commit/"+head+"/docs/runbook.md", file.Page.URL)
			assert.Equal(t, "docs/runbook.md", file.Page.Path)
		}
	}

	before := srv.Requests()
	hb = f.crawlSource(hb.ID)
	assert.Equal(t, anorak_model.DocSourceOK, hb.State, hb.Error)
	assert.Equal(t, 2, hb.Pages)
	assert.LessOrEqual(t, srv.Requests()-before, 2, "the head was asked, nothing cloned")

	next, _ := srv.Commit(t, "handbook", "main", map[string]*gittest.File{
		"docs/runbook.md": {Content: "# Runbook\n\nrestart the okapi service\n"},
		"docs/notes.rst":  nil,
	})
	hb = f.crawlSource(hb.ID)
	assert.Equal(t, 1, hb.Pages)
	assert.Equal(t, next, hb.HeadCommit)
	assert.Empty(t, f.searchIn(repo, all, DriveIn{}, "walrus").Files, "changed and removed files left the index")
	assert.Equal(t, []string{"Handbook: Runbook"}, sourceTitles(f.searchIn(repo, all, DriveIn{}, "okapi")))

	require.NoError(t, UnlinkDocSource(f.ctx, alice, f.repo, hb.ID))
	assert.Empty(t, f.searchIn(repo, all, DriveIn{}, "okapi").Files, "unlinking hides it at once")
	assert.Len(t, f.searchIn(PersonalDrive(alice), all, DriveIn{}, "okapi").Files, 1, "still in its owner's Drive")

	form.Folder, form.Login = "", nil
	hb, err = UpdateDocSource(f.ctx, alice, hb.ID, form)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.DocSourceNew, hb.State, "a new folder empties it")
	assert.Empty(t, hb.HeadCommit)
	assert.Equal(t, source.LoginToken, hb.LoginKind, "the token is kept")
	hb = f.crawlSource(hb.ID)
	assert.Equal(t, 2, hb.Pages, "the whole repository")

	form.Branch = "nope"
	_, err = UpdateDocSource(f.ctx, alice, hb.ID, form)
	require.NoError(t, err)
	hb = f.crawlSource(hb.ID)
	assert.Equal(t, anorak_model.DocSourceFailed, hb.State)
	assert.Contains(t, hb.Error, "has no branch nope")
	assert.NotContains(t, hb.Error, "read-token")
}
