// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package bleve

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"gitea.dev/modules/indexer/docs/internal"
	indexer_internal "gitea.dev/modules/indexer/internal"
	inner_bleve "gitea.dev/modules/indexer/internal/bleve"
	"gitea.dev/modules/json"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/analysis/analyzer/custom"
	"github.com/blevesearch/bleve/v2/analysis/analyzer/keyword"
	"github.com/blevesearch/bleve/v2/analysis/char/regexp"
	"github.com/blevesearch/bleve/v2/analysis/token/lowercase"
	"github.com/blevesearch/bleve/v2/analysis/token/unicodenorm"
	"github.com/blevesearch/bleve/v2/analysis/tokenizer/unicode"
	"github.com/blevesearch/bleve/v2/mapping"
	"github.com/blevesearch/bleve/v2/search"
	"github.com/blevesearch/bleve/v2/search/query"
	"github.com/google/uuid"
)

const (
	docsIndexerAnalyzer      = "anorakDocsIndexer"
	titleAnalyzer            = "anorakDocsTitle"
	nameSeparatorsName       = "anorakDocsNameSeparators"
	docsIndexerDocType       = "anorakDocsIndexerDocType"
	docsIndexerLatestVersion = 2 // 2: text splits names at "." and "_", entries keep when they were updated
	unicodeNormalizeName     = "unicodeNormalize"
	epochFilename            = "anorak_epoch"
	partSeparator            = "\n\n"
	maxBatchSize             = 16
)

// document is an entry as bleve stores it: one per item, its parts joined into Content. Parts holds each part's byte
// offset in Content, its length and its page, so a match location maps back to a part.
type document struct {
	Scope   string `json:"scope"`
	Source  string `json:"source"`
	Key     string `json:"key"`
	Gen     int64  `json:"gen"`
	Updated int64  `json:"updated"`
	Title   string `json:"title"`
	Content string `json:"content"`
	Parts   string `json:"parts"`
}

// Type returns the document type, for bleve's mapping.Classifier interface.
func (*document) Type() string { return docsIndexerDocType }

type partSpan struct {
	Offset, Length, Page int
}

func generateMapping() (mapping.IndexMapping, error) {
	m := bleve.NewIndexMapping()
	docMapping := bleve.NewDocumentMapping()

	keywordField := bleve.NewKeywordFieldMapping()
	keywordField.Store = false
	keywordField.IncludeInAll = false
	docMapping.AddFieldMappingsAt("scope", keywordField)

	storedKeyword := bleve.NewKeywordFieldMapping()
	storedKeyword.IncludeInAll = false
	docMapping.AddFieldMappingsAt("source", storedKeyword)
	docMapping.AddFieldMappingsAt("key", storedKeyword)

	gen := bleve.NewNumericFieldMapping()
	gen.Index = false
	gen.IncludeInAll = false
	docMapping.AddFieldMappingsAt("gen", gen)
	updated := bleve.NewNumericFieldMapping()
	updated.Store = false
	updated.IncludeInAll = false
	docMapping.AddFieldMappingsAt("updated", updated) // for the sort: of equal scores, the newest first

	text := bleve.NewTextFieldMapping()
	text.Store = false
	text.IncludeInAll = false
	text.IncludeTermVectors = true // match locations, for snippets
	docMapping.AddFieldMappingsAt("content", text)
	title := bleve.NewTextFieldMapping()
	title.Store = false
	title.IncludeInAll = false
	title.IncludeTermVectors = true
	title.Analyzer = titleAnalyzer
	docMapping.AddFieldMappingsAt("title", title)

	parts := bleve.NewTextFieldMapping()
	parts.Index = false
	parts.IncludeInAll = false
	parts.Analyzer = keyword.Name
	docMapping.AddFieldMappingsAt("parts", parts)

	if err := m.AddCustomTokenFilter(unicodeNormalizeName, map[string]any{
		"type": unicodenorm.Name,
		"form": unicodenorm.NFC,
	}); err != nil {
		return nil, err
	}
	// "release-notes_v2.md" is found by "notes" or "md", "docs_search" by "search": Unicode word breaking keeps letters
	// around "." and "_" together. One byte for one, so match offsets stay those of the text.
	if err := m.AddCustomCharFilter(nameSeparatorsName, map[string]any{
		"type":    regexp.Name,
		"regexp":  `[._]`,
		"replace": " ",
	}); err != nil {
		return nil, err
	}
	if err := m.AddCustomAnalyzer(docsIndexerAnalyzer, map[string]any{
		"type":          custom.Name,
		"char_filters":  []string{nameSeparatorsName},
		"tokenizer":     unicode.Name,
		"token_filters": []string{unicodeNormalizeName, lowercase.Name},
	}); err != nil {
		return nil, err
	}
	if err := m.AddCustomAnalyzer(titleAnalyzer, map[string]any{
		"type":          custom.Name,
		"char_filters":  []string{nameSeparatorsName},
		"tokenizer":     unicode.Name,
		"token_filters": []string{unicodeNormalizeName, lowercase.Name},
	}); err != nil {
		return nil, err
	}
	m.DefaultAnalyzer = docsIndexerAnalyzer
	m.AddDocumentMapping(docsIndexerDocType, docMapping)
	m.AddDocumentMapping("_all", bleve.NewDocumentDisabledMapping())
	m.DefaultMapping = bleve.NewDocumentDisabledMapping()
	return m, nil
}

var _ internal.Indexer = &Indexer{}

// Indexer is the bleve backend of the docs index, one index for every scope.
type Indexer struct {
	inner                    *inner_bleve.Indexer
	indexer_internal.Indexer // not inner_bleve.Indexer itself, which exposes too much
	dir                      string
	epoch                    string
}

// NewIndexer creates a bleve docs indexer at indexDir, which Init opens or creates.
func NewIndexer(indexDir string) *Indexer {
	inner := inner_bleve.NewIndexer(indexDir, docsIndexerLatestVersion, generateMapping)
	return &Indexer{Indexer: inner, inner: inner, dir: indexDir}
}

// Init opens the index, or creates it with a new epoch.
func (b *Indexer) Init(ctx context.Context) (bool, error) {
	existed, err := b.inner.Init(ctx)
	if err != nil {
		return false, err
	}
	path := filepath.Join(b.dir, epochFilename)
	if existed {
		data, err := os.ReadFile(path)
		if err == nil && uuid.Validate(strings.TrimSpace(string(data))) == nil {
			b.epoch = strings.TrimSpace(string(data))
			return true, nil
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	b.epoch = uuid.NewString()
	return existed, os.WriteFile(path, []byte(b.epoch), 0o600)
}

func (b *Indexer) Epoch() string { return b.epoch }

func scopeTerm(s internal.Scope) string {
	return s.Kind + ":" + strconv.FormatInt(s.ID, 10)
}

func docID(s internal.Scope, source, key string) string {
	return scopeTerm(s) + "/" + source + "/" + key
}

// idScope is the scope a document ID names, as the scope field isn't stored.
func idScope(id string) internal.Scope {
	term, _, _ := strings.Cut(id, "/")
	kind, n, _ := strings.Cut(term, ":")
	scopeID, _ := strconv.ParseInt(n, 10, 64)
	return internal.Scope{Kind: kind, ID: scopeID}
}

func termQuery(term, field string) *query.TermQuery {
	q := bleve.NewTermQuery(term)
	q.SetField(field)
	return q
}

func (b *Indexer) Replace(_ context.Context, entries ...*internal.Entry) error {
	batch := inner_bleve.NewFlushingBatch(b.inner.Indexer, maxBatchSize)
	for _, e := range entries {
		var content strings.Builder
		spans := make([]partSpan, 0, len(e.Parts))
		for i, p := range e.Parts {
			if i > 0 {
				content.WriteString(partSeparator)
			}
			spans = append(spans, partSpan{Offset: content.Len(), Length: len(p.Text), Page: p.Page})
			content.WriteString(p.Text)
		}
		parts, err := json.Marshal(spans)
		if err != nil {
			return err
		}
		doc := &document{
			Scope: scopeTerm(e.Scope), Source: e.Source, Key: e.Key, Gen: e.Gen, Updated: e.Updated,
			Title: e.Title, Content: content.String(), Parts: string(parts),
		}
		if err := batch.Index(docID(e.Scope, e.Source, e.Key), doc); err != nil {
			return err
		}
	}
	return batch.Flush()
}

func (b *Indexer) Delete(_ context.Context, scope internal.Scope, source string, keys ...string) error {
	batch := inner_bleve.NewFlushingBatch(b.inner.Indexer, maxBatchSize)
	for _, key := range keys {
		if err := batch.Delete(docID(scope, source, key)); err != nil {
			return err
		}
	}
	return batch.Flush()
}

func (b *Indexer) DeleteScope(ctx context.Context, scope internal.Scope) error {
	for {
		req := bleve.NewSearchRequestOptions(termQuery(scopeTerm(scope), "scope"), 1000, 0, false)
		result, err := b.inner.Indexer.SearchInContext(ctx, req)
		if err != nil {
			return err
		}
		if len(result.Hits) == 0 {
			return nil
		}
		batch := inner_bleve.NewFlushingBatch(b.inner.Indexer, maxBatchSize)
		for _, hit := range result.Hits {
			if err := batch.Delete(hit.ID); err != nil {
				return err
			}
		}
		if err := batch.Flush(); err != nil {
			return err
		}
	}
}

func keywordQuery(kw string) query.Query {
	if phrase, ok := strings.CutPrefix(kw, `"`); ok && len(phrase) > 1 && strings.HasSuffix(phrase, `"`) {
		phrase = strings.TrimSuffix(phrase, `"`)
		title := inner_bleve.MatchPhraseQuery(phrase, "title", titleAnalyzer, 0)
		title.SetBoost(2)
		return bleve.NewDisjunctionQuery(title, inner_bleve.MatchPhraseQuery(phrase, "content", docsIndexerAnalyzer, 0))
	}
	fuzziness := inner_bleve.GuessFuzzinessByKeyword(kw)
	title := inner_bleve.MatchAndQuery(kw, "title", titleAnalyzer, fuzziness)
	title.SetBoost(2)
	return bleve.NewDisjunctionQuery(title, inner_bleve.MatchAndQuery(kw, "content", docsIndexerAnalyzer, fuzziness))
}

func (b *Indexer) Search(ctx context.Context, opts *internal.SearchOptions) (*internal.Result, error) {
	areas := make([]query.Query, 0, len(opts.Areas))
	for _, a := range opts.Areas {
		area := []query.Query{termQuery(scopeTerm(a.Scope), "scope")}
		if len(a.Sources) > 0 {
			sources := make([]query.Query, 0, len(a.Sources))
			for _, s := range a.Sources {
				sources = append(sources, termQuery(s, "source"))
			}
			area = append(area, bleve.NewDisjunctionQuery(sources...))
		}
		areas = append(areas, bleve.NewConjunctionQuery(area...))
	}
	if len(areas) == 0 {
		return &internal.Result{}, nil
	}
	queries := []query.Query{bleve.NewDisjunctionQuery(areas...), keywordQuery(strings.TrimSpace(opts.Keyword))}
	req := bleve.NewSearchRequestOptions(bleve.NewConjunctionQuery(queries...), opts.Limit, opts.Skip, false)
	req.Fields = []string{"source", "key", "gen", "parts"}
	req.IncludeLocations = true
	req.SortBy([]string{"-_score", "-updated", "_id"})
	result, err := b.inner.Indexer.SearchInContext(ctx, req)
	if err != nil {
		return nil, err
	}
	res := &internal.Result{Total: int(result.Total), Hits: make([]*internal.Hit, 0, len(result.Hits))}
	for _, h := range result.Hits {
		source, _ := h.Fields["source"].(string)
		key, _ := h.Fields["key"].(string)
		gen, _ := h.Fields["gen"].(float64)
		hit := &internal.Hit{Scope: idScope(h.ID), Source: source, Key: key, Gen: int64(gen), Score: h.Score, TitleMatch: len(h.Locations["title"]) > 0}
		var spans []partSpan
		if s, _ := h.Fields["parts"].(string); s != "" {
			if err := json.Unmarshal([]byte(s), &spans); err != nil {
				return nil, err
			}
		}
		hit.Matches = matches(spans, h.Locations["content"])
		res.Hits = append(res.Hits, hit)
	}
	return res, nil
}

// matches maps content locations to part ranges, in text order, dropping any that don't fall inside a part.
func matches(spans []partSpan, locations search.TermLocationMap) []internal.Match {
	var list []internal.Match
	for _, locs := range locations {
		for _, l := range locs {
			start, end := int(l.Start), int(l.End)
			i := sort.Search(len(spans), func(i int) bool { return spans[i].Offset > start }) - 1
			if i < 0 || start-spans[i].Offset >= spans[i].Length {
				continue
			}
			s := spans[i]
			list = append(list, internal.Match{Part: i, Page: s.Page, Start: start - s.Offset, End: min(end-s.Offset, s.Length)})
		}
	}
	slices.SortFunc(list, func(a, b internal.Match) int {
		if a.Part != b.Part {
			return a.Part - b.Part
		}
		return a.Start - b.Start
	})
	list = slices.CompactFunc(list, func(a, b internal.Match) bool { return a.Part == b.Part && a.Start == b.Start })
	return list[:min(len(list), internal.MaxMatches)]
}
