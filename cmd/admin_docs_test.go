// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cmd

import (
	"bytes"
	"context"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/markup"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/test"
	markup_service "gitea.dev/services/markup"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
)

func TestAdminDocsConvertWikis(t *testing.T) {
	unittest.PrepareTestEnv(t)
	ctx := t.Context()
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.Doc), new(anorak_model.DocRevision)))
	require.NoError(t, storage.Clean(storage.AnorakDocs))
	defer test.MockVariableValue(&markup.DefaultRenderHelperFuncs)()
	markup.Init(markup_service.FormalRenderHelperFuncs())
	defer test.MockVariableValue(&cli.OsExiter, func(int) {})()
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		c := newAdminDocsCommand()
		c.Writer = &out
		err := c.Run(ctx, append([]string{"docs", "convert-wikis"}, args...))
		return out.String(), err
	}
	exitCode := func(err error) int {
		var coder cli.ExitCoder
		require.ErrorAs(t, err, &coder)
		return coder.ExitCode()
	}
	docs := func() int64 {
		n, err := db.GetEngine(ctx).Count(new(anorak_model.Doc))
		require.NoError(t, err)
		return n
	}

	out, err := run("--as", "user2")
	assert.Equal(t, 2, exitCode(err), "the fixture's zip isn't a Drive type")
	assert.Contains(t, out, "would convert  Home.md")
	assert.Zero(t, docs(), "a dry run by default")
	_, err = run("--as", "nobody")
	assert.ErrorContains(t, err, "--as nobody")

	_, err = run("--write", "--as", "user2")
	assert.ErrorContains(t, err, "--write needs --repo owner/name or --all", "converting is per repository")
	_, err = run("--write", "--repo", "user2/repo1", "--as", "user2")
	assert.ErrorContains(t, err, "--server-stopped", "without Redis, only with the server stopped")
	defer test.MockVariableValue(&serverAnswers, func(context.Context) bool { return true })()
	_, err = run("--write", "--repo", "user2/repo1", "--as", "user2", "--server-stopped")
	assert.ErrorContains(t, err, "is running; stop it first")
	assert.Zero(t, docs())

	serverAnswers = func(context.Context) bool { return false }
	out, err = run("--write", "--repo", "user2/repo1", "--as", "user2", "--server-stopped")
	assert.Equal(t, 2, exitCode(err))
	assert.Contains(t, out, "converted      Home.md")
	assert.Contains(t, out, "check          ok:")
	assert.NotZero(t, docs())

	_, err = run("--check", "--repo", "user2/repo1")
	assert.Equal(t, 2, exitCode(err), "skipped as before, nothing missing")
}
