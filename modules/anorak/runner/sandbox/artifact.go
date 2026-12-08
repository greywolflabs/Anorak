// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
)

// Files publish_artifact publishes by path, read by the
// launcher's artifact-read as the person's OS user, so an agent publishes only what its account could read itself.

// ArtifactReadRequest names the file artifact-read streams: a path relative to the workspace's folder, or absolute.
type ArtifactReadRequest struct {
	Repo int64               `json:"repo"`
	Kind agent.WorkspaceKind `json:"kind"`
	Task int64               `json:"task"`
	Path string              `json:"path"`
	Max  int64               `json:"max"`
}

// ArtifactReadHeader heads artifact-read's answer: a refusal for the model, or the file's size, its bytes following and
// then an ArtifactReadEnd line.
type ArtifactReadHeader struct {
	Size  int64  `json:"size"`
	Error string `json:"error,omitempty"`
}

// ArtifactReadEnd follows the bytes: empty Error when they are the whole file as it was opened.
type ArtifactReadEnd struct {
	Error string `json:"error,omitempty"`
}

const artifactChanged = "the file changed size while it was read: publish it again once it is written"

// afterArtifactHeader lets a test change the file once its size is sent.
var afterArtifactHeader func()

// artifactReach is the file a publish by path reads: any file the person's OS account can read, a relative path from
// the workspace's folder.
func artifactReach(workspace, p string) (string, error) {
	if p == "" || strings.ContainsRune(p, 0) {
		return "", errors.New("give a file's path")
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(workspace, p)
	}
	return filepath.Clean(p), nil
}

// artifactRead streams a file for publish_artifact: a regular file, opened once, its size from that open file, refused
// over req.Max, and failed in its end line when it changes size while read.
func (l layout) artifactRead(ctx context.Context, req *ArtifactReadRequest, stdout io.Writer) error {
	line := func(v any) error {
		b, err := json.Marshal(v)
		if err == nil {
			_, err = stdout.Write(append(b, '\n'))
		}
		return err
	}
	refuse := func(msg string) error { return line(ArtifactReadHeader{Error: msg}) }
	task := req.Task
	if req.Kind == agent.WorkspaceProjectFolder {
		task = 0
	}
	p, err := artifactReach(l.workspace(req.Repo, req.Kind, task), req.Path)
	if err != nil {
		return refuse(err.Error())
	}
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0) // a FIFO never holds the open
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return refuse("no such file")
	case errors.Is(err, fs.ErrPermission):
		return refuse("your account can't read that file")
	case err != nil:
		return refuse("the file can't be opened")
	}
	defer f.Close()
	fi, err := f.Stat()
	switch {
	case err != nil:
		return err
	case !fi.Mode().IsRegular():
		return refuse("not a regular file: give a file, not a folder, a device or a pipe")
	case fi.Size() > req.Max:
		return refuse(fmt.Sprintf("the file is %d bytes, larger than the %d the server takes", fi.Size(), req.Max))
	}
	size := fi.Size()
	if err := line(ArtifactReadHeader{Size: size}); err != nil {
		return err
	}
	if afterArtifactHeader != nil {
		afterArtifactHeader()
	}
	if _, err := io.CopyN(stdout, ctxReader{ctx, f}, size); errors.Is(err, io.EOF) {
		return line(ArtifactReadEnd{Error: artifactChanged})
	} else if err != nil {
		return err
	}
	var one [1]byte
	if n, _ := f.Read(one[:]); n > 0 {
		return line(ArtifactReadEnd{Error: artifactChanged})
	}
	if now, err := f.Stat(); err != nil || now.Size() != size {
		return line(ArtifactReadEnd{Error: artifactChanged})
	}
	return line(ArtifactReadEnd{})
}

// ctxReader stops reading once its context ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// ReadArtifact streams a file the lease's person may read to send, see runner.ArtifactReader: read by the launcher as the
// person the config maps now, from the lease's workspace while it is the lease's. send's body ends only once the
// launcher said its bytes are the whole file, and fails otherwise, so a changed file is never published.
func (u *UnixUser) ReadArtifact(ctx context.Context, lease *agent.Lease, path string, maxSize int64, send func(size int64, body io.Reader) error) error {
	if u.records == nil {
		return errors.New("the sandbox keeps no records to read with")
	}
	key, err := u.leaseKey(lease)
	if err != nil {
		return err
	}
	rec, has, err := u.records.load(key)
	if err != nil {
		return err
	}
	if !has || rec.State != StateReady || rec.Attempt != lease.Attempt || rec.LeaseGen != lease.Gen || rec.Removal != nil {
		return errors.New("the lease's workspace isn't ready for it, or a removal holds it")
	}
	line, err := json.Marshal(ArtifactReadRequest{Repo: key.Repo, Kind: key.Kind, Task: key.Task, Path: path, Max: maxSize})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := u.command(ctx, key.OSUser, key.Person, "artifact-read")
	var errOut bytes.Buffer
	cmd.Stdin, cmd.Stderr = bytes.NewReader(append(line, '\n')), &errOut
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	waited := false
	wait := func() error {
		waited = true
		if err := cmd.Wait(); err != nil {
			return fmt.Errorf("sandbox artifact-read: %w: %s", err, strings.TrimSpace(errOut.String()))
		}
		return nil
	}
	defer func() {
		if !waited { // the send ended before the file did: a launcher blocked writing stops on the closed pipe
			cancel()
			_ = stdout.Close()
			_ = wait()
		}
	}()
	out := bufio.NewReader(stdout)
	var head ArtifactReadHeader
	if err := readJSONLine(out, &head); err != nil {
		return errors.Join(err, wait())
	}
	if head.Error != "" {
		return errors.Join(&runner.ArtifactFileError{Msg: head.Error}, wait())
	}
	if head.Size < 0 || head.Size > maxSize {
		return fmt.Errorf("sandbox artifact-read declared %d bytes", head.Size)
	}
	return send(head.Size, &artifactBody{r: out, left: head.Size, end: func() error {
		var end ArtifactReadEnd
		err := readJSONLine(out, &end)
		if err == nil && end.Error != "" {
			err = &runner.ArtifactFileError{Msg: end.Error}
		}
		return errors.Join(err, wait())
	}})
}

func readJSONLine(r *bufio.Reader, v any) error {
	line, err := r.ReadSlice('\n')
	if err != nil {
		return fmt.Errorf("sandbox artifact-read answered no line: %w", err)
	}
	return json.Unmarshal(line, v)
}

// artifactBody gives the declared bytes, then ends with io.EOF only once end says they are the whole file.
type artifactBody struct {
	r    io.Reader
	left int64
	end  func() error
	err  error
}

func (b *artifactBody) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	if b.left == 0 {
		b.err = io.EOF
		if err := b.end(); err != nil {
			b.err = err
		}
		return 0, b.err
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.r.Read(p)
	b.left -= int64(n)
	if errors.Is(err, io.EOF) && b.left > 0 {
		err = io.ErrUnexpectedEOF
	}
	if err != nil && !errors.Is(err, io.EOF) {
		b.err = err
	}
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return n, err
}
