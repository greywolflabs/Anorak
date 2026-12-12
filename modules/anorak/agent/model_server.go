// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"errors"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ExtensionModelServers is a host that takes model server checks and leases of turns on a model server
//.
const ExtensionModelServers = ExtensionCapabilityPrefix + "model-servers"

// ModelServerKind is the API an engine speaks to a model server.
type ModelServerKind string

const (
	KindAnthropic ModelServerKind = "anthropic" // POST /v1/messages
	KindResponses ModelServerKind = "responses" // POST /v1/responses
	KindChat      ModelServerKind = "chat"      // POST /v1/chat/completions
)

// ModelServerKinds are every kind a full check tries, in its order.
var ModelServerKinds = []ModelServerKind{KindAnthropic, KindResponses, KindChat}

var modelServerKinds = map[string]ModelServerKind{EngineClaude: KindAnthropic, EngineCodex: KindResponses, EngineOpenCode: KindChat}

// ModelServerKindOf is the kind engine speaks to a model server, empty for one that runs on none.
func ModelServerKindOf(engine string) ModelServerKind { return modelServerKinds[engine] }

// RunsModelServers reports whether the runner can run a turn of engine on a model server.
func (c *Capabilities) RunsModelServers(engine string) bool {
	return ModelServerKindOf(engine) != "" && slices.Contains(c.Extensions, ExtensionModelServers) &&
		slices.ContainsFunc(c.Engines, func(e EngineInfo) bool { return e.Name == engine })
}

// MaxServerURL bounds a model server's address.
const MaxServerURL = 2048

var errServerURL = errors.New("a model server's address is http:// or https://, a host and an optional port")

// CleanServerURL is a model server's address in its one form: http or https, a host and an optional port and path,
// without user, query, fragment, a trailing "/" or "/v1", which each engine adds as it needs.
func CleanServerURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if len(raw) > MaxServerURL {
		return "", errServerURL
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return "", errServerURL
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return "", errServerURL
		}
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !ServerAddrAllowed(ip) {
		return "", errServerURL
	}
	path := strings.TrimRight(u.EscapedPath(), "/")
	path = strings.TrimRight(strings.TrimSuffix(path, "/v1"), "/")
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + path, nil
}

// ServerAddrAllowed reports whether a host may check a model server at ip: home networks and loopback are fine, while
// link-local addresses (cloud metadata among them), unspecified and multicast ones aren't.
func ServerAddrAllowed(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsValid() && !ip.IsLinkLocalUnicast() && !ip.IsUnspecified() && !ip.IsMulticast()
}

// ServerAPIBase is the base URL an engine of kind calls, under the server's address.
func ServerAPIBase(serverURL string, kind ModelServerKind) string {
	if kind == KindAnthropic {
		return serverURL
	}
	return serverURL + "/v1"
}

// ServerHostPort is the address's host and port, its scheme's when it names none.
func ServerHostPort(u *url.URL) (host, port string) {
	port = u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return u.Hostname(), port
}

// LeaseModelServer is the model server a turn runs on, for a lease whose Login is LoginModelServer: the runner hands it
// to the engine's environment and hides Key in everything it sends back.
type LeaseModelServer struct {
	Name   string          `json:"name"`
	Source string          `json:"source"` // own or admin
	URL    string          `json:"url"`    // as CleanServerURL keeps it
	Key    string          `json:"key,omitzero"`
	Kind   ModelServerKind `json:"kind"`
}

// ModelServerKeyEnv carries the server's key to Codex and OpenCode, whose config names the variable, not the key.
const ModelServerKeyEnv = "ANORAK_MODEL_SERVER_KEY"

// ClaudeServerConfigDir is the folder in the person's home Claude Code keeps its settings in on model server turns, one
// no sign-in writes to, so Claude Code finds no subscription login there to send to the server.
const ClaudeServerConfigDir = ".claude-model-servers"

// FailModelServerUnreachable is a turn.failed reason: the turn's model server didn't answer.
const FailModelServerUnreachable = "model_server_unreachable"

// ModelServerEnv is the environment that points engine at the turn's model server s for model: variables to set, after
// the sandbox's, and variables to drop. home is the person's home and dir the workspace.
func ModelServerEnv(engine string, s *LeaseModelServer, model, home, dir string, node bool) (set, drop []string) {
	switch ModelServerKindOf(engine) {
	case KindAnthropic:
		token := s.Key
		if token == "" {
			token = "anorak" // Claude Code wants one; a server that needs none ignores it
		}
		set = []string{
			"ANTHROPIC_BASE_URL=" + ServerAPIBase(s.URL, KindAnthropic), "ANTHROPIC_AUTH_TOKEN=" + token,
			"ANTHROPIC_DEFAULT_OPUS_MODEL=" + model, "ANTHROPIC_DEFAULT_SONNET_MODEL=" + model, "ANTHROPIC_DEFAULT_HAIKU_MODEL=" + model,
			"CLAUDE_CODE_SUBAGENT_MODEL=" + model, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
			"CLAUDE_CODE_MAX_RETRIES=3", // 10 by default, three minutes on a server that's gone
			"CLAUDE_CONFIG_DIR=" + filepath.Join(home, ClaudeServerConfigDir),
		}
		return set, []string{"ANTHROPIC_API_KEY"}
	case KindResponses:
		if s.Key != "" {
			set = []string{ModelServerKeyEnv + "=" + s.Key}
		}
		return set, []string{ModelServerKeyEnv}
	case KindChat:
		set = openCodeServerEnv(dir, node, s, model)
		if s.Key != "" {
			set = append(set, ModelServerKeyEnv+"="+s.Key)
		}
		return set, []string{ModelServerKeyEnv}
	}
	return nil, nil
}

// ServerProvider is the name Anorak gives the model server in an engine's own config.
const ServerProvider = "anorak"

// ModelServerModel is the model ID engine is asked for on a model server: OpenCode names it by its provider.
func ModelServerModel(engine, model string) string {
	if ModelServerKindOf(engine) == KindChat {
		return ServerProvider + "/" + model
	}
	return model
}

// CodexServerConfig is the thread config that points Codex at the model server: a provider of its own, never OpenAI's.
func CodexServerConfig(s *LeaseModelServer) map[string]any {
	provider := map[string]any{"name": s.Name, "base_url": ServerAPIBase(s.URL, KindResponses), "wire_api": "responses"}
	if s.Key != "" {
		provider["env_key"] = ModelServerKeyEnv
	}
	return map[string]any{"model_provider": ServerProvider, "model_providers": map[string]any{ServerProvider: provider}}
}

// ModelServerCheck asks a host to check a model server from where its engines would call it: as Person's OS user, or
// as the host's own account for 0. Full also tries one tiny request of every kind on Model. Every result names
// ClaimGen; ServerID and Revision say which saved server, as it was when queued, it is for (0 for a form's).
type ModelServerCheck struct {
	ID        int64     `json:"id"`
	ClaimGen  int64     `json:"claim_gen"`
	ServerID  int64     `json:"server_id,omitzero"`
	Revision  int64     `json:"revision,omitzero"`
	Person    int64     `json:"person,omitzero"`
	URL       string    `json:"url"`
	Key       string    `json:"key,omitzero"`
	Full      bool      `json:"full,omitzero"`
	Model     string    `json:"model,omitzero"`
	ExpiresAt time.Time `json:"expires_at"`
}

// What one kind's request in a full check got.
const (
	KindWorks      = "works"
	KindKeyRefused = "key_refused"
	KindMissing    = "missing"
	KindError      = "error"
)

// Why a check found no working server.
const (
	ProblemNoAnswer       = "no_answer"
	ProblemKeyRefused     = "key_refused"
	ProblemNotHTTP        = "not_http"
	ProblemRedirect       = "redirect"
	ProblemTLS            = "tls"
	ProblemBadAnswer      = "bad_answer"
	ProblemBlockedAddress = "blocked_address"
)

// ModelServerCheckResult is a host's end of a check: whether the server answered its model list, how fast, the
// models it lists, what each kind got in a full check, and a Problem when it found no working list. Busy gives back a
// job the host had no room for. It never carries anything the server sent beyond model IDs.
type ModelServerCheckResult struct {
	ClaimGen int64                      `json:"claim_gen"`
	Answered bool                       `json:"answered,omitzero"`
	Millis   int64                      `json:"millis,omitzero"`
	Models   []ModelInfo                `json:"models,omitzero"`
	Kinds    map[ModelServerKind]string `json:"kinds,omitzero"`
	Problem  string                     `json:"problem,omitzero"`
	Busy     bool                       `json:"busy,omitzero"`
}

// A check's bounds.
const (
	MaxModelChecks       = 4 // at once on a host
	ModelCheckResolve    = 5 * time.Second
	ModelCheckConnect    = 5 * time.Second
	ModelCheckList       = 10 * time.Second
	ModelCheckKind       = 90 * time.Second // a cold model loads first
	ModelCheckListCap    = 1024 * 1024
	ModelCheckAnswerCap  = 64 * 1024
	MaxModelServerModels = 32
)
