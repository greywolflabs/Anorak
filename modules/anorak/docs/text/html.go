// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package text

import (
	"errors"
	"io"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

const htmlMaxToken = MaxMemory / 4 // a single tag or text run, as the tokenizer buffers one at a time, growing by doubling; a page over its ChildOver is read in a child

// htmlSkipped hold no text a reader sees; their contents are dropped.
var htmlSkipped = map[atom.Atom]bool{
	atom.Script: true, atom.Style: true, atom.Template: true, atom.Noscript: true, atom.Svg: true, atom.Math: true,
	atom.Iframe: true, atom.Object: true, atom.Select: true, atom.Textarea: true,
}

// htmlBlocks end a line, so words of neighbouring blocks don't run together.
var htmlBlocks = map[atom.Atom]bool{
	atom.Address: true, atom.Article: true, atom.Aside: true, atom.Blockquote: true, atom.Br: true, atom.Dd: true,
	atom.Details: true, atom.Div: true, atom.Dl: true, atom.Dt: true, atom.Figcaption: true, atom.Figure: true,
	atom.Footer: true, atom.Form: true, atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true, atom.H5: true,
	atom.H6: true, atom.Header: true, atom.Hr: true, atom.Li: true, atom.Main: true, atom.Nav: true, atom.Ol: true,
	atom.P: true, atom.Pre: true, atom.Section: true, atom.Summary: true, atom.Table: true, atom.Td: true,
	atom.Th: true, atom.Tr: true, atom.Ul: true, atom.Caption: true,
}

// readHTML reads a page's text, its title first, without rendering it or loading anything it links to: scripts, styles
// and other non-text elements are dropped, blocks end lines and runs of white space shrink to one. A token past
// htmlMaxToken ends the reading there, the text so far kept as cut.
func readHTML(r io.ReaderAt, size int64, w *Writer) error {
	z := html.NewTokenizer(io.NewSectionReader(r, 0, size))
	z.SetMaxBuf(htmlMaxToken)
	var title, body htmlText
	var skipping []atom.Atom // the skipped elements open around the current token, innermost last
	inHead, inTitle, stopped := false, false, false
	for {
		if body.Len()+title.Len() > int(w.max) {
			stopped = true
			break
		}
		tt := z.Next()
		if tt == html.ErrorToken {
			if err := z.Err(); errors.Is(err, html.ErrBufferExceeded) {
				stopped = true
			} else if !errors.Is(err, io.EOF) {
				return err
			}
			break
		}
		name, _ := z.TagName()
		a := atom.Lookup(name)
		switch tt {
		case html.StartTagToken, html.SelfClosingTagToken: // a slash closes no element HTML doesn't call void
			switch {
			case a == atom.Head:
				inHead = true
			case a == atom.Body:
				inHead = false
			case a == atom.Title && len(skipping) == 0: // the tab's title, in the head or not; an SVG's title is skipped with it
				inTitle = true
			case htmlSkipped[a]:
				skipping = append(skipping, a)
			case htmlBlocks[a] && len(skipping) == 0:
				body.newline()
			}
		case html.EndTagToken:
			switch {
			case a == atom.Head:
				inHead = false
			case a == atom.Title:
				inTitle = false
			case htmlSkipped[a]:
				for i, open := range slices.Backward(skipping) { // the innermost open one; a stray end tag closes nothing
					if open == a {
						skipping = skipping[:i]
						break
					}
				}
			case htmlBlocks[a] && len(skipping) == 0:
				body.newline()
			}
		case html.TextToken:
			switch {
			case inTitle:
				title.write(string(z.Text()))
			case len(skipping) == 0 && !inHead:
				body.write(string(z.Text()))
			}
		}
	}
	text := strings.TrimSpace(title.String() + "\n" + body.String())
	if err := readText(strings.NewReader(text), int64(len(text)), w); err != nil {
		return err
	}
	w.res.Cut = w.res.Cut || stopped
	return nil
}

// htmlText collects text with runs of white space shrunk to one space, and line ends from blocks.
type htmlText struct {
	strings.Builder
	space, lineStart bool // a space is owed before the next word; nothing was written since the last line end
}

func (t *htmlText) write(s string) {
	for _, r := range s {
		if unicode.IsSpace(r) {
			t.space = t.Len() > 0 && !t.lineStart
			continue
		}
		if t.space {
			t.WriteByte(' ')
		}
		t.WriteRune(r)
		t.space, t.lineStart = false, false
	}
}

func (t *htmlText) newline() {
	if t.Len() > 0 && !t.lineStart {
		t.WriteByte('\n')
	}
	t.space, t.lineStart = false, true
}
