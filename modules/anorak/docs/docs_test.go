// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package docs

import (
	"archive/zip"
	"bytes"
	"fmt"
	"hash/crc32"
	"slices"
	"strings"
	"testing"

	"gitea.dev/modules/typesniffer"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizePath(t *testing.T) {
	p, err := NormalizePath("/Notes/Café.md/")
	require.NoError(t, err)
	assert.Equal(t, Path{Folder: "Notes", Name: "Café.md"}, p, "NFC, one leading and trailing slash trimmed")
	assert.Equal(t, "notes/café.md", p.Lower())
	p, err = NormalizePath("readme.md")
	require.NoError(t, err)
	assert.Equal(t, Path{Name: "readme.md"}, p)

	deep := strings.Repeat("a/", MaxDepth) + "b.md"
	_, err = NormalizePath(deep)
	require.NoError(t, err)
	for _, bad := range []string{
		"", "/", "a//b.md", "a/./b.md", "../b.md", `a\b.md`, "a/b\x00.md", "a/b\x7f.md", " b.md", "a /b.md", "b.md\t",
		"a/" + deep, strings.Repeat("x", MaxSegmentLength+1), strings.Repeat(strings.Repeat("x", 200)+"/", 3) + "b", "\xff.md",
	} {
		_, err := NormalizePath(bad)
		assert.ErrorIs(t, err, ErrPath, "%q", bad)
	}
}

func zipOf(t *testing.T, comment string, names ...string) []byte {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, name := range names {
		if name == "mimetype" { // stored first with its size in the header, as OpenDocument requires
			data := []byte("application/vnd.oasis.opendocument.text")
			f, err := w.CreateRaw(&zip.FileHeader{Name: name, Method: zip.Store, CRC32: crc32.ChecksumIEEE(data), CompressedSize64: uint64(len(data)), UncompressedSize64: uint64(len(data))})
			require.NoError(t, err)
			_, err = f.Write(data)
			require.NoError(t, err)
			continue
		}
		f, err := w.Create(name)
		require.NoError(t, err)
		_, err = f.Write([]byte("<x/>"))
		require.NoError(t, err)
	}
	require.NoError(t, w.SetComment(comment))
	require.NoError(t, w.Close())
	return buf.Bytes()
}

func detect(kind Kind, name string, content []byte, allowed []string) (string, error) {
	d, err := NewDetector(kind, name, content[:min(len(content), typesniffer.SniffContentSize)], allowed)
	if err != nil {
		return "", err
	}
	_, _ = d.Write(content)
	return d.Result()
}

func TestDetect(t *testing.T) {
	pdf := []byte("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	docx := zipOf(t, "", "[Content_Types].xml", "_rels/.rels", "word/document.xml")
	tar := make([]byte, 1024)
	copy(tar, "notes.txt")
	copy(tar[257:], "ustar\x0000")
	longNames := []string{"[Content_Types].xml"}
	for i := range 5000 {
		longNames = append(longNames, fmt.Sprintf("word/media/%0200d.png", i))
	}
	badOffset := slices.Clone(docx)
	badOffset[len(badOffset)-6]++
	mp3Frame := []byte("\xff\xfb\x90\x64\x00\x00\x00\x00\x00\x00")
	ole := []byte("\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1\x00\x00\x00\x00")
	for _, tc := range []struct {
		name    string
		content []byte
		want    string
	}{
		{"spec.pdf", pdf, "application/pdf"},
		{"logo.pdf", png, "image/png"},
		{"README.md", []byte("<p align=\"center\"><img src=\"logo.png\"></p>\n\n# Title\n"), "text/markdown"},
		{"data.csv", []byte("a,b\n1,2\n"), "text/plain"},
		{"fake.pdf", []byte("not a pdf"), "text/plain"},
		{"latin1.txt", []byte("caf\xe9"), "application/octet-stream"},
		{"page.html", []byte("<!DOCTYPE html><html><body>hi</body></html>"), "text/html"},
		{"logo.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), "image/svg+xml"},
		{"blob.bin", []byte("\x00\x01\x02\x03binary"), "application/octet-stream"},
		{"empty.png", nil, "text/plain"},
		{"report.docx", docx, TypeWord},
		{"sheet.xlsx", zipOf(t, "", "[Content_Types].xml", "xl/workbook.xml"), TypeExcel},
		{"slides.pptx", zipOf(t, "", "[Content_Types].xml", "ppt/presentation.xml"), TypePowerPoint},
		{"renamed.zip", docx, TypeWord},
		{"report.docx", zipOf(t, "", "word/document.xml"), "application/zip"},
		{"mixed.docx", zipOf(t, "", "[Content_Types].xml", "word/document.xml", "xl/workbook.xml"), "application/zip"},
		{"commented.docx", zipOf(t, "PK\x05\x06"+strings.Repeat("\x00", 18)+"tail", "[Content_Types].xml", "word/document.xml"), TypeWord},
		{"offset.docx", badOffset, "application/zip"},
		{"huge.docx", zipOf(t, "", longNames...), "application/zip"},
		{"notes.odt", zipOf(t, "", "mimetype", "content.xml"), "application/vnd.oasis.opendocument.text"},
		{"huge.odt", []byte("PK\x03\x04\x14\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\xff\xff\xff\xff\xff\xff\xff\xff\x08\x00\x00\x00mimetypeapplication"), "application/zip"},
		{"old.doc", ole, "application/msword"},
		{"setup.msi", ole, "application/octet-stream"},
		{"song.flac", []byte("fLaC\x00\x00\x00\x22\x10\x00"), "audio/flac"},
		{"song.mp3", []byte("ID3\x04\x00\x00\x00\x00\x00\x00\xff\xfb"), "audio/mpeg"},
		{"song.mp3", mp3Frame, "audio/mpeg"},
		{"song.bin", mp3Frame, "application/octet-stream"},
		{"song.aac", []byte("\xff\xf1\x50\x80\x00\x1f\xfc"), "audio/aac"},
		{"song.m4a", []byte("\x00\x00\x00\x20ftypM4A \x00\x00\x00\x00M4A mp42isom\x00\x00\x00\x00"), "audio/mp4"},
		{"clip.mp4", []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"), "video/mp4"},
		{"clip.mov", []byte("\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00qt  "), "video/quicktime"},
		{"old.mov", []byte("\x00\x00\x00\x08wide\x00\x00\x00\x10mdat"), "video/quicktime"},
		{"old.bin", []byte("\x00\x00\x00\x08wide\x00\x00\x00\x10mdat"), "application/octet-stream"},
		{"clip.webm", []byte("\x1a\x45\xdf\xa3\x9f\x42\x86\x81\x01"), "video/webm"},
		{"voice.opus", []byte("OggS\x00\x02\x00\x00\x00\x00\x00\x00\x00\x00OpusHead"), "audio/ogg"},
		{"sound.wav", []byte("RIFF\x24\x00\x00\x00WAVEfmt \x10\x00\x00\x00"), "audio/wave"},
		{"backup.7z", []byte("7z\xbc\xaf\x27\x1c\x00\x04"), "application/x-7z-compressed"},
		{"backup.tar.xz", []byte("\xfd7zXZ\x00\x00\x04"), "application/x-xz"},
		{"backup.tar.bz2", []byte("BZh91AY&SY\x00\x01"), "application/x-bzip2"},
		{"backup.tar.zst", []byte("\x28\xb5\x2f\xfd\x00\x58"), "application/zstd"},
		{"backup.tar", tar, "application/x-tar"},
	} {
		for _, kind := range []Kind{KindDoc, KindArtifact} {
			got, err := detect(kind, tc.name, tc.content, nil)
			if assert.NoError(t, err, "%s %s", kind, tc.name) {
				assert.Equal(t, tc.want, got, "%s %s", kind, tc.name)
			}
		}
	}

	plainZip := zipOf(t, "", "a.txt")
	for _, tc := range []struct {
		name    string
		content []byte
		allowed string
		refused bool
	}{
		{"report.docx", docx, "application/zip", true},
		{"report.docx", docx, TypeWord, false},
		{"files.zip", plainZip, TypeWord, true},
		{"files.zip", plainZip, "application/zip", false},
		{"notes.txt", []byte("plain"), "text/plain", false},
		{"notes.txt", []byte("plain"), "application/octet-stream", true},
		{"latin1.txt", []byte("caf\xe9"), "text/plain", true},
		{"latin1.txt", []byte("caf\xe9"), "application/octet-stream", false},
	} {
		_, err := detect(KindDoc, tc.name, tc.content, []string{tc.allowed})
		if tc.refused {
			assert.ErrorIs(t, err, ErrType, "%s with %s allowed", tc.name, tc.allowed)
		} else {
			assert.NoError(t, err, "%s with %s allowed", tc.name, tc.allowed)
		}
		_, err = detect(KindArtifact, tc.name, tc.content, []string{tc.allowed})
		assert.NoError(t, err, "artifacts take any type")
	}
	_, err := NewDetector(KindDoc, "logo.png", png, []string{"text/plain"})
	assert.ErrorIs(t, err, ErrType, "refused from the first bytes when they settle it")
}

func TestFamily(t *testing.T) {
	for mediaType, family := range map[string]string{
		"text/markdown": "markdown", "image/svg+xml": "image", TypeWord: "document", "application/vnd.ms-excel": "spreadsheet",
		"application/vnd.oasis.opendocument.presentation": "presentation", "audio/mpeg": "audio", "video/webm": "video",
		"application/x-gzip": "archive", "application/octet-stream": "",
	} {
		assert.Equal(t, family, Family(mediaType), mediaType)
	}
}

func TestTextCheck(t *testing.T) {
	check := func(chunks ...string) bool {
		c := &TextCheck{}
		for _, chunk := range chunks {
			_, _ = c.Write([]byte(chunk))
		}
		return c.Text()
	}
	assert.True(t, check("\xef\xbb\xbfh\xc3", "\xa9llo \xe2\x82", "\xac \xf0\x9f", "", "\x98\x80"), "a BOM and characters split across writes")
	assert.True(t, check())
	assert.False(t, check("text", " then \x00"), "a NUL after the head")
	assert.False(t, check("text", " then \xff"), "invalid UTF-8 after the head")
	assert.False(t, check("cut off \xe2\x82"), "a character the file ends in")
	assert.False(t, check("\xe2", "A"), "a split character that doesn't continue")
	assert.False(t, check("\xfe\xff\x00h"), "UTF-16")
}
