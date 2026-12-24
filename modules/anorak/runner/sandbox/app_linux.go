// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package sandbox

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
)

// descendants are the processes under root, by their parents in /proc: for a subreaper, everything its program
// started, detached processes too.
func descendants(root int) ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	children := map[int][]int{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue // gone meanwhile
		}
		s := string(stat)
		fields := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
		if len(fields) > 1 {
			if ppid, err := strconv.Atoi(fields[1]); err == nil {
				children[ppid] = append(children[ppid], pid)
			}
		}
	}
	var all []int
	for next := children[root]; len(next) > 0; {
		pid := next[0]
		next = append(next[1:], children[pid]...)
		all = append(all, pid)
	}
	return all, nil
}

// listeningPorts are the TCP ports that sockets the processes hold listen on, on loopback or on every address, for
// sockets owned by uid. A process that went meanwhile holds nothing.
func listeningPorts(pids []int, uid int) ([]int, error) {
	inodes, err := socketInodes(pids)
	if err != nil {
		return nil, err
	}
	if len(inodes) == 0 {
		return nil, nil
	}
	var ports []int
	for _, table := range []string{"/proc/self/net/tcp", "/proc/self/net/tcp6"} {
		found, err := listenersIn(table, inodes, uid)
		if err != nil && !errors.Is(err, fs.ErrNotExist) { // a kernel without IPv6 has no tcp6
			return nil, err
		}
		ports = append(ports, found...)
	}
	slices.Sort(ports)
	return slices.Compact(ports), nil
}

// socketInodes are the inodes of the sockets the processes hold, with a process holding each. A process that went
// meanwhile holds nothing.
func socketInodes(pids []int) (map[string]int, error) {
	inodes := map[string]int{}
	for _, pid := range pids {
		dir := "/proc/" + strconv.Itoa(pid) + "/fd"
		fds, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		for _, fd := range fds {
			if link, err := os.Readlink(dir + "/" + fd.Name()); err == nil {
				if inode, ok := strings.CutPrefix(link, "socket:["); ok {
					inodes[strings.TrimSuffix(inode, "]")] = pid
				}
			}
		}
	}
	return inodes, nil
}

// heldConn answers which of the processes holds the connected socket, owned by uid, whose own address is app and
// whose other end is peer: the app's side of the host's connection, once the app accepted it (a socket waiting to be
// accepted has no inode yet). 0 is none, or a process it couldn't read.
func heldConn(pids []int, uid int, app, peer netip.AddrPort) int {
	inodes, err := socketInodes(pids)
	if err != nil || len(inodes) == 0 {
		return 0
	}
	for _, table := range []string{"/proc/self/net/tcp", "/proc/self/net/tcp6"} {
		if pid, err := connIn(table, inodes, uid, app, peer); err == nil && pid > 0 {
			return pid
		}
	}
	return 0
}

// tcpEstablished is the state of a connected socket in /proc/net/tcp.
const tcpEstablished = "01"

func connIn(table string, inodes map[string]int, uid int, app, peer netip.AddrPort) (int, error) {
	f, err := os.Open(table)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	s.Scan() // the header
	for s.Scan() {
		// sl local_address rem_address st tx:rx tr:when retrnsmt uid timeout inode
		f := strings.Fields(s.Text())
		if len(f) < 10 || f[3] != tcpEstablished || f[7] != strconv.Itoa(uid) || f[9] == "0" || inodes[f[9]] == 0 {
			continue
		}
		if local, ok := procAddrPort(f[1]); ok && local == app {
			if remote, ok := procAddrPort(f[2]); ok && remote == peer {
				return inodes[f[9]], nil
			}
		}
	}
	return 0, s.Err()
}

// procAddrPort decodes an address and port as /proc/net prints them, an IPv4 address in IPv6 as itself.
func procAddrPort(h string) (netip.AddrPort, bool) {
	host, port, ok := strings.Cut(h, ":")
	if !ok {
		return netip.AddrPort{}, false
	}
	ip, ok := netip.AddrFromSlice(procIP(host))
	n, err := strconv.ParseUint(port, 16, 16)
	if !ok || err != nil {
		return netip.AddrPort{}, false
	}
	return netip.AddrPortFrom(ip.Unmap(), uint16(n)), true
}

// tcpListen is the state of a listening socket in /proc/net/tcp.
const tcpListen = "0A"

// listenersIn reads one of /proc/net's TCP tables for the listening sockets among inodes, owned by uid, that a
// connection to loopback reaches: bound to loopback or to every address.
func listenersIn(table string, inodes map[string]int, uid int) ([]int, error) {
	f, err := os.Open(table)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var ports []int
	s := bufio.NewScanner(f)
	s.Scan() // the header
	for s.Scan() {
		// sl local_address rem_address st tx:rx tr:when retrnsmt uid timeout inode
		f := strings.Fields(s.Text())
		if len(f) < 10 || f[3] != tcpListen || f[7] != strconv.Itoa(uid) || inodes[f[9]] == 0 {
			continue
		}
		host, port, ok := strings.Cut(f[1], ":")
		if !ok {
			continue
		}
		ip := procIP(host)
		n, err := strconv.ParseUint(port, 16, 16)
		if ip == nil || err != nil || n == 0 || !ip.IsLoopback() && !ip.IsUnspecified() {
			continue
		}
		ports = append(ports, int(n))
	}
	return ports, s.Err()
}

// procIP decodes an address as /proc/net prints it: 32-bit words in the host's byte order.
func procIP(h string) net.IP {
	b, err := hex.DecodeString(h)
	if err != nil || len(b) != net.IPv4len && len(b) != net.IPv6len {
		return nil
	}
	for i := 0; i < len(b); i += 4 {
		binary.BigEndian.PutUint32(b[i:], binary.NativeEndian.Uint32(b[i:]))
	}
	return net.IP(b)
}
