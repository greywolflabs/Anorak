// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

// Package driveplace reaches where a Drive on a share keeps its files: a Samba share Anorak logs in to, or a folder
// on the server (issue 1177, docs/anorak/design.md "Docs and artifacts").
package driveplace

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"path"
	"strings"
	"time"
)

// EntryKind is what a name on the share is; only files and folders show in a Drive.
type EntryKind int

const (
	KindFile EntryKind = iota
	KindDir
	KindLink    // a symlink, or a reparse point that names another place
	KindSpecial // a device, pipe or socket
)

// Token is a file's version: any change to its bytes or its identity changes it.
type Token struct {
	Size         int64
	ModTimeNs    int64
	ChangeTimeNs int64  // 0 where the system has none
	FileID       string // "dev:ino" on a folder, the SMB file id on a share; "" where unknown
}

// Entry is one name in a folder.
type Entry struct {
	Name    string
	Dir     bool
	Size    int64
	ModTime time.Time
	Token   Token
	Kind    EntryKind
}

// WriteMode says what happens when the target name exists.
type WriteMode int

const (
	CreateOnly WriteMode = iota // fail with ErrExists
	Replace                     // replace it, if its token is still the expected one
)

// File is an open file, seekable for ranges and players.
type File = io.ReadSeekCloser

// Place is where a share Drive's files live. Paths are slash-separated and relative to the place's top, "" for the
// top itself. Replace, Rename and Remove need the expected version: a nil token is refused.
type Place interface {
	Stat(ctx context.Context, path string) (Entry, error)
	List(ctx context.Context, dir string) ([]Entry, error) // one folder, metadata only, complete or an error
	Open(ctx context.Context, path string) (File, Entry, error)
	Write(ctx context.Context, path string, r io.Reader, limit int64, mode WriteMode, expect *Token) (Entry, error)
	Rename(ctx context.Context, from, to string, mode WriteMode, expect *Token) error
	Remove(ctx context.Context, path string, expect *Token) error
	Mkdir(ctx context.Context, path string) error
	RemoveDir(ctx context.Context, path string) error // empty folders only
	Free(ctx context.Context) (int64, error)          // -1 when unknown
	Close() error
}

// The sorted errors every place returns, wrapped in an *Error.
var (
	ErrUnreachable  = errors.New("unreachable")
	ErrLoginRefused = errors.New("login refused")
	ErrNotFound     = errors.New("not found")
	ErrExists       = errors.New("exists")
	ErrChanged      = errors.New("changed")
	ErrTooLarge     = errors.New("too large")
	ErrNoSpace      = errors.New("no space")
	ErrNotWritable  = errors.New("not writable")
	ErrOther        = errors.New("other")
)

var sorted = []error{ErrUnreachable, ErrLoginRefused, ErrNotFound, ErrExists, ErrChanged, ErrTooLarge, ErrNoSpace, ErrNotWritable, ErrOther}

// Error is a sorted error: Detail is for the Drive's storage managers, Message is what every reader may see.
type Error struct {
	Kind   error // one of the sorted errors
	Detail string
}

func (e *Error) Error() string { return e.Detail }

func (e *Error) Unwrap() error { return e.Kind }

func newError(kind error, detail string) *Error { return &Error{Kind: kind, Detail: detail} }

// NewError is a sorted error, for places outside this package such as the test fake.
func NewError(kind error, detail string) *Error { return newError(kind, detail) }

// Message is the plain text a reader may see: never the login, the server's paths or its raw text.
func Message(err error) string {
	switch Kind(err) {
	case ErrUnreachable:
		return "The share can't be reached."
	case ErrLoginRefused:
		return "The share refused the login."
	case ErrNotFound:
		return "The file isn't on the share."
	case ErrExists:
		return "A file with that name is already on the share."
	case ErrChanged:
		return "The file changed on the share."
	case ErrTooLarge:
		return "The file is larger than this Drive allows."
	case ErrNoSpace:
		return "The share is full."
	case ErrNotWritable:
		return "Anorak can't write to the share."
	}
	return "The share answered with an error."
}

// Kind is the sorted error err carries, ErrOther for any other error and nil for none.
func Kind(err error) error {
	if err == nil {
		return nil
	}
	for _, k := range sorted {
		if errors.Is(err, k) {
			return k
		}
	}
	return ErrOther
}

// KindName is the sorted error's name for the API, such as "unreachable".
func KindName(err error) string {
	return strings.ReplaceAll(Kind(err).Error(), " ", "_")
}

// cleanPath checks a place path: relative, slash-separated, no "." or ".." segment, "" for the top.
func cleanPath(p string) (string, error) {
	p = strings.Trim(p, "/")
	if p == "" {
		return "", nil
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.ContainsAny(seg, "\\\x00") {
			return "", newError(ErrOther, "not a usable path: "+p)
		}
	}
	return p, nil
}

// tempName is a hidden name next to target for a file being written.
func tempName(target string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return path.Join(path.Dir(target), ".anorak-"+hex.EncodeToString(b))
}

// limitReader stops with ErrTooLarge once more than limit bytes come; limit < 0 is no limit.
type limitReader struct {
	r     io.Reader
	limit int64
	n     int64
}

func (l *limitReader) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	l.n += int64(n)
	if l.limit >= 0 && l.n > l.limit {
		return n, newError(ErrTooLarge, "the file is larger than the limit")
	}
	return n, err
}

// errNoToken refuses a Replace, Rename or Remove without the version it was meant for.
var errNoToken = newError(ErrOther, "a version is needed")

// needToken refuses a destructive call without an expected version.
func needToken(mode WriteMode, expect *Token) error {
	if mode == Replace && expect == nil {
		return errNoToken
	}
	return nil
}

// checkToken returns ErrChanged when have isn't the expected version.
func checkToken(have Token, expect *Token, p string) error {
	if expect == nil {
		return errNoToken
	}
	if have != *expect {
		return newError(ErrChanged, p+" changed on the share")
	}
	return nil
}
