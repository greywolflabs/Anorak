// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package webpush

import (
	"context"

	user_model "gitea.dev/models/user"
)

// Event is what a push is about; each but EventTest has a checkbox in Settings → Notifications.
type Event string

const (
	EventNeedsYou        Event = "needs_you"
	EventPlanReady       Event = "plan_ready"
	EventFailed          Event = "failed"
	EventFinished        Event = "finished"
	EventMentioned       Event = "mentioned"
	EventReviewRequested Event = "review_requested"
	EventAssigned        Event = "assigned"
	EventTest            Event = "test"
)

// Events are the choosable events in the order the settings page lists them, each with whether it's on by default.
var Events = []struct {
	Event   Event
	Default bool
}{
	{EventNeedsYou, true},
	{EventPlanReady, true},
	{EventFailed, true},
	{EventFinished, false},
	{EventMentioned, true},
	{EventReviewRequested, true},
	{EventAssigned, true},
}

const settingKeyPushEvents = "anorak.push_events"

// Preferences gives each choosable event and whether the person wants pushes for it; events they never set keep
// their default, so a new event starts as its default for everyone.
func Preferences(ctx context.Context, userID int64) (map[Event]bool, error) {
	saved, err := user_model.GetUserSettingJSON(ctx, userID, settingKeyPushEvents, map[Event]bool{})
	if err != nil {
		return nil, err
	}
	prefs := make(map[Event]bool, len(Events))
	for _, e := range Events {
		on, ok := saved[e.Event]
		prefs[e.Event] = on || !ok && e.Default
	}
	return prefs, nil
}

// SavePreferences stores the person's choice for every choosable event: those in on are on, the rest off.
func SavePreferences(ctx context.Context, userID int64, on map[Event]bool) error {
	prefs := make(map[Event]bool, len(Events))
	for _, e := range Events {
		prefs[e.Event] = on[e.Event]
	}
	return user_model.SetUserSettingJSON(ctx, userID, settingKeyPushEvents, prefs)
}

// Wants reports whether the person wants pushes for the event.
func Wants(ctx context.Context, userID int64, event Event) (bool, error) {
	prefs, err := Preferences(ctx, userID)
	return prefs[event], err
}
