// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// artifactCalls are the server and sandbox calls publish_artifact and the Drive write tools make, with the attempt
// already given.
type artifactCalls struct {
	cardCalls
	// read gives send a file the agent names, as the person's OS user; nil when the host's sandbox can't
	read func(ctx context.Context, path string, send func(size int64, body io.Reader) error) error
}

// fileCard adds to a card's ask the host's file a call of input names, at path, as read gives it; noRead is the answer
// of a host whose sandbox can't read one.
func (c artifactCalls) fileCard(path func(input json.Value) *string, noRead string, fail func(error) error) func(context.Context, json.Value, *agent.ToolCardAsk) error {
	return func(ctx context.Context, input json.Value, ask *agent.ToolCardAsk) error {
		p := path(input)
		if p == nil {
			return nil
		} else if c.read == nil {
			return errors.New(noRead)
		}
		err := c.read(ctx, *p, func(_ int64, body io.Reader) error {
			sum := sha256.New()
			n, err := io.Copy(sum, body)
			ask.Content = &agent.CardContent{SHA256: hex.EncodeToString(sum.Sum(nil)), Size: n}
			return err
		})
		if err != nil {
			return fail(err)
		}
		return nil
	}
}

// sendFile sends req with the host's file at path as its body, as read gives it.
func (c artifactCalls) sendFile(ctx context.Context, req agent.LeaseRequest, path *string, out any) error {
	if path == nil || c.read == nil {
		return errNotApproved // its card read no file
	}
	return c.read(ctx, *path, func(size int64, body io.Reader) error {
		watched := &readErr{r: body}
		err := c.send(ctx, req, size, watched, out)
		if file, ok := errors.AsType[*ArtifactFileError](watched.err); ok {
			return file // the file's own fault, rather than the request it cut short
		}
		return err
	})
}

const artifactDescription = "Publishes a file for the person to keep, such as a report, a plan, a diagram or a page, as an artifact of this task: it appears on the task and in the repository's Drive, outside git, and is never committed. Any type; publishing the same name again adds a revision, and title, when given, names it for people. Publish what the person should keep, not scratch output. HTML pages are shown in a sandbox with no network, so inline every script, style and image (data: URLs)."

// artifactTools offers publish_artifact when the server takes artifacts: from content, and by path when the host's
// sandbox reads files as the person.
func artifactTools(lease *agent.Lease, c artifactCalls) []Tool {
	if !lease.ArtifactsTools {
		return nil
	}
	var mu sync.Mutex
	published := 0
	desc, schema := artifactDescription+" Give its text as content.", `{"type":"object","properties":{"name":{"type":"string","description":"its path among this task's artifacts, such as report.md or diagrams/flow.svg"},"title":{"type":"string","maxLength":255},"content":{"type":"string","description":"the file's text, as written"}},"required":["name","content"],"additionalProperties":false}`
	if c.read != nil {
		desc = artifactDescription + " Give exactly one of content, its text as written (Markdown, HTML, SVG, text, CSV, JSON), and path, a file to publish as it is (relative to your checkout's top folder, or absolute), such as an image or a PDF."
		schema = `{"type":"object","properties":{"name":{"type":"string","description":"its path among this task's artifacts, such as report.md or diagrams/flow.svg"},"title":{"type":"string","maxLength":255},"content":{"type":"string","description":"the file's text, as written"},"path":{"type":"string","description":"a file to publish as it is"}},"required":["name"],"additionalProperties":false}`
	}
	type publishInput struct {
		Name    string  `json:"name"`
		Title   string  `json:"title"`
		Content *string `json:"content"`
		Path    *string `json:"path"`
	}
	return []Tool{{
		Name: "publish_artifact",
		Card: c.card("publish_artifact", c.fileCard(func(input json.Value) *string {
			var in publishInput
			_ = json.Unmarshal(input, &in)
			return in.Path
		}, "this host can't publish a file by path: give its text as content", artifactErr)),
		Description: desc,
		InputSchema: json.Value(schema),
		Call: func(ctx context.Context, input json.Value) (string, error) {
			var in publishInput
			_ = json.Unmarshal(input, &in) // its card read it
			req, err := cardRequest(ctx)
			if err != nil {
				return "", err
			}
			mu.Lock()
			if published >= agent.ArtifactPublishesMax {
				mu.Unlock()
				return "", fmt.Errorf("an attempt publishes at most %d times", agent.ArtifactPublishesMax)
			}
			published++
			mu.Unlock()
			var answer agent.ArtifactAnswer
			if in.Content != nil {
				err = c.send(ctx, req, int64(len(*in.Content)), strings.NewReader(*in.Content), &answer)
			} else {
				err = c.sendFile(ctx, req, in.Path, &answer)
			}
			if err != nil {
				mu.Lock()
				published--
				mu.Unlock()
				return "", artifactErr(err)
			}
			b, err := json.Marshal(answer)
			if err != nil {
				return "", err
			}
			what := fmt.Sprintf("Published %s, revision %d", answer.Path, answer.Revision)
			if answer.Unchanged {
				what = fmt.Sprintf("%s already held this content as its revision %d; nothing new was added", answer.Path, answer.Revision)
			}
			return what + ". It shows on the task and in the repository's Drive.\n" + string(b), nil
		},
	}}
}

// readErr keeps the first error its reader gave besides io.EOF.
type readErr struct {
	r   io.Reader
	err error
}

func (w *readErr) Read(p []byte) (int, error) {
	n, err := w.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && w.err == nil {
		w.err = err
	}
	return n, err
}

// artifactErr says why a publish failed, in words for the model that pass on the server's or the file's refusal but
// never the server's address, a host's paths or a program's output.
func artifactErr(err error) error {
	e, refused := errors.AsType[*APIError](err)
	file, isFile := errors.AsType[*ArtifactFileError](err)
	switch {
	case isFile:
		return errors.New(file.Msg)
	case refused && e.Status == http.StatusNotFound && e.Code == "http":
		return errors.New("not available: this Anorak server doesn't take artifacts")
	case IsFenced(err), errors.Is(err, errNoSuchAttempt):
		return errors.New("the turn's lease has ended")
	case refused && e.Status < 500:
		return errors.New(cmp.Or(e.Message, "the server refused the artifact"))
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("the upload took too long; the file may be too large to publish in a turn")
	}
	return errors.New("the artifact couldn't be published now; try again later")
}
