// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package drivedav

import (
	"bytes"
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/typesniffer"
	anorak_service "gitea.dev/services/anorak"

	"golang.org/x/net/webdav"
)

// fileInfo carries what PROPFIND shows without reading a file: its type and its revision's ETag.
type fileInfo struct {
	name  string
	size  int64
	mod   time.Time
	dir   bool
	etag  string
	ctype string
}

func (fi *fileInfo) Name() string       { return fi.name }
func (fi *fileInfo) Size() int64        { return fi.size }
func (fi *fileInfo) ModTime() time.Time { return fi.mod }
func (fi *fileInfo) IsDir() bool        { return fi.dir }
func (fi *fileInfo) Sys() any           { return nil }

func (fi *fileInfo) Mode() os.FileMode {
	if fi.dir {
		return os.ModeDir | 0o755
	}
	return 0o644
}

// ETag is the doc and its latest revision: an identity, so content that comes back to an earlier value still changes it.
func (fi *fileInfo) ETag(context.Context) (string, error) {
	if fi.etag == "" {
		return "", webdav.ErrNotImplemented
	}
	return fi.etag, nil
}

func (fi *fileInfo) ContentType(context.Context) (string, error) {
	return cmp.Or(fi.ctype, typesniffer.MimeTypeApplicationOctetStream), nil
}

func isJunkName(name string) bool { return docs.IsJunkName(name) }

// isJunk reports whether a client writes the file for itself: it lives in the person's memory, never in the Drive.
func isJunk(p docs.Path) bool {
	if isJunkName(p.Name) {
		return true
	}
	for seg := range strings.SplitSeq(strings.ToLower(p.Folder), "/") {
		if docs.IsJunkFolder(seg) {
			return true
		}
	}
	return false
}

var (
	quotaUsed      = xml.Name{Space: "DAV:", Local: "quota-used-bytes"}
	quotaAvailable = xml.Name{Space: "DAV:", Local: "quota-available-bytes"}
)

// readFile is a stored file, a junk file or a folder opened for reading, PROPFIND or PROPPATCH. A stored file's blob is
// opened on the first Read or Seek.
type readFile struct {
	fs  *FileSystem
	e   *entry
	obj storage.Object
	rd  io.ReadSeeker
}

func (f *readFile) open() (io.ReadSeeker, error) {
	switch {
	case f.rd != nil:
		return f.rd, nil
	case f.e.dir:
		return nil, errIsFolder
	case f.e.junk != nil:
		f.rd = bytes.NewReader(f.e.junk.data)
	default:
		_, obj, err := anorak_service.OpenDocRevision(f.fs.ctx, f.e.doc, f.e.doc.LatestRevisionID)
		if err != nil {
			return nil, err
		}
		f.obj, f.rd = obj, obj
	}
	return f.rd, nil
}

// openShare opens a share file for a GET before x/net reads its entry, so what the answer says (ETag, size, time) is
// the version sent: up to shareReadWhole read whole as one version, the entry becoming that version's doc; a larger
// one streams, refused when the share has another version than the entry's.
func (f *readFile) openShare() error {
	ctx, doc := f.fs.ctx, f.e.doc
	if doc.Size <= shareReadWhole {
		now, b, ok, err := anorak_service.ReadDocLatest(ctx, doc, shareReadWhole)
		if err != nil {
			return err
		} else if ok {
			e := *f.e
			e.doc, e.mod = now, now.UpdatedUnix.AsTime()
			f.e, f.rd = &e, bytes.NewReader(b)
			return nil
		}
	}
	rev, obj, err := anorak_service.OpenDocRevision(ctx, doc, doc.LatestRevisionID)
	if err != nil {
		return err
	} else if !anorak_service.IsRevisionContent(obj, rev) {
		_ = obj.Close()
		return anorak_service.ErrDocShareChanged
	}
	f.obj, f.rd = obj, obj
	return nil
}

func (f *readFile) Read(p []byte) (int, error) {
	rd, err := f.open()
	if err != nil {
		return 0, err
	}
	return rd.Read(p)
}

func (f *readFile) Seek(offset int64, whence int) (int64, error) {
	rd, err := f.open()
	if err != nil {
		return 0, err
	}
	return rd.Seek(offset, whence)
}

func (f *readFile) Readdir(int) ([]os.FileInfo, error) {
	if !f.e.dir {
		return nil, errIsFolder
	}
	list, err := f.fs.readdir(f.fs.ctx, f.e)
	return list, f.fs.failUnlessGone(err)
}

func (f *readFile) Stat() (os.FileInfo, error) { return f.fs.info(f.e), nil }
func (f *readFile) Write([]byte) (int, error)  { return 0, os.ErrPermission }
func (f *readFile) Close() error {
	if f.obj != nil {
		return f.obj.Close()
	}
	return nil
}

// DeadProps are what this person set on the path, plus RFC 4331's quota on a Drive's folders.
func (f *readFile) DeadProps() (map[xml.Name]webdav.Property, error) {
	props := map[xml.Name]webdav.Property{}
	if err := f.fs.s.with(f.fs.access.Doer.ID, func(p *person) error {
		if ps := p.props[f.e.key]; ps != nil {
			maps.Copy(props, ps.props)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if f.e.dir && f.e.drive != nil {
		q, err := f.fs.quotaOf(f.e.node)
		if err != nil {
			return nil, err
		}
		if q[0] >= 0 {
			props[quotaUsed] = webdav.Property{XMLName: quotaUsed, InnerXML: []byte(strconv.FormatInt(q[0], 10))}
		}
		if q[1] >= 0 {
			props[quotaAvailable] = webdav.Property{XMLName: quotaAvailable, InnerXML: []byte(strconv.FormatInt(q[1], 10))}
		}
	}
	return props, nil
}

// Patch sets or removes this person's props on the path, all or none; they last as long as the person's memory.
func (f *readFile) Patch(patches []webdav.Proppatch) ([]webdav.Propstat, error) {
	var names, protected []webdav.Property
	for _, patch := range patches {
		for _, prop := range patch.Props {
			names = append(names, webdav.Property{XMLName: prop.XMLName})
			if prop.XMLName == quotaUsed || prop.XMLName == quotaAvailable {
				protected = append(protected, webdav.Property{XMLName: prop.XMLName})
			}
		}
	}
	if len(protected) > 0 {
		return []webdav.Propstat{{Status: http.StatusForbidden, Props: protected, XMLError: `<D:cannot-modify-protected-property xmlns:D="DAV:"/>`}}, nil
	}
	err := f.fs.s.with(f.fs.access.Doer.ID, func(p *person) error {
		props := map[xml.Name]webdav.Property{}
		if ps := p.props[f.e.key]; ps != nil {
			maps.Copy(props, ps.props)
		}
		for _, patch := range patches {
			for _, prop := range patch.Props {
				if patch.Remove {
					delete(props, prop.XMLName)
				} else {
					props[prop.XMLName] = prop
				}
			}
		}
		return f.fs.s.setProps(p, f.e.key, props)
	})
	if errors.Is(err, errMemoryFull) {
		return []webdav.Propstat{{Status: webdav.StatusInsufficientStorage, Props: names}}, nil
	} else if err != nil {
		return nil, err
	}
	return []webdav.Propstat{{Status: http.StatusOK, Props: names}}, nil
}

// writeFile writes a stored file: a PUT's body through ReadFrom, which x/net's io.Copy calls, straight into PutDoc; or a
// LOCK's empty placeholder on Close.
type writeFile struct {
	fs         *FileSystem
	n          *node
	doc        *anorak_model.Doc // the file there when it was opened
	createOnly bool
	base       int64
	expectSeen bool
	result     *anorak_model.Doc
	done       bool
}

func etagListed(list, etag string) bool {
	for part := range strings.SplitSeq(list, ",") {
		if strings.TrimPrefix(strings.TrimSpace(part), "W/") == etag {
			return true
		}
	}
	return false
}

// preconditions applies If-Match and If-None-Match, which x/net leaves to the file system: they bind the write to the
// revision they saw, so the store refuses it if anything wrote in between. On a Drive on a share, where other
// computers write, a write without them is bound to what the mount found at open, and not to a version found on the
// share that nobody opened yet.
func (w *writeFile) preconditions() error {
	cur := ""
	if w.doc != nil {
		cur = docETag(w.doc)
	}
	if !conditional(w.fs.header) {
		onShare, err := w.fs.onShare(w.n)
		if err != nil || !onShare {
			return err
		}
		if w.doc == nil {
			w.createOnly = true
		} else {
			w.base, w.expectSeen = w.doc.LatestRevisionID, true
		}
		return nil
	}
	if inm := strings.TrimSpace(w.fs.header.Get("If-None-Match")); inm == "*" {
		if w.doc != nil {
			return errPrecondition
		}
		w.createOnly = true
	} else if inm != "" && cur != "" && etagListed(inm, cur) {
		return errPrecondition
	}
	if im := strings.TrimSpace(w.fs.header.Get("If-Match")); im != "" {
		if w.doc == nil || im != "*" && !etagListed(im, cur) {
			return errPrecondition
		}
		w.base = w.doc.LatestRevisionID
	}
	return nil
}

// conditional reports whether the request names the version it writes over (If-Match or If-None-Match).
func conditional(h http.Header) bool {
	return strings.TrimSpace(h.Get("If-Match")) != "" || strings.TrimSpace(h.Get("If-None-Match")) != ""
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func (w *writeFile) ReadFrom(r io.Reader) (int64, error) {
	if w.fs.method != "PUT" {
		return 0, errors.ErrUnsupported
	}
	release, err := w.fs.s.acquireUpload(w.fs.access.Doer.ID)
	if err != nil {
		return 0, w.fs.fail(err)
	}
	defer release()
	cr := &countingReader{r: r}
	err = w.put(cr, w.fs.contentLength)
	return cr.n, err
}

func (w *writeFile) put(r io.Reader, size int64) error {
	w.done = true
	opts := anorak_service.PutDocOptions{Path: w.n.path.String(), Content: r, Size: size, CreateOnly: w.createOnly, BaseRevisionID: w.base, ExpectSeen: w.expectSeen}
	if w.doc != nil {
		if err := w.fs.s.with(w.fs.access.Doer.ID, func(p *person) error {
			if ph := p.placeholders[w.doc.ID]; ph != nil {
				opts.DropPlaceholder = ph.revisionID
			}
			return nil
		}); err != nil {
			return w.fs.fail(err)
		}
	}
	doc, rev, err := anorak_service.PutDoc(w.fs.ctx, *w.n.drive, w.fs.writer(), opts)
	if err != nil {
		return w.fs.fail(err)
	}
	w.result = doc
	w.fs.stored(w.n, doc, rev)
	return nil
}

// stored notes a file the mount wrote: the empty first revision of a new file is a placeholder the person's next write
// may drop, and folders the person kept empty above it are stored folders now.
func (fs *FileSystem) stored(n *node, doc *anorak_model.Doc, rev *anorak_model.DocRevision) {
	fs.forget(n)
	_ = fs.s.with(fs.access.Doer.ID, func(p *person) error {
		if rev.Number == 1 && rev.Size == 0 {
			fs.s.notePlaceholder(p, doc.ID, rev.ID)
		} else {
			delete(p.placeholders, doc.ID)
		}
		fs.s.dropFoldersAbove(p, n.key)
		return nil
	})
}

func (w *writeFile) Write([]byte) (int, error)          { return 0, errors.ErrUnsupported }
func (w *writeFile) Read([]byte) (int, error)           { return 0, os.ErrPermission }
func (w *writeFile) Seek(int64, int) (int64, error)     { return 0, os.ErrPermission }
func (w *writeFile) Readdir(int) ([]os.FileInfo, error) { return nil, errIsFolder }

func (w *writeFile) Stat() (os.FileInfo, error) {
	if w.result != nil {
		return &fileInfo{name: w.n.label, size: w.result.Size, mod: w.result.UpdatedUnix.AsTime(), etag: docETag(w.result), ctype: w.result.MediaType}, nil
	}
	return &fileInfo{name: w.n.label}, nil
}

func (w *writeFile) Close() error {
	if w.fs.method == "LOCK" && !w.done {
		return w.put(http.NoBody, 0)
	}
	return nil
}

// junkWriter keeps a client junk file in the person's memory, once its whole body arrived.
type junkWriter struct {
	fs     *FileSystem
	n      *node
	buf    bytes.Buffer
	failed bool
}

func (j *junkWriter) Write(p []byte) (int, error) {
	if j.buf.Len()+len(p) > maxJunkFileSize {
		j.failed = true
		return 0, j.fs.fail(errMemoryFull)
	}
	return j.buf.Write(p)
}

func (j *junkWriter) Close() error {
	if j.failed || j.fs.method == "PUT" && !j.fs.body.clean() {
		return nil
	}
	j.fs.forget(j.n)
	return j.fs.fail(j.fs.s.with(j.fs.access.Doer.ID, func(p *person) error {
		return j.fs.s.putJunk(p, j.n.key, j.n.label, bytes.Clone(j.buf.Bytes()))
	}))
}

func (j *junkWriter) Read([]byte) (int, error)           { return 0, os.ErrPermission }
func (j *junkWriter) Seek(int64, int) (int64, error)     { return 0, os.ErrPermission }
func (j *junkWriter) Readdir(int) ([]os.FileInfo, error) { return nil, errIsFolder }
func (j *junkWriter) Stat() (os.FileInfo, error) {
	return &fileInfo{name: j.n.label, size: int64(j.buf.Len()), mod: time.Now()}, nil
}

// copySource stands for a COPY's source, a plain empty file to x/net, so it never recurses: copySink runs the copy.
type copySource struct {
	fs *FileSystem
	e  *entry
}

func (c *copySource) Read([]byte) (int, error)           { return 0, io.EOF }
func (c *copySource) Seek(int64, int) (int64, error)     { return 0, nil }
func (c *copySource) Readdir(int) ([]os.FileInfo, error) { return nil, nil }
func (c *copySource) Stat() (os.FileInfo, error)         { return &fileInfo{name: c.e.label}, nil }
func (c *copySource) Write([]byte) (int, error)          { return 0, os.ErrPermission }
func (c *copySource) Close() error                       { return nil }

// copySink is a COPY's destination; its Close runs the whole copy.
type copySink struct {
	fs  *FileSystem
	dst *node
}

func (c *copySink) Write(p []byte) (int, error)        { return len(p), nil }
func (c *copySink) Read([]byte) (int, error)           { return 0, io.EOF }
func (c *copySink) Seek(int64, int) (int64, error)     { return 0, nil }
func (c *copySink) Readdir(int) ([]os.FileInfo, error) { return nil, nil }
func (c *copySink) Stat() (os.FileInfo, error)         { return &fileInfo{name: c.dst.label}, nil }

func (c *copySink) Close() error {
	src, err := c.fs.resolve(c.fs.ctx, c.fs.srcName)
	if err != nil {
		return c.fs.fail(err)
	}
	return c.fs.fail(c.fs.transfer(c.fs.ctx, src, c.dst, false, c.fs.copyDepth))
}

// body is a PUT's request body: anything but a clean end, after exactly Content-Length bytes when that is known, is
// errBodyAborted, which the store never takes for the end of a short file, so a dropped upload commits nothing.
type body struct {
	r    io.ReadCloser
	want int64
	n    int64
	eof  bool
}

func (b *body) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.n += int64(n)
	switch {
	case err == io.EOF && b.want >= 0 && b.n != b.want:
		return n, errBodyAborted
	case err == io.EOF:
		b.eof = true
		return n, io.EOF
	case err != nil:
		return n, fmt.Errorf("%w: %v", errBodyAborted, err) // %v: never the cause itself, which may be io.ErrUnexpectedEOF
	}
	return n, nil
}

func (b *body) Close() error { return b.r.Close() }

func (b *body) clean() bool { return b == nil || b.eof }
