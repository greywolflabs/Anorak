// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"time"

	"gitea.dev/modules/anorak/agent"
)

var (
	// ErrPictureNoFile is a picture that isn't open on its host any more, or holds no such download.
	ErrPictureNoFile = errors.New("the picture has no such file")
	// ErrPictureNoChooser is a picture whose app's file picker closed.
	ErrPictureNoChooser = errors.New("the app's file picker closed")
	// ErrPictureFull is a picture holding as many uploads as it takes.
	ErrPictureFull = errors.New("the picture holds as many uploads as it takes")
)

// fileConn is a picture file's connection: every read or write within agent.PictureFileIdle of the last, and all
// of them within agent.PictureFileWithin.
type fileConn struct {
	c   *PreviewConn
	end time.Time
}

func newFileConn(c *PreviewConn) *fileConn {
	return &fileConn{c: c, end: time.Now().Add(agent.PictureFileWithin)}
}

func (f *fileConn) next() time.Time {
	if idle := time.Now().Add(agent.PictureFileIdle); idle.Before(f.end) {
		return idle
	}
	return f.end
}

func (f *fileConn) Read(b []byte) (int, error) {
	_ = f.c.SetReadDeadline(f.next())
	return f.c.Read(b)
}

func (f *fileConn) Write(b []byte) (int, error) {
	_ = f.c.SetWriteDeadline(f.next())
	return f.c.Write(b)
}

func (f *fileConn) Close() error { return f.c.Close() }

func dialPictureFile(ctx context.Context, req PreviewRequest) (*fileConn, error) {
	ctx, cancel := context.WithTimeout(ctx, PreviewRedeemTimeout)
	defer cancel()
	conn, err := DialPreview(ctx, req)
	if refused, ok := errors.AsType[*PreviewRefusedError](err); ok && refused.Code == agent.PreviewNoApp {
		return nil, ErrPictureNoFile
	}
	if err != nil {
		return nil, err
	}
	return newFileConn(conn), nil
}

// PictureFile is a file a picture's app downloaded, as its host sends it: the caller reads its bytes and closes it.
type PictureFile struct {
	io.Reader
	io.Closer
	Name string
	Size int64
}

// ReadPictureFile opens a file a picture's app downloaded, on its host, for the picture's person, whom the caller
// checked. A read past PictureFileIdle, or a host that sends less than its size, breaks off.
func ReadPictureFile(ctx context.Context, hostID, person int64, pic, file string) (*PictureFile, error) {
	conn, err := dialPictureFile(ctx, PreviewRequest{Host: hostID, Person: person, PictureFile: agent.PictureDownloadRequest, Pic: pic, File: file})
	if err != nil {
		return nil, err
	}
	var head [10]byte
	if _, err := io.ReadFull(conn, head[:]); err != nil {
		conn.Close()
		return nil, err
	}
	size, name := binary.BigEndian.Uint64(head[:8]), make([]byte, binary.BigEndian.Uint16(head[8:]))
	if _, err := io.ReadFull(conn, name); err != nil {
		conn.Close()
		return nil, err
	}
	if size > agent.MaxPictureFile || !agent.ValidFileName(string(name)) {
		conn.Close()
		return nil, ErrPictureNoFile
	}
	return &PictureFile{Reader: io.LimitReader(conn, int64(size)), Closer: conn, Name: string(name), Size: int64(size)}, nil //nolint:gosec // bounded above
}

// SendPictureFile gives a picture's open file picker, chooser, a file the person chose: name, of size bytes read
// from body. It answers the upload's ID once the host has every byte.
func SendPictureFile(ctx context.Context, hostID, person int64, pic, chooser, name string, size int64, body io.Reader) (string, error) {
	conn, err := dialPictureFile(ctx, PreviewRequest{
		Host: hostID, Person: person, PictureFile: agent.PictureUploadRequest, Pic: pic, File: chooser, Name: name, Size: size,
	})
	if err != nil {
		return "", err
	}
	sent := make(chan error, 1)
	go func() {
		_, err := io.CopyN(conn, body, size)
		if err == nil {
			err = conn.c.CloseWrite()
		}
		sent <- err
	}()
	answer, err := io.ReadAll(io.LimitReader(conn, 64))
	conn.Close() // a host that answered early, or broke off, drops what it took; body isn't read past this call
	werr := <-sent
	switch id := string(answer); {
	case err != nil:
		return "", err
	case id == agent.PictureUploadNoChooser:
		return "", ErrPictureNoChooser
	case id == agent.PictureUploadFull:
		return "", ErrPictureFull
	case agent.ValidPictureID(id):
		return id, nil // the host has every byte
	case werr != nil:
		return "", werr
	}
	return "", io.ErrUnexpectedEOF
}
