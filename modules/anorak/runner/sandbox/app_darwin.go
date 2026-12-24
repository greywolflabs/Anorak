// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

// descendants are the processes under root, by their parents in the process table. Unlike Linux's, an orphan that
// launchd adopted is no longer among them.
func descendants(root int) ([]int, error) {
	procs, err := readTable()
	if err != nil {
		return nil, err
	}
	children := map[int][]int{}
	for _, p := range procs {
		if !p.zombie {
			children[p.ppid] = append(children[p.ppid], p.pid)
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

// listeningPorts asks lsof for the TCP ports the processes' sockets owned by uid listen on, on loopback or on every
// address.
func listeningPorts(pids []int, uid int) ([]int, error) {
	if len(pids) == 0 {
		return nil, nil
	}
	list := make([]string, len(pids))
	for i, pid := range pids {
		list[i] = strconv.Itoa(pid)
	}
	out, err := exec.Command(lsofPath, "-n", "-P", "-w", "-a", "-u", strconv.Itoa(uid), "-p", strings.Join(list, ","), "-iTCP", "-sTCP:LISTEN", "-F", "n").Output()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == 1 && len(out) == 0 {
		return nil, nil // none listens
	}
	if err != nil {
		return nil, err
	}
	var ports []int
	for line := range strings.SplitSeq(string(out), "\n") {
		addr, ok := strings.CutPrefix(line, "n")
		if !ok {
			continue
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			continue
		}
		n, err := strconv.ParseUint(port, 10, 16)
		ip := net.ParseIP(host)
		if err != nil || n == 0 || host != "*" && (ip == nil || !ip.IsLoopback() && !ip.IsUnspecified()) {
			continue
		}
		ports = append(ports, int(n))
	}
	slices.Sort(ports)
	return slices.Compact(ports), nil
}

// heldConnTimeout bounds one lsof run of a proof.
const heldConnTimeout = time.Second

// heldConn asks lsof, which reads each descriptor's socket with proc_pidfdinfo, which of the processes holds the
// connected socket, owned by uid, whose own address is app and whose other end is peer; 0 is none.
func heldConn(pids []int, uid int, app, peer netip.AddrPort) int {
	list := make([]string, len(pids))
	for i, pid := range pids {
		list[i] = strconv.Itoa(pid)
	}
	ctx, cancel := context.WithTimeout(context.Background(), heldConnTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, lsofPath, //nolint:forbidigo // the runner imports none of the server's process wrappers
		"-n", "-P", "-w", "-a", "-u", strconv.Itoa(uid), "-p", strings.Join(list, ","),
		"-iTCP:"+strconv.Itoa(int(app.Port())), "-sTCP:ESTABLISHED", "-F", "pn").Output()
	if err != nil {
		return 0
	}
	pid := 0
	for line := range strings.SplitSeq(string(out), "\n") {
		if p, ok := strings.CutPrefix(line, "p"); ok {
			pid, _ = strconv.Atoi(p)
			continue
		}
		pair, ok := strings.CutPrefix(line, "n")
		local, remote, ok2 := strings.Cut(pair, "->")
		if !ok || !ok2 {
			continue
		}
		l, err := netip.ParseAddrPort(local)
		r, err2 := netip.ParseAddrPort(remote)
		if err == nil && err2 == nil && netip.AddrPortFrom(l.Addr().Unmap(), l.Port()) == app && netip.AddrPortFrom(r.Addr().Unmap(), r.Port()) == peer {
			return pid
		}
	}
	return 0
}
