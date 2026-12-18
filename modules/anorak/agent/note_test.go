// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestProgramNote(t *testing.T) {
	for in, want := range map[string]string{
		"": "",
		"\n  \n\x1b[31mError:\x1b[0m  Eligibility check failed: not eligible.\nmore": "Eligibility check failed: not eligible.",
		"fatal: signed in as tj.p+x@mail.example.com (id 7)":                         "signed in as [email] (id 7)",
		"open https://accounts.example.com/verify?token=abc&user=7 to verify":        "open https://accounts.example.com/verify to verify",
		"read /home/tj/.gemini/config/mcp_config.json: unexpected EOF":               "read ~/.gemini/config/mcp_config.json: unexpected EOF",
		"can't write /srv/anorak/hosts/7/state: denied":                              "can't write [path]: denied",
		"bad token ya29.a0AfH6SMBx3kq9ZpQ_7rTt-uV in the store":                      "bad token [hidden] in the store",
		"needs version 1.5.27 of agy, has node 22.23.1":                              "needs version 1.5.27 of agy, has node 22.23.1",
	} {
		assert.Equal(t, want, ProgramNote(in), in)
	}
	for _, c := range [][2]string{
		{"no access to /secret", "no access to [path]"},
		{"key a1b2c3d4e5f6g7h8 was refused", "key [hidden] was refused"},
		{"session abcDEFghiJKLmnoPQRstuVWX expired", "session [hidden] expired"},
		{"refused api_key=shortkey, account: tj-smith and user=\"T J\"", "refused api_key=[hidden], account: [hidden] and user=[hidden]"},
		{"sent Bearer abcdefgh123 to generativelanguage.googleapis.com", "sent Bearer [hidden] to generativelanguage.googleapis.com"},
		{"Your current account is not eligible for Antigravity.", "Your current account is not eligible for Antigravity."},
	} {
		assert.Equal(t, c[1], ProgramNote(c[0]), c[0])
	}
	assert.Equal(t, "tab here and bidi", ProgramNote("tab\there and \u202e bidi"))
	long := ProgramNote(strings.Repeat("日本語 ", 100))
	assert.LessOrEqual(t, len(long), MaxNoteBytes)
	assert.True(t, ValidNote(long), "cut on a character")
	assert.True(t, strings.HasSuffix(long, "語…"), "and at a word")
	assert.False(t, ValidNote("two\nlines"))
	assert.False(t, ValidNote(strings.Repeat("a", MaxNoteBytes+1)))
}

func TestValidateConnections(t *testing.T) {
	ok := ConnectionReport{Person: 2, Engine: EngineAntigravity}
	for _, r := range []ConnectionReport{
		ok,
		{Person: 2, Engine: EngineAntigravity, Result: CheckFailed},
		{Person: 2, Engine: EngineAntigravity, Result: CheckFailed, Note: "the server is busy"},
		{Person: 2, Engine: EngineAntigravity, Result: SignInUnusable, Note: "not eligible"},
	} {
		assert.NoError(t, ValidateConnections([]ConnectionReport{r}), r)
	}
	for name, r := range map[string]ConnectionReport{
		"note without a result": {Person: 2, Engine: EngineAntigravity, Note: "hi"},
		"connected and failed":  {Person: 2, Engine: EngineAntigravity, Connected: true, Login: LoginSubscription, Result: CheckFailed},
		"unknown result":        {Person: 2, Engine: EngineAntigravity, Result: "maybe"},
		"two lines":             {Person: 2, Engine: EngineAntigravity, Result: CheckFailed, Note: "a\nb"},
	} {
		assert.Error(t, ValidateConnections([]ConnectionReport{r}), name)
	}
}
