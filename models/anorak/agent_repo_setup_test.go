// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	"gitea.dev/models/unittest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentRepoSetupLinks(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	links := func(userID, repoID int64) []string {
		setups, err := AgentRepoSetupsOf(ctx, userID, []int64{repoID})
		require.NoError(t, err)
		if r := setups[repoID]; r != nil && r.LinksSet {
			return r.Links
		}
		return nil
	}

	require.NoError(t, SaveAgentRepoLinks(ctx, 2, 1, []string{"code"}))
	require.NoError(t, SaveAgentRepoLinks(ctx, 2, 1, []string{"code", "wiki"})) // saved again: the same row
	require.NoError(t, SaveAgentRepoLinks(ctx, 2, 2, []string{}))
	require.NoError(t, SaveAgentRepoLinks(ctx, 5, 1, []string{"issues"})) // someone else's
	assert.Equal(t, []string{"code", "wiki"}, links(2, 1))
	assert.Equal(t, []string{}, links(2, 2), "all unticked is a choice")
	unittest.AssertCount(t, &AgentRepoSetup{UserID: 2, RepoID: 1}, 1)

	require.NoError(t, CopyAgentRepoLinksToAll(ctx, 2, []string{"pulls"}))
	assert.Equal(t, []string{"pulls"}, links(2, 0), "the starting set")
	assert.Nil(t, links(2, 1), "every repo's own choice dropped")
	assert.Nil(t, links(2, 2))
	assert.Equal(t, []string{"issues"}, links(5, 1), "not someone else's")

	require.NoError(t, DeleteAgentRowsByRepo(ctx, 1))
	unittest.AssertNotExistsBean(t, &AgentRepoSetup{RepoID: 1})
	assert.Equal(t, []string{"pulls"}, links(2, 0), "the starting set goes only with the person")
}

func TestAgentRepoSetupMark(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	mark := func(userID, repoID int64) AgentRepoMark {
		setups, err := AgentRepoSetupsOf(ctx, userID, []int64{repoID})
		require.NoError(t, err)
		return setups[repoID].Mark()
	}

	assert.Equal(t, AgentRepoMark{}, mark(2, 1), "none picked")
	require.NoError(t, SaveAgentRepoColor(ctx, 2, 1, "blue"))
	require.NoError(t, SaveAgentRepoIcon(ctx, 2, 1, "rocket"))
	assert.Equal(t, AgentRepoMark{Color: "blue", Icon: "rocket"}, mark(2, 1))
	assert.Equal(t, AgentRepoMark{}, mark(5, 1), "only the person's")
	setups, err := AgentRepoSetupsOf(ctx, 2, []int64{1})
	require.NoError(t, err)
	assert.False(t, setups[1].LinksSet, "a colour alone leaves the starting set's links")

	require.NoError(t, CopyAgentRepoLinksToAll(ctx, 2, []string{"code"}))
	assert.Equal(t, AgentRepoMark{Color: "blue", Icon: "rocket"}, mark(2, 1), "copying links keeps colours and icons")

	require.NoError(t, ResetAgentRepoSetup(ctx, 2, 1, []string{"issues"}))
	assert.Equal(t, AgentRepoMark{}, mark(2, 1))
	setups, err = AgentRepoSetupsOf(ctx, 2, []int64{1})
	require.NoError(t, err)
	assert.Equal(t, []string{"issues"}, setups[1].Links)
}

func TestAgentRepoMarkNames(t *testing.T) {
	assert.Equal(t, "grey", AgentRepoMark{}.ColorName())
	assert.Equal(t, "teal", AgentRepoMark{Color: "teal"}.ColorName())
	assert.Equal(t, "grey", AgentRepoMark{Color: "red"}.ColorName(), "a name Anorak doesn't have")
	assert.Equal(t, "repo", AgentRepoMark{Icon: "gone"}.IconName())
	assert.Equal(t, "octicon-workflow", AgentRepoMark{}.Octicon("octicon-workflow"), "the place's own icon until picked")
	assert.Equal(t, "octicon-zap", AgentRepoMark{Icon: "zap"}.Octicon("octicon-workflow"))
	assert.Equal(t, "octicon-comment", AgentRepoMark{Project: true}.Octicon("octicon-workflow"), "a project's own, at every place")
	assert.Equal(t, "octicon-zap", AgentRepoMark{Project: true, Icon: "zap"}.Octicon("octicon-workflow"))
	assert.Equal(t, "octicon-repo-forked", AgentRepoMark{Icon: "gone"}.Octicon("octicon-repo-forked"))
}

// TestAgentRepoColorsContrast checks every colour in each theme: the small square and the icon on its tile, which is
// the colour at 24% over the page, keep 3:1 against the backgrounds they sit on.
func TestAgentRepoColorsContrast(t *testing.T) {
	hex := regexp.MustCompile(`^#([0-9a-f]{6})$`)
	rgb := func(value string) [3]float64 {
		m := hex.FindStringSubmatch(value)
		require.NotNil(t, m, value)
		var c [3]float64
		for i := range c {
			n, err := strconv.ParseUint(m[1][2*i:2*i+2], 16, 8)
			require.NoError(t, err)
			c[i] = float64(n) / 255
		}
		return c
	}
	luminance := func(c [3]float64) float64 {
		for i, v := range c {
			if v <= 0.03928 {
				c[i] = v / 12.92
			} else {
				c[i] = math.Pow((v+0.055)/1.055, 2.4)
			}
		}
		return 0.2126*c[0] + 0.7152*c[1] + 0.0722*c[2]
	}
	contrast := func(a, b [3]float64) float64 {
		la, lb := luminance(a), luminance(b)
		return (max(la, lb) + 0.05) / (min(la, lb) + 0.05)
	}
	for _, theme := range []string{"theme-gitea-light", "theme-gitea-dark"} { // the colour-blind and auto themes import these
		css, err := os.ReadFile(filepath.Join("..", "..", "web_src", "css", "themes", theme+".css"))
		require.NoError(t, err)
		token := func(name string) [3]float64 {
			m := regexp.MustCompile(`--` + name + `:\s*(#[0-9a-f]{6});`).FindSubmatch(css)
			require.NotNil(t, m, "%s has --%s", theme, name)
			return rgb(string(m[1]))
		}
		for _, color := range AgentRepoColors {
			c := token("color-repo-" + color)
			for _, bg := range []string{"color-body", "color-box-body", "color-secondary-bg"} {
				page := token(bg)
				var tile [3]float64
				for i := range tile {
					tile[i] = c[i]*0.24 + page[i]*0.76
				}
				assert.GreaterOrEqual(t, contrast(c, page), 3.0, "%s %s on --%s", theme, color, bg)
				assert.GreaterOrEqual(t, contrast(c, tile), 3.0, "%s %s icon on its tile over --%s", theme, color, bg)
			}
		}
	}
}
