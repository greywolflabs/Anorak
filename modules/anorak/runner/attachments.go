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
	"unicode/utf8"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// The attachments of docs/anorak/agents.md ("Attachments"), as a new session's first message gives them to the engine:
// images as images, text files as text, anything else by name.

const (
	maxAttachmentImage  = 5 * 1024 * 1024  // what the engines take of one image
	maxAttachmentImages = 16 * 1024 * 1024 // of a turn's images together, so base64 stays under the API's 32 MB request
	maxAttachmentText   = 256 * 1024
)

var attachmentEnd = regexp.MustCompile(`(?i)</(attachment)`)

var attachmentImageTypes = []string{"image/png", "image/jpeg", "image/gif", "image/webp"}

// Attachment is a file the person sent with the turn's instruction, as an engine gets it.
type Attachment struct {
	Name      string
	MediaType string // an image's, one the engines show
	Data      []byte // an image's bytes
	Text      string // a text file's content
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

// AttachmentsPrompt is what a new session's first message says of the turn's attachments: text files in full, images
// by name as they follow as images, and anything else by name only.
func AttachmentsPrompt(atts []Attachment) string {
	if len(atts) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\nThe person attached these files to this instruction:")
	for _, a := range atts {
		switch {
		case a.MediaType != "":
			fmt.Fprintf(&b, "\n- %q, an image, which follows", a.Name)
		case a.Text != "":
			fmt.Fprintf(&b, "\n- %q, its text below", a.Name)
		default:
			fmt.Fprintf(&b, "\n- %q, which can't be shown to you", a.Name)
		}
	}
	for _, a := range atts {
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
