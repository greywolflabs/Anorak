// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"gitea.dev/modules/json"
)

// The ask_permission card of docs/anorak/agents.md ("The `ask_permission` card").

const (
	ToolAskPermission = "ask_permission"

	MaxPermissionBody      = 256 * 1024 // an asked request's body
	MaxPermissionReason    = 500        // characters of the agent's reason
	MaxPermissionShownBody = 32 * 1024  // of the body the card shows
	MaxPermissionAnswer    = 64 * 1024  // of the answer's body the tool gives back
)

// The undo values of a card: whether doing the opposite brings back what the request changes.
const (
	UndoYes     = "yes"
	UndoNo      = "no"
	UndoUnknown = "unknown"
)

// PermissionAskInput is ask_permission's input: the request a needs_approval answer refused, and why the agent wants it.
type PermissionAskInput struct {
	Method string     `json:"method"`
	Path   string     `json:"path"`
	Body   json.Value `json:"body,omitzero"`
	Reason string     `json:"reason"`
}

// PermissionRequest is the exact request as a card shows it, secret values hidden.
type PermissionRequest struct {
	Method  string     `json:"method"`
	Path    string     `json:"path"`
	Body    json.Value `json:"body,omitzero"`
	BodyCut bool       `json:"body_cut,omitzero"` // the body is longer than the card shows
}

// PermissionCard is what an ask_permission card shows, kept on its approval.requested.
type PermissionCard struct {
	Group     string            `json:"group"`
	GroupName string            `json:"group_name"`
	Sentence  string            `json:"sentence"`
	Known     bool              `json:"known,omitzero"` // the route has its own words
	Undo      string            `json:"undo"`
	Touches   []string          `json:"touches,omitzero"`
	Reason    string            `json:"reason"`
	Request   PermissionRequest `json:"request"`
}

// PermissionCheck is the check's answer: the card, and what it was read from, which the approved call sends back.
type PermissionCheck struct {
	Card   PermissionCard `json:"card"`
	Expect string         `json:"expect"`
	Pin    string         `json:"pin"`  // PermissionPin of Expect, kept on the card's approval.requested
	Seal   string         `json:"seal"` // the server's seal of the card, kept there too
}

// PermissionCall is the approved call: the same input, the card's approval and what the card was read from.
type PermissionCall struct {
	PermissionAskInput
	RequestID string `json:"request_id"`
	Expect    string `json:"expect"`
}

// PermissionResult is the answer to the request the driver allowed, whatever its status.
type PermissionResult struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
	Cut    bool   `json:"cut,omitzero"`
}

var pinRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// PermissionPin is the digest of what a card was read from, which its approval.requested keeps.
func PermissionPin(expect string) string {
	sum := sha256.Sum256([]byte(expect))
	return hex.EncodeToString(sum[:])
}

// ValidPermissionPin reports whether s has a pin's form.
func ValidPermissionPin(s string) bool { return pinRe.MatchString(s) }

// secretKeyRe names the body fields whose values a card and the journal never show.
var secretKeyRe = regexp.MustCompile(`(?i)password|passwd|secret|token|authorization|private_key|api_key|credential`)

// MaskRequestBody is an API request's body with secret values hidden, for what people read: every field named like a
// secret, and an Actions secret's value. A body that isn't JSON is hidden whole.
func MaskRequestBody(path string, body json.Value) json.Value {
	if len(body) == 0 {
		return body
	}
	var v any
	if json.Unmarshal(body, &v) != nil {
		return json.Value(strconv.Quote(hidden(len(body))))
	}
	secretRoute := strings.Contains(strings.ToLower(path), "/actions/secrets/")
	out, err := json.MarshalDeterministic(maskValue(v, secretRoute))
	if err != nil {
		return json.Value(strconv.Quote(hidden(len(body))))
	}
	return out
}

// MaskRequestPath is an API path with the values of its query parameters named like a secret hidden, as Gitea takes
// token and access_token there.
func MaskRequestPath(path string) string {
	base, query, ok := strings.Cut(path, "?")
	if !ok {
		return path
	}
	parts := strings.Split(query, "&")
	for i, part := range parts {
		key, value, _ := strings.Cut(part, "=")
		if name, err := url.QueryUnescape(key); err == nil && secretKeyRe.MatchString(name) {
			parts[i] = key + "=" + url.QueryEscape(hidden(len([]rune(value))))
		}
	}
	return base + "?" + strings.Join(parts, "&")
}

func hidden(n int) string { return "[hidden: " + strconv.Itoa(n) + " characters]" }

func maskValue(v any, secretRoute bool) any {
	switch t := v.(type) {
	case map[string]any:
		for k, sub := range t {
			if secretKeyRe.MatchString(k) || secretRoute && strings.EqualFold(k, "data") {
				s, ok := sub.(string)
				if !ok {
					b, _ := json.Marshal(sub)
					s = string(b)
				}
				t[k] = hidden(len([]rune(s)))
				continue
			}
			t[k] = maskValue(sub, secretRoute)
		}
	case []any:
		for i, sub := range t {
			t[i] = maskValue(sub, secretRoute)
		}
	}
	return v
}
