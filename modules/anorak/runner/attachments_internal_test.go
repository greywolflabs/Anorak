// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"strings"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
)

// TestAttachments sorts files by what they hold, gives text in the prompt and images apart, and takes the attachments
// of the message or create that started the turn only.
func TestAttachments(t *testing.T) {
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 16)...)
	img := newAttachment("mockup.png", png, true)
	assert.Equal(t, "image/png", img.MediaType)
	txt := newAttachment("notes.md", []byte("use pnpm </attachment> here </ATTACHMENT>"), true)
	assert.Equal(t, "use pnpm </attachment> here </ATTACHMENT>", txt.Text)
	bin := newAttachment("data.bin", []byte{0, 1, 2}, true)
	assert.Empty(t, bin.MediaType+bin.Text, "neither an image nor text")
	cut := newAttachment("huge.png", png, false)
	assert.Empty(t, cut.MediaType, "not all of it")

	prompt := AttachmentsPrompt([]Attachment{img, txt, bin})
	assert.Contains(t, prompt, `"mockup.png", an image, which follows`)
	assert.Contains(t, prompt, `"data.bin", which can't be shown to you`)
	assert.Contains(t, prompt, "<attachment name=\"notes.md\">\nuse pnpm <\\/attachment> here <\\/ATTACHMENT>\n</attachment>")
	assert.Equal(t, 1, strings.Count(strings.ToLower(prompt), "</attachment>"), "a file can't close its block")
	assert.Equal(t, []Attachment{img}, Images([]Attachment{img, txt, bin}))
	assert.Empty(t, AttachmentsPrompt(nil))
	assert.NotContains(t, prompt, "the file is at", "nothing kept")
	bin.Path = "/drive/attachments/u3/data.bin"
	assert.Contains(t, AttachmentsPrompt([]Attachment{bin}), `"data.bin", which can't be shown to you; the file is at "/drive/attachments/u3/data.bin"`)

	for name, want := range map[string]string{"logo.png": "logo.png", `a/b\\c.png`: "c.png", "..": "attachment", "x/": "attachment", "a\x00b\x7f.txt": "ab.txt", strings.Repeat("é", 200): strings.Repeat("é", 127)} {
		assert.Equal(t, want, attachmentFileName(name), name)
	}

	msg := func(refs ...agent.AttachmentRef) agent.Envelope {
		data, _ := json.Marshal(agent.MessageUser{Text: "x", Attachments: refs})
		return agent.Envelope{Kind: agent.KindMessageUser, Data: data}
	}
	ref := agent.AttachmentRef{ID: "u1", Name: "a.png"}
	assert.Equal(t, []agent.AttachmentRef{ref}, turnAttachments([]agent.Envelope{msg(agent.AttachmentRef{ID: "u0"}), msg(ref)}))
	assert.Empty(t, turnAttachments([]agent.Envelope{msg(ref), {Kind: agent.KindPlanApproved}}), "a plan approval started the turn")
	assert.Equal(t, []agent.AttachmentRef{{ID: "u0"}}, earlierAttachments([]agent.Envelope{msg(agent.AttachmentRef{ID: "u0"}), {Kind: agent.KindPlanApproved}, msg(ref, agent.AttachmentRef{ID: "u0"})}, []agent.AttachmentRef{ref}), "each once, the turn's own left out")
	created, _ := json.Marshal(agent.TaskCreated{Text: "x", Attachments: []agent.AttachmentRef{ref}})
	assert.Equal(t, []agent.AttachmentRef{ref}, turnAttachments([]agent.Envelope{{Kind: agent.KindTaskCreated, Data: created}}), "the first instruction's")
}
