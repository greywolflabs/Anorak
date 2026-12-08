// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package source

import (
	"context"
	"encoding/base64"
	"strings"
	"sync"
	"testing"
	"time"

	"gitea.dev/modules/anorak/docs/source/gittest"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gitTrace records the command lines and envs of git sources' commands.
type gitTrace struct {
	mu    sync.Mutex
	lines []string
	envs  []string
}

func traceGitCommands(t *testing.T) *gitTrace {
	tr := &gitTrace{}
	t.Cleanup(test.MockVariableValue(&setting.Git.HomePath, t.TempDir()))
	t.Cleanup(test.MockVariableValue(&traceGit, func(line string, env []string) {
		tr.mu.Lock()
		defer tr.mu.Unlock()
		tr.lines = append(tr.lines, line)
		tr.envs = append(tr.envs, env...)
	}))
	return tr
}

func (tr *gitTrace) commands() string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return strings.Join(tr.lines, "\n")
}

func crawlGit(t *testing.T, g *Git, opts CrawlOptions) (map[string]*Page, *CrawlResult, error) {
	pages := map[string]*Page{}
	res, err := g.Crawl(t.Context(), opts, func(p *Page) error {
		pages[p.Path] = p
		return nil
	})
	return pages, res, err
}

func TestGitCrawl(t *testing.T) {
	tr := traceGitCommands(t)
	srv := gittest.Serve(t)
	head, cloneURL := srv.Commit(t, "docs", "main", map[string]*gittest.File{
		"docs/intro.md":      {Content: "# Intro\n\nhello from git\n"},
		"docs/guide.rst":     {Content: "Guide\n=====\n\nrst text\n"},
		"docs/manual.adoc":   {Content: "= Manual\n\nadoc text\n"},
		"docs/page.html":     {Content: "<html><head><title>Page</title></head><body>html text</body></html>"},
		"docs/sub/notes.txt": {Content: "plain notes"},
		"docs/image.png":     {Content: "\x89PNG"},
		"docs/link.md":       {Content: "../secret.md", Mode: "120000"},
		"docs/module":        {Content: strings.Repeat("a", 40), Mode: "160000"},
		"docs/video.md":      {Content: "version https://git-lfs.github.com/spec/v1\noid sha256:" + strings.Repeat("b", 64) + "\nsize 12345\n"},
		"docs/huge.txt":      {Content: strings.Repeat("x", MaxBody+1)},
		"secret.md":          {Content: "# Secret\n"},
		"docsextra/x.md":     {Content: "# Not in docs\n"},
	})

	g, err := NewGit(cloneURL, "", "/docs/", &Login{Kind: LoginToken, Value: "s3cr3t-token"}, t.TempDir())
	require.NoError(t, err)
	assert.Equal(t, "docs", g.folder)

	res, err := g.Test(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "main", res.Branch)
	assert.Equal(t, head, res.Commit)

	pages, crawl, err := crawlGit(t, g, CrawlOptions{Cap: 100})
	require.NoError(t, err)
	assert.True(t, crawl.Complete)
	assert.False(t, crawl.Capped)
	assert.Equal(t, head, crawl.Commit)
	paths := make([]string, 0, len(pages))
	for p := range pages {
		paths = append(paths, p)
	}
	assert.ElementsMatch(t, []string{"docs/intro.md", "docs/guide.rst", "docs/manual.adoc", "docs/page.html", "docs/sub/notes.txt", "docs/video.md", "docs/huge.txt"}, paths,
		"no symlink, submodule, other type or file outside the folder")
	assert.Equal(t, 7, crawl.Pages)

	intro := pages["docs/intro.md"]
	assert.Equal(t, "Intro", intro.Title)
	assert.Equal(t, "text/markdown", intro.MediaType)
	assert.Contains(t, string(intro.Body), "hello from git")
	assert.Equal(t, cloneURL[:len(cloneURL)-len(".git")]+"/src/commit/"+head+"/docs/intro.md", intro.URL)
	assert.Len(t, intro.ETag, 40, "the blob")
	assert.Equal(t, "Guide", pages["docs/guide.rst"].Title)
	assert.Equal(t, "text/plain", pages["docs/guide.rst"].MediaType)
	assert.Equal(t, "Manual", pages["docs/manual.adoc"].Title)
	assert.Equal(t, "Page", pages["docs/page.html"].Title)
	assert.Equal(t, "notes.txt", pages["docs/sub/notes.txt"].Title)
	assert.Equal(t, ReasonLFS, pages["docs/video.md"].Reason)
	assert.Empty(t, pages["docs/video.md"].Body)
	assert.Equal(t, ReasonLarge, pages["docs/huge.txt"].Reason)
	assert.Empty(t, pages["docs/huge.txt"].Body)

	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:s3cr3t-token"))
	assert.Contains(t, srv.Auth(), basic, "the token reached the repository")
	assert.NotContains(t, tr.commands(), "s3cr3t-token", "never in argv")
	assert.Contains(t, tr.commands(), "--filter=blob:none")
	assert.Contains(t, strings.Join(tr.envs, "\n"), "GIT_CONFIG_VALUE_8=Authorization: "+basic, "the token goes in as command-scope config")
	assert.Contains(t, strings.Join(tr.envs, "\n"), "GIT_CONFIG_VALUE_0=never")

	t.Run("unchanged head reads nothing", func(t *testing.T) {
		before := strings.Count(tr.commands(), "\n")
		pages, crawl, err := crawlGit(t, g, CrawlOptions{Cap: 100, Commit: head})
		require.NoError(t, err)
		assert.True(t, crawl.Unchanged)
		assert.False(t, crawl.Complete, "nothing is removed")
		assert.Empty(t, pages)
		assert.Equal(t, before+1, strings.Count(tr.commands(), "\n"), "only ls-remote ran")
	})

	t.Run("unchanged blobs aren't read", func(t *testing.T) {
		known := map[string]Known{}
		for p, page := range pages {
			known[p] = Known{ETag: page.ETag}
		}
		next, _ := srv.Commit(t, "docs", "main", map[string]*gittest.File{"docs/intro.md": {Content: "# Intro\n\nchanged\n"}, "docs/manual.adoc": nil})
		changed, crawl, err := crawlGit(t, g, CrawlOptions{Cap: 100, Known: known, Commit: head})
		require.NoError(t, err)
		assert.Equal(t, next, crawl.Commit)
		assert.True(t, crawl.Complete)
		assert.NotContains(t, changed, "docs/manual.adoc", "gone from the tree")
		assert.Contains(t, string(changed["docs/intro.md"].Body), "changed")
		for p, page := range changed {
			if p != "docs/intro.md" {
				assert.True(t, page.Unchanged, p)
				assert.Empty(t, page.Body, p)
				assert.Contains(t, page.URL, next, "the link follows the new commit")
			}
		}
	})

	t.Run("page cap", func(t *testing.T) {
		pages, crawl, err := crawlGit(t, g, CrawlOptions{Cap: 2})
		require.NoError(t, err)
		assert.Len(t, pages, 2)
		assert.True(t, crawl.Capped)
		assert.True(t, crawl.Complete)
	})

	t.Run("a clone past the disk limit fails", func(t *testing.T) {
		defer test.MockVariableValue(&GitMaxDisk, 1)()
		defer test.MockVariableValue(&gitDiskEvery, time.Hour)() // the size checked when the clone ends, not while it runs
		_, _, err := crawlGit(t, g, CrawlOptions{Cap: 100})
		var addr *AddressError
		require.ErrorAs(t, err, &addr)
		assert.Contains(t, addr.Msg, "stopped at 0 MiB on disk, before the clone finished")
	})

	t.Run("time limit before the clone fails", func(t *testing.T) {
		defer test.MockVariableValue(&GitTimeLimit, time.Nanosecond)()
		_, _, err := crawlGit(t, g, CrawlOptions{Cap: 100})
		var addr *AddressError
		require.ErrorAs(t, err, &addr)
		assert.Contains(t, addr.Msg, "before the clone finished")
	})

	t.Run("missing branch and folder fail", func(t *testing.T) {
		nope, err := NewGit(cloneURL, "nope", "", nil, t.TempDir())
		require.NoError(t, err)
		_, _, err = crawlGit(t, nope, CrawlOptions{Cap: 10})
		var addr *AddressError
		require.ErrorAs(t, err, &addr)
		assert.Contains(t, addr.Msg, "has no branch nope")
		_, err = nope.Test(t.Context())
		require.ErrorAs(t, err, &addr)

		missing, err := NewGit(cloneURL, "main", "manuals", nil, t.TempDir())
		require.NoError(t, err)
		_, _, err = crawlGit(t, missing, CrawlOptions{Cap: 10})
		require.ErrorAs(t, err, &addr)
		assert.Contains(t, addr.Msg, "has no folder manuals on branch main")
	})

	t.Run("shutdown", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := g.Crawl(ctx, CrawlOptions{Cap: 10}, func(*Page) error { return nil })
		assert.ErrorIs(t, err, context.Canceled)
	})
}

func TestGitAddressBranchFolder(t *testing.T) {
	for _, bad := range []string{
		"ssh://git@example.com/a.git", "git://example.com/a.git", "file:///srv/a.git", "git@example.com:a/b.git",
		"https://user:pass@example.com/a.git", "https://example.com/a.git?x=1", "https://example.com/a.git#main", "/srv/a.git",
	} {
		_, err := ParseGitAddress(bad)
		assert.Error(t, err, bad)
		_, err = NewGit(bad, "", "", nil, t.TempDir())
		assert.Error(t, err, bad)
	}
	u, err := ParseGitAddress(" https://Example.com:443/org/repo.git ")
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/org/repo.git", u.String())

	for _, bad := range []string{"-x", "a..b", "a b", "feature/", "/main", "x.lock", "a@{1}", ".hidden", "a/.b", "a~1"} {
		_, err := CheckBranch(bad)
		assert.Error(t, err, bad)
	}
	b, err := CheckBranch(" feature/docs-2 ")
	require.NoError(t, err)
	assert.Equal(t, "feature/docs-2", b)

	for _, bad := range []string{"../", "..", "docs/../..", "./docs", `docs\sub`, "a\nb"} {
		_, err := CleanFolder(bad)
		assert.Error(t, err, bad)
	}
	for in, want := range map[string]string{"": "", "/": "", "/docs/": "docs", "docs//user guide/": "docs/user guide"} {
		got, err := CleanFolder(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	_, err = NewGit("https://example.com/a.git", "", "", &Login{Kind: LoginBasic, Username: "u", Password: "p"}, t.TempDir())
	assert.Error(t, err, "a git source takes a token")
}

func TestGitPageURL(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	assert.Equal(t, "https://github.com/ansible/ansible-documentation/blob/"+sha+"/docs/a%20b.md",
		GitPageURL("https://github.com/ansible/ansible-documentation.git", sha, "docs/a b.md"))
	assert.Equal(t, "https://gitlab.com/group/sub/repo/-/blob/"+sha+"/README.md",
		GitPageURL("https://gitlab.com/group/sub/repo.git/", sha, "README.md"))
	assert.Equal(t, "https://gitlab.example.com/g/r/-/blob/"+sha+"/x.md", GitPageURL("https://gitlab.example.com/g/r", sha, "x.md"))
	assert.Equal(t, "http://127.0.0.1:3000/tj/docs/src/commit/"+sha+"/guide/%23one.md",
		GitPageURL("http://127.0.0.1:3000/tj/docs.git", sha, "guide/#one.md"))
	assert.Equal(t, "https://codeberg.org/forgejo/docs/src/commit/"+sha+"/docs/intro.md",
		GitPageURL("https://codeberg.org/forgejo/docs", sha, "docs/intro.md"))
}
