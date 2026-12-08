// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package text

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const childEnv = "ANORAK_TEST_DOCS_EXTRACT"

func TestMain(m *testing.M) {
	Register("test/panic", &Extractor{Child: true, Read: func(io.ReaderAt, int64, *Writer) error { panic("boom") }})
	Register("test/sleep", &Extractor{Child: true, Read: func(io.ReaderAt, int64, *Writer) error { time.Sleep(time.Minute); return nil }})
	Register("test/noise", &Extractor{Child: true, Read: func(_ io.ReaderAt, _ int64, w *Writer) error {
		fmt.Println(strings.Repeat("chatter ", 100000))
		w.Add(0, "quiet text")
		return nil
	}})
	if os.Getenv(childEnv) == "1" {
		fs := flag.NewFlagSet("docs-extract", flag.ExitOnError)
		typ, in, out, maxText := fs.String("type", "", ""), fs.String("in", "", ""), fs.String("out", "", ""), fs.Int64("max-text", 0, "")
		_ = fs.Parse(os.Args[2:])
		os.Exit(RunChild(*typ, *in, *out, *maxText))
	}
	childCommand = func(ctx context.Context, _ string, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"docs-extract"}, args...)...)
		cmd.Env = append(os.Environ(), childEnv+"=1")
		return cmd
	}
	os.Exit(m.Run())
}

// buildPDF writes a PDF with one page per content stream, in Helvetica, which has no widths in the file.
func buildPDF(pages ...string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	var offsets []int
	obj := func(format string, a ...any) {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", len(offsets), fmt.Sprintf(format, a...))
	}
	var kids strings.Builder
	for i := range pages {
		fmt.Fprintf(&kids, "%d 0 R ", 4+2*i)
	}
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj("<< /Type /Pages /Kids [%s] /Count %d >>", kids.String(), len(pages))
	obj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")
	for i, content := range pages {
		obj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 3 0 R >> >> /Contents %d 0 R >>", 5+2*i)
		obj("<< /Length %d >>\nstream\n%s\nendstream", len(content), content)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, o := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	return b.Bytes()
}

func extract(t *testing.T, mediaType string, data []byte, maxText int64) (*Result, error) {
	return Extract(t.Context(), mediaType, bytes.NewReader(data), int64(len(data)), Options{
		MaxText: maxText, Timeout: 5 * time.Second, TempDir: t.TempDir(), Executable: "unused",
	})
}

func reason(t *testing.T, err error) string {
	var e *Error
	require.ErrorAs(t, err, &e)
	return e.Reason
}

func TestExtractPDF(t *testing.T) {
	data := buildPDF(
		"BT /F1 12 Tf 72 720 Td (Start the rollback) Tj 0 -14 Td (when it) Tj 40 0 Td (stays red) Tj ET",
		"0 0 m 100 100 l S",
		"BT /F1 12 Tf 72 720 Td (Page three) Tj ET",
	)
	res, err := extract(t, "application/pdf", data, 1024)
	require.NoError(t, err)
	assert.Equal(t, &Result{Pages: 3, Parts: []Part{{Page: 1, Text: "Start the rollback\nwhen it stays red"}, {Page: 3, Text: "Page three"}}}, res)

	res, err = extract(t, "application/pdf", data, 10)
	require.NoError(t, err)
	assert.Equal(t, &Result{Pages: 3, Cut: true, Parts: []Part{{Page: 1, Text: "Start the "}}}, res)

	res, err = extract(t, "application/pdf", buildPDF("0 0 m 100 100 l S"), 1024)
	require.NoError(t, err)
	assert.Empty(t, res.Parts, "a scan has no text")
	assert.Equal(t, 1, res.Pages)

	_, err = extract(t, "application/pdf", []byte("%PDF-1.4\nnot really\n%%EOF\n"), 1024)
	assert.Equal(t, ReasonDamaged, reason(t, err))
}

func TestExtractChild(t *testing.T) {
	_, err := extract(t, "test/panic", []byte("x"), 1024)
	assert.Equal(t, ReasonDamaged, reason(t, err))

	_, err = Extract(t.Context(), "test/sleep", strings.NewReader("x"), 1, Options{MaxText: 1024, Timeout: 200 * time.Millisecond, TempDir: t.TempDir()})
	assert.Equal(t, ReasonTimeout, reason(t, err))

	dir := t.TempDir()
	res, err := Extract(t.Context(), "test/noise", strings.NewReader("x"), 1, Options{MaxText: 1024, Timeout: 5 * time.Second, TempDir: dir})
	require.NoError(t, err)
	assert.Equal(t, []Part{{Text: "quiet text"}}, res.Parts, "what the parser prints never mixes with the text")
	left, _ := os.ReadDir(dir)
	assert.Empty(t, left, "the child's files are removed")

	_, err = extract(t, "image/png", []byte("x"), 1024)
	assert.ErrorIs(t, err, ErrNoExtractor)
}

func TestExtractText(t *testing.T) {
	line := strings.Repeat("word ", 199) + "end\n" // 1000 bytes
	data := strings.Repeat(line, 100)
	res, err := extract(t, "text/markdown", []byte(data), 1024*1024)
	require.NoError(t, err)
	require.Len(t, res.Parts, 4)
	var joined strings.Builder
	for _, p := range res.Parts {
		assert.LessOrEqual(t, len(p.Text), partSize)
		assert.True(t, strings.HasSuffix(p.Text, "\n"), "parts end at line breaks")
		joined.WriteString(p.Text)
	}
	assert.Equal(t, data, joined.String())

	res, err = extract(t, "text/plain", []byte("aé"), 2)
	require.NoError(t, err)
	assert.Equal(t, &Result{Cut: true, Parts: []Part{{Text: "a"}}}, res, "cut on a rune boundary")

	res, err = extract(t, "text/plain", []byte(strings.Repeat(" ", 20)+"word"), 8)
	require.NoError(t, err)
	assert.Equal(t, &Result{Cut: true}, res, "white space up to the limit still leaves the rest unread")
}

func TestExtractHTML(t *testing.T) {
	page := `<!doctype html><html><head><title>Release  notes</title><style>.x{color:red}</style>
<script>var secret = "<p>not text</p>";</script><meta name="d" content="hidden"></head>
<body><h1>Version&nbsp;2 &amp; more</h1><p>un<em>believ</em>able
  speed</p><ul><li>one</li><li>two</li></ul><svg><title>icon</title><text>drawn</text></svg>
<noscript>enable scripts</noscript><template><p>later</p></template><textarea>typed</textarea>tail<br>end</body></html>`
	res, err := extract(t, "text/html", []byte(page), 1024*1024)
	require.NoError(t, err)
	require.Len(t, res.Parts, 1)
	assert.Equal(t, "Release notes\nVersion 2 & more\nunbelievable speed\none\ntwo\ntail\nend", res.Parts[0].Text)

	res, err = extract(t, "text/html", []byte("<p>"+strings.Repeat("word ", 100)+"</p>"), 12)
	require.NoError(t, err)
	assert.Equal(t, &Result{Cut: true, Parts: []Part{{Text: "word word wo"}}}, res)

	res, err = extract(t, "text/html", []byte("<script>only()</script>"), 1024)
	require.NoError(t, err)
	assert.Empty(t, res.Parts)

	for name, page := range map[string]string{
		"a stray end tag closes nothing": "<p>shown</p><template></svg>secret</template>",
		"a slash doesn't close a script": "<p>shown</p><script/>secret</script>",
		"nested skipped elements":        "<p>shown</p><template><style>a{}</style>secret</template>",
		"an unclosed skipped element":    "<p>shown</p><noscript>secret",
	} {
		res, err = extract(t, "text/html", []byte(page), 1024)
		require.NoError(t, err, name)
		assert.Equal(t, []Part{{Text: "shown"}}, res.Parts, name)
	}

	inline := `<p>before</p><img src="data:image/png;base64,` + strings.Repeat("A", 3*1024*1024) + `"><p>after</p>`
	res, err = extract(t, "text/html", []byte(inline), 1024)
	require.NoError(t, err)
	assert.Equal(t, []Part{{Text: "before\nafter"}}, res.Parts, "an inline image of many MiB is skipped, not a failure")

	res, err = extract(t, "text/html", []byte("<p>abc</p><p>def</p>"), 3)
	require.NoError(t, err)
	assert.Equal(t, &Result{Cut: true, Parts: []Part{{Text: "abc"}}}, res, "a page left unread at the limit is cut, also when its line end was trimmed")
}

func TestFrames(t *testing.T) {
	res := &Result{Pages: 3, Cut: true, Parts: []Part{{Page: 1, Text: "a\n5 3\nend true\n"}, {Page: 3, Text: "\f{\"}"}}}
	data := encodeFrames(res)
	got, err := decodeFrames(data, 1024)
	require.NoError(t, err)
	assert.Equal(t, res, got)

	_, err = decodeFrames(data, 5)
	assert.ErrorIs(t, err, errFrames, "more text than the limit")
	_, err = decodeFrames(append(data, 'x'), 1024)
	assert.ErrorIs(t, err, errFrames)
	_, err = decodeFrames(data[:len(data)-3], 1024)
	assert.ErrorIs(t, err, errFrames)
}
