// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// driveName names the Drive a scope means.
func driveName(mine bool) string {
	if mine {
		return "your own Drive"
	}
	return "this repository's Drive"
}

// driveWriteErr says why a Drive change failed, in words for the model that pass on the server's refusal but never its
// address, the attempt or a failure's details.
func driveWriteErr(err error) error {
	e, refused := errors.AsType[*APIError](err)
	file, isFile := errors.AsType[*ArtifactFileError](err)
	switch {
	case isFile:
		return errors.New(file.Msg)
	case refused && e.Status == http.StatusNotFound && e.Code == "http":
		return errors.New("not available: this Anorak server can't change the Drive")
	case IsFenced(err), errors.Is(err, errNoSuchAttempt):
		return errors.New("the turn's lease has ended")
	case refused && e.Status < 500:
		return errors.New(cmp.Or(e.Message, "the server refused the change"))
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("the upload took too long; the file may be too large to write in a turn")
	}
	return errors.New("the Drive couldn't be changed now; try again later")
}

// driveInput is a Drive write tool's input, as far as its call reads it.
type driveInput struct {
	Scope    string  `json:"scope"`
	Path     string  `json:"path"`
	Content  *string `json:"content"`
	File     *string `json:"file"`
	Revision int     `json:"revision"`
	Deleted  int64   `json:"deleted"`
	Task     int64   `json:"task"`
}

// driveWriteTools change the Drive in a build turn, as the person whose turn it is may on the Drive tab: each asks or
// runs as the task's answer for its group says, and sends what its card pinned.
func driveWriteTools(lease *agent.Lease, c artifactCalls) []Tool {
	if !lease.DocsWrite || !lease.DocsTools {
		return nil
	}
	scopeProp, mineNote := "", ""
	if lease.DocsMine {
		scopeProp, mineNote = driveScopeSchema, " Pass scope mine for your own Drive."
	}
	artifactProps := ""
	if lease.DocsArtifacts {
		artifactProps = `"task":{"type":"integer","minimum":1,"description":"the task number docs_search or docs_list gave with the artifact"},`
	}
	var mu sync.Mutex
	writes := 0
	count := func() error {
		mu.Lock()
		defer mu.Unlock()
		if writes >= agent.DriveWritesMax {
			return fmt.Errorf("an attempt changes the Drive at most %d times", agent.DriveWritesMax)
		}
		writes++
		return nil
	}
	uncount := func() {
		mu.Lock()
		writes--
		mu.Unlock()
	}
	decode := func(input json.Value) (driveInput, bool) {
		var in driveInput
		_ = json.Unmarshal(input, &in) // its card read it
		return in, in.Scope == agent.DriveScopeMine
	}
	// send sends what the call's card pinned, with body when the route takes a file, and answers what says it did
	send := func(ctx context.Context, input json.Value, body func(ctx context.Context, req agent.LeaseRequest, a *agent.DriveChangeAnswer) error, what func(in driveInput, mine bool, a *agent.DriveChangeAnswer) string) (string, error) {
		req, err := cardRequest(ctx)
		if err != nil {
			return "", err
		} else if err := count(); err != nil {
			return "", err
		}
		var a agent.DriveChangeAnswer
		if body != nil {
			err = body(ctx, req, &a)
		} else {
			err = c.send(ctx, req, 0, nil, &a)
		}
		if err != nil {
			uncount()
			return "", driveWriteErr(err)
		}
		b, err := json.Marshal(a)
		if err != nil {
			return "", err
		}
		in, mine := decode(input)
		return what(in, mine, &a) + "\n" + string(b), nil
	}
	change := func(what func(in driveInput, mine bool, a *agent.DriveChangeAnswer) string) func(context.Context, json.Value) (string, error) {
		return func(ctx context.Context, input json.Value) (string, error) { return send(ctx, input, nil, what) }
	}

	writeDesc := "Writes a file in this repository's Drive in Anorak, where people keep files outside git: a new file, or a new revision of one (its older revisions stay, so the person can go back). Write what the person asked to keep in the Drive, such as a spec or notes; publish your own reports with publish_artifact instead."
	writeSchema := `{"type":"object","properties":{` + scopeProp + `"path":{"type":"string","description":"the file's path in the Drive, such as specs/api.md"},"content":{"type":"string","description":"the file's text, as written"}},"required":["path","content"],"additionalProperties":false}`
	if c.read != nil {
		writeDesc += " Give exactly one of content, its text as written, and file, a file of yours to write as it is (relative to your checkout's top folder, or absolute), such as an image or a PDF."
		writeSchema = `{"type":"object","properties":{` + scopeProp + `"path":{"type":"string","description":"the file's path in the Drive, such as specs/api.md"},"content":{"type":"string","description":"the file's text, as written"},"file":{"type":"string","description":"a file of yours to write as it is"}},"required":["path"],"additionalProperties":false}`
	} else {
		writeDesc += " Give its text as content."
	}
	tools := []Tool{{
		Name:        "docs_write",
		Description: writeDesc + mineNote,
		InputSchema: json.Value(writeSchema),
		Card: c.card("docs_write", c.fileCard(func(input json.Value) *string {
			in, _ := decode(input)
			return in.File
		}, "this host can't write a file of yours: give its text as content", driveWriteErr)),
		Call: func(ctx context.Context, input json.Value) (string, error) {
			in, _ := decode(input)
			return send(ctx, input, func(ctx context.Context, req agent.LeaseRequest, a *agent.DriveChangeAnswer) error {
				if in.Content != nil {
					return c.send(ctx, req, int64(len(*in.Content)), strings.NewReader(*in.Content), a)
				}
				return c.sendFile(ctx, req, in.File, a)
			}, func(in driveInput, mine bool, a *agent.DriveChangeAnswer) string {
				if a.Unchanged {
					return fmt.Sprintf("%s already held this content as its revision %d; nothing new was added.", a.Paths[0], a.Revision)
				}
				return fmt.Sprintf("Wrote %s in %s, revision %d.", a.Paths[0], driveName(mine), a.Revision)
			})
		},
	}, {
		Name:        "docs_move",
		Description: "Moves or renames a file or a folder, with everything in it, in this repository's Drive. A path a file already has is refused: nothing is replaced." + mineNote,
		InputSchema: json.Value(`{"type":"object","properties":{` + scopeProp + `"path":{"type":"string","description":"the file's or folder's path now"},"to":{"type":"string","description":"its new path"}},"required":["path","to"],"additionalProperties":false}`),
		Card:        c.card("docs_move", nil),
		Call: change(func(in driveInput, mine bool, a *agent.DriveChangeAnswer) string {
			return fmt.Sprintf("Moved %s to %s in %s.", in.Path, a.Paths[0], driveName(mine))
		}),
	}, {
		Name:        "docs_delete",
		Description: "Deletes a file or a folder, with everything in it, from this repository's Drive: it goes to the Drive's Deleted files, where the person, or you with docs_restore, can restore it for some days before it's deleted for good." + mineNote,
		InputSchema: json.Value(`{"type":"object","properties":{` + scopeProp + `"path":{"type":"string","description":"the file's or folder's path"}},"required":["path"],"additionalProperties":false}`),
		Card:        c.card("docs_delete", nil),
		Call: change(func(in driveInput, mine bool, a *agent.DriveChangeAnswer) string {
			return fmt.Sprintf("Moved %s of %s to Deleted files; it can be restored for %d days (docs_list with deleted lists them, docs_restore with deleted puts one back).", in.Path, driveName(mine), a.BinDays)
		}),
	}, {
		Name:        "docs_restore",
		Description: "Restores in this repository's Drive: with path and revision, an older revision of a file as its new revision (later ones stay; docs_restore's card names the kept revisions); with deleted, a file from the Drive's Deleted files back where it was, or at to, and with group every file deleted with it. A path a file already has is refused: nothing is replaced." + mineNote,
		InputSchema: json.Value(`{"type":"object","properties":{` + scopeProp + `"path":{"type":"string","description":"a file's path, to restore an older revision of it"},"revision":{"type":"integer","minimum":1,"description":"the older revision's number"},"deleted":{"type":"integer","minimum":1,"description":"a file in Deleted files, by the number docs_list with deleted gave"},"to":{"type":"string","description":"with deleted: a new path, for a file whose path is taken now; with group, the folder's new path"},"group":{"type":"boolean","description":"with deleted: every file deleted with it, such as a whole folder"}},"additionalProperties":false}`),
		Card:        c.card("docs_restore", nil),
		Call: change(func(in driveInput, mine bool, a *agent.DriveChangeAnswer) string {
			if in.Deleted != 0 {
				return fmt.Sprintf("Restored %s in %s.", strings.Join(a.Paths, ", "), driveName(mine))
			}
			return fmt.Sprintf("Restored revision %d of %s as its revision %d.", in.Revision, a.Paths[0], a.Revision)
		}),
	}}
	if !lease.DocsArtifacts {
		return tools
	}
	return append(tools, Tool{
		Name:        "artifact_copy",
		Description: "Copies a task's artifact into this repository's Drive as a new file, where people keep and edit it; the artifact stays with its task. A path a file already has is refused.",
		InputSchema: json.Value(`{"type":"object","properties":{` + artifactProps + `"path":{"type":"string","description":"the artifact's path among its task's"},"to":{"type":"string","description":"the new file's path in the Drive"}},"required":["task","path","to"],"additionalProperties":false}`),
		Card:        c.card("artifact_copy", nil),
		Call: change(func(_ driveInput, _ bool, a *agent.DriveChangeAnswer) string {
			return fmt.Sprintf("Copied it into this repository's Drive as %s.", a.Paths[0])
		}),
	}, Tool{
		Name:        "artifact_delete",
		Description: "Deletes a task's artifact for good, with all its revisions: artifacts don't go to Deleted files. A copy in the Drive stays.",
		InputSchema: json.Value(`{"type":"object","properties":{` + artifactProps + `"path":{"type":"string","description":"the artifact's path among its task's"}},"required":["task","path"],"additionalProperties":false}`),
		Card:        c.card("artifact_delete", nil),
		Call: change(func(in driveInput, _ bool, a *agent.DriveChangeAnswer) string {
			return fmt.Sprintf("Deleted artifact %s of task #%d.", a.Paths[0], in.Task)
		}),
	})
}
