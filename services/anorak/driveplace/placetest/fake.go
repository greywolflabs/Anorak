// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

// Package placetest is an in-memory share for tests of Drives on shares, which can fail any call, return a partial
// list, change a file between two calls, run slowly or drop its session.
package placetest

import (
	"bytes"
	"context"
	"io"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gitea.dev/services/anorak/driveplace"
)

// Op is a Place call.
type Op string

const (
	OpStat      Op = "stat"
	OpList      Op = "list"
	OpOpen      Op = "open"
	OpWrite     Op = "write"
	OpRename    Op = "rename"
	OpRemove    Op = "remove"
	OpMkdir     Op = "mkdir"
	OpRemoveDir Op = "removedir"
	OpFree      Op = "free"
)

type node struct {
	dir   bool
	data  []byte
	mod   time.Time
	ver   int64
	id    int64
	links bool // a link, which a Drive skips
}

type fault struct {
	op    Op
	err   error
	times int
}

// Fake is an in-memory share. Its zero value isn't usable; call New.
type Fake struct {
	mu       sync.Mutex
	nodes    map[string]*node // by path, "" is the top
	seq      int64
	faults   []*fault
	partial  map[string]bool
	changing map[string]bool
	slow     time.Duration
	dropped  bool
	free     int64
	hooks    map[Op][2]func() // run once, outside the lock: before the next call of an op, and after it
	lost     Op               // the next call of it goes through and answers a broken connection
	Calls    []Op             // every call, in order
}

var _ driveplace.Place = (*Fake)(nil)

// New is an empty share with 1 GiB free.
func New() *Fake {
	return &Fake{nodes: map[string]*node{"": {dir: true}}, partial: map[string]bool{}, changing: map[string]bool{}, free: 1024 * 1024 * 1024}
}

func (f *Fake) next() int64 {
	f.seq++
	return f.seq
}

// Put adds or changes a file, as someone working on the share directly, making its folders.
func (f *Fake) Put(p string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mkdirs(dirOf(p))
	n := f.nodes[p]
	if n == nil {
		n = &node{id: f.next()}
		f.nodes[p] = n
	}
	n.data, n.mod, n.ver = slices.Clone(data), time.Unix(0, f.next()), f.next()
}

// PutSameTime changes a file's bytes, keeping its modified time, as a tool that sets it back does.
func (f *Fake) PutSameTime(p string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.nodes[p]
	n.data, n.ver = slices.Clone(data), f.next()
}

// PutLink adds a link, which places report as KindLink.
func (f *Fake) PutLink(p string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mkdirs(dirOf(p))
	f.nodes[p] = &node{links: true, id: f.next(), ver: f.next(), mod: time.Unix(0, f.seq)}
}

// Data is a file's bytes, nil when there is none.
func (f *Fake) Data(p string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n := f.nodes[p]; n != nil && !n.dir {
		return slices.Clone(n.data)
	}
	return nil
}

// Names lists every path on the share, sorted.
func (f *Fake) Names() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var names []string
	for p := range f.nodes {
		if p != "" {
			names = append(names, p)
		}
	}
	slices.Sort(names)
	return names
}

// Fail makes the next times calls of op fail with err; a sorted error such as driveplace.ErrNoSpace comes back
// wrapped as every place returns it.
func (f *Fake) Fail(op Op, err error, times int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.faults = append(f.faults, &fault{op: op, err: err, times: times})
}

// PartialList makes the next List of dir return half its entries without an error, as a broken place might.
func (f *Fake) PartialList(dir string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.partial[dir] = true
}

// ChangeBetween changes the file right after the next call that reads it (Stat, Open or List of its folder), so the
// call after sees another version.
func (f *Fake) ChangeBetween(p string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changing[p] = true
}

// Slow makes every call take d, or until its context ends.
func (f *Fake) Slow(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.slow = d
}

// DropSession makes the next call fail as a broken connection does.
func (f *Fake) DropSession() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dropped = true
}

// Around runs before (when not nil) as the next call of op begins, and after (when not nil) once it is done, each
// once and outside the fake's lock, so they may call the place themselves.
func (f *Fake) Around(op Op, before, after func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hooks == nil {
		f.hooks = map[Op][2]func(){}
	}
	f.hooks[op] = [2]func(){before, after}
}

// around runs the before hook of op, if any, and answers its after hook for the call to defer.
func (f *Fake) around(op Op) func() {
	f.mu.Lock()
	h := f.hooks[op]
	delete(f.hooks, op)
	f.mu.Unlock()
	if h[0] != nil {
		h[0]()
	}
	return func() {
		if h[1] != nil {
			h[1]()
		}
	}
}

// LoseRemove makes the next Remove go through and then answer a broken connection, as when the share's answer is lost.
func (f *Fake) LoseRemove() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lost = OpRemove
}

// LoseWrite does the same for the next Write.
func (f *Fake) LoseWrite() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lost = OpWrite
}

// SetFree sets the free space Free reports, -1 for unknown.
func (f *Fake) SetFree(n int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.free = n
}

// begin runs a call's injected faults; it returns with the lock held when there are none.
func (f *Fake) begin(ctx context.Context, op Op) error {
	f.mu.Lock()
	f.Calls = append(f.Calls, op)
	slow := f.slow
	f.mu.Unlock()
	if slow > 0 {
		select {
		case <-time.After(slow):
		case <-ctx.Done():
			return driveplace.NewError(driveplace.ErrUnreachable, "the share didn't answer in time")
		}
	}
	f.mu.Lock()
	if f.dropped {
		f.dropped = false
		f.mu.Unlock()
		return driveplace.NewError(driveplace.ErrUnreachable, "the connection to the share broke")
	}
	for i, ft := range f.faults {
		if ft.op != op {
			continue
		}
		if ft.times--; ft.times <= 0 {
			f.faults = slices.Delete(f.faults, i, i+1)
		}
		f.mu.Unlock()
		return driveplace.NewError(driveplace.Kind(ft.err), "injected: "+ft.err.Error())
	}
	return nil
}

func (f *Fake) entry(p string, n *node) driveplace.Entry {
	e := driveplace.Entry{
		Name: path.Base("/" + p), Dir: n.dir, ModTime: n.mod,
		Token: driveplace.Token{ModTimeNs: n.mod.UnixNano(), ChangeTimeNs: n.ver, FileID: strconv.FormatInt(n.id, 10)},
	}
	switch {
	case n.links:
		e.Kind = driveplace.KindLink
	case n.dir:
		e.Kind = driveplace.KindDir
	default:
		e.Size, e.Token.Size = int64(len(n.data)), int64(len(n.data))
	}
	return e
}

// read hands out an entry, then changes the file if ChangeBetween asked for it.
func (f *Fake) read(p string, n *node) driveplace.Entry {
	e := f.entry(p, n)
	if f.changing[p] && !n.dir {
		delete(f.changing, p)
		n.data, n.mod, n.ver = append(slices.Clone(n.data), " changed"...), time.Unix(0, f.next()), f.next()
	}
	return e
}

func errNoToken() error { return driveplace.NewError(driveplace.ErrOther, "a version is needed") }

func notFound(p string) error {
	return driveplace.NewError(driveplace.ErrNotFound, p+" isn't on the share")
}

func check(p string) (string, error) {
	p = strings.Trim(p, "/")
	for seg := range strings.SplitSeq(p, "/") {
		if p != "" && (seg == "" || seg == "." || seg == "..") {
			return "", driveplace.NewError(driveplace.ErrOther, "not a usable path: "+p)
		}
	}
	return p, nil
}

// dirOf is a path's folder, "" for the top.
func dirOf(p string) string {
	if d := path.Dir(p); d != "." && d != "/" {
		return d
	}
	return ""
}

func (f *Fake) mkdirs(dir string) {
	if dir == "." || dir == "/" {
		dir = ""
	}
	for d := dir; d != ""; d = dirOf(d) {
		if f.nodes[d] == nil {
			f.nodes[d] = &node{dir: true, id: f.next(), ver: f.next(), mod: time.Unix(0, f.seq)}
		}
	}
}

func (f *Fake) Stat(ctx context.Context, p string) (driveplace.Entry, error) {
	defer f.around(OpStat)()
	if err := f.begin(ctx, OpStat); err != nil {
		return driveplace.Entry{}, err
	}
	defer f.mu.Unlock()
	p, err := check(p)
	if err != nil {
		return driveplace.Entry{}, err
	}
	n := f.nodes[p]
	if n == nil {
		return driveplace.Entry{}, notFound(p)
	}
	return f.read(p, n), nil
}

func (f *Fake) List(ctx context.Context, dir string) ([]driveplace.Entry, error) {
	defer f.around(OpList)()
	if err := f.begin(ctx, OpList); err != nil {
		return nil, err
	}
	defer f.mu.Unlock()
	dir, err := check(dir)
	if err != nil {
		return nil, err
	}
	if n := f.nodes[dir]; n == nil || !n.dir {
		return nil, notFound(dir)
	}
	var names []string
	for p := range f.nodes {
		if p != "" && dirOf(p) == dir {
			names = append(names, p)
		}
	}
	slices.Sort(names)
	list := make([]driveplace.Entry, 0, len(names))
	for _, p := range names {
		list = append(list, f.read(p, f.nodes[p]))
	}
	if f.partial[dir] {
		delete(f.partial, dir)
		list = list[:len(list)/2]
	}
	return list, nil
}

type file struct{ *bytes.Reader }

func (file) Close() error { return nil }

func (f *Fake) Open(ctx context.Context, p string) (driveplace.File, driveplace.Entry, error) {
	if err := f.begin(ctx, OpOpen); err != nil {
		return nil, driveplace.Entry{}, err
	}
	defer f.mu.Unlock()
	p, err := check(p)
	if err != nil {
		return nil, driveplace.Entry{}, err
	}
	n := f.nodes[p]
	if n == nil || n.dir || n.links {
		return nil, driveplace.Entry{}, notFound(p)
	}
	data := slices.Clone(n.data)
	return file{bytes.NewReader(data)}, f.read(p, n), nil
}

func (f *Fake) Write(ctx context.Context, p string, r io.Reader, limit int64, mode driveplace.WriteMode, expect *driveplace.Token) (driveplace.Entry, error) {
	defer f.around(OpWrite)()
	if err := f.begin(ctx, OpWrite); err != nil {
		return driveplace.Entry{}, err
	}
	f.mu.Unlock() // read without the lock, as a real write streams
	src := r
	if limit >= 0 {
		src = io.LimitReader(r, limit+1)
	}
	data, err := io.ReadAll(src)
	if err != nil {
		return driveplace.Entry{}, driveplace.NewError(driveplace.ErrOther, err.Error())
	}
	if limit >= 0 && int64(len(data)) > limit {
		return driveplace.Entry{}, driveplace.NewError(driveplace.ErrTooLarge, "the file is larger than the limit")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if p, err = check(p); err != nil || p == "" {
		return driveplace.Entry{}, driveplace.NewError(driveplace.ErrOther, "a file needs a name")
	}
	if parent := f.nodes[dirOf(p)]; parent == nil || !parent.dir {
		return driveplace.Entry{}, notFound(dirOf(p))
	}
	if f.free >= 0 && int64(len(data)) > f.free {
		return driveplace.Entry{}, driveplace.NewError(driveplace.ErrNoSpace, "the share is full")
	}
	n := f.nodes[p]
	switch {
	case n != nil && (n.dir || mode == driveplace.CreateOnly):
		return driveplace.Entry{}, driveplace.NewError(driveplace.ErrExists, p+" is already on the share")
	case mode == driveplace.Replace && expect == nil:
		return driveplace.Entry{}, errNoToken()
	case n == nil && expect != nil:
		return driveplace.Entry{}, driveplace.NewError(driveplace.ErrChanged, p+" is no longer on the share")
	case n != nil && expect != nil && f.entry(p, n).Token != *expect:
		return driveplace.Entry{}, driveplace.NewError(driveplace.ErrChanged, p+" changed on the share")
	}
	n = &node{id: f.next(), data: data, mod: time.Unix(0, f.next()), ver: f.next()} // a rename over: a new file id
	f.nodes[p] = n
	if f.lost == OpWrite {
		f.lost = ""
		return driveplace.Entry{}, driveplace.NewError(driveplace.ErrUnreachable, "the connection to the share broke")
	}
	return f.entry(p, n), nil
}

func (f *Fake) Rename(ctx context.Context, from, to string, mode driveplace.WriteMode, expect *driveplace.Token) error {
	defer f.around(OpRename)()
	if err := f.begin(ctx, OpRename); err != nil {
		return err
	}
	defer f.mu.Unlock()
	from, err := check(from)
	if err != nil {
		return err
	}
	if to, err = check(to); err != nil {
		return err
	}
	n := f.nodes[from]
	if n == nil || from == "" {
		return notFound(from)
	}
	if expect == nil {
		return errNoToken()
	}
	if f.entry(from, n).Token != *expect {
		return driveplace.NewError(driveplace.ErrChanged, from+" changed on the share")
	}
	if have := f.nodes[to]; have != nil && (mode == driveplace.CreateOnly || have.dir) {
		return driveplace.NewError(driveplace.ErrExists, to+" is already on the share")
	}
	if parent := f.nodes[dirOf(to)]; parent == nil || !parent.dir {
		return notFound(dirOf(to))
	}
	moved := map[string]*node{}
	for p, m := range f.nodes {
		if p == from || strings.HasPrefix(p, from+"/") {
			delete(f.nodes, p)
			moved[to+strings.TrimPrefix(p, from)] = m
		}
	}
	maps.Copy(f.nodes, moved)
	n.ver = f.next() // the renamed entry's change time moves, not that of what's in a renamed folder, as file systems do
	return nil
}

func (f *Fake) Remove(ctx context.Context, p string, expect *driveplace.Token) error {
	defer f.around(OpRemove)()
	if err := f.begin(ctx, OpRemove); err != nil {
		return err
	}
	defer f.mu.Unlock()
	p, err := check(p)
	if err != nil {
		return err
	}
	n := f.nodes[p]
	switch {
	case n == nil:
		return notFound(p)
	case n.dir:
		return driveplace.NewError(driveplace.ErrOther, p+" is a folder")
	case expect == nil:
		return errNoToken()
	case f.entry(p, n).Token != *expect:
		return driveplace.NewError(driveplace.ErrChanged, p+" changed on the share")
	}
	delete(f.nodes, p)
	if f.lost == OpRemove {
		f.lost = ""
		return driveplace.NewError(driveplace.ErrUnreachable, "the connection to the share broke")
	}
	return nil
}

func (f *Fake) Mkdir(ctx context.Context, p string) error {
	if err := f.begin(ctx, OpMkdir); err != nil {
		return err
	}
	defer f.mu.Unlock()
	p, err := check(p)
	if err != nil {
		return err
	}
	if f.nodes[p] != nil {
		return driveplace.NewError(driveplace.ErrExists, p+" is already on the share")
	}
	if parent := f.nodes[dirOf(p)]; parent == nil || !parent.dir {
		return notFound(dirOf(p))
	}
	f.nodes[p] = &node{dir: true, id: f.next(), ver: f.next(), mod: time.Unix(0, f.seq)}
	return nil
}

func (f *Fake) RemoveDir(ctx context.Context, p string) error {
	if err := f.begin(ctx, OpRemoveDir); err != nil {
		return err
	}
	defer f.mu.Unlock()
	p, err := check(p)
	if err != nil {
		return err
	}
	n := f.nodes[p]
	switch {
	case n == nil:
		return notFound(p)
	case !n.dir || p == "":
		return driveplace.NewError(driveplace.ErrOther, p+" isn't a folder that can be removed")
	}
	for q := range f.nodes {
		if strings.HasPrefix(q, p+"/") {
			return driveplace.NewError(driveplace.ErrOther, p+" isn't empty")
		}
	}
	delete(f.nodes, p)
	return nil
}

func (f *Fake) Free(ctx context.Context) (int64, error) {
	if err := f.begin(ctx, OpFree); err != nil {
		return -1, err
	}
	defer f.mu.Unlock()
	return f.free, nil
}

func (f *Fake) Close() error { return nil }
