// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package driveplace

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"gitea.dev/modules/egress"
	"gitea.dev/modules/egress/policy"

	"github.com/cloudsoda/go-smb2"
)

const (
	maxSessions    = 4
	sessionIdle    = 5 * time.Minute
	connectTimeout = 10 * time.Second
	opTimeout      = 60 * time.Second // also the longest a stream may go without moving a byte
)

// NT statuses the sorting needs beyond the ones go-smb2 turns into os errors.
const (
	statusLogonFailure        = 0xC000006D
	statusAccountRestriction  = 0xC000006E
	statusPasswordExpired     = 0xC0000071
	statusAccountDisabled     = 0xC0000072
	statusAccountLockedOut    = 0xC0000234
	statusPasswordMustChange  = 0xC0000224
	statusBadNetworkName      = 0xC00000CC
	statusDiskFull            = 0xC000007F
	statusQuotaExceeded       = 0xC0000044
	statusPathNotCovered      = 0xC0000257
	statusDirectoryNotEmpty   = 0xC0000101
	statusMediaWriteProtected = 0xC00000A2
	statusFileIsADirectory    = 0xC00000BA
	statusNotADirectory       = 0xC0000103
	statusSharingViolation    = 0xC0000043
	statusNetworkNameDeleted  = 0xC00000C9
	statusUserSessionDeleted  = 0xC0000203
)

// DialFunc dials a TCP connection to a share.
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// SMBConfig is how to reach a Samba share. User may be DOMAIN\user, or empty for a guest login.
type SMBConfig struct {
	Address  SMBAddress
	User     string
	Password string
	Dial     DialFunc // nil dials through the site's outbound policy, [security] ALLOWED_HOST_LIST
}

// SharesDial dials through the site's outbound policy.
func SharesDial() DialFunc {
	return egress.NewSecurityPolicy("anorak-drive-shares").NewDialContext()
}

type smbSession struct {
	conn  net.Conn
	sess  *smb2.Session
	share *smb2.Share
	busy  int
	used  time.Time
}

func (s *smbSession) close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = s.share.WithContext(ctx).Umount()
	_ = s.sess.WithContext(ctx).Logoff()
	_ = s.conn.Close()
}

// smbPlace is a Samba share: up to maxSessions logins used side by side, each closed after sessionIdle unused.
type smbPlace struct {
	cfg      SMBConfig
	login    func(context.Context) (*smbSession, error) // p.dial; tests swap it
	mu       sync.Mutex
	sessions []*smbSession
	dialing  int           // logins under way, counted against maxSessions
	dialDone chan struct{} // closed when a login under way ends
	reaper   *time.Timer
	closed   bool
}

// OpenSMB logs in to a Samba share, so a wrong address or login shows at once.
func OpenSMB(ctx context.Context, cfg SMBConfig) (Place, error) {
	if cfg.Dial == nil {
		cfg.Dial = SharesDial()
	}
	p := &smbPlace{cfg: cfg}
	p.login = p.dial
	s, err := p.acquire(ctx)
	if err != nil {
		return nil, err
	}
	p.release(s, nil)
	return p, nil
}

func (p *smbPlace) dial(ctx context.Context) (*smbSession, error) {
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	conn, err := p.cfg.Dial(ctx, "tcp", p.cfg.Address.DialAddr())
	if err != nil {
		return nil, smbError(err, "connect")
	}
	user, domain := p.cfg.User, ""
	if d, u, ok := strings.Cut(user, `\`); ok {
		domain, user = d, u
	}
	d := &smb2.Dialer{Initiator: &smb2.NTLMInitiator{User: user, Password: p.cfg.Password, Domain: domain}}
	sess, err := d.DialConn(ctx, conn, p.cfg.Address.DialAddr())
	if err != nil {
		_ = conn.Close()
		return nil, smbError(err, "log in")
	}
	share, err := sess.WithContext(ctx).Mount(`\\` + p.cfg.Address.Host + `\` + p.cfg.Address.Share)
	if err != nil {
		_ = sess.WithContext(ctx).Logoff()
		_ = conn.Close()
		return nil, smbError(err, "open the share")
	}
	return &smbSession{conn: conn, sess: sess, share: share}, nil
}

// acquire takes the least busy session, logging in another while there are fewer than maxSessions and all are busy.
func (p *smbPlace) acquire(ctx context.Context) (*smbSession, error) {
	for {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, newError(ErrUnreachable, "the share's connection is closed")
		}
		var best *smbSession
		for _, s := range p.sessions {
			if best == nil || s.busy < best.busy {
				best = s
			}
		}
		full := len(p.sessions)+p.dialing >= maxSessions
		if best != nil && (best.busy == 0 || full) {
			best.busy++
			p.mu.Unlock()
			return best, nil
		}
		if !full {
			p.dialing++
			p.mu.Unlock()
			break
		}
		if p.dialDone == nil { // every slot is a login under way: wait for one
			p.dialDone = make(chan struct{})
		}
		wait := p.dialDone
		p.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, smbError(ctx.Err(), "log in")
		}
	}
	s, err := p.login(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dialing--
	if p.dialDone != nil {
		close(p.dialDone)
		p.dialDone = nil
	}
	if err != nil {
		return nil, err
	}
	if p.closed {
		go s.close()
		return nil, newError(ErrUnreachable, "the share's connection is closed")
	}
	s.busy = 1
	p.sessions = append(p.sessions, s)
	return s, nil
}

// release gives a session back, dropping it when err says its connection broke.
func (p *smbPlace) release(s *smbSession, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s.busy--
	s.used = time.Now()
	if isBroken(err) {
		for i, have := range p.sessions {
			if have == s {
				p.sessions = append(p.sessions[:i], p.sessions[i+1:]...)
				go s.close()
				break
			}
		}
	}
	if p.reaper == nil && len(p.sessions) > 0 && !p.closed {
		p.reaper = time.AfterFunc(sessionIdle, p.reap)
	}
}

// reap closes sessions idle for sessionIdle.
func (p *smbPlace) reap() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reaper = nil
	kept := p.sessions[:0]
	for _, s := range p.sessions {
		if s.busy == 0 && time.Since(s.used) >= sessionIdle {
			go s.close()
		} else {
			kept = append(kept, s)
		}
	}
	p.sessions = kept
	if len(kept) > 0 && !p.closed {
		p.reaper = time.AfterFunc(sessionIdle, p.reap)
	}
}

func (p *smbPlace) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	if p.dialDone != nil { // callers waiting for a slot see closed at once
		close(p.dialDone)
		p.dialDone = nil
	}
	if p.reaper != nil {
		p.reaper.Stop()
	}
	for _, s := range p.sessions {
		go s.close()
	}
	p.sessions = nil
	return nil
}

// do runs fn on a session with the operation deadline. A call that changes nothing runs once more on a new session
// when the connection broke; a call that changes something never does, as the share may have done it.
func (p *smbPlace) do(ctx context.Context, op string, changesNothing bool, fn func(share *smb2.Share) error) error {
	for attempt := 0; ; attempt++ {
		s, err := p.acquire(ctx)
		if err != nil {
			return err
		}
		opCtx, cancel := context.WithTimeout(ctx, opTimeout)
		err = fn(s.share.WithContext(opCtx))
		cancel()
		p.release(s, err)
		if !changesNothing || attempt > 0 || ctx.Err() != nil || !canRetry(err) {
			return smbError(err, op)
		}
	}
}

func smbToken(st *smb2.FileStat) Token {
	t := Token{Size: st.EndOfFile, ModTimeNs: st.LastWriteTime.UnixNano(), ChangeTimeNs: st.ChangeTime.UnixNano()}
	if st.FileId != 0 {
		t.FileID = strconv.FormatUint(st.FileId, 10)
	}
	if st.IsDir() {
		t.Size = 0
	}
	return t
}

func smbEntry(name string, fi fs.FileInfo) Entry {
	e := Entry{Name: name, Size: fi.Size(), ModTime: fi.ModTime()}
	if st, ok := fi.Sys().(*smb2.FileStat); ok {
		e.Token = smbToken(st)
	}
	switch m := fi.Mode(); {
	case m&(fs.ModeSymlink|fs.ModeIrregular) != 0:
		e.Kind = KindLink
	case m.IsDir():
		e.Kind, e.Dir, e.Size = KindDir, true, 0
	case !m.IsRegular():
		e.Kind = KindSpecial
	}
	return e
}

// smbPath is a place path on the share, under the Drive's folder.
func (p *smbPlace) smbPath(name string) (string, error) {
	rp, err := cleanPath(name)
	if err != nil {
		return "", err
	}
	return path.Join(p.cfg.Address.Folder, rp), nil
}

// stat reads a name's entry: a link as a link, anything else through an open handle, which carries its file id.
func stat(share *smb2.Share, sp string) (Entry, error) {
	fi, err := share.Lstat(sp)
	if err != nil {
		return Entry{}, err
	}
	e := smbEntry(path.Base("/"+sp), fi)
	if e.Kind == KindLink || e.Kind == KindSpecial {
		return e, nil
	}
	f, err := share.Open(sp)
	if err != nil {
		return Entry{}, err
	}
	defer f.Close()
	fi, err = f.Stat()
	if err != nil {
		return Entry{}, err
	}
	return smbEntry(e.Name, fi), nil
}

func (p *smbPlace) Stat(ctx context.Context, name string) (e Entry, err error) {
	sp, err := p.smbPath(name)
	if err != nil {
		return Entry{}, err
	}
	err = p.do(ctx, "read", true, func(share *smb2.Share) (err error) {
		e, err = stat(share, sp)
		return err
	})
	return e, err
}

func (p *smbPlace) List(ctx context.Context, dir string) (list []Entry, err error) {
	sp, err := p.smbPath(dir)
	if err != nil {
		return nil, err
	}
	err = p.do(ctx, "list", true, func(share *smb2.Share) error {
		f, err := share.Open(sp)
		if err != nil {
			return err
		}
		defer f.Close()
		infos, err := f.Readdir(-1)
		if err != nil {
			return err
		}
		list = make([]Entry, 0, len(infos))
		for _, fi := range infos {
			list = append(list, smbEntry(fi.Name(), fi))
		}
		return nil
	})
	return list, err
}

// smbFile is an open file on its own session slot, with a deadline that moves on while bytes do.
type smbFile struct {
	p     *smbPlace
	s     *smbSession
	f     *smb2.File
	watch *watchdog
	err   error
	once  sync.Once
}

func (f *smbFile) Read(b []byte) (int, error) {
	f.watch.kick()
	n, err := f.f.Read(b)
	if err != nil && !errors.Is(err, io.EOF) {
		f.err = err
		return n, smbError(err, "read")
	}
	return n, err
}

func (f *smbFile) Seek(offset int64, whence int) (int64, error) {
	f.watch.kick()
	n, err := f.f.Seek(offset, whence)
	return n, smbError(err, "read")
}

func (f *smbFile) Close() error {
	var err error
	f.once.Do(func() {
		err = f.f.Close()
		f.watch.stop()
		f.p.release(f.s, f.err)
	})
	return smbError(err, "read")
}

func (p *smbPlace) Open(ctx context.Context, name string) (File, Entry, error) {
	sp, err := p.smbPath(name)
	if err != nil {
		return nil, Entry{}, err
	}
	for attempt := 0; ; attempt++ {
		s, err := p.acquire(ctx)
		if err != nil {
			return nil, Entry{}, err
		}
		watch := newWatchdog(ctx)
		f, e, err := openFile(s.share.WithContext(watch.ctx), sp)
		if err == nil {
			return &smbFile{p: p, s: s, f: f, watch: watch}, e, nil
		}
		watch.stop()
		p.release(s, err)
		if !canRetry(err) || attempt > 0 || ctx.Err() != nil {
			return nil, Entry{}, smbError(err, "open")
		}
	}
}

func openFile(share *smb2.Share, sp string) (*smb2.File, Entry, error) {
	fi, err := share.Lstat(sp)
	if err != nil {
		return nil, Entry{}, err
	}
	if !fi.Mode().IsRegular() {
		return nil, Entry{}, newError(ErrNotFound, sp+" isn't a file")
	}
	f, err := share.Open(sp)
	if err != nil {
		return nil, Entry{}, err
	}
	if fi, err = f.Stat(); err != nil {
		f.Close()
		return nil, Entry{}, err
	}
	return f, smbEntry(path.Base("/"+sp), fi), nil
}

// Write streams into a temp file and renames it over the target. go-smb2 can only rename with replace, so a
// CreateOnly write first claims the name with an exclusive create and renames over the claim if it is still the
// empty file it made (docs/anorak/design.md "Docs and artifacts").
func (p *smbPlace) Write(ctx context.Context, name string, r io.Reader, limit int64, mode WriteMode, expect *Token) (Entry, error) {
	sp, err := p.smbPath(name)
	if err != nil {
		return Entry{}, err
	}
	if sp == p.cfg.Address.Folder {
		return Entry{}, newError(ErrOther, "a file needs a name")
	}
	if err := needToken(mode, expect); err != nil {
		return Entry{}, err
	}
	s, err := p.acquire(ctx)
	if err != nil {
		return Entry{}, err
	}
	watch := newWatchdog(ctx)
	share := s.share.WithContext(watch.ctx)
	e, err := writeFile(share, watch, sp, r, limit, mode, expect)
	watch.stop()
	p.release(s, err)
	return e, smbError(err, "write")
}

func writeFile(share *smb2.Share, watch *watchdog, sp string, r io.Reader, limit int64, mode WriteMode, expect *Token) (Entry, error) {
	var claim *Entry
	if mode == CreateOnly {
		c, err := createEmpty(share, sp)
		if err != nil {
			return Entry{}, err
		}
		claim = &c
	}
	unclaim := func() {
		if claim != nil {
			if now, err := stat(share, sp); err == nil && now.Token == claim.Token {
				_ = share.Remove(sp)
			}
		}
	}
	tmp := tempName(sp)
	f, err := share.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		unclaim()
		return Entry{}, err
	}
	_, err = io.Copy(writerFunc(func(b []byte) (int, error) {
		watch.kick()
		return f.Write(b)
	}), &limitReader{r: r, limit: limit})
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = checkTarget(share, sp, claim, expect)
	}
	if err == nil {
		err = share.Rename(tmp, sp)
	}
	if err != nil {
		_ = share.Remove(tmp)
		unclaim()
		return Entry{}, err
	}
	return stat(share, sp)
}

// createEmpty makes an empty file under a name nobody has, as a claim on it.
func createEmpty(share *smb2.Share, sp string) (Entry, error) {
	f, err := share.OpenFile(sp, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o666) // read too: Samba refuses Stat on a write-only handle
	if err != nil {
		return Entry{}, err
	}
	fi, err := f.Stat()
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return Entry{}, err
	}
	return smbEntry(path.Base("/"+sp), fi), nil
}

// checkTarget checks, right before the rename, that the target is still the claim, or the expected version.
func checkTarget(share *smb2.Share, sp string, claim *Entry, expect *Token) error {
	now, err := stat(share, sp)
	switch {
	case claim != nil && err != nil:
		return newError(ErrExists, sp+" was taken while the file was written")
	case claim != nil:
		if now.Token != claim.Token {
			return newError(ErrExists, sp+" was taken while the file was written")
		}
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return newError(ErrChanged, sp+" is no longer on the share")
	case err != nil:
		return err
	case now.Dir:
		return newError(ErrExists, sp+" is a folder")
	}
	return checkToken(now.Token, expect, sp)
}

type writerFunc func([]byte) (int, error)

func (w writerFunc) Write(b []byte) (int, error) { return w(b) }

func (p *smbPlace) Rename(ctx context.Context, from, to string, mode WriteMode, expect *Token) error {
	sf, err := p.smbPath(from)
	if err != nil {
		return err
	}
	st, err := p.smbPath(to)
	if err != nil {
		return err
	}
	if sf == p.cfg.Address.Folder || st == p.cfg.Address.Folder {
		return newError(ErrOther, "the top folder can't be renamed")
	}
	if expect == nil {
		return errNoToken
	}
	return p.do(ctx, "rename", false, func(share *smb2.Share) error {
		e, err := stat(share, sf)
		if err != nil {
			return err
		}
		if err := checkToken(e.Token, expect, sf); err != nil {
			return err
		}
		if mode == Replace {
			return share.Rename(sf, st)
		}
		if e.Dir { // a folder can't take a file's claim: refuse a taken name, leaving the instant between check and rename
			if _, err := share.Lstat(st); err == nil {
				return newError(ErrExists, st+" is already on the share")
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return share.Rename(sf, st)
		}
		claim, err := createEmpty(share, st)
		if err != nil {
			return err
		}
		if err = checkTarget(share, st, &claim, nil); err == nil {
			err = share.Rename(sf, st)
		}
		if err != nil {
			if now, e := stat(share, st); e == nil && now.Token == claim.Token {
				_ = share.Remove(st)
			}
		}
		return err
	})
}

func (p *smbPlace) Remove(ctx context.Context, name string, expect *Token) error {
	sp, err := p.smbPath(name)
	if err != nil {
		return err
	}
	if sp == p.cfg.Address.Folder {
		return newError(ErrOther, "the top folder can't be removed")
	}
	if expect == nil {
		return errNoToken
	}
	return p.do(ctx, "remove", false, func(share *smb2.Share) error {
		e, err := stat(share, sp)
		if err != nil {
			return err
		}
		if e.Dir {
			return newError(ErrOther, sp+" is a folder")
		}
		if err := checkToken(e.Token, expect, sp); err != nil {
			return err
		}
		return share.Remove(sp)
	})
}

func (p *smbPlace) Mkdir(ctx context.Context, name string) error {
	sp, err := p.smbPath(name)
	if err != nil {
		return err
	}
	if sp == p.cfg.Address.Folder {
		return newError(ErrExists, "the top folder exists")
	}
	return p.do(ctx, "make a folder", false, func(share *smb2.Share) error { return share.Mkdir(sp, 0o777) })
}

func (p *smbPlace) RemoveDir(ctx context.Context, name string) error {
	sp, err := p.smbPath(name)
	if err != nil {
		return err
	}
	if sp == p.cfg.Address.Folder {
		return newError(ErrOther, "the top folder can't be removed")
	}
	return p.do(ctx, "remove a folder", false, func(share *smb2.Share) error {
		fi, err := share.Lstat(sp)
		if err != nil {
			return err
		}
		if !fi.IsDir() {
			return newError(ErrOther, sp+" isn't a folder")
		}
		return share.Remove(sp)
	})
}

func (p *smbPlace) Free(ctx context.Context) (int64, error) {
	free := int64(-1)
	err := p.do(ctx, "read free space", true, func(share *smb2.Share) error {
		info, err := share.Statfs(p.cfg.Address.Folder)
		if err == nil {
			free = int64(info.AvailableBlockCount() * info.BlockSize())
		} else if isBroken(err) {
			return err
		}
		return nil // a share that won't say has unknown free space
	})
	return free, err
}

// isBroken says the session can't be used again: the connection failed, or a request was abandoned midway.
func isBroken(err error) bool {
	return canRetry(err) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

// canRetry says the connection itself failed, so a call that changes nothing can run once more on a new one.
func canRetry(err error) bool {
	var te *smb2.TransportError
	var oe *net.OpError
	var re *smb2.ResponseError
	switch {
	case err == nil, errors.Is(err, policy.ErrDenied), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return false
	case errors.As(err, &te), errors.As(err, &oe), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.ErrClosedPipe),
		errors.Is(err, net.ErrClosed), errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE):
		return true
	case errors.As(err, &re):
		return re.Code == statusNetworkNameDeleted || re.Code == statusUserSessionDeleted
	}
	return false
}

// smbError sorts a Samba error, saying what Anorak was doing; the detail never holds the password.
func smbError(err error, op string) error {
	var sortedErr *Error
	var re *smb2.ResponseError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &sortedErr):
		return err
	case errors.Is(err, policy.ErrDenied):
		return newError(ErrUnreachable, "this address isn't allowed: add its IP to [security] ALLOWED_HOST_LIST (with :445 under EGRESS_MODE = strict)")
	case errors.As(err, &re):
		switch re.Code {
		case statusLogonFailure, statusAccountRestriction, statusPasswordExpired, statusAccountDisabled, statusAccountLockedOut, statusPasswordMustChange:
			return newError(ErrLoginRefused, "the share refused the login: "+err.Error())
		case statusBadNetworkName:
			return newError(ErrNotFound, "the server has no share by that name")
		case statusPathNotCovered:
			return newError(ErrOther, "the share sends Anorak to another server (DFS), which Anorak doesn't follow: use that server's address")
		case statusDiskFull, statusQuotaExceeded:
			return newError(ErrNoSpace, "the share is full: "+err.Error())
		case statusMediaWriteProtected:
			return newError(ErrNotWritable, "the share is read-only")
		case statusDirectoryNotEmpty:
			return newError(ErrOther, "the folder isn't empty")
		case statusFileIsADirectory, statusNotADirectory, statusSharingViolation:
			return newError(ErrOther, "couldn't "+op+": "+err.Error())
		}
	case errors.Is(err, fs.ErrNotExist):
		return newError(ErrNotFound, "couldn't "+op+": "+err.Error())
	case errors.Is(err, fs.ErrExist):
		return newError(ErrExists, "couldn't "+op+": "+err.Error())
	case errors.Is(err, fs.ErrPermission):
		if op == "log in" || op == "open the share" {
			return newError(ErrLoginRefused, "the share refused the login: "+err.Error())
		}
		if op == "read" || op == "list" || op == "open" {
			return newError(ErrOther, "the share refused to let Anorak "+op+": "+err.Error())
		}
		return newError(ErrNotWritable, "the share refused to let Anorak "+op+": "+err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		return newError(ErrUnreachable, "the share didn't answer in time ("+op+")")
	case isBroken(err):
		return newError(ErrUnreachable, "couldn't "+op+": "+err.Error())
	}
	return newError(ErrOther, "couldn't "+op+": "+err.Error())
}

// watchdog cancels its context once opTimeout passes without a kick.
type watchdog struct {
	ctx    context.Context
	cancel context.CancelFunc
	timer  *time.Timer
}

func newWatchdog(parent context.Context) *watchdog {
	ctx, cancel := context.WithCancelCause(parent)
	w := &watchdog{ctx: ctx, cancel: func() { cancel(nil) }}
	w.timer = time.AfterFunc(opTimeout, func() { cancel(context.DeadlineExceeded) })
	return w
}

func (w *watchdog) kick() { w.timer.Reset(opTimeout) }

func (w *watchdog) stop() {
	w.timer.Stop()
	w.cancel()
}
