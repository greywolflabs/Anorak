// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package source

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gitea.dev/modules/charset"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/util"
)

// A git repository is an indexed kind: a shallow, blobless clone with no checkout, whose text files under a folder are
// read as blobs from the tree, so symlinks, submodules and paths outside the folder never appear. Git runs through
// the server's git proxy, as migrations do.

const (
	KindGit = "git"

	LoginToken = "token" // a git source's token, sent as HTTP Basic to the clone URL only

	MaxBranchLen = 255

	gitBatch       = 50 // blobs fetched and read at once
	gitTokenUser   = "x-access-token"
	gitLFSMaxSize  = 1024
	gitTokenMaxLen = 4096
)

// Reasons a git page has no text, as text.Reason* for pages.
const (
	ReasonLFS   = "lfs"   // an LFS pointer: the file itself is stored elsewhere
	ReasonLarge = "large" // larger than MaxBody
)

var (
	GitMaxDisk   int64 = 200 * 1024 * 1024 // a clone on disk; tests lower it
	GitTimeLimit       = 10 * time.Minute  // a whole run: listing, clone and reads; tests shorten it

	gitDiskEvery = 500 * time.Millisecond
	traceGit     = func(cmdLine string, env []string) {} // tests record the commands here

	errGitDisk = errors.New("the clone grew past its disk limit")
	errGitTime = errors.New("the clone ran out of time")

	gitTextTypes = map[string]string{
		".md": "text/markdown", ".markdown": "text/markdown", ".txt": "text/plain", ".rst": "text/plain",
		".adoc": "text/plain", ".asciidoc": "text/plain", ".html": "text/html", ".htm": "text/html",
	}
	lfsPointer = []byte("version https://git-lfs.github.com/spec/v1")
)

// StoppedError ends a crawl early on a limit: the pages yielded are kept and nothing is removed.
type StoppedError struct{ Msg string }

func (e *StoppedError) Error() string { return e.Msg }

// Git reads the text files of one branch and folder of a repository.
type Git struct {
	address *url.URL
	branch  string
	folder  string
	token   string
	tempDir string
}

// NewGit builds the adapter; tempDir holds its clones while it runs.
func NewGit(address, branch, folder string, login *Login, tempDir string) (*Git, error) {
	u, err := ParseGitAddress(address)
	if err != nil {
		return nil, err
	}
	if branch, err = CheckBranch(branch); err != nil {
		return nil, err
	}
	if folder, err = CleanFolder(folder); err != nil {
		return nil, err
	}
	g := &Git{address: u, branch: branch, folder: folder, tempDir: tempDir}
	if login != nil {
		if login.Kind != LoginToken {
			return nil, errors.New("a git repository takes a token")
		}
		if err := login.Check(); err != nil {
			return nil, err
		}
		g.token = login.Value
	}
	return g, nil
}

// ParseGitAddress checks a clone URL: https or http with a host, no login, query or fragment. ssh, git and file
// addresses are refused.
func ParseGitAddress(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if u, err := url.Parse(raw); (err == nil && u.Scheme != "http" && u.Scheme != "https") || strings.HasPrefix(raw, "git@") {
		return nil, errors.New("the clone address starts with https:// or http://; ssh, git and file addresses aren't fetched")
	}
	u, err := ParseAddress(raw)
	if err != nil {
		return nil, err
	}
	if u.RawQuery != "" || strings.Contains(raw, "#") {
		return nil, errors.New("give the clone address without ? or #")
	}
	return u, nil
}

// CheckBranch checks a branch name as git would take it; empty is the default branch.
func CheckBranch(b string) (string, error) {
	b = strings.TrimSpace(b)
	if b == "" {
		return "", nil
	}
	bad := len(b) > MaxBranchLen || strings.HasPrefix(b, "-") || strings.HasPrefix(b, "/") || strings.HasSuffix(b, "/") ||
		strings.HasSuffix(b, ".") || strings.HasSuffix(b, ".lock") || strings.Contains(b, "..") || strings.Contains(b, "//") ||
		strings.Contains(b, "@{") || b == "@" || strings.ContainsAny(b, " ~^:?*[\\") || strings.ContainsFunc(b, unicode.IsControl)
	for seg := range strings.SplitSeq(b, "/") {
		bad = bad || strings.HasPrefix(seg, ".")
	}
	if bad || !utf8.ValidString(b) {
		return "", errors.New("give a branch name such as main, or leave it empty for the default branch")
	}
	return b, nil
}

// CleanFolder normalises a folder in the repository: forward slashes, no leading or trailing slash, never . or ..;
// empty is the whole repository.
func CleanFolder(f string) (string, error) {
	f = strings.TrimSpace(f)
	if strings.Contains(f, `\`) || len(f) > MaxPathLen || !utf8.ValidString(f) || strings.ContainsFunc(f, unicode.IsControl) {
		return "", errors.New("give a folder inside the repository, such as docs")
	}
	var segs []string
	for seg := range strings.SplitSeq(f, "/") {
		switch seg {
		case "":
		case ".", "..":
			return "", errors.New("give a folder inside the repository, such as docs")
		default:
			segs = append(segs, seg)
		}
	}
	return strings.Join(segs, "/"), nil
}

// GitPageURL is a file's page on the repository's own site at a commit: GitHub's and GitLab's paths, else Gitea's,
// which Forgejo and Anorak share.
func GitPageURL(address, commit, filePath string) string {
	u, err := url.Parse(address)
	if err != nil {
		return address
	}
	base := *u
	base.RawQuery, base.Fragment, base.RawPath = "", "", ""
	base.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), ".git")
	segs := strings.Split(filePath, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	host := strings.ToLower(u.Hostname())
	var where string
	switch {
	case host == "github.com" || host == "www.github.com":
		where = "/blob/"
	case host == "gitlab.com" || strings.HasPrefix(host, "gitlab."):
		where = "/-/blob/"
	default:
		where = "/src/commit/"
	}
	link := base.String() + where + commit + "/" + strings.Join(segs, "/")
	if len(link) > MaxAddressLen {
		return base.String()
	}
	return link
}

// env is the environment every git command of the source runs with: only the clone address's own protocol, no
// redirects, credential helpers, prompts or hooks, and the token as a header in command-scope config, never in argv.
func (g *Git) env(hooks string, extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(strings.ToUpper(k), "GIT_") || strings.EqualFold(k, "SSH_ASKPASS") {
			continue
		}
		env = append(env, kv)
	}
	cfg := []string{
		"protocol.allow", "never",
		"protocol." + g.address.Scheme + ".allow", "always",
		"http.followRedirects", "false",
		"credential.helper", "",
		"core.askPass", "",
		"core.hooksPath", hooks,
		"protocol.version", "2",
		"fetch.negotiationAlgorithm", "noop",
	}
	if g.token != "" {
		cfg = append(cfg, "http."+g.address.String()+".extraHeader", "Authorization: Basic "+base64.StdEncoding.EncodeToString([]byte(gitTokenUser+":"+g.token)))
	}
	env = append(env, "GIT_CONFIG_COUNT="+strconv.Itoa(len(cfg)/2))
	for i := 0; i < len(cfg); i += 2 {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i/2, cfg[i]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i/2, cfg[i+1]))
	}
	env = append(env, "GIT_ASKPASS=", "GIT_TERMINAL_PROMPT=0")
	return append(env, extra...)
}

// run runs cmd, stopped with errGitDisk when watch, a folder, grows past GitMaxDisk.
func (g *Git) run(ctx context.Context, cmd *gitcmd.Command, env []string, watch string) ([]byte, error) {
	if watch != "" {
		var cancel context.CancelCauseFunc
		ctx, cancel = context.WithCancelCause(ctx)
		defer cancel(nil)
		stop := make(chan struct{})
		defer close(stop)
		go func() {
			t := time.NewTicker(gitDiskEvery)
			defer t.Stop()
			for {
				select {
				case <-stop:
					return
				case <-t.C:
					if dirSize(watch) > GitMaxDisk {
						cancel(errGitDisk)
						return
					}
				}
			}
		}()
	}
	cmd.WithEnv(env)
	traceGit(cmd.LogString(), env)
	out, _, err := cmd.RunStdBytes(ctx)
	if err != nil {
		if cause := context.Cause(ctx); errors.Is(cause, errGitDisk) || errors.Is(cause, errGitTime) {
			return nil, cause
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	if err == nil && watch != "" && dirSize(watch) > GitMaxDisk { // grown past the cap between two looks
		return nil, errGitDisk
	}
	return out, err
}

func dirSize(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

// gitFailure is what a failed command says, for the source's page: git's last line, without the login.
func (g *Git) gitFailure(what string, err error) error {
	if errors.Is(err, errGitDisk) || errors.Is(err, errGitTime) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	msg := "git failed"
	if stdErr, ok := errors.AsType[gitcmd.RunStdError](err); ok {
		lines := strings.Split(strings.TrimSpace(stdErr.Stderr()), "\n")
		if last := strings.TrimSpace(lines[len(lines)-1]); last != "" {
			last = strings.TrimPrefix(strings.TrimPrefix(last, "fatal: "), "error: ")
			msg = cutTitle(util.SanitizeCredentialURLs(last))
		}
	}
	if g.token != "" {
		msg = strings.ReplaceAll(msg, g.token, "…")
	}
	return &AddressError{Msg: fmt.Sprintf("%s %s: %s", g.address.Redacted(), what, msg)}
}

// head asks the repository for its branch's head commit, and with no branch set for its default branch's.
func (g *Git) head(ctx context.Context, hooks string) (branch, commit string, err error) {
	cmd := gitcmd.NewCommand("ls-remote")
	if g.branch != "" {
		cmd.AddArguments("--heads").AddDashesAndList(g.address.String(), "refs/heads/"+g.branch)
	} else {
		cmd.AddArguments("--symref").AddDashesAndList(g.address.String(), "HEAD")
	}
	out, err := g.run(ctx, cmd, g.env(hooks), "")
	if err != nil {
		return "", "", g.gitFailure("didn't answer", err)
	}
	branch = g.branch
	for line := range strings.SplitSeq(string(out), "\n") {
		left, ref, ok := strings.Cut(line, "\t")
		switch {
		case !ok:
		case strings.HasPrefix(left, "ref: ") && ref == "HEAD" && g.branch == "":
			branch = strings.TrimPrefix(strings.TrimPrefix(left, "ref: "), "refs/heads/")
		case g.branch != "" && ref == "refs/heads/"+g.branch, g.branch == "" && ref == "HEAD":
			commit = left
		}
	}
	if commit == "" || !isObjectID(commit) {
		if g.branch != "" {
			return "", "", &AddressError{Msg: fmt.Sprintf("%s has no branch %s", g.address.Redacted(), g.branch)}
		}
		return "", "", &AddressError{Msg: g.address.Redacted() + " has no default branch"}
	}
	if _, err := CheckBranch(branch); err != nil {
		branch = ""
	}
	return branch, commit, nil
}

func isObjectID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// Test asks the repository for the branch's head.
func (g *Git) Test(ctx context.Context) (*TestResult, error) {
	dir, err := g.workDir()
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	branch, commit, err := g.head(ctx, filepath.Join(dir, "hooks"))
	if err != nil {
		return nil, err
	}
	return &TestResult{Branch: branch, Commit: commit}, nil
}

// workDir makes the run's own folder under tempDir, with the empty hooks folder git is pointed at.
func (g *Git) workDir() (string, error) {
	if err := os.MkdirAll(g.tempDir, 0o700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(g.tempDir, "git-")
	if err != nil {
		return "", err
	}
	if err := os.Mkdir(filepath.Join(dir, "hooks"), 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// gitEntry is a text file the tree lists under the folder. A blobless clone has no sizes: they come with the blob.
type gitEntry struct {
	path, blob string
}

// Crawl clones the branch when its head moved since opts.Commit, lists the text files under the folder up to the
// cap, and reads those whose blob changed. The repository failing is an *AddressError; a limit reached after the
// clone is a *StoppedError with what was read kept.
func (g *Git) Crawl(ctx context.Context, opts CrawlOptions, yield func(*Page) error) (*CrawlResult, error) {
	res := &CrawlResult{}
	if opts.Cap <= 0 {
		return res, errors.New("no page cap")
	}
	dir, err := g.workDir()
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(dir)
	hooks, repo := filepath.Join(dir, "hooks"), filepath.Join(dir, "repo.git")
	ctx, cancel := context.WithTimeoutCause(ctx, GitTimeLimit, errGitTime)
	defer cancel()

	branch, head, err := g.head(ctx, hooks)
	if err != nil {
		return res, g.limitError(err, 0, false)
	}
	if opts.Commit != "" && head == opts.Commit {
		res.Commit, res.Unchanged = head, true
		return res, nil
	}
	clone := gitcmd.NewCommand("clone", "--bare", "--depth", "1", "--filter=blob:none", "--single-branch", "--no-tags", "--template=")
	if branch != "" {
		clone.AddOptionValues("--branch", branch)
	}
	clone.AddDashesAndList(g.address.String(), repo)
	if _, err := g.run(ctx, clone, g.env(hooks), dir); err != nil {
		return res, g.limitError(g.gitFailure("couldn't be cloned", err), 0, false)
	}
	out, err := g.run(ctx, gitcmd.NewCommand("rev-parse", "--verify", "HEAD^{commit}").WithDir(repo), g.env(hooks), "")
	if err != nil {
		return res, g.limitError(g.gitFailure("has no commit to read", err), 0, false)
	}
	commit := strings.TrimSpace(string(out))
	entries, capped, inFolder, err := g.list(ctx, repo, hooks, commit, opts.Cap)
	if err != nil {
		return res, g.limitError(err, 0, false)
	}
	if g.folder != "" && !inFolder {
		return res, &AddressError{Msg: fmt.Sprintf("%s has no folder %s on branch %s", g.address.Redacted(), g.folder, cmpBranch(branch))}
	}
	res.Commit = commit

	var want []gitEntry
	for _, e := range entries {
		page := g.page(e, commit)
		known, isKnown := opts.Known[e.path]
		switch {
		case isKnown && known.ETag == e.blob:
			page.Unchanged = true
		default:
			want = append(want, e)
			continue
		}
		if err := yield(page); err != nil {
			return res, err
		}
		res.Pages++
	}
	for start := 0; start < len(want); start += gitBatch {
		batch := want[start:min(start+gitBatch, len(want))]
		if err := g.fetchBlobs(ctx, repo, hooks, dir, batch); err != nil {
			return res, g.limitError(err, res.Pages, true)
		}
		if err := g.readBlobs(ctx, repo, hooks, batch, func(e gitEntry, body []byte) error {
			res.Pages++
			return yield(g.blobPage(e, commit, body))
		}); err != nil {
			return res, g.limitError(err, res.Pages, true)
		}
	}
	res.Complete, res.Capped = true, capped
	return res, nil
}

func cmpBranch(b string) string {
	if b == "" {
		return "the default branch"
	}
	return b
}

// limitError words a limit for the source's page: before the clone finished it fails the run, after it a partial
// run keeps what it read.
func (g *Git) limitError(err error, pages int, cloned bool) error {
	var what string
	switch {
	case errors.Is(err, errGitDisk):
		what = fmt.Sprintf("stopped at %d MiB on disk", GitMaxDisk/1024/1024)
	case errors.Is(err, errGitTime):
		what = "stopped after " + GitTimeLimit.String()
	default:
		return err
	}
	if !cloned {
		return &AddressError{Msg: fmt.Sprintf("%s: %s, before the clone finished; pick a folder or a smaller repository", g.address.Redacted(), what)}
	}
	return &StoppedError{Msg: fmt.Sprintf("%s, kept %d pages", what, pages)}
}

// list reads the commit's tree under the folder: regular files with a text extension, as the tree names them, up to
// limit. inFolder reports whether the folder has anything at all. No -l: sizes would fetch every blob.
func (g *Git) list(ctx context.Context, repo, hooks, commit string, limit int) (entries []gitEntry, capped, inFolder bool, _ error) {
	cmd := gitcmd.NewCommand("ls-tree", "-r", "-z", "--full-tree").AddDynamicArguments(commit)
	if g.folder != "" {
		cmd.AddDashesAndList(g.folder)
	}
	stdout, closer := cmd.MakeStdoutPipe()
	defer closer()
	cmd.WithDir(repo).WithEnv(g.env(hooks, "GIT_LITERAL_PATHSPECS=1", "GIT_NO_LAZY_FETCH=1"))
	traceGit(cmd.LogString(), nil)
	err := cmd.WithPipelineFunc(func(gitcmd.Context) error {
		r := bufio.NewReader(stdout)
		for {
			rec, err := r.ReadString(0)
			if errors.Is(err, io.EOF) {
				return nil
			} else if err != nil {
				return err
			}
			meta, name, ok := strings.Cut(strings.TrimSuffix(rec, "\x00"), "\t")
			fields := strings.Fields(meta)
			if !ok || len(fields) != 3 || g.folder != "" && !strings.HasPrefix(name, g.folder+"/") {
				continue
			}
			inFolder = true
			mode, kind, blob := fields[0], fields[1], fields[2]
			if kind != "blob" || mode != "100644" && mode != "100755" || len(name) > MaxPathLen || !utf8.ValidString(name) ||
				gitTextTypes[strings.ToLower(path.Ext(name))] == "" || strings.ContainsFunc(name, unicode.IsControl) {
				continue
			}
			if len(entries) >= limit {
				capped = true
				continue
			}
			entries = append(entries, gitEntry{path: name, blob: blob})
		}
	}).RunWithStderr(ctx)
	if err != nil {
		if cause := context.Cause(ctx); errors.Is(cause, errGitTime) {
			return nil, false, false, cause
		}
		return nil, false, false, g.gitFailure("couldn't list its files", err)
	}
	return entries, capped, inFolder, nil
}

// fetchBlobs fetches a batch of blobs from the repository at once, as git's own lazy fetch does.
func (g *Git) fetchBlobs(ctx context.Context, repo, hooks, dir string, batch []gitEntry) error {
	if dirSize(dir) > GitMaxDisk {
		return errGitDisk
	}
	var ids strings.Builder
	for _, e := range batch {
		ids.WriteString(e.blob + "\n")
	}
	cmd := gitcmd.NewCommand("fetch", "--no-tags", "--no-write-fetch-head", "--recurse-submodules=no", "--filter=blob:none", "--stdin", "origin").
		WithDir(repo).WithStdinBytes([]byte(ids.String()))
	if _, err := g.run(ctx, cmd, g.env(hooks), dir); err != nil {
		return g.gitFailure("couldn't give its files", err)
	}
	return nil
}

// readBlobs reads a fetched batch's blobs, never fetching more; a blob over MaxBody is skipped and handed on as nil.
func (g *Git) readBlobs(ctx context.Context, repo, hooks string, batch []gitEntry, each func(gitEntry, []byte) error) error {
	var ids strings.Builder
	for _, e := range batch {
		ids.WriteString(e.blob + "\n")
	}
	cmd := gitcmd.NewCommand("cat-file", "--batch").WithDir(repo).WithStdinBytes([]byte(ids.String()))
	stdout, closer := cmd.MakeStdoutPipe()
	defer closer()
	cmd.WithEnv(g.env(hooks, "GIT_NO_LAZY_FETCH=1"))
	traceGit(cmd.LogString(), nil)
	var yieldErr error
	err := cmd.WithPipelineFunc(func(pctx gitcmd.Context) error {
		r := bufio.NewReader(stdout)
		for _, e := range batch {
			header, err := r.ReadString('\n')
			if err != nil {
				return err
			}
			fields := strings.Fields(header)
			if len(fields) != 3 || fields[1] != "blob" {
				return fmt.Errorf("blob %s: %s", e.blob, strings.TrimSpace(header))
			}
			size, err := strconv.ParseInt(fields[2], 10, 64)
			if err != nil || size < 0 {
				return fmt.Errorf("blob %s: unexpected size %s", e.blob, fields[2])
			}
			var body []byte
			if size > MaxBody {
				if _, err := io.CopyN(io.Discard, r, size+1); err != nil {
					return err
				}
			} else {
				body = make([]byte, size+1) // and the newline after it
				if _, err := io.ReadFull(r, body); err != nil {
					return err
				}
				body = body[:size]
			}
			if yieldErr = each(e, body); yieldErr != nil {
				return pctx.CancelPipeline(yieldErr)
			}
		}
		return nil
	}).RunWithStderr(ctx)
	if yieldErr != nil {
		return yieldErr
	}
	if err != nil {
		if cause := context.Cause(ctx); errors.Is(cause, errGitTime) {
			return cause
		}
		return g.gitFailure("couldn't give its files", err)
	}
	return nil
}

func (g *Git) page(e gitEntry, commit string) *Page {
	return &Page{
		Path: e.path, URL: GitPageURL(g.address.String(), commit, e.path), ETag: e.blob,
		MediaType: gitTextTypes[strings.ToLower(path.Ext(e.path))],
	}
}

// blobPage is a file read from its blob, nil for one over MaxBody: that and an LFS pointer, whose file is elsewhere,
// are kept without text.
func (g *Git) blobPage(e gitEntry, commit string, body []byte) *Page {
	page := g.page(e, commit)
	page.Title = cutTitle(path.Base(e.path))
	if body == nil {
		page.Reason = ReasonLarge
		return page
	}
	if len(body) <= gitLFSMaxSize && bytes.HasPrefix(body, lfsPointer) {
		page.Reason = ReasonLFS
		return page
	}
	if !utf8.Valid(body) {
		body = charset.ToUTF8(body, charset.ConvertOpts{})
	}
	sum := sha256.Sum256(body)
	page.Body, page.SHA256 = body, hex.EncodeToString(sum[:])
	if t := fileTitle(page, body); t != "" {
		page.Title = t
	}
	return page
}

// fileTitle is a file's first heading: Markdown's #, AsciiDoc's =, reStructuredText's underlined line, HTML's title.
func fileTitle(p *Page, body []byte) string {
	head := string(body[:min(len(body), 64*1024)])
	switch strings.ToLower(path.Ext(p.Path)) {
	case ".md", ".markdown":
		return markdownTitle(body)
	case ".html", ".htm":
		u, _ := url.Parse(p.URL)
		if u == nil {
			u = &url.URL{}
		}
		title, _ := htmlPage(body, u)
		return title
	case ".adoc", ".asciidoc":
		for line := range strings.SplitSeq(head, "\n") {
			if t, ok := strings.CutPrefix(strings.TrimSpace(line), "= "); ok {
				return cutTitle(strings.TrimSpace(t))
			}
		}
	case ".rst":
		lines := strings.Split(head, "\n")
		for i := 0; i+1 < len(lines); i++ {
			text, under := strings.TrimSpace(lines[i]), strings.TrimSpace(lines[i+1])
			if text != "" && !isRule(text) && len(under) >= 3 && len(under) >= utf8.RuneCountInString(text) && isRule(under) {
				return cutTitle(text)
			}
		}
	}
	return ""
}

// isRule reports whether s is one punctuation character repeated, as reStructuredText underlines a title.
func isRule(s string) bool {
	if s == "" || !strings.ContainsRune(`=-~^"*+#'.:_`+"`", rune(s[0])) {
		return false
	}
	return strings.Count(s, s[:1]) == len(s)
}
