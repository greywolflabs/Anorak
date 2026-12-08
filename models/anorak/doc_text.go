// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
	"xorm.io/xorm"
)

// A Drive file's text, read once per revision, and the search index's work list
// (issue 482, docs/anorak/design.md "Docs and artifacts").

type DocTextState string

const (
	DocTextFound    DocTextState = "text"
	DocTextNone     DocTextState = "none" // no text found: a scan, or an empty file
	DocTextFailed   DocTextState = "failed"
	maxDocTextRows               = 100 // parts inserted at once, and their text in bytes, for the database's statement limits
	maxDocTextBytes              = 1024 * 1024
)

// DocText is how reading a revision's text went. No row means not read yet, or a type without text.
type DocText struct {
	RevisionID  int64              `xorm:"pk"`
	RepoID      int64              `xorm:"INDEX NOT NULL"`
	DocID       int64              `xorm:"INDEX NOT NULL"`
	State       DocTextState       `xorm:"VARCHAR(8) NOT NULL"`
	Pages       int                `xorm:"NOT NULL DEFAULT 0"` // a PDF's page count
	Cut         bool               `xorm:"NOT NULL DEFAULT false"`
	Error       string             `xorm:"VARCHAR(32) NOT NULL DEFAULT ''"` // a text.Reason* when failed
	Extractor   int                `xorm:"NOT NULL"`                        // the extractors' version
	MaxText     int64              `xorm:"NOT NULL"`                        // the limit it was read with
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*DocText) TableName() string { return "anorak_doc_text" }

// DocTextPart is a piece of a revision's text: a PDF page, or a stretch of a longer text (Page 0). Parts are
// numbered from 0, as the search index counts them.
type DocTextPart struct {
	ID         int64  `xorm:"pk autoincr"`
	RevisionID int64  `xorm:"UNIQUE(part) NOT NULL"`
	RepoID     int64  `xorm:"INDEX NOT NULL"`
	Part       int    `xorm:"UNIQUE(part) NOT NULL"`
	Page       int    `xorm:"NOT NULL DEFAULT 0"`
	Text       string `xorm:"LONGTEXT NOT NULL"`
}

func (*DocTextPart) TableName() string { return "anorak_doc_text_part" }

// DocSearch is a Drive file's or artifact's place in the search index. Every change to what is indexed (content, path, delete)
// bumps Gen in its transaction; DoneGen is the Gen the index holds, set only by FinishDocSearch. A deleted file's row
// stays until its entry is gone.
type DocSearch struct {
	DocID   int64 `xorm:"pk"`
	OwnerID int64 `xorm:"INDEX NOT NULL DEFAULT 0"` // the person's, for their own Drive's docs only
	RepoID  int64 `xorm:"INDEX NOT NULL"`
	Gen     int64 `xorm:"NOT NULL"`
	DoneGen int64 `xorm:"INDEX NOT NULL DEFAULT 0"`
	Deleted bool  `xorm:"NOT NULL DEFAULT false"`
	Refresh bool  `xorm:"NOT NULL DEFAULT false"` // its text is read again, while search keeps showing the entry it has
}

func (*DocSearch) TableName() string { return "anorak_doc_search" }

func init() {
	db.RegisterModel(new(DocText))
	db.RegisterModel(new(DocTextPart))
	db.RegisterModel(new(DocSearch))
}

// DocsRemoved is called once a deleted repo's or person's blobs are gone, for the search index to catch up; services
// set it.
var DocsRemoved func()

// Scope is the Drive of the row's doc.
func (s *DocSearch) Scope() DocScope { return DocScope{OwnerID: s.OwnerID, RepoID: s.RepoID} }

// GetDocText returns how reading a revision's text went, nil when it hasn't been read.
func GetDocText(ctx context.Context, revisionID int64) (*DocText, error) {
	t, has, err := db.Get[DocText](ctx, builder.Eq{"revision_id": revisionID})
	if err != nil || !has {
		return nil, err
	}
	return t, nil
}

// GetDocTextsByRevisionIDs maps how reading revisions' text went, leaving out those not read.
func GetDocTextsByRevisionIDs(ctx context.Context, ids []int64) (map[int64]*DocText, error) {
	texts := make(map[int64]*DocText, len(ids))
	if len(ids) == 0 {
		return texts, nil
	}
	return texts, db.GetEngine(ctx).In("revision_id", ids).Find(&texts)
}

// ListDocsWithoutText lists a Drive's files whose latest revision has no searchable text (none or failed), by path, at
// most limit of them, and how many there are.
func ListDocsWithoutText(ctx context.Context, scope DocScope, limit int) ([]*Doc, int64, error) {
	cond := scope.Cond("anorak_doc").And(builder.Eq{"anorak_doc.kind": docs.KindDoc}, builder.In("anorak_doc_text.state", DocTextNone, DocTextFailed))
	join := func() *xorm.Session {
		return db.GetEngine(ctx).Table("anorak_doc").Join("INNER", "anorak_doc_text", "anorak_doc_text.revision_id = anorak_doc.latest_revision_id").Where(cond)
	}
	n, err := join().Count()
	if err != nil || n == 0 {
		return nil, n, err
	}
	var list []*Doc
	return list, n, join().Asc("anorak_doc.lower_path").Limit(limit).Select("anorak_doc.*").Find(&list)
}

// GetDocTextParts returns a revision's parts in order, or only the numbered ones when given.
func GetDocTextParts(ctx context.Context, revisionID int64, parts ...int) ([]*DocTextPart, error) {
	sess := db.GetEngine(ctx).Where(builder.Eq{"revision_id": revisionID})
	if len(parts) > 0 {
		sess = sess.In("part", parts)
	}
	list := make([]*DocTextPart, 0, 8)
	return list, sess.Asc("part").Find(&list)
}

// ListDocTextParts returns up to limit of a revision's parts in order from part from on, only those on pages pageFrom
// to pageTo when pageFrom is set.
func ListDocTextParts(ctx context.Context, revisionID int64, from, pageFrom, pageTo, limit int) ([]*DocTextPart, error) {
	cond := builder.Eq{"revision_id": revisionID}.And(builder.Gte{"part": from})
	if pageFrom > 0 {
		cond = cond.And(builder.Between{Col: "page", LessVal: pageFrom, MoreVal: pageTo})
	}
	list := make([]*DocTextPart, 0, limit)
	return list, db.GetEngine(ctx).Where(cond).Asc("part").Limit(limit).Find(&list)
}

// FindDocTextBySHA returns a kept revision of the doc with this content whose text was read with the given extractors
// and limit, nil when there is none, so a restore doesn't read the same file again.
func FindDocTextBySHA(ctx context.Context, docID int64, sha256 string, extractor int, maxText int64) (*DocText, error) {
	var t DocText
	has, err := db.GetEngine(ctx).Table("anorak_doc_text").
		Join("INNER", "anorak_doc_revision", "anorak_doc_revision.id = anorak_doc_text.revision_id").
		Where(builder.Eq{"anorak_doc_revision.doc_id": docID, "anorak_doc_revision.sha256": sha256, "anorak_doc_text.extractor": extractor, "anorak_doc_text.max_text": maxText}).
		Select("anorak_doc_text.*").Get(&t)
	if err != nil || !has {
		return nil, err
	}
	return &t, nil
}

// SaveDocText keeps a revision's text, replacing what it had, unless the revision was deleted meanwhile.
func SaveDocText(ctx context.Context, t *DocText, parts []*DocTextPart) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		if has, err := db.GetEngine(ctx).ID(t.RevisionID).Exist(new(DocRevision)); err != nil || !has {
			return err
		}
		if err := deleteDocTexts(ctx, builder.Eq{"revision_id": t.RevisionID}); err != nil {
			return err
		}
		if err := db.Insert(ctx, t); err != nil {
			return err
		}
		for i, p := range parts {
			p.RevisionID, p.RepoID, p.Part = t.RevisionID, t.RepoID, i
		}
		for len(parts) > 0 {
			n, size := 0, 0
			for n < len(parts) && n < maxDocTextRows && (n == 0 || size+len(parts[n].Text) <= maxDocTextBytes) {
				size += len(parts[n].Text)
				n++
			}
			if _, err := db.GetEngine(ctx).Insert(parts[:n]); err != nil {
				return err
			}
			parts = parts[n:]
		}
		return nil
	})
}

func deleteDocTexts(ctx context.Context, cond builder.Cond) error {
	if _, err := db.GetEngine(ctx).Where(cond).Delete(new(DocTextPart)); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).Where(cond).Delete(new(DocText))
	return err
}

// BumpDocSearch records, in the transaction of a change to what the index holds of these docs, that they need
// indexing again.
func BumpDocSearch(ctx context.Context, scope DocScope, docIDs ...int64) error {
	for _, id := range docIDs {
		n, err := db.GetEngine(ctx).Where(builder.Eq{"doc_id": id}).Incr("gen").Cols("deleted").Update(&DocSearch{Deleted: false})
		if err != nil {
			return err
		}
		if n == 0 {
			row := &DocSearch{DocID: id, RepoID: scope.RepoID, Gen: 1}
			if scope.Personal() {
				row.OwnerID = scope.OwnerID
			}
			if err := db.Insert(ctx, row); err != nil {
				return err
			}
		}
	}
	return nil
}

// MarkDocSearchDeleted records, in the transaction that takes docs out of search, that the index must drop them.
func MarkDocSearchDeleted(ctx context.Context, docIDs ...int64) error {
	return markDocSearchDeleted(ctx, builder.In("doc_id", docIDs))
}

func markDocSearchDeleted(ctx context.Context, cond builder.Cond) error {
	_, err := db.GetEngine(ctx).Where(cond).Incr("gen").Cols("deleted").Update(&DocSearch{Deleted: true})
	return err
}

// GetDocSearch returns a doc's row, nil when it has none.
func GetDocSearch(ctx context.Context, docID int64) (*DocSearch, error) {
	s, has, err := db.Get[DocSearch](ctx, builder.Eq{"doc_id": docID})
	if err != nil || !has {
		return nil, err
	}
	return s, nil
}

// GetDocSearches maps docs' rows by doc ID.
func GetDocSearches(ctx context.Context, docIDs []int64) (map[int64]*DocSearch, error) {
	rows := make(map[int64]*DocSearch, len(docIDs))
	if len(docIDs) == 0 {
		return rows, nil
	}
	return rows, db.GetEngine(ctx).In("doc_id", docIDs).Find(&rows)
}

// FinishDocSearch records that the index holds gen of the doc, unless a change bumped it since: then it answers false
// and the doc needs indexing again.
func FinishDocSearch(ctx context.Context, docID, gen int64) (bool, error) {
	n, err := db.GetEngine(ctx).Where(builder.Eq{"doc_id": docID, "gen": gen}).Cols("done_gen", "refresh").Update(&DocSearch{DoneGen: gen})
	return n > 0, err
}

// MarkDocSearchRefresh marks docs whose text needs reading again, until FinishDocSearch.
func MarkDocSearchRefresh(ctx context.Context, docIDs []int64) error {
	if len(docIDs) == 0 {
		return nil
	}
	_, err := db.GetEngine(ctx).In("doc_id", docIDs).Cols("refresh").Update(&DocSearch{Refresh: true})
	return err
}

// DropDocSearch removes the row of a deleted doc once the index holds nothing of it, unless a change bumped it since.
func DropDocSearch(ctx context.Context, docID, gen int64) (bool, error) {
	n, err := db.GetEngine(ctx).Where(builder.Eq{"doc_id": docID, "gen": gen}).Delete(new(DocSearch))
	return n > 0, err
}

// ListDocSearchBehind lists, in ID order after afterID, docs whose index entry lags behind or needs a refresh.
func ListDocSearchBehind(ctx context.Context, afterID int64, limit int) ([]int64, error) {
	var ids []int64
	return ids, db.GetEngine(ctx).Table("anorak_doc_search").Where("doc_id > ? AND (done_gen < gen OR refresh = ?)", afterID, true).
		Asc("doc_id").Limit(limit).Cols("doc_id").Find(&ids)
}

// ResetDocSearch marks every doc and outside source page as not indexed, for a new or replaced index.
func ResetDocSearch(ctx context.Context) error {
	if _, err := db.GetEngine(ctx).Where("done_gen <> 0").Cols("done_gen").Update(&DocSearch{DoneGen: 0}); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).Where("done_gen <> 0").Cols("done_gen").Update(&DocSourcePage{DoneGen: 0})
	return err
}

// ListDocsWithoutSearch lists Drive docs and artifacts, by ID after afterID, that have no row yet: from before search, or a crash.
func ListDocsWithoutSearch(ctx context.Context, afterID int64, limit int) ([]*Doc, error) {
	var list []*Doc
	return list, db.GetEngine(ctx).Table("anorak_doc").
		Join("LEFT", "anorak_doc_search", "anorak_doc_search.doc_id = anorak_doc.id").
		Where(builder.Gt{"anorak_doc.id": afterID}.And(builder.IsNull{"anorak_doc_search.doc_id"}, builder.Neq{"anorak_doc.kind": docs.KindBin})).
		Asc("anorak_doc.id").Limit(limit).Select("anorak_doc.*").Find(&list)
}

// ListDocsWithOldText lists Drive docs and artifacts, by ID after afterID, whose latest revision's text was read by older
// extractors or with another limit.
func ListDocsWithOldText(ctx context.Context, afterID int64, limit, extractor int, maxText int64) ([]*Doc, error) {
	var list []*Doc
	return list, db.GetEngine(ctx).Table("anorak_doc").
		Join("INNER", "anorak_doc_text", "anorak_doc_text.revision_id = anorak_doc.latest_revision_id").
		Where(builder.Gt{"anorak_doc.id": afterID}.And(builder.Neq{"anorak_doc.kind": docs.KindBin}).
			And(builder.Neq{"anorak_doc_text.extractor": extractor}.Or(builder.Neq{"anorak_doc_text.max_text": maxText}))).
		Asc("anorak_doc.id").Limit(limit).Select("anorak_doc.*").Find(&list)
}
