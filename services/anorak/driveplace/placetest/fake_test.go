// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package placetest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gitea.dev/services/anorak/driveplace"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFake: every injected fault comes back as its sorted error, and the fake keeps the places' rules.
func TestFake(t *testing.T) {
	ctx := t.Context()
	f := New()
	f.Put("docs/a.txt", []byte("a"))
	f.PutLink("docs/link")

	for _, c := range []struct {
		op   Op
		err  error
		call func() error
	}{
		{OpWrite, driveplace.ErrNoSpace, func() error {
			_, err := f.Write(ctx, "b.txt", strings.NewReader("b"), -1, driveplace.CreateOnly, nil)
			return err
		}},
		{OpList, driveplace.ErrLoginRefused, func() error { _, err := f.List(ctx, "docs"); return err }},
		{OpStat, driveplace.ErrUnreachable, func() error { _, err := f.Stat(ctx, "docs/a.txt"); return err }},
		{OpOpen, driveplace.ErrNotWritable, func() error { _, _, err := f.Open(ctx, "docs/a.txt"); return err }},
		{OpRemove, errors.New("boom"), func() error {
			e, err := f.Stat(ctx, "docs/a.txt")
			if err != nil {
				return err
			}
			return f.Remove(ctx, "docs/a.txt", &e.Token)
		}},
		{OpFree, driveplace.ErrTooLarge, func() error { _, err := f.Free(ctx); return err }},
	} {
		f.Fail(c.op, c.err, 1)
		err := c.call()
		var sorted *driveplace.Error
		require.ErrorAs(t, err, &sorted, c.op)
		assert.Equal(t, driveplace.Kind(c.err), driveplace.Kind(err), c.op)
		require.NoError(t, c.call(), "%s fails only as often as asked", c.op)
		f.Put("docs/a.txt", []byte("a"))
	}

	f.DropSession()
	_, err := f.Stat(ctx, "docs/a.txt")
	require.ErrorIs(t, err, driveplace.ErrUnreachable)

	f.Slow(time.Second)
	short, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	_, err = f.List(short, "docs")
	cancel()
	require.ErrorIs(t, err, driveplace.ErrUnreachable)
	f.Slow(0)

	f.Put("docs/c.txt", []byte("c"))
	f.PartialList("docs")
	list, err := f.List(ctx, "docs")
	require.NoError(t, err)
	assert.Len(t, list, 1, "half of a.txt, c.txt and link")

	f.ChangeBetween("docs/a.txt")
	before, err := f.Stat(ctx, "docs/a.txt")
	require.NoError(t, err)
	after, err := f.Stat(ctx, "docs/a.txt")
	require.NoError(t, err)
	assert.NotEqual(t, before.Token, after.Token)
	_, err = f.Write(ctx, "docs/a.txt", strings.NewReader("mine"), -1, driveplace.Replace, &before.Token)
	require.ErrorIs(t, err, driveplace.ErrChanged)
	_, err = f.Write(ctx, "docs/a.txt", strings.NewReader("mine"), 2, driveplace.Replace, &after.Token)
	require.ErrorIs(t, err, driveplace.ErrTooLarge)
	_, err = f.Write(ctx, "docs/a.txt", strings.NewReader("mine"), -1, driveplace.CreateOnly, nil)
	require.ErrorIs(t, err, driveplace.ErrExists)
	_, err = f.Write(ctx, "docs/a.txt", strings.NewReader("mine"), -1, driveplace.Replace, nil)
	require.ErrorIs(t, err, driveplace.ErrOther, "a replace needs a version")
	require.ErrorIs(t, f.Remove(ctx, "docs/a.txt", nil), driveplace.ErrOther)

	r := driveplace.Test(ctx, f)
	require.NoError(t, r.Err)
	assert.Equal(t, driveplace.TestResult{Reached: true, Files: 1, Folders: 1, Free: 1024 * 1024 * 1024, CanWrite: true}, r)
	assert.Equal(t, []string{"b.txt", "docs", "docs/a.txt", "docs/c.txt", "docs/link"}, f.Names(), "the test file is gone")
}
