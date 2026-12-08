// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package user_test

import (
	"strings"
	"testing"

	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSuggestUsername(t *testing.T) {
	for email, want := range map[string]string{
		"user123@example.com":                      "user123",
		"John.Doe+work@example.com":                "john.doe",
		"josé.núñez@example.com":                   "jose.nunez",
		"o'brien@example.com":                      "obrien",
		"jo~hn doe@example.com":                    "johndoe",
		"a..b__c-.-d@example.com":                  "a.b_c-d",
		"_x_@example.com":                          "x",
		"api@example.com":                          "", // reserved
		"me.keys@example.com":                      "", // a reserved pattern
		"+tag@example.com":                         "",
		"...@example.com":                          "",
		"@example.com":                             "",
		strings.Repeat("a", 40) + "@example.com":   strings.Repeat("a", 40),
		strings.Repeat("a", 39) + ".b@example.com": "", // too long
	} {
		assert.Equal(t, want, user_model.SuggestUsername(email), email)
	}
}

func TestCheckNewUsername(t *testing.T) {
	assert.NoError(t, user_model.CheckNewUsername("user123"))
	assert.NoError(t, user_model.CheckNewUsername(strings.Repeat("a", 40)))
	for _, name := range []string{"", "-a", "a-", "a..b", "a b", "api", "x.png", strings.Repeat("a", 41)} {
		assert.Error(t, user_model.CheckNewUsername(name), name)
	}
}

func TestSuggestFreeUsername(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	for email, want := range map[string]string{
		"newcomer@example.com":                   "newcomer",
		"User2@example.com":                      "user2-2", // user2 is taken
		"api@example.com":                        "",
		strings.Repeat("a", 39) + "@example.com": strings.Repeat("a", 39),
	} {
		got, err := user_model.SuggestFreeUsername(t.Context(), email)
		require.NoError(t, err)
		assert.Equal(t, want, got, email)
	}
}
