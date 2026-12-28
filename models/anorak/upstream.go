// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
)

// AgentUpstream is how Anorak signs in to a repo's upstream on GitHub to send work there
//: a personal access token, or a GitHub App whose installation
// tokens it makes; one row per repo, secrets encrypted with the instance's secret key, never given to agents or
// terminals.
type AgentUpstream struct {
	ID               int64              `xorm:"pk autoincr"`
	RepoID           int64              `xorm:"UNIQUE NOT NULL"`
	Kind             string             `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"` // fine_grained, classic or app; empty without a sign-in
	TokenEnc         string             `xorm:"TEXT"`                            // a token's
	TokenHint        string             `xorm:"VARCHAR(8) NOT NULL DEFAULT ''"`  // a token's last characters
	TokenLogin       string             `xorm:"NOT NULL DEFAULT ''"`             // whom a token signs in as, or the app's slug
	AppID            int64              `xorm:"NOT NULL DEFAULT 0"`
	AppKeyEnc        string             `xorm:"TEXT"`               // the app's private key
	InstallationID   int64              `xorm:"NOT NULL DEFAULT 0"` // the app's installation on the repo it pushes to
	TokenCheckedUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	ForkOwner        string             `xorm:"NOT NULL DEFAULT ''"` // the owner's fork to send to, when not upstream itself
	ForkName         string             `xorm:"NOT NULL DEFAULT ''"`
	FetchedUnix      timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"` // the upstream's branches were last fetched, or tried
	FetchError       string             `xorm:"TEXT"`
	CreatedUnix      timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix      timeutil.TimeStamp `xorm:"updated"`
}

func (*AgentUpstream) TableName() string { return "anorak_upstream" }

// AgentUpstreamSend is a task's work sent upstream: the branch it went to and the pull request it opened there, which
// later sends update; one row per task.
type AgentUpstreamSend struct {
	ID         int64  `xorm:"pk autoincr"`
	RepoID     int64  `xorm:"UNIQUE(repo_task) NOT NULL"`
	TaskIndex  int64  `xorm:"UNIQUE(repo_task) NOT NULL"`
	HeadOwner  string `xorm:"NOT NULL DEFAULT ''"` // the repo pushed to on GitHub: the upstream or a fork
	HeadName   string `xorm:"NOT NULL DEFAULT ''"`
	HeadBranch string `xorm:"NOT NULL DEFAULT ''"`
	PushedSHA  string `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	// whose sign-in sent it last: 0 for the repo's own, else the person's account sign-in; and the login it signed in as
	SignInUserID int64  `xorm:"NOT NULL DEFAULT 0"`
	SignInLogin  string `xorm:"NOT NULL DEFAULT ''"`
	PullNumber   int64  `xorm:"NOT NULL DEFAULT 0"`
	PullURL      string `xorm:"VARCHAR(512) NOT NULL DEFAULT ''"`
	// the pull request as GitHub last told it: open, closed or merged, its head's checks, and the reviews' verdicts
	PullState        string             `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"`
	ChecksState      string             `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"` // success, pending, failure, or empty without checks
	Approvals        int                `xorm:"NOT NULL DEFAULT 0"`
	ChangesRequested int                `xorm:"NOT NULL DEFAULT 0"`
	PolledUnix       timeutil.TimeStamp `xorm:"INDEX NOT NULL DEFAULT 0"`
	PolledSignedIn   bool               `xorm:"NOT NULL DEFAULT false"` // the last read had a sign-in, which a private upstream needs
	CreatedUnix      timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix      timeutil.TimeStamp `xorm:"updated"`
}

func (*AgentUpstreamSend) TableName() string { return "anorak_upstream_send" }

func init() {
	db.RegisterModel(new(AgentUpstream))
	db.RegisterModel(new(AgentUpstreamSend))
}

// GetAgentUpstreamSend is what the task sent upstream, if anything.
func GetAgentUpstreamSend(ctx context.Context, repoID, index int64) (*AgentUpstreamSend, bool, error) {
	s := &AgentUpstreamSend{}
	has, err := db.GetEngine(ctx).Where("repo_id = ? AND task_index = ?", repoID, index).Get(s)
	return s, has, err
}

// GetAgentUpstream is the repo's upstream row, if it has one.
func GetAgentUpstream(ctx context.Context, repoID int64) (*AgentUpstream, bool, error) {
	u := &AgentUpstream{}
	has, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Get(u)
	return u, has, err
}
