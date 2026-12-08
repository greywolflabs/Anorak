// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	repo_model "gitea.dev/models/repo"

	"github.com/stretchr/testify/assert"
)

func TestPromoteStyle(t *testing.T) {
	assert.Equal(t, repo_model.MergeStyleSquash, promoteStyle(&repo_model.PullRequestsConfig{AllowMerge: true, AllowSquash: true, DefaultMergeStyle: repo_model.MergeStyleMerge}))
	assert.Equal(t, repo_model.MergeStyleRebase, promoteStyle(&repo_model.PullRequestsConfig{AllowMerge: true, AllowRebase: true, DefaultMergeStyle: repo_model.MergeStyleRebase}), "squash off: the store's usual style")
	assert.Empty(t, promoteStyle(&repo_model.PullRequestsConfig{}))
}
