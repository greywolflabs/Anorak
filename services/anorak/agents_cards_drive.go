// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// The cards of the Drive and artifact tools: each reads its target as docs/state does and pins the change at it.

// driveCardMine are the words of a card on the person's own Drive, whose files only they see: a card is in the task's
// conversation, so it names no file.
var driveCardMine = map[string]string{
	"docs_write":   "Write a file in your own Drive",
	"docs_move":    "Move a file or folder in your own Drive",
	"docs_delete":  "Move a file or folder of your own Drive to Deleted files, where it can be restored",
	"docs_restore": "Restore a file in your own Drive",
}

func driveCardName(mine bool) string {
	if mine {
		return "your own Drive"
	}
	return "this repository's Drive"
}

func cardInvalid(format string, args ...any) error {
	return agentErr(http.StatusUnprocessableEntity, "invalid", format, args...)
}

// driveCardScope reads a Drive tool's scope: the query value the change sends, and whether it is the person's own Drive.
func driveCardScope(scope string) (string, bool, error) {
	switch scope {
	case "", "repo":
		return "", false, nil
	case agent.DriveScopeMine:
		return agent.DriveScopeMine, true, nil
	}
	return "", false, cardInvalid("give scope repo or mine, or leave it out")
}

// mineWords are a card's words on the person's own Drive, for tool.
func mineWords(tool string, mine bool, words string) string {
	if mine {
		return driveCardMine[tool]
	}
	return words
}

func (c *cardCall) driveState(ctx context.Context, scope string, task, deleted int64, path string) (*agent.DriveState, error) {
	return AgentLeaseDriveState(ctx, c.runner, c.attemptID, c.gen, scope, task, deleted, path)
}

func driveChangeRequest(change agent.DriveChange) (agent.LeaseRequest, error) {
	b, err := json.Marshal(change)
	return agent.LeaseRequest{Method: http.MethodPost, Path: "/docs/change", Body: b}, err
}

// cardFile is the body a write sends: the text the input holds, or the host's file it names, which the host hashed.
func cardFile(text, file *string, content *agent.CardContent) (string, *agent.CardContent, error) {
	switch {
	case (text == nil) == (file == nil):
		return "", nil, cardInvalid("give exactly one of the text and a file")
	case text != nil:
		sum := sha256.Sum256([]byte(*text))
		return fmt.Sprintf("%d bytes of text", len(*text)), &agent.CardContent{SHA256: hex.EncodeToString(sum[:]), Size: int64(len(*text))}, nil
	case content == nil:
		return "", nil, cardInvalid("give the file's sha256 and size as content")
	}
	return fmt.Sprintf("the file %s (%d bytes)", *file, content.Size), content, nil
}

func docsWriteCard(ctx context.Context, c *cardCall, input json.Value, content *agent.CardContent) (string, agent.LeaseRequest, error) {
	var in struct {
		Scope   string  `json:"scope"`
		Path    string  `json:"path"`
		Content *string `json:"content"`
		File    *string `json:"file"`
	}
	if json.Unmarshal(input, &in) != nil || in.Path == "" {
		return "", agent.LeaseRequest{}, cardInvalid("give the file's path, and exactly one of content and file")
	}
	scope, mine, err := driveCardScope(in.Scope)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	from, body, err := cardFile(in.Content, in.File, content)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	st, err := c.driveState(ctx, scope, 0, 0, in.Path)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	req := agent.LeaseRequest{Method: http.MethodPut, Path: "/docs/file", Query: map[string]string{"scope": scope, "path": st.Path, agent.CardContentSHA256: body.SHA256}}
	var words string
	switch st.Kind {
	case agent.DriveStateMissing:
		words = fmt.Sprintf("Create %s in %s from %s", st.Path, driveCardName(mine), from)
		req.Query["new"] = "1"
	case agent.DriveStateFile:
		words = fmt.Sprintf("Write revision %d of %s in %s from %s (it's at revision %d by %s now; older revisions stay)", st.Revision+1, st.Path, driveCardName(mine), from, st.Revision, st.Writer)
		req.Query["base_revision"] = strconv.FormatInt(st.RevisionID, 10)
	default:
		return "", agent.LeaseRequest{}, cardInvalid("%s is a folder in %s: give a file's path", st.Path, driveCardName(mine))
	}
	return mineWords("docs_write", mine, words), req, nil
}

type driveMoveInput struct {
	Scope string `json:"scope"`
	Path  string `json:"path"`
	To    string `json:"to"`
}

// fileOrFolder reads a path that must hold a file or a folder, and the pin a change of it carries.
func (c *cardCall) fileOrFolder(ctx context.Context, scope string, mine bool, path string) (*agent.DriveState, agent.DriveChange, error) {
	st, err := c.driveState(ctx, scope, 0, 0, path)
	if err != nil {
		return nil, agent.DriveChange{}, err
	}
	switch st.Kind {
	case agent.DriveStateFile:
		return st, agent.DriveChange{Scope: scope, Path: st.Path, ExpectRevision: st.RevisionID}, nil
	case agent.DriveStateFolder:
		return st, agent.DriveChange{Scope: scope, Path: st.Path, ExpectFolder: st.Print}, nil
	}
	return nil, agent.DriveChange{}, agentErr(http.StatusNotFound, "not_found", "nothing is at %s in %s", path, driveCardName(mine))
}

func docsMoveCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	var in driveMoveInput
	if json.Unmarshal(input, &in) != nil || in.Path == "" || in.To == "" {
		return "", agent.LeaseRequest{}, cardInvalid("give the path and the new path")
	}
	scope, mine, err := driveCardScope(in.Scope)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	st, change, err := c.fileOrFolder(ctx, scope, mine, in.Path)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	change.Op, change.To = agent.DriveOpMove, in.To
	words := fmt.Sprintf("Move %s of %s to %s", st.Path, driveCardName(mine), in.To)
	if st.Kind == agent.DriveStateFolder {
		words = fmt.Sprintf("Move folder %s of %s with its %d files to %s", st.Path, driveCardName(mine), st.Files, in.To)
	}
	req, err := driveChangeRequest(change)
	return mineWords("docs_move", mine, words), req, err
}

func docsDeleteCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	var in driveMoveInput
	if json.Unmarshal(input, &in) != nil || in.Path == "" {
		return "", agent.LeaseRequest{}, cardInvalid("give the file's or folder's path")
	}
	scope, mine, err := driveCardScope(in.Scope)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	st, change, err := c.fileOrFolder(ctx, scope, mine, in.Path)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	change.Op = agent.DriveOpDelete
	words := fmt.Sprintf("Move %s of %s (revision %d) to Deleted files, where it can be restored", st.Path, driveCardName(mine), st.Revision)
	if st.Kind == agent.DriveStateFolder {
		words = fmt.Sprintf("Move folder %s of %s with its %d files to Deleted files, where it can be restored", st.Path, driveCardName(mine), st.Files)
	}
	req, err := driveChangeRequest(change)
	return mineWords("docs_delete", mine, words), req, err
}

func docsRestoreCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	var in struct {
		Scope    string `json:"scope"`
		Path     string `json:"path"`
		Revision int    `json:"revision"`
		Deleted  int64  `json:"deleted"`
		To       string `json:"to"`
		Group    bool   `json:"group"`
	}
	if json.Unmarshal(input, &in) != nil || (in.Deleted == 0) == (in.Path == "" || in.Revision <= 0) || in.Deleted < 0 {
		return "", agent.LeaseRequest{}, cardInvalid("give either path and an older revision's number, or deleted, a number docs_list with deleted gave")
	}
	scope, mine, err := driveCardScope(in.Scope)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	if in.Deleted != 0 {
		st, err := c.driveState(ctx, scope, 0, in.Deleted, "")
		if err != nil {
			return "", agent.LeaseRequest{}, err
		}
		what, where := st.Path, "where it was"
		if in.Group && st.Group > 1 {
			what = fmt.Sprintf("%s with the %d other files deleted with it", st.Path, st.Group-1)
		}
		if in.To != "" {
			where = "at " + in.To
		}
		req, err := driveChangeRequest(agent.DriveChange{Op: agent.DriveOpRestoreDeleted, Scope: scope, Deleted: in.Deleted, To: in.To, Group: in.Group})
		return mineWords("docs_restore", mine, fmt.Sprintf("Restore %s from Deleted files of %s, %s", what, driveCardName(mine), where)), req, err
	}
	st, err := c.driveState(ctx, scope, 0, 0, in.Path)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	} else if st.Kind != agent.DriveStateFile {
		return "", agent.LeaseRequest{}, agentErr(http.StatusNotFound, "not_found", "no file is at %s in %s", in.Path, driveCardName(mine))
	}
	kept := make([]string, 0, len(st.Kept))
	for _, k := range st.Kept {
		if k.Number == in.Revision {
			req, err := driveChangeRequest(agent.DriveChange{Op: agent.DriveOpRestore, Scope: scope, Path: st.Path, Revision: k.ID, ExpectRevision: st.RevisionID})
			return mineWords("docs_restore", mine, fmt.Sprintf("Restore revision %d of %s in %s as its new revision %d (later ones stay)", in.Revision, st.Path, driveCardName(mine), st.Revision+1)), req, err
		}
		kept = append(kept, strconv.Itoa(k.Number))
	}
	return "", agent.LeaseRequest{}, cardInvalid("%s keeps no revision %d; it keeps %s", st.Path, in.Revision, strings.Join(kept, ", "))
}

type artifactCardInput struct {
	Task int64  `json:"task"`
	Path string `json:"path"`
	To   string `json:"to"`
}

func (c *cardCall) artifactState(ctx context.Context, input json.Value, needTo bool) (artifactCardInput, *agent.DriveState, error) {
	var in artifactCardInput
	if json.Unmarshal(input, &in) != nil || in.Task <= 0 || in.Path == "" || needTo && in.To == "" {
		if needTo {
			return in, nil, cardInvalid("give the artifact's task and path, and to, its path in the Drive")
		}
		return in, nil, cardInvalid("give the artifact's task and path")
	}
	st, err := c.driveState(ctx, "", in.Task, 0, in.Path)
	return in, st, err
}

func artifactCopyCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	in, st, err := c.artifactState(ctx, input, true)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	req, err := driveChangeRequest(agent.DriveChange{Op: agent.DriveOpArtifactCopy, Task: in.Task, Path: st.Path, To: in.To, Revision: st.RevisionID})
	return fmt.Sprintf("Copy artifact %s of task #%d (revision %d) into this repository's Drive as %s", st.Path, in.Task, st.Revision, in.To), req, err
}

func artifactDeleteCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	in, st, err := c.artifactState(ctx, input, false)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	req, err := driveChangeRequest(agent.DriveChange{Op: agent.DriveOpArtifactDelete, Task: in.Task, Path: st.Path, ExpectRevision: st.RevisionID})
	return fmt.Sprintf("Delete artifact %s of task #%d (revision %d) for good, with all its revisions", st.Path, in.Task, st.Revision), req, err
}

func publishArtifactCard(ctx context.Context, c *cardCall, input json.Value, content *agent.CardContent) (string, agent.LeaseRequest, error) {
	var in struct {
		Name    string  `json:"name"`
		Title   string  `json:"title"`
		Content *string `json:"content"`
		Path    *string `json:"path"`
	}
	if json.Unmarshal(input, &in) != nil || in.Name == "" {
		return "", agent.LeaseRequest{}, cardInvalid("give the artifact's name, and exactly one of content and path")
	}
	if _, err := leaseArtifactWriter(ctx, c.runner, c.attemptID, c.gen); err != nil {
		return "", agent.LeaseRequest{}, err
	}
	from, body, err := cardFile(in.Content, in.Path, content)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	words := fmt.Sprintf("Publish %s as an artifact of this task, from %s", in.Name, from)
	if in.Title != "" {
		words += fmt.Sprintf(", titled %q", in.Title)
	}
	return words, agent.LeaseRequest{Method: http.MethodPost, Path: "/artifacts", Query: map[string]string{"name": in.Name, "title": in.Title, agent.CardContentSHA256: body.SHA256}}, nil
}

// personalMCPCard is the card of a connected service's write tool: the driver's connection of that service, and the
// input as given.
func personalMCPCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	if !chatMCPTurn(c.d.task, c.d.turn, c.d.driver.ID) {
		return "", agent.LeaseRequest{}, errChatMCPTurn
	}
	slug, tool, _ := agent.SplitPersonalMCPName(c.tool)
	conns, err := chatMCPConnections(ctx, c.d.driver.ID)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	slugs := chatMCPSlugs(conns)
	for _, conn := range conns {
		if slugs[conn.ID] == slug {
			b, err := json.Marshal(agent.PersonalMCPCall{Input: input, Connection: conn.ID, Tool: tool})
			return "Use your " + slug + ": " + tool, agent.LeaseRequest{Method: http.MethodPost, Path: "/personal-mcp/" + url.PathEscape(c.tool), Body: b}, err
		}
	}
	return "", agent.LeaseRequest{}, cardInvalid("%s isn't a tool of a service you connected", c.tool)
}
