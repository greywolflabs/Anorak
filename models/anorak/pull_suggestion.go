// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"strconv"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// PullSuggestion is a suggested change of a reviewer's code comment (docs/anorak/agents.md, "The review's tables"): the
// lines it replaces at the reviewed head, three lines of context on each side, and the new lines.
type PullSuggestion struct {
	ID          int64    `xorm:"pk autoincr"`
	CommentID   int64    `xorm:"UNIQUE NOT NULL"`
	RepoID      int64    `xorm:"INDEX NOT NULL"`
	PullID      int64    `xorm:"INDEX NOT NULL"`
	Path        string   `xorm:"TEXT NOT NULL"`
	Line        int      `xorm:"NOT NULL"`
	EndLine     int      `xorm:"NOT NULL"`
	CommitSHA   string   `xorm:"VARCHAR(64) NOT NULL"`
	OldLines    []string `xorm:"JSON TEXT"`
	BeforeLines []string `xorm:"JSON TEXT"`
	AfterLines  []string `xorm:"JSON TEXT"`
	NewLines    []string `xorm:"JSON TEXT"`

	ClaimedBy   int64              `xorm:"INDEX NOT NULL DEFAULT 0"` // Apply's claim: who, when, at which head
	ClaimedUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	ClaimedHead string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	ClaimedKey  string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"` // the claiming request's receipt key
	AppliedSHA  string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	AppliedBy   int64              `xorm:"NOT NULL DEFAULT 0"`
	AppliedUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
}

func (*PullSuggestion) TableName() string { return "anorak_pull_suggestion" }

func init() {
	db.RegisterModel(new(PullSuggestion))
}

// PullSuggestionLockKey is the suggestion's lock, held by Apply from the claim through the push to the record.
func PullSuggestionLockKey(id int64) string {
	return "anorak_pull_suggestion:" + strconv.FormatInt(id, 10)
}

// GetPullSuggestionByComment is the suggested change of the comment, if it has one.
func GetPullSuggestionByComment(ctx context.Context, commentID int64) (*PullSuggestion, bool, error) {
	return db.Get[PullSuggestion](ctx, builder.Eq{"comment_id": commentID})
}

// PullSuggestionsByComment are the suggested changes of the comments ids that have one, by comment ID.
func PullSuggestionsByComment(ctx context.Context, ids []int64) (map[int64]*PullSuggestion, error) {
	found := make(map[int64]*PullSuggestion, len(ids))
	if len(ids) == 0 {
		return found, nil
	}
	var rows []*PullSuggestion
	if err := db.GetEngine(ctx).In("comment_id", ids).Find(&rows); err != nil {
		return nil, err
	}
	for _, s := range rows {
		found[s.CommentID] = s
	}
	return found, nil
}

// The columns of Apply's claim.
var claimCols = []string{"claimed_by", "claimed_unix", "claimed_head", "claimed_key"}

// ClaimPullSuggestion claims an unapplied, unclaimed suggestion for by at head with the request's receipt key, answering
// whether it did.
func ClaimPullSuggestion(ctx context.Context, id, by int64, head, key string) (bool, error) {
	n, err := db.GetEngine(ctx).Where(builder.Eq{"id": id, "applied_sha": "", "claimed_by": 0}).Cols(claimCols...).
		Update(&PullSuggestion{ClaimedBy: by, ClaimedUnix: timeutil.TimeStampNow(), ClaimedHead: head, ClaimedKey: key})
	return n == 1, err
}

// ReleasePullSuggestion clears by's claim on the suggestion.
func ReleasePullSuggestion(ctx context.Context, id, by int64) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"id": id, "claimed_by": by, "applied_sha": ""}).Cols(claimCols...).Update(&PullSuggestion{})
	return err
}

// RecordPullSuggestion records the suggestion as applied in sha by by, clearing the claim.
func RecordPullSuggestion(ctx context.Context, id int64, sha string, by int64) (*PullSuggestion, error) {
	s := &PullSuggestion{AppliedSHA: sha, AppliedBy: by, AppliedUnix: timeutil.TimeStampNow()}
	_, err := db.GetEngine(ctx).Where(builder.Eq{"id": id, "applied_sha": ""}).
		Cols(append([]string{"applied_sha", "applied_by", "applied_unix"}, claimCols...)...).Update(s)
	return s, err
}

// ClaimedPullSuggestions are up to n suggestions claimed and not applied with an ID after after, by ID.
func ClaimedPullSuggestions(ctx context.Context, after int64, n int) ([]*PullSuggestion, error) {
	var rows []*PullSuggestion
	return rows, db.GetEngine(ctx).Where(builder.Neq{"claimed_by": 0}.And(builder.Eq{"applied_sha": ""}).And(builder.Gt{"id": after})).
		OrderBy("id").Limit(n).Find(&rows)
}
