// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package cron

import (
	"context"
	"sync"

	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/modules/updatechecker"
)

// OfferFor is UpdateOffer for a site admin, nil for everyone else.
func OfferFor(ctx context.Context, doer *user_model.User) *updatechecker.Release {
	if doer == nil || !doer.IsAdmin {
		return nil
	}
	return UpdateOffer(ctx)
}

// OfferDot reports whether the admin cog shows its dot: a release this admin hasn't opened the panel for.
func OfferDot(ctx context.Context, doer *user_model.User) bool {
	rel := OfferFor(ctx, doer)
	return rel != nil && newerThanKept(ctx, doer, user_model.SettingsKeyUpdateSeen, rel)
}

// OfferCard is the release for the admin dashboard's card, nil once this admin put it off with Later.
func OfferCard(ctx context.Context, doer *user_model.User) *updatechecker.Release {
	if rel := OfferFor(ctx, doer); rel != nil && newerThanKept(ctx, doer, user_model.SettingsKeyUpdateLater, rel) {
		return rel
	}
	return nil
}

// MarkOfferSeen clears the cog's dot for this admin until a newer release.
func MarkOfferSeen(ctx context.Context, doer *user_model.User, rel *updatechecker.Release) error {
	return keepNewer(ctx, doer, user_model.SettingsKeyUpdateSeen, rel.Version)
}

// PutOfferOff hides the dashboard's card for this admin until a release newer than version, the one the card
// showed; it reports false for a version that isn't the offer or older, so nothing hides a release not yet found.
func PutOfferOff(ctx context.Context, doer *user_model.User, version string) (bool, error) {
	rel := OfferFor(ctx, doer)
	if rel == nil || (version != rel.Version && !updatechecker.Newer(rel.Version, version)) {
		return false, nil
	}
	return true, keepNewer(ctx, doer, user_model.SettingsKeyUpdateLater, version)
}

var keepNewerMu sync.Mutex // Anorak runs as one process: overlapping requests read and write in turn

// keepNewer only moves the setting forward, so a late answer for an older release can't bring back what it hid.
func keepNewer(ctx context.Context, doer *user_model.User, key, version string) error {
	keepNewerMu.Lock()
	defer keepNewerMu.Unlock()
	kept, err := user_model.GetUserSetting(ctx, doer.ID, key)
	if err != nil {
		return err
	}
	if kept != "" && !updatechecker.Newer(version, kept) {
		return nil
	}
	return user_model.SetUserSetting(ctx, doer.ID, key, version)
}

func newerThanKept(ctx context.Context, doer *user_model.User, key string, rel *updatechecker.Release) bool {
	kept, err := user_model.GetUserSetting(ctx, doer.ID, key) // uncached: a slow read can't cache what keepNewer replaced
	if err != nil {
		log.Error("update offer %s for %-v: %v", key, doer, err)
	}
	return kept == "" || updatechecker.Newer(rel.Version, kept)
}
