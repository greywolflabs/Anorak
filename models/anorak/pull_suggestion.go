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

	// Fix with an agent's latest task and how it stands, written by that task's projection
	FixTaskIndex int64  `xorm:"NOT NULL DEFAULT 0"`
	FixState     string `xorm:"VARCHAR(16) INDEX NOT NULL DEFAULT ''"`
	FixReason    string `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"`
	LandingSHA   string `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"` // the commit about to be pushed, recorded before the push
	FixedSHA     string `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
}

// The states of a suggestion's fix (docs/anorak/agents.md, "Fix with an agent").
const (
	FixWorking = "working"
	FixFixed   = "fixed"
	FixHeld    = "held"
	FixFailed  = "failed"
	FixStopped = "stopped"
)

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

// StartPullFix records fix task index as the suggestion's, working, unless a later task's is recorded already: task
// indexes only grow, so a rebuild of an older fix task never takes the row back, and one of the current task replays
// its later events after this.
func StartPullFix(ctx context.Context, repoID, commentID, index int64) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"comment_id": commentID, "repo_id": repoID}.And(builder.Lte{"fix_task_index": index})).
		Cols("fix_task_index", "fix_state", "fix_reason", "landing_sha", "fixed_sha").Update(&PullSuggestion{FixTaskIndex: index, FixState: FixWorking})
	return err
}

// StopPullFix writes stopped while fix task index's fix is working and no landing was recorded; landing decides one
// that was.
func StopPullFix(ctx context.Context, repoID, commentID, index int64) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"comment_id": commentID, "repo_id": repoID, "fix_task_index": index, "fix_state": FixWorking, "landing_sha": ""}).
		Cols("fix_state").Update(&PullSuggestion{FixState: FixStopped})
	return err
}

// WorkingPullFixes are up to n suggestions whose fix is working with an ID after after, by ID.
func WorkingPullFixes(ctx context.Context, after int64, n int) ([]*PullSuggestion, error) {
	var rows []*PullSuggestion
	return rows, db.GetEngine(ctx).Where(builder.Eq{"fix_state": FixWorking}.And(builder.Gt{"id": after})).OrderBy("id").Limit(n).Find(&rows)
}

// ProjectPullFix writes cols of fix on the suggestion while fix task index's fix is working.
func ProjectPullFix(ctx context.Context, repoID, commentID, index int64, fix *PullSuggestion, cols ...string) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"comment_id": commentID, "repo_id": repoID, "fix_task_index": index, "fix_state": FixWorking}).
		Cols(cols...).Update(fix)
	return err
}
