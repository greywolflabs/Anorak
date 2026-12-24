// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package debian

import (
	"io"
	"strconv"
	"strings"

	"gitea.dev/modules/util"
)

// arReader reads the members of an ar archive, the outer format of a .deb (deb(5)); it replaces
// github.com/blakesmith/ar, whose reader panics on a negative member size (GO-2026-6905, no fixed version)
type arReader struct {
	r       io.Reader
	member  *io.LimitedReader
	pad     bool // an odd-sized member is followed by one padding byte
	started bool
}

var errInvalidAr = util.NewInvalidArgumentErrorf("invalid ar archive")

func newArReader(r io.Reader) *arReader {
	return &arReader{r: r}
}

// Next skips what is left of the current member and returns the next one's name, or io.EOF after the last
func (a *arReader) Next() (string, error) {
	if !a.started {
		magic := make([]byte, 8)
		if _, err := io.ReadFull(a.r, magic); err != nil || string(magic) != "!<arch>\n" {
			return "", errInvalidAr
		}
		a.started = true
	} else if a.member != nil {
		if _, err := io.Copy(io.Discard, a.member); err != nil {
			return "", err
		}
		if a.member.N > 0 {
			return "", errInvalidAr
		}
		if a.pad {
			if _, err := io.ReadFull(a.r, make([]byte, 1)); err != nil {
				return "", errInvalidAr
			}
		}
	}

	var hdr [60]byte
	if _, err := io.ReadFull(a.r, hdr[:]); err != nil {
		if err == io.EOF {
			return "", io.EOF
		}
		return "", errInvalidAr
	}
	size, err := strconv.ParseInt(strings.TrimSpace(string(hdr[48:58])), 10, 64)
	if string(hdr[58:]) != "`\n" || err != nil || size < 0 {
		return "", errInvalidAr
	}
	a.member = &io.LimitedReader{R: a.r, N: size}
	a.pad = size%2 == 1
	return strings.TrimRight(string(hdr[:16]), " "), nil
}

// Read reads the current member's data
func (a *arReader) Read(p []byte) (int, error) {
	if a.member == nil {
		return 0, io.EOF
	}
	return a.member.Read(p)
}
