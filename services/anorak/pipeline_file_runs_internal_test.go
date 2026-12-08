// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadableCodeReposCapsReadableOnes(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	defer test.MockVariableValue(&maxPipelineCodeRepos, 1)()
	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	_, _, visible, err := readableCodeRepos(t.Context(), user4, []int64{4, 2}) // user2/repo2 is private to user4 and comes first, user5/repo4 is public
	require.NoError(t, err)
	assert.Equal(t, []int64{4}, visible, "an unreadable repo takes no place under the cap")
}
