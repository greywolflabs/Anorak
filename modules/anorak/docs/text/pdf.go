// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package text

import (
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"unicode"

	"github.com/ledongthuc/pdf"
)

// readPDF reads a PDF's text page by page, in a child process. A page the parser can't read is skipped; a file with
// no readable page is damaged.
func readPDF(r io.ReaderAt, size int64, w *Writer) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = failed(ReasonDamaged, fmt.Errorf("%v", p))
		}
	}()
	doc, err := pdf.NewReader(r, size)
	switch {
	case errors.Is(err, pdf.ErrInvalidPassword):
		return failed(ReasonPassword, nil)
	case err != nil:
		return failed(ReasonDamaged, err)
	}
	pages := doc.NumPage()
	if pages > MaxPages {
		return failed(ReasonPages, nil)
	}
	w.SetPages(pages)
	broken := 0
	for i := 1; i <= pages; i++ {
		text, ok := pdfPageText(doc, i)
		if !ok {
			broken++
			continue
		}
		if !w.Add(i, text) {
			break
		}
	}
	if pages > 0 && broken == pages {
		return failed(ReasonDamaged, errors.New("no page could be read"))
	}
	return nil
}

// pdfPageText lays a page's glyphs out in the order the page draws them, starting a line where the baseline moves and
// a word where a gap opens, as PDFs rarely draw the spaces between words.
func pdfPageText(doc *pdf.Reader, n int) (text string, ok bool) {
	defer func() {
		if recover() != nil {
			text, ok = "", false
		}
	}()
	page := doc.Page(n)
	if page.V.IsNull() {
		return "", false
	}
	var b strings.Builder
	var last pdf.Text
	for i, t := range page.Content().Text {
		if strings.TrimFunc(t.S, unicode.IsSpace) == "" {
			if i > 0 {
				b.WriteByte(' ')
			}
			continue
		}
		if i > 0 {
			size := max(math.Abs(t.FontSize), math.Abs(last.FontSize), 1)
			switch {
			case math.Abs(t.Y-last.Y) > size/2:
				b.WriteByte('\n')
			case t.X-(last.X+last.W) > size/6 || t.X < last.X:
				b.WriteByte(' ')
			}
		}
		b.WriteString(t.S)
		last = t
	}
	return b.String(), true
}
