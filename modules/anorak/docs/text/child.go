// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package text

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gitea.dev/modules/process"
)

// The child process is the server's own binary run as `docs-extract --type T --in F --out G --max-text N`. It needs no
// config or database: it reads F, writes the text to G in frames and exits with one of these codes. What the parser
// prints goes to stdout and stderr, which never mix with the result.
const (
	exitDamaged  = 3
	exitPassword = 4
	exitPages    = 5
	exitNoLimit  = 6 // the memory limit couldn't be set, so nothing was read
	exitMemory   = 7

	frameHeader = "anorak-docs-text 1"
)

var exitReasons = map[int]string{exitDamaged: ReasonDamaged, exitPassword: ReasonPassword, exitPages: ReasonPages, exitMemory: ReasonMemory}

// RunChild is the child process: it reads in's text and writes it to out, answering the exit code.
func RunChild(mediaType, in, out string, maxText int64) int {
	if err := limitMemory(MaxMemory); err != nil {
		fmt.Fprintln(os.Stderr, "set the memory limit:", err)
		return exitNoLimit
	}
	e := extractors[mediaType]
	if e == nil || maxText <= 0 {
		fmt.Fprintln(os.Stderr, "nothing to read for", mediaType)
		return 2
	}
	f, err := os.Open(in)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	w := NewWriter(maxText)
	err = readRecovered(e, f, fi.Size(), w)
	if failure, ok := errors.AsType[*Error](err); ok {
		fmt.Fprintln(os.Stderr, failure)
		for code, reason := range exitReasons {
			if reason == failure.Reason {
				return code
			}
		}
		return exitDamaged
	} else if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitDamaged
	}
	if err := os.WriteFile(out, encodeFrames(w.Result()), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	return 0
}

func readRecovered(e *Extractor, r io.ReaderAt, size int64, w *Writer) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = failed(ReasonDamaged, fmt.Errorf("%v", p))
		}
	}()
	return e.Read(r, size, w)
}

// encodeFrames writes a header line with the page count, then per part "<page> <byte length>\n" and its bytes, and an
// end line with the cut flag, so text holds any bytes and the size is the text's plus a few bytes a part.
func encodeFrames(res *Result) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s %d\n", frameHeader, res.Pages)
	for _, p := range res.Parts {
		fmt.Fprintf(&b, "%d %d\n", p.Page, len(p.Text))
		b.WriteString(p.Text)
	}
	fmt.Fprintf(&b, "end %t\n", res.Cut)
	return b.Bytes()
}

var errFrames = errors.New("malformed text frames")

func decodeFrames(data []byte, maxText int64) (*Result, error) {
	r := bufio.NewReader(bytes.NewReader(data))
	line := func() []string {
		s, err := r.ReadString('\n')
		if err != nil {
			return nil
		}
		return strings.Fields(s)
	}
	head := line()
	if len(head) != 3 || head[0]+" "+head[1] != frameHeader {
		return nil, errFrames
	}
	res := &Result{}
	var err error
	if res.Pages, err = strconv.Atoi(head[2]); err != nil || res.Pages < 0 || res.Pages > MaxPages {
		return nil, errFrames
	}
	var total int64
	for {
		f := line()
		if len(f) != 2 {
			return nil, errFrames
		}
		if f[0] == "end" {
			res.Cut = f[1] == "true"
			if _, err := r.ReadByte(); !errors.Is(err, io.EOF) {
				return nil, errFrames
			}
			return res, nil
		}
		page, err1 := strconv.Atoi(f[0])
		n, err2 := strconv.ParseInt(f[1], 10, 64)
		if err1 != nil || err2 != nil || page < 0 || page > res.Pages || n < 0 || total+n > maxText {
			return nil, errFrames
		}
		total += n
		text := make([]byte, n)
		if _, err := io.ReadFull(r, text); err != nil {
			return nil, errFrames
		}
		res.Parts = append(res.Parts, Part{Page: page, Text: string(text)})
	}
}

// Options are how Extract reads a file.
type Options struct {
	MaxText    int64
	Timeout    time.Duration
	TempDir    string // a private folder for the child's files, which the caller sweeps at start
	Executable string // the server's binary, run as the child
}

// childCommand runs the child; tests replace it to run their own binary.
var childCommand = func(ctx context.Context, exe string, args ...string) *exec.Cmd {
	return process.CommandContext(ctx, exe, append([]string{"docs-extract"}, args...)...).WithOnCancelForceKill(nil).Cmd
}

// ErrNoExtractor is a media type whose files have no text.
var ErrNoExtractor = errors.New("no text extractor for this media type")

// Extract reads a file's text with its media type's extractor, ErrNoExtractor when the type has none. A file that
// can't be read answers an *Error with the reason; other errors are worth a retry.
func Extract(ctx context.Context, mediaType string, src io.Reader, size int64, opts Options) (*Result, error) {
	e := extractors[mediaType]
	if e == nil {
		return nil, ErrNoExtractor
	}
	if !e.InChild(size) {
		if ra, ok := src.(io.ReaderAt); ok {
			w := NewWriter(opts.MaxText)
			return w.Result(), readRecovered(e, ra, size, w)
		}
	}
	if err := os.MkdirAll(opts.TempDir, 0o700); err != nil {
		return nil, err
	}
	in, err := os.CreateTemp(opts.TempDir, "in-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(in.Name())
	_, err = io.Copy(in, src)
	if err1 := in.Close(); err == nil {
		err = err1
	}
	if err != nil {
		return nil, err
	}
	if !e.InChild(size) {
		f, err := os.Open(in.Name())
		if err != nil {
			return nil, err
		}
		defer f.Close()
		w := NewWriter(opts.MaxText)
		return w.Result(), readRecovered(e, f, size, w)
	}
	return runChild(ctx, mediaType, in.Name(), opts)
}

func runChild(ctx context.Context, mediaType, in string, opts Options) (*Result, error) {
	out, err := os.CreateTemp(opts.TempDir, "out-")
	if err != nil {
		return nil, err
	}
	out.Close()
	defer os.Remove(out.Name())

	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	cmd := childCommand(ctx, opts.Executable, "--type", mediaType, "--in", in, "--out", out.Name(), "--max-text", strconv.FormatInt(opts.MaxText, 10))
	stdout, stderr := &headWriter{max: 64 * 1024}, &headWriter{max: 64 * 1024}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = 10 * time.Second
	err = cmd.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, failed(ReasonTimeout, nil)
	} else if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		code, said := exitErr.ExitCode(), strings.TrimSpace(stderr.String())
		if reason, ok := exitReasons[code]; ok {
			return nil, failed(reason, errors.New(lastLine(said)))
		}
		if code == exitNoLimit {
			return nil, fmt.Errorf("text extraction couldn't limit its memory: %s", lastLine(said))
		}
		if !exitErr.Exited() || strings.Contains(said, "out of memory") || strings.Contains(said, "cannot allocate memory") {
			return nil, failed(ReasonMemory, errors.New(lastLine(said))) // killed, as the OS does when a process runs out
		}
		return nil, failed(ReasonDamaged, fmt.Errorf("exit code %d: %s", code, lastLine(said)))
	} else if err != nil {
		return nil, err
	}

	f, err := os.Open(out.Name())
	if err != nil {
		return nil, err
	}
	defer f.Close()
	limit := opts.MaxText + 32*(MaxPages+1) + 1024
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, failed(ReasonDamaged, errors.New("the text is larger than its limit"))
	}
	res, err := decodeFrames(data, opts.MaxText)
	if err != nil {
		return nil, failed(ReasonDamaged, err)
	}
	return res, nil
}

func lastLine(s string) string {
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return s
}

// headWriter keeps the first max bytes written and drops the rest, so a chatty child never blocks.
type headWriter struct {
	max int
	buf bytes.Buffer
}

func (w *headWriter) Write(p []byte) (int, error) {
	if left := w.max - w.buf.Len(); left > 0 {
		w.buf.Write(p[:min(len(p), left)])
	}
	return len(p), nil
}

func (w *headWriter) String() string { return w.buf.String() }

// SweepTempDir removes what extractions left behind in dir, at start before any runs.
func SweepTempDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}
