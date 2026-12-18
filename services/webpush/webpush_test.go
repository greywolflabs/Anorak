// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package webpush

import (
	"testing"

	"gitea.dev/modules/translation"
	"gitea.dev/modules/translation/i18n"

	"github.com/stretchr/testify/assert"
)

type formatLocale struct {
	translation.MockLocale
	msgs map[string]string
}

func (l formatLocale) TrString(key string, args ...any) string {
	s, _ := i18n.Format(l.msgs[key], args...)
	return s
}

func TestComposeTitle(t *testing.T) {
	locale := formatLocale{msgs: map[string]string{
		"settings.push.title.needs_you": "Needs you",
		"settings.push.title.mentioned": "%s mentioned you",
	}}
	task := &Item{Event: EventNeedsYou, Subject: "probe", Repo: "o/r"}
	compose(task, locale)
	assert.Equal(t, "Needs you", task.Title)
	assert.Equal(t, "probe · o/r", task.Body)

	mention := &Item{Event: EventMentioned, Doer: "alice"}
	compose(mention, locale)
	assert.Equal(t, "alice mentioned you", mention.Title)
}
