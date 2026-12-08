// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// Drive files a turn fetched with docs_fetch: kept beside the
// workspace, outside every checkout so they are never committed, for as long as the workspace is there.

// DrivePutRequest heads a Drive file the launcher's drive-put writes into a workspace's Drive folder, its bytes
// following the line.
type DrivePutRequest struct {
	Repo   int64               `json:"repo"`
	Kind   agent.WorkspaceKind `json:"kind"`
	Task   int64               `json:"task"`
	Path   string              `json:"path"`
	Size   int64               `json:"size"`
	SHA256 string              `json:"sha256"`
}

// DrivePutResponse is where drive-put wrote the file.
type DrivePutResponse struct {
	Path string `json:"path"`
}

// driveDirOf is the Drive folder of a workspace folder, "" for a folder that is no workspace.
func (l layout) driveDirOf(workspace string) string {
	if !l.isWorkspace(workspace) {
		return ""
	}
	rel, err := filepath.Rel(filepath.Join(l.root, "worktrees"), workspace)
	if err != nil {
		return ""
	}
	return filepath.Join(l.root, "drive", rel)
}

// driveDirMaxAge is how long a Drive folder whose workspace is gone waits for the sweep, far past any removal or remaking
// of the workspace that could race it.
const driveDirMaxAge = 7 * 24 * time.Hour

// sweepDriveDirs removes the Drive folders of workspaces that are gone and untouched for driveDirMaxAge, which only a
// workspace removed outside the launcher leaves, as removeDriveOf runs before every removal; through a root that no link
// leads out of.
func (l layout) sweepDriveDirs() {
	dir := filepath.Join(l.root, "drive")
	if err := l.realDirs(dir); err != nil {
		return
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer root.Close()
	repos, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return
	}
	for _, r := range repos {
		if !r.IsDir() { // a link or a file is nothing the launcher made
			continue
		}
		dirs, err := fs.ReadDir(root.FS(), r.Name())
		if err != nil {
			continue
		}
		left := len(dirs)
		for _, d := range dirs {
			if _, err := os.Lstat(filepath.Join(l.root, "worktrees", r.Name(), d.Name())); !errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if info, err := d.Info(); err != nil || time.Since(info.ModTime()) < driveDirMaxAge {
				continue
			}
			if err := root.RemoveAll(r.Name() + "/" + d.Name()); err != nil {
				fmt.Fprintf(os.Stderr, "remove a gone workspace's Drive folder: %v\n", err)
				continue
			}
			left--
		}
		if left == 0 {
			_ = root.Remove(r.Name())
		}
	}
}

// removeDriveOf removes a workspace folder's Drive folder, where the workspace is removed, made again or quarantined, so
// no fetched file outlives the folder it was fetched for.
func (l layout) removeDriveOf(workspace string) error {
	drive := l.driveDirOf(workspace)
	if drive == "" {
		return nil
	}
	if err := l.realDirs(filepath.Dir(drive)); err != nil {
		return err
	}
	return os.RemoveAll(drive) // RemoveAll never follows a link it removes
}

// drivePathSegments are a Drive path's folders and name, as the server normalized them, checked again here: no empty,
// . or .. segment, no backslash or control character.
func drivePathSegments(p string) ([]string, error) {
	segments := strings.Split(p, "/")
	if p == "" || len(segments) > 17 {
		return nil, errors.New("not a Drive path")
	}
	for _, s := range segments {
		if s == "" || s == "." || s == ".." || len(s) > 255 || strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '\\' }) {
			return nil, fmt.Errorf("%q isn't a Drive path", p)
		}
	}
	return segments, nil
}

// drivePut writes a Drive file into its workspace's Drive folder, replacing what an earlier fetch put there: exactly the
// declared bytes with their checksum, or nothing.
func (l layout) drivePut(req *DrivePutRequest, content io.Reader) (*DrivePutResponse, error) {
	if req.Repo <= 0 || req.Size < 0 || len(req.SHA256) != sha256.Size*2 {
		return nil, errors.New("drive-put needs a repository, a size and a checksum")
	}
	segments, err := drivePathSegments(req.Path)
	if err != nil {
		return nil, err
	}
	task := req.Task
	if req.Kind == agent.WorkspaceProjectFolder {
		task = 0
	}
	ws := l.workspace(req.Repo, req.Kind, task)
	if _, err := os.Lstat(ws); err != nil {
		return nil, fmt.Errorf("the workspace isn't here: %w", err)
	}
	top := l.driveDirOf(ws)
	dir := filepath.Join(append([]string{top}, segments[:len(segments)-1]...)...)
	if err := l.private(dir); err != nil {
		return nil, err
	}
	now := time.Now()
	if err := os.Chtimes(top, now, now); err != nil { // so the sweep counts its age from the last fetch
		return nil, err
	}
	tmp, err := os.CreateTemp(dir, ".fetch-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, sum), io.LimitReader(content, req.Size+1))
	if err1 := tmp.Close(); err == nil {
		err = err1
	}
	if err != nil {
		return nil, err
	}
	if n != req.Size || hex.EncodeToString(sum.Sum(nil)) != req.SHA256 {
		return nil, fmt.Errorf("drive-put got %d bytes of %d, or another checksum", n, req.Size)
	}
	path := filepath.Join(dir, segments[len(segments)-1])
	if fi, err := os.Lstat(path); err == nil && fi.IsDir() {
		return nil, fmt.Errorf("%s is a folder", path)
	}
	if err := os.Rename(tmp.Name(), path); err != nil { // replaces a link itself, never what it points to
		return nil, err
	}
	return &DrivePutResponse{Path: path}, nil
}

// driveStage is the spool's copy of a Drive file being fetched, reserved as an import's, which an empty file needs none
// of.
type driveStage struct{ *importStage }

func (s *driveStage) Declared(size int64) error {
	if size == 0 && s.w == nil {
		s.w = &spoolWriter{f: s.f, s: s.u.saves, hash: sha256.New()}
		return nil
	}
	return s.importStage.Declared(size)
}

func readDrivePutRequest(in *bufio.Reader) (*DrivePutRequest, error) {
	line, err := in.ReadSlice('\n')
	if err != nil {
		return nil, fmt.Errorf("drive-put reads a header line: %w", err)
	}
	var req DrivePutRequest
	if err := json.Unmarshal(line, &req); err != nil {
		return nil, fmt.Errorf("drive-put reads a header line: %w", err)
	}
	return &req, nil
}

// FetchDriveFile puts a Drive file the server holds into the Drive folder of the lease's workspace, see
// runner.DriveFetcher: fetched into the spool under its reservation, then written by the launcher as the person the
// config maps now, with the workspace's lock held after its record is checked again.
func (u *UnixUser) FetchDriveFile(ctx context.Context, lease *agent.Lease, fetch func(io.Writer) (*agent.DriveFileMeta, error)) (string, *agent.DriveFileMeta, error) {
	if u.records == nil || u.saves == nil {
		return "", nil, errors.New("the sandbox keeps no records or spool to fetch with")
	}
	key, err := u.leaseKey(lease)
	if err != nil {
		return "", nil, err
	}
	ready := func() error {
		rec, has, err := u.records.load(key)
		if err != nil {
			return err
		}
		if !has || rec.State != StateReady || rec.Attempt != lease.Attempt || rec.LeaseGen != lease.Gen || rec.Removal != nil {
			return errors.New("the lease's workspace isn't ready for it, or a removal holds it")
		}
		return nil
	}
	if err := ready(); err != nil {
		return "", nil, err
	}
	if err := os.MkdirAll(u.saves.importsDir(), 0o700); err != nil {
		return "", nil, err
	}
	f, err := os.CreateTemp(u.saves.importsDir(), "drive-*")
	if err != nil {
		return "", nil, err
	}
	stage := &importStage{u: u, f: f}
	defer stage.close()
	meta, err := fetch(&driveStage{stage})
	if err != nil {
		return "", nil, err
	}
	if stage.w == nil || stage.w.n != meta.Size || hex.EncodeToString(stage.w.hash.Sum(nil)) != meta.SHA256 {
		return "", nil, errors.New("the fetched file isn't its declared size and checksum")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", nil, err
	}
	unlock, err := u.lockOfCtx(ctx, key)
	if err != nil {
		return "", nil, err
	}
	defer unlock()
	if err := ready(); err != nil {
		return "", nil, err
	}
	line, err := json.Marshal(DrivePutRequest{Repo: key.Repo, Kind: key.Kind, Task: key.Task, Path: meta.Path, Size: meta.Size, SHA256: meta.SHA256})
	if err != nil {
		return "", nil, err
	}
	cmd := u.command(ctx, key.OSUser, key.Person, "drive-put")
	var out, errOut bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = io.MultiReader(bytes.NewReader(append(line, '\n')), f), &out, &errOut
	if err := cmd.Run(); err != nil {
		return "", nil, fmt.Errorf("sandbox drive-put: %w: %s", err, strings.TrimSpace(errOut.String()))
	}
	var resp DrivePutResponse
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil || !filepath.IsAbs(resp.Path) {
		return "", nil, fmt.Errorf("sandbox drive-put answered %q", out.String())
	}
	return resp.Path, meta, nil
}
