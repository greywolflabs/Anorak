// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// A terminal attachment carries frames both ways: a byte of
// type, the payload's length as a big-endian uint32, and the payload. Terminal bytes never go into an event.

// TerminalFrameType is what a terminal frame carries.
type TerminalFrameType byte

const (
	TerminalData   TerminalFrameType = 1 // terminal bytes, either way, 1 to MaxTerminalData of them
	TerminalResize TerminalFrameType = 2 // to the terminal: rows and columns, each a big-endian uint16, 1 to MaxTerminalSize
	TerminalReady  TerminalFrameType = 3 // from the terminal: attached, with no payload
	TerminalClosed TerminalFrameType = 4 // from the terminal: why, a byte, then the client's exit status, a big-endian int32
)

const (
	MaxTerminalData = 32 * 1024
	MaxTerminalSize = 1000
)

// TerminalCloseReason is why an attachment closed.
type TerminalCloseReason byte

const (
	TerminalEnded    TerminalCloseReason = 1 // detached, or the window went
	TerminalOverflow TerminalCloseReason = 2 // one side fell too far behind, so it closed rather than drop bytes
	TerminalFailed   TerminalCloseReason = 3 // it couldn't go on, such as on a frame the protocol has no place for
	// TerminalReset is the window closed under it, for a save, a removal or a turn that changes the folder, which the
	// host says in place of TerminalEnded.
	TerminalReset TerminalCloseReason = 4
)

// TerminalFrame is one frame of a terminal attachment.
type TerminalFrame struct {
	Type       TerminalFrameType
	Data       []byte // TerminalData's
	Rows, Cols uint16 // TerminalResize's
	Reason     TerminalCloseReason
	Status     int32 // TerminalClosed's
}

// ErrTerminalFrame is a frame the protocol has no place for.
var ErrTerminalFrame = errors.New("not a terminal frame the protocol has")

func validTerminalSize(n uint16) bool { return n >= 1 && n <= MaxTerminalSize }

// WriteTerminalFrame writes one frame in a single write.
func WriteTerminalFrame(w io.Writer, f TerminalFrame) error {
	var payload []byte
	switch f.Type {
	case TerminalData:
		if len(f.Data) == 0 || len(f.Data) > MaxTerminalData {
			return fmt.Errorf("%w: %d bytes of data", ErrTerminalFrame, len(f.Data))
		}
		payload = f.Data
	case TerminalResize:
		if !validTerminalSize(f.Rows) || !validTerminalSize(f.Cols) {
			return fmt.Errorf("%w: a size of %d by %d", ErrTerminalFrame, f.Rows, f.Cols)
		}
		payload = binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(nil, f.Rows), f.Cols)
	case TerminalReady:
	case TerminalClosed:
		if f.Reason < TerminalEnded || f.Reason > TerminalReset {
			return fmt.Errorf("%w: closed for reason %d", ErrTerminalFrame, f.Reason)
		}
		payload = binary.BigEndian.AppendUint32([]byte{byte(f.Reason)}, uint32(f.Status))
	default:
		return fmt.Errorf("%w: type %d", ErrTerminalFrame, f.Type)
	}
	b := make([]byte, 5, 5+len(payload))
	b[0] = byte(f.Type)
	binary.BigEndian.PutUint32(b[1:], uint32(len(payload)))
	_, err := w.Write(append(b, payload...))
	return err
}

// ReadTerminalFrame reads one frame, refusing an unknown type or a length its type doesn't allow before it reads the
// payload. A clean end before a frame is io.EOF; one inside a frame is io.ErrUnexpectedEOF.
func ReadTerminalFrame(r io.Reader) (TerminalFrame, error) {
	var header [5]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return TerminalFrame{}, err
	}
	f := TerminalFrame{Type: TerminalFrameType(header[0])}
	n := binary.BigEndian.Uint32(header[1:])
	switch {
	case f.Type == TerminalData && (n == 0 || n > MaxTerminalData),
		f.Type == TerminalResize && n != 4,
		f.Type == TerminalReady && n != 0,
		f.Type == TerminalClosed && n != 5,
		f.Type < TerminalData || f.Type > TerminalClosed:
		return TerminalFrame{}, fmt.Errorf("%w: type %d with %d bytes", ErrTerminalFrame, f.Type, n)
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return TerminalFrame{}, err
	}
	switch f.Type {
	case TerminalData:
		f.Data = payload
	case TerminalResize:
		f.Rows, f.Cols = binary.BigEndian.Uint16(payload), binary.BigEndian.Uint16(payload[2:])
		if !validTerminalSize(f.Rows) || !validTerminalSize(f.Cols) {
			return TerminalFrame{}, fmt.Errorf("%w: a size of %d by %d", ErrTerminalFrame, f.Rows, f.Cols)
		}
	case TerminalClosed:
		f.Reason, f.Status = TerminalCloseReason(payload[0]), int32(binary.BigEndian.Uint32(payload[1:]))
		if f.Reason < TerminalEnded || f.Reason > TerminalReset {
			return TerminalFrame{}, fmt.Errorf("%w: closed for reason %d", ErrTerminalFrame, f.Reason)
		}
	}
	return f, nil
}

// EncodeTerminalFrame is f as one stream message.
func EncodeTerminalFrame(f TerminalFrame) ([]byte, error) {
	var b bytes.Buffer
	if err := WriteTerminalFrame(&b, f); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// DecodeTerminalFrame reads a stream message, which holds exactly one frame.
func DecodeTerminalFrame(msg []byte) (TerminalFrame, error) {
	r := bytes.NewReader(msg)
	f, err := ReadTerminalFrame(r)
	if err != nil || r.Len() != 0 {
		return TerminalFrame{}, fmt.Errorf("%w: a stream message of %d bytes", ErrTerminalFrame, len(msg))
	}
	return f, nil
}
