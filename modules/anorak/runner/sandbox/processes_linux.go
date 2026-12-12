// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"bufio"
	"cmp"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// procRoot is where the process table is read; a test points it at a made-up one.
var procRoot = "/proc"

// listProcesses reads the process table for the programs running as uid, by any of their user IDs: a program that
// hid itself (not dumpable) still shows its IDs, and is one that couldn't be looked into.
func listProcesses(uid int) ([]procPaths, error) {
	ents, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, err
	}
	var procs []procPaths
	for _, ent := range ents {
		pid, err := strconv.Atoi(ent.Name())
		if err != nil || pid <= 0 {
			continue
		}
		dir := filepath.Join(procRoot, ent.Name())
		mine, err := runsAs(dir, uid)
		if err != nil || !mine {
			continue // gone meanwhile, or another account's
		}
		p := procPaths{pid: pid, command: ent.Name()}
		if b, err := os.ReadFile(filepath.Join(dir, "comm")); err == nil {
			p.command = strings.TrimSpace(string(b))
		}
		if err := p.read(dir); err != nil {
			holds, err := p.readThreads(dir, pid)
			if !holds {
				continue
			}
			p.unreadable = err != nil
		}
		procs = append(procs, p)
	}
	return procs, nil
}

// runsAs says whether a process has uid among its real, effective, saved and filesystem user IDs.
func runsAs(dir string, uid int) (bool, error) {
	f, err := os.Open(filepath.Join(dir, "status"))
	if err != nil {
		return false, err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		if ids, ok := strings.CutPrefix(s.Text(), "Uid:"); ok {
			for id := range strings.FieldsSeq(ids) {
				if id == strconv.Itoa(uid) {
					return true, nil
				}
			}
			return false, nil
		}
	}
	return false, s.Err()
}

// ended says whether a process or thread is gone or a zombie, which holds nothing open itself.
func ended(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, "status"))
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		if state, ok := strings.CutPrefix(line, "State:"); ok {
			state = strings.TrimSpace(state)
			return strings.HasPrefix(state, "Z") || strings.HasPrefix(state, "X")
		}
	}
	return false
}

// readThreads looks past a process whose own paths couldn't all be read: one gone holds nothing, a live one may, and a
// zombie leader holds what its live threads do, which it reads. It answers whether the process may hold anything,
// with the error of what it couldn't read.
func (p *procPaths) readThreads(dir string, pid int) (bool, error) {
	if !ended(dir) {
		return true, errors.New("unreadable")
	}
	if _, err := os.Stat(filepath.Join(dir, "status")); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	tids, err := os.ReadDir(filepath.Join(dir, "task"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return true, err
	}
	live := false
	for _, t := range tids {
		td := filepath.Join(dir, "task", t.Name())
		if t.Name() == strconv.Itoa(pid) || ended(td) {
			continue
		}
		live = true
		err = cmp.Or(err, p.read(td))
	}
	return live, err
}

// read gathers the paths a process holds. A part it can't read is an error, so it confirms nothing, even a missing
// one: a process whose main thread exited lacks its cwd and exe while its other threads still write.
func (p *procPaths) read(dir string) (err error) {
	failed := func(e error) bool { // every part is read: what one can't show, another may
		err = cmp.Or(err, e)
		return e != nil
	}
	for _, link := range []string{"cwd", "root", "exe"} {
		if target, e := os.Readlink(filepath.Join(dir, link)); !failed(e) {
			p.paths = append(p.paths, target)
		}
	}
	if fds, e := os.ReadDir(filepath.Join(dir, "fd")); !failed(e) {
		for _, fd := range fds {
			target, e := os.Readlink(filepath.Join(dir, "fd", fd.Name()))
			if errors.Is(e, fs.ErrNotExist) {
				continue // closed meanwhile
			}
			if !failed(e) {
				p.paths = append(p.paths, target)
			}
		}
	}
	if maps, e := os.ReadFile(filepath.Join(dir, "maps")); !failed(e) {
		for line := range strings.SplitSeq(string(maps), "\n") {
			if i := strings.Index(line, " /"); i >= 0 {
				p.paths = append(p.paths, line[i+1:])
			}
		}
	}
	return err
}
