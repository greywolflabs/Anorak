// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package previewbrowser

import (
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// A box's files (docs/anorak/agents.md, "Files, copied text and new windows"): what the app downloads and what the
// person uploads live in the box's own work folder, the person's, which the host's account may not open. So the
// launcher, outside the box as the person, keeps one end of a socket and opens them for the host, passing each open
// file over it; the box itself never sees the socket. Everything goes with the box's folder.

const (
	downloadsDir = "downloads"
	uploadsDir   = "uploads"
	filesWithin  = 10 * time.Second
	maxFileAsk   = 4 * 1024
)

var guidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// fileAsk is one request on a box's file socket: read a download by Chrome's GUID, create an upload Name in the
// upload folder Dir, or remove a download or an upload folder.
type fileAsk struct {
	Op   string `json:"op"`
	GUID string `json:"guid,omitzero"`
	Dir  string `json:"dir,omitzero"`
	Name string `json:"name,omitzero"`
}

type fileAnswer struct {
	Error string `json:"error,omitzero"`
}

// ErrNoFile is a file the box's launcher wouldn't open.
var ErrNoFile = errors.New("the box has no such file")

// makeFileDirs makes the box's download and upload folders in its work folder, before the box starts.
func makeFileDirs(work string) error {
	for _, d := range []string{downloadsDir, uploadsDir} {
		if err := os.Mkdir(filepath.Join(work, d), 0o700); err != nil {
			return err
		}
	}
	return nil
}

// ServeFiles is the launcher's side: it answers the host's requests on conn for the box whose work folder is work,
// until conn closes. Each name is opened within its folder (os.Root), never through a link, and only a regular file.
func ServeFiles(conn *net.UnixConn, work string) {
	defer conn.Close()
	downloads, err := os.OpenRoot(filepath.Join(work, downloadsDir))
	if err != nil {
		return
	}
	defer downloads.Close()
	uploads, err := os.OpenRoot(filepath.Join(work, uploadsDir))
	if err != nil {
		return
	}
	defer uploads.Close()
	buf := make([]byte, maxFileAsk)
	for {
		n, _, flags, _, err := conn.ReadMsgUnix(buf, nil)
		if err != nil || n == 0 {
			return
		}
		var ask fileAsk
		var f *os.File
		if flags&syscall.MSG_TRUNC != 0 || json.Unmarshal(buf[:n], &ask) != nil {
			err = ErrNoFile
		} else {
			f, err = serveFile(downloads, uploads, &ask)
		}
		var rights []byte
		answer := fileAnswer{}
		if err != nil {
			answer.Error = "refused"
		} else if f != nil {
			rights = syscall.UnixRights(int(f.Fd()))
		}
		b, _ := json.Marshal(answer)
		_, _, err = conn.WriteMsgUnix(b, rights, nil)
		if f != nil {
			_ = f.Close()
		}
		if err != nil {
			return
		}
	}
}

func serveFile(downloads, uploads *os.Root, ask *fileAsk) (*os.File, error) {
	switch {
	case ask.Op == "read" && guidRe.MatchString(ask.GUID):
		f, err := downloads.OpenFile(ask.GUID, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return nil, err
		}
		if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
			_ = f.Close()
			return nil, ErrNoFile
		}
		return f, nil
	case ask.Op == "create" && agent.ValidPictureID(ask.Dir) && agent.ValidFileName(ask.Name):
		if err := uploads.Mkdir(ask.Dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		return uploads.OpenFile(ask.Dir+"/"+ask.Name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	case ask.Op == "remove" && guidRe.MatchString(ask.GUID) && ask.Dir == "":
		return nil, downloads.Remove(ask.GUID)
	case ask.Op == "remove" && agent.ValidPictureID(ask.Dir) && ask.GUID == "":
		return nil, uploads.RemoveAll(ask.Dir)
	}
	return nil, ErrNoFile
}

// BoxFiles is the host's side of a box's file socket: one request at a time.
type BoxFiles struct {
	Work string // the box's work folder, where Chrome sees it too
	mu   sync.Mutex
	conn *net.UnixConn
}

// DownloadDir is where the box's Chrome saves downloads, and UploadPath where an upload is, as Chrome sees them.
func (f *BoxFiles) DownloadDir() string { return filepath.Join(f.Work, downloadsDir) }

func (f *BoxFiles) UploadPath(dir, name string) string {
	return filepath.Join(f.Work, uploadsDir, dir, name)
}

// Read opens a download, by Chrome's GUID, to read.
func (f *BoxFiles) Read(guid string) (*os.File, error) {
	return f.ask(&fileAsk{Op: "read", GUID: guid})
}

// Create makes an upload, name in the folder dir, to write.
func (f *BoxFiles) Create(dir, name string) (*os.File, error) {
	return f.ask(&fileAsk{Op: "create", Dir: dir, Name: name})
}

// RemoveDownload and RemoveUploads remove a download, and an upload folder with its files.
func (f *BoxFiles) RemoveDownload(guid string) error {
	_, err := f.ask(&fileAsk{Op: "remove", GUID: guid})
	return err
}

func (f *BoxFiles) RemoveUploads(dir string) error {
	_, err := f.ask(&fileAsk{Op: "remove", Dir: dir})
	return err
}

// Close ends the socket; the launcher stops answering.
func (f *BoxFiles) Close() { _ = f.conn.Close() }

func (f *BoxFiles) ask(a *fileAsk) (*os.File, error) {
	b, err := json.Marshal(a)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = f.conn.SetDeadline(time.Now().Add(filesWithin))
	if _, _, err := f.conn.WriteMsgUnix(b, nil, nil); err != nil {
		return nil, err
	}
	buf, oob := make([]byte, maxFileAsk), make([]byte, syscall.CmsgSpace(4))
	n, oobn, flags, _, err := f.conn.ReadMsgUnix(buf, oob)
	if err != nil {
		return nil, err
	}
	fds, ferr := receivedFiles(oob[:oobn])
	var file *os.File
	for i, fd := range fds {
		if i == 0 {
			file = os.NewFile(uintptr(fd), "box file")
		} else {
			_ = syscall.Close(fd)
		}
	}
	var answer fileAnswer
	if ferr != nil || flags&(syscall.MSG_TRUNC|syscall.MSG_CTRUNC) != 0 || json.Unmarshal(buf[:n], &answer) != nil || answer.Error != "" ||
		(a.Op == "remove") != (file == nil) {
		if file != nil {
			_ = file.Close()
		}
		return nil, ErrNoFile
	}
	return file, nil
}
