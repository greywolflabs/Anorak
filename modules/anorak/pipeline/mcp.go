// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

// MCPDir holds a CI repo's MCP server files, one per server: mcp/<server>.yaml
//.
const MCPDir = "mcp"

// MaxMCPServerFileSize caps a server file, which only names a URL and a few headers, or a program and its arguments.
const MaxMCPServerFileSize = 64 * 1024

const maxMCPArgs = 100

// MCPEnginePrefix is what the engines put before the agent host's tools: Claude's and Codex's mcp__<server>__.
const MCPEnginePrefix = "mcp__anorak__"

const maxEngineToolName = 64 // Claude's limit for a tool name, which Codex's keeps to as well

// MCPServer is one server file: where the server answers and the headers each request carries, or the program the
// agent host starts.
type MCPServer struct {
	Name        string
	URL         string
	Description string
	Headers     []MCPHeader // sorted by name
	Command     string
	Args        []string
	Env         []MCPHeader // sorted by name
	SignIn      string      // SignInPerson, or "" when the headers sign in
	OAuth       *MCPOAuth   // the app nodes sign in through, for servers that don't register one themselves
}

// SignInPerson makes calls use the Run as person's own MCP connection.
const SignInPerson = "person"

// MCPOAuth is a server file's oauth: the provider app people sign in through. ClientSecret names an Actions secret
// of the code repo or its owner, never a value.
type MCPOAuth struct {
	ClientID     string
	ClientSecret string // the secret's name, "" for an app without one
	Scopes       []string
}

// IsProgram reports whether the agent host starts the server, rather than Anorak calling a URL.
func (s *MCPServer) IsProgram() bool { return s.Command != "" }

// MCPProgram is what a person allows of a program server: the command, args and env as written, secret names and not
// their values.
type MCPProgram struct {
	Command string      `json:"command"`
	Args    []string    `json:"args"`
	Env     [][2]string `json:"env"` // sorted by name
}

// Program is the server's program as a person allows it.
func (s *MCPServer) Program() MCPProgram {
	p := MCPProgram{Command: s.Command, Args: append([]string{}, s.Args...), Env: make([][2]string, 0, len(s.Env))}
	for _, v := range s.Env {
		p.Env = append(p.Env, [2]string{v.Name, v.Value})
	}
	return p
}

// ProgramDigest is what a person's allowance of a program server is checked against: every string length-prefixed, so
// no two programs share one, however the file lays them out.
func (s *MCPServer) ProgramDigest() string {
	p := s.Program()
	h := sha256.New()
	write := func(v string) { fmt.Fprintf(h, "%d:%s", len(v), v) }
	write(p.Command)
	fmt.Fprintf(h, "a%d", len(p.Args))
	for _, a := range p.Args {
		write(a)
	}
	fmt.Fprintf(h, "e%d", len(p.Env))
	for _, v := range p.Env {
		write(v[0])
		write(v[1])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// MCPHeader is a header's value as written, ${{ secrets.NAME }} spans included.
type MCPHeader struct {
	Name, Value string
}

var (
	mcpServerName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	mcpToolPart   = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	headerName    = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")
	envName       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	programName   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._+-]*$`)
	secretRef     = regexp.MustCompile(`\$\{\{\s*secrets\.([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)
	// the MCP client sets these itself
	reservedHeaders = []string{"host", "content-type", "content-length", "accept", "accept-encoding", "connection", "transfer-encoding", "last-event-id", "cookie"}
	// the host sets these, or they make a shell or runtime load other code before the program
	reservedEnv = []string{
		"PATH", "HOME", "USER", "LOGNAME", "SHELL", "IFS", "TMPDIR", "BASH_ENV", "ENV", "PS4", "PROMPT_COMMAND", "CDPATH",
		"NODE_OPTIONS", "NODE_PATH", "RUBYOPT", "RUBYLIB", "PERLLIB", "JAVA_TOOL_OPTIONS", "_JAVA_OPTIONS",
		"JDK_JAVA_OPTIONS", "CLASSPATH", "GCONV_PATH", "LOCPATH", "HOSTALIASES", "RESOLV_HOST_CONF",
	}
	reservedEnvPrefixes = []string{"LD_", "DYLD_", "PYTHON", "PERL5", "GIT_", "ANORAK_", "CLAUDE_", "CODEX_", "NPM_CONFIG_", "UV_", "PIP_"}
)

// MCPServerPath is the file that lists a server.
func MCPServerPath(server string) string {
	return MCPDir + "/" + server + ".yaml"
}

// MCPServerName is a server file's server: mcp/<server>.yaml.
func MCPServerName(p string) string {
	return strings.TrimSuffix(strings.TrimPrefix(p, MCPDir+"/"), ".yaml")
}

// IsMCPServerPath reports whether a cleaned repo path is a server file: mcp/<server>.yaml.
func IsMCPServerPath(p string) bool {
	name, ok := strings.CutPrefix(p, MCPDir+"/")
	name, isYAML := strings.CutSuffix(name, ".yaml")
	return ok && isYAML && mcpServerName.MatchString(name)
}

// MCPServerError is what's wrong with a server file; Field is the key it's about, headers.<name> for a header, "" for
// the whole file.
type MCPServerError struct {
	Path, Field, Message string
}

func (e *MCPServerError) Error() string { return e.Path + ": " + e.Message }

// IsMCPServerName reports whether a server file's name, the part before .yaml, names a server.
func IsMCPServerName(name string) bool {
	return mcpServerName.MatchString(name)
}

// SplitMCPToolName splits an MCP tool's name, server.tool, at its first dot; ok is false for any name without one.
func SplitMCPToolName(name string) (server, tool string, ok bool) {
	return strings.Cut(name, ".")
}

// IsMCPToolName reports whether a tool node's tool names an MCP tool rather than an Anorak one: it has a dot.
func IsMCPToolName(name string) bool {
	return strings.Contains(name, ".")
}

// CheckMCPToolName says what's wrong with an MCP tool's name, "" when it's fine.
func CheckMCPToolName(name string) string {
	server, tool, _ := SplitMCPToolName(name)
	switch {
	case !mcpServerName.MatchString(server):
		return fmt.Sprintf("%q: an MCP tool is named server.tool, the server in lowercase letters, digits and -", name)
	case !mcpToolPart.MatchString(tool) || strings.Contains(tool, "__"):
		return fmt.Sprintf("%q: the tool part has letters, digits, _ and - only, and no __", name)
	case len(MCPEnginePrefix+MCPEngineName(server, tool)) > maxEngineToolName:
		return fmt.Sprintf("%q is too long: server and tool together can have at most %d characters", name, maxEngineToolName-len(MCPEnginePrefix)-2)
	}
	return ""
}

// MCPEngineName is the name the engines see for an MCP tool, without their prefix: server__tool. The server has no _
// and the tool no __, so the first __ splits it back.
func MCPEngineName(server, tool string) string {
	return server + "__" + tool
}

// ParseMCPEngineName splits an engine-facing name back into server and tool.
func ParseMCPEngineName(name string) (server, tool string, ok bool) {
	server, tool, ok = strings.Cut(name, "__")
	return server, tool, ok && CheckMCPToolName(server+"."+tool) == ""
}

// MCPSecrets are the secrets a header value names.
func MCPSecrets(value string) []string {
	var names []string
	for _, m := range secretRef.FindAllStringSubmatch(value, -1) {
		names = append(names, m[1])
	}
	return names
}

// FillMCPHeader replaces a header value's ${{ secrets.NAME }} spans with lookup's answers.
func FillMCPHeader(value string, lookup func(name string) string) string {
	return secretRef.ReplaceAllStringFunc(value, func(span string) string {
		return lookup(secretRef.FindStringSubmatch(span)[1])
	})
}

// IsCallToken reports whether a secret is the run's own token, which never goes to an MCP server.
func IsCallToken(secret string) bool {
	return strings.EqualFold(secret, "GITHUB_TOKEN") || strings.EqualFold(secret, "GITEA_TOKEN")
}

// ParseMCPServer reads mcp/<server>.yaml. The url is written out, so a Run as OK of the CI commit covers where calls
// go; header values may use secrets, and then only over https.
func ParseMCPServer(filePath string, content []byte) (*MCPServer, error) {
	fail := func(field, format string, args ...any) error {
		return &MCPServerError{Path: filePath, Field: field, Message: fmt.Sprintf(format, args...)}
	}
	dir, file, _ := strings.Cut(filePath, "/")
	name, isYAML := strings.CutSuffix(file, ".yaml")
	if dir != MCPDir || !isYAML || !mcpServerName.MatchString(name) {
		return nil, fail("", "an MCP server file sits directly in %s/, named like slack.yaml: lowercase letters, digits and -", MCPDir)
	}
	if len(content) > MaxMCPServerFileSize {
		return nil, fail("", "is over %d KiB", MaxMCPServerFileSize/1024)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil, fail("", "invalid yaml: %v", err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fail("", "must be a mapping with url:")
	}
	budget := maxNodes
	if err := checkAliases(&doc, map[*yaml.Node]bool{}, &budget); err != nil {
		return nil, fail("", "%v", err)
	}
	s := &MCPServer{Name: name}
	var headers, args, env, oauth *Entry
	for _, e := range entries(doc.Content[0], endPos(string(content))) {
		switch e.Key {
		case "url", "description", "command":
			if e.Value.Kind != ValueScalar {
				return nil, fail(e.Key, "%s must be text", e.Key)
			}
			if strings.Contains(e.Value.Scalar, "${{") {
				return nil, fail(e.Key, "%s must be written out, not come from an expression", e.Key)
			}
			switch e.Key {
			case "url":
				s.URL = strings.TrimSpace(e.Value.Scalar)
			case "command":
				s.Command = strings.TrimSpace(e.Value.Scalar)
			default:
				s.Description = strings.TrimSpace(e.Value.Scalar)
			}
		case "headers":
			headers = &e
		case "args":
			args = &e
		case "env":
			env = &e
		case "sign-in":
			if e.Value.Kind != ValueScalar || e.Value.Scalar != SignInPerson {
				return nil, fail(e.Key, "sign-in can only be %s: each person's own connection", SignInPerson)
			}
			s.SignIn = SignInPerson
		case "oauth":
			oauth = &e
		default:
			return nil, fail(e.Key, "%s isn't a server file key: url, headers, sign-in, oauth, command, args, env, description", e.Key)
		}
	}
	switch {
	case s.URL != "" && s.Command != "":
		return nil, fail("command", "a server has a url or a command, not both")
	case s.Command != "" && (s.SignIn != "" || oauth != nil):
		field := "sign-in"
		if s.SignIn == "" {
			field = "oauth"
		}
		return nil, fail(field, "%s goes with a url: a person's connection never leaves the Anorak server", field)
	case oauth != nil && s.SignIn == "":
		return nil, fail("oauth", "oauth goes with sign-in: person")
	case s.Command != "" && headers != nil:
		return nil, fail("headers", "headers go with a url; a program's sign-in goes in env")
	case s.Command == "" && (args != nil || env != nil):
		field := "args"
		if args == nil {
			field = "env"
		}
		return nil, fail(field, "%s goes with a command, the program the agent host starts", field)
	case s.Command != "":
		return s, parseMCPProgram(s, args, env, fail)
	}
	u, err := url.Parse(s.URL)
	switch {
	case s.URL == "":
		return nil, fail("url", "url or command is required")
	case err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.Opaque != "":
		return nil, fail("url", "url must be an http or https address, like https://mcp.example.com/mcp")
	case u.User != nil:
		return nil, fail("url", "url can't hold a user or password: put the sign-in in a header with a secret")
	case s.SignIn != "" && u.Scheme != "https":
		return nil, fail("url", "sign-in: person needs an https url, so a person's sign-in never travels unencrypted")
	case s.SignIn != "" && u.Fragment != "":
		return nil, fail("url", "sign-in: person needs a url without a #fragment")
	}
	if oauth != nil {
		o, err := parseMCPOAuth(oauth)
		if err != nil {
			return nil, fail(err.Field, "%s", err.Message)
		}
		s.OAuth = o
	}
	if headers == nil {
		return s, nil
	}
	if headers.Value.Kind != ValueMap {
		return nil, fail("headers", "headers must be a mapping of header names to values")
	}
	for _, h := range headers.Value.Map {
		if err := checkMCPHeader(h, u.Scheme); err != nil {
			return nil, fail("headers."+h.Key, "headers.%s %v", h.Key, err)
		}
		if slices.ContainsFunc(s.Headers, func(o MCPHeader) bool { return strings.EqualFold(o.Name, h.Key) }) {
			return nil, fail("headers."+h.Key, "headers.%s is set twice", h.Key)
		}
		if s.SignIn != "" && strings.EqualFold(h.Key, "Authorization") {
			return nil, fail("headers."+h.Key, "headers.%s can't go with sign-in: person, which signs in with each person's own connection", h.Key)
		}
		s.Headers = append(s.Headers, MCPHeader{Name: h.Key, Value: h.Value.Scalar})
	}
	slices.SortFunc(s.Headers, func(a, b MCPHeader) int { return strings.Compare(a.Name, b.Name) })
	return s, nil
}

var mcpScope = regexp.MustCompile(`^[\x21\x23-\x5B\x5D-\x7E]+$`) // RFC 6749's scope-token

// parseMCPOAuth reads oauth: a written-out client ID, the client secret only as ${{ secrets.NAME }}, and scopes.
func parseMCPOAuth(e *Entry) (*MCPOAuth, *MCPServerError) {
	fail := func(field, format string, args ...any) *MCPServerError {
		return &MCPServerError{Field: field, Message: fmt.Sprintf(format, args...)}
	}
	if e.Value.Kind != ValueMap {
		return nil, fail("oauth", "oauth must be a mapping with client-id:")
	}
	o := &MCPOAuth{}
	for _, f := range e.Value.Map {
		field := "oauth." + f.Key
		switch f.Key {
		case "client-id":
			v := strings.TrimSpace(f.Value.Scalar)
			switch {
			case f.Value.Kind != ValueScalar || v == "":
				return nil, fail(field, "%s must be text", field)
			case strings.Contains(v, "${{"):
				return nil, fail(field, "%s must be written out: a client ID isn't secret", field)
			case strings.ContainsAny(v, "\x00\r\n") || len(v) > 255:
				return nil, fail(field, "%s must be one line of at most 255 characters", field)
			}
			o.ClientID = v
		case "client-secret":
			v := strings.TrimSpace(f.Value.Scalar)
			names := MCPSecrets(v)
			switch {
			case f.Value.Kind != ValueScalar || len(names) != 1 || secretRef.FindString(v) != v:
				return nil, fail(field, "%s must be ${{ secrets.NAME }}, an Actions secret of the code repo or its owner", field)
			case IsCallToken(names[0]):
				return nil, fail(field, "%s can't use %s", field, names[0])
			}
			o.ClientSecret = names[0]
		case "scopes":
			if f.Value.Kind != ValueList {
				return nil, fail(field, "%s must be a list, like [chat:write]", field)
			}
			for _, sc := range f.Value.List {
				if sc.Kind != ValueScalar || !mcpScope.MatchString(sc.Scalar) || strings.Contains(sc.Scalar, "${{") {
					return nil, fail(field, "each of %s is one written-out scope, without spaces", field)
				}
				if !slices.Contains(o.Scopes, sc.Scalar) {
					o.Scopes = append(o.Scopes, sc.Scalar)
				}
			}
		default:
			return nil, fail(field, "%s isn't an oauth key: client-id, client-secret, scopes", field)
		}
	}
	if o.ClientID == "" {
		return nil, fail("oauth.client-id", "oauth needs client-id, the app's client ID at the provider")
	}
	return o, nil
}

// parseMCPProgram reads a program server's command, args and env, all written out but env's secrets, so the person
// allowing the program sees what runs.
func parseMCPProgram(s *MCPServer, args, env *Entry, fail func(field, format string, args ...any) error) error {
	if strings.HasPrefix(s.Command, "/") {
		if path.Clean(s.Command) != s.Command || strings.ContainsAny(s.Command, "\x00\r\n") {
			return fail("command", "command must be a clean absolute path, like /usr/local/bin/github-mcp-server")
		}
	} else if !programName.MatchString(s.Command) {
		return fail("command", "command is a program on the agent host's PATH, like npx, or an absolute path")
	}
	if args != nil {
		if args.Value.Kind != ValueList {
			return fail("args", "args must be a list, like [\"-y\", \"@modelcontextprotocol/server-github\"]")
		}
		if len(args.Value.List) > maxMCPArgs {
			return fail("args", "args has more than %d items", maxMCPArgs)
		}
		for _, a := range args.Value.List {
			switch {
			case a.Kind != ValueScalar:
				return fail("args", "each of args must be text")
			case strings.Contains(a.Scalar, "${{"):
				return fail("args", "args must be written out, not come from an expression: put a secret in env")
			case strings.ContainsRune(a.Scalar, 0):
				return fail("args", "args can't hold a NUL")
			}
			s.Args = append(s.Args, a.Scalar)
		}
	}
	if env == nil {
		return nil
	}
	if env.Value.Kind != ValueMap {
		return fail("env", "env must be a mapping of variable names to values")
	}
	for _, v := range env.Value.Map {
		if err := checkMCPEnv(v); err != nil {
			return fail("env."+v.Key, "env.%s %v", v.Key, err)
		}
		if slices.ContainsFunc(s.Env, func(o MCPHeader) bool { return o.Name == v.Key }) {
			return fail("env."+v.Key, "env.%s is set twice", v.Key)
		}
		s.Env = append(s.Env, MCPHeader{Name: v.Key, Value: v.Value.Scalar})
	}
	slices.SortFunc(s.Env, func(a, b MCPHeader) int { return strings.Compare(a.Name, b.Name) })
	return nil
}

func checkMCPEnv(v Entry) error {
	upper := strings.ToUpper(v.Key)
	switch {
	case !envName.MatchString(v.Key):
		return errors.New("isn't a variable name: letters, digits and _, not starting with a digit")
	case slices.Contains(reservedEnv, upper) || slices.ContainsFunc(reservedEnvPrefixes, func(p string) bool { return strings.HasPrefix(upper, p) }):
		return errors.New("is set by the agent host, or could make the program load other code")
	case v.Value.Kind != ValueScalar:
		return errors.New("must be text")
	case strings.ContainsAny(v.Value.Scalar, "\x00\r\n"):
		return errors.New("must be one line")
	case strings.Contains(secretRef.ReplaceAllString(v.Value.Scalar, ""), "${{"):
		return errors.New("may use ${{ secrets.NAME }} and no other expression")
	}
	if names := MCPSecrets(v.Value.Scalar); slices.ContainsFunc(names, IsCallToken) {
		return fmt.Errorf("can't use %s: put a token for the server in the code repo's or org's Actions secrets", names[slices.IndexFunc(names, IsCallToken)])
	}
	return nil
}

func checkMCPHeader(h Entry, scheme string) error {
	lower := strings.ToLower(h.Key)
	switch {
	case !headerName.MatchString(h.Key):
		return errors.New("isn't a header name")
	case slices.Contains(reservedHeaders, lower) || strings.HasPrefix(lower, "mcp-"):
		return errors.New("is set by Anorak's MCP client")
	case h.Value.Kind != ValueScalar:
		return errors.New("must be text")
	case strings.ContainsAny(h.Value.Scalar, "\r\n"):
		return errors.New("must be one line")
	case strings.Contains(secretRef.ReplaceAllString(h.Value.Scalar, ""), "${{"):
		return errors.New("may use ${{ secrets.NAME }} and no other expression")
	}
	names := MCPSecrets(h.Value.Scalar)
	if i := slices.IndexFunc(names, IsCallToken); i >= 0 {
		return fmt.Errorf("can't use %s: put a token for the server in the code repo's or org's Actions secrets", names[i])
	}
	if len(names) > 0 && scheme != "https" {
		return errors.New("uses a secret, so url must be https")
	}
	return nil
}
