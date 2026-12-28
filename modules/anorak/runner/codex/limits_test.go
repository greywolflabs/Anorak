// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package codex

import (
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"

	"github.com/stretchr/testify/assert"
)

// TestNotUpdated: a first read that answers after an update gives only the windows the update didn't name.
func TestNotUpdated(t *testing.T) {
	read := &runner.Limits{Limited: new(false), Windows: []agent.LimitWindow{{Name: "codex.primary", UsedPercent: 1}, {Name: "codex.secondary", UsedPercent: 3}}}
	assert.Equal(t, read, notUpdated(read, nil))
	assert.Equal(t, []agent.LimitWindow{{Name: "codex.secondary", UsedPercent: 3}}, notUpdated(read, map[string]bool{"codex.primary": true}).Windows)
	assert.Nil(t, notUpdated(read, map[string]bool{"codex.primary": true, "codex.secondary": true}))
	assert.Nil(t, notUpdated(read, map[string]bool{"codex.primary": true, limitedKey: true}).Limited, "an update said whether it is limited")
}
