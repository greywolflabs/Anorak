// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
)

// TestStoppedOnSame: auto pilot doesn't start another run after its own stopped part way while the pull requests still
// open are as that run pinned them, home first or last, and does once one of them moved or a person's run stopped.
func TestStoppedOnSame(t *testing.T) {
	const home, billing, web, pilot = 1, 2, 3, 7
	pins := map[int64]agent.MergePR{home: {PRID: 10, Index: 1, Head: "a"}, billing: {PRID: 20, Index: 4, Head: "b"}, web: {PRID: 30, Index: 9, Head: "c"}}
	stopped := &anorak_model.AgentTask{MergeState: agent.MergeStopped, MergeBy: pilot, MergePins: pins}
	homeFirst := map[int64]agent.MergePR{billing: pins[billing], web: pins[web]} // home merged, then billing stopped
	homeLast := map[int64]agent.MergePR{home: pins[home], web: pins[web]}        // billing merged, then web stopped
	assert.True(t, stoppedOnSame(stopped, pilot, homeFirst))
	assert.True(t, stoppedOnSame(stopped, pilot, homeLast))

	moved := map[int64]agent.MergePR{home: pins[home], web: {PRID: 30, Index: 9, Head: "d"}}
	assert.False(t, stoppedOnSame(stopped, pilot, moved), "a new head is worth another run")
	replaced := map[int64]agent.MergePR{home: pins[home], web: {PRID: 31, Index: 11, Head: "c"}}
	assert.False(t, stoppedOnSame(stopped, pilot, replaced))
	assert.False(t, stoppedOnSame(stopped, 8, homeLast), "a person's run")
	finished := *stopped
	finished.MergeState = agent.MergeFinished
	assert.False(t, stoppedOnSame(&finished, pilot, homeLast))
}
