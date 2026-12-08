// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"bufio"
	"compress/zlib"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	packCommit = 1
	packBlob   = 3
	packTag    = 4
	packOfs    = 6
	packRef    = 7
)

// BundleCreateConfig is the git configuration a host exports saved work with, `git -c <each> bundle create`: git may
// otherwise copy deltas that name their base by ID from a bitmapped pack, which CheckPackSizes refuses.
var BundleCreateConfig = []string{"pack.allowPackReuse=false"}

// ErrPackObjectTooLarge is a pack object over CheckPackSizes's limit; any other error is a broken or refused pack.
var ErrPackObjectTooLarge = errors.New("an object larger than allowed")

// CheckPackSizes walks a pack, as a bundle holds after its header, before git reads it, and refuses one with an
// object git would have to hold in memory that is larger than maxObject: a commit, tree or tag, a delta's result, or
// the object a delta applies to, by its real size, not the size the delta claims. Blobs no delta applies to are left
// to git, which streams them. Deltas must name their base by offset, as git bundle writes them with
// BundleCreateConfig; a delta naming its base by ID could point at any object, so it is refused. Every object must inflate to exactly its declared size,
// and the pack must end with its checksum. It reads until ctx is done, and keeps one size per object.
func CheckPackSizes(ctx context.Context, r io.Reader, hashLen int, maxObject int64) error {
	var read int64
	br := bufio.NewReaderSize(readFunc(func(p []byte) (int, error) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		n, err := r.Read(p)
		read += int64(n)
		return n, err
	}), 64*1024)
	offset := func() int64 { return read - int64(br.Buffered()) }
	var head [12]byte
	if _, err := io.ReadFull(br, head[:]); err != nil || string(head[:4]) != "PACK" {
		if err := ctx.Err(); err != nil {
			return err
		}
		return errors.New("the bundle holds no pack")
	}
	if v := binary.BigEndian.Uint32(head[4:8]); v != 2 && v != 3 {
		return fmt.Errorf("an unknown pack version %d", v)
	}
	sizes := map[int64]int64{} // each object's offset to the size it expands to
	tooLarge := func(i uint32, what string, n int64) error {
		return fmt.Errorf("%w: pack object %d's %s is %d bytes, more than the %d allowed", ErrPackObjectTooLarge, i, what, n, maxObject)
	}
	for i := range binary.BigEndian.Uint32(head[8:12]) {
		start := offset()
		typ, size, base, err := readPackEntryHeader(br, start)
		if err != nil {
			return fmt.Errorf("pack object %d: %w", i, err)
		}
		if typ != packBlob && size > maxObject {
			return tooLarge(i, "data", size)
		}
		z, err := zlib.NewReader(br)
		if err != nil {
			return fmt.Errorf("pack object %d: %w", i, err)
		}
		var inflated int64
		limited := io.LimitReader(z, size+1)
		data := bufio.NewReader(readFunc(func(p []byte) (int, error) {
			n, err := limited.Read(p)
			inflated += int64(n)
			return n, err
		}))
		expands := size
		if typ == packOfs {
			baseSize, known := sizes[base]
			if !known {
				return fmt.Errorf("pack object %d is a delta whose base isn't an earlier object", i)
			}
			claimed, err1 := readDeltaSize(data)
			result, err2 := readDeltaSize(data)
			switch {
			case err1 != nil || err2 != nil:
				return fmt.Errorf("pack object %d is a broken delta", i)
			case baseSize > maxObject:
				return tooLarge(i, "base", baseSize)
			case claimed != uint64(baseSize):
				return fmt.Errorf("pack object %d is a delta that claims the wrong base size", i)
			case result > uint64(maxObject):
				return tooLarge(i, "result", int64(result))
			}
			expands = int64(result)
		}
		_, err = io.Copy(io.Discard, data)
		if err == nil {
			err = z.Close()
		}
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return fmt.Errorf("pack object %d: %w", i, err)
		}
		if inflated != size {
			return fmt.Errorf("pack object %d doesn't inflate to its declared size", i)
		}
		sizes[start] = expands
	}
	trailer := make([]byte, hashLen+1)
	if n, _ := io.ReadFull(br, trailer); n != hashLen {
		return errors.New("the pack doesn't end with its checksum")
	}
	return ctx.Err()
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

func readPackEntryHeader(br *bufio.Reader, start int64) (typ int, size, base int64, err error) {
	b, err := br.ReadByte()
	if err != nil {
		return 0, 0, 0, err
	}
	typ, size = int(b>>4&7), int64(b&15)
	for shift := 4; b&0x80 != 0; shift += 7 {
		if shift > 56 {
			return 0, 0, 0, errors.New("an object size too large")
		}
		if b, err = br.ReadByte(); err != nil {
			return 0, 0, 0, err
		}
		size |= int64(b&0x7f) << shift
	}
	switch {
	case typ == packOfs:
		// git's offset encoding: each continuation adds one before shifting
		if b, err = br.ReadByte(); err != nil {
			return 0, 0, 0, err
		}
		back := int64(b & 0x7f)
		for i := 0; b&0x80 != 0; i++ {
			if b, err = br.ReadByte(); err != nil || i > 8 {
				return 0, 0, 0, errors.New("a broken delta offset")
			}
			back = (back+1)<<7 | int64(b&0x7f)
		}
		if back <= 0 || back > start {
			return 0, 0, 0, errors.New("a delta offset outside the pack")
		}
		return typ, size, start - back, nil
	case typ == packRef:
		return 0, 0, 0, errors.New("a delta naming its base by ID, which a bundle git writes doesn't hold")
	case typ < packCommit || typ > packTag:
		return 0, 0, 0, fmt.Errorf("an unknown object type %d", typ)
	}
	return typ, size, 0, nil
}

func readDeltaSize(r io.ByteReader) (uint64, error) {
	var n uint64
	for shift := 0; ; shift += 7 {
		if shift > 63 {
			return 0, errors.New("a delta size too large")
		}
		b, err := r.ReadByte()
		if err != nil {
			return 0, errors.New("a broken delta")
		}
		n |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			return n, nil
		}
	}
}
