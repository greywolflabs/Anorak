// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

// Package drivedav serves the Drive over WebDAV (issue 643,
// docs/anorak/design.md "WebDAV mount"): one tree per person with their own Drive and the Drives of their repos, over
// golang.org/x/net/webdav, writing only through the Drive's store.
package drivedav

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"

	"golang.org/x/net/webdav"
)

// MyDrive names the signed-in person's own Drive at the top of the mount; no account name has a space.
const MyDrive = "My Drive"

var (
	// shareReadWhole is the size up to which a GET reads a share file whole before answering, so a file changing on
	// the share meanwhile is read again
	shareReadWhole int64 = 1024 * 1024
	maxChildren          = 10000 // a folder's entries a Depth 1 PROPFIND lists
	rootPageSize         = 100   // repos read per query for the top of the mount
)

var (
	errForbidden       = errors.New("not on the mount: the top, an owner or a Drive's own folder")
	errIsFolder        = errors.New("a folder is there")
	errPrecondition    = errors.New("If-Match or If-None-Match doesn't hold")
	errFolderOverwrite = errors.New("the destination is a folder with files, or a file where a folder goes")
	errMemoryFull      = errors.New("the mount's memory for client files, folders or properties is full")
	errTooManyChildren = errors.New("the folder has too many entries to list here")
	errUploadsBusy     = errors.New("too many uploads at once")
	errBusy            = errors.New("the mount is busy")
	errLockCap         = errors.New("too many locks")
	errBodyAborted     = errors.New("the request body ended early")
	errShareFolderKept = util.NewAlreadyExistErrorf("Some files or folders were added on the share and were kept.")
)

// Access is who the mount serves and what their credential allows, from authenticated state only.
type Access struct {
	Doer       *user_model.User
	Write      bool                                               // the credential may change files
	PublicOnly bool                                               // a public-only token: no private repo
	MyDrive    bool                                               // the person's own Drive shows, while they may have one
	RepoDenied func(context.Context, *repo_model.Repository) bool // the public-only token rule, when PublicOnly
	Prefix     string                                             // the mount's URL path, sub-URL included
}

// node is a place on the mount: the top, an owner, or a path in a Drive ("" its own folder).
type node struct {
	name  string // as x/net named it, without a trailing slash
	key   string // canonical: lowercase, NFC; locks, memory and props key by it
	owner *user_model.User
	drive *anorak_service.Drive
	path  docs.Path
	label string // the last segment as shown
	write bool
	link  string // the Drive tab's page for a folder
}

func (n *node) inDrive() bool { return n.drive != nil && n.path.Name != "" }

func (n *node) child(name string) string { return n.name + "/" + name }

// entry is what is at a node.
type entry struct {
	*node
	doc    *anorak_model.Doc
	junk   *junkFile
	dir    bool
	mod    time.Time
	under  []*anorak_model.Doc // a Drive folder's stored files at any depth
	dirs   []string            // on a Drive on a share, the names of the folders right in it there, empty ones too
	listed bool                // a folder the Drive's share has
}

type repoAccess struct {
	repo  *repo_model.Repository
	write bool
}

// FileSystem is the webdav.FileSystem of one request.
type FileSystem struct {
	ctx           context.Context
	access        Access
	s             *store
	method        string
	header        http.Header
	contentLength int64
	body          *body
	srcName       string
	dstName       string
	copyDepth     int

	owners    map[string]*user_model.User
	repos     map[string]*repoAccess
	listed    []*repo_model.Repository
	entries   map[string]*entry
	children  map[string][]os.FileInfo
	quota     map[string][2]int64
	shares    map[string]bool
	err       error
	listedSet bool
}

func newFileSystem(ctx context.Context, s *store, a Access, r *http.Request) *FileSystem {
	return &FileSystem{
		ctx: ctx, access: a, s: s, method: r.Method, header: r.Header, contentLength: r.ContentLength,
		owners: map[string]*user_model.User{}, repos: map[string]*repoAccess{}, entries: map[string]*entry{},
		children: map[string][]os.FileInfo{}, quota: map[string][2]int64{}, shares: map[string]bool{},
	}
}

// fail keeps err as the request's error, which picks the status of x/net's catch-all ones.
func (fs *FileSystem) fail(err error) error {
	if err != nil {
		fs.err = err
	}
	return err
}

func (fs *FileSystem) writer() anorak_service.DocWriter {
	return anorak_service.DocWriter{Doer: fs.access.Doer}
}

func checkSegment(seg string) error {
	if seg == "" || seg == "." || seg == ".." || strings.ContainsFunc(seg, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '\\' }) {
		return docs.ErrPath
	}
	return nil
}

// resolve finds the place a path names, never cleaning it: an odd segment is docs.ErrPath, and a repo the person
// can't read, or that the token may not reach, is os.ErrNotExist, as git over HTTP answers.
func (fs *FileSystem) resolve(ctx context.Context, name string) (*node, error) {
	name = strings.TrimSuffix(name, "/")
	if name == "" {
		return &node{key: "/", label: "/", link: setting.AppSubURL + "/"}, nil
	}
	if name[0] != '/' {
		return nil, docs.ErrPath
	}
	segs := strings.Split(name[1:], "/")
	for _, seg := range segs {
		if err := checkSegment(seg); err != nil {
			return nil, err
		}
	}
	n := &node{name: name}
	var rest []string
	if strings.EqualFold(segs[0], MyDrive) {
		if !fs.personalDriveOn() {
			return nil, os.ErrNotExist
		}
		d := anorak_service.PersonalDrive(fs.access.Doer)
		n.drive, n.write, n.label = &d, fs.access.Write, MyDrive
		n.key = "/~" + strconv.FormatInt(fs.access.Doer.ID, 10)
		n.link = setting.AppSubURL + "/user/settings/drive"
		rest = segs[1:]
	} else {
		owner, err := fs.owner(ctx, segs[0])
		if err != nil {
			return nil, err
		}
		n.owner, n.label, n.key = owner, owner.Name, "/"+owner.LowerName
		n.link = owner.HomeLink()
		if len(segs) == 1 {
			return n, nil
		}
		ra, err := fs.repo(ctx, owner, segs[1])
		if err != nil {
			return nil, err
		}
		d := anorak_service.RepoDrive(ra.repo)
		n.drive, n.write, n.label = &d, ra.write, ra.repo.Name
		n.key += "/" + ra.repo.LowerName
		n.link = ra.repo.Link() + "/drive"
		rest = segs[2:]
	}
	if len(rest) > 0 {
		p, err := docs.NormalizePath(strings.Join(rest, "/"))
		if err != nil {
			return nil, err
		}
		n.path, n.label = p, p.Name
		n.key += "/" + p.Lower()
		n.link += "/" + util.PathEscapeSegments(p.String())
	}
	return n, nil
}

func (fs *FileSystem) personalDriveOn() bool {
	return fs.access.MyDrive && anorak_service.PersonalDriveOn(fs.access.Doer)
}

func (fs *FileSystem) owner(ctx context.Context, name string) (*user_model.User, error) {
	lower := strings.ToLower(name)
	if u, ok := fs.owners[lower]; ok {
		return u, nil
	}
	u, err := user_model.GetUserByName(ctx, name)
	if user_model.IsErrUserNotExist(err) {
		return nil, os.ErrNotExist
	} else if err != nil {
		return nil, err
	}
	fs.owners[lower] = u
	return u, nil
}

func (fs *FileSystem) repo(ctx context.Context, owner *user_model.User, name string) (*repoAccess, error) {
	key := owner.LowerName + "/" + strings.ToLower(name)
	if ra, ok := fs.repos[key]; ok {
		if ra == nil {
			return nil, os.ErrNotExist
		}
		return ra, nil
	}
	repo, err := repo_model.GetRepositoryByName(ctx, owner.ID, name)
	if repo_model.IsErrRepoNotExist(err) {
		fs.repos[key] = nil
		return nil, os.ErrNotExist
	} else if err != nil {
		return nil, err
	}
	ra, err := fs.repoAccess(ctx, repo)
	if errors.Is(err, os.ErrNotExist) {
		fs.repos[key] = nil
	} else if err == nil {
		fs.repos[key] = ra
	}
	return ra, err
}

// repoAccess is what the person may do with a repo's Drive, os.ErrNotExist when they may not see it.
func (fs *FileSystem) repoAccess(ctx context.Context, repo *repo_model.Repository) (*repoAccess, error) {
	if fs.access.PublicOnly && fs.access.RepoDenied != nil && fs.access.RepoDenied(ctx, repo) {
		return nil, os.ErrNotExist
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, fs.access.Doer)
	if err != nil {
		return nil, err
	}
	if !anorak_service.CanReadDocs(perm) {
		return nil, os.ErrNotExist
	}
	return &repoAccess{repo: repo, write: fs.access.Write && anorak_service.CanWriteDocs(perm, repo)}, nil
}

// listRepos lists the repos the top of the mount shows: the person's own, their collaborations and their org teams'.
func (fs *FileSystem) listRepos(ctx context.Context) ([]*repo_model.Repository, error) {
	if fs.listedSet {
		return fs.listed, nil
	}
	doer := fs.access.Doer
	for page := 1; ; page++ {
		repos, _, err := repo_model.SearchRepository(ctx, repo_model.SearchRepoOptions{
			HideHiddenRepos: true,
			ListOptions:     db.ListOptions{Page: page, PageSize: rootPageSize},
			Actor:           doer, OwnerID: doer.ID, Private: !fs.access.PublicOnly, UnitType: unit.TypeCode,
			OrderBy: db.SearchOrderByID,
		})
		if err != nil {
			return nil, err
		}
		for _, repo := range repos {
			if err := repo.LoadOwner(ctx); err != nil {
				return nil, err
			}
			ra, err := fs.repoAccess(ctx, repo)
			if errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				return nil, err
			}
			fs.listed = append(fs.listed, repo)
			fs.repos[repo.Owner.LowerName+"/"+repo.LowerName] = ra
			fs.owners[repo.Owner.LowerName] = repo.Owner
		}
		if len(repos) < rootPageSize {
			break
		}
	}
	fs.listedSet = true
	return fs.listed, nil
}

// docsUnder lists a Drive folder, reading the share first for a Drive on one: its files at any depth, and its
// folders there, empty ones too.
func (fs *FileSystem) docsUnder(n *node) (*anorak_service.DriveFolderList, error) {
	return anorak_service.ListDriveFolder(fs.ctx, *n.drive, n.path.String())
}

// fillFolder gives a folder entry what a listing found in it.
func fillFolder(e *entry, list *anorak_service.DriveFolderList) {
	e.under, e.listed = list.Docs, list.Listed
	for _, d := range list.Docs {
		e.mod = latest(e.mod, d.UpdatedUnix.AsTime())
	}
	for _, p := range list.Folders {
		e.dirs = append(e.dirs, path.Base(p))
	}
}

// stat finds what is at a node: a stored file, a folder of stored files, or the person's junk file or empty folder.
func (fs *FileSystem) stat(ctx context.Context, n *node) (*entry, error) {
	if e, ok := fs.entries[n.key]; ok {
		return e, nil
	}
	e := &entry{node: n, dir: true}
	switch {
	case n.drive == nil && n.owner == nil:
		e.mod = time.Now()
	case n.drive == nil:
		repos, err := fs.listRepos(ctx)
		if err != nil {
			return nil, err
		}
		found := false
		for _, r := range repos {
			if r.OwnerID == n.owner.ID {
				found = true
				e.mod = latest(e.mod, r.UpdatedUnix.AsTime())
			}
		}
		if !found {
			return nil, os.ErrNotExist
		}
	case !n.inDrive():
		list, err := fs.docsUnder(n)
		if err != nil {
			return nil, err
		}
		fillFolder(e, list)
	default:
		doc, err := anorak_service.GetDriveFile(ctx, *n.drive, n.path.String())
		if err == nil {
			e.doc, e.dir, e.mod = doc, false, doc.UpdatedUnix.AsTime()
			break
		} else if !errors.Is(err, anorak_service.ErrDocNotExist) {
			return nil, err
		}
		list, err := fs.docsUnder(n)
		if err != nil {
			return nil, err
		}
		if len(list.Docs) > 0 || list.Listed {
			fillFolder(e, list)
			break
		}
		var found bool
		err = fs.s.with(fs.access.Doer.ID, func(p *person) error {
			if j := p.junk[n.key]; j != nil {
				e.junk, e.dir, e.mod, found = j, false, j.mod, true
			} else if f := p.folders[n.key]; f != nil {
				e.mod, found = f.mod, true
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, os.ErrNotExist
		}
	}
	fs.entries[n.key] = e
	return e, nil
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (fs *FileSystem) forget(n *node) {
	for k := range fs.entries {
		if under(k, n.key) || under(n.key, k) {
			delete(fs.entries, k)
		}
	}
	clear(fs.children)
}

func (fs *FileSystem) info(e *entry) *fileInfo {
	fi := &fileInfo{name: e.label, mod: e.mod, dir: e.dir}
	switch {
	case e.doc != nil:
		fi.size, fi.etag, fi.ctype = e.doc.Size, docETag(e.doc), e.doc.MediaType
	case e.junk != nil:
		fi.size, fi.etag = int64(len(e.junk.data)), `"m`+strconv.FormatUint(e.junk.seq, 10)+`"`
	}
	return fi
}

// docETag is the doc and its latest revision, and on a share the version the share had last, so a client's If-Match
// catches a change made there.
func docETag(doc *anorak_model.Doc) string {
	etag := strconv.FormatInt(doc.ID, 10) + "-" + strconv.FormatInt(doc.LatestRevisionID, 10)
	if v := anorak_service.ShareVersion(doc); v != "" {
		etag += "-" + v
	}
	return `"` + etag + `"`
}

// readdir lists a folder: the Drives at the top, an owner's repos, or a Drive folder's stored files and folders with the
// person's junk and empty folders there. It caches each child's entry, so x/net's Stat and OpenFile per child read
// nothing more.
func (fs *FileSystem) readdir(ctx context.Context, e *entry) ([]os.FileInfo, error) {
	if list, ok := fs.children[e.key]; ok {
		return list, nil
	}
	var list []os.FileInfo
	add := func(n *node, ce *entry) error {
		if len(list) >= maxChildren {
			return errTooManyChildren
		}
		ce.node = n
		fs.entries[n.key] = ce
		list = append(list, fs.info(ce))
		return nil
	}
	switch {
	case e.drive == nil && e.owner == nil:
		if fs.personalDriveOn() {
			n, err := fs.resolve(ctx, "/"+MyDrive)
			if err != nil {
				return nil, err
			}
			ce, err := fs.stat(ctx, n)
			if err != nil {
				return nil, err
			}
			if err := add(n, ce); err != nil {
				return nil, err
			}
		}
		repos, err := fs.listRepos(ctx)
		if err != nil {
			return nil, err
		}
		seen := map[int64]bool{}
		for _, r := range repos {
			if seen[r.OwnerID] {
				continue
			}
			seen[r.OwnerID] = true
			n, err := fs.resolve(ctx, "/"+r.Owner.Name)
			if err != nil {
				return nil, err
			}
			ce, err := fs.stat(ctx, n)
			if err != nil {
				return nil, err
			}
			if err := add(n, ce); err != nil {
				return nil, err
			}
		}
	case e.drive == nil:
		repos, err := fs.listRepos(ctx)
		if err != nil {
			return nil, err
		}
		for _, r := range repos {
			if r.OwnerID != e.owner.ID {
				continue
			}
			n, err := fs.resolve(ctx, e.child(r.Name))
			if err != nil {
				return nil, err
			}
			ce, err := fs.stat(ctx, n)
			if err != nil {
				return nil, err
			}
			if err := add(n, ce); err != nil {
				return nil, err
			}
		}
	default:
		depth := 0
		if e.path.Name != "" {
			depth = strings.Count(e.path.String(), "/") + 1
		}
		folders := map[string]*entry{}
		stored := map[string]bool{}
		var order []string
		for _, d := range e.under {
			segs := strings.Split(d.Path().String(), "/")[depth:]
			lower := strings.ToLower(segs[0])
			if len(segs) == 1 {
				n, err := fs.resolve(ctx, e.child(segs[0]))
				if err != nil {
					return nil, err
				}
				stored[n.key] = true
				if err := add(n, &entry{doc: d, mod: d.UpdatedUnix.AsTime()}); err != nil {
					return nil, err
				}
				continue
			}
			f := folders[lower]
			if f == nil {
				n, err := fs.resolve(ctx, e.child(segs[0]))
				if err != nil {
					return nil, err
				}
				f = &entry{node: n, dir: true}
				folders[lower], stored[n.key] = f, true
				order = append(order, lower)
			}
			f.under = append(f.under, d)
			f.mod = latest(f.mod, d.UpdatedUnix.AsTime())
		}
		for _, name := range e.dirs { // a share's folders that hold no file the listing has
			if lower := strings.ToLower(name); folders[lower] == nil {
				n, err := fs.resolve(ctx, e.child(name))
				if err != nil {
					return nil, err
				}
				folders[lower], stored[n.key] = &entry{node: n, dir: true, mod: e.mod}, true
				order = append(order, lower)
			}
		}
		for _, lower := range order {
			f := folders[lower]
			if err := add(f.node, f); err != nil {
				return nil, err
			}
		}
		type kept struct {
			key, name string
			ce        *entry
		}
		var mem []kept
		err := fs.s.with(fs.access.Doer.ID, func(p *person) error {
			for k, j := range p.junk {
				if parentKey(k) == e.key {
					mem = append(mem, kept{k, j.name, &entry{junk: j, mod: j.mod}})
				}
			}
			for k, f := range p.folders {
				if parentKey(k) == e.key {
					mem = append(mem, kept{k, f.name, &entry{dir: true, mod: f.mod}})
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		for _, m := range mem {
			if stored[m.key] {
				continue
			}
			n, err := fs.resolve(ctx, e.child(m.name))
			if err != nil {
				continue // a name kept before a rule change
			}
			if err := add(n, m.ce); err != nil {
				return nil, err
			}
		}
	}
	slices.SortFunc(list, func(a, b os.FileInfo) int { return cmp.Compare(strings.ToLower(a.Name()), strings.ToLower(b.Name())) })
	fs.children[e.key] = list
	return list, nil
}

func driveKey(n *node) string {
	scope := n.drive.Scope()
	return strconv.FormatInt(scope.OwnerID, 10) + "/" + strconv.FormatInt(scope.RepoID, 10)
}

// onShare reports whether the node's Drive keeps its files on a share.
func (fs *FileSystem) onShare(n *node) (bool, error) {
	key := driveKey(n)
	if on, ok := fs.shares[key]; ok {
		return on, nil
	}
	on, err := anorak_service.DriveOnShare(fs.ctx, *n.drive)
	if err == nil {
		fs.shares[key] = on
	}
	return on, err
}

// quotaOf is RFC 4331's used and available bytes of the folder's Drive, available -1 when it has no limit. A Drive on
// a share has the share's free space, -1 when it doesn't say, and no used bytes (-1).
func (fs *FileSystem) quotaOf(n *node) ([2]int64, error) {
	scope, key := n.drive.Scope(), driveKey(n)
	if q, ok := fs.quota[key]; ok {
		return q, nil
	}
	if onShare, free, err := anorak_service.DriveShareFree(fs.ctx, *n.drive); err != nil {
		return [2]int64{}, err
	} else if onShare {
		q := [2]int64{-1, free}
		fs.quota[key] = q
		return q, nil
	}
	used, err := anorak_model.SumDocRevisionSizes(fs.ctx, scope, docs.KindDoc)
	if err != nil {
		return [2]int64{}, err
	}
	limits, err := anorak_service.GetDriveLimits(fs.ctx, *n.drive, docs.KindDoc)
	if err != nil {
		return [2]int64{}, err
	}
	avail := limits.Space
	if avail >= 0 {
		avail = max(0, avail-used)
	}
	q := [2]int64{used, avail}
	fs.quota[key] = q
	return q, nil
}

// statParent reports whether the node's folder is there, as x/net expects of a PUT or MKCOL (409 when it isn't).
func (fs *FileSystem) parentExists(ctx context.Context, n *node) error {
	if n.path.Folder == "" {
		return nil
	}
	p, err := fs.resolve(ctx, n.name[:strings.LastIndexByte(n.name, '/')])
	if err != nil {
		return err
	}
	pe, err := fs.stat(ctx, p)
	if err != nil {
		return err
	}
	if !pe.dir {
		return fs.fail(anorak_service.ErrDocFolderClash)
	}
	return nil
}

// Stat implements webdav.FileSystem.
func (fs *FileSystem) Stat(ctx context.Context, name string) (os.FileInfo, error) {
	n, err := fs.resolve(ctx, name)
	if err != nil {
		return nil, fs.failUnlessGone(err)
	}
	e, err := fs.stat(ctx, n)
	if err != nil {
		return nil, fs.failUnlessGone(err)
	}
	return fs.info(e), nil
}

func (fs *FileSystem) failUnlessGone(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return err
	}
	return fs.fail(err)
}

// OpenFile implements webdav.FileSystem.
func (fs *FileSystem) OpenFile(ctx context.Context, name string, flag int, _ os.FileMode) (webdav.File, error) {
	n, err := fs.resolve(ctx, name)
	if err != nil {
		return nil, fs.failUnlessGone(err)
	}
	if flag&os.O_CREATE != 0 {
		return fs.openWrite(ctx, n)
	}
	e, err := fs.stat(ctx, n)
	if err != nil {
		return nil, fs.failUnlessGone(err)
	}
	if fs.method == "COPY" && n.name == fs.srcName {
		return &copySource{fs: fs, e: e}, nil
	}
	f := &readFile{fs: fs, e: e}
	if fs.method == http.MethodGet && e.doc != nil && e.doc.OnShare() {
		if err := f.openShare(); err != nil {
			return nil, fs.fail(err)
		}
	}
	return f, nil
}

func (fs *FileSystem) openWrite(ctx context.Context, n *node) (webdav.File, error) {
	if fs.method == "COPY" && n.name == fs.dstName {
		return &copySink{fs: fs, dst: n}, nil
	}
	if !n.inDrive() {
		return nil, fs.fail(errForbidden)
	}
	e, err := fs.stat(ctx, n)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fs.fail(err)
	}
	if e != nil && e.dir {
		return nil, fs.fail(errIsFolder)
	}
	if err := fs.parentExists(ctx, n); err != nil {
		return nil, err
	}
	if !n.write {
		return nil, fs.fail(anorak_service.ErrDocPermission)
	}
	w := &writeFile{fs: fs, n: n}
	if e != nil {
		w.doc = e.doc
	}
	if w.doc == nil && isJunk(n.path) {
		return &junkWriter{fs: fs, n: n}, nil
	}
	switch fs.method {
	case "LOCK":
		w.createOnly = true
	case "PUT":
		if err := w.preconditions(); err != nil {
			return nil, fs.fail(err)
		}
	}
	return w, nil
}

// Mkdir implements webdav.FileSystem: a new folder is kept in the person's memory until a file is stored in it.
func (fs *FileSystem) Mkdir(ctx context.Context, name string, _ os.FileMode) error {
	n, err := fs.resolve(ctx, name)
	if err != nil {
		return fs.failUnlessGone(err)
	}
	if _, err := fs.stat(ctx, n); err == nil {
		return os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return fs.fail(err)
	}
	if !n.inDrive() {
		return fs.fail(errForbidden)
	}
	if err := fs.parentExists(ctx, n); err != nil {
		return err
	}
	if !n.write {
		return fs.fail(anorak_service.ErrDocPermission)
	}
	fs.forget(n)
	return fs.fail(fs.makeFolder(ctx, n))
}

// makeFolder makes a folder on a Drive on a share there, and keeps any other, or a client's own junk folder, in the
// person's memory until a file is stored in it.
func (fs *FileSystem) makeFolder(ctx context.Context, n *node) error {
	onShare, err := fs.onShare(n)
	if err != nil {
		return err
	} else if onShare && !isJunk(n.path) && !docs.IsJunkFolder(strings.ToLower(n.path.Name)) {
		_, err := anorak_service.MakeDriveFolder(ctx, *n.drive, fs.writer(), n.path.String())
		return err
	}
	return fs.s.with(fs.access.Doer.ID, func(p *person) error { return fs.s.addFolder(p, n.key, n.label) })
}

// RemoveAll implements webdav.FileSystem. The destination of a COPY or MOVE is never removed: x/net removes it before an
// overwrite, which here writes each file as a new revision of the one it replaces.
func (fs *FileSystem) RemoveAll(ctx context.Context, name string) error {
	if (fs.method == "COPY" || fs.method == "MOVE") && strings.TrimSuffix(name, "/") == fs.dstName {
		return nil
	}
	n, err := fs.resolve(ctx, name)
	if err != nil {
		return fs.failUnlessGone(err)
	}
	if !n.inDrive() {
		return fs.fail(errForbidden)
	}
	e, err := fs.stat(ctx, n)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fs.fail(err)
	}
	if !n.write {
		return fs.fail(anorak_service.ErrDocPermission)
	}
	switch {
	case e.doc != nil:
		err = anorak_service.DeleteDoc(ctx, *n.drive, fs.writer(), e.doc.ID)
	case len(e.under) > 0 || e.listed:
		var kept bool
		if _, kept, err = anorak_service.DeleteDriveFolder(ctx, *n.drive, fs.writer(), n.path.String()); err == nil && kept {
			err = errShareFolderKept
		}
	}
	fs.forget(n)
	if err != nil {
		return fs.fail(err)
	}
	if err := fs.s.with(fs.access.Doer.ID, func(p *person) error { fs.s.removeUnder(p, n.key); return nil }); err != nil {
		return fs.fail(err)
	}
	fs.keepParent(ctx, n)
	return nil
}

// keepParent keeps the folder a delete or move emptied as one of the person's empty folders, so it stays listed.
func (fs *FileSystem) keepParent(ctx context.Context, n *node) {
	if n.path.Folder == "" {
		return
	}
	p, err := fs.resolve(ctx, n.name[:strings.LastIndexByte(n.name, '/')])
	if err != nil {
		return
	}
	if list, err := anorak_service.ListDocsUnder(fs.ctx, *p.drive, p.path.Lower()); err != nil || len(list) > 0 {
		return
	}
	fs.forget(p)
	_ = fs.s.with(fs.access.Doer.ID, func(per *person) error { return fs.s.addFolder(per, p.key, p.label) })
}

// Rename implements webdav.FileSystem for MOVE, which runs the whole move here.
func (fs *FileSystem) Rename(ctx context.Context, oldName, newName string) error {
	src, err := fs.resolve(ctx, oldName)
	if err != nil {
		return fs.fail(err)
	}
	dst, err := fs.resolve(ctx, newName)
	if err != nil {
		return fs.fail(err)
	}
	return fs.fail(fs.transfer(ctx, src, dst, true, -1))
}
