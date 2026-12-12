// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package webpush

import (
	"context"
	"regexp"
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/cache"
)

const viewingTTL = 75 // seconds: an open page reports every 30, so a page closed without saying so is quiet this long

// repeatGap is how many seconds an item pushes a person at most once for the event: an agent asking again and again,
// or a new issue that both mentions and assigns them.
var repeatGap = map[Event]int64{
	EventNeedsYou:        120,
	EventMentioned:       10,
	EventAssigned:        10,
	EventReviewRequested: 10,
}

var viewingTag = regexp.MustCompile(`^(task-[0-9]+-[0-9]+|issue-[0-9]+)$`)

// TaskTag and IssueTag name a task's or issue's notification; the page showing it reports the same tag.
func TaskTag(repoID, index int64) string {
	return "task-" + strconv.FormatInt(repoID, 10) + "-" + strconv.FormatInt(index, 10)
}

func IssueTag(issueID int64) string { return "issue-" + strconv.FormatInt(issueID, 10) }

func viewingKey(userID int64, tag string) string {
	return "webpush-viewing:" + strconv.FormatInt(userID, 10) + ":" + tag
}

// SetViewing records that an open page of the person's shows the item, so its pushes wait until the page closes;
// done ends it at once. It reports false for a tag that names no item.
func SetViewing(userID int64, tag string, done bool) bool {
	if !viewingTag.MatchString(tag) {
		return false
	}
	if done {
		_ = cache.GetCache().Delete(viewingKey(userID, tag))
	} else {
		_ = cache.GetCache().Put(viewingKey(userID, tag), "1", viewingTTL)
	}
	return true
}

// PageTag is the tag a page showing the item reports while it's open, or "" when the person has no device to quiet.
func PageTag(ctx context.Context, userID int64, tag string) string {
	if has, err := anorak_model.HasPushSubscription(ctx, userID); err != nil || !has {
		return ""
	}
	return tag
}

func watching(userID int64, tag string) bool {
	return tag != "" && cache.GetCache().IsExist(viewingKey(userID, tag))
}

// Once reports whether key is new within ttl seconds, marking it; with a shared cache it holds across processes.
func Once(key string, ttl int64) bool {
	c := cache.GetCache()
	if c.IsExist(key) {
		return false
	}
	_ = c.Put(key, "1", ttl)
	return true
}
