// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/structs"

	"github.com/stretchr/testify/assert"
)

func TestFleetVisibilityProblem(t *testing.T) {
	user := func(org bool, v structs.VisibleType) *user_model.User {
		u := &user_model.User{Name: "o", Visibility: v}
		if org {
			u.Type = user_model.UserTypeOrganization
		}
		return u
	}
	for _, c := range []struct {
		name    string
		private bool
		owner   *user_model.User
		refused bool
	}{
		{"public repo, public user", false, user(false, structs.VisibleTypePublic), false},
		{"public repo, public org", false, user(true, structs.VisibleTypePublic), false},
		{"private repo, private user", true, user(false, structs.VisibleTypePrivate), false},
		{"private repo, public user", true, user(false, structs.VisibleTypePublic), true},
		{"private repo, limited user", true, user(false, structs.VisibleTypeLimited), true},
		{"private repo, private org: members read its packages", true, user(true, structs.VisibleTypePrivate), true},
	} {
		repo := &repo_model.Repository{Name: "fleet", OwnerName: "o", IsPrivate: c.private, Owner: c.owner}
		assert.Equal(t, c.refused, fleetVisibilityProblem(repo) != "", c.name)
	}
}
