// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cmd

import (
	"strings"
	"testing"

	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckNewUser(t *testing.T) {
	defer test.MockVariableValue(&setting.MinPasswordLength)()
	defer test.MockVariableValue(&setting.PasswordComplexity)()
	run := func(stdin string, args ...string) (string, error) {
		var out strings.Builder
		c := newCheckNewUserCommand()
		c.Writer, c.Reader = &out, strings.NewReader(stdin)
		err := c.Run(t.Context(), append([]string{"check-new-user"}, args...))
		return out.String(), err
	}

	out, err := run("", "--suggest-from-email", "John.Doe+work@example.com")
	require.NoError(t, err)
	assert.Equal(t, "john.doe\n", out)
	out, err = run("", "--suggest-from-email", "api@example.com")
	require.NoError(t, err)
	assert.Empty(t, out, "no usable name, no suggestion")
	_, err = run("", "--suggest-from-email", "a@example.com", "--username", "a")
	assert.Error(t, err)
	_, err = run("")
	assert.Error(t, err, "nothing to check")

	_, err = run("long enough\n", "--username", "user123", "--email", "user123@example.com", "--password-file", "-")
	require.NoError(t, err)
	for _, args := range [][]string{
		{"--username", ""},
		{"--username", "api"},
		{"--username", "a..b"},
		{"--username", strings.Repeat("a", 41)},
		{"--email", ""},
		{"--email", "not an email"},
		{"--email", strings.Repeat("a", 250) + "@example.com"},
	} {
		_, err = run("", args...)
		assert.Error(t, err, args)
	}
	_, err = run("", "--username", "api")
	assert.EqualError(t, err, "api is reserved")
	_, err = run("short\n", "--password-file", "-")
	assert.ErrorContains(t, err, "at least 8 characters", "the rules of a config without any")
	_, err = run(strings.Repeat("a", 256), "--password-file", "-")
	assert.ErrorContains(t, err, "at most 255 characters")
}
