// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// Publish is where a repository is published on a Git host:
// one per repository (rule 4), and at most one Anorak repository per host repository (rule 5).
type Publish struct {
	ID         int64  `xorm:"pk autoincr"`
	RepoID     int64  `xorm:"UNIQUE NOT NULL"`
	Host       string `xorm:"VARCHAR(16) UNIQUE(host_repo) NOT NULL"`
	BaseURL    string `xorm:"VARCHAR(255) UNIQUE(host_repo) NOT NULL DEFAULT ''"` // a self-hosted host's address; empty for the public service
	HostRepoID int64  `xorm:"UNIQUE(host_repo) NOT NULL"`                         // the host's own id of the repository, which a rename keeps
	// how the host finds a repository with no number of its own (Bitbucket: its workspace's UUID and its own); the number
	// above is then made from the repository's UUID
	HostRepoKey string `xorm:"VARCHAR(100) NOT NULL DEFAULT ''"`
	Owner       string `xorm:"NOT NULL DEFAULT ''"` // as the host last said
	Name        string `xorm:"NOT NULL DEFAULT ''"`
	Private     bool   `xorm:"NOT NULL DEFAULT true"`
	Sync        string `xorm:"VARCHAR(16) NOT NULL DEFAULT 'default'"` // default (default branch and tags), all or manual
	// the admin who published it, whose account sign-in pushes when the repository has none of its own
	PublisherID int64 `xorm:"NOT NULL DEFAULT 0"`
	// whose sign-in pushed last: 0 for the repository's own, else the publisher's; and the login it signed in as
	SignInUserID int64              `xorm:"NOT NULL DEFAULT 0"`
	SignInLogin  string             `xorm:"NOT NULL DEFAULT ''"`
	State        string             `xorm:"VARCHAR(16) INDEX NOT NULL DEFAULT 'queued'"` // queued, pushing, published, retrying, paused or stopping
	Reason       string             `xorm:"VARCHAR(32) NOT NULL DEFAULT ''"`             // why it is paused or retrying
	Detail       string             `xorm:"TEXT"`                                        // PublishDetail as JSON
	PushWanted   bool               `xorm:"INDEX NOT NULL DEFAULT false"`                // a change waits to be pushed
	ClaimedUnix  timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`                          // when a push started, which owns it while it runs
	Attempts     int                `xorm:"NOT NULL DEFAULT 0"`
	NextTryUnix  timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	LastPushUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	// an admin let the next push go without the public check (rule 9), and who and when, which the card keeps showing
	SkipCheckPending bool               `xorm:"NOT NULL DEFAULT false"`
	SkipCheckBy      int64              `xorm:"NOT NULL DEFAULT 0"`
	SkipCheckUnix    timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	// what runs before each push (rule 18): nothing, or one agent with its model and prompt, run as the admin who saved it
	BeforeKind   string `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"`
	BeforeEngine string `xorm:"VARCHAR(32) NOT NULL DEFAULT ''"`
	BeforeModel  string `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	BeforeEffort string `xorm:"VARCHAR(32) NOT NULL DEFAULT ''"`
	BeforePrompt string `xorm:"TEXT"`
	BeforeMode   string `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"`
	BeforeRunAs  int64  `xorm:"NOT NULL DEFAULT 0"`
	BeforeSeq    int64  `xorm:"NOT NULL DEFAULT 0"` // goes up when the choice or who it runs as changes
	// a pipeline's start rule; its pipeline repository and file find a rule whose row was made again
	BeforeTriggerID      int64  `xorm:"NOT NULL DEFAULT 0"`
	BeforePipelineRepoID int64  `xorm:"NOT NULL DEFAULT 0"`
	BeforePipelineFile   string `xorm:"TEXT"`
	// in "only when I press Push now", a wake after an attempt sends what was approved and starts nothing new
	ApprovedOnly bool               `xorm:"NOT NULL DEFAULT false"`
	CreatedUnix  timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix  timeutil.TimeStamp `xorm:"updated"`
}

func (*Publish) TableName() string { return "anorak_publish" }

// PublishAttempt is the before-push step's attempt on one branch or tag of a published repository (rule 18): one row
// per ref, so one attempt at a time; AttemptKey names the attempt, never reused, and Approved is what the last passed one
// lets go out.
type PublishAttempt struct {
	ID           int64              `xorm:"pk autoincr"`
	RepoID       int64              `xorm:"UNIQUE(ref) NOT NULL"`
	RefHash      string             `xorm:"VARCHAR(64) UNIQUE(ref) NOT NULL"` // sha256 of Ref, which may be longer than an index takes
	Ref          string             `xorm:"TEXT NOT NULL"`
	AttemptKey   string             `xorm:"VARCHAR(32) NOT NULL DEFAULT ''"`
	Object       string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"` // what the ref pointed at: a commit or a tag
	CommitSHA    string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	Covers       map[string]string  `xorm:"JSON TEXT"` // the tags a first push's attempt on the default branch takes along
	State        string             `xorm:"VARCHAR(16) INDEX NOT NULL DEFAULT ''"`
	Reason       string             `xorm:"VARCHAR(32) NOT NULL DEFAULT ''"`
	Message      string             `xorm:"TEXT"`
	Seq          int64              `xorm:"NOT NULL DEFAULT 0"`
	ActionRunID  int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	PipelineRun  int64              `xorm:"INDEX NOT NULL DEFAULT 0"` // a pipeline's Anorak run deciding it
	Begun        bool               `xorm:"NOT NULL DEFAULT false"`   // its pipeline run was let go: the sweep never starts it over
	MovedStreak  int                `xorm:"NOT NULL DEFAULT 0"`       // attempts in a row whose pipeline run moved the branch
	MoveMark     int64              `xorm:"NOT NULL DEFAULT 0"`       // the ref's last recorded move when its pipeline started
	CommitCount  int                `xorm:"NOT NULL DEFAULT 0"`
	StartedUnix  timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	Deadline     timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	Decision     string             `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"` // skipped or pushed_anyway
	DecidedBy    int64              `xorm:"NOT NULL DEFAULT 0"`
	DecidedUnix  timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	Approved     string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	ApprovedTags map[string]string  `xorm:"JSON TEXT"`
	Sent         string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"` // the approved object the host has, as a push last saw
	TaskIndex    int64              `xorm:"INDEX NOT NULL DEFAULT 0"`        // Check and add commits: the agent's task
	Landing      string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"` // the task's commit recorded before it was pushed to the branch
	Landed       string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"` // that commit, once on the branch: the branch at it starts no attempt
	UpdatedUnix  timeutil.TimeStamp `xorm:"updated"`
}

func (*PublishAttempt) TableName() string { return "anorak_publish_attempt" }

// PublishRefHash is the key of a ref's attempt row.
func PublishRefHash(ref string) string {
	sum := sha256.Sum256([]byte(ref))
	return hex.EncodeToString(sum[:])
}

// GetPublishAttempt is the ref's attempt row, if it has one.
func GetPublishAttempt(ctx context.Context, repoID int64, ref string) (*PublishAttempt, bool, error) {
	a := &PublishAttempt{}
	has, err := db.GetEngine(ctx).Where("repo_id = ? AND ref_hash = ?", repoID, PublishRefHash(ref)).Get(a)
	if has && a.Ref != ref { // a hash collision is no attempt of this ref
		return &PublishAttempt{}, false, err
	}
	return a, has, err
}

// PublishAttemptLockKey is the lock of a ref's attempt row while a Before each push task's commits land, and of every
// change to that row meanwhile.
func PublishAttemptLockKey(id int64) string {
	return "anorak_publish_attempt:" + strconv.FormatInt(id, 10)
}

// PublishTaskBranches are the branches of the repository's Before each push tasks, which are never published.
func PublishTaskBranches(ctx context.Context, repoID int64) (map[string]bool, error) {
	var branches []string
	if err := db.GetEngine(ctx).Table("anorak_agent_task").Where("repo_id = ? AND publish_attempt <> '' AND branch <> ''", repoID).Cols("branch").Find(&branches); err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(branches))
	for _, b := range branches {
		out[b] = true
	}
	return out, nil
}

// IsPublishTaskBranch reports whether branch is a Before each push task's branch.
func IsPublishTaskBranch(ctx context.Context, repoID int64, branch string) (bool, error) {
	return db.GetEngine(ctx).Table("anorak_agent_task").Where("repo_id = ? AND publish_attempt <> '' AND branch = ?", repoID, branch).Exist()
}

// GetPublishTask is the Before each push task of an attempt, by the attempt's key.
func GetPublishTask(ctx context.Context, repoID int64, attempt string) (*AgentTask, bool, error) {
	t := &AgentTask{}
	has, err := db.GetEngine(ctx).Where("repo_id = ? AND publish_attempt = ?", repoID, attempt).Get(t)
	return t, has, err
}

// PublishAttemptRunning reports whether a running attempt of the repository is decided by the Actions run, which is
// what lets Anorak's own run of the before-push agent through.
func PublishAttemptRunning(ctx context.Context, repoID, actionRunID int64) (bool, error) {
	return db.GetEngine(ctx).Where("repo_id = ? AND action_run_id = ? AND state = ?", repoID, actionRunID, PublishAttemptStateRunning).Exist(new(PublishAttempt))
}

// An attempt's state, as the pusher and the header's On GitHub button read it.
const (
	PublishAttemptStateStarting = "starting"
	PublishAttemptStateRunning  = "running" // its run is deciding it
	PublishAttemptStateHeld     = "held"
	PublishAttemptStateRetry    = "retry" // Check again: a new attempt on the held object
)

// PublishAttemptsShown is what the repository's attempts add to its On GitHub button: "held" while one holds a push,
// "getting_ready" while one is checking, else nothing.
func PublishAttemptsShown(ctx context.Context, repoID int64) (string, error) {
	held, err := db.GetEngine(ctx).Where("repo_id = ? AND state = ?", repoID, PublishAttemptStateHeld).Exist(new(PublishAttempt))
	if err != nil || held {
		return util.Iif(held, "held", ""), err
	}
	checking, err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID}.And(builder.In("state", PublishAttemptStateStarting, PublishAttemptStateRunning, PublishAttemptStateRetry))).
		Exist(new(PublishAttempt))
	return util.Iif(checking, "getting_ready", ""), err
}

// BeforePublishingWorkflow is the WorkflowID of Anorak's own run of the before-push agent: no file has a colon in its name.
const BeforePublishingWorkflow = "anorak:before-publishing"

// ListPublishAttempts is the repository's attempt rows.
func ListPublishAttempts(ctx context.Context, repoID int64) ([]*PublishAttempt, error) {
	var list []*PublishAttempt
	return list, db.GetEngine(ctx).Where("repo_id = ?", repoID).Asc("id").Find(&list)
}

// PublishException is a public check finding a repository admin marked as not a secret: it holds for that rule, file,
// line and commit only.
type PublishException struct {
	ID          int64              `xorm:"pk autoincr"`
	RepoID      int64              `xorm:"UNIQUE(finding) NOT NULL"`
	Rule        string             `xorm:"VARCHAR(64) UNIQUE(finding) NOT NULL"`
	Path        string             `xorm:"VARCHAR(1024) UNIQUE(finding) NOT NULL"`
	Line        int                `xorm:"UNIQUE(finding) NOT NULL"`
	CommitSHA   string             `xorm:"VARCHAR(64) UNIQUE(finding) NOT NULL"`
	UserID      int64              `xorm:"NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*PublishException) TableName() string { return "anorak_publish_exception" }

// PublishMove is one update of a branch of a published repository, recorded as its push lands, in the order Git made
// them: Run is the Anorak run whose job pushed it, when that is known for sure.
type PublishMove struct {
	ID          int64              `xorm:"pk autoincr"`
	RepoID      int64              `xorm:"INDEX(ref) NOT NULL"`
	RefHash     string             `xorm:"VARCHAR(64) INDEX(ref) NOT NULL"`
	OldSHA      string             `xorm:"VARCHAR(64) INDEX(ref) NOT NULL"`
	NewSHA      string             `xorm:"VARCHAR(64) NOT NULL"`
	PusherID    int64              `xorm:"NOT NULL DEFAULT 0"`
	Run         int64              `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix timeutil.TimeStamp `xorm:"created INDEX"`
}

func (*PublishMove) TableName() string { return "anorak_publish_move" }

// LastPublishMoveID is the id of ref's last recorded move, 0 for none.
func LastPublishMoveID(ctx context.Context, repoID int64, ref string) (int64, error) {
	m := &PublishMove{}
	_, err := db.GetEngine(ctx).Where("repo_id = ? AND ref_hash = ?", repoID, PublishRefHash(ref)).Desc("id").Cols("id").Get(m)
	return m.ID, err
}

// PublishMovesAfter is ref's moves recorded after the move afterID, oldest first, at most limit.
func PublishMovesAfter(ctx context.Context, repoID int64, ref string, afterID int64, limit int) ([]*PublishMove, error) {
	moves := make([]*PublishMove, 0, limit)
	return moves, db.GetEngine(ctx).Where("repo_id = ? AND ref_hash = ? AND id > ?", repoID, PublishRefHash(ref), afterID).Asc("id").Limit(limit).Find(&moves)
}

// DropOldPublishMoves forgets the moves recorded before.
func DropOldPublishMoves(ctx context.Context, before timeutil.TimeStamp) error {
	_, err := db.GetEngine(ctx).Where("created_unix < ?", before).Delete(new(PublishMove))
	return err
}

func init() {
	db.RegisterModel(new(Publish))
	db.RegisterModel(new(PublishException))
	db.RegisterModel(new(PublishAttempt))
	db.RegisterModel(new(PublishMove))
}

// HostName is what the host is called: GitHub, GitLab or Bitbucket.
func (p *Publish) HostName() string {
	switch p.Host {
	case "gitlab":
		return "GitLab"
	case "bitbucket":
		return "Bitbucket"
	}
	return "GitHub"
}

// PageURL is the repository's page on the host.
func (p *Publish) PageURL() string {
	switch {
	case p.Host == "bitbucket":
		return "https://bitbucket.org/" + p.Owner + "/" + p.Name
	case p.Host != "gitlab":
		return "https://github.com/" + p.Owner + "/" + p.Name
	case p.BaseURL == "":
		return "https://gitlab.com/" + p.Owner + "/" + p.Name
	}
	return p.BaseURL + "/" + p.Owner + "/" + p.Name
}

// GetPublish is where the repository is published, if it is.
func GetPublish(ctx context.Context, repoID int64) (*Publish, bool, error) {
	p := &Publish{}
	has, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Get(p)
	return p, has, err
}

// ListPublishesOn is every repository published on the host.
func ListPublishesOn(ctx context.Context, host, baseURL string) ([]*Publish, error) {
	var list []*Publish
	return list, db.GetEngine(ctx).Where("host = ? AND base_url = ?", host, baseURL).Find(&list)
}

// ListPublishExceptions is the repository's findings marked not a secret.
func ListPublishExceptions(ctx context.Context, repoID int64) ([]*PublishException, error) {
	var list []*PublishException
	return list, db.GetEngine(ctx).Where("repo_id = ?", repoID).Find(&list)
}

// DeletePublishRow forgets one publish row, when cond holds for it, and its repository's findings marked not a secret;
// it says whether it did.
func DeletePublishRow(ctx context.Context, p *Publish, cond builder.Cond) (bool, error) {
	deleted := false
	err := db.WithTx(ctx, func(ctx context.Context) error {
		n, err := db.GetEngine(ctx).ID(p.ID).Where(cond).Delete(new(Publish))
		if err != nil || n == 0 {
			return err
		}
		deleted = true
		return deletePublishChildren(ctx, p.RepoID)
	})
	return deleted, err
}

// DeletePublish forgets where the repository is published and its findings marked not a secret.
func DeletePublish(ctx context.Context, repoID int64) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		if _, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Delete(new(Publish)); err != nil {
			return err
		}
		return deletePublishChildren(ctx, repoID)
	})
}

// deletePublishChildren forgets the repository's findings marked not a secret, its before-push attempts and its moves.
func deletePublishChildren(ctx context.Context, repoID int64) error {
	for _, bean := range []any{new(PublishException), new(PublishAttempt), new(PublishMove)} {
		if _, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Delete(bean); err != nil {
			return err
		}
	}
	return nil
}

// ListPublishHosts is every host (kind and self-hosted address) a repository is published on.
func ListPublishHosts(ctx context.Context) ([][2]string, error) {
	var rows []*Publish
	if err := db.GetEngine(ctx).Distinct("host", "base_url").Find(&rows); err != nil {
		return nil, err
	}
	hosts := make([][2]string, 0, len(rows))
	for _, r := range rows {
		hosts = append(hosts, [2]string{r.Host, r.BaseURL})
	}
	return hosts, nil
}
