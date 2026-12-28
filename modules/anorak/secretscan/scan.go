// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package secretscan

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/util"
)

// Finding is a secret found: its rule, the file (empty for a commit message), the line and the commit; never the
// secret itself.
type Finding struct {
	Rule   string `json:"rule"`
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Commit string `json:"commit"`
}

// Key is what a "not a secret" mark holds to: this rule, file, line and commit only.
func (f Finding) Key() string {
	return f.Rule + "|" + f.Path + "|" + strconv.Itoa(f.Line) + "|" + f.Commit
}

// Options are a scan's limits, and the findings marked not a secret.
type Options struct {
	MaxDuration  time.Duration      // the whole scan; over it the scan fails with ErrTimeLimit
	MaxFileBytes int                // a file's added text read per commit; the rest is skipped and counted
	MaxFindings  int                // findings kept; Result.More counts the rest
	Allowed      func(Finding) bool // marked not a secret
}

// DefaultOptions are the limits publishing uses.
var DefaultOptions = Options{MaxDuration: 10 * time.Minute, MaxFileBytes: 1024 * 1024, MaxFindings: 100}

// Result is what a scan found.
type Result struct {
	Findings []Finding `json:"findings"`
	More     int       `json:"more"`    // findings past MaxFindings
	Skipped  int       `json:"skipped"` // changes to a file in a commit too big to read whole
}

// ErrTimeLimit is a scan that ran out of time: it fails, it doesn't pass.
var ErrTimeLimit = errors.New("the public check ran out of time")

// errGarbled is git's output not reading as expected: the check fails rather than pass what it couldn't read.
var errGarbled = errors.New("the public check couldn't read git's output")

type scanner struct {
	opts Options
	res  *Result
	seen map[string]bool
}

func (s *scanner) add(f Finding) {
	if s.seen[f.Key()] || s.opts.Allowed != nil && s.opts.Allowed(f) {
		return
	}
	s.seen[f.Key()] = true
	if len(s.res.Findings) < s.opts.MaxFindings {
		s.res.Findings = append(s.res.Findings, f)
	} else {
		s.res.More++
	}
}

func (s *scanner) line(p string, n int, text, commit string, passwords bool) {
	for _, id := range matchLine(p, text, passwords) {
		s.add(Finding{Rule: id, Path: p, Line: n, Commit: commit})
	}
}

// Scan looks through the commits reachable from tips and not from exclude: their files' added lines (a merge's own
// conflict resolutions included), and their messages for keys and tokens. A first push excludes nothing and reads the
// whole history; later ones exclude what the host already has. Output it can't read fails the scan.
func Scan(ctx context.Context, repo gitrepo.RepositoryFacade, tips, exclude []string, opts Options) (*Result, error) {
	if opts.MaxDuration <= 0 {
		opts.MaxDuration = DefaultOptions.MaxDuration
	}
	if opts.MaxFileBytes <= 0 {
		opts.MaxFileBytes = DefaultOptions.MaxFileBytes
	}
	if opts.MaxFindings <= 0 {
		opts.MaxFindings = DefaultOptions.MaxFindings
	}
	s := &scanner{opts: opts, res: &Result{Findings: []Finding{}}, seen: map[string]bool{}}
	if len(tips) == 0 {
		return s.res, nil
	}
	var revs bytes.Buffer
	for _, t := range tips {
		revs.WriteString(t + "\n")
	}
	for _, e := range exclude {
		revs.WriteString("^" + e + "\n")
	}
	ctx, cancel := context.WithTimeoutCause(ctx, opts.MaxDuration, ErrTimeLimit)
	defer cancel()
	run := func(cmd *gitcmd.Command, read func(io.Reader) error) error {
		stdout, closer := cmd.MakeStdoutPipe()
		defer closer()
		err := cmd.WithRepo(repo).WithStdinBytes(revs.Bytes()).WithPipelineFunc(func(gitcmd.Context) error {
			return read(stdout)
		}).RunWithStderr(ctx)
		switch {
		case errors.Is(context.Cause(ctx), ErrTimeLimit):
			return ErrTimeLimit
		case errors.Is(err, errGarbled):
			return errGarbled
		case err != nil:
			return fmt.Errorf("the public check couldn't read the history: %w", err)
		}
		return nil
	}
	err := run(gitcmd.NewCommand("log", "--format=%H%x00%B%x00", "--stdin"), s.readMessages)
	if err != nil {
		return nil, err
	}
	err = run(gitcmd.NewCommand("log", "-p", "--cc", "-U0", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames",
		"--format=%x00%H", "--stdin").AddConfig("core.quotePath", "false"), s.readPatches)
	if err != nil {
		return nil, err
	}
	return s.res, nil
}

// readMessages reads `%H%x00%B%x00` records: keys and tokens in commit messages (no password rule: prose).
func (s *scanner) readMessages(r io.Reader) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	sc.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if i := bytes.IndexByte(data, 0); i >= 0 {
			return i + 1, data[:i], nil
		}
		if atEOF && len(data) > 0 {
			return len(data), data, nil
		}
		return 0, nil, nil
	})
	for sc.Scan() {
		commit := strings.TrimSpace(sc.Text())
		if commit == "" {
			continue // the newline after the last record
		}
		if !sc.Scan() {
			return errGarbled
		}
		n := 0
		for text := range strings.SplitSeq(sc.Text(), "\n") {
			n++
			s.line("", n, text, commit, false)
		}
	}
	return sc.Err()
}

// readLine reads one line without its newline, keeping at most limit bytes of it; long tells whether it had more.
func readLine(br *bufio.Reader, limit int) (line string, long bool, err error) {
	var b, chunk []byte
	for {
		chunk, err = br.ReadSlice('\n')
		chunk = bytes.TrimSuffix(chunk, []byte("\n"))
		if room := limit - len(b); len(chunk) > room {
			b, long = append(b, chunk[:room]...), true
		} else {
			b = append(b, chunk...)
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return string(b), long, err
		}
	}
}

// readPatches reads `git log -p --cc -U0` with `%x00%H` commit lines. Each hunk is read by its header's counts, so an
// added line that looks like a header is read as content. A merge's combined hunk has one marker column per parent: a
// line is in the result when no column is '-', and added when one is '+'.
func (s *scanner) readPatches(r io.Reader) error {
	br := bufio.NewReaderSize(r, 64*1024)
	var commit, file string
	var newLine, left, parents, fileBytes int
	var skipped bool
	for {
		line, long, err := readLine(br, s.opts.MaxFileBytes)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if line == "" && errors.Is(err, io.EOF) {
			if left > 0 {
				return errGarbled // a hunk cut short
			}
			return nil
		}
		switch {
		case left > 0:
			if strings.HasPrefix(line, "\x00") || len(line) < parents {
				return errGarbled
			}
			if strings.HasPrefix(line, "\\") { // "\ No newline at end of file"
				break
			}
			markers := line[:parents]
			if strings.Trim(markers, " +-") != "" {
				return errGarbled
			}
			if strings.Contains(markers, "-") {
				break // in a parent, not in the result
			}
			if strings.Contains(markers, "+") {
				if !skipped && !long && fileBytes+len(line) <= s.opts.MaxFileBytes { // past the limit, the rest of the file is skipped
					fileBytes += len(line)
					s.line(file, newLine, line[parents:], commit, true)
				} else if !skipped {
					skipped = true
					s.res.Skipped++
				}
			}
			newLine++
			left--
		case strings.HasPrefix(line, "\x00"):
			commit, file = line[1:], ""
		case strings.HasPrefix(line, "diff "):
			file = ""
		case strings.HasPrefix(line, "+++ "):
			file, fileBytes, skipped = diffPath(line[4:]), 0, false
		case strings.HasPrefix(line, "@@"):
			var ok bool
			if newLine, left, parents, ok = hunkHeader(line); !ok || commit == "" || file == "" {
				return errGarbled
			}
		}
		if errors.Is(err, io.EOF) {
			if left > 0 {
				return errGarbled
			}
			return nil
		}
	}
}

// diffPath is the file of a `+++ b/<path>` line, which git C-quotes when the path has special characters and ends
// with a tab when it has spaces.
func diffPath(s string) string {
	s = strings.TrimSuffix(s, "\t")
	if strings.HasPrefix(s, `"`) {
		if u, err := strconv.Unquote(s); err == nil {
			s = u
		}
	}
	return strings.TrimPrefix(s, "b/")
}

// hunkHeader reads `@@ -a,b +c,d @@` (or a merge's `@@@ -a,b -c,d +e,f @@@`, one '@' more per parent): the first new
// line, how many lines the result has in it (1 when the count is left out), and how many parents. Anything else in the
// ranges, a negative number among them, is refused.
func hunkHeader(h string) (start, count, parents int, ok bool) {
	at := len(h) - len(strings.TrimLeft(h, "@"))
	if at < 2 {
		return 0, 0, 0, false
	}
	fence := strings.Repeat("@", at)
	inner, rest, found := strings.Cut(h[at:], " "+fence)
	if !found || rest != "" && !strings.HasPrefix(rest, " ") { // the fence ends the line or comes before " funcname"
		return 0, 0, 0, false
	}
	specs := strings.Fields(inner)
	if len(specs) != at {
		return 0, 0, 0, false
	}
	for i, spec := range specs {
		sign := util.Iif(i == len(specs)-1, "+", "-")
		if !strings.HasPrefix(spec, sign) {
			return 0, 0, 0, false
		}
		startS, countS, hasCount := strings.Cut(spec[1:], ",")
		n, err := strconv.Atoi(startS)
		if err != nil || n < 0 || startS != strconv.Itoa(n) {
			return 0, 0, 0, false
		}
		c := 1
		if hasCount {
			if c, err = strconv.Atoi(countS); err != nil || c < 0 || countS != strconv.Itoa(c) {
				return 0, 0, 0, false
			}
		}
		start, count = n, c
	}
	return start, count, at - 1, true
}
