// Copyright 2025 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cron

import (
	"context"
	"testing"
	"time"

	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/system"
	"gitea.dev/modules/test"
	"gitea.dev/modules/updatechecker"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_GCLFSConfig(t *testing.T) {
	cfg, err := setting.NewConfigProviderFromData(`
[cron.gc_lfs]
ENABLED = true
RUN_AT_START = true
SCHEDULE = "@every 2h"
OLDER_THAN = "1h"
LAST_UPDATED_MORE_THAN_AGO = "7h"
NUMBER_TO_CHECK_PER_REPO = 10
PROPORTION_TO_CHECK_PER_REPO = 0.1
`)
	assert.NoError(t, err)
	defer test.MockVariableValue(&setting.CfgProvider, cfg)()

	config := &GCLFSConfig{
		BaseConfig: BaseConfig{
			Enabled:    false,
			RunAtStart: false,
			Schedule:   "@every 24h",
		},
		OlderThan:                24 * time.Hour * 7,
		LastUpdatedMoreThanAgo:   24 * time.Hour * 3,
		NumberToCheckPerRepo:     100,
		ProportionToCheckPerRepo: 0.6,
	}

	_, err = setting.GetCronSettings("gc_lfs", config)
	assert.NoError(t, err)
	assert.True(t, config.Enabled)
	assert.True(t, config.RunAtStart)
	assert.Equal(t, "@every 2h", config.Schedule)
	assert.Equal(t, 1*time.Hour, config.OlderThan)
	assert.Equal(t, 7*time.Hour, config.LastUpdatedMoreThanAgo)
	assert.Equal(t, int64(10), config.NumberToCheckPerRepo)
	assert.InDelta(t, 0.1, config.ProportionToCheckPerRepo, 0.001)
}

type offerStore struct{ state []byte }

func (s *offerStore) Get(_ context.Context, item system.StateItem) error {
	if s.state == nil {
		return nil
	}
	return json.Unmarshal(s.state, item)
}

func (s *offerStore) Set(_ context.Context, item system.StateItem) (err error) {
	s.state, err = json.Marshal(item)
	return err
}

func TestUpdateOfferGoesWithTheCheck(t *testing.T) {
	defer test.MockVariableValue(&system.AppState, system.StateStore(&offerStore{}))()
	defer test.MockVariableValue(&setting.AppVer, "0.3.0-beta.4")()
	require.NoError(t, system.AppState.Set(t.Context(), &updatechecker.CheckerState{Release: &updatechecker.Release{Version: "0.3.0-beta.5"}}))
	defer test.MockVariableValue(&tasksMap, map[string]*Task{"update_checker": {config: &BaseConfig{Enabled: true}}})()
	assert.Equal(t, "0.3.0-beta.5", UpdateOffer(t.Context()).Version)
	tasksMap["update_checker"].config = &BaseConfig{Enabled: false}
	assert.Nil(t, UpdateOffer(t.Context()), "turned off, the release it found before is hidden")
}
