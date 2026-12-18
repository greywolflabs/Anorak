// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

// Package docs holds the rules of the docs and artifacts store:
// the paths it accepts and the media type it records for a file, both checked from what is stored. It takes any file
//; how a type is shown is the reader's rule.
package docs

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"gitea.dev/modules/public"
	"gitea.dev/modules/typesniffer"
	"gitea.dev/modules/util"

	"golang.org/x/text/unicode/norm"
)

// Kind tells a doc, which people write, from an artifact, which an agent task publishes, and from a deleted doc waiting in
// the Drive's Deleted files.
type Kind string

const (
	KindDoc      Kind = "doc"
	KindArtifact Kind = "artifact"
	KindBin      Kind = "bin"
)

const (
	MaxPathLength    = 512 // characters of folder/name, which keeps the unique index within MySQL's key limit
	MaxSegmentLength = 255 // bytes
	MaxDepth         = 16  // folders
)

var (
	ErrPath = util.ErrorWrap(util.ErrInvalidArgument, "invalid file path")
	ErrType = util.ErrorWrap(util.ErrInvalidArgument, "file type not allowed")
)

// Path is a normalised doc path.
type Path struct {
	Folder string // "" at the top
	Name   string
}

func (p Path) String() string {
	if p.Folder == "" {
		return p.Name
	}
	return p.Folder + "/" + p.Name
}

// Lower is the key paths are unique by, whatever their case.
func (p Path) Lower() string {
	return strings.ToLower(p.String())
}

// NormalizePath checks a folder/name path and gives it in NFC, so a macOS name in NFD is the same doc.
func NormalizePath(s string) (Path, error) {
	if !utf8.ValidString(s) {
		return Path{}, fmt.Errorf("%w: not UTF-8", ErrPath)
	}
	s = norm.NFC.String(strings.TrimSuffix(strings.TrimPrefix(s, "/"), "/"))
	segments := strings.Split(s, "/")
	if len(segments)-1 > MaxDepth {
		return Path{}, fmt.Errorf("%w: more than %d folders", ErrPath, MaxDepth)
	}
	for _, seg := range segments {
		if err := checkSegment(seg); err != nil {
			return Path{}, err
		}
	}
	p := Path{Folder: strings.Join(segments[:len(segments)-1], "/"), Name: segments[len(segments)-1]}
	lower := p.Lower()
	if utf8.RuneCountInString(lower) > MaxPathLength {
		return Path{}, fmt.Errorf("%w: longer than %d characters", ErrPath, MaxPathLength)
	}
	for seg := range strings.SplitSeq(lower, "/") {
		if len(seg) > MaxSegmentLength {
			return Path{}, fmt.Errorf("%w: a name longer than %d bytes", ErrPath, MaxSegmentLength)
		}
	}
	return p, nil
}

func checkSegment(seg string) error {
	switch {
	case seg == "":
		return fmt.Errorf("%w: an empty name", ErrPath)
	case seg == "." || seg == "..":
		return fmt.Errorf("%w: %q as a name", ErrPath, seg)
	case len(seg) > MaxSegmentLength:
		return fmt.Errorf("%w: a name longer than %d bytes", ErrPath, MaxSegmentLength)
	case strings.ContainsFunc(seg, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '\\' }):
		return fmt.Errorf("%w: a control character or backslash", ErrPath)
	}
	first, _ := utf8.DecodeRuneInString(seg)
	last, _ := utf8.DecodeLastRuneInString(seg)
	if unicode.IsSpace(first) || unicode.IsSpace(last) {
		return fmt.Errorf("%w: a name starting or ending with a space", ErrPath)
	}
	return nil
}

// Detector decides the media type a file is recorded with, from its content: its first bytes, and when those don't
// settle it, the whole content written to it. The name only picks between types the content already allows.
type Detector struct {
	kind      Kind
	allowed   []string
	mediaType string
	text      *TextCheck // the content must still prove to be UTF-8 without a NUL byte, else it's octet-stream
	zip       *zipTail   // a zip whose parts may make it an Office file
}

const octetStream = typesniffer.MimeTypeApplicationOctetStream

// NewDetector starts on a file's first bytes (at least typesniffer.SniffContentSize of them, or all of a shorter file).
// A doc's final type must be in allowed when an admin set [anorak.docs] ALLOWED_TYPES; an artifact takes any. It
// refuses a doc at once when the first bytes already settle a type that isn't allowed.
func NewDetector(kind Kind, name string, head []byte, allowed []string) (*Detector, error) {
	d := &Detector{kind: kind, allowed: allowed}
	ext := strings.ToLower(path.Ext(name))
	sniffed := mediaType(typesniffer.DetectContentType(head).GetMimeType())
	switch {
	case strings.HasPrefix(sniffed, "text/"):
		d.text = &TextCheck{}
		switch declared := declaredType(ext); declared {
		case "text/markdown", "text/html", typesniffer.MimeTypeImageSvg:
			d.mediaType = declared
		default:
			d.mediaType = "text/plain"
		}
	case sniffed == "application/zip":
		if d.mediaType = openDocumentType(head); d.mediaType == "" {
			d.mediaType, d.zip = sniffed, &zipTail{}
		}
	default:
		d.mediaType = util.IfZero(binaryType(sniffed, ext, head), sniffed)
	}
	if d.text == nil && d.zip == nil && !Allowed(kind, d.mediaType, allowed) {
		return nil, fmt.Errorf("%w: %s", ErrType, d.mediaType)
	}
	return d, nil
}

// Write takes the whole content, first bytes included.
func (d *Detector) Write(p []byte) (int, error) {
	if d.text != nil {
		_, _ = d.text.Write(p)
	}
	if d.zip != nil {
		_, _ = d.zip.Write(p)
	}
	return len(p), nil
}

// Result is the media type to record once the whole content was written, or ErrType when it isn't allowed.
func (d *Detector) Result() (string, error) {
	t := d.mediaType
	if d.text != nil && !d.text.Text() {
		t = octetStream
	}
	if d.zip != nil {
		t = util.IfZero(d.zip.officeType(), t)
	}
	if !Allowed(d.kind, t, d.allowed) {
		return "", fmt.Errorf("%w: %s", ErrType, t)
	}
	return t, nil
}

// junkFolders are the folders macOS makes on a volume; everything under them is client junk too.
var junkFolders = []string{".trashes", ".temporaryitems", ".spotlight-v100", ".fseventsd"}

// IsJunkName reports whether a file or folder name is one a client makes for itself, such as .DS_Store, Thumbs.db or
// an Office lock file: never a Drive file, on WebDAV or on a share.
func IsJunkName(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasPrefix(name, "._") || strings.HasPrefix(name, "~$") || lower == ".ds_store" || lower == "desktop.ini" ||
		lower == "thumbs.db" || strings.HasPrefix(name, ".~lock.") && strings.HasSuffix(name, "#") || IsJunkFolder(lower)
}

// IsJunkFolder reports whether a lowercase folder name is one macOS makes on a volume.
func IsJunkFolder(lower string) bool { return slices.Contains(junkFolders, lower) }

// NeedsAll reports whether Result needs the whole content, not only the first bytes: text must prove to be text, and
// a zip's parts may make it an Office file.
func (d *Detector) NeedsAll() bool { return d.text != nil || d.zip != nil }

// TypeFromName is the media type a file's name suggests, octet-stream when it suggests none: a first guess for a file
// whose content hasn't been read yet.
func TypeFromName(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if t := util.IfZero(oldOfficeTypes[ext], declaredType(ext)); t != "" {
		return t
	}
	return octetStream
}

// Allowed reports whether a file of this kind may have this media type: an artifact any, a doc any unless an admin set
// a list.
func Allowed(kind Kind, mediaType string, allowed []string) bool {
	return kind == KindArtifact || len(allowed) == 0 || slices.Contains(allowed, mediaType)
}

func mediaType(s string) string {
	s, _, _ = strings.Cut(s, ";")
	return strings.ToLower(strings.TrimSpace(s))
}

func declaredType(ext string) string {
	switch ext {
	case "":
		return ""
	case ".md", ".markdown":
		return "text/markdown"
	case ".xhtml":
		return "text/html"
	}
	return mediaType(public.DetectWellKnownMimeType(ext))
}

const (
	TypeWord       = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	TypeExcel      = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	TypePowerPoint = "application/vnd.openxmlformats-officedocument.presentationml.presentation"
)

var oldOfficeTypes = map[string]string{".doc": "application/msword", ".xls": "application/vnd.ms-excel", ".ppt": "application/vnd.ms-powerpoint"}

// binaryType is the type of binary content Go's sniffer misses or names too broadly, "" for none.
func binaryType(sniffed, ext string, head []byte) string {
	has := func(at int, magic string) bool {
		return len(head) >= at+len(magic) && string(head[at:at+len(magic)]) == magic
	}
	if sniffed == "video/mp4" || sniffed == octetStream {
		if has(4, "ftyp") && (has(8, "M4A ") || has(8, "M4B ")) {
			return "audio/mp4"
		}
	}
	if sniffed != octetStream {
		return ""
	}
	switch {
	case has(4, "ftypqt  "), ext == ".mov" && (has(4, "moov") || has(4, "mdat") || has(4, "wide") || has(4, "free")):
		return "video/quicktime" // Go's sniffer takes only an ftyp naming an mp4 brand as video
	case has(0, "fLaC"):
		return "audio/flac"
	case ext == ".mp3" && len(head) >= 3 && head[0] == 0xff && head[1]&0xe0 == 0xe0 && head[1]&0x18 != 0x08 && head[1]&0x06 == 0x02 && head[2]>>4 != 0x0f && head[2]&0x0c != 0x0c:
		return "audio/mpeg" // an MPEG Layer III frame without an ID3 tag
	case ext == ".aac" && len(head) >= 2 && head[0] == 0xff && head[1]&0xf6 == 0xf0:
		return "audio/aac" // an ADTS frame
	case has(0, "\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1"): // a compound file, also used by much else than Office
		return oldOfficeTypes[ext]
	case has(0, "7z\xbc\xaf\x27\x1c"):
		return "application/x-7z-compressed"
	case has(0, "\xfd7zXZ\x00"):
		return "application/x-xz"
	case has(0, "BZh") && has(4, "1AY&SY"):
		return "application/x-bzip2"
	case has(0, "\x28\xb5\x2f\xfd"):
		return "application/zstd"
	case has(257, "ustar"):
		return "application/x-tar"
	}
	return ""
}

var openDocumentTypes = []string{"application/vnd.oasis.opendocument.text", "application/vnd.oasis.opendocument.spreadsheet", "application/vnd.oasis.opendocument.presentation"}

// openDocumentType is the type an OpenDocument zip declares in its first entry, a stored "mimetype" file, "" for none.
func openDocumentType(head []byte) string {
	if len(head) < 30 || binary.LittleEndian.Uint32(head) != 0x04034b50 || binary.LittleEndian.Uint16(head[8:]) != 0 {
		return ""
	}
	size, nameLen, extraLen := int64(binary.LittleEndian.Uint32(head[18:])), int(binary.LittleEndian.Uint16(head[26:])), int(binary.LittleEndian.Uint16(head[28:]))
	start := 30 + nameLen + extraLen
	if nameLen != 8 || int64(len(head)) < int64(start)+size || string(head[30:38]) != "mimetype" { // int64: no overflow on 32-bit builds
		return ""
	}
	t := string(head[start : start+int(size)])
	return util.Iif(slices.Contains(openDocumentTypes, t), t, "")
}

const zipTailSize = 1024 * 1024

// zipTail keeps the end of a zip, where its central directory is, to tell an Office file by its parts.
type zipTail struct {
	buf []byte
	n   int64
}

func (z *zipTail) Write(p []byte) (int, error) {
	z.n += int64(len(p))
	if len(p) >= zipTailSize {
		z.buf = append(z.buf[:0], p[len(p)-zipTailSize:]...)
		return len(p), nil
	}
	z.buf = append(z.buf, p...)
	if len(z.buf) > 2*zipTailSize {
		z.buf = z.buf[:copy(z.buf, z.buf[len(z.buf)-zipTailSize:])]
	}
	return len(p), nil
}

// officeType reads the zip's end record and central directory, names only, and gives the Office Open XML type its
// parts make it, "" when they make it none or the directory can't be trusted.
func (z *zipTail) officeType() string {
	tail := z.buf
	le16 := func(b []byte) int { return int(binary.LittleEndian.Uint16(b)) }
	le32 := func(b []byte) int64 { return int64(binary.LittleEndian.Uint32(b)) }
	for i := len(tail) - 22; i >= 0 && i >= len(tail)-22-0xffff; i-- {
		rec := tail[i:]
		if le32(rec) != 0x06054b50 || i+22+le16(rec[20:]) != len(tail) {
			continue
		}
		entries, size, offset := le16(rec[10:]), le32(rec[12:]), le32(rec[16:])
		if le16(rec[4:]) != 0 || le16(rec[6:]) != 0 || le16(rec[8:]) != entries || offset+size != z.n-int64(len(tail)-i) || size > int64(i) {
			return "" // split, ZIP64, or a directory that isn't where the record says or not all in the tail
		}
		return officeParts(tail[i-int(size):i], entries)
	}
	return ""
}

func officeParts(dir []byte, entries int) string {
	contentTypes, families := false, map[string]bool{}
	for range entries {
		if len(dir) < 46 || binary.LittleEndian.Uint32(dir) != 0x02014b50 {
			return ""
		}
		nameLen := int(binary.LittleEndian.Uint16(dir[28:]))
		end := 46 + nameLen + int(binary.LittleEndian.Uint16(dir[30:])) + int(binary.LittleEndian.Uint16(dir[32:]))
		if end > len(dir) {
			return ""
		}
		name := string(dir[46 : 46+nameLen])
		if name == "[Content_Types].xml" {
			contentTypes = true
		} else if top, _, ok := strings.Cut(name, "/"); ok && (top == "word" || top == "xl" || top == "ppt") {
			families[top] = true
		}
		dir = dir[end:]
	}
	if len(dir) != 0 || !contentTypes || len(families) != 1 {
		return ""
	}
	switch {
	case families["word"]:
		return TypeWord
	case families["xl"]:
		return TypeExcel
	}
	return TypePowerPoint
}

// Family is the kind of file a media type is, as the Drive shows it: markdown, text, page, image, pdf, document,
// spreadsheet, presentation, audio, video, archive, or "" for any other file.
func Family(mediaType string) string {
	switch mediaType {
	case "text/markdown":
		return "markdown"
	case "text/plain":
		return "text"
	case "text/html":
		return "page"
	case "application/pdf":
		return "pdf"
	case TypeWord, "application/msword", openDocumentTypes[0]:
		return "document"
	case TypeExcel, "application/vnd.ms-excel", openDocumentTypes[1]:
		return "spreadsheet"
	case TypePowerPoint, "application/vnd.ms-powerpoint", openDocumentTypes[2]:
		return "presentation"
	case "application/zip", "application/x-gzip", "application/gzip", "application/x-tar", "application/x-7z-compressed",
		"application/x-xz", "application/x-bzip2", "application/zstd", "application/x-rar-compressed":
		return "archive"
	}
	for _, prefix := range []string{"image", "audio", "video"} {
		if strings.HasPrefix(mediaType, prefix+"/") {
			return prefix
		}
	}
	return ""
}

// TextCheck is written a file's whole content and reports whether it is UTF-8 without a NUL byte. A UTF-8 byte order
// mark is allowed; UTF-16 is not.
type TextCheck struct {
	tail   []byte // the start of a character the next write completes
	failed bool
}

func (c *TextCheck) Write(p []byte) (int, error) {
	n := len(p)
	if c.failed {
		return n, nil
	}
	if bytes.IndexByte(p, 0) >= 0 {
		c.failed = true
		return n, nil
	}
	if len(c.tail) > 0 {
		for len(p) > 0 && !utf8.FullRune(c.tail) {
			c.tail, p = append(c.tail, p[0]), p[1:]
		}
		if !utf8.FullRune(c.tail) {
			return n, nil
		}
		if r, size := utf8.DecodeRune(c.tail); r == utf8.RuneError && size <= 1 {
			c.failed = true
			return n, nil
		}
		c.tail = c.tail[:0]
	}
	cut := len(p)
	for i := len(p) - 1; i >= 0 && i >= len(p)-utf8.UTFMax; i-- {
		if utf8.RuneStart(p[i]) {
			if !utf8.FullRune(p[i:]) {
				cut = i
			}
			break
		}
	}
	if !utf8.Valid(p[:cut]) {
		c.failed = true
		return n, nil
	}
	c.tail = append(c.tail, p[cut:]...)
	return n, nil
}

// Text reports whether everything written was UTF-8 text without a NUL byte.
func (c *TextCheck) Text() bool {
	return !c.failed && len(c.tail) == 0
}
