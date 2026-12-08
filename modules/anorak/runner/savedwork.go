// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"io"

	"gitea.dev/modules/anorak/agent"
)

var (
	errNoImporter     = errors.New("this host's sandbox doesn't import saved work")
	errNoDriveFetcher = errors.New("this host's sandbox doesn't fetch Drive files")
	errNoSuchAttempt  = errors.New("no such attempt runs here")
	errRetiringHost   = errors.New("a retiring host imports nothing")
)

// ImportSavedWork fetches a save the attempt's credential owner may see and imports it into their mirror of the
// attempt's repo, while the attempt runs here at gen, and answers the refs the save's refs became. The person and the
// repo are the attempt's, never the caller's; nothing reaches the mirror unless the fetched save is whole, and the
// attempt ending stops it.
func (r *Runner) ImportSavedWork(ctx context.Context, attempt string, gen, id int64) ([]agent.SavedRef, error) {
	importer, ok := r.sandbox.(SavedWorkImporter)
	if !ok {
		return nil, errNoImporter
	}
	r.mu.Lock()
	a, retiring := r.attempts[attempt], r.retiring != ""
	r.mu.Unlock()
	switch {
	case a == nil || a.lease.Gen != gen:
		return nil, errNoSuchAttempt
	case retiring:
		return nil, errRetiringHost
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(a.ctx, cancel)()
	return importer.ImportSavedWork(ctx, a.lease, func(w io.Writer) (*agent.SavedWorkMetadata, error) {
		return r.client.FetchSavedWork(ctx, attempt, gen, id, w)
	})
}

// FetchDriveFile puts one of the repo's Drive files into the Drive folder of one of the host's attempts' workspace, as
// ImportSavedWork imports a save: only while the attempt runs here at its generation and the host isn't retiring.
func (r *Runner) FetchDriveFile(ctx context.Context, attempt string, gen, task int64, path string) (string, *agent.DriveFileMeta, error) {
	fetcher, ok := r.sandbox.(DriveFetcher)
	if !ok {
		return "", nil, errNoDriveFetcher
	}
	r.mu.Lock()
	a, retiring := r.attempts[attempt], r.retiring != ""
	r.mu.Unlock()
	switch {
	case a == nil || a.lease.Gen != gen:
		return "", nil, errNoSuchAttempt
	case retiring:
		return "", nil, errRetiringHost
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(a.ctx, cancel)()
	return fetcher.FetchDriveFile(ctx, a.lease, func(w io.Writer) (*agent.DriveFileMeta, error) {
		meta, err := r.client.FetchDriveFile(ctx, attempt, gen, task, path, w)
		if err == nil {
			meta.Path = driveLocalPath(task, meta.Path)
		}
		return meta, err
	})
}
