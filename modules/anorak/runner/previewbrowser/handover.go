// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package previewbrowser

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"gitea.dev/modules/json"
)

// The handover carries a box's way out from the launcher, which runs as the person, to the host, which may be another
// account (docs/anorak/agents.md, "The box"): sudo closes every other file a program is given, so the launcher dials
// a socket the host made for this one box and sends its token, then the box's listening sockets, its ends of
// DevTools' pipes and the host's end of the box's file socket (files.go), once. The box itself never sees the socket.

// Hello is the launcher's one message on the handover socket, beside its files.
type Hello struct {
	Token string `json:"token"`
	Ports []int  `json:"ports"` // the box's listeners', in the order of the files after DevTools' two
	Work  string `json:"work"`  // the box's work folder, where its Chrome sees it too; its file socket comes last
}

const (
	handoverWithin = 30 * time.Second // Chrome's first start in a new box, on a slow host
	maxHelloBytes  = 4 * 1024
	maxHandover    = 2 + 64 + 1 // DevTools' pipes, a listener per picture at most, the file socket
)

// Handover is a socket waiting for one box's launcher.
type Handover struct {
	Path  string
	Token string
	uid   int
	dir   string
	l     *net.UnixListener
}

// Delivery is what the launcher handed over: DevTools' pipes, the box's listeners and its files, each checked.
type Delivery struct {
	FromChrome, ToChrome *os.File
	Listeners            []net.Listener
	Ports                []int
	Files                *BoxFiles
}

// Close closes everything delivered.
func (d *Delivery) Close() {
	_ = d.FromChrome.Close()
	_ = d.ToChrome.Close()
	for _, l := range d.Listeners {
		_ = l.Close()
	}
	if d.Files != nil {
		d.Files.Close()
	}
}

// NewHandover makes a socket only uid may hand a box over on, in a folder of its own under parent that others can
// pass through but not list.
func NewHandover(parent string, uid int) (*Handover, error) {
	var b [32]byte
	_, _ = rand.Read(b[:])
	dir, err := os.MkdirTemp(parent, "anorak-preview-")
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o711); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	path := filepath.Join(dir, hex.EncodeToString(b[:8])+".sock")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err == nil {
		err = os.Chmod(path, 0o666) // the person's account connects; the token and its UID say it's them
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	l.SetUnlinkOnClose(true)
	return &Handover{Path: path, Token: hex.EncodeToString(b[:]), uid: uid, dir: dir, l: l}, nil
}

// Close stops waiting and removes the socket and its folder.
func (h *Handover) Close() {
	_ = h.l.Close()
	_ = os.RemoveAll(h.dir)
}

// Take waits for the launcher, takes what it hands over and checks every part of it, then closes the socket. A
// connection from another account, a wrong token, or anything but two pipes and slots listening TCP sockets on
// 127.0.0.1 is refused and everything it sent closed.
func (h *Handover) Take(slots int) (*Delivery, error) {
	defer h.Close()
	_ = h.l.SetDeadline(time.Now().Add(handoverWithin))
	for {
		conn, err := h.l.AcceptUnix()
		if err != nil {
			return nil, err
		}
		d, err := h.take(conn, slots)
		_ = conn.Close()
		if err == nil {
			return d, nil
		}
		if !errors.Is(err, errNotTheirs) {
			return nil, err
		}
	}
}

var errNotTheirs = errors.New("not the box's launcher")

func (h *Handover) take(conn *net.UnixConn, slots int) (*Delivery, error) {
	if uid, err := peerUID(conn); err != nil || uid != h.uid {
		return nil, errNotTheirs // someone else's connection: wait on for the launcher's
	}
	_ = conn.SetDeadline(time.Now().Add(handoverWithin))
	buf := make([]byte, maxHelloBytes)
	oob := make([]byte, syscall.CmsgSpace(maxHandover*4))
	n, oobn, flags, _, err := conn.ReadMsgUnix(buf, oob)
	if err != nil {
		return nil, err
	}
	fds, ferr := receivedFiles(oob[:oobn])
	files := make([]*os.File, len(fds))
	for i, fd := range fds {
		if i < 2 {
			_ = syscall.SetNonblock(fd, true) // so the DevTools pipes take deadlines
		}
		files[i] = os.NewFile(uintptr(fd), "handover")
	}
	closeAll := func() {
		for _, f := range files {
			_ = f.Close()
		}
	}
	var hello Hello
	switch {
	case ferr != nil || flags&(syscall.MSG_TRUNC|syscall.MSG_CTRUNC) != 0:
		closeAll()
		return nil, errors.New("the handover was cut short")
	case json.Unmarshal(buf[:n], &hello) != nil || subtle.ConstantTimeCompare([]byte(hello.Token), []byte(h.Token)) != 1:
		closeAll()
		return nil, errors.New("the handover's token is wrong")
	case len(files) != 2+slots+1 || len(hello.Ports) != slots:
		closeAll()
		return nil, fmt.Errorf("the handover has %d files and %d ports for %d pictures", len(files), len(hello.Ports), slots)
	case !filepath.IsAbs(hello.Work) || filepath.Clean(hello.Work) != hello.Work || hello.Work == "/":
		closeAll()
		return nil, errors.New("the handover's work folder isn't one")
	}
	fileSock := files[len(files)-1]
	files = files[:len(files)-1]
	fc, err := net.FileConn(fileSock)
	_ = fileSock.Close()
	uc, isUnix := fc.(*net.UnixConn)
	if err != nil || !isUnix {
		if fc != nil {
			_ = fc.Close()
		}
		closeAll()
		return nil, errors.New("the handover's file socket isn't a unix socket")
	}
	d := &Delivery{FromChrome: files[0], ToChrome: files[1], Ports: hello.Ports, Files: &BoxFiles{Work: hello.Work, conn: uc}}
	for i, f := range files[2:] {
		l, err := checkListener(f, hello.Ports[i])
		_ = f.Close()
		if err != nil {
			for _, f := range files[i+3:] {
				_ = f.Close()
			}
			d.Close()
			return nil, err
		}
		d.Listeners = append(d.Listeners, l)
	}
	if !isPipe(d.FromChrome) || !isPipe(d.ToChrome) {
		d.Close()
		return nil, errors.New("the handover's DevTools ends aren't pipes")
	}
	return d, nil
}

func receivedFiles(oob []byte) ([]int, error) {
	msgs, err := syscall.ParseSocketControlMessage(oob)
	if err != nil {
		return nil, err
	}
	var fds []int
	for i := range msgs {
		got, err := syscall.ParseUnixRights(&msgs[i])
		if err != nil {
			for _, fd := range got {
				_ = syscall.Close(fd)
			}
			continue
		}
		fds = append(fds, got...)
	}
	return fds, nil
}

// checkListener takes f only as a listening TCP socket on 127.0.0.1 at port.
func checkListener(f *os.File, port int) (net.Listener, error) {
	l, err := net.FileListener(f)
	if err != nil {
		return nil, errors.New("a handed-over file isn't a listening socket")
	}
	addr, ok := l.Addr().(*net.TCPAddr)
	if !ok || !addr.IP.Equal(net.IPv4(127, 0, 0, 1)) || addr.Port != port {
		_ = l.Close()
		return nil, errors.New("a handed-over socket doesn't listen on the box's 127.0.0.1")
	}
	return l, nil
}

func isPipe(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeNamedPipe != 0
}

// Hand dials the host's handover socket and hands it the box's way out: the launcher's side of Take.
func Hand(path, token, work string, ports []int, fromChrome, toChrome *os.File, listeners []*os.File, files *os.File) error {
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return err
	}
	defer conn.Close()
	b, err := json.Marshal(Hello{Token: token, Ports: ports, Work: work})
	if err != nil {
		return err
	}
	fds := []int{int(fromChrome.Fd()), int(toChrome.Fd())}
	for _, f := range listeners {
		fds = append(fds, int(f.Fd()))
	}
	fds = append(fds, int(files.Fd()))
	_, _, err = conn.WriteMsgUnix(b, syscall.UnixRights(fds...), nil)
	return err
}
