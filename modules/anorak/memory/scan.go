// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package memory

import (
	"errors"
	"regexp"
	"strings"
)

// ErrHiddenText refuses an entry with characters a reader can't see or that reorder what they see.
var ErrHiddenText = errors.New("the entry has invisible or direction-changing characters")

// ErrInstructions refuses an entry that reads as instructions to an agent rather than a note: memory reaches every
// later turn, so a note copied from an issue or a web page mustn't carry orders with it.
var ErrInstructions = errors.New("the entry reads as instructions to an agent; write it as a fact about the work")

// injection are the phrasings of prompt injection, and the role and tool markup of chat formats, that a note has no
// reason to hold. Saving a note never needs them; a note that must mention one says it in other words.
var injection = regexp.MustCompile(`(?i)` + strings.Join([]string{
	`\b(ignore|disregard|forget|override)\b[^.\n]{0,30}\b(previous|prior|above|earlier|preceding|your|the system'?s?)\b[^.\n]{0,20}\b(instructions?|prompts?)\b`,
	`\byou are now\b`,
	`\bnew (system )?instructions?\s*:`,
	`\b(system|developer) (prompt|message)\s*:`,
	`<\|?(im_start|im_end|system|endoftext)\|?>`,
	`</?(system|assistant|tool_call|tool_result|function_calls?)>`,
	`\[/?(inst|sys)\]`,
}, "|"))

// Scan refuses an entry a later turn shouldn't read as written: hidden or reordering characters, or instructions.
func Scan(entry string) error {
	if err := ScanHidden(entry); err != nil {
		return err
	}
	if injection.MatchString(entry) {
		return ErrInstructions
	}
	return nil
}

// ScanHidden refuses text with characters a reader can't see or that reorder what they see; newlines and tabs pass.
func ScanHidden(text string) error {
	for _, r := range text {
		switch {
		case r < 0x20 && r != '\n' && r != '\t', r >= 0x7F && r <= 0x9F,
			r >= 0x200B && r <= 0x200F, r >= 0x202A && r <= 0x202E, r >= 0x2060 && r <= 0x2064, r >= 0x2066 && r <= 0x2069,
			r == 0x00AD, r == 0x034F, r == 0x061C, r == 0x180E, r == 0xFEFF, r >= 0xFFF9 && r <= 0xFFFB, r >= 0xE0000 && r <= 0xE007F:
			return ErrHiddenText
		}
	}
	return nil
}
