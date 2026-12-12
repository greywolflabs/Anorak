// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestEscapeName escapes every name git refuses in a tree on some filesystem, and names that already look escaped,
// so each kept name restores to exactly the name it was.
func TestEscapeName(t *testing.T) {
	for name, kept := range map[string]string{
		"notes.txt":                   "notes.txt",
		".git":                        "~anorak~.git",
		".GIT..":                      "~anorak~.GIT..",
		".git:stream":                 "~anorak~.git:stream",
		".g\u200cit":                  "~anorak~.g\u200cit",
		"GIT~1":                       "~anorak~GIT~1",
		".gitmodules":                 "~anorak~.gitmodules",
		".gitattributes":              "~anorak~.gitattributes",
		"~anorak~.git":                "~anorak~~anorak~.git",
		"~anorak~~anorak~.gitmodules": "~anorak~~anorak~~anorak~.gitmodules",
		"~anorak~notes.txt":           "~anorak~notes.txt",
		"~anorak~":                    "~anorak~",
		".github":                     ".github",
		"git~x":                       "git~x",
	} {
		assert.Equal(t, kept, escapeName(name), name)
		assert.Equal(t, name, unescapeName(kept), kept)
	}
}
