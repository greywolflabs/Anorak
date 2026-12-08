// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"strconv"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// Outside sources of Drive search (issue 486, docs/anorak/design.md "Docs
// and artifacts"): a person's website, fetched into pages that their own Drive search and the repos they link it to
// search, a git repository read the same way, or a Kiwix library searched live. Every query a person's action makes
// keys by owner, so another person's source ID is no source.

type DocSourceState string

const (
	DocSourceNew      DocSourceState = "new"
	DocSourceFetching DocSourceState = "fetching"
	DocSourceOK       DocSourceState = "ok"      // fetched in full, or up to its page cap
	DocSourcePartial  DocSourceState = "partial" // stopped by the time limit or a shutdown: nothing was removed
	DocSourceFailed   DocSourceState = "failed"  // the address itself failed: nothing was removed
	DocSourceDeleted  DocSourceState = "deleted" // a tombstone until the index holds nothing of it
)

const (
	DocSourceRefreshDaily  = "daily"
	DocSourceRefreshWeekly = "weekly"
	DocSourceRefreshManual = "manual"
)

// DocSource is one outside source. A deleted one keeps its row with owner 0 until its index entries are gone.
type DocSource struct {
	ID              int64              `xorm:"pk autoincr"`
	OwnerID         int64              `xorm:"UNIQUE(owner_name) INDEX NOT NULL"`
	Name            string             `xorm:"VARCHAR(100) NOT NULL"`
	LowerName       string             `xorm:"VARCHAR(100) UNIQUE(owner_name) NOT NULL"`
	Kind            string             `xorm:"VARCHAR(16) NOT NULL"`
	Address         string             `xorm:"VARCHAR(2048) NOT NULL"`
	LoginKind       string             `xorm:"VARCHAR(8) NOT NULL DEFAULT ''"`
	LoginEnc        string             `xorm:"TEXT"`                             // secret.EncryptSecret of the login's JSON, never shown
	PageCap         int                `xorm:"NOT NULL"`                         // 0 for a library
	Books           string             `xorm:"TEXT"`                             // a library's chosen books' names as JSON, empty for its first ones
	Catalog         string             `xorm:"LONGTEXT"`                         // a library's books as its catalog last listed them, JSON
	Branch          string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"` // a git repository's, empty for its default branch
	Folder          string             `xorm:"VARCHAR(512) NOT NULL DEFAULT ''"` // a git repository's, empty for all of it
	HeadCommit      string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`  // a git repository's commit its pages were read at in full
	Refresh         string             `xorm:"VARCHAR(8) NOT NULL"`
	NextFetchUnix   timeutil.TimeStamp `xorm:"INDEX NOT NULL DEFAULT 0"` // 0 for manual
	State           DocSourceState     `xorm:"VARCHAR(16) INDEX NOT NULL"`
	Error           string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	LastFetchedUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	Pages           int                `xorm:"NOT NULL DEFAULT 0"` // a library's: the books its catalog lists
	Gen             int64              `xorm:"NOT NULL DEFAULT 1"` // bumped when the address or login changes, so a crawl of the old one stops
	Run             int64              `xorm:"NOT NULL DEFAULT 0"` // the latest crawl's number, which marks the pages it reached
	CreatedUnix     timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix     timeutil.TimeStamp `xorm:"updated"`
}

func (*DocSource) TableName() string { return "anorak_doc_source" }

// DocSourceKindKiwix is a Kiwix library, searched live (source.KindKiwix).
const DocSourceKindKiwix = "kiwix"

// DocSourceKindGit is a git repository, its text files read into pages (source.KindGit).
const DocSourceKindGit = "git"

// IsGit reports whether the source is a git repository.
func (s *DocSource) IsGit() bool { return s.Kind == DocSourceKindGit }

// IsLive reports whether the source is searched live, with no pages kept.
func (s *DocSource) IsLive() bool { return s.Kind == DocSourceKindKiwix }

// HasLogin reports whether the source sends a login; the login itself never leaves the service.
func (s *DocSource) HasLogin() bool { return s.LoginKind != "" }

// LockKey is the lock every write of the source and its pages holds.
func (s *DocSource) LockKey() string { return DocSourceLockKey(s.ID) }

func DocSourceLockKey(id int64) string { return "anorak_docs_source_" + strconv.FormatInt(id, 10) }

// DocSourceRepo links a source to a repo whose Drive search covers it.
type DocSourceRepo struct {
	ID          int64              `xorm:"pk autoincr"`
	SourceID    int64              `xorm:"UNIQUE(source_repo) NOT NULL"`
	RepoID      int64              `xorm:"UNIQUE(source_repo) INDEX NOT NULL"`
	LinkerID    int64              `xorm:"NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*DocSourceRepo) TableName() string { return "anorak_doc_source_repo" }

// DocSourcePage is one fetched page and how reading its text went. Gen is bumped with every change to what the index
// holds of it; DoneGen is the Gen the index holds.
type DocSourcePage struct {
	ID           int64              `xorm:"pk autoincr"`
	SourceID     int64              `xorm:"UNIQUE(source_path) NOT NULL"`
	Path         string             `xorm:"VARCHAR(512) UNIQUE(source_path) NOT NULL"` // the URL's path and query
	URL          string             `xorm:"VARCHAR(2048) NOT NULL"`
	Title        string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	MediaType    string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	SHA256       string             `xorm:"sha256 VARCHAR(64) NOT NULL DEFAULT ''"`
	ETag         string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	LastModified string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	FetchedUnix  timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	FetchError   string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"` // the latest fetch's, while the page keeps its last good text
	State        DocTextState       `xorm:"VARCHAR(8) NOT NULL"`
	Error        string             `xorm:"VARCHAR(32) NOT NULL DEFAULT ''"` // a text.Reason* when failed
	Cut          bool               `xorm:"NOT NULL DEFAULT false"`
	Extractor    int                `xorm:"NOT NULL DEFAULT 0"`
	MaxText      int64              `xorm:"NOT NULL DEFAULT 0"`
	Run          int64              `xorm:"NOT NULL DEFAULT 0"`
	Gen          int64              `xorm:"NOT NULL DEFAULT 1"`
	DoneGen      int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
}

func (*DocSourcePage) TableName() string { return "anorak_doc_source_page" }

// DocSourcePart is a piece of a page's text, numbered from 0 as the index counts them.
type DocSourcePart struct {
	ID     int64  `xorm:"pk autoincr"`
	PageID int64  `xorm:"UNIQUE(page_part) NOT NULL"`
	Part   int    `xorm:"UNIQUE(page_part) NOT NULL"`
	Page   int    `xorm:"NOT NULL DEFAULT 0"`
	Text   string `xorm:"LONGTEXT NOT NULL"`
}

func (*DocSourcePart) TableName() string { return "anorak_doc_source_part" }

func init() {
	db.RegisterModel(new(DocSource))
	db.RegisterModel(new(DocSourceRepo))
	db.RegisterModel(new(DocSourcePage))
	db.RegisterModel(new(DocSourcePart))
}

func liveDocSource() builder.Cond {
	return builder.Gt{"owner_id": 0}.And(builder.Neq{"state": DocSourceDeleted})
}

// GetDocSource returns the owner's source, nil when they have none with that ID.
func GetDocSource(ctx context.Context, ownerID, id int64) (*DocSource, error) {
	s, has, err := db.Get[DocSource](ctx, liveDocSource().And(builder.Eq{"owner_id": ownerID, "id": id}))
	if err != nil || !has {
		return nil, err
	}
	return s, nil
}

// GetDocSourceByID returns a source that isn't deleted, for the crawler and for links, which check its owner.
func GetDocSourceByID(ctx context.Context, id int64) (*DocSource, error) {
	s, has, err := db.Get[DocSource](ctx, liveDocSource().And(builder.Eq{"id": id}))
	if err != nil || !has {
		return nil, err
	}
	return s, nil
}

// GetDocSourcesByIDs maps sources that aren't deleted by ID.
func GetDocSourcesByIDs(ctx context.Context, ids []int64) (map[int64]*DocSource, error) {
	found := make(map[int64]*DocSource, len(ids))
	if len(ids) == 0 {
		return found, nil
	}
	return found, db.GetEngine(ctx).Where(liveDocSource()).In("id", ids).Find(&found)
}

// ListDocSources lists the owner's sources by name.
func ListDocSources(ctx context.Context, ownerID int64) ([]*DocSource, error) {
	list := make([]*DocSource, 0, 4)
	if ownerID <= 0 {
		return list, nil
	}
	return list, db.GetEngine(ctx).Where(liveDocSource().And(builder.Eq{"owner_id": ownerID})).Asc("lower_name").Find(&list)
}

// CountDocSources counts the owner's sources.
func CountDocSources(ctx context.Context, ownerID int64) (int64, error) {
	return db.GetEngine(ctx).Where(liveDocSource().And(builder.Eq{"owner_id": ownerID})).Count(new(DocSource))
}

// ListDueDocSources lists up to limit sources whose refresh is due, by ID after afterID.
func ListDueDocSources(ctx context.Context, now timeutil.TimeStamp, afterID int64, limit int) ([]int64, error) {
	var ids []int64
	return ids, db.GetEngine(ctx).Table("anorak_doc_source").
		Where(liveDocSource().And(builder.Gt{"id": afterID, "next_fetch_unix": 0}, builder.Lte{"next_fetch_unix": now}, builder.Neq{"refresh": DocSourceRefreshManual})).
		Asc("id").Limit(limit).Cols("id").Find(&ids)
}

// ListDeletedDocSources lists up to limit tombstones by ID.
func ListDeletedDocSources(ctx context.Context, limit int) ([]int64, error) {
	var ids []int64
	return ids, db.GetEngine(ctx).Table("anorak_doc_source").Where(builder.Eq{"state": DocSourceDeleted}).
		Asc("id").Limit(limit).Cols("id").Find(&ids)
}

// UpdateDocSourceCols writes some of a source's columns, unless it was deleted or its Gen changed meanwhile.
func UpdateDocSourceCols(ctx context.Context, s *DocSource, cols ...string) (bool, error) {
	n, err := db.GetEngine(ctx).Where(liveDocSource().And(builder.Eq{"id": s.ID, "gen": s.Gen})).Cols(cols...).Update(s)
	return n > 0, err
}

// MarkDocSourceDeleted makes the source a tombstone and deletes its links, pages and texts, in one transaction. The
// index entries go after, then the row (DropDeletedDocSource).
func MarkDocSourceDeleted(ctx context.Context, id int64) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		return markDocSourcesDeleted(ctx, builder.Eq{"id": id})
	})
}

func markDocSourcesDeleted(ctx context.Context, cond builder.Cond) error {
	var ids []int64
	if err := db.GetEngine(ctx).Table("anorak_doc_source").Where(cond).Cols("id").Find(&ids); err != nil || len(ids) == 0 {
		return err
	}
	for _, id := range ids {
		if _, err := db.GetEngine(ctx).ID(id).Cols("owner_id", "lower_name", "state", "login_kind", "login_enc", "next_fetch_unix").
			Update(&DocSource{LowerName: "deleted-" + strconv.FormatInt(id, 10), State: DocSourceDeleted}); err != nil {
			return err
		}
	}
	if _, err := db.GetEngine(ctx).In("source_id", ids).Delete(new(DocSourceRepo)); err != nil {
		return err
	}
	return deleteDocSourcePages(ctx, builder.In("source_id", ids))
}

func deleteDocSourcePages(ctx context.Context, cond builder.Cond) error {
	if _, err := db.GetEngine(ctx).Where(builder.In("page_id", builder.Select("id").From("anorak_doc_source_page").Where(cond))).Delete(new(DocSourcePart)); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).Where(cond).Delete(new(DocSourcePage))
	return err
}

// DropDeletedDocSource removes a tombstone and anything a racing write left of it, once the index holds nothing of it.
func DropDeletedDocSource(ctx context.Context, id int64) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		if has, err := db.GetEngine(ctx).Where(builder.Eq{"id": id, "state": DocSourceDeleted}).Exist(new(DocSource)); err != nil || !has {
			return err
		}
		if err := deleteDocSourcePages(ctx, builder.Eq{"source_id": id}); err != nil {
			return err
		}
		_, err := db.GetEngine(ctx).ID(id).Delete(new(DocSource))
		return err
	})
}

// EmptyDocSourcePages deletes a source's pages and texts, as when its address or login changes.
func EmptyDocSourcePages(ctx context.Context, sourceID int64) error {
	return deleteDocSourcePages(ctx, builder.Eq{"source_id": sourceID})
}

// GetDocSourceRepo returns the link of a source to a repo, nil when there is none.
func GetDocSourceRepo(ctx context.Context, sourceID, repoID int64) (*DocSourceRepo, error) {
	l, has, err := db.Get[DocSourceRepo](ctx, builder.Eq{"source_id": sourceID, "repo_id": repoID})
	if err != nil || !has {
		return nil, err
	}
	return l, nil
}

// ListDocSourceReposByRepo lists a repo's links, oldest first.
func ListDocSourceReposByRepo(ctx context.Context, repoID int64) ([]*DocSourceRepo, error) {
	list := make([]*DocSourceRepo, 0, 4)
	return list, db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID}).Asc("id").Find(&list)
}

// ListDocSourceReposBySource lists a source's links, oldest first.
func ListDocSourceReposBySource(ctx context.Context, sourceID int64) ([]*DocSourceRepo, error) {
	list := make([]*DocSourceRepo, 0, 4)
	return list, db.GetEngine(ctx).Where(builder.Eq{"source_id": sourceID}).Asc("id").Find(&list)
}

// DeleteDocSourceRepo removes a link, reporting whether there was one.
func DeleteDocSourceRepo(ctx context.Context, sourceID, repoID int64) (bool, error) {
	n, err := db.GetEngine(ctx).Where(builder.Eq{"source_id": sourceID, "repo_id": repoID}).Delete(new(DocSourceRepo))
	return n > 0, err
}

// GetDocSourcePage returns a source's page, nil when it has none with that ID.
func GetDocSourcePage(ctx context.Context, sourceID, id int64) (*DocSourcePage, error) {
	p, has, err := db.Get[DocSourcePage](ctx, builder.Eq{"source_id": sourceID, "id": id})
	if err != nil || !has {
		return nil, err
	}
	return p, nil
}

// GetDocSourcePagesByIDs maps pages by ID.
func GetDocSourcePagesByIDs(ctx context.Context, ids []int64) (map[int64]*DocSourcePage, error) {
	found := make(map[int64]*DocSourcePage, len(ids))
	if len(ids) == 0 {
		return found, nil
	}
	return found, db.GetEngine(ctx).In("id", ids).Find(&found)
}

// GetDocSourcePagesByPaths maps a source's pages by path.
func GetDocSourcePagesByPaths(ctx context.Context, sourceID int64, paths []string) (map[string]*DocSourcePage, error) {
	found := make(map[string]*DocSourcePage, len(paths))
	if len(paths) == 0 {
		return found, nil
	}
	var list []*DocSourcePage
	if err := db.GetEngine(ctx).Where(builder.Eq{"source_id": sourceID}).In("path", paths).Find(&list); err != nil {
		return nil, err
	}
	for _, p := range list {
		found[p.Path] = p
	}
	return found, nil
}

// ListDocSourcePagesAfter lists up to limit of a source's pages by ID after afterID.
func ListDocSourcePagesAfter(ctx context.Context, sourceID, afterID int64, limit int) ([]*DocSourcePage, error) {
	list := make([]*DocSourcePage, 0, limit)
	return list, db.GetEngine(ctx).Where(builder.Eq{"source_id": sourceID}.And(builder.Gt{"id": afterID})).Asc("id").Limit(limit).Find(&list)
}

// ListDocSourcePagesOptions picks a page of a source's pages by path, those whose path or title holds Filter when set.
type ListDocSourcePagesOptions struct {
	SourceID int64
	Filter   string
	db.ListOptions
}

// ListDocSourcePages lists a source's pages by path and counts them.
func ListDocSourcePages(ctx context.Context, opts ListDocSourcePagesOptions) ([]*DocSourcePage, int64, error) {
	cond := builder.Cond(builder.Eq{"source_id": opts.SourceID})
	if opts.Filter != "" {
		like := "%" + likeEscaper.Replace(opts.Filter) + "%"
		cond = cond.And(builder.Or(builder.Expr("path LIKE ? ESCAPE '!'", like), builder.Expr("title LIKE ? ESCAPE '!'", like)))
	}
	sess := db.GetEngine(ctx).Where(cond).Asc("path")
	if opts.PageSize > 0 {
		db.SetSessionPagination(sess, &opts)
	}
	list := make([]*DocSourcePage, 0, 16)
	n, err := sess.FindAndCount(&list)
	return list, n, err
}

// CountDocSourcePages counts a source's pages.
func CountDocSourcePages(ctx context.Context, sourceID int64) (int64, error) {
	return db.GetEngine(ctx).Where(builder.Eq{"source_id": sourceID}).Count(new(DocSourcePage))
}

// CountDocSourcePagesInRun counts the pages a crawl run has reached so far.
func CountDocSourcePagesInRun(ctx context.Context, sourceID, run int64) (int64, error) {
	return db.GetEngine(ctx).Where(builder.Eq{"source_id": sourceID, "run": run}).Count(new(DocSourcePage))
}

// ListDocSourcePagesNotIn lists up to limit of a source's pages a crawl run didn't reach.
func ListDocSourcePagesNotIn(ctx context.Context, sourceID, run int64, limit int) ([]*DocSourcePage, error) {
	list := make([]*DocSourcePage, 0, limit)
	return list, db.GetEngine(ctx).Where(builder.Eq{"source_id": sourceID}.And(builder.Neq{"run": run})).Asc("id").Limit(limit).Find(&list)
}

// DeleteDocSourcePagesByIDs deletes a source's pages and their texts.
func DeleteDocSourcePagesByIDs(ctx context.Context, sourceID int64, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	return db.WithTx(ctx, func(ctx context.Context) error {
		return deleteDocSourcePages(ctx, builder.Eq{"source_id": sourceID}.And(builder.In("id", ids)))
	})
}

// SaveDocSourcePage inserts or updates a page, replacing its parts when parts isn't nil.
func SaveDocSourcePage(ctx context.Context, p *DocSourcePage, parts []*DocSourcePart) error {
	if p.ID == 0 {
		if err := db.Insert(ctx, p); err != nil {
			return err
		}
	} else if _, err := db.GetEngine(ctx).ID(p.ID).AllCols().Update(p); err != nil {
		return err
	}
	if parts == nil {
		return nil
	}
	if _, err := db.GetEngine(ctx).Where(builder.Eq{"page_id": p.ID}).Delete(new(DocSourcePart)); err != nil {
		return err
	}
	for i, part := range parts {
		part.ID, part.PageID, part.Part = 0, p.ID, i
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
}

// GetDocSourceParts returns a page's parts in order, or only the numbered ones when given.
func GetDocSourceParts(ctx context.Context, pageID int64, parts ...int) ([]*DocSourcePart, error) {
	sess := db.GetEngine(ctx).Where(builder.Eq{"page_id": pageID})
	if len(parts) > 0 {
		sess = sess.In("part", parts)
	}
	list := make([]*DocSourcePart, 0, 8)
	return list, sess.Asc("part").Find(&list)
}

// ListDocSourcePartsFrom lists up to limit of a page's parts from part from on, only those on pages pageFrom-pageTo
// when pageFrom is set.
func ListDocSourcePartsFrom(ctx context.Context, pageID int64, from, pageFrom, pageTo, limit int) ([]*DocSourcePart, error) {
	cond := builder.Eq{"page_id": pageID}.And(builder.Gte{"part": from})
	if pageFrom > 0 {
		cond = cond.And(builder.Between{Col: "page", LessVal: pageFrom, MoreVal: pageTo})
	}
	list := make([]*DocSourcePart, 0, limit)
	return list, db.GetEngine(ctx).Where(cond).Asc("part").Limit(limit).Find(&list)
}

// FinishDocSourcePage records that the index holds gen of the page, unless a change bumped it since.
func FinishDocSourcePage(ctx context.Context, pageID, gen int64) (bool, error) {
	n, err := db.GetEngine(ctx).Where(builder.Eq{"id": pageID, "gen": gen}).Cols("done_gen").Update(&DocSourcePage{DoneGen: gen})
	return n > 0, err
}

// ListDocSourcePagesBehind lists up to limit pages whose index entry lags behind, by ID after afterID.
func ListDocSourcePagesBehind(ctx context.Context, afterID int64, limit int) ([]*DocSourcePage, error) {
	list := make([]*DocSourcePage, 0, limit)
	return list, db.GetEngine(ctx).Where("id > ? AND done_gen < gen", afterID).Asc("id").Limit(limit).Find(&list)
}

// deleteDocSourceReposByRepo removes a deleted repo's links, in its transaction.
func deleteDocSourceReposByRepo(ctx context.Context, repoID int64) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID}).Delete(new(DocSourceRepo))
	return err
}

// markDocSourcesDeletedByOwner makes a deleted person's sources tombstones, in their deletion's transaction.
func markDocSourcesDeletedByOwner(ctx context.Context, ownerID int64) error {
	return markDocSourcesDeleted(ctx, liveDocSource().And(builder.Eq{"owner_id": ownerID}))
}

// UpdateDocSource writes some of a source's columns while it isn't deleted.
func UpdateDocSource(ctx context.Context, s *DocSource, cols ...string) (bool, error) {
	n, err := db.GetEngine(ctx).Where(liveDocSource().And(builder.Eq{"id": s.ID})).Cols(cols...).Update(s)
	return n > 0, err
}

// GetDocSourceByName returns the owner's source with that lowercase name, nil when there is none.
func GetDocSourceByName(ctx context.Context, ownerID int64, lowerName string) (*DocSource, error) {
	s, has, err := db.Get[DocSource](ctx, liveDocSource().And(builder.Eq{"owner_id": ownerID, "lower_name": lowerName}))
	if err != nil || !has {
		return nil, err
	}
	return s, nil
}
