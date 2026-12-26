// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// Past work in the search index: people's tasks' conversations
// and the repos' issues and pull requests, each with its text kept here in parts, as Drive files' texts are.

const (
	HistoryTask  = "task"
	HistoryIssue = "issue" // an issue or a pull request
)

// HistorySearch is a task's or an issue's place in the search index. Want counts the changes it may have to be read
// again for, WantDone the Want its text was last read at; Gen is its stored text's generation and DoneGen the Gen the
// index holds. Only the item's worker, under the item's lock, writes anything but Want. A deleted task's row stays,
// without parts, until its entry is gone.
type HistorySearch struct {
	ID           int64              `xorm:"pk autoincr"`
	Kind         string             `xorm:"VARCHAR(8) UNIQUE(item) NOT NULL"`
	ItemID       int64              `xorm:"UNIQUE(item) NOT NULL"`
	RepoID       int64              `xorm:"INDEX NOT NULL"`
	Pull         bool               `xorm:"NOT NULL DEFAULT false"`
	Want         int64              `xorm:"NOT NULL DEFAULT 0"`
	WantDone     int64              `xorm:"NOT NULL DEFAULT 0"`
	Gen          int64              `xorm:"NOT NULL DEFAULT 0"`
	DoneGen      int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	Title        string             `xorm:"TEXT"`
	ReadSeq      int64              `xorm:"NOT NULL DEFAULT 0"` // a task's journal, read through this event
	Turns        int                `xorm:"NOT NULL DEFAULT 0"` // a task's turns read so far
	Size         int64              `xorm:"NOT NULL DEFAULT 0"` // bytes of text kept
	Cut          bool               `xorm:"NOT NULL DEFAULT false"`
	SHA256       string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"` // an issue's text as read
	IssueUpdated timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`              // the issue's updated_unix and num_comments as read
	NumComments  int                `xorm:"NOT NULL DEFAULT 0"`
	ReadUnix     timeutil.TimeStamp `xorm:"INDEX NOT NULL DEFAULT 0"`
	Updated      timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"` // the item's last change as read, which its entry sorts by
	Deleted      bool               `xorm:"NOT NULL DEFAULT false"`
}

func (*HistorySearch) TableName() string { return "anorak_history_search" }

// HistoryPart is a piece of an item's text: a task's on the page of its turn, an issue's on the page of its post.
type HistoryPart struct {
	ID       int64  `xorm:"pk autoincr"`
	SearchID int64  `xorm:"UNIQUE(part) NOT NULL"`
	Part     int    `xorm:"UNIQUE(part) NOT NULL"`
	Page     int    `xorm:"NOT NULL DEFAULT 0"`
	Seq      int64  `xorm:"NOT NULL DEFAULT 0"` // a task's: its event in the task's journal
	Text     string `xorm:"LONGTEXT NOT NULL"`
}

func (*HistoryPart) TableName() string { return "anorak_history_part" }

func init() {
	db.RegisterModel(new(HistorySearch))
	db.RegisterModel(new(HistoryPart))
}

// GetHistorySearch returns an item's row, nil when it has none.
func GetHistorySearch(ctx context.Context, kind string, itemID int64) (*HistorySearch, error) {
	s, has, err := db.Get[HistorySearch](ctx, builder.Eq{"kind": kind, "item_id": itemID})
	if err != nil || !has {
		return nil, err
	}
	return s, nil
}

// GetHistorySearches maps items' rows by item ID, leaving out those without one.
func GetHistorySearches(ctx context.Context, kind string, itemIDs []int64) (map[int64]*HistorySearch, error) {
	found := make(map[int64]*HistorySearch, len(itemIDs))
	if len(itemIDs) == 0 {
		return found, nil
	}
	var list []*HistorySearch
	if err := db.GetEngine(ctx).Where(builder.Eq{"kind": kind}.And(builder.In("item_id", itemIDs))).Find(&list); err != nil {
		return nil, err
	}
	for _, s := range list {
		found[s.ItemID] = s
	}
	return found, nil
}

// BumpHistorySearch records that items may need reading again, giving those without a row one.
func BumpHistorySearch(ctx context.Context, kind string, repoID int64, pull bool, itemIDs ...int64) error {
	for _, id := range itemIDs {
		n, err := db.GetEngine(ctx).Where(builder.Eq{"kind": kind, "item_id": id}).Incr("want").Update(new(HistorySearch))
		if err != nil || n > 0 {
			if err != nil {
				return err
			}
			continue
		}
		if err := db.Insert(ctx, &HistorySearch{Kind: kind, ItemID: id, RepoID: repoID, Pull: pull, Want: 1}); err != nil {
			if _, again := db.GetEngine(ctx).Where(builder.Eq{"kind": kind, "item_id": id}).Incr("want").Update(new(HistorySearch)); again != nil {
				return err // not a row another bump inserted meanwhile
			}
		}
	}
	return nil
}

// SaveHistoryText keeps what the worker read of an item: its row's columns as given, and parts, which replace the
// item's when replace, or follow them.
func SaveHistoryText(ctx context.Context, s *HistorySearch, replace bool, parts []*HistoryPart, cols ...string) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		from := 0
		if replace {
			if _, err := db.GetEngine(ctx).Where("search_id = ?", s.ID).Delete(new(HistoryPart)); err != nil {
				return err
			}
		} else if len(parts) > 0 {
			n, err := db.GetEngine(ctx).Where("search_id = ?", s.ID).Count(new(HistoryPart))
			if err != nil {
				return err
			}
			from = int(n)
		}
		for i, p := range parts {
			p.SearchID, p.Part = s.ID, from+i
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
		_, err := db.GetEngine(ctx).ID(s.ID).Cols(cols...).Update(s)
		return err
	})
}

// GetHistoryParts returns an item's parts in order, or only the numbered ones when given.
func GetHistoryParts(ctx context.Context, searchID int64, parts ...int) ([]*HistoryPart, error) {
	sess := db.GetEngine(ctx).Where("search_id = ?", searchID)
	if len(parts) > 0 {
		sess = sess.In("part", parts)
	}
	list := make([]*HistoryPart, 0, 8)
	return list, sess.Asc("part").Find(&list)
}

// GetHistoryPartFirstOfSeq returns the first part an item's event put in its text, nil when it has none.
func GetHistoryPartFirstOfSeq(ctx context.Context, searchID, seq int64) (*HistoryPart, error) {
	p := new(HistoryPart)
	has, err := db.GetEngine(ctx).Where(builder.Eq{"search_id": searchID, "seq": seq}).Asc("part").Get(p)
	if err != nil || !has {
		return nil, err
	}
	return p, nil
}

// ListHistoryParts returns up to limit of an item's parts in order from part from on, only those on pages pageFrom to
// pageTo when pageFrom is set.
func ListHistoryParts(ctx context.Context, searchID int64, from, pageFrom, pageTo, limit int) ([]*HistoryPart, error) {
	cond := builder.Eq{"search_id": searchID}.And(builder.Gte{"part": from})
	if pageFrom > 0 {
		cond = cond.And(builder.Between{Col: "page", LessVal: pageFrom, MoreVal: pageTo})
	}
	list := make([]*HistoryPart, 0, limit)
	return list, db.GetEngine(ctx).Where(cond).Asc("part").Limit(limit).Find(&list)
}

// HistoryLastPage is the last page an item's text has: a task's last turn, an issue's last post; 0 without text.
func HistoryLastPage(ctx context.Context, searchID int64) (int, error) {
	var page int
	_, err := db.GetEngine(ctx).Table("anorak_history_part").Where("search_id = ?", searchID).Select("COALESCE(MAX(page), 0)").Get(&page)
	return page, err
}

// FinishHistorySearch records that the index holds an item's text of generation gen, unless it changed meanwhile.
func FinishHistorySearch(ctx context.Context, id, gen int64) (bool, error) {
	n, err := db.GetEngine(ctx).Where("id = ? AND gen = ?", id, gen).Cols("done_gen").Update(&HistorySearch{DoneGen: gen})
	return n == 1, err
}

// DropHistorySearch removes an item's row and parts once its entry is gone from the index.
func DropHistorySearch(ctx context.Context, id int64) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		if _, err := db.GetEngine(ctx).Where("search_id = ?", id).Delete(new(HistoryPart)); err != nil {
			return err
		}
		_, err := db.GetEngine(ctx).ID(id).Delete(new(HistorySearch))
		return err
	})
}

// deleteTaskHistory removes a deleted task's text in its delete's transaction; the row stays, marked, until the
// worker has taken its entry out of the index.
func deleteTaskHistory(ctx context.Context, taskID int64) error {
	s, err := GetHistorySearch(ctx, HistoryTask, taskID)
	if err != nil || s == nil {
		return err
	}
	if _, err := db.GetEngine(ctx).Where("search_id = ?", s.ID).Delete(new(HistoryPart)); err != nil {
		return err
	}
	_, err = db.GetEngine(ctx).ID(s.ID).Incr("want").Cols("deleted").Update(&HistorySearch{Deleted: true})
	return err
}

// ResetHistoryText drops every item's text and marks it for reading again, for a new way of reading it; its entries
// hide until they are published again.
func ResetHistoryText(ctx context.Context) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		if _, err := db.GetEngine(ctx).Where("1 = 1").Delete(new(HistoryPart)); err != nil {
			return err
		}
		_, err := db.GetEngine(ctx).Where("1 = 1").Incr("want").Cols("read_seq", "turns", "size", "cut", "sha256", "done_gen").
			Update(&HistorySearch{})
		return err
	})
}

// ResetHistorySearch marks every item as not in the index, for a new index.
func ResetHistorySearch(ctx context.Context) error {
	_, err := db.GetEngine(ctx).Where("done_gen <> 0").Cols("done_gen").Update(&HistorySearch{DoneGen: 0})
	return err
}

// ListTasksBehindHistory lists people's tasks, by ID after afterID, whose index entry lags: no row, events not read,
// another title, or a row its worker hasn't finished.
func ListTasksBehindHistory(ctx context.Context, afterID int64, limit int) ([]*AgentTask, error) {
	var list []*AgentTask
	return list, db.GetEngine(ctx).Table("anorak_agent_task").
		Join("LEFT", "anorak_history_search", builder.Expr("anorak_history_search.kind = ? AND anorak_history_search.item_id = anorak_agent_task.id", HistoryTask)).
		Where(builder.Gt{"anorak_agent_task.id": afterID}.And(builder.Eq{"anorak_agent_task.node_run_id": 0, "anorak_agent_task.pull_id": 0}).And(builder.Or(
			builder.IsNull{"anorak_history_search.id"},
			builder.Expr("anorak_agent_task.head_seq > anorak_history_search.read_seq"),
			builder.Expr("anorak_agent_task.title <> anorak_history_search.title"),
			builder.Expr("anorak_history_search.gen <> anorak_history_search.done_gen"),
			builder.Expr("anorak_history_search.want <> anorak_history_search.want_done"),
		))).
		Asc("anorak_agent_task.id").Limit(limit).Select("anorak_agent_task.*").Find(&list)
}

// ListHistoryOrphans lists the IDs of rows of a kind, after afterID, whose item is gone or, for tasks, is now a
// node's or a pull request's, or that are marked deleted.
func ListHistoryOrphans(ctx context.Context, kind string, afterID int64, limit int) ([]int64, error) {
	table, cond := "issue", builder.Cond(builder.IsNull{"issue.id"})
	if kind == HistoryTask {
		table, cond = "anorak_agent_task", builder.Or(builder.IsNull{"anorak_agent_task.id"}, builder.Neq{"anorak_agent_task.node_run_id": 0}, builder.Neq{"anorak_agent_task.pull_id": 0})
	}
	var ids []int64
	return ids, db.GetEngine(ctx).Table("anorak_history_search").
		Join("LEFT", table, table+".id = anorak_history_search.item_id").
		Where(builder.Eq{"anorak_history_search.kind": kind}.And(builder.Gt{"anorak_history_search.id": afterID}).
			And(builder.Or(cond, builder.Eq{"anorak_history_search.deleted": true}))).
		Asc("anorak_history_search.id").Limit(limit).Select("anorak_history_search.id").Find(&ids)
}

// HistoryIssueRef is an issue as the pass lists it.
type HistoryIssueRef struct {
	ID     int64
	RepoID int64
	IsPull bool
}

// ListIssuesAfter lists issues by ID after afterID, at most limit.
func ListIssuesAfter(ctx context.Context, afterID int64, limit int) ([]HistoryIssueRef, error) {
	var list []HistoryIssueRef
	return list, db.GetEngine(ctx).Table("issue").Where(builder.Gt{"id": afterID}).
		Asc("id").Limit(limit).Select("id, repo_id, is_pull").Find(&list)
}

// ListHistoryRowsBehind lists the IDs of a kind's items, after afterID, whose row its worker hasn't finished: a change
// not read yet, or text the index doesn't hold.
func ListHistoryRowsBehind(ctx context.Context, kind string, afterID int64, limit int) ([]int64, error) {
	var ids []int64
	return ids, db.GetEngine(ctx).Table("anorak_history_search").
		Where(builder.Eq{"kind": kind}.And(builder.Gt{"item_id": afterID}).And(builder.Or(
			builder.Expr("gen <> done_gen"), builder.Expr("want <> want_done")))).
		Asc("item_id").Limit(limit).Select("item_id").Find(&ids)
}

// ListHistoryLeastRead lists the issue rows read longest ago, at most limit.
func ListHistoryLeastRead(ctx context.Context, limit int) ([]*HistorySearch, error) {
	var list []*HistorySearch
	return list, db.GetEngine(ctx).Where(builder.Eq{"kind": HistoryIssue, "deleted": false}).Asc("read_unix", "id").Limit(limit).Find(&list)
}

// HistoryTaskRepos are the repos repoCond selects, but exclude, that hold people's tasks in past work, newest task
// activity first, at most limit.
func HistoryTaskRepos(ctx context.Context, repoCond builder.Cond, exclude int64, limit int) ([]int64, error) {
	var rows []struct {
		RepoID int64
		Latest int64
	}
	err := db.GetEngine(ctx).Table("anorak_history_search").Select("repo_id, MAX(updated) AS latest").
		Where(builder.Eq{"kind": HistoryTask, "deleted": false}.And(builder.Neq{"repo_id": exclude}).
			And(builder.In("repo_id", builder.Select("id").From("repository").Where(repoCond)))).
		GroupBy("repo_id").OrderBy("latest DESC, repo_id").Limit(limit).Find(&rows)
	ids := make([]int64, len(rows))
	for i, r := range rows {
		ids[i] = r.RepoID
	}
	return ids, err
}
