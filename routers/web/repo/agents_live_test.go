// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAgentsLiveFilter(t *testing.T) {
	f := &agentsLiveFilter{last: 5, seenHead: 5}
	assert.Equal(t, agentsLiveDrop, f.message([]byte(`{"seq":5}`)), "the client reads up to the head from the API")
	assert.Equal(t, agentsLiveForward, f.message([]byte(`{"seq":6}`)))
	assert.Equal(t, agentsLiveDrop, f.message([]byte(`{"seq":6}`)), "a duplicate")
	assert.Equal(t, agentsLiveForward, f.message([]byte(`{"kind":"delta.message","after":6}`)))
	assert.Equal(t, agentsLiveDrop, f.message([]byte(`{"kind":"delta.message","after":5}`)), "a delta older than what was sent")
	assert.Equal(t, agentsLiveResync, f.message([]byte(`{"seq":8}`)), "a missed event")
	assert.Equal(t, agentsLiveDrop, f.message([]byte(`not json`)))
	assert.Equal(t, agentsLiveForward, f.message([]byte(`{"type":"state"}`)), "a change that writes no event, such as Add code")

	assert.False(t, f.head(7), "an event can still be on its way at one check")
	assert.True(t, f.head(7), "but not at the next")
	f.last = 7
	assert.False(t, f.head(7))
}

func TestIsLogoutOf(t *testing.T) {
	assert.True(t, isLogoutOf([]byte("a\n"+`{"eventType":"logout"}`), "a"))
	assert.True(t, isLogoutOf([]byte("\n"+`{"eventType":"logout"}`), "a"), "every session")
	assert.False(t, isLogoutOf([]byte("b\n"+`{"eventType":"logout"}`), "a"))
	assert.False(t, isLogoutOf([]byte("\n"+`{"eventType":"other"}`), "a"))
}
