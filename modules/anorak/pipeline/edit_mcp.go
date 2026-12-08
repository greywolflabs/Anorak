// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

// The server page's form edits a server file in place, keeping comments and order; the caller parses the result once.

var (
	mcpServerKeys  = []string{"url", "sign-in", "oauth", "command", "args", "description", "headers", "env"}
	mcpSecretName  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	mcpNotMapping  = "an MCP server file must be a block mapping"
	mcpSecretAtEnd = regexp.MustCompile(`^(.*?)\$\{\{\s*secrets\.([A-Za-z_][A-Za-z0-9_]*)\s*\}\}$`)
)

// IsMCPSecretName reports whether a header's secret is named as ${{ secrets.NAME }} reads it.
func IsMCPSecretName(name string) bool {
	return mcpSecretName.MatchString(name)
}

// MCPHeaderValue is a header's value from the form's row: its text, then the secret after a space.
func MCPHeaderValue(text, secret string) string {
	if secret == "" {
		return text
	}
	span := "${{ secrets." + secret + " }}"
	if text == "" {
		return span
	}
	return text + " " + span
}

// SplitMCPHeader reads a header's value as the form's row: its text and the secret that ends it. ok is false when the
// row can't show it: more than one secret, or a secret anywhere but at the end after a space.
func SplitMCPHeader(value string) (text, secret string, ok bool) {
	names := MCPSecrets(value)
	if len(names) == 0 {
		return value, "", true
	}
	m := mcpSecretAtEnd.FindStringSubmatch(value)
	if len(names) > 1 || m == nil {
		return "", "", false
	}
	switch prefix := m[1]; {
	case prefix == "":
		return "", m[2], true
	case strings.HasSuffix(prefix, " ") && prefix != " ":
		return prefix[:len(prefix)-1], m[2], true
	}
	return "", "", false
}

// NewMCPServer writes a new server file: its url, its description when set, and with a secret, the Authorization header
// most servers take.
func NewMCPServer(url, description, secret string) ([]byte, error) {
	if secret != "" && !IsMCPSecretName(secret) {
		return nil, fmt.Errorf("%q isn't a secret name: letters, digits and _, not starting with a digit", secret)
	}
	entries := []kv{{"url", url}}
	if description != "" {
		entries = append(entries, kv{"description", description})
	}
	if secret != "" {
		entries = append(entries, kv{"headers", []kv{{"Authorization", MCPHeaderValue("Bearer", secret)}}})
	}
	return appendBlank(nil, entries)
}

// SetMCPServerField sets a server file's url, command or description; an empty description or command removes it.
func SetMCPServerField(content []byte, field, value string) ([]byte, error) {
	if field != "url" && field != "description" && field != "command" {
		return nil, fmt.Errorf("%s isn't url, command or description", field)
	}
	e, err := openDoc(content, field, mcpNotMapping)
	if err != nil {
		return nil, err
	}
	if value == "" && field != "url" {
		err = e.removeKey(e.root, e.want, field)
	} else {
		err = e.setKey(e.root, e.want, field, value, orderedAt(e.root, mcpServerKeys, field))
	}
	if err != nil {
		return nil, err
	}
	return e.finish()
}

// RemoveMCPServerKey drops one of a server file's keys, as the form does when a server turns from a url to a program
// or back.
func RemoveMCPServerKey(content []byte, key string) ([]byte, error) {
	if !slices.Contains(mcpServerKeys, key) {
		return nil, fmt.Errorf("%s isn't a server file key", key)
	}
	e, err := openDoc(content, key, mcpNotMapping)
	if err != nil {
		return nil, err
	}
	if err := e.removeKey(e.root, e.want, key); err != nil {
		return nil, err
	}
	return e.finish()
}

// SetMCPSignIn makes the server sign in with each person's own connection, dropping the Authorization header that
// can't go with it; off drops sign-in: and the oauth: app along with it.
func SetMCPSignIn(content []byte, person bool) ([]byte, error) {
	if !person {
		content, err := RemoveMCPServerKey(content, "oauth")
		if err != nil {
			return nil, err
		}
		return RemoveMCPServerKey(content, "sign-in")
	}
	content, err := RemoveMCPHeader(content, "Authorization")
	if err != nil {
		return nil, err
	}
	e, err := openDoc(content, "sign-in", mcpNotMapping)
	if err != nil {
		return nil, err
	}
	if err := e.setKey(e.root, e.want, "sign-in", SignInPerson, orderedAt(e.root, mcpServerKeys, "sign-in")); err != nil {
		return nil, err
	}
	return e.finish()
}

var oauthMap = mcpMap{"oauth", "oauth key", envKey, func(name string) error {
	if name != "client-id" && name != "client-secret" {
		return fmt.Errorf("%s isn't an oauth key the form sets", name)
	}
	return nil
}}

// SetMCPOAuth names the app people sign in through: its client ID and the Actions secret holding its client secret,
// which may be none. No client ID drops oauth:, its scopes included.
func SetMCPOAuth(content []byte, clientID, secret string) ([]byte, error) {
	if clientID == "" {
		return RemoveMCPServerKey(content, "oauth")
	}
	content, err := setMCPEntry(content, oauthMap, "client-id", clientID)
	if err != nil {
		return nil, err
	}
	if secret == "" {
		return removeMCPEntry(content, oauthMap, "client-secret")
	}
	if !IsMCPSecretName(secret) {
		return nil, fmt.Errorf("%q isn't a secret name: letters, digits and _, not starting with a digit", secret)
	}
	return setMCPEntry(content, oauthMap, "client-secret", MCPHeaderValue("", secret))
}

// SetMCPArgs writes a program's arguments as one flow list; none removes args:.
func SetMCPArgs(content []byte, args []string) ([]byte, error) {
	content, err := RemoveMCPServerKey(content, "args")
	if err != nil || len(args) == 0 {
		return content, err
	}
	e, err := openDoc(content, "args", mcpNotMapping)
	if err != nil {
		return nil, err
	}
	if err := e.insertEntry(e.root, orderedAt(e.root, mcpServerKeys, "args"), "args", flowList(args)); err != nil {
		return nil, err
	}
	e.want["args"] = wantOf(flowList(args))
	return e.finish()
}

// headerKey is the key of headers: that names a header, which HTTP compares without case.
func headerKey(h *yaml.Node, name string) string {
	for i := 0; h != nil && i+1 < len(h.Content); i += 2 {
		if strings.EqualFold(h.Content[i].Value, name) {
			return h.Content[i].Value
		}
	}
	return ""
}

func checkHeaderName(name string) error {
	if !headerName.MatchString(name) {
		return fmt.Errorf("%q isn't a header name: letters, digits and - like X-Team", name)
	}
	return nil
}

// envKey is the key of env: that names a variable, which the OS compares with case.
func envKey(h *yaml.Node, name string) string {
	if h != nil && keyIndex(h, name) >= 0 {
		return name
	}
	return ""
}

func checkEnvName(name string) error {
	if !envName.MatchString(name) {
		return fmt.Errorf("%q isn't a variable name: letters, digits and _ like GITHUB_TOKEN", name)
	}
	return nil
}

// mcpMap is one of a server file's mappings the form edits by row: headers or env.
type mcpMap struct {
	key   string
	noun  string
	find  func(h *yaml.Node, name string) string
	check func(name string) error
}

var (
	headersMap = mcpMap{"headers", "header", headerKey, checkHeaderName}
	envMap     = mcpMap{"env", "variable", envKey, checkEnvName}
)

// SetMCPHeader sets a header's value, adding it, and headers: when it's missing, as the last header.
func SetMCPHeader(content []byte, name, value string) ([]byte, error) {
	return setMCPEntry(content, headersMap, name, value)
}

// SetMCPEnv sets an env variable's value, adding it, and env: when it's missing, as the last variable.
func SetMCPEnv(content []byte, name, value string) ([]byte, error) {
	return setMCPEntry(content, envMap, name, value)
}

// RemoveMCPHeader removes a header; the only one takes headers: along.
func RemoveMCPHeader(content []byte, name string) ([]byte, error) {
	return removeMCPEntry(content, headersMap, name)
}

// RemoveMCPEnv removes an env variable; the only one takes env: along.
func RemoveMCPEnv(content []byte, name string) ([]byte, error) {
	return removeMCPEntry(content, envMap, name)
}

// RenameMCPHeader renames a header, keeping its value and place.
func RenameMCPHeader(content []byte, name, to string) ([]byte, error) {
	return renameMCPEntry(content, headersMap, name, to)
}

// RenameMCPEnv renames an env variable, keeping its value and place.
func RenameMCPEnv(content []byte, name, to string) ([]byte, error) {
	return renameMCPEntry(content, envMap, name, to)
}

func setMCPEntry(content []byte, mm mcpMap, name, value string) ([]byte, error) {
	if err := mm.check(name); err != nil {
		return nil, err
	}
	e, err := openDoc(content, mm.key+"."+name, mcpNotMapping)
	if err != nil {
		return nil, err
	}
	entry := []kv{{name, value}}
	switch h := mapGet(e.root, mm.key); {
	case h == nil:
		err = e.insertEntry(e.root, orderedAt(e.root, mcpServerKeys, mm.key), mm.key, entry)
		e.want[mm.key] = wantOf(entry)
	case isEmpty(h):
		err = e.replaceScalarWithMap(e.root, h, name, value)
		e.want[mm.key] = wantOf(entry)
	default:
		want := wantMap(e.want, mm.key)
		if h.Kind != yaml.MappingNode || want == nil {
			return nil, e.refuse("is in a " + mm.key + ": that isn't a mapping")
		}
		if key := mm.find(h, name); key != "" {
			name = key
		}
		if err = e.shared(h); err == nil {
			err = e.setEntry(h, want, name, value, -1, h.Style&yaml.FlowStyle != 0)
		}
	}
	if err != nil {
		return nil, err
	}
	return e.finish()
}

func removeMCPEntry(content []byte, mm mcpMap, name string) ([]byte, error) {
	e, err := openDoc(content, mm.key+"."+name, mcpNotMapping)
	if err != nil {
		return nil, err
	}
	h := mapGet(e.root, mm.key)
	key := mm.find(h, name)
	switch {
	case key == "":
		return content, nil
	case len(h.Content) == 2:
		err = e.removeKey(e.root, e.want, mm.key)
	default:
		want := wantMap(e.want, mm.key)
		if err = e.shared(h); err == nil && h.Style&yaml.FlowStyle != 0 {
			err = e.removeFromFlowMap(h, want, key)
		} else if err == nil {
			err = e.removeKey(h, want, key)
		}
	}
	if err != nil {
		return nil, err
	}
	return e.finish()
}

func renameMCPEntry(content []byte, mm mcpMap, name, to string) ([]byte, error) {
	if err := mm.check(to); err != nil {
		return nil, err
	}
	if to == name {
		return content, nil
	}
	e, err := openDoc(content, mm.key+"."+name, mcpNotMapping)
	if err != nil {
		return nil, err
	}
	h := mapGet(e.root, mm.key)
	key := mm.find(h, name)
	if key == "" {
		return nil, fmt.Errorf("no %s %s", mm.noun, name)
	}
	if other := mm.find(h, to); other != "" && other != key {
		return nil, fmt.Errorf("a %s %s already exists", mm.noun, other)
	}
	k := h.Content[keyIndex(h, key)]
	if err := e.shared(h); err != nil {
		return nil, err
	}
	if k.Style&yaml.TaggedStyle != 0 || k.Anchor != "" {
		return nil, e.refuse("has a YAML tag or anchor on its name")
	}
	x := e.m.ext[k]
	text, _ := scalarValue(to)
	e.splice(x.start, x.end, text)
	want := wantMap(e.want, mm.key)
	want[to] = want[key]
	delete(want, key)
	return e.finish()
}

// MCPServersIn are the servers whose tools a tool or tools value names, each server.tool item read up to its first dot.
func MCPServersIn(value string) []string {
	var out []string
	for _, item := range ListItems(value) {
		if server, _, ok := SplitMCPToolName(item); ok && !strings.Contains(item, "${{") {
			out = append(out, server)
		}
	}
	return out
}

// RenameMCPServerIn renames the server of every from.<tool> item of a tool or tools value, leaving the rest as written.
func RenameMCPServerIn(value, from, to string) string {
	parts := strings.Split(value, ",")
	for i, part := range parts {
		if server, _, ok := SplitMCPToolName(strings.TrimSpace(part)); ok && server == from {
			parts[i] = strings.Replace(part, from+".", to+".", 1)
		}
	}
	return strings.Join(parts, ",")
}
