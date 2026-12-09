// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package sandbox

import (
	"encoding/binary"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
)

// procArgs is a process's arguments and environment as kern.procargs2 gives them.
func procArgs(argv []string, env ...string) []byte {
	b := binary.NativeEndian.AppendUint32(nil, uint32(len(argv)))
	b = append(b, "/usr/bin/x\x00\x00\x00\x00"...)
	for _, s := range append(slices.Clone(argv), env...) {
		b = append(b, s+"\x00"...)
	}
	return append(b, "\x00executable_path=/usr/bin/x\x00"...)
}

// TestAdoptProcesses follows a supervision's tree through reads of the process table: by parent, also out of the
// group and to another user, by the tag for an orphan, by the group at the end, and by PID and start time, so a PID
// given out again is never taken for a member.
func TestAdoptProcesses(t *testing.T) {
	const self, uid = 100, 501
	tag := supervisedEnv + "=abc"
	reads := map[int]int{}
	args := func(pid int) ([]byte, error) {
		reads[pid]++
		switch pid {
		case 300:
			return procArgs([]string{"x", tag}, "HOME=/h", tag), nil
		case 305:
			return nil, errors.New("exiting")
		}
		return procArgs([]string{"x", tag}, "HOME=/h"), nil // the tag in its arguments isn't in its environment
	}
	tree := &procTree{self: self, uid: uid, pgid: 200, leader: 200, since: 1000, tag: tag, members: map[int]int64{}, untagged: map[int]int64{}}
	procs := []procInfo{
		{pid: 203, ppid: 202, pgid: 202, uid: uid, start: 1004},  // listed before its parent
		{pid: 202, ppid: 201, pgid: 202, uid: 0, start: 1003},    // its own session, and root's
		{pid: 201, ppid: 200, pgid: 200, uid: uid, start: 1002},  // the program's child
		{pid: 200, ppid: self, pgid: 200, uid: uid, start: 1001}, // the program
		{pid: 300, ppid: 1, pgid: 300, uid: uid, start: 1005},    // a tagged orphan
		{pid: 301, ppid: 300, pgid: 300, uid: uid, start: 1006},  // its child
		{pid: 302, ppid: 1, pgid: 302, uid: uid, start: 1007},    // an untagged orphan
		{pid: 303, ppid: 1, pgid: 303, uid: uid, start: 999},     // from before the launcher
		{pid: 304, ppid: 1, pgid: 304, uid: 502, start: 1008},    // another user's
		{pid: 305, ppid: 1, pgid: 305, uid: uid, start: 1009},    // one whose environment can't be read
		{pid: 306, ppid: 201, pgid: 200, uid: uid, start: 1010, zombie: true},
		{pid: 307, ppid: 1, pgid: 200, uid: uid, start: 1011}, // untagged, left in the program's group
		{pid: self, ppid: 1, pgid: 90, uid: uid, start: 1000},
		{pid: 1, pgid: 1, start: 1},
	}
	pids := func(r treeRead) []int {
		var got []int
		for _, p := range r.members {
			got = append(got, p.pid)
		}
		slices.Sort(got)
		return got
	}

	r := tree.adopt(procs, args, false)
	assert.Equal(t, []int{200, 201, 202, 203, 300, 301}, pids(r))
	assert.True(t, r.added)
	assert.Equal(t, []int{305}, r.unread, "inconclusive, not untagged")
	assert.Equal(t, map[int]int{300: 1, 302: 1, 305: 1, 307: 1}, reads, "only the user's orphans forked since the launcher")

	r = tree.adopt(procs, args, false)
	assert.False(t, r.added)
	assert.Equal(t, map[int]int{300: 1, 302: 1, 305: 2, 307: 1}, reads, "an untagged orphan is read once, an unreadable one again")

	r = tree.adopt(procs, args, true)
	assert.Equal(t, []int{200, 201, 202, 203, 300, 301, 307}, pids(r), "the end also takes what's left in the program's group")
	assert.False(t, r.frozen)
	for i := range procs {
		procs[i].stopped = true
	}
	r = tree.adopt(procs, args, true)
	assert.True(t, r.frozen, "every member stopped")
	assert.False(t, r.added)

	// the program and its child ended, and the child's PID went to another process, which forked
	procs = slices.DeleteFunc(slices.Clone(procs), func(p procInfo) bool { return p.pid == 200 || p.pid == 201 })
	procs = append(procs, procInfo{pid: 201, ppid: 1, pgid: 201, uid: 502, start: 2000}, procInfo{pid: 208, ppid: 201, pgid: 201, uid: 502, start: 2001},
		procInfo{pid: 200, ppid: 1, pgid: 200, uid: 502, start: 2002})
	r = tree.adopt(procs, args, false)
	assert.Equal(t, []int{202, 203, 300, 301, 307}, pids(r), "a PID given out again isn't a member, nor its children, nor the program's once it isn't the launcher's child")
	assert.NotContains(t, slices.Collect(maps.Keys(tree.members)), 200)

	t.Run("Environment", func(t *testing.T) {
		env, err := procEnv(procArgs([]string{"sh", "-c", "x"}, "A=1", "B=2"))
		assert.NoError(t, err)
		assert.Equal(t, []string{"A=1", "B=2"}, env)
		env, err = procEnv(procArgs([]string{"sh"}))
		assert.NoError(t, err)
		assert.Empty(t, env)
		whole := procArgs([]string{"sh"}, "A=1")
		for _, raw := range [][]byte{nil, whole[:3], whole[:len(whole)-len("\x00executable_path=/usr/bin/x\x00")-1], binary.NativeEndian.AppendUint32(nil, 3)} {
			_, err := procEnv(raw)
			assert.Error(t, err, "%q", raw)
		}
	})
}
