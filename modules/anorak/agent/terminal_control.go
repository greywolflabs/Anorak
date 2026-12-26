// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// ExtensionTerminals is a host that keeps a terminal control socket to the server and attaches people to their
// workspaces' terminals.
const ExtensionTerminals = ExtensionCapabilityPrefix + "terminals"

// ExtensionEngineLogin is a host that signs people in to its engines, and out of them, in a terminal the relay carries,
// running the engine's own program.
const ExtensionEngineLogin = ExtensionCapabilityPrefix + "engine-login"

// What a sign-in terminal does.
const (
	EngineLogin  = "login"
	EngineLogout = "logout"
)

// TerminalLogin asks for a terminal that signs the person in to an engine, or out of it, instead of one of a
// workspace: the host runs the engine's own program for it, never a command the server names.
type TerminalLogin struct {
	Engine string `json:"engine"`
	Action string `json:"action"` // EngineLogin or EngineLogout
}

// TerminalControlPath is the host's terminal control socket, and TerminalStreamPath + the attachment one of its
// attachment streams, under RunnerAPIPrefix.
const (
	TerminalControlPath = "/terminals/control"
	TerminalStreamPath  = "/terminals/stream/"
)

// MaxTerminalStreamMessage bounds a stream message: one terminal frame, its header and the most data it carries.
const MaxTerminalStreamMessage = 5 + MaxTerminalData

// TerminalControlProtocol is the control socket's protocol: the host says the one it speaks first, and the server
// answers only one it speaks too.
const TerminalControlProtocol = 1

// MaxTerminalControlMessage bounds a control message either way. Control messages never carry terminal bytes.
const MaxTerminalControlMessage = 16 * 1024

// The control socket's message types.
const (
	// TerminalHello opens the socket: the host's protocol, then the server's, with the generation the host's claim
	// of its control took.
	TerminalHello = "hello"
	// TerminalAttachRequest asks the host to attach to a person's workspace terminal, of the size given, and to dial the
	// attachment's stream.
	TerminalAttachRequest = "attach"
	// TerminalDetachRequest asks the host to end an attachment, which it does by closing its stream.
	TerminalDetachRequest = "detach"
	// TerminalAttachFailed is the host saying an attachment it was asked for couldn't be made, why in Code.
	TerminalAttachFailed = "failed"
	// TerminalAttachAck is the host saying where an attachment stands, in Stage, before its stream.
	TerminalAttachAck = "ack"
)

// Where an attachment stands before its stream, as the host says.
const (
	// TerminalPreparing is the host making the person's project folder for a first terminal, which may take as long
	// as a clone does.
	TerminalPreparing = "preparing"
	// TerminalPrepared is the folder made; the stream follows.
	TerminalPrepared = "prepared"
)

// TerminalProject is what a person's first terminal in a repo needs to make their project folder there, which the
// server sends with every attach of a project folder: the repo's owner and name, which the host clones from its own
// server's URL, the default branch and its head, and a read token for the fetch that lasts minutes. The host uses it
// only when it has no project folder for them, and never keeps the token or gives it to the shell.
type TerminalProject struct {
	Owner   string `json:"owner"`
	Name    string `json:"name"`
	Branch  string `json:"branch"`
	BaseSHA string `json:"base_sha"`
	Token   string `json:"token"`
}

// terminalRepoNameRe is an owner's or a repo's name as the server allows them.
var terminalRepoNameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,255}$`)

// CloneURL is the repo's clone URL on the server at serverURL, the one the host was registered with.
func (p *TerminalProject) CloneURL(serverURL string) string {
	return RepoCloneURL(serverURL, p.Owner, p.Name)
}

// RepoCloneURL is a repo's clone URL on the server at serverURL.
func RepoCloneURL(serverURL, owner, name string) string {
	return strings.TrimSuffix(serverURL, "/") + "/" + url.PathEscape(owner) + "/" + url.PathEscape(name) + ".git"
}

// Why the host couldn't make an attachment.
const (
	TerminalFailureUnmapped    = "unmapped"     // the host maps the person to no OS user
	TerminalFailureNoWorkspace = "no_workspace" // no ready workspace of that kind, or a save or removal holds it
	TerminalFailureBusy        = "busy"         // the host has as many attachments as it takes
	TerminalFailureError       = "error"        // anything else; the host's log says what
	TerminalFailureInstalling  = "installing"   // a sign-in started the install of the engine's EnginePin instead
)

// TerminalControlMessage is one control message, a JSON text message on the socket. Numeric IDs name everything:
// the host works out the OS user, paths and tmux names itself.
type TerminalControlMessage struct {
	Type       string        `json:"type"`
	Protocol   int           `json:"protocol,omitzero"`
	Generation int64         `json:"generation,omitzero"`
	Attachment string        `json:"attachment,omitzero"`
	Person     int64         `json:"person,omitzero"`
	Repo       int64         `json:"repo,omitzero"`
	Kind       WorkspaceKind `json:"kind,omitzero"`
	Task       int64         `json:"task,omitzero"`
	Rows       int           `json:"rows,omitzero"`
	Cols       int           `json:"cols,omitzero"`
	Code       string        `json:"code,omitzero"`
	Stage      string        `json:"stage,omitzero"`
	// Project comes with an attach of a project folder, for when the host has none for the person yet.
	Project *TerminalProject `json:"project,omitzero"`
	// Login makes the attach a sign-in terminal, which names no repo, workspace or task.
	Login *TerminalLogin `json:"login,omitzero"`
	// Conn, Run, Window and Port are a preview's connection (preview_relay.go).
	Conn   string `json:"conn,omitzero"`
	Run    string `json:"run,omitzero"`
	Window string `json:"window,omitzero"`
	Port   int    `json:"port,omitzero"`
	// Req and Max, with Run, are a read of an app's output (preview_relay.go).
	Req string `json:"req,omitzero"`
	Max int    `json:"max,omitzero"`
	// Pic, Path and View, with an app's, are a picture of it (picture.go).
	Pic  string       `json:"pic,omitzero"`
	Path string       `json:"path,omitzero"`
	View *PictureView `json:"view,omitzero"`
	// File, Name and Size, with Req, Person and Pic, are a picture's download or upload (picture.go).
	File string `json:"file,omitzero"`
	Name string `json:"name,omitzero"`
	Size int64  `json:"size,omitzero"`
}

// ValidTerminalAttachment reports whether id is an attachment's: 64 lowercase hex digits, 256 random bits.
func ValidTerminalAttachment(id string) bool {
	if len(id) != 64 {
		return false
	}
	for _, c := range id {
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

// ErrTerminalControl is a control message the protocol doesn't allow.
var ErrTerminalControl = errors.New("bad terminal control message")

// CheckHostHello checks the host's hello.
func (m *TerminalControlMessage) CheckHostHello() error {
	if m.Type != TerminalHello || m.Protocol < 1 || m.Generation != 0 {
		return fmt.Errorf("%w: the host's hello", ErrTerminalControl)
	}
	return nil
}

// CheckServerHello checks the server's hello.
func (m *TerminalControlMessage) CheckServerHello() error {
	if m.Type != TerminalHello || m.Protocol != TerminalControlProtocol || m.Generation < 1 {
		return fmt.Errorf("%w: the server's hello", ErrTerminalControl)
	}
	return nil
}

// CheckOpen checks an attach message: a project folder names no task, a task's build folder its task, a sign-in no
// workspace at all, and the size is a terminal's.
func (m *TerminalControlMessage) CheckOpen() error {
	if l := m.Login; l != nil {
		if m.Type != TerminalAttachRequest || !ValidTerminalAttachment(m.Attachment) || m.Person < 1 || m.Repo != 0 || m.Kind != "" ||
			m.Task != 0 || m.Project != nil || !engineNameRe.MatchString(l.Engine) || l.Action != EngineLogin && l.Action != EngineLogout ||
			m.Rows < 1 || m.Rows > MaxTerminalSize || m.Cols < 1 || m.Cols > MaxTerminalSize || m.Generation != 0 || m.Code != "" || m.Stage != "" {
			return fmt.Errorf("%w: a sign-in attach", ErrTerminalControl)
		}
		return nil
	}
	if m.Type != TerminalAttachRequest || !ValidTerminalAttachment(m.Attachment) || m.Person < 1 || m.Repo < 1 ||
		m.Kind == WorkspaceProjectFolder && m.Task != 0 || m.Kind == WorkspaceBuild && m.Task < 1 ||
		m.Kind != WorkspaceProjectFolder && m.Kind != WorkspaceBuild ||
		m.Rows < 1 || m.Rows > MaxTerminalSize || m.Cols < 1 || m.Cols > MaxTerminalSize || m.Generation != 0 || m.Code != "" || m.Stage != "" ||
		m.Project != nil && (m.Kind != WorkspaceProjectFolder || !m.Project.valid()) {
		return fmt.Errorf("%w: an attach", ErrTerminalControl)
	}
	return nil
}

func (p *TerminalProject) valid() bool {
	return terminalRepoNameRe.MatchString(p.Owner) && terminalRepoNameRe.MatchString(p.Name) && p.Owner != "." && p.Owner != ".." &&
		p.Name != "." && p.Name != ".." && p.Branch != "" && len(p.Branch) <= 255 && validObjectID(p.BaseSHA) &&
		strings.HasPrefix(p.Token, TerminalTokenPrefix) && len(p.Token) <= 256
}

// TerminalTokenPrefix starts every terminal read token, which the anorak_terminal_token redaction rule matches.
const TerminalTokenPrefix = "anorak-term-"

// CheckAck checks an ack message.
func (m *TerminalControlMessage) CheckAck() error {
	if m.Type != TerminalAttachAck || !ValidTerminalAttachment(m.Attachment) || m.Stage != TerminalPreparing && m.Stage != TerminalPrepared {
		return fmt.Errorf("%w: an ack", ErrTerminalControl)
	}
	return nil
}

// CheckDetach checks a detach message.
func (m *TerminalControlMessage) CheckDetach() error {
	if m.Type != TerminalDetachRequest || !ValidTerminalAttachment(m.Attachment) {
		return fmt.Errorf("%w: a detach", ErrTerminalControl)
	}
	return nil
}

// CheckFailed checks a failed message.
func (m *TerminalControlMessage) CheckFailed() error {
	switch {
	case m.Type != TerminalAttachFailed || !ValidTerminalAttachment(m.Attachment):
	case m.Code == TerminalFailureUnmapped || m.Code == TerminalFailureNoWorkspace || m.Code == TerminalFailureBusy || m.Code == TerminalFailureError ||
		m.Code == TerminalFailureInstalling:
		return nil
	}
	return fmt.Errorf("%w: a failed", ErrTerminalControl)
}

// TerminalWindowReport is one of a host's terminal windows: whose, in which repo, of which folder. A host reports its
// windows in its heartbeat, and the server answers which to close.
type TerminalWindowReport struct {
	Person int64         `json:"person"`
	Repo   int64         `json:"repo"`
	Kind   WorkspaceKind `json:"kind"`
	Task   int64         `json:"task,omitzero"`
}

// MaxTerminalWindows bounds a heartbeat's report of terminal windows, which a host with more sends in turns, and so
// the answer's closures.
const MaxTerminalWindows = 256

// Valid reports whether the window is one a host keeps: a project folder's, or a task's build folder's.
func (w TerminalWindowReport) Valid() bool {
	return w.Person > 0 && w.Repo > 0 && (w.Kind == WorkspaceProjectFolder && w.Task == 0 || w.Kind == WorkspaceBuild && w.Task > 0)
}
