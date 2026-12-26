// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"encoding/binary"
	"errors"
	"io"

	"gitea.dev/modules/anorak/agent"

	"github.com/coder/websocket"
)

// sendPictureFile answers the server's ask for a file a picture's app downloaded (docs/anorak/agents.md, "Files,
// copied text and new windows"): its size, then its bytes, on the read's stream. Nothing of it is logged.
func (r *Runner) sendPictureFile(ctx, session context.Context, control *websocket.Conn, m *agent.TerminalControlMessage) {
	pb := r.previewBrowser()
	if pb == nil {
		r.appFailed(session, control, m, agent.PreviewError)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, agent.PictureFileWithin)
	defer cancel()
	f, name, size, err := pb.PictureDownload(m.Pic, m.Person, m.File)
	if err != nil {
		code := agent.PreviewError
		if errors.Is(err, ErrPictureNoFile) {
			code = agent.PreviewNoApp
		}
		r.appFailed(session, control, m, code)
		return
	}
	defer f.Close()
	stream, err := r.client.DialAppOutput(ctx, m.Req)
	if err != nil {
		r.log.Warn("dial a picture's download's stream", "code", agent.PreviewError)
		r.appFailed(session, control, m, agent.PreviewError)
		return
	}
	defer stream.CloseNow() //nolint:errcheck // best-effort close
	end := agent.NewPreviewSocketEnd(stream)
	write := func(b []byte) error {
		ctx, cancel := context.WithTimeout(ctx, agent.PictureFileIdle)
		defer cancel()
		return end.WriteFrame(ctx, b)
	}
	head := binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint64(nil, uint64(size)), uint16(len(name))) //nolint:gosec // a name is at most 255 bytes
	if write(append(head, name...)) != nil {
		return
	}
	buf := make([]byte, agent.MaxPreviewData)
	for sent := int64(0); sent < size; {
		n, err := f.Read(buf[:min(int64(len(buf)), size-sent)])
		if n > 0 {
			if write(buf[:n]) != nil {
				return
			}
			sent += int64(n)
		}
		if err != nil && sent < size {
			return // shorter than it was: the server's read breaks off
		}
	}
	if write(nil) == nil {
		rctx, cancel := context.WithTimeout(ctx, agent.PictureFileIdle)
		defer cancel()
		_, _ = end.ReadFrame(rctx) // the server closes it once it has it all
	}
}

// takePictureFile takes a file the person chose for a picture's open file picker from the read's stream into the
// picture's box, and answers the upload's ID, or why not, on it.
func (r *Runner) takePictureFile(ctx, session context.Context, control *websocket.Conn, m *agent.TerminalControlMessage) {
	pb := r.previewBrowser()
	if pb == nil {
		r.appFailed(session, control, m, agent.PreviewError)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, agent.PictureFileWithin)
	defer cancel()
	stream, err := r.client.DialAppOutput(ctx, m.Req)
	if err != nil {
		r.log.Warn("dial a picture's upload's stream", "code", agent.PreviewError)
		r.appFailed(session, control, m, agent.PreviewError)
		return
	}
	defer stream.CloseNow() //nolint:errcheck // best-effort close
	end := agent.NewPreviewSocketEnd(stream)
	body, feed := io.Pipe()
	go func() {
		for {
			rctx, cancel := context.WithTimeout(ctx, agent.PictureFileIdle)
			b, err := end.ReadFrame(rctx)
			cancel()
			if err != nil {
				feed.CloseWithError(err) // io.EOF once the server sent it all
				return
			}
			if _, err := feed.Write(b); err != nil {
				return
			}
		}
	}()
	id, err := pb.PictureUpload(m.Pic, m.Person, m.File, m.Name, m.Size, body)
	_ = body.CloseWithError(io.ErrClosedPipe)
	switch {
	case errors.Is(err, ErrPictureNoChooser), errors.Is(err, ErrPictureNoFile):
		id = agent.PictureUploadNoChooser
	case errors.Is(err, ErrPictureFull):
		id = agent.PictureUploadFull
	case err != nil:
		return // the server's read breaks off
	}
	wctx, cancel := context.WithTimeout(ctx, agent.PictureFileIdle)
	defer cancel()
	if end.WriteFrame(wctx, []byte(id)) == nil {
		_ = end.WriteFrame(wctx, nil)
	}
}
