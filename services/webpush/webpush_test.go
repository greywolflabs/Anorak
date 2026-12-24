// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package webpush

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/translation"
	"gitea.dev/modules/translation/i18n"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

func TestProjectName(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	item := &Item{Event: EventNeedsYou, RepoID: repo.ID, Repo: repo.FullName(), Subject: "Plan the NAS upgrade"}
	projectName(t.Context(), item)
	assert.Equal(t, "user2/repo1", item.Repo, "a code repo keeps its address")

	require.NoError(t, anorak_model.MarkProject(t.Context(), repo, "Home lab plans"))
	projectName(t.Context(), item)
	compose(item, formatLocale{msgs: map[string]string{"settings.push.title.needs_you": "Needs you"}})
	assert.Equal(t, "Plan the NAS upgrade · Home lab plans", item.Body)

	require.NoError(t, anorak_model.UnmarkProject(t.Context(), repo.ID)) // as Add code to this project does
	item.Repo = repo.FullName()
	projectName(t.Context(), item)
	assert.Equal(t, "user2/repo1", item.Repo, "a project that got code is named by its address again")
}
