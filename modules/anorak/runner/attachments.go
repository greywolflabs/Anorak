// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"bytes"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// The attachments of docs/anorak/agents.md ("Attachments"), as a new session's first message gives them to the engine:
// images as images, text files as text, anything else by name, and each where the sandbox keeps a copy of it.

const (
	maxAttachmentImage  = 5 * 1024 * 1024  // what the engines take of one image
	maxAttachmentImages = 16 * 1024 * 1024 // of a turn's images together, so base64 stays under the API's 32 MB request
	maxAttachmentText   = 256 * 1024
	maxKeptEarlier      = 64 * 1024 * 1024 // of an earlier message's file, kept again in each later turn's workspace
)

// keepAttachmentsTimeout bounds keeping a turn's files beside its workspace, after which they go as before.
var keepAttachmentsTimeout = 10 * time.Minute

var attachmentEnd = regexp.MustCompile(`(?i)</(attachment)`)

var attachmentImageTypes = []string{"image/png", "image/jpeg", "image/gif", "image/webp"}

// Attachment is a file the person sent with the turn's instruction, as an engine gets it.
type Attachment struct {
	Name      string
	MediaType string // an image's, one the engines show
	Data      []byte // an image's bytes
	Text      string // a text file's content
	Path      string // where the whole file is, beside the workspace and outside its checkout; "" when nowhere
	Earlier   bool   // an earlier message's, kept for this turn
}

// newAttachment sorts a file by what it holds, not by its name: an image the engines show, text, or neither.
func newAttachment(name string, data []byte, whole bool) Attachment {
	a := Attachment{Name: name}
	if !whole {
		return a
	}
	switch mediaType := http.DetectContentType(data); {
	case slices.Contains(attachmentImageTypes, mediaType) && len(data) <= maxAttachmentImage:
		a.MediaType, a.Data = mediaType, data
	case len(data) <= maxAttachmentText && utf8.Valid(data) && !bytes.Contains(data, []byte{0}):
		a.Text = string(data)
	}
	return a
}

// headWriter keeps the first bytes written to it, one more than the engines take of an image, to tell a cut one.
type headWriter struct{ b []byte }

func (h *headWriter) Write(p []byte) (int, error) {
	if room := maxAttachmentImage + 1 - len(h.b); room > 0 {
		h.b = append(h.b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

// attachmentFileName is an attachment's name as the one segment of a path the sandbox takes: no folders, no control
// characters, at most 255 bytes.
func attachmentFileName(name string) string {
	name = name[strings.LastIndexAny(name, `/\`)+1:]
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(name, ""))
	for len(name) > 255 {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	if name == "" || name == "." || name == ".." {
		return "attachment"
	}
	return name
}

// turnAttachments are the attachments of the message that started the turn, if a message did.
func turnAttachments(conv []agent.Envelope) []agent.AttachmentRef {
	var refs []agent.AttachmentRef
	for i := range conv {
		switch conv[i].Kind {
		case agent.KindPlanApproved, agent.KindTaskResumed, agent.KindTaskTakeover:
			refs = nil
		case agent.KindTaskCreated:
			var d agent.TaskCreated
			_ = json.Unmarshal(conv[i].Data, &d)
			refs = d.Attachments
		case agent.KindMessageUser:
			var d agent.MessageUser
			_ = json.Unmarshal(conv[i].Data, &d)
			refs = d.Attachments
		}
	}
	return refs
}

// earlierAttachments are the files the task's messages sent before the turn's own, each once.
func earlierAttachments(conv []agent.Envelope, turn []agent.AttachmentRef) []agent.AttachmentRef {
	seen := map[string]bool{}
	for _, r := range turn {
		seen[r.ID] = true
	}
	var refs []agent.AttachmentRef
	for i := range conv {
		var sent []agent.AttachmentRef
		switch conv[i].Kind {
		case agent.KindTaskCreated:
			var d agent.TaskCreated
			_ = json.Unmarshal(conv[i].Data, &d)
			sent = d.Attachments
		case agent.KindMessageUser:
			var d agent.MessageUser
			_ = json.Unmarshal(conv[i].Data, &d)
			sent = d.Attachments
		}
		for _, r := range sent {
			if !seen[r.ID] {
				seen[r.ID] = true
				refs = append(refs, r)
			}
		}
	}
	return refs
}

// AttachmentsPrompt is what a new session's first message says of the turn's attachments: text files in full, images
// by name as they follow as images, anything else by name only, and where each file is kept.
func AttachmentsPrompt(atts []Attachment) string {
	var b strings.Builder
	now := slices.DeleteFunc(slices.Clone(atts), func(a Attachment) bool { return a.Earlier })
	if len(now) > 0 {
		b.WriteString("\n\nThe person attached these files to this instruction:")
	}
	for _, a := range now {
		switch {
		case a.MediaType != "":
			fmt.Fprintf(&b, "\n- %q, an image, which follows", a.Name)
		case a.Text != "":
			fmt.Fprintf(&b, "\n- %q, its text below", a.Name)
		default:
			fmt.Fprintf(&b, "\n- %q, which can't be shown to you", a.Name)
		}
		if a.Path != "" {
			fmt.Fprintf(&b, "; the file is at %q", a.Path)
		}
	}
	if len(now) < len(atts) {
		b.WriteString("\n\nFiles the person attached earlier in this task:")
		for _, a := range atts {
			if a.Earlier {
				fmt.Fprintf(&b, "\n- %q is at %q", a.Name, a.Path)
			}
		}
	}
	if slices.ContainsFunc(atts, func(a Attachment) bool { return a.Path != "" }) {
		b.WriteString("\nKept files are outside the repository's checkout: copy one in when it belongs in the repository, rather than recreating it.")
	}
	for _, a := range now {
		if a.Text != "" {
			fmt.Fprintf(&b, "\n\n<attachment name=%q>\n%s\n</attachment>", a.Name, attachmentEnd.ReplaceAllString(a.Text, `<\/$1`))
		}
	}
	return b.String()
}

// Images are the attachments an engine sees as images.
func Images(atts []Attachment) []Attachment {
	var images []Attachment
	for _, a := range atts {
		if a.MediaType != "" {
			images = append(images, a)
		}
	}
	return images
}
