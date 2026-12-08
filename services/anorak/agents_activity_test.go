// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"
	"time"

	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNotifyActivity: a person hears at once, then at most once a spell, the last call in it included.
func TestNotifyActivity(t *testing.T) {
	var sent []int64
	var trailing []func()
	defer test.MockVariableValue(&activityEvery, time.Hour)()
	defer test.MockVariableValue(&publishActivity, func(ids ...int64) { sent = append(sent, ids...) })()
	defer test.MockVariableValue(&activityAfter, func(_ time.Duration, f func()) { trailing = append(trailing, f) })()

	notifyActivity(7, 7, 8)
	assert.ElementsMatch(t, []int64{7, 8}, sent, "once each, at once")
	notifyActivity(7)
	notifyActivity(7)
	assert.ElementsMatch(t, []int64{7, 8}, sent, "not again within the spell")
	require.Len(t, trailing, 1, "one trailing notice for the spell")
	trailing[0]()
	assert.ElementsMatch(t, []int64{7, 8, 7}, sent, "the trailing notice")
	notifyActivity(7)
	assert.Len(t, trailing, 2, "a call after it waits for the next spell")
}
