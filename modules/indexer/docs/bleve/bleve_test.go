// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package bleve

import (
	"strings"
	"testing"

	"gitea.dev/modules/indexer/docs/internal"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDocsIndexer(t *testing.T) {
	dir := t.TempDir()
	idx := NewIndexer(dir)
	_, err := idx.Init(t.Context())
	require.NoError(t, err)
	epoch := idx.Epoch()
	assert.NotEmpty(t, epoch)

	repo1, repo2 := internal.Scope{Kind: internal.ScopeRepo, ID: 1}, internal.Scope{Kind: internal.ScopeRepo, ID: 2}
	long := strings.Repeat("filler words here ", 20000) + "needle at the end"
	require.NoError(t, idx.Replace(t.Context(),
		&internal.Entry{Scope: repo1, Source: internal.SourceDrive, Key: "1", Gen: 3, Title: "guides/release-checklist.pdf", Parts: []internal.Part{
			{Page: 1, Text: "Introduction"},
			{Page: 2, Text: ""},
			{Page: 3, Text: "Start the rollback when the check stays red. Größe rollback."},
		}},
		&internal.Entry{Scope: repo1, Source: internal.SourceDrive, Key: "2", Gen: 1, Title: "screenshots/rollback-dashboard.png"},
		&internal.Entry{Scope: repo1, Source: internal.SourceDrive, Key: "3", Gen: 1, Title: "notes.md", Parts: []internal.Part{{Text: long}}},
		&internal.Entry{Scope: repo2, Source: internal.SourceDrive, Key: "9", Gen: 1, Title: "other.md", Parts: []internal.Part{{Text: "rollback in another repo"}}},
	))

	search := func(scope internal.Scope, kw string) *internal.Result {
		res, err := idx.Search(t.Context(), &internal.SearchOptions{Areas: []internal.Area{{Scope: scope}}, Keyword: kw, Limit: 10})
		require.NoError(t, err)
		return res
	}

	res := search(repo1, "rollback")
	require.Equal(t, 2, res.Total)
	keys := []string{res.Hits[0].Key, res.Hits[1].Key}
	assert.ElementsMatch(t, []string{"1", "2"}, keys)
	for _, h := range res.Hits {
		switch h.Key {
		case "1":
			assert.Equal(t, int64(3), h.Gen)
			require.Len(t, h.Matches, 2)
			text := "Start the rollback when the check stays red. Größe rollback."
			for _, m := range h.Matches {
				assert.Equal(t, 2, m.Part)
				assert.Equal(t, 3, m.Page)
				assert.Equal(t, "rollback", text[m.Start:m.End])
			}
		case "2":
			assert.True(t, h.TitleMatch)
			assert.Empty(t, h.Matches)
		}
	}

	assert.Equal(t, 1, search(repo2, "rollback").Total, "another repo's entries never show")
	assert.Equal(t, 1, search(repo1, "checklist").Total, "names split at dots and underscores")
	assert.Equal(t, 1, search(repo1, "release-checklist.pdf").Total)
	assert.Equal(t, 0, search(internal.Scope{Kind: "user", ID: 1}, "rollback").Total)

	res = search(repo1, "needle")
	require.Len(t, res.Hits, 1)
	require.Len(t, res.Hits[0].Matches, 1)
	m := res.Hits[0].Matches[0]
	assert.Equal(t, "needle", long[m.Start:m.End])

	res = search(repo1, "filler")
	require.Len(t, res.Hits, 1)
	assert.Len(t, res.Hits[0].Matches, internal.MaxMatches)

	res = search(repo1, `"stays red"`)
	require.Len(t, res.Hits, 1)
	assert.Equal(t, "1", res.Hits[0].Key)
	assert.Zero(t, search(repo1, `"red stays"`).Total)

	require.NoError(t, idx.Replace(t.Context(),
		&internal.Entry{Scope: repo1, Source: internal.SourceArtifact, Key: "5", Gen: 1, Title: "report.html", Parts: []internal.Part{{Text: "rollback plan"}}},
		&internal.Entry{Scope: repo1, Source: internal.SourceNodeArtifact, Key: "6", Gen: 1, Title: "node.md", Parts: []internal.Part{{Text: "rollback log"}}},
	))
	bySources := func(sources ...string) int {
		res, err := idx.Search(t.Context(), &internal.SearchOptions{Areas: []internal.Area{{Scope: repo1, Sources: sources}}, Keyword: "rollback", Limit: 1})
		require.NoError(t, err)
		return res.Total
	}
	assert.Equal(t, 2, bySources(internal.SourceDrive), "other sources' entries aren't counted")
	assert.Equal(t, 3, bySources(internal.SourceDrive, internal.SourceArtifact))
	assert.Equal(t, 4, bySources(internal.SourceDrive, internal.SourceArtifact, internal.SourceNodeArtifact))

	source7 := internal.Scope{Kind: internal.ScopeSource, ID: 7}
	require.NoError(t, idx.Replace(t.Context(), &internal.Entry{Scope: source7, Source: internal.SourcePage, Key: "5", Gen: 2, Title: "Runbook", Parts: []internal.Part{{Text: "rollback steps"}}}))
	res, err = idx.Search(t.Context(), &internal.SearchOptions{Areas: []internal.Area{
		{Scope: repo1, Sources: []string{internal.SourceDrive}}, {Scope: source7},
	}, Keyword: "rollback", Limit: 10})
	require.NoError(t, err)
	require.Equal(t, 3, res.Total, "areas add up, each with its own sources")
	scopes := map[string]internal.Scope{}
	for _, h := range res.Hits {
		scopes[h.Source+"/"+h.Key] = h.Scope
	}
	assert.Equal(t, map[string]internal.Scope{"drive/1": repo1, "drive/2": repo1, "page/5": source7}, scopes, "hits carry their scope")
	res, err = idx.Search(t.Context(), &internal.SearchOptions{Keyword: "rollback", Limit: 10})
	require.NoError(t, err)
	assert.Zero(t, res.Total, "no areas match nothing")
	require.NoError(t, idx.DeleteScope(t.Context(), source7))

	require.NoError(t, idx.Delete(t.Context(), repo1, internal.SourceArtifact, "5", "6"))
	assert.Equal(t, 3, bySources(), "a delete reaches only its source")
	require.NoError(t, idx.Delete(t.Context(), repo1, internal.SourceNodeArtifact, "6"))
	assert.Equal(t, 2, bySources())

	require.NoError(t, idx.Replace(t.Context(), &internal.Entry{Scope: repo1, Source: internal.SourceDrive, Key: "1", Gen: 4, Title: "guides/release-checklist.pdf"}))
	assert.Equal(t, 1, search(repo1, "rollback").Total, "replacing drops the old text")
	require.NoError(t, idx.Delete(t.Context(), repo1, internal.SourceDrive, "2"))
	assert.Zero(t, search(repo1, "rollback").Total)
	require.NoError(t, idx.DeleteScope(t.Context(), repo1))
	assert.Zero(t, search(repo1, "needle").Total)
	assert.Equal(t, 1, search(repo2, "rollback").Total)

	idx.Close()
	idx = NewIndexer(dir)
	existed, err := idx.Init(t.Context())
	require.NoError(t, err)
	assert.True(t, existed)
	assert.Equal(t, epoch, idx.Epoch(), "reopening keeps the epoch")
	idx.Close()
}

// TestDocsIndexerNamesAndAge: text splits code names at "." and "_" as titles do, keeping match offsets those of the
// text, and of equal scores the newest entry comes first.
func TestDocsIndexerNamesAndAge(t *testing.T) {
	idx := NewIndexer(t.TempDir())
	_, err := idx.Init(t.Context())
	require.NoError(t, err)
	defer idx.Close()
	repo := internal.Scope{Kind: internal.ScopeRepo, ID: 1}
	text := "call docs_search after turn.completed in services/anorak/history_search.go"
	require.NoError(t, idx.Replace(t.Context(),
		&internal.Entry{Scope: repo, Source: internal.SourceTask, Key: "1", Gen: 1, Updated: 100, Title: "old", Parts: []internal.Part{{Page: 1, Text: text}}},
		&internal.Entry{Scope: repo, Source: internal.SourceTask, Key: "2", Gen: 1, Updated: 200, Title: "new", Parts: []internal.Part{{Page: 1, Text: text}}},
	))
	for _, word := range []string{"search", "completed", "anorak", "history", "go"} {
		res, err := idx.Search(t.Context(), &internal.SearchOptions{Areas: []internal.Area{{Scope: repo}}, Keyword: word, Limit: 10})
		require.NoError(t, err)
		require.Len(t, res.Hits, 2, word)
		assert.Equal(t, "2", res.Hits[0].Key, "of equal scores, the newest first")
		require.NotEmpty(t, res.Hits[0].Matches, word)
		m := res.Hits[0].Matches[0]
		assert.Equal(t, word, text[m.Start:m.End], "a match's offsets are the text's")
	}
}
