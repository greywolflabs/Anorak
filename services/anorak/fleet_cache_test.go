// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/runnerfleet"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFleetSpecCaches(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	spec := func(repos, refs string, paths ...string) anorak_model.FleetSpecTemplate {
		t.Helper()
		tpl := &runnerfleet.Template{Name: "ci", Labels: []string{"ci"}, Image: runnerfleet.Image{From: "alpine"}, Repos: strings.Split(repos, ","), Cache: paths}
		if refs != "" {
			tpl.JobsFrom = &runnerfleet.JobsFrom{Refs: []string{refs}}
		}
		s, _, missing, err := FleetSpec(t.Context(), &runnerfleet.Fleet{Templates: []*runnerfleet.Template{tpl}}, nil)
		require.NoError(t, err)
		require.Empty(t, missing)
		return s.Templates[0]
	}

	one := spec("user2/repo1,user2/repo2", "", "/root/.cache/go-build", "/root/go/pkg/mod")
	require.Len(t, one.Caches, 2)
	c := one.Caches[0]
	assert.Equal(t, "/root/.cache/go-build", c.Path)
	assert.Equal(t, anorak_model.FleetCacheVolume("ci", c.Key), c.Volume)
	assert.Regexp(t, `^anorak-cache-ci-[0-9a-f]{32}$`, c.Volume)
	assert.NotEqual(t, c.Volume, one.Caches[1].Volume, "a volume per path")

	assert.Equal(t, one.Caches, spec("user2/repo2,user2/repo1", "", "/root/.cache/go-build", "/root/go/pkg/mod").Caches, "repos in another order")
	assert.NotEqual(t, c.Volume, spec("user2/repo1", "", "/root/.cache/go-build").Caches[0].Volume, "another writer set, another cache")
	assert.NotEqual(t, c.Volume, spec("user2/repo1,user2/repo2", "refs/heads/main", "/root/.cache/go-build").Caches[0].Volume)
	assert.NotEqual(t, one.PolicyHash, spec("user2/repo1,user2/repo2", "").PolicyHash, "caches replace the runners")

	problems, err := FleetGates(t.Context(), &runnerfleet.Fleet{Templates: []*runnerfleet.Template{{Name: "ci", Repos: []string{"user2/repo1"}, Cache: []string{"/root/.cache"}}}}, nil)
	require.NoError(t, err)
	assert.Empty(t, problems)
}
