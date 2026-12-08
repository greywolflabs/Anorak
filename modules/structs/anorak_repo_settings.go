// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// RepoPublicAccess is what people without access to a repository see of each of its units, keyed by the unit's name
// (repo.code, repo.issues, repo.pulls, repo.releases, repo.wiki, repo.projects, repo.packages, repo.actions): not-set,
// anonymous-read (everyone, signed in or not, reads it), everyone-read (every signed-in user reads it) or
// everyone-write (wiki only: every signed-in user edits it). It applies to private repositories too.
type RepoPublicAccess map[string]string

// ActionsTokenPermissions is what the token of an Actions job may do in its repository
type ActionsTokenPermissions struct {
	// a repository's own settings instead of its owner's; only a repository's answer has it
	OverrideOwnerConfig *bool `json:"override_owner_config,omitempty"`
	// permissive or restricted
	TokenPermissionMode string `json:"token_permission_mode"`
	// the most a job's token may do per unit (none, read or write), keyed as RepoPublicAccess; null when unlimited
	MaxTokenPermissions map[string]string `json:"max_token_permissions"`
	// the owner's repositories whose jobs' tokens may also read its other repositories; only an owner's answer has it
	AllowedCrossRepos []string `json:"allowed_cross_repos,omitempty"`
}

// EditActionsTokenPermissionsOption changes what Actions job tokens may do: fields left out keep their value
type EditActionsTokenPermissionsOption struct {
	// a repository only: true uses the repository's own settings below, false its owner's
	OverrideOwnerConfig *bool `json:"override_owner_config"`
	// permissive or restricted
	TokenPermissionMode *string `json:"token_permission_mode"`
	// replaces the whole limit, a unit left out is none; null removes the limit
	MaxTokenPermissions map[string]string `json:"max_token_permissions"`
	// an owner only: replaces the list, by repository name
	AllowedCrossRepos []string `json:"allowed_cross_repos"`
}

// LFSObject is a Git LFS object stored for a repository
type LFSObject struct {
	Oid  string `json:"oid"`
	Size int64  `json:"size"`
	// swagger:strfmt date-time
	Created time.Time `json:"created_at"`
}
