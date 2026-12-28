// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
)

// GitHostSignIn is a person's sign-in to a Git host on their account (issue 1598,
// rule 3): one per person, host and address, the token encrypted with the instance's secret key and never shown again.
type GitHostSignIn struct {
	ID          int64              `xorm:"pk autoincr"`
	UserID      int64              `xorm:"UNIQUE(user_host) NOT NULL"`
	Host        string             `xorm:"VARCHAR(16) UNIQUE(user_host) NOT NULL"`
	BaseURL     string             `xorm:"VARCHAR(255) UNIQUE(user_host) NOT NULL DEFAULT ''"` // a self-hosted host's address; empty for the public service
	Kind        string             `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"`
	TokenEnc    string             `xorm:"TEXT"`
	TokenHint   string             `xorm:"VARCHAR(8) NOT NULL DEFAULT ''"`
	Login       string             `xorm:"NOT NULL DEFAULT ''"`
	Missing     string             `xorm:"NOT NULL DEFAULT ''"` // comma-separated codes of what the token can't do
	ExpiresUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	CheckedUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	CheckError  string             `xorm:"TEXT"` // the last failed check, empty after a good one
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (*GitHostSignIn) TableName() string { return "anorak_git_host_signin" }

func init() {
	db.RegisterModel(new(GitHostSignIn))
}

// GetGitHostSignIn is the person's sign-in to a host, if they have one.
func GetGitHostSignIn(ctx context.Context, userID int64, host, baseURL string) (*GitHostSignIn, bool, error) {
	s := &GitHostSignIn{}
	has, err := db.GetEngine(ctx).Where("user_id = ? AND host = ? AND base_url = ?", userID, host, baseURL).Get(s)
	return s, has, err
}

// ListGitHostSignIns is every sign-in of the person.
func ListGitHostSignIns(ctx context.Context, userID int64) ([]*GitHostSignIn, error) {
	var list []*GitHostSignIn
	return list, db.GetEngine(ctx).Where("user_id = ?", userID).OrderBy("host, base_url").Find(&list)
}

var gitHostSignInCols = []string{"kind", "token_enc", "token_hint", "login", "missing", "expires_unix", "checked_unix", "check_error"}

// SaveGitHostSignIn keeps the person's sign-in to a host, replacing the one they had.
func SaveGitHostSignIn(ctx context.Context, s *GitHostSignIn) error {
	update := func() (int64, error) {
		return db.GetEngine(ctx).Where("user_id = ? AND host = ? AND base_url = ?", s.UserID, s.Host, s.BaseURL).Cols(gitHostSignInCols...).Update(s)
	}
	if n, err := update(); err != nil || n > 0 {
		return err
	}
	if err := db.Insert(ctx, s); err != nil {
		if _, has, getErr := GetGitHostSignIn(ctx, s.UserID, s.Host, s.BaseURL); getErr != nil || !has {
			return err
		}
		_, err = update() // another sign-in inserted it meanwhile: this one wins
		return err
	}
	return nil
}

// DeleteGitHostSignIn forgets the person's sign-in to a host.
func DeleteGitHostSignIn(ctx context.Context, userID int64, host, baseURL string) error {
	_, err := db.GetEngine(ctx).Where("user_id = ? AND host = ? AND base_url = ?", userID, host, baseURL).Delete(&GitHostSignIn{})
	return err
}
