// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/renderhelper"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/git"
	"gitea.dev/modules/markup"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/test"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDropWikiFromDefaultUnits(t *testing.T) {
	builtIn := []unit_model.Type{unit_model.TypeCode, unit_model.TypeWiki}
	for _, tc := range []struct {
		name    string
		chosen  []string
		keepsIt bool
	}{
		{name: "built-in lists", chosen: nil},
		{name: "an admin's list with the wiki", chosen: []string{"repo.code", "repo.wiki"}, keepsIt: true},
		{name: "a list naming no unit counts as none", chosen: []string{"", "repo.nothing"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer test.MockVariableValue(&unit_model.DefaultRepoUnits, slices.Clone(builtIn))()
			defer test.MockVariableValue(&unit_model.DefaultMirrorRepoUnits, slices.Clone(builtIn))()
			defer test.MockVariableValue(&unit_model.DefaultTemplateRepoUnits, slices.Clone(builtIn))()
			defer test.MockVariableValue(&setting.Repository.DefaultRepoUnits, tc.chosen)()
			defer test.MockVariableValue(&setting.Repository.DefaultMirrorRepoUnits, tc.chosen)()
			defer test.MockVariableValue(&setting.Repository.DefaultTemplateRepoUnits, nil)()
			dropWikiFromDefaultUnits()
			assert.Equal(t, tc.keepsIt, slices.Contains(unit_model.DefaultRepoUnits, unit_model.TypeWiki))
			assert.Equal(t, tc.keepsIt, slices.Contains(unit_model.DefaultMirrorRepoUnits, unit_model.TypeWiki))
			assert.NotContains(t, unit_model.DefaultTemplateRepoUnits, unit_model.TypeWiki, "each kind by its own list")
			assert.Contains(t, unit_model.DefaultRepoUnits, unit_model.TypeCode)
		})
	}
}

func TestWikiDocPath(t *testing.T) {
	for gitPath, want := range map[string]string{
		"Home.md":                 "Home.md",
		"Home-Page.md":            "Home Page.md",
		"2000-01-02 meeting.-.md": "2000-01-02 meeting.md",
		"Unescaped File.md":       "Unescaped File.md",
		"100%25-Free.md":          "100% Free.md",
		"Guides%2FSetup.md":       "Guides/Setup.md",
		"_Sidebar.md":             "_Sidebar.md",
		"a/Deep-Page.md":          "a/Deep Page.md",
		"Back%5Cslash.md":         "Back%5Cslash.md", // a title the Drive refuses keeps the git name
		"100%.md":                 "100%.md",         // as does one Gitea can't read
		"%2E%2E%2FUp.md":          "%2E%2E%2FUp.md",
	} {
		assert.Equal(t, want, wikiDocPath(gitPath), gitPath)
	}
}

func TestWikiNames(t *testing.T) {
	w := newTestWikiRepo(t, "Images", "images/a.png", "setup (2).md", "Setup.md", "setup.md", "Home-Page.md", "Home Page.md")
	got := map[string]string{}
	for _, it := range w.items {
		got[it.gitPath] = it.docPath + " " + it.reason
	}
	assert.Equal(t, map[string]string{
		"Home Page.md": "Home Page.md ",
		"Home-Page.md": "Home Page (2).md ",
		"Images":       "Images a folder has the same name",
		"Setup.md":     "Setup.md ",
		"images/a.png": "images/a.png ",
		"setup (2).md": "setup (2).md ",
		"setup.md":     "setup (3).md ", // " (2)" is taken
	}, got)
}

// newTestWikiRepo is a wiki of user2/repo1 with entries at these git paths, named as a conversion names them.
func newTestWikiRepo(t *testing.T, paths ...string) *wikiRepo {
	require.NoError(t, unittest.PrepareTestDatabase())
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	w := &wikiRepo{repo: repo, byGit: map[string]*wikiItem{}, byLower: map[string]*wikiItem{}, wikiRC: renderhelper.NewRenderContextRepoWiki(t.Context(), repo)}
	slices.Sort(paths)
	for _, p := range paths {
		it := &wikiItem{gitPath: p, page: strings.HasSuffix(p, ".md")}
		w.items = append(w.items, it)
		w.byGit[p] = it
	}
	w.name()
	return w
}

func renderForTest(t *testing.T) {
	old := markup.DefaultRenderHelperFuncs
	markup.Init(&markup.RenderHelperFuncs{IsUsernameMentionable: func(context.Context, string) bool { return false }})
	t.Cleanup(func() { markup.DefaultRenderHelperFuncs = old })
}

func TestRewriteWikiLinks(t *testing.T) {
	renderForTest(t)
	w := newTestWikiRepo(t, "Home.md", "Other-Page.md", "Page.md", "Setup.md", "setup.md", "Guides%2FSetup.md", "Skipped.md", "Unescaped File.md", "a.png", "images/a.png", "diagram.png")
	w.byGit["Skipped.md"].state = wikiSkipped
	w.byGit["Unescaped File.md"].state = wikiSkipped
	app := setting.AppURL
	for _, tc := range []struct{ page, src, want string }{
		{"Home.md", "[[Page]] and [[Page]]s", "[Page](Page.md) and [Pages](Page.md)"},
		{"Home.md", "[[see this|Other Page]]", "[see this](Other%20Page.md)"},
		{"Home.md", "[[Other-Page|see]]", "[Other-Page](Other%20Page.md)"}, // MediaWiki's order, repaired
		{"Home.md", "[[https://example.com|text]]", "[[https://example.com|text]]"},
		{"Home.md", "[[diagram.png|alt=Flow|title=Flow]]", "[[diagram.png|alt=Flow|title=Flow]]"}, // the Drive opens it as it is
		{"Home.md", "[[Page#Setup]]", "[Page#Setup](Page.md#Setup)"},
		{"Home.md", "[[Nowhere]] [x](Nowhere)", "[[Nowhere]] [x](Nowhere)"},
		{"Home.md", "[[setup]]", "[setup](setup%20%282%29.md)"},
		{"Home.md", "[x](Other-Page) [y](raw/a.png) ![](images/a.png)", "[x](Other%20Page.md) [y](a.png) ![](images/a.png)"},
		{"Home.md", "[x](Other&#45;Page) [y](Other\\-Page)", "[x](Other%20Page.md) [y](Other%20Page.md)"},
		{"Home.md", "[x][r]\n\n[r]: Other-Page", "[x][r]\n\n[r]: Other%20Page.md"},
		{"Home.md", "[x](" + app + "user2/repo1/wiki/Page) [y](" + app + "user2/repo2/wiki/Page)", "[x](Page.md) [y](" + app + "user2/repo2/wiki/Page)"},
		{"Home.md", "```\n[[Page]]\n```\n\n~~~~\n[[Page]]\n~~~~\n\n    [[Page]]\n\n`[[Page]]`", "```\n[[Page]]\n```\n\n~~~~\n[[Page]]\n~~~~\n\n    [[Page]]\n\n`[[Page]]`"},
		{"Home.md", "[[Skipped]]", "[Skipped](" + app + "user2/repo1/wiki/Skipped)"},
		{"Home.md", "[x](raw/Unescaped%20File.md)", "[x](" + app + "user2/repo1/wiki/raw/Unescaped%20File.md)"}, // its page URL wouldn't find it
		{"Home.md", "*[[Page]]* and [[Pa*ge*]]", "*[Page](Page.md)* and [[Pa*ge*]]"},
		{"Guides%2FSetup.md", "[[Home]] ![](images/a.png)", "[Home](../Home.md) ![](../images/a.png)"},
	} {
		t.Run(tc.src, func(t *testing.T) {
			it := w.byGit[tc.page]
			it.src = tc.src
			it.content, it.edits, it.notes = w.convertPage(t.Context(), it)
			assert.Equal(t, tc.want, it.content)
			src, ok := undoEdits(it.content, it.edits)
			assert.True(t, ok)
			assert.Equal(t, tc.src, src, "only the recorded edits")
			w.verify(t.Context(), it)
			assert.Empty(t, it.review, "the Drive opens what the wiki did")
		})
	}

	t.Run("what the scanner leaves is named for review", func(t *testing.T) {
		for _, src := range []string{"<div>\n[[Page]]\n</div>", `<a href="Page">x</a>`} {
			it := w.byGit["Home.md"]
			it.src = src
			it.content, it.edits, it.notes = w.convertPage(t.Context(), it)
			assert.Equal(t, src, it.content)
			w.verify(t.Context(), it)
			assert.NotEmpty(t, it.review, src)
		}
	})

	t.Run("a link that may open something else is named for review", func(t *testing.T) {
		w.existing = []string{"nowhere"}
		defer func() { w.existing = nil }()
		for _, tc := range []struct{ src, content string }{
			{"[x](https://example.com/a)", "[x](https://example.com/b)"},
			{"[x](Nowhere)", "[x](Nowhere)"}, // opened nothing in the wiki, opens a Drive file
			{"[x](Page)", "[x](" + app + "user2/repo1/issues)"},
		} {
			it := w.byGit["Home.md"]
			it.src, it.content = tc.src, tc.content
			w.verify(t.Context(), it)
			assert.NotEmpty(t, it.review, tc.src)
		}
	})
}

// writeWiki commits files to repo's wiki, as the wiki's own edits do.
func writeWiki(t *testing.T, repo *repo_model.Repository, files map[string]string) {
	ctx := t.Context()
	base, _, cleanup, err := repo_module.CreateTemporaryGitRepo("test-wiki")
	require.NoError(t, err)
	defer cleanup()
	require.NoError(t, git.CloneRepoToLocal(ctx, repo.WikiStorageRepo(), base, git.CloneRepoOptions{Bare: true, Shared: true, Branch: repo.DefaultWikiBranch}))
	gitRepo, err := git.OpenRepositoryLocal(ctx, base)
	require.NoError(t, err)
	defer gitRepo.Close()
	require.NoError(t, gitRepo.ReadTreeToIndex(ctx, "HEAD"))
	for name, content := range files {
		id, err := gitRepo.HashObjectBytes(ctx, []byte(content))
		require.NoError(t, err)
		require.NoError(t, gitRepo.AddObjectToIndex(ctx, "100644", id, name))
	}
	tree, err := gitRepo.WriteTree(ctx)
	require.NoError(t, err)
	sig := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}).NewGitSig()
	commit, err := gitRepo.CommitTree(ctx, sig, sig, tree, git.CommitTreeOpts{Message: "test", Parents: []string{"HEAD"}, NoGPGSign: true})
	require.NoError(t, err)
	require.NoError(t, git.PushFromLocal(ctx, base, repo.WikiStorageRepo(), git.PushOptions{Branch: commit.String() + ":" + git.BranchPrefix + repo.DefaultWikiBranch}))
}

func TestConvertWikis(t *testing.T) {
	unittest.PrepareTestEnv(t)
	renderForTest(t)
	defer test.MockVariableValue(&setting.AnorakDocs.AllowedTypes, []string{"image/jpeg", "text/markdown"})()
	ctx := t.Context()
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.Doc), new(anorak_model.DocRevision)))
	require.NoError(t, storage.Clean(storage.AnorakDocs))
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	writeWiki(t, repo, map[string]string{
		"Home.md":     "# Home page\n\n[[Setup]] · [[Page With Spaced Name]] · [[Page With Image]] · [[diagram.svg]] · [logo](raw/images/jpeg.jpg)\n",
		"Setup.md":    "Back to [[Home]], see [[setup]].\n",
		"setup.md":    "the other setup\n",
		"diagram.svg": `<svg xmlns="http://www.w3.org/2000/svg"></svg>`,
		"A.md":        "[[B]]\n",
		"B.md":        "[[A]]\n",
		"C.md":        "[[A]]\n",
	})
	gitRepo, err := git.OpenRepository(ctx, repo.WikiStorageRepo())
	require.NoError(t, err)
	defer gitRepo.Close()
	head, err := gitRepo.GetBranchCommitID(ctx, repo.DefaultWikiBranch)
	require.NoError(t, err)

	run := func(mode WikiConvertMode, repos ...*repo_model.Repository) (WikiConvertTotals, string) {
		var out bytes.Buffer
		totals, err := ConvertWikis(ctx, WikiConvertOptions{Doer: user2, Repos: repos, Mode: mode}, &out)
		require.NoError(t, err)
		t.Log(out.String())
		return totals, out.String()
	}
	doc := func(p string) string {
		d, err := GetDocByPath(ctx, RepoDrive(repo), docs.KindDoc, 0, p)
		require.NoError(t, err)
		_, f, err := OpenDocRevision(ctx, d, d.LatestRevisionID)
		require.NoError(t, err)
		defer f.Close()
		b, err := io.ReadAll(f)
		require.NoError(t, err)
		return string(b)
	}
	revisions := func() int64 {
		n, err := db.GetEngine(ctx).Count(new(anorak_model.DocRevision))
		require.NoError(t, err)
		return n
	}
	for p, content := range map[string]string{
		"Page With Image.md": "mine",
		"C.md":               "[A](" + repo.HTMLURL() + "/wiki/A)\n", // what a run writes first, but written by hand
	} {
		_, _, err = PutDoc(ctx, RepoDrive(repo), DocWriter{Doer: user2}, PutDocOptions{Path: p, Content: strings.NewReader(content), Size: -1})
		require.NoError(t, err)
	}

	t.Run("a dry run writes nothing", func(t *testing.T) {
		totals, out := run(WikiDryRun, repo)
		assert.Equal(t, int64(2), revisions())
		assert.Contains(t, out, "would convert  Setup.md")
		assert.Contains(t, out, "would convert  setup (2).md  from setup.md; renamed: the same name as Setup.md, whatever the case")
		assert.Contains(t, out, "conflict       Page With Image.md  from Page-With-Image.md; the Drive has a different Page With Image.md; left as it is")
		assert.Contains(t, out, "conflict       C.md  the Drive has a different C.md")
		assert.Contains(t, out, "skipped        diagram.svg")
		assert.Contains(t, out, "skipped        files/Non-Renderable-File.zip")
		assert.Contains(t, out, "would copy     images/jpeg.jpg")
		assert.Equal(t, 2, totals.ExitCode(), "skips and a conflict remain")

		defer test.MockVariableValue(&setting.AnorakDocs.AllowedTypes, nil)()
		_, out = run(WikiDryRun, repo)
		assert.Contains(t, out, "would copy     diagram.svg", "the Drive takes any file unless an admin limits it")
		assert.Contains(t, out, "would copy     files/Non-Renderable-File.zip")

		defer test.MockVariableValue(&setting.AnorakDocs.MaxDocsSize, 0)()
		_, out = run(WikiDryRun, repo)
		assert.Contains(t, out, "no room left in the repository's Drive")
	})

	t.Run("writes that fail leave links to the wiki", func(t *testing.T) {
		defer test.MockVariableValue(&putWikiDoc, func(ctx context.Context, d Drive, w DocWriter, opts PutDocOptions) (*anorak_model.Doc, *anorak_model.DocRevision, error) {
			if opts.Path == "setup (2).md" || opts.Path == "Home.md" && opts.DocID != 0 {
				return nil, nil, errors.New("disk full")
			}
			return PutDoc(ctx, d, w, opts)
		})()
		wiki := repo.HTMLURL() + "/wiki/"
		totals, out := run(WikiWrite, repo)
		assert.Contains(t, out, "failed         setup (2).md")
		assert.Contains(t, out, "failed         Home.md  its links still open the wiki: disk full")
		assert.Equal(t, 1, totals.ExitCode())
		home := doc("Home.md")
		assert.Contains(t, home, "[Setup]("+wiki+"Setup)", "first written with links to the wiki, and switching them failed")
		assert.Contains(t, home, "[logo]("+wiki+"raw/images/jpeg.jpg)")
		assert.Contains(t, home, "[Page With Image]("+wiki+"Page-With-Image)")
		assert.Contains(t, home, "[diagram.svg]("+wiki+"raw/diagram.svg")
		assert.Equal(t, "Back to [Home](Home.md), see [setup]("+wiki+"setup).\n", doc("Setup.md"), "only what landed opens in the Drive")
		assert.Equal(t, "[B](B.md)\n", doc("A.md"))
		assert.Equal(t, "[A](A.md)\n", doc("B.md"), "a cycle ends in the Drive both ways")
		assert.Equal(t, "mine", doc("Page With Image.md"), "never overwritten")
		assert.Equal(t, "[A]("+wiki+"A)\n", doc("C.md"), "nor is what a run didn't write")
	})

	t.Run("a run again finishes it, and once more adds nothing", func(t *testing.T) {
		totals, out := run(WikiWrite, repo)
		assert.Contains(t, out, "converted      setup (2).md")
		assert.Contains(t, out, "updated        Home.md")
		assert.Contains(t, out, "updated        Setup.md")
		assert.Contains(t, out, "already there  Page With Spaced Name.md")
		assert.Contains(t, out, "conflict       C.md")
		assert.Contains(t, out, "check          ok:")
		assert.Equal(t, 2, totals.ExitCode())
		assert.Contains(t, doc("Home.md"), "[Setup](Setup.md)")
		assert.Contains(t, doc("Home.md"), "[logo](images/jpeg.jpg)")
		assert.Equal(t, "Back to [Home](Home.md), see [setup](setup%20%282%29.md).\n", doc("Setup.md"))

		before := revisions()
		totals, out = run(WikiWrite, repo)
		assert.Equal(t, before, revisions())
		assert.NotContains(t, out, "converted ")
		assert.Equal(t, 2, totals.ExitCode())

		totals, out = run(WikiCheck, repo)
		assert.Contains(t, out, "check failed   C.md isn't the wiki's: the Drive has a different C.md")
		assert.Equal(t, 1, totals.ExitCode(), "a conflict differs from the wiki")
		_, err := db.GetEngine(ctx).Where("lower_path = ?", "page with spaced name.md").Delete(new(anorak_model.Doc))
		require.NoError(t, err)
		_, out = run(WikiCheck, repo)
		assert.Contains(t, out, "check failed   Page With Spaced Name.md is missing")
	})

	t.Run("the wiki is untouched", func(t *testing.T) {
		after, err := gitRepo.GetBranchCommitID(ctx, repo.DefaultWikiBranch)
		require.NoError(t, err)
		assert.Equal(t, head, after)
		assert.True(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}).UnitEnabled(ctx, unit_model.TypeWiki))
	})

	t.Run("archived repos and mirrors are skipped", func(t *testing.T) {
		archived := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		mirror := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		archived.IsArchived, mirror.IsMirror = true, true
		totals, out := run(WikiWrite, archived, mirror)
		assert.Contains(t, out, "archived: unarchive it and run again")
		assert.Contains(t, out, "mirror: its wiki keeps syncing")
		assert.Equal(t, 2, totals.Skipped)
	})
}

func TestNewReposGetNoWiki(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	defer test.MockVariableValue(&unit_model.DefaultRepoUnits, slices.Clone(unit_model.DefaultRepoUnits))()
	defer test.MockVariableValue(&unit_model.DefaultTemplateRepoUnits, slices.Clone(unit_model.DefaultTemplateRepoUnits))()
	defer test.MockVariableValue(&unit_model.DefaultMirrorRepoUnits, slices.Clone(unit_model.DefaultMirrorRepoUnits))()
	dropWikiFromDefaultUnits()

	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	for _, opts := range []repo_service.CreateRepoOptions{{Name: "no-wiki"}, {Name: "no-wiki-template", IsTemplate: true}, {Name: "no-wiki-mirror", IsMirror: true}} {
		repo, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, opts, true)
		require.NoError(t, err)
		unittest.AssertNotExistsBean(t, &repo_model.RepoUnit{RepoID: repo.ID, Type: unit_model.TypeWiki})
		unittest.AssertExistsAndLoadBean(t, &repo_model.RepoUnit{RepoID: repo.ID, Type: unit_model.TypeCode})
	}
}
