// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package drivedav

import (
	"cmp"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/httplib"
	"gitea.dev/modules/log"
	"gitea.dev/modules/typesniffer"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"

	"github.com/klauspost/compress/gzhttp"
	"golang.org/x/net/webdav"
)

// downloadCSP matches the Drive tab's downloads: nothing a browser opens from the mount ever runs on Anorak's origin.
const downloadCSP = "sandbox; default-src 'none'"

// Serve answers one WebDAV request on the mount, for an authenticated person. r.URL.Path starts with a.Prefix.
func Serve(w http.ResponseWriter, r *http.Request, a Access) {
	serve(sharedStore(), w, r, a)
}

func serve(s *store, w http.ResponseWriter, r *http.Request, a Access) {
	name, ok := strings.CutPrefix(r.URL.Path, a.Prefix)
	if !ok || name != "" && name[0] != '/' {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	if name == "" { // Gitea's router drops the slash, and x/net would join children to "" without one
		name, r.URL.Path, r.URL.RawPath = "/", a.Prefix+"/", ""
	}
	fs := newFileSystem(r.Context(), s, a, r)
	fs.srcName = strings.TrimSuffix(name, "/")
	switch r.Method {
	case http.MethodPost:
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	case "PROPFIND":
		depth := r.Header.Get("Depth")
		if depth != "0" && depth != "1" {
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?>`+"\n"+`<D:error xmlns:D="DAV:"><D:propfind-finite-depth/></D:error>`)
			return
		}
		if depth == "1" {
			if fi, err := fs.Stat(fs.ctx, name); err == nil && fi.IsDir() {
				if f, err := fs.OpenFile(fs.ctx, name, os.O_RDONLY, 0); err == nil {
					_, err = f.Readdir(0)
					f.Close()
					if errors.Is(err, errTooManyChildren) {
						writeStatus(w, http.StatusInsufficientStorage, "")
						return
					}
				}
			}
		}
	case "COPY", "MOVE":
		u, err := url.Parse(r.Header.Get("Destination"))
		if err != nil || r.Header.Get("Destination") == "" {
			writeStatus(w, http.StatusBadRequest, "")
			return
		}
		dst, ok := strings.CutPrefix(u.Path, a.Prefix)
		if u.Host != "" && u.Host != r.Host || !ok || dst != "" && dst[0] != '/' {
			writeStatus(w, http.StatusBadGateway, "")
			return
		}
		fs.dstName = strings.TrimSuffix(dst, "/")
		fs.copyDepth = -1
		if r.Header.Get("Depth") == "0" {
			fs.copyDepth = 0
		}
	case http.MethodGet, http.MethodHead:
		n, err := fs.resolve(fs.ctx, name)
		if err == nil {
			if e, err := fs.stat(fs.ctx, n); err == nil && e.dir {
				http.Redirect(w, r, n.link, http.StatusSeeOther)
				return
			}
		}
		httplib.ServeSetHeaders(w, httplib.ServeHeaderOptions{
			ContentType: typesniffer.MimeTypeApplicationOctetStream, Filename: path.Base(name), ContentDisposition: httplib.ContentDispositionAttachment,
		})
		h := w.Header()
		h.Set("Cache-Control", "private, no-cache")
		h.Set("Content-Security-Policy", downloadCSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set(gzhttp.HeaderNoCompression, "1") // byte ranges and Content-Length of the file as stored
	case http.MethodPut:
		fs.body = &body{r: r.Body, want: r.ContentLength}
		r.Body = fs.body
	case "LOCK":
		r.Header.Set("Timeout", lockTimeout(r.Header.Get("Timeout")))
	}
	h := &webdav.Handler{
		Prefix:     a.Prefix,
		FileSystem: fs,
		LockSystem: &lockView{l: s.locks, fs: fs},
		Logger: func(r *http.Request, err error) {
			if err != nil {
				log.Debug("drive webdav %s %s: %v", r.Method, r.URL.Path, err)
			}
		},
	}
	h.ServeHTTP(&statusWriter{ResponseWriter: w, fs: fs}, r)
}

// lockTimeout caps a LOCK's Timeout at maxLockDuration, Infinite and none included, so the answer tells the client.
func lockTimeout(header string) string {
	first, _, _ := strings.Cut(header, ",")
	if n, err := strconv.ParseInt(strings.TrimPrefix(strings.TrimSpace(first), "Second-"), 10, 64); err == nil && n > 0 && time.Duration(n)*time.Second <= maxLockDuration {
		return "Second-" + strconv.FormatInt(n, 10)
	}
	return "Second-" + strconv.FormatInt(int64(maxLockDuration/time.Second), 10)
}

// descendantsMatter reports whether a lock below the path must hold the request off: what a DELETE or MOVE takes away,
// or what a COPY or MOVE writes over.
func (fs *FileSystem) descendantsMatter(name string) bool {
	name = strings.TrimSuffix(name, "/")
	switch fs.method {
	case "DELETE":
		return name == fs.srcName
	case "MOVE":
		return name == fs.srcName || name == fs.dstName
	case "COPY":
		return name == fs.dstName
	}
	return false
}

// statusOf is the status an error stands for, 0 when x/net's own one stays, and the text that says it when it isn't
// the status's own: a Drive on a share's, as the web says them. A write the client made conditional answers a refusal
// for a changed or taken file with 412.
func (fs *FileSystem) statusOf(err error) (int, string) {
	if err == nil {
		return 0, ""
	}
	if shareErr, ok := errors.AsType[*anorak_service.ShareError](err); ok {
		return http.StatusServiceUnavailable, shareErr.Error()
	} else if full, ok := errors.AsType[*anorak_service.ShareFullError](err); ok {
		return http.StatusInsufficientStorage, full.Error()
	}
	read := fs.method == http.MethodGet || fs.method == http.MethodHead || fs.method == "PROPFIND"
	cond := conditional(fs.header)
	switch {
	case errors.Is(err, anorak_service.ErrDocShareChanged) && read:
		return http.StatusServiceUnavailable, err.Error()
	case errors.Is(err, anorak_service.ErrDocShareConflict), errors.Is(err, anorak_service.ErrDocShareChanged), errors.Is(err, anorak_service.ErrDocShareNameTaken),
		errors.Is(err, anorak_service.ErrDriveStorageChanged), errors.Is(err, errShareFolderKept):
		return util.Iif(cond, http.StatusPreconditionFailed, http.StatusConflict), err.Error()
	case errors.Is(err, anorak_service.ErrDriveShareCopying):
		return http.StatusForbidden, err.Error()
	case errors.Is(err, anorak_service.ErrDocNoContent):
		return http.StatusNotFound, err.Error()
	case cond && errors.Is(err, anorak_service.ErrDocExists):
		return http.StatusPreconditionFailed, ""
	}
	return statusOf(err), ""
}

// statusOf is the status an error of the mount or the store stands for, 0 when x/net's own one stays.
func statusOf(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errUploadsBusy):
		return http.StatusTooManyRequests
	case errors.Is(err, errBusy):
		return http.StatusServiceUnavailable
	case errors.Is(err, errLockCap):
		return webdav.StatusLocked
	case errors.Is(err, anorak_service.ErrDocQuota), errors.Is(err, errMemoryFull), errors.Is(err, errTooManyChildren):
		return http.StatusInsufficientStorage
	case errors.Is(err, anorak_service.ErrDocTooLarge):
		return http.StatusRequestEntityTooLarge
	case errors.Is(err, docs.ErrType):
		return http.StatusUnsupportedMediaType
	case errors.Is(err, docs.ErrPath), errors.Is(err, errBodyAborted):
		return http.StatusBadRequest
	case errors.Is(err, anorak_service.ErrDocConflict), errors.Is(err, errPrecondition), errors.Is(err, errFolderOverwrite):
		return http.StatusPreconditionFailed
	case errors.Is(err, anorak_service.ErrDocPermission), errors.Is(err, anorak_service.ErrDocRepoArchived), errors.Is(err, errForbidden):
		return http.StatusForbidden
	case errors.Is(err, anorak_service.ErrDocExists), errors.Is(err, anorak_service.ErrDocFolderClash):
		return http.StatusConflict
	case errors.Is(err, errIsFolder):
		return http.StatusMethodNotAllowed
	case errors.Is(err, anorak_service.ErrDocNotExist), errors.Is(err, os.ErrNotExist):
		return http.StatusNotFound
	}
	return 0
}

// writeStatus answers code with text, the status's own when empty.
func writeStatus(w http.ResponseWriter, code int, text string) {
	switch code {
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		w.Header().Set("Retry-After", "10")
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(code)
	_, _ = io.WriteString(w, cmp.Or(text, webdav.StatusText(code)))
}

// statusWriter turns x/net's catch-all error statuses (405 for any failed PUT, 403 for any failed MOVE, 500) into the
// status of what the file system or lock view refused.
type statusWriter struct {
	http.ResponseWriter
	fs      *FileSystem
	wrote   bool
	swallow bool
}

func (w *statusWriter) WriteHeader(code int) {
	if w.wrote {
		return
	}
	w.wrote = true
	if code >= http.StatusBadRequest {
		if mapped, text := w.fs.statusOf(w.fs.err); mapped != 0 && (mapped != code || text != "") {
			w.Header().Del("Content-Disposition")
			writeStatus(w.ResponseWriter, mapped, text)
			w.swallow = true
			return
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.swallow {
		return len(b), nil
	}
	w.wrote = true
	return w.ResponseWriter.Write(b)
}

// ServeParent answers the probes Windows sends to the folders above the mount (OPTIONS, and PROPFIND on "/" and
// "/-/"), with nothing about anyone in them. next is the folder below, "-" or "drive".
func ServeParent(w http.ResponseWriter, r *http.Request, href, next string) {
	w.Header().Set("DAV", "1, 2")
	w.Header().Set("MS-Author-Via", "DAV")
	if r.Method != "PROPFIND" {
		w.Header().Set("Allow", "OPTIONS, PROPFIND")
		w.WriteHeader(http.StatusOK)
		return
	}
	depth := r.Header.Get("Depth")
	if depth != "0" && depth != "1" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	collection := func(href string) string {
		return "<D:response><D:href>" + (&url.URL{Path: href}).EscapedPath() + "</D:href><D:propstat><D:prop>" +
			"<D:resourcetype><D:collection/></D:resourcetype><D:displayname>" + strings.Trim(path.Base(href), "/") +
			"</D:displayname></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>"
	}
	out := `<?xml version="1.0" encoding="UTF-8"?><D:multistatus xmlns:D="DAV:">` + collection(href)
	if depth == "1" {
		out += collection(strings.TrimSuffix(href, "/") + "/" + next + "/")
	}
	out += "</D:multistatus>"
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(out)))
	w.WriteHeader(webdav.StatusMulti)
	_, _ = io.WriteString(w, out)
}
