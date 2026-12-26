// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package previewbrowser

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// The box's files as the gate inside it gets them: DevTools' pipes where Chrome expects them, then the socket the gate
// reports on.
const (
	fdToChrome   = 3
	fdFromChrome = 4
	fdGate       = 5
)

// etcFiles are the only files of /etc the box shows: what the loader, fonts, time and names need.
var etcFiles = []string{
	"/etc/ld.so.cache", "/etc/ld.so.conf", "/etc/ld.so.conf.d", "/etc/fonts", "/etc/localtime", "/etc/passwd",
	"/etc/group", "/etc/nsswitch.conf", "/etc/hosts", "/etc/alternatives",
}

// systemDirs are the system's programs and libraries, shown read-only; on a merged /usr most are links into it.
var systemDirs = []string{"/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32", "/opt/google"}

// bwrapArgs is the box (docs/anorak/agents.md, "The box"): new user, network (only its own loopback, which bwrap
// brings up), PID, IPC, UTS and cgroup namespaces, the system's programs and libraries read-only, the browser's build
// and the anorak program read-only, the work folder as its only writable place and nothing else of the host's: no
// home, no /run, no /etc/anorak. It dies with the launcher.
func bwrapArgs(build, exe, work string) []string {
	args := []string{
		"--unshare-user", "--unshare-net", "--unshare-pid", "--unshare-ipc", "--unshare-uts", "--unshare-cgroup-try",
		"--die-with-parent", "--new-session", "--cap-drop", "ALL", // no --hostname: containers' seccomp refuses it
	}
	for _, dir := range systemDirs {
		if target, err := os.Readlink(dir); err == nil {
			args = append(args, "--symlink", target, dir)
		} else if info, err := os.Stat(dir); err == nil && info.IsDir() {
			args = append(args, "--ro-bind", dir, dir)
		}
	}
	for _, f := range etcFiles {
		args = append(args, "--ro-bind-try", f, f)
	}
	return append(args,
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/dev/shm", "--tmpfs", "/tmp",
		"--ro-bind", build, build, "--ro-bind", exe, exe, "--bind", work, work,
		"--setenv", "HOME", work, "--setenv", "TMPDIR", "/tmp", "--chdir", work,
	)
}

// RunBox is the launcher's side, as the person: it makes the box with the gate inside, hands the box's way out to the
// host, then waits until the box ends or the host goes (its standard input closes), and says why the box ended.
func RunBox(ctx context.Context, program string, req *BoxRequest, stdin io.Reader, stdout io.Writer) error {
	enc := json.NewEncoder(stdout)
	say := func(r BoxResult) { _ = enc.Encode(r) }
	if req.Slots < 1 || req.Slots > agent.MaxPicturesOnHost+1 {
		return errors.New("a box has 1 to 65 listeners")
	}
	bwrap, err := boxBwrap(filepath.Dir(filepath.Dir(program))) // program is <dir>/current/chrome-headless-shell
	if err != nil {
		fmt.Fprintln(os.Stderr, "the box's bubblewrap:", err)
		say(BoxResult{Ended: true, State: agent.PreviewBrowserNoNamespaces})
		return nil
	}
	if _, err := os.Stat(program); err != nil { //nolint:gosec // the host names the build in its own folder
		say(BoxResult{Ended: true, State: agent.PreviewBrowserMissing})
		return nil
	}
	build, err := filepath.EvalSymlinks(filepath.Dir(program))
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "anorak-preview-box-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	if err := makeFileDirs(work); err != nil {
		return err
	}
	toR, toW, err := os.Pipe()
	if err != nil {
		return err
	}
	fromR, fromW, err := os.Pipe()
	if err != nil {
		return err
	}
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	ours, theirs := os.NewFile(uintptr(pair[0]), "gate"), os.NewFile(uintptr(pair[1]), "gate")
	defer ours.Close()
	filePair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	filesMine, filesHost := os.NewFile(uintptr(filePair[0]), "files"), os.NewFile(uintptr(filePair[1]), "files")
	defer filesHost.Close()
	filesConn, err := net.FileConn(filesMine)
	_ = filesMine.Close()
	if err != nil {
		return err
	}
	defer filesConn.Close()
	args := append(bwrapArgs(build, exe, work), "--", exe, "agent-runner", "preview-gate",
		"--slots", strconv.Itoa(req.Slots), "--", filepath.Join(build, filepath.Base(program)))
	args = append(args, Flags(filepath.Join(work, "profile"))...)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, bwrap, args...) //nolint:forbidigo,gosec // the launcher runs as the person, outside the server's process wrappers; bwrap is ours or the system's
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C.UTF-8"}
	cmd.ExtraFiles = []*os.File{toR, fromW, theirs} // fds 3, 4, 5
	errs := &tail{}
	cmd.Stdout, cmd.Stderr = io.Discard, errs
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "start the box:", err)
		say(BoxResult{Ended: true, State: agent.PreviewBrowserFailed})
		return nil
	}
	_ = toR.Close()
	_ = fromW.Close()
	_ = theirs.Close()
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	go func() { // the host's end of standard input closing is the host gone
		_, _ = io.Copy(io.Discard, stdin)
		cancel()
	}()
	report, listeners, err := readGate(ours, req.Slots)
	if err != nil || report.State != "" {
		cancel()
		<-ended
		state, detail := reason(errs.bytes())
		fmt.Fprintf(os.Stderr, "the box didn't start: %v\n%s", err, errs.bytes()) // for the host's log
		if report != nil && report.State != "" {
			state, detail = report.State, report.Detail
		}
		say(BoxResult{Ended: true, State: state, Detail: detail})
		return nil
	}
	err = Hand(req.Handover, req.Token, work, report.Ports, fromR, toW, listeners, filesHost)
	_ = filesHost.Close()
	for _, l := range listeners {
		_ = l.Close()
	}
	_ = fromR.Close()
	_ = toW.Close()
	if err != nil {
		fmt.Fprintln(os.Stderr, "hand the box over:", err)
		cancel()
		<-ended
		say(BoxResult{Ended: true, State: agent.PreviewBrowserFailed})
		return nil
	}
	say(BoxResult{Handed: true})
	if uc, ok := filesConn.(*net.UnixConn); ok {
		go ServeFiles(uc, work)
	}
	err = <-ended
	state, detail := agent.PreviewBrowserState(""), ""
	if ctx.Err() == nil && err != nil {
		state, detail = reason(errs.bytes())
	}
	say(BoxResult{Ended: true, State: state, Detail: detail})
	return nil
}

// readGate takes the gate's report and the listeners it sent with it.
func readGate(f *os.File, slots int) (*gateReport, []*os.File, error) {
	conn, err := net.FileConn(f)
	if err != nil {
		return nil, nil, err
	}
	defer conn.Close()
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return nil, nil, errors.New("not a unix socket")
	}
	_ = uc.SetReadDeadline(time.Now().Add(handoverWithin))
	buf, oob := make([]byte, maxHelloBytes), make([]byte, syscall.CmsgSpace((slots+1)*4))
	n, oobn, _, _, err := uc.ReadMsgUnix(buf, oob)
	if err != nil {
		return nil, nil, err
	}
	fds, err := receivedFiles(oob[:oobn])
	files := make([]*os.File, len(fds))
	for i, fd := range fds {
		files[i] = os.NewFile(uintptr(fd), "listener")
	}
	var r gateReport
	if err != nil || json.Unmarshal(buf[:n], &r) != nil || r.State == "" && (len(files) != slots || len(r.Ports) != slots) {
		for _, f := range files {
			_ = f.Close()
		}
		return nil, nil, errors.New("the gate's report is malformed")
	}
	return &r, files, nil
}

// RunGate is the box's first program, as the person inside it: it checks the box has no way out but its own loopback,
// opens the listeners the host serves the pictures' gates on, sends them to the launcher, and becomes Chrome, whose
// requests all go to the first of them.
func RunGate(slots int, program string, args []string) error {
	report := os.NewFile(fdGate, "gate")
	conn, err := net.FileConn(report)
	_ = report.Close()
	if err != nil {
		return err
	}
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		_ = conn.Close()
		return errors.New("the gate's report isn't a unix socket")
	}
	fail := func(state agent.PreviewBrowserState, detail string) error {
		b, _ := json.Marshal(gateReport{State: state, Detail: detail})
		_, _, _ = uc.WriteMsgUnix(b, nil, nil)
		return fmt.Errorf("the box isn't sealed: %s", state)
	}
	if err := noRoute(); err != nil {
		return fail(agent.PreviewBrowserNoNamespaces, "")
	}
	ports, files := make([]int, 0, slots), make([]*os.File, 0, slots)
	for range slots {
		port, f, err := loopbackListener()
		if err != nil {
			return fail(agent.PreviewBrowserNoNamespaces, "")
		}
		ports, files = append(ports, port), append(files, f)
	}
	b, _ := json.Marshal(gateReport{Ports: ports})
	fds := make([]int, len(files))
	for i, f := range files {
		fds[i] = int(f.Fd())
	}
	_, _, err = uc.WriteMsgUnix(b, syscall.UnixRights(fds...), nil)
	for _, f := range files {
		_ = f.Close()
	}
	_ = uc.Close()
	if err != nil {
		return err
	}
	argv := append(append([]string{program}, args...), proxyFlags(ports[0])...)
	return syscall.Exec(program, argv, os.Environ()) //nolint:gosec // the build the box mounts read-only; DevTools' pipes, fds 3 and 4, carry on into Chrome
}

// noRoute checks the box reaches no address but its loopback: connecting anywhere else finds no network.
func noRoute() error {
	for _, addr := range []string{"192.0.2.1:9", "[2001:db8::1]:9"} {
		c, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err == nil {
			_ = c.Close()
			return errors.New("the box has a route")
		}
		if !errors.Is(err, syscall.ENETUNREACH) && !errors.Is(err, syscall.EADDRNOTAVAIL) && !errors.Is(err, syscall.EHOSTUNREACH) && !errors.Is(err, syscall.EAFNOSUPPORT) {
			return err
		}
	}
	return nil
}

// loopbackListener listens on the box's 127.0.0.1 and checks it can be reached there, so a box whose loopback is
// down fails here rather than in Chrome.
func loopbackListener() (int, *os.File, error) {
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return 0, nil, err
	}
	defer l.Close()
	c, err := net.DialTimeout("tcp4", l.Addr().String(), 2*time.Second)
	if err != nil {
		return 0, nil, err
	}
	_ = c.Close()
	_ = l.SetDeadline(time.Now().Add(2 * time.Second))
	a, err := l.Accept()
	if err != nil {
		return 0, nil, err
	}
	_ = a.Close()
	f, err := l.File()
	if err != nil {
		return 0, nil, err
	}
	addr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		_ = f.Close()
		return 0, nil, errors.New("not a TCP listener")
	}
	return addr.Port, f, nil
}
