// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package acpinstall

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
)

// Limits bound what one agent unpacks to.
type Limits struct {
	Download  int64 // the archive's bytes
	Extracted int64 // its files' bytes, all together
	Files     int   // its entries, folders and links too
}

// DefaultLimits are a host's.
var DefaultLimits = Limits{Download: 512 * 1024 * 1024, Extracted: 2 * 1024 * 1024 * 1024, Files: 50000}

const maxLinkTarget = 4096

// Extract unpacks the downloaded archive into dir, an empty folder: a .tar.gz, .tar.bz2 or .zip, told by its first bytes,
// or a bare program, which becomes dir/<cmd>. It refuses an entry that would land outside dir, a link pointing
// out of it, a hard link or device, and more than lim; files are 0644, or 0755 when executable, folders 0755.
func Extract(archive, dir, cmd string, lim Limits) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	head := make([]byte, 6)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	x := &extractor{root: root, lim: lim}
	switch {
	case bytes.HasPrefix(head, []byte{0x1f, 0x8b}):
		var gz *gzip.Reader
		if gz, err = gzip.NewReader(bufio.NewReader(f)); err == nil {
			err = x.tar(gz)
		}
	case bytes.HasPrefix(head, []byte("BZh")):
		err = x.tar(bzip2.NewReader(bufio.NewReader(f)))
	case bytes.HasPrefix(head, []byte("PK\x03\x04")):
		err = x.zip(f)
	case bytes.HasPrefix(head, []byte{0xfd, '7', 'z', 'X', 'Z', 0}):
		return errors.New("Anorak doesn't unpack .xz archives")
	default:
		var name string
		if name, err = x.entry(cmd); err == nil {
			err = x.file(name, 0o755, f)
		}
	}
	if err != nil {
		return err
	}
	return normalize(root)
}

type extractor struct {
	root    *os.Root
	lim     Limits
	files   int
	written int64
}

func (x *extractor) entry(name string) (string, error) {
	x.files++
	if x.files > x.lim.Files {
		return "", fmt.Errorf("the archive has more than %d entries", x.lim.Files)
	}
	if strings.ContainsRune(name, '\\') || strings.ContainsRune(name, 0) {
		return "", fmt.Errorf("the archive has an entry named %q", name)
	}
	clean := path.Clean(strings.TrimPrefix(name, "./"))
	if path.IsAbs(name) || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("the archive has an entry outside its folder: %q", name)
	}
	return clean, nil
}

func (x *extractor) tar(r io.Reader) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		name, err := x.entry(h.Name)
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = x.dir(name)
		case tar.TypeReg:
			err = x.file(name, fs.FileMode(h.Mode), tr)
		case tar.TypeSymlink:
			err = x.link(name, h.Linkname)
		default:
			err = fmt.Errorf("the archive has %q, which is neither a file, a folder nor a link", h.Name)
		}
		if err != nil {
			return err
		}
	}
}

func (x *extractor) zip(f *os.File) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	zr, err := zip.NewReader(f, st.Size())
	if err != nil {
		return err
	}
	for _, zf := range zr.File {
		name, err := x.entry(zf.Name)
		if err != nil {
			return err
		}
		mode := zf.Mode()
		switch {
		case mode.IsDir():
			err = x.dir(name)
		case mode&fs.ModeSymlink != 0:
			var target []byte
			target, err = readZip(zf, maxLinkTarget)
			if err == nil {
				err = x.link(name, string(target))
			}
		case mode.IsRegular():
			var rc io.ReadCloser
			if rc, err = zf.Open(); err == nil {
				err = x.file(name, mode, rc)
				rc.Close()
			}
		default:
			err = fmt.Errorf("the archive has %q, which is neither a file, a folder nor a link", zf.Name)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func readZip(zf *zip.File, limit int64) ([]byte, error) {
	rc, err := zf.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = fmt.Errorf("the archive's link %q is too long", zf.Name)
	}
	return b, err
}

func (x *extractor) dir(name string) error {
	if name == "." {
		return nil
	}
	return x.root.MkdirAll(name, 0o755)
}

func (x *extractor) parent(name string) error {
	if d := path.Dir(name); d != "." {
		return x.root.MkdirAll(d, 0o755)
	}
	return nil
}

func (x *extractor) file(name string, mode fs.FileMode, r io.Reader) error {
	if name == "." {
		return errors.New("the archive has a file with no name")
	}
	if err := x.parent(name); err != nil {
		return err
	}
	out, err := x.root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm(mode))
	if err != nil {
		return err
	}
	left := x.lim.Extracted - x.written
	n, err := io.Copy(out, io.LimitReader(r, left+1))
	x.written += n
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > left {
		err = fmt.Errorf("the archive unpacks to more than %d bytes", x.lim.Extracted)
	}
	return err
}

func (x *extractor) link(name, target string) error {
	if name == "." || !insideTarget(name, target) {
		return fmt.Errorf("the archive's link %q points outside its folder", name)
	}
	if err := x.parent(name); err != nil {
		return err
	}
	return x.root.Symlink(target, name)
}

// insideTarget reports whether a link at name, a clean relative path, pointing at target stays inside the folder.
func insideTarget(name, target string) bool {
	if target == "" || len(target) > maxLinkTarget || path.IsAbs(target) || strings.ContainsAny(target, "\\\x00") {
		return false
	}
	p := path.Join(path.Dir(name), target)
	return p != ".." && !strings.HasPrefix(p, "../")
}

func perm(mode fs.FileMode) fs.FileMode {
	if mode&0o111 != 0 {
		return 0o755
	}
	return 0o644
}

// normalize sets every folder 0755 and every file 0644 or 0755, whatever the archive and the umask made them, through
// the same root the files were written in.
func normalize(root *os.Root) error {
	return fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return root.Chmod(p, 0o755)
		case d.Type().IsRegular():
			info, err := d.Info()
			if err != nil {
				return err
			}
			return root.Chmod(p, perm(info.Mode()))
		}
		return nil
	})
}
