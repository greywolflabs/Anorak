// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// GitHost is a Git host on your account, and your sign-in to it
type GitHost struct {
	// Host is github, gitlab or bitbucket
	Host string `json:"host"`
	Name string `json:"name"`
	// BaseURL is a self-hosted GitLab's address, empty for github.com and gitlab.com
	BaseURL string `json:"base_url"`
	// Address is the host's name and path as people read it: github.com, gitlab.com, git.example.com
	Address string `json:"address"`
	// Available is whether the host can be signed in to: true for every host
	Available bool `json:"available"`
	SignedIn  bool `json:"signed_in"`
	// Kind is classic or fine_grained on GitHub, personal on GitLab, api_token on Bitbucket
	Kind      string `json:"kind,omitempty"`
	TokenHint string `json:"token_hint,omitempty"` // the token's last four characters; the token itself never
	Login     string `json:"login,omitempty"`
	// Missing names what the token can't do. GitHub: push (no code at all), private (only public repositories),
	// workflow (no workflow files), unknown_perms (a fine-grained token, whose account and permissions GitHub doesn't
	// show). GitLab: gitlab_api (no api scope: it can't make projects or list groups), gitlab_write (it can't push),
	// gitlab_unknown (GitLab before 15.5 doesn't show a token's scopes). Bitbucket: bitbucket_workspaces (no
	// read:workspace scope: workspaces are typed), bitbucket_unknown (always: Bitbucket doesn't show a token's scopes)
	Missing    []string   `json:"missing,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	CheckedAt  *time.Time `json:"checked_at,omitempty"`
	CheckError string     `json:"check_error,omitempty"` // the host refused the token at the last Check
}

// GitHostSignInOption signs you in to a Git host with a personal access token
type GitHostSignInOption struct {
	// required: true
	Host string `json:"host"`
	// BaseURL is a self-hosted GitLab's address (https only), empty for github.com and gitlab.com
	BaseURL string `json:"base_url"`
	// required: true
	Token string `json:"token"`
}
