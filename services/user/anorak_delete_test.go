// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDeleteUserRetiresPersonHost(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	host := &anorak_model.AgentRunner{Level: anorak_model.HostLevelPerson, OwnerID: 8, UUID: "0196f6a0-0000-7000-8000-000000000008", TokenHash: "h8", State: anorak_model.HostActive}
	require.NoError(t, db.Insert(ctx, host))
	require.NoError(t, DeleteUser(ctx, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 8}), false))
	got := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: host.ID})
	assert.Equal(t, anorak_model.HostRetiring, got.State, "retired for the reconcile to clean up, not deleted with the account")
}
