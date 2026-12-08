// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package internal is the keyword index of searchable items, the Drive's files first
//; a person's library, outside sources and past tasks, issues
// and pull requests plug into the same index later.
package internal

import (
	"context"

	indexer_internal "gitea.dev/modules/indexer/internal"
)

// Scope is whose items an entry is: a search names the ones its caller has checked the reader may read.
type Scope struct {
	Kind string // ScopeRepo, ScopeUser or ScopeSource
	ID   int64
}

const (
	ScopeRepo   = "repo"   // a repo's Drive and artifacts, by repo ID
	ScopeUser   = "user"   // a person's own Drive, by user ID
	ScopeSource = "source" // an outside source's pages, by source ID
)

// Sources are who may read an entry, so a search names the ones its reader may see and counts nothing else. Drive
// files and artifacts are keyed by doc ID.
const (
	SourceDrive        = "drive"         // a repo's Drive files: its code readers
	SourceArtifact     = "artifact"      // artifacts of people's tasks: readers of the repo's tasks
	SourceNodeArtifact = "node_artifact" // artifacts of pipeline node tasks: readers of tasks and of the repo's Actions
	SourcePage         = "page"          // an outside source's pages, keyed by page ID
	SourceTask         = "task"          // people's tasks' conversations, keyed by task ID: readers of the repo's tasks
	SourceIssue        = "issue"         // a repo's issues, keyed by issue ID: readers of its issues
	SourcePull         = "pull"          // a repo's pull requests, keyed by issue ID: readers of its pull requests
)

// Part is a piece of an item's text: a PDF page, or a stretch of a longer text, which has no page.
type Part struct {
	Page int // 0 when the source has no pages
	Text string
}

// Entry is one item as it is indexed. Gen is the item's generation when it was read, so a reader can tell an entry
// that lags behind its item.
type Entry struct {
	Scope   Scope
	Source  string
	Key     string // unique within its scope and source
	Gen     int64
	Updated int64  // when the item last changed, as Unix seconds: of equal scores, the newest comes first
	Title   string // the item's name or path
	Parts   []Part
}

// Area is a scope's entries of some sources, all of the scope's when Sources is empty.
type Area struct {
	Scope   Scope
	Sources []string
}

// SearchOptions is a keyword search of some areas, none matching nothing. A keyword in double quotes is a phrase.
type SearchOptions struct {
	Areas   []Area
	Keyword string
	Skip    int
	Limit   int
}

// Match is where a keyword matched an item's text: a byte range of one part.
type Match struct {
	Part       int // index in the entry's Parts
	Page       int
	Start, End int
}

// Hit is a matching item, best first.
type Hit struct {
	Scope      Scope
	Source     string
	Key        string
	Gen        int64
	Score      float64
	TitleMatch bool
	Matches    []Match // in text order, at most MaxMatches
}

// Result is a page of hits and how many items match in all.
type Result struct {
	Total int
	Hits  []*Hit
}

// MaxMatches bounds the matches a hit reports, which is enough for its snippets.
const MaxMatches = 50

// Indexer is a backend of the index.
type Indexer interface {
	indexer_internal.Indexer
	// Replace indexes entries, each replacing whatever its scope, source and key held.
	Replace(ctx context.Context, entries ...*Entry) error
	Delete(ctx context.Context, scope Scope, source string, keys ...string) error
	DeleteScope(ctx context.Context, scope Scope) error
	Search(ctx context.Context, opts *SearchOptions) (*Result, error)
	// Epoch identifies this index's contents: a new or replaced index has a new one, so its reader republishes.
	Epoch() string
}
