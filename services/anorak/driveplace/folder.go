// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package driveplace

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
)

// folderPlace is a folder on the server, opened as an os.Root so no path or link reaches outside it.
type folderPlace struct {
	dir  string // resolved
	root *os.Root
}

// OpenFolder opens a folder on the server after checking it again, since what is mounted there can change.
func OpenFolder(dir string, protected []string) (Place, error) {
	resolved, err := CheckFolder(dir, protected)
	if err != nil {
		return nil, newError(ErrOther, err.Error())
	}
	root, err := os.OpenRoot(resolved)
	if err != nil {
		return nil, folderError(err, false)
	}
	return &folderPlace{dir: resolved, root: root}, nil
}

// rootPath is a place path as the root names it.
func rootPath(p string) (string, error) {
	p, err := cleanPath(p)
	if p == "" && err == nil {
		return ".", nil
	}
	return p, err
}

func (p *folderPlace) entry(name string, fi fs.FileInfo) Entry {
	e := Entry{Name: name, Size: fi.Size(), ModTime: fi.ModTime(), Token: fileToken(fi)}
	switch m := fi.Mode(); {
	case m&fs.ModeSymlink != 0:
		e.Kind = KindLink
	case m.IsDir():
		e.Kind, e.Dir, e.Size = KindDir, true, 0
	case !m.IsRegular():
		e.Kind = KindSpecial
	}
	return e
}

func (p *folderPlace) Stat(_ context.Context, name string) (Entry, error) {
	rp, err := rootPath(name)
	if err != nil {
		return Entry{}, err
	}
	fi, err := p.root.Lstat(rp)
	if err != nil {
		return Entry{}, folderError(err, false)
	}
	return p.entry(path.Base(rp), fi), nil
}

func (p *folderPlace) List(_ context.Context, dir string) ([]Entry, error) {
	rp, err := rootPath(dir)
	if err != nil {
		return nil, err
	}
	f, err := p.root.Open(rp)
	if err != nil {
		return nil, folderError(err, false)
	}
	defer f.Close()
	names, err := f.Readdirnames(-1) // names only: a DirEntry's Info would stat outside the root
	if err != nil {
		return nil, folderError(err, false)
	}
	list := make([]Entry, 0, len(names))
	for _, name := range names {
		fi, err := p.root.Lstat(path.Join(rp, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue // removed since the folder was read
		} else if err != nil {
			return nil, folderError(err, false)
		}
		list = append(list, p.entry(name, fi))
	}
	return list, nil
}

func (p *folderPlace) Open(_ context.Context, name string) (File, Entry, error) {
	rp, err := cleanPath(name)
	if err != nil {
		return nil, Entry{}, err
	}
	if fi, err := p.root.Lstat(rp); err != nil {
		return nil, Entry{}, folderError(err, false)
	} else if !fi.Mode().IsRegular() {
		return nil, Entry{}, newError(ErrNotFound, rp+" isn't a file")
	}
	f, err := p.root.OpenFile(rp, os.O_RDONLY, 0) // a link swapped in still resolves inside the root
	if err != nil {
		return nil, Entry{}, folderError(err, false)
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, Entry{}, folderError(err, false)
	}
	return f, p.entry(path.Base(rp), fi), nil
}

func (p *folderPlace) Write(_ context.Context, name string, r io.Reader, limit int64, mode WriteMode, expect *Token) (Entry, error) {
	rp, err := cleanPath(name)
	if err != nil || rp == "" {
		return Entry{}, cmpErr(err, newError(ErrOther, "a file needs a name"))
	}
	if err := needToken(mode, expect); err != nil {
		return Entry{}, err
	}
	tmp := tempName(rp)
	f, err := p.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return Entry{}, folderError(err, true)
	}
	_, err = io.Copy(f, &limitReader{r: r, limit: limit})
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		_ = p.root.Remove(tmp)
		return Entry{}, folderError(err, true)
	}
	if mode == CreateOnly {
		err = p.renameNoReplace(tmp, rp)
	} else if err = p.checkReplace(rp, expect); err == nil {
		err = p.root.Rename(tmp, rp)
	}
	if err != nil {
		_ = p.root.Remove(tmp)
		return Entry{}, folderError(err, true)
	}
	return p.Stat(context.Background(), rp)
}

// checkReplace checks the file a Replace overwrites is still the expected version, and is a file.
func (p *folderPlace) checkReplace(rp string, expect *Token) error {
	fi, err := p.root.Lstat(rp)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return newError(ErrChanged, rp+" is no longer on the share")
	case err != nil:
		return err
	case fi.IsDir():
		return newError(ErrExists, rp+" is a folder")
	}
	return checkToken(fileToken(fi), expect, rp)
}

func (p *folderPlace) Rename(_ context.Context, from, to string, mode WriteMode, expect *Token) error {
	rf, err := cleanPath(from)
	if err != nil {
		return err
	}
	rt, err := cleanPath(to)
	if err != nil {
		return err
	}
	if rf == "" || rt == "" {
		return newError(ErrOther, "the top folder can't be renamed")
	}
	if expect == nil {
		return errNoToken
	}
	fi, err := p.root.Lstat(rf)
	if err != nil {
		return folderError(err, true)
	}
	if err := checkToken(fileToken(fi), expect, rf); err != nil {
		return err
	}
	if mode == CreateOnly {
		return folderError(p.renameNoReplace(rf, rt), true)
	}
	return folderError(p.root.Rename(rf, rt), true)
}

func (p *folderPlace) Remove(_ context.Context, name string, expect *Token) error {
	rp, err := cleanPath(name)
	if err != nil || rp == "" {
		return cmpErr(err, newError(ErrOther, "the top folder can't be removed"))
	}
	if expect == nil {
		return errNoToken
	}
	fi, err := p.root.Lstat(rp)
	if err != nil {
		return folderError(err, true)
	}
	if fi.IsDir() {
		return newError(ErrOther, rp+" is a folder")
	}
	if err := checkToken(fileToken(fi), expect, rp); err != nil {
		return err
	}
	return folderError(p.root.Remove(rp), true)
}

func (p *folderPlace) Mkdir(_ context.Context, name string) error {
	rp, err := cleanPath(name)
	if err != nil || rp == "" {
		return cmpErr(err, newError(ErrExists, "the top folder exists"))
	}
	return folderError(p.root.Mkdir(rp, 0o777), true)
}

func (p *folderPlace) RemoveDir(_ context.Context, name string) error {
	rp, err := cleanPath(name)
	if err != nil || rp == "" {
		return cmpErr(err, newError(ErrOther, "the top folder can't be removed"))
	}
	fi, err := p.root.Lstat(rp)
	if err != nil {
		return folderError(err, true)
	}
	if !fi.IsDir() {
		return newError(ErrOther, rp+" isn't a folder")
	}
	if err := p.root.Remove(rp); err != nil {
		if isNotEmpty(err) {
			return newError(ErrOther, rp+" isn't empty")
		}
		return folderError(err, true)
	}
	return nil
}

func (p *folderPlace) Free(context.Context) (int64, error) { return freeSpace(p.dir), nil }

// FileSystem names the network file system the folder is on: FileSystemNFS, FileSystemSMB or "".
func (p *folderPlace) FileSystem() string { return fileSystem(p.dir) }

func (p *folderPlace) Close() error { return p.root.Close() }

// renameNoReplace renames within the root, failing with ErrExists when to exists: the system's no-replace rename, or
// a hard link and unlink of a file where the filesystem has none.
func (p *folderPlace) renameNoReplace(from, to string) error {
	err := p.withDirs(path.Dir(from), path.Dir(to), func(fromFd, toFd int) error {
		return renameNoReplaceAt(fromFd, path.Base(from), toFd, path.Base(to))
	})
	if !errors.Is(err, errNoRenameNoReplace) {
		return err
	}
	if err := p.root.Link(from, to); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return err
		}
		return newError(ErrOther, "this folder can't make files safely: "+err.Error())
	}
	return p.root.Remove(from)
}

// withDirs runs fn with descriptors of two folders opened inside the root.
func (p *folderPlace) withDirs(fromDir, toDir string, fn func(fromFd, toFd int) error) error {
	fd, err := p.root.Open(fromDir)
	if err != nil {
		return err
	}
	defer fd.Close()
	td := fd
	if toDir != fromDir {
		if td, err = p.root.Open(toDir); err != nil {
			return err
		}
		defer td.Close()
	}
	return withFds(fd, td, fn)
}

// errNoRenameNoReplace is a filesystem without a no-replace rename.
var errNoRenameNoReplace = errors.New("no rename without replace")

func cmpErr(err, fallback error) error {
	if err != nil {
		return err
	}
	return fallback
}

// folderError sorts a filesystem error; write says the call changes something, so a refusal means not writable.
func folderError(err error, write bool) error {
	var sortedErr *Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &sortedErr):
		return err
	case errors.Is(err, fs.ErrNotExist):
		return newError(ErrNotFound, err.Error())
	case errors.Is(err, fs.ErrExist):
		return newError(ErrExists, err.Error())
	case isNoSpace(err):
		return newError(ErrNoSpace, err.Error())
	case write && (errors.Is(err, fs.ErrPermission) || isReadOnly(err)):
		return newError(ErrNotWritable, err.Error())
	}
	return newError(ErrOther, err.Error())
}
