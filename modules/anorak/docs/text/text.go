// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package text reads the searchable text of a Drive file once per revision
//: PDF pages, Markdown, plain text and HTML pages' visible text, each by an extractor
// registered for its media type. A parser that isn't trusted with the server's memory runs in a child process.
package text

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Version is the extractors' version: a bump reads every latest revision again.
const Version = 1

// Reasons a file's text couldn't be read, kept with the revision.
const (
	ReasonDamaged  = "damaged"  // not a readable file of its type
	ReasonPassword = "password" // a password-protected PDF
	ReasonPages    = "pages"    // more than MaxPages pages
	ReasonTimeout  = "timeout"  // took longer than [anorak.docs] EXTRACT_TIMEOUT
	ReasonMemory   = "memory"   // needed more than MaxMemory
)

const (
	MaxPages  = 5000
	MaxMemory = 1024 * 1024 * 1024 // per child process
	partSize  = 32 * 1024          // a longer text without pages is split into parts of about this size
)

// Error is a file whose text couldn't be read: a result to keep, not a failure to retry.
type Error struct {
	Reason string
	Err    error
}

func (e *Error) Error() string {
	if e.Err == nil {
		return "text extraction: " + e.Reason
	}
	return fmt.Sprintf("text extraction: %s: %v", e.Reason, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

func failed(reason string, err error) error { return &Error{Reason: reason, Err: err} }

// Part is a piece of a file's text: a PDF page, or a stretch of a longer text, which has no page.
type Part struct {
	Page int // 0 when the file has no pages
	Text string
}

// Result is a file's text. No parts means no text found.
type Result struct {
	Parts []Part
	Pages int
	Cut   bool // the text went past the size limit and was cut there
}

// Extractor reads one media type's text.
type Extractor struct {
	Child     bool  // runs in a child process, as its parser has no memory or time bounds of its own
	ChildOver int64 // runs in a child process only for files larger than this, when Child isn't set
	Read      func(r io.ReaderAt, size int64, w *Writer) error
}

// InChild reports whether a file of this size is read in a child process.
func (e *Extractor) InChild(size int64) bool { return e.Child || e.ChildOver > 0 && size > e.ChildOver }

var extractors = map[string]*Extractor{
	"application/pdf": {Child: true, Read: readPDF},
	"text/markdown":   {Read: readText},
	"text/plain":      {Read: readText},
	"text/html":       {ChildOver: 1024 * 1024, Read: readHTML}, // a task's page, never rendered; images inline make tokens of many MiB
}

// Register adds or replaces the extractor of a media type, at init.
func Register(mediaType string, e *Extractor) { extractors[mediaType] = e }

// Lookup returns the extractor of a media type, nil when its files have no text.
func Lookup(mediaType string) *Extractor { return extractors[mediaType] }

// Types lists the media types with an extractor.
func Types() []string { return slices.Sorted(maps.Keys(extractors)) }

// Has reports whether files of this media type have text to read.
func Has(mediaType string) bool { return extractors[mediaType] != nil }

// Writer collects a file's parts up to a size limit, which cuts the text on a rune boundary.
type Writer struct {
	max int64
	n   int64
	res Result
}

func NewWriter(maxText int64) *Writer { return &Writer{max: maxText} }

var cleaner = strings.NewReplacer("\x00", "")

// Add adds a part, dropping it when it is only white space. It answers false once the limit is reached.
func (w *Writer) Add(page int, s string) bool {
	if w.res.Cut {
		return false
	}
	s = cleaner.Replace(strings.ToValidUTF8(s, "�"))
	if strings.TrimFunc(s, unicode.IsSpace) == "" {
		return true
	}
	if left := w.max - w.n; int64(len(s)) > left {
		cut := int(left)
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s, w.res.Cut = s[:cut], true
	}
	if s != "" {
		w.res.Parts = append(w.res.Parts, Part{Page: page, Text: s})
		w.n += int64(len(s))
	}
	return !w.res.Cut
}

func (w *Writer) SetPages(n int) { w.res.Pages = n }

func (w *Writer) Result() *Result { return &w.res }

// readText reads UTF-8 text, which the store checked on upload, in parts split at line breaks.
func readText(r io.ReaderAt, size int64, w *Writer) error {
	buf := make([]byte, min(size, w.max+utf8.UTFMax))
	n, err := r.ReadAt(buf, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	text := string(buf[:n])
	for text != "" {
		end := len(text)
		if end > partSize {
			end = partSize
			if i := strings.LastIndexByte(text[:end], '\n'); i > partSize/2 {
				end = i + 1
			}
			for end > 0 && !utf8.RuneStart(text[end]) {
				end--
			}
			if end == 0 { // not UTF-8 after all; Add replaces what's broken
				end = partSize
			}
		}
		if !w.Add(0, text[:end]) {
			return nil
		}
		text = text[end:]
	}
	if int64(n) < size {
		w.res.Cut = true // Add doesn't see a cut that fell in white space
	}
	return nil
}
