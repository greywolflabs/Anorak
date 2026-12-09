// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package sandbox

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"
)

// supervisedEnv is the variable a darwin launcher adds to its program's environment, with a value of that supervision's
// own, which every descendant inherits unless it clears it, so an orphan whose parent ended unseen is still found. Its
// name holds no KEY, SECRET or TOKEN, which Codex leaves out of the commands it runs.
const supervisedEnv = "ANORAK_SUPERVISED"

// procInfo is a process in one read of the process table.
type procInfo struct {
	pid, ppid, pgid, uid int
	start                int64 // when it was forked, in microseconds: tells apart processes given the same PID
	stopped, zombie      bool
}

// procTree is what a supervision without a subreaper knows of the processes it follows: its members by PID and start
// time, so a PID given out again is never taken for one.
type procTree struct {
	self, uid, pgid int
	leader          int    // the program, the launcher's only child while it isn't reaped
	since           int64  // the launcher's start: whatever the program started was forked at or after it
	tag             string // supervisedEnv's entry in the program's environment
	members         map[int]int64
	untagged        map[int]int64 // orphans whose environment was read and holds no tag, not read again
}

// treeRead is what one read of the table found of the tree.
type treeRead struct {
	members []procInfo // alive in it; a zombie can't write, so it counts as gone
	frozen  bool       // every member in it is stopped, so none can fork or exit
	added   bool       // it adopted a process that wasn't a member
	unread  []int      // orphans that may carry the tag, whose environment couldn't be read
}

// adopt follows the tree through one read of the table. A process is a member when it was one, when it is the program
// (its PID, as the launcher's child), when its parent is a live member, or when it is an orphan of the launcher's user, forked since the launcher, whose environment, which args
// reads, holds the tag; with group, also when it is one of the user's, in the program's group, forked since. A member
// the read doesn't show alive is gone.
func (t *procTree) adopt(procs []procInfo, args func(pid int) ([]byte, error), group bool) treeRead {
	var r treeRead
	live := make(map[int]procInfo, len(procs))
	for _, p := range procs {
		if !p.zombie {
			live[p.pid] = p
		}
	}
	for _, known := range []map[int]int64{t.members, t.untagged} {
		for pid, start := range known {
			if p, ok := live[pid]; !ok || p.start != start {
				delete(known, pid)
			}
		}
	}
	is := func(known map[int]int64, p procInfo) bool { start, ok := known[p.pid]; return ok && start == p.start }
	tried := map[int]bool{}
	for changed := true; changed; {
		changed = false
		for _, p := range live {
			if is(t.members, p) || p.pid == t.self || p.pid <= 1 {
				continue
			}
			parent, ok := live[p.ppid]
			ours := p.uid == t.uid && p.start >= t.since
			adopt := ok && is(t.members, parent) || p.pid == t.leader && p.ppid == t.self || group && ours && p.pgid == t.pgid
			if !adopt && ours && p.ppid == 1 && !is(t.untagged, p) && !tried[p.pid] {
				tried[p.pid] = true
				switch tagged, err := t.tagged(args, p.pid); {
				case err != nil:
					r.unread = append(r.unread, p.pid)
				case tagged:
					adopt = true
				default:
					t.untagged[p.pid] = p.start
				}
			}
			if adopt {
				t.members[p.pid] = p.start
				r.added, changed = true, true
			}
		}
	}
	r.frozen = true
	for _, p := range live {
		if is(t.members, p) {
			r.members = append(r.members, p)
			r.frozen = r.frozen && p.stopped
		}
	}
	r.unread = slices.DeleteFunc(r.unread, func(pid int) bool { return is(t.members, live[pid]) })
	return r
}

func (t *procTree) tagged(args func(pid int) ([]byte, error), pid int) (bool, error) {
	raw, err := args(pid)
	if err != nil {
		return false, err
	}
	env, err := procEnv(raw)
	return slices.Contains(env, t.tag), err
}

// procEnv reads the environment out of a process's arguments as XNU's kern.procargs2 gives them: the argument count
// (32 bits), the executable's path, NUL padding, the arguments, then the environment, each string ending in a NUL. One
// cut short or malformed is an error, since it can't tell what the environment holds.
func procEnv(raw []byte) ([]string, error) {
	malformed := errors.New("malformed process arguments")
	if len(raw) < 4 {
		return nil, malformed
	}
	argc := int(int32(binary.NativeEndian.Uint32(raw)))
	path := bytes.IndexByte(raw[4:], 0)
	if argc < 0 || path < 0 {
		return nil, malformed
	}
	rest := bytes.TrimLeft(raw[4+path:], "\x00")
	for range argc {
		end := bytes.IndexByte(rest, 0)
		if end < 0 {
			return nil, malformed
		}
		rest = rest[end+1:]
	}
	var env []string
	for len(rest) > 0 && rest[0] != 0 {
		end := bytes.IndexByte(rest, 0)
		if end < 0 {
			return nil, malformed
		}
		env, rest = append(env, string(rest[:end])), rest[end+1:]
	}
	return env, nil
}
