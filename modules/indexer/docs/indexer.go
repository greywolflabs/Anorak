// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package docs is the keyword index of searchable items, the Drive's files first
//. Its interface is in internal, its bleve backend in bleve.
package docs

import (
	"gitea.dev/modules/indexer/docs/bleve"
	"gitea.dev/modules/indexer/docs/internal"
)

type (
	Indexer       = internal.Indexer
	Scope         = internal.Scope
	Area          = internal.Area
	Part          = internal.Part
	Entry         = internal.Entry
	SearchOptions = internal.SearchOptions
	Match         = internal.Match
	Hit           = internal.Hit
	Result        = internal.Result
)

const (
	ScopeRepo          = internal.ScopeRepo
	ScopeUser          = internal.ScopeUser
	ScopeSource        = internal.ScopeSource
	SourceDrive        = internal.SourceDrive
	SourceArtifact     = internal.SourceArtifact
	SourceNodeArtifact = internal.SourceNodeArtifact
	SourcePage         = internal.SourcePage
	SourceTask         = internal.SourceTask
	SourceIssue        = internal.SourceIssue
	SourcePull         = internal.SourcePull
)

// NewBleveIndexer is the index in a bleve folder, which Init opens or creates.
func NewBleveIndexer(dir string) Indexer { return bleve.NewIndexer(dir) }
